package modelcheckprobe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

// ---- 传输层桩：在无网络环境下驱动 Execute 的各条分支 ----

// wlStubTransport 返回固定响应或固定错误，记录被转发的请求头与请求体。
// 套件阶段 1/2 并发探针下记录统一持 mu 串行化。
type wlStubTransport struct {
	mu       sync.Mutex
	status   int
	body     string
	err      error
	block    bool
	readErr  bool
	seenReq  *http.Request
	seenHdr  http.Header
	seenBody []byte
}

func (t *wlStubTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Body != nil {
		body, _ := io.ReadAll(request.Body)
		t.mu.Lock()
		t.seenBody = body
		t.mu.Unlock()
		_ = request.Body.Close()
	}
	if t.block {
		// 阻塞到请求上下文结束，确定性触发超时/取消分支，不引入 sleep。
		<-request.Context().Done()
		return nil, request.Context().Err()
	}
	if t.err != nil {
		return nil, t.err
	}
	t.mu.Lock()
	t.seenReq = request
	t.seenHdr = request.Header.Clone()
	t.mu.Unlock()
	var reader io.Reader = strings.NewReader(t.body)
	if t.readErr {
		reader = wlErrReader{}
	}
	contentType := "application/json"
	if strings.HasPrefix(strings.TrimSpace(t.body), "event:") || strings.HasPrefix(strings.TrimSpace(t.body), "data:") {
		contentType = "text/event-stream"
	}
	return &http.Response{StatusCode: t.status, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(reader), Request: request}, nil
}

// seenBodyCount 返回已记录请求体个数快照。
func (t *wlStubTransport) seenBodyCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.seenBody)
}

// wlErrReader 在读取时返回固定错误，驱动"响应读取失败"分支。
type wlErrReader struct{}

func (wlErrReader) Read([]byte) (int, error) { return 0, errors.New("boom-read") }

// wlDispatcherPlain 只实现 DispatcherPort，覆盖旧接口路径。套件并发探针下
// 记录与结算追加统一持 mu 串行化。
type wlDispatcherPlain struct {
	mu          sync.Mutex
	response    *http.Response
	err         error
	lastAttempt string
	lastCap     keymodelruntime.Capability
	settleCalls []bool
}

func (d *wlDispatcherPlain) Dispatch(_ context.Context, _ *http.Request, capability keymodelruntime.Capability, attemptID string) (*http.Response, func(bool), error) {
	d.mu.Lock()
	d.lastAttempt = attemptID
	d.lastCap = capability
	settle := func(success bool) {
		d.mu.Lock()
		d.settleCalls = append(d.settleCalls, success)
		d.mu.Unlock()
	}
	d.mu.Unlock()
	return d.response, settle, d.err
}

// dispatchRecord 返回最近一次派发的 attemptID 与能力快照。
func (d *wlDispatcherPlain) dispatchRecord() (string, keymodelruntime.Capability) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastAttempt, d.lastCap
}

// settleCallsSnapshot 返回结算调用序列快照。
func (d *wlDispatcherPlain) settleCallsSnapshot() []bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]bool(nil), d.settleCalls...)
}

// wlDispatcherWithClient 额外实现 ClientDispatcherPort，覆盖扩展接口路径。
type wlDispatcherWithClient struct {
	wlDispatcherPlain
	withClientCalled bool
	receivedClient   *http.Client
}

func (d *wlDispatcherWithClient) DispatchWithClient(_ context.Context, _ *http.Request, capability keymodelruntime.Capability, attemptID string, client *http.Client) (*http.Response, func(bool), error) {
	d.mu.Lock()
	d.withClientCalled = true
	d.receivedClient = client
	d.lastAttempt = attemptID
	d.lastCap = capability
	settle := func(success bool) {
		d.mu.Lock()
		d.settleCalls = append(d.settleCalls, success)
		d.mu.Unlock()
	}
	d.mu.Unlock()
	return d.response, settle, nil
}

func TestWlExecuteTransportFailureBoundaries(t *testing.T) {
	t.Run("超时", func(t *testing.T) {
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{block: true}}, Timeout: time.Millisecond})
		if err != nil {
			t.Fatalf("超时必须返回结果而非错误: %v", err)
		}
		if result.ErrorMessage != "J3b probe timed out" {
			t.Fatalf("超时错误消息=%q", result.ErrorMessage)
		}
	})
	t.Run("上下文取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		result, err := Execute(ctx, mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{block: true}}, Timeout: time.Second})
		if err != nil || result.ErrorMessage != "J3b probe canceled" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("传输错误", func(t *testing.T) {
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{err: errors.New("dial failed")}}, Timeout: time.Second})
		// BUG-0262：传输失败文案必须携带底层错误（http.Client 会以
		// *url.Error 包装，含方法与 URL 前缀），否则 attempt 证据只剩固定
		// 文案无法排障。
		if err != nil || !strings.HasPrefix(result.ErrorMessage, "J3b upstream request failed: ") || !strings.Contains(result.ErrorMessage, "dial failed") {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("外层预算先于本次 attempt 到期按超时归类", func(t *testing.T) {
		// BUG-0262：外层 ctx DeadlineExceeded 时内层 requestCtx 尚未到期，
		// 旧分类落入 upstream request failed；必须归入 timed out。
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		result, err := Execute(ctx, mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{block: true}}, Timeout: 5 * time.Second})
		if err != nil || result.ErrorMessage != "J3b probe timed out" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("端点非法", func(t *testing.T) {
		_, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "ftp://upstream.example", Client: &http.Client{Transport: &wlStubTransport{status: 200}}, Timeout: time.Second})
		if err == nil || !strings.Contains(err.Error(), "endpoint URL is invalid") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("响应读取失败", func(t *testing.T) {
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{status: 200, readErr: true}}, Timeout: time.Second})
		if err != nil || result.ErrorMessage != "J3b upstream response read failed" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if result.HTTPStatus != http.StatusOK {
			t.Fatalf("读取失败也必须保留上游状态码: %d", result.HTTPStatus)
		}
	})
	t.Run("响应超限", func(t *testing.T) {
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{status: 200, body: strings.Repeat("x", 128)}}, MaxResponseBytes: 16, Timeout: time.Second})
		if err != nil || result.ErrorMessage != "J3b upstream response exceeded limit" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("非 200 保留状态码", func(t *testing.T) {
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: &wlStubTransport{status: 429, body: `{"error":"rate limited"}`}}, Timeout: time.Second})
		if err != nil || result.Success || result.HTTPStatus != 429 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if !strings.Contains(result.ErrorMessage, "rate limited") {
			// 上游错误信封优先于通用状态码消息被保留。
			t.Fatalf("非 200 必须保留错误信封消息: %q", result.ErrorMessage)
		}
	})
}

// mustWlBasicRequest 构造一个最小的合法 basic 探针请求。
func mustWlBasicRequest(t *testing.T) Request {
	t.Helper()
	request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIChat, "gpt-test", "hello", false)
	if err != nil {
		t.Fatalf("构造 basic 请求失败: %v", err)
	}
	return request
}

func TestWlExecuteDispatcherPaths(t *testing.T) {
	okResponse := func() *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"gpt-test","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`))}
	}
	t.Run("普通 Dispatcher 填充默认能力并结算成功", func(t *testing.T) {
		dispatcher := &wlDispatcherPlain{response: okResponse()}
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Dispatcher: dispatcher, Capability: keymodelruntime.Capability{ClientModel: "client-model", FinalUpstreamModel: "upstream-model", ClientEndpointFamily: "family", UpstreamEndpointMode: "mode"}, Timeout: time.Second})
		if err != nil || !result.Success {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		lastAttempt, lastCap := dispatcher.dispatchRecord()
		if lastAttempt == "" || !strings.HasPrefix(lastAttempt, "model-check-") {
			t.Fatalf("attemptID=%q", lastAttempt)
		}
		if lastCap.ClientModel != "client-model" || lastCap.UpstreamEndpointMode != "mode" {
			t.Fatalf("已有能力必须原样传递: %+v", lastCap)
		}
		settleCalls := dispatcher.settleCallsSnapshot()
		if len(settleCalls) != 1 || settleCalls[0] != true {
			// BUG-0248：成功路径 settle 以 true 结算一次；defer 闭包按返回时
			// 的变量值判 nil，不再以 false 二次结算。
			t.Fatalf("成功结算序列=%v", settleCalls)
		}
	})
	t.Run("普通 Dispatcher 缺省能力回填探针模型", func(t *testing.T) {
		dispatcher := &wlDispatcherPlain{response: okResponse()}
		request := mustWlBasicRequest(t)
		request.EndpointMode = ""
		if _, err := Execute(context.Background(), request, Options{Endpoint: "https://upstream.example", Dispatcher: dispatcher, Timeout: time.Second}); err != nil {
			t.Fatalf("err=%v", err)
		}
		if _, lastCap := dispatcher.dispatchRecord(); lastCap.ClientModel != "gpt-test" || lastCap.FinalUpstreamModel != "gpt-test" || lastCap.ClientEndpointFamily != string(modelcheckprotocol.ProtocolOpenAIChat) || lastCap.UpstreamEndpointMode != string(modelcheckprotocol.ProtocolOpenAIChat) {
			t.Fatalf("缺省能力必须回填: %+v", lastCap)
		}
	})
	t.Run("DispatchWithClient 扩展接口", func(t *testing.T) {
		dispatcher := &wlDispatcherWithClient{}
		dispatcher.response = okResponse()
		if _, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Dispatcher: dispatcher, Timeout: time.Second}); err != nil {
			t.Fatalf("err=%v", err)
		}
		if !dispatcher.withClientCalled || dispatcher.receivedClient != nil {
			// nil client 表示 dispatcher 应使用自身默认客户端。
			t.Fatalf("必须走扩展接口且透传 nil client: called=%v client=%v", dispatcher.withClientCalled, dispatcher.receivedClient)
		}
	})
	t.Run("Dispatcher 失败结算 false", func(t *testing.T) {
		dispatcher := &wlDispatcherPlain{err: errors.New("dispatch boom")}
		result, err := Execute(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Dispatcher: dispatcher, Timeout: time.Second})
		if err != nil || result.Success {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if settleCalls := dispatcher.settleCallsSnapshot(); len(settleCalls) != 1 || settleCalls[0] != false {
			t.Fatalf("失败必须结算一次 false: %v", settleCalls)
		}
	})
}

// TestWlBuildURLVariants 迁移（W2 F3 接线）：URL 归一化规则已由信封
// upstreamenvelope.Build 统一承担（catalog/契约测试钉死），本包保留两端——
// 端点 SSRF 安全校验（validateEndpointURL，原 buildURL 契约原样保留）与经
// Execute Mock 捕获的出站 URL 形状锚定（API Key 探针）。原 OAuth Codex
// 固定基址用例随适配器删除。
func TestWlBuildURLVariants(t *testing.T) {
	t.Run("端点安全校验", func(t *testing.T) {
		for _, endpoint := range []string{"https://api.example.com", "http://api.example.com/v1/", "https://api.example.com:8443/base"} {
			if err := validateEndpointURL(endpoint); err != nil {
				t.Fatalf("validateEndpointURL(%q) err=%v", endpoint, err)
			}
		}
		for _, endpoint := range []string{
			"ftp://api.example.com",
			"https://",
			"https://user:pass@api.example.com",
			"https://api.example.com/?x=1",
			"https://api.example.com/#frag",
			"https://api.example.com/\r\n",
			"w14f-controller-error",
		} {
			if err := validateEndpointURL(endpoint); err == nil {
				t.Fatalf("validateEndpointURL(%q) 必须失败", endpoint)
			}
		}
	})
	t.Run("出站 URL 形状", func(t *testing.T) {
		cases := []struct {
			name     string
			protocol modelcheckprotocol.Protocol
			stream   bool
			endpoint string
			wantURL  string
		}{
			// v2 直拼（上游 Base URL 版本根契约）：base 不再自动补 /v1、
			// /v1beta，opPath 取 catalog 模板原样；base 自带版本根时直拼保留。
			{name: "chat base 无版本根直拼", protocol: modelcheckprotocol.ProtocolOpenAIChat, endpoint: "https://api.example.com", wantURL: "https://api.example.com/chat/completions"},
			{name: "chat base 自带 /v1 版本根直拼", protocol: modelcheckprotocol.ProtocolOpenAIChat, endpoint: "https://api.example.com/v1/", wantURL: "https://api.example.com/v1/chat/completions"},
			{name: "gemini base 无版本根直拼", protocol: modelcheckprotocol.ProtocolGeminiNative, endpoint: "https://api.example.com", wantURL: "https://api.example.com/models/m:generateContent"},
			{name: "gemini sse 保留查询串", protocol: modelcheckprotocol.ProtocolGeminiNative, stream: true, endpoint: "https://api.example.com", wantURL: "https://api.example.com/models/m:streamGenerateContent?alt=sse"},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				request, err := BuildBasic(test.protocol, "m", "hello", test.stream)
				if err != nil {
					t.Fatal(err)
				}
				capture := &w2f3Capture{}
				_, err = Execute(context.Background(), request, Options{Endpoint: test.endpoint, Client: &http.Client{Transport: capture.transport()}, Timeout: time.Second})
				if err != nil {
					t.Fatalf("Execute err=%v", err)
				}
				if got := capture.request.URL.String(); got != test.wantURL {
					t.Fatalf("URL=%q want=%q", got, test.wantURL)
				}
			})
		}
	})
}

func TestWlParseResponseDetailedVariants(t *testing.T) {
	t.Run("非 JSON 非 SSE 保留原文", func(t *testing.T) {
		model, output, usage, value, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIChat, []byte("  upstream said no  "))
		if model != "" || output != "upstream said no" || usage != nil || value != nil || errMessage != "" {
			t.Fatalf("model=%q output=%q usage=%v value=%v err=%q", model, output, usage, value, errMessage)
		}
	})
	t.Run("BOM 前缀 JSON", func(t *testing.T) {
		body := append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"model":"m","output_text":"hi"}`)...)
		model, _, _, value, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIResponses, body)
		if model != "m" || value == nil || errMessage != "" {
			t.Fatalf("BOM 响应解析错误: model=%q err=%q", model, errMessage)
		}
	})
	t.Run("JSON 顶层错误信封", func(t *testing.T) {
		_, _, _, _, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIChat, []byte(`{"error":{"message":"quota exceeded","code":"insufficient_quota"}}`))
		if errMessage != "quota exceeded" {
			t.Fatalf("错误信封消息=%q", errMessage)
		}
	})
	t.Run("JSON 顶层 message 兜底", func(t *testing.T) {
		_, _, _, _, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIChat, []byte(`{"message":"backend down"}`))
		if errMessage != "backend down" {
			t.Fatalf("message 兜底=%q", errMessage)
		}
	})
	t.Run("SSE 汇聚 delta 且终止事件取终值", func(t *testing.T) {
		body := strings.Join([]string{
			": comment line",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","delta":"OK-"}`,
			"",
			`data: {"type":"response.output_text.delta","delta":"MODEL-CHECK","text":""}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"model":"gpt-test","output_text":"IGNORED","status":"completed"}}`,
			"",
			"data: [DONE]",
			"",
		}, "\n")
		model, output, _, value, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIResponses, []byte(body))
		if model != "gpt-test" || output != "IGNORED" || errMessage != "" || value == nil {
			t.Fatalf("model=%q output=%q err=%q", model, output, errMessage)
		}
	})
	t.Run("SSE 无终止事件拼接 delta", func(t *testing.T) {
		body := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"STREAM\"}\r\n\r\ndata: {\"type\":\"response.output_text.delta\",\"text\":\"-OK\"}\r\n\r\n"
		_, output, _, _, _ := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIResponses, []byte(body))
		if output != "STREAM-OK" {
			t.Fatalf("CRLF SSE delta 拼接=%q", output)
		}
	})
	t.Run("SSE 失败事件返回事件名", func(t *testing.T) {
		body := `data: {"type":"response.failed"}`
		_, _, _, _, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIResponses, []byte(body))
		if errMessage != "response.failed" {
			t.Fatalf("失败事件消息=%q", errMessage)
		}
	})
	t.Run("SSE 嵌套 response 错误信封", func(t *testing.T) {
		body := `data: {"response":{"error":{"code":"model_not_found"}}}`
		_, _, _, _, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIResponses, []byte(body))
		if errMessage != "model_not_found" {
			t.Fatalf("嵌套错误=%q", errMessage)
		}
	})
	t.Run("SSE 非法 JSON 事件回退原文", func(t *testing.T) {
		body := "data: not-json\n\n"
		_, output, usage, value, errMessage := parseResponseDetailed(modelcheckprotocol.ProtocolOpenAIResponses, []byte(body))
		// 无可解析事件且非 JSON 时整体作为原始文本保留，供上层诊断。
		if output != "data: not-json" || usage != nil || value != nil || errMessage != "" {
			t.Fatalf("非法事件必须回退原文: output=%q err=%q", output, errMessage)
		}
	})
}

func TestWlParseJSONResponseProtocolShapes(t *testing.T) {
	t.Run("chat 缺 message 回落 output_text", func(t *testing.T) {
		_, output, _, _ := parseJSONResponse(modelcheckprotocol.ProtocolOpenAIChat, []byte(`{"model":"m","choices":[{}],"output_text":"fallback"}`))
		if output != "fallback" {
			t.Fatalf("output=%q", output)
		}
	})
	t.Run("chat 完整 choices", func(t *testing.T) {
		_, output, usage, _ := parseJSONResponse(modelcheckprotocol.ProtocolOpenAIChat, []byte(`{"model":"m","choices":[{"message":{"content":"hi"}}],"usage":{"total_tokens":3}}`))
		if output != "hi" || usage["total_tokens"] != float64(3) {
			t.Fatalf("output=%q usage=%v", output, usage)
		}
	})
	t.Run("anthropic content 文本", func(t *testing.T) {
		_, output, _, _ := parseJSONResponse(modelcheckprotocol.ProtocolAnthropic, []byte(`{"model":"m","content":[{"type":"text","text":"anthropic-out"}]}`))
		if output != "anthropic-out" {
			t.Fatalf("output=%q", output)
		}
	})
	t.Run("anthropic 无文本回落", func(t *testing.T) {
		_, output, _, _ := parseJSONResponse(modelcheckprotocol.ProtocolAnthropic, []byte(`{"model":"m","content":[{"type":"tool_use"}],"text":"plain"}`))
		if output != "plain" {
			t.Fatalf("output=%q", output)
		}
	})
	t.Run("gemini candidates 文本", func(t *testing.T) {
		_, output, _, _ := parseJSONResponse(modelcheckprotocol.ProtocolGeminiNative, []byte(`{"model":"m","candidates":[{"content":{"parts":[{"text":"gemini-out"}]}}]}`))
		if output != "gemini-out" {
			t.Fatalf("output=%q", output)
		}
	})
	t.Run("responses output 数组文本", func(t *testing.T) {
		_, output, _, _ := parseJSONResponse(modelcheckprotocol.ProtocolOpenAIResponses, []byte(`{"model":"m","output":[{"content":[{"text":"nested-out"}]}]}`))
		if output != "nested-out" {
			t.Fatalf("output=%q", output)
		}
	})
	t.Run("model 缺失取 data[0].model", func(t *testing.T) {
		model, _, _, _ := parseJSONResponse(modelcheckprotocol.ProtocolOpenAIResponses, []byte(`{"data":[{"model":"from-data"}]}`))
		if model != "from-data" {
			t.Fatalf("model=%q", model)
		}
	})
	t.Run("非法 JSON 返回原文", func(t *testing.T) {
		model, output, usage, value := parseJSONResponse(modelcheckprotocol.ProtocolOpenAIResponses, []byte("{broken"))
		if model != "" || output != "{broken" || usage != nil || value != nil {
			t.Fatalf("model=%q output=%q", model, output)
		}
	})
}

func TestWlParseSSEEventOutputProtocols(t *testing.T) {
	t.Run("responses delta 与 text", func(t *testing.T) {
		got := parseSSEEventOutput(modelcheckprotocol.ProtocolOpenAIResponses, map[string]any{"delta": "a", "text": "b"})
		if got != "ab" {
			t.Fatalf("got=%q", got)
		}
	})
	t.Run("chat message 与 delta 字段", func(t *testing.T) {
		payload := map[string]any{"choices": []any{map[string]any{
			"message": map[string]any{"content": "m", "reasoning_content": "r", "refusal": "f"},
			"delta":   map[string]any{"content": "d"},
		}}}
		// reasoning_content 是推理痕迹，不并入判分 Output（R7-A P-H2）。
		if got := strings.TrimSpace(parseSSEEventOutput(modelcheckprotocol.ProtocolOpenAIChat, payload)); got != "mfd" {
			t.Fatalf("got=%q", got)
		}
	})
	t.Run("anthropic delta text", func(t *testing.T) {
		if got := parseSSEEventOutput(modelcheckprotocol.ProtocolAnthropic, map[string]any{"delta": map[string]any{"text": "t"}}); got != "t" {
			t.Fatalf("got=%q", got)
		}
	})
	t.Run("gemini 无输出", func(t *testing.T) {
		if got := parseSSEEventOutput(modelcheckprotocol.ProtocolGeminiNative, nil); got != "" {
			t.Fatalf("got=%q", got)
		}
	})
}

func TestWlResponseValueHasEvidenceProtocols(t *testing.T) {
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		value    map[string]any
		want     bool
	}{
		{"model 字段即证据", modelcheckprotocol.ProtocolOpenAIResponses, map[string]any{"model": "m"}, true},
		{"空值无证据", modelcheckprotocol.ProtocolOpenAIResponses, map[string]any{}, false},
		{"chat choices", modelcheckprotocol.ProtocolOpenAIChat, map[string]any{"choices": []any{map[string]any{}}}, true},
		{"anthropic content", modelcheckprotocol.ProtocolAnthropic, map[string]any{"content": []any{map[string]any{}}}, true},
		{"gemini candidates", modelcheckprotocol.ProtocolGeminiNative, map[string]any{"candidates": []any{map[string]any{}}}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := responseValueHasEvidence(test.protocol, test.value); got != test.want {
				t.Fatalf("got=%v want=%v", got, test.want)
			}
		})
	}
	if responseValueHasEvidence(modelcheckprotocol.ProtocolOpenAIResponses, nil) {
		t.Fatal("nil 值必须无证据")
	}
}

func TestWlEvaluateBasicStatusMatrix(t *testing.T) {
	t.Run("完整 200 模型匹配且固定输出通过", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: true, ObservedModel: "gpt-test", Output: "OK-MODEL-CHECK"}, "gpt-test")
		if item.Status != "passed" || item.Evidence["success"] != true || item.Evidence["outputMatches"] != true {
			t.Fatalf("item=%+v", item)
		}
		for _, key := range []string{"score", "maxScore"} {
			if _, exists := item.Evidence[key]; exists {
				t.Fatalf("评估证据不得携带数值分键 %q: %+v", key, item.Evidence)
			}
		}
	})
	t.Run("模型不匹配按 failed 输出且保留硬异常证据", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: true, ObservedModel: "other", Output: "OK-MODEL-CHECK"}, "gpt-test")
		if item.Status != "failed" || item.Evidence["modelMismatch"] != true || item.Evidence["responseModel"] != "other" {
			t.Fatalf("item=%+v", item)
		}
	})
	t.Run("仅模型匹配输出不符得警告", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: true, ObservedModel: "gpt-test", Output: "wrong"}, "gpt-test")
		if item.Status != "warning" {
			t.Fatalf("item=%+v", item)
		}
	})
	t.Run("请求失败走排除路径", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: false, HTTPStatus: 503, ErrorMessage: "boom"}, "gpt-test")
		if item.Status != "skipped" || item.Evidence["requestFailure"] != true || item.Evidence["error"] != "boom" {
			t.Fatalf("item=%+v", item)
		}
	})
	t.Run("200 失败保留 failed 证据", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: false, HTTPStatus: 200, Output: "not-json"}, "gpt-test")
		if item.Status != "failed" || item.Evidence["requestFailure"] != nil || item.Evidence["success"] != true {
			t.Fatalf("HTTP 200 的语义失败不能标记 requestFailure: %+v", item)
		}
	})
	t.Run("200 响应超限按请求失败排除", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: false, HTTPStatus: 200, ErrorMessage: "J3b upstream response exceeded limit"}, "gpt-test")
		if item.Status != "skipped" || item.Evidence["requestFailure"] != true || item.Evidence["excludedFromScoring"] != true {
			t.Fatalf("200 响应超限必须按传输失败排除: %+v", item)
		}
	})
	t.Run("模型不可用标记", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: false, HTTPStatus: 404, JSON: map[string]any{"error": map[string]any{"code": "model_not_found"}}}, "gpt-test")
		if item.Status != "skipped" || item.Evidence["modelUnavailable"] != true || item.Evidence["reason"] != "model_unavailable" {
			t.Fatalf("item=%+v", item)
		}
	})
	t.Run("重试证据回填", func(t *testing.T) {
		item := EvaluateBasic(Result{Success: false, HTTPStatus: 503, RetryAttemptCount: 2, RetryMaxAttempts: 3, AttemptStatusCodes: []int{500, 503}, RetryWaitDurations: []time.Duration{time.Second, 2 * time.Second}, AttemptDetails: []AttemptDetail{{StartedAt: time.Unix(0, 0).UTC(), Duration: time.Second, HTTPStatus: 500}}}, "gpt-test")
		if item.Evidence["retryAttemptCount"] != 2 || item.Evidence["retryMaxAttempts"] != 3 {
			t.Fatalf("item=%+v", item)
		}
		codes, _ := item.Evidence["attemptStatusCodes"].([]int)
		if len(codes) != 2 || codes[1] != 503 {
			t.Fatalf("attemptStatusCodes=%v", codes)
		}
		if waits, _ := item.Evidence["retryWaitMilliseconds"].([]int64); len(waits) != 2 || waits[1] != 2000 {
			t.Fatalf("retryWaitMilliseconds=%v", item.Evidence["retryWaitMilliseconds"])
		}
		if attempts, _ := item.Evidence["attempts"].([]map[string]any); len(attempts) != 1 || attempts[0]["httpStatus"] != 500 {
			t.Fatalf("attempts=%v", item.Evidence["attempts"])
		}
	})
}

func TestWlEvaluateProtocolStreamKinds(t *testing.T) {
	if item := EvaluateProtocolStream(Result{Success: true, ObservedModel: "m", Output: "STREAM-OK"}, "m", modelcheckprotocol.ProtocolOpenAIChat); item.Kind != "protocol_stream" || item.Status != "passed" {
		t.Fatalf("chat 流评分=%+v", item)
	}
	// Responses 协议的流式 kind 历史别名：responses_stream 与 protocol_stream
	// 同权（AC-05R），由协议参数唯一区分。
	if item := EvaluateProtocolStream(Result{Success: true, ObservedModel: "m", Output: "STREAM-OK"}, "m", modelcheckprotocol.ProtocolOpenAIResponses); item.Kind != "responses_stream" || item.Status != "passed" {
		t.Fatalf("responses 流评分=%+v", item)
	}
	if item := EvaluateProtocolStream(Result{Success: true, ObservedModel: "mismatch", Output: "STREAM-OK"}, "m", modelcheckprotocol.ProtocolOpenAIResponses); item.Status != "failed" || item.Evidence["modelMismatch"] != true {
		t.Fatalf("流模型不匹配=%+v", item)
	}
	if item := EvaluateProtocolStream(Result{Success: false, HTTPStatus: 500}, "m", modelcheckprotocol.ProtocolOpenAIResponses); item.Status != "skipped" {
		t.Fatalf("流请求失败=%+v", item)
	}
}

func TestWlMatchProbeResponseModelMapping(t *testing.T) {
	if _, matched, mismatch := matchProbeResponseModel(Result{}, "m"); matched || mismatch {
		t.Fatal("未观测到响应模型时必须保持中立")
	}
	_, matched, mismatch := matchProbeResponseModel(Result{ObservedModel: "public-model", ModelMappingApplied: true, RequestModel: "public-model"}, "upstream-model")
	if !matched || mismatch {
		t.Fatalf("映射回显公共模型必须算匹配: matched=%v mismatch=%v", matched, mismatch)
	}
}

func TestWlModelMatchesSuffixRules(t *testing.T) {
	tests := []struct {
		actual, expected string
		want             bool
	}{
		{"gpt-test", " gpt-test ", true},
		{"gpt-test-2024-01-15", "gpt-test", true},
		{"gpt-test-2024-01-15-preview", "gpt-test", true},
		{"gpt-test-2024/01/15", "gpt-test", false},
		{"gpt-test-202401-15", "gpt-test", false},
		{"gpt-test-2024-0115", "gpt-test", false},
		{"gpt-test-x024-01-15", "gpt-test", false},
		{"gpt-test-2024-01-15x", "gpt-test", false},
		{"other", "gpt-test", false},
		{"", "gpt-test", false},
		{"gpt-test", "", false},
	}
	for _, test := range tests {
		if got := modelMatches(test.actual, test.expected); got != test.want {
			t.Fatalf("modelMatches(%q,%q)=%v want=%v", test.actual, test.expected, got, test.want)
		}
	}
}

func TestWlDefaultRetryAttempts(t *testing.T) {
	if DefaultRetryAttempts != 3 {
		t.Fatalf("DefaultRetryAttempts=%d, want 3", DefaultRetryAttempts)
	}
}

func TestWlExecuteWithRetryBranches(t *testing.T) {
	t.Run("空策略直达 Execute", func(t *testing.T) {
		transport := &wlStubTransport{status: http.StatusOK, body: `{"model":"gpt-test","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`}
		result, err := ExecuteWithRetry(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: transport}, Timeout: time.Second}, RetryOptions{})
		if err != nil || !result.Success || result.RetryAttemptCount != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("策略模式默认三次尝试", func(t *testing.T) {
		transport := &wlStubTransport{status: http.StatusOK, body: `{"model":"gpt-test","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`}
		result, err := ExecuteWithRetry(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: transport}, Timeout: time.Second}, RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }})
		if err != nil || !result.Success || result.RetryAttemptCount != 0 || result.RetryMaxAttempts != DefaultRetryAttempts {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("非法阶段预算立即失败", func(t *testing.T) {
		policy := testTimeoutPolicy()
		policy.FirstResponse = -1
		if _, err := ExecuteWithRetry(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example"}, RetryOptions{Policy: policy, MaxAttempts: 2}); err == nil || !strings.Contains(err.Error(), "timeout policy is invalid") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("重试后成功记录状态码", func(t *testing.T) {
		attempts := 0
		transport := &wlRetryOnceTransport{attempts: &attempts}
		result, err := ExecuteWithRetry(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: transport}, Timeout: time.Second}, RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }})
		if err != nil || !result.Success {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if result.RetryAttemptCount != 1 || len(result.AttemptStatusCodes) != 2 || result.AttemptStatusCodes[0] != http.StatusTooManyRequests {
			t.Fatalf("重试元数据=%+v", result)
		}
		if len(result.AttemptDetails) != 2 || result.AttemptDetails[1].HTTPStatus != http.StatusOK {
			t.Fatalf("attempt details=%+v", result.AttemptDetails)
		}
	})
	t.Run("延迟失败保留已尝试证据", func(t *testing.T) {
		transport := &wlStubTransport{status: 500, body: `{"error":"down"}`}
		result, err := ExecuteWithRetry(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: transport}, Timeout: time.Second}, RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return errors.New("delay stop") }})
		if err == nil || result.RetryAttemptCount != 0 || len(result.AttemptStatusCodes) != 1 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("已取消的上下文立即中断", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		transport := &wlStubTransport{status: 500, body: `{}`}
		_, err := ExecuteWithRetry(ctx, mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: transport}, Timeout: time.Second}, RetryOptions{Policy: testTimeoutPolicy()})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("已取消的上下文必须中断执行: err=%v", err)
		}
	})
	t.Run("200 失败信封不再重试", func(t *testing.T) {
		transport := &wlStubTransport{status: 200, body: `{"error":{"code":"model_not_found"}}`}
		result, err := ExecuteWithRetry(context.Background(), mustWlBasicRequest(t), Options{Endpoint: "https://upstream.example", Client: &http.Client{Transport: transport}, Timeout: time.Second}, RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }})
		if err != nil || result.RetryAttemptCount != 0 {
			t.Fatalf("HTTP 200 是确定性结果: result=%+v err=%v", result, err)
		}
	})
}

// wlRetryOnceTransport 第一次返回 429，之后返回成功响应。
type wlRetryOnceTransport struct {
	mu       sync.Mutex
	attempts *int
}

func (t *wlRetryOnceTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	*t.attempts++
	current := *t.attempts
	t.mu.Unlock()
	if current == 1 {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"rate limited"}`)), Request: request}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"model":"gpt-test","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`)), Request: request}, nil
}

func TestWlIsTerminalProbeFailureMatrix(t *testing.T) {
	tests := []struct {
		name   string
		result Result
		want   bool
	}{
		{"成功非终局", Result{Success: true}, false},
		{"200 语义失败非终局", Result{Success: false, HTTPStatus: 200}, false},
		{"未配置重试的 503 终局", Result{Success: false, HTTPStatus: 503}, true},
		{"重试预算未耗尽", Result{Success: false, HTTPStatus: 503, RetryAttemptCount: 0, RetryMaxAttempts: 3, AttemptStatusCodes: []int{503}}, false},
		{"重试预算耗尽", Result{Success: false, HTTPStatus: 503, RetryAttemptCount: 2, RetryMaxAttempts: 3, AttemptStatusCodes: []int{500, 502, 503}}, true},
		{"状态码数量优先于计数", Result{Success: false, HTTPStatus: 503, RetryAttemptCount: 0, RetryMaxAttempts: 2, AttemptStatusCodes: []int{500, 502, 503}}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isTerminalProbeFailure(test.result); got != test.want {
				t.Fatalf("got=%v want=%v", got, test.want)
			}
		})
	}
}

func TestWlIsModelUnavailableVariants(t *testing.T) {
	tests := []struct {
		name   string
		result Result
		model  string
		want   bool
	}{
		{"成功不判不可用", Result{Success: true}, "m", false},
		{"错误码 model_not_found", Result{JSON: map[string]any{"error": map[string]any{"code": "model_not_found"}}}, "m", true},
		{"中文模型不存在", Result{ErrorMessage: "模型不存在"}, "m", true},
		{"提及模型且 unsupported", Result{ErrorMessage: "gpt-x is not supported here"}, "gpt-x", true},
		{"无可用渠道但提及模型", Result{ErrorMessage: "no available channel"}, "channel", true},
		{"无关错误", Result{ErrorMessage: "connection refused"}, "m", false},
		{"嵌套数组信封", Result{JSON: map[string]any{"errors": []any{map[string]any{"message": "unsupported_model"}}}}, "m", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := IsModelUnavailable(test.result, test.model); got != test.want {
				t.Fatalf("got=%v want=%v", got, test.want)
			}
		})
	}
}

func TestWlMinIntMaxInt(t *testing.T) {
	if minInt(1, 2) != 1 || minInt(2, 1) != 1 || maxInt(1, 2) != 2 || maxInt(2, 1) != 2 {
		t.Fatal("minInt/maxInt 语义错误")
	}
}

func TestWlBuildBasicProtocolRejection(t *testing.T) {
	if _, err := BuildBasic("weird-protocol", "m", "p", false); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("未知协议必须拒绝: %v", err)
	}
	if _, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIChat, " ", "p", false); err == nil {
		t.Fatal("空模型必须拒绝")
	}
	if _, err := BuildBasicForEndpointMode(modelcheckprotocol.ProtocolOpenAIChat, "m", "p", modelcheckprotocol.EndpointModeResponsesJSON); err == nil {
		t.Fatal("端点模式与协议不匹配必须拒绝")
	}
	// Anthropic 不接受 temperature 调节；max_tokens 经统一预算下限钳位
	// （BUG-0308 扩展裁决：min-100 类中转拒绝更小值）。
	request, err := buildBasicWithTunings(modelcheckprotocol.ProtocolAnthropic, "m", "p", "", false, 5, 0.7)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(request.Body, &payload); err != nil {
		t.Fatalf("body 非法: %v", err)
	}
	if payload["max_tokens"] != float64(upstreamenvelope.DefaultProbeOutputTokens) {
		t.Fatalf("Anthropic max_tokens 应钳位到信封下限: %#v", payload)
	}
	if _, ok := payload["temperature"]; ok {
		t.Fatalf("Anthropic 不能携带 temperature: %#v", payload)
	}
	// Gemini 输出预算下限 128。
	request, err = buildBasicWithTunings(modelcheckprotocol.ProtocolGeminiNative, "m", "p", "", false, 1, 0.7)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if err := json.Unmarshal(request.Body, &payload); err != nil {
		t.Fatalf("body 非法: %v", err)
	}
	generation := payload["generationConfig"].(map[string]any)
	if generation["maxOutputTokens"] != float64(upstreamenvelope.DefaultProbeOutputTokens) {
		t.Fatalf("Gemini 预算下限 1024（BUG-0308 扩展裁决）: %#v", generation)
	}
	// Codex 归一化忽略 tuning 字段。
	request, err = buildBasicWithTunings(modelcheckprotocol.ProtocolOpenAIResponses, "m", "p", "", false, 1, 0.9)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if err := json.Unmarshal(request.Body, &payload); err != nil {
		t.Fatalf("body 非法: %v", err)
	}
	if payload["max_output_tokens"] != float64(upstreamenvelope.DefaultProbeOutputTokens) {
		t.Fatalf("Responses 预算下限 1024（BUG-0308 扩展裁决）: %#v", payload)
	}
}

func TestWlSummaryHelpers(t *testing.T) {
	if UnscopedKindForOwner("target.protocol_basic") != "protocol_basic" {
		t.Fatal("UnscopedKindForOwner 必须剥离前缀")
	}
	if unscopedKind("plain") != "plain" {
		t.Fatal("无前缀必须原样返回")
	}
	if !evidenceBool(map[string]any{"k": true}, "k") || evidenceBool(nil, "k") {
		t.Fatal("evidenceBool 判定错误")
	}
	if !auxiliaryScoringKind("responses_stream") || auxiliaryScoringKind("protocol_basic") || auxiliaryScoringKind("custom_quiz") {
		t.Fatal("计分辅助项判定错误（responses_stream 同权，核心门/题库不计入）")
	}
}
