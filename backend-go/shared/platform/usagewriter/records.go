package usagewriter

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timeclock"
	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

// timeRFC3339Millis 是 Node new Date(...).toISOString() 的毫秒精度 Z 形态。
const timeRFC3339Millis = "2006-01-02T15:04:05.000Z07:00"

// UsageRecordInput mirrors UsageRecordInput
// (backend/src/storage/usage-records.repository.ts) field for field — the
// same frozen contract as gateway/internal/gatewayusage records.go, so the
// G20 assembly adapter is a mechanical value copy. Empty strings and nil
// pointers mean the Node undefined fields; Success, TraceID and TrafficSource
// are always set by the record builders.
type UsageRecordInput struct {
	ID                 string `json:"id,omitempty"`
	SystemAccountID    string `json:"systemAccountId,omitempty"`
	TraceID            string `json:"traceId"`
	TrafficSource      string `json:"trafficSource"`
	ClientIP           string `json:"clientIp,omitempty"`
	APIKeyID           string `json:"apiKeyId,omitempty"`
	GroupID            string `json:"groupId,omitempty"`
	RouteGroupID       string `json:"routeGroupId,omitempty"`
	CompactionExpected bool   `json:"compactionExpected"`
	// SecurityPolicyApplied / PIIHits 是 API Key 安全策略的请求级事实（API
	// Key 安全策略与出站内容脱敏设计 §8）：applied = 该请求挂载了非默认安全
	// 策略（与是否命中无关）；piiHits 按规则 label 计数（无任何原文），仅命
	// 中数 > 0 时非空（omitempty 不写）。gatewayusage.UsageRecordInput 自
	// 2026-11-09 T188 起是本类型的别名，两处字段与 tag 由编译期保证一致。
	SecurityPolicyApplied            bool           `json:"securityPolicyApplied"`
	PIIHits                          map[string]int `json:"piiHits,omitempty"`
	AccountID                        string         `json:"accountId,omitempty"`
	AccountOwnerSystemAccountID      string         `json:"accountOwnerSystemAccountId,omitempty"`
	GroupOwnerSystemAccountID        string         `json:"groupOwnerSystemAccountId,omitempty"`
	AccountAccessType                string         `json:"accountAccessType,omitempty"`
	GroupAccessType                  string         `json:"groupAccessType,omitempty"`
	AccountAuthorizationID           string         `json:"accountAuthorizationId,omitempty"`
	AccountAuthorizationSourceType   string         `json:"accountAuthorizationSourceType,omitempty"`
	AccountAuthorizationSourceTeamID string         `json:"accountAuthorizationSourceTeamId,omitempty"`
	GroupAuthorizationID             string         `json:"groupAuthorizationId,omitempty"`
	GroupAuthorizationSourceType     string         `json:"groupAuthorizationSourceType,omitempty"`
	GroupAuthorizationSourceTeamID   string         `json:"groupAuthorizationSourceTeamId,omitempty"`
	Endpoint                         string         `json:"endpoint,omitempty"`
	ProviderCode                     string         `json:"providerCode,omitempty"`
	ProviderProtocolProfileID        string         `json:"providerProtocolProfileId,omitempty"`
	UsageSemantic                    string         `json:"usageSemantic,omitempty"`
	Model                            string         `json:"model,omitempty"`
	UpstreamModel                    string         `json:"upstreamModel,omitempty"`
	UpstreamResponseModel            string         `json:"upstreamResponseModel,omitempty"`
	PricingModel                     string         `json:"pricingModel,omitempty"`
	// PricingStatus / PricingStatusReason 是统一计价 resolver 的四级结论
	// （exact/series/brand/free/unpriced/catalog_error）；历史记录为空 = NULL。
	PricingStatus            string `json:"pricingStatus,omitempty"`
	PricingStatusReason      string `json:"pricingStatusReason,omitempty"`
	RequestedServiceTier     string `json:"requestedServiceTier,omitempty"`
	EffectiveServiceTier     string `json:"effectiveServiceTier,omitempty"`
	ReportedServiceTier      string `json:"reportedServiceTier,omitempty"`
	BilledServiceTier        string `json:"billedServiceTier,omitempty"`
	RequestedReasoningEffort string `json:"requestedReasoningEffort,omitempty"`
	EffectiveReasoningEffort string `json:"effectiveReasoningEffort,omitempty"`
	PricingSnapshot          any    `json:"pricingSnapshot,omitempty"`
	ModelMappingApplied      *bool  `json:"modelMappingApplied,omitempty"`
	ModelMappingSource       string `json:"modelMappingSource,omitempty"`
	// ModelMatchMode 是本次命中的声明模式（exact/prefix；直连与映射源共用，
	// 配合 ModelMappingApplied 还原解析路径）。历史行为空 = NULL 未知。
	ModelMatchMode         string   `json:"modelMatchMode,omitempty"`
	SourceEndpointFamily   string   `json:"sourceEndpointFamily,omitempty"`
	UpstreamEndpointFamily string   `json:"upstreamEndpointFamily,omitempty"`
	Stream                 *bool    `json:"stream,omitempty"`
	StatusCode             *int     `json:"statusCode,omitempty"`
	Success                bool     `json:"success"`
	FailureAttribution     string   `json:"failureAttribution,omitempty"`
	FirstTokenMs           *int     `json:"firstTokenMs,omitempty"`
	DurationMs             *int     `json:"durationMs,omitempty"`
	InputTokens            *int     `json:"inputTokens,omitempty"`
	OutputTokens           *int     `json:"outputTokens,omitempty"`
	CacheReadTokens        *int     `json:"cacheReadTokens,omitempty"`
	CacheReadCostUsd       *float64 `json:"cacheReadCostUsd,omitempty"`
	CacheWriteTokens       *int     `json:"cacheWriteTokens,omitempty"`
	CacheWrite1hTokens     *int     `json:"cacheWrite1hTokens,omitempty"`
	CacheWriteCostUsd      *float64 `json:"cacheWriteCostUsd,omitempty"`
	ThinkingTokens         *int     `json:"thinkingTokens,omitempty"`
	InputImageTokens       *int     `json:"inputImageTokens,omitempty"`
	OutputImageTokens      *int     `json:"outputImageTokens,omitempty"`
	InputAudioTokens       *int     `json:"inputAudioTokens,omitempty"`
	OutputAudioTokens      *int     `json:"outputAudioTokens,omitempty"`
	OutputImageCount       *int     `json:"outputImageCount,omitempty"`
	// M1 同步音频计量（音频设计 §10）：TTS 输入字符数、STT 音频秒数与
	// usage_missing 标记（上游无 usage 回报也无 duration）。
	// M2 视频计量（媒体设计 §10）：OutputVideoSeconds 是视频任务输出秒数。
	// 统一媒体模板（非对话媒体统一计费设计 §6.1）：VideoCalls 是视频按次
	// 计量（任务粒度 1）；ResolutionTier 是计量层选定档位；
	// QuantitySource 是数量来源（upstream/request/request_media/
	// gateway_parse/default/estimated）。
	TtsInputChars      *int64   `json:"ttsInputChars,omitempty"`
	AudioInputSeconds  *float64 `json:"audioInputSeconds,omitempty"`
	OutputVideoSeconds *float64 `json:"outputVideoSeconds,omitempty"`
	VideoCalls         *float64 `json:"videoCalls,omitempty"`
	ResolutionTier     string   `json:"resolutionTier,omitempty"`
	QuantitySource     string   `json:"quantitySource,omitempty"`
	UsageMissing       bool     `json:"usageMissing,omitempty"`
	CostUsd            *float64 `json:"costUsd,omitempty"`
	ErrorCode          string   `json:"errorCode,omitempty"`
	ErrorMessage       string   `json:"errorMessage,omitempty"`
	RequestSnapshot    any      `json:"requestSnapshot,omitempty"`
	ResponseSnapshot   any      `json:"responseSnapshot,omitempty"`
	CreatedAt          string   `json:"createdAt,omitempty"`
}

// UsageFailureAttribution mirrors the Node union.
type UsageFailureAttribution = string

// Failure attribution values (usage-records.repository.ts).
const (
	FailureAttributionAccountUpstream   UsageFailureAttribution = "account_upstream"
	FailureAttributionAccountDependency UsageFailureAttribution = "account_dependency"
	// FailureAttributionProxyLink 标记代理链路建立或代理准备失败，
	// 不作为账户上游/依赖质量负样本（T322）。
	FailureAttributionProxyLink        UsageFailureAttribution = "proxy_link"
	FailureAttributionOpaqueUpstream   UsageFailureAttribution = "opaque_upstream"
	FailureAttributionGatewayCapacity  UsageFailureAttribution = "gateway_capacity"
	FailureAttributionGatewayPolicy    UsageFailureAttribution = "gateway_policy"
	FailureAttributionDownstreamClosed UsageFailureAttribution = "downstream_closed"
)

// Usage traffic source values (usage-records.repository.ts). Invalid values
// are rejected with the Node copy "使用记录来源无效".
const (
	TrafficSourceGateway             = "gateway"
	TrafficSourceManualAccountTest   = "manual_account_test"
	TrafficSourceAccountHealthCheck  = "account_health_check"
	TrafficSourceRuntimeRecoveryProb = "runtime_recovery_probe"
	TrafficSourceCooldownRetest      = "cooldown_retest"
	TrafficSourceHybridScoring       = "hybrid_scoring"
	TrafficSourceHybridQualityScore  = "hybrid_quality_scoring"
)

// Usage access scope discriminator values.
const (
	AccountAccessTypeOwner             = "owner"
	AccountAccessTypeAccountAuthorized = "account_authorized"
	AccountAccessTypeGroupAuthorized   = "group_authorized"
	GroupAccessTypeOwner               = "owner"
	GroupAccessTypeAuthorized          = "authorized"
)

// AuthorizationSourceTypeManual / AuthorizationSourceTypeTeam mirror
// ResourceAuthorizationSourceType.
const (
	AuthorizationSourceTypeManual = "manual"
	AuthorizationSourceTypeTeam   = "team"
)

// Clock ports the injected time source (Node Date.now / new Date()).
// 统一签名收敛到 shared/platform/timeclock（类型别名，调用点零改动）。
type Clock = timeclock.Clock

// SystemClock reads the wall clock.
type SystemClock = timeclock.SystemClock

// ClockFunc adapts a function to Clock（nil 时退回 SystemClock）。
type ClockFunc = timeclock.ClockFunc

// UsageRecordIDFactory ports generateUsageRecordId(createdAt, entropy)
// with the entropy bounded to one argument, mirroring the G17 port shape so
// the G20 adapter stays mechanical. The concrete id format lives in
// shards.go.
type UsageRecordIDFactory interface {
	GenerateUsageRecordID(createdAt string) string
}

// IDFactoryFunc adapts a function to UsageRecordIDFactory.
type IDFactoryFunc func(createdAt string) string

// GenerateUsageRecordID implements UsageRecordIDFactory.
func (f IDFactoryFunc) GenerateUsageRecordID(createdAt string) string { return f(createdAt) }

// NewRandomUUID mirrors randomUUID(): a random RFC 4122 version-4 UUID
// string (Node node:crypto randomUUID).
func NewRandomUUID() string {
	bytes := make([]byte, 16)
	if _, err := crand.Read(bytes); err != nil {
		panic(err)
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(bytes)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

// Ctx is the dispatch context alias keeping signatures compact.
type Ctx = context.Context

// NormalizeUsageRecordInput mirrors normalizeUsageRecordInput
// (record-queue.service.ts): stable id/createdAt, bounded snapshots and the
// account/group scope integrity rules. Byte-for-byte the same contract as
// gateway/internal/gatewayusage NormalizeUsageRecordInput.
func NormalizeUsageRecordInput(input UsageRecordInput, clock Clock, idFactory UsageRecordIDFactory) (UsageRecordInput, error) {
	createdAt := input.CreatedAt
	if createdAt == "" {
		createdAt = clock.Now().UTC().Format(timeRFC3339Millis)
	} else {
		normalized, err := timefmt.RequiredRFC3339Instant(createdAt, "使用记录 createdAt")
		if err != nil {
			return UsageRecordInput{}, err
		}
		createdAt = normalized
	}
	normalized := input
	normalized.CreatedAt = createdAt
	if normalized.ID == "" && idFactory != nil {
		normalized.ID = idFactory.GenerateUsageRecordID(createdAt)
	}
	normalized.RequestSnapshot = BoundUsageRecordSnapshot(input.RequestSnapshot)
	normalized.ResponseSnapshot = BoundUsageRecordSnapshot(input.ResponseSnapshot)

	// SecurityPolicyApplied / PIIHits 照 CompactionExpected 先例随结构拷贝透
	// 传；PIIHits nil/空 map 归一为 nil（gateway 侧 omitempty 保证 spool JSON
	// 永不出现空 map，此处只对进程内直调者做同形归一，不改变 wire 契约）。
	normalized.PIIHits = nil
	if len(input.PIIHits) > 0 {
		normalized.PIIHits = input.PIIHits
	}

	// Account scope integrity.
	accountID := normalizedUsageScopeValue(input.AccountID)
	accountOwnerSystemAccountID := normalizedUsageScopeValue(input.AccountOwnerSystemAccountID)
	accountAccessType := normalizedAccountAccessType(input.AccountAccessType)
	accountAuthorizationID := ""
	if accountAccessType == AccountAccessTypeAccountAuthorized {
		accountAuthorizationID = normalizedUsageScopeValue(input.AccountAuthorizationID)
	}
	accountAuthorizationSourceType := normalizedAuthorizationSourceType(input.AccountAuthorizationSourceType)
	accountAuthorizationSourceTeamID := normalizedUsageScopeValue(input.AccountAuthorizationSourceTeamID)
	if accountID == "" || accountOwnerSystemAccountID == "" || accountAccessType == "" ||
		(accountAccessType == AccountAccessTypeAccountAuthorized && accountAuthorizationID == "") ||
		(accountAuthorizationID != "" && !authorizationSourcePairIsValid(accountAuthorizationSourceType, accountAuthorizationSourceTeamID)) {
		normalized.AccountID = ""
		normalized.AccountOwnerSystemAccountID = ""
		normalized.AccountAccessType = ""
		normalized.AccountAuthorizationID = ""
		normalized.AccountAuthorizationSourceType = ""
		normalized.AccountAuthorizationSourceTeamID = ""
	} else {
		normalized.AccountID = accountID
		normalized.AccountOwnerSystemAccountID = accountOwnerSystemAccountID
		normalized.AccountAccessType = accountAccessType
		normalized.AccountAuthorizationID = accountAuthorizationID
		if accountAuthorizationID != "" {
			normalized.AccountAuthorizationSourceType = accountAuthorizationSourceType
			normalized.AccountAuthorizationSourceTeamID = accountAuthorizationSourceTeamID
		} else {
			normalized.AccountAuthorizationSourceType = ""
			normalized.AccountAuthorizationSourceTeamID = ""
		}
	}

	// Group scope integrity.
	groupID := normalizedUsageScopeValue(input.GroupID)
	groupOwnerSystemAccountID := normalizedUsageScopeValue(input.GroupOwnerSystemAccountID)
	groupAccessType := normalizedGroupAccessType(input.GroupAccessType)
	groupAuthorizationID := ""
	if groupAccessType == GroupAccessTypeAuthorized {
		groupAuthorizationID = normalizedUsageScopeValue(input.GroupAuthorizationID)
	}
	groupAuthorizationSourceType := normalizedAuthorizationSourceType(input.GroupAuthorizationSourceType)
	groupAuthorizationSourceTeamID := normalizedUsageScopeValue(input.GroupAuthorizationSourceTeamID)
	if groupID == "" || groupOwnerSystemAccountID == "" || groupAccessType == "" ||
		(groupAccessType == GroupAccessTypeAuthorized && groupAuthorizationID == "") ||
		(groupAuthorizationID != "" && !authorizationSourcePairIsValid(groupAuthorizationSourceType, groupAuthorizationSourceTeamID)) {
		normalized.GroupID = ""
		normalized.GroupOwnerSystemAccountID = ""
		normalized.GroupAccessType = ""
		normalized.GroupAuthorizationID = ""
		normalized.GroupAuthorizationSourceType = ""
		normalized.GroupAuthorizationSourceTeamID = ""
	} else {
		normalized.GroupID = groupID
		normalized.GroupOwnerSystemAccountID = groupOwnerSystemAccountID
		normalized.GroupAccessType = groupAccessType
		normalized.GroupAuthorizationID = groupAuthorizationID
		if groupAuthorizationID != "" {
			normalized.GroupAuthorizationSourceType = groupAuthorizationSourceType
			normalized.GroupAuthorizationSourceTeamID = groupAuthorizationSourceTeamID
		} else {
			normalized.GroupAuthorizationSourceType = ""
			normalized.GroupAuthorizationSourceTeamID = ""
		}
	}

	// A group_authorized account requires a fully resolved authorized group.
	if normalized.AccountAccessType == AccountAccessTypeGroupAuthorized &&
		(normalized.GroupID == "" || normalized.GroupAccessType != GroupAccessTypeAuthorized || normalized.GroupAuthorizationID == "") {
		normalized.AccountID = ""
		normalized.AccountOwnerSystemAccountID = ""
		normalized.AccountAccessType = ""
		normalized.AccountAuthorizationID = ""
		normalized.AccountAuthorizationSourceType = ""
		normalized.AccountAuthorizationSourceTeamID = ""
	}
	return normalized, nil
}

func normalizedUsageScopeValue(value string) string {
	return strings.TrimSpace(value)
}

func normalizedAccountAccessType(value string) string {
	switch value {
	case AccountAccessTypeOwner, AccountAccessTypeAccountAuthorized, AccountAccessTypeGroupAuthorized:
		return value
	}
	return ""
}

func normalizedGroupAccessType(value string) string {
	switch value {
	case GroupAccessTypeOwner, GroupAccessTypeAuthorized:
		return value
	}
	return ""
}

func normalizedAuthorizationSourceType(value string) string {
	switch value {
	case AuthorizationSourceTypeManual, AuthorizationSourceTypeTeam:
		return value
	}
	return ""
}

func authorizationSourcePairIsValid(sourceType, sourceTeamID string) bool {
	if sourceType == AuthorizationSourceTypeTeam {
		return sourceTeamID != ""
	}
	return sourceTeamID == ""
}

// Snapshot bounding limits (record-queue.service.ts).
const (
	usageSnapshotMaxBytes       = 64 * 1024
	usageSnapshotMaxStringBytes = 16 * 1024
	usageSnapshotMaxArrayItems  = 50
	usageSnapshotMaxObjectKeys  = 80
	usageSnapshotMaxDepth       = 6
)

type snapshotBoundContext struct {
	depth     int
	bytes     int
	truncated bool
	seen      *identitySet
}

// BoundUsageRecordSnapshot mirrors boundUsageRecordSnapshot: bound a
// JSON-like snapshot to the persisted size budget, marking truncations
// inline exactly like the Node walk.
func BoundUsageRecordSnapshot(value any) any {
	if value == nil {
		return nil
	}
	return boundSnapshotValue(value, &snapshotBoundContext{seen: newIdentitySet()})
}

func boundSnapshotValue(value any, context *snapshotBoundContext) any {
	if context.bytes >= usageSnapshotMaxBytes {
		context.truncated = true
		return "[truncated]"
	}
	switch typed := value.(type) {
	case nil:
		context.bytes += 8
		return nil
	case string:
		return boundSnapshotString(typed, context)
	case bool, int, int64, float64, uint64:
		context.bytes += 8
		return value
	case []byte:
		counted := len(typed)
		if counted > usageSnapshotMaxStringBytes {
			counted = usageSnapshotMaxStringBytes
		}
		context.bytes += counted
		buffer := NewOrderedObject()
		buffer.Set("_buffer", true)
		buffer.Set("bytes", len(typed))
		buffer.Set("truncated", len(typed) > usageSnapshotMaxStringBytes)
		return buffer
	case time.Time:
		return boundSnapshotString(typed.UTC().Format(timeRFC3339Millis), context)
	case []any:
		return boundSnapshotArray(typed, context)
	case *OrderedObject:
		return boundSnapshotOrderedObject(value, typed, context)
	case orderedObjectView:
		return boundSnapshotOrderedObject(value, typed, context)
	case map[string]any:
		if context.seen.add(value) {
			return "[circular]"
		}
		if context.depth >= usageSnapshotMaxDepth {
			context.truncated = true
			return "[depth_truncated]"
		}
		output := NewOrderedObject()
		visited := 0
		truncatedByKeyLimit := false
		for _, key := range sortedMapKeys(typed) {
			if visited >= usageSnapshotMaxObjectKeys {
				truncatedByKeyLimit = true
				break
			}
			context.bytes += boundedStringByteLength(key, usageSnapshotMaxBytes-context.bytes) + 4
			context.depth++
			output.Set(key, boundSnapshotValue(typed[key], context))
			context.depth--
			visited++
			if context.bytes >= usageSnapshotMaxBytes {
				break
			}
		}
		if truncatedByKeyLimit || context.truncated || context.bytes >= usageSnapshotMaxBytes {
			output.Set("_truncated", true)
		}
		return output
	default:
		if bounded, ok := boundSnapshotStruct(value, context); ok {
			return bounded
		}
		return boundSnapshotString(displayString(value), context)
	}
}

// orderedObjectView 是跨包有序对象的只读契约。usage 快照在 gatewayusage
// 层已归一化为 *gatewayusage.OrderedObject；该类型与 usagewriter 的
// OrderedObject 不同（字段未导出），若落到 default 的结构体反射分支会被
// 当成空结构体，request/response 快照落库即变成 {}（T235）。
type orderedObjectView interface {
	Keys() []string
	Get(string) any
}

func boundSnapshotOrderedObject(value any, object orderedObjectView, context *snapshotBoundContext) any {
	rv := reflect.ValueOf(object)
	if rv.Kind() == reflect.Ptr && rv.IsNil() {
		return nil
	}
	if context.seen.add(value) {
		return "[circular]"
	}
	if context.depth >= usageSnapshotMaxDepth {
		context.truncated = true
		return "[depth_truncated]"
	}
	output := NewOrderedObject()
	visited := 0
	truncatedByKeyLimit := false
	for _, key := range object.Keys() {
		if visited >= usageSnapshotMaxObjectKeys {
			truncatedByKeyLimit = true
			break
		}
		context.bytes += boundedStringByteLength(key, usageSnapshotMaxBytes-context.bytes) + 4
		context.depth++
		output.Set(key, boundSnapshotValue(object.Get(key), context))
		context.depth--
		visited++
		if context.bytes >= usageSnapshotMaxBytes {
			break
		}
	}
	if truncatedByKeyLimit || context.truncated || context.bytes >= usageSnapshotMaxBytes {
		output.Set("_truncated", true)
	}
	return output
}

// boundSnapshotStruct walks typed struct snapshots with their JSON names in
// declaration order, the equivalent of the Node plain objects. Nil
// pointer/interface fields are skipped like undefined properties. Returns
// false for non-structs.
func boundSnapshotStruct(value any, context *snapshotBoundContext) (any, bool) {
	rv := reflect.ValueOf(value)
	for rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil, false
	}
	if context.seen.add(value) {
		return "[circular]", true
	}
	if context.depth >= usageSnapshotMaxDepth {
		context.truncated = true
		return "[depth_truncated]", true
	}
	if context.bytes >= usageSnapshotMaxBytes {
		context.truncated = true
		return "[truncated]", true
	}
	output := NewOrderedObject()
	rt := rv.Type()
	for index := 0; index < rt.NumField(); index++ {
		field := rt.Field(index)
		if field.PkgPath != "" {
			continue
		}
		name, keep := jsonFieldName(field)
		if !keep {
			continue
		}
		fieldValue := rv.Field(index)
		if (fieldValue.Kind() == reflect.Ptr || fieldValue.Kind() == reflect.Interface) && fieldValue.IsNil() {
			continue
		}
		if context.bytes >= usageSnapshotMaxBytes {
			context.truncated = true
			output.Set("_truncated", true)
			return output, true
		}
		context.bytes += boundedStringByteLength(name, usageSnapshotMaxBytes-context.bytes) + 4
		context.depth++
		output.Set(name, boundSnapshotValue(exportFieldValue(fieldValue), context))
		context.depth--
	}
	if context.truncated || context.bytes >= usageSnapshotMaxBytes {
		output.Set("_truncated", true)
	}
	return output, true
}

func boundSnapshotArray(items []any, context *snapshotBoundContext) any {
	if context.seen.add(items) {
		return "[circular]"
	}
	if context.depth >= usageSnapshotMaxDepth {
		context.truncated = true
		return "[depth_truncated]"
	}
	output := make([]any, 0, len(items))
	for index := 0; index < len(items) && index < usageSnapshotMaxArrayItems; index++ {
		context.depth++
		output = append(output, boundSnapshotValue(items[index], context))
		context.depth--
		if context.bytes >= usageSnapshotMaxBytes {
			break
		}
	}
	if len(items) > len(output) {
		context.truncated = true
		output = append(output, "["+itoa(len(items)-len(output))+" items truncated]")
	}
	return output
}

func boundSnapshotString(value string, context *snapshotBoundContext) string {
	remaining := usageSnapshotMaxBytes - context.bytes
	if remaining < 0 {
		remaining = 0
	}
	limit := usageSnapshotMaxStringBytes
	if remaining < limit {
		limit = remaining
	}
	bytes := boundedStringByteLength(value, limit+1)
	if bytes <= limit {
		context.bytes += bytes
		return value
	}
	context.truncated = true
	suffix := "...[truncated " + itoa(bytes-limit) + " bytes]"
	prefixBytes := limit - len(suffix)
	if prefixBytes < 0 {
		prefixBytes = 0
	}
	truncated := sliceStringByUTF8Bytes(value, prefixBytes)
	context.bytes += boundedStringByteLength(truncated, prefixBytes) + len(suffix)
	return truncated + suffix
}

func displayString(value any) string {
	switch text := value.(type) {
	case nil:
		return "undefined"
	case string:
		return text
	case fmt.Stringer:
		return text.String()
	default:
		return fmt.Sprintf("%v", value)
	}
}

// EstimateUsageRecordBytes mirrors estimateUsageRecordBytes:
// estimateJsonLikeBytes(input, maxBytes=queueMax+1) + 256. The queue byte
// budget is supplied by the writer config (Node
// runtimeConfig.background.usageRecordQueueMaxMb).
func EstimateUsageRecordBytes(input UsageRecordInput, queueMaxBytes int) int {
	return EstimateJSONLikeBytes(input, EstimateJSONLikeBytesOptions{
		MaxBytes: queueMaxBytes + 1,
		MaxNodes: 0,
	}) + 256
}
