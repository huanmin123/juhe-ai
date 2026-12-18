package directproxymigration

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const (
	seedNowText = "2026-12-18T00:00:00Z"
	seedModel   = "test-model"
)

// legacyProxyProfileDirtyTriggerSQL 是 revision 51 之前的
// account_list_availability_proxy_profile_dirty_trigger 定义（含 accounts
// 直连分支 + 池成员分支），仅用于 directproxymigration 包的升级夹具；fresh 单源
// 文本已收敛为仅池成员分支。
const legacyProxyProfileDirtyTriggerSQL = `
CREATE OR REPLACE FUNCTION account_list_availability_proxy_profile_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'UPDATE' THEN
    RETURN NULL;
  END IF;
  IF ROW(NEW.name, NEW.type, NEW.enabled) IS NOT DISTINCT FROM ROW(OLD.name, OLD.type, OLD.enabled)
     AND ((OLD.pool_health_status IS NOT DISTINCT FROM 'dead') IS NOT DISTINCT FROM (NEW.pool_health_status IS NOT DISTINCT FROM 'dead')) THEN
    RETURN NULL;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id FROM accounts WHERE accounts.proxy_profile_id = NEW.id
    UNION
    SELECT accounts.id FROM accounts
    INNER JOIN proxy_pool_members ON proxy_pool_members.pool_id = accounts.proxy_pool_id
    WHERE proxy_pool_members.proxy_profile_id = NEW.id
  ), 'proxy_profile_changed');
  RETURN NULL;
END;
$function$;`

// newFreshPGTestDB 建立 EnsurePostgres fresh 形状隔离库。
func newFreshPGTestDB(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	return pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := schema.EnsurePostgres(ctx, db)
		return err
	})
}

// newLegacyPGTestDB 建立带旧直连代理绑定形态的升级夹具库：EnsurePostgres
// 基础上回拨旧直连列、互斥 CHECK、外键、索引与旧触发器文本（含旧 proxy-profile
// 直连分支），用于 rev50/rev51 的 PG 端到端/收敛测试。
func newLegacyPGTestDB(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	return pgtestkit.NewTestDatabase(t, prepareLegacyProxyBindingFixture)
}

func prepareLegacyProxyBindingFixture(ctx context.Context, db *sql.DB) error {
	if _, err := schema.EnsurePostgres(ctx, db); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return err
	}
	legacyDDL := []string{
		`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS proxy_profile_id text`,
		`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS accounts_proxy_target_single_check`,
		`ALTER TABLE juhe_business.accounts
			ADD CONSTRAINT accounts_proxy_target_single_check
			CHECK (proxy_profile_id IS NULL OR proxy_pool_id IS NULL)`,
		`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS accounts_proxy_profile_id_fkey`,
		`ALTER TABLE juhe_business.accounts
			ADD CONSTRAINT accounts_proxy_profile_id_fkey
			FOREIGN KEY (proxy_profile_id) REFERENCES juhe_business.proxy_profiles(id) ON DELETE RESTRICT`,
		`DROP INDEX IF EXISTS juhe_business.idx_accounts_proxy_profile`,
		`CREATE INDEX idx_accounts_proxy_profile ON juhe_business.accounts(proxy_profile_id, id)`,
	}
	for _, statement := range legacyDDL {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("安装旧直连形状失败: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, schema.DirtyTriggersStatementRev46SQL); err != nil {
		return fmt.Errorf("安装旧 projection dirty 触发器文本失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx, legacyProxyProfileDirtyTriggerSQL); err != nil {
		return fmt.Errorf("安装旧 proxy-profile dirty 触发器函数失败: %w", err)
	}
	return tx.Commit()
}

func seedSystemAccount(t *testing.T, ctx context.Context, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ($1, $1, $1, 'user', 'active', 'x', $2, $2)
		ON CONFLICT (id) DO NOTHING`, id, seedNowText); err != nil {
		t.Fatalf("seed system_accounts %s: %v", id, err)
	}
}

func seedProxyProfile(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, name string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.proxy_profiles
		(id, system_account_id, name, type, host, port, created_at, updated_at)
		VALUES ($1, $2, $3, 'http', '127.0.0.1', 8080, now(), now())`,
		id, systemID, name); err != nil {
		t.Fatalf("seed proxy_profiles %s: %v", id, err)
	}
}

func seedProxyPool(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, name string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.proxy_pools
		(id, system_account_id, name, description, strategy, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, NULL, 'round_robin', true, now(), now())`,
		id, systemID, name); err != nil {
		t.Fatalf("seed proxy_pools %s: %v", id, err)
	}
}

func seedProxyPoolMember(t *testing.T, ctx context.Context, db *sql.DB, poolID, profileID string, priority, weight int) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.proxy_pool_members
		(pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, true, now(), now())`,
		poolID, profileID, priority, weight); err != nil {
		t.Fatalf("seed proxy_pool_members %s/%s: %v", poolID, profileID, err)
	}
}

func seedFamily(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, name, sharedConfig, deletedAt string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.account_families
		(id, system_account_id, name, base_url, provider_code, protocol_family,
		 shared_config, created_at, updated_at, deleted_at)
		VALUES ($1, $2, $3, 'https://example.invalid', 'gpt', 'openai', $4, $5, $5, NULLIF($6, ''))`,
		id, systemID, name, sharedConfig, seedNowText, deletedAt); err != nil {
		t.Fatalf("seed account_families %s: %v", id, err)
	}
}

// seedLegacyAccountSpec 是旧形状账户夹具（含 proxy_profile_id 列）。活跃账户
// 需满足 health-check 支持模型复合外键与延迟约束触发器，故在单事务内依次
// 插账户（模型 NULL）→ 插 account_supported_models → 回填模型 ID。
type seedLegacyAccountSpec struct {
	ID           string
	SystemID     string
	Name         string
	ProfileID    string
	PoolID       string
	FamilyID     string
	DeletedAt    string
	AuthSourceID string
}

func seedLegacyAccount(t *testing.T, ctx context.Context, db *sql.DB, spec seedLegacyAccountSpec) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("seed legacy account %s begin: %v", spec.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, credentials_encrypted,
		 protocol_face, proxy_profile_id, proxy_pool_id, family_id, deleted_at,
		 authorization_instance_source_account_id, created_at, updated_at)
		VALUES ($1, $2, 'gpt', $3, 'sealed', 'chat_completions',
		 NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, ''),
		 NULLIF($8, ''), $9, $9)`,
		spec.ID, spec.SystemID, spec.Name, spec.ProfileID, spec.PoolID,
		spec.FamilyID, spec.DeletedAt, spec.AuthSourceID, seedNowText); err != nil {
		t.Fatalf("seed legacy account %s insert: %v", spec.ID, err)
	}
	modelID := "hm_" + spec.ID
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', $4, $4)`,
		spec.ID, modelID, seedModel, seedNowText); err != nil {
		t.Fatalf("seed legacy account %s support model: %v", spec.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.accounts
		SET health_check_supported_model_id = $1 WHERE id = $2`, modelID, spec.ID); err != nil {
		t.Fatalf("seed legacy account %s backfill health model: %v", spec.ID, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed legacy account %s commit: %v", spec.ID, err)
	}
}

// seedFreshAccount 在 fresh（无旧直连列）库上插入活跃账户。
func seedFreshAccount(t *testing.T, ctx context.Context, db *sql.DB, id, systemID, name string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("seed fresh account %s begin: %v", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, credentials_encrypted,
		 protocol_face, created_at, updated_at)
		VALUES ($1, $2, 'gpt', $3, 'sealed', 'chat_completions', $4, $4)`,
		id, systemID, name, seedNowText); err != nil {
		t.Fatalf("seed fresh account %s insert: %v", id, err)
	}
	modelID := "hm_" + id
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', $4, $4)`,
		id, modelID, seedModel, seedNowText); err != nil {
		t.Fatalf("seed fresh account %s support model: %v", id, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.accounts
		SET health_check_supported_model_id = $1 WHERE id = $2`, modelID, id); err != nil {
		t.Fatalf("seed fresh account %s backfill health model: %v", id, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed fresh account %s commit: %v", id, err)
	}
}

func seedLease(t *testing.T, ctx context.Context, db *sql.DB, accountID, poolID, profileID string) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.account_proxy_leases
		(account_id, pool_id, proxy_profile_id, generation, assignment_reason, assigned_at, updated_at)
		VALUES ($1, $2, $3, nextval('juhe_business.account_proxy_lease_generation_seq'), 'initial', now(), now())`,
		accountID, poolID, profileID); err != nil {
		t.Fatalf("seed account_proxy_leases %s: %v", accountID, err)
	}
}

func mustExec(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("exec 失败（%s）: %v", query, err)
	}
}

func queryScalarString(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var value sql.NullString
	if err := db.QueryRowContext(ctx, query, args...).Scan(&value); err != nil {
		t.Fatalf("query 失败（%s）: %v", query, err)
	}
	if !value.Valid {
		return ""
	}
	return value.String
}

func queryScalarInt(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&value); err != nil {
		t.Fatalf("query 失败（%s）: %v", query, err)
	}
	return value
}

func queryCreatedPoolID(t *testing.T, ctx context.Context, db *sql.DB, profileID string) string {
	t.Helper()
	return queryScalarString(t, ctx, db, `SELECT m.pool_id
		FROM juhe_business.proxy_pool_members AS m
		INNER JOIN juhe_business.proxy_pools AS p ON p.id = m.pool_id
		WHERE m.proxy_profile_id = $1 AND p.description = $2
		ORDER BY m.pool_id LIMIT 1`, profileID, migrationPoolDescription)
}

func queryFunctionDefs(t *testing.T, ctx context.Context, db *sql.DB, functionName string) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT pg_get_functiondef(p.oid)
		FROM pg_proc AS p
		JOIN pg_namespace AS namespace ON namespace.oid = p.pronamespace
		WHERE namespace.nspname = 'juhe_business' AND p.proname = $1
		ORDER BY p.oid`, functionName)
	if err != nil {
		t.Fatalf("读取函数 %s 定义失败: %v", functionName, err)
	}
	defer rows.Close()
	defs := []string{}
	for rows.Next() {
		var def string
		if err := rows.Scan(&def); err != nil {
			t.Fatalf("scan functiondef: %v", err)
		}
		defs = append(defs, def)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows functiondef: %v", err)
	}
	return defs
}
