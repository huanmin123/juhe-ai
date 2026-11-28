// revision 33 归还退役数据步骤的 PG 端到端集成测试（W60 P1-2；pgtestkit 形态
// 同 upgrade_pipeline_integration_test.go，外部依赖授权门由 pgtestkit 承担）。
// 此前该步骤仅有注册表 golden（upgrade_registry_golden_test.go）与 schema
// 形状断言（pg_schema_test.go），缺「历史形状库 → apply → returned 归并
// paused → 重放 no-op」用例。夹具按 rev31 完成后、rev33 执行前的真实存量库
// 形状复现（upgrade_steps.go applyAuthzReturnRetirement 的实际输入）：
//   - 三表 status CHECK 为 rev31 期 7 值词表（含 returned）；
//   - grants/sources ended_at CHECK 为四分支旧定义（含 returned 终态）；
//   - sources 带 returned_at/returned_by 两列（现行 fresh DDL 已原位删除）；
//   - runtime 无 grantee_paused_at 停用标记列（现行建表 DDL 已内联）。
package main

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// prepareRev33LegacyShape 打开一个 rev31 收敛后、rev33 执行前的隔离测试库：
// EnsurePostgres（现行目标形状）之上回拨 rev33 待退役对象，并种入
// returned/paused/active 三态行（归还行带归还元数据，active 行做对照）。
func prepareRev33LegacyShape(t *testing.T) *pgtestkit.TestDatabase {
	t.Helper()
	return pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		if _, err := schema.EnsurePostgres(ctx, db); err != nil {
			return err
		}
		exec := func(query string) error {
			_, err := db.ExecContext(ctx, query)
			return err
		}
		// (1) 三表 status CHECK 回拨 rev31 期 7 值词表（夹具要插 returned 行）。
		for _, table := range []string{
			"resource_authorization_grants",
			"resource_authorization_sources",
			"resource_authorizations",
		} {
			if err := exec(`ALTER TABLE juhe_business.` + table + ` DROP CONSTRAINT ` + table + `_status_check`); err != nil {
				return err
			}
			if err := exec(`ALTER TABLE juhe_business.` + table + ` ADD CONSTRAINT ` + table + `_status_check
				CHECK (status IN ('pending','active','paused','expired','revoked','returned','declined'))`); err != nil {
				return err
			}
		}
		// (2) grants/sources ended_at CHECK 回拨四分支旧定义（returned 在终态
		// 词表内，归还行 ended_at NOT NULL）。
		if err := exec(`ALTER TABLE juhe_business.resource_authorization_grants DROP CONSTRAINT resource_authorization_grants_ended_at_check`); err != nil {
			return err
		}
		if err := exec(`ALTER TABLE juhe_business.resource_authorization_grants ADD CONSTRAINT resource_authorization_grants_ended_at_check
			CHECK (status NOT IN ('expired','revoked','returned','declined') OR ended_at IS NOT NULL)`); err != nil {
			return err
		}
		if err := exec(`ALTER TABLE juhe_business.resource_authorization_sources DROP CONSTRAINT resource_authorization_sources_ended_at_check`); err != nil {
			return err
		}
		if err := exec(`ALTER TABLE juhe_business.resource_authorization_sources ADD CONSTRAINT resource_authorization_sources_ended_at_check
			CHECK (status NOT IN ('expired','revoked','returned','declined') OR ended_at IS NOT NULL)`); err != nil {
			return err
		}
		// (3) sources 补回归还时间/归还人两列（现行 DDL 已原位删除；真实存量
		// 库由 rev28 期 expand 建列、rev33 步骤 DROP）。
		if err := exec(`ALTER TABLE juhe_business.resource_authorization_sources
			ADD COLUMN IF NOT EXISTS returned_at text,
			ADD COLUMN IF NOT EXISTS returned_by text`); err != nil {
			return err
		}
		// (4) runtime 摘除接收方停用标记列（现行建表 DDL 已内联；真实存量库
		// 该列由 rev33 步骤 ADD）。
		if err := exec(`ALTER TABLE juhe_business.resource_authorizations DROP COLUMN IF EXISTS grantee_paused_at`); err != nil {
			return err
		}
		// 父行与三态行（returned 行按 rev31 期归还形态带 ended 元数据与归还
		// 时间/归还人；active/paused 行做归并范围对照）。
		for _, seed := range []string{
			`INSERT INTO juhe_business.system_accounts
				(id, username, display_name, role, status, password_hash, created_at, updated_at)
				VALUES ('sys-owner', 'sys-owner', 'sys-owner', 'user', 'active', 'x', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
				ON CONFLICT (id) DO NOTHING`,
			`INSERT INTO juhe_business.system_accounts
				(id, username, display_name, role, status, password_hash, created_at, updated_at)
				VALUES ('sys-grantee', 'sys-grantee', 'sys-grantee', 'user', 'active', 'x', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
				ON CONFLICT (id) DO NOTHING`,
			`INSERT INTO juhe_business.resource_authorizations
				(id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id,
				 status, created_by, created_at, updated_at)
				VALUES ('rt-returned', 'group', 'grp-returned', 'sys-owner', 'sys-grantee',
				 'returned', 'sys-owner', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			`INSERT INTO juhe_business.resource_authorizations
				(id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id,
				 status, created_by, created_at, updated_at)
				VALUES ('rt-active', 'group', 'grp-active', 'sys-owner', 'sys-grantee',
				 'active', 'sys-owner', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			`INSERT INTO juhe_business.resource_authorization_grants
				(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type,
				 grantee_system_account_id, status, ended_at, ended_reason, created_by, created_at, updated_at)
				VALUES ('grant-returned', 'group', 'grp-returned', 'sys-owner', 'system_account',
				 'sys-grantee', 'returned', '2026-06-01T00:00:00Z', 'authorization_returned', 'sys-owner', '2026-01-01T00:00:00Z', '2026-06-01T00:00:00Z')`,
			`INSERT INTO juhe_business.resource_authorization_grants
				(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type,
				 grantee_system_account_id, status, created_by, created_at, updated_at)
				VALUES ('grant-active', 'group', 'grp-active', 'sys-owner', 'system_account',
				 'sys-grantee', 'active', 'sys-owner', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			`INSERT INTO juhe_business.resource_authorization_sources
				(id, authorization_id, source_type, status, ended_at, ended_reason,
				 returned_at, returned_by, created_by, created_at, updated_at)
				VALUES ('src-returned', 'rt-returned', 'manual', 'returned', '2026-06-01T00:00:00Z', 'authorization_returned',
				 '2026-06-01T00:00:00Z', 'sys-grantee', 'sys-owner', '2026-01-01T00:00:00Z', '2026-06-01T00:00:00Z')`,
			`INSERT INTO juhe_business.resource_authorization_sources
				(id, authorization_id, source_type, status, created_by, created_at, updated_at)
				VALUES ('src-active', 'rt-active', 'manual', 'active', 'sys-owner', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		} {
			if err := exec(seed); err != nil {
				return err
			}
		}
		return nil
	})
}

// TestApplyRev33ReturnRetirementOnPostgres 覆盖 revision 33 端到端：历史形状
// 库 Satisfied=false → apply 归并 returned→paused（清 ended 元数据）+ DROP
// 归还两列 + ADD 停用标记列 + CHECK 重建 → verify 通过 → 重放零写入 no-op。
func TestApplyRev33ReturnRetirementOnPostgres(t *testing.T) {
	td := prepareRev33LegacyShape(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dsn := td.DSN

	satisfiedBefore, err := authzReturnRetirementSatisfied(ctx, dsn)
	if err != nil {
		t.Fatalf("Satisfied before apply: %v", err)
	}
	if satisfiedBefore {
		t.Fatal("历史形状库（7 值 CHECK + returned 行 + 归还两列在位）不得判定已达成")
	}

	detail, err := applyAuthzReturnRetirement(ctx, dsn)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if detail["alreadyRetired"] != false {
		t.Fatalf("首次 apply 不得标记 alreadyRetired: %+v", detail)
	}
	if detail["grantsReturned"] != 1 || detail["sourcesReturned"] != 1 || detail["runtimeReturned"] != 1 {
		t.Fatalf("归并计数应各 1: %+v", detail)
	}
	if detail["droppedColumns"] != 2 || detail["droppedChecks"] != 5 ||
		detail["statusChecksRebuilt"] != 3 || detail["endedChecksRebuilt"] != 2 {
		t.Fatalf("列/约束收敛计数不符: %+v", detail)
	}

	db := td.DB
	// 三表 returned → paused：grants/sources 清 ended 元数据，runtime 只翻状态。
	var grantStatus string
	var grantEndedAt, grantEndedReason sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT status, ended_at, ended_reason
		FROM juhe_business.resource_authorization_grants WHERE id = 'grant-returned'`).
		Scan(&grantStatus, &grantEndedAt, &grantEndedReason); err != nil {
		t.Fatalf("read merged grant: %v", err)
	}
	if grantStatus != "paused" || grantEndedAt.Valid || grantEndedReason.Valid {
		t.Fatalf("grant 归并结果 = %s/%v/%v, want paused/NULL/NULL", grantStatus, grantEndedAt, grantEndedReason)
	}
	var sourceStatus string
	var sourceEndedAt, sourceEndedReason sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT status, ended_at, ended_reason
		FROM juhe_business.resource_authorization_sources WHERE id = 'src-returned'`).
		Scan(&sourceStatus, &sourceEndedAt, &sourceEndedReason); err != nil {
		t.Fatalf("read merged source: %v", err)
	}
	if sourceStatus != "paused" || sourceEndedAt.Valid || sourceEndedReason.Valid {
		t.Fatalf("source 归并结果 = %s/%v/%v, want paused/NULL/NULL", sourceStatus, sourceEndedAt, sourceEndedReason)
	}
	var runtimeStatus string
	if err := db.QueryRowContext(ctx, `SELECT status FROM juhe_business.resource_authorizations
		WHERE id = 'rt-returned'`).Scan(&runtimeStatus); err != nil {
		t.Fatalf("read merged runtime: %v", err)
	}
	if runtimeStatus != "paused" {
		t.Fatalf("runtime 归并结果 = %q, want paused", runtimeStatus)
	}
	// 对照行不受影响。
	var activeGrant, activeSource, activeRuntime string
	if err := db.QueryRowContext(ctx, `SELECT status FROM juhe_business.resource_authorization_grants
		WHERE id = 'grant-active'`).Scan(&activeGrant); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM juhe_business.resource_authorization_sources
		WHERE id = 'src-active'`).Scan(&activeSource); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM juhe_business.resource_authorizations
		WHERE id = 'rt-active'`).Scan(&activeRuntime); err != nil {
		t.Fatal(err)
	}
	if activeGrant != "active" || activeSource != "active" || activeRuntime != "active" {
		t.Fatalf("active 对照行被误改: %s/%s/%s", activeGrant, activeSource, activeRuntime)
	}

	// 形状收敛：归还两列退役、停用标记列在位、三表无 returned 行。
	var returnedColumns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'resource_authorization_sources'
		  AND column_name IN ('returned_at','returned_by')`).Scan(&returnedColumns); err != nil {
		t.Fatal(err)
	}
	if returnedColumns != 0 {
		t.Fatalf("sources 归还两列应已 DROP，仍存在 %d 列", returnedColumns)
	}
	var pausedMarker int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'resource_authorizations'
		  AND column_name = 'grantee_paused_at'`).Scan(&pausedMarker); err != nil {
		t.Fatal(err)
	}
	if pausedMarker != 1 {
		t.Fatal("runtime grantee_paused_at 停用标记列应在位")
	}
	var returnedRows int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM juhe_business.resource_authorization_grants WHERE status = 'returned') +
		(SELECT count(*) FROM juhe_business.resource_authorization_sources WHERE status = 'returned') +
		(SELECT count(*) FROM juhe_business.resource_authorizations WHERE status = 'returned')`).Scan(&returnedRows); err != nil {
		t.Fatal(err)
	}
	if returnedRows != 0 {
		t.Fatalf("归并后库内仍有 %d 行 returned", returnedRows)
	}

	// Verify/Satisfied 同源判定达成。
	if err := verifyAuthzReturnRetirement(ctx, dsn); err != nil {
		t.Fatalf("verify after apply: %v", err)
	}
	satisfiedAfter, err := authzReturnRetirementSatisfied(ctx, dsn)
	if err != nil {
		t.Fatalf("Satisfied after apply: %v", err)
	}
	if !satisfiedAfter {
		t.Fatal("apply 后 Satisfied 必须为真")
	}

	// 重放 no-op：Satisfied 即真时 Apply 空跑，数据零变化。
	replay, err := applyAuthzReturnRetirement(ctx, dsn)
	if err != nil {
		t.Fatalf("replay apply: %v", err)
	}
	if replay["alreadyRetired"] != true || replay["convergedRows"] != 0 || replay["droppedColumns"] != 0 {
		t.Fatalf("重放应零写入 no-op: %+v", replay)
	}
	var rowsAfterReplay int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.resource_authorizations
		WHERE status = 'paused'`).Scan(&rowsAfterReplay); err != nil {
		t.Fatal(err)
	}
	if rowsAfterReplay != 1 {
		t.Fatalf("重放后 paused 行数 = %d, want 1（不得新增或回改）", rowsAfterReplay)
	}
	if err := verifyAuthzReturnRetirement(ctx, dsn); err != nil {
		t.Fatalf("verify after replay: %v", err)
	}
}
