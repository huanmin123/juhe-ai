package gatewaydispatch

// C308-1（账户内 API Key 故障隔离设计「64 次真实上游 attempt 安全上限」）与
// T302（AI 账户每分钟请求上限设计 §5.2：容量等待墙钟/切组语义/重扫过滤）的
// 行为级回归。全部走 fake 端口与 httptest 计数上游，无真实 PG/Redis。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// t302CountingServer 按固定状态码应答并计数真实出站（200 走成功 JSON，其余走
// 错误 JSON）。
func t302CountingServer(t *testing.T, status int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"id":"chatcmpl-ok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":{"message":"upstream down","type":"server_error","code":"upstream_error"}}`))
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

// t302SelectiveCapacityStore 对集合内账户恒拒绝（并发容量满），其余账户走
// t161 计数存储（acquire/refund/consume 全量计数，支撑 RPM 方程断言）。
type t302SelectiveCapacityStore struct {
	t161RPMCountingStore
	rejectAccounts map[string]struct{}
	rejectCalls    atomic.Int64
}

func (s *t302SelectiveCapacityStore) TryAcquireAsync(ctx context.Context, accountID string, concurrencyLimit int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	if _, rejected := s.rejectAccounts[accountID]; rejected {
		s.rejectCalls.Add(1)
		return ConcurrencySlot{Acquired: false, Current: 4, Limit: 4, Lane: options.Lane}, nil
	}
	return s.t161RPMCountingStore.TryAcquireAsync(ctx, accountID, concurrencyLimit, options)
}

// t302RPMFullStore 恒以「纯 RPM 满、并发有余量」拒绝（设计 §5.1 归属 rpm），
// 且重置点落在远端（默认 60s 后），用于证明等待被墙钟裁剪。
type t302RPMFullStore struct {
	calls atomic.Int64
}

func (s *t302RPMFullStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *t302RPMFullStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *t302RPMFullStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func (s *t302RPMFullStore) TryAcquireAsync(_ context.Context, _ string, _ int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	s.calls.Add(1)
	return ConcurrencySlot{
		Acquired:     false,
		Current:      1,
		Limit:        4,
		Lane:         options.Lane,
		RPMLimit:     2,
		RPMCurrent:   2,
		RPMResetAtMs: gatewayupstream.NowMs() + 60_000,
	}, nil
}

// ---------------------------------------------------------------------------
// A：全请求 64 次真实上游 attempt 安全上限（C308-1）
// ---------------------------------------------------------------------------

// TestC308SixtySixKeyAccountStopsAtRealAttemptLimit：66 Key 单账户按池顺序唯一
// 尝试，恰好 64 次真实出站后请求级预算截断；未尝试的 Key 不产生额外出站。
func TestC308SixtySixKeyAccountStopsAtRealAttemptLimit(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	engine.Config.RequestRealAttemptLimit = 64
	keys := make([]string, 0, 66)
	for i := 0; i < 66; i++ {
		keys = append(keys, "key-"+int64ToString(int64(i)))
	}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{multiKeyTestAccount("a-1", keys...)})
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	if !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("第 65 次发送必须被请求级预算截断, got %+v", attemptErr)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "account:request_attempt_limit_exhausted" {
		t.Fatalf("预算截断 marker 不符, got %#v", attemptErr.LastAttempt)
	}
	if got := outbound.Load(); got != 64 {
		t.Fatalf("恰好 64 次真实出站, got %d", got)
	}
	if got := args.RequestCoordination.RequestAttemptTracker.Snapshot().RealOutboundAttempts; got != 64 {
		t.Fatalf("tracker RealOutboundAttempts = %d, want 64", got)
	}
	// 预算终态不携带候选排除集（引擎只回 Message/LastAttempt/AttemptBudgetExhausted）：
	// 截断不扩大排除集，未尝试的 2 把 Key 保持未知（APIKeyEffects 未装配也无从
	// 写入共享态）。
	if len(attemptErr.FailedAccountIDs) != 0 {
		t.Fatalf("FailedAccountIDs = %v, want 空（截断不扩大排除集）", attemptErr.FailedAccountIDs)
	}
}

// TestC308HundredSingleKeyAccountsStopAtRealAttemptLimit：100 个单 Key 账户，
// 恰好 64 次出站后截断，第 65 个账户未发送（不在排除集）。
func TestC308HundredSingleKeyAccountsStopAtRealAttemptLimit(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	engine.Config.RequestRealAttemptLimit = 64
	ids := make([]string, 0, 100)
	for i := 0; i < 100; i++ {
		ids = append(ids, "a-"+int64ToString(int64(i)))
	}
	urls := map[string][]string{}
	for _, id := range ids {
		urls[id] = []string{server.URL + "/v1/chat/completions"}
	}
	driver.urlByAccount = urls
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts(ids...))
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected UpstreamAttemptError, got %v", err)
	}
	if !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("第 65 个账户必须在发送点被请求级预算截断, got %+v", attemptErr)
	}
	if got := outbound.Load(); got != 64 {
		t.Fatalf("恰好 64 次真实出站, got %d", got)
	}
	for _, id := range attemptErr.FailedAccountIDs {
		if id == "a-64" {
			t.Fatalf("第 65 个账户 a-64 未尝试，不得进入排除集: %v", attemptErr.FailedAccountIDs)
		}
	}
}

// TestC308RealAttemptBudgetPersistsAcrossEngineCalls：同一 coordination 连续两次
// FetchFirstAvailableUpstream（模拟链面切组后继续同一请求），第一次用满预算，
// 第二次 0 次出站并直接返回截断——请求级预算跨引擎轮次持久。
func TestC308RealAttemptBudgetPersistsAcrossEngineCalls(t *testing.T) {
	failServer, outbound := t302CountingServer(t, http.StatusInternalServerError)
	okServer := sequentialServer(t, 0, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	engine.Config.RequestRealAttemptLimit = 2
	driver.urlByAccount = map[string][]string{
		"a-1":      {failServer.URL + "/v1/chat/completions"},
		"a-ok-alt": {okServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{multiKeyTestAccount("a-1", "key-a", "key-b")})
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("第一次 Fetch 应恰好用满 2 次预算后截断, got %v", err)
	}
	if got := outbound.Load(); got != 2 {
		t.Fatalf("第一次 Fetch 恰好 2 次出站, got %d", got)
	}
	// 第二次 Fetch：换健康账户（模拟切组后的后备分组），同一 coordination。
	args2 := args
	args2.Accounts = testAccounts("a-ok-alt")
	args2.WaitForRecoverableFailures = true
	beforeOutbound := outbound.Load()
	_, err = engine.FetchFirstAvailableUpstream(context.Background(), args2)
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("第二次 Fetch 必须 0 次出站直接返回截断, got %v", err)
	}
	if got := outbound.Load() - beforeOutbound; got != 0 {
		t.Fatalf("第二次 Fetch 不允许任何出站, got %d", got)
	}
	if got := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(); got != 2 {
		t.Fatalf("请求级计数保持 2, got %d", got)
	}
}

// TestC308RealAttemptLimitBoundaries：limit=1 一次发送后不再有第二次；
// limit=2 恰好两次；limit=1 且一次成功发送时请求正常完成（预算只拦发送）。
func TestC308RealAttemptLimitBoundaries(t *testing.T) {
	failServer, failOutbound := t302CountingServer(t, http.StatusInternalServerError)
	okServer, okOutbound := t302CountingServer(t, http.StatusOK)

	// limit=1：第一把 Key 发送失败后轮换，第二把 Key 在发送点被拒。
	engine, driver, _ := newTestEngine(t)
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	engine.Config.RequestRealAttemptLimit = 1
	driver.urlByAccount = map[string][]string{"a-1": {failServer.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{multiKeyTestAccount("a-1", "key-a", "key-b")})
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("limit=1 必须在第二次发送前截断, got %v", err)
	}
	if got := failOutbound.Load(); got != 1 {
		t.Fatalf("limit=1 恰好 1 次出站, got %d", got)
	}

	// limit=2：恰好两次出站。
	engine2, driver2, _ := newTestEngine(t)
	engine2.FailureDispatcher = &tryNextKeyDispatcher{}
	engine2.Config.RequestRealAttemptLimit = 2
	driver2.urlByAccount = map[string][]string{"a-1": {failServer.URL + "/v1/chat/completions"}}
	args2 := fastDispatchArgs(t, req, []AccountCandidate{multiKeyTestAccount("a-1", "key-a", "key-b", "key-c")})
	_, err = engine2.FetchFirstAvailableUpstream(context.Background(), args2)
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("limit=2 必须在第三次发送前截断, got %v", err)
	}
	if got := failOutbound.Load(); got != 3 { // 1（上一段）+ 2
		t.Fatalf("limit=2 累计出站 = %d, want 3", got)
	}

	// limit=1 且首次发送成功：请求正常完成，预算只拦超限发送。
	engine3, driver3, _ := newTestEngine(t)
	engine3.Config.RequestRealAttemptLimit = 1
	driver3.urlByAccount = map[string][]string{"a-ok": {okServer.URL + "/v1/chat/completions"}}
	args3 := fastDispatchArgs(t, req, testAccounts("a-ok"))
	result, err := engine3.FetchFirstAvailableUpstream(context.Background(), args3)
	if err != nil {
		t.Fatalf("limit=1 的首次成功发送不应被截断: %v", err)
	}
	if !result.Response.OK() {
		t.Fatalf("status = %d", result.Response.Status())
	}
	if got := okOutbound.Load(); got != 1 {
		t.Fatalf("成功路径恰好 1 次出站, got %d", got)
	}
	if got := args3.RequestCoordination.RequestAttemptTracker.Snapshot().RealOutboundAttempts; got != 1 {
		t.Fatalf("成功路径 tracker 计数 = %d, want 1", got)
	}
}

// TestC308KeyModelBusyDoesNotConsumeRequestBudget：Key 模型前台 busy 属于未出
// 站出口，不消耗请求级真实出站预算。limit=2、两次 busy + 两次真实发送后应
// 恰好 2 次出站并在第 3 次发送前截断；若把 busy 计入预算，第二次发送就会被
// 截断（outbound 只剩 1）。
func TestC308KeyModelBusyDoesNotConsumeRequestBudget(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	engine.Config.KeyModelForegroundQueuePollMs = 5
	engine.Config.RequestRealAttemptLimit = 2
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{
		"a-1": {
			gatewayaccounteffects.AttemptPreparationBusy,
			gatewayaccounteffects.AttemptPreparationAdmitted,
			gatewayaccounteffects.AttemptPreparationBusy,
			gatewayaccounteffects.AttemptPreparationAdmitted,
		},
	}}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{multiKeyTestAccount("a-1", "key-a", "key-b", "key-c", "key-d")})
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("两次真实发送后应在下一次发送前截断, got %v", err)
	}
	if got := outbound.Load(); got != 2 {
		t.Fatalf("busy 不得消耗预算：真实出站 = %d, want 2", got)
	}
	if got := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(); got != 2 {
		t.Fatalf("tracker 真实出站计数 = %d, want 2（busy 不计）", got)
	}
}

// TestC308RPMConsumeRejectionDoesNotConsumeRequestBudget：槽内第二次出站前的
// RPM 消费拒绝属于未出站出口，不得消耗请求级真实出站预算。limit=2，a-1 首次
// 真实发送后同账户重试被 RPM 拒绝，a-2 仍必须能发送第 2 次并成功；若 RPM 拒绝
// 被计入预算，a-2 会在发送前被截断（outbound 只剩 1、终态误报预算截断）。
func TestC308RPMConsumeRejectionDoesNotConsumeRequestBudget(t *testing.T) {
	failServer, _ := countUpstream(t, http.StatusInternalServerError)
	okServer := sequentialServer(t, 0, http.StatusOK)
	t.Cleanup(okServer.Close)
	engine, driver, _ := newTestEngine(t)
	engine.Config.RequestRealAttemptLimit = 2
	store := &t161RPMCountingStore{rejectAccount: "a-1"}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {okServer.URL + "/v1/chat/completions"},
	}
	first := testAccounts("a-1")[0]
	first.RPMLimit = 10
	second := testAccounts("a-2")[0]
	second.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{first, second})
	args.Settings.SameAccountRetryFastFailMaxMs = 60_000
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("RPM 消费拒绝未出站，不得阻断 a-2 的真实发送: %v", err)
	}
	if result.Account.ID != "a-2" {
		t.Fatalf("应选中 a-2, got %s", result.Account.ID)
	}
	if result.Response != nil && result.Response.Body != nil {
		_ = result.Response.Body.Close()
	}
	if got := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(); got != 2 {
		t.Fatalf("tracker 真实出站计数 = %d, want 2（RPM 拒绝不计）", got)
	}
}

// ---------------------------------------------------------------------------
// B：T302 容量等待墙钟上界、切组语义与重扫过滤
// ---------------------------------------------------------------------------

// TestC308EngineEntryStopsWhenBudgetAlreadyExhausted：响应层重派后再次进入
// 引擎时预算已满——入口必须直接返回预算终态，不得先经过容量/抑制/熔断/Key 池
// 等本地出口，否则链面会按普通错误切后备分组或进入等待（T302 复审 P1-1）。
func TestC308EngineEntryStopsWhenBudgetAlreadyExhausted(t *testing.T) {
	_, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.RequestRealAttemptLimit = 2
	// 候选在进入尝试循环前就会被本地出口拦下（无可用上游 URL → 账户级跳过）：
	// 没有入口截断时返回的是普通本地失败，链面会继续切后备分组/等待。
	driver.urlByAccount = map[string][]string{"a-ok": {}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-ok"))
	for i := 0; i < 2; i++ {
		if allowed, _ := args.RequestCoordination.RequestAttemptTracker.TryRecordRealOutboundAttempt(2); !allowed {
			t.Fatalf("预置预算第 %d 次失败", i+1)
		}
	}
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("入口应直接返回预算终态, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "account:request_attempt_limit_exhausted" {
		t.Fatalf("入口预算终态 marker = %#v", attemptErr.LastAttempt)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("入口预算截断不得出站, got %d", got)
	}
}

// TestT302CapacityWaitShortBackoffLetsFallbackGroupServe：多分组主组饱和且
// WaitForRecoverableFailures=false——引擎只做一轮短退避即返回 UpstreamAttemptError
// （不等到 RPM/重置点、不耗尽墙钟），同一 coordination 换健康账户立即成功，
// 证明链面 switchToFallbackGroup 先切组可用。
func TestT302CapacityWaitShortBackoffLetsFallbackGroupServe(t *testing.T) {
	okServer, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	// 关闭逐账户并发短等（预算 0 = 不等待），注入 5ms 整池短退避。
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	store := &t302SelectiveCapacityStore{rejectAccounts: map[string]struct{}{"a-1": {}}}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{
		"a-1": {okServer.URL + "/v1/chat/completions"},
		"a-2": {okServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.WaitForRecoverableFailures = false
	args.CapacityWaitSingleRound = true
	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("主组饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("多分组短退避切组语义必须在墙钟内返回, elapsed=%v", elapsed)
	}
	if got := store.rejectCalls.Load(); got != 1 {
		t.Fatalf("多分组单轮切组只允许本轮尝试一次容量失败, rejectCalls=%d", got)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("主组饱和阶段不允许出站, got %d", got)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "concurrency:limit" {
		t.Fatalf("既有容量终态 marker 不变, got %#v", attemptErr.LastAttempt)
	}
	// T302 复审 N-1/P1：多分组单轮出口必须导出容量失败账户，链面切组未成时
	// 才能回到本组按完整等待语义恢复。
	foundRecoverable := false
	for _, accountID := range attemptErr.RecoverableAccountIDs {
		if accountID == "a-1" {
			foundRecoverable = true
		}
	}
	if !foundRecoverable {
		t.Fatalf("单轮出口 RecoverableAccountIDs = %v, want contains a-1", attemptErr.RecoverableAccountIDs)
	}
	// 同 coordination 第二次 Fetch（模拟链面换健康后备组）成功。
	args2 := args
	args2.Accounts = testAccounts("a-2")
	args2.WaitForRecoverableFailures = true
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args2)
	if err != nil {
		t.Fatalf("健康后备组应成功: %v", err)
	}
	if result.Account.ID != "a-2" {
		t.Fatalf("应选中 a-2, got %s", result.Account.ID)
	}
	if result.Response != nil && result.Response.Body != nil {
		_ = result.Response.Body.Close()
	}
	if got := outbound.Load(); got != 1 {
		t.Fatalf("切组后恰好 1 次出站, got %d", got)
	}
}

// TestT302CapacityWaitClippedByTinyWallBudget：WaitForRecoverableFailures=true 且
// 墙钟可决策预算极小（预算早已用尽）——单次等待被裁剪到 <=0，立即结束整池，
// 不挂起到 60s 重置点或 5s 服务端预算。
func TestT302CapacityWaitClippedByTinyWallBudget(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	engine.Concurrency = &t302RPMFullStore{}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.WaitForRecoverableFailures = true
	coordination := newTestCoordination(t)
	tinyWall, wallErr := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
		RequestAcceptedAtMs: gatewayupstream.NowMs() - 60_000,
		BudgetMs:            ptrInt64(60_000),
	}, nil)
	if wallErr != nil {
		t.Fatalf("tiny wall budget: %v", wallErr)
	}
	coordination.GatewayRequestWallBudget = tinyWall
	args.RequestCoordination = coordination
	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("容量饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "rpm:limit" {
		t.Fatalf("RPM 终态 marker 不变, got %#v", attemptErr.LastAttempt)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("极小墙钟必须裁剪等待（否则会等到 5s 服务端预算或 60s 重置点）, elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("等待裁剪路径不允许出站, got %d", got)
	}
	// T302 复审 P0：墙钟裁剪出口不得导出可恢复账户——重入引擎仍会在同一
	// 边界立即裁剪，链面强制等待臂只会空转；按容量终态直接结算。
	if len(attemptErr.RecoverableAccountIDs) != 0 {
		t.Fatalf("墙钟裁剪出口 RecoverableAccountIDs = %v, want empty", attemptErr.RecoverableAccountIDs)
	}
}

// TestT302CapacityPathTreatsNilWallBudgetAsInfinite：容量路径上 nil wall budget
// 视为无限，等待只受服务端预算约束——单分组（WaitForRecoverableFailures=true）
// 按重置点语义等待至服务端预算交接，不 panic、快速收口（仅覆盖容量等待路径；
// 尝试循环的墙钟断言另有既有用例）。
func TestT302CapacityPathTreatsNilWallBudgetAsInfinite(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	engine.Concurrency = &t302RPMFullStore{}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.WaitForRecoverableFailures = true
	coordination := newTestCoordination(t)
	coordination.GatewayRequestWallBudget = nil
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(80, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination
	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("容量饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if elapsed >= 2*time.Second || elapsed < 40*time.Millisecond {
		t.Fatalf("nil wall budget 应按服务端预算（80ms）等待后交接, elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("纯等待路径不允许出站, got %d", got)
	}
}

// TestT302MediaCapacityWaitNotShortCircuited：媒体创建域
// WaitForRecoverableFailures=false（不等可恢复失败），但容量等待不属于该豁免；
// CapacityWaitSingleRound=false 时必须按既有预算持续等待到服务端预算交接，
// 而不是一轮短退避后直接返回容量终态（T302 复审 P0-2）。用并发容量失败驱动，
// 与全 RPM「等重置点」语义（见 P2-1 用例）解耦。
func TestT302MediaCapacityWaitNotShortCircuited(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	store := &t302SelectiveCapacityStore{rejectAccounts: map[string]struct{}{"a-1": {}}}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.WaitForRecoverableFailures = false
	args.CapacityWaitSingleRound = false
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(80, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination
	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("容量饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if elapsed < 40*time.Millisecond || elapsed >= 2*time.Second {
		t.Fatalf("媒体域容量等待应持续到服务端预算（80ms）交接, elapsed=%v", elapsed)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "concurrency:limit" {
		t.Fatalf("媒体域容量终态 marker 不变, got %#v", attemptErr.LastAttempt)
	}
	if got := store.rejectCalls.Load(); got < 2 {
		t.Fatalf("容量等待不得在一轮短退避后短路, rejectCalls=%d", got)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("纯等待路径不允许出站, got %d", got)
	}
}

// TestT302CapacityExitRestoresRPMLastAttemptOverLocalSkips：容量尾部单轮退出
// 前若后续候选留下本地跳过标记（Key 池不可用/准备失败等），必须把 lastAttempt
// 恢复为最后的容量失败，否则 RPM 终态会被渲染成 503 而非 429（T302 复审 P1-2）。
func TestT302CapacityExitRestoresRPMLastAttemptOverLocalSkips(t *testing.T) {
	server, _ := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	engine.KeyModel = errorKeyModelAdmission{}
	engine.Config.KeyModelForegroundQueuePollMs = 1
	engine.Concurrency = &rpmFullStore{rpmFullAccountID: "a-1", rpmResetAtMs: gatewayupstream.NowMs() + 60_000}
	driver.urlByAccount = map[string][]string{
		"a-1": {server.URL + "/v1/chat/completions"},
		"a-2": {server.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	// a-1 带 RPM 上限（纯 RPM 满拒绝）；a-2 必须是可解析 Key 模型能力的
	// 厂商账户，否则准备阶段被禁用、不会留下本地跳过标记。
	first := multiKeyTestAccount("a-1", "key-a1")
	first.RPMLimit = 10
	second := multiKeyTestAccount("a-2", "key-a2", "key-a3")
	second.RPMLimit = 10
	args := fastDispatchArgs(t, req, []AccountCandidate{first, second})
	args.WaitForRecoverableFailures = false
	args.CapacityWaitSingleRound = true
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(50, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("混合池应返回 UpstreamAttemptError, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "rpm:limit" {
		t.Fatalf("容量退出必须恢复 RPM lastAttempt, got %#v", attemptErr.LastAttempt)
	}
	if attemptErr.LastAttempt.RetryAfterMs <= 0 {
		t.Fatalf("RPM lastAttempt 必须携带 RetryAfterMs, got %d", attemptErr.LastAttempt.RetryAfterMs)
	}
}

// TestT302RPMResetBeyondWallReturnsImmediately：纯 RPM 失败且最近重置点晚于
// 墙钟可决策窗口时，等待不可能在墙钟内等到容量恢复，应直接返回容量终态而不是
// 睡满剩余决策窗口（T302 复审 P2-6）。
func TestT302RPMResetBeyondWallReturnsImmediately(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	engine.Concurrency = &t302RPMFullStore{}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.WaitForRecoverableFailures = true
	args.CapacityWaitSingleRound = false
	args.Settings.GatewayAttemptStartMinWindowMs = 0
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(5_000, gatewaypreauth.SystemClock{})
	wallBudget, wallErr := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
		RequestAcceptedAtMs: gatewayupstream.NowMs() - 10_000,
		BudgetMs:            ptrInt64(12_500), // 剩余 2.5s − 2s 保留 = 0.5s < 60s 重置
	}, nil)
	if wallErr != nil {
		t.Fatalf("wall budget: %v", wallErr)
	}
	coordination.GatewayRequestWallBudget = wallBudget
	args.RequestCoordination = coordination
	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("容量饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "rpm:limit" {
		t.Fatalf("RPM 终态 marker 不变, got %#v", attemptErr.LastAttempt)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("重置点晚于墙钟时应立即返回，不得睡满决策窗口, elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("等待裁剪路径不允许出站, got %d", got)
	}
}

// TestT302RescanSkipsLocalExhaustedAccounts：混合池 [容量失败 a-1, 空 URL 本地
// 跳过 a-2]——整池重扫在占槽前跳过 a-2（acquire 计数保持 1、不再空耗），a-1
// 跨轮继续重试；审计 metadata 每轮至多一条；RPM 计数方程不增（t161 store）。
func TestT302RescanSkipsLocalExhaustedAccounts(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5, 5}
	store := &t302SelectiveCapacityStore{rejectAccounts: map[string]struct{}{"a-1": {}}}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{
		"a-1": {server.URL + "/v1/chat/completions"},
		"a-2": {}, // 空 URL：候选在出站前本地跳过（登记本地耗尽集合）
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1", "a-2"))
	args.WaitForRecoverableFailures = true
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(50, gatewaypreauth.SystemClock{})
	args.RequestCoordination = coordination
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("混合池最终应耗尽失败, got %v", err)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("本场景不应有真实出站, got %d", got)
	}
	acquires, consumes := store.counts()
	_, _, refunds := store.countsWithRefunds()
	if acquires != 1 || consumes != 0 || refunds != 1 {
		t.Fatalf("a-2 应恰好 1 次占位 + 1 次退还、0 次消费：acquire=%d consume=%d refund=%d", acquires, consumes, refunds)
	}
	if got := acquires + consumes - refunds; got != int(outbound.Load()) {
		t.Fatalf("RPM 计数方程 = %d, 实际出站 = %d", got, outbound.Load())
	}
	if store.rejectCalls.Load() < 2 {
		t.Fatalf("容量失败账户应跨整池轮次继续重试, rejectCalls=%d", store.rejectCalls.Load())
	}
	skips := audit.entries["gateway_dispatch_rescan_skipped_local_exhausted"]
	if len(skips) == 0 {
		t.Fatalf("缺少重扫跳过审计, entries=%v", audit.entries)
	}
	if want := int(store.rejectCalls.Load()) - 1; len(skips) != want {
		t.Fatalf("重扫跳过审计应每轮至多一条且仅从第二轮起出现: entries=%d rejectCalls=%d want=%d", len(skips), store.rejectCalls.Load(), want)
	}
	for _, entry := range skips {
		ids, ok := entry["accountIds"].([]string)
		if !ok || len(ids) != 1 || ids[0] != "a-2" {
			t.Fatalf("重扫跳过审计口径不符: %v", entry)
		}
	}
}

// TestT302RPMResetWithinStartGateReturnsImmediately（N-2）：全 RPM 等待必须把
// 尝试启动门槛算进墙钟窗口。重置点 1s 后、墙钟可决策窗口约 10s、启动门槛
// 30s：等待到重置点后没有足够窗口发起尝试，应立即按容量终态返回，而不是
// 白等 1s 再返回墙钟终态。
func TestT302RPMResetWithinStartGateReturnsImmediately(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	store := &t302RPMRecoveringStore{resetAtMs: gatewayupstream.NowMs() + 1_000}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := testAccounts("a-1")[0]
	account.RPMLimit = 1
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.WaitForRecoverableFailures = true
	args.Settings.GatewayAttemptStartMinWindowMs = 30_000
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(60_000, gatewaypreauth.SystemClock{})
	wall, wallErr := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
		RequestAcceptedAtMs: gatewayupstream.NowMs() - 30_000,
		BudgetMs:            ptrInt64(62_500),
	}, nil)
	if wallErr != nil {
		t.Fatalf("wall budget: %v", wallErr)
	}
	coordination.GatewayRequestWallBudget = wall
	args.RequestCoordination = coordination

	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("容量饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "rpm:limit" {
		t.Fatalf("RPM 终态 marker 不变, got %#v", attemptErr.LastAttempt)
	}
	if elapsed >= 400*time.Millisecond {
		t.Fatalf("重置点加启动门槛超出墙钟窗口时必须立即返回, elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("无窗口路径不允许出站, got %d", got)
	}
}

// TestT302CandidateEntryStopsWhenRequestBudgetExhausted（N-3）：预算在本次
// 引擎调用内被前一候选用满后，下一候选必须在进入抑制复查、代理与并发/亲和
// owner 短等之前截断。此前只在尝试循环头检查，预算满的请求仍会先等最多
// 1.2s/2s 才返回。
func TestT302CandidateEntryStopsWhenRequestBudgetExhausted(t *testing.T) {
	failServer, outbound := t302CountingServer(t, http.StatusBadRequest)
	engine, driver, _ := newTestEngine(t)
	engine.Config.RequestRealAttemptLimit = 1
	store := &t302SelectiveCapacityStore{rejectAccounts: map[string]struct{}{"a-2": {}}}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{testAccounts("a-1")[0], testAccounts("a-2")[0]})
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}

	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("候选入口应返回请求级截断终态, got %v", err)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("候选入口必须在并发等待前截断, elapsed=%v", elapsed)
	}
	if got := store.rejectCalls.Load(); got != 0 {
		t.Fatalf("预算已满不得再尝试占并发槽, rejectCalls=%d", got)
	}
	if got := outbound.Load(); got != 1 {
		t.Fatalf("仅预算内 1 次真实出站, got %d", got)
	}
	entries := audit.entries["request_real_attempt_limit_exhausted"]
	foundCandidateEntry := false
	for _, entry := range entries {
		if stage, _ := entry["stage"].(string); stage == "candidate_entry" {
			foundCandidateEntry = true
		}
	}
	if !foundCandidateEntry {
		t.Fatalf("截断审计必须来自 candidate_entry 阶段: %v", entries)
	}
}

// allowThenSuppress 首次候选过滤放行（让一次真实出站消耗预算），后续整池
// 复查判为全部抑制，用于把执行推到 suppression_wait 预算门前。
type allowThenSuppress struct {
	calls atomic.Int64
}

func (f *allowThenSuppress) FilterAsync(_ context.Context, accounts []AccountCandidate, _ SuppressionFilterOptions) (SuppressionFilterResult, error) {
	if f.calls.Add(1) == 1 {
		return SuppressionFilterResult{Accounts: accounts, AcquiredHalfOpenLeases: []HalfOpenLease{}}, nil
	}
	return SuppressionFilterResult{
		Accounts:               nil,
		AllSuppressed:          true,
		SuppressedCount:        len(accounts),
		SuppressedAccountIDs:   accountIDs(accounts),
		AcquiredHalfOpenLeases: []HalfOpenLease{},
	}, nil
}

func (f *allowThenSuppress) ResolveLocalSuppressionFilter(_ context.Context, input LocalSuppressionPreflightInput) (*SuppressionFilterResult, bool, error) {
	result := localSuppressionBypassResult(input.Accounts)
	return &result, false, nil
}

// TestT302SuppressionWaitStopsWhenRequestBudgetExhausted（N-3）：最后一张真实
// 出站票在候选中用完后，post-cycle 抑制复查前必须先截断，不能进入
// FilterAsync/ WaitForState 等待。
func TestT302SuppressionWaitStopsWhenRequestBudgetExhausted(t *testing.T) {
	failServer, outbound := t302CountingServer(t, http.StatusBadRequest)
	engine, driver, _ := newTestEngine(t)
	engine.Config.RequestRealAttemptLimit = 1
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	suppression := &allowThenSuppress{}
	engine.Suppression = suppression
	driver.urlByAccount = map[string][]string{"a-1": {failServer.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, testAccounts("a-1"))
	args.WaitForRecoverableFailures = true
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}

	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) || !attemptErr.AttemptBudgetExhausted {
		t.Fatalf("抑制复查前应返回请求级截断终态, got %v", err)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("抑制等待门必须在等待前截断, elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 1 {
		t.Fatalf("仅预算内 1 次真实出站, got %d", got)
	}
	if got := suppression.calls.Load(); got != 1 {
		t.Fatalf("预算已满不得再进入 post-cycle FilterAsync, calls=%d", got)
	}
	entries := audit.entries["request_real_attempt_limit_exhausted"]
	foundStage := false
	for _, entry := range entries {
		if stage, _ := entry["stage"].(string); stage == "suppression_wait" {
			foundStage = true
		}
	}
	if !foundStage {
		t.Fatalf("截断审计必须来自 suppression_wait 阶段: %v", entries)
	}
}

// TestT302RPMResetPlusStartGateEqualsWallReturnsImmediately（N-2 等号边界）：
// 「重置点 + 启动门槛」恰好等于墙钟可决策窗口时，等待到重置点后只剩零余量，
// 必须按同一裁剪立即返回；边界用 >= 而不是 >。
func TestT302RPMResetPlusStartGateEqualsWallReturnsImmediately(t *testing.T) {
	server, outbound := t302CountingServer(t, http.StatusOK)
	engine, driver, _ := newTestEngine(t)
	engine.Config.AccountConcurrencyRetryBudgetMs = 0
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{5, 5, 5}
	engine.Concurrency = &t302RPMRecoveringStore{resetAtMs: gatewayupstream.NowMs() + 1_000}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := testAccounts("a-1")[0]
	account.RPMLimit = 1
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.WaitForRecoverableFailures = true
	args.Settings.GatewayAttemptStartMinWindowMs = 30_000
	coordination := newTestCoordination(t)
	coordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(60_000, gatewaypreauth.SystemClock{})
	acceptedAtMs := gatewayupstream.NowMs() - 30_000
	wall, wallErr := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
		RequestAcceptedAtMs: acceptedAtMs,
		// 剩余 33s − 最终响应保留 2s = 31s；重置点(1s)+启动门槛(30s) 恰好 31s。
		BudgetMs: ptrInt64(63_000),
	}, nil)
	if wallErr != nil {
		t.Fatalf("wall budget: %v", wallErr)
	}
	coordination.GatewayRequestWallBudget = wall
	args.RequestCoordination = coordination

	started := time.Now()
	_, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	elapsed := time.Since(started)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("容量饱和应返回 UpstreamAttemptError, got %v", err)
	}
	if elapsed >= 400*time.Millisecond {
		t.Fatalf("等号边界必须立即返回, elapsed=%v", elapsed)
	}
	if got := outbound.Load(); got != 0 {
		t.Fatalf("无窗口路径不允许出站, got %d", got)
	}
}
