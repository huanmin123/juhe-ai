package accounts

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	capabilitydomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-platform/vendorinfer"
)

// List sort fields mirror AccountListSortField (account-list-options.ts).
const (
	defaultAccountListPageSize = 50
	maxAccountListPageSize     = 200
	maxAccountOptionPageSize   = 50
	defaultListWindowRowsTotal = 1000
	maxAccountListIDs          = 200
	maxAccountOptionIDs        = 50
	maxAccountListTagFilters   = 100
	// CacheMinSampleInputTokens（缓存率感知调度与用量缓存率展示设计.md 第 10 节）：
	// 今日有效分母（按协议族归一后的 input/read/write）低于该值视为无有效缓存
	// 样本，cacheReadRate 恒 null。
	CacheMinSampleInputTokens = 100_000
)

// ListSort / ListOptions 下沉中立层 accountscore（accountstransfer 的
// 导出分页端口复用同一契约），门面保留别名，list 查询面零改动.
type (
	// ListSort mirrors accountscore.ListSort.
	ListSort = accountscore.ListSort
	// ListOptions mirrors accountscore.ListOptions.
	ListOptions = accountscore.ListOptions
)

// accountListSortFields mirrors the allowed sort field set（accountscore 承载，
// 门面别名保持 routes/list 引用旧名）.
var accountListSortFields = accountscore.AccountListSortFields

// NormalizedListOptions mirrors NormalizedAccountListOptions.
type NormalizedListOptions struct {
	Sorts    []ListSort
	IDs      []string
	Page     int
	PageSize int
	Keyword  string
	// ExactName 是内部精确名称过滤（重名判定），与 Keyword 的包含匹配无关。
	ExactName string
	// ModelPrefix 是「模型系列」前缀过滤（账户列表模型系列筛选与 vendor_code
	// 退役设计 §3.1，替代退役的 ProviderCode 等值筛选）：空 / all = 不过滤。
	ModelPrefix               string
	ProviderProtocolProfileID string
	GroupID                   string
	TagIDs                    []string
	Status                    string
	Schedulable               string
	Domain                    string
	FamilyID                  string
	IncludeFamilyMembers      bool
	FlatFamilyView            bool
}

// normalizeListOptions mirrors normalizeAccountListOptions: deduplicated sort
// fields with priority (default asc) pinned first and the optional status sort
// second, clamped paging, trimmed filters.
func normalizeListOptions(options ListOptions) NormalizedListOptions {
	seen := map[string]bool{}
	inputSorts := []ListSort{}
	for _, sort := range options.Sorts {
		if !accountListSortFields[sort.Field] || (sort.Order != "asc" && sort.Order != "desc") {
			continue
		}
		if seen[sort.Field] {
			continue
		}
		seen[sort.Field] = true
		inputSorts = append(inputSorts, sort)
	}
	prioritySort := ListSort{Field: "priority", Order: "asc"}
	for _, sort := range inputSorts {
		if sort.Field == "priority" {
			prioritySort = sort
			break
		}
	}
	var statusSort *ListSort
	for index := range inputSorts {
		if inputSorts[index].Field == "status" {
			statusSort = &inputSorts[index]
			break
		}
	}
	sorts := []ListSort{prioritySort}
	if statusSort != nil {
		sorts = append(sorts, *statusSort)
	}
	for _, sort := range inputSorts {
		if sort.Field != "priority" && sort.Field != "status" {
			sorts = append(sorts, sort)
		}
	}
	pageSize := defaultAccountListPageSize
	if options.PageSize > 0 {
		pageSize = minInt(maxAccountListPageSize, maxInt(1, options.PageSize))
	}
	page := 1
	if options.Page > 0 {
		pageCap := maxInt(1, (defaultListWindowRowsTotal-1)/pageSize)
		page = minInt(pageCap, maxInt(1, options.Page))
	}
	schedulable := options.Schedulable
	// 2026-11-07 裁决（设计 §5.4 修正）：非时间段不设独立筛选值，out_of_window
	// 退役归一为 all；可调度筛选（enabled）包含时段外（gate=0）行。
	if schedulable != "enabled" && schedulable != "disabled" && schedulable != "cooling" {
		schedulable = "all"
	}
	// domain 过滤（M1 读通道）：路由面已对非法值 400，这里兜底为不过滤（与
	// schedulable 的静默归一同一防线语义，store 查询永不消费越界值）。
	domain := options.Domain
	if _, ok := accountscore.NormalizeAccountCapabilityDomain(domain); !ok || domain == "all" {
		domain = ""
	} else {
		domain = strings.TrimSpace(domain)
	}
	return NormalizedListOptions{
		Sorts: sorts, IDs: normalizeTextList(options.IDs, maxAccountListIDs),
		Page: page, PageSize: pageSize,
		Keyword:                   strings.TrimSpace(options.Keyword),
		ExactName:                 strings.TrimSpace(options.ExactName),
		ModelPrefix:               strings.TrimSpace(options.ModelPrefix),
		ProviderProtocolProfileID: strings.TrimSpace(options.ProviderProtocolProfileID),
		GroupID:                   strings.TrimSpace(options.GroupID),
		TagIDs:                    normalizeTextList(options.TagIDs, maxAccountListTagFilters),
		Status:                    strings.TrimSpace(options.Status),
		Schedulable:               schedulable,
		Domain:                    domain,
		FamilyID:                  strings.TrimSpace(options.FamilyID),
		IncludeFamilyMembers:      options.IncludeFamilyMembers,
		FlatFamilyView:            options.FlatFamilyView,
	}
}

// TagSummary mirrors AccountTagSummary (id/name only on list items).
type TagSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AccountFamilyStatusCounts 是父行子账户基础状态计数（父子账户设计 §6.1）。
type AccountFamilyStatusCounts struct {
	Active               int `json:"active"`
	ScheduleOutOfWindow  int `json:"scheduleOutOfWindow"`
	PendingTest          int `json:"pendingTest"`
	Disabled             int `json:"disabled"`
	Error                int `json:"error"`
	TemporaryUnavailable int `json:"temporaryUnavailable"`
}

// Permissions mirrors AccountListPermissions (ownerPermissions()).
// canReturnAuthorization 已随 revision 33 归还退役删除。
type Permissions struct {
	CanUse             bool `json:"canUse"`
	CanEdit            bool `json:"canEdit"`
	CanDelete          bool `json:"canDelete"`
	CanAuthorize       bool `json:"canAuthorize"`
	CanViewCredentials bool `json:"canViewCredentials"`
	CanLock            bool `json:"canLock"`
}

func ownerPermissions() Permissions {
	return Permissions{CanUse: true, CanEdit: true, CanDelete: true, CanAuthorize: true, CanViewCredentials: true, CanLock: true}
}

// EffectiveAvailability mirrors AccountEffectiveAvailability.
type EffectiveAvailability struct {
	Available    bool    `json:"available"`
	Status       string  `json:"status"`
	Label        string  `json:"label"`
	Color        string  `json:"color"`
	BlockerScope *string `json:"blockerScope,omitempty"`
	Reason       *string `json:"reason,omitempty"`
	RetryAt      *string `json:"retryAt,omitempty"`
}

// UsageSummary mirrors AccountListUsageSummary（累计 usage 的三字段投影）；
// the populated variant is owned by the J5 stats slice, so the slice renders
// the shared zero value. 累计对象固定三字段（设计 9.1）：今日扩展字段禁止
// 泄漏进累计 DTO，hydrateListUsage 把共享读口结果映射回本结构时丢弃。
type UsageSummary struct {
	RequestCount int     `json:"requestCount"`
	TotalTokens  int     `json:"totalTokens"`
	TotalCost    float64 `json:"totalCost"`
}

func emptyUsageSummary() UsageSummary { return UsageSummary{} }

// TodayUsageSummary mirrors the extended "用量(日)" projection（设计 9.1）：
// 三字段基础形状 + inputTokens / cacheReadTokens / cacheReadRate。
// CacheReadRate 刻意不带 omitempty：nil 序列化为 null 表示无有效缓存样本
// （有效分母未达样本门 CacheMinSampleInputTokens；已含缓存口径下
// cache_read > input 的异常行）。有效分母按协议族归一（T364）。
type TodayUsageSummary struct {
	RequestCount    int     `json:"requestCount"`
	TotalTokens     int     `json:"totalTokens"`
	TotalCost       float64 `json:"totalCost"`
	InputTokens     int     `json:"inputTokens"`
	CacheReadTokens int     `json:"cacheReadTokens"`
	// CacheWriteTokens 只服务分母计算（Anthropic 原生 Messages），不进入
	// 列表 DTO：json:"-" 保持既有 API 形状不变。
	CacheWriteTokens int      `json:"-"`
	CacheReadRate    *float64 `json:"cacheReadRate"`
}

func emptyTodayUsageSummary() TodayUsageSummary { return TodayUsageSummary{} }

// LockStatePublic mirrors the lock fields joined onto list items; the fields
// stay omitted when the account has no lock row (Node only assigns them from
// the lock-state map).
type LockStatePublic struct {
	LockState                *string `json:"lockState,omitempty"`
	LockDeathTimeoutSeconds  *int    `json:"lockDeathTimeoutSeconds,omitempty"`
	LockRetryIntervalSeconds *int    `json:"lockRetryIntervalSeconds,omitempty"`
}

// ListItem mirrors the hydrated AccountListItem the management list returns
// (owner mode). 运行态 overlay（runtimeAvailability / circuitSummary /
// apiKeyRuntime，缺陷修复批次一）由 hydrateRuntimeOverlay 按注入的运行态端口
// 叠加：无运行态事实、端口 nil 或读失败时字段缺席（前端按 undefined 回退
// 基线展示，与 Node "stay omitted" 语义一致）；effectiveAvailability 的
// api_key_pool/runtime 分支随 overlay 同步重算（applyRuntimeOverlayAvailability）。
// balanceSnapshot 属余额伴随切片（hydrateBalanceSnapshots 叠加）。
// CurrentConcurrency is the exception: the gateway process-local live counter
// is hydrated at list time (Node standalone semantics — the list request reads
// the runtime tracker, not a stats column), always rendered as a number (0
// when the port is nil or the account is missing from the read).
type ListItem struct {
	ID string `json:"id"`
	// RowType 区分主列表行类型：account（普通/授权账户）或 family（父容器）。
	RowType string `json:"rowType,omitempty"`
	// FamilyID/APIKeyPreview 只在子账户成员端点返回：成员页用 Key 掩码替代名称。
	FamilyID      *string `json:"familyId,omitempty"`
	APIKeyPreview string  `json:"apiKeyPreview,omitempty"`
	// 父行聚合字段（rowType=family）：成员数、有效可调度数、状态计数、族档位、
	// 族级锁死。普通账户不输出。
	MemberCount            *int                       `json:"memberCount,omitempty"`
	AvailableCount         *int                       `json:"availableCount,omitempty"`
	StatusCounts           *AccountFamilyStatusCounts `json:"statusCounts,omitempty"`
	FamilyTier             *int                       `json:"familyTier,omitempty"`
	FamilyLockEnabled      *bool                      `json:"familyLockEnabled,omitempty"`
	ConfigRevision         int64                      `json:"configRevision"`
	SystemAccountID        *string                    `json:"systemAccountId,omitempty"`
	SystemAccountName      *string                    `json:"systemAccountName,omitempty"`
	OwnerSystemAccountID   string                     `json:"ownerSystemAccountId"`
	OwnerSystemAccountName *string                    `json:"ownerSystemAccountName,omitempty"`
	// DriverCode 是连接驱动身份投影（账户列表模型系列筛选与 vendor_code 退役
	// 设计 §4.1，替代退役的 providerCode 供应商字段）：值 = accounts 表
	// connection_driver_code（授权实例行经来源回退），仅供功能内部派生。
	DriverCode                string  `json:"driverCode"`
	ProviderProtocolProfileID string  `json:"providerProtocolProfileId"`
	ProtocolCode              string  `json:"protocolCode"`
	ProtocolVersion           string  `json:"protocolVersion"`
	Name                      string  `json:"name"`
	Notes                     *string `json:"notes,omitempty"`
	ProtocolFamily            string  `json:"protocolFamily"`
	// ProtocolFace 是账户协议（revision 41 起全表非空）：chat 域 = 所选协议面
	// （chat_completions / responses / messages / generate_content），五域 = 域名；
	// 授权实例行继承来源账户。只读投影。
	ProtocolFace string `json:"protocolFace"`
	// Protocols 是支持协议集合（2026-12-02 去供应商化读面契约）：由账户全部
	// 启用连接的 account_endpoint_modes 并集反向投影为 4 个 chat 协议面，固定
	// 顺序 chat_completions → responses → messages → generate_content；五域
	// 返回 [域名]。列表/详情/编辑详情同源。
	Protocols []string `json:"protocols"`
	// TestProtocol 是测试协议（= accounts.protocol_face）：chat 域驱动检查模型、
	// 健康检查与人工测试；五域 = 域名。旧字段 protocolFace 保留兼容，值相同。
	TestProtocol string `json:"testProtocol"`
	// CapabilityDomain 回显 accounts.capability_domain（AI 账户能力域拆分
	// M1 读通道）：域创建时确定、不可更改（D3），授权实例域恒等于源域，读
	// 自身行列即可。
	CapabilityDomain string `json:"capabilityDomain"`
	// TestKind 是服务端权威的手工测试方式（model / connection），与
	// test-options 的 ManualTestKind 同源：有效连接（health_check_connection_id
	// 指向的 enabled 连接优先，否则 enabled 按 id ASC 首个）的
	// account_endpoint_modes 为空时回落健康检查形态标量；媒体域恒 connection，
	// 空集同样回退 connection。恒有值，前端不自行推导。
	TestKind           string `json:"testKind"`
	Status             string `json:"status"`
	ConcurrencyLimit   int    `json:"concurrencyLimit"`
	CurrentConcurrency int    `json:"currentConcurrency"`
	// 每分钟请求上限三字段（AI账户每分钟请求上限设计 §6.1）：RPMLimit 是配置值
	// （授权实例行取来源账户值，与 ConcurrencyLimit 同规则）；RPMCurrent /
	// RPMResetAt 由 hydrateCurrentConcurrency 按运行态端口叠加（ResetAt 为当前
	// 窗口结束时刻 RFC3339，未配置/缺读时省略）。
	RPMLimit                 int          `json:"rpmLimit"`
	RPMCurrent               int          `json:"rpmCurrent"`
	RPMResetAt               *string      `json:"rpmResetAt,omitempty"`
	Priority                 int          `json:"priority"`
	SuperPriorityEnabled     bool         `json:"superPriorityEnabled"`
	FallbackEnabled          bool         `json:"fallbackEnabled"`
	ClientCompatibility      string       `json:"clientCompatibility"`
	Tags                     []TagSummary `json:"tags"`
	HealthCheckModel         string       `json:"healthCheckModel"`
	HealthCheckEndpointMode  string       `json:"healthCheckEndpointMode"`
	ProxyProfileID           *string      `json:"proxyProfileId,omitempty"`
	ProxyProfileName         *string      `json:"proxyProfileName,omitempty"`
	ProxyProfileType         *string      `json:"proxyProfileType,omitempty"`
	ProxyProfileEnabled      *bool        `json:"proxyProfileEnabled,omitempty"`
	ProxyProfileUnavailable  *bool        `json:"proxyProfileUnavailable,omitempty"`
	ProxyProfileErrorMessage *string      `json:"proxyProfileErrorMessage,omitempty"`
	// 代理池绑定呈现（代理池设计 §8.5）：proxyTargetType 是判别字段（"profile"
	// = 配置的直接代理 / "pool" = 配置的代理池；无代理缺席）。池绑定时
	// proxyProfileId 保持 null，配置绑定在 proxyPool*，有效成员（粘性租约）
	// 在 proxyMemberProfile*；proxyPoolAssignableMemberCount 供前端区分
	// 「待分配 / 待切换 / 无可用成员」。字段名 proxyProfileUnavailable 沿用
	// 历史兼容（池绑定下语义扩展为「有效代理目标不可用」）。
	ProxyTargetType                *string               `json:"proxyTargetType,omitempty"`
	ProxyPoolID                    *string               `json:"proxyPoolId,omitempty"`
	ProxyPoolName                  *string               `json:"proxyPoolName,omitempty"`
	ProxyPoolEnabled               *bool                 `json:"proxyPoolEnabled,omitempty"`
	ProxyMemberProfileID           *string               `json:"proxyMemberProfileId,omitempty"`
	ProxyMemberProfileName         *string               `json:"proxyMemberProfileName,omitempty"`
	ProxyMemberProfileType         *string               `json:"proxyMemberProfileType,omitempty"`
	ProxyMemberProfileEnabled      *bool                 `json:"proxyMemberProfileEnabled,omitempty"`
	ProxyPoolAssignableMemberCount *int                  `json:"proxyPoolAssignableMemberCount,omitempty"`
	Schedulable                    bool                  `json:"schedulable"`
	AvailabilitySchedule           *AvailabilitySchedule `json:"availabilitySchedule,omitempty"`
	// AvailabilityScheduleGate 是 accounts.availability_schedule_gate 派生列
	// （《时间计划闸门与账户状态解耦设计》§3.1/§5.4）：NULL = 无计划（恒开）/
	// 1 = 时段内 / 0 = 时段外。前端以 status=active && gate=0 展示「非时间段」。
	AvailabilityScheduleGate *int    `json:"availabilityScheduleGate,omitempty"`
	AccountExpiresAt         *string `json:"accountExpiresAt,omitempty"`
	CooldownUntil            *string `json:"cooldownUntil,omitempty"`
	// availabilityScheduleNextCheckAt 是 availability_schedule_next_check_at 列
	// 的读取投影：只供 effectiveAvailability 的「非时间段」retryAt（设计 §5.4），
	// 不对外输出。
	availabilityScheduleNextCheckAt      string
	LastErrorCode                        *string               `json:"lastErrorCode,omitempty"`
	LastErrorMessage                     *string               `json:"lastErrorMessage,omitempty"`
	LastErrorTraceID                     *string               `json:"lastErrorTraceId,omitempty"`
	LastUsedAt                           *string               `json:"lastUsedAt,omitempty"`
	EffectiveAvailability                EffectiveAvailability `json:"effectiveAvailability"`
	TodayUsage                           TodayUsageSummary     `json:"todayUsage"`
	Usage                                UsageSummary          `json:"usage"`
	AccessType                           string                `json:"accessType"`
	AccountAuthorizationID               *string               `json:"accountAuthorizationId,omitempty"`
	AuthorizationInstanceSourceAccountID *string               `json:"authorizationInstanceSourceAccountId,omitempty"`
	// Authorization projection trio mirrors AccountSummary.authorization*
	// (account-summary.repository.ts:1608-1610): the per-account active
	// authorization counts from the authz stats loader (Node
	// loadResourceAuthorizationStatsByResourceIds), zeroed on authorized
	// views. authorizationUsageAvailable additionally requires the viewer to
	// manage the resource owner.
	AuthorizationUsageAvailable bool        `json:"authorizationUsageAvailable"`
	AuthorizationCount          int         `json:"authorizationCount"`
	AuthorizationTeamCount      int         `json:"authorizationTeamCount"`
	BoundGroupID                *string     `json:"boundGroupId,omitempty"`
	BoundGroupName              *string     `json:"boundGroupName,omitempty"`
	GroupBindStatus             *string     `json:"groupBindStatus,omitempty"`
	BindingSystemAccountID      *string     `json:"bindingSystemAccountId,omitempty"`
	Permissions                 Permissions `json:"permissions"`
	// 余额三字段对齐 Node account-status-snapshot.service.ts:256-265 的列表
	// 投影：owner 行才输出（authorized 行省略）；balanceQueryEnabled 仅在
	// true 时输出（Node `balanceQueryEnabled || undefined`），owner 行 false
	// 同样省略；balanceQueryNextRefreshAt 是 owner 行的列值原样投影（可空
	// 省略）；balanceSnapshot 由 hydrateBalanceSnapshots 叠加（启用且快照与
	// 当前配置匹配才带，形状剥 keyBalances）。
	BalanceQueryEnabled       *bool                         `json:"balanceQueryEnabled,omitempty"`
	BalanceQueryNextRefreshAt *string                       `json:"balanceQueryNextRefreshAt,omitempty"`
	BalanceSnapshot           *AccountBalanceSnapshotPublic `json:"balanceSnapshot,omitempty"`
	// 运行态 overlay 字段（缺陷修复批次一，hydrateRuntimeOverlay 叠加）：
	// 全部 omitempty——无运行态事实/端口 nil/读失败时字段缺席；circuitSummary
	// 的 status=normal 时同样缺席（前端过滤 normal）。runtimeAvailability 刻意
	// 不发 probePresentation 键（前端零消费，批次一/二纪律保持）；探针 tooltip
	// 的 lastObservation/traceId 由 availabilityPresentation.probe 承载（批次二
	// hydrateAvailabilityPresentation 合成，来源=accounts 健康列）；第三批把同
	// 一 overlay 带到 /my-accounts PG 投影。apiKeyRuntime 字段已随多 key 机制
	// 退役删除。
	RuntimeAvailability *AccountRuntimeAvailabilityPublic `json:"runtimeAvailability,omitempty"`
	CircuitSummary      *AccountCircuitSummaryPublic      `json:"circuitSummary,omitempty"`
	// AvailabilityPresentation（BUG-0278 批次二）：状态→(status,label,action)
	// 映射 + 可选 reason/statusBoundary/probe，形状对齐前端
	// AccountAvailabilityPresentation（accounts.ts:213-223）。由
	// hydrateAvailabilityPresentation 在全部 hydrate 之后按行合成（输入=行健康
	// 列 + 最终 effectiveAvailability 状态），恒产出；管理面/用户面共用
	// ListPage，同构生效。
	AvailabilityPresentation *AccountAvailabilityPresentation `json:"availabilityPresentation,omitempty"`
	// 特供快速恢复（AI账户特供快速恢复通道设计 §8.2/§9）：行属性标记（授权
	// 实例行取自身行值，来源特供不传染）+ 归属名下"已超限"展示位（归属上限
	// COALESCE(limit,3) < 归属名下当前特供计数，上限下调不回溯时对管理员与
	// 归属人都可见）。两字段恒输出，非 omitempty。
	ExpeditedRecoveryEnabled bool `json:"expeditedRecoveryEnabled"`
	ExpeditedOverLimit       bool `json:"expeditedOverLimit"`
	// 后台自动探测总开关（总开关设计 §9）：前端「手动」标记依据；授权实例行
	// 跟随来源账户值。恒输出。
	BackgroundProbeEnabled bool `json:"backgroundProbeEnabled"`
	LockStatePublic
}

// ListPageResult mirrors AccountManagementListResult.
type ListPageResult struct {
	Items       []ListItem `json:"items"`
	Total       int        `json:"total"`
	HasMore     bool       `json:"hasMore"`
	Page        int        `json:"page"`
	PageSize    int        `json:"pageSize"`
	GeneratedAt string     `json:"generatedAt"`
}

// AccountConcurrencyReader is the runtime concurrency read port behind the
// list currentConcurrency overlay: the gateway process-local tracker (Node
// standalone semantics — the list request reads the live counter at response
// time). Nil keeps every row at 0. LoadCurrentRPMByID 是同一 tracker 的每分钟
// 请求计数读口（AI账户每分钟请求上限设计 §6.1）：键与并发读口相同语义由调用方
// 决定（授权实例行的 RPM 键是来源账户 ID）。
type AccountConcurrencyReader interface {
	LoadCurrentConcurrencyByID(ctx context.Context, accountIDs []string) (map[string]int, error)
	LoadCurrentRPMByID(ctx context.Context, accountIDs []string) (map[string]AccountRPMState, error)
}

// SetConcurrencyReader wires the runtime concurrency read port
// post-construction (the gateway composition builds the process-local tracker
// after this store; setter parity with the sibling ports). A nil reader keeps
// the zero value.
func (s *Store) SetConcurrencyReader(reader AccountConcurrencyReader) {
	s.concurrencyReader = reader
}

// hydrateCurrentConcurrency overlays the gateway process-local live counters
// onto the list rows (Node listAccountManagementItems read-time concurrency).
// A read failure degrades to 0 for every row and never fails the page — but
// logs a warn once instead of vanishing silently. Missing ids read as 0.
// 同一端口叠加 RPM 运行态（设计 §6.1）：并发读键恒为行 ID（历史口径不变），
// RPM 读键对授权实例行取来源账户 ID（实例与来源共享同一计数），其余行取行
// ID；RPM 读失败同样降级（Used 0、ResetAt 省略）并 warn 一次。
func (s *Store) hydrateCurrentConcurrency(ctx context.Context, items []ListItem) {
	if len(items) == 0 || s.concurrencyReader == nil {
		return
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	currents, err := s.concurrencyReader.LoadCurrentConcurrencyByID(ctx, ids)
	if err != nil {
		slog.Warn("账户运行时并发 hydrate 失败，列表回退 0",
			"event", "account_runtime_concurrency_hydrate_failed",
			"error", err)
		return
	}
	for index := range items {
		items[index].CurrentConcurrency = currents[items[index].ID]
	}
	// RPM overlay：授权实例行按来源账户键读，非授权行按行 ID。键去重保持一次
	// 批量读；读失败按 0 降级并保留一次 warn（与并发 overlay 同降级语义）。
	rpmKeys := make([]string, 0, len(items))
	seen := map[string]bool{}
	rpmKeyByRow := make([]string, len(items))
	for index, item := range items {
		key := item.ID
		if item.AuthorizationInstanceSourceAccountID != nil && *item.AuthorizationInstanceSourceAccountID != "" {
			key = *item.AuthorizationInstanceSourceAccountID
		}
		rpmKeyByRow[index] = key
		if !seen[key] {
			seen[key] = true
			rpmKeys = append(rpmKeys, key)
		}
	}
	rpmStates, err := s.concurrencyReader.LoadCurrentRPMByID(ctx, rpmKeys)
	if err != nil {
		slog.Warn("账户运行时 RPM hydrate 失败，列表回退 0",
			"event", "account_runtime_rpm_hydrate_failed",
			"error", err)
		return
	}
	for index := range items {
		state := rpmStates[rpmKeyByRow[index]]
		items[index].RPMCurrent = state.Used
		// 窗口结束时刻与是否已有派发无关：配置了 RPM 的账户在 Used=0 时也应
		// 返回重置时刻，前端 tooltip 才能给出真实倒计时而不是「约 0 秒」。
		if state.ResetAtMs > 0 {
			resetAt := time.UnixMilli(state.ResetAtMs).UTC().Format(time.RFC3339)
			items[index].RPMResetAt = &resetAt
		}
	}
}

// hydrateBalanceSnapshots overlays the relay_balance stats snapshots onto the
// list rows（对齐 Node account-status-snapshot.service.ts:172 + :256-265）：
// 仅 owner 视图且 balanceQueryEnabled 的行按本页 id 批量读
// juhe_stats.account_usage_snapshots kind='relay_balance'（900 分块），
// balanceSnapshot 只在快照与当前配置匹配（configRevision 相等 +
// nextRefreshAt/next_refresh_after 毫秒相等或双空，Node
// accountBalanceSnapshotMatchesConfiguration 语义）时写入，形状剥
// keyBalances。stats 读失败降级为不带 balanceSnapshot、不失败页面（与
// hydrateCurrentConcurrency 的降级先例一致），warn 留痕。
func (s *Store) hydrateBalanceSnapshots(ctx context.Context, items []ListItem) {
	if len(items) == 0 {
		return
	}
	ids := make([]string, 0, len(items))
	eligible := map[string]bool{}
	for _, item := range items {
		if item.AccessType == "authorized" || item.BalanceQueryEnabled == nil || !*item.BalanceQueryEnabled {
			continue
		}
		eligible[item.ID] = true
		ids = append(ids, item.ID)
	}
	if len(ids) == 0 {
		return
	}
	records, err := s.loadRelayBalanceSnapshotRecords(ctx, ids)
	if err != nil {
		slog.Warn("账户余额快照 hydrate 失败，列表回退无余额快照",
			"event", "account_balance_snapshot_hydrate_failed",
			"error", err)
		return
	}
	// BUG-0286：显示匹配判据改为余额输入身份摘要（provider/凭据指纹/适配器
	// 配置）——原 config_revision + next_refresh_at 双相等会被任何非余额编辑
	// 与每个刷新周期边界的投影滞后打断，造成「待查询」长时间驻留。
	digests, err := s.balanceService().LoadBalanceInputDigests(ctx, ids)
	if err != nil {
		slog.Warn("账户余额输入摘要现算失败，列表回退无余额快照",
			"event", "account_balance_input_digest_failed",
			"error", err)
		return
	}
	for index := range items {
		item := &items[index]
		if !eligible[item.ID] {
			continue
		}
		record := records[item.ID]
		if !balanceSnapshotMatchesConfiguration(record, digests[item.ID]) {
			continue
		}
		item.BalanceSnapshot = balanceSnapshotPublicFromSnapshot(record.Snapshot)
	}
}

// hydrateExpeditedOverLimit overlays the per-owner expedited "已超限" display
// bit（设计 §8.2/§9）：归属上限 COALESCE(expedited_account_limit, 3) 小于归属
// 名下当前特供计数（软删不计、不过滤 status）时为 true——管理员下调上限造成
// 的存量超限对管理员与归属人都可见，不静默。计数一条按 system_account_id
// GROUP BY 的聚合 + 上限映射，经 expeditedOwnerUsage 批量完成。
func (s *Store) hydrateExpeditedOverLimit(ctx context.Context, items []ListItem) error {
	if len(items) == 0 {
		return nil
	}
	ownerIDs := []string{}
	seen := map[string]bool{}
	for _, item := range items {
		if item.OwnerSystemAccountID == "" || seen[item.OwnerSystemAccountID] {
			continue
		}
		seen[item.OwnerSystemAccountID] = true
		ownerIDs = append(ownerIDs, item.OwnerSystemAccountID)
	}
	counts, limits, err := s.expeditedOwnerUsage(ctx, s.db, ownerIDs)
	if err != nil {
		return err
	}
	for index := range items {
		limit, ok := limits[items[index].OwnerSystemAccountID]
		if !ok {
			limit = defaultExpeditedAccountLimit
		}
		items[index].ExpeditedOverLimit = counts[items[index].OwnerSystemAccountID] > limit
	}
	return nil
}

// listRow is the shared scan target for the management list rows.
type listRow struct {
	id                        string
	configRevision            int64
	systemAccountID           string
	systemAccountName         sql.NullString
	driverCode                string
	providerProtocolProfileID string
	protocolCode              string
	protocolVersion           string
	name                      string
	notes                     sql.NullString
	capabilityDomain          string
	protocolFace              string
	status                    string
	concurrencyLimit          int
	rpmLimit                  int
	priority                  int
	superPriorityEnabled      int
	fallbackEnabled           int
	clientCompatibility       string
	schedulable               int
	availabilityScheduleJSON  sql.NullString
	availabilityScheduleGate  sql.NullInt64
	availabilityScheduleNext  sql.NullString
	accountExpiresAt          sql.NullString
	cooldownUntil             sql.NullString
	lastErrorCode             sql.NullString
	lastErrorMessage          sql.NullString
	lastErrorTraceID          sql.NullString
	lastUsedAt                sql.NullString
	// BUG-0278 批次二扩列（同表加法扩选，不动既有列）：availabilityPresentation
	// 合成的行内健康输入（jobs listavailability_rows.go 持久列镜像的 gateway
	// 窄投影）。cooldown_retest_last_* 当前只被未移植的 jobs sourceProbePayload
	// 分支消费，随行载入保持列镜像完整（list_availability_presentation.go 文件
	// 头差异说明）。
	lastHealthCheckAt            sql.NullString
	nextHealthCheckAt            sql.NullString
	lastHealthCheckStatusCode    sql.NullInt64
	lastHealthCheckErrorCode     sql.NullString
	lastHealthCheckErrorMessage  sql.NullString
	lastHealthCheckTraceID       sql.NullString
	cooldownRetestLastAt         sql.NullString
	cooldownRetestLastStatusCode sql.NullInt64
	healthCheckModel             string
	healthCheckEndpointMode      string
	// endpointModesRaw 是有效连接的 account_endpoint_modes 集合的逗号拼接
	// （SQL array_to_string：pgx database/sql 不把 text[] 扫进 []string）。
	// endpointModes 是 scan 后拆分的最终集合。资源账户按
	// COALESCE(source_accounts.id, accounts.id) 取；连接按
	// COALESCE(source_accounts.health_check_connection_id,
	// accounts.health_check_connection_id) 指向的 enabled 连接优先，否则
	// enabled 按 id ASC 首个。未配置连接/形态的老数据为空集。
	endpointModesRaw sql.NullString
	endpointModes    []string
	proxyProfileID   sql.NullString
	proxyProfileName sql.NullString
	proxyProfileType sql.NullString
	// proxy_profiles.enabled 在 PostgreSQL 为 boolean，扫描目标用 NullBool
	// 对齐驱动类型。
	proxyProfileEnabled    sql.NullBool
	proxyPoolID            sql.NullString
	proxyPoolName          sql.NullString
	proxyPoolEnabled       sql.NullBool
	sourceProxyPoolID      sql.NullString
	sourceProxyPoolName    sql.NullString
	sourceProxyPoolEnabled sql.NullBool
	// 代理池租约成员行（§8.5）：租约键 = source account（授权实例）或账户
	// 自身；成员可用性 = member.enabled && profile.enabled && 健康非 dead
	// 且 pool_health_failure_streak < 3。
	leasePoolID               sql.NullString
	leaseProfileID            sql.NullString
	leaseMemberEnabled        sql.NullBool
	leaseMemberName           sql.NullString
	leaseMemberType           sql.NullString
	leaseMemberProfileEnabled sql.NullBool
	leaseMemberPoolHealth     sql.NullString
	// 有效池的可分配成员数（§8.5）：member.enabled && proxy.enabled 且健康
	// 非 dead 的成员计数；无有效池时为 0/NULL。
	effectivePoolID           sql.NullString
	poolAssignableMemberCount sql.NullInt64
	bindingSystemAccountID    sql.NullString
	boundGroupID              sql.NullString
	boundGroupName            sql.NullString
	// M10 authorized-instance projection columns: the runtime authorization
	// stamp plus the source account's live values and the bound group's local
	// scheduling overrides (Node account-management-list.repository.ts:290-322,
	// :428-434). All nullable: owner rows and missing joins leave them NULL.
	authorizationID                     sql.NullString
	sourceAccountID                     sql.NullString
	authorizationEffectiveSourceType    sql.NullString
	sourceDriverCode                    sql.NullString
	sourceProviderProtocolProfileID     sql.NullString
	sourceProtocolCode                  sql.NullString
	sourceProtocolVersion               sql.NullString
	sourceProxyProfileID                sql.NullString
	sourceConcurrencyLimit              sql.NullInt64
	sourceRPMLimit                      sql.NullInt64
	sourceClientCompatibility           sql.NullString
	resolvedSourceProxyProfileID        sql.NullString
	sourceProxyProfileName              sql.NullString
	sourceProxyProfileType              sql.NullString
	sourceProxyProfileEnabled           sql.NullBool
	boundGroupLocalPriority             sql.NullInt64
	boundGroupLocalSuperPriorityEnabled sql.NullInt64
	boundGroupLocalFallbackEnabled      sql.NullInt64
	// 余额列表投影列（account-status-snapshot 列表叠加）：enabled 恒有值
	// （0/1），next_refresh_at 可空。
	balanceQueryEnabled       int
	balanceQueryNextRefreshAt sql.NullString
	// 特供快速恢复行值（设计 §8.2）：授权实例行同样取自身行值。
	expeditedRecoveryEnabled int
	// 后台自动探测总开关行值（总开关设计 §9「手动」标记）：授权实例行经
	// source 投影读来源值（实例跟随来源账户）。
	backgroundProbeEnabled       int
	sourceBackgroundProbeEnabled sql.NullInt64
	// currentHealthCheckPreset 是档案身份投影 T254 的派生输入：有效来源账户的
	// 健康检查连接 preset，scanListRow 再经 registry 转成 profile ID。
	currentHealthCheckPreset string
}

func listItemColumns(alias string) []string {
	if alias == "" {
		alias = "accounts"
	}
	return []string{
		alias + ".id",
		alias + ".config_revision",
		alias + ".system_account_id",
		"COALESCE(system_accounts_ref.display_name, system_accounts_ref.username, " + alias + ".system_account_id) AS system_account_name",
		// 连接驱动身份（账户列表模型系列筛选与 vendor_code 退役设计 §4.1）：
		// accounts.vendor_code 列已删除，driverCode 投影读 connection_driver_code
		// （registry 注册驱动恒非空），值与原 vendor_code 恒等。
		"COALESCE(" + alias + ".connection_driver_code, '') AS driver_code",
		"'' AS provider_protocol_profile_id",
		// revision 38（设计 §9.11）：protocol 两列退役，由连接 registry surface
		// 派生（实例投影到来源账户连接）。
		accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL(alias)) + " AS protocol_code",
		accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL(alias)) + " AS protocol_version",
		alias + ".name",
		alias + ".notes",
		// capability_domain（AI 账户能力域拆分 M1 读通道）：列 NOT NULL
		// DEFAULT 'chat'，直接读列回显（授权实例域恒等于源域，D3 继承由
		// 写路径保证，读侧不做 source 替换）。
		alias + ".capability_domain",
		// 协议（revision 41 起全表非空）：实例行自身列在创建/迁移时已继承来源，
		// 直接读列；COALESCE 只为让原始夹具行（裸插入无协议）投影空串而不是
		// 扫描报错，生产行恒非空。
		"COALESCE(" + alias + ".protocol_face, '')",
		alias + ".status",
		alias + ".concurrency_limit",
		alias + ".rpm_limit",
		alias + ".priority",
		alias + ".super_priority_enabled",
		alias + ".fallback_enabled",
		// client_compatibility 列已随设计 §9.11 退役：投影空串，显示值由
		// normalizeOpenAIAccountClientCompatibility 按 vendor/type/protocol 派生。
		"'' AS client_compatibility",
		alias + ".schedulable",
		alias + ".availability_schedule_json",
		alias + ".availability_schedule_gate",
		alias + ".availability_schedule_next_check_at",
		alias + ".account_expires_at",
		alias + ".cooldown_until",
		alias + ".last_error_code",
		alias + ".last_error_message",
		alias + ".last_error_trace_id",
		alias + ".last_used_at",
		// BUG-0278 批次二同表加法扩列（列名以
		// maintenance/internal/schema/pg_schema_business_tables.go:648-665 为准）。
		alias + ".last_health_check_at",
		alias + ".next_health_check_at",
		alias + ".last_health_check_status_code",
		alias + ".last_health_check_error_code",
		alias + ".last_health_check_error_message",
		alias + ".last_health_check_trace_id",
		alias + ".cooldown_retest_last_at",
		alias + ".cooldown_retest_last_status_code",
		// 检查模型是支持项引用（自定义模型与模型映射设计 §5.4）：名字经支持项
		// JOIN 反解（NULL 引用投影空串；列别名保持 health_check_model 的列表
		// 展示契约不变。授权实例检查模型引用恒 NULL，COALESCE 落空串）。
		"COALESCE((SELECT check_model.upstream_model FROM " + accountscore.SQLTable("account_supported_models") + " check_model " +
			"WHERE check_model.account_id = " + alias + ".id " +
			"AND check_model.id = " + alias + ".health_check_supported_model_id), '') AS health_check_model",
		alias + ".health_check_endpoint_mode",
		alias + ".proxy_profile_id",
		"proxy_profiles.name AS proxy_profile_name",
		"proxy_profiles.type AS proxy_profile_type",
		"proxy_profiles.enabled AS proxy_profile_enabled",
		// 代理池绑定呈现（代理池设计 §8.5）：配置池行（自身 + source）、租约
		// 成员行与有效池可分配成员数。
		alias + ".proxy_pool_id",
		"account_pools.name AS proxy_pool_name",
		"account_pools.enabled AS proxy_pool_enabled",
		"source_accounts.proxy_pool_id AS source_proxy_pool_id",
		"source_proxy_pools.name AS source_proxy_pool_name",
		"source_proxy_pools.enabled AS source_proxy_pool_enabled",
		"account_leases.pool_id AS lease_pool_id",
		"account_leases.proxy_profile_id AS lease_profile_id",
		"lease_members.enabled AS lease_member_enabled",
		"lease_profiles.name AS lease_member_name",
		"lease_profiles.type AS lease_member_type",
		"lease_profiles.enabled AS lease_member_profile_enabled",
		"COALESCE(lease_profiles.pool_health_status, 'unknown') AS lease_member_pool_health",
		"pool_member_counts.effective_pool_id AS effective_proxy_pool_id",
		"pool_member_counts.assignable_member_count AS proxy_pool_assignable_member_count",
		"group_bindings.system_account_id AS binding_system_account_id",
		"group_bindings.group_id AS bound_group_id",
		"bound_groups.name AS bound_group_name",
		// M10 authorized-instance projection: the instance stamp plus the
		// source account's live values and the bound group's local scheduling
		// overrides (Node account-management-list.repository.ts:290-322,
		// :428-434). Owner rows keep the frozen instance columns because every
		// source_* column is NULL when the instance stamp is NULL.
		alias + ".authorization_instance_authorization_id AS authorization_id",
		alias + ".authorization_instance_source_account_id AS authorization_instance_source_account_id",
		"authorizations.effective_source_type AS authorization_effective_source_type",
		// 来源账户连接驱动身份回退投影（vendor_code 退役设计 §4.1）：回退语义
		// 保持（source 非空才优先），仅换列换名——值与原 vendor_code 恒等。
		"COALESCE(source_accounts.connection_driver_code, '') AS source_driver_code",
		"'' AS source_provider_protocol_profile_id",
		// revision 38（T246 夹具清扫验证发现）：派生投影自带无行兜底
		// 'openai'/'v1'，直连账户（LEFT JOIN source_accounts 为 NULL）会被误兜成
		// openai 族，覆盖消费侧「source 非空才优先」的回退语义（列表协议身份
		// 把 gemini 等账户误标 openai）；source 行缺席时保持 NULL，与
		// source_driver_code 等普通列同形状。
		"CASE WHEN source_accounts.id IS NULL THEN NULL ELSE " + accountidentity.ProtocolCodeSQL("source_accounts.id") + " END AS source_protocol_code",
		"CASE WHEN source_accounts.id IS NULL THEN NULL ELSE " + accountidentity.ProtocolVersionSQL("source_accounts.id") + " END AS source_protocol_version",
		"source_accounts.proxy_profile_id AS source_proxy_profile_id",
		"source_accounts.concurrency_limit AS source_concurrency_limit",
		// 每分钟请求上限来源投影（AI账户每分钟请求上限设计 §6.1）：授权实例行的
		// 配置值取来源账户（与 source_concurrency_limit 同规则）。
		"source_accounts.rpm_limit AS source_rpm_limit",
		// client_compatibility 列已退役（设计 §9.11）：来源投影 NULL，显示值
		// 由 normalizeOpenAIAccountClientCompatibility 按来源 vendor/type 派生。
		"NULL AS source_client_compatibility",
		"source_proxy_profiles.id AS resolved_source_proxy_profile_id",
		"source_proxy_profiles.name AS source_proxy_profile_name",
		"source_proxy_profiles.type AS source_proxy_profile_type",
		"source_proxy_profiles.enabled AS source_proxy_profile_enabled",
		"group_bindings.local_priority AS bound_group_local_priority",
		"group_bindings.local_super_priority_enabled AS bound_group_local_super_priority_enabled",
		"group_bindings.local_fallback_enabled AS bound_group_local_fallback_enabled",
		// 余额列表投影列（对齐 Node account-management-list.repository.ts:262-263
		// 的 balance_query_enabled / balance_query_next_refresh_at 选取）。
		alias + ".balance_query_enabled",
		alias + ".balance_query_next_refresh_at",
		// 后台自动探测总开关行值（总开关设计 §9）。
		alias + ".background_probe_enabled",
		// 特供快速恢复行值（设计 §8.2）。
		alias + ".expedited_recovery_enabled",
		// 授权实例行的来源开关值（实例跟随来源账户，总开关设计 §2）。
		"source_accounts.background_probe_enabled AS source_background_probe_enabled",
		// 有效连接形态（列表 testKind 的服务端权威来源）：资源账户取
		// COALESCE(source_accounts.id, accounts.id)；连接取
		// health_check_connection_id 指向的 enabled 连接优先，否则 enabled 按
		// id ASC 首个（与 jobs accounthealth / secret 端点模式投影同一口径）。
		// 恒返回逗号拼接文本（无连接/无形态为空串），扫描目标 sql.NullString
		// 后由 scanListRow 拆分（array_to_string 保留 array_agg 的排序）。
		`(SELECT COALESCE(array_to_string(array_agg(m.endpoint_mode ORDER BY m.endpoint_mode), ','), '')
			FROM ` + accountscore.SQLTable("account_endpoint_modes") + ` m
			WHERE m.connection_id = (
				SELECT c.id FROM ` + accountscore.SQLTable("account_connections") + ` c
				WHERE c.enabled = 1 AND c.account_id = COALESCE(source_accounts.id, ` + alias + `.id)
				ORDER BY (c.id = COALESCE(source_accounts.health_check_connection_id, ` + alias + `.health_check_connection_id)) DESC, c.id ASC
				LIMIT 1)) AS endpoint_modes`,
		// 档案身份投影（T254）：列表行不持久化 profile ID，由有效来源账户的
		// 健康检查连接 preset 经 registry 派生；授权实例跟随来源账户。
		`COALESCE((SELECT profile_connection.connection_preset_code
			FROM ` + accountscore.SQLTable("account_connections") + ` profile_connection
			WHERE profile_connection.id = COALESCE(source_accounts.health_check_connection_id, ` + alias + `.health_check_connection_id)), '') AS current_health_check_preset`,
	}
}

// listJoins renders the management-list joins: ranked group bindings,
// bound group name, system account names, the proxy profile display row and
// the stamped instance's runtime authorization row (Node
// account-management-list.repository.ts:324-325 — both dialects share the plain
// LEFT JOIN and the `authorizations` alias). The source trio mirrors Node
// :326-328 plus the COALESCE display join :451-454 split into dedicated
// `source_proxy_profiles` aliases so owner rows keep the instance-frozen display
// values. Every join is LEFT and keyed on a unique column, so pagination's
// pageSize+1 probe cannot fan out.
//
// 2026-12-02 去供应商化：账户列表不再返回供应商展示名（providerName /
// source_provider_name），vendor 维表 JOIN 一并删除；2026-12-08 vendor_code
// 列退役后行身份键读 connection_driver_code 投影为 driverCode（连接驱动身份，
// 账户列表模型系列筛选与 vendor_code 退役设计 §4.1）。
func (s *Store) listJoins() (cte, joins string) {
	joins = ` LEFT JOIN LATERAL (
			SELECT group_accounts.system_account_id, group_accounts.group_id,
				group_accounts.account_authorization_id, group_accounts.local_priority,
				group_accounts.local_super_priority_enabled, group_accounts.local_fallback_enabled
			FROM ` + s.table("group_accounts") + ` group_accounts
			WHERE group_accounts.account_id = accounts.id
				AND group_accounts.system_account_id = accounts.system_account_id
				AND group_accounts.enabled = 1
			ORDER BY group_accounts.updated_at DESC, group_accounts.group_id ASC, group_accounts.account_id ASC
			LIMIT 1
		) group_bindings ON true`
	joins += ` LEFT JOIN ` + s.table("groups") + ` bound_groups ON bound_groups.id = group_bindings.group_id
		LEFT JOIN ` + s.table("system_accounts") + ` system_accounts_ref
			ON system_accounts_ref.id = accounts.system_account_id
		LEFT JOIN ` + s.table("proxy_profiles") + ` proxy_profiles
			ON proxy_profiles.id = accounts.proxy_profile_id
		LEFT JOIN ` + s.table("resource_authorizations") + ` authorizations
			ON authorizations.id = accounts.authorization_instance_authorization_id
		LEFT JOIN ` + s.table("accounts") + ` source_accounts
			ON source_accounts.id = accounts.authorization_instance_source_account_id
			AND source_accounts.deleted_at IS NULL
		LEFT JOIN ` + s.table("proxy_profiles") + ` source_proxy_profiles
			ON source_proxy_profiles.id = source_accounts.proxy_profile_id
		-- 代理池绑定呈现（代理池设计 §8.5）：配置池行（自身 + source）、粘性
		-- 租约（租约键 = source account 或账户自身，§5.2）及其成员/档案行、
		-- 有效池可分配成员数。每个 JOIN 均按唯一键且 LATERAL 聚合恒返回一行，
		-- 分页 pageSize+1 探针不会 fan out。
		LEFT JOIN ` + s.table("proxy_pools") + ` account_pools
			ON account_pools.id = accounts.proxy_pool_id
		LEFT JOIN ` + s.table("proxy_pools") + ` source_proxy_pools
			ON source_proxy_pools.id = source_accounts.proxy_pool_id
		LEFT JOIN ` + s.table("account_proxy_leases") + ` account_leases
			ON account_leases.account_id = COALESCE(accounts.authorization_instance_source_account_id, accounts.id)
			AND account_leases.pool_id = CASE
					WHEN accounts.authorization_instance_source_account_id IS NOT NULL
						THEN source_accounts.proxy_pool_id
					ELSE accounts.proxy_pool_id
				END
		LEFT JOIN ` + s.table("proxy_pool_members") + ` lease_members
			ON lease_members.pool_id = account_leases.pool_id
			AND lease_members.proxy_profile_id = account_leases.proxy_profile_id
		LEFT JOIN ` + s.table("proxy_profiles") + ` lease_profiles
			ON lease_profiles.id = account_leases.proxy_profile_id
			AND lease_profiles.pool_health_failure_streak < 3
		LEFT JOIN LATERAL (
			SELECT CASE
					WHEN accounts.authorization_instance_source_account_id IS NOT NULL
						THEN source_accounts.proxy_pool_id
					ELSE accounts.proxy_pool_id
				END AS effective_pool_id,
				COUNT(*) AS assignable_member_count
			FROM ` + s.table("proxy_pool_members") + ` pool_member_rows
			INNER JOIN ` + s.table("proxy_profiles") + ` pool_member_profiles
				ON pool_member_profiles.id = pool_member_rows.proxy_profile_id
			WHERE pool_member_rows.pool_id = CASE
					WHEN accounts.authorization_instance_source_account_id IS NOT NULL
						THEN source_accounts.proxy_pool_id
					ELSE accounts.proxy_pool_id
				END
				AND pool_member_rows.enabled = TRUE
				AND pool_member_profiles.enabled = TRUE
				AND COALESCE(pool_member_profiles.pool_health_status, 'unknown') <> 'dead'
				AND pool_member_profiles.pool_health_failure_streak < 3
		) pool_member_counts ON TRUE`
	return cte, joins
}

func scanListRow(scan func(...any) error) (listRow, error) {
	var row listRow
	err := scan(
		&row.id, &row.configRevision, &row.systemAccountID, &row.systemAccountName,
		&row.driverCode, &row.providerProtocolProfileID,
		&row.protocolCode, &row.protocolVersion, &row.name, &row.notes,
		&row.capabilityDomain, &row.protocolFace, &row.status, &row.concurrencyLimit, &row.rpmLimit,
		&row.priority,
		&row.superPriorityEnabled, &row.fallbackEnabled, &row.clientCompatibility,
		&row.schedulable, &row.availabilityScheduleJSON, &row.availabilityScheduleGate,
		&row.availabilityScheduleNext, &row.accountExpiresAt,
		&row.cooldownUntil, &row.lastErrorCode, &row.lastErrorMessage,
		&row.lastErrorTraceID, &row.lastUsedAt,
		&row.lastHealthCheckAt, &row.nextHealthCheckAt, &row.lastHealthCheckStatusCode,
		&row.lastHealthCheckErrorCode, &row.lastHealthCheckErrorMessage,
		&row.lastHealthCheckTraceID, &row.cooldownRetestLastAt, &row.cooldownRetestLastStatusCode,
		&row.healthCheckModel,
		&row.healthCheckEndpointMode, &row.proxyProfileID, &row.proxyProfileName,
		&row.proxyProfileType, &row.proxyProfileEnabled,
		&row.proxyPoolID, &row.proxyPoolName, &row.proxyPoolEnabled,
		&row.sourceProxyPoolID, &row.sourceProxyPoolName, &row.sourceProxyPoolEnabled,
		&row.leasePoolID, &row.leaseProfileID, &row.leaseMemberEnabled,
		&row.leaseMemberName, &row.leaseMemberType, &row.leaseMemberProfileEnabled,
		&row.leaseMemberPoolHealth,
		&row.effectivePoolID, &row.poolAssignableMemberCount,
		&row.bindingSystemAccountID, &row.boundGroupID, &row.boundGroupName,
		&row.authorizationID, &row.sourceAccountID, &row.authorizationEffectiveSourceType,
		&row.sourceDriverCode, &row.sourceProviderProtocolProfileID,
		&row.sourceProtocolCode, &row.sourceProtocolVersion,
		&row.sourceProxyProfileID, &row.sourceConcurrencyLimit, &row.sourceRPMLimit,
		&row.sourceClientCompatibility,
		&row.resolvedSourceProxyProfileID, &row.sourceProxyProfileName,
		&row.sourceProxyProfileType, &row.sourceProxyProfileEnabled,
		&row.boundGroupLocalPriority, &row.boundGroupLocalSuperPriorityEnabled,
		&row.boundGroupLocalFallbackEnabled,
		&row.balanceQueryEnabled, &row.balanceQueryNextRefreshAt,
		&row.backgroundProbeEnabled,
		&row.expeditedRecoveryEnabled,
		&row.sourceBackgroundProbeEnabled,
		&row.endpointModesRaw,
		&row.currentHealthCheckPreset,
	)
	if err != nil {
		return row, err
	}
	row.endpointModes = splitEndpointModes(row.endpointModesRaw.String)
	if profileID, ok := contracts.PresetProfileID(row.currentHealthCheckPreset); ok {
		row.providerProtocolProfileID = profileID
	}
	return row, nil
}

// splitEndpointModes 拆分 SQL array_to_string 的逗号拼接形态；空串返回 nil
// （无有效连接/连接未配形态）。
func splitEndpointModes(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	modes := make([]string, 0, len(parts))
	for _, part := range parts {
		if mode := strings.TrimSpace(part); mode != "" {
			modes = append(modes, mode)
		}
	}
	return modes
}

// accountNameLikeContainsPattern 把关键字渲染成 `ILIKE ... ESCAPE '\'` 的
// 字面包含模式：反斜杠、`%`、`_` 全部转义为字面字符，再包裹 `%...%`。
// 账户名称搜索直接读 accounts.name，不再依赖派生词项表。
func accountNameLikeContainsPattern(keyword string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(keyword) + "%"
}

// modelSeriesPrefixes 把「模型系列」筛选值归一为前缀集合（账户列表模型系列
// 筛选与 vendor_code 退役设计 §3.2）：十家厂商 code 沿 vendorinfer 静态前缀表
// 展开为该厂商全部前缀（任一命中即匹配，如 volcengine → doubao/seedance/
// seedream/volc）；展开为空（generic / 未知值）或自由输入一律按单个字面前缀
// 处理。匹配大小写不敏感（LOWER 双侧，与 vendorinfer resolve 口径一致）。
func modelSeriesPrefixes(prefix string) []string {
	if expanded := vendorinfer.VendorPrefixes(prefix); len(expanded) > 0 {
		return expanded
	}
	return []string{prefix}
}

// modelSeriesFilter 渲染「模型系列」前缀匹配 EXISTS 谓词（设计 §3.3），
// listFilters 与 ListOptionSummaries 共用同一形态：exact 支持项按模型名前缀
// 命中；prefix 支持项按模式体（去尾 *）前缀命中——仅当 P 是模式体前缀才算，
// 模式体是 P 的真前缀不算（账户只承诺支持 B 系，不承诺 P 系）。多前缀展开
// 臂间 OR；LEN(P) 在 Go 侧按字符数计算后作绑定参数下推；刻意不用 LIKE
// （%/_ 不得获得通配语义）。无支持模型账户天然不命中任何前缀。表引用沿
// s.table("account_supported_models") 惯例，主表别名固定 accounts（两面同型）。
func (s *Store) modelSeriesFilter(prefix string, args *[]any) string {
	arms := make([]string, 0, 2)
	for _, item := range modelSeriesPrefixes(prefix) {
		// 绑定参数与占位符一一对应：每前缀块 4 个参数（exact 臂 lenP/P +
		// prefix 臂 lenP/P），长度按字符数计算、值两侧 lower。
		length := utf8.RuneCountInString(item)
		lowered := strings.ToLower(item)
		*args = append(*args, length, lowered, length, lowered)
		arms = append(arms, `EXISTS (
			SELECT 1 FROM `+s.table("account_supported_models")+` m
			WHERE m.account_id = accounts.id
				AND (
					SUBSTR(LOWER(m.upstream_model), 1, ?) = LOWER(?)
					OR (m.match_mode = 'prefix'
						AND SUBSTR(SUBSTR(LOWER(m.upstream_model), 1, LENGTH(m.upstream_model) - 1), 1, ?) = LOWER(?))
				))`)
	}
	return "(" + strings.Join(arms, " OR ") + ")"
}

// listFilters mirrors accountManagementListFilters (owner mode: the source
// account COALESCE pair collapses to the plain column). authorized carries
// the M10 authorized instance account ids: they pass the owner scope filter
// through an id IN clause (access_type='authorized' rows).
func (s *Store) listFilters(options NormalizedListOptions, scoped, now string, authorized map[string]bool, args *[]any) string {
	clauses := []string{"accounts.deleted_at IS NULL"}
	// 子账户只通过族成员端点读取：主列表/options/授权/批量等枚举面默认排除；
	// 成员端点显式带 FamilyID 时只取该族成员（父子账户设计 §6.1/§10.1）。
	if options.FamilyID != "" {
		clauses = append(clauses, "accounts.family_id = ?")
		*args = append(*args, options.FamilyID)
	} else if !options.IncludeFamilyMembers && !options.FlatFamilyView {
		clauses = append(clauses, "accounts.family_id IS NULL")
	}
	// Node account-management-list.repository.ts:331-334: revoke and return
	// only flip the runtime authorization row status, so the stamped instance
	// is hidden through this unconditional status guard (admin and self alike;
	// the status set is literal in Node, no bind params).
	clauses = append(clauses,
		"(accounts.authorization_instance_authorization_id IS NULL OR authorizations.status IN ('active', 'paused', 'expired'))")
	if scoped != "" {
		if ids := authorizedIDList(authorized); len(ids) > 0 {
			clauses = append(clauses, "(accounts.system_account_id = ? OR accounts.id IN ("+placeholders(len(ids))+"))")
			*args = append(*args, scoped)
			*args = append(*args, anySlice(ids)...)
		} else {
			clauses = append(clauses, "accounts.system_account_id = ?")
			*args = append(*args, scoped)
		}
	}
	if len(options.IDs) > 0 {
		clauses = append(clauses, "accounts.id IN ("+placeholders(len(options.IDs))+")")
		*args = append(*args, anySlice(options.IDs)...)
	}
	// 名称包含匹配直读 accounts.name（账户名称搜索去索引化）：pg_trgm GIN
	// 索引 idx_accounts_name_c_trgm_lookup 支撑；`C` collation 让匹配与索引
	// 同形，ILIKE 提供 ASCII 大小写不敏感语义。
	if keyword := strings.TrimSpace(options.Keyword); keyword != "" {
		clauses = append(clauses, `accounts.name COLLATE "C" ILIKE ? ESCAPE '\'`)
		*args = append(*args, accountNameLikeContainsPattern(keyword))
	}
	// 精确名称过滤（内部重名判定）：与 Keyword 的包含匹配独立，避免宽候选
	// 集在分页窗口内漏掉精确同名行。
	if exactName := strings.TrimSpace(options.ExactName); exactName != "" {
		clauses = append(clauses, "accounts.name = ?")
		*args = append(*args, exactName)
	}
	if options.ModelPrefix != "" && options.ModelPrefix != "all" {
		// 模型系列前缀过滤（设计 §3.3）：支持模型前缀命中，替代退役的供应商
		// 等值筛选；谓词由 modelSeriesFilter 渲染（与 options 面同型）。
		clauses = append(clauses, s.modelSeriesFilter(options.ModelPrefix, args))
	}
	if options.ProviderProtocolProfileID != "" && options.ProviderProtocolProfileID != "all" {
		// 协议档案读面恒由健康检查连接的 preset 按 registry 唯一映射反解：
		// 筛选同源按 preset 命中，未知档案不匹配任何行。
		if preset, ok := contracts.PresetForProfileID(options.ProviderProtocolProfileID); ok {
			clauses = append(clauses, `EXISTS (
				SELECT 1 FROM `+s.table("account_connections")+` profile_connections
				WHERE profile_connections.id = accounts.health_check_connection_id
					AND profile_connections.connection_preset_code = ?)`)
			*args = append(*args, preset)
		} else {
			clauses = append(clauses, "1 = 0")
		}
	}
	if options.GroupID != "" {
		clauses = append(clauses, "group_bindings.group_id = ?")
		*args = append(*args, options.GroupID)
	}
	if len(options.TagIDs) > 0 {
		clauses = append(clauses, `EXISTS (
			SELECT 1
			FROM `+s.table("account_tag_bindings")+` tag_filter
			WHERE tag_filter.account_id = accounts.id
				AND tag_filter.system_account_id = accounts.system_account_id
				AND tag_filter.tag_id IN (`+placeholders(len(options.TagIDs))+`))`)
		*args = append(*args, anySlice(options.TagIDs)...)
	}
	// domain 过滤（M1 读通道）：normalizeListOptions 已把非法值归一为空串。
	if options.Domain != "" {
		clauses = append(clauses, "accounts.capability_domain = ?")
		*args = append(*args, options.Domain)
	}
	effective := ownerEffectiveStatusSQL("accounts", sqlQuoteISO(now))
	statuses := expandScheduleOutOfWindowStatuses(accountStatusFilterValues(options.Status))
	if len(statuses) > 0 {
		clauses = append(clauses, effective+" IN ("+placeholders(len(statuses))+")")
		*args = append(*args, anySlice(statuses)...)
	}
	switch options.Schedulable {
	case "enabled":
		// 2026-11-07 裁决（设计 §5.4 修正）：可调度包含时段外（gate=0），
		// 子状态由列表「非时间段」徽章表达。时段外行在生效状态中派生为
		// schedule_out_of_window（正常状态子集，与 active 同档），必须与
		// active 一并纳入；accounts.schedulable = 1 维持人工禁调度行不入选
		// （gate=0 优先于 schedulable 派生，与 owner options 完整条件同口径）。
		clauses = append(clauses, effective+" IN ('active', 'schedule_out_of_window')",
			"accounts.schedulable = 1")
	case "disabled":
		// 「停用 / 不可调度」不再命中非时间段（active + gate=0 已由 effective
		// 状态独立表达）。
		clauses = append(clauses, effective+" NOT IN ('active', 'rate_limited', 'temporary_unavailable')",
			"NOT (accounts.status = 'active' AND accounts.availability_schedule_gate = 0)")
	case "cooling":
		clauses = append(clauses, effective+" IN ('rate_limited', 'temporary_unavailable')")
	}
	return " WHERE " + strings.Join(clauses, " AND ")
}

// listOrderClause mirrors accountManagementListOrderClause +
// accountManagementSortColumn (owner mode).
func (s *Store) listOrderClause(options NormalizedListOptions) string {
	now := sqlQuoteISO(isoMillis(s.now()))
	parts := []string{}
	for _, sort := range options.Sorts {
		direction := "ASC"
		if sort.Order == "desc" {
			direction = "DESC"
		}
		column := listSortColumn(sort.Field, now)
		if sort.Field == "lastUsedAt" {
			parts = append(parts, "CASE WHEN "+column+" IS NULL THEN 1 ELSE 0 END ASC", column+" "+direction)
			continue
		}
		parts = append(parts, column+" "+direction)
	}
	return " ORDER BY " + strings.Join(append(parts, "accounts.created_at ASC", "accounts.id ASC"), ", ")
}

func listSortColumn(field, nowLiteral string) string {
	// T62 深度排查（2026-10-24）：排序键取派发生效值——有绑定行的账户按
	// local_*（链面派发的实际排序输入，自有账户由写侧镜像同步）、无绑定行按
	// accounts.*；super/fallback 与链面读取同用 OR 合并。恒用 accounts.* 会让
	// 实例行按恒 0 排序、与派发/展示不一致。
	switch field {
	case "priority":
		return "COALESCE(group_bindings.local_priority, accounts.priority)"
	case "superPriority":
		return "(CASE WHEN COALESCE(group_bindings.local_super_priority_enabled, 0) = 1 OR COALESCE(accounts.super_priority_enabled, 0) = 1 THEN 1 ELSE 0 END)"
	case "fallback":
		return "(CASE WHEN COALESCE(group_bindings.local_fallback_enabled, 0) = 1 OR COALESCE(accounts.fallback_enabled, 0) = 1 THEN 1 ELSE 0 END)"
	case "name":
		return "accounts.name"
	case "systemAccount":
		return "COALESCE(system_accounts_ref.display_name, system_accounts_ref.username, accounts.system_account_id)"
	case "concurrency":
		return "accounts.concurrency_limit"
	case "status":
		return statusRankSQL(ownerEffectiveStatusSQL("accounts", nowLiteral))
	case "accountExpiresAt":
		return "accounts.account_expires_at"
	case "lastUsedAt":
		return "accounts.last_used_at"
	default:
		return "accounts.priority"
	}
}

// ListPage mirrors listAccountManagementItemsPageAsync + the hydrate step
// (owner mode): scope + filters, pinned sort order, pageSize+1 probe, the
// paged total upper bound, tag and lock hydration. 主列表同时返回父容器行
// （rowType=family）并隐藏子账户；成员端点显式设置 FamilyID 时只返回该族
// 子账户（父子账户设计 §6.1/§6.2）。
func (s *Store) ListPage(ctx context.Context, access AccessScope, options ListOptions) (*ListPageResult, error) {
	normalized := normalizeListOptions(options)
	if normalized.FlatFamilyView {
		// 公开面一期平铺口径：只查账户行（含子账户），不返回父容器，也不
		// 进入父子混排管线（父子账户设计 §1.3/§15）。
		return s.listPageAccounts(ctx, access, options)
	}
	if normalized.FamilyID != "" {
		return s.listPageAccounts(ctx, access, options)
	}
	return s.listPageWithFamilies(ctx, access, options, normalized)
}

func (s *Store) listPageAccounts(ctx context.Context, access AccessScope, options ListOptions) (*ListPageResult, error) {
	ctx = ensureCtx(ctx)
	normalized := normalizeListOptions(options)
	scoped := access.ManageableID()
	now := isoMillis(s.now())
	authorized := s.authorizedReadableIDs(ctx, access)
	cte, joins := s.listJoins()
	args := []any{}
	where := s.listFilters(normalized, scoped, now, authorized, &args)
	order := s.listOrderClause(normalized)
	args = append(args, normalized.PageSize+1, (normalized.Page-1)*normalized.PageSize)
	rows, err := s.db.QueryContext(ctx, s.bind(cte+`SELECT `+strings.Join(listItemColumns("accounts"), ", ")+`
		FROM `+s.table("accounts")+` accounts`+joins+where+order+`
		LIMIT ? OFFSET ?`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []listRow{}
	for rows.Next() {
		row, scanErr := scanListRow(rows.Scan)
		if scanErr != nil {
			return nil, scanErr
		}
		records = append(records, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(records) > normalized.PageSize
	if hasMore {
		records = records[:normalized.PageSize]
	}
	items := make([]ListItem, 0, len(records))
	ids := make([]string, 0, len(records))
	for _, row := range records {
		item, itemErr := s.newListItem(row, access, authorized[row.id])
		if itemErr != nil {
			return nil, itemErr
		}
		items = append(items, item)
		ids = append(ids, row.id)
	}
	// 特供"已超限"展示位（设计 §8.2/§9）：按归属人上限与当前特供计数派生，
	// 对管理员与归属人都输出；读取失败随页面失败，不静默降级为 false。
	if err := s.hydrateExpeditedOverLimit(ctx, items); err != nil {
		return nil, err
	}
	if err := s.hydrateTags(ctx, items, ids); err != nil {
		return nil, err
	}
	if err := s.hydrateProtocols(ctx, items); err != nil {
		return nil, err
	}
	if err := s.hydrateLockStates(ctx, items, ids); err != nil {
		return nil, err
	}
	// 余额快照叠加（Node account-status-snapshot.service.ts 列表余额投影）：
	// owner 且启用余额查询的行读 kind='relay_balance' stats 快照；读失败
	// 降级为不带 balanceSnapshot、不阻断。
	s.hydrateBalanceSnapshots(ctx, items)
	// BUG-0175 D-126 账户面: hydrate todayUsage (daily) / usage (totals) from
	// the stats source; a nil source keeps the zero summaries.
	if err := s.hydrateListUsage(ctx, items, records); err != nil {
		return nil, err
	}
	// 授权统计投影（Node account-summary.repository.ts:1608-1610）：三字段注入，
	// nil source 保持零值降级。
	if err := s.hydrateAuthorizationStats(ctx, access, items, records); err != nil {
		return nil, err
	}
	// 运行时并发注入（Node standalone 语义：列表请求实时读进程内计数）；
	// 端口 nil 或读数缺失时保持 0，失败降级不阻断。
	s.hydrateCurrentConcurrency(ctx, items)
	// 运行态 overlay 注入（缺陷修复批次一）：runtimeAvailability /
	// circuitSummary / apiKeyRuntime + effectiveAvailability 的
	// api_key_pool/runtime 分支重算；端口 nil 或读失败逐源降级字段缺席，
	// 不阻断页面（hydrateBalanceSnapshots 同款失败语义）。
	s.hydrateRuntimeOverlay(ctx, items)
	// availabilityPresentation 合成（缺陷修复批次二）：必须在 hydrateRuntimeOverlay
	// 之后（输入含重算后的最终 effective 状态）；纯进程内合成，恒产出。
	s.hydrateAvailabilityPresentation(items, records)
	total := (normalized.Page-1)*normalized.PageSize + len(items)
	if hasMore {
		total++
	}
	return &ListPageResult{
		Items: items, Total: total, HasMore: hasMore,
		Page: normalized.Page, PageSize: normalized.PageSize,
		GeneratedAt: isoMillis(s.now()),
	}, nil
}

// placeholders renders the ?, ?, ... list for an IN clause（REFACTOR-0005
// 阶段 0 下沉 accountscore，根包保留同名转发）.
func placeholders(count int) string {
	return accountscore.Placeholders(count)
}

func anySlice(values []string) []any {
	return accountscore.AnySlice(values)
}

// listItemTestKind 按服务端权威的有效连接形态派生列表 testKind：连接形态
// 集合非空时直接用；为空（无连接/老数据未配形态）回落健康检查形态标量；
// 两者皆空为空集。媒体域恒 connection（TestKindForAccount 负责），空集同样
// 返回 connection（与 ManualTestKind 既有语义一致）。
func listItemTestKind(row listRow) string {
	modes := row.endpointModes
	if len(modes) == 0 {
		if mode := strings.TrimSpace(row.healthCheckEndpointMode); mode != "" {
			modes = []string{mode}
		}
	}
	return capabilitydomain.TestKindForAccount(row.capabilityDomain, modes)
}

// newListItem mirrors accountManagementListItemFromRow plus the hydrate
// status/schedulable/availability fields. authorized marks the M10
// authorized-instance rows: accessType flips to 'authorized' with the
// authorized permission set (use/lock, plus return for manual sources), and
// the frozen instance snapshot is replaced by the source account's live
// values and the bound group's local scheduling overrides
// (Node account-management-list.repository.ts:501-555). The instance stamp
// fields are row facts and surface for both access types; they stay omitted
// on owner rows (NULL stamp, Node :568-569). Client compatibility renders
// through the strict vendor/profile normalizer (:517-523) over the effective
// (possibly source-replaced) provider/type/protocol; a corrupt stored value
// fails the page with Node's 客户端兼容配置无效 error.
func (s *Store) newListItem(row listRow, access AccessScope, authorized bool) (ListItem, error) {
	now := s.now()
	item := ListItem{
		ID:                        row.id,
		ConfigRevision:            row.configRevision,
		OwnerSystemAccountID:      row.systemAccountID,
		DriverCode:                row.driverCode,
		ProviderProtocolProfileID: row.providerProtocolProfileID,
		ProtocolCode:              row.protocolCode,
		ProtocolVersion:           row.protocolVersion,
		Name:                      row.name,
		Notes:                     nullPtrString(row.notes),
		ProtocolFamily:            listProtocolFamily(row.currentHealthCheckPreset),
		ProtocolFace:              row.protocolFace,
		Protocols:                 []string{row.protocolFace},
		TestProtocol:              row.protocolFace,
		CapabilityDomain:          row.capabilityDomain,
		TestKind:                  listItemTestKind(row),
		Status:                    row.status,
		ConcurrencyLimit:          row.concurrencyLimit,
		RPMLimit:                  row.rpmLimit,
		Priority:                  row.priority,
		SuperPriorityEnabled:      row.superPriorityEnabled == 1,
		FallbackEnabled:           row.fallbackEnabled == 1,
		Tags:                      []TagSummary{},
		HealthCheckModel:          strings.TrimSpace(row.healthCheckModel),
		HealthCheckEndpointMode:   row.healthCheckEndpointMode,
		Schedulable:               row.schedulable == 1,
		AvailabilitySchedule:      parseScheduleOrNull(row.availabilityScheduleJSON),
		// 时间计划闸门（设计 §5.4）：NULL = 无计划 / 1 = 时段内 / 0 = 时段外。
		AvailabilityScheduleGate:        nullPtrScheduleGate(row.availabilityScheduleGate),
		AccountExpiresAt:                nullPtrString(row.accountExpiresAt),
		CooldownUntil:                   nullPtrString(row.cooldownUntil),
		LastErrorCode:                   nullPtrString(row.lastErrorCode),
		LastErrorMessage:                nullPtrString(row.lastErrorMessage),
		LastErrorTraceID:                nullPtrString(row.lastErrorTraceID),
		LastUsedAt:                      nullPtrString(row.lastUsedAt),
		AccessType:                      "owner",
		Permissions:                     ownerPermissions(),
		TodayUsage:                      emptyTodayUsageSummary(),
		Usage:                           emptyUsageSummary(),
		BackgroundProbeEnabled:          row.backgroundProbeEnabled == 1,
		availabilityScheduleNextCheckAt: row.availabilityScheduleNext.String,
	}
	if authorized {
		item.AccessType = "authorized"
		item.Permissions = authorizedPermissions()
		// 后台自动探测跟随来源账户（总开关设计 §2）：来源 join 未命中时保留
		// 实例行自身值（传播链保持两者一致）。
		if row.sourceBackgroundProbeEnabled.Valid {
			item.BackgroundProbeEnabled = row.sourceBackgroundProbeEnabled.Int64 == 1
		}
		// Node account-management-list.repository.ts:501-523: the source
		// account's live values replace the frozen instance snapshot, each
		// field falling back to the instance value when the source join misses.
		if row.sourceDriverCode.Valid && row.sourceDriverCode.String != "" {
			item.DriverCode = row.sourceDriverCode.String
		}
		if row.sourceProviderProtocolProfileID.Valid && row.sourceProviderProtocolProfileID.String != "" {
			item.ProviderProtocolProfileID = row.sourceProviderProtocolProfileID.String
		}
		if row.sourceProtocolCode.Valid && row.sourceProtocolCode.String != "" {
			item.ProtocolCode = row.sourceProtocolCode.String
		}
		if row.sourceProtocolVersion.Valid && row.sourceProtocolVersion.String != "" {
			item.ProtocolVersion = row.sourceProtocolVersion.String
		}
		if row.sourceConcurrencyLimit.Valid {
			item.ConcurrencyLimit = int(row.sourceConcurrencyLimit.Int64)
		}
		// 每分钟请求上限跟随来源账户（AI账户每分钟请求上限设计 §3/§6.1）：来源
		// join 未命中时保留实例行自身值（与 ConcurrencyLimit 同回退规则）。
		if row.sourceRPMLimit.Valid {
			item.RPMLimit = int(row.sourceRPMLimit.Int64)
		}
		// Node :547-555: the bound group's local scheduling values take over —
		// priority keeps the instance fallback while the flags render NULL as
		// false without a fallback.
		if row.boundGroupLocalPriority.Valid {
			item.Priority = int(row.boundGroupLocalPriority.Int64)
		}
		item.SuperPriorityEnabled = row.boundGroupLocalSuperPriorityEnabled.Int64 == 1
		item.FallbackEnabled = row.boundGroupLocalFallbackEnabled.Int64 == 1
	}
	// Node :517-523: client compatibility renders from the effective (possibly
	// source-replaced) provider/type/protocol with the stored value — the
	// source column when authorized (SQL NULL flattens to '', which behaves
	// identically to Node's null under the strict check), else the instance
	// column. Both access types normalize identically.
	clientValue := row.clientCompatibility
	if authorized && row.sourceClientCompatibility.Valid {
		clientValue = row.sourceClientCompatibility.String
	}
	clientCompatibility, err := normalizeOpenAIAccountClientCompatibility(
		item.DriverCode, clientValue, protocolProfileRef{
			ProviderCode:              item.DriverCode,
			ProtocolCode:              item.ProtocolCode,
			ProtocolVersion:           item.ProtocolVersion,
			ProviderProtocolProfileID: item.ProviderProtocolProfileID,
			ProtocolFace:              item.ProtocolFace,
		})
	if err != nil {
		return ListItem{}, err
	}
	item.ClientCompatibility = clientCompatibility
	item.AccountAuthorizationID = nullPtrString(row.authorizationID)
	item.AuthorizationInstanceSourceAccountID = nullPtrString(row.sourceAccountID)
	// 特供行值（设计 §8.2）：恒取本行 accounts.expedited_recovery_enabled——
	// 授权实例的特供打在实例自己的行上，来源特供不传染实例（§4 授权实例边界），
	// authorized 分支的来源替换不适用于该字段。
	item.ExpeditedRecoveryEnabled = row.expeditedRecoveryEnabled == 1
	if access.CanAccessAll() {
		id := row.systemAccountID
		item.SystemAccountID = &id
		item.SystemAccountName = nullPtrString(row.systemAccountName)
	}
	item.OwnerSystemAccountName = nullPtrString(row.systemAccountName)
	if row.boundGroupID.Valid && row.boundGroupID.String != "" {
		item.BoundGroupID = &row.boundGroupID.String
		item.BoundGroupName = nullPtrString(row.boundGroupName)
		status := groupBindStatus(row)
		item.GroupBindStatus = &status
		binding := row.bindingSystemAccountID.String
		if binding != "" {
			item.BindingSystemAccountID = &binding
		}
	}
	// 代理目标呈现（代理池设计 §8.5 + §5.2 解析顺序）：source pool > source
	// profile > 实例自身 direct profile；实例自身的池绑定不参与解析（普通账
	// 户使用自身绑定）。池绑定行 proxyProfileId 恒 null（配置绑定在 proxyPool*，
	// 有效成员在 proxyMemberProfile*）；直接代理行补 proxyTargetType="profile"；
	// 无代理行不写 targetType。
	effectivePoolID := ""
	effectivePoolName := sql.NullString{}
	effectivePoolEnabled := sql.NullBool{}
	if authorized {
		if row.sourceProxyPoolID.Valid && row.sourceProxyPoolID.String != "" {
			effectivePoolID = row.sourceProxyPoolID.String
			effectivePoolName = row.sourceProxyPoolName
			effectivePoolEnabled = row.sourceProxyPoolEnabled
		}
	} else if row.proxyPoolID.Valid && row.proxyPoolID.String != "" {
		effectivePoolID = row.proxyPoolID.String
		effectivePoolName = row.proxyPoolName
		effectivePoolEnabled = row.proxyPoolEnabled
	}
	if effectivePoolID != "" {
		targetType := "pool"
		item.ProxyTargetType = &targetType
		poolID := effectivePoolID
		item.ProxyPoolID = &poolID
		if effectivePoolName.Valid && effectivePoolName.String != "" {
			item.ProxyPoolName = &effectivePoolName.String
		}
		if effectivePoolEnabled.Valid {
			enabled := effectivePoolEnabled.Bool
			item.ProxyPoolEnabled = &enabled
		}
		assignable := int(row.poolAssignableMemberCount.Int64)
		item.ProxyPoolAssignableMemberCount = &assignable
		// 有效成员（粘性租约，§8.5）：租约必须指向当前有效池，且成员可用
		//（member.enabled && profile.enabled && 健康非 dead；NULL 按 unknown）。
		hasLease := row.leaseProfileID.Valid && row.leaseProfileID.String != ""
		memberUsable := false
		if hasLease && row.leasePoolID.Valid && row.leasePoolID.String == effectivePoolID {
			if row.leaseMemberEnabled.Valid && row.leaseMemberEnabled.Bool &&
				row.leaseMemberProfileEnabled.Valid && row.leaseMemberProfileEnabled.Bool &&
				!strings.EqualFold(strings.TrimSpace(row.leaseMemberPoolHealth.String), "dead") {
				memberUsable = true
				memberID := row.leaseProfileID.String
				item.ProxyMemberProfileID = &memberID
				item.ProxyMemberProfileName = nullPtrString(row.leaseMemberName)
				if memberType := normalizedProxyType(row.leaseMemberType); memberType != nil {
					item.ProxyMemberProfileType = memberType
				}
				memberEnabled := row.leaseMemberProfileEnabled.Bool
				item.ProxyMemberProfileEnabled = &memberEnabled
			}
		}
		// 不可用决策（§8.5）：池停用/缺失与池无可分配成员是池级不可用；有
		// 租约但成员不可用且池内仍有可分配成员是「待切换」；无租约且有可分
		// 配成员是「待分配」——两者都不标红（proxyProfileUnavailable=false）。
		poolEnabled := effectivePoolEnabled.Valid && effectivePoolEnabled.Bool
		var unavailable bool
		var message string
		switch {
		case !poolEnabled:
			unavailable = true
			message = "代理池不存在或已停用，请选择已启用的代理池"
		case assignable == 0:
			unavailable = true
			message = "代理池没有可用成员"
		case hasLease && !memberUsable:
			unavailable = true
			message = "当前代理成员不可用，将在下次请求时重新分配"
		}
		if unavailable {
			item.ProxyProfileUnavailable = &unavailable
			if access.CanAccessAll() && message != "" {
				item.ProxyProfileErrorMessage = &message
			}
		}
	} else if authorized {
		// Node :525-528 + :561-565: the authorized proxy id is source-only
		// while the display row resolves through
		// COALESCE(source_proxy_profile_id, configured_proxy_profile_id)
		// (:451-452). With no source proxy the display row falls back to the
		// configured profile and the id stays undefined.
		if row.sourceProxyProfileID.Valid && row.sourceProxyProfileID.String != "" {
			profileTargetType := "profile"
			item.ProxyTargetType = &profileTargetType
			proxyID := row.sourceProxyProfileID.String
			item.ProxyProfileID = &proxyID
			resolved := row.resolvedSourceProxyProfileID.Valid && row.resolvedSourceProxyProfileID.String != ""
			if resolved {
				item.ProxyProfileName = nullPtrString(row.sourceProxyProfileName)
				if proxyType := normalizedProxyType(row.sourceProxyProfileType); proxyType != nil {
					item.ProxyProfileType = proxyType
				}
				if row.sourceProxyProfileEnabled.Valid {
					enabled := row.sourceProxyProfileEnabled.Bool
					item.ProxyProfileEnabled = &enabled
				}
			}
			unavailable := !resolved || !row.sourceProxyProfileEnabled.Valid || !row.sourceProxyProfileEnabled.Bool
			if unavailable {
				item.ProxyProfileUnavailable = &unavailable
				if access.CanAccessAll() {
					message := "代理不存在或已停用，请选择一个已启用的代理"
					item.ProxyProfileErrorMessage = &message
				}
			}
		} else if row.proxyProfileID.Valid && row.proxyProfileID.String != "" {
			profileTargetType := "profile"
			item.ProxyTargetType = &profileTargetType
			item.ProxyProfileName = nullPtrString(row.proxyProfileName)
			if proxyType := normalizedProxyType(row.proxyProfileType); proxyType != nil {
				item.ProxyProfileType = proxyType
			}
			if row.proxyProfileEnabled.Valid {
				enabled := row.proxyProfileEnabled.Bool
				item.ProxyProfileEnabled = &enabled
			}
		}
	} else if row.proxyProfileID.Valid && row.proxyProfileID.String != "" {
		profileTargetType := "profile"
		item.ProxyTargetType = &profileTargetType
		item.ProxyProfileID = &row.proxyProfileID.String
		item.ProxyProfileName = nullPtrString(row.proxyProfileName)
		if proxyType := normalizedProxyType(row.proxyProfileType); proxyType != nil {
			item.ProxyProfileType = proxyType
		}
		enabled := row.proxyProfileEnabled.Bool && row.proxyProfileEnabled.Valid
		item.ProxyProfileEnabled = &enabled
		unavailable := !row.proxyProfileEnabled.Valid || !row.proxyProfileEnabled.Bool
		if unavailable {
			item.ProxyProfileUnavailable = &unavailable
			if access.CanAccessAll() {
				message := "代理不存在或已停用，请选择一个已启用的代理"
				item.ProxyProfileErrorMessage = &message
			}
		}
	}
	// 余额列表投影基础字段（Node account-status-snapshot.repository.ts:290-291、
	// :580-581：isAuthorized 时两字段均 undefined）：authorized 行不投影；
	// owner 行 balanceQueryEnabled 仅 true 时输出（Node service 层
	// `balanceQueryEnabled || undefined`，false 同样省略），nextRefreshAt 是
	// 列值原样投影。balanceSnapshot 由 ListPage 的 hydrateBalanceSnapshots
	// 叠加。authorized 分支（上方）不会走到这里。
	if !authorized {
		if row.balanceQueryEnabled == 1 {
			enabled := true
			item.BalanceQueryEnabled = &enabled
		}
		item.BalanceQueryNextRefreshAt = nullPtrString(row.balanceQueryNextRefreshAt)
	}
	item.EffectiveAvailability = ownerEffectiveAvailability(item, now)
	return item, nil
}

func groupBindStatus(row listRow) string {
	if row.bindingSystemAccountID.Valid && row.bindingSystemAccountID.String != row.systemAccountID {
		return ""
	}
	return "bound"
}

func normalizedProxyType(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	switch value.String {
	case "http", "https", "socks5", "socks5h":
		text := value.String
		return &text
	default:
		return nil
	}
}

func normalizeClientCompatibility(value string) string {
	if value == "codex_responses" {
		return value
	}
	return "openai_standard"
}

func parseScheduleOrNull(raw sql.NullString) *AvailabilitySchedule {
	schedule, err := ParseScheduleJSON(raw.String)
	if err != nil {
		return nil
	}
	return schedule
}

// hydrateTags mirrors loadAccountTagsByAccountIdsAsync.
func (s *Store) hydrateTags(ctx context.Context, items []ListItem, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT account_tag_bindings.account_id,
			account_tags.id, account_tags.name
		FROM `+s.table("account_tag_bindings")+` account_tag_bindings
		INNER JOIN `+s.table("account_tags")+` account_tags
			ON account_tags.id = account_tag_bindings.tag_id
		WHERE account_tag_bindings.account_id IN (`+placeholders(len(ids))+`)
		ORDER BY account_tags.name ASC, account_tags.id ASC`), anySlice(ids)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byAccount := map[string][]TagSummary{}
	for rows.Next() {
		var accountID, tagID, name string
		if err := rows.Scan(&accountID, &tagID, &name); err != nil {
			return err
		}
		byAccount[accountID] = append(byAccount[accountID], TagSummary{ID: tagID, Name: name})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index := range items {
		if tags, ok := byAccount[items[index].ID]; ok {
			items[index].Tags = tags
		}
	}
	return nil
}

// hydrateProtocols 批量投影支持协议集合（2026-12-02 去供应商化读面契约）：
// 账户全部启用连接的 endpoint modes 并集按 preset 反向投影为协议面；五域
// 连接无 modes，保持 newListItem 的 [protocol_face] 兜底。testProtocol 恒取
// accounts.protocol_face（列表行已扫描），不随来源改写。
// T286 授权实例：实例自身没有连接行，被授权视图行（accessType=authorized）
// 的连接读键改为来源账户 ID，protocols 按来源当前启用连接并集投影；来源已
// 逻辑删除（owner_accounts JOIN 未命中）时保持实例行兜底。管理总览行
// accessType != authorized，读键仍是行 ID，原样返回实例行。
func (s *Store) hydrateProtocols(ctx context.Context, items []ListItem) error {
	keys := make([]string, 0, len(items))
	seen := map[string]bool{}
	keyByRow := make([]string, len(items))
	for index, item := range items {
		key := item.ID
		if item.AccessType == "authorized" &&
			item.AuthorizationInstanceSourceAccountID != nil &&
			*item.AuthorizationInstanceSourceAccountID != "" {
			key = *item.AuthorizationInstanceSourceAccountID
		}
		keyByRow[index] = key
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT account_connections.account_id,
			COALESCE(account_connections.connection_preset_code, ''),
			COALESCE(endpoint_modes.endpoint_mode, '')
		FROM `+s.table("account_connections")+` account_connections
		INNER JOIN `+s.table("accounts")+` owner_accounts
			ON owner_accounts.id = account_connections.account_id
			AND owner_accounts.deleted_at IS NULL
		LEFT JOIN `+s.table("account_endpoint_modes")+` endpoint_modes
			ON endpoint_modes.connection_id = account_connections.id
		WHERE account_connections.account_id IN (`+placeholders(len(keys))+`)
			AND account_connections.enabled = 1
		ORDER BY account_connections.account_id, account_connections.id`), anySlice(keys)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	modesByAccountPreset := map[string]map[string][]string{}
	for rows.Next() {
		var accountID, preset, mode string
		if err := rows.Scan(&accountID, &preset, &mode); err != nil {
			return err
		}
		if modesByAccountPreset[accountID] == nil {
			modesByAccountPreset[accountID] = map[string][]string{}
		}
		if strings.TrimSpace(mode) != "" {
			modesByAccountPreset[accountID][preset] = append(modesByAccountPreset[accountID][preset], mode)
		} else if _, ok := modesByAccountPreset[accountID][preset]; !ok {
			modesByAccountPreset[accountID][preset] = nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index := range items {
		byPreset := modesByAccountPreset[keyByRow[index]]
		if len(byPreset) == 0 {
			continue
		}
		// 按 registry 固定面顺序聚合全部连接（openai 族两连接合并为同一 preset
		// 集合；anthropic/gemini 各自独立）。
		selected := make([]string, 0, 4)
		seen := map[string]bool{}
		for _, family := range genericFamilyOrder {
			for preset, modes := range byPreset {
				if presetFamily, ok := contracts.ProtocolFamilyForPreset(preset); !ok || presetFamily != family {
					continue
				}
				for _, face := range contracts.ProtocolFacesForPresetModes(preset, modes) {
					if !seen[face] {
						seen[face] = true
						selected = append(selected, face)
					}
				}
			}
		}
		if len(selected) > 0 {
			items[index].Protocols = selected
		}
	}
	return nil
}

// hydrateLockStates mirrors listAccountLockStatesAsync (list projection).
func (s *Store) hydrateLockStates(ctx context.Context, items []ListItem, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT account_id, lock_state,
			lock_death_timeout_seconds, lock_retry_interval_seconds
		FROM `+s.table("account_lock_states")+`
		WHERE account_id IN (`+placeholders(len(ids))+`)`), anySlice(ids)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byAccount := map[string]LockStatePublic{}
	for rows.Next() {
		var accountID, lockState string
		var deathTimeout, retryInterval int64
		if err := rows.Scan(&accountID, &lockState, &deathTimeout, &retryInterval); err != nil {
			return err
		}
		death := normalizeLockRange(int(deathTimeout), defaultLockDeathTimeoutSeconds, 30, 3600)
		retry := normalizeLockRange(int(retryInterval), defaultLockRetryIntervalSeconds, 5, 30)
		byAccount[accountID] = LockStatePublic{
			LockState:                &lockState,
			LockDeathTimeoutSeconds:  &death,
			LockRetryIntervalSeconds: &retry,
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index := range items {
		if lock, ok := byAccount[items[index].ID]; ok {
			items[index].LockStatePublic = lock
		}
	}
	return nil
}

func normalizeLockRange(value, fallback, min, max int) int {
	if value < min || value > max {
		return fallback
	}
	return value
}

// ownerEffectiveAvailability mirrors accountEffectiveAvailability for owner
// rows：实例臂（instance branch only）。api_key_pool / runtime 运行态分支由
// hydrateRuntimeOverlay 叠加 overlay 后重算（applyRuntimeOverlayAvailability，
// 分支顺序对齐 jobs accountEffectiveAvailability：实例臂 → api_key_pool →
// runtime）。
func ownerEffectiveAvailability(item ListItem, now time.Time) EffectiveAvailability {
	expired := false
	if item.AccountExpiresAt != nil {
		if parsed, err := time.Parse(time.RFC3339Nano, *item.AccountExpiresAt); err == nil {
			expired = parsed.UnixMilli() <= now.UnixMilli()
		}
	}
	if item.LastErrorCode != nil && *item.LastErrorCode == "account_expired" || expired {
		return blockedAvailability("instance_expired", "账户到期", "red", "account", "账户已到期，当前不可用", nil)
	}
	nowMillis := now.UnixMilli()
	cooldownFuture := false
	var retryAt *string
	if item.CooldownUntil != nil {
		if parsed, err := time.Parse(time.RFC3339Nano, *item.CooldownUntil); err == nil && parsed.UnixMilli() > nowMillis {
			cooldownFuture = true
			retryAt = item.CooldownUntil
		}
	}
	switch item.Status {
	case "disabled":
		return blockedAvailability("instance_disabled", "账户停用", "default", "account", "账户已停用，当前不可用", nil)
	case "pending_test":
		return blockedAvailability("instance_pending_test", "账户待检查", "blue", "account", "账户正在等待后台健康检查，检查通过前不会参与调度", nil)
	case "error":
		reason := "账户处于异常状态，当前不可用"
		if item.LastErrorMessage != nil {
			reason = *item.LastErrorMessage
		}
		return blockedAvailability("instance_error", "账户异常", "red", "account", reason, nil)
	case "rate_limited":
		reason := "账户限流中，恢复前不会参与调度"
		if item.LastErrorMessage != nil {
			reason = *item.LastErrorMessage
		}
		return blockedAvailability("instance_rate_limited", "账户限流中", "orange", "account", reason, nil)
	case "temporary_unavailable":
		reason := "账户临时不可调用，恢复前不会参与调度"
		if item.LastErrorMessage != nil {
			reason = *item.LastErrorMessage
		}
		return blockedAvailability("instance_temporary_unavailable", "账户临时不可调用", "gold", "account", reason, retryAt)
	case "quality_isolated":
		reason := "账户因模型质量不达标已隔离，质量恢复检查通过前不会参与调度"
		if item.LastErrorMessage != nil {
			reason = *item.LastErrorMessage
		}
		return blockedAvailability("instance_quality_isolated", "账户质量隔离", "red", "account", reason, nil)
	}
	if cooldownFuture {
		return blockedAvailability("instance_cooldown", "账户冷却", "gold", "account", "账户正在冷却，恢复前不会参与调度", retryAt)
	}
	// 时间计划闸门（设计 §5.4）：active + gate=0 =「非时间段」，属于正常状态的
	// 子集，不并入停用；到达下一个计划边界自动恢复调度。
	if item.AvailabilityScheduleGate != nil && *item.AvailabilityScheduleGate == 0 {
		var scheduleRetryAt *string
		if item.availabilityScheduleNextCheckAt != "" {
			value := item.availabilityScheduleNextCheckAt
			scheduleRetryAt = &value
		}
		return blockedAvailability("schedule_out_of_window", "非时间段", "blue", "schedule",
			"当前不在可用时段，到达下一个时间计划边界后自动恢复", scheduleRetryAt)
	}
	if !item.Schedulable {
		return blockedAvailability("instance_unschedulable", "账户停调", "orange", "account", "账户暂时不可调用，恢复前不会参与调度", nil)
	}
	return EffectiveAvailability{Available: true, Status: "available", Label: "可调度", Color: "green"}
}

// nullPtrScheduleGate 把三态整数列（availability_schedule_gate）投影为可空
// int：NULL（无计划）→ nil，1/0 原值输出。
func nullPtrScheduleGate(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	gate := int(value.Int64)
	return &gate
}

func blockedAvailability(status, label, color, scope, reason string, retryAt *string) EffectiveAvailability {
	return EffectiveAvailability{
		Available: false, Status: status, Label: label, Color: color,
		BlockerScope: &scope, Reason: &reason, RetryAt: retryAt,
	}
}

// OptionSummary mirrors AccountOptionSummary (owner mode).
type OptionSummary struct {
	ID                     string  `json:"id"`
	SystemAccountID        *string `json:"systemAccountId,omitempty"`
	SystemAccountName      *string `json:"systemAccountName,omitempty"`
	OwnerSystemAccountID   string  `json:"ownerSystemAccountId"`
	OwnerSystemAccountName *string `json:"ownerSystemAccountName,omitempty"`
	// DriverCode 是连接驱动身份投影（vendor_code 退役设计 §4.1，值 =
	// connection_driver_code），替代退役的 providerCode 供应商字段。
	DriverCode                string      `json:"driverCode"`
	ProviderProtocolProfileID string      `json:"providerProtocolProfileId"`
	ProtocolCode              string      `json:"protocolCode"`
	ProtocolVersion           string      `json:"protocolVersion"`
	Name                      string      `json:"name"`
	ProtocolFamily            string      `json:"protocolFamily"`
	Status                    string      `json:"status"`
	AccessType                string      `json:"accessType"`
	AccountExpiresAt          *string     `json:"accountExpiresAt,omitempty"`
	Permissions               Permissions `json:"permissions"`
}

// ListOptionsPage mirrors listAccountOptionsAsync (owner rows only).
func (s *Store) ListOptionSummaries(ctx context.Context, access AccessScope, options ListOptions) ([]OptionSummary, error) {
	ctx = ensureCtx(ctx)
	scoped := access.ManageableID()
	if scoped == "" && !access.CanAccessAll() {
		return nil, &ValidationError{Message: "缺少系统账户上下文"}
	}
	// normalizeAccountOptionListOptions: pageSize := limit (1..50, default 50),
	// sorts cleared.
	options.PageSize = minInt(maxAccountOptionPageSize, maxInt(1, options.PageSize))
	if options.PageSize == 0 {
		options.PageSize = maxAccountOptionPageSize
	}
	normalized := normalizeListOptions(options)
	now := isoMillis(s.now())
	clauses := []string{"accounts.deleted_at IS NULL", "accounts.authorization_instance_authorization_id IS NULL",
		"accounts.family_id IS NULL"}
	args := []any{}
	if scoped != "" {
		clauses = append(clauses, "accounts.system_account_id = ?")
		args = append(args, scoped)
	}
	if len(normalized.IDs) > 0 {
		clauses = append(clauses, "accounts.id IN ("+placeholders(len(normalized.IDs))+")")
		args = append(args, anySlice(normalized.IDs)...)
	}
	// 包含匹配直读 accounts.name（与列表同一语义，不再只做前缀）。
	if keyword := strings.TrimSpace(normalized.Keyword); keyword != "" {
		clauses = append(clauses, `accounts.name COLLATE "C" ILIKE ? ESCAPE '\'`)
		args = append(args, accountNameLikeContainsPattern(keyword))
	}
	if normalized.ModelPrefix != "" && normalized.ModelPrefix != "all" {
		// 模型系列前缀过滤（设计 §3.3）：与列表同一谓词 helper，options 面同
		// 口径（generic 账户按支持模型命中厂商系列）。
		clauses = append(clauses, s.modelSeriesFilter(normalized.ModelPrefix, &args))
	}
	if normalized.ProviderProtocolProfileID != "" && normalized.ProviderProtocolProfileID != "all" {
		// 协议档案 = 健康检查连接 preset 的 registry 反解身份（与列表/详情投影同源）。
		if preset, ok := contracts.PresetForProfileID(normalized.ProviderProtocolProfileID); ok {
			clauses = append(clauses, `EXISTS (
				SELECT 1 FROM `+s.table("account_connections")+` profile_connections
				WHERE profile_connections.id = accounts.health_check_connection_id
					AND profile_connections.connection_preset_code = ?)`)
			args = append(args, preset)
		} else {
			clauses = append(clauses, "1 = 0")
		}
	}
	if normalized.GroupID != "" {
		clauses = append(clauses, `accounts.id IN (
			SELECT option_group_accounts.account_id
			FROM `+s.table("group_accounts")+` option_group_accounts
			WHERE option_group_accounts.group_id = ?
				AND option_group_accounts.enabled = 1`+func() string {
			if scoped != "" {
				return " AND option_group_accounts.system_account_id = ?"
			}
			return ""
		}()+`)`)
		// 占位符顺序 = SQL 中 group_id 在前、system_account_id 在后（T79：
		// 参数 append 顺序必须与占位符一致，交叉绑定会使 owner 作用域
		// options?groupId= 恒空集）。
		args = append(args, normalized.GroupID)
		if scoped != "" {
			args = append(args, scoped)
		}
	}
	if len(normalized.TagIDs) > 0 {
		clauses = append(clauses, `EXISTS (
			SELECT 1
			FROM `+s.table("account_tag_bindings")+` option_tag_bindings
			WHERE option_tag_bindings.account_id = accounts.id
				AND option_tag_bindings.system_account_id = accounts.system_account_id
				AND option_tag_bindings.tag_id IN (`+placeholders(len(normalized.TagIDs))+`))`)
		args = append(args, anySlice(normalized.TagIDs)...)
	}
	effective := ownerEffectiveStatusSQL("accounts", sqlQuoteISO(now))
	statuses := expandScheduleOutOfWindowStatuses(accountStatusFilterValues(normalized.Status))
	if len(statuses) > 0 {
		clauses = append(clauses, effective+" IN ("+placeholders(len(statuses))+")")
		args = append(args, anySlice(statuses)...)
	}
	switch normalized.Schedulable {
	case "enabled":
		// 2026-11-07 裁决（设计 §5.4 修正）：可调度包含时段外（gate=0），
		// 子状态由列表「非时间段」徽章表达。
		clauses = append(clauses, `accounts.status = 'active'
			AND accounts.schedulable = 1
			AND (accounts.cooldown_until IS NULL OR accounts.cooldown_until <= `+sqlQuoteISO(now)+`)
			AND (accounts.account_expires_at IS NULL OR accounts.account_expires_at > `+sqlQuoteISO(now)+`)
			AND (accounts.last_error_code IS NULL OR accounts.last_error_code <> 'account_expired')`)
	case "disabled":
		clauses = append(clauses, `((accounts.status = 'disabled'
			OR accounts.schedulable <> 1
			OR accounts.last_error_code = 'account_expired'
			OR (accounts.account_expires_at IS NOT NULL AND accounts.account_expires_at <= `+sqlQuoteISO(now)+`))
			AND NOT (accounts.status = 'active' AND accounts.availability_schedule_gate = 0))`)
	case "cooling":
		clauses = append(clauses, `(accounts.status IN ('rate_limited', 'temporary_unavailable')
			OR (accounts.cooldown_until IS NOT NULL AND accounts.cooldown_until > `+sqlQuoteISO(now)+`))`)
	}
	args = append(args, normalized.PageSize, (normalized.Page-1)*normalized.PageSize)
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT accounts.id, accounts.system_account_id,
			COALESCE(system_accounts_ref.display_name, system_accounts_ref.username, accounts.system_account_id) AS system_account_name,
			COALESCE(accounts.connection_driver_code, '') AS driver_code,
			'' AS provider_protocol_profile_id,
			`+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_code,
			`+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_version,
			accounts.name,
			`+effective+` AS effective_status, accounts.account_expires_at,
			COALESCE((SELECT option_profile_connection.connection_preset_code
				FROM `+s.table("account_connections")+` option_profile_connection
				WHERE option_profile_connection.id = accounts.health_check_connection_id), '') AS current_health_check_preset
		FROM `+s.table("accounts")+` accounts
		LEFT JOIN `+s.table("system_accounts")+` system_accounts_ref
			ON system_accounts_ref.id = accounts.system_account_id
		WHERE `+strings.Join(clauses, " AND ")+`
		ORDER BY accounts.priority ASC, accounts.created_at ASC, accounts.id ASC
		LIMIT ? OFFSET ?`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	summaries := []OptionSummary{}
	for rows.Next() {
		var summary OptionSummary
		var systemAccountID, effectiveStatus string
		var systemAccountName, accountExpiresAt, currentHealthCheckPreset sql.NullString
		if err := rows.Scan(&summary.ID, &systemAccountID, &systemAccountName,
			&summary.DriverCode, &summary.ProviderProtocolProfileID, &summary.ProtocolCode,
			&summary.ProtocolVersion, &summary.Name,
			&effectiveStatus, &accountExpiresAt, &currentHealthCheckPreset); err != nil {
			return nil, err
		}
		if profileID, ok := contracts.PresetProfileID(currentHealthCheckPreset.String); ok {
			summary.ProviderProtocolProfileID = profileID
		}
		summary.ProtocolFamily = listProtocolFamily(currentHealthCheckPreset.String)
		summary.OwnerSystemAccountID = systemAccountID
		summary.OwnerSystemAccountName = nullPtrString(systemAccountName)
		summary.Status = effectiveStatus
		summary.AccessType = "owner"
		summary.AccountExpiresAt = nullPtrString(accountExpiresAt)
		summary.Permissions = ownerPermissions()
		if access.CanAccessAll() {
			summary.SystemAccountID = &systemAccountID
			summary.SystemAccountName = nullPtrString(systemAccountName)
		}
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}

// EditBasicDetail mirrors AccountEditBasicDetail. Credential fields follow the
// management contract (docs/architecture/backend/README.md): editing reads the
// full credentials so the edit form shows and saves real key material; masking
// stays on the list surface and the stored credential_mask column.
type EditBasicDetail struct {
	ID                   string  `json:"id"`
	ConfigRevision       int64   `json:"configRevision"`
	SystemAccountID      *string `json:"systemAccountId,omitempty"`
	OwnerSystemAccountID string  `json:"ownerSystemAccountId"`
	// DriverCode 是连接驱动身份投影（vendor_code 退役设计 §4.1，值 =
	// connection_driver_code），替代退役的 providerCode 供应商字段；edit-basic
	// 的 generic 特判（通用中转 Base URL 回显站点根）改判本字段，行为不变。
	DriverCode                string  `json:"driverCode"`
	ProviderProtocolProfileID string  `json:"providerProtocolProfileId"`
	ProtocolCode              string  `json:"protocolCode"`
	ProtocolVersion           string  `json:"protocolVersion"`
	Name                      string  `json:"name"`
	Notes                     *string `json:"notes,omitempty"`
	ProtocolFamily            string  `json:"protocolFamily"`
	// ProtocolFace 是账户协议（revision 41 起全表非空）；2026-12-02 起语义为
	// 测试协议，旧字段保留兼容，值 = testProtocol。
	ProtocolFace string `json:"protocolFace"`
	// Protocols 是支持协议集合（编辑表单回填，由全部连接 modes 派生）。
	Protocols []string `json:"protocols"`
	// TestProtocol 是测试协议（= protocolFace）。
	TestProtocol string `json:"testProtocol"`
	BaseURL      string `json:"baseUrl"`
	// CapabilityDomain 回显 accounts.capability_domain（M1 读通道，域不可变）。
	CapabilityDomain string      `json:"capabilityDomain"`
	Credentials      Credentials `json:"credentials"`
	Status           string      `json:"status"`
	ConcurrencyLimit int         `json:"concurrencyLimit"`
	// RPMLimit 是每分钟请求上限配置值（AI账户每分钟请求上限设计 §6.3 表单读取）。
	RPMLimit             int    `json:"rpmLimit"`
	Priority             int    `json:"priority"`
	SuperPriorityEnabled bool   `json:"superPriorityEnabled"`
	FallbackEnabled      bool   `json:"fallbackEnabled"`
	ClientCompatibility  string `json:"clientCompatibility"`
	// SupportedModels 是支持项集合（自定义模型与模型映射设计 §11.2 编辑表单
	// 形状：{model, matchMode} 对象数组，保存时原样回传创建/PATCH 载荷）。
	SupportedModels         []accountscore.SupportedModelInput `json:"supportedModels"`
	Tags                    []TagSummary                       `json:"tags"`
	HealthCheckModel        string                             `json:"healthCheckModel"`
	HealthCheckEndpointMode string                             `json:"healthCheckEndpointMode"`
	BoundGroupID            *string                            `json:"boundGroupId,omitempty"`
	BoundGroupName          *string                            `json:"boundGroupName,omitempty"`
	// BackgroundProbeEnabled 回显后台自动探测总开关（总开关设计 §2 编辑表单
	// 读取）。恒输出。
	BackgroundProbeEnabled bool `json:"backgroundProbeEnabled"`
	// T96-①：连接行事实（健康检查连接的 preset 与 modes）。公开面更新派生
	// connections 用（外部 API 改 baseUrl 必须整集合提交连接行，否则复现
	// BUG-0341「保存成功、拨旧域名」）；管理面编辑链不消费该字段（前端连接
	// 集合由表单同构提交）。
	ConnectionPresetCode    string   `json:"connectionPresetCode,omitempty"`
	ConnectionEndpointModes []string `json:"connectionEndpointModes,omitempty"`
}

// Credentials mirrors AccountCredentials: an open record of credential fields.
// （REFACTOR-0005 阶段 0 下沉 accountscore，根包保留类型别名。）
type Credentials = accountscore.Credentials

// editBasicForbiddenError mirrors AccountEditBasicForbiddenError.
type editBasicForbiddenError struct{}

func (e *editBasicForbiddenError) Error() string { return "无权查看账户凭据" }

// FindEditBasicDetail mirrors findAccountEditBasicDetailAsync: the scope
// checked owner row plus the projected editable credentials, supported models
// and tags. Returns (nil, nil) when the account is missing or outside the
// access scope (route renders 404 账户不存在).
func (s *Store) FindEditBasicDetail(ctx context.Context, accountID string, access AccessScope) (*EditBasicDetail, error) {
	ctx = ensureCtx(ctx)
	id := strings.TrimSpace(accountID)
	if id == "" {
		return nil, nil
	}
	// M10 authorized-instance pass-through: an authorized instance account is
	// found outside the owner scope so the grantee reaches the same reserved
	// branch Node renders for every instance row. The pass-through never
	// widens visibility: the instance branch below denies the credential
	// surface unconditionally (Node account-edit-basic.repository.ts:149-151
	// throws AccountEditBasicForbiddenError for any instance row, regardless
	// of the runtime authorization status — revoke/return only flip the
	// authorization row, resource-authorization-write.repository.ts:986-992,
	// so a revoked stamped instance still renders 403 here, matching Node).
	authorized := s.authorizedReadableIDs(ctx, access)[id]
	scopeClause, args := credentialScopeArgs(access, id, authorized)
	var row struct {
		id                        string
		configRevision            int64
		systemAccountID           string
		driverCode                string
		providerProtocolProfileID string
		protocolCode              string
		protocolVersion           string
		name                      string
		notes                     sql.NullString
		capabilityDomain          string
		protocolFace              string
		credentialsEncrypted      string
		status                    string
		concurrencyLimit          int
		rpmLimit                  int
		priority                  int
		superPriorityEnabled      int
		fallbackEnabled           int
		clientCompatibility       string
		healthCheckModel          string
		healthCheckEndpointMode   string
		// 供应商解耦（设计 §9.11）：provider_protocol_profile_id 列已退役，
		// 编辑面档案由健康检查连接的 preset 确定性派生（与 patch 读侧同源）。
		healthCheckConnectionID  sql.NullString
		currentHealthCheckPreset string
		currentBaseURL           string
		authorizationID          sql.NullString
		sourceAccountID          sql.NullString
		boundGroupID             sql.NullString
		boundGroupName           sql.NullString
		backgroundProbeEnabled   int
	}
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT accounts.id, accounts.config_revision,
			accounts.system_account_id, COALESCE(accounts.connection_driver_code, '') AS driver_code,
			'' AS provider_protocol_profile_id,
			`+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_code,
			`+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("accounts"))+` AS protocol_version,
			accounts.name, accounts.notes,
			accounts.capability_domain, COALESCE(accounts.protocol_face, ''), accounts.credentials_encrypted, accounts.status, accounts.concurrency_limit,
			accounts.rpm_limit,
			accounts.priority, accounts.super_priority_enabled, accounts.fallback_enabled,
			'' AS client_compatibility,
			COALESCE((SELECT check_model.upstream_model
				FROM `+s.table("account_supported_models")+` check_model
				WHERE check_model.account_id = accounts.id
					AND check_model.id = accounts.health_check_supported_model_id), '') AS health_check_model_name,
			accounts.health_check_endpoint_mode,
			accounts.health_check_connection_id,
			COALESCE((SELECT account_connections.connection_preset_code
				FROM `+s.table("account_connections")+` account_connections
				WHERE account_connections.id = accounts.health_check_connection_id), '') AS current_health_check_preset,
			COALESCE((SELECT account_connections.base_url
				FROM `+s.table("account_connections")+` account_connections
				WHERE account_connections.id = accounts.health_check_connection_id), '') AS current_base_url,
			accounts.authorization_instance_authorization_id, accounts.authorization_instance_source_account_id,
			accounts.background_probe_enabled,
			(
				SELECT group_accounts.group_id
				FROM `+s.table("group_accounts")+` group_accounts
				WHERE group_accounts.account_id = accounts.id
					AND group_accounts.system_account_id = accounts.system_account_id
					AND group_accounts.enabled = 1
				ORDER BY group_accounts.updated_at DESC, group_accounts.group_id ASC
				LIMIT 1
			) AS bound_group_id,
			(
				SELECT bound_groups.name
				FROM `+s.table("group_accounts")+` group_accounts
				INNER JOIN `+s.table("groups")+` bound_groups
					ON bound_groups.id = group_accounts.group_id
				WHERE group_accounts.account_id = accounts.id
					AND group_accounts.system_account_id = accounts.system_account_id
					AND group_accounts.enabled = 1
				ORDER BY group_accounts.updated_at DESC, group_accounts.group_id ASC
				LIMIT 1
			) AS bound_group_name
		FROM `+s.table("accounts")+` accounts
		WHERE accounts.id = ?
			AND accounts.deleted_at IS NULL`+scopeClause+`
		LIMIT 1`), args...).Scan(
		&row.id, &row.configRevision, &row.systemAccountID, &row.driverCode,
		&row.providerProtocolProfileID, &row.protocolCode, &row.protocolVersion,
		&row.name, &row.notes, &row.capabilityDomain, &row.protocolFace, &row.credentialsEncrypted,
		&row.status, &row.concurrencyLimit, &row.rpmLimit, &row.priority, &row.superPriorityEnabled,
		&row.fallbackEnabled, &row.clientCompatibility, &row.healthCheckModel,
		&row.healthCheckEndpointMode, &row.healthCheckConnectionID, &row.currentHealthCheckPreset,
		&row.currentBaseURL,
		&row.authorizationID, &row.sourceAccountID,
		&row.backgroundProbeEnabled,
		&row.boundGroupID, &row.boundGroupName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// 供应商解耦（设计 §2.1/§9.11）：编辑面档案由健康检查连接 preset 派生，
	// 空 preset（无健康检查连接）保持空串，前端按不完整配置拒绝保存。
	if profileID, ok := contracts.PresetProfileID(row.currentHealthCheckPreset); ok {
		row.providerProtocolProfileID = profileID
	}
	// 凭据面可见性门：owner 行放行、越权行 404、授权实例行保留 403（Node
	// 出处见 gateCredentialRow）。
	if hidden, err := gateCredentialRow(access, authorized, row.systemAccountID, row.authorizationID, row.sourceAccountID); hidden || err != nil {
		return nil, err
	}
	supportedModels := []accountscore.SupportedModelInput{}
	modelRows, err := s.db.QueryContext(ctx, s.bind(`SELECT upstream_model, match_mode FROM `+s.table("account_supported_models")+`
		WHERE account_id = ? ORDER BY upstream_model ASC`), row.id)
	if err != nil {
		return nil, err
	}
	for modelRows.Next() {
		var name, matchMode string
		if err := modelRows.Scan(&name, &matchMode); err != nil {
			modelRows.Close()
			return nil, err
		}
		if strings.TrimSpace(matchMode) == "" {
			matchMode = accountscore.SupportMatchModeExact
		}
		supportedModels = append(supportedModels, accountscore.SupportedModelInput{Model: name, MatchMode: matchMode})
	}
	modelRows.Close()
	if err := modelRows.Err(); err != nil {
		return nil, err
	}
	tags := []TagSummary{}
	tagRows, err := s.db.QueryContext(ctx, s.bind(`SELECT account_tags.id, account_tags.name
		FROM `+s.table("account_tag_bindings")+` account_tag_bindings
		INNER JOIN `+s.table("account_tags")+` account_tags
			ON account_tags.id = account_tag_bindings.tag_id
		WHERE account_tag_bindings.account_id = ?
		ORDER BY account_tags.name ASC, account_tags.id ASC`), row.id)
	if err != nil {
		return nil, err
	}
	for tagRows.Next() {
		var tag TagSummary
		if err := tagRows.Scan(&tag.ID, &tag.Name); err != nil {
			tagRows.Close()
			return nil, err
		}
		tags = append(tags, tag)
	}
	tagRows.Close()
	if err := tagRows.Err(); err != nil {
		return nil, err
	}
	// T96-①：健康检查连接行的 endpoint modes（与 preset 同源），公开面更新
	// 派生 connections 用；连接行缺失（异常存量）时保持空集由调用方拦截。
	connectionModes := []string{}
	if row.healthCheckConnectionID.Valid && strings.TrimSpace(row.healthCheckConnectionID.String) != "" {
		modeRows, err := s.db.QueryContext(ctx, s.bind(`SELECT account_endpoint_modes.endpoint_mode
			FROM `+s.table("account_endpoint_modes")+` account_endpoint_modes
			WHERE account_endpoint_modes.connection_id = ?
			ORDER BY account_endpoint_modes.endpoint_mode ASC`), row.healthCheckConnectionID.String)
		if err != nil {
			return nil, err
		}
		for modeRows.Next() {
			var mode string
			if err := modeRows.Scan(&mode); err != nil {
				modeRows.Close()
				return nil, err
			}
			if strings.TrimSpace(mode) != "" {
				connectionModes = append(connectionModes, mode)
			}
		}
		modeRows.Close()
		if err := modeRows.Err(); err != nil {
			return nil, err
		}
	}
	var credentials Credentials
	if err := DecryptJSON(s.secret, row.credentialsEncrypted, &credentials); err != nil {
		return nil, err
	}
	// 连接行是 Base URL 的权威事实：历史凭据里可能仍存旧地址，编辑面统一
	// 回显连接行地址，避免改地址后重新打开编辑看到旧值。通用中转账户连接行
	// 存的是按族派生的版本根，编辑面回显用户填写的站点根（计划 §2.1/§5）。
	// generic 特判改判连接驱动身份 driverCode（vendor_code 退役设计 §4.1），
	// 行为不变。
	editBaseURL := strings.TrimSpace(row.currentBaseURL)
	if row.driverCode == contracts.VendorGeneric {
		editBaseURL = genericSiteRootFromConnectionBaseURL(editBaseURL)
	}
	if editBaseURL != "" {
		if credentials == nil {
			credentials = Credentials{}
		}
		credentials["base_url"] = editBaseURL
	}
	// 支持协议集合（去供应商化读面）：全部启用连接的 modes 反向投影；五域
	// 保持 [protocol_face]。测试协议 = accounts.protocol_face。
	protocols, testProtocol, err := s.loadAccountProtocolSelection(ctx, s.db, row.id)
	if err != nil {
		return nil, err
	}
	if len(protocols) == 0 {
		protocols = []string{row.protocolFace}
	}
	if strings.TrimSpace(testProtocol) == "" {
		testProtocol = row.protocolFace
	}
	// The edit surface renders client compatibility through the same strict
	// vendor/profile normalizer as the list (owner rows only — instance rows
	// return 403 above).
	clientCompatibility, err := normalizeOpenAIAccountClientCompatibility(
		row.driverCode, row.clientCompatibility, protocolProfileRef{
			ProviderCode:              row.driverCode,
			ProtocolCode:              row.protocolCode,
			ProtocolVersion:           row.protocolVersion,
			ProviderProtocolProfileID: row.providerProtocolProfileID,
			ProtocolFace:              row.protocolFace,
		})
	if err != nil {
		return nil, err
	}
	detail := &EditBasicDetail{
		ID:                        row.id,
		ConfigRevision:            row.configRevision,
		OwnerSystemAccountID:      row.systemAccountID,
		DriverCode:                row.driverCode,
		ProviderProtocolProfileID: row.providerProtocolProfileID,
		ProtocolCode:              row.protocolCode,
		ProtocolVersion:           row.protocolVersion,
		Name:                      row.name,
		Notes:                     nullPtrString(row.notes),
		ProtocolFamily:            listProtocolFamily(row.currentHealthCheckPreset),
		ProtocolFace:              row.protocolFace,
		Protocols:                 protocols,
		TestProtocol:              testProtocol,
		BaseURL:                   editBaseURL,
		CapabilityDomain:          row.capabilityDomain,
		Credentials:               projectEditableCredentials(credentials),
		Status:                    row.status,
		ConcurrencyLimit:          row.concurrencyLimit,
		RPMLimit:                  row.rpmLimit,
		Priority:                  row.priority,
		SuperPriorityEnabled:      row.superPriorityEnabled == 1,
		FallbackEnabled:           row.fallbackEnabled == 1,
		ClientCompatibility:       clientCompatibility,
		SupportedModels:           supportedModels,
		Tags:                      tags,
		HealthCheckModel:          strings.TrimSpace(row.healthCheckModel),
		HealthCheckEndpointMode:   row.healthCheckEndpointMode,
		BoundGroupID:              nullPtrString(row.boundGroupID),
		BoundGroupName:            nullPtrString(row.boundGroupName),
		BackgroundProbeEnabled:    row.backgroundProbeEnabled == 1,
		ConnectionPresetCode:      row.currentHealthCheckPreset,
		ConnectionEndpointModes:   connectionModes,
	}
	if access.CanAccessAll() {
		detail.SystemAccountID = &row.systemAccountID
	}
	return detail, nil
}

// basicEditableCredentialKeys and apiKeyEditableCredentialKeys mirror
// account-edit-basic.repository.ts: only these keys surface for editing
// （OAuth 账户退场后只剩 API Key 账户）。
var basicEditableCredentialKeys = []string{"base_url", "supported_endpoint_modes"}

// apiKeyEditableCredentialKeys 是编辑面凭据透传键集：多 Key 退役后只剩唯一
// api_key（AI账户多key退役与批量多账户创建设计 §4）。
var apiKeyEditableCredentialKeys = []string{"api_key"}

// projectEditableCredentials mirrors projectEditableCredentials: the
// whitelisted editable credential keys surface unmasked on the edit-basic
// detail, matching the management contract that editing reads full
// credentials. Masking is a list/storage concern only (credential_mask).
func projectEditableCredentials(credentials Credentials) Credentials {
	output := Credentials{}
	for _, key := range append(append([]string{}, basicEditableCredentialKeys...), apiKeyEditableCredentialKeys...) {
		if value, ok := credentials[key]; ok {
			output[key] = value
		}
	}
	return output
}

// listProtocolFamily 由账户健康检查连接的 preset 派生协议族（只读投影）。
func listProtocolFamily(preset string) string {
	family, _ := contracts.ProtocolFamilyForPreset(preset)
	return family
}

// credentialScopeArgs renders the owner scope clause + bind args shared by the
// credential-surface row queries：授权实例直通（authorized）豁免 owner 作用域
// 过滤，其余按 ManageableID 收窄。
func credentialScopeArgs(access AccessScope, id string, authorized bool) (string, []any) {
	args := []any{id}
	if scoped := access.ManageableID(); scoped != "" && !authorized {
		return " AND accounts.system_account_id = ?", append(args, scoped)
	}
	return "", args
}

// gateCredentialRow applies the visibility gate behind the credential
// surface（edit detail）：owner 行放行；越权行保持缺失（hidden=true，路由渲染
// 404 账户不存在）；M10 授权实例行无条件走保留 403（Node
// account-edit-basic.repository.ts:149-151 对任何实例行抛
// AccountEditBasicForbiddenError，与运行时授权状态无关）。
func gateCredentialRow(access AccessScope, authorized bool, systemAccountID string, authorizationID, sourceAccountID sql.NullString) (bool, error) {
	// canManageResourceOwner (Node account-edit-basic.repository.ts:148):
	// users may only manage their own rows.
	if !access.CanAccessAll() && systemAccountID != access.ViewerID && !authorized {
		return true, nil
	}
	if authorizationID.Valid && authorizationID.String != "" ||
		sourceAccountID.Valid && sourceAccountID.String != "" {
		return false, &editBasicForbiddenError{}
	}
	return false, nil
}
