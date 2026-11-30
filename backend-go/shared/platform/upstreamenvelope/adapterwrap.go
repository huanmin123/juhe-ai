package upstreamenvelope

import (
	"encoding/json"
	"errors"
	"fmt"
)

// adapterwrap.go 是适配器包装钩子的实现（设计文档 §6 M5）。钩子在 Build 的
// body 编码与预算字段注入之后应用，只负责最终 path 与 body 包装；请求头
// 写入规则在 Build：Codex 兼容画像身份头由 Build 按 Spec 形态统一写入
// （§9.3/§9.5），其余账户/凭据语义头由调用方经 Spec.Auth /
// Spec.ExtraHeaders 注入（§4.1：适配器只提供声明式端点、认证及能力描述）。

// wrapCodexCompatibilityProfile 是 AdapterOpenAICodexCompatibility 的包装
// 钩子（B 形态：codex_responses 兼容画像，§9.1-B）：对已编码 Responses body
// 注入兼容画像字段，结构逐键等价 exactkeyprobe
// applyCodexResponsesCompatibility（身份值参数化，经 Spec.CodexIdentity
// 传入，§9.3 单源）：
//   - store=false、include=["reasoning.encrypted_content"]；
//   - reasoning={"context":"all_turns"}（整体覆盖写，不合并既有键，与 F4
//     现状一致）；
//   - parallel_tool_calls=false；
//   - prompt_cache_key=身份 SessionID；
//   - client_metadata 六键（x-codex-window-id/turn_id/session_id/
//     x-codex-turn-metadata/x-codex-installation-id/thread_id），与身份
//     请求头共用同一份身份。
//
// B 形态保留预算字段与调用方 tuning 字段（§9.1：B 不继承 A 的 BudgetNone
// 例外，不做归一化删除）。path 原样返回：URL 由账户 BaseURL +
// buildUpstreamURL 档案路径规约决定（适配器无 fixedBaseURL）。body 解码/
// 编码失败与身份缺失显式报错，不静默降级。
func wrapCodexCompatibilityProfile(spec Spec, path string, body []byte) (string, []byte, error) {
	if spec.EndpointMode != ModeResponsesJSON && spec.EndpointMode != ModeResponsesSSE {
		return "", nil, fmt.Errorf("upstreamenvelope: 适配器 %s 仅支持 responses_json/responses_sse 端点，收到 %s", AdapterOpenAICodexCompatibility, spec.EndpointMode)
	}
	if spec.CodexIdentity == (CodexIdentity{}) {
		return "", nil, fmt.Errorf("upstreamenvelope: 适配器 %s 缺少 Spec.CodexIdentity（设计文档 §9.3 身份单源：身份由调用方每次请求生成后传入）", AdapterOpenAICodexCompatibility)
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", nil, fmt.Errorf("upstreamenvelope: 解码 Responses body 失败：%w", err)
	}
	if parsed == nil {
		return "", nil, errors.New("upstreamenvelope: Responses body 无效（必须为 JSON 对象）")
	}
	identity := spec.CodexIdentity
	parsed["store"] = false
	parsed["include"] = []string{"reasoning.encrypted_content"}
	parsed["reasoning"] = map[string]any{"context": "all_turns"}
	parsed["parallel_tool_calls"] = false
	parsed["client_metadata"] = map[string]any{
		"x-codex-window-id":       identity.WindowID,
		"turn_id":                 identity.TurnID,
		"session_id":              identity.SessionID,
		"x-codex-turn-metadata":   identity.TurnMetadataJSON,
		"x-codex-installation-id": identity.InstallationID,
		"thread_id":               identity.ThreadID,
	}
	parsed["prompt_cache_key"] = identity.SessionID
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return "", nil, fmt.Errorf("upstreamenvelope: 编码 Codex 兼容画像 body 失败：%w", err)
	}
	return path, encoded, nil
}

