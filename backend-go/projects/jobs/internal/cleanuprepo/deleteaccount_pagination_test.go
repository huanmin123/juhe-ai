package cleanuprepo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// 在录制驱动上仅让特定账户的分组解绑失败；其余 SQL 与事务仍走普通录制器。
type t344FailConnector struct {
	rec         *pgRecorder
	cancel      context.CancelFunc
	cancelAfter int
	failures    int
}

func (c *t344FailConnector) Connect(context.Context) (driver.Conn, error) {
	return &t344FailConn{recorderConn: &recorderConn{rec: c.rec}, owner: c}, nil
}
func (c *t344FailConnector) Driver() driver.Driver { return recorderDriver{rec: c.rec} }

type t344FailConn struct {
	*recorderConn
	owner *t344FailConnector
}

func (c *t344FailConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "DELETE FROM juhe_business.group_accounts") && len(args) == 1 && strings.HasPrefix(fmt.Sprint(args[0].Value), "fail-") {
		c.rec.capture(query, args)
		c.owner.failures++
		if c.owner.cancel != nil && c.owner.failures == c.owner.cancelAfter {
			c.owner.cancel()
		}
		return nil, errors.New("t344 group failure")
	}
	return c.recorderConn.ExecContext(ctx, query, args)
}

func t344CandidateRows(prefix string, n int) [][]driver.Value {
	rows := make([][]driver.Value, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, []driver.Value{fmt.Sprintf("%s%02d", prefix, i), "2026-01-01", "2026-02-01"})
	}
	return rows
}

func t344ScriptPage(rec *pgRecorder, rows [][]driver.Value) {
	rec.script("ORDER BY deleted_at ASC, updated_at ASC, id ASC", []string{"id", "deleted_at", "updated_at"}, rows)
}

func t344ScriptLocks(rec *pgRecorder, rows [][]driver.Value, missing bool) {
	for _, row := range rows {
		var lockRows [][]driver.Value
		if !missing {
			lockRows = [][]driver.Value{{row[0]}}
		}
		rec.script("FOR UPDATE", []string{"id"}, lockRows)
	}
}

func t344PageStatements(rec *pgRecorder) []recordedStatement {
	var found []recordedStatement
	for _, statement := range rec.all() {
		if strings.Contains(statement.query, "ORDER BY deleted_at ASC, updated_at ASC, id ASC") {
			found = append(found, statement)
		}
	}
	return found
}

func TestT344PaginationEmptyPartialAndFull(t *testing.T) {
	for _, size := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("size-%d", size), func(t *testing.T) {
			rec := newPGRecorder()
			rows := t344CandidateRows("account-", size)
			t344ScriptPage(rec, rows)
			t344ScriptLocks(rec, rows, false)
			store := &DeletedAccountStore{Business: openRecorderPG(rec), Now: kitNow}
			summary, err := store.CleanupExpired(context.Background())
			if err != nil || summary.Attempted != int64(size) || summary.Completed != int64(size) || summary.Failed != 0 {
				t.Fatalf("摘要 = %+v err=%v", summary, err)
			}
			if pages := t344PageStatements(rec); len(pages) != 1 {
				t.Fatalf("正常首页不得额外取页：%d", len(pages))
			}
		})
	}
}

func TestT344PaginationFailuresAndConcurrentSkip(t *testing.T) {
	for _, mode := range []string{"failure", "concurrent-skip"} {
		t.Run(mode, func(t *testing.T) {
			rec := newPGRecorder()
			first := t344CandidateRows("fail-", 20)
			// 模拟已尝试账户并发改动排序列后再次出现；本轮不得重试。
			second := [][]driver.Value{{"fail-00", "2026-01-01", "2026-03-01"}, {"success", "2026-01-02", "2026-02-01"}}
			t344ScriptPage(rec, first)
			t344ScriptPage(rec, second)
			t344ScriptLocks(rec, first, mode == "concurrent-skip")
			rec.script("FOR UPDATE", []string{"id"}, [][]driver.Value{{"success"}})
			connector := &t344FailConnector{rec: rec}
			db := sql.OpenDB(connector)
			defer db.Close()
			store := &DeletedAccountStore{Business: &DB{DB: db}, Now: kitNow}
			summary, err := store.CleanupExpired(context.Background())
			wantFailed := int64(20)
			if mode == "concurrent-skip" {
				wantFailed = 0
			}
			if err != nil || summary.Attempted != 21 || summary.Failed != wantFailed || summary.Completed != 1 || summary.RedactedAccounts != 1 {
				t.Fatalf("摘要 = %+v err=%v", summary, err)
			}
			pages := t344PageStatements(rec)
			if len(pages) != 2 || !strings.Contains(pages[1].query, "(deleted_at, updated_at, id) > ($2, $3, $4)") || strings.Contains(pages[1].query, "OFFSET") {
				t.Fatalf("续页查询不符：%+v", pages)
			}
			if got := pages[1].args; len(got) != 5 || got[1] != "2026-01-01" || got[2] != "2026-02-01" || got[3] != "fail-19" || got[4] != int64(20) {
				t.Fatalf("续页游标或上限不符：%v", got)
			}
		})
	}
}

func TestT344PaginationHonorsCancellation(t *testing.T) {
	rec := newPGRecorder()
	rows := t344CandidateRows("fail-", 20)
	t344ScriptPage(rec, rows)
	t344ScriptLocks(rec, rows, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	connector := &t344FailConnector{rec: rec, cancel: cancel, cancelAfter: 1}
	db := sql.OpenDB(connector)
	defer db.Close()
	store := &DeletedAccountStore{Business: &DB{DB: db}, Now: kitNow}
	_, err := store.CleanupExpired(ctx)
	if !errors.Is(err, context.Canceled) || connector.failures != 1 || len(t344PageStatements(rec)) != 1 {
		t.Fatalf("取消后应立即停止：err=%v failures=%d pages=%d", err, connector.failures, len(t344PageStatements(rec)))
	}
}
