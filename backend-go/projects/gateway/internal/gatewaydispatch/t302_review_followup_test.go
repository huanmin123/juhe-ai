package gatewaydispatch

// 批次 5a 独立复审 P2-1..P2-4 的行为回归：
//   - P2-1：媒体创建域全 RPM 容量失败恢复「等到最近重置点」，不退化为
//     500ms 轮询（轮询会放大 RPM 拒绝指标与 Redis 读）；
//   - P2-2：容量等待入口发现请求级真实出站预算已满时直接返回截断终态，
//     不再先等待或让链面多走一次后备分组 preflight；
//   - P2-3：预算已满时不再预约同账户重试（避免无意义等待/审计）；
//   - P2-4：服务端预算交接的容量终态不进入 post-cycle 抑制复查，避免
//     RPM lastAttempt 被 account:locally_suppressed 覆盖。

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// t302RPMRecoveringStore 在 resetAtMs 前以纯 RPM 满拒绝，之后放行——用于
// 区分「等到重置点」与「短退避轮询」。
type t302RPMRecoveringStore struct {
	resetAtMs int64
	calls     atomic.Int64
}

func (s *t302RPMRecoveringStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *t302RPMRecoveringStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *t302RPMRecoveringStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func (s *t302RPMRecoveringStore) TryAcquireAsync(_ context.Context, _ string, _ int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	s.calls.Add(1)
	if gatewayupstream.NowMs() < s.resetAtMs {
		return ConcurrencySlot{
			Acquired:     false,
			Current:      0,
			Limit:        4,
			Lane:         options.Lane,
			RPMLimit:     1,
			RPMCurrent:   1,
			RPMResetAtMs: s.resetAtMs,
		}, nil
	}
	return ConcurrencySlot{Acquired: true, Current: 1, Limit: 4, Lane: options.Lane, Release: func() {}, MarkFirstOutput: func() {}}, nil
}

func (s *t302RPMRecoveringStore) ConsumeRPM(context.Context, string, int) (bool, int, int64, error) {
	return true, 1, 0, nil
}

// TestT302MediaAllRPMWaitsForResetNotPolling（P2-1）：WaitForRecoverableFailures
// 与 CapacityWaitSingleRound 均为 false（媒体创建域形态）且容量失败全为 RPM：
// 单次等待取最近重置点，重置后一次重试成功——调用次数保持 2；若退化为 5ms
// 短退避轮询，则会在 60ms 内产生十余次容量拒绝。
func TestT302MediaAllRPMWaitsForResetNotPolling(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	store := &t302RPMRecoveringStore{resetAtMs: gatewayupstream.NowMs() + 60}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := testAccounts("a-1")[0]
	account.RPMLimit = 1
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.WaitForRecoverableFailures = false
	args.CapacityWaitSingleRound = false
	args.Settings.GatewayAttemptStartMinWindowMs = 0
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(400, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination

	started := time.Now()
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("重置后重试应成功: %v", err)
	}
	if result.Account.ID != "a-1" || !result.Response.OK() {
		t.Fatalf("结果 = %s status=%d", result.Account.ID, result.Response.Status())
	}
	if result.Response != nil && result.Response.Body != nil {
		_ = result.Response.Body.Close()
	}
	if got := store.calls.Load(); got > 4 {
		t.Fatalf("全 RPM 应等到重置点后一次重试，容量探测次数 = %d（短退避轮询）", got)
	}
	if elapsed < 40*time.Millisecond {
		t.Fatalf("全 RPM 必须等待到重置点附近，elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 1 {
		t.Fatalf("重置后恰好 1 次出站, got %d", got)
	}
}

// TestT302CapacityWaitStopsWhenRequestBudgetExhausted（P2-2）：a-1 容量失败、
// a-2 用掉最后一次真实出站后，整池尾部的容量等待必须识别预算已满并直接返回
// 截断终态（stage=capacity_wait），不再等待下一轮。
func TestT302CapacityWaitStopsWhenRequestBudgetExhausted(t *testing.T) {
	// 400 不是同账户重试的瞬态状态：a-2 真实出站后直接跳过账户，请求走到
	// 整池尾部容量等待（若用 5xx 会先命中 P2-3 的同账户重试预算门）。
	failServer, outbound := t302CountingServer(t, http.StatusBadRequest)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	engine.Config.RequestRealAttemptLimit = 1
	store := &t302SelectiveCapacityStore{rejectAccounts: map[string]struct{}{"a-1": {}}}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {failServer.URL + "/v1/chat/completions"},
	}
	first := multiKeyTestAccount("a-1", "key-a1")
	first.RPMLimit = 10
	second := multiKeyTestAccount("a-2", "key-a2")
	second.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{first, second})
	args.WaitForRecoverableFailures = true
	args.CapacityWaitSingleRound = false
	args.Settings.SameAccountRetryFastFailMaxMs = 60_000
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(5_000, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}

	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("整池尾部应返回请求级截断终态, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "account:request_attempt_limit_exhausted" {
		t.Fatalf("截断 marker = %#v", attemptErr.LastAttempt)
	}
	if got := outbound.Load(); got != 1 {
		t.Fatalf("最后预算内恰好 1 次真实出站, got %d", got)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("容量等待入口必须在预算已满时立即截断, elapsed=%v", elapsed)
	}
	entries := audit.entries["request_real_attempt_limit_exhausted"]
	foundCapacityWait := false
	for _, entry := range entries {
		if stage, _ := entry["stage"].(string); stage == "capacity_wait" {
			foundCapacityWait = true
		}
	}
	if !foundCapacityWait {
		t.Fatalf("截断审计必须来自 capacity_wait 阶段: %v", entries)
	}
}

// TestT302SameAccountRetrySkippedWhenRequestBudgetExhausted（P2-3）：最后一次
// 允许的真实发送返回瞬态 500 时，不得再预约同账户重试（不写
// same_account_retry_dispatch、不等待重试间隔），直接由尝试循环头截断。
func TestT302SameAccountRetrySkippedWhenRequestBudgetExhausted(t *testing.T) {
	failServer, outbound := t302CountingServer(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	engine.Config.RequestRealAttemptLimit = 1
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	driver.urlByAccount = map[string][]string{"a-1": {failServer.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{multiKeyTestAccount("a-1", "key-a", "key-b")})
	args.Settings.TemporaryUnschedulableRetryIntervalSeconds = 1
	args.Settings.SameAccountRetryFastFailMaxMs = 60_000
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}

	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("预算已满必须返回截断终态, got %v", err)
	}
	if got := outbound.Load(); got != 1 {
		t.Fatalf("恰好 1 次真实出站, got %d", got)
	}
	if entries := audit.entries["same_account_retry_dispatch"]; len(entries) != 0 {
		t.Fatalf("预算已满不得预约同账户重试: %v", entries)
	}
	skips := audit.entries["same_account_retry_skipped_request_attempt_limit"]
	if len(skips) != 1 {
		t.Fatalf("缺少预算门审计: %v", audit.entries)
	}
	if reason, _ := skips[0]["reason"].(string); reason != "request_attempt_limit_exhausted" {
		t.Fatalf("预算门审计 reason = %v", skips[0])
	}
}

// handoffMixedStore 对 a-2 以并发满拒绝、对 a-1 以 RPM 满拒绝（并置位
// rejected），两个账户都留在整池里供 post-cycle 复查。
type handoffMixedStore struct {
	rejected *atomic.Bool
}

func (s *handoffMixedStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *handoffMixedStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *handoffMixedStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func (s *handoffMixedStore) TryAcquireAsync(_ context.Context, accountID string, _ int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	switch accountID {
	case "a-2":
		return ConcurrencySlot{Acquired: false, Current: 4, Limit: 4, Lane: options.Lane}, nil
	case "a-1":
		s.rejected.Store(true)
		return ConcurrencySlot{
			Acquired:     false,
			Current:      0,
			Limit:        4,
			Lane:         options.Lane,
			RPMLimit:     options.RPMLimit,
			RPMCurrent:   options.RPMLimit,
			RPMResetAtMs: gatewayupstream.NowMs() + 60_000,
		}, nil
	}
	return ConcurrencySlot{Acquired: true, Current: 1, Limit: 4, Lane: options.Lane, Release: func() {}, MarkFirstOutput: func() {}}, nil
}

// handoffAllSuppress 在观察容量拒绝后，把 post-cycle 多账户复查整池判为
// 本地抑制（全屏蔽），用于验证 handoff 容量终态不被覆盖。
type handoffAllSuppress struct {
	rejected *atomic.Bool
}

func (h *handoffAllSuppress) FilterAsync(_ context.Context, accounts []AccountCandidate, _ SuppressionFilterOptions) (SuppressionFilterResult, error) {
	if h.rejected != nil && h.rejected.Load() && len(accounts) > 1 {
		return SuppressionFilterResult{
			AllSuppressed:          true,
			SuppressedCount:        len(accounts),
			SuppressedAccountIDs:   accountIDs(accounts),
			AcquiredHalfOpenLeases: []HalfOpenLease{},
		}, nil
	}
	return SuppressionFilterResult{Accounts: accounts, AcquiredHalfOpenLeases: []HalfOpenLease{}}, nil
}

func (h *handoffAllSuppress) ResolveLocalSuppressionFilter(_ context.Context, input LocalSuppressionPreflightInput) (*SuppressionFilterResult, bool, error) {
	result := localSuppressionBypassResult(input.Accounts)
	return &result, false, nil
}

// TestT302HandoffCapacityKeepsRPMLastAttempt（P2-4）：容量失败 + 服务端预算
// 已交接时，RPM lastAttempt 必须在 handoff 出口直接收口；若继续进入
// post-cycle 抑制复查，all-suppressed 出口会把终态改写成
// account:locally_suppressed（503）。
func TestT302HandoffCapacityKeepsRPMLastAttempt(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	rejected := &atomic.Bool{}
	engine.Concurrency = &handoffMixedStore{rejected: rejected}
	engine.Suppression = &handoffAllSuppress{rejected: rejected}
	driver.urlByAccount = map[string][]string{
		"a-1": {server.URL + "/v1/chat/completions"},
		"a-2": {server.URL + "/v1/chat/completions"},
	}
	first := testAccounts("a-1")[0]
	first.RPMLimit = 10
	// a-2 并发满先失败、a-1 RPM 满后失败：lastAttempt 恢复为 RPM。
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{testAccounts("a-2")[0], first})
	args.WaitForRecoverableFailures = true
	args.CapacityWaitSingleRound = false
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(5, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}
	time.Sleep(10 * time.Millisecond)

	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("handoff 应返回容量终态, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "rpm:limit" {
		t.Fatalf("handoff 容量终态必须是 RPM marker, got %#v", attemptErr.LastAttempt)
	}
	if attemptErr.LastAttempt.RetryAfterMs <= 0 {
		t.Fatalf("RPM marker 必须携带 RetryAfterMs, got %d", attemptErr.LastAttempt.RetryAfterMs)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("handoff 路径不允许出站, got %d", got)
	}
	if entries := audit.entries["local_account_suppression_dispatch_exhausted"]; len(entries) != 0 {
		t.Fatalf("handoff 容量终态不得进入本地抑制终态: %v", entries)
	}
}
