// revision 39 账户类型维度退役的 PG 端到端集成测试（PLAN-20261130T030430596Z
// 验收项：preflight 对非 API Key 账户、OAuth 三列残留与 glm_coding_openai_v1
// 连接行硬阻断，且阻断时零写入）。夹具在同一隔离库上依次制造三类残留，
// 每次只保留一类，验证错误可归因；清理后 Preflight 通过，Apply/Verify 收敛。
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

func TestRev39AccountTypeRetirementPreflightAndApply(t *testing.T) {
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
			t.Fatalf("seed: %v", err)
		}
	}
	// pre-45 形状回拨：vendor_code 列已在 fresh 终态删除（revision 45 由升级
	// 链 DROP），rev39 执行时点形状仍带该列与一致性 CHECK，夹具补回（两列
	// 恒等同值）。
	exec(`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS vendor_code text`)
	exec(`ALTER TABLE juhe_business.accounts
		DROP CONSTRAINT IF EXISTS accounts_vendor_driver_consistency_check`)
	exec(`ALTER TABLE juhe_business.accounts
		ADD CONSTRAINT accounts_vendor_driver_consistency_check
		CHECK (vendor_code IS NOT NULL AND connection_driver_code = vendor_code)`)
	exec(`INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('sys-rev39', 'sys-rev39', 'rev39', 'user', 'active', 'x', $1, $1)
		ON CONFLICT (id) DO NOTHING`, now)
	exec(`INSERT INTO juhe_business.vendors (id, code, name, created_at, updated_at)
		VALUES ('ven-rev39', 'gpt', 'GPT', $1, $1) ON CONFLICT (code) DO NOTHING`, now)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, account_type,
		 protocol_face, oauth_type, oauth_access_token_expires_at, oauth_refresh_token_present,
		 status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev39', 'sys-rev39', 'gpt', 'gpt', 'rev39', 'api_key',
		 'chat_completions', NULL, NULL, 0, 'active', 'sealed', $1, $1, $1)`, now)

	step := findUpgradeStep(t, td.DSN, "account-type-dimension-retirement")
	if step.Preflight == nil {
		t.Fatal("revision 39 缺少 Preflight")
	}
	env := upgradepipeline.Env{PrimaryDSN: td.DSN, Secret: "rev39-secret"}

	// (1) 非 API Key 账户：account_type='oauth' 必须硬阻断。
	exec(`UPDATE juhe_business.accounts SET account_type = 'oauth' WHERE id = 'acc-rev39'`)
	assertPreflightBlocked(t, ctx, step, env, "account_type")
	exec(`UPDATE juhe_business.accounts SET account_type = 'api_key' WHERE id = 'acc-rev39'`)

	// (2) OAuth 三列残留：任一非空/非零都必须硬阻断。
	exec(`UPDATE juhe_business.accounts SET oauth_type = 'openai', oauth_refresh_token_present = 1
		WHERE id = 'acc-rev39'`)
	assertPreflightBlocked(t, ctx, step, env, "OAuth 三列")
	exec(`UPDATE juhe_business.accounts SET oauth_type = NULL, oauth_refresh_token_present = 0
		WHERE id = 'acc-rev39'`)

	// (3) 已删除的 glm_coding_openai_v1 连接行必须硬阻断。
	exec(`INSERT INTO juhe_business.account_connections
		(id, account_id, connection_preset_code, base_url, created_at, updated_at)
		VALUES ('conn-rev39', 'acc-rev39', 'glm_coding_openai_v1', 'https://example.invalid', $1, $1)`, now)
	assertPreflightBlocked(t, ctx, step, env, "glm_coding_openai_v1")
	exec(`DELETE FROM juhe_business.account_connections WHERE id = 'conn-rev39'`)

	// 清理干净后 Preflight 通过，Apply 收敛，Verify 通过。
	if err := step.Preflight(ctx, env); err != nil {
		t.Fatalf("清理后 Preflight 应通过: %v", err)
	}
	if _, err := step.Apply(ctx, env); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := step.Verify(ctx, env); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := step.Preflight(ctx, env); err != nil {
		t.Fatalf("退役后 Preflight 应幂等通过: %v", err)
	}
}

func findUpgradeStep(t *testing.T, dsn, id string) *upgradepipeline.Step {
	t.Helper()
	steps := upgradeSteps(dsn, "rev39-secret")
	for index := range steps {
		if steps[index].ID == id {
			return &steps[index]
		}
	}
	t.Fatalf("注册表缺少步骤 %s", id)
	return nil
}

func assertPreflightBlocked(t *testing.T, ctx context.Context, step *upgradepipeline.Step,
	env upgradepipeline.Env, want string) {
	t.Helper()
	err := step.Preflight(ctx, env)
	if err == nil {
		t.Fatalf("Preflight 应阻断（期望错误含 %q）", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("Preflight 错误缺少 %q: %v", want, err)
	}
}
