package usagepricing

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

func resolverRow(model, vendor, scope, status, release string) CatalogPriceRow {
	return CatalogPriceRow{
		Pricing:       billing.Pricing{ProviderCode: vendor, Model: model, ReleaseDate: release},
		VendorCode:    vendor,
		PublicModel:   model,
		UpstreamModel: model,
		Scope:         scope,
		Status:        status,
	}
}

func resolverTextRow(model, vendor, scope, status, release string, input, output float64) CatalogPriceRow {
	row := resolverRow(model, vendor, scope, status, release)
	row.Pricing.InputUsdPer1M = ptrFloat(input)
	row.Pricing.OutputUsdPer1M = ptrFloat(output)
	return row
}

func ptrFloat(value float64) *float64 { return &value }
func ptrInt(value int) *int           { return &value }
func ptrInt64(value int64) *int64     { return &value }

func textQuery(model string) PriceQuery {
	return PriceQuery{
		UpstreamModel: model,
		Usage: PriceUsage{
			InputTokens:  ptrInt(1000),
			OutputTokens: ptrInt(500),
		},
	}
}

func TestResolvePriceExactAndAlias(t *testing.T) {
	rows := []CatalogPriceRow{
		resolverTextRow("gpt-5.6-sol", "gpt", "builtin", "active", "2026-08-01", 1, 2),
		resolverTextRow("gpt-5.6-sol", "gpt", "global", "active", "2026-09-01", 9, 9),
	}
	resolution := ResolvePrice(rows, textQuery("gpt-5.6-sol"))
	if resolution.Status != PricingStatusExact || resolution.PricingModel != "gpt-5.6-sol" {
		t.Fatalf("exact = %+v", resolution)
	}
	if resolution.Row == nil || resolution.Row.InputUsdPer1M == nil || *resolution.Row.InputUsdPer1M != 1 {
		t.Fatalf("builtin must win over global: %+v", resolution.Row)
	}
	if resolution.Breakdown == nil || resolution.Breakdown.AccountChargeUsd == nil {
		t.Fatalf("exact hit must carry breakdown: %+v", resolution)
	}

	alias := ResolvePrice(rows, textQuery("gpt-5.6"))
	if alias.Status != PricingStatusExact || alias.PricingModel != "gpt-5.6-sol" {
		t.Fatalf("alias = %+v, want exact gpt-5.6-sol", alias)
	}
}

func TestResolvePriceInactiveAndFallback(t *testing.T) {
	disabled := resolverTextRow("gpt-x", "gpt", "builtin", "disabled", "2026-01-01", 1, 1)
	draft := resolverTextRow("gpt-draft", "gpt", "builtin", "draft", "2026-01-01", 1, 1)

	resolution := ResolvePrice([]CatalogPriceRow{disabled}, textQuery("gpt-x"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonRowDisabled {
		t.Fatalf("disabled = %+v", resolution)
	}
	resolution = ResolvePrice([]CatalogPriceRow{draft}, textQuery("gpt-draft"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonRowDraft {
		t.Fatalf("draft = %+v", resolution)
	}

	// 同名草稿不终止解析：系列级可用时记 series。
	series := resolverTextRow("gpt-5.4", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	rows := []CatalogPriceRow{
		resolverTextRow("gpt-5.4-2026-01-01", "gpt", "builtin", "draft", "2026-02-01", 2, 2),
		series,
	}
	resolution = ResolvePrice(rows, textQuery("gpt-5.4-2026-01-01"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
		t.Fatalf("series fallback = %+v", resolution)
	}
}

func TestResolvePriceSeriesWhitelist(t *testing.T) {
	base := resolverTextRow("gpt-5.4", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	mini := resolverTextRow("gpt-5.4-mini", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	rows := []CatalogPriceRow{base, mini}

	// 最长前缀优先：gpt-5.4-mini 命中更具体子系列。
	resolution := ResolvePrice(rows, textQuery("gpt-5.4-mini-2026-05-01"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4-mini" {
		t.Fatalf("longest prefix = %+v", resolution)
	}
	// 白名单：日期后缀可用。
	resolution = ResolvePrice(rows, textQuery("gpt-5.4-2026-05-01"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
		t.Fatalf("date suffix = %+v", resolution)
	}
	// 白名单：preview 可用。
	resolution = ResolvePrice(rows, textQuery("gpt-5.4-preview"))
	if resolution.Status != PricingStatusSeries {
		t.Fatalf("preview suffix = %+v", resolution)
	}
	// 变体词不借价：lite 拒绝，最终品牌级兜底（同品牌 gpt 有价）。
	resolution = ResolvePrice(rows, textQuery("gpt-5.4-lite"))
	if resolution.Status != PricingStatusBrand {
		t.Fatalf("variant word must not borrow series: %+v", resolution)
	}
	// 大小写变体同样拒绝。
	resolution = ResolvePrice(rows, textQuery("gpt-5.4-PREVIEW"))
	if resolution.Status != PricingStatusBrand {
		t.Fatalf("case variant must not borrow series: %+v", resolution)
	}
}

func TestResolvePriceAmbiguousNumericSuffix(t *testing.T) {
	base := resolverTextRow("gpt-5.4", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	rows := []CatalogPriceRow{base}

	// 末尾裸数字/小数/参数规模：不进入 series（version 必须带 v 前缀），
	// 也不做品牌级借价，统一未定价并记录 ambiguous_numeric_suffix。
	for _, model := range []string{"gpt-5.4-27", "gpt-5.4-1.5", "gpt-5.4-27b", "gpt-5.4-1.5B"} {
		resolution := ResolvePrice(rows, textQuery(model))
		if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonAmbiguousNumericSuffix {
			t.Fatalf("%s = %+v, want unpriced/%s", model, resolution, PricingStatusReasonAmbiguousNumericSuffix)
		}
	}

	// 不完整日期同样不进入 series。
	resolution := ResolvePrice(rows, textQuery("gpt-5.4-2026-08"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonAmbiguousNumericSuffix {
		t.Fatalf("partial date = %+v, want unpriced/%s", resolution, PricingStatusReasonAmbiguousNumericSuffix)
	}

	// 显式 v 前缀版本、snapshot 词与完整日期仍按系列收窄。
	for _, model := range []string{"gpt-5.4-v27", "gpt-5.4-preview", "gpt-5.4-2026-05-01"} {
		resolution := ResolvePrice(rows, textQuery(model))
		if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
			t.Fatalf("%s = %+v, want series gpt-5.4", model, resolution)
		}
	}

	// 守卫只在品牌级触发：目录存在同名精确行时仍按 exact 命中。
	exactNumeric := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	resolution = ResolvePrice(append(rows, exactNumeric), textQuery("gpt-5.4-27"))
	if resolution.Status != PricingStatusExact || resolution.PricingModel != "gpt-5.4-27" {
		t.Fatalf("exact numeric = %+v, want exact gpt-5.4-27", resolution)
	}

	// 守卫只在品牌级触发：非数字后缀的变体词仍走品牌级兜底。
	resolution = ResolvePrice(rows, textQuery("gpt-5.4-lite"))
	if resolution.Status != PricingStatusBrand || resolution.PricingModel != "gpt-5.4" {
		t.Fatalf("lite = %+v, want brand gpt-5.4", resolution)
	}

	// 同名精确行存在但不可用时，精确级诊断优先于品牌级裸数字守卫。
	disabledNumeric := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "disabled", "2026-02-01", 2, 2)
	resolution = ResolvePrice(append(rows, disabledNumeric), textQuery("gpt-5.4-27"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonRowDisabled {
		t.Fatalf("disabled numeric = %+v, want unpriced/%s", resolution, PricingStatusReasonRowDisabled)
	}
	draftNumeric := resolverTextRow("gpt-5.4-27b", "gpt", "builtin", "draft", "2026-02-01", 2, 2)
	resolution = ResolvePrice(append(rows, draftNumeric), textQuery("gpt-5.4-27b"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonRowDraft {
		t.Fatalf("draft numeric = %+v, want unpriced/%s", resolution, PricingStatusReasonRowDraft)
	}

	// active 精确行缺请求档位、或同名精确异价时，精确级具体原因同样优先。
	tierNumeric := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	tierQuery := textQuery("gpt-5.4-27")
	tierQuery.ServiceTier = "priority"
	resolution = ResolvePrice(append(rows, tierNumeric), tierQuery)
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonServiceTierUnavailable {
		t.Fatalf("tier numeric = %+v, want unpriced/%s", resolution, PricingStatusReasonServiceTierUnavailable)
	}
	duplicateA := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	duplicateB := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 3, 3)
	resolution = ResolvePrice(append(rows, duplicateA, duplicateB), textQuery("gpt-5.4-27"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonDuplicatePrice {
		t.Fatalf("duplicate numeric = %+v, want unpriced/%s", resolution, PricingStatusReasonDuplicatePrice)
	}
}

func TestResolvePriceBrandLatestAndMissingDate(t *testing.T) {
	old := resolverTextRow("deepseek-chat", "deepseek", "builtin", "active", "2025-01-01", 1, 1)
	latest := resolverTextRow("deepseek-v4", "deepseek", "builtin", "active", "2026-05-01", 2, 2)
	undatedUnique := resolverTextRow("deepseek-reasoner", "deepseek", "builtin", "active", "", 3, 3)
	rows := []CatalogPriceRow{old, latest, undatedUnique}

	resolution := ResolvePrice(rows, textQuery("deepseek-v5-preview"))
	if resolution.Status != PricingStatusBrand || resolution.PricingModel != "deepseek-v4" {
		t.Fatalf("brand latest = %+v", resolution)
	}

	// 只有全缺日期候选且唯一 → 可用。
	resolution = ResolvePrice([]CatalogPriceRow{undatedUnique}, textQuery("deepseek-unknown"))
	if resolution.Status != PricingStatusBrand || resolution.PricingModel != "deepseek-reasoner" {
		t.Fatalf("undated unique = %+v", resolution)
	}

	// 全缺日期多候选异价 → missing_release_date。
	undatedOther := resolverTextRow("deepseek-other", "deepseek", "builtin", "active", "", 4, 4)
	resolution = ResolvePrice([]CatalogPriceRow{undatedUnique, undatedOther}, textQuery("deepseek-unknown"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonMissingReleaseDate {
		t.Fatalf("undated conflict = %+v", resolution)
	}

	// 同日异价 → duplicate_price。
	sameDateA := resolverTextRow("deepseek-a", "deepseek", "builtin", "active", "2026-06-01", 1, 1)
	sameDateB := resolverTextRow("deepseek-b", "deepseek", "builtin", "active", "2026-06-01", 2, 2)
	resolution = ResolvePrice([]CatalogPriceRow{sameDateA, sameDateB}, textQuery("deepseek-unknown"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonDuplicatePrice {
		t.Fatalf("same date conflict = %+v", resolution)
	}
}

func TestResolvePriceServiceTier(t *testing.T) {
	row := resolverTextRow("gpt-tier", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	row.Pricing.SupportedServiceTiers = []string{"priority"}
	row.Pricing.ServiceTierPrices = billing.ServiceTierPrices{
		"priority": billing.PriceSet{InputUsdPer1M: ptrFloat(2), OutputUsdPer1M: ptrFloat(3)},
	}
	rows := []CatalogPriceRow{row}

	query := textQuery("gpt-tier")
	query.ServiceTier = "priority"
	resolution := ResolvePrice(rows, query)
	if resolution.Status != PricingStatusExact || resolution.Breakdown == nil {
		t.Fatalf("tier exact = %+v", resolution)
	}
	query.ServiceTier = "flex"
	resolution = ResolvePrice(rows, query)
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonServiceTierUnavailable {
		t.Fatalf("missing tier must not fall back to standard: %+v", resolution)
	}
}

func TestResolvePriceFreeAndMediaStaticFill(t *testing.T) {
	free := resolverTextRow("gpt-free", "gpt", "builtin", "active", "2026-01-01", 0, 0)
	resolution := ResolvePrice([]CatalogPriceRow{free}, textQuery("gpt-free"))
	if resolution.Status != PricingStatusFree {
		t.Fatalf("zero exact price = %+v, want free", resolution)
	}

	// 媒体静态层：目录行无 media_pricing_json，grok-tts 的字符价从静态快照补齐。
	tts := resolverRow("grok-tts", "xai", "builtin", "active", "2026-01-01")
	ttsQuery := PriceQuery{
		UpstreamModel: "grok-tts",
		Usage:         PriceUsage{TtsInputChars: ptrInt64(1_000_000)},
	}
	resolution = ResolvePrice([]CatalogPriceRow{tts}, ttsQuery)
	if resolution.Status != PricingStatusExact || resolution.Breakdown == nil {
		t.Fatalf("static media fill = %+v", resolution)
	}
	if resolution.Breakdown.AccountChargeUsd == nil || *resolution.Breakdown.AccountChargeUsd <= 0 {
		t.Fatalf("static tts price must produce positive cost: %+v", resolution.Breakdown)
	}
}

func TestResolvePriceInvalidAndDuplicate(t *testing.T) {
	invalid := resolverRow("gpt-bad", "gpt", "builtin", "active", "2026-01-01")
	invalid.Pricing.MediaPricingInvalid = true
	resolution := ResolvePrice([]CatalogPriceRow{invalid}, textQuery("gpt-bad"))
	if resolution.Status != PricingStatusCatalogError || resolution.Reason != PricingStatusReasonInvalidPricing {
		t.Fatalf("invalid media = %+v", resolution)
	}

	// 非 media 行价格非法（负价）同样 catalog_error。
	negative := resolverTextRow("gpt-negative", "gpt", "builtin", "active", "2026-01-01", -1, 1)
	resolution = ResolvePrice([]CatalogPriceRow{negative}, textQuery("gpt-negative"))
	if resolution.Status != PricingStatusCatalogError {
		t.Fatalf("negative price = %+v", resolution)
	}

	// 同 scope 同名异价 → duplicate_price。
	first := resolverTextRow("gpt-dup", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	second := resolverTextRow("gpt-dup", "gpt", "builtin", "active", "2026-01-01", 2, 2)
	resolution = ResolvePrice([]CatalogPriceRow{first, second}, textQuery("gpt-dup"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonDuplicatePrice {
		t.Fatalf("duplicate = %+v", resolution)
	}
}

func TestResolvePriceIgnoresShutdownFields(t *testing.T) {
	// shutdown_date/catalog_visible 不是 resolver 输入字段：即便值为“停用”也
	// 不影响 active 行计价（目标 §4.2）。
	shutdown := resolverTextRow("gpt-legacy", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	shutdown.Pricing.ShutdownDate = "2025-01-01"
	shutdown.Pricing.CatalogVisible = false
	resolution := ResolvePrice([]CatalogPriceRow{shutdown}, textQuery("gpt-legacy"))
	if resolution.Status != PricingStatusExact {
		t.Fatalf("shutdown/catalog_visible must not filter pricing: %+v", resolution)
	}
}
