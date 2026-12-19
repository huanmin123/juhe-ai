package modelcheckprobe

// visible_text_test.go 覆盖不可见输出语义修订（docs/functions/模型检测设计.md
// §1.2/§5.7）：Unicode 空白、控制字符与格式字符（Cf）不构成模型可见输出，
// 不得被 SSE 语义分类器当成首个语义结果，也不得作为有效作答复或摘录。协议
// 终态事件语义保持不变。

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

func TestHasVisibleTextInvisibleBoundaries(t *testing.T) {
	invisible := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"ascii spaces", " \t\r\n"},
		{"unicode spaces", "\u00a0\u2000\u3000"},
		{"control characters", "\x00\x1f\x7f"},
		{"zero width space", "\u200b"},
		{"zero width non-joiner/joiner", "\u200c\u200d"},
		{"word joiner", "\u2060"},
		{"byte order mark", "\ufeff"},
		{"soft hyphen", "\u00ad"},
		{"mixed invisible", " \u200b\u200c\u200d\u2060\ufeff\u00ad\n\t"},
	}
	for _, test := range invisible {
		t.Run(test.name, func(t *testing.T) {
			if hasVisibleText(test.value) {
				t.Fatalf("hasVisibleText(%q) = true, want false", test.value)
			}
			if nonEmptyString(test.value) {
				t.Fatalf("nonEmptyString(%q) = true, want false", test.value)
			}
		})
	}
	visible := []struct {
		name  string
		value string
	}{
		{"ascii letter", "A"},
		{"digit", "0"},
		{"punctuation", "!"},
		{"chinese text", "中"},
		{"emoji", "😀"},
		{"visible with invisible padding", " \u200bOK\t"},
	}
	for _, test := range visible {
		t.Run(test.name, func(t *testing.T) {
			if !hasVisibleText(test.value) {
				t.Fatalf("hasVisibleText(%q) = false, want true", test.value)
			}
			if !nonEmptyString(test.value) {
				t.Fatalf("nonEmptyString(%q) = false, want true", test.value)
			}
		})
	}
	if nonEmptyString(nil) || nonEmptyString(123) {
		t.Fatalf("nonEmptyString must only accept non-empty visible strings")
	}
}

func TestClassifySSEEventInvisibleDeltasAreNotSemantic(t *testing.T) {
	const invisible = `\u200b\u200c\u200d\u2060\ufeff\u00ad`
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		body     string
	}{
		{
			name:     "chat content",
			protocol: modelcheckprotocol.ProtocolOpenAIChat,
			body:     `data: {"choices":[{"delta":{"content":"` + invisible + `"}}]}` + "\n\n",
		},
		{
			name:     "chat reasoning content",
			protocol: modelcheckprotocol.ProtocolOpenAIChat,
			body:     `data: {"choices":[{"delta":{"reasoning_content":"` + invisible + `"}}]}` + "\n\n",
		},
		{
			name:     "chat refusal",
			protocol: modelcheckprotocol.ProtocolOpenAIChat,
			body:     `data: {"choices":[{"delta":{"refusal":"` + invisible + `"}}]}` + "\n\n",
		},
		{
			name:     "chat tool arguments",
			protocol: modelcheckprotocol.ProtocolOpenAIChat,
			body:     `data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"` + invisible + `"}}]}}]}` + "\n\n",
		},
		{
			name:     "responses output text",
			protocol: modelcheckprotocol.ProtocolOpenAIResponses,
			body:     `data: {"type":"response.output_text.delta","delta":"` + invisible + `"}` + "\n\n",
		},
		{
			name:     "responses reasoning summary",
			protocol: modelcheckprotocol.ProtocolOpenAIResponses,
			body:     `data: {"type":"response.reasoning_summary_text.delta","delta":"` + invisible + `"}` + "\n\n",
		},
		{
			name:     "responses function arguments",
			protocol: modelcheckprotocol.ProtocolOpenAIResponses,
			body:     `data: {"type":"response.function_call_arguments.delta","delta":"` + invisible + `"}` + "\n\n",
		},
		{
			name:     "anthropic text delta",
			protocol: modelcheckprotocol.ProtocolAnthropic,
			body:     `event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"` + invisible + `"}}` + "\n\n",
		},
		{
			name:     "anthropic thinking delta",
			protocol: modelcheckprotocol.ProtocolAnthropic,
			body:     `event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"` + invisible + `"}}` + "\n\n",
		},
		{
			name:     "anthropic input json delta",
			protocol: modelcheckprotocol.ProtocolAnthropic,
			body:     `event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"` + invisible + `"}}` + "\n\n",
		},
		{
			name:     "anthropic stop reason",
			protocol: modelcheckprotocol.ProtocolAnthropic,
			body:     `event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"` + invisible + `"}}` + "\n\n",
		},
		{
			name:     "gemini text part",
			protocol: modelcheckprotocol.ProtocolGeminiNative,
			body:     `data: {"candidates":[{"content":{"parts":[{"text":"` + invisible + `"}]}}]}` + "\n\n",
		},
		{
			name:     "gemini thought part",
			protocol: modelcheckprotocol.ProtocolGeminiNative,
			body:     `data: {"candidates":[{"content":{"parts":[{"text":"` + invisible + `","thought":true}]}}]}` + "\n\n",
		},
		{
			name:     "gemini finish reason",
			protocol: modelcheckprotocol.ProtocolGeminiNative,
			body:     `data: {"candidates":[{"finishReason":"` + invisible + `"}]}` + "\n\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			events := parseSSEResponseEvents([]byte(test.body))
			if len(events) != 1 {
				t.Fatalf("events=%+v", events)
			}
			semantic, terminal := classifySSEEvent(test.protocol, events[0])
			if semantic || terminal {
				t.Fatalf("invisible delta semantic/terminal=%v/%v, want false/false", semantic, terminal)
			}
		})
	}
}

func TestClassifySSEEventTerminalSemanticsPreserved(t *testing.T) {
	tests := []struct {
		name     string
		protocol modelcheckprotocol.Protocol
		body     string
	}{
		{"chat done", modelcheckprotocol.ProtocolOpenAIChat, "data: [DONE]\n\n"},
		{"chat finish_reason", modelcheckprotocol.ProtocolOpenAIChat, "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"},
		{"responses completed", modelcheckprotocol.ProtocolOpenAIResponses, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"},
		{"responses done", modelcheckprotocol.ProtocolOpenAIResponses, "data: {\"type\":\"response.done\"}\n\n"},
		{"anthropic message stop", modelcheckprotocol.ProtocolAnthropic, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
		{"gemini finish reason", modelcheckprotocol.ProtocolGeminiNative, "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			events := parseSSEResponseEvents([]byte(test.body))
			if len(events) != 1 {
				t.Fatalf("events=%+v", events)
			}
			semantic, terminal := classifySSEEvent(test.protocol, events[0])
			if !semantic || !terminal {
				t.Fatalf("terminal event semantic/terminal=%v/%v, want true/true", semantic, terminal)
			}
		})
	}
}

// 不可见 SSE 首包不得被当成“已收到首个语义输出”：停顿到 stream_idle 时
// 结果不终态，按共享首次语义预算重试，次轮可见文本成功。
func TestPolicyInvisibleFirstChunkStreamIdleIsRetryable(t *testing.T) {
	var calls atomic.Int32
	invisibleEvent := "data: {\"model\":\"gpt-test\",\"choices\":[{\"delta\":{\"content\":\"\\u200b\\u200c\\u200d\\u2060\\ufeff\\u00ad\"}}]}\n\n"
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return policyStreamResponse(request, http.StatusOK, &policyBlockingBody{ctx: request.Context(), prefix: invisibleEvent}), nil
		}
		return policyStreamResponse(request, http.StatusOK, &policyScriptBody{ctx: request.Context(), steps: []policyBodyStep{
			{data: policySemanticEvent},
			{data: policyDoneEvent},
		}}), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(500*time.Millisecond, 30*time.Millisecond, 500*time.Millisecond, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("invisible first chunk must be retried after pre-semantic stream_idle: calls=%d", calls.Load())
	}
	if !result.Success || result.Incomplete || !result.SemanticResultSeen || result.RetryAttemptCount != 1 {
		t.Fatalf("second attempt must succeed: %+v", result)
	}
	if len(result.AttemptDetails) != 2 {
		t.Fatalf("attempt details=%+v", result.AttemptDetails)
	}
	first := result.AttemptDetails[0]
	if first.TimeoutPhase != string(TimeoutPhaseStreamIdle) || first.SemanticResultSeen {
		t.Fatalf("first attempt must record retryable stream_idle without semantic result: %+v", first)
	}
	if second := result.AttemptDetails[1]; second.TimeoutPhase != "" || !second.SemanticResultSeen {
		t.Fatalf("second attempt details=%+v", second)
	}
}

// 对照护栏（AC-02）：可见首包之后的 stream_idle 仍是终态，不重试。
func TestPolicyVisibleFirstChunkStreamIdleRemainsTerminal(t *testing.T) {
	var calls atomic.Int32
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return policyStreamResponse(request, http.StatusOK, &policyBlockingBody{ctx: request.Context(), prefix: policySemanticEvent}), nil
	})
	result, err := ExecuteWithRetry(context.Background(), policyChatRequest(t, true), Options{Endpoint: "https://policy.example", Client: &http.Client{Transport: transport}, Stream: true}, policyForTest(500*time.Millisecond, 30*time.Millisecond, 500*time.Millisecond, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("visible semantic output followed by stream_idle must not retry: calls=%d", calls.Load())
	}
	if !result.Terminal || !result.Incomplete || !result.SemanticResultSeen || result.TimeoutPhase != string(TimeoutPhaseStreamIdle) || result.RetryAttemptCount != 0 {
		t.Fatalf("post-semantic stream_idle must stay terminal: %+v", result)
	}
	if result.ErrorMessage != "J3b probe timed out" {
		t.Fatalf("post-semantic timeout error=%q", result.ErrorMessage)
	}
}
