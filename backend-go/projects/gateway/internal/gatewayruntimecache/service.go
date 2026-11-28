package gatewayruntimecache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/inval"
)

// TTL / window constants mirror runtime-cache.service.ts except the last-good
// retain window: every retain TTL is 2 minutes instead of the Node 10 minutes
// (T91-4 / B2-H3). The 60 s revalidate window is unchanged — a cached entry
// older than revalidate still serves as last-good while the background refresh
// runs, but it is dropped entirely after 2 minutes so an account/jobs-side
// status flip cannot be dispatched indefinitely from a stale snapshot.
const (
	gatewayRuntimeTTL                 = 60 * time.Second
	gatewayRuntimeRetainTTL           = 2 * time.Minute
	invalidGatewayRuntimeTTL          = 10 * time.Second
	gatewaySettingsTTL                = 60 * time.Second
	groupUsageAccessTTL               = 60 * time.Second
	groupUsageAccessRetainTTL         = 2 * time.Minute
	openAIAccountsTTL                 = 60 * time.Second
	openAIAccountsRetainTTL           = 2 * time.Minute
	providerModelCatalogTTL           = 24 * time.Hour
	responseInspectionPolicyRetainTTL = 2 * time.Minute

	// GatewayRuntimeLoadTimeout mirrors gatewayRuntimeDbServiceTimeoutMs: the
	// budget bound around the runtime loader call.
	GatewayRuntimeLoadTimeout = 10 * time.Second

	// gatewayRuntimeLoadAttemptLimit mirrors gatewayRuntimeLoadAttemptLimit.
	gatewayRuntimeLoadAttemptLimit = 3

	// sharedCacheFailureLogIntervalMs mirrors sharedCacheFailureLogIntervalMs.
	sharedCacheFailureLogInterval = 30 * time.Second

	cacheMaxEntries = 10000
)

// Cache names mirror the Node cache names verbatim; they namespace both the
// shared Redis caches and the log events.
const (
	settingsCacheName                 = "gateway:settings"
	groupUsageAccessCacheName         = "gateway:group-usage-access"
	providerModelCatalogCacheName     = "gateway:provider-model-catalog"
	modelsDirectoryActiveCacheName    = "gateway:models-directory-active"
	responseInspectionPolicyCacheName = "gateway:response-inspection-policies"
	runtimeCacheName                  = "gateway:runtime"
	runtimeAPIKeyIdentityCacheName    = "gateway:runtime-api-key-identity"
	// groupModelUnionCacheName 是分组模型并集缓存的桶名前缀（网关模型列表账
	// 户并集设计 §6.3）：共享桶名 = 该前缀 + ":" + 启动 token + ":" + generation，
	// 桶内键为业务键。
	groupModelUnionCacheName = "gateway:group-model-union"
)

// Provider model catalog invalidation reasons mirror
// modules/gateway/response/model-catalog-cache-policy.ts.
var providerModelCatalogInvalidationReasons = map[string]bool{
	"custom_provider_model_saved":          true,
	"custom_provider_model_deleted":        true,
	"provider_model_configuration_updated": true,
}

// ShouldInvalidateProviderModelCatalog mirrors shouldInvalidateProviderModelCatalog.
func ShouldInvalidateProviderModelCatalog(reason string) bool {
	return reason != "" && providerModelCatalogInvalidationReasons[reason]
}

// shouldClearSettingsCacheForGatewayInvalidation mirrors the Node helper.
func shouldClearSettingsCacheForGatewayInvalidation(reason string) bool {
	return reason == "" || reason == "settings_updated"
}

// Logger receives the warn-path diagnostics (stale refresh failures, shared
// cache failures). Nil logger drops the events, matching a silent slog discard.
type Logger interface {
	Warn(event string, fields map[string]any, message string)
}

// GroupBindingOrderer is the G08 seam behind
// orderGatewayApiKeyGroupBindingsForDispatchAsync: only the dynamic route
// strategy modes need per-read reordering. Until gatewayrouting ships its
// selector, composition may leave it nil (bindings keep stored order).
type GroupBindingOrderer interface {
	OrderAPIKeyGroupBindings(ctx context.Context, apiKey GatewayAPIKeyRow) ([]GatewayAPIKeyGroupBindingRow, error)
}

// GatewayGroupBindingPeeker 是组级会话黏性（策略路由分组会话亲和设计 §4）
// 的可选排序器扩展：纯读生成当前模式派发序，不推进任何轮转/加权状态。
// 组合根的排序器实现该接口后，SelectGatewayRuntimeForDispatchAsync 的
// sticky 命中路径才可用（否则显式报错，不允许静默退化为 advance）。
type GatewayGroupBindingPeeker interface {
	PeekAPIKeyGroupBindings(ctx context.Context, apiKey GatewayAPIKeyRow) ([]GatewayAPIKeyGroupBindingRow, error)
}

// AccountsSelector is the account-selector seam behind
// listOpenAIAccountsForGroupResult (M08/J selector port).
type AccountsSelector interface {
	ListOpenAIAccountsForGroupResult(ctx context.Context, groupID, systemAccountID string, opts OpenAIAccountsForGroupOptions) (OpenAIAccountsForGroupResult, error)
}

// CatalogSource is the C03 seam behind listProviderModelCatalog.
type CatalogSource interface {
	ListProviderModelCatalog(ctx context.Context, input ModelCatalogListOptions) ([]ProviderModelCatalogItem, error)
}

// ConcurrencySource is the live-concurrency seam behind
// loadAccountCurrentConcurrencyByIdsAsync (in-process tracker or Redis).
type ConcurrencySource interface {
	LoadAccountCurrentConcurrencyByID(ctx context.Context, accountIDs []string) (map[string]int, error)
}

// OpenAIAccountsForGroupOptions mirrors the loader options the Node cache
// forwards (requestedModel / requestedEndpointFamily / includeUnavailable /
// preResolvedGroupAccess)。ChatPinnedAccountID 是 AI 问答 chat-pinned 派发的
// 专用直取选项（AI 问答设计 §5.2 2026-10-10 修订）：非空时 loader 按账户 ID
// 直取该账户（含非 active/冷却/过期/禁调度账户，绕过共享候选窗可用性窗口），
// 仅收敛到该账户单元素；零值空串保持 /v1 常规候选窗语义不变。
type OpenAIAccountsForGroupOptions struct {
	RequestedModel          string
	RequestedEndpointFamily string
	IncludeUnavailable      bool
	PreResolvedGroupAccess  *GroupUsageAccessMetadata
	ChatPinnedAccountID     string
}

// ModelCatalogListOptions mirrors ModelCatalogListOptions.
type ModelCatalogListOptions struct {
	ProviderCode    string
	IncludeInactive bool
	IncludeUnpriced bool
	// IncludeInvalidMediaPricing 让运行期计价查询仍能看到 media_pricing_json
	// 非法的行：这类行按无价处理（绑定/目录展示拒绝），但结算必须识别
	// MediaPricingInvalid 后落 0 成本 + usage_missing，不能因 priced 过滤
	// 直接 miss 而回退静态 legacy 价（AC-016）。管理面/绑定查询保持默认
	// false，只由网关同步/异步计价读取打开。
	IncludeInvalidMediaPricing bool
	// AllVendors 返回跨 vendor 的平台目录（builtin + global），供统一计价
	// resolver 做品牌级兜底；ProviderCode 为空时也走该路径。默认 false，
	// 管理面仍按单 vendor 读取。
	AllVendors bool
}

// ReadModels is the loader seam: every fetch runtime-cache.service.ts performs
// through the db-service / repositories is declared here so cache semantics
// are testable against mocks and future slices can supply their selectors.
type ReadModels interface {
	// ReadGatewaySettings mirrors readGatewaySettings / readGatewaySettingsAsync
	// (projected GatewaySettings, clamps applied).
	ReadGatewaySettings(ctx context.Context) (GatewaySettings, error)
	// ReadGatewayRuntime mirrors requestGatewayDbService({type:
	// 'read_gateway_runtime', key, skipDynamicRouteSelection: true}): the full
	// validated runtime read for one raw API key.
	ReadGatewayRuntime(ctx context.Context, key string) (GatewayRuntime, error)
	// ReadGatewayRuntimeByAPIKeyID 是 M5b realtime ephemeral token 面（Realtime
	// 设计 §4）的按 id 读取：token 载荷只携带 api_key_id，WS 升级侧按 id 解
	// 析 API Key 行与所选分组运行时（状态/过期/绑定校验与 raw-key 读一致）。
	ReadGatewayRuntimeByAPIKeyID(ctx context.Context, apiKeyID string) (GatewayRuntime, error)
	// ResolveGroupUsageAccessMetadata mirrors resolveGroupUsageAccessMetadata.
	ResolveGroupUsageAccessMetadata(ctx context.Context, groupID, systemAccountID string) (*GroupUsageAccessMetadata, error)
	// ListOpenAIAccountsForGroupResult mirrors listOpenAIAccountsForGroupResult.
	ListOpenAIAccountsForGroupResult(ctx context.Context, groupID, systemAccountID string, opts OpenAIAccountsForGroupOptions) (OpenAIAccountsForGroupResult, error)
	// ListActiveResponseInspectionPolicies mirrors
	// listActiveResponseInspectionPoliciesForGateway.
	ListActiveResponseInspectionPolicies(ctx context.Context, protocolCode string, providerCode string) ([]ResponseInspectionPolicySummary, error)
	// ListProviderModelCatalog mirrors listProviderModelCatalog.
	ListProviderModelCatalog(ctx context.Context, input ModelCatalogListOptions) ([]ProviderModelCatalogItem, error)
	// LoadAccountCurrentConcurrencyByID mirrors
	// loadAccountCurrentConcurrencyByIdsAsync: account id -> live concurrency.
	LoadAccountCurrentConcurrencyByID(ctx context.Context, accountIDs []string) (map[string]int, error)
}

// ModelsDirectoryReader 是 models 单表目录可见性的装载端口（供应商与上游协
// 议面重构设计 §2.1/§6.1）：scope IN ('builtin','global') 且 status='active'
// 行的 (public_model, scope) 二元组，供终态 404/503 二分判定使用（personal
// 目录退役后不再读取 models.system_account_id）。
// SQLReadModels 是生产实现；未实现该端口的读模型在目录解析时显式报错（与
// AccountsSelector 未接线的 fail-fast 语义一致，不做静默降级）。
type ModelsDirectoryReader interface {
	ListVisibleModelsDirectoryEntries(ctx context.Context) ([]ModelsDirectoryEntry, error)
}

// HashSecret mirrors storage/crypto.ts hashSecret (sha256 hex): the gateway
// runtime cache keys are API key hashes, never raw keys.
func HashSecret(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// Options configures the Service. Zero values keep the Node standalone
// defaults (no shared cache, no bus, stale fallback enabled).
type Options struct {
	// Clock injects time for tests; defaults to the system clock.
	Clock Clock
	// Logger receives stale-refresh and shared-cache failure warns.
	Logger Logger
	// Bus wires the K5 invalidation bus. Nil keeps the service self-contained.
	Bus *inval.Bus
	// Shared enables the Redis shared-cache layer (cacheDriver === 'redis').
	// Nil keeps every app cache process-local like the Node memory mode.
	Shared SharedCacheFactory
	// RequireShared 让 cacheDriver=redis 的组合根在 Shared 漏接时启动失败，
	// 而不是静默退回进程内 LRU（后者会把本地缓存当事实源并随组合增长堆）。
	RequireShared bool
	// UpdateAgeOnGet mirrors updateAgeOnGet: runtimeMode === 'standalone'.
	UpdateAgeOnGet bool
	// SyncInvalidationsOnRead mirrors runtimeStateDriver === 'redis': pre-read
	// forced version sync against the bus shared store.
	SyncInvalidationsOnRead bool
	// SyncMinIntervalMs coalesces that pre-read cross-instance version sync to
	// at most one per window (0 restores the sync-on-every-read contract).
	// Single-instance deployments are unaffected: their own invalidations are
	// already adopted onto the local counter at publish time, so only
	// cross-instance propagation observes the window.
	SyncMinIntervalMs int
	// Orderer is the dynamic group-binding orderer (G08 seam); nil keeps the
	// stored binding order.
	Orderer GroupBindingOrderer
	// ClearSettingsCache mirrors clearSettingsRepositoryCache: invoked when a
	// settings invalidation also clears the settings repository cache.
	ClearSettingsCache func()
	// Union 是分组模型并集的装载端口（网关模型列表账户并集设计 §6.3/§6.4，
	// 数据面为聚合 SQL + 授权门 + 映射有效性过滤）。nil 合法：读取返回
	// ErrGroupModelUnionLoaderUnavailable。
	Union GroupModelUnionLoader
	// CredentialVersions 是账户 OAuth 凭据版本的只读端口（跨进程共享 Redis
	// 投影）。nil 合法：保持既有 60s revalidate 可见性窗口；生产组合根恒接线。
	CredentialVersions CredentialVersionReader
	// RuntimeVersions 是 runtime 缓存的合并版本读取端口（凭据版本 + 账户/
	// API Key 运行态序号，一次 MGET）。nil 时退回 CredentialVersions。
	RuntimeVersions RuntimeVersionReader
}

// Service is the Go gateway runtime read-only cache. All exported methods
// mirror the runtime-cache.service.ts export surface one to one.
type Service struct {
	models ReadModels
	opts   Options
	clock  Clock
	logger Logger
	// unionLoader 是分组模型并集的数据面装载端口；nil 合法（读取报错）。
	unionLoader GroupModelUnionLoader

	sharedSettings   SharedCache
	sharedGroup      SharedCache
	sharedCatalog    SharedCache
	sharedModelsDir  SharedCache
	sharedInspection SharedCache

	runtimeCache   *entryCache[string, gatewayRuntimeCacheEntry]
	identityCache  *entryCache[string, gatewayRuntimeAPIKeyIdentity]
	settingsCache  *entryCache[string, GatewaySettings]
	groupCache     *entryCache[string, groupUsageAccessCacheEntry]
	accountsCache  *entryCache[string, openAIAccountsCacheEntry]
	catalogCache   *entryCache[string, []ProviderModelCatalogItem]
	modelsDirCache *entryCache[string, modelsDirectoryActiveSet]
	inspectCache   *entryCache[string, responseInspectionPolicyCacheEntry]

	// keysByAPIKeyID mirrors gatewayRuntimeCacheKeysByApiKeyId.
	keysMu         sync.Mutex
	keysByAPIKeyID map[string]map[string]struct{}

	// generations mirror the Node process-local epochs.
	mu                      sync.Mutex
	runtimeGeneration       int64
	apiKeyRuntimeGeneration int64
	catalogGeneration       int64
	pendingRuntimeLoads     map[string]*runtimeLoad
	pendingGroupRefreshes   map[string]*refreshCall
	pendingCatalogLoads     map[string]*catalogLoad
	pendingInspectRefreshes map[string]*refreshCall
	// pendingAccountRefreshes dedupes the openai-accounts stale-while-revalidate
	// background refresh per cache key (same primitive as the group/inspect
	// refreshes).
	pendingAccountRefreshes map[string]*refreshCall

	// 分组模型并集缓存状态（网关模型列表账户并集设计 §6.3）。unionPublicationMu
	// 是专用发布锁：本地发布的代号复核与写入、失效的代号推进与本地/pending 清空
	// 必须在同一临界区串行（目录缓存“检查与写入分两次加锁”的窗口不得复现）。
	// 锁序固定 unionPublicationMu 先、其他锁后，且任何锁内不做 Redis I/O；
	// processStartToken 每次进程启动唯一，使重启后的旧 Redis 键不可达。
	unionPublicationMu sync.Mutex
	unionGeneration    uint64
	processStartToken  string
	unionCache         *entryCache[string, GroupModelUnionEntry]
	pendingUnionLoads  map[string]*unionLoad

	sharedFailureMu       sync.Mutex
	sharedFailureLoggedAt map[string]time.Time

	lastSeenMu  sync.Mutex
	lastSeenVer map[string]int64
	stopSubs    []func()

	// lastRuntimeSyncMs drives the SyncMinIntervalMs coalescing window.
	lastRuntimeSyncMs atomic.Int64
	// credentialVersionWarnAt 限制凭据版本读失败告警频率（Redis 故障时每请求
	// 一次读，不能逐请求刷日志）。
	credentialVersionWarnAt time.Time
}

// gatewayRuntimeCacheEntry mirrors GatewayRuntimeCacheEntry.
type gatewayRuntimeCacheEntry struct {
	runtime        GatewayRuntime
	revalidateAtMs int64
	// credentialVersions 是运行时快照构建时的账户凭据版本（source account ID ->
	// version）。nil 表示版本未知，条目退化为既有 60s revalidate 窗口。
	credentialVersions map[string]int64
	// stateVersionsKnown 表示条目记录了账户/API Key 运行态序号快照；false 时
	// B3/B4 版本栅栏不生效（保持既有缓存窗口）。
	stateVersionsKnown   bool
	accountStateVersions map[string]int64
	apiKeyStateVersion   int64
}

// gatewayRuntimeAPIKeyIdentity mirrors GatewayRuntimeApiKeyIdentity.
type gatewayRuntimeAPIKeyIdentity struct {
	apiKeyID string
}

// groupUsageAccessCacheEntry mirrors GroupUsageAccessCacheEntry; value nil is
// the Node `false` negative cache.
type groupUsageAccessCacheEntry struct {
	value          *GroupUsageAccessMetadata
	revalidateAtMs int64
}

// openAIAccountsCacheEntry mirrors OpenAIAccountsCacheEntry.
type openAIAccountsCacheEntry struct {
	accounts       []OpenAIAccountSecret
	revalidateAtMs int64
	// credentialVersions 是条目构建时的账户凭据版本快照（accountID -> version）。
	// nil 表示版本未知（未配置 reader 或读取失败），该条目退化为 60s 窗口。
	credentialVersions map[string]int64
}

// responseInspectionPolicyCacheEntry mirrors ResponseInspectionPolicyCacheEntry.
type responseInspectionPolicyCacheEntry struct {
	policies       []ResponseInspectionPolicySummary
	revalidateAtMs int64
}

// New builds the service and subscribes the invalidation handlers to the bus
// (Node registerGatewayRuntimeCacheInvalidator /
// registerGatewayApiKeyValidationCacheInvalidator). models is required.
func New(models ReadModels, opts Options) (*Service, error) {
	if models == nil {
		return nil, errors.New("gatewayruntimecache 需要 ReadModels")
	}
	if opts.RequireShared && opts.Shared == nil {
		return nil, errors.New("cacheDriver redis 需要 Shared shared cache factory")
	}
	clock := opts.Clock
	if clock == nil {
		clock = SystemClock()
	}
	enabled := opts.Shared == nil
	updateAge := opts.UpdateAgeOnGet
	s := &Service{
		models:      models,
		opts:        opts,
		clock:       clock,
		logger:      opts.Logger,
		unionLoader: opts.Union,

		runtimeCache:  newEntryCache[string, gatewayRuntimeCacheEntry](runtimeCacheName, cacheMaxEntries, gatewayRuntimeRetainTTL, updateAge, true, clock, nil, nil),
		settingsCache: newEntryCache[string, GatewaySettings](settingsCacheName, 1, gatewaySettingsTTL, false, enabled, clock, nil, nil),
		groupCache:    newEntryCache[string, groupUsageAccessCacheEntry](groupUsageAccessCacheName, 1000, groupUsageAccessRetainTTL, false, enabled, clock, nil, nil),
		accountsCache: newEntryCache[string, openAIAccountsCacheEntry]("gateway:openai-accounts", 1000, openAIAccountsRetainTTL, false, enabled, clock, nil, nil),
		catalogCache:  newEntryCache[string, []ProviderModelCatalogItem](providerModelCatalogCacheName, 1000, providerModelCatalogTTL, false, enabled, clock, nil, nil),
		// models 单表目录活性集合缓存（供应商与上游协议面重构设计 §3/§6.1）：
		// TTL 与目录缓存同源（24h），随目录失效代数一并清除。
		modelsDirCache: newEntryCache[string, modelsDirectoryActiveSet](modelsDirectoryActiveCacheName, 1, providerModelCatalogTTL, false, enabled, clock, nil, nil),
		inspectCache:   newEntryCache[string, responseInspectionPolicyCacheEntry](responseInspectionPolicyCacheName, 100, responseInspectionPolicyRetainTTL, false, enabled, clock, nil, nil),
		// 分组模型并集缓存：本地层在 memory/redis 两种模式都启用——载荷只有模
		// 型名与有效期（无凭据），设计 §6.3 要求共享命中回填进程内、发布写入进
		// 程内与 Redis 两层。
		unionCache: newEntryCache[string, GroupModelUnionEntry](groupModelUnionCacheName, 1000, GroupModelUnionBaseTTL, false, true, clock, nil, nil),

		keysByAPIKeyID:          map[string]map[string]struct{}{},
		pendingRuntimeLoads:     map[string]*runtimeLoad{},
		pendingGroupRefreshes:   map[string]*refreshCall{},
		pendingCatalogLoads:     map[string]*catalogLoad{},
		pendingInspectRefreshes: map[string]*refreshCall{},
		pendingAccountRefreshes: map[string]*refreshCall{},
		pendingUnionLoads:       map[string]*unionLoad{},
		processStartToken:       newProcessStartToken(),
		sharedFailureLoggedAt:   map[string]time.Time{},
		lastSeenVer:             map[string]int64{},
	}
	// The identity cache dispose/onClear hooks reference s, so the cache is
	// attached after the struct literal.
	s.identityCache = newEntryCache[string, gatewayRuntimeAPIKeyIdentity](runtimeAPIKeyIdentityCacheName, cacheMaxEntries, gatewayRuntimeRetainTTL, updateAge, true, clock,
		func(cacheKey string, identity gatewayRuntimeAPIKeyIdentity) {
			s.removeGatewayRuntimeCacheIndex(identity.apiKeyID, cacheKey)
		},
		func() { s.clearGatewayRuntimeCacheIndex() })
	if opts.Shared != nil {
		s.sharedSettings = opts.Shared.Cache(settingsCacheName)
		s.sharedGroup = opts.Shared.Cache(groupUsageAccessCacheName)
		s.sharedCatalog = opts.Shared.Cache(providerModelCatalogCacheName)
		s.sharedModelsDir = opts.Shared.Cache(modelsDirectoryActiveCacheName)
		s.sharedInspection = opts.Shared.Cache(responseInspectionPolicyCacheName)
	}
	if opts.Bus != nil {
		s.stopSubs = append(s.stopSubs,
			opts.Bus.Subscribe(inval.TopicGatewayRuntime, s.handleRuntimeTopicInvalidation),
			opts.Bus.Subscribe(inval.TopicGatewayAPIKeyValidation, s.handleAPIKeyValidationTopicInvalidation),
		)
	}
	return s, nil
}

// Close unsubscribes from the invalidation bus.
func (s *Service) Close() {
	for _, stop := range s.stopSubs {
		stop()
	}
	s.stopSubs = nil
}

// handleRuntimeTopicInvalidation mirrors registerGatewayRuntimeCacheInvalidator(
// clearGatewayRuntimeCache): the topic reason drives the settings/model-catalog
// discrimination.
func (s *Service) handleRuntimeTopicInvalidation(_ string, reason string) {
	s.ClearGatewayRuntimeCache(reason)
}

// apikey validation topic reasons carry the apiKeyID suffix (K5
// BusInvalidator appends it so subscribers can scope the flush).
var apiKeyReasonPattern = regexp.MustCompile(`\s+([^\s]+)\s*$`)

// handleAPIKeyValidationTopicInvalidation mirrors
// registerGatewayApiKeyValidationCacheInvalidator: the K5 bus does not carry
// the key hashes, so the suffix token of the reason scopes the targeted
// invalidation; unparseable reasons fall back to the full clear exactly like
// the Node runtime_state path (keyHashes undefined).
func (s *Service) handleAPIKeyValidationTopicInvalidation(_ string, reason string) {
	apiKeyID := ""
	if match := apiKeyReasonPattern.FindStringSubmatch(reason); match != nil {
		apiKeyID = match[1]
	}
	s.InvalidateGatewayRuntimeCacheByAPIKeyID(apiKeyID, nil)
}

// ---------------------------------------------------------------------------
// shared helpers
// ---------------------------------------------------------------------------

func (s *Service) nowMs() int64 { return s.clock.Now().UnixMilli() }

// isEntryFresh mirrors isGatewayRuntimeCacheEntryFresh: entries without a
// revalidate stamp are always fresh.
func isEntryFresh(revalidateAtMs int64, now int64) bool {
	return revalidateAtMs == 0 || revalidateAtMs > now
}

// syncInvalidationsBestEffort mirrors syncGatewayCacheInvalidationsBestEffort:
// pull the shared topic versions, clear on change, never fail the read.
func (s *Service) syncInvalidationsBestEffort(ctx context.Context) {
	if !s.opts.SyncInvalidationsOnRead || s.opts.Bus == nil {
		return
	}
	// 2026-09-18 热路径加固：读前跨实例同步每次消耗两次 Redis GET；窗口把它
	// 合并为至多一次。本地失效不受影响（Invalidate 同步通知订阅者并在发布时
	// 采纳共享版本），只有跨实例传播观察窗口。
	if window := int64(s.opts.SyncMinIntervalMs); window > 0 {
		nowMs := s.nowMs()
		last := s.lastRuntimeSyncMs.Load()
		if diff := nowMs - last; diff >= 0 && diff < window {
			return
		}
		if !s.lastRuntimeSyncMs.CompareAndSwap(last, nowMs) {
			return
		}
	}
	bus := s.opts.Bus
	if err := bus.SyncFromShared(ctx, inval.TopicGatewayRuntime, inval.TopicGatewayAPIKeyValidation); err != nil {
		// 2026-09-28 日志治理：inval 层自身不落日志（此前注释所称"上游已
		// 记录"不成立），跨实例失效同步失败在此 30s 节流告警；本调用位于
		// 缓存读前热路径。缓存读不受影响，本地与共享层照常可用直至有界
		// retention 过期。
		s.logSharedFailure("gateway_runtime_cache_invalidation_sync_failed", err)
		return
	}
	for _, topic := range []string{inval.TopicGatewayRuntime, inval.TopicGatewayAPIKeyValidation} {
		version := bus.Version(topic)
		s.lastSeenMu.Lock()
		previous, seen := s.lastSeenVer[topic]
		s.lastSeenVer[topic] = version
		s.lastSeenMu.Unlock()
		if seen && previous != version {
			s.ClearGatewayRuntimeCache("")
		}
	}
}

// syncInvalidationsForRuntime mirrors the forced
// syncGatewayCacheInvalidationsFromRuntimeState({force: true}) before the
// runtime read: a fresh hot key must observe cross-instance invalidation.
func (s *Service) syncInvalidationsForRuntime(ctx context.Context) {
	s.syncInvalidationsBestEffort(ctx)
}

// logSharedFailure mirrors logGatewaySharedCacheFailure: one warn per event
// per 30s window.
func (s *Service) logSharedFailure(event string, err error) {
	if s.logger == nil {
		return
	}
	now := s.clock.Now()
	s.sharedFailureMu.Lock()
	last, ok := s.sharedFailureLoggedAt[event]
	if ok && now.Sub(last) < sharedCacheFailureLogInterval {
		s.sharedFailureMu.Unlock()
		return
	}
	s.sharedFailureLoggedAt[event] = now
	s.sharedFailureMu.Unlock()
	s.logger.Warn(event, map[string]any{"err": err.Error()}, "")
}

// gatewayCacheKey mirrors gatewayCacheKey.
func gatewayCacheKey(groupID, systemAccountID string) string {
	return groupID + ":" + systemAccountID
}

// gatewayOpenAIAccountsCacheKey mirrors gatewayOpenAIAccountsCacheKey.
func gatewayOpenAIAccountsCacheKey(groupID, systemAccountID, requestedModel, requestedEndpointFamily string) string {
	modelKey := normalizeProviderModelRouteKey(requestedModel)
	if modelKey == "" {
		return gatewayCacheKey(groupID, systemAccountID)
	}
	family := requestedEndpointFamily
	if family == "" {
		family = "any"
	}
	return gatewayCacheKey(groupID, systemAccountID) + ":model:" + modelKey + ":endpoint:" + family
}

// responseInspectionPolicyCacheKey mirrors responseInspectionPolicyCacheKey.
func responseInspectionPolicyCacheKey(protocolCode, providerCode string) string {
	return protocolCode + ":" + providerCode
}

// providerModelCatalogCacheKeyVersion 是目录缓存条目的结构性版本。缓存值按
// ProviderModelCatalogItem JSON 直接透传；新增字段（2026-11-19 统一媒体计价
// 的 mediaPricing/hasMediaPricing/mediaPricingInvalid）后，旧二进制写入的
// 24h 条目解码会把这些字段静默留空，导致新二进制的统一媒体价在 TTL 内不可见。
// 2026-11-20 百炼目录校准新增 paraformer-v2、隐藏 qwen3-asr-flash，目录行集
// 变化同样会被 TTL 内旧条目遮蔽，故升 v3；personal 目录退役后缓存键不再携带
// 属主维度，升 v4 使旧 owner 分键条目与新全局键互不命中，旧键由 TTL 自然
// 回收；缓存失效按桶名 Clear，新旧键都会被清理。
const providerModelCatalogCacheKeyVersion = "v4"

// providerModelCatalogCacheKey mirrors the Node catalog cache key join.
func providerModelCatalogCacheKey(input ModelCatalogListOptions) string {
	inactive := "active"
	if input.IncludeInactive {
		inactive = "inactive"
	}
	unpriced := "priced"
	if input.IncludeUnpriced {
		unpriced = "unpriced"
	}
	parts := []string{providerModelCatalogCacheKeyVersion, input.ProviderCode, inactive, unpriced}
	if input.IncludeInvalidMediaPricing {
		parts = append(parts, "invalid-media-pricing")
	}
	if input.AllVendors {
		parts = append(parts, "all-vendors")
	}
	return strings.Join(parts, ":")
}

// normalizeProviderModelRouteKey mirrors normalizeProviderModelRouteKey.
func normalizeProviderModelRouteKey(model string) string {
	return strings.TrimSpace(model)
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// ---------------------------------------------------------------------------
// rfc3339 + ttl helpers (shared/rfc3339.ts ports)
// ---------------------------------------------------------------------------

var rfc3339InstantPattern = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$`)

// rfc3339Millis mirrors rfc3339InstantMilliseconds: offset required, no bare
// datetimes. ok=false marks the malformed input Node throws on.
func rfc3339Millis(value string) (int64, bool) {
	text := strings.TrimSpace(value)
	if !rfc3339InstantPattern.MatchString(text) {
		return 0, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return 0, false
	}
	return parsed.UnixMilli(), true
}

// ttlBoundedByIsoExpiries mirrors ttlBoundedByIsoExpiries.
func ttlBoundedByIsoExpiries(baseTTL time.Duration, expiresAtValues []string, now int64) (time.Duration, error) {
	ttl := baseTTL
	for _, expiresAt := range expiresAtValues {
		expiresAtMs, ok := rfc3339Millis(expiresAt)
		if !ok {
			return 0, errors.New("缓存 expiresAt 必须是带 Z 或数值 offset 的 RFC3339 时间：" + expiresAt)
		}
		if delta := (expiresAtMs - now) * int64(time.Millisecond); delta < int64(ttl) {
			ttl = time.Duration(delta)
		}
	}
	if ttl < time.Millisecond {
		return time.Millisecond, nil
	}
	return ttl, nil
}

// isoTimeExpired mirrors isoTimeExpired.
func isoTimeExpired(value string, now int64) (bool, error) {
	if value == "" {
		return false, nil
	}
	expiresAtMs, ok := rfc3339Millis(value)
	if !ok {
		return false, errors.New("网关运行态过期时间必须是带 Z 或数值 offset 的 RFC3339 时间：" + value)
	}
	return expiresAtMs <= now, nil
}

// runtimeCacheExpiryCandidates mirrors runtimeCacheExpiryCandidates.
func runtimeCacheExpiryCandidates(runtime GatewayRuntime) []string {
	candidates := []string{}
	if runtime.APIKey != nil && runtime.APIKey.ExpiresAt != nil {
		candidates = append(candidates, *runtime.APIKey.ExpiresAt)
	}
	if runtime.GroupAccess != nil && runtime.GroupAccess.GroupAuthorizationExpiresAt != nil {
		candidates = append(candidates, *runtime.GroupAccess.GroupAuthorizationExpiresAt)
	}
	for i := range runtime.Accounts {
		account := &runtime.Accounts[i]
		for _, value := range []*string{account.AccountExpiresAt, account.ExpiresAt, account.AccountAuthorizationExpiresAt, account.GroupAuthorizationExpiresAt} {
			if value != nil {
				candidates = append(candidates, *value)
			}
		}
	}
	return candidates
}

// gatewayRuntimeCacheTTL mirrors gatewayRuntimeCacheTtlMs.
func gatewayRuntimeCacheTTL(runtime GatewayRuntime, now int64) (time.Duration, error) {
	ttl := gatewayRuntimeTTL
	for _, expiresAt := range runtimeCacheExpiryCandidates(runtime) {
		expiresAtMs, ok := rfc3339Millis(expiresAt)
		if !ok {
			return 0, errors.New("网关运行态 expiresAt 必须是带 Z 或数值 offset 的 RFC3339 时间：" + expiresAt)
		}
		if delta := (expiresAtMs - now) * int64(time.Millisecond); delta < int64(ttl) {
			ttl = time.Duration(delta)
		}
	}
	if ttl < time.Millisecond {
		return time.Millisecond, nil
	}
	return ttl, nil
}

// groupUsageAccessCacheTTL mirrors groupUsageAccessCacheTtlMs.
func groupUsageAccessCacheTTL(value GroupUsageAccessMetadata, now int64) (time.Duration, error) {
	values := []string{}
	if value.GroupAuthorizationExpiresAt != nil {
		values = append(values, *value.GroupAuthorizationExpiresAt)
	}
	return ttlBoundedByIsoExpiries(groupUsageAccessTTL, values, now)
}

// openAIAccountsCacheTTL mirrors openAIAccountsCacheTtlMs.
func openAIAccountsCacheTTL(accounts []OpenAIAccountSecret, now int64) (time.Duration, error) {
	values := []string{}
	for i := range accounts {
		account := &accounts[i]
		for _, value := range []*string{account.AccountExpiresAt, account.ExpiresAt, account.AccountAuthorizationExpiresAt, account.GroupAuthorizationExpiresAt} {
			if value != nil {
				values = append(values, *value)
			}
		}
	}
	return ttlBoundedByIsoExpiries(openAIAccountsTTL, values, now)
}

// ---------------------------------------------------------------------------
// usability checks (throw on malformed instants like the Node service)
// ---------------------------------------------------------------------------

// ErrAPIKeyOutsideSchedule 表示 API Key 自身有效（status=active、未过期），但
// 当前不在时间计划允许的时段内（api_keys.availability_schedule_gate = 0，
// 《时间计划闸门与账户状态解耦设计》§5.2）。鉴权层据此返回 401
// api_key_outside_schedule（「API Key 当前不在可用时段」），与「API Key 无效」
// 区分开，避免把时段限制误导成密钥失效。
var ErrAPIKeyOutsideSchedule = errors.New("API Key 当前不在可用时段")

// isGatewayAPIKeyRuntimeUsableAt mirrors isGatewayApiKeyRuntimeUsableAt.
// 时间计划闸门：status=active 且 gate=0 视为当前不在可用时段，返回区分哨兵
// 错误（err != nil 时 usable 为 false）；gate NULL/1 正常放行。
func isGatewayAPIKeyRuntimeUsableAt(apiKey *GatewayAPIKeyRow, now int64) (bool, error) {
	if apiKey == nil {
		return false, nil
	}
	if apiKey.Status != "active" {
		return false, nil
	}
	if apiKey.AvailabilityScheduleGate != nil && *apiKey.AvailabilityScheduleGate == 0 {
		return false, ErrAPIKeyOutsideSchedule
	}
	expiresAt := ""
	if apiKey.ExpiresAt != nil {
		expiresAt = *apiKey.ExpiresAt
	}
	return notExpired(expiresAt, now)
}

// isGroupUsageAccessRuntimeUsableAt mirrors isGroupUsageAccessRuntimeUsableAt.
func isGroupUsageAccessRuntimeUsableAt(groupAccess *GroupUsageAccessMetadata, now int64) (bool, error) {
	if groupAccess == nil {
		return false, nil
	}
	expiresAt := ""
	if groupAccess.GroupAuthorizationExpiresAt != nil {
		expiresAt = *groupAccess.GroupAuthorizationExpiresAt
	}
	return notExpired(expiresAt, now)
}

// isOpenAIAccountRuntimeUsableAt mirrors isOpenAIAccountRuntimeUsableAt.
func isOpenAIAccountRuntimeUsableAt(account *OpenAIAccountSecret, now int64) (bool, error) {
	if account.Status != AccountStatusActive {
		return false, nil
	}
	for _, value := range []*string{account.AccountExpiresAt, account.ExpiresAt, account.AccountAuthorizationExpiresAt, account.GroupAuthorizationExpiresAt} {
		text := ""
		if value != nil {
			text = *value
		}
		usable, err := notExpired(text, now)
		if err != nil {
			return false, err
		}
		if !usable {
			return false, nil
		}
	}
	return true, nil
}

func notExpired(value string, now int64) (bool, error) {
	expired, err := isoTimeExpired(value, now)
	if err != nil {
		return false, err
	}
	return !expired, nil
}
