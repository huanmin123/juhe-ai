// 本文件由 jobs internal/accounthealth/w16f_units_test.go 拆分而来（成对关系见 probe.go 包注释）：
// 承载随探针执行器闭包下沉的被移函数测试；同源文件的留守测试仍在 jobs 包内，
// 两侧不重复、不丢失。
package exactkeyprobe

import (
	"context"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

// w16fTimeoutNetError 是实现 net.Error 的固定超时错误。
type w16fTimeoutNetError struct{}

func (w16fTimeoutNetError) Error() string   { return "w16f 网络超时" }
func (w16fTimeoutNetError) Timeout() bool   { return true }
func (w16fTimeoutNetError) Temporary() bool { return true }

// OAuth 到期与 Code Assist 缺 project_id 的 validateInput 臂已随账户类型
// 维度退场删除（PLAN-20261130T030430596Z）。

// TestW16fBuildProbeRequestArms 覆盖 buildProbeRequest 的未知 endpoint mode
// 臂。Code Assist 请求包装臂已随 OAuth 账户形态退场删除。
func TestW16fBuildProbeRequestArms(t *testing.T) {
	base, err := url.Parse("https://api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	// 未知 endpoint mode → 请求构造失败臂。
	unknown := testInput("https://api.example.com", "chat_json")
	unknown.EndpointMode = "w16f-unknown"
	if _, err := buildProbeRequest(context.Background(), base, unknown, "token", testChallenge); err == nil || !strings.Contains(err.Error(), "未冻结的 endpoint mode") {
		t.Fatalf("未知 mode 必须报错: %v", err)
	}
}

// TestW16fProbeTransportBadProxy 覆盖 probeTransport 的代理凭据解封失败臂。
func TestW16fProbeTransportBadProxy(t *testing.T) {
	input := testInput("https://api.example.com", "chat_json")
	input.Proxy = &CredentialEnvelope{Kind: "proxy_url", Ciphertext: "w16f-not-an-envelope"}
	if _, err := probeTransport(input, ProbeOptions{Secret: "w16f-secret"}); err == nil || !strings.Contains(err.Error(), "代理凭据不可用") {
		t.Fatalf("坏代理 envelope 必须报错: %v", err)
	}
}

// TestW16fVerifyResponseArms 覆盖 verifyResponse 的 profile images、default
// 与 images data 非法/url 臂。
func TestW16fVerifyResponseArms(t *testing.T) {
	// profile 非空 + images_json。
	if err := verifyResponse(Input{ProtocolProfileID: "profile_gpt_openai_v1", EndpointMode: "images_json"}, testChallenge, []byte(`{"data":[{"b64_json":"dzE2Zg=="}]}`)); err != nil {
		t.Fatalf("profile images 必须通过: %v", err)
	}
	// profile 非空 + 未知 mode + 含挑战 → default 成功臂。
	if err := verifyResponse(Input{ProtocolProfileID: "profile_gpt_openai_v1", EndpointMode: "w16f-custom"}, testChallenge, []byte(`{"note":"46"}`)); err != nil {
		t.Fatalf("default 含挑战必须通过: %v", err)
	}
	// default 无挑战 → 失败臂。
	if err := verifyResponse(Input{ProtocolProfileID: "profile_gpt_openai_v1", EndpointMode: "w16f-custom"}, testChallenge, []byte(`{"note":"none"}`)); err == nil {
		t.Fatal("default 无挑战必须报错")
	}
	// images data 元素非对象 → continue 后报缺少有效图片。
	if err := verifyImagesJSON(map[string]any{"data": []any{1, "w16f"}}); err == nil || !strings.Contains(err.Error(), "缺少有效图片") {
		t.Fatalf("非法 data 元素必须报错: %v", err)
	}
	// images url 字段 → 成功臂。
	if err := verifyImagesJSON(map[string]any{"data": []any{map[string]any{"url": "https://img.example/w16f"}}}); err != nil {
		t.Fatalf("url 字段必须通过: %v", err)
	}
}

// TestW16fResponsesSSEArms 覆盖 verifyResponsesSSE 的缺挑战臂与
// consumeResponsesSSEEvent 的 [DONE] / output_text.done 臂。
func TestW16fResponsesSSEArms(t *testing.T) {
	// completed 事件但输出不含挑战。
	body := []byte("event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n")
	if err := verifyResponsesSSE(testChallenge, body); err == nil || !strings.Contains(err.Error(), "未包含挑战值") {
		t.Fatalf("缺挑战必须报错: %v", err)
	}
	// [DONE] 数据行短路臂。
	var output strings.Builder
	completed := false
	if err := consumeResponsesSSEEvent("data: [DONE]", &output, &completed); err != nil || completed {
		t.Fatalf("[DONE] 必须短路: %v completed=%t", err, completed)
	}
	// output_text.done 聚合臂。
	if err := consumeResponsesSSEEvent("data: {\"type\":\"response.output_text.done\",\"text\":\"46\"}", &output, &completed); err != nil {
		t.Fatalf("output_text.done 必须聚合: %v", err)
	}
	if !strings.Contains(output.String(), "46") {
		t.Fatalf("输出必须包含聚合文本: %q", output.String())
	}
}

// TestW16fFailureClassifiers 覆盖 transportFailure / responseReadFailure 的
// 网络超时臂。
func TestW16fFailureClassifiers(t *testing.T) {
	var networkErr net.Error = w16fTimeoutNetError{}
	timeout := transportFailure(networkErr)
	if timeout.Outcome != OutcomeUpstreamFailed || timeout.ErrorCode != "upstream_timeout" {
		t.Fatalf("transport 超时分类错误: %+v", timeout)
	}
	readTimeout := responseReadFailure(networkErr)
	if readTimeout.ErrorCode != "upstream_timeout" {
		t.Fatalf("read 超时分类错误: %+v", readTimeout)
	}
}

// w16fDirectFixture 构造通过基础校验的 DirectInput。
func w16fDirectFixture(t *testing.T) (DirectInput, time.Time) {
	t.Helper()
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	credentials, err := EncryptV1Envelope("w16f-secret", []byte(`{"api_key":"sk-w16f"}`))
	if err != nil {
		t.Fatal(err)
	}
	input := DirectInput{
		Account: DirectAccount{
			ID: "w16f-acc", ConfigRevision: 1, DispatchRevision: 1,
			Provider: "gpt", ProtocolProfileID: "profile_gpt_openai_v1", ProtocolCode: "openai", ProtocolVersion: "v1",
			Status: "active", Schedulable: true,
			EndpointMode: "chat_json", HealthModel: "w16f-model",
			CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.aggregate.test/v1",
		},
		Binding:      DirectBinding{GroupID: "w16f-group", Enabled: true},
		InputVersion: 1,
		IssuedAt:     now.Add(-time.Minute),
		ExpiresAt:    now.Add(time.Hour),
		TLSPolicy:    "j1-direct-upstream-v1",
	}
	return input, now
}

func w16fSource(t *testing.T, provider, profile, code string) *DirectSource {
	t.Helper()
	credentials, err := EncryptV1Envelope("w16f-secret", []byte(`{"api_key":"sk-w16f-src"}`))
	if err != nil {
		t.Fatal(err)
	}
	return &DirectSource{
		ID: "w16f-src", ConfigRevision: 1, Provider: provider,
		ProtocolProfileID: profile, ProtocolCode: code, ProtocolVersion: "v1",
		Status: "active", Schedulable: true,
		CredentialsEncrypted: credentials, ConnectionBaseURL: "https://api.aggregate.test/v1",
	}
}

// TestW16fToInputSourceMetadataArms 覆盖 ToInput 的来源协议元数据不一致、
// 来源 protocol_code 与 profile 不一致臂；BaseURL 单源连接行（旧「凭据缺
// base_url」失败臂随 base_url 退出凭据契约退役，缺失已在连接解析层 fail closed）。
func TestW16fToInputSourceMetadataArms(t *testing.T) {
	direct, now := w16fDirectFixture(t)
	direct.Authorization = &DirectAuthorization{ID: "w16f-auth", Status: "active"}
	direct.Binding.AuthorizationBindingID = "w16f-auth"
	direct.Source = w16fSource(t, "gpt", "profile_gpt_openai_v1", "anthropic")
	if _, err := direct.ToInput("w16f-secret", now); err == nil || !strings.Contains(err.Error(), "protocol_code") {
		t.Fatalf("来源 protocol_code 不一致必须报错: %v", err)
	}
}

func TestW16fDirectProfileAndBaseURLArms(t *testing.T) {
	if isSupportedDirectProfile("profile_xai_openai_v1", "gpt", "chat_json") {
		t.Fatal("xai profile 配 gpt provider 必须不支持")
	}
	if isSupportedDirectProfile("profile_generic_openai_v1", "", "chat_json") {
		t.Fatal("generic 档案缺 generic provider 必须不支持")
	}
	if !isSupportedDirectProfile("profile_generic_openai_v1", "generic", "chat_json") {
		t.Fatal("generic 通用中转档案必须支持 chat_json")
	}
	if isSupportedDirectProfile("profile_gpt_openai_v1", "openai", "chat_json") {
		t.Fatal("openai 兼容档案已退役，必须不支持")
	}
	if isSupportedDirectProfile("profile_hybrid_openai_chat_v1", "hybrid", "chat_json") {
		t.Fatal("hybrid 档案已退役，必须不支持")
	}
	if _, ok := ConnectionPresetProfileID("minimax_media"); ok {
		t.Fatal("media preset 没有 J1 探针 profile，必须派生失败")
	}
	if profile, ok := ConnectionPresetProfileID("anthropic_v1"); !ok || profile != "profile_anthropic_anthropic_v1" {
		t.Fatalf("anthropic_v1 必须字面映射 profile_anthropic_anthropic_v1，got %q %v", profile, ok)
	}
	// 双射护栏：正向与反向映射经 registry 同一 ProfileID 登记往返一致。
	for _, preset := range directProbePresets {
		profile, ok := ConnectionPresetProfileID(preset)
		if !ok {
			t.Fatalf("preset %q 缺少 registry profile 映射", preset)
		}
		reverse, ok := ConnectionPresetForProfileID(profile)
		if !ok || reverse != preset {
			t.Fatalf("preset %q → profile %q 反向 = %q/%v, want %q", preset, profile, reverse, ok, preset)
		}
	}
	if _, ok := ConnectionPresetForProfileID("profile_unregistered_v1"); ok {
		t.Fatal("未注册 profile 的逆向查询必须失败")
	}
}

// TestW16fDirectProxyEnvelopeEmptySecret 覆盖 directProxyEnvelope 的空
// secret 加密失败臂。
func TestW16fDirectProxyEnvelopeEmptySecret(t *testing.T) {
	proxy := DirectProxy{ID: "w16f-proxy", Enabled: true, Type: "http", Host: "127.0.0.1", Port: 8080}
	if _, err := directProxyEnvelope("  ", proxy); err == nil || !strings.Contains(err.Error(), "secret 不能为空") {
		t.Fatalf("空 secret 必须报错: %v", err)
	}
}

// ptrTime 是 jobs accounthealth scheduler.go 同名测试助手的成对副本（原实现
// 留守 jobs，跨包不可见，按需复制）。
func ptrTime(value time.Time) *time.Time { return &value }
