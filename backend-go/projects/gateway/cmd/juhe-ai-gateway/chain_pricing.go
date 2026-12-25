package main

// chain_pricing.go：网关同步/配额/媒体/演练场的唯一计价入口。
//
// 所有路径都读运行时目录的跨 vendor 平台行（AllVendors），转换成
// usagepricing.CatalogPriceRow 后调用 shared/platform/usagepricing.ResolvePrice
// 四级 resolver；计费规则由 usagepricing/billing 唯一引擎执行。本文件不再
// 维护候选链、别名或第二套系列规则。

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayquota"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing"
	pricing "github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// gatewayusagePricingCostInput aliases the frozen usage pricing input so the
// adapter bodies read against the same shape gatewayusage freezes.
type gatewayusagePricingCostInput = gatewayusage.PricingCostInput

// chainCatalogLookupTimeout bounds one synchronous catalog lookup.
const chainCatalogLookupTimeout = 10 * time.Second

// chainPricingRowsTTL 是跨 vendor 计价目录行的进程内短缓存：运行时目录本身
// 已有 TTL，这里只消除同一次收尾/重试的重复行转换。
const chainPricingRowsTTL = time.Second

type chainPricingResolver struct {
	cache *gatewayruntimecache.Service

	mu        sync.Mutex
	rows      []usagepricing.CatalogPriceRow
	expiresAt time.Time
	now       func() time.Time
}

func newChainPricingResolver(cache *gatewayruntimecache.Service) *chainPricingResolver {
	return &chainPricingResolver{cache: cache, now: time.Now}
}

// resolve 加载平台目录（builtin/global、含 disabled/draft 供状态诊断）并执行
// 四级 resolver。目录读取失败返回 catalog_error 结论与原始 error。
func (r *chainPricingResolver) resolve(ctx context.Context, input gatewayusagePricingCostInput) (usagepricing.PriceResolution, error) {
	if r == nil || r.cache == nil {
		return usagepricing.CatalogReadErrorResolution(), errChainPricingUnavailable
	}
	rows, err := r.catalogRows(ctx)
	if err != nil {
		return usagepricing.CatalogReadErrorResolution(), err
	}
	return usagepricing.ResolvePrice(rows, priceQueryFromCostInput(input)), nil
}

var errChainPricingUnavailable = &chainPricingUnavailableError{}

type chainPricingUnavailableError struct{}

func (*chainPricingUnavailableError) Error() string { return "chain pricing resolver unavailable" }

func (r *chainPricingResolver) catalogRows(ctx context.Context) ([]usagepricing.CatalogPriceRow, error) {
	now := r.now()
	r.mu.Lock()
	if len(r.rows) > 0 && now.Before(r.expiresAt) {
		rows := r.rows
		r.mu.Unlock()
		return rows, nil
	}
	r.mu.Unlock()

	lookupCtx, cancel := context.WithTimeout(ctx, chainCatalogLookupTimeout)
	defer cancel()
	items, err := r.cache.ListCachedProviderModelCatalogAsync(lookupCtx, gatewayruntimecache.ModelCatalogListOptions{
		AllVendors:                 true,
		IncludeInactive:            true,
		IncludeUnpriced:            true,
		IncludeInvalidMediaPricing: true,
	})
	if err != nil {
		return nil, err
	}
	rows := chainCatalogPriceRows(items)
	r.mu.Lock()
	r.rows = rows
	r.expiresAt = now.Add(chainPricingRowsTTL)
	r.mu.Unlock()
	return rows, nil
}

// cachedRowsOnly 只读进程内目录行缓存（D-142 设计 §5.2 冻结适配器专用）：
// 命中返回行数据；未命中返回 false——调用方按"目录不可用"走 freeze 失败
// 路径，不触发目录查询（零独立回源）。
func (r *chainPricingResolver) cachedRowsOnly() ([]usagepricing.CatalogPriceRow, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rows) > 0 && r.now().Before(r.expiresAt) {
		return r.rows, true
	}
	return nil, false
}

// chainCostEstimator implements gatewayquota.CostEstimator over the unified
// resolver.
type chainCostEstimator struct {
	resolver *chainPricingResolver
}

func newChainCostEstimator(cache *gatewayruntimecache.Service) *chainCostEstimator {
	return &chainCostEstimator{resolver: newChainPricingResolver(cache)}
}

// EstimateCatalogCostUSD 返回本次请求的在途预留估价；ok=false 表示未定价/
// 目录故障，不建立预留（金额按 0）。
func (e *chainCostEstimator) EstimateCatalogCostUSD(ctx context.Context, input gatewayquota.CatalogCostInput) (float64, bool) {
	if e == nil || e.resolver == nil || strings.TrimSpace(input.Model) == "" {
		return 0, false
	}
	resolution, err := e.resolver.resolve(ctx, gatewayusagePricingCostInput{
		ProviderCode:    input.ProviderCode,
		SystemAccountID: input.SystemAccountID,
		Model:           input.Model,
		ServiceTier:     input.ServiceTier,
		InputTokens:     chainInt64ToIntPtr(input.InputTokens),
		OutputTokens:    chainInt64ToIntPtr(input.OutputTokens),
	})
	if err != nil || resolution.Breakdown == nil || resolution.Breakdown.AccountChargeUsd == nil {
		return 0, false
	}
	switch resolution.Status {
	case usagepricing.PricingStatusExact, usagepricing.PricingStatusSeries,
		usagepricing.PricingStatusBrand, usagepricing.PricingStatusFree:
		return *resolution.Breakdown.AccountChargeUsd, true
	default:
		return 0, false
	}
}

// chainUsagePricingCatalog implements gatewayusage.PricingCatalog over the
// unified resolver (one call per usage record finalization).
type chainUsagePricingCatalog struct {
	resolver *chainPricingResolver
}

func newChainUsagePricingCatalog(cache *gatewayruntimecache.Service) *chainUsagePricingCatalog {
	return &chainUsagePricingCatalog{resolver: newChainPricingResolver(cache)}
}

// FreezeCatalog 返回收尾时点定价冻结适配器（D-142 设计 §5.2，实现
// usagewriter.CatalogPricing）：与收尾解析 catalog 共享同一
// chainPricingResolver 实例及其进程内目录行缓存——同一收尾任务的解析（
// chain_usage.go:687/:727、:884 与 service.go resolveUsagePricingModel 四个
// 入口）已加载行数据，冻结只读缓存页，一次查询两用、零独立回源。
func (c *chainUsagePricingCatalog) FreezeCatalog() usagewriter.CatalogPricing {
	return &chainUsagePricingFreeze{resolver: c.resolver}
}

// chainUsagePricingFreeze 是 D-142 设计 §5.2 的冻结适配器：把
// usagewriter.FreezeUsageRecordPricingFacts 的目录访问收敛到解析链路已加载
// 的目录行上。缓存缺失（解析链路未命中/读取失败）= 目录不可用，直接返回
// catalog_error 结论——freeze.go 既有 fallback 完整路径接手（cost 0 +
// FallbackPricingSnapshot），适配器不自行查库。
type chainUsagePricingFreeze struct {
	resolver *chainPricingResolver
}

// ResolvePricing implements usagewriter.CatalogPricing.
func (f *chainUsagePricingFreeze) ResolvePricing(ctx context.Context, providerCode string, systemAccountID string, upstreamModel string, requestedModel string, serviceTier string, input usagewriter.UsageRecordInput) usagewriter.PricingFacts {
	rows, ok := f.resolver.cachedRowsOnly()
	if !ok {
		return usagewriter.PricingFacts{
			PricingStatus:       usagepricing.PricingStatusCatalogError,
			PricingStatusReason: usagepricing.PricingStatusReasonCatalogReadFailed,
		}
	}
	// 计价键对齐 chain_usage.go 完成路径 costModel 口径（upstreamModel 优先
	// 回落 requested；resolver 内部处理别名，最终规范名落 PricingModel）。
	costModel := upstreamModel
	if costModel == "" {
		costModel = requestedModel
	}
	query := usagepricing.PriceQuery{
		UpstreamModel: costModel,
		ProviderCode:  providerCode,
		ServiceTier:   serviceTier,
		Usage:         chainPriceUsageFromRecord(input),
	}
	resolution := usagepricing.ResolvePrice(rows, query)
	facts := usagewriter.PricingFacts{
		PricingModel:        resolution.PricingModel,
		PricingStatus:       resolution.Status,
		PricingStatusReason: resolution.Reason,
	}
	if resolution.Breakdown != nil {
		facts.Breakdown = chainPricingSnapshotFromBilling(resolution.Breakdown)
		// PricingStatus/PricingStatusReason 补齐（chain_media_video_settlement.go
		// :214-217 同款——共享 helper 本身不复制这两个字段）。
		facts.Breakdown.PricingStatus = resolution.Status
		facts.Breakdown.PricingStatusReason = resolution.Reason
	}
	return facts
}

// chainPriceUsageFromRecord 投影冻结记录计量维度到 resolver 查询（字段与
// priceQueryFromCostInput 同源：记录字段是 legacy 清理后的最终计费维度）。
func chainPriceUsageFromRecord(input usagewriter.UsageRecordInput) usagepricing.PriceUsage {
	return usagepricing.PriceUsage{
		InputTokens:        input.InputTokens,
		OutputTokens:       input.OutputTokens,
		CacheReadTokens:    input.CacheReadTokens,
		CacheWriteTokens:   input.CacheWriteTokens,
		CacheWrite1hTokens: input.CacheWrite1hTokens,
		ThinkingTokens:     input.ThinkingTokens,
		InputImageTokens:   input.InputImageTokens,
		OutputImageTokens:  input.OutputImageTokens,
		InputAudioTokens:   input.InputAudioTokens,
		OutputAudioTokens:  input.OutputAudioTokens,
		OutputImageCount:   input.OutputImageCount,
		TtsInputChars:      input.TtsInputChars,
		AudioInputSeconds:  input.AudioInputSeconds,
		OutputVideoSeconds: input.OutputVideoSeconds,
		VideoCalls:         input.VideoCalls,
		ResolutionTier:     input.ResolutionTier,
		QuantitySource:     input.QuantitySource,
	}
}

// ResolvePricing 执行四级解析并返回已落库形状的金额/状态事实。
func (c *chainUsagePricingCatalog) ResolvePricing(input gatewayusagePricingCostInput) gatewayusage.PricingFacts {
	return c.ResolvePricingContext(context.Background(), input)
}

func (c *chainUsagePricingCatalog) ResolvePricingContext(ctx context.Context, input gatewayusagePricingCostInput) gatewayusage.PricingFacts {
	if c == nil || c.resolver == nil || strings.TrimSpace(input.Model) == "" {
		return emptyPricingFacts()
	}
	resolution, err := c.resolver.resolve(ctx, input)
	if err != nil {
		return gatewayusage.PricingFacts{
			PricingStatus:       usagepricing.PricingStatusCatalogError,
			PricingStatusReason: usagepricing.PricingStatusReasonCatalogReadFailed,
			CostUsd:             zeroPricePtr(),
		}
	}
	facts := gatewayusage.PricingFacts{
		PricingModel:        resolution.PricingModel,
		PricingStatus:       resolution.Status,
		PricingStatusReason: resolution.Reason,
	}
	if resolution.Row != nil && resolution.Row.MediaPricing != nil {
		facts.HasMediaPricing = true
		facts.MediaPricing = resolution.Row.MediaPricing.Clone()
	}
	if resolution.Status == usagepricing.PricingStatusCatalogError &&
		resolution.Reason == usagepricing.PricingStatusReasonInvalidPricing {
		facts.MediaPricingInvalid = true
	}
	// 零计量（上游 2xx 无可解析 usage）不产生成本事实：金额保持 nil，由
	// chain 侧按 usage_missing 裁决；unpriced/catalog_error 仍显式记 0。
	if !chainHasAnyCostDimension(input) {
		applyUnpricedCosts(&facts, input)
		return facts
	}
	if resolution.Breakdown != nil {
		facts.CostUsd = resolution.Breakdown.AccountChargeUsd
		facts.CacheReadCostUsd = chainCacheReadCost(input, resolution.Breakdown)
		facts.CacheWriteCostUsd = chainCacheWriteCost(input, resolution.Breakdown)
		return facts
	}
	applyUnpricedCosts(&facts, input)
	return facts
}

// chainPricingSnapshotFromBilling 把网关 pricing.CostBreakdown 转为落库快照
// 结构（usagewriter.CostBreakdown）：行项的 tier/baseUnitPriceUsd/multiplier/
// quantitySource 与金额逐项保留，避免 usagepricing 按当前目录重算（AC-018）。
// D-142 设计 §5.2 从 chainMediaJobPricingSnapshot 提取的共享 helper：媒体结
// 算与收尾冻结适配器共用同款逐字段映射（PricingStatus/PricingStatusReason
// 不在本 helper 内复制，由调用方按 :214-217 形态补齐）。
func chainPricingSnapshotFromBilling(breakdown *pricing.CostBreakdown) *usagewriter.CostBreakdown {
	if breakdown == nil {
		return nil
	}
	out := &usagewriter.CostBreakdown{
		Currency:                 breakdown.Currency,
		BillingPolicy:            breakdown.BillingPolicy,
		InputCostUsd:             breakdown.InputCostUsd,
		OutputCostUsd:            breakdown.OutputCostUsd,
		InputUsdPer1M:            breakdown.InputUsdPer1M,
		OutputUsdPer1M:           breakdown.OutputUsdPer1M,
		CacheReadCostUsd:         breakdown.CacheReadCostUsd,
		CacheReadUsdPer1M:        breakdown.CacheReadUsdPer1M,
		CacheWriteCostUsd:        breakdown.CacheWriteCostUsd,
		CacheWriteUsdPer1M:       breakdown.CacheWriteUsdPer1M,
		CacheWrite1hCostUsd:      breakdown.CacheWrite1hCostUsd,
		CacheWrite1hUsdPer1M:     breakdown.CacheWrite1hUsdPer1M,
		ThinkingTokens:           breakdown.ThinkingTokens,
		InputImageCostUsd:        breakdown.InputImageCostUsd,
		OutputImageCostUsd:       breakdown.OutputImageCostUsd,
		InputImageUsdPer1M:       breakdown.InputImageUsdPer1M,
		OutputImageUsdPer1M:      breakdown.OutputImageUsdPer1M,
		InputAudioCostUsd:        breakdown.InputAudioCostUsd,
		OutputAudioCostUsd:       breakdown.OutputAudioCostUsd,
		InputAudioUsdPer1M:       breakdown.InputAudioUsdPer1M,
		OutputAudioUsdPer1M:      breakdown.OutputAudioUsdPer1M,
		OutputImageUnitCostUsd:   breakdown.OutputImageUnitCostUsd,
		OutputUsdPerImage:        breakdown.OutputUsdPerImage,
		AccountChargeUsd:         breakdown.AccountChargeUsd,
		Multiplier:               breakdown.Multiplier,
		ServiceTierPricingSource: string(breakdown.ServiceTierPricingSource),
		ServiceTierMultiplier:    breakdown.ServiceTierMultiplier,
	}
	for _, line := range breakdown.LineItems {
		out.LineItems = append(out.LineItems, usagewriter.CostLineItem{
			Key:              line.Key,
			Kind:             string(line.Kind),
			Label:            line.Label,
			Quantity:         line.Quantity,
			Unit:             line.Unit,
			UnitSize:         line.UnitSize,
			UnitPriceUsd:     line.UnitPriceUsd,
			CostUsd:          line.CostUsd,
			Tier:             line.Tier,
			BaseUnitPriceUsd: line.BaseUnitPriceUsd,
			Multiplier:       line.Multiplier,
			QuantitySource:   line.QuantitySource,
		})
	}
	return out
}

// ---- catalog row conversion ----

func chainCatalogPriceRows(items []gatewayruntimecache.ProviderModelCatalogItem) []usagepricing.CatalogPriceRow {
	rows := make([]usagepricing.CatalogPriceRow, 0, len(items))
	for index := range items {
		item := &items[index]
		upstream := strings.TrimSpace(item.UpstreamModel)
		if upstream == "" {
			upstream = strings.TrimSpace(item.Model)
		}
		if upstream == "" {
			continue
		}
		converted := chainCatalogPricing(item)
		if converted == nil {
			continue
		}
		converted.Model = upstream
		rows = append(rows, usagepricing.CatalogPriceRow{
			Pricing:       *converted,
			VendorCode:    item.ProviderCode,
			PublicModel:   item.Model,
			UpstreamModel: upstream,
			Scope:         item.Scope,
			Status:        item.Status,
		})
	}
	return rows
}

// chainCatalogPricing converts a runtime cache catalog row onto the billing
// engine shape. legacy 媒体秒/次/字符价的静态补齐只由
// shared/platform/usagepricing.ResolvePrice 的 priceableRows 承担（按
// upstream_model + vendor 同名 active 行补齐），此处不再预填第二份。
func chainCatalogPricing(item *gatewayruntimecache.ProviderModelCatalogItem) *pricing.Pricing {
	if item == nil {
		return nil
	}
	mediaPricingInvalid := item.MediaPricingInvalid
	var mediaPricing *mediapricing.Pricing
	if !mediaPricingInvalid && item.HasMediaPricing && len(item.MediaPricing) > 0 {
		mediaPricing, _ = mediapricing.Parse(item.MediaPricing)
		if mediaPricing == nil {
			mediaPricingInvalid = true
		}
	}
	releaseDate := ""
	if item.ReleaseDate != nil {
		releaseDate = *item.ReleaseDate
	}
	shutdownDate := ""
	if item.ShutdownDate != nil {
		shutdownDate = *item.ShutdownDate
	}
	return &pricing.Pricing{
		ProviderCode: item.ProviderCode,
		Model:        item.Model,
		Mode:         chainDerefString(item.Mode),
		CatalogOrder: item.CatalogOrder,
		ReleaseDate:  releaseDate,
		ShutdownDate: shutdownDate,
		PriceSet: pricing.PriceSet{
			InputUsdPer1M:               item.InputUsdPer1M,
			OutputUsdPer1M:              item.OutputUsdPer1M,
			CachedInputUsdPer1M:         item.CachedInputUsdPer1M,
			CacheWriteUsdPer1M:          item.CacheWriteUsdPer1M,
			CacheWrite1hUsdPer1M:        item.CacheWrite1hUsdPer1M,
			CacheStorageUsdPer1MPerHour: item.CacheStorageUsdPer1MPerHour,
			ImageInputUsdPer1M:          item.ImageInputUsdPer1M,
			ImageOutputUsdPer1M:         item.ImageOutputUsdPer1M,
			AudioInputUsdPer1M:          item.AudioInputUsdPer1M,
			AudioOutputUsdPer1M:         item.AudioOutputUsdPer1M,
			OutputUsdPerImage:           item.OutputUsdPerImage,
			TtsInputUsdPer1MChars:       nil,
			AudioInputUsdPerSecond:      nil,
			VideoOutputUsdPerSecond:     nil,
			VideoOutputUsdPerCall:       nil,
		},
		CachedImageInputUsdPer1M: item.CachedImageInputUsdPer1M,
		ServiceTierPrices:        chainServiceTierPrices(item.ServiceTierPrices),
		MediaPricing:             mediaPricing,
		MediaPricingInvalid:      mediaPricingInvalid,

		SupportedServiceTiers: append([]string(nil), item.SupportedServiceTiers...),

		LongContextInputTokenThreshold:          chainInt64ToInt(item.LongContextInputTokenThreshold),
		LongContextInputTokenThresholdInclusive: item.LongContextInputTokenThresholdInclusive != nil && *item.LongContextInputTokenThresholdInclusive,
		LongContextInputCostMultiplier:          item.LongContextInputCostMultiplier,
		LongContextOutputCostMultiplier:         item.LongContextOutputCostMultiplier,
	}
}

// priceQueryFromCostInput 投影网关冻结输入到 resolver 查询。
func priceQueryFromCostInput(input gatewayusagePricingCostInput) usagepricing.PriceQuery {
	return usagepricing.PriceQuery{
		UpstreamModel: input.Model,
		ProviderCode:  input.ProviderCode,
		ServiceTier:   input.ServiceTier,
		Usage: usagepricing.PriceUsage{
			InputTokens:        input.InputTokens,
			OutputTokens:       input.OutputTokens,
			CacheReadTokens:    input.CacheReadTokens,
			CacheWriteTokens:   input.CacheWriteTokens,
			CacheWrite1hTokens: input.CacheWrite1hTokens,
			ThinkingTokens:     input.ThinkingTokens,
			InputImageTokens:   input.InputImageTokens,
			OutputImageTokens:  input.OutputImageTokens,
			InputAudioTokens:   input.InputAudioTokens,
			OutputAudioTokens:  input.OutputAudioTokens,
			OutputImageCount:   input.OutputImageCount,
			TtsInputChars:      input.TtsInputChars,
			AudioInputSeconds:  input.AudioInputSeconds,
			OutputVideoSeconds: input.OutputVideoSeconds,
			VideoCalls:         input.VideoCalls,
			ResolutionTier:     input.ResolutionTier,
			QuantitySource:     input.QuantitySource,
			// 请求级缓存计入语义覆盖（Kimi Anthropic Messages 面 excluded）；
			// 空串跟随 provider policy。
			CacheAccounting: pricing.CacheAccounting(input.CacheAccounting),
		},
	}
}

func emptyPricingFacts() gatewayusage.PricingFacts {
	return gatewayusage.PricingFacts{
		PricingStatus:       usagepricing.PricingStatusUnpriced,
		PricingStatusReason: usagepricing.PricingStatusReasonNoCandidate,
		CostUsd:             zeroPricePtr(),
	}
}

func applyUnpricedCosts(facts *gatewayusage.PricingFacts, input gatewayusagePricingCostInput) {
	if facts == nil {
		return
	}
	if facts.PricingStatus == "" {
		facts.PricingStatus = usagepricing.PricingStatusUnpriced
	}
	if facts.PricingStatus != usagepricing.PricingStatusUnpriced &&
		facts.PricingStatus != usagepricing.PricingStatusCatalogError {
		return
	}
	facts.CostUsd = zeroPricePtr()
	if input.CacheReadTokens != nil {
		facts.CacheReadCostUsd = zeroPricePtr()
	}
	if input.CacheWriteTokens != nil || input.CacheWrite1hTokens != nil {
		facts.CacheWriteCostUsd = zeroPricePtr()
	}
}

func chainCacheReadCost(input gatewayusagePricingCostInput, breakdown *pricing.CostBreakdown) *float64 {
	if input.CacheReadTokens == nil {
		return nil
	}
	if breakdown.CacheReadCostUsd != nil {
		return breakdown.CacheReadCostUsd
	}
	if breakdown.CacheReadUsdPer1M != nil {
		return zeroPricePtr()
	}
	return nil
}

func chainCacheWriteCost(input gatewayusagePricingCostInput, breakdown *pricing.CostBreakdown) *float64 {
	if input.CacheWriteTokens == nil && input.CacheWrite1hTokens == nil {
		return nil
	}
	if total := chainSumOptionalCosts(breakdown.CacheWriteCostUsd, breakdown.CacheWrite1hCostUsd); total != nil {
		return total
	}
	if breakdown.CacheWriteUsdPer1M != nil || breakdown.CacheWrite1hUsdPer1M != nil {
		return zeroPricePtr()
	}
	return nil
}

func chainSumOptionalCosts(values ...*float64) *float64 {
	total := 0.0
	any := false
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
	out := chainRoundCost(total)
	return &out
}

func zeroPricePtr() *float64 {
	zero := 0.0
	return &zero
}

func chainInt64ToIntPtr(value int64) *int {
	out := int(value)
	return &out
}

// chainServiceTierPrices deserializes the stored serviceTierPrices JSON
// (Record<string, ModelPriceSet>) onto the engine's typed map.
func chainServiceTierPrices(raw json.RawMessage) pricing.ServiceTierPrices {
	if len(raw) == 0 {
		return nil
	}
	var decoded map[string]pricing.PriceSet
	if json.Unmarshal(raw, &decoded) != nil || decoded == nil {
		return nil
	}
	if len(decoded) == 0 {
		return nil
	}
	return decoded
}

// chainHasAnyCostDimension mirrors hasAnyCostDimension（M1 音频与统一媒体
// 计量维度计入；保留为表单/诊断 helper）。
func chainHasAnyCostDimension(input gatewayusagePricingCostInput) bool {
	return input.InputTokens != nil || input.OutputTokens != nil ||
		input.CacheReadTokens != nil || input.CacheWriteTokens != nil ||
		input.CacheWrite1hTokens != nil || input.InputImageTokens != nil ||
		input.OutputImageTokens != nil || input.InputAudioTokens != nil ||
		input.OutputAudioTokens != nil || input.OutputImageCount != nil ||
		input.TtsInputChars != nil || input.AudioInputSeconds != nil ||
		input.OutputVideoSeconds != nil || input.VideoCalls != nil
}

func chainIntToFloat(value *int) *float64 {
	if value == nil {
		return nil
	}
	out := float64(*value)
	return &out
}

// chainRoundCost mirrors roundCost / Number(value.toFixed(10)).
func chainRoundCost(value float64) float64 {
	out, err := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 10, 64), 64)
	if err != nil {
		return value
	}
	return out
}

func chainTokensFloat(value float64) *float64 {
	return &value
}

func chainDerefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func chainInt64ToInt(value *int64) *int {
	if value == nil {
		return nil
	}
	out := int(*value)
	return &out
}

// findChainCatalogItem mirrors findCatalogItem（trim 相等，仅精确名；TTS
// 等价组已随 P4 退役）。
func findChainCatalogItem(items []gatewayruntimecache.ProviderModelCatalogItem, model string) *gatewayruntimecache.ProviderModelCatalogItem {
	normalized := strings.TrimSpace(model)
	for index := range items {
		if strings.TrimSpace(items[index].Model) == normalized {
			return &items[index]
		}
	}
	return nil
}
