package main

// 媒体任务终态结算的档位优先级测试（P1-1/P2-4）：创建时冻结档位优先，
// 上游终态回带实际档位时覆盖冻结值；冻结模板的媒体类型以任务 kind 为准。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing"
	pricing "github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

// TestMediaJobSettlementRowsPreferFrozenTemplateWithoutCatalog 钉住 AC-018：
// 创建时冻结模板后，终态结算不再依赖目录读取，也不受目录 mode 漂移影响
// （视频任务恒按 kind=video 合成计价行）。
func TestMediaJobSettlementRowsPreferFrozenTemplateWithoutCatalog(t *testing.T) {
	record, _, account := probeTestRecord("")
	rows, err := (&gatewayChain{}).mediaJobSettlementRows(context.Background(), account, record)
	if err != nil {
		t.Fatalf("frozen settlement rows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 synthetic frozen row", len(rows))
	}
	row := rows[0]
	if row.Pricing.Mode != "video" {
		t.Fatalf("mode = %q, want video", row.Pricing.Mode)
	}
	if row.Pricing.MediaPricing == nil || row.Pricing.MediaPricing.Unit != mediapricing.UnitSecond {
		t.Fatalf("media pricing = %+v, want 冻结视频秒价模板", row.Pricing.MediaPricing)
	}
	if row.Status != "active" || row.UpstreamModel != record.RequestSnapshot.EffectiveTargetUpstreamModel() {
		t.Fatalf("row identity = %+v", row)
	}
}

// TestChainMediaJobSettlementCatalogErrorWithoutSnapshot 钉住无冻结快照的
// 历史/legacy 任务在目录不可读时按 catalog_error + 0 金额结算，不猜价。
func TestChainMediaJobSettlementCatalogErrorWithoutSnapshot(t *testing.T) {
	record, ir, account := probeTestRecord("")
	record.RequestSnapshot.MediaPricing = nil
	seconds := 5.0
	ir.Usage.OutputVideoSeconds = &seconds
	settlement := (&gatewayChain{}).chainMediaJobTerminalSettlement(context.Background(), account, record, ir)
	if settlement.pricingStatus != usagepricing.PricingStatusCatalogError ||
		settlement.pricingStatusReason != usagepricing.PricingStatusReasonCatalogReadFailed {
		t.Fatalf("pricing = %s/%s, want catalog_error/catalog_read_failed", settlement.pricingStatus, settlement.pricingStatusReason)
	}
	if settlement.costUSD != 0 || settlement.usageMissing {
		t.Fatalf("settlement = %+v, want 0 cost without usage_missing", settlement)
	}
}

func TestChainMediaJobSettlementResolutionTierPriority(t *testing.T) {
	record, ir, account := probeTestRecord("")
	record.RequestSnapshot.ResolutionTier = "1080p"
	seconds := 1.0
	ir.Usage.OutputVideoSeconds = &seconds

	settlement := (&gatewayChain{}).chainMediaJobTerminalSettlement(t.Context(), account, record, ir)
	if settlement.breakdown == nil || len(settlement.breakdown.LineItems) != 1 {
		t.Fatalf("settlement = %+v", settlement)
	}
	if tier := settlement.breakdown.LineItems[0].Tier; tier != "1080p" {
		t.Fatalf("冻结档位 = %q, want 1080p", tier)
	}

	// 上游终态回报实际档位（openai size）优先于冻结档位。
	ir.Usage.ResolutionTier = "720p"
	settlement = (&gatewayChain{}).chainMediaJobTerminalSettlement(t.Context(), account, record, ir)
	if settlement.breakdown == nil || len(settlement.breakdown.LineItems) != 1 {
		t.Fatalf("terminal override settlement = %+v", settlement)
	}
	if tier := settlement.breakdown.LineItems[0].Tier; tier != "720p" {
		t.Fatalf("终态档位 = %q, want 720p", tier)
	}
}

// TestChainMediaJobSettlementCallUnitIgnoresTerminalResolutionTier 钉住
// unit=call 视频在终态 IR 带回 size 时也不得注入档位：PriceForTier 对 call
// 携带档位直接拒绝，会把成功任务错误结算成 0 成本 + usage_missing。
func TestChainMediaJobSettlementCallUnitIgnoresTerminalResolutionTier(t *testing.T) {
	record, ir, account := probeTestRecord("")
	record.RequestSnapshot.MediaPricing = &mediapricing.Pricing{
		Version:         1,
		Unit:            mediapricing.UnitCall,
		BaseUsd:         0.342857,
		BaseTier:        "",
		TierMultipliers: map[string]float64{},
	}
	ir.Status = gatewaymedia.JobStatusCompleted
	ir.Usage.ResolutionTier = "1080p"
	seconds := 5.0
	ir.Usage.OutputVideoSeconds = &seconds

	settlement := (&gatewayChain{}).chainMediaJobTerminalSettlement(t.Context(), account, record, ir)
	if settlement.usageMissing || settlement.breakdown == nil {
		t.Fatalf("unit=call 应按次结算，不得落 usage_missing: %+v", settlement)
	}
	if settlement.resolutionTier != "" {
		t.Fatalf("resolutionTier = %q, want 空（unit=call 不承载档位）", settlement.resolutionTier)
	}
	if settlement.costUSD != 0.342857 {
		t.Fatalf("cost = %v, want 0.342857", settlement.costUSD)
	}
}

// TestChainMediaJobSettlementAudioIgnoresTerminalResolutionTier 钉住音频任务
// 即使终态 IR 带回分辨率档也不得注入：audio 模板无档位，注入会让
// PriceForTier 拒绝并把成功任务结算成 0 成本 + usage_missing。
func TestChainMediaJobSettlementAudioIgnoresTerminalResolutionTier(t *testing.T) {
	record, ir, account := probeTestRecord("")
	record.Kind = gatewaymedia.JobKindAudioTranscription
	record.RequestSnapshot.Model = "volc.seedasr.auc"
	record.RequestSnapshot.MediaPricing = &mediapricing.Pricing{
		Version:         1,
		Unit:            mediapricing.UnitSecond,
		BaseUsd:         0.0002,
		BaseTier:        "",
		TierMultipliers: map[string]float64{},
	}
	ir.Status = gatewaymedia.JobStatusCompleted
	ir.Usage.ResolutionTier = "1080p"
	seconds := 12.5
	ir.Usage.AudioInputSeconds = &seconds

	settlement := (&gatewayChain{}).chainMediaJobTerminalSettlement(t.Context(), account, record, ir)
	if settlement.usageMissing || settlement.breakdown == nil || len(settlement.breakdown.LineItems) != 1 {
		t.Fatalf("音频任务应按秒结算，不得落 usage_missing: %+v", settlement)
	}
	if settlement.resolutionTier != "" {
		t.Fatalf("resolutionTier = %q, want 空（音频不承载档位）", settlement.resolutionTier)
	}
	line := settlement.breakdown.LineItems[0]
	if line.Key != "audio_input_seconds" || line.Tier != "" {
		t.Fatalf("line = %s tier=%q, want audio_input_seconds/空", line.Key, line.Tier)
	}
	if settlement.costUSD != 0.0025 {
		t.Fatalf("cost = %v, want 0.0025", settlement.costUSD)
	}
}

func TestChainMediaJobSettlementFrozenTemplateUsesTaskKindMode(t *testing.T) {
	record, ir, account := probeTestRecord("")
	ir.Status = gatewaymedia.JobStatusCompleted
	seconds := 1.0
	ir.Usage.OutputVideoSeconds = &seconds
	// 冻结模板是视频秒价模板；即使当前目录行 mode 已被改成 audio，也必须
	// 按任务 kind=video 校验冻结模板，不能因 ValidateFor(audio) 失败落 0。
	settlement := (&gatewayChain{}).chainMediaJobTerminalSettlement(t.Context(), account, record, ir)
	if settlement.usageMissing || settlement.breakdown == nil {
		t.Fatalf("冻结视频模板应按 video 结算: %+v", settlement)
	}
	if settlement.breakdown.BillingPolicy != "media_unified_v1" {
		t.Fatalf("billing policy = %q", settlement.breakdown.BillingPolicy)
	}
}

// TestChainMediaJobSettlementAcceptedUnpricedDoesNotRetry 钉住目标契约 §83：
// 受理时 unpriced 是最终结果，终态不得再读目录（这里 cache=nil，若重试会
// 得到 catalog_error）。计量仍按上游/请求秒数落行。
func TestChainMediaJobSettlementAcceptedUnpricedDoesNotRetry(t *testing.T) {
	record, ir, account := probeTestRecord("")
	record.RequestSnapshot.MediaPricing = nil
	record.RequestSnapshot.PricingModel = ""
	record.RequestSnapshot.PricingStatus = usagepricing.PricingStatusUnpriced
	record.RequestSnapshot.PricingStatusReason = usagepricing.PricingStatusReasonNoCandidate
	seconds := 7.0
	ir.Usage.OutputVideoSeconds = &seconds

	settlement := (&gatewayChain{}).chainMediaJobTerminalSettlement(t.Context(), account, record, ir)
	if settlement.pricingStatus != usagepricing.PricingStatusUnpriced ||
		settlement.pricingStatusReason != usagepricing.PricingStatusReasonNoCandidate {
		t.Fatalf("pricing = %s/%s, want frozen unpriced/no_candidate", settlement.pricingStatus, settlement.pricingStatusReason)
	}
	if settlement.costUSD != 0 || settlement.usageMissing || settlement.dimension != chainMediaJobDimensionVideoSeconds {
		t.Fatalf("settlement = %+v, want 0 cost + video seconds", settlement)
	}
}

// TestApplyMediaJobTerminalPricingToSnapshotCatalogErrorRetry 钉住受理时
// catalog_error 的终态重试成功分支：结论与模板写回请求快照。
func TestApplyMediaJobTerminalPricingToSnapshotCatalogErrorRetry(t *testing.T) {
	record, _, _ := probeTestRecord("")
	record.RequestSnapshot.MediaPricing = nil
	record.RequestSnapshot.PricingStatus = usagepricing.PricingStatusCatalogError
	record.RequestSnapshot.PricingStatusReason = usagepricing.PricingStatusReasonCatalogReadFailed
	template := &mediapricing.Pricing{
		Version:         1,
		Unit:            mediapricing.UnitSecond,
		BaseUsd:         0.2,
		BaseTier:        mediapricing.VideoTier720P,
		TierMultipliers: mediapricing.DefaultVideoTierMultipliers,
	}
	settlement := chainMediaJobSettlement{
		pricingModel:    "cogvideox-3",
		pricingStatus:   usagepricing.PricingStatusExact,
		pricingTemplate: template,
		resolutionTier:  "720p",
	}
	if !applyMediaJobTerminalPricingToSnapshot(record, settlement) {
		t.Fatal("catalog_error snapshot must be updated after successful terminal retry")
	}
	snapshot := record.RequestSnapshot
	if snapshot.PricingStatus != usagepricing.PricingStatusExact || snapshot.PricingModel != "cogvideox-3" || snapshot.PricingStatusReason != "" {
		t.Fatalf("snapshot pricing = %+v", snapshot)
	}
	if snapshot.MediaPricing == nil || snapshot.MediaPricing.BaseUsd != 0.2 {
		t.Fatalf("snapshot template = %+v", snapshot.MediaPricing)
	}
	if snapshot.ResolutionTier != "720p" {
		t.Fatalf("snapshot tier = %q, want 720p", snapshot.ResolutionTier)
	}
}

// TestApplyMediaJobTerminalPricingToSnapshotKeepsFrozenPrice 钉住已有成价
// 快照不被终态重算覆盖（AC-018）。
func TestApplyMediaJobTerminalPricingToSnapshotKeepsFrozenPrice(t *testing.T) {
	record, _, _ := probeTestRecord("")
	before := *record.RequestSnapshot.MediaPricing
	beforeStatus := record.RequestSnapshot.PricingStatus
	if applyMediaJobTerminalPricingToSnapshot(record, chainMediaJobSettlement{
		pricingStatus: usagepricing.PricingStatusSeries,
	}) {
		t.Fatal("frozen priced snapshot must not be rewritten at terminal")
	}
	if record.RequestSnapshot.MediaPricing.BaseUsd != before.BaseUsd ||
		record.RequestSnapshot.PricingStatus != beforeStatus {
		t.Fatalf("frozen snapshot changed: %+v", record.RequestSnapshot)
	}
}

// TestChainMediaJobSettlementUnitLegacyPerCall 钉住移除行转换预填静态媒体价
// 后，legacy 按次行仍由 resolver 零计量命中（静态层补齐）识别为 call，
// 不会误走秒计量。
func TestChainMediaJobSettlementUnitLegacyPerCall(t *testing.T) {
	record, _, _ := probeTestRecord("")
	record.RequestSnapshot.MediaPricing = nil
	perCall := 0.3
	row := usagepricing.CatalogPriceRow{
		Pricing: pricing.Pricing{
			ProviderCode: "glm",
			Model:        "cogvideox-3",
			PriceSet: pricing.PriceSet{
				VideoOutputUsdPerCall: &perCall,
			},
		},
		VendorCode:    "glm",
		UpstreamModel: "cogvideox-3",
		Status:        "active",
		Scope:         "builtin",
	}
	if unit := chainMediaJobSettlementUnit([]usagepricing.CatalogPriceRow{row}, record); unit != mediapricing.UnitCall {
		t.Fatalf("legacy per-call unit = %q, want call", unit)
	}
}
