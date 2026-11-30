package gatewayusage

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/timeclock"
)

// newUUID mirrors randomUUID(): a random RFC 4122 version-4 UUID string.
func newUUID() string {
	bytes := make([]byte, 16)
	if _, err := crand.Read(bytes); err != nil {
		panic(err)
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(bytes)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

// Ports frozen by G17 for the writer assembly (J-F / G20) and the external
// capabilities Node reaches through module singletons. Concrete adapters are
// wired at the composition root; tests in this package provide mocks.

// Clock ports the injected time source (Node Date.now / new Date()).
// 统一签名收敛到 shared/platform/timeclock（类型别名，调用点零改动）。
type Clock = timeclock.Clock

// SystemClock reads the wall clock.
type SystemClock = timeclock.SystemClock

// ClockFunc adapts a function to Clock.
type ClockFunc func() time.Time

// Now implements Clock.
func (f ClockFunc) Now() time.Time { return f() }

// UsageRecordIDFactory ports generateUsageRecordId(createdAt, randomUUID())
// (storage/usage-record-shards.ts). The shard-id format stays with the
// writer slice (J-F/G20); this package only guarantees a stable id is
// attached before delivery.
type UsageRecordIDFactory interface {
	GenerateUsageRecordID(createdAt string) string
}

// UsageRecorder ports enqueueUsageRecord (record-queue.service.ts): the
// single write-delivery entry for one normalized usage record. The in-tree
// MemoryUsageRecorder is the in-memory mock; the real Redis Stream / IPC /
// spool-backed writer is assembled by the J-F/G20 wave. Node callers never
// observe enqueue failures on the local/IPC paths (failures are counted and
// logged); returning an error here preserves that information for the
// dispatch pipeline while delivery stays non-blocking.
type UsageRecorder interface {
	EnqueueUsageRecord(ctx Ctx, input UsageRecordInput) error
}

// AuditDispatcher ports dispatchAuditLogToGo (audit-log-go-input.service.ts):
// one-shot best-effort delivery of one finalized audit log.
// Node returns void and only logs dispatch failures, so the port returns
// nothing; the adapter owns budget preparation, HMAC signing and the HTTP
// POST (or the operationlog-producer-style direct store write).
type AuditDispatcher interface {
	DispatchAuditLog(ctx Ctx, input AuditLogInput)
}

// Ctx is the dispatch context alias keeping port signatures compact.
type Ctx = context.Context

// UsageModelResolution mirrors ProviderUsageModelResolution
// (providers/drivers/registry.ts).
type UsageModelResolution struct {
	UpstreamModel       string
	ModelMappingApplied bool
	ModelMappingSource  string
	// ModelMatchMode 是命中的声明模式（exact/prefix；直连与映射源共用）。
	ModelMatchMode         string
	SourceEndpointFamily   string
	UpstreamEndpointFamily string
}

// UsageModelAccount is the opaque account handle the model resolver and
// pricing catalog receive (mirrors the consumed OpenAIAccountSecret fields).
type UsageModelAccount struct {
	ID                        string
	Name                      string
	ProviderCode              string
	ProviderProtocolProfileID string
	ProxyURL                  string
	// UsageAccess carries the usage scope fields (UsageAccessFields).
	UsageAccess UsageAccessFields
	// Profile mirrors the protocol profile pick the driver registry reads;
	// nil means the default OpenAI profile.
	Profile *ProviderProtocolProfile
	// ModelMappings carries the account-level model mapping rows the usage
	// model resolver needs（运行态映射形状，gatewayopenai.AccountModelMapping；
	// nil/empty 表示无映射，请求模型按 Node registry 语义原样透传）。构造点
	// （cmd/juhe-ai-gateway usageModelAccountOf）从派发候选的完整 secret 投影
	// 填充，解析适配器据此调 gatewayopenai.ResolveAccountModelMapping——此前
	// 端口投影丢字段导致映射后上游模型名丢失（记账把请求别名当上游模型）。
	ModelMappings []gatewayopenai.AccountModelMapping
	// SupportedModels / SupportedPatterns 是账户支持项 exact/prefix 两组
	// （自定义模型与模型映射设计 §5.1）：记账解析与派发构造共享 §6.4 同一
	// 入口——精确直连优先于映射（直连命中时 ModelMappingApplied=false，不把
	// 直连名误记为映射产物），prefix 声明参与最长前缀判定。
	SupportedModels   []string
	SupportedPatterns []string
}

// ProviderProtocolProfile mirrors the consumed
// ProviderProtocolProfileDefinition fields (providers/drivers/registry.ts):
// the protocol identity the usage semantic resolver needs.
type ProviderProtocolProfile struct {
	ProviderCode    string
	ProtocolCode    string
	ProtocolVersion string
	ProfileID       string
}

// UsageAccessFields mirrors UsageAccessFields (records.ts): the ten account
// scope fields attached to every usage record.
type UsageAccessFields struct {
	AccountOwnerSystemAccountID      string
	GroupOwnerSystemAccountID        string
	AccountAccessType                string
	GroupAccessType                  string
	AccountAuthorizationID           string
	AccountAuthorizationSourceType   string
	AccountAuthorizationSourceTeamID string
	GroupAuthorizationID             string
	GroupAuthorizationSourceType     string
	GroupAuthorizationSourceTeamID   string
}

// UsageModelResolver ports resolveGatewayUsageModel
// (providers/drivers/registry.ts): provider-driver-owned upstream model
// resolution. An unknown account resolves to
// {upstreamModel: requestedModel, modelMappingApplied: false}.
type UsageModelResolver interface {
	ResolveUsageModel(account UsageModelAccount, requestedModel string, sourceEndpointFamily string) UsageModelResolution
}

// UsageSemanticResolver ports usageSemanticForProfile
// (providers/drivers/registry.ts).
type UsageSemanticResolver interface {
	UsageSemanticForProfile(profile *ProviderProtocolProfile) string
}

// DefaultUsageProviderCodeResolver ports defaultGatewayUsageProviderCode()
// (GPT_VENDOR_CODE = 'gpt').
type DefaultUsageProviderCodeResolver interface {
	DefaultUsageProviderCode() string
}

// PricingFacts 是同步/审计路径一次 resolver 调用的完整结论。金额字段
// nil 只在没有任何可结算行项时出现；unpriced/catalog_error 显式记 0。
type PricingFacts struct {
	PricingModel        string
	PricingStatus       string
	PricingStatusReason string
	CostUsd             *float64
	CacheReadCostUsd    *float64
	CacheWriteCostUsd   *float64
	// HasMediaPricing 表示命中行携带有效统一媒体模板；只有该行为 true 时
	// 网关侧才把解析/估算秒数送入计费（legacy 行保持原口径）。
	HasMediaPricing bool
	// MediaPricing 是命中行的统一媒体模板（未命中/legacy 行为 nil）。异步
	// 媒体任务在受理时用它冻结创建价（AC-018），与状态/金额来自同一次
	// resolver 调用，不再走第二套目录查询。
	MediaPricing *mediapricing.Pricing
	// MediaPricingInvalid 表示命中行 media_pricing_json 非法（AC-016）。
	MediaPricingInvalid bool
}

// PricingCatalog ports the synchronous model-catalog pricing surface. Every
// call is gated by the canUseSynchronousCatalogPricingInGatewayRequest rule
// (cacheDriver !== 'redis') which the service owns, so adapters stay pure.
// The adapter must delegate to the shared four-level resolver
// (shared/platform/usagepricing); callers must not maintain a second candidate
// chain.
type PricingCatalog interface {
	ResolvePricing(input PricingCostInput) PricingFacts
}

// PricingCostInput mirrors the CostInput the catalog estimators take.
type PricingCostInput struct {
	ProviderCode       string
	SystemAccountID    string
	Model              string
	ServiceTier        string
	InputTokens        *int
	OutputTokens       *int
	CacheReadTokens    *int
	CacheWriteTokens   *int
	CacheWrite1hTokens *int
	ThinkingTokens     *int
	InputImageTokens   *int
	OutputImageTokens  *int
	InputAudioTokens   *int
	OutputAudioTokens  *int
	OutputImageCount   *int
	// TtsInputChars / AudioInputSeconds 是 M1 同步音频计量（音频设计 §10）。
	TtsInputChars     *int64
	AudioInputSeconds *float64
	// OutputVideoSeconds / VideoCalls / ResolutionTier / QuantitySource 是
	// 统一媒体模板的计量维度与档位/来源（非对话媒体统一计费设计 §6.1）。
	OutputVideoSeconds *float64
	VideoCalls         *float64
	ResolutionTier     string
	QuantitySource     string
	// CacheAccounting 是请求级缓存计入语义覆盖（"included"/"excluded"，
	// 空=跟随 provider policy）：来源是账号协议档案——Kimi 同一 vendor 的
	// OpenAI 面 input 含缓存、Anthropic Messages 面 input 不含缓存，gateway
	// 在 chain_usage.go 按 providerProtocolProfileID 赋值（Kimi账号接入设计
	// 「计价」）。
	CacheAccounting string
}

// UpstreamFailureMetricRecorder ports recordGatewayUpstreamFailureMetric
// (shared/prometheus-metrics.ts).
type UpstreamFailureMetricRecorder interface {
	RecordUpstreamFailure(failureClass string, statusCode *int, reasonClass string)
}

// Logger ports the request logger (getRequestLogger) surface this slice
// uses: warn for the gateway failure log lines, debug for probe traffic,
// warn for queue/diagnostic events.
type Logger interface {
	Debug(msg string, fields map[string]any)
	Warn(msg string, fields map[string]any)
	Error(msg string, fields map[string]any)
}
