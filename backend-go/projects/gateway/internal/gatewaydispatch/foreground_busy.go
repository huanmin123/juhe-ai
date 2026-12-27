package gatewaydispatch

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// ForegroundBusyWindow 仅由请求循环使用。跨组只继承首次让位时确定的截止，
// 原组没有可切后备时可继续使用本组的暂忙集合。
type ForegroundBusyWindow struct {
	deadlineMs int64
	groupID    string
	pending    map[string]gatewayaccounteffects.GatewayKeyModelCapability
	cursor     int
	backoffMs  int64
}

// 单候选复检时出现的短屏蔽到期即从存储消失，不能等模型窗口结束才查。
// 只记当前整池轮次的结果，重扫时仍由原过滤器判定是否真的可以派发。
type foregroundSuppressionRound struct {
	ids     []string
	retryAt int64
}

func (s *foregroundSuppressionRound) observe(id string, retryAfterMs *int64) {
	s.ids = append(s.ids, id)
	if retryAfterMs != nil {
		at := gatewayupstream.NowMs() + *retryAfterMs
		if s.retryAt == 0 || at < s.retryAt {
			s.retryAt = at
		}
	}
}

func (s *foregroundSuppressionRound) clip(delayMs int64) int64 {
	if s.retryAt == 0 {
		return delayMs
	}
	return min(delayMs, max(1, s.retryAt-gatewayupstream.NowMs()))
}

type foregroundPeeker interface {
	PeekForeground(context.Context, gatewayaccounteffects.GatewayKeyModelCapability) (gatewayaccounteffects.KeyModelForegroundDecision, error)
}

// ModelDemandObserver 只附着在真实业务轮次，沿用当前路径读写，不改变首批准入。
type ModelDemandObserver interface {
	gatewayaccounteffects.ModelHealthObserver
	BusinessPathHealth(context.Context, gatewayaccounteffects.GatewayKeyModelCapability) (gatewayaccounteffects.BusinessPathAdmission, error)
	ObserveAdmission(context.Context, gatewayaccounteffects.GatewayKeyModelCapability, gatewayaccounteffects.AttemptPreparationStatus, bool)
}

// ModelWaitUntil 与首批候选共用一次等待上限，跨组和重入均不可续期。
func (w *ForegroundBusyWindow) ModelWaitUntil(now time.Time, remainingMs int64) time.Time {
	if remainingMs <= 0 {
		return time.Time{}
	}
	if w.deadlineMs == 0 {
		w.deadlineMs = now.UnixMilli() + keyModelForegroundQueueWaitMs
	}
	if now.UnixMilli() >= w.deadlineMs {
		return time.Time{}
	}
	return time.UnixMilli(now.UnixMilli() + min(remainingMs, w.deadlineMs-now.UnixMilli()))
}

func (e *Engine) foregroundWindow(args *FetchFirstAvailableUpstreamArgs, lane string) *ForegroundBusyWindow {
	c := args.RequestCoordination
	if c.Scope != CoordinationScopeGatewayRequest || c.SameAccountRetry != nil || c.AccountLockRetryLease != nil ||
		c.RequestBodyOverride != nil || c.SemanticRetryID != "" || c.FamilyLockFamilyID != "" ||
		c.RequestAttemptTracker == nil || c.RequestAttemptTracker.RealOutboundAttempts() != 0 ||
		args.UsageContext.TrafficSource != gatewaypreauth.TrafficSourceGateway || !args.AccountStateMutationEnabled ||
		args.ForegroundTargetPinned || args.PreAcquiredConcurrency != nil || args.AccountCircuitConfirmation != nil ||
		args.SessionAffinityOwnerAccountID != "" || args.SessionAffinityOwnerEstablished || args.BypassKeyModelAdmission ||
		lane != "text" || !gatewaypreauth.NonStreamForDispatch(args.Req, args.DownstreamProtocol) {
		return nil
	}
	if _, ok := e.KeyModelStore.(foregroundPeeker); !ok || e.KeyModel == nil || e.Locks == nil {
		return nil
	}
	if c.ForegroundBusy == nil {
		c.ForegroundBusy = &ForegroundBusyWindow{}
	}
	w := c.ForegroundBusy
	if w.groupID != args.UsageContext.GroupID {
		*w = ForegroundBusyWindow{deadlineMs: w.deadlineMs, groupID: args.UsageContext.GroupID}
	}
	return w
}

func (w *ForegroundBusyWindow) contains(id string) bool {
	_, ok := w.pending[id]
	return ok
}

func (e *Engine) deferForegroundBusy(ctx context.Context, c *upstreamAttemptLoopContext, route gatewayaccounteffects.GatewayKeyModelCapability, preparation gatewayaccounteffects.GatewayKeyModelAttemptPreparation) bool {
	in := c.in
	w := in.foregroundBusy
	if w == nil || in.familyLocked || c.halfOpenLease != nil || in.coordination.RequestAttemptTracker.RealOutboundAttempts() != 0 ||
		(in.accountCircuitAttempt != nil && in.accountCircuitAttempt.IsConfirmation()) ||
		accountLockObservationPresent(in.activeAccountLockObservation) || *in.activeAccountLockRetryLease != nil || *in.activeSameAccountRetryID != "" {
		return false
	}
	// 正常派发的锁观察在许可之后。此处不能把尚未观察过的活动锁当作可切换。
	observedAt := gatewayupstream.NowMs()
	state, err := e.Locks.FindStateAsync(ctx, c.account.ID)
	if err != nil {
		in.auditCapture.AddGatewayMetadata("account_lock_state_read_failed", map[string]any{"accountId": c.account.ID, "reason": "foreground_busy"})
		slog.Warn("暂忙候选无法确认账户锁，沿用原候选等待", "accountId", c.account.ID, "error", err.Error())
		return false
	}
	if state != nil {
		if accountLockBlocksCrossAccount(*state) {
			return false
		}
		// 已读到锁行时，和派发前观察相同，最终复核读错不能放行跨账户。
		*in.activeAccountLockObservation = &AccountLockObservation{Generation: state.Generation, IncidentID: state.IncidentID}
	}
	if w.deadlineMs == 0 {
		w.deadlineMs = observedAt + keyModelForegroundQueueWaitMs
	}
	if w.pending == nil {
		w.pending = make(map[string]gatewayaccounteffects.GatewayKeyModelCapability)
	}
	w.pending[c.account.ID] = route
	in.auditCapture.AddGatewayMetadata("key_model_foreground_dispatch_skip", map[string]any{
		"accountId": c.account.ID, "outcome": "busy", "action": "defer",
		"capabilityHash": preparation.CapabilityHash, "wakeSequence": preparation.WakeSequence,
	})
	return true
}

func (w *ForegroundBusyWindow) remaining(args *FetchFirstAvailableUpstreamArgs) int64 {
	if w == nil || len(w.pending) == 0 {
		return 0
	}
	c := args.RequestCoordination
	now := gatewayupstream.NowMs()
	left := min(w.deadlineMs-now, c.ServerRetryBudget.RemainingMs(nil))
	if wall := c.GatewayRequestWallBudget; wall != nil {
		left = min(left, wall.RemainingMs(now)-gatewayrouting.DefaultGatewayFinalResponseReserveMs-args.Settings.GatewayAttemptStartMinWindowMs)
	}
	return max(0, left)
}

// 切组失败重入时不恢复当前候选窗口之外的账户。仅实际轮询才推进游标。
func (w *ForegroundBusyWindow) next(pool []AccountCandidate) (AccountCandidate, int) {
	for offset := range pool {
		i := (w.cursor + offset) % len(pool)
		if w.contains(pool[i].ID) {
			return pool[i], i
		}
	}
	return AccountCandidate{}, -1
}

// 只在整池无可派发候选时计时，包含切组前的一次短退避。
func waitCapacityDelay(signal context.Context, budget *gatewaypreauth.ServerRetryBudget, ms int64) error {
	budget.BeginNoAvailableWait(nil)
	defer budget.PauseNoAvailableWait(nil)
	if err := waitForDelayMs(signal, ms); err != nil {
		if err == context.Canceled {
			return &UpstreamRequestAbortedError{Message: "请求已取消"}
		}
		return err
	}
	return nil
}

// 只读提示不能代替准入。有空位时回到候选入口重新过硬门、取槽和申请许可。
// 存在其他容量失败时同时照顾并发或 RPM 的下一次唤醒，不能只等较晚的重置点。
func (w *ForegroundBusyWindow) wait(signal context.Context, args *FetchFirstAvailableUpstreamArgs, pool []AccountCandidate,
	store foregroundPeeker, capacityDelayMs int64, last **UpstreamAttempt) (string, error) {
	nextCapacity := gatewayupstream.NowMs() + capacityDelayMs
	for {
		remaining := w.remaining(args)
		if remaining <= 0 {
			return "", nil
		}
		account, index := w.next(pool)
		if index < 0 {
			return "", nil
		}
		if w.backoffMs == 0 {
			w.backoffMs = min(100, max(1, keyModelForegroundQueueWaitMs/4))
		} else {
			w.backoffMs = min(500, 2*w.backoffMs)
		}
		delay := min(remaining, w.backoffMs-rand.Int64N(w.backoffMs/10+1))
		if capacityDelayMs > 0 {
			delay = min(delay, nextCapacity-gatewayupstream.NowMs())
		}
		if delay <= 0 {
			return "", nil
		}
		if err := waitCapacityDelay(signal, args.RequestCoordination.ServerRetryBudget, delay); err != nil {
			if abort := throwIfRequestAborted(signal); abort != nil {
				return "", abort
			}
			return "", err
		}
		if w.remaining(args) <= 0 {
			return "", nil
		}
		w.cursor = index + 1
		status, err := store.PeekForeground(signal, w.pending[account.ID])
		// 轻探测可以在原四个首批许可仍被占用时完成。仅对仍暂忙的单条
		// 路径按原节奏复核，不扫候选池。实际派发仍重新取槽并检查版本。
		if demand := args.RequestCoordination.ModelDemand; err == nil && status == gatewayaccounteffects.ForegroundBusy && demand != nil {
			health, readErr := demand.BusinessPathHealth(signal, w.pending[account.ID])
			switch {
			case readErr != nil:
				err = readErr
			case health.Blocked:
				status = gatewayaccounteffects.ForegroundBlocked
			case health.VerifiedAtMs > 0:
				status = gatewayaccounteffects.ForegroundAdmitted
			}
		}
		if err != nil {
			if abort := throwIfRequestAborted(signal); abort != nil {
				return "", abort
			}
			slog.Warn("复查模型前台许可失败", "accountId", account.ID, "error", err.Error())
			*last = keyModelUnavailableAttempt(account, "state_unavailable")
			delete(w.pending, account.ID)
		} else if status == gatewayaccounteffects.ForegroundAdmitted {
			if w.remaining(args) <= 0 {
				return "", nil
			}
			delete(w.pending, account.ID)
			return account.ID, nil
		} else if status == gatewayaccounteffects.ForegroundBlocked {
			*last = keyModelUnavailableAttempt(account, string(status))
			delete(w.pending, account.ID)
		}
		if capacityDelayMs > 0 && gatewayupstream.NowMs() >= nextCapacity {
			return "", nil
		}
	}
}
