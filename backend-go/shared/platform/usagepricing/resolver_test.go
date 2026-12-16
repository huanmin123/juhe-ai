package usagepricing

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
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

// resolverAudioRow / resolverImageRow / audioQuery / imageQuery 构造统一媒体
// 模板行与对应计量维度的请求（T244 基线组样本用例）。
func resolverAudioRow(model, vendor, release string, baseUsd float64) CatalogPriceRow {
	row := resolverRow(model, vendor, "builtin", "active", release)
	row.Pricing.Mode = "audio"
	row.Pricing.MediaPricing = &mediapricing.Pricing{
		Version:         1,
		Unit:            mediapricing.UnitSecond,
		BaseUsd:         baseUsd,
		BaseTier:        "",
		TierMultipliers: map[string]float64{},
	}
	return row
}

func resolverImageRow(model, vendor, release string, baseUsd float64) CatalogPriceRow {
	row := resolverRow(model, vendor, "builtin", "active", release)
	row.Pricing.Mode = "image_generation"
	row.Pricing.MediaPricing = &mediapricing.Pricing{
		Version:  1,
		Unit:     mediapricing.UnitImage,
		BaseUsd:  baseUsd,
		BaseTier: mediapricing.ImageTier1K,
		TierMultipliers: map[string]float64{
			"1k": 1.0, "2k": 1.6, "4k": 3.0,
		},
	}
	return row
}

func audioQuery(model string) PriceQuery {
	return PriceQuery{
		UpstreamModel: model,
		Usage: PriceUsage{
			AudioInputSeconds: ptrFloat64(6),
		},
	}
}

func imageQuery(model string) PriceQuery {
	return PriceQuery{
		UpstreamModel: model,
		Usage: PriceUsage{
			OutputImageCount: ptrInt(1),
			ResolutionTier:   "1k",
		},
	}
}

func ptrFloat64(value float64) *float64 { return &value }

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

// 2026-12-16 系列数字后缀放宽改判：纯数字/点分数字 token 按快照标记进入
// 系列（月日、版本数字），参数规模写法（27b/1.5B）与档位词仍不进系列；
// 品牌级数字守卫不变，只拦截精确/系列均未给出可用价的名字。
func TestResolvePriceAmbiguousNumericSuffix(t *testing.T) {
	base := resolverTextRow("gpt-5.4", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	rows := []CatalogPriceRow{base}

	// 末尾纯数字/小数/点分数字（含数字 token 居中、快照词收尾）按系列参考
	// 命中前缀行。
	for _, model := range []string{"gpt-5.4-27", "gpt-5.4-1.5", "gpt-5.4-4.1.1", "gpt-5.4-2026-08", "gpt-5.4-1017-preview"} {
		resolution := ResolvePrice(rows, textQuery(model))
		if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
			t.Fatalf("%s = %+v, want series gpt-5.4", model, resolution)
		}
	}

	// 参数规模写法不进系列，也不做品牌借价，统一未定价并记录
	// ambiguous_numeric_suffix。
	for _, model := range []string{"gpt-5.4-27b", "gpt-5.4-1.5B"} {
		resolution := ResolvePrice(rows, textQuery(model))
		if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonAmbiguousNumericSuffix {
			t.Fatalf("%s = %+v, want unpriced/%s", model, resolution, PricingStatusReasonAmbiguousNumericSuffix)
		}
	}

	// 生产复刻（2026-12-16 tokenrhythm 案例）：目录前缀行 active 时，月日
	// 快照名按系列参考命中前缀行。
	deepseekBase := resolverTextRow("deepseek-v4.1-flash", "deepseek", "builtin", "active", "2026-09-23", 1, 2)
	resolution := ResolvePrice([]CatalogPriceRow{deepseekBase}, textQuery("deepseek-v4.1-flash-1017"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "deepseek-v4.1-flash" {
		t.Fatalf("deepseek -1017 = %+v, want series deepseek-v4.1-flash", resolution)
	}

	// 最长前缀与数字组合：数字 token 只作后缀标记，前缀竞争取最长。
	flash := resolverTextRow("gpt-5.4-flash", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	flashPro := resolverTextRow("gpt-5.4-flash-pro", "gpt", "builtin", "active", "2026-02-01", 2, 3)
	resolution = ResolvePrice([]CatalogPriceRow{flash, flashPro}, textQuery("gpt-5.4-flash-pro-1017"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4-flash-pro" {
		t.Fatalf("longest prefix = %+v, want series gpt-5.4-flash-pro", resolution)
	}

	// T244 复跑样本改判：qwen 家族纯数字/小数变体按系列参考计价。
	qwenBase := resolverTextRow("qwen3.8-flash", "qwen", "builtin", "active", "2026-09-01", 1, 4)
	qwenRows := []CatalogPriceRow{qwenBase}
	for _, model := range []string{"qwen3.8-flash-27", "qwen3.8-flash-1.5"} {
		resolution := ResolvePrice(qwenRows, textQuery(model))
		if resolution.Status != PricingStatusSeries || resolution.PricingModel != "qwen3.8-flash" {
			t.Fatalf("%s = %+v, want series qwen3.8-flash", model, resolution)
		}
	}
	// 对照：参数规模仍 unpriced/ambiguous_numeric_suffix。
	resolution = ResolvePrice(qwenRows, textQuery("qwen3.8-flash-27b"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonAmbiguousNumericSuffix {
		t.Fatalf("qwen -27b = %+v, want unpriced/%s", resolution, PricingStatusReasonAmbiguousNumericSuffix)
	}
	// 对照：档位词不进入系列（白名单拒绝），但品牌级允许跨档借价。
	resolution = ResolvePrice(qwenRows, textQuery("qwen3.8-flash-pro"))
	if resolution.Status != PricingStatusBrand || resolution.PricingModel != "qwen3.8-flash" {
		t.Fatalf("tier word = %+v, want brand qwen3.8-flash（系列级不借、品牌级跨档借）", resolution)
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

	// 放宽后同名数字精确行不可用不再阻断系列借价（与档位词后缀的品牌借价
	// 既定口径一致）：按可用前缀行落系列参考。
	disabledNumeric := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "disabled", "2026-02-01", 2, 2)
	resolution = ResolvePrice(append(rows, disabledNumeric), textQuery("gpt-5.4-27"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
		t.Fatalf("disabled numeric = %+v, want series gpt-5.4", resolution)
	}

	// 参数规模名无系列路径：同名行不可用时品牌借价被守卫拦截
	//（ambiguous），精确级具体原因优先表达。
	draftNumeric := resolverTextRow("gpt-5.4-27b", "gpt", "builtin", "draft", "2026-02-01", 2, 2)
	resolution = ResolvePrice(append(rows, draftNumeric), textQuery("gpt-5.4-27b"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonRowDraft {
		t.Fatalf("draft numeric = %+v, want unpriced/%s", resolution, PricingStatusReasonRowDraft)
	}

	// 同名数字精确行缺请求档位、前缀行也不提供时：系列无候选、品牌被守卫
	// 拦截，精确级 service_tier_unavailable 优先表达。
	tierNumeric := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	tierQuery := textQuery("gpt-5.4-27")
	tierQuery.ServiceTier = "priority"
	resolution = ResolvePrice(append(rows, tierNumeric), tierQuery)
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonServiceTierUnavailable {
		t.Fatalf("tier numeric = %+v, want unpriced/%s", resolution, PricingStatusReasonServiceTierUnavailable)
	}

	// 互补：前缀行提供请求档位时按系列参考命中（同名行缺档位不阻断）。
	tieredBase := resolverTextRow("gpt-5.4", "gpt", "builtin", "active", "2026-01-01", 1, 1)
	tieredBase.Pricing.SupportedServiceTiers = []string{"priority"}
	tieredBase.Pricing.ServiceTierPrices = billing.ServiceTierPrices{
		"priority": {InputUsdPer1M: ptrFloat(2), OutputUsdPer1M: ptrFloat(3)},
	}
	resolution = ResolvePrice([]CatalogPriceRow{tieredBase, tierNumeric}, tierQuery)
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
		t.Fatalf("tiered series = %+v, want series gpt-5.4", resolution)
	}

	// 同名数字精确行异价并列时不再阻断系列借价：按可用前缀行落系列参考。
	duplicateA := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	duplicateB := resolverTextRow("gpt-5.4-27", "gpt", "builtin", "active", "2026-02-01", 3, 3)
	resolution = ResolvePrice(append(rows, duplicateA, duplicateB), textQuery("gpt-5.4-27"))
	if resolution.Status != PricingStatusSeries || resolution.PricingModel != "gpt-5.4" {
		t.Fatalf("duplicate numeric = %+v, want series gpt-5.4", resolution)
	}

	// 参数规模名同名异价并列：无系列路径，精确级 duplicate_price 优先表达。
	duplicateParamA := resolverTextRow("gpt-5.4-27b", "gpt", "builtin", "active", "2026-02-01", 2, 2)
	duplicateParamB := resolverTextRow("gpt-5.4-27b", "gpt", "builtin", "active", "2026-02-01", 3, 3)
	resolution = ResolvePrice(append(rows, duplicateParamA, duplicateParamB), textQuery("gpt-5.4-27b"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonDuplicatePrice {
		t.Fatalf("duplicate param = %+v, want unpriced/%s", resolution, PricingStatusReasonDuplicatePrice)
	}

	// 无系列路径（目录无任何可用前缀行）：品牌推断成立但候选只有 disabled
	// 行，末尾数字守卫拦下品牌借价（ambiguous），精确级 row_disabled 原因
	// 优先表达。
	resolution = ResolvePrice([]CatalogPriceRow{disabledNumeric}, textQuery("gpt-5.4-27"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonRowDisabled {
		t.Fatalf("no series path = %+v, want unpriced/%s", resolution, PricingStatusReasonRowDisabled)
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

// TestResolvePriceRuntimeBaselineGroups 用 2026-11-28 dev 目录快照重算出的
// P4 基线组真实样本做定向断言（T244）：整组缺发布日期、同日期异价并列组
// 与组内精确命中互不干扰；分组键 = vendor + 请求类别（resolver
// usageCatalogModeFromEndpointModes 词表），媒体样本按秒/按张计量维度请求。
func TestResolvePriceRuntimeBaselineGroups(t *testing.T) {
	// qwen/audio：整组缺发布日期（dev 样本 qwen3-tts-flash / qwen3-asr-flash，
	// 均按秒模板），品牌级多候选异价 → missing_release_date。
	tts := resolverAudioRow("qwen3-tts-flash", "qwen", "", 0.0002)
	asr := resolverAudioRow("qwen3-asr-flash", "qwen", "", 0.0005)
	resolution := ResolvePrice([]CatalogPriceRow{tts, asr}, audioQuery("qwen-speech-x"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonMissingReleaseDate {
		t.Fatalf("qwen/audio whole-missing = %+v, want unpriced/%s", resolution, PricingStatusReasonMissingReleaseDate)
	}
	// 整组缺日期不影响组内精确命中。
	resolution = ResolvePrice([]CatalogPriceRow{tts, asr}, audioQuery("qwen3-asr-flash"))
	if resolution.Status != PricingStatusExact || resolution.PricingModel != "qwen3-asr-flash" {
		t.Fatalf("qwen/audio exact = %+v, want exact qwen3-asr-flash", resolution)
	}

	// gemini/audio：最新一代同日期异价（dev 样本 2025-05-20 两行，按秒模板
	// 价格不同）→ duplicate_price。
	geminiA := resolverAudioRow("gemini-3.1-flash-tts-preview", "gemini", "2025-05-20", 0.00002)
	geminiB := resolverAudioRow("gemini-3.8-flash-tts", "gemini", "2025-05-20", 0.00001)
	resolution = ResolvePrice([]CatalogPriceRow{geminiA, geminiB}, audioQuery("gemini-voice-x"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonDuplicatePrice {
		t.Fatalf("gemini/audio same-date diff = %+v, want unpriced/%s", resolution, PricingStatusReasonDuplicatePrice)
	}

	// minimax/image_generation：2026-11-26 基线后新增的同日期异价组（2026-11-11
	// 两行，按张模板价格不同）→ duplicate_price。
	minimaxA := resolverImageRow("MiniMax-H3-Image", "minimax", "2026-11-11", 0.03)
	minimaxB := resolverImageRow("MiniMax-H3-Image-Highspeed", "minimax", "2026-11-11", 0.06)
	resolution = ResolvePrice([]CatalogPriceRow{minimaxA, minimaxB}, imageQuery("minimax-image-x"))
	if resolution.Status != PricingStatusUnpriced || resolution.Reason != PricingStatusReasonDuplicatePrice {
		t.Fatalf("minimax/image same-date diff = %+v, want unpriced/%s", resolution, PricingStatusReasonDuplicatePrice)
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
