package main

// chain_v1 编排修复（常驻审查第二轮）的回归测试：
//
//   - V1：stream 请求遇非 2xx + text/event-stream 上游必须走 non-stream 处理
//     （routes.ts:1550 shouldHandleAsStream = upstreamResponse.ok && ...），
//     上游错误体不被替换成 gateway 事件。
//   - V2：多分组 key 首分组 dispatch 耗尽后 switchToFallbackGroup 接线
//     （routes.ts:570-662 / 1469-1478），fallback 分组成功返回。
//   - V3：dispatch 耗尽出口渲染 Node 固定文案与 audit 结果（2551-2638）。
//   - V4：wall 预算 coordination 类错误走 client handoff 出口（1346-1370）。
//   - V5：dispatch 段意外错误保持 503 上游契约（顶层 catch，非 500）。
//   - V10：request.accepted 时序在 preauth+body 之后（401 拒绝无 accepted 日志）。
//   - V7：audit capture 生命周期——Cancel 暴露、幂等、活跃计数回收。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// chainV1ChatRequest posts a chat completion against the chain server.
func chainV1ChatRequest(t *testing.T, serverURL, apiKey, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, serverURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return response.StatusCode, string(raw)
}

// shortenChainWaitBudgets keeps the engine from waiting on recoverable
// (cooldown) accounts during the failure drills.
func shortenChainWaitBudgets(t *testing.T, fixture *chainFixture) {
	t.Helper()
	// temporaryUnschedulableRetryIntervalSeconds 是 dispatch 同账户重试的
	// 真实 sleep 时长（gatewaydispatch reserveSameAccountRetry 的
	// configuredDelayMs，waitForDelayMs 实钟等待）；读侧钳制范围
	// [0,3600]，0 表示重试不等待——失败演练里的耗尽/回退语义不依赖该
	// 等待，此前写 10 使每个 dead-upstream 链路测试空烧 ~20s（2 次重试
	// ×10s），是整包超出测试超时预算的主因（w14n）。
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE system_settings SET value_json = '0' WHERE key = ?`), "temporaryUnschedulableRetryIntervalSeconds"); err != nil {
		t.Fatalf("shorten %s: %v", "temporaryUnschedulableRetryIntervalSeconds", err)
	}
	// 10 是 noAvailableAccountWaitTimeoutSeconds 的校验下限（读侧
	// numberSetting [10,3600]），只能取到 10。
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE system_settings SET value_json = '10' WHERE key = ?`), "noAvailableAccountWaitTimeoutSeconds"); err != nil {
		t.Fatalf("shorten %s: %v", "noAvailableAccountWaitTimeoutSeconds", err)
	}
}

// newDeadUpstreamAddr returns a listen-and-close address (connection refused).
func newDeadUpstreamAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("open dead listener: %v", err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	return "http://" + address
}

// ---------------------------------------------------------------------------
// V1: the stream ok gate
// ---------------------------------------------------------------------------

// TestV1StreamGateRequiresUpstreamOK：逐分支固定 routes.ts:1550 的
// shouldHandleAsStream = upstreamResponse.ok && shouldHandle... 决策——非 2xx
// + text/event-stream 的上游响应（provider 限流/过载错误体）绝不进入流式处理。
//
// 端到端注记：当前 composition 的 chainFailureDispatcher 占位实现把所有失败
// 上游响应 SkipAccount（不 ReturnResponse），非 2xx 响应在 G16 failure-dispatch
// 切片接入前不会到达 chain 响应层；因此 ok 门以决策向量单元覆盖。
func TestV1StreamGateRequiresUpstreamOK(t *testing.T) {
	cases := []struct {
		name          string
		status        int
		contentType   string
		streamRequest bool
		want          bool
	}{
		{"2xx-sse-stream-request", http.StatusOK, "text/event-stream; charset=utf-8", true, true},
		{"2xx-json-stream-request", http.StatusOK, "application/json", true, false},
		// SSE content-type 本身决定按流处理（Node shouldHandle... 第一分支），
		// streamRequest 只影响非 SSE content-type 的推断。
		{"2xx-sse-non-stream-request", http.StatusOK, "text/event-stream", false, true},
		{"429-sse-stream-request", http.StatusTooManyRequests, "text/event-stream", true, false},
		{"503-sse-stream-request", http.StatusServiceUnavailable, "text/event-stream", true, false},
		{"500-json-stream-request", http.StatusInternalServerError, "application/json", true, false},
		{"201-sse-stream-request", http.StatusCreated, "text/event-stream", true, true},
		{"3xx-sse-stream-request", http.StatusMultipleChoices, "text/event-stream", true, false},
	}
	for _, testCase := range cases {
		if got := shouldHandleOpenAIUpstreamResponseAsStreamWithStatus(testCase.status, testCase.contentType, testCase.streamRequest); got != testCase.want {
			t.Fatalf("%s: got=%v want=%v", testCase.name, got, testCase.want)
		}
	}
}

// ---------------------------------------------------------------------------
// V2: the api-key group fallback wiring
// ---------------------------------------------------------------------------

// TestGatewayChainGroupFallbackAfterFirstGroupExhausted：绑定两个分组的 key
// 首分组 dispatch 耗尽（连接拒绝）→ switchToFallbackGroup 切到 fallback 分组
// → 成功返回 fallback 账户内容。
func TestGatewayChainGroupFallbackAfterFirstGroupExhausted(t *testing.T) {
	fixture := newChainFixture(t)
	shortenChainWaitBudgets(t, fixture)
	now := "2026-09-04T00:00:00.000Z"
	dead := newDeadUpstreamAddr(t)

	fallbackHits := 0
	fallbackUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-fallback","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"fallback 分组内容"},"finish_reason":"stop"}]}`))
	}))
	defer fallbackUpstream.Close()

	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed: %v: %v", query, err)
		}
	}
	// fallback 分组 + 账户 + 绑定 + 模型 + 策略第二跳。
	seed(`INSERT INTO groups (id, system_account_id, enabled, group_type) VALUES ('group_fb', ?, 1, 'personal')`, fixture.systemAccount)
	fallbackCredentials := mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": fallbackUpstream.URL})
	seed(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, credentials_encrypted, deleted_at, health_check_supported_model_id) VALUES ('acc_fb', ?, 'fallback 账户', 'active', 1, ?, NULL, 'mdl_gpt-test')`,
		fixture.systemAccount, fallbackCredentials)
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at) VALUES ('group_fb', ?, 'acc_fb', 1, ?)`,
		fixture.systemAccount, now)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at) VALUES ('acc_fb', 'mdl_gpt-test', 'gpt-test', 'exact', ?)`, now)
	// B4 第一批单连接事实源：acc_fb 需要 enabled 连接行才能水合。
	chainSeedAccountConnection(t, fixture.db, "acc_fb", fallbackUpstream.URL)
	seed(`INSERT INTO route_strategy_groups (id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at)
		VALUES ('rsg_2', 'rs_1', ?, 'group_fb', 1, 1, 'active', ?)`, fixture.systemAccount, now)
	// 主组账户改指 dead upstream（连接拒绝 → transport failure → 耗尽）。
	seed(`UPDATE accounts SET credentials_encrypted = ? WHERE id = ?`,
		mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": dead}), fixture.accountID)
	// B4 第一批单连接事实源：上游指向同步改连接行。
	chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, dead)

	chain, shutdown, err := composeGatewayChain(chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool")))
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	server := httptest.NewServer(chain)
	defer server.Close()

	status, raw := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret,
		`{"model":"gpt-test","messages":[{"role":"user","content":"你好"}]}`)
	if status != http.StatusOK {
		t.Fatalf("status=%d want 200 via fallback group: %s", status, raw)
	}
	if !strings.Contains(raw, "fallback 分组内容") {
		t.Fatalf("fallback content missing: %s", raw)
	}
	if fallbackHits != 1 {
		t.Fatalf("fallback upstream hits=%d want 1", fallbackHits)
	}
}

// TestGatewayChainDispatchExhaustedRendersFixedCopy：单分组 key 全部耗尽时
// 客户端收到 Node 固定文案 503，而不是逐账户诊断串。两条等价耗尽路径都可接
// 受：候选排空走 preflight RouteAction failure（没有可用的上游账户 /
// no_available_upstream_account），fetch 层耗尽走 attempt 出口（上游暂时不可
// 用，请重试 / upstream_retryable_error）——Node 顶层 catch 对两者渲染同样的
// 固定文案对。
func TestGatewayChainDispatchExhaustedRendersFixedCopy(t *testing.T) {
	fixture := newChainFixture(t)
	shortenChainWaitBudgets(t, fixture)
	dead := newDeadUpstreamAddr(t)
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET credentials_encrypted = ? WHERE id = ?`), mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": dead}), fixture.accountID); err != nil {
		t.Fatalf("update account credentials: %v", err)
	}
	// B4 第一批单连接事实源：上游指向同步改连接行。
	chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, dead)

	chain, shutdown, err := composeGatewayChain(chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool")))
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	server := httptest.NewServer(chain)
	defer server.Close()

	status, raw := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret,
		`{"model":"gpt-test","messages":[{"role":"user","content":"你好"}]}`)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want 503: %s", status, raw)
	}
	fixedCopy := strings.Contains(raw, "没有可用的上游账户") || strings.Contains(raw, "上游暂时不可用，请重试")
	if !fixedCopy {
		t.Fatalf("exhaustion copy wrong: %s", raw)
	}
	if strings.Contains(raw, "最后一次尝试") || strings.Contains(raw, "127.0.0.1:") {
		t.Fatalf("detailed diagnostics leaked to client: %s", raw)
	}
}

// ---------------------------------------------------------------------------
// V3/V4/V5: error-exit rendering over a stubbed response sink
// ---------------------------------------------------------------------------

// recordingFailureSink captures SendGatewayFailureResponse inputs.
type recordingFailureSink struct {
	inputs []gatewaypreauth.FailureResponseInput
}

func (s *recordingFailureSink) SendGatewayFailureResponse(input gatewaypreauth.FailureResponseInput) {
	s.inputs = append(s.inputs, input)
}

func (s *recordingFailureSink) FinalizeGatewayAuthFailureAudit(*gatewaypreauth.GatewayRequest, gatewaypreauth.GatewayResponseWriter, gatewaypreauth.AuditCaptureContext) {
}

func (s *recordingFailureSink) SendAuthenticatedModelsGatewayResponse(gatewaypreauth.ModelsResponseInput) error {
	return nil
}
func (s *recordingFailureSink) SendOpenAIModelsGatewayResponse(gatewaypreauth.ModelsResponseInput) error {
	return nil
}
func (s *recordingFailureSink) SendAnthropicModelsGatewayResponse(gatewaypreauth.ModelsResponseInput) error {
	return nil
}
func (s *recordingFailureSink) SendGeminiModelsGatewayResponse(gatewaypreauth.ModelsResponseInput) error {
	return nil
}

// newV1TestLoop builds a dispatch loop over a stub service + sink.
func newV1TestLoop(t *testing.T, sink *recordingFailureSink) *v1DispatchLoop {
	t.Helper()
	observability := newSlogObservability(slog.New(slog.NewTextHandler(io.Discard, nil)), gatewaypreauth.SystemClock{})
	service := &gatewaypreauth.Service{
		Responses:     sink,
		Observability: observability,
		Clock:         gatewaypreauth.SystemClock{},
	}
	chain := &gatewayChain{preauth: service, observability: observability}
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
	req := gatewaypreauth.NewGatewayRequest(request)
	res := gatewaypreauth.NewTrackingWriter(httptest.NewRecorder())
	return &v1DispatchLoop{
		c:                   chain,
		req:                 req,
		res:                 res,
		auditCapture:        chainStubCapture{},
		requestSnapshot:     gatewaypreauth.UsageRequestSnapshot{},
		serverRetryBudget:   gatewaypreauth.NewServerRetryBudget(0, gatewaypreauth.SystemClock{}),
		startedAt:           1728000000000,
		endpoint:            "chat_completions",
		traceID:             "trace_v1",
		current:             &gatewaypreauth.DispatchContext{UsageContext: gatewaypreauth.GatewayFailureUsageContext{GroupID: "group_main", APIKeyID: "key_1", TrafficSource: "gateway"}},
		actionVisitedGroups: map[string]bool{},
		enteredGroups:       map[string]bool{},
	}
}

// chainStubCapture is the minimal AuditCaptureContext stub.
type chainStubCapture struct{}

func (chainStubCapture) BindContext(gatewaypreauth.AuditGatewayContext) {}
func (chainStubCapture) AddGatewayMetadata(string, map[string]any)      {}
func (chainStubCapture) Finalize(gatewaypreauth.AuditFinalizeInput)     {}

// TestV1DispatchLoopExhaustedAccounts pins the F5-1 request-level exhausted
// set: non-recoverable failed accounts enter the set (Node routes.ts:1425-1433:
// failedAccountIds minus recoverableAccountIds), it accumulates across
// attempts, and switchToFallbackGroup hands it to the fallback input as
// ExcludedAccountIds (routes.ts:625).
func TestV1DispatchLoopExhaustedAccounts(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)

	loop.exhaustDispatchFailedAccounts(&gatewaydispatch.UpstreamAttemptError{
		Message:               "failed",
		FailedAccountIDs:      []string{"acc_1", "acc_2"},
		RecoverableAccountIDs: []string{"acc_2"},
	})
	if len(loop.exhaustedAccounts) != 1 {
		t.Fatalf("exhausted = %v", loop.exhaustedAccounts)
	}
	if _, exhausted := loop.exhaustedAccounts["acc_1"]; !exhausted {
		t.Fatalf("acc_1 must be exhausted: %v", loop.exhaustedAccounts)
	}
	// Recoverable failures keep the account retryable.
	if _, exhausted := loop.exhaustedAccounts["acc_2"]; exhausted {
		t.Fatalf("recoverable acc_2 must not be exhausted: %v", loop.exhaustedAccounts)
	}
	// The set accumulates across attempts (Node: one set per request).
	loop.exhaustDispatchFailedAccounts(&gatewaydispatch.UpstreamAttemptError{
		Message:          "failed again",
		FailedAccountIDs: []string{"acc_3"},
	})
	if len(loop.exhaustedAccounts) != 2 {
		t.Fatalf("exhausted after second attempt = %v", loop.exhaustedAccounts)
	}
	if loop.exhaustedAccounts == nil {
		t.Fatal("exhausted set must be initialized for the fallback handover")
	}
}

// TestV1DispatchLoopExhaustedCopyBranches covers the two fixed-copy branches
// of renderDispatchExhausted plus the unexpected-error contract.
// TestV1DispatchLoopRPMExhaustedRenders429 covers AI 账户每分钟请求上限设计
// §5.4 的个人分组终态：最后分类为 account_rpm_exhausted 时 429 + Retry-After
// （ceil(RetryAfterMs/1000) 收敛 1..60）+ 固定频次文案与网关容量审计；并发耗尽
// 终态保持既有 503 upstream 契约不变。
func TestV1DispatchLoopRPMExhaustedRenders429(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)

	loop.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:          "所有上游账户均失败；最后一次尝试 账户一 rpm:limit 返回 账户每分钟请求数已达到上限 60/60（约 23 秒后重置）",
		LastAttempt:      &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "rpm:limit", RetryAfterMs: 23_400},
		FailedAccountIDs: []string{"acc_1"},
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	input := sink.inputs[0]
	if input.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", input.StatusCode)
	}
	if input.ResponsePayload.Error.Message != "上游账户每分钟请求数已达上限，请稍后重试" ||
		input.ResponsePayload.Error.Type != "rate_limit_exceeded" || input.ResponsePayload.Error.Code != "rate_limit_exceeded" {
		t.Fatalf("payload wrong: %+v", input.ResponsePayload)
	}
	if input.Audit.Outcome != gatewaypreauth.AuditOutcomeGatewayFailed || input.Audit.ErrorCode != "account_rpm_limit" {
		t.Fatalf("audit wrong: %+v", input.Audit)
	}
	if input.FailureScope != "capacity" || input.RecordUsage == nil || *input.RecordUsage {
		t.Fatalf("failureScope/recordUsage wrong: %+v / %+v", input.FailureScope, input.RecordUsage)
	}
	if got := loop.res.Header().Get("Retry-After"); got != "24" {
		t.Fatalf("Retry-After = %q, want 24（ceil(23400/1000)）", got)
	}

	// 契约：Retry-After 上限 60 秒封顶。
	sink.inputs = nil
	loop2 := newV1TestLoop(t, sink)
	loop2.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:     "rpm exhausted",
		LastAttempt: &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "rpm:limit", RetryAfterMs: 600_000},
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	if got := loop2.res.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want 60（封顶）", got)
	}

	// 契约：并发耗尽终态保持现状（503 upstream），不携带 Retry-After。
	sink.inputs = nil
	loop3 := newV1TestLoop(t, sink)
	loop3.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:     "所有上游账户均失败；最后一次尝试 账户一 concurrency:limit 返回 账户并发已达到上限 4/4",
		LastAttempt: &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "concurrency:limit"},
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	concurrencyInput := sink.inputs[0]
	if concurrencyInput.StatusCode != http.StatusServiceUnavailable ||
		concurrencyInput.ResponsePayload.Error.Message != "上游暂时不可用，请重试" {
		t.Fatalf("并发耗尽终态被改变: %+v", concurrencyInput)
	}
	if got := loop3.res.Header().Get("Retry-After"); got != "" {
		t.Fatalf("并发耗尽不应携带 Retry-After, got %q", got)
	}

	// T342：本地门 marker 耗尽的 WARN 诊断契约——lastAttempt 的 marker 与
	// Message 经 SanitizeDiagnosticString 脱敏后直读（断言同时钉住脱敏不改写
	// marker/phase 文本），failureReason 用对应新分类；终态保持既有 503 upstream 不变。
	sink.inputs = nil
	loop4 := newV1TestLoop(t, sink)
	capturedObs := &chainCapturedObservability{}
	loop4.c.observability = capturedObs
	loop4.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:     "所有上游账户均失败；最后一次尝试 账户一 account:key_model_unavailable 返回 精确 Key-model 候选暂不可选：busy",
		LastAttempt: &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "account:key_model_unavailable", Message: "精确 Key-model 候选暂不可选：busy"},
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	if sink.inputs[0].StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("本地门 marker 耗尽终态 = %d, want 503", sink.inputs[0].StatusCode)
	}
	if len(capturedObs.warns) != 1 {
		t.Fatalf("warns=%d want 1: %+v", len(capturedObs.warns), capturedObs.warns)
	}
	warn := capturedObs.warns[0]
	if warn.event != "gateway_dispatch_exhausted" {
		t.Fatalf("event = %q, want gateway_dispatch_exhausted", warn.event)
	}
	if warn.fields["failureReason"] != "account_key_model_unavailable" {
		t.Fatalf("failureReason = %v, want account_key_model_unavailable", warn.fields["failureReason"])
	}
	if warn.fields["lastAttemptUpstreamURL"] != "account:key_model_unavailable" {
		t.Fatalf("lastAttemptUpstreamURL = %v, want account:key_model_unavailable", warn.fields["lastAttemptUpstreamURL"])
	}
	if warn.fields["lastAttemptMessage"] != "精确 Key-model 候选暂不可选：busy" {
		t.Fatalf("lastAttemptMessage = %v, want 精确 Key-model 候选暂不可选：busy", warn.fields["lastAttemptMessage"])
	}
	// T342 行为契约保持：本地门 marker 耗尽与既有池穷尽同终态（503 upstream），
	// payload code、审计 outcome/errorCode、failureScope 均不变（本批只改分类与诊断）。
	terminal := sink.inputs[0]
	if terminal.ResponsePayload.Error.Code != gatewaypreauth.GatewayStreamClientRetryErrorCode ||
		terminal.Audit.Outcome != gatewaypreauth.AuditOutcomeUpstreamFailed ||
		terminal.Audit.ErrorCode != gatewaypreauth.GatewayStreamClientRetryErrorCode ||
		terminal.FailureScope != "upstream" {
		t.Fatalf("本地门 marker 耗尽行为契约被改变: payload=%+v audit=%+v scope=%q",
			terminal.ResponsePayload, terminal.Audit, terminal.FailureScope)
	}
}

// TestV1DispatchLoopRequestAttemptBudgetRenders503（C308-1，账户内 API Key 故障
// 隔离设计「64 次真实上游 attempt 安全上限」）：AttemptBudgetExhausted 终态渲染
// 固定 503 + code=gateway_request_attempt_limit_exhausted、审计
// gateway_failed + failureScope=upstream、不补 usage；settleDispatchError 对该
// 错误直接结算返回 true——不进 failed 账户排除集、不触发后备分组切换。
func TestV1DispatchLoopRequestAttemptBudgetRenders503(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)

	loop.renderAttemptTerminal(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
		LastAttempt:            &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "account:request_attempt_limit_exhausted"},
		AttemptBudgetExhausted: true,
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	input := sink.inputs[0]
	if input.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", input.StatusCode)
	}
	if input.ResponsePayload.Error.Message != "请求内上游尝试次数已达安全上限，请稍后重试" ||
		input.ResponsePayload.Error.Type != "service_unavailable" ||
		input.ResponsePayload.Error.Code != "gateway_request_attempt_limit_exhausted" {
		t.Fatalf("payload wrong: %+v", input.ResponsePayload)
	}
	if input.Audit.Outcome != gatewaypreauth.AuditOutcomeGatewayFailed ||
		input.Audit.ErrorCode != "gateway_request_attempt_limit_exhausted" {
		t.Fatalf("audit wrong: %+v", input.Audit)
	}
	if input.FailureScope != "upstream" || input.RecordUsage == nil || *input.RecordUsage {
		t.Fatalf("failureScope/recordUsage wrong: %+v / %+v", input.FailureScope, input.RecordUsage)
	}
	if got := loop.res.Header().Get("Retry-After"); got != "" {
		t.Fatalf("预算截断不应携带 Retry-After, got %q", got)
	}

	// settleDispatchError：预算终态直接结算（true），不切后备分组、不进
	// failed 账户排除集（exhaustedAccounts 保持空）。
	sink.inputs = nil
	settled := loop.settleDispatchError(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
		LastAttempt:            &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "account:request_attempt_limit_exhausted"},
		AttemptBudgetExhausted: true,
	})
	if !settled {
		t.Fatal("预算终态必须在 settleDispatchError 内直接结算返回 true")
	}
	if len(sink.inputs) != 1 || sink.inputs[0].ResponsePayload.Error.Code != "gateway_request_attempt_limit_exhausted" {
		t.Fatalf("settle 渲染口径不符: %+v", sink.inputs)
	}
	if len(loop.exhaustedAccounts) != 0 {
		t.Fatalf("预算终态不得进入 failed 账户排除集: %v", loop.exhaustedAccounts)
	}

	// 生产形态的可切后备分组（T302 复审 P2-5）：绑定序含未耗尽后备分组时，
	// 预算终态仍必须在 settleDispatchError 内直接结算——不得进入后备分组
	// 候选解析。
	counting := &countingFallbackCandidates{}
	loop.c.preauth.Candidates = counting
	loop.current.APIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main"}}}
	loop.current.GroupFallbackAPIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main"}, {GroupID: "group_backup"}}}
	sink.inputs = nil
	settled = loop.settleDispatchError(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
		LastAttempt:            &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "account:request_attempt_limit_exhausted"},
		AttemptBudgetExhausted: true,
	})
	if !settled {
		t.Fatal("有可切后备分组时预算终态仍必须直接结算")
	}
	if counting.resolveCalls != 0 {
		t.Fatalf("预算终态不得解析后备分组候选: resolveCalls=%d", counting.resolveCalls)
	}
	if len(sink.inputs) != 1 || sink.inputs[0].ResponsePayload.Error.Code != "gateway_request_attempt_limit_exhausted" {
		t.Fatalf("可切后备场景渲染口径不符: %+v", sink.inputs)
	}
}

// TestV1DispatchAttemptTerminalMatrix 锁定请求级终态矩阵（T316）：文本、超级
// 分组、媒体创建三个请求面 × 预算截断 / 墙钟截断 / 池穷尽三种终态的 HTTP、
// payload code、审计归因、计费与超级分组聚合行为。判定只走
// attemptTerminalKindOf、渲染只走 renderAttemptTerminal；预算截断必须跳过
// 超级分组聚合，不得被改写成 upstream_candidates_exhausted。
func TestV1DispatchAttemptTerminalMatrix(t *testing.T) {
	budgetErr := func() error {
		return &gatewaydispatch.UpstreamAttemptError{
			Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
			LastAttempt:            &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "account:request_attempt_limit_exhausted"},
			AttemptBudgetExhausted: true,
		}
	}
	wallErr := func() error {
		return &gatewaydispatch.GatewayRequestWallBudgetExhaustedError{
			BudgetKind:      gatewaydispatch.WallBudgetKindWall,
			WallRemainingMs: 0,
		}
	}
	poolErr := func() error {
		return &gatewaydispatch.UpstreamAttemptError{
			Message:          "所有上游账户均失败；最后一次尝试 acc_1 返回 500",
			LastAttempt:      &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "https://upstream", HasStatus: true, Status: http.StatusInternalServerError},
			FailedAccountIDs: []string{"acc_1"},
		}
	}

	cases := []struct {
		name                 string
		surface              string
		dispatchErr          func() error
		wantCode             string
		wantAuditOutcome     string
		wantRecordUsage      bool
		wantSuperTargetTrace bool
	}{
		{"text/budget", "text", budgetErr, "gateway_request_attempt_limit_exhausted", gatewaypreauth.AuditOutcomeGatewayFailed, false, false},
		{"text/wall", "text", wallErr, "gateway_request_wall_budget_exhausted", gatewaypreauth.AuditOutcomeGatewayFailed, true, false},
		{"text/pool", "text", poolErr, "upstream_retryable_error", gatewaypreauth.AuditOutcomeUpstreamFailed, false, false},
		{"super/budget", "super", budgetErr, "gateway_request_attempt_limit_exhausted", gatewaypreauth.AuditOutcomeGatewayFailed, false, false},
		{"super/wall", "super", wallErr, "gateway_request_wall_budget_exhausted", gatewaypreauth.AuditOutcomeGatewayFailed, true, false},
		{"super/pool", "super", poolErr, "upstream_candidates_exhausted", gatewaypreauth.AuditOutcomeUpstreamFailed, false, true},
		{"media/budget", "media", budgetErr, "gateway_request_attempt_limit_exhausted", gatewaypreauth.AuditOutcomeGatewayFailed, false, false},
		{"media/wall", "media", wallErr, "gateway_request_wall_budget_exhausted", gatewaypreauth.AuditOutcomeGatewayFailed, true, false},
		{"media/pool", "media", poolErr, "upstream_retryable_error", gatewaypreauth.AuditOutcomeUpstreamFailed, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &recordingFailureSink{}
			capture := &recordingMetadataCapture{}
			loop := newV1TestLoop(t, sink)
			loop.auditCapture = capture
			switch tc.surface {
			case "super":
				loop.current.APIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{
					GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main", GroupKind: "super"}},
				}
			case "media":
				loop.current.RequestLane = "image"
			}

			if settled := loop.settleDispatchError(context.Background(), tc.dispatchErr()); !settled {
				t.Fatal("终态必须在 settleDispatchError 内结算返回 true")
			}
			if len(sink.inputs) != 1 {
				t.Fatalf("inputs=%d, want 1", len(sink.inputs))
			}
			input := sink.inputs[0]
			if input.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status=%d, want 503", input.StatusCode)
			}
			if input.ResponsePayload.Error.Code != tc.wantCode {
				t.Fatalf("payload code=%q, want %q（payload=%+v）", input.ResponsePayload.Error.Code, tc.wantCode, input.ResponsePayload)
			}
			if input.Audit.ErrorCode != tc.wantCode {
				t.Fatalf("audit errorCode=%q, want %q", input.Audit.ErrorCode, tc.wantCode)
			}
			if input.Audit.Outcome != tc.wantAuditOutcome {
				t.Fatalf("audit outcome=%q, want %q", input.Audit.Outcome, tc.wantAuditOutcome)
			}
			if input.FailureScope != "upstream" {
				t.Fatalf("failureScope=%q, want upstream", input.FailureScope)
			}
			// RecordUsage 缺省（nil）与 response sink 同义为 true；墙钟交接
			// 失败契约不显式置位，预算/池穷尽显式 false。
			recordUsage := input.RecordUsage == nil || *input.RecordUsage
			if recordUsage != tc.wantRecordUsage {
				t.Fatalf("recordUsage=%v (nil=%v), want %v", recordUsage, input.RecordUsage == nil, tc.wantRecordUsage)
			}
			if got := loop.res.Header().Get("Retry-After"); got != "" {
				t.Fatalf("Retry-After=%q, want empty", got)
			}

			hasSuperTargetTrace := false
			for _, label := range capture.labels {
				if label == "super_group_target_outcomes" {
					hasSuperTargetTrace = true
					break
				}
			}
			if hasSuperTargetTrace != tc.wantSuperTargetTrace {
				t.Fatalf("super_group_target_outcomes=%v, want %v（labels=%v）", hasSuperTargetTrace, tc.wantSuperTargetTrace, capture.labels)
			}
		})
	}
}

// TestAttemptTerminalKindOf 锁定唯一判定入口的两态与 nil 语义。
func TestAttemptTerminalKindOf(t *testing.T) {
	if got := attemptTerminalKindOf(nil); got != attemptTerminalExhausted {
		t.Fatalf("nil kind=%v, want exhausted", got)
	}
	if got := attemptTerminalKindOf(&gatewaydispatch.UpstreamAttemptError{}); got != attemptTerminalExhausted {
		t.Fatalf("plain kind=%v, want exhausted", got)
	}
	if got := attemptTerminalKindOf(&gatewaydispatch.UpstreamAttemptError{AttemptBudgetExhausted: true}); got != attemptTerminalBudgetExhausted {
		t.Fatalf("budget kind=%v, want budget_exhausted", got)
	}
}

// countingFallbackCandidates 实现 CandidatePipeline：只统计后备分组解析次数，
// 用于证明预算终态不进入切组路径（T302 复审 P2-5）。
type countingFallbackCandidates struct {
	resolveCalls int
}

func (c *countingFallbackCandidates) FilterCandidates(context.Context, gatewaypreauth.CandidateFilterInput) (gatewaypreauth.CandidateFilterResult, error) {
	return gatewaypreauth.CandidateFilterResult{}, nil
}

func (c *countingFallbackCandidates) PrepareDispatchAccounts(context.Context, gatewaypreauth.DispatchPreparationInput) (gatewaypreauth.DispatchPreparationResult, error) {
	return gatewaypreauth.DispatchPreparationResult{}, nil
}

func (c *countingFallbackCandidates) ResolveNextGroupFallbackCandidate(context.Context, gatewaypreauth.GroupFallbackCandidateInput) (gatewaypreauth.GroupFallbackCandidate, bool, error) {
	c.resolveCalls++
	return gatewaypreauth.GroupFallbackCandidate{GroupID: "group_backup"}, true, nil
}

func TestV1DispatchLoopExhaustedCopyBranches(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)

	// With a last attempt: retryable copy, detailed message only in audit.
	loop.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{
		Message:          "所有上游账户均失败；最后一次尝试 账户一 https://upstream 返回 500",
		LastAttempt:      &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "https://upstream", HasStatus: true, Status: 500},
		FailedAccountIDs: []string{"acc_1"},
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	first := sink.inputs[0]
	if first.ResponsePayload.Error.Message != "上游暂时不可用，请重试" || first.ResponsePayload.Error.Code != "upstream_retryable_error" {
		t.Fatalf("payload wrong: %+v", first.ResponsePayload)
	}
	if first.Audit.Outcome != gatewaypreauth.AuditOutcomeUpstreamFailed || first.Audit.ErrorMessage == "" {
		t.Fatalf("audit wrong: %+v", first.Audit)
	}
	if first.RecordUsage == nil || *first.RecordUsage {
		t.Fatalf("recordUsage must be false with a last attempt: %+v", first.RecordUsage)
	}

	// Without a last attempt: the no-candidate copy.
	sink.inputs = nil
	loop.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{Message: "上游账户请求失败"})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	second := sink.inputs[0]
	if second.ResponsePayload.Error.Message != "没有可用的上游账户" || second.ResponsePayload.Error.Code != "no_available_upstream_account" {
		t.Fatalf("no-candidate payload wrong: %+v", second.ResponsePayload)
	}
	if second.RecordUsage == nil || !*second.RecordUsage {
		t.Fatalf("recordUsage must be true without a last attempt")
	}

	// Unexpected dispatch error: the 503 upstream contract, never a 500.
	sink.inputs = nil
	loop.renderUnexpectedDispatchFailure(context.Background(), errors.New("意外的调度故障"))
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	third := sink.inputs[0]
	if third.StatusCode != http.StatusServiceUnavailable || third.ResponsePayload.Error.Message != "上游暂时不可用，请重试" {
		t.Fatalf("unexpected-error contract wrong: %+v", third)
	}
	if third.Audit.Outcome != gatewaypreauth.AuditOutcomeUpstreamFailed {
		t.Fatalf("audit outcome wrong: %+v", third.Audit)
	}
}

// TestV1DispatchLoopWallBudgetKinds covers the V4 split: coordination → client
// handoff, wall → 同一客户端交接（非终态；无 Hijack 时回退固定 503 client
// retry 文案）。
func TestV1DispatchLoopWallBudgetKinds(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)

	settled := loop.settleDispatchError(context.Background(), &gatewaydispatch.GatewayRequestWallBudgetExhaustedError{
		BudgetKind:      gatewaydispatch.WallBudgetKindCoordination,
		WallRemainingMs: 12,
	})
	if !settled {
		t.Fatal("coordination wall error must settle the request")
	}
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	handoff := sink.inputs[0]
	// V6 文案分流：handoff message 只是 audit 原文（Node 把它作为
	// sendStreamServerRetryExhaustedResponse 的 input.message），客户端 payload
	// 是无 signal 分支的固定文案（routes.ts:3036-3040）。
	if handoff.ResponsePayload.Error.Message != "上游暂时不可用，请重试" {
		t.Fatalf("handoff copy wrong: %+v", handoff.ResponsePayload)
	}
	if handoff.Audit.ErrorMessage != "网关请求协调预算已到，请客户端重试并重新选择可用账户" {
		t.Fatalf("handoff audit message wrong: %+v", handoff.Audit)
	}
	if handoff.Audit.Outcome != gatewaypreauth.AuditOutcomeUpstreamFailed {
		t.Fatalf("handoff audit wrong: %+v", handoff.Audit)
	}

	sink.inputs = nil
	settled = loop.settleDispatchError(context.Background(), &gatewaydispatch.GatewayRequestWallBudgetExhaustedError{
		BudgetKind:      gatewaydispatch.WallBudgetKindWall,
		WallRemainingMs: 0,
	})
	if !settled {
		t.Fatal("wall error must settle the request")
	}
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	wall := sink.inputs[0]
	// 交接回退 503 保留墙钟专用错误码/文案（gateway_failed），断连成功时
	// 记账同源。
	if wall.ResponsePayload.Error.Code != "gateway_request_wall_budget_exhausted" {
		t.Fatalf("wall handoff contract wrong: %+v", wall.ResponsePayload)
	}
	if wall.Audit.ErrorCode != "gateway_request_wall_budget_exhausted" ||
		wall.Audit.Outcome != gatewaypreauth.AuditOutcomeGatewayFailed {
		t.Fatalf("wall audit wrong: %+v", wall.Audit)
	}
}

// TestV1RouteActionClientHandoffExit covers the V2 client_handoff rendering of
// finalizeRouteAction.
func TestV1RouteActionClientHandoffExit(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)
	loop.finalizeRouteAction(&gatewaypreauth.RouteAction{
		Coordination: gatewaypreauth.RouteActionCoordination{Outcome: gatewaypreauth.RouteOutcomeClientHandoff, Reason: "route_coordination_budget_exhausted"},
		UsageContext: loop.current.UsageContext,
	})
	if len(sink.inputs) != 1 {
		t.Fatalf("inputs=%d", len(sink.inputs))
	}
	handoff := sink.inputs[0]
	// V6 文案分流：client-handoff message 只是 audit 原文，客户端 payload 是
	// 固定文案（Node routes.ts:3036-3040）。
	if handoff.ResponsePayload.Error.Message != "上游暂时不可用，请重试" {
		t.Fatalf("client-handoff copy wrong: %+v", handoff.ResponsePayload)
	}
	if handoff.Audit.ErrorMessage != "当前路由暂时无法继续派发，请客户端重试并重新选择可用账户" {
		t.Fatalf("client-handoff audit message wrong: %+v", handoff.Audit)
	}
	if handoff.Audit.Outcome != gatewaypreauth.AuditOutcomeUpstreamFailed {
		t.Fatalf("client-handoff audit wrong: %+v", handoff.Audit)
	}
}

// ---------------------------------------------------------------------------
// V7: audit capture lifecycle
// ---------------------------------------------------------------------------

// TestAuditCaptureCancelReleasesActiveSlot：未完成 capture 的 Cancel 回收活跃
// 计数，且幂等。
func TestAuditCaptureCancelReleasesActiveSlot(t *testing.T) {
	t.Cleanup(gatewayusage.ResetActiveAuditCaptureCountForTest)
	gatewayusage.ResetActiveAuditCaptureCountForTest()

	capture := gatewayusage.NewAuditCaptureContext(gatewayusage.AuditCaptureInput{
		TraceID:       "trace_cancel",
		StartedAtMs:   1728000000000,
		TrafficSource: "gateway",
		Method:        http.MethodPost,
		Path:          "/v1/chat/completions",
		Settings: gatewayusage.FixedAuditLogSettingsSource{Settings: gatewayusage.AuditLogSettings{
			Enabled: true,
		}},
	})
	if got := gatewayusage.GetActiveAuditCaptureCount(); got != 1 {
		t.Fatalf("active count after create=%d want 1", got)
	}
	// The chain adapter exposes the canceller; Cancel twice (failure path +
	// finally) keeps one decrement.
	var canceller gatewaypreauth.AuditCaptureCanceller = preauthAuditCapture{inner: capture}
	canceller.Cancel()
	canceller.Cancel()
	if got := gatewayusage.GetActiveAuditCaptureCount(); got != 0 {
		t.Fatalf("active count after cancel=%d want 0", got)
	}
}

// TestAuditCaptureLifecycleClosesOverChainRequest：启用 audit 的完整请求后，
// 活跃 capture 计数回到基线（finalized/canceled 回收闭合）。
func TestAuditCaptureLifecycleClosesOverChainRequest(t *testing.T) {
	fixture := newChainFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-audit","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"审计"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()
	if _, err := fixture.db.Exec(fixtureBind(`UPDATE accounts SET credentials_encrypted = ? WHERE id = ?`), mustEncryptCredentials(t, map[string]any{"api_key": "sk-upstream-account-key", "base_url": upstream.URL}), fixture.accountID); err != nil {
		t.Fatalf("update account credentials: %v", err)
	}
	// B4 第一批单连接事实源：上游指向同步改连接行。
	chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, upstream.URL)

	deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool"))
	deps.AuditLogEnabled = func() bool { return true }
	chain, shutdown, err := composeGatewayChain(deps)
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	server := httptest.NewServer(chain)
	defer server.Close()

	baseline := gatewayusage.GetActiveAuditCaptureCount()
	status, raw := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret,
		`{"model":"gpt-test","messages":[{"role":"user","content":"你好"}]}`)
	if status != http.StatusOK {
		t.Fatalf("status=%d: %s", status, raw)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if gatewayusage.GetActiveAuditCaptureCount() == baseline {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("active capture count=%d did not return to baseline %d", gatewayusage.GetActiveAuditCaptureCount(), baseline)
}

// ---------------------------------------------------------------------------
// V10: request.accepted ordering
// ---------------------------------------------------------------------------

// TestGatewayChainPreauthRejectLogsNoAcceptedStage：preauth 段 401 拒绝发生
// 在 request.accepted 之前（Node server-level middleware order），因此日志中
// 没有 accepted 阶段。
func TestGatewayChainPreauthRejectLogsNoAcceptedStage(t *testing.T) {
	fixture := newChainFixture(t)
	logBuffer := &bytes.Buffer{}
	deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool"))
	deps.Logger = slog.New(slog.NewTextHandler(logBuffer, nil))
	chain, shutdown, err := composeGatewayChain(deps)
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	server := httptest.NewServer(chain)
	defer server.Close()

	status, raw := chainV1ChatRequest(t, server.URL, "sk-not-a-real-key",
		`{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("status=%d want 401: %s", status, raw)
	}
	if strings.Contains(logBuffer.String(), "request.accepted") {
		t.Fatalf("request.accepted logged before the preauth rejection:\n%s", logBuffer.String())
	}
}

// TestV1RecoverableAccountIDsForceWaitWhenFallbackUnavailable：多分组 Key 的
// 后备分组已耗尽（hop limit，切组返回 none）时，引擎导出的可恢复失败账户必须
// 让链面置强制等待并继续循环，而不是直接终态；无可恢复账户时保持终态。
// T302 复审 N-1（T317 接线）：容量失败/本地抑制账户导出后该臂才可达。
func TestV1RecoverableAccountIDsForceWaitWhenFallbackUnavailable(t *testing.T) {
	setup := func(t *testing.T) (*v1DispatchLoop, *recordingFailureSink) {
		t.Helper()
		sink := &recordingFailureSink{}
		loop := newV1TestLoop(t, sink)
		loop.current.GroupFallbackAPIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{
			GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
				{GroupID: "group_main"}, {GroupID: "group_backup"},
			},
		}
		loop.serverRetryBudget = gatewaypreauth.NewServerRetryBudget(60_000, gatewaypreauth.SystemClock{})
		loop.fallbackSwitches = 2
		return loop, sink
	}
	attemptError := func(recoverable []string) *gatewaydispatch.UpstreamAttemptError {
		return &gatewaydispatch.UpstreamAttemptError{
			Message:               "所有上游账户容量受限",
			LastAttempt:           &gatewaydispatch.UpstreamAttempt{AccountID: "acc_1", UpstreamURL: "account:concurrency_limit"},
			FailedAccountIDs:      []string{"acc_1"},
			RecoverableAccountIDs: recoverable,
		}
	}

	loop, sink := setup(t)
	if settled := loop.settleDispatchError(context.Background(), attemptError([]string{"acc_1"})); settled {
		t.Fatal("后备分组不可切且仍有可恢复账户时必须继续循环，不得直接终态")
	}
	if !loop.forceRecoverableFailureWait {
		t.Fatal("可恢复账户存在时必须置 forceRecoverableFailureWait")
	}
	if len(sink.inputs) != 0 {
		t.Fatalf("强制等待路径不得渲染终态: %+v", sink.inputs)
	}
	if len(loop.exhaustedAccounts) != 0 {
		t.Fatalf("可恢复失败账户不得进入耗尽集: %v", loop.exhaustedAccounts)
	}
	// T302 复审 P0：强制等待只允许一次；重入后仍无可切分组且再次导出可恢复
	// 账户时必须走耗尽终态，不能无限空转。
	if settled := loop.settleDispatchError(context.Background(), attemptError([]string{"acc_1"})); !settled {
		t.Fatal("强制等待已用过一次后必须终态结算，不得再次重入")
	}
	if len(sink.inputs) != 1 {
		t.Fatalf("第二次无可切分组必须渲染一次耗尽终态: %+v", sink.inputs)
	}

	loop, sink = setup(t)
	if settled := loop.settleDispatchError(context.Background(), attemptError(nil)); !settled {
		t.Fatal("无可恢复账户时必须按既有耗尽契约结算")
	}
	if loop.forceRecoverableFailureWait {
		t.Fatal("无可恢复账户时不得置强制等待")
	}
	if len(sink.inputs) != 1 {
		t.Fatalf("耗尽终态必须渲染一次: %+v", sink.inputs)
	}
}

// TestV1ForcedRecoverableRetryClearsOnlyConnectProxyMemory 锁定链面重入边界
// （T324 复审 P1）：强制可恢复等待后的引擎重入必须撤销连接级代理记忆，否则
// 上一轮连接失败的账户在新引擎调用入口直接 proxy:skipped，RecoverableAccountIDs
// 导出的重拨机会永远无法落地；握手/隧道终态必须保留。未置强制等待（fallback
// 切组）时记忆原样保留。
func TestV1ForcedRecoverableRetryClearsOnlyConnectProxyMemory(t *testing.T) {
	connectReason := gatewaydispatch.ProxyFailureDispatchReason(gatewaydispatch.ProxyFailureConnect, gatewaydispatch.ProxyFailureScopeProxy)
	tunnelReason := gatewaydispatch.ProxyFailureDispatchReason(gatewaydispatch.ProxyFailureTunnel, gatewaydispatch.ProxyFailureScopeProxy)
	loop := &v1DispatchLoop{
		failedProxyDispatchKeys: map[string]gatewaydispatch.ProxyDispatchFailure{
			"profile:connect": {
				Reason: connectReason,
				Kind:   gatewaydispatch.ProxyFailureConnect,
				Scope:  gatewaydispatch.ProxyFailureScopeProxy,
			},
			"profile:tunnel": {
				Reason: tunnelReason,
				Kind:   gatewaydispatch.ProxyFailureTunnel,
				Scope:  gatewaydispatch.ProxyFailureScopeProxy,
			},
		},
	}
	loop.clearProxyMemoryForForcedRetry()
	if _, ok := loop.failedProxyDispatchKeys["profile:connect"]; !ok {
		t.Fatal("未置强制等待（fallback 切组）时连接级代理记忆必须保留")
	}
	loop.forceRecoverableFailureWait = true
	loop.clearProxyMemoryForForcedRetry()
	if _, ok := loop.failedProxyDispatchKeys["profile:connect"]; ok {
		t.Fatal("强制可恢复重入必须撤销连接级代理记忆")
	}
	if _, ok := loop.failedProxyDispatchKeys["profile:tunnel"]; !ok {
		t.Fatal("强制可恢复重入不得撤销握手/隧道终态记忆")
	}
}

// TestV1ProxyDispatchExhaustionAuditOutcome 锁定 T331：最后一次尝试是代理
// 链路/代理配置失败时，客户端仍收既有 503 固定文案，但审计 outcome 改判
// proxy_failed、errorCode 与 usage 归因同源、failureScope=proxy；普通分组、
// 超级分组与媒体请求面共用同一渲染口径。
func TestV1ProxyDispatchExhaustionAuditOutcome(t *testing.T) {
	cases := []struct {
		name            string
		surface         string
		upstreamURL     string
		proxyFailure    gatewaydispatch.ProxyFailureKind
		wantCode        string
		wantPayloadCode string
	}{
		{name: "text/skipped", surface: "text", upstreamURL: "proxy:skipped", wantCode: "proxy_link_failed", wantPayloadCode: "upstream_retryable_error"},
		{name: "text/configured", surface: "text", upstreamURL: "proxy:configured", wantCode: "proxy_unavailable", wantPayloadCode: "upstream_retryable_error"},
		{name: "text/real-connect", surface: "text", upstreamURL: "https://upstream.example/chat", proxyFailure: gatewaydispatch.ProxyFailureConnect, wantCode: "proxy_link_failed", wantPayloadCode: "upstream_retryable_error"},
		{name: "media/skipped", surface: "media", upstreamURL: "proxy:skipped", wantCode: "proxy_link_failed", wantPayloadCode: "upstream_retryable_error"},
		{name: "media/configured", surface: "media", upstreamURL: "proxy:configured", wantCode: "proxy_unavailable", wantPayloadCode: "upstream_retryable_error"},
		{name: "super/skipped", surface: "super", upstreamURL: "proxy:skipped", wantCode: "proxy_link_failed", wantPayloadCode: "upstream_candidates_exhausted"},
		{name: "super/configured", surface: "super", upstreamURL: "proxy:configured", wantCode: "proxy_unavailable", wantPayloadCode: "upstream_candidates_exhausted"},
		{name: "super/real-tunnel", surface: "super", upstreamURL: "https://upstream.example/chat", proxyFailure: gatewaydispatch.ProxyFailureTunnel, wantCode: "proxy_link_failed", wantPayloadCode: "upstream_candidates_exhausted"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sink := &recordingFailureSink{}
			capture := &recordingMetadataCapture{}
			loop := newV1TestLoop(t, sink)
			loop.auditCapture = capture
			switch testCase.surface {
			case "super":
				loop.current.APIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{
					GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main", GroupKind: "super"}},
				}
			case "media":
				loop.current.RequestLane = "image"
			}
			loop.renderDispatchExhausted(context.Background(), &gatewaydispatch.UpstreamAttemptError{
				Message:          "上游暂时不可用",
				FailedAccountIDs: []string{"acc_proxy"},
				LastAttempt: &gatewaydispatch.UpstreamAttempt{
					AccountID:    "acc_proxy",
					UpstreamURL:  testCase.upstreamURL,
					ProxyFailure: testCase.proxyFailure,
					Message:      "代理链路失败",
				},
			})
			if len(sink.inputs) != 1 {
				t.Fatalf("failure responses = %d, want 1", len(sink.inputs))
			}
			input := sink.inputs[0]
			if input.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", input.StatusCode)
			}
			if input.ResponsePayload.Error.Code != testCase.wantPayloadCode {
				t.Fatalf("payload code = %q, want %q", input.ResponsePayload.Error.Code, testCase.wantPayloadCode)
			}
			if input.Audit.Outcome != gatewaypreauth.AuditOutcomeProxyFailed {
				t.Fatalf("outcome = %q, want proxy_failed", input.Audit.Outcome)
			}
			if input.Audit.ErrorCode != testCase.wantCode {
				t.Fatalf("errorCode = %q, want %q", input.Audit.ErrorCode, testCase.wantCode)
			}
			if input.FailureScope != "proxy" {
				t.Fatalf("failureScope = %q, want proxy", input.FailureScope)
			}
			hasSuperTargetTrace := false
			for _, label := range capture.labels {
				if label == "super_group_target_outcomes" {
					hasSuperTargetTrace = true
					break
				}
			}
			if wantTrace := testCase.surface == "super"; hasSuperTargetTrace != wantTrace {
				t.Fatalf("super_group_target_outcomes = %v, want %v（labels=%v）", hasSuperTargetTrace, wantTrace, capture.labels)
			}
		})
	}
}

// TestV1SuperTargetUpstreamOutcomeWinsOverProxy 锁定超级分组聚合优先级：
// 任一目标真实上游耗尽时，即使另一目标只有代理耗尽，审计仍记 upstream_failed
// （客户端同为 503 upstream_candidates_exhausted），代理分类不得覆盖真实上游
// 耗尽（超级分组设计 §4.2/网关错误处理完整链路）。
func TestV1SuperTargetUpstreamOutcomeWinsOverProxy(t *testing.T) {
	sink := &recordingFailureSink{}
	capture := &recordingMetadataCapture{}
	loop := newV1TestLoop(t, sink)
	loop.auditCapture = capture
	loop.current.APIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{
		GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main", GroupKind: "super"}},
	}
	loop.superTargetOutcomes = []superTargetOutcome{{
		GroupID: "group_proxy_other", Classification: superTargetProxyExhausted,
	}}
	err := &gatewaydispatch.UpstreamAttemptError{
		Message:          "上游暂时不可用",
		FailedAccountIDs: []string{"acc_upstream"},
		LastAttempt: &gatewaydispatch.UpstreamAttempt{
			AccountID:   "acc_upstream",
			UpstreamURL: "https://upstream.example/chat",
			Status:      http.StatusInternalServerError,
			HasStatus:   true,
			Message:     "上游 HTTP 500",
		},
	}
	if settled := loop.settleDispatchError(context.Background(), err); !settled {
		t.Fatal("超级分组上游耗尽必须在 settleDispatchError 内结算返回 true")
	}
	if len(sink.inputs) != 1 {
		t.Fatalf("failure responses=%d, want 1", len(sink.inputs))
	}
	input := sink.inputs[0]
	if input.ResponsePayload.Error.Code != "upstream_candidates_exhausted" {
		t.Fatalf("payload code=%q, want upstream_candidates_exhausted", input.ResponsePayload.Error.Code)
	}
	if input.Audit.Outcome != gatewaypreauth.AuditOutcomeUpstreamFailed {
		t.Fatalf("audit outcome=%q, want upstream_failed", input.Audit.Outcome)
	}
	if input.FailureScope != "upstream" {
		t.Fatalf("failureScope=%q, want upstream", input.FailureScope)
	}
}

// TestV1SuperTargetProxyExhaustionClassification 锁定 T331：超级分组的目标
// 耗尽分类必须先于通用 upstream_accounts_exhausted 预登记识别代理事实。
// 否则 switchToFallbackGroup 先记 upstream_exhausted（优先级更高），渲染阶段
// 的 proxy_exhausted 永远无法升级，审计会误判为 upstream_failed。用真实
// LastAttempt（本地 marker 与真实代理拨号失败两种）走完整 settleDispatchError。
func TestV1SuperTargetProxyExhaustionClassification(t *testing.T) {
	cases := []struct {
		name         string
		upstreamURL  string
		proxyFailure gatewaydispatch.ProxyFailureKind
		wantCode     string
	}{
		{name: "skipped", upstreamURL: "proxy:skipped", wantCode: "proxy_link_failed"},
		{name: "configured", upstreamURL: "proxy:configured", wantCode: "proxy_unavailable"},
		{name: "real-connect", upstreamURL: "https://upstream.example/chat", proxyFailure: gatewaydispatch.ProxyFailureConnect, wantCode: "proxy_link_failed"},
		{name: "real-tunnel", upstreamURL: "https://upstream.example/chat", proxyFailure: gatewaydispatch.ProxyFailureTunnel, wantCode: "proxy_link_failed"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sink := &recordingFailureSink{}
			capture := &recordingMetadataCapture{}
			loop := newV1TestLoop(t, sink)
			loop.auditCapture = capture
			loop.current.APIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{
				GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main", GroupKind: "super"}},
			}
			err := &gatewaydispatch.UpstreamAttemptError{
				Message:          "上游暂时不可用",
				FailedAccountIDs: []string{"acc_proxy"},
				LastAttempt: &gatewaydispatch.UpstreamAttempt{
					AccountID:    "acc_proxy",
					UpstreamURL:  testCase.upstreamURL,
					ProxyFailure: testCase.proxyFailure,
					Message:      "代理链路失败",
				},
			}
			if settled := loop.settleDispatchError(context.Background(), err); !settled {
				t.Fatal("代理耗尽必须在 settleDispatchError 内结算返回 true")
			}
			if len(loop.superTargetOutcomes) != 1 {
				t.Fatalf("superTargetOutcomes=%+v, want 1", loop.superTargetOutcomes)
			}
			if got := loop.superTargetOutcomes[0].Classification; got != superTargetProxyExhausted {
				t.Fatalf("classification=%q, want %q", got, superTargetProxyExhausted)
			}
			if len(sink.inputs) != 1 {
				t.Fatalf("failure responses=%d, want 1", len(sink.inputs))
			}
			input := sink.inputs[0]
			if input.ResponsePayload.Error.Code != "upstream_candidates_exhausted" {
				t.Fatalf("payload code=%q, want upstream_candidates_exhausted", input.ResponsePayload.Error.Code)
			}
			if input.Audit.Outcome != gatewaypreauth.AuditOutcomeProxyFailed {
				t.Fatalf("audit outcome=%q, want proxy_failed", input.Audit.Outcome)
			}
			if input.Audit.ErrorCode != testCase.wantCode {
				t.Fatalf("audit errorCode=%q, want %q", input.Audit.ErrorCode, testCase.wantCode)
			}
			if input.FailureScope != "proxy" {
				t.Fatalf("failureScope=%q, want proxy", input.FailureScope)
			}
		})
	}
}
