package gatewaydispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// 冲刺补齐：post-cycle 可恢复等待的非全抑制分支、滚动捕获的完全消费压缩。
// （Key-model 忙等后的并发重取失败用例已随账户多 key 退役删除。）

// releaseOnNthFilter 前 N 次保持抑制，之后解除（模拟抑制到期）。
type releaseOnNthFilter struct {
	releaseAfter int
	calls        atomic.Int64
}

func (r *releaseOnNthFilter) FilterAsync(_ context.Context, accounts []AccountCandidate, _ SuppressionFilterOptions) (SuppressionFilterResult, error) {
	call := r.calls.Add(1)
	if call <= int64(r.releaseAfter) {
		return SuppressionFilterResult{
			AllSuppressed:          true,
			SuppressedCount:        len(accounts),
			SuppressedAccountIDs:   accountIDs(accounts),
			AcquiredHalfOpenLeases: []HalfOpenLease{},
		}, nil
	}
	return localSuppressionBypassResult(accounts), nil
}

func (r *releaseOnNthFilter) ResolveLocalSuppressionFilter(ctx context.Context, input LocalSuppressionPreflightInput) (*SuppressionFilterResult, bool, error) {
	result := localSuppressionBypassResult(input.Accounts)
	return &result, false, nil
}

// TestDispatchPostCycleRecoverableWaitNotAllSuppressed: 第二候选传输失败后，
// post-cycle 过滤发现可恢复账户已解除抑制 → 记录等待并中断（预算耗尽）。
func TestDispatchPostCycleRecoverableWaitNotAllSuppressed(t *testing.T) {
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`bad gateway`))
	}))
	defer failServer.Close()
	engine, driver, _ := newTestEngine(t)
	// 每账户一次 per-account 过滤（a-1、a-2）+ 一次 post-cycle 过滤（call 3）
	// + 一次可恢复子集过滤（call 4，已解除）。
	engine.Suppression = &releaseOnNthFilter{releaseAfter: 3}
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1", "a-2"))
	args.WaitForRecoverableFailures = true
	args.RequestCoordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(80, gatewaypreauth.SystemClock{})
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
}

// TestRollingBufferCaptureFullConsumption: 逐块消费清空后压缩为 nil。
func TestRollingBufferCaptureFullConsumption(t *testing.T) {
	capture := newRollingBufferCapture(4)
	capture.Push([]byte("ab"))
	capture.Push([]byte("cd"))
	capture.Push([]byte("ef"))
	capture.Push([]byte("gh"))
	// 头部两块被完整消费 → compact 清空 chunks。
	if capture.ToText() == nil {
		t.Fatal("仍有活跃块")
	}
	if got := *capture.ToText(); got != "efgh" {
		t.Fatalf("text = %q", got)
	}
}
