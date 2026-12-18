package proxyprofiles

// P0 修复回归 + 2026-12-18 关系反转：Delete 的使用守卫与 DELETE 必须在同
// 一事务内（Node 归档 deleteProxyForManagementAsync：SQLite BEGIN IMMEDIATE
// / PG 事务内 SELECT ... FOR UPDATE）。原实现是两条自动提交语句，竞态窗口
// 内池成员写入/其他操作可改变引用后删除成功。直连账户引用保护分支已随
// accounts.proxy_profile_id 删除（D1/§4.5）；保留池成员引用 409 守卫。

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestProxyDeletePoolMemberLeavesProfileUntouched(t *testing.T) {
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, proxySchema)
		return err
	})
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	store, err := NewStore(Deps{DB: db, Secret: "test-secret", Now: func() time.Time { return now },
		NewID: func(prefix string) string { return prefix + "_p0" }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.proxy_profiles (id, system_account_id, name, type, host, port, enabled, created_at, updated_at)
		VALUES ('p-1', 'sa-1', '代理-p-1', 'http', 'h', 8080, true, '2026-09-01', '2026-09-01'),
		       ('p-2', 'sa-1', '代理-p-2', 'http', 'h', 8080, true, '2026-09-01', '2026-09-01')`); err != nil {
		t.Fatalf("seed profiles: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.proxy_pools (id, system_account_id, name, strategy, enabled, created_at, updated_at)
		VALUES ('pool-1', 'sa-1', '池', 'round_robin', true, '2026-09-01', '2026-09-01')`); err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_business.proxy_pool_members (pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ('pool-1', 'p-1', 0, 1, true, '2026-09-01', '2026-09-01')`); err != nil {
		t.Fatalf("seed member: %v", err)
	}
	_, err = store.Delete(context.Background(), "p-1")
	var referenced *PoolMemberReferenceError
	if err == nil || !asPoolReferenceError(err, &referenced) {
		t.Fatalf("pool member reference not detected: %v", err)
	}
	// 守卫拒绝时不得删除任何东西。
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM juhe_business.proxy_profiles WHERE id = 'p-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("profile rows=%d, guard rejection must keep the profile", count)
	}
	// 无成员引用的代理可正常删除。
	name, err := store.Delete(context.Background(), "p-2")
	if err != nil || name != "代理-p-2" {
		t.Fatalf("delete unreferenced wrong: %q %v", name, err)
	}
}

func TestProxyDeleteLoadsProfileWithRowLock(t *testing.T) {
	// 删除临界区的 profile 读取必须带 FOR UPDATE（Node client.transaction
	// 的行锁语义；PG 单形态唯一行锁后缀）。
	store, err := NewStore(Deps{DB: &sql.DB{}, Secret: "s", Now: time.Now, NewID: func(string) string { return "x" }})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.rowLockClause(); got != " FOR UPDATE" {
		t.Fatalf("lock clause=%q", got)
	}
}
