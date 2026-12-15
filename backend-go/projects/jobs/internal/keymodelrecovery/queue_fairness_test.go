package keymodelrecovery

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2/server"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/redis/go-redis/v9"
)

// 队首同源的 128 条候选不能长期阻塞后续启用账户；读取失败同样不能
// 触发探针或破坏原状态。测试通过实际 RedisStore 和 Lua 走完整调度路径。
func TestQueueFairnessSkippedHead(t *testing.T) {
	for _, readFailure := range []bool{false, true} {
		name := "disabled"
		if readFailure {
			name = "switch_read_failure"
		}
		t.Run(name, func(t *testing.T) {
			store, _, client, keys := newWoRedisStore(t)
			ctx := context.Background()
			now, err := store.ServerNow(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 129; i++ {
				state := woOpenState(t, fmt.Sprintf("queue-%03d", i))
				state.RetryAt = now.Add(-2*time.Minute + time.Duration(i)*time.Millisecond)
				state.CredentialSourceAccountID = "disabled"
				if i == 128 {
					state.CredentialSourceAccountID = "enabled"
				}
				seedState(t, ctx, client, keys, state)
				if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
					t.Fatal(err)
				}
			}
			var mu sync.Mutex
			counts := map[string]int{}
			runner := NewRunner(store, runnerLoader{input: exactkeyprobe.Input{AccountID: "enabled", DispatchRevision: 1}}, nil)
			runner.SetBackgroundProbeDisabledBatch(func(_ context.Context, sources []string) (map[string]bool, error) {
				result := make(map[string]bool, len(sources))
				for _, source := range sources {
					mu.Lock()
					counts[source]++
					mu.Unlock()
					if source == "disabled" && readFailure {
						return nil, errors.New("switch unavailable")
					}
					result[source] = source == "disabled"
				}
				return result, nil
			})
			seen := make(chan string, 1)
			runner.probe = func(_ context.Context, state State, _ exactkeyprobe.Input) Outcome {
				seen <- state.CredentialSourceAccountID
				return CompleteSuccess
			}
			for i := 0; i < 2; i++ {
				if err := runner.RunCycle(ctx); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case source := <-seen:
				if source != "enabled" {
					t.Fatalf("unexpected source probed: %s", source)
				}
			case <-time.After(time.Second):
				t.Fatal("enabled candidate behind 128 skipped states starved")
			}
			mu.Lock()
			got := counts["disabled"]
			mu.Unlock()
			if got > 2 {
				t.Fatalf("same source checked %d times across two cycles", got)
			}
			if readFailure {
				if _, err := client.ZScore(ctx, keys.Due(), "queue-000").Result(); err != nil {
					t.Fatalf("failed read changed due: %v", err)
				}
				if _, err := client.Get(ctx, keys.State("queue-000")).Result(); err != nil {
					t.Fatalf("failed read changed state: %v", err)
				}
			}
			deadline := time.Now().Add(time.Second)
			for {
				runner.mu.Lock()
				remaining := len(runner.running)
				runner.mu.Unlock()
				if remaining == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("worker did not finish")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

func TestQueueCleanupCompareAndLease(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"stale", "leased", "clean"} {
		state := woOpenState(t, hash)
		state.RetryAt = now.Add(-time.Minute)
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: hash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Set(ctx, keys.Prefix+":capacity", 3, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.ZAdd(ctx, keys.Closed(), redis.Z{Score: float64(now.UnixMilli()), Member: "clean"}).Err(); err != nil {
		t.Fatal(err)
	}
	states, err := store.ListDue(ctx, now, 10)
	if err != nil {
		t.Fatal(err)
	}
	newState := woOpenState(t, "stale")
	newState.Generation++
	seedState(t, ctx, client, keys, newState)
	if err := client.Set(ctx, keys.Lease("leased"), "active-owner", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	removed, err := store.cleanDisabled(ctx, states)
	if err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	for _, hash := range []string{"stale", "leased"} {
		if _, err := client.Get(ctx, keys.State(hash)).Result(); err != nil {
			t.Fatalf("%s state changed: %v", hash, err)
		}
		if _, err := client.ZScore(ctx, keys.Due(), hash).Result(); err != nil {
			t.Fatalf("%s due changed: %v", hash, err)
		}
	}
	if exists, err := client.Exists(ctx, keys.State("clean")).Result(); err != nil || exists != 0 {
		t.Fatalf("clean state exists=%d err=%v", exists, err)
	}
	if _, err := client.ZScore(ctx, keys.Closed(), "clean").Result(); err != redis.Nil {
		t.Fatalf("closed index remains: %v", err)
	}
	if n, err := client.Get(ctx, keys.Prefix+":capacity").Int(); err != nil || n != 2 {
		t.Fatalf("capacity=%d err=%v", n, err)
	}
	if _, err := store.cleanDisabled(ctx, states); err != nil {
		t.Fatal(err)
	}
	if n, err := client.Get(ctx, keys.Prefix+":capacity").Int(); err != nil || n != 2 {
		t.Fatalf("capacity changed twice: %d %v", n, err)
	}
}

func TestQueueBatchSwitchDeduplicates(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 128; i++ {
		state := woOpenState(t, fmt.Sprintf("batch-%03d", i))
		state.RetryAt = now.Add(-time.Minute)
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	runner := NewRunner(store, runnerLoader{}, nil)
	calls := 0
	runner.SetBackgroundProbeDisabledBatch(func(_ context.Context, sources []string) (map[string]bool, error) {
		calls++
		if len(sources) != 1 || sources[0] != "src-1" {
			t.Fatalf("sources=%v", sources)
		}
		return map[string]bool{"src-1": true}, nil
	})
	if err := runner.RunCycle(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("batch calls=%d", calls)
	}
}

type queuePipelineHook struct{ batches [][]string }

func (h *queuePipelineHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}
func (h *queuePipelineHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { return next(ctx, cmd) }
}
func (h *queuePipelineHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		names := make([]string, len(cmds))
		for i, cmd := range cmds {
			names[i] = cmd.Name()
		}
		h.batches = append(h.batches, names)
		return next(ctx, cmds)
	}
}

func TestQueueRedisStateReadsUsePipeline(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 128; i++ {
		state := woOpenState(t, fmt.Sprintf("pipe-%03d", i))
		state.RetryAt = now.Add(-time.Minute)
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	hook := &queuePipelineHook{}
	store.client.AddHook(hook)
	states, err := store.ListDue(ctx, now, 128)
	if err != nil || len(states) != 128 {
		t.Fatalf("states=%d err=%v", len(states), err)
	}
	if len(hook.batches) != 1 || len(hook.batches[0]) != 128 {
		t.Fatalf("pipeline batches=%v", hook.batches)
	}
	for _, name := range hook.batches[0] {
		if name != "get" {
			t.Fatalf("unexpected command %q", name)
		}
	}
}

type queueSQLConnector struct{ conn *queueSQLConn }

func (c queueSQLConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c queueSQLConnector) Driver() driver.Driver                        { return queueSQLDriver{} }

type queueSQLDriver struct{}

func (queueSQLDriver) Open(string) (driver.Conn, error) { return nil, errors.New("unused") }

type queueSQLConn struct {
	query string
	args  []driver.NamedValue
	err   error
}

func (c *queueSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *queueSQLConn) Close() error                        { return nil }
func (c *queueSQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *queueSQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.query = query
	c.args = args
	if c.err != nil {
		return nil, c.err
	}
	return &queueSQLRows{}, nil
}

type queueSQLRows struct{ index int }

func (*queueSQLRows) Columns() []string { return []string{"id", "background_probe_enabled"} }
func (*queueSQLRows) Close() error      { return nil }
func (r *queueSQLRows) Next(dest []driver.Value) error {
	if r.index > 1 {
		return io.EOF
	}
	if r.index == 0 {
		dest[0], dest[1] = "off", int64(0)
	} else {
		dest[0], dest[1] = "on", int64(1)
	}
	r.index++
	return nil
}
func TestQueueSQLBatchSwitch(t *testing.T) {
	conn := &queueSQLConn{}
	db := sql.OpenDB(queueSQLConnector{conn})
	defer db.Close()
	lookup := BackgroundProbeSQLBatchSwitch(db)
	values, err := lookup(context.Background(), []string{"off", "on", "missing"})
	if err != nil || !values["off"] || values["on"] || values["missing"] {
		t.Fatalf("values=%v err=%v", values, err)
	}
	if len(conn.args) != 3 || conn.query != "SELECT id, background_probe_enabled FROM juhe_business.accounts WHERE deleted_at IS NULL AND id IN ($1,$2,$3)" {
		t.Fatalf("query=%q args=%v", conn.query, conn.args)
	}
	conn.err = errors.New("database unavailable")
	if _, err := lookup(context.Background(), []string{"off"}); err == nil {
		t.Fatal("database error must propagate")
	}
}

func TestQueueRedisReadErrorDoesNotClean(t *testing.T) {
	store, mini, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"a-missing", "b-failed"} {
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: 1, Member: hash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	mini.Server().SetPreHook(func(peer *server.Peer, command string, args ...string) bool {
		if command == "GET" && len(args) > 0 && args[0] == keys.State("b-failed") {
			peer.WriteError("injected read failure")
			return true
		}
		return false
	})
	if _, err := store.ListDue(ctx, now, 128); err == nil {
		t.Fatal("expected read error")
	}
	mini.Server().SetPreHook(nil)
	if _, err := client.ZScore(ctx, keys.Due(), "a-missing").Result(); err != nil {
		t.Fatalf("read failure cleaned other state: %v", err)
	}
}

func TestQueueCrossPageContinuationAndFairness(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 132; i++ {
		state := woOpenState(t, fmt.Sprintf("cont-%03d", i))
		state.RetryAt = now.Add(-time.Minute + time.Duration(i)*time.Millisecond)
		if i < 3 {
			state.Phase = Recovering
			state.RecoverySuccessCount = 1
		}
		if i == 131 {
			state.CredentialSourceAccountID = "other"
		}
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	runner := NewRunner(store, queueLoader{}, nil)
	seen := make(chan string, 8)
	release := make(chan struct{}, 8)
	runner.probe = func(ctx context.Context, state State, _ exactkeyprobe.Input) Outcome {
		seen <- state.CapabilityHash
		select {
		case <-release:
		case <-ctx.Done():
		}
		return CompleteSuccess
	}
	if err := runner.RunCycle(ctx); err != nil {
		t.Fatal(err)
	}
	first := make(map[string]bool)
	for i := 0; i < 2; i++ {
		select {
		case hash := <-seen:
			first[hash] = true
		case <-time.After(time.Second):
			t.Fatal("first recovery probes missing")
		}
	}
	if !first["cont-000"] || !first["cont-001"] {
		t.Fatalf("first cycle=%v", first)
	}
	release <- struct{}{}
	release <- struct{}{}
	deadline := time.Now().Add(time.Second)
	for {
		runner.mu.Lock()
		remaining := len(runner.running)
		runner.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first workers did not settle")
		}
		time.Sleep(time.Millisecond)
	}
	if err := runner.RunCycle(ctx); err != nil {
		t.Fatal(err)
	}
	second := make(map[string]int)
	for i := 0; i < 2; i++ {
		select {
		case hash := <-seen:
			second[hash]++
		case <-time.After(time.Second):
			t.Fatalf("second cycle missing probes: %v", second)
		}
	}
	if second["cont-002"] != 1 || second["cont-131"] != 1 {
		t.Fatalf("waiting continuation or other source starved: %v", second)
	}
	for hash, count := range second {
		if count != 1 {
			t.Fatalf("duplicate dispatch %s: %v", hash, second)
		}
	}
	for i := 0; i < 2; i++ {
		release <- struct{}{}
	}
	deadline = time.Now().Add(time.Second)
	for {
		runner.mu.Lock()
		remaining := len(runner.running)
		runner.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second workers did not settle")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestQueueCrossPageRecoveryOverflow(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 第一页 A 余下的 32 项曾挤掉 B 的第三项恢复，第二页 B 普通项借满两槽。
	for i := 0; i < 134; i++ {
		state := woOpenState(t, fmt.Sprintf("overflow-%03d", i))
		state.RetryAt = now.Add(-time.Minute + time.Duration(i)*time.Millisecond)
		if i < 37 {
			state.Phase, state.RecoverySuccessCount = Recovering, 1
		}
		if i >= 34 {
			state.CredentialSourceAccountID = "B"
		}
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	runner := NewRunner(store, queueLoader{}, nil)
	seen := make(chan string, RecoveryGlobalLimit)
	runner.probe = func(_ context.Context, state State, _ exactkeyprobe.Input) Outcome {
		seen <- state.CapabilityHash
		return CompleteSuccess
	}
	cycle := func() map[string]bool { return settledQueueCycle(t, runner, seen) }
	if first := cycle(); len(first) != 4 || !first["overflow-034"] || !first["overflow-035"] {
		t.Fatalf("first cycle=%v", first)
	}
	if second := cycle(); len(second) != 3 || !second["overflow-036"] || !second["overflow-002"] || !second["overflow-003"] {
		t.Fatalf("next window must retain B recovery before lending its reserve: %v", second)
	}
	if !runner.reserveRecovery {
		t.Fatal("overflow protection lost at end of first scan")
	}
	// 模拟其他 worker 已结算所有等待的恢复项。重读时须丢弃旧快照，
	// 无溢出的完整扫描过后，普通任务才能再次借满同来源的两个槽。
	for i := 0; i < 37; i++ {
		hash := fmt.Sprintf("overflow-%03d", i)
		if err := client.Del(ctx, keys.State(hash)).Err(); err != nil {
			t.Fatal(err)
		}
		if err := client.ZRem(ctx, keys.Due(), hash).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if third := cycle(); len(third) != 1 {
		t.Fatalf("missing overflow protection during clean scan: %v", third)
	}
	if runner.dueAfter.hash != "" {
		cycle()
	}
	if runner.reserveRecovery {
		t.Fatal("overflow protection not released after a clean pass")
	}
	if next := cycle(); len(next) != 2 {
		t.Fatalf("unused source reserve was not returned: %v", next)
	}
}

func settledQueueCycle(t *testing.T, runner *Runner, seen <-chan string) map[string]bool {
	t.Helper()
	if err := runner.RunCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		runner.mu.Lock()
		pending := len(runner.running)
		runner.mu.Unlock()
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("workers did not settle")
		}
		time.Sleep(time.Millisecond)
	}
	result := map[string]bool{}
	for len(seen) > 0 {
		result[<-seen] = true
	}
	return result
}

func TestQueueCrossPageSettlementsDoNotSkipWaitingRecovery(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 先看到页尾的恢复积压，回到队首后，前页结算令等待项连续前移。
	for i := 0; i < 240; i++ {
		state := woOpenState(t, fmt.Sprintf("moving-%03d", i))
		state.RetryAt = now.Add(-time.Minute + time.Duration(i)*time.Millisecond)
		if i >= 167 && i < 205 {
			state.Phase, state.RecoverySuccessCount = Recovering, 1
		}
		if i < 167 || i > 200 {
			state.CredentialSourceAccountID = "B"
		}
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	runner := NewRunner(store, queueLoader{}, nil)
	seen := make(chan string, RecoveryGlobalLimit)
	runner.probe = func(_ context.Context, state State, _ exactkeyprobe.Input) Outcome {
		seen <- state.CapabilityHash
		return CompleteSuccess
	}
	for round := 1; round <= 6; round++ {
		got := settledQueueCycle(t, runner, seen)
		if got["moving-204"] {
			return
		}
		if round > 2 {
			open := 0
			for key := range got {
				if key < "moving-167" || key > "moving-204" {
					open++
				}
			}
			if open > 1 {
				t.Fatalf("round %d: B borrowed a waiting recovery slot: %v", round, got)
			}
		}
	}
	t.Fatal("B recovery skipped while earlier pages settled")
}

func TestQueueCrossPageSameScoreAfterRemoval(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 同一毫秒到期的成员按 hash 续读，即使上页末项已被移除。
	for _, hash := range []string{"a", "b", "c", "d", "future"} {
		state := woOpenState(t, hash)
		state.RetryAt = now.Add(-time.Minute)
		if hash == "future" {
			state.RetryAt = now.Add(time.Minute)
		}
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: hash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	first, cursor, err := store.listDuePage(ctx, now, 2, dueCursor{})
	if err != nil || len(first) != 2 || cursor.hash != "b" {
		t.Fatalf("first=%v cursor=%v err=%v", first, cursor, err)
	}
	if err := client.ZRem(ctx, keys.Due(), "b").Err(); err != nil {
		t.Fatal(err)
	}
	next, end, err := store.listDuePage(ctx, now, 3, cursor)
	if err != nil || len(next) != 2 || next[0].CapabilityHash != "c" || next[1].CapabilityHash != "d" || end.hash != "" {
		t.Fatalf("next=%v end=%v err=%v", next, end, err)
	}
}

func TestQueueCrossPageAcquireRejected(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 130; i++ {
		state := woOpenState(t, fmt.Sprintf("lease-%03d", i))
		state.RetryAt = now.Add(-time.Minute + time.Duration(i)*time.Millisecond)
		if i == 0 {
			state.Phase, state.RecoverySuccessCount = Recovering, 1
		}
		seedState(t, ctx, client, keys, state)
		if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < RecoveryGlobalLimit; i++ {
		if err := client.ZAdd(ctx, keys.GlobalProbes(), redis.Z{Score: float64(now.Add(time.Minute).UnixMilli()), Member: fmt.Sprint(i)}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	runner := NewRunner(store, queueLoader{}, nil)
	seen := make(chan string, RecoveryGlobalLimit)
	runner.probe = func(_ context.Context, state State, _ exactkeyprobe.Input) Outcome {
		seen <- state.CapabilityHash
		return CompleteSuccess
	}
	if first := settledQueueCycle(t, runner, seen); len(first) != 0 {
		t.Fatalf("shared capacity exhausted: %v", first)
	}
	if err := client.Del(ctx, keys.GlobalProbes()).Err(); err != nil {
		t.Fatal(err)
	}
	if next := settledQueueCycle(t, runner, seen); len(next) != 1 || !next["lease-000"] {
		t.Fatalf("lost recovery after failed acquisition: %v", next)
	}
}

func TestQueueRedisStateGlobalReserveAcrossSources(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < RecoveryGlobalLimit-ContinuationGlobalReserve; i++ {
		if err := client.ZAdd(ctx, keys.GlobalProbes(), redis.Z{Score: float64(now.Add(time.Minute).UnixMilli()), Member: fmt.Sprint(i)}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	state := woOpenState(t, "other-source")
	seedState(t, ctx, client, keys, state)
	if _, status, err := store.Acquire(ctx, state, "blocked", true, false); err != nil || status != NotDue {
		t.Fatalf("other source borrowed global reserve: status=%v err=%v", status, err)
	}
	if _, status, err := store.Acquire(ctx, state, "allowed", false, false); err != nil || status != Applied {
		t.Fatalf("empty recovery queue must allow borrowing: status=%v err=%v", status, err)
	}
}

type queueLoader struct{}

func (queueLoader) LoadAccount(_ context.Context, id string) ([]exactkeyprobe.Input, error) {
	return []exactkeyprobe.Input{{AccountID: id, DispatchRevision: 1}}, nil
}

func TestQueueRecheckedCandidateDeduplicated(t *testing.T) {
	store, mini, client, keys := newWoRedisStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := woOpenState(t, "same")
	state.Phase = Recovering
	state.RetryAt = now.Add(-time.Minute)
	seedState(t, ctx, client, keys, state)
	if err := client.ZAdd(ctx, keys.Due(), redis.Z{Score: float64(state.RetryAt.UnixMilli()), Member: state.CapabilityHash}).Err(); err != nil {
		t.Fatal(err)
	}
	var acquires atomic.Int32
	mini.Server().SetPreHook(func(_ *server.Peer, command string, args ...string) bool {
		if command == "EVAL" && len(args) > 0 && args[0] == acquireRecoveryLeaseScript {
			acquires.Add(1)
		}
		return false
	})
	runner := NewRunner(store, queueLoader{}, nil)
	runner.waitingRecovery = []string{"same"}
	seen := make(chan struct{}, 1)
	release := make(chan struct{})
	runner.probe = func(context.Context, State, exactkeyprobe.Input) Outcome {
		seen <- struct{}{}
		<-release
		return CompleteSuccess
	}
	if err := runner.RunCycle(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-seen:
	case <-time.After(time.Second):
		t.Fatal("rechecked candidate missing")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		runner.mu.Lock()
		remaining := len(runner.running)
		runner.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not settle")
		}
		time.Sleep(time.Millisecond)
	}
	if got := acquires.Load(); got != 1 {
		t.Fatalf("same capability acquired %d times", got)
	}
}

func TestQueueRecheckDiscardsStaleRecovery(t *testing.T) {
	store, _, client, keys := newWoRedisStore(t)
	ctx := context.Background()
	now, err := store.ServerNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := woOpenState(t, "changed")
	state.Phase = Open
	state.Generation = 2
	state.RetryAt = now.Add(-time.Minute)
	seedState(t, ctx, client, keys, state)
	states, err := store.recheckRecovery(ctx, []string{"changed", "missing"}, now)
	if err != nil || len(states) != 0 {
		t.Fatalf("stale waiters=%v err=%v", states, err)
	}
}
