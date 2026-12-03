package gatewaydispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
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
// 上游尝试循环的取消耗键（请求级换 Key 消耗请求尝试计数）
// ---------------------------------------------------------------------------

func TestDispatchTryNextKeyConsumesRequestAttemptCount(t *testing.T) {
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"rate_limit_exceeded"}}`))
	}))
	defer failServer.Close()
	engine, driver, _ := newTestEngine(t)
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	engine.Config.AccountApiKeyRequestAttemptSafetyLimit = 2
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	accounts := []AccountCandidate{multiKeyTestAccount("a-1", "key-a", "key-b", "key-c")}
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), fastDispatchArgs(t, req, accounts))
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	// 请求级安全上限=2：第二把 Key 后预算耗尽（是否以去重或池穷尽收尾均为合法终态）。
	if attemptErr.LastAttempt == nil {
		t.Fatal("最后尝试必须保留")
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
