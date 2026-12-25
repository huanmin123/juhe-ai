package usagewriter

// 副作用节流状态机单测（D-142 设计 §7）：窗判定、按字段最大合并、空值不覆
// 盖非空、退避序列与合并不重置。补写 SQL 执行路径（0 行分因/守卫拒绝计数）
// 属 DB 集成面，随消费组件集成测试覆盖。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

func TestSideEffectMergePendingField(t *testing.T) {
	// 空值不覆盖非空（失败记录不得清掉已待补写的健康列，§7）。
	current := "2026-12-26T00:00:01.000Z"
	var currentTime time.Time
	mergePendingField(&current, &currentTime, "")
	if current != "2026-12-26T00:00:01.000Z" {
		t.Fatalf("empty must not overwrite: %q", current)
	}
	// 旧值不覆盖新值（按 payload 时间戳取最大）。
	current = "2026-12-26T00:00:05.000Z"
	parsed, ok := timefmt.ParseRFC3339Instant(current)
	if !ok {
		t.Fatal("seed parse must succeed")
	}
	currentTime = parsed
	mergePendingField(&current, &currentTime, "2026-12-26T00:00:03.000Z")
	if current != "2026-12-26T00:00:05.000Z" {
		t.Fatalf("older must not overwrite newer: %q", current)
	}
	// 新值覆盖旧值。
	mergePendingField(&current, &currentTime, "2026-12-26T00:00:09.000Z")
	if current != "2026-12-26T00:00:09.000Z" {
		t.Fatalf("newer must win: %q", current)
	}
	// 不可解析值忽略。
	mergePendingField(&current, &currentTime, "not-a-time")
	if current != "2026-12-26T00:00:09.000Z" {
		t.Fatalf("malformed must be ignored: %q", current)
	}
	// 空字段首次登记。
	var empty string
	var emptyTime time.Time
	mergePendingField(&empty, &emptyTime, "2026-12-26T00:00:02.000Z")
	if empty != "2026-12-26T00:00:02.000Z" {
		t.Fatalf("first value must be taken: %q", empty)
	}
}

func TestSideEffectThrottleWindowDecision(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	throttle := newSideEffectThrottleForTest(func() time.Time { return now })
	if !throttle.ShouldApply("a1") {
		t.Fatal("unknown account must apply inline")
	}
	throttle.MarkApplied("a1")
	if throttle.ShouldApply("a1") {
		t.Fatal("inside window must defer")
	}
	now = now.Add(29 * time.Second)
	if throttle.ShouldApply("a1") {
		t.Fatal("just before window end must defer")
	}
	now = now.Add(time.Second)
	if !throttle.ShouldApply("a1") {
		t.Fatal("after window must apply inline")
	}
}

func TestSideEffectThrottleDeferMergesPerField(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	throttle := newSideEffectThrottleForTest(func() time.Time { return now })

	// 成功进窗。
	throttle.Defer("a1", AccountSideEffect{LastUsedAt: "2026-12-26T11:59:00.000Z", HealthSuccessAt: "2026-12-26T11:59:30.000Z"})
	// 失败随后进窗：不得清掉健康列待写值，且旧时间戳不得回退 lastUsed。
	throttle.Defer("a1", AccountSideEffect{LastUsedAt: "2026-12-26T11:58:00.000Z", HealthSuccessAt: ""})
	entry := throttle.pending["a1"]
	if entry == nil {
		t.Fatal("pending entry must exist")
	}
	if entry.lastUsedAt != "2026-12-26T11:59:00.000Z" {
		t.Fatalf("older lastUsed must not overwrite: %q", entry.lastUsedAt)
	}
	if entry.healthSuccessAt != "2026-12-26T11:59:30.000Z" {
		t.Fatalf("failed record must not clear health pending: %q", entry.healthSuccessAt)
	}
	eligibleAt := entry.eligibleAt
	// 合并新值不重置窗到期时刻与退避。
	now = now.Add(10 * time.Second)
	entry.backoff = 4 * time.Second
	entry.nextRetryAt = now.Add(4 * time.Second)
	throttle.Defer("a1", AccountSideEffect{LastUsedAt: "2026-12-26T12:09:59.000Z"})
	if entry.lastUsedAt != "2026-12-26T12:09:59.000Z" {
		t.Fatalf("newer value must merge: %q", entry.lastUsedAt)
	}
	if !entry.eligibleAt.Equal(eligibleAt) {
		t.Fatalf("merge must not reset eligibleAt: %v -> %v", eligibleAt, entry.eligibleAt)
	}
	if entry.backoff != 4*time.Second {
		t.Fatalf("merge must not reset backoff: %v", entry.backoff)
	}
	// 双空 Defer 不建条目。
	throttle.Defer("a2", AccountSideEffect{})
	if _, exists := throttle.pending["a2"]; exists {
		t.Fatal("empty effect must not create entry")
	}
}

func TestNextSideEffectBackoffSequence(t *testing.T) {
	current := time.Duration(0)
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, expected := range want {
		current = nextSideEffectBackoff(current)
		if current != expected {
			t.Fatalf("backoff[%d] = %v, want %v", i, current, expected)
		}
	}
}

func TestSideEffectThrottleStatsCounters(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	throttle := newSideEffectThrottleForTest(func() time.Time { return now })
	throttle.MarkApplied("a1")
	throttle.Defer("a1", AccountSideEffect{LastUsedAt: "2026-12-26T11:59:00.000Z"})
	stats := throttle.Stats()
	if stats.AppliedInline != 1 || stats.Deferred != 1 || stats.Pending != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

// newSideEffectThrottleForTest 绕过 DB 必填构造状态机测试实例（DB 面由集成
// 测试覆盖）。
func newSideEffectThrottleForTest(now func() time.Time) *SideEffectWritebackThrottle {
	return &SideEffectWritebackThrottle{
		db:             nil,
		healthInterval: nil,
		window:         30 * time.Second,
		flushInterval:  500 * time.Millisecond,
		writeTimeout:   5 * time.Second,
		maxInFlight:    10,
		now:            now,
		appliedAt:      map[string]time.Time{},
		pending:        map[string]*sideEffectPendingEntry{},
		jobs:           make(chan sideEffectJob, 10),
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
	}
}

// sideEffectScriptState 是补写 SQL 脚本化驱动状态（记录执行语句与行数）。
type sideEffectScriptState struct {
	mu      sync.Mutex
	rows    int64
	queries []string
}

type sideEffectConnector struct{ state *sideEffectScriptState }

func (c sideEffectConnector) Connect(context.Context) (driver.Conn, error) {
	return &sideEffectConn{state: c.state}, nil
}
func (c sideEffectConnector) Driver() driver.Driver { return sideEffectDriver{} }

type sideEffectDriver struct{}

func (sideEffectDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("sideeffect 测试驱动只支持 OpenDB(connector)")
}

type sideEffectConn struct{ state *sideEffectScriptState }

func (c *sideEffectConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("sideeffect 测试驱动不支持 prepare")
}
func (c *sideEffectConn) Close() error { return nil }
func (c *sideEffectConn) Begin() (driver.Tx, error) {
	return nil, errors.New("sideeffect 测试驱动不支持 Begin")
}

func (c *sideEffectConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	c.state.queries = append(c.state.queries, query)
	rows := c.state.rows
	c.state.mu.Unlock()
	return sideEffectResult{rows: rows}, nil
}

func (c *sideEffectConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &sideEffectRows{values: []driver.Value{true}}, nil
}

type sideEffectResult struct{ rows int64 }

func (r sideEffectResult) LastInsertId() (int64, error) { return 0, nil }
func (r sideEffectResult) RowsAffected() (int64, error) { return r.rows, nil }

type sideEffectRows struct {
	values   []driver.Value
	consumed bool
}

func (r *sideEffectRows) Columns() []string { return []string{"exists"} }
func (r *sideEffectRows) Close() error      { return nil }
func (r *sideEffectRows) Next(dest []driver.Value) error {
	if r.consumed || len(r.values) == 0 {
		return io.EOF
	}
	copy(dest, r.values)
	r.consumed = true
	return nil
}

func TestSideEffectWritebackPreservesHealthPendingWhenIntervalReadFails(t *testing.T) {
	// §7：健康间隔读取失败时补写退化为仅 last_used_at UPDATE，健康待写值必须
	// 保留至 settings 恢复后补写，不得随条目删除而永久丢失。
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	state := &sideEffectScriptState{rows: 1}
	db := sql.OpenDB(sideEffectConnector{state: state})
	defer db.Close()
	var intervalMu sync.Mutex
	var intervalErr error = errors.New("settings unavailable")
	throttle := &SideEffectWritebackThrottle{
		db:            db,
		window:        30 * time.Second,
		flushInterval: 500 * time.Millisecond,
		writeTimeout:  5 * time.Second,
		maxInFlight:   10,
		now:           func() time.Time { return now },
		appliedAt:     map[string]time.Time{},
		pending:       map[string]*sideEffectPendingEntry{},
		jobs:          make(chan sideEffectJob, 10),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
		healthInterval: func(context.Context) (time.Duration, error) {
			intervalMu.Lock()
			defer intervalMu.Unlock()
			if intervalErr != nil {
				return 0, intervalErr
			}
			return time.Hour, nil
		},
	}
	throttle.Defer("acct-1", AccountSideEffect{
		LastUsedAt:      "2026-12-26T11:59:00.000Z",
		HealthSuccessAt: "2026-12-26T11:59:30.000Z",
	})
	now = now.Add(31 * time.Second)
	throttle.dispatchDue()
	if len(throttle.jobs) != 1 {
		t.Fatalf("expected one due job, got %d", len(throttle.jobs))
	}
	firstJob := <-throttle.jobs
	if firstJob.intervalOK {
		t.Fatal("health interval read failure must mark intervalOK=false")
	}
	throttle.writeBack(firstJob)
	throttle.mu.Lock()
	entry := throttle.pending["acct-1"]
	if entry == nil {
		throttle.mu.Unlock()
		t.Fatal("health pending must survive lastUsed-only writeback")
	}
	if entry.lastUsedAt != "" {
		throttle.mu.Unlock()
		t.Fatalf("written lastUsedAt must be cleared: %q", entry.lastUsedAt)
	}
	if entry.healthSuccessAt != "2026-12-26T11:59:30.000Z" {
		throttle.mu.Unlock()
		t.Fatalf("health pending must be retained: %q", entry.healthSuccessAt)
	}
	throttle.mu.Unlock()
	state.mu.Lock()
	firstQuery := state.queries[0]
	state.mu.Unlock()
	if !strings.Contains(firstQuery, "SET last_used_at = $1") || strings.Contains(firstQuery, "last_health_success_at") {
		t.Fatalf("first write must be lastUsed-only SQL: %s", firstQuery)
	}

	// settings 恢复：下一 tick 仅补写健康列，成功合并 SQL 后清空条目。
	intervalMu.Lock()
	intervalErr = nil
	intervalMu.Unlock()
	throttle.dispatchDue()
	if len(throttle.jobs) != 1 {
		t.Fatalf("expected one health-only job, got %d", len(throttle.jobs))
	}
	secondJob := <-throttle.jobs
	if !secondJob.intervalOK || secondJob.snapshot.healthSuccessAt != "2026-12-26T11:59:30.000Z" || secondJob.snapshot.lastUsedAt != "" {
		t.Fatalf("unexpected health-only job: %+v", secondJob)
	}
	throttle.writeBack(secondJob)
	throttle.mu.Lock()
	_, stillPending := throttle.pending["acct-1"]
	throttle.mu.Unlock()
	if stillPending {
		t.Fatal("pending must clear after health column writeback")
	}
	stats := throttle.Stats()
	if stats.Flushed != 2 || stats.Pending != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestSideEffectThrottleConcurrentCounters(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	throttle := newSideEffectThrottleForTest(func() time.Time { return now })
	const goroutines, perGoroutine = 8, 50
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				throttle.MarkApplied("acct-1")
				throttle.Defer("acct-shared", AccountSideEffect{LastUsedAt: "2026-12-26T11:59:00.000Z"})
				_ = throttle.Stats()
			}
		}()
	}
	wg.Wait()
	stats := throttle.Stats()
	if stats.AppliedInline != goroutines*perGoroutine || stats.Deferred != goroutines*perGoroutine || stats.Pending != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}
