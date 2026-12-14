package statsagg

// t353_source_watermark_sql_test.go 用脚本化驱动（参照 accounthealth
// w184Recorder 模式，不依赖真实 PostgreSQL）锁定 T353 源水位读取契约：
//
//   - SQL 形态：每张源表只发一条 `SELECT max(updated_at) ... WHERE
//     updated_at IS NOT NULL`（T353 之前是整列拉取全部非空行到 Go 逐行求
//     最大，代价与表行数成正比，生产慢日志 480 次、均值 703ms）。
//   - 水位取值语义不变：返回候选仍经 CanonicalizeRFC3339Instant +
//     RFC3339Milliseconds 校验，跨表按毫秒取最大并输出 toISOString 规范
//     形；全空 / 全 NULL 回落 EmptySourceWatermark；非法候选报与改前一致
//     的错误。
//
// 脚本按源表名给出该表 max(updated_at) 的返回候选；未登记的源表按 PG
// 聚合语义默认返回一行 NULL（空表 / 全 NULL 的 max 结果）。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"
)

// t353SourceTables 是 StageUsageOverviewWindows 的五张源表（水位读取覆盖
// 面最大的一条 stage；排行 stage 只读其中一张，同一契约）。
var t353SourceTables = []string{"usage_error_daily", "usage_model_daily", "usage_stats_daily", "usage_stats_hourly", "usage_stats_totals"}

type t353ScriptedConn struct {
	script map[string][]driver.Value
	seen   []string
}

// candidates 返回该表脚本化的 max 候选；未登记的表按 PG 聚合语义返回一行
// NULL（max 空集 = NULL）。
func (c *t353ScriptedConn) candidates(table string) []driver.Value {
	if values, ok := c.script[table]; ok {
		return values
	}
	return []driver.Value{nil}
}

func (c *t353ScriptedConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.seen = append(c.seen, query)
	values := c.candidates(t353QuerySourceTable(query))
	return &t353ScriptedRows{values: values}, nil
}

func (c *t353ScriptedConn) Prepare(query string) (driver.Stmt, error) {
	return &t353ScriptedStmt{conn: c, query: query}, nil
}

func (c *t353ScriptedConn) Close() error              { return nil }
func (c *t353ScriptedConn) Begin() (driver.Tx, error) { return t353NopTx{}, nil }

type t353ScriptedStmt struct {
	conn  *t353ScriptedConn
	query string
}

func (s *t353ScriptedStmt) Close() error  { return nil }
func (s *t353ScriptedStmt) NumInput() int { return -1 }

func (s *t353ScriptedStmt) Query([]driver.Value) (driver.Rows, error) {
	return s.conn.QueryContext(context.Background(), s.query, nil)
}

func (s *t353ScriptedStmt) Exec([]driver.Value) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

type t353NopTx struct{}

func (t353NopTx) Commit() error   { return nil }
func (t353NopTx) Rollback() error { return nil }

type t353ScriptedRows struct {
	values []driver.Value
	index  int
}

func (r *t353ScriptedRows) Columns() []string { return []string{"max"} }
func (r *t353ScriptedRows) Close() error      { return nil }

func (r *t353ScriptedRows) Next(dest []driver.Value) error {
	if r.index >= len(r.values) {
		return io.EOF
	}
	dest[0] = r.values[r.index]
	r.index++
	return nil
}

type t353ScriptedConnector struct{ conn *t353ScriptedConn }

func (c t353ScriptedConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c t353ScriptedConnector) Driver() driver.Driver                        { return t353ScriptedDriver{} }

type t353ScriptedDriver struct{}

func (t353ScriptedDriver) Open(string) (driver.Conn, error) { return nil, driver.ErrSkip }

// t353QuerySourceTable 从水位查询里反解目标源表名（无法识别返回空串）。
func t353QuerySourceTable(query string) string {
	for _, table := range t353SourceTables {
		if strings.Contains(query, "juhe_stats."+table+" ") {
			return table
		}
	}
	return ""
}

// t353SourceWatermark 以脚本驱动跑一次 sourceState，返回发出的查询列表、
// 水位与错误。
func t353SourceWatermark(t *testing.T, script map[string][]driver.Value) ([]string, string, error) {
	t.Helper()
	conn := &t353ScriptedConn{script: script}
	db := sql.OpenDB(t353ScriptedConnector{conn: conn})
	t.Cleanup(func() { _ = db.Close() })
	refresher := &WindowRefresher{DB: db, Dialect: Dialect{}}
	state, err := refresher.sourceState(context.Background(), []WindowStageName{StageUsageOverviewWindows})
	if err != nil {
		return conn.seen, "", err
	}
	return conn.seen, state.sourceWatermark, nil
}

// TestT353SourceWatermarkQueriesAggregateMax 锁定 SQL 形态：每张源表一条
// max 聚合查询且保留 IS NOT NULL 语义，不再整列拉取。
func TestT353SourceWatermarkQueriesAggregateMax(t *testing.T) {
	seen, _, err := t353SourceWatermark(t, map[string][]driver.Value{})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != len(t353SourceTables) {
		t.Fatalf("源表 %d 张应恰好 %d 条水位查询, got %d: %v", len(t353SourceTables), len(t353SourceTables), len(seen), seen)
	}
	for _, query := range seen {
		if !strings.Contains(query, "max(updated_at)") {
			t.Fatalf("水位查询应在 SQL 侧聚合 max(updated_at)，不得整列拉取后 Go 逐行求最大: %s", query)
		}
		if strings.Contains(query, "SELECT updated_at FROM") {
			t.Fatalf("水位查询不得整列拉取 updated_at: %s", query)
		}
		if !strings.Contains(query, "WHERE updated_at IS NOT NULL") {
			t.Fatalf("水位查询应保留 updated_at IS NOT NULL 语义: %s", query)
		}
	}
}

// TestT353SourceWatermarkMillisecondMaxAcrossTables 锁定跨表取值语义：候选
// 规范化后按毫秒比较（不是对原始串做字典序），输出 toISOString 规范形。
func TestT353SourceWatermarkMillisecondMaxAcrossTables(t *testing.T) {
	_, watermark, err := t353SourceWatermark(t, map[string][]driver.Value{
		// daily 09:00Z 字典序小于 hourly 候选，但毫秒更大（hourly
		// 11:00+03:00 实为 08:00Z）；字典序比较会误选 hourly 候选。
		"usage_stats_daily":  {"2026-04-18T09:00:00.000Z"},
		"usage_stats_hourly": {"2026-04-18T11:00:00+03:00"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if watermark != "2026-04-18T09:00:00.000Z" {
		t.Fatalf("水位应取毫秒最大的候选并输出规范形, got %q want 2026-04-18T09:00:00.000Z", watermark)
	}
}

// TestT353SourceWatermarkEmptyAndNullFallsBack 锁定空集语义：max 返回
// NULL（空表 / 全 NULL）时回落 EmptySourceWatermark。
func TestT353SourceWatermarkEmptyAndNullFallsBack(t *testing.T) {
	_, watermark, err := t353SourceWatermark(t, map[string][]driver.Value{
		"usage_stats_daily": {nil}, // 全 NULL 的 max 结果
	})
	if err != nil {
		t.Fatal(err)
	}
	if watermark != EmptySourceWatermark {
		t.Fatalf("无候选时水位应回落 EmptySourceWatermark, got %q", watermark)
	}
}

// TestT353SourceWatermarkRejectsInvalidCandidate 锁定校验语义：非法候选
// 仍在 Go 侧拦截，错误消息与改前逐行校验一致。
func TestT353SourceWatermarkRejectsInvalidCandidate(t *testing.T) {
	_, _, err := t353SourceWatermark(t, map[string][]driver.Value{
		"usage_stats_daily": {"garbage"},
	})
	if err == nil {
		t.Fatalf("非法 updated_at 候选应报错")
	}
	want := "用量排行快照 usage_stats_daily.updated_at必须是带 Z 或数值 offset 的 RFC3339 时间"
	if err.Error() != want {
		t.Fatalf("got %q want %q", err.Error(), want)
	}
}
