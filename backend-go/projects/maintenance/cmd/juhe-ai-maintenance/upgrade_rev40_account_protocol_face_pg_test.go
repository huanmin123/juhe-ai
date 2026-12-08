// revision 40 协议面锁定加法列的 PG 端到端测试（PLAN-20261130T145141056129Z）：
// rev40 步骤本身仍是「可空列 + 四面 CHECK」的过渡形状（fresh 建表已是 rev41
// 终态，步骤按 alreadyApplied 短路）；回拨为 rev39 存量形状（列/约束缺席）
// 后，步骤 Apply 幂等补可空列 + 补约束，Verify 通过，重复 Apply 零写入；
// 存量行保持 NULL，CHECK 放行 NULL 并拒绝词表外值。末尾再应用 revision 41，
// 断言终态 NOT NULL + 九值约束（rev40 的可空 DDL 语义只在 rev41 之前有效）。
package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestRev40AccountProtocolFaceColumn(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := schema.EnsurePostgres(ctx, db)
		return err
	})
	ctx := context.Background()
	now := "2026-11-30T00:00:00Z"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := td.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	step := findUpgradeStep(t, td.DSN, accountProtocolFaceStepID)
	env := upgradepipeline.Env{PrimaryDSN: td.DSN, Secret: "rev40-secret"}

	// (1) fresh 形状（revision 41 终态：NOT NULL + 九值 CHECK）：rev40 步骤的
	// 列 + 具名约束谓词已成为终态子集，Satisfied 即真；已完成态 Apply 空跑。
	satisfied, err := step.Satisfied(ctx, env)
	if err != nil {
		t.Fatalf("fresh Satisfied: %v", err)
	}
	if !satisfied {
		t.Fatal("fresh 库建表已含 protocol_face 列与 CHECK，Satisfied 应为真")
	}
	detail, err := step.Apply(ctx, env)
	if err != nil {
		t.Fatalf("fresh Apply: %v", err)
	}
	if detail["alreadyApplied"] != true {
		t.Fatalf("fresh Apply 应为 alreadyApplied: %v", detail)
	}

	// (2) 列在位但约束缺席（守卫 ALTER 命中列已存在的半迁移形态）：只补约束。
	exec(`ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS ` + accountProtocolFaceConstraint)
	satisfied, err = step.Satisfied(ctx, env)
	if err != nil || satisfied {
		t.Fatalf("约束缺席后 Satisfied 应为假（err=%v satisfied=%v）", err, satisfied)
	}
	detail, err = step.Apply(ctx, env)
	if err != nil {
		t.Fatalf("补约束 Apply: %v", err)
	}
	if detail["columnAdded"] != false || detail["constraintAdded"] != true {
		t.Fatalf("列已存在时 Apply 只应补约束: %v", detail)
	}
	if err := step.Verify(ctx, env); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	// (3) rev39 存量形状（列与随列删除的约束均缺席）：Apply 补列 + 约束，
	// 重跑幂等。
	exec(`ALTER TABLE juhe_business.accounts DROP COLUMN IF EXISTS protocol_face`)
	satisfied, err = step.Satisfied(ctx, env)
	if err != nil || satisfied {
		t.Fatalf("列缺席后 Satisfied 应为假（err=%v satisfied=%v）", err, satisfied)
	}
	detail, err = step.Apply(ctx, env)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if detail["columnAdded"] != true || detail["constraintAdded"] != true {
		t.Fatalf("列缺席时 Apply 应同时补列与约束: %v", detail)
	}
	if err := step.Verify(ctx, env); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	detail, err = step.Apply(ctx, env)
	if err != nil {
		t.Fatalf("重复 Apply: %v", err)
	}
	if detail["alreadyApplied"] != true {
		t.Fatalf("重复 Apply 应为 alreadyApplied: %v", detail)
	}
	var nullable, dataType string
	if err := td.DB.QueryRowContext(ctx, `SELECT is_nullable, data_type
		FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
		  AND column_name = 'protocol_face'`).Scan(&nullable, &dataType); err != nil {
		t.Fatalf("读取 protocol_face 列形状: %v", err)
	}
	if nullable != "YES" || dataType != "text" {
		t.Fatalf("protocol_face 形状 = nullable %s / %s, want YES / text", nullable, dataType)
	}

	// (4) 存量行 NULL 放行；词表外值被 CHECK 拒绝。deleted_at 非空用于绕过
	// health_check_supported_model_id 延迟约束守卫（本测试不关心健康引用）；
	// 账户插入会触发可用性 dirty 投影，属主系统账户必须先存在。
	exec(`INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('sys-rev40', 'sys-rev40', 'rev40', 'user', 'active', 'x', $1, $1)
		ON CONFLICT (id) DO NOTHING`, now)
	exec(`INSERT INTO juhe_business.vendors (id, code, name, created_at, updated_at)
		VALUES ('ven-rev40', 'gpt', 'GPT', $1, $1) ON CONFLICT (code) DO NOTHING`, now)
	// pre-45 形状回拨：vendor_code 列已在 fresh 终态删除（revision 45 由升级
	// 链 DROP），rev40 执行时点形状仍带该列与一致性 CHECK，夹具补回（两列
	// 恒等同值）。
	exec(`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS vendor_code text`)
	exec(`ALTER TABLE juhe_business.accounts
		DROP CONSTRAINT IF EXISTS accounts_vendor_driver_consistency_check`)
	exec(`ALTER TABLE juhe_business.accounts
		ADD CONSTRAINT accounts_vendor_driver_consistency_check
		CHECK (vendor_code IS NOT NULL AND connection_driver_code = vendor_code)`)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, protocol_face,
		 status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev40', 'sys-rev40', 'gpt', 'gpt', 'rev40', NULL,
		 'active', 'sealed', $1, $1, $1)`, now)
	var initial sql.NullString
	if err := td.DB.QueryRowContext(ctx,
		`SELECT protocol_face FROM juhe_business.accounts WHERE id = 'acc-rev40'`).Scan(&initial); err != nil {
		t.Fatalf("读取存量行 protocol_face: %v", err)
	}
	if initial.Valid {
		t.Fatalf("未锁定账户的 protocol_face 应为 NULL，got %q", initial.String)
	}
	if _, err := td.DB.ExecContext(ctx,
		`UPDATE juhe_business.accounts SET protocol_face = 'bogus' WHERE id = 'acc-rev40'`); err == nil {
		t.Fatal("词表外协议面应被 CHECK 拒绝")
	}
	exec(`UPDATE juhe_business.accounts SET protocol_face = 'responses' WHERE id = 'acc-rev40'`)
	if err := td.DB.QueryRowContext(ctx,
		`SELECT protocol_face FROM juhe_business.accounts WHERE id = 'acc-rev40'`).Scan(&initial); err != nil {
		t.Fatalf("读取回填后的 protocol_face: %v", err)
	}
	if !initial.Valid || initial.String != "responses" {
		t.Fatalf("合法协议面应落库，got %+v", initial)
	}

	// (5) revision 41 终态：rev40 步骤造出的可空四面列被单事务收敛为
	// NOT NULL + 九值具名约束。账户补一条 gpt 连接并把凭据置为空信封，满足
	// rev41 的推导与解密前置（rev40 只测列语义，不关心连接面）。
	exec(`UPDATE juhe_business.accounts
		SET credentials_encrypted = '{}', protocol_face = 'responses'
		WHERE id = 'acc-rev40'`)
	exec(`INSERT INTO juhe_business.account_connections
		(id, account_id, connection_preset_code, base_url, created_at, updated_at)
		VALUES ('conn-rev40', 'acc-rev40', 'gpt_openai_v1', 'https://example.invalid', $1, $1)`, now)
	rev41 := findUpgradeStep(t, td.DSN, accountSingleProtocolStepID)
	rev41Env := upgradepipeline.Env{PrimaryDSN: td.DSN, Secret: "rev40-secret"}
	if err := rev41.Preflight(ctx, rev41Env); err != nil {
		t.Fatalf("rev41 Preflight: %v", err)
	}
	if _, err := rev41.Apply(ctx, rev41Env); err != nil {
		t.Fatalf("rev41 Apply: %v", err)
	}
	if err := rev41.Verify(ctx, rev41Env); err != nil {
		t.Fatalf("rev41 Verify: %v", err)
	}
	var nullableAfter, constraintDef string
	if err := td.DB.QueryRowContext(ctx, `SELECT is_nullable
		FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
		  AND column_name = 'protocol_face'`).Scan(&nullableAfter); err != nil {
		t.Fatalf("读取 rev41 后 protocol_face 可空性: %v", err)
	}
	if nullableAfter != "NO" {
		t.Fatalf("rev41 后 protocol_face 应 NOT NULL，got nullable=%s", nullableAfter)
	}
	if err := td.DB.QueryRowContext(ctx, `SELECT pg_get_constraintdef(c.oid)
		FROM pg_constraint AS c
		JOIN pg_class AS r ON r.oid = c.conrelid
		JOIN pg_namespace AS n ON n.oid = r.relnamespace
		WHERE n.nspname = 'juhe_business' AND r.relname = 'accounts'
		  AND c.conname = $1`, accountProtocolFaceConstraint).Scan(&constraintDef); err != nil {
		t.Fatalf("读取 rev41 后协议面约束: %v", err)
	}
	for _, face := range []string{"chat_completions", "responses", "messages", "generate_content", "video", "audio", "image", "embedding", "rerank"} {
		if !strings.Contains(constraintDef, "'"+face+"'") {
			t.Fatalf("rev41 约束定义缺九值之一 %q: %s", face, constraintDef)
		}
	}
	if _, err := td.DB.ExecContext(ctx,
		`UPDATE juhe_business.accounts SET protocol_face = NULL WHERE id = 'acc-rev40'`); err == nil {
		t.Fatal("rev41 后 protocol_face NULL 应被 NOT NULL 拒绝")
	}
}
