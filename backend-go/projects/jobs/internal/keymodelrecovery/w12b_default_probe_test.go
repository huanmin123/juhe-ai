package keymodelrecovery

// w12b 波次 defaultProbe 分支覆盖测试。defaultProbe 生产修复后从
// JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET 读取凭据 secret（与 account-health
// 输入读取器同一契约），因此成功/上游中性路径均可通过真实 httptest 服务器触达。
//
// 不可达语句登记：无（四个返回臂均已覆盖）。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

// w12bProbeChallengePattern 匹配 J1 探针算术挑战（2026-10-15 起取代固定令牌）。
var w12bProbeChallengePattern = regexp.MustCompile(`请计算 (\d+)\+(\d+)`)

// w12bProbeAnswer 从探针请求体解析算术挑战并返回两数之和，供假上游回显。
func w12bProbeAnswer(request *http.Request) string {
	body, _ := io.ReadAll(request.Body)
	match := w12bProbeChallengePattern.FindSubmatch(body)
	if match == nil {
		return ""
	}
	left, _ := strconv.Atoi(string(match[1]))
	right, _ := strconv.Atoi(string(match[2]))
	return strconv.Itoa(left + right)
}

const w12bProbeSecret = "w12b-probe-secret"

func w12bProbeInput(baseURL string) exactkeyprobe.Input {
	now := time.Now().UTC()
	return exactkeyprobe.Input{
		AccountID:            "w12b-account",
		InputVersion:         1,
		ConfigRevision:       1,
		DispatchRevision:     9,
		Provider:             "gpt",
		EndpointMode:         "chat_json",
		HealthModel:          "placeholder",
		BaseURL:              baseURL,
		IssuedAt:             now,
		ExpiresAt:            now.Add(time.Hour),
		TLSPolicyVersion:     "test",
		AllowInsecureBaseURL: strings.HasPrefix(baseURL, "http://"),
	}
}

func w12bProbeState() State {
	state := State{CapabilityKey: key(), CapabilityHash: "w12b-hash", Generation: 1, Phase: HalfOpen}
	return state
}

// 账户多 key 退役（2026-12-10）：原指纹寻址的 APIKeys 池输入改为账户唯一
// 凭据（input.Credential 单封套）。
func w12bAPIKeyInput(t *testing.T) exactkeyprobe.Input {
	t.Helper()
	ciphertext, err := exactkeyprobe.EncryptV1Envelope(w12bProbeSecret, []byte(`{"api_key":"sk-w12b-key"}`))
	if err != nil {
		t.Fatal(err)
	}
	input := w12bProbeInput("")
	input.Credential = exactkeyprobe.CredentialEnvelope{Kind: "api_key", Ciphertext: ciphertext}
	return input
}

func TestW12bDefaultProbeSuccess(t *testing.T) {
	t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", w12bProbeSecret)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// v2 直拼：BaseURL=httptest server.URL 无版本根，探针出站路径为
		// upstreamenvelope catalog 模板原样 /chat/completions（旧自动补 /v1
		// 行为随上游 Base URL 版本根契约删除，探针请求由信封统一构造）。
		if request.URL.Path != "/chat/completions" {
			t.Errorf("意外探针路径: %s", request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer sk-w12b-key" {
			t.Errorf("意外 Authorization: %q", got)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"choices":[{"message":{"content":"` + w12bProbeAnswer(request) + `"}}]}`))
	}))
	defer server.Close()

	input := w12bAPIKeyInput(t)
	input.BaseURL = server.URL
	input.AllowInsecureBaseURL = true
	state := w12bProbeState()
	if got := defaultProbe(context.Background(), state, input); got != CompleteSuccess {
		t.Fatalf("成功探针应返回 complete_success: %s", got)
	}
}

func TestW12bDefaultProbeUpstreamNeutral(t *testing.T) {
	t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", w12bProbeSecret)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "w12b upstream unavailable", http.StatusInternalServerError)
	}))
	defer server.Close()

	input := w12bAPIKeyInput(t)
	input.BaseURL = server.URL
	input.AllowInsecureBaseURL = true
	state := w12bProbeState()
	if got := defaultProbe(context.Background(), state, input); got != UpstreamNotComplete {
		t.Fatalf("上游 5xx 应返回 upstream_not_complete: %s", got)
	}
}

func TestW12bDefaultProbeTaskFailureArms(t *testing.T) {
	t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", w12bProbeSecret)
	// 缺失 key-model 路由 → task failure。
	state := w12bProbeState()
	state.FinalUpstreamModel = " "
	if got := defaultProbe(context.Background(), state, w12bProbeInput("http://127.0.0.1:1")); got != Unknown {
		t.Fatalf("路由缺失应返回 unknown: %s", got)
	}
	// 凭据缺失 → task failure（key_model_key_unavailable）退化为 Unknown。
	// 账户多 key 退役（2026-12-10）：原「指纹未命中 → task failure」臂随
	// 指纹寻址输入删除，凭据缺失是 ProbeExactKeyModel 的本地短路分支。
	input3 := w12bProbeInput("http://127.0.0.1:1")
	state3 := w12bProbeState()
	if got := defaultProbe(context.Background(), state3, input3); got != Unknown {
		t.Fatalf("凭据缺失应返回 unknown: %s", got)
	}
}

func TestW12bDefaultProbeMissingSecretDegradesToUnknown(t *testing.T) {
	// 回归守卫：secret 未配置时探针退化为 unknown，而不是 panic 或误报成功。
	t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", "")
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"choices":[{"message":{"content":"juhe"}}]}`))
	}))
	defer server.Close()

	input := w12bAPIKeyInput(t)
	input.BaseURL = server.URL
	input.AllowInsecureBaseURL = true
	state := w12bProbeState()
	if got := defaultProbe(context.Background(), state, input); got != Unknown {
		t.Fatalf("secret 缺失应退化为 unknown: %s", got)
	}
}
