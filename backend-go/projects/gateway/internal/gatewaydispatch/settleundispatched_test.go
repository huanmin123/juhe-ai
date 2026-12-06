package gatewaydispatch

// BUG-0379（T303/T306）：未派发出口的电路确认句柄与 Key 模型前台许可兜底
// 结算。修复前：候选在并发槽拒绝、RPM 槽内拒绝、Key 池不可用、去重拒绝、
// 锁行读失败、取消等「已准备未出站」出口直接丢弃句柄/许可——确认租约悬挂
// 约 30 分钟（confirmationLeaseDurationMs），期间同 scope 只能取得 observer
// 句柄，SUSPECT 无法按真实确认探测升级 OPEN；前台许可与续租 goroutine 残留。
// 测试断言：出口真实到达（审计 metadata 标签）后同 scope 能再次取得确认
// 句柄（租约已按 unknown 中性结算释放；被占时 PrepareAttempt 返回的是
// Dispatchable + observer）、「已选中」路径不结算（所有权随结果转出链面）、
// 派发前锁行读失败按未观察到锁行继续派发（M4 口径）并把原始错误写入审计。
//
// SUSPECT 的确认间隔与 unknown 结算退避在真实 settings 下为秒级：测试注入
// 1ms 退避 settings 并用可控时钟推进跨过退避窗，不依赖真实 sleep。容量类
// 出口会进入整池 post-cycle 容量等待重扫：用毫秒级 ServerRetryBudget 让等
// 待轮快速耗尽 handoff。Key 池不可用出口用无关 holder 身份预录 Key 指纹
// （入口按账户级过滤不命中 holder，候选仍进入派发窗口），单轮请求直达目标
// 出口；去重拒绝出口由「第一轮确认尝试 500 → 按请求换 Key → 第二轮同 scope
// 注册被拒」的轮换构造驱动（同请求内第二次确认注册必须经一次真实失败才会
// 到达，纯预录会先被入口过滤剔除）。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// mutableClock 是引擎电路 store/service 共享的可控时钟：测试显式推进毫秒
// 值跨过退避窗，不依赖 sleep 或墙钟。
type mutableClock struct {
	value atomic.Int64
}

func (c *mutableClock) now() int64 { return c.value.Load() }

func (c *mutableClock) advance(ms int64) { c.value.Add(ms) }

// circuitTestSettings 返回 1ms 级退避设置，让 SUSPECT 确认间隔与 unknown
// 结算退避在测试时钟下立即可重试。
func circuitTestSettings() gatewaycircuit.Settings {
	return gatewaycircuit.Settings{
		AccountCircuitBackoffMs:                        []int64{1, 1, 1, 1, 1, 1, 1, 1, 1},
		AccountCircuitSuspectConfirmationIntervalMs:    1,
		AccountCircuitRecoverySuccessThreshold:         3,
		AccountCircuitRecoveryCanaryIntervalMs:         1,
		AccountCircuitEscalationDistinctScopeThreshold: 3,
		AccountCircuitEscalationWindowMs:               10 * 60_000,
	}
}

// newCircuitWiredEngine 装配带真实 gatewaycircuit 内存 store 的引擎（其余
// 端口沿用 newTestEngine 的 fake），返回可控时钟供退避推进。
func newCircuitWiredEngine(t *testing.T) (*Engine, *fakeDriver, *fakeFailureDispatcher, *gatewaycircuit.CircuitService, *gatewaycircuit.MemoryStore, *mutableClock) {
	t.Helper()
	clock := &mutableClock{}
	clock.value.Store(gatewayupstream.NowMs())
	nowFunc := func() int64 { return clock.now() }
	memoryStore, err := gatewaycircuit.NewMemoryStore(gatewaycircuit.MemoryStoreOptions{
		Capacity: 1024,
		Now:      nowFunc,
		Settings: circuitTestSettings(),
	})
	if err != nil {
		t.Fatalf("内存电路 store 构造失败：%v", err)
	}
	circuits, err := gatewaycircuit.NewCircuitService(memoryStore, gatewaycircuit.ServiceOptions{
		Now:      nowFunc,
		Settings: circuitTestSettings(),
	})
	if err != nil {
		t.Fatalf("电路服务构造失败：%v", err)
	}
	engine, driver, dispatcher := newTestEngine(t)
	engine.Circuits = circuits
	return engine, driver, dispatcher, circuits, memoryStore, clock
}

// circuitTestAccount 构造能通过电路 scope 解析的候选。DispatchRevision 保持
// nil，Key 模型准入 disabled，使电路句柄不被「准入互斥」前置结算，兜底路径
// 可被独立观察。
func circuitTestAccount(id string) AccountCandidate {
	account := testAccounts(id)[0]
	account.VendorCode = "gpt"
	account.ProtocolCode = "openai"
	account.ProtocolVersion = "v1"
	return account
}

// shortRetryBudgetArgs 返回毫秒级容量等待预算的请求参数，让 post-cycle 容量
// 等待轮在毫秒级耗尽，测试不依赖真实 sleep。
func shortRetryBudgetArgs(t *testing.T, req *gatewaypreauth.GatewayRequest, accounts []AccountCandidate) FetchFirstAvailableUpstreamArgs {
	t.Helper()
	args := fastDispatchArgs(t, req, accounts)
	args.RequestCoordination.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(30, gatewaypreauth.SystemClock{})
	return args
}

// markAccountSuspect 把账户推进 SUSPECT：CLOSED 观察者句柄上报一次传输失败
// （gatewaycircuit 请求侧建立 SUSPECT 的既有路径），随后推进时钟跨过 SUSPECT
// 确认间隔，使下一次 PrepareAttempt 能取得确认租约。
func markAccountSuspect(t *testing.T, circuits *gatewaycircuit.CircuitService, clock *mutableClock, account AccountCandidate) {
	t.Helper()
	result, err := circuits.PrepareAttempt(context.Background(), gatewaycircuit.PrepareAttemptInput{
		Account:                     account,
		RequestLane:                 "text",
		Model:                       ptrString("gpt-test"),
		ConfirmationLeaseDurationMs: 35_000,
	})
	if err != nil {
		t.Fatalf("SUSPECT 准备失败：%v", err)
	}
	if result.Outcome != gatewaycircuit.PrepareDispatchable || result.Attempt == nil {
		t.Fatalf("SUSPECT 准备结果 = %+v", result)
	}
	if _, err := result.Attempt.ReportTransportFailure(context.Background(), gatewaycircuit.TransportFailure{
		Kind:   gatewaycircuit.TransportFailureKindTransport,
		Reason: "测试注入传输失败",
	}); err != nil {
		t.Fatalf("SUSPECT 建立失败：%v", err)
	}
	clock.advance(5)
}

// testEvidenceKeys 是探测用的 64 位 hex 失败证据键（service 侧要求 evidence
// 已是 SHA256-hex；与引擎证据不同键避免 SUSPECT 相位同证据确认重取被拒）。
const (
	testEvidenceKeyA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testEvidenceKeyB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// prepareConfirmation 以引擎同口径驱动一次 PrepareAttempt，供出口后断言确认
// 租约是否已释放。
func prepareConfirmation(t *testing.T, circuits *gatewaycircuit.CircuitService, account AccountCandidate, evidenceKey string) gatewaycircuit.PrepareResult {
	t.Helper()
	eligible := true
	result, err := circuits.PrepareAttempt(context.Background(), gatewaycircuit.PrepareAttemptInput{
		Account:                      account,
		RequestLane:                  "text",
		Model:                        ptrString("gpt-test"),
		ConfirmationLeaseDurationMs:  35_000,
		ConfirmationEligible:         &eligible,
		ConfirmationFailuresRequired: ptrInt64(2),
		FailureEvidenceKey:           ptrString(evidenceKey),
	})
	if err != nil {
		t.Fatalf("PrepareAttempt：%v", err)
	}
	return result
}

// assertConfirmationLeaseReleased 推进时钟跨过 unknown 结算退避后，断言出口
// 后同 scope 能再次取得确认句柄（租约已按 unknown 结算释放；相位保持
// SUSPECT）。租约仍被占用时 PrepareAttempt 返回 Dispatchable + observer，
// IsConfirmation 断言失败。
func assertConfirmationLeaseReleased(t *testing.T, circuits *gatewaycircuit.CircuitService, memoryStore *gatewaycircuit.MemoryStore, clock *mutableClock, account AccountCandidate) {
	t.Helper()
	clock.advance(10)
	result := prepareConfirmation(t, circuits, account, testEvidenceKeyB)
	if result.Outcome != gatewaycircuit.PrepareDispatchable {
		t.Fatalf("未派发出口后确认租约应已释放，outcome=%s", result.Outcome)
	}
	if result.Attempt == nil || !result.Attempt.IsConfirmation() {
		state := "state-nil"
		if scope, scopeErr := gatewaycircuit.GatewayAccountProtocolModelScope(account, "text", ptrString("gpt-test")); scopeErr == nil {
			nowMs := clock.now()
			if snap, getErr := memoryStore.Get(context.Background(), scope, &nowMs); getErr == nil {
				state = fmt.Sprintf("phase=%s lease=%+v retryAt=%+v evidence=%+v", snap.Phase, snap.Lease, snap.RetryAtMs, snap.FailureEvidenceKeys)
			} else {
				state = "get-err:" + getErr.Error()
			}
		}
		t.Fatalf("未派发出口后应取得确认句柄（租约已释放），%s attempt=%v observer=%v", state, result.Attempt != nil, result.Attempt != nil && !result.Attempt.IsConfirmation())
	}
}

// engineDispatchIdentityForAccount 构造与引擎尝试一致的派发身份，供预录
// request attempt tracker 驱动去重拒绝 / Key 池不可用出口。
func engineDispatchIdentityForAccount(t *testing.T, account AccountCandidate, keyFingerprint string) gatewayrouting.GatewayDispatchAttemptIdentity {
	t.Helper()
	runtimeKey, err := gatewayAccountRuntimeKey(account)
	if err != nil {
		t.Fatalf("账户运行键解析失败：%v", err)
	}
	protocolModelKey, err := gatewayrouting.GatewayAttemptProtocolModelKey(runtimeKey, account.ProtocolCode, account.ProtocolVersion, "gpt-test")
	if err != nil {
		t.Fatalf("协议模型键解析失败：%v", err)
	}
	return gatewayrouting.GatewayDispatchAttemptIdentity{
		AccountRuntimeKey:     runtimeKey,
		PhysicalCredentialKey: accountPhysicalCredentialKey(account),
		ProtocolModelKey:      protocolModelKey,
		KeyFingerprint:        keyFingerprint,
	}
}

// recordTrackerDispatchAttempt 把与引擎尝试同构的身份预录进共享 tracker：
// 带 Key 指纹的记录使轮换循环一开始即排除全部 Key（Key 池不可用出口），
// 带确认标记的记录使同账户确认尝试被去重拒绝（请求级去重出口）。
func recordTrackerDispatchAttempt(t *testing.T, tracker *gatewayrouting.GatewayRequestAttemptTracker, account AccountCandidate, keyFingerprint string, matchingConfirmation bool) {
	t.Helper()
	registration, err := tracker.TryRecordDispatchAttempt(gatewayrouting.GatewayDispatchAttemptRecordInput{
		GatewayDispatchAttemptIdentity: engineDispatchIdentityForAccount(t, account, keyFingerprint),
		MatchingConfirmation:           matchingConfirmation,
	})
	if err != nil {
		t.Fatalf("tracker 预录失败：%v", err)
	}
	if !registration.Allowed {
		t.Fatalf("tracker 预录应被接受，reason=%s", registration.Reason)
	}
}

// recordTrackerFingerprintClaim 用无关 holder 身份把 Key 指纹预录进共享
// tracker：runtime / credential / protocol-model 均用独立 holder 值，入口
// 按账户级过滤（CanAttemptAccount）不会命中 holder，候选仍进入派发窗口；
// 指纹进入 Snapshot().AttemptedKeyFingerprints，使 Key 选择阶段排除该指纹
// （dispatchSingleAccount 的 excludedApiKeyFingerprints 注入）。
func recordTrackerFingerprintClaim(t *testing.T, tracker *gatewayrouting.GatewayRequestAttemptTracker, keyFingerprint string) {
	t.Helper()
	registration, err := tracker.TryRecordDispatchAttempt(gatewayrouting.GatewayDispatchAttemptRecordInput{
		GatewayDispatchAttemptIdentity: gatewayrouting.GatewayDispatchAttemptIdentity{
			AccountRuntimeKey:     "bug0379-key-pool-holder",
			PhysicalCredentialKey: "bug0379-key-pool-holder",
			ProtocolModelKey:      "bug0379-key-pool-holder:openai:v1:gpt-test",
			KeyFingerprint:        keyFingerprint,
		},
	})
	if err != nil {
		t.Fatalf("tracker 指纹预录失败：%v", err)
	}
	if !registration.Allowed {
		t.Fatalf("tracker 指纹预录应被接受，reason=%s", registration.Reason)
	}
}

// cancelOnFirstAcquireStore 首次占位请求即取消请求 signal 并返回容量拒绝：
// 驱动「确认句柄已准备、并发短等被取消」的未派发出口（waitForDelayMs 对已
// 取消 signal 立即返回，不依赖真实 sleep）。
type cancelOnFirstAcquireStore struct {
	cancel context.CancelFunc
	calls  atomic.Int64
}

func (s *cancelOnFirstAcquireStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *cancelOnFirstAcquireStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *cancelOnFirstAcquireStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func (s *cancelOnFirstAcquireStore) TryAcquireAsync(_ context.Context, _ string, limit int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	if s.calls.Add(1) == 1 && s.cancel != nil {
		s.cancel()
	}
	return ConcurrencySlot{Acquired: false, Current: limit, Limit: limit, Lane: options.Lane}, nil
}

func TestDispatchUndispatchedCandidateSettlesCircuitAttempt(t *testing.T) {
	cases := []struct {
		name string
		// wire 在请求前配置引擎/参数以触发目标出口。
		wire func(t *testing.T, engine *Engine, driver *fakeDriver, dispatcher *fakeFailureDispatcher, args *FetchFirstAvailableUpstreamArgs)
		// upstreamStatus 非零时把上游服务器状态码换成该值（默认 200）。
		upstreamStatus int
		// expectAuditLabel 是证明目标出口真实到达的审计 metadata 标签；空串
		// 表示该出口无独立标签（由其他断言覆盖）。
		expectAuditLabel string
		expectFirstErr   bool
	}{
		{
			name: "并发槽拒绝",
			wire: func(t *testing.T, engine *Engine, _ *fakeDriver, _ *fakeFailureDispatcher, _ *FetchFirstAvailableUpstreamArgs) {
				engine.Concurrency = &fakeConcurrencyStore{exhausted: true}
			},
		},
		{
			name:           "RPM槽内拒绝",
			upstreamStatus: http.StatusInternalServerError,
			wire: func(t *testing.T, engine *Engine, _ *fakeDriver, _ *fakeFailureDispatcher, args *FetchFirstAvailableUpstreamArgs) {
				// T161：首个尝试的 RPM 由 TryAcquire 计数覆盖（covered），槽内
				// RPM 消费只发生在同槽后续尝试。注入零退避，让首尝试 500 经
				// 既有同账户重试（RetrySameAccount，同槽 attemptIndex++）在
				// 第二尝试消费 RPM 被拒 → 已准备未出站出口，不依赖真实 sleep。
				engine.Concurrency = &t161RPMCountingStore{rejectAccount: "a-1"}
				args.Accounts[0].RPMLimit = 10
				engine.Config.UpstreamRetryBackoffDelaysMs = []int64{0, 0, 0, 0}
			},
		},
		{
			name: "Key池不可用",
			wire: func(t *testing.T, engine *Engine, _ *fakeDriver, _ *fakeFailureDispatcher, args *FetchFirstAvailableUpstreamArgs) {
				// 预录带固定 Key 指纹的无关 holder 身份（入口按账户级过滤
				// 不命中 holder，候选仍进入派发窗口）：Snapshot 的已尝试指纹
				// 使 Key 选择阶段排除固定指纹，池隔离开启（gpt + 两把 Key）
				// 下固定指纹即整个池 → 选择失败 → Key 池不可用未派发出口。
				// 不修改候选账户字段：电路 dispatch revision 由凭据材料派生，
				// 改 APIKeys 会让引擎 PrepareAttempt 按 revision 漂移重置
				// SUSPECT（ReplaceDispatchRevision → CLOSED），兜底语义失真。
				fingerprint := apiKeyFingerprint(engine.Config.Secret, "key-a")
				recordTrackerFingerprintClaim(t, args.RequestCoordination.RequestAttemptTracker, fingerprint)
				args.Accounts[0].SelectedAPIKeyFingerprint = ptrString(fingerprint)
			},
			expectAuditLabel: "account_api_key_pool_unavailable_dispatch_skip",
		},
		{
			name:           "请求级去重拒绝",
			upstreamStatus: http.StatusInternalServerError,
			wire: func(t *testing.T, engine *Engine, _ *fakeDriver, dispatcher *fakeFailureDispatcher, args *FetchFirstAvailableUpstreamArgs) {
				// 失败派发器注入按请求换 Key：第一轮确认尝试出站 500（失败
				// 响应臂按既有语义结算句柄与许可）后按请求轮换第二轮；第二轮
				// 同 scope 注册被请求级去重拒绝（第一轮注册已占用
				// protocol-model 键），到达「只结算 Key 模型许可、不结算电路
				// 句柄」的去重出口；兜底对该出口的电路句柄幂等结算（首个终态
				// 已由失败臂拥有，退化为幂等回读）。
				dispatcher.failedResult = FailedUpstreamResponseResult{
					Action:                  FailedResponseActionSkipAccount,
					TryNextApiKeyForRequest: true,
				}
			},
			expectAuditLabel: "gateway_request_attempt_deduplicated",
		},
		{
			name: "请求取消",
			wire: func(t *testing.T, engine *Engine, _ *fakeDriver, _ *fakeFailureDispatcher, args *FetchFirstAvailableUpstreamArgs) {
				signalCtx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				args.Signal = signalCtx
				engine.Concurrency = &cancelOnFirstAcquireStore{cancel: cancel}
			},
			expectFirstErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, driver, dispatcher, circuits, memoryStore, clock := newCircuitWiredEngine(t)
			// 候选统一用带稳定 dispatch revision（DispatchRevision=1）的双 Key
			// 池隔离账户：markAccountSuspect 的 SUSPECT 与引擎 PrepareAttempt 的
			// dispatch revision 必须一致，否则 revision 漂移会把 SUSPECT 重置为
			// CLOSED（ReplaceDispatchRevision），兜底语义失真。
			account := multiKeyTestAccount("a-1", "key-a", "key-b")
			upstreamStatus := http.StatusOK
			if tc.upstreamStatus != 0 {
				upstreamStatus = tc.upstreamStatus
			}
			// sequentialServer 的 failFirst 语义是「前 N 次调用失败」；非 200
			// 场景需要每次调用都失败，注入远超调用次数的失败额度。
			upstreamFailFirst := 0
			if upstreamStatus != http.StatusOK {
				upstreamFailFirst = 1 << 30
			}
			upstreamServer := sequentialServer(t, upstreamFailFirst, upstreamStatus)
			t.Cleanup(upstreamServer.Close)
			driver.urlByAccount = map[string][]string{
				"a-1": {upstreamServer.URL + "/v1/chat/completions"},
			}
			markAccountSuspect(t, circuits, clock, account)
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := shortRetryBudgetArgs(t, req, []AccountCandidate{account})
			audit := &recordingAudit{sink: &fakeAuditSink{}}
			args.AuditCapture = AuditCapture{Context: audit, Sink: audit.sink}
			tc.wire(t, engine, driver, dispatcher, &args)

			_, dispatchErr := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if tc.expectFirstErr && dispatchErr == nil {
				t.Fatalf("目标出口应整请求上抛")
			}
			if dispatchErr != nil {
				t.Logf("case=%s err=%v labels=%v", tc.name, dispatchErr, audit.labels())
			}
			if tc.expectAuditLabel != "" {
				assertAuditLabel(t, audit, tc.expectAuditLabel)
			}
			// 出口后同 scope 必须能再次取得确认句柄（兜底按 unknown 结算并
			// 释放租约；修复前租约悬挂至期届，只能取得 observer）。
			assertConfirmationLeaseReleased(t, circuits, memoryStore, clock, account)
		})
	}
}

// TestDispatchSelectedCandidateKeepsCircuitAttemptOwnership：已选中路径的
// 确认句柄所有权随结果转出（链面 post-verdict 按实际结局分类结算），引擎
// 不得在选中分支兜底结算——结果持有租约期间，同 scope 再次 PrepareAttempt
// 只能取得 observer 句柄。
func TestDispatchSelectedCandidateKeepsCircuitAttemptOwnership(t *testing.T) {
	okServer := sequentialServer(t, 0, http.StatusOK)
	t.Cleanup(okServer.Close)
	engine, driver, _, circuits, _, clock := newCircuitWiredEngine(t)
	account := circuitTestAccount("a-1")
	driver.urlByAccount = map[string][]string{
		"a-1": {okServer.URL + "/v1/chat/completions"},
	}
	markAccountSuspect(t, circuits, clock, account)
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("已选中路径应成功出站：%v", err)
	}
	if result.AccountCircuitAttempt == nil || !result.AccountCircuitAttempt.IsConfirmation() {
		t.Fatalf("确认句柄应随结果转出，IsConfirmation=%v", result.AccountCircuitAttempt != nil && result.AccountCircuitAttempt.IsConfirmation())
	}
	followup := prepareConfirmation(t, circuits, account, testEvidenceKeyA)
	if followup.Outcome != gatewaycircuit.PrepareDispatchable {
		t.Fatalf("同 scope 探测应可派发，outcome=%s", followup.Outcome)
	}
	if followup.Attempt != nil && followup.Attempt.IsConfirmation() {
		t.Fatalf("已选中路径句柄不应被引擎结算（结果持有租约期间应只有 observer）")
	}
	if result.Response != nil && result.Response.Body != nil {
		_ = result.Response.Body.Close()
	}
}

// TestSuspectAccountCapacityRejectThenRealOutbound：T306 行为级用例。SUSPECT
// 账户第一次请求因并发容量被拒（未出站），第二次请求对同 scope 能再次取得
// 确认租约（而非 observer）并真实出站；修复前租约悬挂，第二次只能取得
// observer，SUSPECT 无法推进确认。
func TestSuspectAccountCapacityRejectThenRealOutbound(t *testing.T) {
	okServer := sequentialServer(t, 0, http.StatusOK)
	t.Cleanup(okServer.Close)
	engine, driver, _, circuits, _, clock := newCircuitWiredEngine(t)
	account := circuitTestAccount("a-1")
	driver.urlByAccount = map[string][]string{
		"a-1": {okServer.URL + "/v1/chat/completions"},
	}
	markAccountSuspect(t, circuits, clock, account)
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)

	store := &fakeConcurrencyStore{exhausted: true}
	engine.Concurrency = store
	args := shortRetryBudgetArgs(t, req, []AccountCandidate{account})
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatalf("容量拒绝下第一次请求应终态失败")
	}

	// 出口解除后第二次请求必须再取确认租约（兜底已按 unknown 结算释放）并
	// 真实出站成功。先推进时钟跨过 unknown 结算退避窗（1ms 级注入 settings）。
	store.exhausted = false
	clock.advance(10)
	retryArgs := fastDispatchArgs(t, req, []AccountCandidate{account})
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), retryArgs)
	if err != nil {
		t.Fatalf("第二次请求应真实出站：%v", err)
	}
	if result.Response == nil || !result.Response.OK() {
		t.Fatalf("第二次请求应成功，response=%v", result.Response)
	}
	if result.AccountCircuitAttempt == nil || !result.AccountCircuitAttempt.IsConfirmation() {
		t.Fatalf("第二次请求应再次取得确认句柄（而非 observer），IsConfirmation=%v", result.AccountCircuitAttempt != nil && result.AccountCircuitAttempt.IsConfirmation())
	}
	if result.Response != nil && result.Response.Body != nil {
		_ = result.Response.Body.Close()
	}
}

// TestCircuitAttemptReportUnknownIdempotent：引擎电路端口可达的唯一结算实现
// （gatewaycircuit.Attempt，Engine.Circuits 为具体类型 *CircuitService）必须
// 是「首个终态优先」的幂等实现——兜底结算与既有显式结算点并发/重复调用时
// 只产生一次终态，且租约恰好释放一次。
//
// 断言口径（BUG-0379 复审强化）：串行 3 次 + 并发 4 次重复 ReportUnknown，
// 全部返回与首次逐字段一致的 MutationResult（TransitionID / BackoffAttempt
// 不得推进）；store 侧首次结算后状态与重复结算后逐字段一致（无二次写入、
// 无新增失败证据、租约恰好释放一次）。MutationResult 内嵌 State 含
// StringList 等切片字段，不可用 == 比较，逐字段比较用 reflect.DeepEqual。
func TestCircuitAttemptReportUnknownIdempotent(t *testing.T) {
	_, _, _, circuits, memoryStore, clock := newCircuitWiredEngine(t)
	account := circuitTestAccount("a-1")
	markAccountSuspect(t, circuits, clock, account)
	first := prepareConfirmation(t, circuits, account, testEvidenceKeyA)
	if first.Outcome != gatewaycircuit.PrepareDispatchable || first.Attempt == nil || !first.Attempt.IsConfirmation() {
		t.Fatalf("SUSPECT 账户应取得确认句柄，outcome=%s", first.Outcome)
	}
	scope, scopeErr := gatewaycircuit.GatewayAccountProtocolModelScope(account, "text", ptrString("gpt-test"))
	if scopeErr != nil {
		t.Fatalf("电路 scope 解析失败：%v", scopeErr)
	}
	nowMs := clock.now()
	beforeSettle, getErr := memoryStore.Get(context.Background(), scope, &nowMs)
	if getErr != nil {
		t.Fatalf("结算前 store 快照读取失败：%v", getErr)
	}
	firstResult, firstErr := first.Attempt.ReportUnknown(context.Background())
	if firstErr != nil {
		t.Fatalf("首次 ReportUnknown 不应报错：%v", firstErr)
	}
	if firstResult == nil {
		t.Fatalf("确认句柄的首次 ReportUnknown 应返回结算结果")
	}
	midNow := clock.now()
	midState, midErr := memoryStore.Get(context.Background(), scope, &midNow)
	if midErr != nil {
		t.Fatalf("结算后 store 快照读取失败：%v", midErr)
	}

	const repeatCalls = 3
	const concurrentCalls = 4
	var results []*gatewaycircuit.MutationResult
	for i := 0; i < repeatCalls; i++ {
		result, err := first.Attempt.ReportUnknown(context.Background())
		if err != nil {
			t.Fatalf("第 %d 次 ReportUnknown 不应报错：%v", i+2, err)
		}
		results = append(results, result)
	}
	var wg sync.WaitGroup
	concurrentResults := make([]*gatewaycircuit.MutationResult, concurrentCalls)
	concurrentErrs := make([]error, concurrentCalls)
	for i := 0; i < concurrentCalls; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			concurrentResults[idx], concurrentErrs[idx] = first.Attempt.ReportUnknown(context.Background())
		}(i)
	}
	wg.Wait()
	results = append(results, concurrentResults...)
	for i, err := range concurrentErrs {
		if err != nil {
			t.Fatalf("并发 ReportUnknown 第 %d 个不应报错：%v", i+1, err)
		}
	}
	for i, result := range results {
		if result == nil || !reflect.DeepEqual(firstResult, result) {
			t.Fatalf("第 %d 次（含并发）ReportUnknown 应返回与首次逐字段一致的结果：first=%+v got=%+v", repeatCalls+i+1, firstResult, result)
		}
		if result.State.TransitionID != firstResult.State.TransitionID || result.State.BackoffAttempt != firstResult.State.BackoffAttempt {
			t.Fatalf("重复结算不得推进退避：first TransitionID=%s BackoffAttempt=%d，got TransitionID=%s BackoffAttempt=%d",
				firstResult.State.TransitionID, firstResult.State.BackoffAttempt, result.State.TransitionID, result.State.BackoffAttempt)
		}
	}

	// store 侧只产生一次终态：重复结算后状态与首次结算后逐字段一致。
	endNow := clock.now()
	endState, endErr := memoryStore.Get(context.Background(), scope, &endNow)
	if endErr != nil {
		t.Fatalf("重复结算后 store 快照读取失败：%v", endErr)
	}
	if !reflect.DeepEqual(midState, endState) {
		t.Fatalf("重复结算不得再写 store 状态：mid=%+v end=%+v", midState, endState)
	}
	if endState.Lease != nil {
		t.Fatalf("租约应已随首个 unknown 结算释放，lease=%+v", endState.Lease)
	}
	if !reflect.DeepEqual(beforeSettle.FailureEvidenceKeys, endState.FailureEvidenceKeys) {
		t.Fatalf("unknown 结算不产生失败证据，before=%v end=%v", beforeSettle.FailureEvidenceKeys, endState.FailureEvidenceKeys)
	}
	if endState.TransitionID != firstResult.State.TransitionID || endState.BackoffAttempt != firstResult.State.BackoffAttempt {
		t.Fatalf("store 终态应与首次结算一致：result TransitionID=%s BackoffAttempt=%d，store TransitionID=%s BackoffAttempt=%d",
			firstResult.State.TransitionID, firstResult.State.BackoffAttempt, endState.TransitionID, endState.BackoffAttempt)
	}

	// 租约已释放：同 scope 可再次取得确认句柄。
	assertConfirmationLeaseReleased(t, circuits, memoryStore, clock, account)
}

// recordingKeyModelStore 包装内存 store，记录前台许可释放次数（许可结算 =
// settle 终态：先停续租再释放许可）。
type recordingKeyModelStore struct {
	inner        *gatewayaccounteffects.InMemoryKeyModelRuntimeStore
	releaseCalls atomic.Int64
}

func (s *recordingKeyModelStore) Get(ctx context.Context, capability gatewayaccounteffects.CapabilityKey) (*gatewayaccounteffects.KeyModelState, error) {
	return s.inner.Get(ctx, capability)
}

func (s *recordingKeyModelStore) RecordFailure(ctx context.Context, intent gatewayaccounteffects.KeyModelFailureIntent) (gatewayaccounteffects.KeyModelFailureResult, error) {
	return s.inner.RecordFailure(ctx, intent)
}

func (s *recordingKeyModelStore) AdmitForeground(ctx context.Context, capability gatewayaccounteffects.CapabilityKey, attemptID string) (gatewayaccounteffects.KeyModelAdmissionResult, error) {
	return s.inner.AdmitForeground(ctx, capability, attemptID)
}

func (s *recordingKeyModelStore) ReleaseForeground(ctx context.Context, permit gatewayaccounteffects.KeyModelForegroundPermit) (bool, error) {
	s.releaseCalls.Add(1)
	return s.inner.ReleaseForeground(ctx, permit)
}

func (s *recordingKeyModelStore) RenewForeground(ctx context.Context, permit gatewayaccounteffects.KeyModelForegroundPermit) (*gatewayaccounteffects.KeyModelForegroundPermit, error) {
	return s.inner.RenewForeground(ctx, permit)
}

func (s *recordingKeyModelStore) RecordMainProbeFailure(ctx context.Context, capability gatewayaccounteffects.CapabilityKey, permit gatewayaccounteffects.KeyModelForegroundPermit) error {
	return s.inner.RecordMainProbeFailure(ctx, capability, permit)
}

func (s *recordingKeyModelStore) ClearMainProbeFence(ctx context.Context, fence gatewayaccounteffects.KeyModelFenceReference, winnerKeyFingerprint string) (bool, error) {
	return s.inner.ClearMainProbeFence(ctx, fence, winnerKeyFingerprint)
}

func (s *recordingKeyModelStore) DeferMainProbeFence(ctx context.Context, fence gatewayaccounteffects.KeyModelFenceReference) (bool, error) {
	return s.inner.DeferMainProbeFence(ctx, fence)
}

func (s *recordingKeyModelStore) ClaimJ1Confirmation(ctx context.Context, sourceAccountID string, dispatchRevision int64) (bool, error) {
	return s.inner.ClaimJ1Confirmation(ctx, sourceAccountID, dispatchRevision)
}

// lockStateErrorLocks 在既有 fakeLocks 上注入 FindStateAsync 失败。
type lockStateErrorLocks struct {
	fakeLocks
	err error
}

func (f *lockStateErrorLocks) FindStateAsync(_ context.Context, _ string) (*AccountLockStateView, error) {
	return nil, f.err
}

// realKeyModelAdmission 用 gatewayaccounteffects 的真实准入状态机驱动 Key
// 模型前台许可（AdmitForeground → GatewayKeyModelAttempt，含续租 goroutine），
// 供许可兜底结算用例在 recordingKeyModelStore 上观察 ReleaseForeground。
type realKeyModelAdmission struct{}

func (realKeyModelAdmission) Prepare(ctx context.Context, store gatewayaccounteffects.KeyModelRuntimeStore, input gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput) (gatewayaccounteffects.GatewayKeyModelAttemptPreparation, error) {
	return gatewayaccounteffects.PrepareGatewayKeyModelAttempt(ctx, store, input)
}

// TestKeyModelPermitReleasedOnUndispatchedExit：许可已取得、未出站的锁行读
// 失败出口。修复前：FindStateAsync 失败直接上抛——整请求失败、许可既不结算
// 也不随结果（releaseCalls==0，续租 goroutine 残留持续续期）。修复后：按未
// 观察到锁行继续派发（M4 口径），出站失败（500）时许可在响应失败臂结算，
// 未结算许可数为 0（settle 关闭终态信号 = 续租停止）。
func TestKeyModelPermitReleasedOnUndispatchedExit(t *testing.T) {
	// sequentialServer 的 failFirst 语义是「前 N 次调用失败」；本用例需要每次
	// 调用都返回 500，注入远超调用次数的失败额度。
	failServer := sequentialServer(t, 1<<30, http.StatusInternalServerError)
	t.Cleanup(failServer.Close)
	engine, driver, _ := newTestEngine(t)
	store := &recordingKeyModelStore{inner: gatewayaccounteffects.NewInMemoryKeyModelRuntimeStore(nil)}
	engine.KeyModelStore = store
	engine.KeyModel = realKeyModelAdmission{}
	engine.Locks = &lockStateErrorLocks{err: errors.New("锁运行态读取失败")}
	account := multiKeyTestAccount("a-1", "key-a", "key-b")
	driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatalf("上游 500 下请求应以既有失败终态结束")
	}
	if store.releaseCalls.Load() == 0 {
		t.Fatalf("许可应在出口被结算释放（未结算许可数应为 0），releaseCalls=%d", store.releaseCalls.Load())
	}
}

// recordingAudit 记录 gateway metadata 的 label 与载荷，供断言出口到达与
// 原始错误写入。
type recordingAudit struct {
	entries []recordingAuditEntry
	sink    *fakeAuditSink
}

type recordingAuditEntry struct {
	label    string
	metadata map[string]any
}

func (f *recordingAudit) BindContext(gatewaypreauth.AuditGatewayContext) {}

func (f *recordingAudit) AddGatewayMetadata(label string, metadata map[string]any) {
	f.entries = append(f.entries, recordingAuditEntry{label: label, metadata: metadata})
}

func (f *recordingAudit) Finalize(input gatewaypreauth.AuditFinalizeInput) {}

func (f *recordingAudit) labels() []string {
	labels := make([]string, 0, len(f.entries))
	for _, entry := range f.entries {
		labels = append(labels, entry.label)
	}
	return labels
}

// assertAuditLabel 断言记录型审计里存在目标 metadata 标签（证明对应出口
// 真实到达）。
func assertAuditLabel(t *testing.T, audit *recordingAudit, label string) {
	t.Helper()
	for _, entry := range audit.entries {
		if entry.label == label {
			return
		}
	}
	t.Fatalf("审计应记录 %s（证明目标出口到达），labels=%v", label, audit.labels())
}

// assertAuditEntry 断言记录型审计里存在目标 label 且 metadata 带期望的原始
// 错误文本。
func assertAuditEntry(t *testing.T, audit *recordingAudit, label string, expect map[string]any) {
	t.Helper()
	for _, entry := range audit.entries {
		if entry.label != label {
			continue
		}
		if entry.metadata["error"] != expect["error"] {
			t.Fatalf("审计 %s 的 error = %v，期望 %v", label, entry.metadata["error"], expect["error"])
		}
		return
	}
	t.Fatalf("审计应记录 %s，labels=%v", label, audit.labels())
}

// TestAccountLockObservationReadFailureFailsOpenBeforeDispatch：派发前锁行
// 观察读取失败对齐 M4 口径——按未观察到锁行继续派发（fail-open，仍出站一
// 次），原始错误写入审计 metadata；读成功时行为不变。
func TestAccountLockObservationReadFailureFailsOpenBeforeDispatch(t *testing.T) {
	okServer := sequentialServer(t, 0, http.StatusOK)
	t.Cleanup(okServer.Close)
	cases := []struct {
		name        string
		lockErr     error
		expectAudit bool
	}{
		{name: "读失败fail-open出站", lockErr: errors.New("锁运行态读取失败"), expectAudit: true},
		{name: "读成功行为不变", lockErr: nil, expectAudit: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, driver, _ := newTestEngine(t)
			engine.Locks = &lockStateErrorLocks{err: tc.lockErr}
			account := multiKeyTestAccount("a-1", "key-a", "key-b")
			driver.urlByAccount = map[string][]string{
				"a-1": {okServer.URL + "/v1/chat/completions"},
			}
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, []AccountCandidate{account})
			audit := &recordingAudit{sink: &fakeAuditSink{}}
			args.AuditCapture = AuditCapture{Context: audit, Sink: audit.sink}
			result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
			if err != nil {
				t.Fatalf("锁行读取失败应按未观察到锁行继续派发：%v", err)
			}
			if result.Response == nil || !result.Response.OK() {
				t.Fatalf("应真实出站一次并成功，response=%v", result.Response)
			}
			if tc.expectAudit {
				assertAuditEntry(t, audit, "account_lock_state_read_failed", map[string]any{
					"error": tc.lockErr.Error(),
				})
			} else {
				for _, entry := range audit.entries {
					if entry.label == "account_lock_state_read_failed" {
						t.Fatalf("读成功时不应记录锁行读失败 metadata")
					}
				}
			}
			if result.Response != nil && result.Response.Body != nil {
				_ = result.Response.Body.Close()
			}
		})
	}
}
