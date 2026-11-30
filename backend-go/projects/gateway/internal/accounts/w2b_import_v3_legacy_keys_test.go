package accounts

// W2b 导入 v3 旧键严格性：账户行只接收 protocolFamily + baseUrl；v3 文档里
// 非空的 connections / providerProtocolProfileId / healthCheck* 旧键必须被点名
// 拒绝，而空值（历史导出器留下的占位）不阻断。

import (
	"strings"
	"testing"
)

func TestW2BImportV3RejectsLegacyKeys(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")

	t.Run("非空旧键逐个点名拒绝", func(t *testing.T) {
		legacy := w2APIKeyAccount("v3-旧键", "v3-旧键组")
		legacy["providerProtocolProfileId"] = "profile_gpt_openai_v1"
		legacy["connections"] = []any{map[string]any{
			"presetCode": "gpt_openai_v1", "baseUrl": "https://api.openai.com/v1",
		}}
		legacy["healthCheckConnectionPresetCode"] = "gpt_openai_v1"
		legacy["healthCheckEndpointMode"] = "chat_completions"
		result := w2Preview(t, env, w2NativeDoc([]map[string]any{legacy}, nil), "", ImportOptions{}, adminID)
		item := w2Item(t, result, 0)
		if item.Action != importActionFailed {
			t.Fatalf("非空旧键应判失败：%+v", item)
		}
		messages := w2Messages(item)
		for _, key := range []string{
			"providerProtocolProfileId", "connections", "healthCheckConnectionPresetCode", "healthCheckEndpointMode",
		} {
			if !strings.Contains(messages, key) || !strings.Contains(messages, "不再接收") {
				t.Fatalf("旧键 %s 未被点名拒绝：%s", key, messages)
			}
		}
	})

	t.Run("空值旧键不阻断", func(t *testing.T) {
		empty := w2APIKeyAccount("v3-空旧键", "v3-空旧键组")
		empty["providerProtocolProfileId"] = ""
		empty["connections"] = []any{}
		empty["healthCheckConnectionPresetCode"] = ""
		empty["healthCheckEndpointMode"] = ""
		result := w2Preview(t, env, w2NativeDoc([]map[string]any{empty}, nil), "", ImportOptions{}, adminID)
		item := w2Item(t, result, 0)
		if item.Action != importActionCreate {
			t.Fatalf("空值旧键不应阻断：%+v %s", item, w2Messages(item))
		}
	})
}
