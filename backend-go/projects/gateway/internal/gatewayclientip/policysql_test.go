package gatewayclientip

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/sqldialect"
	stdlib "github.com/jackc/pgx/v5/stdlib"
)

// newPolicyPGSource 打开 pgtestkit 隔离 PG 测试库（预建 juhe_stats schema 与
// 生产同款三表）并返回经 sqldialect 改写 driver 的连接池：夹具 seed 的 `?`
// 占位由 driver 层改写为 $n，生产 source 的 $n 绑定原样透传。
func newPolicyPGSource(t *testing.T) (*SQLPolicySource, *sql.DB) {
	t.Helper()
	testDB := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS juhe_stats;
			CREATE TABLE juhe_stats.client_ip_registry (
				ip_hash TEXT PRIMARY KEY,
				aggregate_ip_key TEXT NOT NULL,
				client_ip TEXT NOT NULL
			);
			CREATE TABLE juhe_stats.client_ip_policies (
				id TEXT PRIMARY KEY,
				ip_hash TEXT NOT NULL,
				policy_type TEXT NOT NULL,
				status TEXT NOT NULL,
				reason TEXT,
				expires_at TEXT,
				created_by_system_account_id TEXT NOT NULL,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			);
			CREATE TABLE juhe_stats.client_ip_policy_hits (
				ip_hash TEXT NOT NULL,
				stat_date TEXT NOT NULL,
				policy_id TEXT NOT NULL,
				hit_count INTEGER NOT NULL,
				last_hit_at TEXT,
				updated_at TEXT NOT NULL,
				PRIMARY KEY (ip_hash, stat_date, policy_id)
			)`)
		return err
	})
	db, err := sqldialect.OpenDB(stdlib.GetDefaultDriver(), testDB.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	source, err := NewSQLPolicySource(db, func() time.Time { return time.UnixMilli(1_000_000) })
	if err != nil {
		t.Fatal(err)
	}
	return source, db
}

func seedPolicy(t *testing.T, db *sql.DB, id, ipHash, policyType, status string, expiresAt *string) {
	t.Helper()
	reason := "abuse"
	if _, err := db.Exec(`INSERT INTO juhe_stats.client_ip_registry (ip_hash, aggregate_ip_key, client_ip) VALUES (?, ?, ?)`,
		ipHash, ipHash+"-agg", ipHash+"-ip"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO juhe_stats.client_ip_policies (id, ip_hash, policy_type, status, reason, expires_at,
		created_by_system_account_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 'sys', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`,
		id, ipHash, policyType, status, reason, expiresAt); err != nil {
		t.Fatal(err)
	}
}

func TestSQLPolicySourceListAndFind(t *testing.T) {
	source, db := newPolicyPGSource(t)
	ctx := context.Background()
	activeExpires := canonicalRFC3339(time.UnixMilli(2_000_000))
	expiredExpires := canonicalRFC3339(time.UnixMilli(500_000))
	seedPolicy(t, db, "p-active", hashOf("10.0.0.1"), PolicyTypeBlacklist, "active", &activeExpires)
	seedPolicy(t, db, "p-expired", hashOf("10.0.0.2"), PolicyTypeBlacklist, "active", &expiredExpires)
	seedPolicy(t, db, "p-disabled", hashOf("10.0.0.3"), PolicyTypeBlacklist, "disabled", nil)
	seedPolicy(t, db, "p-allow", hashOf("10.0.0.4"), PolicyTypeAllowlist, "active", nil)

	policies, err := source.ListActiveClientIPPolicies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// active + 未过期：p-active、p-allow；expired/disabled 过滤。
	if len(policies) != 2 {
		t.Fatalf("policies=%+v", policies)
	}
	found, err := source.FindActiveClientIPPolicyByHash(ctx, hashOf("10.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	if found == nil || found.ID != "p-active" || found.PolicyType != PolicyTypeBlacklist {
		t.Fatalf("found=%+v", found)
	}
	if found.Reason == nil || *found.Reason != "abuse" {
		t.Fatalf("reason=%v", found.Reason)
	}
	// 过期策略按未命中处理。
	expired, err := source.FindActiveClientIPPolicyByHash(ctx, hashOf("10.0.0.2"))
	if err != nil {
		t.Fatal(err)
	}
	if expired != nil {
		t.Fatalf("expired=%+v", expired)
	}
	// 非法 hash → nil（Node normalizeIpHash guard）。
	bogus, err := source.FindActiveClientIPPolicyByHash(ctx, "not-a-hash")
	if err != nil {
		t.Fatal(err)
	}
	if bogus != nil {
		t.Fatalf("bogus=%+v", bogus)
	}
}
