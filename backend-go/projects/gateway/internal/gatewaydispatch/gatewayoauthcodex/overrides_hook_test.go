package gatewayoauthcodex

import (
	"context"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// 自 gatewaydispatch portsandprep_test.go / finalgap_test.go 随被测对象迁入
// （REFACTOR-0006 阶段 A）。T15 收敛后进程级全局与 Set* 已删除：目录端口与
// 候选展开器经 GptRequestOverrideRuntime 显式传参注入。

type stubOverrideCatalog struct {
	items []GptRequestOverrideModelCatalogItem
	err   error
}

func TestResolveGptRequestOverrideModelCapabilitiesPorts(t *testing.T) {
	runtime := GptRequestOverrideRuntime{
		Catalog: &stubOverrideCatalog{items: []GptRequestOverrideModelCatalogItem{{
			Model:                     "gpt-test",
			SupportedServiceTiers:     []string{"flex"},
			SupportedReasoningEfforts: []string{"high"},
		}}},
		// 套件内其他用例可能传入自定义展开器，这里固定为恒等展开。
		ModelCandidates: func(providerCode, model string) []string { return []string{model} },
	}
	account := gatewayruntimecache.OpenAIAccountSecret{
		ID: "a-1", VendorCode: "gpt",
		Credentials: map[string]any{
			"service_tier_override":     "flex",
			"reasoning_effort_override": "high",
		},
	}
	capabilities, err := ResolveGptRequestOverrideModelCapabilities(context.Background(), account, "gpt-test", runtime)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if capabilities == nil || len(capabilities.SupportedServiceTiers) != 1 {
		t.Fatalf("capabilities = %#v", capabilities)
	}
	// 目录错误透传。
	erroringRuntime := GptRequestOverrideRuntime{Catalog: &stubOverrideCatalog{err: errors.New("目录爆炸")}}
	if _, err := ResolveGptRequestOverrideModelCapabilities(context.Background(), account, "gpt-test", erroringRuntime); err == nil {
		t.Fatal("目录错误应透传")
	}
	// 未命中模型返回 nil。
	missingRuntime := GptRequestOverrideRuntime{Catalog: &stubOverrideCatalog{items: []GptRequestOverrideModelCatalogItem{{Model: "other"}}}}
	if caps, err := ResolveGptRequestOverrideModelCapabilities(context.Background(), account, "gpt-test", missingRuntime); err != nil || caps != nil {
		t.Fatalf("未命中 = %#v %v", caps, err)
	}
	// 目录端口缺席（runtime 零值）→ 覆盖惰性（能力解析恒 nil）。
	if caps, err := ResolveGptRequestOverrideModelCapabilities(context.Background(), account, "gpt-test", GptRequestOverrideRuntime{}); err != nil || caps != nil {
		t.Fatalf("未注入目录端口应惰性 = %#v %v", caps, err)
	}
}

func TestGptRequestOverrideRuntimeCandidatesExpander(t *testing.T) {
	// 显式候选展开器随 runtime 传入并被采用。
	runtime := GptRequestOverrideRuntime{ModelCandidates: func(providerCode, model string) []string {
		return []string{model, "alias-" + model}
	}}
	candidates := runtime.modelCandidatesOf()("openai", "gpt-test")
	if len(candidates) != 2 || candidates[1] != "alias-gpt-test" {
		t.Fatalf("candidates = %#v", candidates)
	}
	// nil 展开器回落包内默认实现（请求模型 + trim 归一，与收敛前全局初始值
	// 同一实现）。
	defaultCandidates := GptRequestOverrideRuntime{}.modelCandidatesOf()("openai", " m ")
	if len(defaultCandidates) != 2 || defaultCandidates[0] != " m " || defaultCandidates[1] != "m" {
		t.Fatalf("默认展开器 = %#v", defaultCandidates)
	}
}

func (s *stubOverrideCatalog) ListGptRequestOverrideModelCatalog(context.Context, string, string, bool) ([]GptRequestOverrideModelCatalogItem, error) {
	return s.items, s.err
}
