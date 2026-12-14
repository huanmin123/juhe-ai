// Producer mirrors Node operation-log.service.ts recordOperationLogAsync:
// fire-and-forget persistence with best-effort error logging, plus the
// safeChange sensitive-field redaction contract. Since 去跨进程战役第四刀 it
// is the only F4 write path (the loopback HMAC input server is deleted; the
// authsys management-plane sink and every other writer go through here).
package operationlog

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

const (
	// producerQueueCapacity bounds the in-flight operation-log entries; the
	// store is the bottleneck (pooled PG writes), so the queue absorbs bursts
	// instead of unbounded goroutine growth.
	producerQueueCapacity = 4096
	// producerWorkers caps concurrent store writers; renewal + persist run
	// sequentially per entry inside one worker.
	producerWorkers = 4
)

// LeaseSource exposes the currently held owner lease. The LeaseKeeper
// implements it; producers read the lease per record so every write fences
// with the live fence token (reacquire rotates the token when the supervisor
// revives a lost keeper — a frozen snapshot would fence every subsequent
// write until a process restart).
type LeaseSource interface {
	Lease() OwnerLease
}

// Producer persists operation logs directly through the store with a held
// owner lease (the process-wide LeaseKeeper owns the renewal lifecycle; the
// producer only extends the same lease per record).
//
// Concurrency contract (2026-09-18 hardening, mirror of the F3 auditlog
// producer): entries flow through a bounded queue drained by a fixed worker
// pool, so a slow store cannot pile up one goroutine per entry. A full queue
// drops the entry with a warn carrying the running drop total — Record stays
// fire-and-forget and never blocks the business transaction.
type Producer struct {
	store Store
	lease LeaseSource
	cfg   Config
	log   slogLogger

	queue   chan Input
	start   sync.Once
	dropped atomic.Int64
	// persistFailure 是启动装配注入的持久化失败打点（T351，result
	// "error" | "panic"）：persistOne 的三个失败臂（续租失败丢弃、Persist
	// 写失败、panic 隔离）各回调一次；nil 静默跳过。启动装配期注入，先于
	// 首个 worker 启动。
	persistFailure func(result string)
}

type slogLogger interface {
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

func (p *Producer) warn(msg string, args ...any) {
	if p.log != nil {
		p.log.Warn(msg, args...)
	}
}

// NewProducer binds the producer to the shared lease source (the process-wide
// LeaseKeeper, also implemented by fixedLeaseSource for static compositions)
// together with the resident F4 owner component (retention).
func NewProducer(store Store, lease LeaseSource, cfg Config, log slogLogger) *Producer {
	return &Producer{
		store: store,
		lease: lease,
		cfg:   cfg,
		log:   log,
		queue: make(chan Input, producerQueueCapacity),
	}
}

// SetPersistFailureObserver registers the persistence-failure hook (T351):
// called once per failed persistOne arm with result "error" | "panic".
// Startup wiring only (before the first Record spawns the workers); nil (the
// zero state) keeps the producer silent.
func (p *Producer) SetPersistFailureObserver(observer func(result string)) {
	if p == nil {
		return
	}
	p.persistFailure = observer
}

// observePersistFailure reports one persistence failure through the optional
// observer (result "error" | "panic").
func (p *Producer) observePersistFailure(result string) {
	if p == nil || p.persistFailure == nil {
		return
	}
	p.persistFailure(result)
}

// fixedLeaseSource pins one lease value for callers without a keeper (tests,
// static compositions).
type fixedLeaseSource OwnerLease

func (s fixedLeaseSource) Lease() OwnerLease { return OwnerLease(s) }

// StaticLease pins one lease value behind the LeaseSource interface for
// callers without a keeper (tests, static compositions).
//
// 预留导出 API：F4 侧当前仅 authsys 并行测试通过 operationlog 间接使用，
// gateway 生产组合根无调用方；保留供静态组合场景，与 F3 侧同名构造对称。
func StaticLease(lease OwnerLease) LeaseSource { return fixedLeaseSource(lease) }

// Record persists one entry asynchronously (fire-and-forget). Errors are
// logged and swallowed: operation logs never fail the business transaction
// (Node recordOperationLogAsync contract). When the bounded queue is full the
// entry is dropped with a warn instead of blocking the caller.
func (p *Producer) Record(entry Input) {
	if p == nil || p.store == nil {
		return
	}
	p.start.Do(p.startWorkers)
	select {
	case p.queue <- entry:
	default:
		dropped := p.dropped.Add(1)
		p.warn("F4 操作日志队列已满，丢弃本条记录", "droppedTotal", dropped, "traceID", entry.TraceID, "operationLogID", entry.ID)
	}
}

func (p *Producer) startWorkers() {
	for i := 0; i < producerWorkers; i++ {
		go p.workerLoop()
	}
}

// DroppedTotal exposes the running count of records dropped because the
// bounded queue was full (Prometheus scrape seam; mirror of the F3 auditlog
// producer accessor — dropped is an atomic.Int64, so the read is race-free).
func (p *Producer) DroppedTotal() int64 {
	if p == nil {
		return 0
	}
	return p.dropped.Load()
}

func (p *Producer) workerLoop() {
	for entry := range p.queue {
		p.persistOne(entry)
	}
}

// persistOne keeps the original write sequence (renew → persist) with panic
// isolation: one broken entry must not take down the worker pool or the
// process. Each failure arm (renewal drop, persist error, panic isolation)
// reports once through the optional persistence-failure observer (T351).
func (p *Producer) persistOne(entry Input) {
	defer func() {
		if recovered := recover(); recovered != nil {
			p.warn("F4 操作日志持久化 panic 已隔离", "panic", recovered, "traceID", entry.TraceID, "operationLogID", entry.ID)
			p.observePersistFailure("panic")
		}
	}()
	// BUG-0254：Persist/Renew 语句 PG 侧 lock_timeout=5s，ctx 窗口须大于
	// 锁等待+执行（原 10s 在备份窗口的锁队列下会先于语句失败取消）。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	lease := p.lease.Lease()
	// Extending the lease per record keeps it alive under write activity
	// (the LeaseKeeper ticker covers the idle case). A non-positive TTL
	// would set lease_until to the current instant and self-destruct the
	// fence, so the renewal is skipped instead — the configured
	// composition always passes the real owner-lease TTL.
	if p.cfg.OwnerLease > 0 {
		renewCtx, renewCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer renewCancel()
		renewed, err := p.store.RenewOwnerLease(renewCtx, lease, p.cfg.OwnerLease)
		if err != nil || !renewed {
			p.warn("F4 owner lease renewal failed; dropping operation log", "error", err, "traceID", entry.TraceID, "operationLogID", entry.ID)
			p.observePersistFailure("error")
			return
		}
	}
	if _, err := p.store.Persist(ctx, lease, entry); err != nil {
		p.warn("F4 Go 操作日志提交失败", "error", err, "traceID", entry.TraceID, "operationLogID", entry.ID)
		p.observePersistFailure("error")
	}
}

// SafeChange mirrors operation-log.service.ts safeChange (:181-192): sensitive
// fields never record values and an emptied value shows 未设置 (Node :186-187 —
// undefined/null/空字符串 → '未设置', otherwise 已设置 before / 已变更 after);
// normal fields go through normalizeSafeValue.
func SafeChange(field, label string, before, after any, sensitive bool) Change {
	change := Change{Field: field, Label: label}
	if sensitive {
		change.Sensitive = true
		change.Before = sensitiveAuditValue(before, "已设置")
		change.After = sensitiveAuditValue(after, "已变更")
		return change
	}
	change.Before = normalizeSafeValue(before)
	change.After = normalizeSafeValue(after)
	return change
}

// sensitiveAuditValue mirrors operation-log.service.ts:186-187. The emptiness
// test is the strict Node check (undefined / null / 空字符串 三态全等); Go
// nil covers undefined/null (both serialize as an omitted/null JSON value).
func sensitiveAuditValue(value any, setLabel string) string {
	if value == nil {
		return "未设置"
	}
	if empty, ok := value.(string); ok && empty == "" {
		return "未设置"
	}
	return setLabel
}

// truncateUTF16Units mirrors the Node `String.prototype.slice(0, limit)` cuts
// in normalizeSafeValue (operation-log.service.ts:224,237): the limit counts
// UTF-16 code units (astral runes count twice, the same convention as the
// announcements utf16Length precedent) and the cut lands on a rune boundary,
// so the result is always valid UTF-8. The boolean reports whether any
// content was dropped.
func truncateUTF16Units(value string, limit int) (string, bool) {
	units := 0
	for index, symbol := range value {
		width := utf16.RuneLen(symbol)
		if units+width > limit {
			return value[:index], true
		}
		units += width
	}
	return value, false
}

// normalizeSafeValue mirrors operation-log.service.ts normalizeSafeValue
// (:222-239): undefined/null, numbers and booleans keep their native type
// (Go nil serializes as an omitted field, the closest equivalent of Node's
// `undefined`); strings truncate at 200 UTF-16 code units with an ellipsis;
// every other value is JSON-serialized and hard-cut at 500 UTF-16 code units
// without any appended marker — all cuts stay on rune boundaries.
func normalizeSafeValue(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		if truncated, cut := truncateUTF16Units(v, 200); cut {
			return truncated + "..."
		}
		return v
	case json.Number:
		// A json.Number is a number in the Node sense and must survive as a
		// JSON number, not become a quoted string.
		return v
	case bool, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return v
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			// Unreachable for JSON-representable values (channels, funcs and
			// complex numbers cannot appear in audited changes); Node's
			// String(value) fallback has no stable Go equivalent.
			return ""
		}
		if truncated, cut := truncateUTF16Units(string(encoded), 500); cut {
			return truncated
		}
		return string(encoded)
	}
}
