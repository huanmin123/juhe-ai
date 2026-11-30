package billing

// Kimi（moonshot）接入：同一 vendor 的协议面对 InputTokens 是否含缓存给出
// 不同事实——OpenAI 面（Chat/Responses）input 总额含缓存读写；Anthropic
// Messages 面 input_tokens 不含缓存（cache_read_input_tokens /
// cache_creation_input_tokens 独立）。provider 级 policy（moonshot 条目按
// OpenAI 面语义 included）无法区分协议面，故用请求级
// CostInput.CacheAccounting 覆盖 cacheReadIncludedInInput /
// cacheWriteIncludedInInput 两个布尔。本测试用合成价目（输入/缓存读/缓存写
// 单价均为 1 USD/1M）钉住数量拆分与成本，不依赖目录行价。

import "testing"

// cacheAccountingPricing 是合成价目：令牌类单价统一为 1 USD/1M，使成本
// 断言等于 token 数 / 1e6（bit-exact）。
func cacheAccountingPricing(providerCode string) *Pricing {
	return &Pricing{
		ProviderCode: providerCode,
		Model:        "synthetic-cache-accounting",
		PriceSet: PriceSet{
			InputUsdPer1M:       f64p(1),
			CachedInputUsdPer1M: f64p(1),
			CacheWriteUsdPer1M:  f64p(1),
		},
	}
}

func TestBuildCostBreakdownCacheAccountingOverride(t *testing.T) {
	pricing := cacheAccountingPricing("moonshot")
	// InputTokens=100 表示 OpenAI 面「含缓存的输入总额」，其中缓存读 40、
	// 缓存写 10。设计口径：普通输入 = 100 − 40 − 10 = 50。
	base := CostInput{
		ProviderCode:     "moonshot",
		Model:            "synthetic-cache-accounting",
		InputTokens:      f64p(100),
		CacheReadTokens:  f64p(40),
		CacheWriteTokens: f64p(10),
	}

	// 空值：跟随 moonshot policy（OpenAI 面语义，input 含缓存）→ 50/40/10。
	fallback := BuildCostBreakdown(pricing, base)
	if fallback == nil {
		t.Fatal("moonshot fallback breakdown must build")
	}
	if fallback.BillingPolicy != "moonshot" {
		t.Fatalf("BillingPolicy = %q, want moonshot", fallback.BillingPolicy)
	}
	wantFloat(t, "moonshot 空值 input 行项数量", lineQuantity(t, fallback, LineInput), 50)
	wantFloat(t, "moonshot 空值 cache_read 行项数量", lineQuantity(t, fallback, LineCacheRead), 40)
	wantFloat(t, "moonshot 空值 cache_write 行项数量", lineQuantity(t, fallback, LineCacheWrite), 10)
	wantFloat(t, "moonshot 空值 inputCostUsd", fallback.InputCostUsd, 0.000050)
	wantFloat(t, "moonshot 空值 accountChargeUsd", fallback.AccountChargeUsd, 0.000100)

	// included：显式 OpenAI 面语义，与空值（policy 默认）一致 → 50/40/10。
	included := base
	included.CacheAccounting = CacheAccountingIncluded
	explicitIncluded := BuildCostBreakdown(pricing, included)
	if explicitIncluded == nil {
		t.Fatal("moonshot included breakdown must build")
	}
	wantFloat(t, "moonshot included input 行项数量", lineQuantity(t, explicitIncluded, LineInput), 50)
	wantFloat(t, "moonshot included accountChargeUsd", explicitIncluded.AccountChargeUsd, 0.000100)

	// excluded：Anthropic Messages 面语义，input 不含缓存 → 100/40/10，缓存
	// 读/写各计一次、不从输入重复扣除。
	excluded := base
	excluded.CacheAccounting = CacheAccountingExcluded
	explicitExcluded := BuildCostBreakdown(pricing, excluded)
	if explicitExcluded == nil {
		t.Fatal("moonshot excluded breakdown must build")
	}
	if explicitExcluded.BillingPolicy != "moonshot" {
		t.Fatalf("excluded BillingPolicy = %q, want moonshot", explicitExcluded.BillingPolicy)
	}
	wantFloat(t, "moonshot excluded input 行项数量", lineQuantity(t, explicitExcluded, LineInput), 100)
	wantFloat(t, "moonshot excluded cache_read 行项数量", lineQuantity(t, explicitExcluded, LineCacheRead), 40)
	wantFloat(t, "moonshot excluded cache_write 行项数量", lineQuantity(t, explicitExcluded, LineCacheWrite), 10)
	wantFloat(t, "moonshot excluded inputCostUsd", explicitExcluded.InputCostUsd, 0.000100)
	wantFloat(t, "moonshot excluded accountChargeUsd", explicitExcluded.AccountChargeUsd, 0.000150)

	// 覆盖是请求级的：全局 provider policy 不得被修改。
	policy := billingPolicyForProvider("moonshot")
	if policy == nil {
		t.Fatal("moonshot billing policy must exist")
	}
	if !policy.cacheReadIncludedInInput || !policy.cacheWriteIncludedInInput {
		t.Fatalf("moonshot policy 缓存计入语义应为 included：read=%v write=%v",
			policy.cacheReadIncludedInInput, policy.cacheWriteIncludedInInput)
	}
	if again := BuildCostBreakdown(pricing, base); again == nil {
		t.Fatal("policy reuse breakdown must build")
	} else {
		wantFloat(t, "覆盖后 moonshot policy 未被修改 input 行项数量", lineQuantity(t, again, LineInput), 50)
	}
}

func TestBuildCostBreakdownCacheAccountingIncludedOverridesExcludedPolicy(t *testing.T) {
	// 反向覆盖：anthropic policy 默认 excluded（input 不含缓存），显式
	// included 时按「input 已含缓存」扣除缓存读写 → 50/40/10。
	pricing := cacheAccountingPricing("anthropic")
	got := BuildCostBreakdown(pricing, CostInput{
		ProviderCode:     "anthropic",
		Model:            "synthetic-cache-accounting",
		InputTokens:      f64p(100),
		CacheReadTokens:  f64p(40),
		CacheWriteTokens: f64p(10),
		CacheAccounting:  CacheAccountingIncluded,
	})
	if got == nil {
		t.Fatal("anthropic included breakdown must build")
	}
	wantFloat(t, "anthropic included input 行项数量", lineQuantity(t, got, LineInput), 50)
	wantFloat(t, "anthropic included accountChargeUsd", got.AccountChargeUsd, 0.000100)
}
