package main

// M5b realtime ephemeral token 签发端点链级测试（Realtime 设计 §2/§4）：
// composeChainWithSpool（chainSmokeDeps 先例）+ miniredis 真 go-redis 客户端，
// 覆盖：签发 200 形态与 token 可校验、缺 model 400、非 POST 404、
// 认证失败 401、服务未装配 503。
import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/realtimetoken"
)

// realtimeSecretsCompose 组装带 miniredis token 服务的链，返回链、API Key
// 明文与 token 服务（断言校验往返用）。C284 起签发前按可见 audio 域账户
// 支持项判定（目录只作展示/计价），fixture 同步种 audio 域账户与 gpt-realtime
// exact 支持项；不种目录行，顺带验证目录不再门禁。
func realtimeSecretsCompose(t *testing.T, withRedis bool) (*gatewayChain, string, *realtimetoken.Service) {
	t.Helper()
	fixture := newChainFixture(t)
	seedRealtimeAccount(t, fixture, "acc_realtime_secrets", "https://upstream.example.invalid", "sk-realtime-secrets", 0)
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	var tokens *realtimetoken.Service
	if withRedis {
		tokens = realtimetoken.NewService(realtimetoken.GoRedisClient{Client: client}, "")
	}
	chain, _, shutdown := composeChainWithSpool(t, fixture, func(deps *chainRuntimeDeps) {
		deps.RealtimeTokens = tokens
	})
	t.Cleanup(shutdown)
	return chain, fixture.apiKeySecret, tokens
}

func realtimeSecretsRequest(t *testing.T, server *httptest.Server, method, target, apiKey, body string) (*http.Response, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, server.URL+target, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	payload, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	return response, string(payload)
}

func TestChainRealtimeClientSecretsIssuesOpenAIShapeToken(t *testing.T) {
	chain, apiKey, tokens := realtimeSecretsCompose(t, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	response, payload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, `{"model":"gpt-realtime"}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.StatusCode, payload)
	}
	var issued struct {
		Value     string `json:"value"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(payload), &issued); err != nil {
		t.Fatalf("decode response: %v (%s)", err, payload)
	}
	if len(issued.Value) != 43 {
		t.Fatalf("value shape = %q want 43-char base64url", issued.Value)
	}
	if issued.ExpiresAt <= time.Now().Unix() || issued.ExpiresAt > time.Now().Add(realtimetoken.TTL+time.Second).Unix() {
		t.Fatalf("expires_at = %d want now+120s", issued.ExpiresAt)
	}
	// token 可校验且绑定签发身份与模型（M5b2 WS 升级面消费的凭据形态）。
	verified, err := tokens.Verify(context.Background(), issued.Value, "gpt-realtime")
	if err != nil {
		t.Fatalf("verify issued token: %v", err)
	}
	if verified.Model != "gpt-realtime" {
		t.Fatalf("verified model = %q", verified.Model)
	}
}

func TestChainRealtimeClientSecretsRejectsMissingModel(t *testing.T) {
	chain, apiKey, _ := realtimeSecretsCompose(t, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	response, payload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, `{"voice":"alloy"}`)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing model status=%d body=%s", response.StatusCode, payload)
	}
	if !strings.Contains(payload, "invalid_request_body") {
		t.Fatalf("missing model body = %s", payload)
	}
	// 空白 model 同样 400。
	response, payload = realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, `{"model":"  "}`)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("blank model status=%d body=%s", response.StatusCode, payload)
	}
}

// TestChainRealtimeClientSecretsRequiresVisibleDeclaration C284：模型未被
// 调用方可见 audio 域账户支持项声明 → 404 model_not_found（目录不参与）。
func TestChainRealtimeClientSecretsRequiresVisibleDeclaration(t *testing.T) {
	chain, apiKey, _ := realtimeSecretsCompose(t, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	response, payload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, `{"model":"gpt-4.1"}`)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("未声明模型 status=%d body=%s", response.StatusCode, payload)
	}
	if !strings.Contains(payload, "model_not_found") || !strings.Contains(payload, "请求模型不存在或不可用：gpt-4.1") {
		t.Fatalf("未声明模型 body = %s", payload)
	}
}

// TestChainRealtimeClientSecretsRejectsInvalidModelName C284：请求名本地语法
// 非法（`*` / `..`）→ 400 invalid_request（与 WS 面同口径）。
func TestChainRealtimeClientSecretsRejectsInvalidModelName(t *testing.T) {
	chain, apiKey, _ := realtimeSecretsCompose(t, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	for _, model := range []string{"gpt-realtime*", "gpt..realtime"} {
		body := `{"model":"` + model + `"}`
		response, payload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, body)
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("非法模型名 %q status=%d body=%s", model, response.StatusCode, payload)
		}
		if !strings.Contains(payload, `"code":"invalid_request"`) {
			t.Fatalf("非法模型名 %q body = %s", model, payload)
		}
	}
}

func TestChainRealtimeClientSecretsNonPostIs404(t *testing.T) {
	chain, apiKey, _ := realtimeSecretsCompose(t, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		response, payload := realtimeSecretsRequest(t, server, method, "/v1/realtime/client_secrets", apiKey, "")
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s status=%d body=%s", method, response.StatusCode, payload)
		}
	}
}

func TestChainRealtimeClientSecretsRequiresAPIKey(t *testing.T) {
	chain, _, _ := realtimeSecretsCompose(t, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	response, payload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", "sk-wrong-key", `{"model":"gpt-realtime"}`)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad key status=%d body=%s", response.StatusCode, payload)
	}
	response, payload = realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", "", `{"model":"gpt-realtime"}`)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no key status=%d body=%s", response.StatusCode, payload)
	}
}

func TestChainRealtimeClientSecretsDegradesWithoutRedis(t *testing.T) {
	// runtimeStateDriver!=='redis'（deps.RealtimeTokens=nil）：显式 503，
	// 不静默吞请求。
	chain, apiKey, _ := realtimeSecretsCompose(t, false)
	server := httptest.NewServer(chain)
	defer server.Close()

	response, payload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, `{"model":"gpt-realtime"}`)
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("no-redis status=%d body=%s", response.StatusCode, payload)
	}
	if !strings.Contains(payload, "service_unavailable") {
		t.Fatalf("no-redis body = %s", payload)
	}
}
