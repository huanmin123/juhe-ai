package gatewaydispatch

import (
	"context"
	"errors"
	"math"
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

func TestSameAccountRetryWindowBoundaries(t *testing.T) {
	for _, tc := range []struct {
		available, wait int64
		fits            bool
	}{
		{30000, 0, false}, {30001, 0, true}, {30001, 3000, false}, {33000, 3000, false}, {33001, 3000, true},
		{32000, math.MaxInt64, false}, {math.MaxInt64 - gatewayrouting.DefaultGatewayFinalResponseReserveMs, 3000, true},
	} {
		if got := sameAccountRetryFits(tc.available+gatewayrouting.DefaultGatewayFinalResponseReserveMs, tc.wait, 30000); got != tc.fits {
			t.Errorf("available=%d wait=%d fits=%v", tc.available, tc.wait, got)
		}
	}
}

type windowLocks struct {
	*scriptedLocks
	block               bool
	abandoned           []string
	abandonCtxErr       error
	abandonErr          error
	cancelBeforeConsume context.CancelFunc
	consumeErr          error
}

func (s *windowLocks) FindStateAsync(context.Context, string) (*AccountLockStateView, error) {
	if s.block {
		return &AccountLockStateView{Generation: 1, IncidentID: "incident", BlocksCrossAccount: true}, nil
	}
	return nil, nil
}

func (s *windowLocks) AbandonRetryReservationAsync(ctx context.Context, lease AccountLockRetryLease) error {
	s.abandoned = append(s.abandoned, lease.LeaseID)
	s.abandonCtxErr = ctx.Err()
	return errors.Join(s.abandonCtxErr, s.abandonErr)
}

func (s *windowLocks) ConsumeRetryLeaseAsync(ctx context.Context, accountID, leaseID string) (bool, error) {
	if s.cancelBeforeConsume != nil {
		s.cancelBeforeConsume()
	}
	allowed, err := s.scriptedLocks.ConsumeRetryLeaseAsync(ctx, accountID, leaseID)
	return allowed, errors.Join(err, ctx.Err(), s.consumeErr)
}

func TestSameAccountRetryWindowDispatch(t *testing.T) {
	for _, tc := range []struct {
		name              string
		locked, longLease bool
	}{
		{"immediate_backup", false, false}, {"cannot_bypass_lock", true, false}, {"abandon_long_lease", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := sequentialServer(t, 1, http.StatusTooManyRequests), sequentialServer(t, 0, http.StatusBadGateway)
			defer a.Close()
			defer b.Close()
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {a.URL + "/v1/chat/completions"}, "a-2": {b.URL + "/v1/chat/completions"}}
			locks := &windowLocks{scriptedLocks: &scriptedLocks{}, block: tc.locked}
			engine.Locks = locks
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1", "a-2"))
			args.Settings.GatewayAttemptStartMinWindowMs = 30000
			args.Settings.TemporaryUnschedulableRetryIntervalSeconds = 3
			if tc.longLease {
				args.Settings.TemporaryUnschedulableRetryIntervalSeconds = 1
				locks.acquireResults = []LockLeaseAcquire{{Allowed: true, LeaseID: "reserved", WaitMs: 5000}}
			}
			withWallBudgetMs(t, &args, gatewayupstream.NowMs(), 34500)
			result, err := engine.FetchFirstAvailableUpstream(t.Context(), args)
			if err == nil {
				defer result.Response.Body.Close()
			}
			n := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts()
			if tc.longLease {
				var budgetErr *GatewayRequestWallBudgetExhaustedError
				if !errors.As(err, &budgetErr) || n != 1 || len(locks.abandoned) != 1 || locks.abandoned[0] != "reserved" || locks.consumeCalls.Load() != 0 {
					t.Fatalf("long lease: attempts=%d abandoned=%v err=%v", n, locks.abandoned, err)
				}
			} else if tc.locked {
				if err == nil || n != 1 {
					t.Fatalf("lock bypassed: attempts=%d err=%v", n, err)
				}
			} else if err != nil || result.Account.ID != "a-2" || n != 2 || locks.calls.Load() != 0 {
				t.Fatalf("expected immediate backup: attempts=%d lock reservations=%d err=%v", n, locks.calls.Load(), err)
			}
		})
	}
}

func TestSameAccountRetryWindowUsesLockSchedule(t *testing.T) {
	due := LockLeaseAcquire{Allowed: true, LeaseID: "due"}
	for _, tc := range []struct {
		name   string
		leases []LockLeaseAcquire
	}{
		{"already_due", []LockLeaseAcquire{due}},
		{"due_after_short_wait", []LockLeaseAcquire{{WaitMs: 1}, due}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := sequentialServer(t, 1, http.StatusTooManyRequests)
			defer server.Close()
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			locks := &windowLocks{scriptedLocks: &scriptedLocks{acquireResults: tc.leases}, block: true}
			locks.consumeAllowed.Store(true)
			engine.Locks = locks
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 30000
			args.Settings.TemporaryUnschedulableRetryIntervalSeconds = 3
			withWallBudgetMs(t, &args, gatewayupstream.NowMs(), 32000+gatewayrouting.DefaultGatewayFinalResponseReserveMs)
			result, err := engine.FetchFirstAvailableUpstream(t.Context(), args)
			if err != nil {
				t.Fatal(err)
			}
			defer result.Response.Body.Close()
			defer result.ReleaseAccountLockRetryLease(false)
			n := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts()
			if result.Account.ID != "a-1" || n != 2 || locks.calls.Load() != int64(len(tc.leases)) || locks.consumeCalls.Load() != 1 || len(locks.abandoned) != 0 {
				t.Fatalf("account=%s attempts=%d acquired=%d consumed=%d abandoned=%v", result.Account.ID, n, locks.calls.Load(), locks.consumeCalls.Load(), locks.abandoned)
			}
		})
	}
}

type newlyLockedWindow struct {
	*windowLocks
	reads int
}

func (s *newlyLockedWindow) FindStateAsync(ctx context.Context, accountID string) (*AccountLockStateView, error) {
	s.reads++
	switch s.reads {
	case 1:
		return nil, nil // 首次派发前未观察到锁行。
	case 2:
		return s.windowLocks.FindStateAsync(ctx, accountID) // 失败记账后第一次读到锁行。
	default:
		return nil, errors.New("lock state unavailable")
	}
}

func TestSameAccountRetryWindowRetainsNewLockObservation(t *testing.T) {
	server := sequentialServer(t, 1, http.StatusTooManyRequests)
	defer server.Close()
	engine, driver, _ := newTestEngine(t)
	driver.urlByAccount = map[string][]string{"a-1": {server.URL}, "a-2": {server.URL}}
	locks := &newlyLockedWindow{windowLocks: &windowLocks{scriptedLocks: &scriptedLocks{}, block: true}}
	engine.Locks = locks
	args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":false}`), testAccounts("a-1", "a-2"))
	args.Settings.GatewayAttemptStartMinWindowMs = 30000
	args.Settings.TemporaryUnschedulableRetryIntervalSeconds = 3
	args.Settings.TemporaryUnschedulableRetryAttempts = 0
	withWallBudgetMs(t, &args, gatewayupstream.NowMs(), 32000+gatewayrouting.DefaultGatewayFinalResponseReserveMs)
	_, err := engine.FetchFirstAvailableUpstream(t.Context(), args)
	var hold *AccountLockHoldError
	if !errors.As(err, &hold) || locks.reads < 3 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 {
		t.Fatalf("reads=%d attempts=%d err=%v", locks.reads, args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(), err)
	}
}

func TestSameAccountRetryReturnsUnconsumedReservation(t *testing.T) {
	wait := LockLeaseAcquire{WaitMs: 1}
	held := LockLeaseAcquire{Allowed: true, LeaseID: "owned", WaitMs: 1}
	due := LockLeaseAcquire{Allowed: true, LeaseID: "owned"}
	consumeErr := errors.New("consume failed")
	abandonErr := errors.New("abandon failed")
	for _, tc := range []struct {
		name                string
		leases              []LockLeaseAcquire
		wantConsume         int64
		wantErr, cleanupErr error
		wantAbandon         bool
	}{
		{"reacquired_with_wait", []LockLeaseAcquire{wait, held}, 0, nil, nil, true},
		{"reacquired_consume_failed", []LockLeaseAcquire{wait, due}, 1, consumeErr, nil, true},
		{"reacquired_consume_refused", []LockLeaseAcquire{wait, due}, 1, nil, nil, true},
		{"cancel_before_consume", []LockLeaseAcquire{held}, 1, context.Canceled, nil, true},
		{"consume_and_abandon_failed", []LockLeaseAcquire{held}, 1, consumeErr, abandonErr, true},
		{"consume_refused", []LockLeaseAcquire{held}, 1, nil, nil, true},
		{"not_owned", []LockLeaseAcquire{{LeaseID: "other", WaitMs: 600000}}, 0, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := sequentialServer(t, 1, http.StatusTooManyRequests)
			defer server.Close()
			engine, driver, _ := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {server.URL + "/v1/chat/completions"}}
			locks := &windowLocks{scriptedLocks: &scriptedLocks{acquireResults: tc.leases}, block: true, abandonErr: tc.cleanupErr}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.wantErr == context.Canceled {
				locks.cancelBeforeConsume = cancel
			} else {
				locks.consumeErr = tc.wantErr
			}
			engine.Locks = locks
			req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
			args := fastDispatchArgs(t, req, testAccounts("a-1"))
			args.Signal = ctx
			_, err := engine.FetchFirstAvailableUpstream(ctx, args)
			if err == nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) || tc.cleanupErr != nil && !errors.Is(err, tc.cleanupErr) {
				t.Fatalf("dispatch error = %v, want %v / %v", err, tc.wantErr, tc.cleanupErr)
			}
			if locks.calls.Load() != int64(len(tc.leases)) || locks.consumeCalls.Load() != tc.wantConsume || locks.releaseCalls.Load() != 0 || args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts() != 1 {
				t.Fatalf("acquired=%d consumed=%d released=%d", locks.calls.Load(), locks.consumeCalls.Load(), locks.releaseCalls.Load())
			}
			if tc.wantAbandon {
				if len(locks.abandoned) != 1 || locks.abandoned[0] != "owned" || locks.abandonCtxErr != nil {
					t.Fatalf("abandoned=%v ctx=%v", locks.abandoned, locks.abandonCtxErr)
				}
			} else if len(locks.abandoned) != 0 {
				t.Fatalf("abandoned foreign lease %v", locks.abandoned)
			}
		})
	}
}

// 固定为两个合规文本候选，后备首试立即给出确定结果。缩减一次同号机会
// 只影响主账户的第二次 429。用真实派发器、零延迟排除计时噪声，不改生产策略。
func TestFast429EarlySwitchCounterexample(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		failures, backupFail int
		want                 [2]string
		attempts             [2]int
	}{
		{"first_success", 0, 0, [2]string{"a-1", "a-1"}, [2]int{1, 1}},
		{"first_retry_recovers", 1, 0, [2]string{"a-1", "a-1"}, [2]int{2, 2}},
		{"healthy_backup", 3, 0, [2]string{"a-2", "a-2"}, [2]int{4, 3}},
		{"third_send_recovers_backup_rejects", 2, 1, [2]string{"a-1", ""}, [2]int{3, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 2; i++ {
				a, b := sequentialServer(t, tc.failures, http.StatusTooManyRequests), sequentialServer(t, tc.backupFail, http.StatusBadRequest)
				defer a.Close()
				defer b.Close()
				engine, driver, _ := newTestEngine(t)
				driver.urlByAccount = map[string][]string{"a-1": {a.URL + "/v1/chat/completions"}, "a-2": {b.URL + "/v1/chat/completions"}}
				req := newTestRequest(t, `{"model":"gpt-test","stream":false}`)
				args := fastDispatchArgs(t, req, testAccounts("a-1", "a-2"))
				args.Settings.TemporaryUnschedulableRetryAttempts = int64(2 - i)
				result, err := engine.FetchFirstAvailableUpstream(t.Context(), args)
				got := ""
				if err == nil {
					got = result.Account.ID
					_ = result.Response.Body.Close()
				} else {
					var upstreamErr *UpstreamAttemptError
					if !errors.As(err, &upstreamErr) || upstreamErr.LastAttempt == nil || upstreamErr.LastAttempt.Status != http.StatusBadRequest {
						t.Fatalf("unexpected error: %v", err)
					}
				}
				n := args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts()
				if got != tc.want[i] || n != tc.attempts[i] {
					t.Fatalf("variant %d account=%q attempts=%d err=%v", i, got, n, err)
				}
			}
		})
	}
}
