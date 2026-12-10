// 本文件由 jobs internal/accounthealth/direct_input_test.go 拆分而来（成对关系见 probe.go 包注释）：
// 承载随探针执行器闭包下沉的被移函数测试；同源文件的留守测试仍在 jobs 包内，
// 两侧不重复、不丢失。
package exactkeyprobe

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDirectInputRejectsProtocolMetadataMismatch(t *testing.T) {
	if err := validateDirectProtocolMetadata("profile_gpt_openai_v1", "anthropic", "v1"); err == nil {
		t.Fatal("profile/protocol mismatch must be rejected")
	}
}

// TestDirectInputBaseURLFromConnection 钉住新连接面契约：探针上游地址单一
// 事实源是健康检查连接行的 base_url（去尾斜杠归一），缺失时 fail closed；
// 旧 profile 级默认上游表与凭据 base_url 读侧已随供应商解耦退役。
func TestDirectInputBaseURLFromConnection(t *testing.T) {
	baseURL, err := directBaseURL(DirectAccount{ConnectionBaseURL: "https://api.x.ai/v1/"})
	if err != nil {
		t.Fatal(err)
	}
	if baseURL != "https://api.x.ai/v1" {
		t.Fatalf("connection base URL = %q", baseURL)
	}
	if _, err := directBaseURL(DirectAccount{}); err == nil {
		t.Fatal("缺少连接 base_url 必须 fail closed")
	}
}

func TestDirectInputToInputUsesEffectiveSourceAndProxy(t *testing.T) {
	secret := "j1-direct-input-secret"
	credentialCiphertext, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key-a"}`))
	if err != nil {
		t.Fatal(err)
	}
	passwordCiphertext, err := EncryptV1Envelope(secret, []byte(`{"password":"p@ss"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	input, err := (DirectInput{
		Account:      DirectAccount{ID: "account-1", ConfigRevision: 7, DispatchRevision: 9, Provider: "gpt", Status: "active", Schedulable: true, EndpointMode: "responses_json", HealthModel: "gpt-test", CredentialsEncrypted: credentialCiphertext, ConnectionBaseURL: "https://upstream.example/"},
		Binding:      DirectBinding{GroupID: "group-1", Enabled: true},
		Proxy:        &DirectProxy{ID: "proxy-1", Enabled: true, Type: "socks5", Host: "127.0.0.1", Port: 1080, Username: "user", PasswordEncrypted: passwordCiphertext},
		InputVersion: 3, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1",
		Schedule: Schedule{HealthIntervalMS: int64(time.Hour / time.Millisecond), FailureThreshold: 2, FailureRetryMS: int64(time.Minute / time.Millisecond), CooldownNeutralBaseMS: int64(time.Second / time.Millisecond), CooldownNeutralMaxMS: int64(time.Minute / time.Millisecond), CooldownFailureBackoffMS: int64(time.Minute / time.Millisecond)},
	}).ToInput(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	if input.BaseURL != "https://upstream.example" || input.Credential.Kind != "api_key" || input.Proxy == nil {
		t.Fatalf("mapped input = %#v", input)
	}
	credentialPlaintext, err := DecryptV1Envelope(secret, input.Credential.Ciphertext)
	if err != nil || string(credentialPlaintext) != `{"api_key":"key-a"}` {
		t.Fatalf("凭据必须按账户唯一 key 归一: %s %v", credentialPlaintext, err)
	}
	proxyPlaintext, err := DecryptV1Envelope(secret, input.Proxy.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	var proxyPayload struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(proxyPlaintext, &proxyPayload); err != nil {
		t.Fatal(err)
	}
	if proxyPayload.URL != "socks5h://user:p%40ss@127.0.0.1:1080" {
		t.Fatalf("proxy = %q", proxyPayload.URL)
	}
}

func TestDirectInputNormalizesGPTProviderToOpenAIProtocol(t *testing.T) {
	secret := "j1-direct-input-secret"
	credentials, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	input, err := (DirectInput{
		Account:      DirectAccount{ID: "gpt-account", ConfigRevision: 1, DispatchRevision: 1, Provider: "gpt", Status: "pending_test", EndpointMode: "responses_sse", HealthModel: "gpt-test", CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1"},
		Binding:      DirectBinding{GroupID: "group-1", Enabled: true},
		InputVersion: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: Schedule{HealthIntervalMS: 1, FailureThreshold: 1, FailureRetryMS: 1, CooldownNeutralBaseMS: 1, CooldownNeutralMaxMS: 1, CooldownFailureBackoffMS: 1},
	}).ToInput(secret, now)
	if err != nil {
		t.Fatalf("GPT OpenAI-v1 provider must be accepted: %v", err)
	}
	if input.Provider != "gpt" {
		t.Fatalf("provider = %q, want gpt", input.Provider)
	}
	if input.EndpointMode != "responses_sse" {
		t.Fatalf("endpoint mode = %q, want responses_sse", input.EndpointMode)
	}
}

func TestDirectInputRejectsInactiveAuthorization(t *testing.T) {
	secret := "j1-direct-input-secret"
	credentials, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	_, err = (DirectInput{
		Account:       DirectAccount{ID: "account-1", ConfigRevision: 1, DispatchRevision: 1, Provider: "gpt", Status: "active", Schedulable: true, EndpointMode: "chat_json", HealthModel: "gpt-test", CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1"},
		Authorization: &DirectAuthorization{ID: "auth-1", Status: "inactive"},
		Source:        &DirectSource{ID: "source-1", ConfigRevision: 1, Provider: "gpt", Status: "active", Schedulable: true, CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1"},
		Binding:       DirectBinding{GroupID: "group-1", Enabled: true, AuthorizationBindingID: "auth-1"},
		InputVersion:  1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: Schedule{HealthIntervalMS: 1, FailureThreshold: 1, FailureRetryMS: 1, CooldownNeutralBaseMS: 1, CooldownNeutralMaxMS: 1, CooldownFailureBackoffMS: 1},
	}).ToInput(secret, now)
	if err == nil {
		t.Fatal("expected authorization inactive failure")
	}
}

func TestDirectInputAllowsOwnerCooldownFenceWithoutSourceRevision(t *testing.T) {
	secret := "j1-direct-input-secret"
	credentials, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	fence := &CooldownFence{ObservationStartedAt: now.Add(-time.Minute), Generation: "owner-generation"}
	cooldownUntil := now.Add(-time.Second)
	input, err := (DirectInput{
		Account:      DirectAccount{ID: "account-owner", ConfigRevision: 1, DispatchRevision: 1, Provider: "gpt", Status: "temporary_unavailable", Schedulable: true, EndpointMode: "chat_json", HealthModel: "gpt-test", CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1", CooldownUntil: &cooldownUntil, Cooldown: fence},
		Binding:      DirectBinding{GroupID: "group-1", Enabled: true},
		InputVersion: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: Schedule{HealthIntervalMS: 1, FailureThreshold: 1, FailureRetryMS: 1, CooldownNeutralBaseMS: 1, CooldownNeutralMaxMS: 1, CooldownFailureBackoffMS: 1},
	}).ToInput(secret, now)
	if err != nil {
		t.Fatalf("owner cooldown input must be accepted: %v", err)
	}
	if !validCooldownFence(input.Cooldown, input) {
		t.Fatal("owner cooldown fence without source revision must remain valid")
	}
}

func TestDirectInputRejectsUnavailableProxy(t *testing.T) {
	secret := "j1-direct-input-secret"
	credentials, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	base := DirectInput{
		Account:      DirectAccount{ID: "account-proxy", ConfigRevision: 1, DispatchRevision: 1, Provider: "gpt", Status: "active", Schedulable: true, EndpointMode: "chat_json", HealthModel: "gpt-test", CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1"},
		Binding:      DirectBinding{GroupID: "group-1", Enabled: true},
		InputVersion: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: Schedule{HealthIntervalMS: 1, FailureThreshold: 1, FailureRetryMS: 1, CooldownNeutralBaseMS: 1, CooldownNeutralMaxMS: 1, CooldownFailureBackoffMS: 1},
	}
	for _, proxy := range []*DirectProxy{
		{ID: "disabled", Enabled: false, Type: "http", Host: "127.0.0.1", Port: 8080},
		{ID: "bad-password", Enabled: true, Type: "http", Host: "127.0.0.1", Port: 8080, Username: "user", PasswordEncrypted: "not-an-envelope"},
	} {
		candidate := base
		candidate.Proxy = proxy
		if _, err := candidate.ToInput(secret, now); err == nil {
			t.Fatalf("proxy %q must fail closed", proxy.ID)
		}
	}
}

func TestDirectInputAllowsAuthorizedCooldownFenceWithSourceRevision(t *testing.T) {
	secret := "j1-direct-input-secret"
	credentials, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	sourceRevision := int64(7)
	cooldownUntil := now.Add(-time.Second)
	fence := &CooldownFence{ObservationStartedAt: now.Add(-time.Minute), Generation: "authorized-generation", SourceConfigRevision: &sourceRevision}
	input, err := (DirectInput{
		Account:       DirectAccount{ID: "authorized-cooldown", ConfigRevision: 1, DispatchRevision: 1, Provider: "gpt", Status: "temporary_unavailable", Schedulable: true, EndpointMode: "chat_json", HealthModel: "gpt-test", CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1", CooldownUntil: &cooldownUntil, Cooldown: fence},
		Authorization: &DirectAuthorization{ID: "auth-1", Status: "active"},
		Source:        &DirectSource{ID: "source-1", ConfigRevision: sourceRevision, Provider: "gpt", Status: "active", Schedulable: true, CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.openai.com/v1"},
		Binding:       DirectBinding{GroupID: "group-1", Enabled: true, AuthorizationBindingID: "auth-1"},
		InputVersion:  1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: Schedule{HealthIntervalMS: 1, FailureThreshold: 1, FailureRetryMS: 1, CooldownNeutralBaseMS: 1, CooldownNeutralMaxMS: 1, CooldownFailureBackoffMS: 1},
	}).ToInput(secret, now)
	if err != nil {
		t.Fatalf("authorized cooldown input must be accepted: %v", err)
	}
	if !validCooldownFence(input.Cooldown, input) {
		t.Fatal("authorized cooldown fence must retain source revision")
	}
}

// TestDirectInputAcceptsGeminiOpenAIChatProfileMetadata 保护 BUG-0262 修复：
// profile_gemini_openai_chat_v1beta 的规范协议是 openai/v1（provider_protocol_profiles
// 种子），J1 输入校验必须对照规范元数据，不得按 profile 名子串猜测协议。
func TestDirectInputAcceptsGeminiOpenAIChatProfileMetadata(t *testing.T) {
	if err := validateDirectProtocolMetadata("profile_gemini_openai_chat_v1beta", "openai", "v1"); err != nil {
		t.Fatalf("gemini openai-chat 规范协议必须通过校验: %v", err)
	}
	if err := validateDirectProtocolMetadata("profile_gemini_openai_chat_v1beta", "gemini", "v1beta"); err == nil {
		t.Fatal("gemini openai-chat profile 携带 gemini 原生协议必须拒绝")
	}
	if err := validateDirectProtocolMetadata("profile_gemini_native_v1beta", "gemini", "v1beta"); err != nil {
		t.Fatalf("gemini native 规范协议必须通过校验: %v", err)
	}
	if err := validateDirectProtocolMetadata("profile_nonexistent_v9", "openai", "v1"); err == nil {
		t.Fatal("未注册协议元数据的 profile 必须拒绝")
	}
}

// TestDirectProbeTargetUsesSavedModeAndModel：hybrid 退役后探针目标恒为账户已
// 保存的 endpoint mode 与健康模型，不再按模型映射改写上游协议。
func TestDirectProbeTargetUsesSavedModeAndModel(t *testing.T) {
	mode, model, err := directProbeTarget(DirectAccount{
		EndpointMode:                 "chat_json",
		HealthModel:                  "client-model",
		MappedUpstreamModel:          "upstream-model",
		MappedUpstreamEndpointFamily: "messages",
	})
	if err != nil {
		t.Fatal(err)
	}
	if mode != "chat_json" || model != "client-model" {
		t.Fatalf("route mode=%q model=%q", mode, model)
	}
}

// TestDirectInputSupportsVolcengineAndQwenConversationProfiles 锁定 J1 新增
// 两个对话厂商 profile 的 ToInput 装配：自有 volcengine 账户（base 直通）与
// qwen 授权实例（有效来源投影 + 对话服务根版本根直通）。
func TestDirectInputSupportsVolcengineAndQwenConversationProfiles(t *testing.T) {
	secret := "j1-direct-input-secret"
	now := time.Date(2030, 8, 16, 0, 0, 0, 0, time.UTC)
	credentials, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key-volcengine"}`))
	if err != nil {
		t.Fatal(err)
	}
	schedule := Schedule{HealthIntervalMS: 1, FailureThreshold: 1, FailureRetryMS: 1, CooldownNeutralBaseMS: 1, CooldownNeutralMaxMS: 1, CooldownFailureBackoffMS: 1}

	volcengine, err := (DirectInput{
		Account:      DirectAccount{ID: "volcengine-account", ConfigRevision: 1, DispatchRevision: 1, Provider: "volcengine", ProtocolProfileID: "profile_volcengine_openai_v1", ProtocolCode: "openai", ProtocolVersion: "v1", Status: "pending_test", EndpointMode: "chat_json", HealthModel: "doubao-test", CredentialsEncrypted: credentials, ConnectionBaseURL: "https://ark.cn-beijing.volces.com/api/v3/"},
		Binding:      DirectBinding{GroupID: "group-1", Enabled: true},
		InputVersion: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: schedule,
	}).ToInput(secret, now)
	if err != nil {
		t.Fatalf("volcengine direct input must be accepted: %v", err)
	}
	if volcengine.Provider != "volcengine" || volcengine.ProtocolProfileID != "profile_volcengine_openai_v1" ||
		volcengine.BaseURL != "https://ark.cn-beijing.volces.com/api/v3" || volcengine.EndpointMode != "chat_json" || volcengine.Credential.Kind != "api_key" || volcengine.Credential.Ciphertext == "" {
		t.Fatalf("volcengine mapped input = %#v", volcengine)
	}

	qwenCredential, err := EncryptV1Envelope(secret, []byte(`{"api_key":"key-qwen"}`))
	if err != nil {
		t.Fatal(err)
	}
	qwen, err := (DirectInput{
		Account:       DirectAccount{ID: "qwen-instance", ConfigRevision: 2, DispatchRevision: 3, Provider: "gpt", Status: "active", Schedulable: true, EndpointMode: "chat_sse", HealthModel: "qwen-test", CredentialsEncrypted: credentials},
		Authorization: &DirectAuthorization{ID: "auth-1", Status: "active"},
		Source:        &DirectSource{ID: "qwen-source", ConfigRevision: 7, Provider: "qwen", ProtocolProfileID: "profile_qwen_openai_v1", ProtocolCode: "openai", ProtocolVersion: "v1", ConnectionPresetCode: "qwen_dashscope", ConnectionBaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Status: "active", Schedulable: true, CredentialsEncrypted: qwenCredential},
		Binding:       DirectBinding{GroupID: "group-1", Enabled: true, AuthorizationBindingID: "auth-1"},
		InputVersion:  1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), TLSPolicy: "j1-direct-upstream-v1", Schedule: schedule,
	}).ToInput(secret, now)
	if err != nil {
		t.Fatalf("qwen authorized instance direct input must be accepted: %v", err)
	}
	if qwen.Provider != "qwen" || qwen.ProtocolProfileID != "profile_qwen_openai_v1" ||
		qwen.BaseURL != "https://dashscope.aliyuncs.com/compatible-mode/v1" ||
		qwen.HealthModel != "qwen-test" || qwen.EndpointMode != "chat_sse" || qwen.Credential.Kind != "api_key" || qwen.Credential.Ciphertext == "" {
		t.Fatalf("qwen mapped input = %#v", qwen)
	}
}
