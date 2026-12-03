package gatewayoauthcodex

import (
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
)

// 共享类型：GPT 账户请求覆盖（api_key 出站链）。OAuth 请求归一管线随
// 2026-11-30 OAuth 账户退场删除，仅保留 api_key 路径仍消费的类型。

// GptRequestOverrideModelCapabilities mirrors the capability subset.
type GptRequestOverrideModelCapabilities struct {
	SupportedServiceTiers     []string
	SupportedReasoningEfforts []string
}

// GptAccountOverrideInput mirrors the map-level override application input
// (API-key 覆盖域单测与共享 wire 写面的显式传参载体).
type GptAccountOverrideInput struct {
	Credentials map[string]any
	// VendorCode 决定值域断言层级：规范化后为 gpt 的账户执行 gpt 专属
	// wire 枚举；其它供应商（含未知/空）只保留 token 形状校验，有效值交给
	// 降级解析 ResolveEffectiveOverrides。
	VendorCode        string
	EndpointFamily    string
	Compact           bool
	ModelCapabilities *GptRequestOverrideModelCapabilities
}

// GptAccountRequestOverrideError mirrors the override error marker.
type GptAccountRequestOverrideError struct{ Message string }

func (e *GptAccountRequestOverrideError) Error() string { return e.Message }

func cloneJSONObject(source map[string]any) map[string]any {
	cloned := make(map[string]any, len(source))
	for key, value := range source {
		cloned[key] = gatewayupstream.JSONCloneValue(value)
	}
	return cloned
}
