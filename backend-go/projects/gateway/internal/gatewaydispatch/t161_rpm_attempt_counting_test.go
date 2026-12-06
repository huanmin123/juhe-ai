package gatewaydispatch

// T161：RPM 必须按真实上游出站尝试逐次计数。TryAcquire 已为当前并发槽的
// 首次出站计 1 次；同一槽内的同账户重试、Key 轮换和 OAuth 刷新在出站前再
// 逐次消费。断言统一用「acquire + consume = 实际上游请求数」，避免只测内部
// 调用次数而漏掉真实出站。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
)

type t161RPMCountingStore struct {
	mu            sync.Mutex
	acquires      int
	consumes      int
	active        map[string]int
	releases      int
	refunds       int
	rejectAccount string
}

func (s *t161RPMCountingStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *t161RPMCountingStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}

func (s *t161RPMCountingStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]AccountRPMState, error) {
	return map[string]AccountRPMState{}, nil
}

func (s *t161RPMCountingStore) TryAcquireAsync(_ context.Context, accountID string, concurrencyLimit int, options AccountConcurrencyAcquireOptions) (ConcurrencySlot, error) {
	s.mu.Lock()
	if s.active == nil {
		s.active = map[string]int{}
	}
	s.acquires++
	s.active[accountID]++
	acquires := s.acquires
	s.mu.Unlock()
	laneLimit := concurrencyLimit
	if options.LaneLimit != nil {
		laneLimit = *options.LaneLimit
	}
	return ConcurrencySlot{
		Acquired:        true,
		Current:         1,
		Limit:           concurrencyLimit,
		Lane:            options.Lane,
		LaneCurrent:     1,
		LaneLimit:       laneLimit,
		RPMCurrent:      acquires,
		RPMLimit:        options.RPMLimit,
		RPMResetAtMs:    gatewayupstream.NowMs() + 60_000,
		Release:         func() { s.release(accountID) },
		ReleaseUnused:   func() { s.refund(accountID) },
		MarkFirstOutput: func() {},
	}, nil
}

func (s *t161RPMCountingStore) release(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[accountID]--
	s.releases++
}

// refund 记录「未出站释放」的退还次数（T303②）：引擎包装在首次出站前释放
// 槽位时调用 ReleaseUnused，RPM 方程中与 acquire 的一对一预记相抵。
func (s *t161RPMCountingStore) refund(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[accountID]--
	s.refunds++
}

func (s *t161RPMCountingStore) countsWithRefunds() (acquires, consumes, refunds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acquires, s.consumes, s.refunds
}

func (s *t161RPMCountingStore) ConsumeRPM(_ context.Context, accountID string, rpmLimit int) (bool, int, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consumes++
	if accountID == s.rejectAccount {
		return false, rpmLimit, gatewayupstream.NowMs() + 60_000, nil
	}
	return true, s.consumes, gatewayupstream.NowMs() + 60_000, nil
}

func (s *t161RPMCountingStore) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acquires + s.consumes
}

func (s *t161RPMCountingStore) counts() (acquires, consumes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acquires, s.consumes
}

// countUpstream 返回计数服务器；所有请求按固定状态码失败。
func countUpstream(t *testing.T, status int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream down","type":"server_error","code":"upstream_error"}}`))
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func TestT161RPMConsumeRejectionReleasesSlotAndSkipsCandidate(t *testing.T) {
	failServer, _ := countUpstream(t, http.StatusInternalServerError)
	okServer := sequentialServer(t, 0, http.StatusOK)
	t.Cleanup(okServer.Close)
	engine, driver, _ := newTestEngine(t)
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
		t.Fatalf("a-1 RPM 消费拒绝后应切换到 a-2：%v", err)
	}
	if result.Account.ID != "a-2" {
		t.Fatalf("应选中 a-2，got %s", result.Account.ID)
	}
	if result.Response != nil && result.Response.Body != nil {
		_ = result.Response.Body.Close()
	}
	store.mu.Lock()
	activeFirst, releases := store.active["a-1"], store.releases
	store.mu.Unlock()
	if activeFirst != 0 || releases < 1 {
		t.Fatalf("RPM 消费拒绝必须释放 a-1 并发槽：active=%d releases=%d", activeFirst, releases)
	}
}

func TestT161RPMCountsSameAccountRetries(t *testing.T) {
	server, outbound := countUpstream(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	store := &t161RPMCountingStore{}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := testAccounts("a-1")[0]
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	args.Settings.SameAccountRetryFastFailMaxMs = 60_000
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatal("同账户重试耗尽后应返回上游失败")
	}
	acquires, consumes := store.counts()
	if got := store.total(); got != int(outbound.Load()) {
		t.Fatalf("RPM 计数 = %d（acquire %d + consume %d），实际出站 = %d", got, acquires, consumes, outbound.Load())
	}
	if acquires != 1 || consumes != 2 || outbound.Load() != 3 {
		t.Fatalf("同账户重试应 1 次占位 + 2 次消费 = 3 次出站：acquire=%d consume=%d outbound=%d", acquires, consumes, outbound.Load())
	}
}

func TestT161RPMCountsKeyRotation(t *testing.T) {
	server, outbound := countUpstream(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	store := &t161RPMCountingStore{}
	engine.Concurrency = store
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := multiKeyTestAccount("a-1", "key-a", "key-b")
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatal("两把 Key 均失败后应返回上游失败")
	}
	acquires, consumes := store.counts()
	if got := store.total(); got != int(outbound.Load()) {
		t.Fatalf("RPM 计数 = %d（acquire %d + consume %d），实际出站 = %d", got, acquires, consumes, outbound.Load())
	}
	if outbound.Load() != 2 || acquires != 1 || consumes != 1 {
		t.Fatalf("Key 轮换应 1 次占位 + 1 次消费 = 2 次出站：outbound=%d acquire=%d consume=%d", outbound.Load(), acquires, consumes)
	}
}

// TestT161RPMEquationWithBusyRefund 是 T303② 的行为级方程：busy 轮询的
// 未出站重取由 ReleaseUnused 退还，RPM 计数满足
// acquire + consume - refund == 实际出站。
func TestT161RPMEquationWithBusyRefund(t *testing.T) {
	server, outbound := countUpstream(t, http.StatusInternalServerError)
	engine, driver, _ := newTestEngine(t)
	engine.Config.KeyModelForegroundQueuePollMs = 5
	engine.KeyModel = &fakeKeyModelAdmission{statuses: map[string][]gatewayaccounteffects.AttemptPreparationStatus{
		"a-1": {gatewayaccounteffects.AttemptPreparationBusy, gatewayaccounteffects.AttemptPreparationAdmitted},
	}}
	engine.FailureDispatcher = &tryNextKeyDispatcher{}
	store := &t161RPMCountingStore{}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
	account := multiKeyTestAccount("a-1", "key-a", "key-b")
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatal("两把 Key 均失败后应返回上游失败")
	}
	acquires, consumes, refunds := store.countsWithRefunds()
	if got := acquires + consumes - refunds; got != int(outbound.Load()) {
		t.Fatalf("RPM 计数 = %d（acquire %d + consume %d - refund %d），实际出站 = %d",
			got, acquires, consumes, refunds, outbound.Load())
	}
	if acquires != 2 || consumes != 1 || refunds != 1 || outbound.Load() != 2 {
		t.Fatalf("busy 重取应 2 次占位（1 次退还）+ 1 次消费 = 2 次出站：acquire=%d consume=%d refund=%d outbound=%d",
			acquires, consumes, refunds, outbound.Load())
	}
}

// TestT161RPMRefundsUnstartedCandidate：占槽后在首次出站前被本地跳过
// （上游 URL 为空）的候选，释放时退还预记——RPM 计数为 0，不存在“占槽即计
// 一次”的未出站消耗（T303②/整池重扫同路径）。
func TestT161RPMRefundsUnstartedCandidate(t *testing.T) {
	engine, driver, _ := newTestEngine(t)
	store := &t161RPMCountingStore{}
	engine.Concurrency = store
	driver.urlByAccount = map[string][]string{"a-1": {}} // 显式空 URL：候选在出站前跳过
	account := testAccounts("a-1")[0]
	account.RPMLimit = 10
	req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
	args := fastDispatchArgs(t, req, []AccountCandidate{account})
	if _, err := engine.FetchFirstAvailableUpstream(context.Background(), args); err == nil {
		t.Fatal("无上游 URL 的池应耗尽失败")
	}
	acquires, consumes, refunds := store.countsWithRefunds()
	if acquires != 1 || consumes != 0 || refunds != 1 {
		t.Fatalf("未出站跳过应 1 次占位 + 1 次退还、0 次消费：acquire=%d consume=%d refund=%d",
			acquires, consumes, refunds)
	}
	if got := acquires + consumes - refunds; got != 0 {
		t.Fatalf("RPM 计数 = %d，want 0（未真实出站）", got)
	}
}
