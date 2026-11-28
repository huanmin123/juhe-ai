package billing

// Provider model pricing lookup closure, ported from
// backend/src/modules/model-pricing/model-pricing.service.ts
// (listProviderModelPricing / getProviderModelPricing /
// findProviderModelPricing). This is the built-in snapshot lookup the
// catalog assembly path uses; runtime catalog consumption
// (model-catalog.service.ts findCatalogItem) is a plain trim-equality
// match over merged rows and never applies candidates/alias fallback.

import (
	"sort"
	"strings"
)

// FindProviderModelMediaPricing 返回静态快照中同名目录行的 legacy 媒体单价
// （TTS 字符 / 音频秒 / 视频秒 / 视频按次），只做 trim 精确匹配：不展开
// 候选、不套 canonical 别名、不按 shutdown 过滤。调用方（统一 resolver）
// 只在同名目录行 status=active 且 media_pricing_json 为空时用它补齐媒体
// 维度；这不是第二套查价规则，只是媒体静态层的数据源。
func FindProviderModelMediaPricing(providerCode string, model string) *PriceSet {
	entry := providerEntryFor(providerCode)
	if entry == nil {
		return nil
	}
	name := strings.TrimSpace(model)
	if name == "" {
		return nil
	}
	for index := range entry.rawModels {
		item := &entry.rawModels[index]
		if strings.TrimSpace(item.Model) != name {
			continue
		}
		set := PriceSet{
			TtsInputUsdPer1MChars:   perMillion(item.TtsInputCostPerChar),
			AudioInputUsdPerSecond:  finite(item.AudioInputCostPerSecond),
			VideoOutputUsdPerSecond: finite(item.VideoOutputCostPerSecond),
			VideoOutputUsdPerCall:   finite(item.VideoOutputCostPerCall),
		}
		if set.TtsInputUsdPer1MChars == nil && set.AudioInputUsdPerSecond == nil &&
			set.VideoOutputUsdPerSecond == nil && set.VideoOutputUsdPerCall == nil {
			return nil
		}
		return &set
	}
	return nil
}

// ListProviderModelPricing mirrors listProviderModelPricing: every
// non-shutdown snapshot row of the provider as of today (UTC), sorted by
// compareProviderModels (catalog order, release date desc, model asc).
// providerCode is normalized like normalizeProviderToken; unknown
// providers yield an empty list.
func ListProviderModelPricing(providerCode string) []*Pricing {
	return ListProviderModelPricingAsOf(providerCode, currentUTCDate())
}

// ListProviderModelPricingAsOf mirrors listProviderModelPricingAsOf with an
// explicit shutdown cutoff (ISO date, compared as a string).
func ListProviderModelPricingAsOf(providerCode string, asOfDate string) []*Pricing {
	normalized := normalizeProviderToken(providerCode)
	if normalized == "" {
		return nil
	}
	entry := providerEntryFor(normalized)
	if entry == nil || len(entry.rawModels) == 0 {
		return nil
	}
	out := make([]*Pricing, 0, len(entry.rawModels))
	for index := range entry.rawModels {
		item := &entry.rawModels[index]
		if hasModelShutdown(item, asOfDate) {
			continue
		}
		out = append(out, toProviderModelPricing(item, entry, normalized))
	}
	sort.SliceStable(out, func(i, j int) bool { return compareProviderModels(out[i], out[j]) < 0 })
	return out
}

// FindProviderModelPricing mirrors getProviderModelPricing + the
// findProviderModelPricing lookup closure: exact normalized name first,
// then the per-provider candidate list. 精确等价别名（如 gpt-5.6 →
// gpt-5.6-sol）只由 shared/platform/usagepricing 的唯一 resolver 维护；
// 本函数是静态快照查表，不再持有第二份别名规则。Shutdown rows are skipped;
// unavailable OpenAI models never resolve. Returns nil for unknown
// providers/models.
func FindProviderModelPricing(providerCode string, model string) *Pricing {
	return FindProviderModelPricingAsOf(providerCode, model, currentUTCDate())
}

// FindProviderModelPricingAsOf is FindProviderModelPricing with an explicit
// shutdown cutoff.
func FindProviderModelPricingAsOf(providerCode string, model string, asOfDate string) *Pricing {
	normalized := normalizeProviderToken(providerCode)
	if normalized == "" || model == "" {
		return nil
	}
	entry := providerEntryFor(normalized)
	if entry == nil || len(entry.rawModels) == 0 {
		return nil
	}
	raw := findRawProviderModelPricing(entry, normalizeWhitespace(model), asOfDate)
	if raw == nil {
		return nil
	}
	return toProviderModelPricing(raw, entry, normalized)
}

// findRawProviderModelPricing mirrors findProviderModelPricing
// (model-pricing.service.ts:158-185) over the driver's raw rows. Each layer
// is `models.find(byName)` FIRST and the shutdown check applies to that
// first same-named row only: when the first row named X is already shutdown
// the layer gives up (Node never rescans later duplicate rows), and the
// lookup moves to the next candidate layer.
func findRawProviderModelPricing(entry *providerEntry, normalized string, asOfDate string) *rawModel {
	if normalized == "" {
		return nil
	}
	if entry.isUnavailableModel(normalized) {
		return nil
	}

	if match := firstNamedRawRow(entry, normalized); match != nil && !hasModelShutdown(match, asOfDate) {
		return match
	}

	for _, candidate := range entry.buildModelCandidates(normalized) {
		if match := firstNamedRawRow(entry, candidate); match != nil && !hasModelShutdown(match, asOfDate) {
			return match
		}
	}

	return nil
}

// firstNamedRawRow mirrors the Node models.find((item) =>
// normalizeModel(item.model) === name): the first same-named snapshot row
// decides the layer outcome.
func firstNamedRawRow(entry *providerEntry, name string) *rawModel {
	for index := range entry.rawModels {
		item := &entry.rawModels[index]
		if normalizeWhitespace(item.Model) == name {
			return item
		}
	}
	return nil
}

// normalizeWhitespace mirrors normalizeModel: the Node lookup only trims.
func normalizeWhitespace(value string) string {
	return strings.TrimSpace(value)
}
