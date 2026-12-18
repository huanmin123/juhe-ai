package modelcheckowner

// effectiveProxyClient 池绑定解析测试（代理池设计 §5.2/§7.5）：J3b 只读解析
// 仅接受账户池绑定（授权实例只认来源账户池，实例自身池不参与）；无绑定账户
// 直连（nil client）；池停用/租约缺失/成员不可用 fail-closed，不得直连。
// 夹具沿用 businessSourceContractDDL（已含池三表/健康列）。

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
)

func seedJ3BProxyProfile(t *testing.T, db *sql.DB, id string, enabled bool) {
	t.Helper()
	envelope := testCredentialEnvelope(t, "secret", `{"password":"proxypass"}`)
	if _, err := db.Exec(`INSERT INTO proxy_profiles
		(id,system_account_id,name,type,host,port,username,password_encrypted,enabled,pool_health_status,pool_health_failure_streak)
		VALUES (?, 'sys-1', ?, 'http', '127.0.0.1', 18080, 'proxyuser', ?, ?, 'healthy', 0)`,
		id, id, envelope, enabled); err != nil {
		t.Fatalf("seed proxy profile: %v", err)
	}
}

func seedJ3BProxyPool(t *testing.T, db *sql.DB, poolID, profileID string, enabled bool) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO proxy_pools (id,system_account_id,name,strategy,enabled,created_at,updated_at)
		VALUES (?, 'sys-1', ?, 'round_robin', ?, now(), now())`, poolID, poolID, enabled); err != nil {
		t.Fatalf("seed proxy pool: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO proxy_pool_members (pool_id,proxy_profile_id,priority,weight,enabled,created_at,updated_at)
		VALUES (?, ?, 0, 1, TRUE, now(), now())`, poolID, profileID); err != nil {
		t.Fatalf("seed proxy pool member: %v", err)
	}
}

// updateJ3BAccountProxy 只改账户代理绑定列。
func updateJ3BAccountProxy(t *testing.T, db *sql.DB, accountID, setSQL string, args ...any) {
	t.Helper()
	query := "UPDATE accounts SET " + setSQL + " WHERE id = ?"
	if _, err := db.Exec(query, append(args, accountID)...); err != nil {
		t.Fatalf("update account proxy binding: %v", err)
	}
}

func resolveJ3BEffectiveClient(t *testing.T, source *BusinessTargetSource, accountID string) (*http.Client, error) {
	t.Helper()
	return source.effectiveProxyClient(context.Background(), accountID)
}

func TestJ3BEffectiveProxyClientBindingBranches(t *testing.T) {
	db, _ := w14mBusinessDB(t)
	w14mSeedPlainAccount(t, db, "acct-1")
	source := w11eNewSource(t, db)

	// 无绑定：保持无绑定账户直连语义（nil client）。
	if client, err := resolveJ3BEffectiveClient(t, source, "acct-1"); err != nil || client != nil {
		t.Fatalf("no-binding resolve = (%v, %v), want (nil, nil)", client, err)
	}

	// 池绑定 + 固化租约：只读解析使用租约成员。
	seedJ3BProxyProfile(t, db, "p-pool", true)
	seedJ3BProxyPool(t, db, "pool-1", "p-pool", true)
	if _, err := db.Exec(`INSERT INTO account_proxy_leases
		(account_id,pool_id,proxy_profile_id,assignment_reason,assigned_at,updated_at)
		VALUES ('acct-1','pool-1','p-pool','initial',now(),now())`); err != nil {
		t.Fatalf("seed lease: %v", err)
	}
	updateJ3BAccountProxy(t, db, "acct-1", "proxy_pool_id = ?", "pool-1")
	if client, err := resolveJ3BEffectiveClient(t, source, "acct-1"); err != nil || client == nil {
		t.Fatalf("pool lease resolve = (%v, %v), want non-nil client", client, err)
	}

	// 池停用：fail closed（只读分支不修复租约、不直连）。
	if _, err := db.Exec(`UPDATE proxy_pools SET enabled = FALSE WHERE id = 'pool-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveJ3BEffectiveClient(t, source, "acct-1"); err == nil ||
		!strings.Contains(err.Error(), "proxy pool unavailable") ||
		!strings.Contains(err.Error(), "代理池已停用") {
		t.Fatalf("disabled pool must fail closed: %v", err)
	}
	if _, err := db.Exec(`UPDATE proxy_pools SET enabled = TRUE WHERE id = 'pool-1'`); err != nil {
		t.Fatal(err)
	}

	// 成员档案停用：租约不再可解析，只读分支不得自选替代成员。
	if _, err := db.Exec(`UPDATE proxy_profiles SET enabled = FALSE WHERE id = 'p-pool'`); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveJ3BEffectiveClient(t, source, "acct-1"); err == nil ||
		!strings.Contains(err.Error(), "proxy pool unavailable") {
		t.Fatalf("disabled member must fail closed: %v", err)
	}
	if _, err := db.Exec(`UPDATE proxy_profiles SET enabled = TRUE WHERE id = 'p-pool'`); err != nil {
		t.Fatal(err)
	}

	// 租约缺失：只读分支不得自选成员，必须报池不可用。
	if _, err := db.Exec(`DELETE FROM account_proxy_leases WHERE account_id = 'acct-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveJ3BEffectiveClient(t, source, "acct-1"); err == nil ||
		!strings.Contains(err.Error(), "proxy pool unavailable") {
		t.Fatalf("missing lease must fail closed: %v", err)
	}
}

func TestJ3BAuthorizedEffectiveProxyClientUsesSourcePoolOnly(t *testing.T) {
	db, _ := w14mBusinessDB(t)
	w14mSeedPlainAccount(t, db, "source-acct")
	w14mSeedPlainAccount(t, db, "instance-acct")
	source := w11eNewSource(t, db)
	updateJ3BAccountProxy(t, db, "instance-acct", "authorization_instance_source_account_id = ?", "source-acct")

	// 实例自身池不参与：source 无池时按直连返回 nil client。
	seedJ3BProxyProfile(t, db, "p-instance", true)
	seedJ3BProxyPool(t, db, "pool-instance", "p-instance", true)
	updateJ3BAccountProxy(t, db, "instance-acct", "proxy_pool_id = ?", "pool-instance")
	if client, err := resolveJ3BEffectiveClient(t, source, "instance-acct"); err != nil || client != nil {
		t.Fatalf("instance own pool must not participate: (%v, %v), want (nil, nil)", client, err)
	}

	// 来源账户池优先：即使实例池存在，也解析来源账户池租约。
	seedJ3BProxyProfile(t, db, "p-source", true)
	seedJ3BProxyPool(t, db, "pool-source", "p-source", true)
	if _, err := db.Exec(`INSERT INTO account_proxy_leases
		(account_id,pool_id,proxy_profile_id,assignment_reason,assigned_at,updated_at)
		VALUES ('source-acct','pool-source','p-source','initial',now(),now())`); err != nil {
		t.Fatalf("seed source lease: %v", err)
	}
	updateJ3BAccountProxy(t, db, "source-acct", "proxy_pool_id = ?", "pool-source")
	if client, err := resolveJ3BEffectiveClient(t, source, "instance-acct"); err != nil || client == nil {
		t.Fatalf("source pool resolve = (%v, %v), want non-nil client", client, err)
	}
}
