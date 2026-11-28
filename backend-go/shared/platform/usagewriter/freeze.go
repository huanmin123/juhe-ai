package usagewriter

import (
	"math"
	"strconv"
	"strings"
)

// pricing freeze（计价快照冻结时点）语义移植，对照：
//   - backend/src/storage/usage-records.repository.ts
//     freezeUsageRecordPricingFactsAsync / enrichSingleUsageRecordPricingAsync
//     / usageRecordPricingSnapshotForWrite / hasUsageRecordPricingSnapshotFact
//   - gateway/internal/pricing（C03，只读参考）：定价算法留在 pricing 包，
//     本包通过 CatalogPricing port 调用；冻结语义是"记录在写入/入队时点
//     定价一次，冻结的 pricingSnapshot 之后不再按未来目录重新解释"。
//
// 解冻面（读侧）按 Node withCostBreakdown 契约：优先用冻结快照，缺失时才
// 走 fallback（multiplier=1、serviceTierPricingSource='unknown'）。

// CostBreakdown mirrors ProviderCostBreakdown
// (model-pricing/provider-billing.types.ts)，字段与
// gateway/internal/pricing.CostBreakdown 对齐；nil 指针表示 Node undefined。
// JSON tag 与 Node 序列化一致，落库为 cost_breakdown_snapshot_json。
type CostBreakdown struct {
	Currency       string         `json:"currency,omitempty"`
	BillingPolicy  string         `json:"billingPolicy,omitempty"`
	LineItems      []CostLineItem `json:"lineItems,omitempty"`
	InputCostUsd   *float64       `json:"inputCostUsd,omitempty"`
	OutputCostUsd  *float64       `json:"outputCostUsd,omitempty"`
	InputUsdPer1M  *float64       `json:"inputUsdPer1M,omitempty"`
	OutputUsdPer1M *float64       `json:"outputUsdPer1M,omitempty"`

	CacheReadCostUsd   *float64 `json:"cacheReadCostUsd,omitempty"`
	CacheReadUsdPer1M  *float64 `json:"cacheReadUsdPer1M,omitempty"`
	CacheWriteCostUsd  *float64 `json:"cacheWriteCostUsd,omitempty"`
	CacheWriteUsdPer1M *float64 `json:"cacheWriteUsdPer1M,omitempty"`

	CacheWrite1hCostUsd  *float64 `json:"cacheWrite1hCostUsd,omitempty"`
	CacheWrite1hUsdPer1M *float64 `json:"cacheWrite1hUsdPer1M,omitempty"`
	ThinkingTokens       *float64 `json:"thinkingTokens,omitempty"`

	InputImageCostUsd      *float64 `json:"inputImageCostUsd,omitempty"`
	OutputImageCostUsd     *float64 `json:"outputImageCostUsd,omitempty"`
	InputImageUsdPer1M     *float64 `json:"inputImageUsdPer1M,omitempty"`
	OutputImageUsdPer1M    *float64 `json:"outputImageUsdPer1M,omitempty"`
	InputAudioCostUsd      *float64 `json:"inputAudioCostUsd,omitempty"`
	OutputAudioCostUsd     *float64 `json:"outputAudioCostUsd,omitempty"`
	InputAudioUsdPer1M     *float64 `json:"inputAudioUsdPer1M,omitempty"`
	OutputAudioUsdPer1M    *float64 `json:"outputAudioUsdPer1M,omitempty"`
	OutputImageUnitCostUsd *float64 `json:"outputImageUnitCostUsd,omitempty"`
	OutputUsdPerImage      *float64 `json:"outputUsdPerImage,omitempty"`

	AccountChargeUsd *float64 `json:"accountChargeUsd,omitempty"`
	Multiplier       float64  `json:"multiplier"`
	// PricingStatus / PricingStatusReason 是本次计价的四级结论（exact/series/
	// brand/free/unpriced/catalog_error 与原因），随快照冻结；历史快照缺省。
	PricingStatus       string `json:"pricingStatus,omitempty"`
	PricingStatusReason string `json:"pricingStatusReason,omitempty"`
	// ServiceTierPricingSource mirrors the ProviderCostBreakdown discriminant:
	// default | tier_specific | multiplier | mixed | unknown.
	ServiceTierPricingSource string   `json:"serviceTierPricingSource"`
	ServiceTierMultiplier    *float64 `json:"serviceTierMultiplier,omitempty"`
}

// CostLineItem mirrors ProviderCostLineItem.
//
// Tier / BaseUnitPriceUsd / Multiplier / QuantitySource 是统一媒体模板
// （media_unified_v1）的行项扩展（非对话媒体统一计费设计 §6.2）：历史快照
// 读取不受影响；BaseUnitPriceUsd / Multiplier 用指针保留免费 0 价与 1.0
// 倍率（omitempty 不能丢 0/1）。
type CostLineItem struct {
	Key          string  `json:"key"`
	Kind         string  `json:"kind"`
	Label        string  `json:"label"`
	Quantity     float64 `json:"quantity"`
	Unit         string  `json:"unit"`
	UnitSize     float64 `json:"unitSize"`
	UnitPriceUsd float64 `json:"unitPriceUsd"`
	CostUsd      float64 `json:"costUsd"`

	Tier             string   `json:"tier,omitempty"`
	BaseUnitPriceUsd *float64 `json:"baseUnitPriceUsd,omitempty"`
	Multiplier       *float64 `json:"multiplier,omitempty"`
	QuantitySource   string   `json:"quantitySource,omitempty"`
}

// ServiceTierPricingSource 取值（provider-billing.types.ts）。
const (
	TierSourceDefault      = "default"
	TierSourceTierSpecific = "tier_specific"
	TierSourceMultiplier   = "multiplier"
	TierSourceMixed        = "mixed"
	TierSourceUnknown      = "unknown"
)

// PricingFacts 是一次目录计价的完整结论：pricing_model、四级状态/原因与
// 冻结计费快照。Breakdown 为 nil 表示该状态没有可结算行项（零维度、未定价
// 或目录故障）；状态本身仍必须落库。
type PricingFacts struct {
	PricingModel        string
	PricingStatus       string
	PricingStatusReason string
	Breakdown           *CostBreakdown
}

// CatalogPricing ports the pricing enrichment the writer needs from the
// unique shared resolver (shared/platform/usagepricing): one call resolves the
// actual outbound model to a platform catalog row and returns the frozen cost
// breakdown plus the four-level pricing status. Callers must not maintain a
// second candidate chain.
type CatalogPricing interface {
	ResolvePricing(ctx Ctx, providerCode string, systemAccountID string, upstreamModel string, requestedModel string, serviceTier string, input UsageRecordInput) PricingFacts
}

// HasCostDimension mirrors hasUsageRecordCostDimension.
//
// 统一媒体计费维度必须纳入（设计 §6.1）：TtsInputChars / AudioInputSeconds /
// OutputVideoSeconds / VideoCalls 任一在场都可能构成可计费用量；漏掉会让
// 冻结路径提前返回，既不生成行项也不落 cost_usd。
func HasCostDimension(input UsageRecordInput) bool {
	return input.InputTokens != nil ||
		input.OutputTokens != nil ||
		input.CacheReadTokens != nil ||
		input.CacheWriteTokens != nil ||
		input.CacheWrite1hTokens != nil ||
		input.InputImageTokens != nil ||
		input.OutputImageTokens != nil ||
		input.InputAudioTokens != nil ||
		input.OutputAudioTokens != nil ||
		input.OutputImageCount != nil ||
		input.TtsInputChars != nil ||
		input.AudioInputSeconds != nil ||
		input.OutputVideoSeconds != nil ||
		input.VideoCalls != nil
}

// HasPricingSnapshotFact mirrors hasUsageRecordPricingSnapshotFact.
func HasPricingSnapshotFact(input UsageRecordInput) bool {
	return HasCostDimension(input) ||
		finiteUsageNumber(input.CacheReadCostUsd) != nil ||
		finiteUsageNumber(input.CacheWriteCostUsd) != nil ||
		finiteUsageNumber(input.CostUsd) != nil
}

// finiteUsageNumber mirrors finiteUsageNumber.
func finiteUsageNumber(value *float64) *float64 {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return nil
	}
	return value
}

// EnrichUsageRecordPricing freezes the pricing facts at the write/enqueue
// instant through the unique catalog port. Missing pricing facts, provider
// code, or catalog leave the input unchanged; a failed catalog lookup still
// records pricing_status=catalog_error (the record is never dropped).
func EnrichUsageRecordPricing(ctx Ctx, input UsageRecordInput, catalog CatalogPricing) UsageRecordInput {
	if input.PricingSnapshot != nil {
		return input
	}
	if !HasPricingSnapshotFact(input) {
		return input
	}
	if input.ProviderCode == "" || catalog == nil {
		return input
	}
	providerCode := input.ProviderCode
	catalogSystemAccountID := firstNonEmpty(input.AccountOwnerSystemAccountID, input.SystemAccountID)
	upstreamModel := normalizeUsageRecordPricingModel(input.UpstreamModel)
	requestedModel := normalizeUsageRecordPricingModel(input.Model)
	existingPricingModel := normalizeUsageRecordPricingModel(input.PricingModel)

	facts := catalog.ResolvePricing(ctx, providerCode, catalogSystemAccountID, upstreamModel, requestedModel, serviceTierForWrite(input), input)
	enriched := input
	if existingPricingModel == "" && facts.PricingModel != "" {
		enriched.PricingModel = facts.PricingModel
	}
	if enriched.PricingStatus == "" && facts.PricingStatus != "" {
		enriched.PricingStatus = facts.PricingStatus
	}
	if enriched.PricingStatusReason == "" && facts.PricingStatusReason != "" {
		enriched.PricingStatusReason = facts.PricingStatusReason
	}
	if facts.Breakdown == nil {
		applyUnpricedZeroAmounts(&enriched)
		return enriched
	}
	pricingSnapshot := facts.Breakdown
	if pricingSnapshot.PricingStatus == "" {
		pricingSnapshot.PricingStatus = enriched.PricingStatus
	}
	if pricingSnapshot.PricingStatusReason == "" {
		pricingSnapshot.PricingStatusReason = enriched.PricingStatusReason
	}
	if enriched.CacheReadCostUsd == nil && enriched.CacheReadTokens != nil {
		enriched.CacheReadCostUsd = pricingSnapshot.CacheReadCostUsd
	}
	if enriched.CacheWriteCostUsd == nil && (enriched.CacheWriteTokens != nil || enriched.CacheWrite1hTokens != nil) {
		enriched.CacheWriteCostUsd = sumOptionalCosts(pricingSnapshot.CacheWriteCostUsd, pricingSnapshot.CacheWrite1hCostUsd)
		if enriched.CacheWriteCostUsd == nil && (pricingSnapshot.CacheWriteUsdPer1M != nil || pricingSnapshot.CacheWrite1hUsdPer1M != nil) {
			zero := 0.0
			enriched.CacheWriteCostUsd = &zero
		}
	}
	if enriched.CostUsd == nil {
		enriched.CostUsd = pricingSnapshot.AccountChargeUsd
	}
	enriched.PricingSnapshot = pricingSnapshot
	return enriched
}

// applyUnpricedZeroAmounts：未定价/目录故障的本次金额记 0（不是 NULL），
// 有计量但无价的缓存成本同样归零；usage_missing 不由本函数设置。
func applyUnpricedZeroAmounts(input *UsageRecordInput) {
	if input == nil {
		return
	}
	if input.PricingStatus != "unpriced" && input.PricingStatus != "catalog_error" {
		return
	}
	zero := 0.0
	if input.CostUsd == nil {
		input.CostUsd = &zero
	}
	if input.CacheReadTokens != nil && input.CacheReadCostUsd == nil {
		input.CacheReadCostUsd = &zero
	}
	if (input.CacheWriteTokens != nil || input.CacheWrite1hTokens != nil) && input.CacheWriteCostUsd == nil {
		input.CacheWriteCostUsd = &zero
	}
}

// FreezeUsageRecordPricingFacts mirrors freezeUsageRecordPricingFactsAsync:
// the freeze-time (入队时点) pricing snapshot. An already frozen snapshot is
// kept untouched (frozen facts are never re-interpreted against a future
// catalog); records without pricing facts pass through; otherwise the
// snapshot is enriched/enrolled once at this instant.
func FreezeUsageRecordPricingFacts(ctx Ctx, input UsageRecordInput, catalog CatalogPricing) UsageRecordInput {
	if !HasPricingSnapshotFact(input) {
		return input
	}
	enriched := EnrichUsageRecordPricing(ctx, input, catalog)
	if enriched.PricingSnapshot != nil {
		return enriched
	}
	pricingSnapshot := PricingSnapshotForWrite(ctx, enriched, catalog)
	if pricingSnapshot == nil {
		return enriched
	}
	enriched.PricingSnapshot = pricingSnapshot
	return enriched
}

// PricingSnapshotForWrite mirrors usageRecordPricingSnapshotForWrite: an
// existing snapshot wins; records without pricing facts produce none;
// otherwise the deterministic fallback applies (PG 形态恒不尝试 catalog
// snapshot，镜像 Node `databaseDriver !== 'postgres'` 守卫的恒假臂).
func PricingSnapshotForWrite(ctx Ctx, input UsageRecordInput, catalog CatalogPricing) *CostBreakdown {
	if input.PricingSnapshot != nil {
		if snapshot, ok := input.PricingSnapshot.(*CostBreakdown); ok {
			return snapshot
		}
		return nil
	}
	if !HasPricingSnapshotFact(input) {
		return nil
	}
	return FallbackPricingSnapshot(input)
}

// serviceTierForWrite mirrors the Node service tier fallback chain
// billed ?? reported ?? effective ?? requested.
func serviceTierForWrite(input UsageRecordInput) string {
	return firstNonEmpty(input.BilledServiceTier, input.ReportedServiceTier, input.EffectiveServiceTier, input.RequestedServiceTier)
}

// FallbackPricingSnapshot mirrors the Node deterministic fallback:
// { cacheReadCostUsd, cacheWriteCostUsd, thinkingTokens, accountChargeUsd,
// multiplier: 1, serviceTierPricingSource: 'unknown' }.
func FallbackPricingSnapshot(input UsageRecordInput) *CostBreakdown {
	var thinkingTokens *float64
	if input.ThinkingTokens != nil {
		value := float64(*input.ThinkingTokens)
		thinkingTokens = &value
	}
	return &CostBreakdown{
		CacheReadCostUsd:         finiteUsageNumber(input.CacheReadCostUsd),
		CacheWriteCostUsd:        finiteUsageNumber(input.CacheWriteCostUsd),
		ThinkingTokens:           thinkingTokens,
		AccountChargeUsd:         finiteUsageNumber(input.CostUsd),
		Multiplier:               1,
		PricingStatus:            input.PricingStatus,
		PricingStatusReason:      input.PricingStatusReason,
		ServiceTierPricingSource: TierSourceUnknown,
	}
}

// normalizeUsageRecordPricingModel mirrors normalizeUsageRecordPricingModel.
func normalizeUsageRecordPricingModel(value string) string {
	normalized := strings.TrimSpace(value)
	return normalized
}

// sumOptionalCosts mirrors sumOptionalCosts: sum defined parts rounded to 10
// decimals; no defined part stays undefined.
func sumOptionalCosts(values ...*float64) *float64 {
	any := false
	total := 0.0
	for _, value := range values {
		if value == nil {
			continue
		}
		any = true
		total += *value
	}
	if !any {
		return nil
	}
	rounded := roundCost(total)
	return &rounded
}

// roundCost mirrors Number(value.toFixed(10)).
func roundCost(value float64) float64 {
	return fixedNumber(value, 10)
}

// fixedNumber mirrors Number(value.toFixed(digits)).
func fixedNumber(value float64, digits int) float64 {
	converted, err := strconv.ParseFloat(strconv.FormatFloat(value, 'f', digits, 64), 64)
	if err != nil {
		return value
	}
	return converted
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
