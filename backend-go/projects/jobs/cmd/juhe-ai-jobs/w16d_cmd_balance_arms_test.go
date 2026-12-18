// 波次 w16d：批次三。worker_balance_detect.go 的运行时方法臂（凭据解密、
// 候选扫描、意图提交、快照替换、租约、内建查询）与组合根装配失败臂
// （buildWorkerAssembly / wireFamilies 错误传播、openSQLite/家族打开失败）。
// 全部进程内 SQLite fixture，不依赖 PG。数据一律 w16d- 前缀。
package main

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/opsjobs"
	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/taskruns"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
)

// w16dBalanceFixture 是余额探测运行时的完整 PG fixture：独立 PG 测试库，
// juhe_business.accounts 具备 balance 契约列与 proxy_profiles，
// juhe_stats.account_usage_snapshots（withSnapshots=false 时省略以触发
// fail closed 臂）。原 SQLite 双文件夹具随 sqlite 形态退役删除。
type w16dBalanceFixture struct {
	business *sql.DB
	stats    *sql.DB
	runtime  *balanceDetectRuntime
}

func w16dNewBalanceFixture(t *testing.T, withSnapshots bool) *w16dBalanceFixture {
	t.Helper()
	db, _ := wgOpenPGDialectDB(t, func(ctx context.Context, db *sql.DB) error {
		if err := balanceFixtureSchema(ctx, db, db); err != nil {
			return err
		}
		// name 列（insertDueAccount 使用）。
		_, err := db.Exec(`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS name TEXT NOT NULL DEFAULT ''`)
		return err
	})
	stats := db
	if !withSnapshots {
		if _, err := db.Exec(`DROP TABLE IF EXISTS juhe_stats.account_usage_snapshots`); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &balanceDetectRuntime{
		business: &businessDB{db: db},
		statsDB:  stats,
		secret:   "0123456789abcdef0123456789abcdef",
		nowFunc: func() time.Time {
			return time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
		},
	}
	return &w16dBalanceFixture{business: db, stats: stats, runtime: runtime}
}

// w16dInsertDueAccount 写入一条符合 first-detect 资格谓词的候选账户。
func (f *w16dBalanceFixture) insertDueAccount(t *testing.T, id string, dispatch any, due any, credentials string) {
	t.Helper()
	if _, err := f.business.Exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, name, account_type, status, schedulable, credentials_encrypted,
		 config_revision, dispatch_revision, deleted_at, balance_query_enabled,
		 balance_query_config_json, balance_query_next_refresh_at)
		VALUES (?, 'sys-w16d', ?, 'api_key', 'active', 1, ?, 1, ?, NULL, 0, '{}', ?)`,
		id, id, credentials, dispatch, due); err != nil {
		t.Fatal(err)
	}
}

func TestW16DBalanceDecryptCredentialsArms(t *testing.T) {
	fixture := w16dNewBalanceFixture(t, true)
	// 明文 JSON 单 api_key → 通过。
	plaintext := `{"api_key":"sk-w16d","base_url":"http://127.0.0.1:1"}`
	if credentials, ok := fixture.runtime.decryptCredentials(plaintext); !ok || credentials["api_key"] != "sk-w16d" || credentials["base_url"] != "http://127.0.0.1:1" {
		t.Fatalf("明文 JSON 必须通过: %v %v", credentials, ok)
	}
	// 非明文且解密失败 → false（既有分支）。
	if _, ok := fixture.runtime.decryptCredentials("w16d-not-an-envelope"); ok {
		t.Fatal("垃圾封套必须拒绝")
	}
	// 封套合法但明文非 JSON → 197-199。
	sealed, err := accountbalance.EncryptV1Envelope(fixture.runtime.secret, []byte("w16d-not-json-plain"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fixture.runtime.decryptCredentials(sealed); ok {
		t.Fatal("解密后非 JSON 必须拒绝")
	}
	// 封套合法、明文 JSON 但无 API Key → 200-202。
	sealedNoKey, err := accountbalance.EncryptV1Envelope(fixture.runtime.secret, []byte(`{"base_url":"http://x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fixture.runtime.decryptCredentials(sealedNoKey); ok {
		t.Fatal("无 API Key 凭据必须拒绝")
	}
	// 明文 JSON 无 API Key → false（既有分支）。
	if _, ok := fixture.runtime.decryptCredentials(`{"base_url":"http://x"}`); ok {
		t.Fatal("明文无 Key 必须拒绝")
	}
}

func TestW16DBalanceReplaceSnapshotArms(t *testing.T) {
	fixture := w16dNewBalanceFixture(t, false) // stats 无快照表 → exec 错误臂
	ctx := context.Background()
	now := fixture.runtime.nowFunc()
	due := now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	fixture.insertDueAccount(t, "w16d-snap", int64(2), due, `{"api_key":"sk-ok","base_url":"http://127.0.0.1:1"}`)
	// 候选未启用查询（balance_query_enabled=0）→ 查无行 → false。
	committed, err := fixture.runtime.ReplaceSnapshotIfCurrent(ctx, opsjobs.BalanceSnapshotInput{
		AccountID: "w16d-snap", SystemAccountID: "sys-w16d",
		ExpectedConfig: opsjobs.BalanceQueryConfig{Adapter: "builtin"}, ExpectedConfigRevision: 1,
		Snapshot: opsjobs.BalanceSnapshotWrite{Status: opsjobs.BalanceSnapshotStatus("fresh")},
	})
	if err != nil || committed {
		t.Fatalf("未启用账户必须 false: %v %v", committed, err)
	}
	// 启用查询并写入等价配置 → 配置一致 → stats 缺表 → 写入失败错误臂。
	next := now.Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := fixture.business.Exec(`UPDATE juhe_business.accounts SET balance_query_enabled = 1,
		balance_query_config_json = '{"adapter":"builtin","intervalMinutes":5}',
		balance_query_next_refresh_at = ? WHERE id = 'w16d-snap'`, next); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.runtime.ReplaceSnapshotIfCurrent(ctx, opsjobs.BalanceSnapshotInput{
		AccountID: "w16d-snap", SystemAccountID: "sys-w16d",
		ExpectedConfig:         opsjobs.BalanceQueryConfig{Adapter: "builtin", IntervalMinutes: 5},
		ExpectedConfigRevision: 1, NextRefreshAfter: next,
		Snapshot: opsjobs.BalanceSnapshotWrite{Status: opsjobs.BalanceSnapshotStatus("fresh"), ConfigRevision: 1},
	}); err == nil {
		t.Fatal("stats 缺快照表必须报错")
	}
}

func w16dOpenTaskRunsStore(t *testing.T) *taskruns.Store {
	t.Helper()
	_, dsn := wgOpenPGDialectDB(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.Exec("CREATE SCHEMA IF NOT EXISTS juhe_stats")
		return err
	})
	store, err := taskruns.OpenStore(taskruns.StoreConfig{
		Mode:        taskruns.ModePostgres,
		PostgresURL: dsn,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestW16DBalanceQueryBuiltinArms(t *testing.T) {
	fixture := w16dNewBalanceFixture(t, true)
	ctx := context.Background()
	due := fixture.runtime.nowFunc().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	// 候选凭据无 base_url → buildQueryInput 错误。
	fixture.insertDueAccount(t, "w16d-nobase", int64(2), due, `{"api_key":"sk-ok"}`)
	selected, err := fixture.runtime.ListDueCandidates(ctx, 5)
	if err != nil || len(selected) != 1 {
		t.Fatalf("候选准备: %v %v", selected, err)
	}
	if _, err := fixture.runtime.QueryBuiltin(ctx, selected[0], opsjobs.BalanceQueryConfig{Adapter: "builtin"}); err == nil {
		t.Fatal("缺 base_url 必须报错")
	}
	// 池绑定候选代理目标不可用（成员档案非法类型）：候选保留池绑定，
	// buildQueryInput 明确失败，不直连。
	if _, err := fixture.business.Exec(`DELETE FROM juhe_business.accounts WHERE id = 'w16d-nobase'`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.business.Exec(`INSERT INTO juhe_business.proxy_profiles (id, type, host, port, enabled) VALUES ('w16d-pool-member', 'ftp', '127.0.0.1', 1080, TRUE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.business.Exec(`INSERT INTO juhe_business.proxy_pools (id, name, strategy, enabled) VALUES ('w16d-pool', 'w16d-pool', 'round_robin', TRUE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.business.Exec(`INSERT INTO juhe_business.proxy_pool_members (pool_id, proxy_profile_id, priority, weight, enabled) VALUES ('w16d-pool', 'w16d-pool-member', 0, 1, TRUE)`); err != nil {
		t.Fatal(err)
	}
	fixture.insertDueAccount(t, "w16d-proxy-bad", int64(3), due, `{"api_key":"sk-ok","base_url":"http://127.0.0.1:1"}`)
	if _, err := fixture.business.Exec(`INSERT INTO juhe_business.account_proxy_leases (account_id, pool_id, proxy_profile_id, generation, assignment_reason) VALUES ('w16d-proxy-bad', 'w16d-pool', 'w16d-pool-member', 1, 'initial')`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.business.Exec(`UPDATE juhe_business.accounts SET proxy_pool_id = 'w16d-pool' WHERE id = 'w16d-proxy-bad'`); err != nil {
		t.Fatal(err)
	}
	selected, err = fixture.runtime.ListDueCandidates(ctx, 5)
	if err != nil || len(selected) != 1 {
		t.Fatalf("池绑定候选准备: %v %v", selected, err)
	}
	if _, err := fixture.runtime.QueryBuiltin(ctx, selected[0], opsjobs.BalanceQueryConfig{Adapter: "builtin"}); err == nil {
		t.Fatal("池成员非法代理类型必须报错")
	}
	// 上游不可达 → ExecuteBalanceQuery 错误（630-632）。先清掉上一候选避免混入。
	if _, err := fixture.business.Exec(`DELETE FROM juhe_business.accounts WHERE id = 'w16d-proxy-bad'`); err != nil {
		t.Fatal(err)
	}
	fixture.insertDueAccount(t, "w16d-unreachable", int64(4), due, `{"api_key":"sk-ok","base_url":"http://127.0.0.1:1"}`)
	selected, err = fixture.runtime.ListDueCandidates(ctx, 5)
	if err != nil || len(selected) != 1 {
		t.Fatalf("不可达候选准备: %v %v", selected, err)
	}
	if _, err := fixture.runtime.QueryBuiltin(ctx, selected[0], opsjobs.BalanceQueryConfig{Adapter: "builtin"}); err == nil {
		t.Fatal("上游不可达必须报错")
	}
	// proxyEnvelope 直测：非法类型 / 非法地址 / 密码解密失败。
	if _, err := fixture.runtime.proxyEnvelope("p", "ftp", "127.0.0.1", 1080, "", ""); err == nil {
		t.Fatal("非法代理类型必须报错")
	}
	if _, err := fixture.runtime.proxyEnvelope("p", "http", "", 1080, "", ""); err == nil {
		t.Fatal("空 host 必须报错")
	}
	if _, err := fixture.runtime.proxyEnvelope("p", "socks5", "127.0.0.1", 1080, "user", "w16d-garbage"); err == nil {
		t.Fatal("垃圾密码封套必须报错")
	}
	// socks5 映射 socks5h + 用户名密码（成功封套）。
	envelope, err := fixture.runtime.proxyEnvelope("p", "socks5", "127.0.0.1", 1080, "user", "")
	if err != nil || envelope == nil {
		t.Fatalf("socks5 封套: %v", err)
	}
}

// ---- 组合根装配失败臂 ----

func TestW16DWireBalanceDetectFamilyArms(t *testing.T) {
	ctx := context.Background()
	// openBusinessDB 失败臂（postgres 坏 URL；791-793）。需先过 secret 与
	// 租约存储门禁才能触达业务库打开。
	pgAssembly := newWorkerAssembly(workerConfig{PostgresURL: "pgx://w16d-invalid",
		Secret: "0123456789abcdef0123456789abcdef",
	}, slog.Default())
	pgAssembly.taskRunsStore = w16dOpenTaskRunsStore(t)
	if err := pgAssembly.wireBalanceDetectFamily(ctx); err == nil {
		t.Fatal("postgres 坏 URL 必须使 balance 族失败")
	}
	pgAssembly.closeStores()
}
