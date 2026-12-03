package gatewaydispatch

import (
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycodex"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayoauthcodex"
)

// gatewayoauthcodex 门面桥（REFACTOR-0006 阶段 A）。
//
// 2026-11-30 OAuth 账户退场后，本桥只保留 api_key/GPT 出站链仍消费的面：
// Codex/Responses 历史清理 hook（生产经 WireCodexHistorySanitizer 装配）、
// builtin tools 归一与 GPT 账户请求覆盖。OAuth 请求归一/适配、OAuth 适配器
// 错误类型及其 bridge 转发已随 OAuth 账户退场删除。
//
// 注入语义：SanitizeCodexHistory 是可注入 hook 变量（生产装配后非 nil），
// 真身唯一留在 gatewayoauthcodex（historysanitizer.go）；根包测试的注入点经
// `gatewayoauthcodex.SanitizeCodexHistory` 前缀直接写同一变量；根包
// accountpreparation.go 的读取点经下方 sanitizeCodexHistoryHookIfSet 以活
// 绑定读取同一变量，保持单一全局注入语义不变。

// --- Codex history 清洗标记（原 serialized.go 13-54 块） ---

type CodexHistorySanitizeResult = gatewayoauthcodex.CodexHistorySanitizeResult

type SanitizeCodexHistoryItems = gatewayoauthcodex.SanitizeCodexHistoryItems

type SanitizeCodexHistoryOptions = gatewayoauthcodex.SanitizeCodexHistoryOptions

var (
	MarkGatewayCodexHistorySanitized = gatewayoauthcodex.MarkGatewayCodexHistorySanitized
	IsGatewayCodexHistorySanitized   = gatewayoauthcodex.IsGatewayCodexHistorySanitized
)

// sanitizeCodexHistoryHookIfSet 以活绑定方式读取可注入历史清理 hook
// （gatewayoauthcodex.SanitizeCodexHistory）：未注入时返回 false，调用方保持
// 输入不变。经函数读取而非 init 期值拷贝，保证测试注入对根包消费点始终可见。
func sanitizeCodexHistoryHookIfSet(items []any, options SanitizeCodexHistoryOptions) (CodexHistorySanitizeResult, bool) {
	if gatewayoauthcodex.SanitizeCodexHistory == nil {
		return CodexHistorySanitizeResult{}, false
	}
	return gatewayoauthcodex.SanitizeCodexHistory(items, options), true
}

// WireCodexHistorySanitizer 安装生产 Codex/Responses 历史清理实现（D-93）。
// Grok 等上游产生的 history item id 会随会话切换原样发给真实 GPT 上游并被
// 拒绝；接线后 Front/Post/Adapter 三阶段按归档 Node request-history-sanitizer
// 语义清理未持久化/跨作用域 item id。组合根在启动时调用一次；测试可重复
// 调用（幂等覆盖）。
func WireCodexHistorySanitizer() {
	gatewayoauthcodex.SanitizeCodexHistory = func(items []any, options gatewayoauthcodex.SanitizeCodexHistoryOptions) gatewayoauthcodex.CodexHistorySanitizeResult {
		result := gatewaycodex.SanitizeCodexResponseHistoryItems(items, gatewaycodex.CodexHistorySanitizerContext{
			Store:                  options.Store,
			TargetScopeKey:         options.TargetScopeKey,
			TargetPersistenceScope: options.TargetPersistenceScope,
		})
		return gatewayoauthcodex.CodexHistorySanitizeResult{
			Items:   result.Items,
			Changed: result.Changed,
		}
	}
}

// NormalizeOpenAICodexBuiltinTools 是 api_key/GPT 出站链的 builtin tools
// 归一入口（gatewayoauthcodex/builtintools.go）。
var NormalizeOpenAICodexBuiltinTools = gatewayoauthcodex.NormalizeOpenAICodexBuiltinTools

// --- GPT 账户请求覆盖（oauthnormalizer_overrides.go 导出面） ---

type GptAccountRequestOverrideError = gatewayoauthcodex.GptAccountRequestOverrideError

type GptAccountRequestOverrides = gatewayoauthcodex.GptAccountRequestOverrides

type GptReasoningEffortOverride = gatewayoauthcodex.GptReasoningEffortOverride

type GptRequestOverrideModelCapabilities = gatewayoauthcodex.GptRequestOverrideModelCapabilities

type GptRequestOverrideModelCatalog = gatewayoauthcodex.GptRequestOverrideModelCatalog

type GptRequestOverrideModelCatalogItem = gatewayoauthcodex.GptRequestOverrideModelCatalogItem

type GptRequestOverrideRuntime = gatewayoauthcodex.GptRequestOverrideRuntime

type GptServiceTierOverride = gatewayoauthcodex.GptServiceTierOverride

var (
	// ApplyGptAccountRequestOverridesAndNormalizeReasoningToUpstreamBody 是
	// api_key 出站链合并入口（T14/T17）。
	ApplyGptAccountRequestOverridesAndNormalizeReasoningToUpstreamBody = gatewayoauthcodex.ApplyGptAccountRequestOverridesAndNormalizeReasoningToUpstreamBody
	ResolveGptRequestOverrideModelCapabilities                         = gatewayoauthcodex.ResolveGptRequestOverrideModelCapabilities

	// 以下为覆盖域内部判定的测试可见面（生产经合并入口消费）。
	ReadGptAccountRequestOverrides          = gatewayoauthcodex.ReadGptAccountRequestOverrides
	AssertGptAccountRequestOverrideValues   = gatewayoauthcodex.AssertGptAccountRequestOverrideValues
	HasApplicableGptAccountRequestOverrides = gatewayoauthcodex.HasApplicableGptAccountRequestOverrides
	ResolveEffectiveOverrides               = gatewayoauthcodex.ResolveEffectiveOverrides
)

// jsonValueEqual 供根包 bodypreparation.go 的 builtin-tool 归一使用。
func jsonValueEqual(left, right any) bool {
	return gatewayoauthcodex.JSONValueEqual(left, right)
}
