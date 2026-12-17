package modelcheckprobe

// w11e modelcheckprobe 错误臂：核心探测终止短路、纯函数分支（错误消息提取、
// 分布相似度、重试证据）。2026-12-17 通用化改造后 token/长上下文/structured/
// tool 家族与 protocolScopedSkip 已删除，相关臂测试随之收窄。

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// w11eStaticTransport 返回固定状态码与响应体。
type w11eStaticTransport struct {
	status int
	body   string
}

func (t *w11eStaticTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: t.status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(t.body)), Request: request}, nil
}

func TestW11ERunSuiteTerminalShortCircuits(t *testing.T) {
	// 基础探测非 200 → 核心族终止并保留失败证据。
	terminal := &w11eStaticTransport{status: http.StatusBadGateway, body: `{"error":{"message":"upstream unavailable"}}`}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint: "https://w11e.invalid", Client: &http.Client{Transport: terminal},
		Model: "gpt-5.6-sol", Profile: "quick", Protocol: modelcheckprotocol.ProtocolOpenAIResponses,
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 || len(items) > 3 {
		t.Fatalf("终止短路条目数=%d items=%+v", len(items), items)
	}
	var usage Evaluation
	for _, item := range items {
		if item.Kind == "usage_shape" {
			usage = item
		}
	}
	if usage.Kind == "" {
		t.Fatalf("终止短路必须包含 usage 证据: %+v", items)
	}
	// 通用化契约：任何协议都不再产出 token/长上下文/structured/tool 家族。
	skip := &w11eStaticTransport{status: http.StatusOK, body: `{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`}
	items, err = RunSuite(context.Background(), Suite{
		Endpoint: "https://w11e.invalid", Client: &http.Client{Transport: skip},
		Model: "deepseek-v4-flash", Profile: "quick", Protocol: modelcheckprotocol.ProtocolOpenAIChat,
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		switch item.Kind {
		case "token_integrity", "long_context", "structured_output", "tool_calling":
			t.Fatalf("已删除家族不得再产出: %+v", items)
		}
	}
}

func TestW11EErrorValueMessageArms(t *testing.T) {
	if got := errorValueMessage("direct"); got != "direct" {
		t.Fatalf("直连消息=%q", got)
	}
	if got := errorValueMessage(map[string]any{"message": "nested"}); got != "nested" {
		t.Fatalf("嵌套消息=%q", got)
	}
	if got := errorValueMessage(map[string]any{"code": "E1"}); got != "E1" {
		t.Fatalf("code 回退=%q", got)
	}
	if got := errorValueMessage(map[string]any{"type": "T"}); got != "T" {
		t.Fatalf("type 回退=%q", got)
	}
	if got := errorValueMessage(map[string]any{"status": "503"}); got != "503" {
		t.Fatalf("status 回退=%q", got)
	}
	if got := errorValueMessage(42); got != "" {
		t.Fatalf("未知形态=%q", got)
	}
	if got := errorValueMessage(map[string]any{}); got != "" {
		t.Fatalf("空 map=%q", got)
	}
	if !isFailureEvent("response.failed") || !isFailureEvent("response.incomplete") || !isFailureEvent("error") || isFailureEvent("response.completed") {
		t.Fatal("失败事件判定错误")
	}
}

func TestW11EDistributionHelperArms(t *testing.T) {
	cases := []struct {
		usage map[string]any
		want  float64
	}{
		{map[string]any{"total_tokens": 12.0}, 12},
		{map[string]any{"totalTokens": 14.0}, 14},
		{map[string]any{"totalTokenCount": 16.0}, 16},
		{map[string]any{"input_tokens": 3.0, "output_tokens": 4.0}, 7},
		{map[string]any{"prompt_tokens": 5.0, "completion_tokens": 6.0}, 11},
		{map[string]any{"promptTokenCount": 7.0, "candidatesTokenCount": 8.0}, 15},
	}
	for _, tc := range cases {
		got, ok := distributionTotalTokens(tc.usage)
		if !ok || got != tc.want {
			t.Fatalf("usage=%v got=%v want=%v ok=%t", tc.usage, got, tc.want, ok)
		}
	}
	if _, ok := distributionTotalTokens(map[string]any{}); ok {
		t.Fatal("空 usage 不得产出 token 数")
	}
	if similarity := distributionTextSimilarity("", "text"); similarity != 0 {
		t.Fatalf("空文本相似度=%v", similarity)
	}
	if similarity := distributionTextSimilarity("same text", "same text"); similarity != 1 {
		t.Fatalf("相同文本相似度=%v", similarity)
	}
	if similarity := distributionTextSimilarity("alpha beta", "gamma delta"); similarity <= 0 || similarity >= 1 {
		t.Fatalf("弱交集相似度=%v", similarity)
	}
	if similarity := distributionTextSimilarity("alpha beta", "beta gamma"); similarity <= 0 || similarity >= 1 {
		t.Fatalf("部分交集相似度=%v", similarity)
	}
}

func TestW11ERetryAndEvidenceArms(t *testing.T) {
	item := withRetryEvidence(Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{}}, Result{HTTPStatus: 500})
	if _, exists := item.Evidence["retryAttemptCount"]; exists {
		t.Fatal("无重试不得附加证据")
	}
	withRetries := withRetryEvidence(Evaluation{Kind: "behavior_probe", Status: "failed", Evidence: map[string]any{}}, Result{
		HTTPStatus: 500, RetryAttemptCount: 2, RetryMaxAttempts: 3, AttemptStatusCodes: []int{500, 502, 503},
		RetryWaitDurations: []time.Duration{time.Second, 2 * time.Second}, AttemptDetails: []AttemptDetail{{HTTPStatus: 500}},
	})
	if withRetries.Evidence["retryAttemptCount"] != 2 || withRetries.Evidence["retryMaxAttempts"] != 3 {
		t.Fatalf("重试证据=%+v", withRetries.Evidence)
	}
	// A single phase-budget timeout must still expose the attempt detail even
	// though no retry happened; an ordinary single-attempt quality result keeps
	// the historical no-attempts shape so the UI keeps rendering its evidence.
	withTimeout := withRetryEvidence(Evaluation{Kind: "behavior_probe", Status: "skipped", Evidence: map[string]any{}}, Result{
		HTTPStatus: 200, Incomplete: true, TimeoutPhase: string(TimeoutPhaseFirstSemantic),
		SemanticResultSeen: false, AttemptDetails: []AttemptDetail{{HTTPStatus: 200, TimeoutPhase: string(TimeoutPhaseFirstSemantic)}},
	})
	if attempts, ok := withTimeout.Evidence["attempts"].([]map[string]any); !ok || len(attempts) != 1 {
		t.Fatalf("单次阶段预算超时必须保留 attempts: %v", withTimeout.Evidence["attempts"])
	}
	if _, exists := withTimeout.Evidence["retryAttemptCount"]; !exists {
		t.Fatal("单次阶段预算超时必须保留 retryAttemptCount=0 字段")
	}
	waits, ok := withRetries.Evidence["retryWaitMilliseconds"].([]int64)
	if !ok || len(waits) != 2 || waits[0] != 1000 {
		t.Fatalf("等待毫秒=%v", withRetries.Evidence["retryWaitMilliseconds"])
	}
	for i := 0; i < 32; i++ {
		if wait := randomRetryWait(); wait < retryWaitMin || wait > retryWaitMax {
			t.Fatalf("retry wait %v outside [%v,%v]", wait, retryWaitMin, retryWaitMax)
		}
	}
}
