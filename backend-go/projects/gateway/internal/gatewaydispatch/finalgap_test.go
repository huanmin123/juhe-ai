package gatewaydispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

func TestGeminiRequestEndpointFamily(t *testing.T) {
	// generateContent 动作端点。
	generate := gatewaypreauth.NewGatewayRequest(httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2:generateContent", nil))
	if family := GatewayRequestEndpointFamily(generate); family != "generate_content" {
		t.Fatalf("family = %q", family)
	}
	// models 列表端点不算族。
	models := gatewaypreauth.NewGatewayRequest(httptest.NewRequest(http.MethodPost, "/v1beta/models", nil))
	if family := GatewayRequestEndpointFamily(models); family != "" {
		t.Fatalf("models family = %q", family)
	}
}

// ---------------------------------------------------------------------------
// 上游尝试循环的请求级真实出站预算（C308-1 改写）
// ---------------------------------------------------------------------------

func TestDispatchCrossAccountAttemptsConsumeRequestAttemptCount(t *testing.T) {
	var outbound atomic.Int64
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outbound.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"rate_limit_exceeded"}}`))
	}))
	defer failServer.Close()
	engine, driver, _ := newTestEngine(t)
	engine.FailureDispatcher = &skipAccountFailureDispatcher{}
	engine.Config.RequestRealAttemptLimit = 2
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {failServer.URL + "/v1/chat/completions"},
		"a-3": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1", "a-2", "a-3"))
	// 429 虽是瞬态状态，但预算测试要求每账户恰一次真实出站：关闭快失败
	// 同账户重试窗口。
	args.Settings.SameAccountRetryFastFailMaxMs = 0
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	// 请求级真实出站上限=2（多 key 退役后账户内无换 Key，跨账户消耗同一
	// 预算）：前两个账户各发送一次后，第三个账户在发送点被 check-and-increment
	// 拒绝，按请求级预算终态截断。
	if !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("第三次发送必须被请求级预算截断, got %+v", attemptErr)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "account:request_attempt_limit_exhausted" {
		t.Fatalf("预算截断 marker 不符, got %#v", attemptErr.LastAttempt)
	}
	if outbound.Load() != 2 {
		t.Fatalf("恰好 2 次真实出站, got %d", outbound.Load())
	}
}

// TestFetchWallBudgetCoordinationErrorText: 协调预算错误文案与代码。
func TestFetchWallBudgetCoordinationErrorText(t *testing.T) {
	harness := newAttemptErrorHarness(t)
	harness.input.signal = func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}()
	abortErr := &UpstreamRequestAbortedError{Message: "请求已取消"}
	_, kind, stop, err := harness.errorContext(testAccounts("a-1")[0], abortErr, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if kind != errorKindRethrow || stop.rethrown != abortErr {
		t.Fatalf("kind=%v rethrown=%v", kind, stop.rethrown)
	}
}

// leaseSuppression 在账户级过滤时发放 half-open 租约。
type leaseSuppression struct {
	lease    fakeHalfOpenLease
	released *bool
}

func (l leaseSuppression) FilterAsync(_ context.Context, accounts []AccountCandidate, options SuppressionFilterOptions) (SuppressionFilterResult, error) {
	if !options.AcquireHalfOpenLease {
		return localSuppressionBypassResult(accounts), nil
	}
	release := func() (bool, error) {
		if l.released != nil {
			*l.released = true
		}
		return true, nil
	}
	lease := countedHalfOpenLease{generation: nil, releaseFn: release}
	result := localSuppressionBypassResult(accounts)
	result.AcquiredHalfOpenLeases = []HalfOpenLease{lease}
	return result, nil
}

func (l leaseSuppression) ResolveLocalSuppressionFilter(ctx context.Context, input LocalSuppressionPreflightInput) (*SuppressionFilterResult, bool, error) {
	result := localSuppressionBypassResult(input.Accounts)
	return &result, false, nil
}

// countedHalfOpenLease 用注入的释放函数实现租约。
type countedHalfOpenLease struct {
	generation *int64
	releaseFn  func() (bool, error)
}

func (c countedHalfOpenLease) RuntimeKey() string             { return "rk:lease" }
func (c countedHalfOpenLease) Generation() *int64             { return c.generation }
func (c countedHalfOpenLease) Release() (bool, error)         { return c.releaseFn() }
func (c countedHalfOpenLease) CompleteSuccess() (bool, error) { return true, nil }

// TestDispatchReturnResponseReleasesHalfOpenLease: 账户级过滤发放的 half-open
// 租约经结果闭包释放。
func TestDispatchReturnResponseReleasesHalfOpenLease(t *testing.T) {
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"rate_limit_exceeded"}}`))
	}))
	defer failServer.Close()
	engine, driver, _ := newTestEngine(t)
	engine.FailureDispatcher = &returnResponseDispatcher{}
	released := false
	engine.Suppression = leaseSuppression{released: &released}
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.AllowPrecheckHalfOpen = false
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if !result.ReleaseHalfOpenLease() {
		t.Fatal("租约释放应返回 true")
	}
	if !released {
		t.Fatal("租约释放函数未被调用")
	}
}
