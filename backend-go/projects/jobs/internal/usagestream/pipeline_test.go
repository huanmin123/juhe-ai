package usagestream

// 消费流水线终态五路径与错误分类单测（D-142 设计 §12#5/#4：隔离单消息/单批
// 构造，终态后 HEXISTS(field)==0 且 HLEN=登记前基线——field 无泄漏精确断
// 言；ON CONFLICT 幂等不重复落库；确定性 22021 拆批二分定位毒条目；瞬时错
// 误重试预算耗尽弃权留 pending）。
//
// Store 走真 PostgresShardStore + 脚本化 database/sql 驱动：INSERT 语句成功
// （rowsAffected = 行数，可注入冲突扣减）、可注入瞬时（57P01）失败、按"任
// 意参数含原始 NUL 字节 → 22021"模拟 PG 对顶层文本字段原始 NUL 的确定性拒
// 绝（快照 JSON 的 \u0000 转义不含原始字节，不触发——与生产语义一致）。
// Redis 走 miniredis（XPENDING/XCLAIM 省略语义/TIME/Lua 均支持，见各用例）。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgconn"
	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// ---------------------------------------------------------------------------
// scripted driver
// ---------------------------------------------------------------------------

// streamDBState 是脚本化驱动的注入状态。
type streamDBState struct {
	mu sync.Mutex
	// transientRemaining 是接下来 N 次 INSERT 失败注入（57P01 瞬时）；
	// 0 = 全部成功。
	transientRemaining int
	// conflictRows 是下一次 INSERT 的 rowsAffected 扣减（模拟 ON CONFLICT
	// DO NOTHING 已存在行）。
	conflictRows int
	// insertCalls 是 INSERT 次数观测。
	insertCalls int
}

// streamTestCols 记录 UsageRecordColumns 长度（INSERT 参数按行 × 列展开）。
var streamTestCols = len(usagewriter.UsageRecordColumns)

type scriptedConnector struct{ state *streamDBState }

func (c scriptedConnector) Connect(context.Context) (driver.Conn, error) {
	return &scriptedConn{state: c.state}, nil
}

func (c scriptedConnector) Driver() driver.Driver { return scriptedDriver{} }

type scriptedDriver struct{}

func (scriptedDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("stream 测试驱动只支持 OpenDB(connector)")
}

type scriptedConn struct{ state *streamDBState }

func (c *scriptedConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("stream 测试驱动不支持 prepare")
}

func (c *scriptedConn) Close() error { return nil }

func (c *scriptedConn) Begin() (driver.Tx, error) {
	return nil, errors.New("stream 测试驱动只支持 BeginTx")
}

func (c *scriptedConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return scriptedTx{state: c.state}, nil
}

func (c *scriptedConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "INSERT INTO juhe_usage.usage_records") {
		return c.execInsert(args)
	}
	return scriptedResult{}, nil
}

func (c *scriptedConn) execInsert(args []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	// 瞬时故障注入优先（连接中断先于值校验）；供"弃权 → 回收后转确定性毒
	// 条目"链路用例在恢复阶段清零 transientRemaining 后触发 22021。
	if c.state.transientRemaining > 0 {
		c.state.transientRemaining--
		return nil, &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	}
	// PG 语义模拟：任一参数含原始 NUL 字节 → 22021（顶层文本字段原始 NUL；
	// 快照 JSON 的 \u0000 是转义文本，不含原始字节，不触发）。
	for _, arg := range args {
		if text, ok := arg.Value.(string); ok && strings.ContainsRune(text, 0) {
			return nil, &pgconn.PgError{Code: "22021", Message: "invalid byte sequence for encoding \"UTF8\": 0x00"}
		}
	}
	rows := len(args) / streamTestCols
	affected := rows - c.state.conflictRows
	if affected < 0 {
		affected = 0
	}
	c.state.conflictRows = 0
	c.state.insertCalls++
	return scriptedResult{rows: int64(affected)}, nil
}

func (c *scriptedConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "SELECT EXISTS") {
		return &scriptedRows{values: []driver.Value{false}}, nil
	}
	return &scriptedRows{}, nil
}

type scriptedResult struct{ rows int64 }

func (r scriptedResult) LastInsertId() (int64, error) { return 0, nil }
func (r scriptedResult) RowsAffected() (int64, error) { return r.rows, nil }

type scriptedRows struct {
	values   []driver.Value
	consumed bool
}

func (r *scriptedRows) Columns() []string { return []string{"v"} }
func (r *scriptedRows) Close() error      { return nil }
func (r *scriptedRows) Next(dest []driver.Value) error {
	if r.consumed || len(dest) > len(r.values) {
		return io.EOF
	}
	copy(dest, r.values)
	r.consumed = true
	return nil
}

type scriptedTx struct{ state *streamDBState }

func (t scriptedTx) Commit() error   { return nil }
func (t scriptedTx) Rollback() error { return nil }

func (t scriptedTx) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	conn := &scriptedConn{state: t.state}
	return conn.ExecContext(ctx, query, args)
}

// ---------------------------------------------------------------------------
// test assembly
// ---------------------------------------------------------------------------

// steppedClock 是消费组件测试时钟：固定基点 + 每次取时步进（步进默认 0）。
type steppedClock struct {
	mu   sync.Mutex
	base time.Time
	step time.Duration
}

func (c *steppedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base = c.base.Add(c.step)
	return c.base
}

func (c *steppedClock) SetStep(step time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.step = step
}

// newStreamTestRedis 起 miniredis 并返回客户端与键位。
func newStreamTestRedis(t *testing.T) (goredis.UniversalClient, usagewriter.UsageStreamKeys, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, usagewriter.NewUsageStreamKeys("devlocal"), server
}

// newStreamTestConsumer 组装消费组件：miniredis + 脚本化 PG 驱动 + 步进时钟。
func newStreamTestConsumer(t *testing.T, mutate func(*ConsumerConfig, *streamDBState, *steppedClock)) (*Consumer, *streamDBState, *steppedClock, goredis.UniversalClient, usagewriter.UsageStreamKeys, *miniredis.Miniredis) {
	t.Helper()
	client, keys, server := newStreamTestRedis(t)
	state := &streamDBState{}
	db := sql.OpenDB(scriptedConnector{state: state})
	t.Cleanup(func() { _ = db.Close() })
	clock := &steppedClock{base: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	config := ConsumerConfig{
		Client: client,
		Keys:   keys,
		Store: usagewriter.NewPostgresShardStore(usagewriter.PostgresShardStoreConfig{
			DB:         db,
			ShardCount: usagewriter.DefaultUsageShardCount,
			Now:        func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) },
		}),
		Now:   clock.Now,
		Clock: usagewriter.ClockFunc(func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) }),
	}
	if mutate != nil {
		mutate(&config, state, clock)
	}
	consumer := NewConsumer(config)
	if err := consumer.ensureGroup(context.Background()); err != nil {
		t.Fatalf("ensureGroup: %v", err)
	}
	return consumer, state, clock, client, keys, server
}

// streamTestIDFactory 生成稳定 id（NormalizeUsageRecordInput 归一化入参）。
type streamTestIDFactory struct{}

func (streamTestIDFactory) GenerateUsageRecordID(createdAt string) string {
	id, err := usagewriter.GenerateUsageRecordID(usagewriter.SystemClock{}, createdAt, usagewriter.NewRandomUUID(), usagewriter.DefaultUsageShardCount)
	if err != nil {
		return ""
	}
	return id
}

// streamTestInput 构造一条合法用量输入并归一化（稳定 id/createdAt）。
func streamTestInput(t *testing.T, createdAt string, mutate func(*usagewriter.UsageRecordInput)) usagewriter.UsageRecordInput {
	t.Helper()
	input := usagewriter.UsageRecordInput{
		TrafficSource:   usagewriter.TrafficSourceGateway,
		AccountID:       "acct-stream-test",
		SystemAccountID: "sys-stream-test",
		Endpoint:        "https://upstream.test/v1/chat/completions",
		Model:           "model-stream-test",
		Success:         true,
		CreatedAt:       createdAt,
	}
	if mutate != nil {
		mutate(&input)
	}
	normalized, err := usagewriter.NormalizeUsageRecordInput(input, usagewriter.SystemClock{}, streamTestIDFactory{})
	if err != nil {
		t.Fatalf("NormalizeUsageRecordInput: %v", err)
	}
	return normalized
}

// streamTestPayload 序列化已归一化输入。
func streamTestPayload(t *testing.T, input usagewriter.UsageRecordInput) []byte {
	t.Helper()
	payload, err := usagewriter.EncodeUsageStreamPayload(input)
	if err != nil {
		t.Fatalf("EncodeUsageStreamPayload: %v", err)
	}
	return payload
}

// xaddPayload 直接 XADD 一条消息（原始注入，供坏 payload 用例）。
func xaddPayload(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys, payload []byte) string {
	t.Helper()
	id, err := client.XAdd(context.Background(), &goredis.XAddArgs{
		Stream: keys.Stream,
		Values: []any{usagewriter.UsageStreamPayloadField, payload},
	}).Result()
	if err != nil {
		t.Fatalf("XAdd: %v", err)
	}
	return id
}

// claimAll 以消费组件同名 consumer 读走全部新消息（模拟被认领状态）。
func claimAll(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys) []goredis.XMessage {
	t.Helper()
	result, err := client.XReadGroup(context.Background(), &goredis.XReadGroupArgs{
		Group: keys.Group, Consumer: consumerName, Streams: []string{keys.Stream, ">"},
		Count: usagewriter.UsageBatchSize,
	}).Result()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return nil
		}
		t.Fatalf("XReadGroup: %v", err)
	}
	if len(result) == 0 {
		return nil
	}
	return result[0].Messages
}

// pendingCount 查询组 pending 数。
func pendingCount(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys) int64 {
	t.Helper()
	summary, err := client.XPending(context.Background(), keys.Stream, keys.Group).Result()
	if err != nil {
		t.Fatalf("XPending: %v", err)
	}
	return summary.Count
}

// firstSeenLen 查询 first-seen HLEN（field 泄漏断言基线）。
func firstSeenLen(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys) int64 {
	t.Helper()
	length, err := client.HLen(context.Background(), keys.FirstSeen).Result()
	if err != nil {
		return 0
	}
	return length
}

// redisNowMs 经 TIME 命令取 Redis 时钟毫秒（脚本内 now 与 XPENDING idle 同源）。
func redisNowMs(t *testing.T, client goredis.UniversalClient) int64 {
	t.Helper()
	stamp, err := client.Time(context.Background()).Result()
	if err != nil {
		t.Fatalf("TIME: %v", err)
	}
	return stamp.UnixMilli()
}

// ---------------------------------------------------------------------------
// 终态五路径
// ---------------------------------------------------------------------------

func TestStreamPipelineWriteSuccessNoFirstSeenLeak(t *testing.T) {
	// §12#5 终态路径"成功落库"（隔离单消息）：终态后 HEXISTS==0 且
	// HLEN = 基线 0（first-seen 状态机"成功零写入"）。
	consumer, state, _, client, keys, _ := newStreamTestConsumer(t, nil)
	payload := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:00.000Z", nil))
	id := xaddPayload(t, client, keys, payload)
	messages := claimAll(t, client, keys)
	if len(messages) != 1 || messages[0].ID != id {
		t.Fatalf("claim=%d", len(messages))
	}
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.RowsWritten != 1 || stats.Batches != 1 {
		t.Fatalf("stats=%+v", stats)
	}
	if state.insertCalls != 1 {
		t.Fatalf("insertCalls=%d", state.insertCalls)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d，成功路径必须零写入", length)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("field 必须不存在")
	}
}

func TestStreamPipelineConflictSkipsDuplicates(t *testing.T) {
	// §12#4 幂等：同一 (createdAt,id) 载荷重放不产生重复行——批内 ON CONFLICT
	// 跳过计 ConflictSkipped，两条消息同终态。
	consumer, state, _, client, keys, _ := newStreamTestConsumer(t, func(_ *ConsumerConfig, s *streamDBState, _ *steppedClock) {
		// 两行同键：第二条冲突 → rowsAffected = 1。
		s.conflictRows = 1
	})
	input := streamTestInput(t, "2026-12-26T12:00:00.000Z", nil)
	payload := streamTestPayload(t, input)
	xaddPayload(t, client, keys, payload)
	xaddPayload(t, client, keys, payload)
	messages := claimAll(t, client, keys)
	if len(messages) != 2 {
		t.Fatalf("claim=%d", len(messages))
	}
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.RowsWritten != 1 || stats.ConflictSkipped != 1 {
		t.Fatalf("stats=%+v", stats)
	}
	if state.insertCalls != 1 {
		t.Fatalf("insertCalls=%d", state.insertCalls)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

func TestStreamPipelineInvalidRecordSkips(t *testing.T) {
	// §12#5 终态路径"plan 非法跳过"（空 SystemAccountID）。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	input := streamTestInput(t, "2026-12-26T12:00:01.000Z", func(input *usagewriter.UsageRecordInput) {
		input.SystemAccountID = ""
	})
	payload := streamTestPayload(t, input)
	id := xaddPayload(t, client, keys, payload)
	messages := claimAll(t, client, keys)
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.InvalidRecordSkipped != 1 || stats.RowsWritten != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("field 必须不存在")
	}
}

func TestStreamPipelineInvalidPayloadSkips(t *testing.T) {
	// §12#5 终态路径"JSON 解析失败跳过"。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	id := xaddPayload(t, client, keys, []byte(`{"broken json`))
	messages := claimAll(t, client, keys)
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.InvalidPayloadSkipped != 1 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("field 必须不存在")
	}
}

func TestStreamPipelinePoisonSplitKeepsBatchGoing(t *testing.T) {
	// §12#5 终态路径"毒条目跳过"：坏条目（顶层 errorMessage 原始 NUL →
	// 22021）与好条目同批，拆批二分定位后好条目正常落库、坏条目终态跳过，
	// 批次继续、pending 不残留。快照 JSON 的 \u0000 转义（无原始字节）同批
	// 成功——验证"转义不触发"。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, nil)
	bad := streamTestInput(t, "2026-12-26T12:00:02.000Z", func(input *usagewriter.UsageRecordInput) {
		input.ErrorMessage = "bad\x00payload"
	})
	good := streamTestInput(t, "2026-12-26T12:00:03.000Z", nil)
	escaped := streamTestInput(t, "2026-12-26T12:00:04.000Z", func(input *usagewriter.UsageRecordInput) {
		input.PricingSnapshot = map[string]any{"note": "nul\u0000escaped"}
	})
	xaddPayload(t, client, keys, streamTestPayload(t, bad))
	xaddPayload(t, client, keys, streamTestPayload(t, good))
	xaddPayload(t, client, keys, streamTestPayload(t, escaped))
	messages := claimAll(t, client, keys)
	if len(messages) != 3 {
		t.Fatalf("claim=%d", len(messages))
	}
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.PoisonSkipped != 1 || stats.RowsWritten != 2 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

// ---------------------------------------------------------------------------
// 终态五路径（已登记消息的 field 无泄漏精确断言，§12#5）
// ---------------------------------------------------------------------------

// seedFirstSeenBaselineAndTarget 预置无关基线 field 与目标消息已登记 field，
// 返回基线 HLEN（目标登记前）；终态后应回落到基线且目标 field 不存在。
func seedFirstSeenBaselineAndTarget(t *testing.T, client goredis.UniversalClient, keys usagewriter.UsageStreamKeys, targetID string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := client.HSet(ctx, keys.FirstSeen, "baseline-unrelated", "0").Err(); err != nil {
		t.Fatalf("seed baseline: %v", err)
	}
	baseline := firstSeenLen(t, client, keys)
	if err := client.HSet(ctx, keys.FirstSeen, targetID, "0").Err(); err != nil {
		t.Fatalf("seed target field: %v", err)
	}
	return baseline
}

func TestStreamTerminalPathsClearRegisteredFirstSeenField(t *testing.T) {
	// §12#5：五条终态路径各自隔离单消息构造、目标消息已登记（模拟弃权/回收
	// 残留）→ 终态后 HEXISTS(field)==0 且 HLEN = 登记前基线（只 XACK 不 HDEL
	// 的泄漏实现会多 1）。
	cases := []struct {
		name      string
		payload   func(t *testing.T) (usagewriter.UsageStreamKeys, goredis.UniversalClient, string, *Consumer, *streamDBState)
		wantStats func(Stats) bool
	}{
		{
			name: "json_invalid",
			payload: func(t *testing.T) (usagewriter.UsageStreamKeys, goredis.UniversalClient, string, *Consumer, *streamDBState) {
				consumer, state, _, client, keys, _ := newStreamTestConsumer(t, nil)
				id := xaddPayload(t, client, keys, []byte(`{"broken`))
				return keys, client, id, consumer, state
			},
			wantStats: func(s Stats) bool { return s.InvalidPayloadSkipped == 1 && s.RowsWritten == 0 },
		},
		{
			name: "plan_invalid",
			payload: func(t *testing.T) (usagewriter.UsageStreamKeys, goredis.UniversalClient, string, *Consumer, *streamDBState) {
				consumer, state, _, client, keys, _ := newStreamTestConsumer(t, nil)
				input := streamTestInput(t, "2026-12-26T12:00:01.000Z", func(input *usagewriter.UsageRecordInput) {
					input.SystemAccountID = ""
				})
				id := xaddPayload(t, client, keys, streamTestPayload(t, input))
				return keys, client, id, consumer, state
			},
			wantStats: func(s Stats) bool { return s.InvalidRecordSkipped == 1 && s.RowsWritten == 0 },
		},
		{
			name: "poison",
			payload: func(t *testing.T) (usagewriter.UsageStreamKeys, goredis.UniversalClient, string, *Consumer, *streamDBState) {
				consumer, state, _, client, keys, _ := newStreamTestConsumer(t, nil)
				input := streamTestInput(t, "2026-12-26T12:00:02.000Z", func(input *usagewriter.UsageRecordInput) {
					input.ErrorMessage = "bad\x00payload"
				})
				id := xaddPayload(t, client, keys, streamTestPayload(t, input))
				return keys, client, id, consumer, state
			},
			wantStats: func(s Stats) bool { return s.PoisonSkipped == 1 && s.RowsWritten == 0 },
		},
		{
			name: "conflict",
			payload: func(t *testing.T) (usagewriter.UsageStreamKeys, goredis.UniversalClient, string, *Consumer, *streamDBState) {
				consumer, state, _, client, keys, _ := newStreamTestConsumer(t, func(_ *ConsumerConfig, s *streamDBState, _ *steppedClock) {
					s.conflictRows = 1
				})
				id := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:03.000Z", nil)))
				return keys, client, id, consumer, state
			},
			wantStats: func(s Stats) bool { return s.ConflictSkipped == 1 && s.RowsWritten == 0 },
		},
		{
			name: "success",
			payload: func(t *testing.T) (usagewriter.UsageStreamKeys, goredis.UniversalClient, string, *Consumer, *streamDBState) {
				consumer, state, _, client, keys, _ := newStreamTestConsumer(t, nil)
				id := xaddPayload(t, client, keys, streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:04.000Z", nil)))
				return keys, client, id, consumer, state
			},
			wantStats: func(s Stats) bool { return s.RowsWritten == 1 && s.ConflictSkipped == 0 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keys, client, id, consumer, _ := tc.payload(t)
			baseline := seedFirstSeenBaselineAndTarget(t, client, keys, id)
			messages := claimAll(t, client, keys)
			if len(messages) != 1 || messages[0].ID != id {
				t.Fatalf("claim=%d", len(messages))
			}
			consumer.processEntries(context.Background(), entriesFromMessages(messages))
			if stats := consumer.Stats(); !tc.wantStats(stats) {
				t.Fatalf("stats=%+v", stats)
			}
			if pending := pendingCount(t, client, keys); pending != 0 {
				t.Fatalf("pending=%d", pending)
			}
			if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
				t.Fatal("终态后目标 field 必须不存在（HDEL 泄漏）")
			}
			if length := firstSeenLen(t, client, keys); length != baseline {
				t.Fatalf("first-seen HLEN=%d，want baseline=%d", length, baseline)
			}
		})
	}
}

func TestStreamAbandonRecoveryPoisonChainClearsField(t *testing.T) {
	// §12#5 完整链路：先弃权登记 → 回收认领 → 毒条目跳过终态；field 与 pending
	// 均无残留（回收超预算放弃计数不误增）。
	consumer, state, _, client, keys, server := newStreamTestConsumer(t, func(_ *ConsumerConfig, s *streamDBState, clock *steppedClock) {
		s.transientRemaining = 1 << 30 // 首轮瞬时错误：预算耗尽弃权
		clock.SetStep(30 * time.Second)
	})
	bad := streamTestInput(t, "2026-12-26T12:00:05.000Z", func(input *usagewriter.UsageRecordInput) {
		input.ErrorMessage = "bad\x00payload"
	})
	id := xaddPayload(t, client, keys, streamTestPayload(t, bad))
	if err := client.HSet(context.Background(), keys.FirstSeen, "baseline-unrelated", "0").Err(); err != nil {
		t.Fatalf("seed baseline: %v", err)
	}
	baseline := firstSeenLen(t, client, keys)
	messages := claimAll(t, client, keys)
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.RetryAbandoned != 1 || stats.RowsWritten != 0 {
		t.Fatalf("abandon phase stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 1 {
		t.Fatalf("pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); !exists {
		t.Fatal("弃权必须登记 field")
	}

	// 恢复阶段：transientRemaining 清零 → 同一 NUL 载荷变确定性 22021 毒条目；
	// 越过 60s idle（<10min 放弃预算）→ 回收认领 → 毒条目跳过终态。
	state.mu.Lock()
	state.transientRemaining = 0
	state.mu.Unlock()
	server.SetTime(time.Now().Add(61 * time.Second))
	consumer.runRecoveryPasses(context.Background())
	stats = consumer.Stats()
	if stats.RecoveredClaims != 1 || stats.PoisonSkipped != 1 || stats.RetryAbandoned != 1 || stats.GhostTrimmed != 0 {
		t.Fatalf("recovery phase stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("终态后 field 必须不存在")
	}
	if length := firstSeenLen(t, client, keys); length != baseline {
		t.Fatalf("first-seen HLEN=%d，want baseline=%d", length, baseline)
	}
}

// ---------------------------------------------------------------------------
// 错误分类表（§12#5：22021 确定性；08xxx/57P01/40P01/40001/23514 瞬时；
// 未知/非 PG/ctx 取消一律瞬时）
// ---------------------------------------------------------------------------

func TestStreamClassifyWriteErrorTable(t *testing.T) {
	cases := []struct {
		code          string
		deterministic bool
	}{
		{"22021", true},
		{"08000", false},
		{"08P01", false},
		{"57P01", false},
		{"40P01", false},
		{"40001", false},
		{"23514", false},
		{"42P01", false}, // 未命中白名单 → 瞬时
	}
	for _, tc := range cases {
		if got := classifyWriteError(&pgconn.PgError{Code: tc.code}); got != tc.deterministic {
			t.Fatalf("code=%s got=%v want=%v", tc.code, got, tc.deterministic)
		}
	}
	if classifyWriteError(context.DeadlineExceeded) {
		t.Fatal("ctx 超时必须瞬时")
	}
	if classifyWriteError(errors.New("driver error")) {
		t.Fatal("非 PG 错误必须瞬时")
	}
	if classifyWriteError(nil) {
		t.Fatal("nil 必须瞬时")
	}
}

// ---------------------------------------------------------------------------
// 瞬时错误重试与弃权（§12#6）
// ---------------------------------------------------------------------------

func TestStreamPipelineTransientRetryThenSuccess(t *testing.T) {
	// 瞬时错误固定退避重试，预算内恢复 → 落库成功。
	consumer, _, _, client, keys, _ := newStreamTestConsumer(t, func(_ *ConsumerConfig, s *streamDBState, _ *steppedClock) {
		s.transientRemaining = 1
	})
	payload := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:05.000Z", nil))
	xaddPayload(t, client, keys, payload)
	messages := claimAll(t, client, keys)
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.RowsWritten != 1 || stats.RetryAbandoned != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("pending=%d", pending)
	}
	if length := firstSeenLen(t, client, keys); length != 0 {
		t.Fatalf("first-seen HLEN=%d", length)
	}
}

func TestStreamPipelineTransientBudgetExhaustedAbandons(t *testing.T) {
	// 瞬时错误 60s 重试预算耗尽（步进时钟：每次取时推进 30s → 首次重试检查
	// 即越界）→ 弃权留 pending + first-seen 弃权登记（value = Redis now −
	// 60s）；随后 FastForward 越过 10 分钟放弃预算 → 回收 pass 直接
	// XACK+HDEL 放弃（§12#6 跨认领放弃预算）。
	consumer, _, _, client, keys, server := newStreamTestConsumer(t, func(_ *ConsumerConfig, s *streamDBState, clock *steppedClock) {
		s.transientRemaining = 1 << 30 // 粘性瞬时
		clock.SetStep(30 * time.Second)
	})
	payload := streamTestPayload(t, streamTestInput(t, "2026-12-26T12:00:06.000Z", nil))
	id := xaddPayload(t, client, keys, payload)
	messages := claimAll(t, client, keys)
	consumer.processEntries(context.Background(), entriesFromMessages(messages))
	stats := consumer.Stats()
	if stats.RetryAbandoned != 1 || stats.RowsWritten != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if pending := pendingCount(t, client, keys); pending != 1 {
		t.Fatalf("弃权必须留 pending: %d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); !exists {
		t.Fatal("弃权必须登记 field")
	}
	// field value = Redis now − 60s（重试时长计入 pending 存留预算）。
	value, err := client.HGet(context.Background(), keys.FirstSeen, id).Result()
	if err != nil {
		t.Fatal(err)
	}
	registeredAt, parseErr := strconv.ParseInt(value, 10, 64)
	if parseErr != nil {
		t.Fatalf("value=%q", value)
	}
	age := redisNowMs(t, client) - registeredAt
	if age < 55_000 || age > 65_000 {
		t.Fatalf("弃权 value 偏差: age=%dms", age)
	}

	// SetTime 越过 10 分钟（miniredis FastForward 只推进 TTL、不动 TIME 与
	// XPENDING idle；SetTime 全局平移 effectiveNow，与脚本内 TIME/XPENDING
	// idle 同源）→ 回收 pass 直接放弃（XACK + HDEL）。
	server.SetTime(time.Now().Add(11 * time.Minute))
	consumer.runRecoveryPasses(context.Background())
	stats = consumer.Stats()
	if pending := pendingCount(t, client, keys); pending != 0 {
		t.Fatalf("放弃预算到期必须 XACK: pending=%d", pending)
	}
	if exists, _ := client.HExists(context.Background(), keys.FirstSeen, id).Result(); exists {
		t.Fatal("放弃必须 HDEL field")
	}
	if stats.RetryAbandoned != 2 {
		// 流水线弃权 1 + 回收放弃 1。
		t.Fatalf("stats=%+v", stats)
	}
}
