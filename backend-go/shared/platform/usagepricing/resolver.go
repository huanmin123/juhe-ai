package usagepricing

// resolver.go：平台目录计价的唯一四级 resolver（账户连接器与自由模型名
// 改造 §4.1/§4.2）。
//
// 输入是平台目录行（builtin/global；调用方按需附上跨 vendor 行）与本次请求
// 的实际出站名、服务档位和计量维度；输出是命中行、计价快照、pricing_model、
// pricing_status 与 pricing_status_reason。同步/流式、媒体、额度预估、usage
// writer 与 jobs 冻结必须调用本文件，不得各自维护第二套候选规则。
//
// 四级：
//  1. exact：以 models.upstream_model 原始大小写精确匹配（含一跳登记别名），
//     媒体静态层只对同名 active 且 media_pricing_json 为空的 legacy 行补齐；
//  2. series：目录名自动派生的最长有效前缀 + 封闭后缀白名单（日期、`v` 版本、
//     快照词、纯数字/点分数字标记；参数规模与档位词拒绝）；
//  3. brand：按出站名推断品牌，同品牌、同请求类别/计量单位取发布日期最新价
//     （允许跨分辨率档借价）；出站名末尾是裸数字/小数/参数规模时不做品牌
//     借价，直接未定价（ambiguous_numeric_suffix）；
//  4. unpriced：无候选，金额记 0 并保存 reason。
//
// 计价身份（vendor）取命中行自身，不取账户 vendor：同一出站名在多家目录行
// 出现时，先按品牌一致收窄，再按 builtin > global 归并。

import (
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-platform/mediapricing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
	"github.com/huanminabc/juhe-ai/backend-go-platform/vendorinfer"
)

// pricingStatus* / pricingStatusReason* 是 usage_records.pricing_status 与
// pricing_status_reason 的封闭取值（模型价格与用量统计口径 §2.12）。
const (
	PricingStatusExact        = "exact"
	PricingStatusSeries       = "series"
	PricingStatusBrand        = "brand"
	PricingStatusFree         = "free"
	PricingStatusUnpriced     = "unpriced"
	PricingStatusCatalogError = "catalog_error"

	PricingStatusReasonRowDisabled            = "row_disabled"
	PricingStatusReasonRowDraft               = "row_draft"
	PricingStatusReasonMissingReleaseDate     = "missing_release_date"
	PricingStatusReasonDuplicatePrice         = "duplicate_price"
	PricingStatusReasonServiceTierUnavailable = "service_tier_unavailable"
	PricingStatusReasonNoCandidate            = "no_candidate"
	PricingStatusReasonInvalidPricing         = "invalid_pricing"
	PricingStatusReasonCatalogReadFailed      = "catalog_read_failed"
	// PricingStatusReasonAmbiguousNumericSuffix 用于精确/系列均未给出可用价、
	// 出站名末尾是裸数字/小数/参数规模（27、1.5、27b、1.5B）的品牌级请求：
	// 这类 token 无法区分版本、参数规模与型号变体，品牌借价会产生错误价格，
	// 统一按未定价处理。纯数字/小数后缀已在系列级按快照标记命中（2026-12-16
	// 放宽），本原因现主要覆盖无系列前缀行与参数规模名。
	PricingStatusReasonAmbiguousNumericSuffix = "ambiguous_numeric_suffix"
)

// exactPriceAliases 是已核实的精确等价别名（仅精确未命中时一跳收敛；不覆盖
// 同名精确行，不参与系列/品牌）。精确等价别名的唯一事实源；billing 静态查表
// 不再维护第二份。
var exactPriceAliases = map[string]string{
	"gpt-5.6": "gpt-5.6-sol",
}

// CatalogPriceRow 是一行参与计价的平台目录行。Pricing 承载价目与计费策略
// 输入；UpstreamModel 是计价身份（models.upstream_model），PublicModel 只作
// 展示，不参与取价。
type CatalogPriceRow struct {
	Pricing       billing.Pricing
	VendorCode    string
	PublicModel   string
	UpstreamModel string
	Scope         string
	Status        string
}

// PriceUsage 是本次请求的计量维度（可选字段语义与 billing.CostInput 一致）。
type PriceUsage struct {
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
	TtsInputChars      *int64
	AudioInputSeconds  *float64
	OutputVideoSeconds *float64
	VideoCalls         *float64
	ResolutionTier     string
	QuantitySource     string
	// CacheAccounting 是请求级缓存计入语义覆盖（Kimi Anthropic Messages 面
	// 用 excluded）；空值跟随 provider policy。
	CacheAccounting billing.CacheAccounting
}

// PriceQuery 是一次计价请求。
type PriceQuery struct {
	// UpstreamModel 是实际发给上游的完整模型名（映射/通配解析后的出站名）。
	UpstreamModel string
	// ProviderCode 是账户 vendor，仅用于诊断/兜底排序，不参与价目身份。
	ProviderCode string
	ServiceTier  string
	Usage        PriceUsage
}

// PriceResolution 是 resolver 的结论。Row/Breakdown 只在命中时非 nil；
// PricingModel 是命中目录行的 upstream_model。
type PriceResolution struct {
	Row          *billing.Pricing
	Breakdown    *billing.CostBreakdown
	PricingModel string
	Status       string
	Reason       string
}

// HasDimensions 报告本次请求是否带有可计费用量；零维度只解析价格身份，
// 不产生计费快照。
func (u PriceUsage) HasDimensions() bool {
	return u.InputTokens != nil || u.OutputTokens != nil ||
		u.CacheReadTokens != nil || u.CacheWriteTokens != nil ||
		u.CacheWrite1hTokens != nil || u.ThinkingTokens != nil ||
		u.InputImageTokens != nil || u.OutputImageTokens != nil ||
		u.InputAudioTokens != nil || u.OutputAudioTokens != nil ||
		u.OutputImageCount != nil || u.TtsInputChars != nil ||
		u.AudioInputSeconds != nil || u.OutputVideoSeconds != nil ||
		u.VideoCalls != nil
}

// CostInput 把请求维度投影到计费引擎输入；providerCode 必须传命中行 vendor。
func (u PriceUsage) CostInput(providerCode string, serviceTier string) billing.CostInput {
	return billing.CostInput{
		ProviderCode:       providerCode,
		ServiceTier:        serviceTier,
		InputTokens:        intToFloat(u.InputTokens),
		OutputTokens:       intToFloat(u.OutputTokens),
		CacheReadTokens:    intToFloat(u.CacheReadTokens),
		CacheWriteTokens:   intToFloat(u.CacheWriteTokens),
		CacheWrite1hTokens: intToFloat(u.CacheWrite1hTokens),
		ThinkingTokens:     intToFloat(u.ThinkingTokens),
		InputImageTokens:   intToFloat(u.InputImageTokens),
		OutputImageTokens:  intToFloat(u.OutputImageTokens),
		InputAudioTokens:   intToFloat(u.InputAudioTokens),
		OutputAudioTokens:  intToFloat(u.OutputAudioTokens),
		OutputImageCount:   intToFloat(u.OutputImageCount),
		TtsInputChars:      int64ToFloat(u.TtsInputChars),
		AudioInputSeconds:  u.AudioInputSeconds,
		OutputVideoSeconds: u.OutputVideoSeconds,
		VideoCalls:         u.VideoCalls,
		ResolutionTier:     u.ResolutionTier,
		QuantitySource:     u.QuantitySource,
		CacheAccounting:    u.CacheAccounting,
	}
}

// ResolvePrice 按四级阶梯解析出站名价格。rows 可以包含禁用/草稿行与跨
// vendor 行；目录 scope 只有 builtin/global（personal 已随 P5c1 退役）。
func ResolvePrice(rows []CatalogPriceRow, query PriceQuery) PriceResolution {
	model := strings.TrimSpace(query.UpstreamModel)
	if model == "" {
		return unpricedResolution(PricingStatusReasonNoCandidate)
	}
	rows = priceableRows(rows)

	exactRows := rowsForExactModel(rows, model)
	exactReason := ""
	if len(exactRows) > 0 {
		result := resolveExactLevel(exactRows, query)
		if result.found {
			return result.resolution
		}
		if result.invalid {
			return catalogErrorResolution(PricingStatusReasonInvalidPricing)
		}
		exactReason = result.reason
	}

	if result := resolveSeriesLevel(rows, query); result.found {
		return result.resolution
	} else if result.invalid {
		return catalogErrorResolution(PricingStatusReasonInvalidPricing)
	}

	brandReason := ""
	if result := resolveBrandLevel(rows, query); result.found {
		return result.resolution
	} else if result.invalid {
		return catalogErrorResolution(PricingStatusReasonInvalidPricing)
	} else {
		brandReason = result.reason
	}

	if brandReason != "" {
		// 同名精确行存在但不可用时，其诊断比品牌级裸数字守卫更具体：
		// disabled/draft 行、档位缺失或精确异价才是本次未定价的直接原因，
		// 不应被 ambiguous_numeric_suffix 覆盖。
		if brandReason == PricingStatusReasonAmbiguousNumericSuffix &&
			exactReason != "" && exactReason != PricingStatusReasonNoCandidate {
			return unpricedResolution(exactReason)
		}
		return unpricedResolution(brandReason)
	}
	if exactReason == "" {
		exactReason = PricingStatusReasonNoCandidate
	}
	return unpricedResolution(exactReason)
}

// CatalogReadErrorResolution 是目录读取失败时的统一结论（catalog_error）。
func CatalogReadErrorResolution() PriceResolution {
	return catalogErrorResolution(PricingStatusReasonCatalogReadFailed)
}

type levelResult struct {
	resolution PriceResolution
	found      bool
	invalid    bool
	reason     string
}

func resolveExactLevel(rows []CatalogPriceRow, query PriceQuery) levelResult {
	return resolveCandidateLevel(rows, query, PricingStatusExact)
}

func resolveSeriesLevel(rows []CatalogPriceRow, query PriceQuery) levelResult {
	model := strings.TrimSpace(query.UpstreamModel)
	prefix, ok := longestSeriesPrefix(rows, model)
	if !ok {
		return levelResult{reason: PricingStatusReasonNoCandidate}
	}
	candidates := make([]CatalogPriceRow, 0, 4)
	for _, row := range rows {
		if row.UpstreamModel == prefix {
			candidates = append(candidates, row)
		}
	}
	result := resolveCandidateLevel(candidates, query, PricingStatusSeries)
	// 系列未命中的具体原因不向上传播：品牌级仍可能命中；最终无候选时由
	// exact 级 reason 或 no_candidate 表达。
	if !result.found {
		result.reason = ""
	}
	return result
}

func resolveBrandLevel(rows []CatalogPriceRow, query PriceQuery) levelResult {
	model := strings.TrimSpace(query.UpstreamModel)
	brand := inferPriceBrand(rows, model)
	if brand == "" {
		return levelResult{reason: PricingStatusReasonNoCandidate}
	}
	candidates := make([]CatalogPriceRow, 0, len(rows))
	for _, row := range rows {
		if strings.EqualFold(strings.TrimSpace(row.VendorCode), brand) {
			candidates = append(candidates, row)
		}
	}
	if len(candidates) == 0 {
		return levelResult{reason: PricingStatusReasonNoCandidate}
	}
	// 精确与系列均未命中时，末尾裸数字/小数/参数规模不参与品牌借价（纯数字/
	// 小数后缀通常已在系列级命中）：这类名字的语义无法从名字判定，如
	// gpt-5.4-27b。
	if hasAmbiguousNumericSuffix(model) {
		return levelResult{reason: PricingStatusReasonAmbiguousNumericSuffix}
	}
	return resolveBrandCandidates(candidates, query, brand)
}

// resolveCandidateLevel 处理 exact/series 两级：active、请求维度/档位相容、
// 品牌收窄、builtin > global 归并；仍异价则 duplicate_price。
func resolveCandidateLevel(rows []CatalogPriceRow, query PriceQuery, status string) levelResult {
	active := activeRows(rows)
	if len(active) == 0 {
		return levelResult{reason: inactiveExactReason(rows)}
	}
	compatible := make([]resolvedCandidate, 0, len(active))
	invalidCount := 0
	for _, row := range active {
		if rowHasIllegalPrice(row) {
			invalidCount++
			continue
		}
		candidate, ok := compatibleCandidate(row, query)
		if !ok {
			continue
		}
		compatible = append(compatible, candidate)
	}
	if len(compatible) == 0 {
		if invalidCount == len(active) {
			return levelResult{invalid: true}
		}
		return levelResult{reason: levelFailureReason(active, query)}
	}
	compatible = narrowByBrand(compatible, inferPriceBrand(rows, query.UpstreamModel))
	compatible = narrowByScope(compatible)
	if len(compatible) > 1 {
		if !samePriceFacts(compatible) {
			return levelResult{reason: PricingStatusReasonDuplicatePrice}
		}
		sortResolvedCandidates(compatible)
	}
	chosen := compatible[0]
	return levelResult{
		found:      true,
		resolution: resolutionFor(chosen, status, query),
	}
}

// resolveBrandCandidates 处理品牌级：同品牌、同类别/计量单位，按发布日期
// 取最新；缺日期按“先排除缺日期行，全缺时唯一/同价可用，异价未定价”。
// 允许同计量单位跨分辨率档借价（BorrowResolutionTier）。
func resolveBrandCandidates(rows []CatalogPriceRow, query PriceQuery, brand string) levelResult {
	_ = brand
	active := activeRows(rows)
	if len(active) == 0 {
		return levelResult{reason: inactiveExactReason(rows)}
	}
	compatible := make([]resolvedCandidate, 0, len(active))
	invalidCount := 0
	for _, row := range active {
		if rowHasIllegalPrice(row) {
			invalidCount++
			continue
		}
		candidate, ok := compatibleCandidate(row, query)
		if !ok {
			continue
		}
		compatible = append(compatible, candidate)
	}
	if len(compatible) == 0 {
		if invalidCount == len(active) {
			return levelResult{invalid: true}
		}
		return levelResult{reason: levelFailureReason(active, query)}
	}
	compatible = dedupeByModelScope(compatible)

	dated := make([]resolvedCandidate, 0, len(compatible))
	for _, candidate := range compatible {
		if strings.TrimSpace(candidate.row.Pricing.ReleaseDate) != "" {
			dated = append(dated, candidate)
		}
	}
	if len(dated) > 0 {
		latest := ""
		for _, candidate := range dated {
			if date := strings.TrimSpace(candidate.row.Pricing.ReleaseDate); date > latest {
				latest = date
			}
		}
		top := make([]resolvedCandidate, 0, len(dated))
		for _, candidate := range dated {
			if strings.TrimSpace(candidate.row.Pricing.ReleaseDate) == latest {
				top = append(top, candidate)
			}
		}
		if len(top) > 1 && !samePriceFacts(top) {
			return levelResult{reason: PricingStatusReasonDuplicatePrice}
		}
		sortResolvedCandidates(top)
		return levelResult{found: true, resolution: resolutionFor(top[0], PricingStatusBrand, query)}
	}

	// 全部候选缺发布日期：唯一候选可用；多个候选价格全同可用其一；异价未定价。
	if len(compatible) > 1 && !samePriceFacts(compatible) {
		return levelResult{reason: PricingStatusReasonMissingReleaseDate}
	}
	sortResolvedCandidates(compatible)
	return levelResult{found: true, resolution: resolutionFor(compatible[0], PricingStatusBrand, query)}
}

type resolvedCandidate struct {
	row       CatalogPriceRow
	breakdown *billing.CostBreakdown
}

func compatibleCandidate(row CatalogPriceRow, query PriceQuery) (resolvedCandidate, bool) {
	if !rowProvidesServiceTier(row, query.ServiceTier) {
		return resolvedCandidate{}, false
	}
	pricing := row.Pricing
	pricing.Model = row.UpstreamModel
	pricing.ProviderCode = firstNonEmptyPriceString(row.VendorCode, pricing.ProviderCode)
	input := query.Usage.CostInput(pricing.ProviderCode, query.ServiceTier)
	if breakdown := billing.BuildCostBreakdown(&pricing, input); breakdown != nil {
		return resolvedCandidate{row: row, breakdown: breakdown}, true
	}
	if !query.Usage.HasDimensions() && rowHasAnyPrice(row) {
		return resolvedCandidate{row: row}, true
	}
	return resolvedCandidate{}, false
}

func resolutionFor(candidate resolvedCandidate, status string, query PriceQuery) PriceResolution {
	pricing := candidate.row.Pricing
	pricing.Model = candidate.row.UpstreamModel
	pricing.ProviderCode = firstNonEmptyPriceString(candidate.row.VendorCode, pricing.ProviderCode)
	resolvedStatus := status
	if status == PricingStatusExact && candidate.breakdown != nil &&
		query.Usage.HasDimensions() && breakdownIsFree(candidate.breakdown) {
		resolvedStatus = PricingStatusFree
	}
	return PriceResolution{
		Row:          &pricing,
		Breakdown:    candidate.breakdown,
		PricingModel: candidate.row.UpstreamModel,
		Status:       resolvedStatus,
	}
}

// rowProvidesServiceTier 实现“非 default 档位必须提供同档位价，不回退
// standard”：档位不在 supported 列表或 serviceTierPrices 缺该键即不相容。
func rowProvidesServiceTier(row CatalogPriceRow, serviceTier string) bool {
	tier := normalizePriceServiceTier(serviceTier)
	if tier == "" {
		return true
	}
	supported := false
	for _, value := range row.Pricing.SupportedServiceTiers {
		if strings.TrimSpace(value) == tier {
			supported = true
			break
		}
	}
	if !supported {
		return false
	}
	_, ok := row.Pricing.ServiceTierPrices[tier]
	return ok
}

func normalizePriceServiceTier(value string) string {
	tier := strings.TrimSpace(value)
	if tier == "" || tier == "default" || tier == "standard" {
		return ""
	}
	return tier
}

// levelFailureReason 区分“档位不可用”和通用无候选：所有 active 行都有价但
// 都缺请求档位时记 service_tier_unavailable。
func levelFailureReason(active []CatalogPriceRow, query PriceQuery) string {
	if normalizePriceServiceTier(query.ServiceTier) == "" {
		return PricingStatusReasonNoCandidate
	}
	anyPriced := false
	for _, row := range active {
		if !rowHasAnyPrice(row) {
			continue
		}
		anyPriced = true
		if rowProvidesServiceTier(row, query.ServiceTier) {
			return PricingStatusReasonNoCandidate
		}
	}
	if anyPriced {
		return PricingStatusReasonServiceTierUnavailable
	}
	return PricingStatusReasonNoCandidate
}

// inactiveExactReason 给“同名精确行全非 active”的最终原因：draft 优先于
// disabled（同名列只有 draft 时记 row_draft）。
func inactiveExactReason(rows []CatalogPriceRow) string {
	sawDraft := false
	sawOther := false
	for _, row := range rows {
		switch strings.TrimSpace(row.Status) {
		case "draft":
			sawDraft = true
		case "disabled":
			sawOther = true
		default:
			if strings.TrimSpace(row.Status) != "active" {
				sawOther = true
			}
		}
	}
	if sawDraft && !sawOther {
		return PricingStatusReasonRowDraft
	}
	if sawOther {
		return PricingStatusReasonRowDisabled
	}
	return PricingStatusReasonNoCandidate
}

func priceableRows(rows []CatalogPriceRow) []CatalogPriceRow {
	out := make([]CatalogPriceRow, 0, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.UpstreamModel) == "" {
			continue
		}
		// 媒体静态层只对同名 active 且 media_pricing_json 为空的 legacy 行
		// 补齐秒/次/字符价；不覆盖 DB 模板，也不为 disabled/draft 行补价。
		if strings.TrimSpace(row.Status) == "active" && row.Pricing.MediaPricing == nil &&
			!row.Pricing.MediaPricingInvalid {
			if media := billing.FindProviderModelMediaPricing(row.VendorCode, row.UpstreamModel); media != nil {
				if row.Pricing.TtsInputUsdPer1MChars == nil {
					row.Pricing.TtsInputUsdPer1MChars = media.TtsInputUsdPer1MChars
				}
				if row.Pricing.AudioInputUsdPerSecond == nil {
					row.Pricing.AudioInputUsdPerSecond = media.AudioInputUsdPerSecond
				}
				if row.Pricing.VideoOutputUsdPerSecond == nil {
					row.Pricing.VideoOutputUsdPerSecond = media.VideoOutputUsdPerSecond
				}
				if row.Pricing.VideoOutputUsdPerCall == nil {
					row.Pricing.VideoOutputUsdPerCall = media.VideoOutputUsdPerCall
				}
			}
		}
		out = append(out, row)
	}
	return out
}

func rowsForExactModel(rows []CatalogPriceRow, model string) []CatalogPriceRow {
	out := exactRowsByName(rows, model)
	if len(out) > 0 {
		return out
	}
	if alias, ok := exactPriceAliases[model]; ok {
		return exactRowsByName(rows, alias)
	}
	return nil
}

func exactRowsByName(rows []CatalogPriceRow, name string) []CatalogPriceRow {
	out := make([]CatalogPriceRow, 0, 2)
	for _, row := range rows {
		if strings.TrimSpace(row.UpstreamModel) == name {
			out = append(out, row)
		}
	}
	return out
}

func activeRows(rows []CatalogPriceRow) []CatalogPriceRow {
	out := make([]CatalogPriceRow, 0, len(rows))
	for _, row := range rows {
		if strings.TrimSpace(row.Status) == "active" {
			out = append(out, row)
		}
	}
	return out
}

func narrowByBrand(candidates []resolvedCandidate, brand string) []resolvedCandidate {
	if brand == "" {
		return candidates
	}
	out := make([]resolvedCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.EqualFold(strings.TrimSpace(candidate.row.VendorCode), brand) {
			out = append(out, candidate)
		}
	}
	if len(out) == 0 {
		return candidates
	}
	return out
}

// narrowByScope 按 builtin > global 归并；同优先级保留全部（交给异价判定）。
func narrowByScope(candidates []resolvedCandidate) []resolvedCandidate {
	best := 0
	for _, candidate := range candidates {
		if priority := scopePriority(candidate.row.Scope); priority > best {
			best = priority
		}
	}
	out := make([]resolvedCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if scopePriority(candidate.row.Scope) == best {
			out = append(out, candidate)
		}
	}
	return out
}

func scopePriority(scope string) int {
	switch strings.TrimSpace(scope) {
	case "builtin":
		return 2
	case "global":
		return 1
	default:
		return 0
	}
}

// dedupeByModelScope 对品牌级的同一条目录名（upstream_model）按 builtin >
// global 归并；不同目录名之间仍按发布日期竞争，不因存在任一 builtin 行就
// 丢弃全部 global 行。
func dedupeByModelScope(candidates []resolvedCandidate) []resolvedCandidate {
	best := map[string]int{}
	for _, candidate := range candidates {
		name := candidate.row.UpstreamModel
		if priority := scopePriority(candidate.row.Scope); priority > best[name] {
			best[name] = priority
		}
	}
	out := make([]resolvedCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if scopePriority(candidate.row.Scope) == best[candidate.row.UpstreamModel] {
			out = append(out, candidate)
		}
	}
	return out
}

func sortResolvedCandidates(candidates []resolvedCandidate) {
	sort.SliceStable(candidates, func(left, right int) bool {
		l, r := candidates[left].row, candidates[right].row
		li, ri := int64Max(), int64Max()
		if l.Pricing.CatalogOrder != nil {
			li = int64(*l.Pricing.CatalogOrder)
		}
		if r.Pricing.CatalogOrder != nil {
			ri = int64(*r.Pricing.CatalogOrder)
		}
		if li != ri {
			return li < ri
		}
		if l.UpstreamModel != r.UpstreamModel {
			return l.UpstreamModel < r.UpstreamModel
		}
		return l.VendorCode < r.VendorCode
	})
}

func int64Max() int64 { return math.MaxInt64 }

// samePriceFacts 报告候选是否价格事实完全一致（同价并列可任选；异价不唯一）。
func samePriceFacts(candidates []resolvedCandidate) bool {
	if len(candidates) < 2 {
		return true
	}
	first := candidates[0].row.Pricing
	for _, candidate := range candidates[1:] {
		if !reflect.DeepEqual(first.PriceSet, candidate.row.Pricing.PriceSet) ||
			!reflect.DeepEqual(first.ServiceTierPrices, candidate.row.Pricing.ServiceTierPrices) ||
			!reflect.DeepEqual(first.SupportedServiceTiers, candidate.row.Pricing.SupportedServiceTiers) ||
			first.Mode != candidate.row.Pricing.Mode ||
			first.MediaPricingInvalid != candidate.row.Pricing.MediaPricingInvalid ||
			!mediaPricingEqual(first.MediaPricing, candidate.row.Pricing.MediaPricing) ||
			!longContextEqual(first, candidate.row.Pricing) {
			return false
		}
	}
	return true
}

func mediaPricingEqual(left, right *mediapricing.Pricing) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return reflect.DeepEqual(*left, *right)
}

func longContextEqual(left, right billing.Pricing) bool {
	return intPtrEqual(left.LongContextInputTokenThreshold, right.LongContextInputTokenThreshold) &&
		left.LongContextInputTokenThresholdInclusive == right.LongContextInputTokenThresholdInclusive &&
		floatPtrEqual(left.LongContextInputCostMultiplier, right.LongContextInputCostMultiplier) &&
		floatPtrEqual(left.LongContextOutputCostMultiplier, right.LongContextOutputCostMultiplier)
}

func intPtrEqual(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func floatPtrEqual(left, right *float64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func breakdownIsFree(breakdown *billing.CostBreakdown) bool {
	if breakdown == nil || breakdown.AccountChargeUsd == nil || *breakdown.AccountChargeUsd != 0 {
		return false
	}
	for _, item := range breakdown.LineItems {
		if item.UnitPriceUsd != 0 || item.CostUsd != 0 {
			return false
		}
	}
	return true
}

// rowHasAnyPrice 报告行是否存在任一可计价格（含媒体模板与免费 0 价）。
func rowHasAnyPrice(row CatalogPriceRow) bool {
	pricing := row.Pricing
	if pricing.MediaPricingInvalid {
		return false
	}
	if pricing.MediaPricing != nil {
		return true
	}
	set := pricing.PriceSet
	return set.InputUsdPer1M != nil || set.OutputUsdPer1M != nil ||
		set.CachedInputUsdPer1M != nil || set.CacheWriteUsdPer1M != nil ||
		set.CacheWrite1hUsdPer1M != nil || set.CacheStorageUsdPer1MPerHour != nil ||
		set.ImageInputUsdPer1M != nil || set.ImageOutputUsdPer1M != nil ||
		set.AudioInputUsdPer1M != nil || set.AudioOutputUsdPer1M != nil ||
		set.OutputUsdPerImage != nil || set.TtsInputUsdPer1MChars != nil ||
		set.AudioInputUsdPerSecond != nil || set.VideoOutputUsdPerSecond != nil ||
		set.VideoOutputUsdPerCall != nil
}

// rowHasIllegalPrice 报告选中行是否存在负价/NaN/Inf（价格数据非法 →
// catalog_error，不当作免费或未定价）。
func rowHasIllegalPrice(row CatalogPriceRow) bool {
	pricing := row.Pricing
	if pricing.MediaPricingInvalid {
		return true
	}
	if mediaPricingIllegal(pricing.MediaPricing) {
		return true
	}
	for _, value := range priceSetValues(pricing.PriceSet) {
		if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0) {
			return true
		}
	}
	for _, set := range pricing.ServiceTierPrices {
		for _, value := range priceSetValues(set) {
			if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0) {
				return true
			}
		}
	}
	return false
}

func mediaPricingIllegal(pricing *mediapricing.Pricing) bool {
	return pricing != nil && (math.IsNaN(pricing.BaseUsd) || math.IsInf(pricing.BaseUsd, 0) || pricing.BaseUsd < 0)
}

func priceSetValues(set billing.PriceSet) []*float64 {
	return []*float64{
		set.InputUsdPer1M, set.OutputUsdPer1M, set.CachedInputUsdPer1M,
		set.CacheWriteUsdPer1M, set.CacheWrite1hUsdPer1M, set.CacheStorageUsdPer1MPerHour,
		set.ImageInputUsdPer1M, set.ImageOutputUsdPer1M,
		set.AudioInputUsdPer1M, set.AudioOutputUsdPer1M, set.OutputUsdPerImage,
		set.TtsInputUsdPer1MChars, set.AudioInputUsdPerSecond,
		set.VideoOutputUsdPerSecond, set.VideoOutputUsdPerCall,
	}
}

// inferPriceBrand 按出站名推断品牌：目录精确/最长前缀 + 静态前缀表；冲突或
// 未命中返回空串。
func inferPriceBrand(rows []CatalogPriceRow, model string) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}
	entries := make([]vendorinfer.Entry, 0, len(rows))
	for _, row := range rows {
		vendor := strings.TrimSpace(row.VendorCode)
		if vendor == "" {
			continue
		}
		entries = append(entries, vendorinfer.Entry{
			Vendor:        vendor,
			PublicModel:   row.PublicModel,
			UpstreamModel: row.UpstreamModel,
		})
	}
	result := vendorinfer.NewCatalog(entries).Infer([]string{model})
	if !result.OK {
		return ""
	}
	return result.Vendor
}

// longestSeriesPrefix 返回最长有效系列前缀：目录名必须含数字或 '-'，请求名
// 必须由该前缀 + 分隔符 + 封闭白名单后缀组成。
func longestSeriesPrefix(rows []CatalogPriceRow, model string) (string, bool) {
	if model == "" {
		return "", false
	}
	seen := map[string]struct{}{}
	best := ""
	for _, row := range rows {
		if strings.TrimSpace(row.Status) != "active" {
			continue
		}
		prefix := strings.TrimSpace(row.UpstreamModel)
		if prefix == "" {
			continue
		}
		if _, ok := seen[prefix]; ok {
			continue
		}
		seen[prefix] = struct{}{}
		if !seriesPrefixEligible(prefix) {
			continue
		}
		suffix, ok := seriesSuffix(model, prefix)
		if !ok || !validSeriesSuffix(suffix) {
			continue
		}
		if len(prefix) > len(best) {
			best = prefix
		}
	}
	return best, best != ""
}

func seriesPrefixEligible(prefix string) bool {
	hasDigit := false
	for _, char := range prefix {
		if char >= '0' && char <= '9' {
			hasDigit = true
			break
		}
	}
	return hasDigit || strings.Contains(prefix, "-")
}

func seriesSuffix(model, prefix string) (string, bool) {
	if !strings.HasPrefix(model, prefix) || model == prefix {
		return "", false
	}
	rest := model[len(prefix):]
	if strings.HasSuffix(prefix, "-") {
		rest = strings.TrimPrefix(rest, "-")
	} else {
		if !strings.HasPrefix(rest, "-") {
			return "", false
		}
		rest = rest[1:]
	}
	if rest == "" {
		return "", false
	}
	return rest, true
}

var (
	seriesDatePattern    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$|^\d{8}$`)
	seriesVersionPattern = regexp.MustCompile(`^v\d+(?:\.\d+)*$`)
	// seriesNumericTokenPattern 接受纯数字/点分数字 token（1017、27、1.5、
	// 4.1.1、2026）：快照日期、月日与其他数字型版本标记按快照处理
	//（2026-12-16 放宽，形态范围见待办 C3）；参数规模写法（27b、1.5B）不在内，
	// 仍由 ambiguousNumericSuffixPattern 在品牌级拦截。
	seriesNumericTokenPattern = regexp.MustCompile(`^\d+(?:\.\d+)*$`)
	// ambiguousNumericSuffixPattern 识别出站名最后一个 '-' 分隔 token 里的
	// 裸数字、小数与参数规模写法（27、1.5、27b、1.5B）。
	ambiguousNumericSuffixPattern = regexp.MustCompile(`^\d+(?:\.\d+)?[bB]?$`)
)

func hasAmbiguousNumericSuffix(model string) bool {
	index := strings.LastIndex(model, "-")
	if index < 0 || index == len(model)-1 {
		return false
	}
	return ambiguousNumericSuffixPattern.MatchString(model[index+1:])
}

var seriesSnapshotTokens = map[string]struct{}{
	"preview":  {},
	"latest":   {},
	"beta":     {},
	"snapshot": {},
	"alpha":    {},
	"rc":       {},
}

func validSeriesSuffix(suffix string) bool {
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		return false
	}
	if seriesDatePattern.MatchString(suffix) {
		return true
	}
	for _, token := range strings.Split(suffix, "-") {
		if token == "" {
			return false
		}
		if _, ok := seriesSnapshotTokens[token]; ok {
			continue
		}
		if seriesVersionPattern.MatchString(token) {
			continue
		}
		// 纯数字/点分数字（1017、27、1.5 与 2026-08 的分词）按快照标记进入
		// 系列（2026-12-16 放宽）；参数规模写法（27b、1.5B）与档位/变体词仍
		// 拒绝。
		if seriesNumericTokenPattern.MatchString(token) {
			continue
		}
		return false
	}
	return true
}

func unpricedResolution(reason string) PriceResolution {
	return PriceResolution{Status: PricingStatusUnpriced, Reason: reason}
}

func catalogErrorResolution(reason string) PriceResolution {
	return PriceResolution{Status: PricingStatusCatalogError, Reason: reason}
}

func intToFloat(value *int) *float64 {
	if value == nil {
		return nil
	}
	out := float64(*value)
	return &out
}

func int64ToFloat(value *int64) *float64 {
	if value == nil {
		return nil
	}
	out := float64(*value)
	return &out
}

func firstNonEmptyPriceString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
