package accounts

// T287 写入口：通用中转账户（generic）显式声明长音频异步任务端点
// （audio_job_*）拒绝（供应商与上游协议面重构设计「通用账户派发」段）。
// 只有显式数组里的 audio_job_* 才拒绝；历史/混合输入（非数组、未知值、null）
// 保持五域声明退役口径的静默剥离；非 generic 账户行为不变。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const t287GenericAudioJobRejectMessage = "通用中转账户不支持长音频异步任务（audio_job_*）：该形态仅通义百炼、火山引擎语音协议支持"

// t287AudioAccountBody 组装音频域账户创建载荷；providerCode 为空时省略
// （管理面缺省落 generic），includeModes 为 false 时不带声明键。
func t287AudioAccountBody(t *testing.T, providerCode string, modes any, includeModes bool) string {
	t.Helper()
	credentials := map[string]any{"api_key": "sk-t287-audio"}
	if includeModes {
		credentials["supported_endpoint_modes"] = modes
	}
	body := map[string]any{
		"capabilityDomain": "audio",
		"name":             "t287-audio",
		"baseUrl":          "https://relay.example",
		"credentials":      credentials,
		"supportedModels":  testSupportModelObjects("paraformer-v2"),
		"status":           "active",
	}
	if providerCode != "" {
		body["providerCode"] = providerCode
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func t287AudioCreateEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")
	env.seedVendor(t, "qwen")
	return env
}

func TestT287CreateGenericAudioAccountRejectsAudioJobModes(t *testing.T) {
	env := t287AudioCreateEnv(t)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		t287AudioAccountBody(t, "", []any{"audio_speech", "audio_job_create"}, true))
	if code != http.StatusBadRequest {
		t.Fatalf("generic 音频账户显式 audio_job_create 应 400，实际 %d %v", code, payload)
	}
	message, _ := payload["message"].(string)
	if strings.TrimSpace(message) != t287GenericAudioJobRejectMessage {
		t.Fatalf("错误消息 = %q，want %q", message, t287GenericAudioJobRejectMessage)
	}
}

func TestT287CreateGenericAudioAccountWithoutAudioJobModes(t *testing.T) {
	env := t287AudioCreateEnv(t)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		t287AudioAccountBody(t, "", nil, false))
	if code != http.StatusCreated {
		t.Fatalf("不带声明键的 generic 音频账户应正常创建，实际 %d %v", code, payload)
	}
}

func TestT287CreateVendorAudioAccountKeepsSilentStrip(t *testing.T) {
	env := t287AudioCreateEnv(t)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		t287AudioAccountBody(t, "qwen", []any{"audio_job_create"}, true))
	if code != http.StatusCreated {
		t.Fatalf("qwen 音频账户声明行为应保持现状（五域静默剥离），实际 %d %v", code, payload)
	}
}

func TestT287CreateGenericAudioAccountNonArrayModesKeepsSilentStrip(t *testing.T) {
	env := t287AudioCreateEnv(t)
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		t287AudioAccountBody(t, "", "audio_job_create", true))
	if code != http.StatusCreated {
		t.Fatalf("非数组声明应按五域退役口径静默剥离（201），实际 %d %v", code, payload)
	}
}

// TestT287CreateGenericChatAccountKeepsRegistryModes 对照 generic chat 域：
// chat 声明的形态集由 registry 允许集落库、不接收调用方提交值，现状不变
// （不带 capabilityDomain 即 chat）。
func TestT287CreateGenericChatAccountKeepsRegistryModes(t *testing.T) {
	env := t287AudioCreateEnv(t)
	body := map[string]any{
		"name":             "t287-chat",
		"baseUrl":          "https://relay.example",
		"credentials":      map[string]any{"api_key": "sk-t287-chat", "supported_endpoint_modes": []any{"audio_job_create"}},
		"supportedModels":  testSupportModelObjects("gpt-4o-mini"),
		"healthCheckModel": "gpt-4o-mini",
		"status":           "active",
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts", string(raw))
	if code != http.StatusCreated {
		t.Fatalf("generic chat 域声明形态不参与写面（registry 落库），应 201，实际 %d %v", code, payload)
	}
}
