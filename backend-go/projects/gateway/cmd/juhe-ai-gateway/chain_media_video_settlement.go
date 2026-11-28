package main

// chain_media_video_settlement.go：异步媒体任务终态的统一结算面（非对话媒体
// 统一计费设计 §6.1/§7/§14.4）。
//
// 职责：
//   - 创建时冻结 models.media_pricing_json 模板、生效分辨率档与定价结论
//     （AC-018）；
//   - 终态把创建时冻结的模板注入平台目录，统一走
//     shared/platform/usagepricing 的唯一四级 resolver，产出完整
//     CostBreakdown + cost_usd + pricing_status（AC-001/002/003/006/007/
//     017/027）；
//   - 历史任务无价格快照时使用当前目录价；目录已删行时按冻结模板合成计价行；
//   - legacy 秒/次/字符价由 resolver 的静态媒体层补齐，不再维护独立成本链。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing"
	pricing "github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

// 终态结算的计量维度（usage 行只落一个主维度，与目录模板 unit 对应）。
const (
	chainMediaJobDimensionVideoSeconds = "video_seconds"
	chainMediaJobDimensionVideoCalls   = "video_calls"
	chainMediaJobDimensionAudioSeconds = "audio_seconds"
)

// chainMediaJobSettlement 是一次终态结算的完整结果：
//   - costUSD / breakdown 是账户扣减金额与网关引擎行项；
//   - snapshot 是落库用的完整 CostBreakdown（PricingSnapshot）；
//   - dimension/quantity/resolutionTier/quantitySource 是 usage 行计量字段；
//   - usageMissing 只表示计量缺失（unpriced/catalog_error 不置位）；
//   - media 标记本次是否走统一媒体模板（false=legacy 行为）。
type chainMediaJobSettlement struct {
	costUSD      float64
	breakdown    *pricing.CostBreakdown
	snapshot     *gatewayusage.CostBreakdown
	usageMissing bool
	// mediaPricingInvalid 标记目录行 media_pricing_json 非法：0 成本 +
	// catalog_error，不回落 legacy（AC-016）。
	mediaPricingInvalid bool
	// pricingModel / pricingStatus / pricingStatusReason 是终态四级计价结论
	// （unpriced/catalog_error 也显式落库，不再用 NULL 表达缺价）。
	pricingModel        string
	pricingStatus       string
	pricingStatusReason string
	// pricingTemplate 是终态 resolver 命中行的统一媒体模板；受理时
	// catalog_error 的历史任务重试成功后用它补齐请求快照。
	pricingTemplate *mediapricing.Pricing
	dimension       string
	quantity        float64
	resolutionTier  string
	quantitySource  string
	media           bool
}

// freezeMediaJobPricing 在创建时把统一媒体模板与生效分辨率档写入请求快照
// （AC-018），并冻结受理时点的四级计价结论（pricing_model/status/reason）。
// 模板与结论来自同一次 resolver 调用（零计量只解析价格身份，不产生金额）；
// 目录无模板时 MediaPricing 保持 nil，终态按当前目录重试。冻结失败不阻断
// 受理（价格缺失由终态结算兜底，不回滚已受理任务）。
func (c *gatewayChain) freezeMediaJobPricing(ctx context.Context, account gatewaydispatch.AccountCandidate, record *gatewaymedia.MediaJobRecord) {
	if record == nil || c == nil || c.cache == nil {
		return
	}
	upstreamModel := record.RequestSnapshot.EffectiveTargetUpstreamModel()
	facts := newChainUsagePricingCatalog(c.cache).ResolvePricing(gatewayusagePricingCostInput{
		ProviderCode:    account.VendorCode,
		SystemAccountID: firstNonEmptyString(account.AccountOwnerSystemAccountID, account.SystemAccountID),
		Model:           upstreamModel,
	})
	record.RequestSnapshot.PricingModel = facts.PricingModel
	record.RequestSnapshot.PricingStatus = facts.PricingStatus
	record.RequestSnapshot.PricingStatusReason = facts.PricingStatusReason
	if facts.MediaPricing == nil {
		return
	}
	record.RequestSnapshot.MediaPricing = facts.MediaPricing.Clone()
	// 创建计划已按 adapter 实际出站换算给出档位（Veo 720p/1080p、xAI/
	// Volcengine 480p/720p/1080p）时保留该值；未给出时按标准短边归档。
	// unit=call/audio 不承载档位，清空避免 PriceForTier 拒绝。
	if record.Kind == gatewaymedia.JobKindVideo && facts.MediaPricing.Unit == mediapricing.UnitSecond {
		if record.RequestSnapshot.ResolutionTier == "" {
			record.RequestSnapshot.ResolutionTier = chainMediaJobSnapshotResolutionTier(record.Kind, record.RequestSnapshot.Size, facts.MediaPricing)
		}
	} else {
		record.RequestSnapshot.ResolutionTier = ""
	}
}

// chainMediaJobSnapshotResolutionTier 计算创建时冻结的生效分辨率档：
// 视频按 size 短边归档，音频/按次无档位；size 缺失/auto 时留空由引擎用
// baseTier。终态上游回报不同档位时以终态为准（当前 IR 无尺寸字段，保留
// 冻结节位）。
func chainMediaJobSnapshotResolutionTier(kind gatewaymedia.MediaJobKind, size string, template *mediapricing.Pricing) string {
	if template == nil || template.Unit != mediapricing.UnitSecond || kind != gatewaymedia.JobKindVideo {
		return ""
	}
	width, height, ok := chainMediaJobSizeOf(size)
	if !ok {
		return ""
	}
	tier, ok := mediapricing.TierForDimensions(mediapricing.KindVideo, width, height)
	if !ok {
		return ""
	}
	return tier
}

// chainMediaJobTerminalSettlement 计算 completed 任务的统一结算。failed/
// cancelled/expired 返回零值（不虚计）。所有价格（统一媒体模板与 legacy
// 秒/次价）都走 shared/platform/usagepricing 的唯一四级 resolver；创建时
// 冻结的模板覆盖当前目录（AC-018），受理时 catalog_error 在终态重试一次，
// 受理时 unpriced/free 是最终结果不再重读目录（目标契约 §83）。
func (c *gatewayChain) chainMediaJobTerminalSettlement(ctx context.Context, account *chainMediaJobAccount, record *gatewaymedia.MediaJobRecord, ir *gatewaymedia.MediaJobIR) chainMediaJobSettlement {
	if record == nil || ir == nil || ir.Status != gatewaymedia.JobStatusCompleted {
		return chainMediaJobSettlement{}
	}
	acceptStatus := strings.TrimSpace(record.RequestSnapshot.PricingStatus)
	if record.RequestSnapshot.MediaPricing == nil &&
		(acceptStatus == usagepricing.PricingStatusUnpriced || acceptStatus == usagepricing.PricingStatusFree) {
		measurement := c.chainMediaJobTerminalMeasurement(ctx, account, record, ir, "", false)
		return chainMediaJobSettlement{
			pricingModel:        record.RequestSnapshot.PricingModel,
			pricingStatus:       acceptStatus,
			pricingStatusReason: record.RequestSnapshot.PricingStatusReason,
			dimension:           measurement.dimension,
			quantity:            measurement.quantity,
			quantitySource:      measurement.source,
			usageMissing:        measurement.dimension == "",
		}
	}
	rows, err := c.mediaJobSettlementRows(ctx, account, record)
	if err != nil {
		return chainMediaJobSettlement{
			pricingStatus:       usagepricing.PricingStatusCatalogError,
			pricingStatusReason: usagepricing.PricingStatusReasonCatalogReadFailed,
		}
	}
	settlement := chainMediaJobSettlement{}
	unit := chainMediaJobSettlementUnit(rows, record)
	settlement.resolutionTier = record.RequestSnapshot.ResolutionTier
	if unit == mediapricing.UnitSecond && record.Kind == gatewaymedia.JobKindVideo {
		if ir.Usage.ResolutionTier != "" {
			// 上游终态回报实际分辨率档时优先于创建时冻结档位。
			settlement.resolutionTier = ir.Usage.ResolutionTier
		}
		if settlement.resolutionTier == "" && record.RequestSnapshot.MediaPricing != nil {
			settlement.resolutionTier = chainMediaJobSnapshotResolutionTier(record.Kind, record.RequestSnapshot.Size, record.RequestSnapshot.MediaPricing)
		}
	} else {
		settlement.resolutionTier = ""
	}
	measurement := c.chainMediaJobTerminalMeasurement(ctx, account, record, ir, unit, true)
	settlement.dimension = measurement.dimension
	settlement.quantity = measurement.quantity
	settlement.quantitySource = measurement.source
	usage := measurement.usage
	usage.ResolutionTier = settlement.resolutionTier

	query := usagepricing.PriceQuery{
		UpstreamModel: record.RequestSnapshot.EffectiveTargetUpstreamModel(),
		ProviderCode:  accountProviderCodeForPricing(account),
		Usage:         usage,
	}
	resolution := usagepricing.ResolvePrice(rows, query)
	settlement.pricingModel = resolution.PricingModel
	settlement.pricingStatus = resolution.Status
	settlement.pricingStatusReason = resolution.Reason
	if resolution.Row != nil && resolution.Row.MediaPricing != nil {
		settlement.pricingTemplate = resolution.Row.MediaPricing.Clone()
	}
	// 冻结模板来自受理时的定价行：终态沿用该行的计价身份与系列/品牌档位
	// 结论（AC-018），只按实际计量重算金额；若受理时精确行在终态全部维度
	// 0 价，resolver 会把它升级为 free。unpriced/catalog_error 没有模板，
	// 不进入本分支（终态重试结果为准）。
	if record.RequestSnapshot.MediaPricing != nil {
		if frozenModel := strings.TrimSpace(record.RequestSnapshot.PricingModel); frozenModel != "" {
			settlement.pricingModel = frozenModel
		}
		switch record.RequestSnapshot.PricingStatus {
		case usagepricing.PricingStatusSeries, usagepricing.PricingStatusBrand:
			settlement.pricingStatus = record.RequestSnapshot.PricingStatus
			settlement.pricingStatusReason = record.RequestSnapshot.PricingStatusReason
		case usagepricing.PricingStatusFree:
			settlement.pricingStatus = usagepricing.PricingStatusFree
		}
	}
	settlement.media = resolution.Row != nil && resolution.Row.MediaPricing != nil
	if resolution.Status == usagepricing.PricingStatusCatalogError &&
		resolution.Reason == usagepricing.PricingStatusReasonInvalidPricing {
		settlement.mediaPricingInvalid = true
	}
	if settlement.dimension == "" {
		// 计量缺失：仍保存 resolver 的定价结论；金额由调用方按 usage_missing
		// 记 0，不用 unpriced 混淆计量问题。
		settlement.usageMissing = true
		return settlement
	}
	if resolution.Breakdown != nil && resolution.Breakdown.AccountChargeUsd != nil {
		settlement.costUSD = *resolution.Breakdown.AccountChargeUsd
		settlement.breakdown = resolution.Breakdown
		settlement.snapshot = chainMediaJobPricingSnapshot(resolution.Breakdown)
		if settlement.snapshot != nil {
			settlement.snapshot.PricingStatus = settlement.pricingStatus
			settlement.snapshot.PricingStatusReason = settlement.pricingStatusReason
		}
	}
	return settlement
}

// applyMediaJobTerminalPricingToSnapshot 在受理时 catalog_error（或历史空
// 状态）的任务终态重试成功后，把终态计价结论与模板写回请求快照（目标契约
// §83：成功则结算并更新快照）。已冻结成价的快照（exact/series/brand/free/
// unpriced）保持不变。返回是否发生修改。
func applyMediaJobTerminalPricingToSnapshot(record *gatewaymedia.MediaJobRecord, settlement chainMediaJobSettlement) bool {
	if record == nil || record.RequestSnapshot.MediaPricing != nil {
		return false
	}
	status := strings.TrimSpace(record.RequestSnapshot.PricingStatus)
	if status != "" && status != usagepricing.PricingStatusCatalogError {
		return false
	}
	if settlement.pricingStatus == "" || settlement.pricingStatus == usagepricing.PricingStatusCatalogError {
		return false
	}
	record.RequestSnapshot.PricingModel = settlement.pricingModel
	record.RequestSnapshot.PricingStatus = settlement.pricingStatus
	record.RequestSnapshot.PricingStatusReason = settlement.pricingStatusReason
	if settlement.pricingTemplate != nil && record.RequestSnapshot.MediaPricing == nil {
		record.RequestSnapshot.MediaPricing = settlement.pricingTemplate.Clone()
		if settlement.pricingTemplate.Unit == mediapricing.UnitSecond && record.Kind == gatewaymedia.JobKindVideo {
			if record.RequestSnapshot.ResolutionTier == "" {
				record.RequestSnapshot.ResolutionTier = settlement.resolutionTier
			}
		} else {
			record.RequestSnapshot.ResolutionTier = ""
		}
	}
	return true
}

// chainMediaJobMeasurement 是终态用量计量结论（维度/数量/来源 + resolver
// 入参维度）。allowProbe=false 时不做产物 Range 探测（unpriced 最终结果不
// 产生网络 IO，计量仅取上游/请求/默认值）。
type chainMediaJobMeasurement struct {
	dimension string
	quantity  float64
	source    string
	usage     usagepricing.PriceUsage
}

func (c *gatewayChain) chainMediaJobTerminalMeasurement(ctx context.Context, account *chainMediaJobAccount, record *gatewaymedia.MediaJobRecord, ir *gatewaymedia.MediaJobIR, unit mediapricing.Unit, allowProbe bool) chainMediaJobMeasurement {
	measurement := chainMediaJobMeasurement{}
	switch {
	case record.Kind == gatewaymedia.JobKindAudioTranscription:
		if ir != nil && ir.Usage.AudioInputSeconds != nil && *ir.Usage.AudioInputSeconds > 0 {
			measurement.dimension = chainMediaJobDimensionAudioSeconds
			measurement.quantity = *ir.Usage.AudioInputSeconds
			measurement.source = "upstream"
			measurement.usage.AudioInputSeconds = ir.Usage.AudioInputSeconds
		}
	case unit == mediapricing.UnitCall:
		measurement.dimension = chainMediaJobDimensionVideoCalls
		measurement.quantity = 1
		measurement.source = "upstream"
		one := 1.0
		measurement.usage.VideoCalls = &one
	default:
		if seconds, source := chainMediaJobVideoQuantityOf(account, record, ir, true); seconds != nil {
			measurement.dimension = chainMediaJobDimensionVideoSeconds
			measurement.quantity = *seconds
			measurement.source = source
			measurement.usage.OutputVideoSeconds = seconds
		} else if allowProbe {
			// P4 兜底（设计 §8.4）：upstream/request/default 都没有秒数时，
			// 只有显式开启的适配器才允许对产物做有界 Range 探测。
			vendorCode := record.VendorCode
			if account != nil && account.ProviderCode != "" {
				vendorCode = account.ProviderCode
			}
			if gatewaymedia.VideoArtifactDurationProbeForProvider(vendorCode) {
				if seconds, ok := c.chainMediaJobProbeVideoSeconds(ctx, account, record, ir); ok {
					measurement.dimension = chainMediaJobDimensionVideoSeconds
					measurement.quantity = seconds
					measurement.source = "gateway_parse"
					probed := seconds
					measurement.usage.OutputVideoSeconds = &probed
					ir.Usage.OutputVideoSeconds = &probed
				}
			}
		}
	}
	measurement.usage.QuantitySource = measurement.source
	return measurement
}

// mediaJobSettlementRows 产出终态计价行。创建时冻结了统一模板时直接合成
// 单行（AC-018：在途任务按创建价结算，不受目录改价/删行/读取故障影响），
// 不依赖目录读取；无冻结模板的历史/legacy 任务读跨 vendor 当前目录，由
// resolver 的静态媒体层补齐 legacy 秒/次价。
func (c *gatewayChain) mediaJobSettlementRows(ctx context.Context, account *chainMediaJobAccount, record *gatewaymedia.MediaJobRecord) ([]usagepricing.CatalogPriceRow, error) {
	target := strings.TrimSpace(record.RequestSnapshot.EffectiveTargetUpstreamModel())
	vendor := accountProviderCodeForPricing(account)
	if vendor == "" {
		vendor = record.VendorCode
	}
	mode := "video"
	if record.Kind == gatewaymedia.JobKindAudioTranscription {
		mode = "audio"
	}
	if frozen := record.RequestSnapshot.MediaPricing; frozen != nil && target != "" {
		return []usagepricing.CatalogPriceRow{{
			Pricing: pricing.Pricing{
				ProviderCode: vendor,
				Model:        target,
				Mode:         mode,
				MediaPricing: frozen.Clone(),
			},
			VendorCode:    vendor,
			PublicModel:   target,
			UpstreamModel: target,
			Scope:         "builtin",
			Status:        "active",
		}}, nil
	}
	if c == nil || c.cache == nil {
		return nil, errChainPricingUnavailable
	}
	return newChainPricingResolver(c.cache).catalogRows(ctx)
}

// chainMediaJobSettlementUnit 解析终态计量单位：冻结模板优先；否则用零计量
// 查询走同一 resolver（零计量不产生金额，但命中行已完成静态媒体层补齐），
// 从命中行模板或 legacy VideoOutputUsdPerCall 槽位识别按次/按秒。
func chainMediaJobSettlementUnit(rows []usagepricing.CatalogPriceRow, record *gatewaymedia.MediaJobRecord) mediapricing.Unit {
	if record == nil {
		return ""
	}
	if frozen := record.RequestSnapshot.MediaPricing; frozen != nil {
		return frozen.Unit
	}
	target := strings.TrimSpace(record.RequestSnapshot.EffectiveTargetUpstreamModel())
	if target == "" {
		return ""
	}
	resolution := usagepricing.ResolvePrice(rows, usagepricing.PriceQuery{UpstreamModel: target})
	if resolution.Row == nil {
		return ""
	}
	if resolution.Row.MediaPricing != nil {
		return resolution.Row.MediaPricing.Unit
	}
	if resolution.Row.PriceSet.VideoOutputUsdPerCall != nil {
		return mediapricing.UnitCall
	}
	return ""
}

// chainMediaJobVideoQuantityOf 按优先级解析视频秒数：
//  1. 上游终态 duration → upstream；
//  2. 创建请求生效时长词（duration/seconds 同义）→ request；
//  3. applyDefault=true 时 adapter 声明默认时长（P1 仅 Veo 3.0/3.1 系 8s）
//     → default；legacy 路径传 false，保持改造前不猜默认值的行为；
//  4. 全部缺失 → nil（调用方 usage_missing，不猜测）。
func chainMediaJobVideoQuantityOf(account *chainMediaJobAccount, record *gatewaymedia.MediaJobRecord, ir *gatewaymedia.MediaJobIR, applyDefault bool) (*float64, string) {
	if ir != nil && ir.Usage.OutputVideoSeconds != nil && *ir.Usage.OutputVideoSeconds > 0 {
		return ir.Usage.OutputVideoSeconds, "upstream"
	}
	if record.RequestSnapshot.Seconds != nil && *record.RequestSnapshot.Seconds > 0 &&
		chainMediaJobSecondsParamApplied(record) {
		return record.RequestSnapshot.Seconds, "request"
	}
	if !applyDefault {
		return nil, ""
	}
	vendorCode := record.VendorCode
	if account != nil && account.ProviderCode != "" {
		vendorCode = account.ProviderCode
	}
	if seconds, ok := gatewaymedia.VideoDefaultSecondsForModel(vendorCode, record.RequestSnapshot.EffectiveTargetUpstreamModel()); ok {
		return &seconds, "default"
	}
	return nil, ""
}

// chainMediaJobRequestSnapshotHash 是落库失败告警的请求快照指纹（不含
// prompt 原文的哈希；固定字段 requestSnapshotHash 用于关联上游 job）。
func chainMediaJobRequestSnapshotHash(snapshot gatewaymedia.MediaJobRequestSnapshot) string {
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// chainMediaJobPricingSnapshot 把网关 pricing.CostBreakdown 转为落库快照结构
// （usagewriter.CostBreakdown）：行项的 tier/baseUnitPriceUsd/multiplier/
// quantitySource 与金额逐项保留，避免 usagepricing 按当前目录重算（AC-018）。
func chainMediaJobPricingSnapshot(breakdown *pricing.CostBreakdown) *gatewayusage.CostBreakdown {
	if breakdown == nil {
		return nil
	}
	out := &gatewayusage.CostBreakdown{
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
		out.LineItems = append(out.LineItems, gatewayusage.CostLineItem{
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
