package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// 复用现有查询驱动，额外检查续租 SQL 及绑定值，并把写入的时刻交给下一次领取。
type retryRenewalConn struct {
	w2cMockConn
	t            *testing.T
	row          []driver.Value
	failures     int
	lose         bool
	renewals     int
	consumeDelay time.Duration
}

func (c *retryRenewalConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *retryRenewalConn) Driver() driver.Driver                        { return w2cMockDriver{} }

func (c *retryRenewalConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case strings.Contains(query, "SET next_retry_at_ms = $1, lease_id = $2"):
		c.row[10], c.row[11], c.row[12] = args[0].Value, args[1].Value, args[2].Value
	case strings.Contains(query, "SET next_retry_at_ms = $1, lease_until_ms = $2"):
		c.row[10], c.row[12] = args[0].Value, args[1].Value
		time.Sleep(c.consumeDelay)
	default:
		c.renewals++
		for _, clause := range []string{
			"SET lease_until_ms = $1, updated_at = $2", "account_id = $3", "enabled = 1",
			"lock_state = 'ENGAGED'", "generation = $4", "incident_id = $5", "lease_id = $6",
			"lease_until_ms > $7", "deadline_at = $8",
		} {
			if !strings.Contains(query, clause) {
				c.t.Errorf("续租缺少条件 %q，SQL %s", clause, query)
			}
		}
		now := time.Now()
		deadline, _ := time.Parse(time.RFC3339Nano, c.row[7].(string))
		wantUntil := min(now.Add(300*time.Second).UnixMilli(), deadline.UnixMilli())
		want := []any{wantUntil, isoMillisOf(now), "w2a-acc", int64(7), "incident", "w2a-token", now.UnixMilli(), c.row[7]}
		if _, ok := ctx.Deadline(); !ok || len(args) != len(want) {
			c.t.Errorf("续租缺少短超时或参数错误 %v", args)
			return driver.RowsAffected(0), nil
		}
		for i, value := range want {
			if args[i].Value != value {
				c.t.Errorf("续租参数 %d = %v，期望 %v", i, args[i].Value, value)
			}
		}
		if c.failures > 0 {
			c.failures--
			return nil, errors.New("模拟续租临时失败")
		}
		if c.lose || c.row[12].(int64) <= now.UnixMilli() {
			return driver.RowsAffected(0), nil
		}
		c.row[12] = args[0].Value
	}
	return driver.RowsAffected(1), nil
}

func TestNonStreamLockLeaseRenewal(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		duration              int
		failures              int
		lose, cancel          bool
		wantCalls, wantUntil  int
		consumeDelay, checkAt time.Duration
	}{
		{name: "长请求第三百零一秒仍独占", duration: 900, wantCalls: 3, wantUntil: 600},
		{name: "消费写入延迟不抵扣保护时间", duration: 301, consumeDelay: 1500 * time.Millisecond, checkAt: 300500 * time.Millisecond, wantCalls: 1, wantUntil: 301},
		{name: "默认死期不启动", duration: 300, wantUntil: 300},
		{name: "最后一次续租不超过死期", duration: 350, wantCalls: 1, wantUntil: 350},
		{name: "短暂故障下周期重试", duration: 900, failures: 1, wantCalls: 3, wantUntil: 600},
		{name: "连续故障到期不复活", duration: 900, failures: 2, wantCalls: 2, wantUntil: 300},
		{name: "失主停止", duration: 900, lose: true, wantCalls: 1, wantUntil: 300},
		{name: "取消停止", duration: 900, cancel: true, wantUntil: 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				row := w2aLockRow("ENGAGED", isoMillisOf(now.Add(time.Duration(tc.duration)*time.Second)), "incident", 7)
				row[10] = now.UnixMilli()
				conn := &retryRenewalConn{t: t, row: row, failures: tc.failures, lose: tc.lose, consumeDelay: tc.consumeDelay}
				conn.steps = []w2cMockStep{{include: "FROM juhe_business.account_lock_states",
					columns: strings.Split(chainAccountLockRowColumns, ","), values: [][]driver.Value{row}}}
				db := sql.OpenDB(conn)
				defer db.Close()
				locks := w2aLocksPort(db)
				locks.now = time.Now
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				lease, err := locks.AcquireRetryLeaseAsync(ctx, "w2a-acc", 0)
				if err != nil || !lease.Allowed || lease.WaitMs != 0 || lease.LeaseID == "" {
					t.Fatalf("立即领取重试租约失败 %+v，%v", lease, err)
				}
				if ok, err := locks.ConsumeRetryLeaseAsync(ctx, "w2a-acc", lease.LeaseID); err != nil || !ok {
					t.Fatalf("消费预约失败 %v", err)
				}
				if tc.duration <= 300 {
					if lease.StartRenewal != nil {
						t.Fatal("默认死亡窗口不应安装续租")
					}
					return
				}
				if lease.StartRenewal == nil {
					t.Fatal("缺少长请求续租能力")
				}
				stop := lease.StartRenewal(ctx)
				defer stop()
				if tc.cancel {
					cancel()
				}
				checkAt := tc.checkAt
				if checkAt == 0 {
					checkAt = 301 * time.Second
				}
				<-time.After(time.Until(now.Add(checkAt)))
				synctest.Wait()
				if conn.renewals != tc.wantCalls || row[12] != now.Add(time.Duration(tc.wantUntil)*time.Second).UnixMilli() {
					t.Fatalf("续租次数 %d，租约到期 %v，期望 %d 次并到第 %d 秒", conn.renewals, row[12], tc.wantCalls, tc.wantUntil)
				}
				if remaining := time.Duration(tc.wantUntil)*time.Second - checkAt; remaining > 0 {
					next, err := locks.AcquireRetryLeaseAsync(ctx, "w2a-acc", 0)
					if err != nil || next.Allowed || next.WaitMs != remaining.Milliseconds() {
						t.Fatalf("原派发未完成时不可重领 %+v，%v", next, err)
					}
				}
				stop()
				<-time.After(400 * time.Second)
				synctest.Wait()
				if conn.renewals != tc.wantCalls {
					t.Fatalf("释放后仍在续租 %d", conn.renewals)
				}
			})
		})
	}
}
