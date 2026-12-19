package modelcheckprobe

// timeout_policy_test.go 覆盖统一阶段预算的定向验收（docs/functions/
// 模型检测设计.md §1.2）：首响应只认 200 响应体字节、非 200 体不启动 idle、
// keepalive 语义、终态事件提前停止读取、首次语义到点即终态、非流式共享总预算、
// 预算不重置、语义后读失败与干净 EOF 的区分。所有路径用脚本化响应体驱动，
// 断言只依赖阶段结果与 attempt 证据，不访问真实上游。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

const (
	policySemanticEvent  = "data: {\"model\":\"gpt-test\",\"choices\":[{\"delta\":{\"content\":\"OK-MODEL-CHECK\"}}]}\n\n"
	policyDoneEvent      = "data: [DONE]\n\n"
	policyKeepalive      = ": keepalive\n\n"
	policyAnthropicText  = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"OK-MODEL-CHECK\"}}\n\n"
	policyAnthropicDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"
	policyAnthropicStop  = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
)

type policyBodyStep struct {
	delay time.Duration
	data  string
	err   error
}

// policyScriptBody emits preset steps and honors request cancellation while
// sleeping so a phase timeout never leaves a test goroutine blocked.
type policyScriptBody struct {
	ctx   context.Context
	steps []policyBodyStep
	index int
}

func (b *policyScriptBody) Read(p []byte) (int, error) {
	if b.index >= len(b.steps) {
		return 0, io.EOF
	}
	step := b.steps[b.index]
	b.index++
	if step.delay > 0 {
		timer := time.NewTimer(step.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	if step.err != nil {
		return 0, step.err
	}
	return copy(p, step.data), nil
}

func (b *policyScriptBody) Close() error { return nil }

// policyBlockingBody emits prefix once and then blocks until the request is
// canceled, simulating an upstream that keeps the connection open forever.
type policyBlockingBody struct {
	ctx    context.Context
	prefix string
	sent   bool
}

func (b *policyBlockingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, b.prefix), nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *policyBlockingBody) Close() error { return nil }

func policyStreamResponse(request *http.Request, status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: body, Request: request}
}

func policyChatRequest(t *testing.T, stream bool) Request {
	t.Helper()
	request, err := BuildBasic(modelcheckprotocol.ProtocolOpenAIChat, "gpt-test", "Reply with exactly: OK-MODEL-CHECK", stream)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func policyAnthropicRequest(t *testing.T) Request {
	t.Helper()
	request, err := BuildBasic(modelcheckprotocol.ProtocolAnthropic, "claude-test", "Reply with exactly: OK-MODEL-CHECK", true)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func policyForTest(firstResponse, streamIdle, firstSemantic, nonStream time.Duration) RetryOptions {
	return RetryOptions{
		Policy: TimeoutPolicy{FirstResponse: firstResponse, StreamIdle: streamIdle, FirstSemantic: firstSemantic, NonStream: nonStream},
		Delay:  func(context.Context) error { return nil },
	}
}

func TestPolicyFirstResponseRequires200BodyByte(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{{delay: 80 * time.Millisecond, data: policySemanticEvent}}}
		return policyStreamResponse(request, http.StatusOK, body), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(20*time.Millisecond, time.Second, time.Second, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Terminal || !result.Incomplete || result.TimeoutPhase != string(TimeoutPhaseFirstResponse) || result.FirstByteSeen {
		t.Fatalf("result=%+v, want first_response terminal before any body byte", result)
	}
	if result.ErrorMessage != "J3b probe timed out" || result.RetryAttemptCount != 0 || len(result.AttemptDetails) != 1 {
		t.Fatalf("timeout evidence=%+v", result)
	}
}

func TestPolicyNon200BodyDoesNotStartIdle(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{
			{data: "upstream error one"},
			{delay: 25 * time.Millisecond, data: "upstream error two"},
		}}
		return policyStreamResponse(request, http.StatusServiceUnavailable, body), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, RetryOptions{
		Policy:      TimeoutPolicy{FirstResponse: 500 * time.Millisecond, StreamIdle: 5 * time.Millisecond, FirstSemantic: time.Second, NonStream: time.Second},
		MaxAttempts: 1,
		Delay:       func(context.Context) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.HTTPStatus != http.StatusServiceUnavailable || result.TimeoutPhase != "" || strings.Contains(result.ErrorMessage, "timed out") {
		t.Fatalf("non-200 body must not start idle: %+v", result)
	}
}

func TestPolicyKeepaliveResetsIdleBeforeSemantic(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{
			{data: policyKeepalive},
			{delay: 15 * time.Millisecond, data: policyKeepalive},
			{delay: 15 * time.Millisecond, data: policyKeepalive},
			{delay: 15 * time.Millisecond, data: policySemanticEvent},
			{data: policyDoneEvent},
		}}
		return policyStreamResponse(request, http.StatusOK, body), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, 40*time.Millisecond, 2*time.Second, 2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success || !result.SemanticResultSeen || result.TimeoutPhase != "" || result.Incomplete {
		t.Fatalf("pre-semantic keepalives must keep the stream alive: %+v", result)
	}
}

func TestPolicyKeepaliveAfterSemanticDoesNotResetIdle(t *testing.T) {
	steps := []policyBodyStep{{data: policySemanticEvent}}
	for i := 0; i < 10; i++ {
		steps = append(steps, policyBodyStep{delay: 15 * time.Millisecond, data: policyKeepalive})
	}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return policyStreamResponse(request, http.StatusOK, &policyScriptBody{ctx: request.Context(), steps: steps}), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, 40*time.Millisecond, 2*time.Second, 2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if result.TimeoutPhase != string(TimeoutPhaseStreamIdle) || !result.Terminal || !result.SemanticResultSeen {
		t.Fatalf("post-semantic keepalive must not reset idle: %+v", result)
	}
	if result.RetryAttemptCount != 0 || len(result.AttemptDetails) != 1 {
		t.Fatalf("post-semantic idle must not retry: %+v", result)
	}
}

func TestPolicyTerminalEventStopsReadingWithoutEOF(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return policyStreamResponse(request, http.StatusOK, &policyBlockingBody{ctx: request.Context(), prefix: policySemanticEvent + policyDoneEvent}), nil
	})
	started := time.Now()
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, time.Second, time.Second, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("terminal event must stop reading immediately, elapsed=%s", elapsed)
	}
	if !result.Success || result.Incomplete {
		t.Fatalf("terminal event must produce a complete response: %+v", result)
	}
}

func TestPolicyAnthropicMessageDeltaWaitsForMessageStop(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{
			{data: policyAnthropicText},
			{data: policyAnthropicDelta},
			{data: policyAnthropicStop},
		}}
		return policyStreamResponse(request, http.StatusOK, body), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyAnthropicRequest(t), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, time.Second, time.Second, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success || result.Incomplete || result.ErrorMessage != "" {
		t.Fatalf("message_delta must not end the stream before message_stop: %+v", result)
	}
	if !result.SemanticResultSeen {
		t.Fatalf("anthropic text delta must count as a semantic result: %+v", result)
	}
}

func TestPolicyFirstSemanticBudgetIsTerminal(t *testing.T) {
	steps := make([]policyBodyStep, 0, 20)
	for i := 0; i < 20; i++ {
		steps = append(steps, policyBodyStep{delay: 10 * time.Millisecond, data: policyKeepalive})
	}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return policyStreamResponse(request, http.StatusOK, &policyScriptBody{ctx: request.Context(), steps: steps}), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, 200*time.Millisecond, 60*time.Millisecond, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if result.TimeoutPhase != string(TimeoutPhaseFirstSemantic) || !result.Terminal || result.SemanticResultSeen {
		t.Fatalf("first semantic timeout must be terminal: %+v", result)
	}
	if result.RetryAttemptCount != 0 || len(result.AttemptDetails) != 1 {
		t.Fatalf("first semantic timeout must not retry: %+v", result)
	}
}

func TestPolicyNonStreamObserverStopsTimer(t *testing.T) {
	budget, err := NewTimeoutBudget(testTimeoutPolicy(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	observer := newAttemptObserver(budget, false, modelcheckprotocol.ProtocolOpenAIResponses, nil)
	timer := observer.nonStream
	observer.stop()
	if timer == nil || timer.Stop() {
		t.Fatal("non-stream attempt did not retain and stop its budget timer")
	}
}

func TestPolicyNonStreamBudgetIsSharedAcrossAttempts(t *testing.T) {
	var calls atomic.Int32
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			select {
			case <-time.After(60 * time.Millisecond):
			case <-request.Context().Done():
				return nil, request.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"down"}`)), Request: request}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{{delay: time.Second}}}, Request: request}, nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, false), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}}, policyForTest(time.Second, 100*time.Millisecond, time.Second, 80*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || result.TimeoutPhase != string(TimeoutPhaseNonStream) || !result.Terminal {
		t.Fatalf("result=%+v calls=%d, want second attempt bounded by remaining non-stream budget", result, calls.Load())
	}
	if len(result.AttemptDetails) != 2 || result.AttemptDetails[1].Duration > 60*time.Millisecond {
		t.Fatalf("second attempt must use the shared remaining budget: %+v", result.AttemptDetails)
	}
}

func TestPolicyFirstResponseByteThenDisconnectUsesSemanticBudget(t *testing.T) {
	var calls atomic.Int32
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			// Deliver the first 200 body byte near the end of the first-response
			// window, then fail. The retry must inherit only 50ms of first-response
			// budget; if the second attempt restarted that timer it would abort
			// before the semantic event at 80ms.
			body := &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{
				{delay: 150 * time.Millisecond, data: policyKeepalive},
				{err: errors.New("policy test read failure")},
			}}
			return policyStreamResponse(request, http.StatusOK, body), nil
		}
		body := &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{
			{data: policyKeepalive},
			{delay: 80 * time.Millisecond, data: policySemanticEvent},
			{data: policyDoneEvent},
		}}
		return policyStreamResponse(request, http.StatusOK, body), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(200*time.Millisecond, 300*time.Millisecond, time.Second, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || !result.Success || !result.FirstByteSeen {
		t.Fatalf("second attempt must only obey the first-semantic budget: result=%+v calls=%d", result, calls.Load())
	}
	if result.RetryAttemptCount != 1 {
		t.Fatalf("retry evidence=%+v", result)
	}
}

func TestPolicyRetryWaitDoesNotExceedRemainingBudget(t *testing.T) {
	var calls atomic.Int32
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		select {
		case <-time.After(45 * time.Millisecond):
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`)), Request: request}, nil
	})
	started := time.Now()
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, false), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}}, RetryOptions{Policy: TimeoutPolicy{FirstResponse: time.Second, StreamIdle: 100 * time.Millisecond, FirstSemantic: time.Second, NonStream: 50 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("retry must not wait when the remaining budget is smaller: %s", elapsed)
	}
	if calls.Load() != 1 || !result.Terminal || result.RetryAttemptCount != 0 {
		t.Fatalf("result=%+v calls=%d, want terminal without a third HTTP call", result, calls.Load())
	}
}

type policyReadError struct{}

func (policyReadError) Read([]byte) (int, error) {
	return 0, errors.New("policy synthetic read failure")
}

func TestPolicySemanticAfterCleanEOFVersusReadError(t *testing.T) {
	t.Run("clean EOF without terminal event", func(t *testing.T) {
		transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return policyStreamResponse(request, http.StatusOK, io.NopCloser(strings.NewReader(policySemanticEvent))), nil
		})
		result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, time.Second, time.Second, time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if !result.Terminal || !result.SemanticResultSeen || result.ErrorMessage != "J3b probe upstream stream ended without terminal event" || result.RetryAttemptCount != 0 {
			t.Fatalf("clean EOF after semantic result must be terminal: %+v", result)
		}
	})
	t.Run("transfer error after semantic", func(t *testing.T) {
		transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
			body := io.NopCloser(io.MultiReader(strings.NewReader(policySemanticEvent), policyReadError{}))
			return policyStreamResponse(request, http.StatusOK, body), nil
		})
		result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(time.Second, time.Second, time.Second, time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if !result.Terminal || !result.SemanticResultSeen || result.ErrorMessage != "J3b upstream response read failed" || result.RetryAttemptCount != 0 {
			t.Fatalf("read error after semantic result must be terminal: %+v", result)
		}
	})
}

func TestPolicySemanticScanIgnoresUnclosedTail(t *testing.T) {
	var scan semanticScan
	unclosed := []byte(strings.TrimSuffix(policySemanticEvent, "\n\n"))
	if semantic, _ := scan.scan(modelcheckprotocol.ProtocolOpenAIChat, unclosed); semantic {
		t.Fatal("unclosed SSE tail must not count as a semantic result")
	}
	if semantic, _ := scan.scan(modelcheckprotocol.ProtocolOpenAIChat, append(unclosed, '\n', '\n')); !semantic {
		t.Fatal("closed SSE event must count as a semantic result")
	}
}

func TestPolicySemanticClassifierProtocols(t *testing.T) {
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		body     string
		semantic bool
		terminal bool
	}{
		{name: "chat keepalive", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: ": keepalive\n\n", semantic: false, terminal: false},
		{name: "chat done", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: "data: [DONE]\n\n", semantic: true, terminal: true},
		{name: "chat role only", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", semantic: false, terminal: false},
		{name: "chat reasoning", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"r\"}}]}\n\n", semantic: true, terminal: false},
		{name: "chat refusal", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: "data: {\"choices\":[{\"delta\":{\"refusal\":\"no\"}}]}\n\n", semantic: true, terminal: false},
		{name: "chat tool arguments", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"{}\"}}]}}]}\n\n", semantic: true, terminal: false},
		{name: "chat finish reason", protocol: modelcheckprotocol.ProtocolOpenAIChat, body: "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n", semantic: true, terminal: true},
		{name: "responses created", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.created\"}\n\n", semantic: false, terminal: false},
		{name: "responses text", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n", semantic: true, terminal: false},
		{name: "responses reasoning summary", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"r\"}\n\n", semantic: true, terminal: false},
		{name: "responses reasoning text", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"r\"}\n\n", semantic: true, terminal: false},
		{name: "responses function arguments", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"{}\"}\n\n", semantic: true, terminal: false},
		{name: "responses function item", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\"}}\n\n", semantic: true, terminal: false},
		{name: "responses message item", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"message\"}}\n\n", semantic: false, terminal: false},
		{name: "responses done", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.done\"}\n\n", semantic: true, terminal: true},
		{name: "responses nested completed", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.in_progress\",\"response\":{\"status\":\"completed\"}}\n\n", semantic: true, terminal: true},
		{name: "responses completed", protocol: modelcheckprotocol.ProtocolOpenAIResponses, body: "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n", semantic: true, terminal: true},
		{name: "anthropic text", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"x\"}}\n\n", semantic: true, terminal: false},
		{name: "anthropic empty text", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"\"}}\n\n", semantic: false, terminal: false},
		{name: "anthropic thinking", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"t\"}}\n\n", semantic: true, terminal: false},
		{name: "anthropic input json", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\"}}\n\n", semantic: true, terminal: false},
		{name: "anthropic tool block", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"tool_use\"}}\n\n", semantic: true, terminal: false},
		{name: "anthropic text block", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\"}}\n\n", semantic: false, terminal: false},
		{name: "anthropic stop reason", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n", semantic: true, terminal: false},
		{name: "anthropic stop", protocol: modelcheckprotocol.ProtocolAnthropic, body: "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", semantic: true, terminal: true},
		{name: "gemini text", protocol: modelcheckprotocol.ProtocolGeminiNative, body: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"x\"}]}}]}\n\n", semantic: true, terminal: false},
		{name: "gemini empty text", protocol: modelcheckprotocol.ProtocolGeminiNative, body: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"\"}]}}]}\n\n", semantic: false, terminal: false},
		{name: "gemini function call", protocol: modelcheckprotocol.ProtocolGeminiNative, body: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"f\"}}]}}]}\n\n", semantic: true, terminal: false},
		{name: "gemini thought", protocol: modelcheckprotocol.ProtocolGeminiNative, body: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"t\",\"thought\":true}]}}]}\n\n", semantic: true, terminal: false},
		{name: "gemini finish", protocol: modelcheckprotocol.ProtocolGeminiNative, body: "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n", semantic: true, terminal: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			events := parseSSEResponseEvents([]byte(test.body))
			if len(events) == 0 {
				if test.semantic || test.terminal {
					t.Fatalf("body produced no events but expects semantic=%v terminal=%v", test.semantic, test.terminal)
				}
				return
			}
			if len(events) != 1 {
				t.Fatalf("events=%+v", events)
			}
			semantic, terminal := classifySSEEvent(test.protocol, events[0])
			if semantic != test.semantic || terminal != test.terminal {
				t.Fatalf("semantic/terminal=%v/%v, want %v/%v", semantic, terminal, test.semantic, test.terminal)
			}
		})
	}
}
