package accounts

// 对话批（火山方舟/通义百炼对话承接）纯函数直测：volcengine/qwen 写侧端点
// 模式词表收 chat 对、协议矩阵 chat 映射放行。（档案 chat 承接判定段已随目
// 录断言切 models 表拆除——providerModelSupportsProtocolProfile 是 legacy 协
// 议成员门，无目标形态对应物。）

import (
	"slices"
	"strings"
	"testing"
)

func chatCapabilityProfile(providerCode, profileID string) protocolPredicateInput {
	return protocolPredicateInput{
		providerCode:              providerCode,
		protocolCode:              openAIProtocolCode,
		protocolVersion:           openAIProtocolVersion,
		providerProtocolProfileID: profileID,
	}
}

func TestChatCapabilityVolcengineQwenEndpointModeNormalization(t *testing.T) {
	newContext := func(providerCode, profileID string) endpointModeDefaultContext {
		return endpointModeDefaultContext{
			providerCode:              providerCode,
			protocolCode:              openAIProtocolCode,
			protocolVersion:           openAIProtocolVersion,
			providerProtocolProfileID: profileID,
		}
	}
	volcengineContext := newContext(volcengineProviderCode, volcengineOpenAIV1ProfileID)
	qwenContext := newContext(qwenProviderCode, qwenOpenAIV1ProfileID)

	// chat 对显式勾选通过（含与媒体模式混选）。
	for name, tc := range map[string]struct {
		context endpointModeDefaultContext
		value   []any
	}{
		"volcengine chat pair":        {context: volcengineContext, value: []any{"chat_json", "chat_sse"}},
		"volcengine chat with video":  {context: volcengineContext, value: []any{"chat_json", "video_create", "video_get"}},
		"volcengine chat with speech": {context: volcengineContext, value: []any{"chat_sse", "audio_speech"}},
		"qwen chat pair":              {context: qwenContext, value: []any{"chat_json", "chat_sse"}},
		"qwen chat with audio job":    {context: qwenContext, value: []any{"chat_json", "audio_job_create", "audio_job_get"}},
	} {
		t.Run(name, func(t *testing.T) {
			modes, err := normalizeEndpointModesForWrite(opt(tc.value), tc.context)
			if err != nil {
				t.Fatalf("chat 模式勾选应通过：%v", err)
			}
			if !containsString(modes, "chat_json") && !containsString(modes, "chat_sse") {
				t.Fatalf("结果应保留 chat 模式：%v", modes)
			}
		})
	}

	// 缺省键默认集不变：video_get（零费用只读档），chat 不进默认集。
	for name, context := range map[string]endpointModeDefaultContext{
		"volcengine default": volcengineContext,
		"qwen default":       qwenContext,
	} {
		t.Run(name, func(t *testing.T) {
			modes, err := normalizeEndpointModesForWrite(optionalValue{}, context)
			if err != nil {
				t.Fatalf("缺省键应落默认集：%v", err)
			}
			if len(modes) != 1 || modes[0] != "video_get" {
				t.Fatalf("默认集 = %v, want [video_get]", modes)
			}
		})
	}

	// 2026-12-01 放宽批：responses 对在 volcengine/qwen 档案放行（opt-in）；
	// 未收录模式仍拒绝，文案含对话端点。
	for name, tc := range map[string]struct {
		context endpointModeDefaultContext
		value   []any
		want    string
	}{
		// messages_json 不在 openai 族词表——值域校验层先拒（先于 volcengine 收敛层）。
		"volcengine messages rejected": {context: volcengineContext, value: []any{"chat_json", "messages_json"}, want: "包含不支持的能力"},
		"qwen audio_speech rejected":   {context: qwenContext, value: []any{"chat_json", "audio_speech"}, want: "对话补全端点"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeEndpointModesForWrite(opt(tc.value), tc.context)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应拒绝并含 %q 文案：%v", tc.want, err)
			}
		})
	}
	// responses 对放行（volcengine /api/v3/responses、qwen 兼容模式 responses）。
	for name, tc := range map[string]struct {
		context endpointModeDefaultContext
		value   []any
	}{
		"volcengine responses accepted": {context: volcengineContext, value: []any{"responses_json"}},
		"qwen responses accepted":       {context: qwenContext, value: []any{"responses_sse"}},
	} {
		t.Run(name, func(t *testing.T) {
			modes, err := normalizeEndpointModesForWrite(opt(tc.value), tc.context)
			if err != nil {
				t.Fatalf("responses 模式应放行：%v", err)
			}
			for _, want := range tc.value {
				if !slices.Contains(modes, want.(string)) {
					t.Fatalf("responses 模式应保留在归一结果：%v -> %v", tc.value, modes)
				}
			}
		})
	}
}

func TestChatCapabilityMatrixAllowsChatMappingsForVolcengineQwen(t *testing.T) {
	cases := []struct {
		name    string
		profile protocolPredicateInput
	}{
		{name: "volcengine", profile: chatCapabilityProfile(volcengineProviderCode, volcengineOpenAIV1ProfileID)},
		{name: "qwen", profile: chatCapabilityProfile(qwenProviderCode, qwenOpenAIV1ProfileID)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// chat→chat 映射：openai 档案判定 + chat 白名单 + chat_json 上游能力。
			if err := assertAccountModelMappingProtocolAllowed(ModelMapping{
				SourceEndpointFamily:   mappingFamilyChatCompletions,
				UpstreamEndpointFamily: mappingFamilyChatCompletions,
			}, tc.profile, []string{"chat_json"}); err != nil {
				t.Fatalf("chat→chat 映射应通过：%v", err)
			}
			// responses 上游在词表层已拒（responses 模式不可勾选，见上）；矩阵
			// 层 requiresNativeResponses 臂对缺 responses 能力的映射拒绝
			//（responses→responses 规则带 requiresNativeResponses 钉值）。
			if err := assertAccountModelMappingProtocolAllowed(ModelMapping{
				SourceEndpointFamily:   mappingFamilyResponses,
				UpstreamEndpointFamily: mappingFamilyResponses,
			}, tc.profile, nil); err == nil ||
				!strings.Contains(err.Error(), "原生上游") {
				t.Fatalf("responses→responses 缺上游能力应拒绝：%v", err)
			}
		})
	}
	// 媒体映射既有语义不回归：volcengine video_generation 同族映射仍通过。
	volcengineProfile := chatCapabilityProfile(volcengineProviderCode, volcengineOpenAIV1ProfileID)
	if err := assertAccountModelMappingProtocolAllowed(ModelMapping{
		SourceEndpointFamily:   mappingFamilyVideoGeneration,
		UpstreamEndpointFamily: mappingFamilyVideoGeneration,
	}, volcengineProfile, []string{"video_create"}); err != nil {
		t.Fatalf("video_generation 同族映射应通过：%v", err)
	}
}
