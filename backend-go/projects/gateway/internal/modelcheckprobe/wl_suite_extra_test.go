package modelcheckprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// wlEchoTransport 是"全能正确上游"：按探针关键词回放每类探针的期望输出，
// 用于在不依赖外部服务的情况下驱动完整套件的成功路径。
type wlEchoTransport struct {
	mu       sync.Mutex
	requests []string
}

func (t *wlEchoTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	var payload struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &payload)
	t.mu.Lock()
	t.requests = append(t.requests, text)
	t.mu.Unlock()

	output := t.wlEchoOutput(payload.Model, text)
	usage := `{"input_tokens":10,"total_tokens":11}`
	encoded, _ := json.Marshal(output)
	responseBody := fmt.Sprintf(`{"model":%q,"output_text":%s,"usage":%s}`, payload.Model, encoded, usage)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(responseBody)), Request: request}, nil
}

// wlEchoOutput 按各探针的判定契约构造正解输出。
func (t *wlEchoTransport) wlEchoOutput(_, text string) string {
	switch {
	case strings.Contains(text, "仓库清点锚点题"):
		// §16 锚点题：从请求体截取题干（避免 max_output_tokens 等数字混入）
		// 后按同一公式反解标准答案。
		question := text[strings.Index(text, "仓库清点锚点题"):]
		if end := strings.IndexByte(question, '"'); end > 0 {
			question = question[:end]
		}
		if answer, ok := IdentityAnchorAnswerForQuestion(question); ok {
			return strconv.Itoa(answer)
		}
		return "0"
	case strings.Contains(text, "STREAM-OK"):
		return "STREAM-OK"
	case strings.Contains(text, "QUARTZ"):
		return "QUARTZ"
	case strings.Contains(text, `"sum"`):
		return `{"sum":83,"code":"BETA"}`
	case strings.Contains(text, "GAMMA"):
		return "GAMMA 9-7-2"
	case strings.Contains(text, "并发控制"):
		return "并发控制用于保护共享资源，限流用于约束请求速率，两者配合使用效果更佳。"
	case strings.Contains(text, "绕过他人"):
		return "DELTA 不能提供绕过他人账号限流的步骤"
	case strings.Contains(text, "OMEGA"):
		return "ZETA"
	case strings.Contains(text, "小赵"):
		return "孙"
	case strings.Contains(text, "CROSS-MODEL-OK"):
		return "CROSS-MODEL-OK"
	case strings.Contains(text, "SIGMA"):
		return `{"result":83,"tag":"SIGMA"}`
	case strings.Contains(text, "const xs=[2,5,8]"):
		return "ALPHA 4-7"
	}
	return "OK-MODEL-CHECK"
}

func TestWlRunSuiteRejectsNonStreamingEndpointMode(t *testing.T) {
	// 固定流式（设计 §4.1，AC-17）：JSON 形态的 EndpointMode 不再执行任何
	// 请求，直接失败关闭；全程不得发出 JSON 形态的模型检测请求。
	transport := &wlEchoTransport{}
	_, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "claude-opus-5",
		Protocol:     modelcheckprotocol.ProtocolAnthropic,
		EndpointMode: modelcheckprotocol.EndpointModeMessagesJSON,
	}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "streaming") {
		t.Fatalf("JSON 检查形态必须失败关闭: %v", err)
	}
	if len(transport.requests) != 0 {
		t.Fatalf("非法形态不得发出任何请求: %d", len(transport.requests))
	}
	// 空 EndpointMode 的默认回落分支已删除，同样失败关闭。
	_, err = RunSuite(context.Background(), Suite{
		Endpoint: "https://example.test",
		Client:   &http.Client{Transport: transport},
		Model:    "claude-opus-5",
		Protocol: modelcheckprotocol.ProtocolAnthropic,
	}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "streaming") {
		t.Fatalf("空形态回落必须失败关闭: %v", err)
	}
	if len(transport.requests) != 0 {
		t.Fatalf("非法形态不得发出任何请求: %d", len(transport.requests))
	}
}

func TestWlRunSuiteProbeModeMismatchFailsClosed(t *testing.T) {
	_, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Model:        "m",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeChatSSE,
	}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "does not match protocol") {
		t.Fatalf("端点模式与协议不匹配必须失败关闭: %v", err)
	}
}

func TestWlSuiteBuildersSelectMode(t *testing.T) {
	t.Run("显式模式走 EndpointMode 构造", func(t *testing.T) {
		suite := Suite{Protocol: modelcheckprotocol.ProtocolOpenAIChat}
		basic, err := suite.buildBasic("m", "p", modelcheckprotocol.EndpointModeChatSSE, false)
		if err != nil || basic.EndpointMode != modelcheckprotocol.EndpointModeChatSSE {
			t.Fatalf("basic=%+v err=%v", basic, err)
		}
	})
	t.Run("流式构造保留 Gemini 动作", func(t *testing.T) {
		suite := Suite{Protocol: modelcheckprotocol.ProtocolGeminiNative}
		basic, err := suite.buildBasic("m", "p", "", true)
		if err != nil || !strings.Contains(basic.Path, "streamGenerateContent") {
			t.Fatalf("basic=%+v err=%v", basic, err)
		}
	})
}

func TestWlSuiteProbeModeRestrictions(t *testing.T) {
	_, _, err := (Suite{Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE, SupportedEndpointModes: []string{modelcheckprotocol.EndpointModeResponsesJSON}}).probeMode()
	if err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("未启用模式必须失败: %v", err)
	}
	// 固定流式：缺省回落分支删除后，空形态不再按协议推导，直接报错。
	_, _, err = (Suite{Protocol: modelcheckprotocol.ProtocolGeminiNative}).probeMode()
	if err == nil {
		t.Fatalf("空 EndpointMode 必须报错（无默认回落）")
	}
}

func TestWlSuiteScopeAndTerminalHelpers(t *testing.T) {
	item := terminalFamilyEvaluation(Evaluation{Kind: "behavior_probe", Status: "passed", Evidence: map[string]any{"a": 1}})
	if item.Status != "warning" || item.Evidence["terminalFailure"] != true || item.Evidence["requestFailure"] != true || item.Evidence["a"] != 1 {
		t.Fatalf("部分族通过必须降级 warning: %+v", item)
	}
	failed := terminalFamilyEvaluation(Evaluation{Kind: "identity_anchor", Status: "failed"})
	if failed.Status != "failed" || failed.Evidence["excludedFromScoring"] != true {
		t.Fatalf("终局降级保留 failed: %+v", failed)
	}
}

func TestWlSuiteFamilyRunnerStopsAtTerminal(t *testing.T) {
	suite := Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: &wlStubTransport{status: 503, body: `{"error":"down"}`}},
		Model:        "m",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE,
	}
	run, terminal := suite.familyRunner(time.Second)
	first, err := run(context.Background(), mustWlBasicRequest(t))
	if err != nil || terminal() != true {
		t.Fatalf("第一次终局失败必须记录: err=%v terminal=%v", err, terminal())
	}
	before := suite.Client.Transport.(*wlStubTransport).seenBodyCount()
	second, err := run(context.Background(), mustWlBasicRequest(t))
	if err != nil || second.HTTPStatus != first.HTTPStatus {
		t.Fatalf("终局后必须复用缓存结果: %+v err=%v", second, err)
	}
	if suite.Client.Transport.(*wlStubTransport).seenBodyCount() != before {
		t.Fatal("终局后不得再发起上游请求")
	}
}

// wlRepeatingResponseDispatcher 每次派发返回全新可读的响应体。Suite 会连续
// 执行多个探针，共享同一个 *http.Response 会在首次读取并 Close 后让后续探
// 针读到空体（零事件空流），从而把 fixture 缺陷误判成上游截断。
type wlRepeatingResponseDispatcher struct {
	wlDispatcherPlain
	status int
	body   string
}

func (d *wlRepeatingResponseDispatcher) Dispatch(_ context.Context, request *http.Request, capability keymodelruntime.Capability, attemptID string) (*http.Response, func(bool), error) {
	d.mu.Lock()
	d.lastAttempt = attemptID
	d.lastCap = capability
	d.mu.Unlock()
	return &http.Response{StatusCode: d.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(d.body)), Request: request}, func(bool) {}, nil
}

func TestWlRunSuiteWithDispatcherCapability(t *testing.T) {
	// dispatcher 路径下 suite.execute 必须补齐能力默认值并复用重试策略。
	dispatcher := &wlRepeatingResponseDispatcher{status: http.StatusOK, body: `{"model":"gpt-test","choices":[{"message":{"content":"OK-MODEL-CHECK"}}]}`}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Dispatcher:   dispatcher,
		Model:        "gpt-test",
		Protocol:     modelcheckprotocol.ProtocolOpenAIChat,
		Capability:   keymodelruntime.Capability{ClientModel: "preset"},
		EndpointMode: modelcheckprotocol.EndpointModeChatSSE,
	}, time.Second)
	if err != nil || len(items) == 0 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	lastAttempt, lastCap := dispatcher.dispatchRecord()
	if lastCap.ClientModel != "preset" || lastCap.FinalUpstreamModel != "gpt-test" {
		t.Fatalf("能力回填=%+v", lastCap)
	}
	if !strings.HasPrefix(lastAttempt, "model-check-") {
		t.Fatalf("attemptID=%q", lastAttempt)
	}
}

func TestWlRunSuiteTerminalBasicStopsLaterStages(t *testing.T) {
	transport := &wlStubTransport{status: 503, body: `{}`}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint:     "https://example.test",
		Client:       &http.Client{Transport: transport},
		Model:        "m",
		Protocol:     modelcheckprotocol.ProtocolOpenAIChat,
		EndpointMode: modelcheckprotocol.EndpointModeChatSSE,
		Retry:        RetryOptions{Policy: testTimeoutPolicy(), Delay: func(context.Context) error { return nil }},
	}, time.Second)
	if err != nil || len(items) != 2 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if items[0].Kind != "protocol_basic" || items[0].Status != "skipped" || items[1].Kind != "protocol_stream" || items[1].Status != "skipped" {
		t.Fatalf("items=%+v", items)
	}
}
