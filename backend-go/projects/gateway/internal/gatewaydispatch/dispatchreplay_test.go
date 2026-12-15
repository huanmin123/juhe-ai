package gatewaydispatch

// 2026-10-22 生产故障形态回放（调度慢失败直切与墙钟收尾修复设计 §7「回放」
// 行，PLAN-20261022T171949672Z），按 2026-12-15 来源回避记账裁决更新：
//   A 请求内慢失败直切不变——响应失败（完整 502）与真实传输失败（建连后断开）
//     在耗时 ≥ 阈值时都不预留同账户重试，直接轮换下一候选并输出审计；
//  B 跨请求来源回避只累计真实传输失败——完整 HTTP 响应失败（含慢 502、2xx
//     协议失败）只在请求内驱动直切/换号，不进入 PendingFailures；
//  C 成功交付按获胜账户清理既有避让并确认其余待确认失败（2026-12-15 裁决），
//     获胜账户自身早先的失败被成功交付取信跳过；诊断流量不记账不确认；
//  D 墙钟——时间缩放下预算充足，全程不出现 GatewayRequestWallBudgetExhaustedError。

import (
	"context"
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// dispatchReplay 是回放组合夹具：真实 gatewayclientip.Avoidance 记忆体跨请求
// 持有避让状态，每个请求新建 tracker（与生产 per-request 生命周期同构）；
// 记账回调与成功确认镜像 chain 层接线（clientIPAccountAvoidanceRememberFunc /
// confirmClientIPAccountAvoidanceAfterSuccess），诊断流量侧由真实的
// gatewayusage.IsAccountDiagnosticTrafficSource 过滤。
type dispatchReplay struct {
	engine     *Engine
	driver     *fakeDriver
	dispatcher *fakeFailureDispatcher
	avoidance  *gatewayclientip.Avoidance
	scope      gatewayclientip.AvoidanceScopeInput
	settings   gatewaySettingsType
	accounts   []AccountCandidate
}

func newDispatchReplay(t *testing.T, accounts []AccountCandidate) *dispatchReplay {
	t.Helper()
	engine, driver, dispatcher := newTestEngine(t)
	avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{})
	if err != nil {
		t.Fatalf("NewAvoidance: %v", err)
	}
	t.Cleanup(avoidance.Close)
	return &dispatchReplay{
		engine:     engine,
		driver:     driver,
		dispatcher: dispatcher,
		avoidance:  avoidance,
		scope: gatewayclientip.AvoidanceScopeInput{
			SystemAccountID: "system-1", GroupID: "group-1", APIKeyID: "apikey-1", ClientIP: "203.0.113.9",
		},
		settings: fastDispatchSettings(),
		accounts: accounts,
	}
}

// replayOutcome 汇总单次请求的可观察结果。
type replayOutcome struct {
	result         UpstreamDispatchResult
	tracker        *gatewayclientip.AvoidanceTracker
	audit          *retryBackoffMetadataAudit
	failedCalls    int64
	handleErrCalls int64
}

// dispatchOnce 派发一次请求：慢失败阈值按既有时间缩放手法取 50ms；诊断流量
// 不注入记账回调（与 chain 层同构）；拒绝任何墙钟拒启（场景 D）。
func (r *dispatchReplay) dispatchOnce(t *testing.T, trafficSource string, candidates []AccountCandidate) replayOutcome {
	t.Helper()
	args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":false}`), candidates)
	args.Settings.SameAccountRetryFastFailMaxMs = 50
	args.UsageContext.TrafficSource = trafficSource
	audit := newRetryBackoffMetadataAudit()
	args.AuditCapture = AuditCapture{Context: audit, Sink: &fakeAuditSink{}}
	tracker := r.avoidance.CreateAvoidanceTracker(r.scope)
	if !gatewayusage.IsAccountDiagnosticTrafficSource(trafficSource) {
		args.RememberUpstreamAttemptFailure = func(accountID string, failure gatewayclientip.AccountFailure) {
			r.avoidance.RememberPendingFailure(tracker, accountID, failure.AccountName, failure)
		}
	}
	failedBefore := r.dispatcher.handleFailedCalls.Load()
	handleErrBefore := r.dispatcher.handleErrorCalls.Load()
	result, err := r.engine.FetchFirstAvailableUpstream(context.Background(), args)
	var budgetErr *GatewayRequestWallBudgetExhaustedError
	if errorsAs(err, &budgetErr) {
		t.Fatalf("时间缩放下墙钟预算充足，不得出现墙钟拒启: %v", err)
	}
	if err != nil {
		t.Fatalf("FetchFirstAvailableUpstream: %v", err)
	}
	return replayOutcome{
		result:         result,
		tracker:        tracker,
		audit:          audit,
		failedCalls:    r.dispatcher.handleFailedCalls.Load() - failedBefore,
		handleErrCalls: r.dispatcher.handleErrorCalls.Load() - handleErrBefore,
	}
}

// confirmAfterSuccess 镜像 chain 层成功结算确认：诊断流量直接跳过，其余流量
// ConfirmAfterSuccessAsync 清除获胜账户既有记录并确认其余待确认失败。
func (r *dispatchReplay) confirmAfterSuccess(t *testing.T, trafficSource string, tracker *gatewayclientip.AvoidanceTracker, successAccountID string) {
	t.Helper()
	if gatewayusage.IsAccountDiagnosticTrafficSource(trafficSource) {
		return
	}
	if _, err := r.avoidance.ConfirmAfterSuccessAsync(context.Background(), tracker, successAccountID, &r.settings); err != nil {
		t.Fatalf("ConfirmAfterSuccessAsync: %v", err)
	}
}

// avoidanceFailureCount 读共享避让记忆体中该账号的 FailureCount（无记录为 0）。
func (r *dispatchReplay) avoidanceFailureCount(t *testing.T, accountID string) int {
	t.Helper()
	for _, row := range r.avoidance.SnapshotForTest() {
		if row.AccountID == accountID {
			return row.FailureCount
		}
	}
	return 0
}

// candidatesByAvoidance 用读侧内存路径 OrderAccountsByClientIPAccountAvoidance
// 按当前避让状态排候选序（「避让只在下一请求排序时读取」的生产读法）。
func (r *dispatchReplay) candidatesByAvoidance(t *testing.T) ([]AccountCandidate, gatewayclientip.AvoidanceOrderResult) {
	t.Helper()
	secrets := make([]gatewayruntimecache.OpenAIAccountSecret, 0, len(r.accounts))
	for _, account := range r.accounts {
		secrets = append(secrets, gatewayruntimecache.OpenAIAccountSecret{ID: account.ID, Priority: account.Priority})
	}
	ordered := r.avoidance.OrderAccountsByClientIPAccountAvoidance(secrets, r.scope, nil)
	byID := make(map[string]AccountCandidate, len(r.accounts))
	for _, account := range r.accounts {
		byID[account.ID] = account
	}
	candidates := make([]AccountCandidate, 0, len(ordered.Accounts))
	for _, secret := range ordered.Accounts {
		candidates = append(candidates, byID[secret.ID])
	}
	return candidates, ordered
}

// assertResponseDirectSwitchToHealthy 断言一次「a-0 完整响应慢失败直切 a-1
// 成功」的共有形态：终态落在 a-1 且 2xx、无同账户重试预留、带慢失败直切审计。
func assertResponseDirectSwitchToHealthy(t *testing.T, outcome replayOutcome, label string) {
	t.Helper()
	if outcome.result.Account.ID != "a-1" || !outcome.result.Response.OK() {
		t.Fatalf("%s: 慢失败应直切 a-1 成功, account = %s ok = %v", label, outcome.result.Account.ID, outcome.result.Response.OK())
	}
	if outcome.failedCalls != 1 || outcome.handleErrCalls != 0 {
		t.Fatalf("%s: 慢响应失败应走失败响应派发一次, failed = %d handleErr = %d", label, outcome.failedCalls, outcome.handleErrCalls)
	}
	if skips := outcome.audit.entries["same_account_retry_skipped_slow_failure"]; len(skips) != 1 {
		t.Fatalf("%s: 缺少慢失败直切审计, entries = %v", label, outcome.audit.entries)
	}
}

// assertTransportDirectSwitchToHealthy 断言一次「a-0 真实传输慢失败直切 a-1
// 成功」的共有形态：终态落在 a-1 且 2xx、请求错误派发一次、审计原因为传输失败。
func assertTransportDirectSwitchToHealthy(t *testing.T, outcome replayOutcome, label string) {
	t.Helper()
	if outcome.result.Account.ID != "a-1" || !outcome.result.Response.OK() {
		t.Fatalf("%s: 慢传输失败应直切 a-1 成功, account = %s ok = %v", label, outcome.result.Account.ID, outcome.result.Response.OK())
	}
	if outcome.failedCalls != 0 || outcome.handleErrCalls != 1 {
		t.Fatalf("%s: 慢传输失败应走请求错误派发一次, failed = %d handleErr = %d", label, outcome.failedCalls, outcome.handleErrCalls)
	}
	skips := outcome.audit.entries["same_account_retry_skipped_slow_failure"]
	if len(skips) != 1 || skips[0]["retryReason"] != "upstream_transport_failure" {
		t.Fatalf("%s: 缺少慢传输失败直切审计, entries = %v", label, outcome.audit.entries)
	}
}

// TestDispatchReplayCompleteResponseFailureDoesNotCountSourceAvoidance：完整
// HTTP 响应失败（慢 502）保留请求内直切，但连续两次请求都不进入跨请求来源
// 回避（2026-12-15 裁决：完整响应不是传输证据）。
func TestDispatchReplayCompleteResponseFailureDoesNotCountSourceAvoidance(t *testing.T) {
	// 三个候选同层、按派发优先序 a-0 → a-1 → a-2（fakeDegradation 按入参透传，
	// 照既有用例）。来源回避的沉底只在同一派发优先层内生效（gatewayclientip
	// 排序保层），与生产 trace 的三账户同层形态一致。
	accounts := testAccounts("a-0", "a-1", "a-2")
	failServer := slowFailServer(t, 120, http.StatusBadGateway)
	okServer := sequentialServer(t, 0, http.StatusBadGateway)
	spareServer := sequentialServer(t, 0, http.StatusBadGateway)
	replay := newDispatchReplay(t, accounts)
	replay.driver.urlByAccount = map[string][]string{
		"a-0": {failServer.URL + "/v1/chat/completions"},
		"a-1": {okServer.URL + "/v1/chat/completions"},
		"a-2": {spareServer.URL + "/v1/chat/completions"},
	}

	for request := 1; request <= 2; request += 1 {
		outcome := replay.dispatchOnce(t, gatewayusage.TrafficSourceGateway, accounts)
		assertResponseDirectSwitchToHealthy(t, outcome, "完整响应失败请求")
		if len(outcome.tracker.PendingFailures) != 0 {
			t.Fatalf("完整响应失败不得进入来源回避记账: %+v", outcome.tracker.PendingFailures)
		}
		replay.confirmAfterSuccess(t, gatewayusage.TrafficSourceGateway, outcome.tracker, outcome.result.Account.ID)
	}
	if snapshot := replay.avoidance.SnapshotForTest(); len(snapshot) != 0 {
		t.Fatalf("完整响应失败不得累计来源回避: %+v", snapshot)
	}
	if _, ordered := replay.candidatesByAvoidance(t); ordered.Applied {
		t.Fatalf("完整响应失败不得改变下一请求首选: %+v", ordered)
	}
}

// TestDispatchReplayTransportFailureAccumulatesSourceAvoidance：真实传输失败
// 两次确认后下一请求同层沉底；诊断流量不记账；全程只有失败账户进记账。
func TestDispatchReplayTransportFailureAccumulatesSourceAvoidance(t *testing.T) {
	accounts := testAccounts("a-0", "a-1", "a-2")
	dropServer := slowFailServer(t, 120, 0)
	okServer := sequentialServer(t, 0, http.StatusBadGateway)
	spareServer := sequentialServer(t, 0, http.StatusBadGateway)
	replay := newDispatchReplay(t, accounts)
	replay.driver.urlByAccount = map[string][]string{
		"a-0": {dropServer.URL + "/v1/chat/completions"},
		"a-1": {okServer.URL + "/v1/chat/completions"},
		"a-2": {spareServer.URL + "/v1/chat/completions"},
	}

	// 请求 1：a-0 建连后断开（120ms ≥ 50ms 阈值）→ 无同账户重试，直切 a-1
	// 成功；成功结算确认其余失败后 a-0 FailureCount==1（< 阈值 2，未沉底）。
	first := replay.dispatchOnce(t, gatewayusage.TrafficSourceGateway, accounts)
	assertTransportDirectSwitchToHealthy(t, first, "传输失败请求 1")
	if len(first.tracker.PendingFailures) != 1 || first.tracker.PendingFailures[0].AccountID != "a-0" {
		t.Fatalf("请求 1 结算点应记入 a-0 一条 pending: %+v", first.tracker.PendingFailures)
	}
	pending := first.tracker.PendingFailures[0]
	if pending.ErrorPhase != "upstream_request" || pending.StatusCode != nil {
		t.Fatalf("传输失败 pending 现场不符: %+v", pending)
	}
	if pending.Endpoint != dropServer.URL+"/v1/chat/completions" {
		t.Fatalf("请求 1 endpoint = %q", pending.Endpoint)
	}
	replay.confirmAfterSuccess(t, gatewayusage.TrafficSourceGateway, first.tracker, first.result.Account.ID)
	if len(first.tracker.PendingFailures) != 0 {
		t.Fatalf("请求 1 确认后 pending 应清空: %+v", first.tracker.PendingFailures)
	}
	if got := replay.avoidanceFailureCount(t, "a-0"); got != 1 {
		t.Fatalf("请求 1 确认后 FailureCount = %d, want 1", got)
	}
	if _, ordered := replay.candidatesByAvoidance(t); ordered.Applied || len(ordered.AvoidedAccountIDs) != 0 {
		t.Fatalf("FailureCount=1 低于阈值 2 不得沉底: %+v", ordered)
	}

	// 请求 2：a-0 再次传输失败 → 直切 a-1 成功 → FailureCount==2 达阈值，下一
	// 请求读侧沉底。
	second := replay.dispatchOnce(t, gatewayusage.TrafficSourceGateway, accounts)
	assertTransportDirectSwitchToHealthy(t, second, "传输失败请求 2")
	if len(second.tracker.PendingFailures) != 1 || second.tracker.PendingFailures[0].AccountID != "a-0" {
		t.Fatalf("请求 2 结算点应记入 a-0 一条 pending: %+v", second.tracker.PendingFailures)
	}
	replay.confirmAfterSuccess(t, gatewayusage.TrafficSourceGateway, second.tracker, second.result.Account.ID)
	if got := replay.avoidanceFailureCount(t, "a-0"); got != 2 {
		t.Fatalf("请求 2 确认后 FailureCount = %d, want 2", got)
	}
	avoidedOrder, ordered := replay.candidatesByAvoidance(t)
	if !ordered.Applied || len(ordered.AvoidedAccountIDs) != 1 || ordered.AvoidedAccountIDs[0] != "a-0" {
		t.Fatalf("请求 2 确认后应沉底 a-0: %+v", ordered)
	}
	if avoidedOrder[0].ID != "a-1" || avoidedOrder[len(avoidedOrder)-1].ID != "a-0" {
		t.Fatalf("沉底排序不符: %v", accountIDs(avoidedOrder))
	}

	// 穿插探针/诊断流量：带 a-0 真实传输失败但不记账不确认——FailureCount 不变
	//（诊断流量不进记账，正常号与避让计数零扰动）。
	beforeDiagnostic := replay.avoidanceFailureCount(t, "a-0")
	diagnostic := replay.dispatchOnce(t, gatewayusage.TrafficSourceManualAccountTest, accounts)
	if diagnostic.result.Account.ID != "a-1" || diagnostic.handleErrCalls != 1 {
		t.Fatalf("诊断请求应经 a-0 传输失败后直切 a-1: account=%s handleErr=%d", diagnostic.result.Account.ID, diagnostic.handleErrCalls)
	}
	if len(diagnostic.tracker.PendingFailures) != 0 {
		t.Fatalf("诊断流量不得记账: %+v", diagnostic.tracker.PendingFailures)
	}
	replay.confirmAfterSuccess(t, gatewayusage.TrafficSourceManualAccountTest, diagnostic.tracker, diagnostic.result.Account.ID)
	if got := replay.avoidanceFailureCount(t, "a-0"); got != beforeDiagnostic {
		t.Fatalf("诊断流量不得进记账: FailureCount = %d, want %d", got, beforeDiagnostic)
	}

	// 请求 3：a-0 被避让沉底——按读侧沉底序派发，首次尝试直接是 a-1
	//（attempted accounts 不含 a-0：a-0 上游只会慢失败，若被尝试必然产生
	// 失败分类调用），成功交付。
	third := replay.dispatchOnce(t, gatewayusage.TrafficSourceGateway, avoidedOrder)
	if third.result.Account.ID != "a-1" || !third.result.Response.OK() {
		t.Fatalf("请求 3 首次尝试应直接落 a-1 成功, account = %s ok = %v", third.result.Account.ID, third.result.Response.OK())
	}
	if third.failedCalls != 0 || third.handleErrCalls != 0 {
		t.Fatalf("请求 3 不得触达 a-0（零失败分类）, failed = %d, handleErr = %d", third.failedCalls, third.handleErrCalls)
	}
	if len(third.tracker.PendingFailures) != 0 {
		t.Fatalf("请求 3 无失败尝试, pending 应为空: %+v", third.tracker.PendingFailures)
	}
	replay.confirmAfterSuccess(t, gatewayusage.TrafficSourceGateway, third.tracker, third.result.Account.ID)

	// 全程收尾：只有 a-0 进记账（两次前台传输失败，诊断不计数），a-1/a-2 正常
	// 号零扰动；终态全部在墙钟预算内达成（dispatchOnce 内逐请求断言）。
	snapshot := replay.avoidance.SnapshotForTest()
	if len(snapshot) != 1 || snapshot[0].AccountID != "a-0" || snapshot[0].FailureCount != 2 || !snapshot[0].Active {
		t.Fatalf("终态 snapshot = %+v", snapshot)
	}
}

// TestDispatchReplaySameAccountRetrySuccessDoesNotCountSourceAvoidance：快 502
// 触发同账户重试并恢复成功——完整响应失败不进入跨请求来源回避，成功账户
// 自身也不被计失败。
func TestDispatchReplaySameAccountRetrySuccessDoesNotCountSourceAvoidance(t *testing.T) {
	accounts := testAccounts("a-0")
	retryServer := sequentialServer(t, 1, http.StatusBadGateway)
	replay := newDispatchReplay(t, accounts)
	replay.driver.urlByAccount = map[string][]string{
		"a-0": {retryServer.URL + "/v1/chat/completions"},
	}

	outcome := replay.dispatchOnce(t, gatewayusage.TrafficSourceGateway, accounts)
	if outcome.result.Account.ID != "a-0" || !outcome.result.Response.OK() {
		t.Fatalf("同账户重试应恢复成功, account = %s ok = %v", outcome.result.Account.ID, outcome.result.Response.OK())
	}
	if outcome.failedCalls != 1 {
		t.Fatalf("首字快失败应保留同账户重试, failed = %d", outcome.failedCalls)
	}
	if len(outcome.tracker.PendingFailures) != 0 {
		t.Fatalf("完整响应失败不得进入来源回避记账: %+v", outcome.tracker.PendingFailures)
	}
	replay.confirmAfterSuccess(t, gatewayusage.TrafficSourceGateway, outcome.tracker, outcome.result.Account.ID)
	if snapshot := replay.avoidance.SnapshotForTest(); len(snapshot) != 0 {
		t.Fatalf("重试恢复不得累计来源回避: %+v", snapshot)
	}
}
