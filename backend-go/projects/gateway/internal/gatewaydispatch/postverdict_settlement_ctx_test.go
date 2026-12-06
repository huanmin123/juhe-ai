package gatewaydispatch

// BUG-0376 装配锁定：成功侧结算闭包与派发租约释放必须脱离请求生命周期。
// 历史缺陷形态：闭包捕获请求 ctx，客户端在响应期断连后，锁成功结算以
// context canceled 失败（生产 WARN gateway_account_lock_success_settlement_failed），
// 租约释放失败被吞、悬挂至 lease_until。本文件两层防护：
//  1. 行为用例——派发返回后取消请求 ctx（模拟客户端断连），结算闭包仍完成
//     且收到的 ctx 未处于 canceled；
//  2. 源码接线锁定——WithoutCancel 声明/消费计数固定，防止回退到请求 ctx。

import (
	"context"
	"os"
	"regexp"
	"sync"
	"testing"
)

// ctxRecordingLocks 只记录 CompleteSuccessAsync 的调用与收到的 ctx 状态，
// 其余方法委托内层 fake。
type ctxRecordingLocks struct {
	AccountLocks
	mu       sync.Mutex
	ctxErr   error
	complete int
}

func (f *ctxRecordingLocks) CompleteSuccessAsync(ctx context.Context, accountID, leaseID string, observation *AccountLockObservation) error {
	f.mu.Lock()
	f.ctxErr = ctx.Err()
	f.complete++
	f.mu.Unlock()
	return f.AccountLocks.CompleteSuccessAsync(ctx, accountID, leaseID, observation)
}

// snapshot 返回调用计数与 ctx 状态的一致性快照（读侧同样持锁，实现改为异步
// 结算时 -race 也不误报）。
func (f *ctxRecordingLocks) snapshot() (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.complete, f.ctxErr
}

func TestSuccessSettlementClosuresDetachedFromRequestContext(t *testing.T) {
	h := newW13g3Harness(t)
	server := sequentialServer(t, 0, 500)
	defer server.Close()
	h.driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, testAccounts("a-1"))
	rec := &ctxRecordingLocks{AccountLocks: h.locks}
	h.engine.Locks = rec
	ctx, cancel := context.WithCancel(context.Background())
	result, err := h.engine.FetchFirstAvailableUpstream(ctx, args)
	cancel() // 模拟响应提交后客户端断连：请求 ctx 进入 canceled
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if err := result.ConfirmAccountLockSuccess(); err != nil {
		t.Fatalf("已取消请求 ctx 下锁成功结算必须完成: %v", err)
	}
	complete, ctxErr := rec.snapshot()
	if complete != 1 || ctxErr != nil {
		t.Fatalf("锁成功结算须以未取消 ctx 恰执行一次：complete=%d ctxErr=%v", complete, ctxErr)
	}
	// 同闭包族的 Key 失败确认与成功记录在请求 ctx 取消后不得报错（effects
	// 未装配时为中性跳过，装配时 IO 已脱离请求生命周期）。
	if err := result.ConfirmSameAccountApiKeyFailures(); err != nil {
		t.Fatalf("Key 失败确认: %v", err)
	}
	if err := result.ConfirmAccountAPIKeySuccess(); err != nil {
		t.Fatalf("Key 成功记录: %v", err)
	}
}

func TestPostVerdictSettlementWithoutCancelWiring(t *testing.T) {
	outcomes, err := os.ReadFile("attemptoutcomes.go")
	if err != nil {
		t.Fatalf("读取 attemptoutcomes.go: %v", err)
	}
	source := string(outcomes)
	// 恰三处声明：OK 臂 + ReturnResponse 透传臂 + BUG-0379 交接后出口结算
	// helper（settleHandedOffKeyModelAttempt）。
	declared := regexp.MustCompile(`settleCtx := context\.WithoutCancel\(ctx\)`)
	if got := len(declared.FindAllString(source, -1)); got != 3 {
		t.Fatalf("attemptoutcomes.go 应恰有 3 处脱离声明，实际 %d", got)
	}
	// 恰 13 处出现：3 声明 + 10 消费（成功臂 7 闭包 + 透传臂锁确认 +
	// 交接后出口 helper 的 unknown / upstream_not_complete 两臂）。
	if got := len(regexp.MustCompile(`settleCtx`).FindAllString(source, -1)); got != 13 {
		t.Fatalf("结算闭包应恰 13 处引用脱离 ctx（3 声明 + 10 消费），实际 %d", got)
	}
	dispatch, err := os.ReadFile("upstreamdispatch.go")
	if err != nil {
		t.Fatalf("读取 upstreamdispatch.go: %v", err)
	}
	// 派发租约释放恰 2 处脱离：链面消费的释放闭包（BUG-0376）与引擎内
	// releaseActiveAccountLockLease（T302 复审 P2-7：引擎内清理 IO 同样不能
	// 随请求取消失效）；其余 Locks 调用保持请求 ctx（失败侧语义不变）。
	release := regexp.MustCompile(`ReleaseRetryLeaseAsync\(context\.WithoutCancel\(ctx\)`)
	if got := len(release.FindAllString(string(dispatch), -1)); got != 2 {
		t.Fatalf("upstreamdispatch.go 租约释放应恰 2 处脱离请求 ctx，实际 %d", got)
	}
}
