package usagewriter

// 账户行副作用节流与延迟补写（D-142 设计 §7）：30 秒账户级窗同时覆盖
// last_used_at 与健康成功写回；窗内被跳过的副作用不丢弃——按字段合并（各
// 字段按 payload 时间戳取最大、空值不覆盖非空）记入待补写清单，由独立
// 500ms ticker 在窗到期后补写最后值。补写失败按 1s 起步 ×2 递增（上限 30s）
// 指数退避，合并新值不重置下次尝试时刻；全局在途 ≤10、单次超时 5s；补写
// 成功或影响 0 行（账户已删除/守卫拒绝，分开计数）即清条目。进程崩溃/重启
// 清零（§10 登记的丢失面）。

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

const (
	sideEffectWindowDefault        = 30 * time.Second
	sideEffectFlushIntervalDefault = 500 * time.Millisecond
	sideEffectWriteTimeoutDefault  = 5 * time.Second
	sideEffectMaxInFlightDefault   = 10
	sideEffectBackoffStart         = time.Second
	sideEffectBackoffMax           = 30 * time.Second
)

// SideEffectThrottleConfig 是节流补写层构造输入。
type SideEffectThrottleConfig struct {
	// DB 是业务库连接（账户行 UPDATE 与存在性探测）。
	DB *sql.DB
	// HealthInterval 是健康检查基础间隔读取（注入 store.HealthBaseInterval，
	// 复用 60 秒缓存与 system_settings 读取）。nil = 健康列补写按不可用跳过。
	HealthInterval func(Ctx) (time.Duration, error)
	// Now 注入时间源；nil = wall clock。
	Now func() time.Time
	// Window 是账户级节流窗（默认 30s）。
	Window time.Duration
	// FlushInterval 是补写 ticker 周期（默认 500ms）。
	FlushInterval time.Duration
	// WriteTimeout 是单次补写 UPDATE 超时（默认 5s）。
	WriteTimeout time.Duration
	// MaxInFlight 是全局在途补写上限（默认 10）。
	MaxInFlight int
	// Logger 接收补写告警（nil 回落 slog.Default()）。
	Logger *slog.Logger
}

// sideEffectPendingEntry 是单账户的待补写状态。
type sideEffectPendingEntry struct {
	lastUsedAt          string
	lastUsedAtTime      time.Time
	healthSuccessAt     string
	healthSuccessAtTime time.Time
	// eligibleAt 是登记时刻 + 窗（窗到期后才补写）。
	eligibleAt time.Time
	// nextRetryAt / backoff 是补写失败的指数退避（合并新值不重置）。
	nextRetryAt time.Time
	backoff     time.Duration
	// inFlight 标记条目已派发未完成（下一 tick 跳过重复派发）。
	inFlight bool
}

// SideEffectWritebackThrottle 是 SideEffectThrottle 的具体实现（含延迟补写）。
// store 只消费接口三个方法；Start/Stop 由消费组件装配（补写不依赖消费循环
// ——批次 60s 重试期间补写照常）。
type SideEffectWritebackThrottle struct {
	db             *sql.DB
	healthInterval func(Ctx) (time.Duration, error)
	window         time.Duration
	flushInterval  time.Duration
	writeTimeout   time.Duration
	maxInFlight    int
	now            func() time.Time
	logger         *slog.Logger

	mu        sync.Mutex
	appliedAt map[string]time.Time
	pending   map[string]*sideEffectPendingEntry

	jobs     chan sideEffectJob
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	started  atomic.Bool
	workers  sync.WaitGroup

	appliedInline        atomic.Uint64
	deferred             atomic.Uint64
	flushed              atomic.Uint64
	flushFailed          atomic.Uint64
	clearedAccountGone   atomic.Uint64
	clearedGuardRejected atomic.Uint64
	logged               atomic.Uint64
}

type sideEffectJob struct {
	accountID  string
	snapshot   sideEffectPendingEntry
	interval   time.Duration
	intervalOK bool
}

// NewSideEffectThrottle 构造节流补写层。
func NewSideEffectThrottle(config SideEffectThrottleConfig) *SideEffectWritebackThrottle {
	if config.DB == nil {
		panic("usagewriter: SideEffectThrottle 缺少业务库连接")
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	window := config.Window
	if window <= 0 {
		window = sideEffectWindowDefault
	}
	flushInterval := config.FlushInterval
	if flushInterval <= 0 {
		flushInterval = sideEffectFlushIntervalDefault
	}
	writeTimeout := config.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = sideEffectWriteTimeoutDefault
	}
	maxInFlight := config.MaxInFlight
	if maxInFlight <= 0 {
		maxInFlight = sideEffectMaxInFlightDefault
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &SideEffectWritebackThrottle{
		db:             config.DB,
		healthInterval: config.HealthInterval,
		window:         window,
		flushInterval:  flushInterval,
		writeTimeout:   writeTimeout,
		maxInFlight:    maxInFlight,
		now:            now,
		logger:         logger,
		appliedAt:      map[string]time.Time{},
		pending:        map[string]*sideEffectPendingEntry{},
		jobs:           make(chan sideEffectJob, maxInFlight),
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
	}
}

// ShouldApply implements SideEffectThrottle：账户距上次副作用写回不足窗宽
// 时跳过本次 UPDATE。
func (t *SideEffectWritebackThrottle) ShouldApply(accountID string) bool {
	t.mu.Lock()
	appliedAt, ok := t.appliedAt[accountID]
	t.mu.Unlock()
	if !ok {
		return true
	}
	return t.now().Sub(appliedAt) >= t.window
}

// MarkApplied implements SideEffectThrottle：记录一次立即执行（窗起点）。
func (t *SideEffectWritebackThrottle) MarkApplied(accountID string) {
	t.appliedInline.Add(1)
	t.mu.Lock()
	t.appliedAt[accountID] = t.now()
	t.mu.Unlock()
}

// Defer implements SideEffectThrottle：按字段最大合并待写值（空值/不可解析
// 值不覆盖非空——失败记录不得清掉已待补写的健康列，§7）；合并新值不重置
// 已有退避的下次尝试时刻与窗到期时刻。
func (t *SideEffectWritebackThrottle) Defer(accountID string, effect AccountSideEffect) {
	if effect.LastUsedAt == "" && effect.HealthSuccessAt == "" {
		return
	}
	t.deferred.Add(1)
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, exists := t.pending[accountID]
	if !exists {
		entry = &sideEffectPendingEntry{eligibleAt: t.now().Add(t.window)}
		t.pending[accountID] = entry
	}
	mergePendingField(&entry.lastUsedAt, &entry.lastUsedAtTime, effect.LastUsedAt)
	mergePendingField(&entry.healthSuccessAt, &entry.healthSuccessAtTime, effect.HealthSuccessAt)
}

// mergePendingField 单字段合并：新值可解析且（原值为空 或 新值时间戳更大）
// 时覆盖。
func mergePendingField(current *string, currentTime *time.Time, incoming string) {
	if incoming == "" {
		return
	}
	parsed, ok := timefmt.ParseRFC3339Instant(incoming)
	if !ok {
		return
	}
	if *current != "" && !parsed.After(*currentTime) {
		return
	}
	*current = incoming
	*currentTime = parsed
}

// Start 启动补写 ticker 与 worker 池（装配于消费组件，§7）。
func (t *SideEffectWritebackThrottle) Start() {
	if t.started.CompareAndSwap(false, true) {
		for i := 0; i < t.maxInFlight; i++ {
			t.workers.Add(1)
			go func() {
				defer t.workers.Done()
				t.worker()
			}()
		}
		go t.loop()
	}
}

// Stop 停止补写并等待在途 UPDATE 收敛（进程退出语义：内存清单随之清零，
// §10）。单次 UPDATE 自身有 5s 超时上限。
func (t *SideEffectWritebackThrottle) Stop() {
	t.stopOnce.Do(func() { close(t.stop) })
	if t.started.Load() {
		<-t.done
		t.workers.Wait()
	}
}

// SideEffectThrottleStats 是节流层计数快照（§7 验收观测面）。
type SideEffectThrottleStats struct {
	AppliedInline        uint64
	Deferred             uint64
	Flushed              uint64
	FlushFailed          uint64
	ClearedAccountGone   uint64
	ClearedGuardRejected uint64
	Pending              uint64
}

// Stats 返回计数快照。
func (t *SideEffectWritebackThrottle) Stats() SideEffectThrottleStats {
	t.mu.Lock()
	pending := uint64(len(t.pending))
	t.mu.Unlock()
	return SideEffectThrottleStats{
		AppliedInline:        t.appliedInline.Load(),
		Deferred:             t.deferred.Load(),
		Flushed:              t.flushed.Load(),
		FlushFailed:          t.flushFailed.Load(),
		ClearedAccountGone:   t.clearedAccountGone.Load(),
		ClearedGuardRejected: t.clearedGuardRejected.Load(),
		Pending:              pending,
	}
}

// loop 是补写调度循环：每 tick 派发一批到期条目（在途满则留待下 tick）。
func (t *SideEffectWritebackThrottle) loop() {
	defer safego.Recover("usagewriter.sideeffect_throttle.loop")
	defer close(t.done)
	ticker := time.NewTicker(t.flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-ticker.C:
			t.dispatchDue()
		}
	}
}

// worker 执行补写 UPDATE（单次超时 5s；池大小 = 全局在途上限）。Stop 关闭
// 后优先退出（最多完成当前在途的一次 UPDATE），不排空未派发队列。
func (t *SideEffectWritebackThrottle) worker() {
	for {
		select {
		case <-t.stop:
			return
		default:
		}
		select {
		case <-t.stop:
			return
		case job := <-t.jobs:
			t.writeBack(job)
		}
	}
}

// dispatchDue 收集到期条目并派发。有健康成功列待写时先解析健康间隔（带
// 单次写超时）；读取失败时仅健康列条目本轮跳过、双字段条目只写 last_used_at
// 并保留健康待写值（writeBack 按实际写入列收敛，§7）。
func (t *SideEffectWritebackThrottle) dispatchDue() {
	t.pruneAppliedWindows()
	now := t.now()
	t.mu.Lock()
	var due []string
	hasHealth := false
	for id, entry := range t.pending {
		if entry.inFlight || now.Before(entry.eligibleAt) || now.Before(entry.nextRetryAt) {
			continue
		}
		if entry.healthSuccessAt != "" {
			hasHealth = true
		}
		due = append(due, id)
	}
	t.mu.Unlock()
	if len(due) == 0 {
		return
	}
	interval, intervalOK := time.Duration(0), true
	if hasHealth && t.healthInterval != nil {
		readCtx, cancel := context.WithTimeout(context.Background(), t.writeTimeout)
		read, err := t.healthInterval(readCtx)
		cancel()
		if err != nil {
			intervalOK = false
		} else {
			interval = read
		}
	} else if hasHealth {
		intervalOK = false
	}
	for _, id := range due {
		t.mu.Lock()
		entry, exists := t.pending[id]
		if !exists || entry.inFlight || now.Before(entry.eligibleAt) || now.Before(entry.nextRetryAt) {
			t.mu.Unlock()
			continue
		}
		if entry.lastUsedAt == "" && (!intervalOK || entry.healthSuccessAt == "") {
			// 仅健康列且间隔读取失败：本轮不可写，保留下轮重试。
			t.mu.Unlock()
			continue
		}
		entry.inFlight = true
		job := sideEffectJob{
			accountID: id,
			snapshot: sideEffectPendingEntry{
				lastUsedAt:      entry.lastUsedAt,
				lastUsedAtTime:  entry.lastUsedAtTime,
				healthSuccessAt: entry.healthSuccessAt,
			},
			interval:   interval,
			intervalOK: intervalOK,
		}
		select {
		case t.jobs <- job:
			t.mu.Unlock()
		default:
			// 在途满：还原标记，留待下一 tick（速率约束成立）。
			entry.inFlight = false
			t.mu.Unlock()
			return
		}
	}
}

// writeBack 执行一次补写并按结果收敛条目：已写入字段清除、未写入的健康
// 列保留待下轮补写；全部字段落库后成功/0 行清条目，失败退避保留。
func (t *SideEffectWritebackThrottle) writeBack(job sideEffectJob) {
	defer safego.Recover("usagewriter.sideeffect_throttle.writeback")
	ctx, cancel := context.WithTimeout(context.Background(), t.writeTimeout)
	defer cancel()
	rows, usedHealthSQL, err := writeAccountSideEffectRow(ctx, t.db, job.interval, job.intervalOK, job.accountID, job.snapshot.lastUsedAt, job.snapshot.healthSuccessAt)
	t.mu.Lock()
	entry, exists := t.pending[job.accountID]
	if !exists {
		t.mu.Unlock()
		return
	}
	entry.inFlight = false
	// 健康列仅在合并 SQL 真实执行时才算已写回；健康间隔读取失败会退化为
	// 仅 last_used_at UPDATE，此时健康待写值必须保留（§7 值不丢弃）。
	healthWritten := job.snapshot.healthSuccessAt == "" || usedHealthSQL
	unchanged := err == nil && entry.lastUsedAt == job.snapshot.lastUsedAt && entry.healthSuccessAt == job.snapshot.healthSuccessAt
	terminalClear := false
	if err == nil {
		t.flushed.Add(1)
		if unchanged {
			if job.snapshot.lastUsedAt != "" {
				entry.lastUsedAt = ""
				entry.lastUsedAtTime = time.Time{}
			}
			if healthWritten && job.snapshot.healthSuccessAt != "" {
				entry.healthSuccessAt = ""
				entry.healthSuccessAtTime = time.Time{}
			}
			if entry.lastUsedAt == "" && entry.healthSuccessAt == "" {
				// 本次全部待写字段均已落库：终态删除（补写成功即删除条目；
				// 0 行=守卫/删除语义，单调守卫保证不倒退，§7）。
				delete(t.pending, job.accountID)
				terminalClear = true
			} else {
				// 本次只写回了 last_used_at（健康间隔读取失败）：保留健康
				// 待写值，下一 tick 重试，不永久丢失。
				entry.backoff = 0
				entry.nextRetryAt = time.Time{}
				entry.eligibleAt = t.now()
			}
		} else {
			// 在途期间合并了更新的待写值：保留条目，退避清零，下一 tick
			// 补写最后值。
			entry.backoff = 0
			entry.nextRetryAt = time.Time{}
			entry.eligibleAt = t.now()
		}
	} else {
		t.flushFailed.Add(1)
		entry.backoff = nextSideEffectBackoff(entry.backoff)
		entry.nextRetryAt = t.now().Add(entry.backoff)
	}
	accountID := job.accountID
	zeroRows := terminalClear && rows == 0
	failure := err
	t.mu.Unlock()
	if zeroRows {
		// 0 行仅两种成因：账户已被删除 / 守卫拒绝（库值更新或恢复链路接管）
		// ——分开计数（§7），两种情况下待写值均已无需再写。
		if t.probeAccountDeleted(accountID) {
			t.clearedAccountGone.Add(1)
		} else {
			t.clearedGuardRejected.Add(1)
		}
		return
	}
	if failure != nil {
		t.sampledWarn("usage_sideeffect_writeback_retry", accountID, failure)
	}
}

// probeAccountDeleted 探测账户是否已删除（0 行成因区分）。探测失败返回
// false（按守卫拒绝路径收敛条目，不阻塞重试终止）。
func (t *SideEffectWritebackThrottle) probeAccountDeleted(accountID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), t.writeTimeout)
	defer cancel()
	var exists bool
	err := t.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM juhe_business.accounts WHERE id = $1 AND deleted_at IS NULL)`, accountID).Scan(&exists)
	if err != nil {
		return false
	}
	return !exists
}

// nextSideEffectBackoff 指数退避：1s 起步 ×2 递增，上限 30s。
func nextSideEffectBackoff(current time.Duration) time.Duration {
	if current <= 0 {
		return sideEffectBackoffStart
	}
	next := current * 2
	if next <= 0 || next > sideEffectBackoffMax {
		return sideEffectBackoffMax
	}
	return next
}

// pruneAppliedWindows 清理过期窗记录（条目按账户粒度，防 map 无界增长）。
func (t *SideEffectWritebackThrottle) pruneAppliedWindows() {
	cutoff := t.now().Add(-t.window)
	t.mu.Lock()
	for id, at := range t.appliedAt {
		if at.Before(cutoff) {
			delete(t.appliedAt, id)
		}
	}
	t.mu.Unlock()
}

// sampledWarn 补写告警采样：前 10 条逐条、之后每 100 条一条。
func (t *SideEffectWritebackThrottle) sampledWarn(event, accountID string, cause error) {
	count := t.logged.Add(1)
	if count > 10 && count%100 != 0 {
		return
	}
	fields := []any{"event", event, "accountId", accountID}
	if cause != nil {
		fields = append(fields, "error", cause.Error())
	}
	t.logger.Warn("账户副作用补写异常", fields...)
}
