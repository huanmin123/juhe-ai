package modelcheckprobe

// W2 F3 接线验收基线（计划 W2 行、设计 §9.4）：Execute 上游请求构造迁入
// upstreamenvelope.Build 前后，同输入请求必须结构等价——URL/method、头
// （显式含 accept/openai-beta/content-type/认证头）与结构化 body。OAuth
// Codex 身份头基线与适配器一并退场；本文件保留普通 API Key 形态的基线与
// 响应处理（流式解析/评分/重试/结算）之外的构造面比较。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// w2f3Capture 捕获 Execute 实际发出的请求与 body，并应答 200 JSON。
type w2f3Capture struct {
	request *http.Request
	body    []byte
}

func (c *w2f3Capture) transport() roundTripFunc {
	return roundTripFunc(func(request *http.Request) (*http.Response, error) {
		c.request = request
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		c.body = body
		request.Body = io.NopCloser(strings.NewReader(string(body)))
		responseBody := `{"model":"w2f3-model","output_text":"OK-MODEL-CHECK"}`
		responseHeader := "application/json"
		if request.Header.Get("Accept") == "text/event-stream" {
			responseHeader = "text/event-stream"
			responseBody = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"model\":\"w2f3-model\",\"output_text\":\"OK-MODEL-CHECK\"}}\n\ndata: [DONE]\n"
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{responseHeader}},
			Body:       io.NopCloser(strings.NewReader(responseBody)),
			Request:    request,
		}, nil
	})
}

// TestW2F3BaselineAPIKeyOutboundShape 断言普通 API Key（C 形态）出站请求：
// URL 与 Accept 按 endpointMode（信封口径：JSON application/json、SSE
// api-key 双 accept）、Content-Type application/json、认证头逐字保留、
// body 结构等价于请求载荷。URL 钉值随上游 Base URL 版本根契约 v2 收口：
// 端点无版本根时出站=origin+catalog 模板（opPath 不含 /v1、/v1beta 版本段，
// 版本段由账户 base_url 版本根承载；旧自动补 /v1、/v1beta 行为已删除）。
func TestW2F3BaselineAPIKeyOutboundShape(t *testing.T) {
	cases := []struct {
		name       string
		protocol   modelcheckprotocol.Protocol
		model      string
		stream     bool
		endpoint   string
		headers    func() http.Header
		wantURL    string
		wantAccept string
	}{
		{
			name: "responses_json", protocol: modelcheckprotocol.ProtocolOpenAIResponses, model: "gpt-5.2",
			endpoint: "https://w2f3-up.example", headers: func() http.Header {
				headers := http.Header{}
				headers.Set("Authorization", "Bearer w2f3-key")
				return headers
			},
			wantURL: "https://w2f3-up.example/responses", wantAccept: "application/json",
		},
		{
			name: "responses_sse", protocol: modelcheckprotocol.ProtocolOpenAIResponses, model: "gpt-5.2", stream: true,
			endpoint: "https://w2f3-up.example", headers: func() http.Header {
				headers := http.Header{}
				headers.Set("Authorization", "Bearer w2f3-key")
				return headers
			},
			wantURL: "https://w2f3-up.example/responses", wantAccept: "application/json, text/event-stream",
		},
		{
			name: "chat_json", protocol: modelcheckprotocol.ProtocolOpenAIChat, model: "chat-model",
			endpoint: "https://w2f3-up.example", headers: func() http.Header {
				headers := http.Header{}
				headers.Set("Authorization", "Bearer w2f3-key")
				return headers
			},
			wantURL: "https://w2f3-up.example/chat/completions", wantAccept: "application/json",
		},
		{
			name: "messages_json", protocol: modelcheckprotocol.ProtocolAnthropic, model: "claude-model",
			endpoint: "https://w2f3-up.example", headers: func() http.Header {
				headers := http.Header{}
				headers.Set("x-api-key", "w2f3-anthropic-key")
				headers.Set("anthropic-version", "2023-06-01")
				return headers
			},
			wantURL: "https://w2f3-up.example/messages", wantAccept: "application/json",
		},
		{
			name: "generate_content_sse", protocol: modelcheckprotocol.ProtocolGeminiNative, model: "gem-model", stream: true,
			endpoint: "https://w2f3-up.example", headers: func() http.Header {
				headers := http.Header{}
				headers.Set("x-goog-api-key", "w2f3-gemini-key")
				return headers
			},
			wantURL: "https://w2f3-up.example/models/gem-model:streamGenerateContent?alt=sse",
			// OAuth/Code Assist 纯流式；api-key 形态双 accept（现行信封口径）。
			wantAccept: "application/json, text/event-stream",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request, err := BuildBasic(test.protocol, test.model, "hello", test.stream)
			if err != nil {
				t.Fatal(err)
			}
			capture := &w2f3Capture{}
			result, err := Execute(context.Background(), request, Options{
				Endpoint: test.endpoint,
				Headers:  test.headers(),
				Client:   &http.Client{Transport: capture.transport()},
				Timeout:  time.Second,
			})
			if err != nil || !result.Success {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if capture.request == nil {
				t.Fatal("未捕获到出站请求")
			}
			if got := capture.request.URL.String(); got != test.wantURL {
				t.Fatalf("URL=%q, want %q", got, test.wantURL)
			}
			if capture.request.Method != http.MethodPost {
				t.Fatalf("method=%q", capture.request.Method)
			}
			if got := capture.request.Header.Get("Accept"); got != test.wantAccept {
				t.Fatalf("accept=%q, want %q", got, test.wantAccept)
			}
			if got := capture.request.Header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("content-type=%q", got)
			}
			for name, values := range test.headers() {
				if got := capture.request.Header.Get(name); got != values[0] {
					t.Fatalf("头 %s=%q, want 调用方值 %q 逐字保留", name, got, values[0])
				}
			}
			var sent, wanted map[string]any
			if err := json.Unmarshal(capture.body, &sent); err != nil {
				t.Fatalf("出站 body 非法: %v", err)
			}
			if err := json.Unmarshal(request.Body, &wanted); err != nil {
				t.Fatalf("请求 body 非法: %v", err)
			}
			if !reflect.DeepEqual(sent, wanted) {
				t.Fatalf("body 结构不等价:\n sent=%#v\n want=%#v", sent, wanted)
			}
		})
	}
	t.Run("调用方 Accept 覆盖保留", func(t *testing.T) {
		request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIResponses, "gpt-5.2", "hello", false)
		if err != nil {
			t.Fatal(err)
		}
		capture := &w2f3Capture{}
		headers := http.Header{}
		headers.Set("Authorization", "Bearer w2f3-key")
		headers.Set("Accept", "application/vnd.w2f3.custom")
		if _, err := Execute(context.Background(), request, Options{Endpoint: "https://w2f3-up.example", Headers: headers, Client: &http.Client{Transport: capture.transport()}, Timeout: time.Second}); err != nil {
			t.Fatal(err)
		}
		if got := capture.request.Header.Get("Accept"); got != "application/vnd.w2f3.custom" {
			t.Fatalf("accept=%q, want 调用方显式值保留", got)
		}
	})
	t.Run("catalog 端点头缺省填充", func(t *testing.T) {
		// 信封 Build 无条件写 catalog 条目固定头（messages 的
		// anthropic-version；Interactions 的 api-revision 同规）：调用方未
		// 携带时由信封缺省填充，携带时逐字保留（上一用例已断言）。
		request, err := BuildBasic(modelcheckprotocol.ProtocolAnthropic, "claude-model", "hello", false)
		if err != nil {
			t.Fatal(err)
		}
		capture := &w2f3Capture{}
		headers := http.Header{}
		headers.Set("x-api-key", "w2f3-anthropic-key")
		if _, err := Execute(context.Background(), request, Options{Endpoint: "https://w2f3-up.example", Headers: headers, Client: &http.Client{Transport: capture.transport()}, Timeout: time.Second}); err != nil {
			t.Fatal(err)
		}
		if got := capture.request.Header.Get("Anthropic-Version"); got != "2023-06-01" {
			t.Fatalf("anthropic-version=%q, want catalog 缺省 2023-06-01", got)
		}
	})
	t.Run("无凭据头显式无认证（AuthNone）", func(t *testing.T) {
		// C 形态现行语义：调用方未携带任何凭据头时请求照发且不写认证头
		//（Execute 显式选择信封 AuthNone，不是静默兜底）。
		request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIChat, "chat-model", "hello", false)
		if err != nil {
			t.Fatal(err)
		}
		capture := &w2f3Capture{}
		if _, err := Execute(context.Background(), request, Options{Endpoint: "https://w2f3-up.example", Client: &http.Client{Transport: capture.transport()}, Timeout: time.Second}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			if got := capture.request.Header.Get(name); got != "" {
				t.Fatalf("无凭据请求不得写认证头 %s=%q", name, got)
			}
		}
	})
}
