package operationlog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// LeaseKeeper holds the single-row F4 persistence owner lease
// (f4-operation-log-persistence) on behalf of ONE process. Every F4 writer of
// this process — the in-process producer (management-plane writes, compose.go)
// and the resident retention owner (retention.go) — shares the same lease so
// the writers of one process can never fence each other out: the lease row has
// a single owner_id/fence_token, and any second acquisition would permanently
// fence the first holder (BUG: producer self-destructed via a zero-TTL renew
// and the sidecar then took the row over).
//
// Lifecycle (2026-09-28 revision, mirror of the auditlog.LeaseKeeper
// BUG-0196 semantics): StartLeaseKeeper acquires once; renewal runs on a
// ticker at ttl/3 (minimum 1s, the retired listener-era cadence). The renewal
// UPDATE is guarded by owner_id + fence_token + lease_until > db-clock, so a
// late retry can never renew somebody else's lease; the store reports logical
// rejection as renewed=false with nil error, therefore any renewal error is
// transport-class (timeout, network, 5xx) and does not prove the lease is
// gone. Transport-class failures keep retrying at the normal cadence inside
// the ownerRenewGraceFactor×TTL window since the first consecutive failure.
// Only a 0-row rejection (expired or taken over) or an exceeded grace window
// is terminal — the keeper records ErrOwnerLeaseLost (or the grace error),
// closes Lost, and stops renewing. reacquire revives a terminal keeper for
// the next supervisor restart of RunOwner with a fresh fence token; replaying
// the stored error without touching the database (the pre-revision behavior
// that left the gateway owner-less until a full process restart) is gone.
// ErrKeeperClosed 是 keeper 已 Close 后 Revive 被拒绝的哨兵错误（BUG-0360
// 改进项）：writer lease reviver 以 errors.Is 精确判定「已关闭」态并优雅
// 退出，不再对错误文案做 "closed" 子串桥接。文案沿用既有 Revive 拒绝错误
// 原文。
var ErrKeeperClosed = errors.New("F4 operation-log lease keeper 已关闭，复活会重建无法释放的租约，拒绝执行")

// LeaseMetricsObserver 是写租约 keeper 的指标打点观察者（T351，F3 auditlog
// 同构）：keeper 在续租传输类失败（放宽窗内记 Warn 的重试分支）与放弃所有
// 权（fatal）两个事件点回调；实现由 cmd 装配层注入（gatewayusage 指标面），
// keeper 与 prometheus 保持零依赖。nil 观察者是常态（retention keeper 与未
// 装配指标面的组合），打点静默跳过。
type LeaseMetricsObserver interface {
	ObserveLeaseRenewFailure()
	ObserveLeaseLost()
}

// metricsObserverSlot 包装观察者以便经 atomic.Pointer 安全发布（保留显式
// nil 语义：未注入 = 未打点，而非空观察者）。
type metricsObserverSlot struct {
	observer LeaseMetricsObserver
}

type LeaseKeeper struct {
	store Store
	owner string
	ttl   time.Duration
	log   *slog.Logger

	mu      sync.RWMutex
	lease   OwnerLease
	lostErr error
	lostCh  chan struct{}
	// lastLeaseRenewSuccess 是最近一次成功取得或续租租约的时刻（T351 指标
	// 面，抓取时读取）：启动获取、续租成功与复活重取都会刷新。Guarded by
	// mu。
	lastLeaseRenewSuccess time.Time
	// loopDone is closed when the current renewal-loop generation exits; it
	// lets reacquire wait for the old loop (and its unsynchronized fatal
	// bookkeeping) to fully stop before rebuilding one-shot state. Guarded by
	// mu.
	loopDone chan struct{}

	// metrics 是启动装配注入的指标打点观察者（T351）：atomic 指针保证启动
	// 期 setter 与续租 goroutine 的打点读取无数据竞争；nil（未注入）静默
	// 跳过。
	metrics atomic.Pointer[metricsObserverSlot]

	fatalOnce sync.Once
	stopCh    chan struct{}
	stopOnce  sync.Once
	closeOnce sync.Once
	// closed 记录 closeOnce 是否已耗尽：once 用尽后的再次 Close 会被静默
	// 跳过，掩盖 reacquire 重建租约后租约无法释放的现场。仅用于 Close 入口
	// 的跳过告警，不改变 Close 行为。
	closed atomic.Bool
}

// StartLeaseKeeper acquires the F4 persistence lease. ok=false means the row
// is currently held elsewhere (another active owner process); the caller must
// refuse to start rather than write fenced.
func StartLeaseKeeper(ctx context.Context, store Store, owner string, ttl time.Duration, logger *slog.Logger) (*LeaseKeeper, bool, error) {
	if ttl <= 0 {
		ttl = defaultOwnerLease
	}
	lease, ok, err := store.AcquireOwnerLease(ctx, owner, ttl)
	if err != nil || !ok {
		return nil, false, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	keeper := &LeaseKeeper{store: store, owner: owner, ttl: ttl, log: logger, lease: lease, lastLeaseRenewSuccess: time.Now(), lostCh: make(chan struct{}), stopCh: make(chan struct{})}
	keeper.startRenewLoop()
	return keeper, true, nil
}

// SetMetricsObserver 注入指标打点观察者（T351）：cmd 装配层在 keeper 创建
// 后立即调用一次；atomic 发布保证与续租 goroutine 的打点读取无数据竞争。
// nil 观察者保持未打点状态。
func (k *LeaseKeeper) SetMetricsObserver(observer LeaseMetricsObserver) {
	if observer == nil {
		return
	}
	k.metrics.Store(&metricsObserverSlot{observer: observer})
}

// leaseMetrics 返回当前注入的指标观察者（未注入返回 nil）。
func (k *LeaseKeeper) leaseMetrics() LeaseMetricsObserver {
	if slot := k.metrics.Load(); slot != nil {
		return slot.observer
	}
	return nil
}

// LeaseHeld 报告本进程当前是否持有有效写租约（T351 指标面，抓取时读取）：
// keeper 未进入 terminal（lostErr 为 nil）且租约非零。契约与 F3 audit
// keeper 的 Lease() 门禁一致。
func (k *LeaseKeeper) LeaseHeld() bool {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.lostErr == nil && k.lease != OwnerLease{}
}

// LastLeaseRenewSuccess 返回最近一次成功取得或续租 F4 owner lease 的时刻
// （T351 指标面，抓取时读取）：启动获取、续租成功与复活重取都会刷新；
// 失租后保留最后一次成功时刻，指标侧以 time.Since 计算租约老化秒数。
func (k *LeaseKeeper) LastLeaseRenewSuccess() time.Time {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.lastLeaseRenewSuccess
}

// Lease returns the currently held lease (owner + fence token). A terminal
// keeper returns a zero lease so a lost generation cannot keep renewing the
// row it no longer owns; fenced write paths already reject an empty owner
// or non-positive fence. Same contract as the F3 audit keeper.
func (k *LeaseKeeper) Lease() OwnerLease {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.lostErr != nil {
		return OwnerLease{}
	}
	return k.lease
}

// TTL returns the renewal interval base (the configured owner lease TTL).
func (k *LeaseKeeper) TTL() time.Duration {
	return k.ttl
}

// Lost is closed once the lease is lost; read LostError for the cause.
func (k *LeaseKeeper) Lost() <-chan struct{} {
	return k.lostCh
}

// LostError returns the terminal lease-loss cause (nil while held).
func (k *LeaseKeeper) LostError() error {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.lostErr
}

// ownerRenewGraceFactor bounds how long renewLoop tolerates transport-class
// renewal failures: the guarded renewal UPDATE makes an in-window retry safe,
// so one network jitter must not permanently kill the owner (production
// 2026-09: a single 5s renewal timeout used to go terminal and left the
// gateway permanently owner-less until a full process restart). After
// 2×TTL without a successful renewal the lease can no longer be assumed
// unexpired, so the keeper gives up ownership and lets the supervisor
// restart re-acquire fresh.
const ownerRenewGraceFactor = 2

// startRenewLoop registers a fresh loop generation and spawns it. The done
// channel is published under mu so reacquire can wait for this exact
// generation to exit.
func (k *LeaseKeeper) startRenewLoop() {
	done := make(chan struct{})
	k.mu.Lock()
	k.loopDone = done
	k.mu.Unlock()
	go k.renewLoop(done)
}

func (k *LeaseKeeper) renewLoop(done chan struct{}) {
	// close(done) is registered first so it runs last: the generation is only
	// reported as exited after fatal bookkeeping (and any safego recovery)
	// has completed, which is the ordering reacquire relies on.
	defer close(done)
	defer safego.Recover("operationlog.lease_keeper.renew_loop")
	interval := k.ttl / 3
	if interval < time.Second {
		interval = time.Second
	}
	grace := k.renewGraceWindow()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var firstFailure time.Time
	var consecutiveFailures int
	for {
		select {
		case <-k.stopCh:
			return
		case <-ticker.C:
			// BUG-0254：续租语句 PG 侧 lock_timeout=5s，ctx 窗口须大于
			// 锁等待+执行（min 与续租周期取小保持不变）。
			renewCtx, cancel := context.WithTimeout(context.Background(), minDuration(15*time.Second, interval))
			renewed, renewErr := k.store.RenewOwnerLease(renewCtx, k.Lease(), k.ttl)
			cancel()
			if renewErr != nil {
				// Transport-class failure: the lease stays plausibly unexpired,
				// so retry at the normal cadence. Each attempt keeps its own
				// bounded context; a lease that really did expire mid-window
				// surfaces as renewed=false (0 rows) on a later attempt.
				if firstFailure.IsZero() {
					firstFailure = time.Now()
				}
				consecutiveFailures++
				if time.Since(firstFailure) > grace {
					k.fatal(fmt.Errorf("续租 F4 operation-log owner lease 失败：连续 %d 次未成功，超过 %s 放宽窗口，放弃所有权: %w", consecutiveFailures, grace, renewErr))
					return
				}
				k.log.Warn("续租 F4 operation-log owner lease 失败；租约仍可能有效，按周期重试", "error", renewErr, "consecutiveFailures", consecutiveFailures, "graceWindow", grace.String())
				if observer := k.leaseMetrics(); observer != nil {
					observer.ObserveLeaseRenewFailure()
				}
				continue
			}
			recovered := consecutiveFailures
			firstFailure = time.Time{}
			consecutiveFailures = 0
			if !renewed {
				k.fatal(ErrOwnerLeaseLost)
				return
			}
			// 续租成功（含从连续失败中恢复）刷新指标面的上次成功时刻。
			k.mu.Lock()
			k.lastLeaseRenewSuccess = time.Now()
			k.mu.Unlock()
			if recovered > 0 {
				k.log.Info("续租 F4 operation-log owner lease 已从连续失败中恢复",
					"event", "operation_log_lease_renewal_recovered",
					"consecutiveFailures", recovered)
			}
		}
	}
}

// renewGraceWindow is the relaxed retry window for transport-class renewal
// failures: 2×TTL since the first consecutive failure (see
// ownerRenewGraceFactor).
func (k *LeaseKeeper) renewGraceWindow() time.Duration {
	return ownerRenewGraceFactor * k.ttl
}

func (k *LeaseKeeper) fatal(err error) {
	k.fatalOnce.Do(func() {
		if k.log != nil {
			lease := k.Lease()
			k.log.Error("F4 operation-log owner lease 丢失，放弃所有权", "error", err, "ownerID", lease.OwnerID, "fenceToken", lease.FenceToken)
		}
		k.mu.Lock()
		k.lostErr = err
		k.mu.Unlock()
		if observer := k.leaseMetrics(); observer != nil {
			observer.ObserveLeaseLost()
		}
		close(k.lostCh)
	})
}

// Close stops the renewal loop and releases the lease so a successor process
// can take over immediately. Closing an already-lost keeper only stops the
// loop (the row is no longer ours; ReleaseOwnerLease would report
// ErrOwnerLeaseLost).
func (k *LeaseKeeper) Close() {
	if k.closed.Load() {
		lease := k.Lease()
		k.log.Warn("F4 operation-log lease keeper 已关闭，跳过本次释放",
			"event", "operation_log_lease_close_skipped",
			"ownerID", lease.OwnerID, "fenceToken", lease.FenceToken)
		return
	}
	k.closeOnce.Do(func() {
		k.closed.Store(true)
		k.stopOnce.Do(func() { close(k.stopCh) })
		if k.LostError() != nil {
			return
		}
		releaseCtx, cancel := storeContext(context.Background())
		defer cancel()
		if err := k.store.ReleaseOwnerLease(releaseCtx, k.Lease()); err != nil {
			k.log.Warn("F4 owner lease release failed", "error", err)
		}
	})
}

// reacquire revives a terminal keeper for the next supervisor restart of
// RunOwner: the stored loss must not be replayed without touching the
// database (production 2026-09: every restart returned the same stored error
// immediately and the gateway stayed owner-less until a process restart).
// A healthy keeper is returned untouched. For a lost keeper the old stopCh is
// closed and the previous loop generation is awaited (fatal() touches
// fatalOnce without mu, so the wait orders the old loop's writes ahead of the
// rebuild), then a fresh AcquireOwnerLease (new fence token) runs: the
// guarded acquire only succeeds when the row is free or expired. On success
// all one-shot state is rebuilt and a new renewal loop starts; lostCh is
// replaced so observers re-reading Lost() (RunOwner re-reads it every select
// iteration) see the fresh state.
func (k *LeaseKeeper) reacquire(ctx context.Context) error {
	if k.LostError() == nil {
		return nil
	}
	k.stopOnce.Do(func() {
		if k.stopCh != nil {
			close(k.stopCh)
		}
	})
	// Wait for the previous loop generation to fully exit before rebuilding
	// one-shot state: fatal() touches fatalOnce without mu, so this wait is
	// what orders the old loop's writes ahead of the resets below.
	k.mu.RLock()
	done := k.loopDone
	k.mu.RUnlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("等待旧续租循环退出时上下文取消: %w", ctx.Err())
		}
	}
	acquireCtx, cancel := context.WithTimeout(ctx, 15*time.Second) // BUG-0254：大于 PG 侧 lock_timeout=5s
	defer cancel()
	lease, ok, err := k.store.AcquireOwnerLease(acquireCtx, k.owner, k.ttl)
	if err != nil {
		return fmt.Errorf("重启后重新获取 F4 operation-log owner lease 失败 (owner %s): %w", k.owner, err)
	}
	if !ok {
		return fmt.Errorf("重启后 F4 operation-log owner lease 仍被其他 owner 持有 (owner %s)", k.owner)
	}
	k.mu.Lock()
	k.lease = lease
	k.lostErr = nil
	k.lastLeaseRenewSuccess = time.Now()
	k.lostCh = make(chan struct{})
	k.stopCh = make(chan struct{})
	k.stopOnce = sync.Once{}
	k.fatalOnce = sync.Once{}
	k.mu.Unlock()
	k.startRenewLoop()
	k.log.Info("F4 operation-log owner lease 已重新获取，owner 组件恢复", "ownerID", lease.OwnerID, "fenceToken", lease.FenceToken)
	return nil
}

// Revive revives a terminal keeper on behalf of the writer-lease revival
// runner (T203): a lost F4 writer keeper used to be a dead end outside the
// supervisor cycle — RunOwner's restart path only covers the retention owner,
// so the producer gate kept dropping every operation log until a process
// restart. Revive wraps reacquire so the revival component reuses the exact
// fence-rotating generation rebuild (fresh AcquireOwnerLease once the row is
// free, one-shot state rebuilt, new renewal loop and Lost channel). It is a
// no-op on a healthy keeper (reacquire returns immediately without touching
// the store) and refused on a closed keeper: Close has already released or
// abandoned the row, and a lease rebuilt after Close could never be released.
func (k *LeaseKeeper) Revive(ctx context.Context) error {
	if k.closed.Load() {
		return ErrKeeperClosed
	}
	return k.reacquire(ctx)
}

func minDuration(first, second time.Duration) time.Duration {
	if first < second {
		return first
	}
	return second
}
