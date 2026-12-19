package main

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/opsjobs"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
	"github.com/huanminabc/juhe-ai/backend-go-platform/advisorylock"
	"github.com/jackc/pgx/v5/pgconn"
)

// 用同一个隔离 PG 夹具驱动三处真实 CAS。仅复现生产语句级触发器的取锁和
// 标脏副作用，便于在有行变更时观察锁序，在围栏失效时核对没有重复标脏。
func TestBalanceDueLockOrder(t *testing.T) {
	runtime, db, _ := wgNewBalanceRuntime(t, "", false)
	store, err := accountbalance.NewBusinessDueStore(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	due := map[string]string{}
	for _, id := range []string{"periodic", "commit", "enable"} {
		due[id] = wgSeedDueAccount(t, db, id, "https://example.invalid", -time.Minute)
	}
	if _, err := db.Exec(`
UPDATE juhe_business.accounts SET balance_query_enabled = 1 WHERE id = 'periodic';
CREATE TABLE juhe_business.due_dirty (id text NOT NULL);
CREATE FUNCTION juhe_business.mark_due_dirty() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(7001001);
  INSERT INTO juhe_business.due_dirty SELECT id FROM changed;
  RETURN NULL;
END $$;
CREATE TRIGGER mark_due_dirty AFTER UPDATE ON juhe_business.accounts
REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION juhe_business.mark_due_dirty()`); err != nil {
		t.Fatal(err)
	}
	next := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Millisecond)
	for _, id := range []string{"periodic", "commit", "enable"} {
		t.Run(id, func(t *testing.T) {
			expected := due[id]
			instant, err := time.Parse(time.RFC3339Nano, expected)
			if err != nil {
				t.Fatal(err)
			}
			write := func(ctx context.Context) (bool, error) {
				switch id {
				case "periodic":
					return store.AdvancePeriodicDue(ctx, id, 1, &instant, &next)
				case "commit":
					return runtime.CommitDetectionDue(ctx, opsjobs.BalanceCommitDueInput{
						AccountID: id, ExpectedConfigRevision: 1, ExpectedNextRefreshAt: &expected,
					})
				default:
					return runtime.EnableDetectedQuery(ctx, opsjobs.BalanceEnableInput{
						AccountID: id, ExpectedConfigRevision: 1, ExpectedNextRefreshAt: &expected,
						Config:        opsjobs.BalanceQueryConfig{Adapter: "builtin", IntervalMinutes: 5},
						NextRefreshAt: next.Format(time.RFC3339Nano),
					})
				}
			}
			check := func(wantDue string, wantDirty int) {
				t.Helper()
				var gotDue string
				var dirty int
				if err := db.QueryRow(`SELECT COALESCE(balance_query_next_refresh_at, ''),
  (SELECT count(*) FROM juhe_business.due_dirty WHERE id = a.id)
FROM juhe_business.accounts a WHERE id = ?`, id).Scan(&gotDue, &dirty); err != nil {
					t.Fatal(err)
				}
				if gotDue != wantDue || dirty != wantDirty {
					t.Fatalf("due=%q dirty=%d, want %q/%d", gotDue, dirty, wantDue, wantDirty)
				}
			}
			checkBalanceDueTimeout(t, db, id, write)
			check(expected, 0)
			if id == "periodic" {
				// 事务局部等待上限也必须覆盖拿到 7001001 之后的账户行锁。
				checkBalanceDueRowTimeout(t, db, id, write)
				check(expected, 0)
			}
			ctx := context.Background()
			if changed, err := write(ctx); err != nil || !changed {
				t.Fatalf("retry changed=%v err=%v", changed, err)
			}
			want := next.Format(time.RFC3339Nano)
			if id == "commit" {
				want = ""
			}
			check(want, 1)
			if changed, err := write(ctx); err != nil || changed {
				t.Fatalf("stale CAS changed=%v err=%v", changed, err)
			}
			check(want, 1)
		})
	}
}

func checkBalanceDueTimeout(t *testing.T, db *sql.DB, id string, write func(context.Context) (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if err := advisorylock.LockAccountListDirty(ctx, holder); err != nil {
		t.Fatal(err)
	}
	type result struct {
		changed bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		changed, err := write(ctx)
		done <- result{changed, err}
	}()
	// 确认 CAS 已被本事务的 advisory 锁阻塞，再探测行锁，避免靠 sleep 猜时序。
	for {
		var waiting bool
		if err := holder.QueryRowContext(ctx, `SELECT EXISTS (
  SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
  AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("no advisory lock wait: %+v", got)
		case <-time.After(10 * time.Millisecond):
		}
	}
	var locked string
	if err := holder.QueryRowContext(ctx, `SELECT id FROM juhe_business.accounts WHERE id = ? FOR UPDATE NOWAIT`, id).Scan(&locked); err != nil {
		t.Errorf("CAS already holds account row while waiting for 7001001: %v", err)
	}
	got := <-done
	requireBalanceDueTimeout(t, got.changed, got.err)
}

func checkBalanceDueRowTimeout(t *testing.T, db *sql.DB, id string, write func(context.Context) (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	var locked string
	if err := holder.QueryRowContext(ctx, `SELECT id FROM juhe_business.accounts WHERE id = ? FOR UPDATE`, id).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	changed, err := write(ctx)
	requireBalanceDueTimeout(t, changed, err)
}

func requireBalanceDueTimeout(t *testing.T, changed bool, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if changed || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("lock timeout must return false and 55P03: changed=%v err=%v", changed, err)
	}
}
