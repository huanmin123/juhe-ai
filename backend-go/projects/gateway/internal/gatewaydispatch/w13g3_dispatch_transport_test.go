package gatewaydispatch

// w13g3 第四轮：key-model 前台准入 busy/blocked 跳过、驱动器准备/URL 错误、
// 预留并发槽、锁状态观察、代理失败键跨周期清理、高并发排队收尾、
// RequestUpstream 传输错误路径。全部 fake 驱动，无真实 PG/Redis。
//
// 多 key 退役（2026-12-10）改写：账户内 busy 轮换 / 并发槽重取 / Key 选择
// 错误用例随轮换面删除；busy/blocked 收口为候选内预备期跳过出口
// （attemptStopCandidateSkip → 跳过账户）。busy 前台有界等待窗随后恢复
// （M-3 契约不回退）：候选内原地分段轮询等待并重查准入，本文件固化
// 「busy → 注入短等待 → 仍 busy → skip」「等待期间获得许可 → 前台路径」
// 与「等待窗内信号中止」三条链路。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// ---------------------------------------------------------------------------
// 可配置驱动器
// ---------------------------------------------------------------------------

type w13g3Driver struct {
	*fakeDriver
	prepareErr    error
	prepareErrOnN int
	prepareCalls  int
	urlsPlan      [][]string // 按调用次序消费，末位重复
	urlsCalls     int
}

func (d *w13g3Driver) PrepareGatewayUpstreamAccount(ctx context.Context, account AccountCandidate) (AccountCandidate, error) {
	d.prepareCalls++
	if d.prepareErrOnN > 0 && d.prepareCalls >= d.prepareErrOnN {
		return AccountCandidate{}, errW13g3
	}
	if d.prepareErr != nil {
		return AccountCandidate{}, d.prepareErr
	}
	return d.fakeDriver.PrepareGatewayUpstreamAccount(ctx, account)
}

func (d *w13g3Driver) BuildGatewayUpstreamURLsForAccount(ctx context.Context, account AccountCandidate, req *gatewaypreauth.GatewayRequest) ([]string, error) {
	if len(d.urlsPlan) > 0 {
		index := d.urlsCalls
		if index >= len(d.urlsPlan) {
			index = len(d.urlsPlan) - 1
		}
		d.urlsCalls++
		return d.urlsPlan[index], nil
	}
	return d.fakeDriver.BuildGatewayUpstreamURLsForAccount(ctx, account, req)
}

// w13g3Admission 返回恒定 busy/blocked 的 key-model 准入 fake（calls 记录
// 准入调用次数：M-3 有界等待窗内每次重查准入各计一次）。
type w13g3Admission struct {
	status gatewayaccounteffects.AttemptPreparationStatus
	calls  int
}

// 恒忙的准入替身需要一致的只读视图，空内存库会错误提示已出现空位。
type busyForegroundStore struct {
	gatewayaccounteffects.KeyModelRuntimeStore
	peeks int
}

func (s *busyForegroundStore) PeekForeground(context.Context, gatewayaccounteffects.GatewayKeyModelCapability) (gatewayaccounteffects.KeyModelForegroundDecision, error) {
	s.peeks++
	return gatewayaccounteffects.ForegroundBusy, nil
}

func (a *w13g3Admission) Prepare(ctx context.Context, store gatewayaccounteffects.KeyModelRuntimeStore, input gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput) (gatewayaccounteffects.GatewayKeyModelAttemptPreparation, error) {
	a.calls++
	return gatewayaccounteffects.GatewayKeyModelAttemptPreparation{Status: a.status}, nil
}

// w13g3PoolAccount 构造带稳定 dispatch revision 的单 Key openai 账户
// （多 key 退役后唯一形态；revision>=1 触发 keyModel 准入面）。
func w13g3PoolAccount(id string) AccountCandidate {
	revision := int64(1)
	return AccountCandidate{
		ID:               id,
		Name:             "账号 " + id,
		Status:           "active",
		ConcurrencyLimit: 4,
		Priority:         1,
		VendorCode:       "gpt",
		ProtocolCode:     "openai",
		ProtocolVersion:  "v1",
		DispatchRevision: &revision,
		Credentials: map[string]any{
			"api_key": "key-" + id,
		},
		SupportedModels: []string{"gpt-test"},
	}
}

// setKeyModelForegroundQueue 注入 busy 前台有界等待窗的窗长与 poll 步长
// （生产默认 10_000 / 25），测试结束恢复。多 key 退役收口后注入点为
// dispatchsingle.go 包级变量（原 EngineConfig 字段随轮换面退役）。
func setKeyModelForegroundQueue(t *testing.T, waitMs, pollMs int64) {
	t.Helper()
	origWait, origPoll := keyModelForegroundQueueWaitMs, keyModelForegroundQueuePollMs
	keyModelForegroundQueueWaitMs, keyModelForegroundQueuePollMs = waitMs, pollMs
	t.Cleanup(func() {
		keyModelForegroundQueueWaitMs, keyModelForegroundQueuePollMs = origWait, origPoll
	})
}

func TestW13g3KeyModelBusySkipsAccount(t *testing.T) {
	h := newW13g3Harness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer server.Close()
	h.driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	driver := &w13g3Driver{fakeDriver: h.driver}
	h.engine.Driver = driver
	h.engine.KeyModel = &w13g3Admission{status: gatewayaccounteffects.AttemptPreparationBusy}
	store := &busyForegroundStore{KeyModelRuntimeStore: h.engine.KeyModelStore}
	h.engine.KeyModelStore = store
	// 注入短窗：busy → 只读复查 → 窗耗尽仍 busy。
	setKeyModelForegroundQueue(t, 30, 10)
	accounts := []AccountCandidate{w13g3PoolAccount("a-1")}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, accounts)
	// 唯一候选 busy：M-3 有界等待窗内分段轮询重查准入仍 busy → 窗耗尽 →
	// 候选内预备期跳过出口 → 整池耗尽。
	_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected attempt error after busy skip, got %v", err)
	}
	// 首次原子准入一次，等待窗内至少一次只读复查，上界防窗失控。
	if calls := h.engine.KeyModel.(*w13g3Admission).calls; calls != 1 || store.peeks < 1 || store.peeks > 5 {
		t.Fatalf("admission calls = %d, readonly checks = %d", calls, store.peeks)
	}
	if driver.prepareCalls != 1 {
		t.Fatalf("candidate prepare calls = %d, want 1 (no key-rotation re-entry)", driver.prepareCalls)
	}
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "account:key_model_unavailable" {
		t.Fatalf("lastAttempt = %#v", attemptErr.LastAttempt)
	}
}

// TestKeyModelBusyWaitRecheckAdmitsForeground 固化 M-3 busy 前台有界等待窗的
// 正向分支（HEAD TestKeyModelBusyKeepsKeyAndReacquiresConcurrencySlot 的收口
// 形态；多 key 退役后无换 key/并发槽重取臂）：busy → 候选内分段等待 → 重查
// 准入 admitted → 继续原前台路径成功派发。
func TestKeyModelBusyWaitRecheckAdmitsForeground(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer server.Close()
	setKeyModelForegroundQueue(t, 30, 5)
	engine, driver, _ := newTestEngine(t)
	engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{
		"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted},
	}}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{revisedSingleKeyTestAccount("a-1")})
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("busy within the wait window must recheck and dispatch: %v", err)
	}
	if result.Account.ID != "a-1" {
		t.Fatalf("account = %s, want a-1", result.Account.ID)
	}
	// 恰两次准入调用：首次 busy + 等待段结束后重查 admitted。
	if got := engine.KeyModel.(*fakeKeyModelAdmission).calls("a-1"); got != 2 {
		t.Fatalf("prepare calls = %d, want 2 (first busy + wait recheck)", got)
	}
}

// TestW13g3KeyModelBusyWaitAborts 固化等待窗内信号中止（HEAD 形态恢复）：
// 大 poll 段使等待阻塞在 waitForDelayMs，请求信号取消 → 请求中止上抛，
// 不落候选跳过出口。
func TestW13g3KeyModelBusyWaitAborts(t *testing.T) {
	h := newW13g3Harness(t)
	h.driver.urlByAccount = map[string][]string{"a-1": {"https://upstream.example/v1/chat/completions"}}
	h.engine.KeyModel = &w13g3Admission{status: gatewayaccounteffects.AttemptPreparationBusy}
	setKeyModelForegroundQueue(t, 1_200, 10_000)
	accounts := []AccountCandidate{w13g3PoolAccount("a-1")}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, accounts)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	args.Signal = ctx
	_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	var aborted *UpstreamRequestAbortedError
	if !errorsAs(err, &aborted) {
		t.Fatalf("expected abort during key-model busy wait, got %v", err)
	}
}

func TestW13g3KeyModelBlockedSkipsAccount(t *testing.T) {
	h := newW13g3Harness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer server.Close()
	h.driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	h.engine.KeyModel = &w13g3Admission{status: gatewayaccounteffects.AttemptPreparationBlocked}
	accounts := []AccountCandidate{w13g3PoolAccount("a-1")}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, accounts)
	_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected attempt error, got %v", err)
	}
}

func TestW13g3RotationPreparationAndUrlErrors(t *testing.T) {
	t.Run("prepare error surfaces", func(t *testing.T) {
		h := newW13g3Harness(t)
		driver := &w13g3Driver{fakeDriver: h.driver, prepareErrOnN: 1}
		h.engine.Driver = driver
		req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
		args := w13g3Args(t, req, []AccountCandidate{w13g3PoolAccount("a-1")})
		if _, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args); !errors.Is(err, errW13g3) {
			t.Fatalf("expected prepare error, got %v", err)
		}
	})
	t.Run("empty url plan skips account", func(t *testing.T) {
		h := newW13g3Harness(t)
		driver := &w13g3Driver{fakeDriver: h.driver}
		h.engine.Driver = driver
		req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
		args := w13g3Args(t, req, testAccounts("a-1"))
		// 空 URL 计划 → 跳过账户。
		driver.urlsPlan = [][]string{{}}
		_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
		var attemptErr *UpstreamAttemptError
		if !errorsAs(err, &attemptErr) {
			t.Fatalf("expected attempt error, got %v", err)
		}
	})
}

func TestW13g3ReservedConcurrencySlotTaken(t *testing.T) {
	h := newW13g3Harness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"reserved"}`))
	}))
	defer server.Close()
	h.driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, testAccounts("a-1"))
	args.PreAcquiredConcurrency = &SpeedFirstCutoverReservationHandle{
		TakeForAccount: func(account AccountCandidate) (ConcurrencySlot, bool) {
			return ConcurrencySlot{Acquired: true, Limit: account.ConcurrencyLimit, Release: func() {}}, true
		},
	}
	result, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if result.Account.ID != "a-1" {
		t.Fatalf("account = %s", result.Account.ID)
	}
}

func TestW13g3ConcurrencyAcquireErrorSurfaces(t *testing.T) {
	h := newW13g3Harness(t)
	h.engine.Concurrency = &w13g3AcquireErrorStore{}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, testAccounts("a-1"))
	if _, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args); !errors.Is(err, errW13g3) {
		t.Fatalf("expected acquire error, got %v", err)
	}
}

type w13g3AcquireErrorStore struct{ fakeConcurrencyStore }

func (c *w13g3AcquireErrorStore) TryAcquireAsync(ctx context.Context, accountID string, concurrencyLimit int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	return ConcurrencySlot{}, errW13g3
}

func TestW13g3PerAccountSuppressionFilterError(t *testing.T) {
	h := newW13g3Harness(t)
	h.suppression.perAccountPlan = []w13g3Phase{{err: errW13g3}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, testAccounts("a-1"))
	if _, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args); !errors.Is(err, errW13g3) {
		t.Fatalf("expected suppression filter error, got %v", err)
	}
}

func TestW13g3LoopTopAbortAfterSuppressionSleep(t *testing.T) {
	h := newW13g3Harness(t)
	h.suppression.perAccountPlan = []w13g3Phase{{sleep: 200 * time.Millisecond}}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, testAccounts("a-1"))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	args.Signal = ctx
	_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	var aborted *UpstreamRequestAbortedError
	if !errorsAs(err, &aborted) {
		t.Fatalf("expected abort at attempt loop top, got %v", err)
	}
}

func TestW13g3EscapedDispatchTierObserved(t *testing.T) {
	h := newW13g3Harness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"tier"}`))
	}))
	defer server.Close()
	h.driver.urlByAccount = map[string][]string{
		"a-1": {server.URL + "/v1/chat/completions"},
		"a-2": {server.URL + "/v1/chat/completions"},
	}
	// a-1 高优先级持续 500（关掉同账户重试窗口），a-2 低优先级成功。
	failServer := httptestW13g3StatusServer(t, http.StatusInternalServerError)
	defer failServer.Close()
	h.driver.urlByAccount = map[string][]string{
		"a-1": {failServer.URL + "/v1/chat/completions"},
		"a-2": {server.URL + "/v1/chat/completions"},
	}
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, testAccounts("a-1", "a-2"))
	args.Settings.TemporaryUnschedulableRetryAttempts = 0
	result, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if result.Account.ID != "a-2" {
		t.Fatalf("account = %s", result.Account.ID)
	}
}

func TestW13g3AccountLockObservationWiredFromState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateErr error
	}{
		{"state view wires observation", nil},
		// BUG-0379：派发前锁行观察读取失败对齐 M4 口径——按未观察到锁行继续
		// 派发（fail-open），不再把单次读失败升级为整请求失败；原始错误由
		// 引擎写入审计 account_lock_state_read_failed metadata 并记 warn。
		{"state error fails open", errW13g3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newW13g3Harness(t)
			h.locks.acquireSeq = []LockLeaseAcquire{{Allowed: true, LeaseID: "lease-w13g3-obs"}}
			h.locks.stateErr = tc.stateErr
			if tc.stateErr == nil {
				h.locks.state = &AccountLockStateView{Generation: 7, IncidentID: "inc-7"}
			}
			args := w13g3TransientServer(t, h)
			args.RequestCoordination.AccountLockRetryLease = &AccountLockRetryLease{AccountID: "a-1", LeaseID: "lease-w13g3-obs"}
			_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
			if tc.stateErr != nil {
				if errors.Is(err, errW13g3) {
					t.Fatalf("lock state read failure must fail open, got %v", err)
				}
				return
			}
			// 观察挂载后重试成功是合法结果。
			if err != nil {
				t.Fatalf("dispatch: %v", err)
			}
		})
	}
}

func TestW13g3UnavailableProxyMemorySurvivesRecoverableWait(t *testing.T) {
	h := newW13g3Harness(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"proxy-ok"}`))
	}))
	defer server.Close()
	h.engine.Config.AccountConcurrencyRetryBudgetMs = 0
	h.driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	// a-1 绑定不可用代理：账户级放行 → 代理失败跳过并记账；周期后过滤标记
	// 可恢复 → 延迟后重试。代理配置不可用记忆按请求内终态保留（整池重扫只
	// 撤销连接级记忆），账户重扫时继续以 proxy:skipped 结束。
	proxyID := "proxy-1"
	proxyMsg := "proxy down"
	account := testAccounts("a-1")[0]
	account.ProxyProfileID = &proxyID
	account.ProxyProfileUnavailable = ptrBool(true)
	account.ProxyProfileErrorMessage = &proxyMsg
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := w13g3Args(t, req, []AccountCandidate{account})
	args.WaitForRecoverableFailures = true
	h.suppression.perAccountPlan = []w13g3Phase{{}}
	h.suppression.postCyclePlan = []w13g3Phase{{ids: []string{"a-1"}}, {}}
	_, err := h.engine.FetchFirstAvailableUpstream(context.Background(), args)
	var attemptErr *UpstreamAttemptError
	if !errorsAs(err, &attemptErr) {
		t.Fatalf("expected attempt error, got %v", err)
	}
	// 代理配置不可用是请求内终态：整池可恢复等待后的重扫不得撤销该记忆，
	// 账户必须继续以 proxy:skipped 结束，而不是重新准备并真实出站。
	if attemptErr.LastAttempt == nil || attemptErr.LastAttempt.UpstreamURL != "proxy:skipped" {
		t.Fatalf("不可用代理的终态记忆必须在可恢复等待后保留，got %#v", attemptErr.LastAttempt)
	}
}

// ---------------------------------------------------------------------------
// 准备收尾（高并发排队/繁忙分支已退役）
// ---------------------------------------------------------------------------

type w13g3ConcurrencyHC2 struct {
	fakeConcurrencyStore
	loadErr      error
	loadErrAfter int
	loadCalls    int
}

func (c *w13g3ConcurrencyHC2) LoadCurrentAsync(ctx context.Context, accountIDs []string) (map[string]int, error) {
	c.loadCalls++
	if c.loadErr != nil && (c.loadErrAfter == 0 || c.loadCalls > c.loadErrAfter) {
		return nil, c.loadErr
	}
	return map[string]int{}, nil
}

func (c *w13g3ConcurrencyHC2) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func TestW13g3PrepareSnapshotRefreshErrorSurfaces(t *testing.T) {
	req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)

	t.Run("snapshot refresh error surfaces", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Concurrency = &w13g3ConcurrencyHC2{loadErr: errW13g3}
		input := w13g3DispatchPrepInput(t, req, testAccounts("a-1", "a-2"), &w13g3Coordinator{})
		if _, err := pipeline.PrepareDispatchAccounts(context.Background(), input); !errors.Is(err, errW13g3) {
			t.Fatalf("expected refresh error, got %v", err)
		}
	})
}

func TestW13g3PrepareCapacityBusyFallback(t *testing.T) {
	req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)

	t.Run("capacity busy fallback attempted", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Concurrency = &w13g3ConcurrencyAlwaysBusy{}
		input := w13g3DispatchPrepInput(t, req, testAccounts("a-1", "a-2"),
			&w13g3Coordinator{nextFallback: &gatewayrouting.GatewayRouteFallbackDecision{Attempted: true}})
		result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if result.Outcome != gatewaypreauth.CandidateOutcomeFallback || result.Reason != "group_capacity_busy" {
			t.Fatalf("result = %#v", result)
		}
	})

	t.Run("capacity busy fallback error", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Concurrency = &w13g3ConcurrencyAlwaysBusy{}
		input := w13g3DispatchPrepInput(t, req, testAccounts("a-1", "a-2"), &w13g3Coordinator{fallbackErr: errW13g3})
		if _, err := pipeline.PrepareDispatchAccounts(context.Background(), input); !errors.Is(err, errW13g3) {
			t.Fatalf("expected fallback error, got %v", err)
		}
	})

	t.Run("capacity ordering error surfaces", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		// busy 检查成功（第一次 LoadCurrent），排序（第二次）失败。
		engine.Concurrency = &w13g3ConcurrencyHC2{loadErr: errW13g3, loadErrAfter: 1}
		input := w13g3DispatchPrepInput(t, req, testAccounts("a-1", "a-2"), &w13g3Coordinator{})
		if _, err := pipeline.PrepareDispatchAccounts(context.Background(), input); !errors.Is(err, errW13g3) {
			t.Fatalf("expected capacity order error, got %v", err)
		}
	})

	t.Run("hot quality order error on normal group", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Concurrency = &w13g3ConcurrencyHC2{}
		engine.HotQuality = &w13g3HotQuality{err: errW13g3}
		input := w13g3DispatchPrepInput(t, req, testAccounts("a-1", "a-2"), &w13g3Coordinator{})
		if _, err := pipeline.PrepareDispatchAccounts(context.Background(), input); !errors.Is(err, errW13g3) {
			t.Fatalf("expected hot quality error, got %v", err)
		}
	})

	t.Run("claim reorder error settles exploration", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Concurrency = &w13g3ConcurrencyHC2{}
		settled := ""
		engine.HotQuality = &w13g3HotQualityWithSettle{settle: func(ctx context.Context, outcome string) error {
			settled = outcome
			return nil
		}}
		affinity := &w13g3Affinity{claimID: "a-2", orderErrOn: 2}
		engine.Affinity = affinity
		input := w13g3DispatchPrepInput(t, req, testAccounts("a-1", "a-2"), &w13g3Coordinator{})
		if _, err := pipeline.PrepareDispatchAccounts(context.Background(), input); !errors.Is(err, errW13g3) {
			t.Fatalf("expected claim reorder error, got %v", err)
		}
		if settled != "not_dispatched" {
			t.Fatalf("settle outcome = %q", settled)
		}
	})
}

type w13g3HotQualityWithSettle struct {
	w13g3HotQuality
	settle func(ctx context.Context, outcome string) error
}

func (q *w13g3HotQualityWithSettle) OrderAsync(ctx context.Context, input HotQualityOrderInput) (HotQualityOrder, error) {
	order, err := q.w13g3HotQuality.OrderAsync(ctx, input)
	if err != nil {
		return order, err
	}
	order.ExplorationReservation = &HotQualityReservation{}
	order.SettleExplorationAfterDispatch = q.settle
	return order, nil
}

// ---------------------------------------------------------------------------
// RequestUpstream 传输错误路径
// ---------------------------------------------------------------------------

type w13g3Governor struct{ err error }

func (g *w13g3Governor) Acquire(ctx context.Context) (func(), error) {
	if g.err != nil {
		return nil, g.err
	}
	return func() {}, nil
}

type w13g3Policy struct{ err error }

func (p *w13g3Policy) PrepareSafeUpstreamRequestURL(ctx context.Context, rawURL string) (*url.URL, error) {
	if p.err != nil {
		return nil, p.err
	}
	return url.Parse(rawURL)
}

func TestW13g3RequestUpstreamErrorPaths(t *testing.T) {
	t.Run("governor error surfaces", func(t *testing.T) {
		_, err := RequestUpstream(context.Background(), "https://upstream.example/v1", UpstreamRequestOptions{Method: http.MethodPost}, TransportDeps{Governor: &w13g3Governor{err: errW13g3}})
		if !errors.Is(err, errW13g3) {
			t.Fatalf("expected governor error, got %v", err)
		}
	})
	t.Run("policy error surfaces", func(t *testing.T) {
		_, err := RequestUpstream(context.Background(), "https://upstream.example/v1", UpstreamRequestOptions{Method: http.MethodPost}, TransportDeps{
			Governor: &w13g3Governor{}, URLPolicy: &w13g3Policy{err: &UnsafeUpstreamURLError{Message: "unsafe"}},
		})
		var unsafeErr *UnsafeUpstreamURLError
		if !errorsAs(err, &unsafeErr) {
			t.Fatalf("expected unsafe url error, got %v", err)
		}
	})
	t.Run("pre-canceled signal aborts", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := RequestUpstream(ctx, "https://upstream.example/v1", UpstreamRequestOptions{Method: http.MethodGet, Signal: ctx}, TransportDeps{})
		var aborted *UpstreamRequestAbortedError
		if !errorsAs(err, &aborted) {
			t.Fatalf("expected abort, got %v", err)
		}
	})
	t.Run("invalid proxy surfaces client error", func(t *testing.T) {
		_, err := RequestUpstream(context.Background(), "https://upstream.example/v1", UpstreamRequestOptions{
			Method: http.MethodGet, ProxyURL: "://bad-proxy",
		}, TransportDeps{})
		if err == nil {
			t.Fatal("expected proxy client error")
		}
	})
	t.Run("request timeout fires", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(300 * time.Millisecond)
			_, _ = w.Write([]byte("late"))
		}))
		defer server.Close()
		timeout := int64(30)
		_, err := RequestUpstream(context.Background(), server.URL, UpstreamRequestOptions{
			Method: http.MethodGet, RequestTimeoutMs: &timeout,
		}, TransportDeps{})
		var timeoutErr *UpstreamRequestTimeoutError
		if !errorsAs(err, &timeoutErr) {
			t.Fatalf("expected request timeout, got %v", err)
		}
	})
	t.Run("unsupported encoding fails", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "bogus")
			_, _ = w.Write([]byte("data"))
		}))
		defer server.Close()
		_, err := RequestUpstream(context.Background(), server.URL, UpstreamRequestOptions{Method: http.MethodGet}, TransportDeps{})
		var encodingErr *UnsupportedUpstreamResponseEncodingError
		if !errorsAs(err, &encodingErr) {
			t.Fatalf("expected encoding error, got %v", err)
		}
	})
}
