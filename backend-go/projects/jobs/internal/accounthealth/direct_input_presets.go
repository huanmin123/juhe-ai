package accounthealth

import (
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

// J1 专用 preset target 集（供应商解耦 §8 的 jobs 侧扩展）。
//
// 共享 exactkeyprobe.ConnectionPresetProfileID 维护对话 vendor 的共享 target
// 集（11 个对话 preset；Kimi 两个档案随第十家厂商接入进共享表）：
// J3a 代理延迟、代理档案读面与账户投影共用该集合，J1 不得因本表扩面而改变它。
// J1 候选面还需要额外覆盖 volcengine_ark / qwen_dashscope；2026-12-01 官方
// 文档放宽批再追加 5 个对话档（anthropic_openai_v1、qwen_anthropic_v1、
// volcengine_anthropic_v1、minimax_openai_v1、minimax_anthropic_v1）——
// 2026-12-02 账户去供应商化批再追加 3 个通用中转档（generic_openai_v1 /
// generic_anthropic_v1 / generic_gemini_v1beta；多协议通用账户的测试协议
// 连接按族取对应档）。preset→profile 的档案映射只在 shared/contracts registry
// 维护，这里只登记 target preset。
var directInputPresetAdditions = []string{
	contracts.PresetVolcengineArk,
	contracts.PresetQwenDashScope,
	contracts.PresetAnthropicOpenAIV1,
	contracts.PresetQwenAnthropicV1,
	contracts.PresetVolcengineAnthropicV1,
	contracts.PresetMiniMaxOpenAIV1,
	contracts.PresetMiniMaxAnthropicV1,
	contracts.PresetGenericOpenAIV1,
	contracts.PresetGenericAnthropicV1,
	contracts.PresetGenericGeminiV1Beta,
}

// directInputProfileIDForPreset 是 J1 候选行的 preset→profile 派生入口：
// J1 扩展 target 优先，其余回落共享对话 preset；未知 preset 返回
// false，由 exactkeyprobe 的 profile 门禁 fail closed。
func directInputProfileIDForPreset(preset string) (string, bool) {
	trimmed := strings.TrimSpace(preset)
	for _, candidate := range directInputPresetAdditions {
		if candidate == trimmed {
			return contracts.PresetProfileID(trimmed)
		}
	}
	return exactkeyprobe.ConnectionPresetProfileID(trimmed)
}

// directInputPresetForProfileID 是 directInputProfileIDForPreset 的逆向查询
// （J1 扩展 target 优先，其余回落共享映射）。仅供 J1 映射自检与后续读面复用。
func directInputPresetForProfileID(profileID string) (string, bool) {
	trimmed := strings.TrimSpace(profileID)
	for _, candidate := range directInputPresetAdditions {
		preset, ok := contracts.PresetForProfileID(trimmed)
		if ok && preset == candidate {
			return preset, true
		}
	}
	return exactkeyprobe.ConnectionPresetForProfileID(trimmed)
}
