package gatewaydispatch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// 收尾补齐：codex 归一化输入/指令、管道检查缓冲、有限读取变体、
// 确认电路下的传输失败换 Key、取消信号的容量分支。
// zeroChunkReader 先返回 0,nil 再 EOF（触发 n==0 continue 分支）。
type zeroChunkReader struct {
	zero bool
}

func (z *zeroChunkReader) Read([]byte) (int, error) {
	if !z.zero {
		z.zero = true
		return 0, nil
	}
	return 0, io.EOF
}

func TestReadUpstreamBodyLimitedVariants(t *testing.T) {
	// 零字节块跳过且无 StartedAt 时不算首字节。
	result, err := ReadUpstreamBodyLimited(context.Background(), &zeroChunkReader{}, LimitedBodyReadInput{
		Signal: context.Background(),
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.FirstByteMs != nil {
		t.Fatal("无 StartedAt 不产生首字节耗时")
	}
	// closeReader 对非 Closer 的 reader 是 no-op。
	if err := closeReader(struct{ io.Reader }{}); err != nil {
		t.Fatalf("closeReader: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 确认电路下的传输失败换 Key（attemptoutcomes 确认质量分支）
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// 取消信号与容量分支
// ---------------------------------------------------------------------------

func TestPrepareDispatchAccountsClientIPAbortedSignal(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	policy := gatewayruntimecache.GroupSchedulingPolicy{}
	engine.Concurrency = &mapBackedConcurrencyStore{current: map[string]int{}}
	engine.Affinity = &fakeAffinity{}
	clientIP := &configurableClientIPConcurrency{enabled: true, acquired: true}
	engine.ClientIPConcurrency = clientIP
	input := dispatchPreparationInput(t, testAccounts("a-1"))
	input.GroupAccess = ordinaryGroupAccess(&policy)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	input.Signal = canceled
	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("PrepareDispatchAccounts: %v", err)
	}
	if result.Outcome != gatewaypreauth.CandidateOutcomeCompleted {
		t.Fatalf("取消信号应直接完成, got %s", result.Outcome)
	}
	if clientIP.released.Load() != 1 {
		t.Fatalf("取消后必须释放已获取的 IP 槽, released=%d", clientIP.released.Load())
	}
}

// ---------------------------------------------------------------------------
// 失败响应处理中取消信号 → 同账户重试等待中止
// ---------------------------------------------------------------------------

// cancelingFailureDispatcher 在失败响应处理后取消请求信号。
type cancelingFailureDispatcher struct {
	fakeFailureDispatcher
	cancel context.CancelFunc
}

func (c *cancelingFailureDispatcher) HandleFailedUpstreamResponse(ctx context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	c.cancel()
	return FailedUpstreamResponseResult{
		Action:      FailedResponseActionSkipAccount,
		LastAttempt: input.LastAttempt,
	}, nil
}

func TestReserveSameAccountRetrySecondWaitAbortedBySignal(t *testing.T) {
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream down","type":"server_error","code":"upstream_error"}}`))
	}))
	defer failServer.Close()
	engine, driver, _ := newTestEngine(t)
	locks := &scriptedLocks{acquireResults: []LockLeaseAcquire{
		{Allowed: true, LeaseID: "lease-1", WaitMs: 5},
	}}
	engine.Locks = locks
	ctx, cancel := context.WithCancel(context.Background())
	engine.FailureDispatcher = &cancelingFailureDispatcher{cancel: cancel}
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.Signal = ctx
	_, err := engine.FetchFirstAvailableUpstream(ctx, args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	// 失败响应处理后取消：第二等待 aborted → 放弃预留 → 跳过账户。
	if locks.calls.Load() != 1 {
		t.Fatalf("锁租约调用 = %d", locks.calls.Load())
	}
	if locks.consumeCalls.Load() != 0 {
		t.Fatalf("中止后不应消耗租约, consume = %d", locks.consumeCalls.Load())
	}
	cancel()
}
