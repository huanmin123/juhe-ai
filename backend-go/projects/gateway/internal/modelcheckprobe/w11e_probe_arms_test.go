package modelcheckprobe

// w11e modelcheckprobe 错误臂：核心探测终止短路、纯函数分支（错误消息提取、
// 重试证据）。2026-12-17 通用化改造后 token/长上下文/structured/tool 家族与
// protocolScopedSkip 已删除；2026-12-18 综合计分改造后分布相似度 helper 与
// usage 证据项退役，相关臂测试随之收窄。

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
	// 基础探测非 200 → 核心门两项各自请求失败留证，阶段 2/3 不派发。
	terminal := &w11eStaticTransport{status: http.StatusBadGateway, body: `{"error":{"message":"upstream unavailable"}}`}
	items, err := RunSuite(context.Background(), Suite{
		Endpoint: "https://w11e.invalid", Client: &http.Client{Transport: terminal},
		Model: "gpt-5.6-sol", Protocol: modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE,
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("终止短路条目数=%d items=%+v", len(items), items)
	}
	statuses := map[string]string{}
	for _, item := range items {
		statuses[unscopedKind(item.Kind)] = item.Status
		if unscopedKind(item.Kind) == "usage_shape" {
			t.Fatalf("usage_shape 已退役不得产出: %+v", items)
		}
	}
	if statuses["protocol_basic"] != "skipped" || statuses["responses_stream"] != "skipped" {
		t.Fatalf("statuses=%v", statuses)
	}
	// 通用化契约：任何协议都不再产出 token/长上下文/structured/tool 家族。
	skip := &w11eStaticTransport{status: http.StatusOK, body: `{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`}
	items, err = RunSuite(context.Background(), Suite{
		Endpoint: "https://w11e.invalid", Client: &http.Client{Transport: skip},
		Model: "deepseek-v4-flash", Protocol: modelcheckprotocol.ProtocolOpenAIChat,
		EndpointMode: modelcheckprotocol.EndpointModeChatSSE,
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
