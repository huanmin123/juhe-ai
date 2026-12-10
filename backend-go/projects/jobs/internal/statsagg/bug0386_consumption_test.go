package statsagg

// BUG-0386 回归：消费水位标记必须按 (created_at, id) 复合等值定位，且
// created_at 用选行 SELECT 读到的库内原始值（RawCreatedAt）。
//
// 旧口径 `WHERE id = ANY(...)` 在 PARTITION BY RANGE (created_at) 分区表上跨
// 全部 31 个分区扫描（无 id 首列索引），把单批标记拖过 job 预算 → 事务超时
// 整批回滚 → 同批重选的死元组自增强。
//
// 本文件锁定四层契约：
//  1. 标记 SQL 的复合等值形态（unnest 两数组 zip 行对 + u.created_at = k.a
//     AND u.id = k.b）与参数对齐；
//  2. 按 ID 去重保首个、空键显式报错、空 keys 返回 nil；
//  3. 精确命中护栏：keys 非空时 UPDATE 命中数 ≠ keys 数即显式报错（0 行与
//     部分命中都是定位键契约失效；部分命中是复审 A1 收紧的漏标记/重复聚合
//     风险，事务中途行不会消失）；
//  4. 行扫描在规范化之前保留库内原始 created_at（RawCreatedAt ≠ 规范化
//     CreatedAt 的用例，防止「拿规范化值当原始值」回归——该回归会静默匹配
//     不到行、同批无限重放）。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// bug0386CapturingExecutor 捕获标记函数发出的 SQL 与参数（不触达真实数据库）。
type bug0386CapturingExecutor struct {
	calls int
	query string
	args  []any
	// affected 显式配置时按配置返回（供护栏用例构造 0 行 / 部分命中）；nil 时
	// 默认模拟「命中数 = 待标记 keys 数」（args[1] 是去重后的 created_at 数组）。
	affected *int64
}

func bug0386Affected(n int64) *int64 { return &n }

func (e *bug0386CapturingExecutor) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	e.calls++
	e.query = query
	e.args = args
	affected := int64(0)
	if values, ok := args[1].([]string); ok {
		affected = int64(len(values))
	}
	if e.affected != nil {
		affected = *e.affected
	}
	return driver.RowsAffected(affected), nil
}

func TestMarkUsageRecordsConsumedUsesCompositeEqualitySQL(t *testing.T) {
	exec := &bug0386CapturingExecutor{}
	keys := []UsageRecordKey{
		{CreatedAt: "2026-04-18T10:15:00Z", ID: "rec-1"},
		{CreatedAt: "2026-04-18T10:20:00.000Z", ID: "rec-2"},
	}
	if err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionUsageStats, keys, "2026-04-18T11:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if exec.calls != 1 {
		t.Fatalf("标记执行次数 = %d want 1", exec.calls)
	}
	// 复合等值形态：目标表别名 + unnest 两数组 zip 行对 + 复合等值谓词。
	for _, fragment := range []string{
		`UPDATE juhe_usage.usage_records u SET usage_stats_aggregated_at = $1`,
		`FROM unnest($2::text[], $3::text[]) AS k(a, b)`,
		`WHERE u.created_at = k.a AND u.id = k.b`,
	} {
		if !strings.Contains(exec.query, fragment) {
			t.Fatalf("标记 SQL 缺少复合等值形态片段 %q:\n%s", fragment, exec.query)
		}
	}
	if strings.Contains(exec.query, "WHERE id = ANY(") {
		// 防「复合谓词与旧 id 定位并存」的混合形态。
		t.Fatalf("标记 SQL 不应再含按 id 单列定位:\n%s", exec.query)
	}
	// 参数：consumedAt 在前，两数组等长、按下标对齐（unnest 多参数 zip 行）。
	if len(exec.args) != 3 {
		t.Fatalf("标记参数个数 = %d want 3", len(exec.args))
	}
	if exec.args[0] != "2026-04-18T11:00:00.000Z" {
		t.Fatalf("consumedAt 参数 = %v want 2026-04-18T11:00:00.000Z", exec.args[0])
	}
	if !reflect.DeepEqual(exec.args[1], []string{"2026-04-18T10:15:00Z", "2026-04-18T10:20:00.000Z"}) {
		t.Fatalf("created_at 数组 = %#v want 原始值按下标对齐", exec.args[1])
	}
	if !reflect.DeepEqual(exec.args[2], []string{"rec-1", "rec-2"}) {
		t.Fatalf("id 数组 = %#v want [rec-1 rec-2]", exec.args[2])
	}
}

func TestMarkUsageRecordsConsumedDedupsByIDKeepingFirstKey(t *testing.T) {
	exec := &bug0386CapturingExecutor{}
	keys := []UsageRecordKey{
		{CreatedAt: "2026-04-18T10:15:00Z", ID: "dup"},
		{CreatedAt: "2026-04-18T10:15:00.000Z", ID: "dup"},
		{CreatedAt: "2026-04-18T10:20:00.000Z", ID: "solo"},
	}
	if err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionClientIPStats, keys, "2026-04-18T11:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	// 同 ID 只保留首个出现的 key（保持既有去重语义），数组仍按下标对齐。
	if !reflect.DeepEqual(exec.args[1], []string{"2026-04-18T10:15:00Z", "2026-04-18T10:20:00.000Z"}) {
		t.Fatalf("去重后 created_at 数组 = %#v want 首个 key 的原始值", exec.args[1])
	}
	if !reflect.DeepEqual(exec.args[2], []string{"dup", "solo"}) {
		t.Fatalf("去重后 id 数组 = %#v want [dup solo]", exec.args[2])
	}
}

func TestMarkUsageRecordsConsumedRejectsEmptyKeyFields(t *testing.T) {
	for name, keys := range map[string][]UsageRecordKey{
		"空 created_at": {{CreatedAt: "", ID: "rec-1"}},
		"空 id":         {{CreatedAt: "2026-04-18T10:15:00.000Z", ID: ""}},
	} {
		exec := &bug0386CapturingExecutor{}
		err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionUsageStats, keys, "2026-04-18T11:00:00.000Z")
		if err == nil {
			t.Fatalf("%s: 空键应显式报错（静默放过会匹配不到行、同批无限重放）", name)
		}
		if !strings.Contains(err.Error(), "复合定位键") {
			t.Fatalf("%s: 错误信息应说明复合定位键缺失, got %v", name, err)
		}
		if exec.calls != 0 {
			t.Fatalf("%s: 报错路径不应执行 SQL, calls = %d", name, exec.calls)
		}
	}
}

func TestMarkUsageRecordsConsumedEmptyKeysReturnsNil(t *testing.T) {
	for name, keys := range map[string][]UsageRecordKey{
		"nil": nil,
		"空切片": {},
	} {
		exec := &bug0386CapturingExecutor{}
		if err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionUsageStats, keys, "2026-04-18T11:00:00.000Z"); err != nil {
			t.Fatalf("%s: 空 keys 应返回 nil, got %v", name, err)
		}
		if exec.calls != 0 {
			t.Fatalf("%s: 空 keys 不应执行 SQL, calls = %d", name, exec.calls)
		}
	}
}

func TestMarkUsageRecordsConsumedRejectsUnknownColumn(t *testing.T) {
	exec := &bug0386CapturingExecutor{}
	err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionColumn("bogus"), []UsageRecordKey{{CreatedAt: "x", ID: "rec-1"}}, "2026-04-18T11:00:00.000Z")
	if err == nil || !strings.Contains(err.Error(), "未知的使用记录统计消费列") {
		t.Fatalf("未知列应报错, got %v", err)
	}
	if exec.calls != 0 {
		t.Fatalf("未知列不应执行 SQL, calls = %d", exec.calls)
	}
}

// TestMarkUsageRecordsConsumedZeroRowsAffectedErrors 锁定精确命中护栏（0 行）：
// 定位键契约失效（如误用规范化 created_at）时 UPDATE 匹配 0 行但静默成功会让
// 同批无限重放，护栏把契约失效变成显式失败、整批随事务回滚。
func TestMarkUsageRecordsConsumedZeroRowsAffectedErrors(t *testing.T) {
	exec := &bug0386CapturingExecutor{affected: bug0386Affected(0)}
	keys := []UsageRecordKey{{CreatedAt: "2026-04-18T10:15:00Z", ID: "rec-1"}}
	err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionUsageStats, keys, "2026-04-18T11:00:00.000Z")
	if err == nil {
		t.Fatal("0 行命中应显式报错（静默成功会让同批无限重放）")
	}
	if !strings.Contains(err.Error(), "命中 0/1 行") {
		t.Fatalf("错误信息应含「命中 0/1 行」语义, got %v", err)
	}
	// 护栏在 SQL 真实执行后判定：确实执行了 UPDATE 才谈得上命中。
	if exec.calls != 1 {
		t.Fatalf("护栏判定前应已执行 SQL, calls = %d want 1", exec.calls)
	}
}

// TestMarkUsageRecordsConsumedPartialRowsAffectedErrors 锁定精确命中护栏（部分
// 命中，复审 A1）：选行与标记同事务、行级清理只删双水位非空的行、分区 DROP
// 跳过含 NULL 水位行的分区——事务中途行不会消失，部分命中只可能是部分定位键
// 与库内行不匹配（漏标记 → 下轮重复聚合），必须显式报错。
func TestMarkUsageRecordsConsumedPartialRowsAffectedErrors(t *testing.T) {
	exec := &bug0386CapturingExecutor{affected: bug0386Affected(1)}
	keys := []UsageRecordKey{
		{CreatedAt: "2026-04-18T10:15:00Z", ID: "rec-1"},
		{CreatedAt: "2026-04-18T10:16:00Z", ID: "rec-2"},
		{CreatedAt: "2026-04-18T10:20:00.000Z", ID: "rec-3"},
	}
	err := MarkUsageRecordsConsumed(context.Background(), exec, UsageRecordConsumptionUsageStats, keys, "2026-04-18T11:00:00.000Z")
	if err == nil {
		t.Fatal("部分命中应显式报错（漏标记的行会被重复聚合）")
	}
	if !strings.Contains(err.Error(), "命中 1/3 行") {
		t.Fatalf("错误信息应含「命中 1/3 行」语义, got %v", err)
	}
	if exec.calls != 1 {
		t.Fatalf("护栏判定前应已执行 SQL, calls = %d want 1", exec.calls)
	}
}

// --- 行扫描保留库内原始 created_at（fake driver，无需真实 PG）---

// bug0386ScanRows 提供 nullableStringScanner 期望的 46 列行集。
type bug0386ScanRows struct {
	columns []string
	values  [][]driver.Value
	index   int
}

func (r *bug0386ScanRows) Columns() []string { return r.columns }
func (r *bug0386ScanRows) Close() error      { return nil }
func (r *bug0386ScanRows) Next(dest []driver.Value) error {
	if r.index >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.index])
	r.index++
	return nil
}

type bug0386ScanConn struct{ rows *bug0386ScanRows }

func (c bug0386ScanConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("bug0386 scan driver 不支持 prepare")
}
func (bug0386ScanConn) Close() error { return nil }
func (bug0386ScanConn) Begin() (driver.Tx, error) {
	return nil, errors.New("bug0386 scan driver 不支持事务")
}
func (c bug0386ScanConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return c.rows, nil
}

type bug0386ScanConnector struct{ rows *bug0386ScanRows }

func (c bug0386ScanConnector) Connect(context.Context) (driver.Conn, error) {
	return bug0386ScanConn{rows: c.rows}, nil
}
func (bug0386ScanConnector) Driver() driver.Driver { return bug0386ScanDriver{} }

type bug0386ScanDriver struct{}

func (bug0386ScanDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("bug0386 scan driver 要求 scripted connector")
}

// bug0386ScanRow 构造一行：id 在列 0、success 在列 13、created_at 在列 45
// （与 nullableStringScanner 的列序一致）；SystemAccountID/TraceID/
// TrafficSource 是非指针 string 列，须给非 NULL 值，其余列 NULL。
func bug0386ScanRow(id, createdAt string) []driver.Value {
	values := make([]driver.Value, 46)
	values[0] = id
	values[1] = "bob"
	values[2] = "tr-" + id
	values[3] = "gateway"
	values[13] = int64(1) // success：非空数值列
	values[45] = createdAt
	return values
}

// TestScanUsageStatsRecordRowsKeepsRawCreatedAtBeforeCanonicalization 锁定
// RawCreatedAt 契约：行扫描在规范化之前保留库内原始 created_at；库值形态与
// 规范化结果不同（秒精度 / 数值 offset）时两者必须各自保留。
func TestScanUsageStatsRecordRowsKeepsRawCreatedAtBeforeCanonicalization(t *testing.T) {
	rowsData := &bug0386ScanRows{
		columns: make([]string, 46),
		values: [][]driver.Value{
			bug0386ScanRow("rec-raw", "2026-04-18T18:15:00+08:00"),
			bug0386ScanRow("rec-canonical", "2026-04-18T10:20:00.000Z"),
		},
	}
	db := sql.OpenDB(bug0386ScanConnector{rows: rowsData})
	defer func() { _ = db.Close() }()
	rows, err := db.Query("SELECT bug0386 scripted rows")
	if err != nil {
		t.Fatal(err)
	}
	records, err := scanUsageStatsRecordRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("扫描行数 = %d want 2", len(records))
	}
	if records[0].ID != "rec-raw" || records[0].Success != 1 {
		t.Fatalf("首行基础字段异常: id=%q success=%v", records[0].ID, records[0].Success)
	}
	// 非规范化库值：RawCreatedAt 保留原始形态，CreatedAt 为规范化结果。
	if records[0].RawCreatedAt != "2026-04-18T18:15:00+08:00" {
		t.Fatalf("RawCreatedAt = %q want 库内原始值 2026-04-18T18:15:00+08:00", records[0].RawCreatedAt)
	}
	if records[0].CreatedAt != "2026-04-18T10:15:00.000Z" {
		t.Fatalf("CreatedAt = %q want 规范化值 2026-04-18T10:15:00.000Z", records[0].CreatedAt)
	}
	// 已是规范形态的库值：两者一致。
	if records[1].RawCreatedAt != "2026-04-18T10:20:00.000Z" || records[1].CreatedAt != "2026-04-18T10:20:00.000Z" {
		t.Fatalf("规范形态行 RawCreatedAt/CreatedAt = %q/%q want 一致", records[1].RawCreatedAt, records[1].CreatedAt)
	}
}
