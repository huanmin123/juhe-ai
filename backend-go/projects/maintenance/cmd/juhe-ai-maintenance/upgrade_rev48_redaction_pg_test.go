package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountsingleprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	capdomain "github.com/huanminabc/juhe-ai/backend-go-platform/capabilitydomain"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// 清敏行不再有连接与凭据，但每次升级 postflight 仍会运行 revision 41 核验。
func TestRev48RedactionSchemaAndHistoricalVerify(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	td := pgtestkit.NewTestDatabase(t)
	prepareCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if _, err := schema.EnsurePostgres(prepareCtx, td.DB); err != nil {
		t.Fatalf("fresh schema: %v", err)
	}
	if _, err := capabilitydomain.SealFreshInstall(prepareCtx, td.DB); err != nil {
		t.Fatalf("seal fresh capability domain: %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := td.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	checkShape := func() {
		t.Helper()
		var dataType, nullable, indexDefinition string
		if err := td.DB.QueryRowContext(ctx, `SELECT data_type, is_nullable FROM information_schema.columns WHERE table_schema = 'juhe_business' AND table_name = 'accounts' AND column_name = 'deleted_data_cleared_at'`).Scan(&dataType, &nullable); err != nil {
			t.Fatalf("read marker shape: %v", err)
		}
		if dataType != "text" || nullable != "YES" {
			t.Fatalf("marker = %s nullable %s", dataType, nullable)
		}
		if err := td.DB.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'juhe_business' AND indexname = 'idx_accounts_deleted_redaction_pending'`).Scan(&indexDefinition); err != nil {
			t.Fatalf("read index shape: %v", err)
		}
		for _, part := range []string{"(deleted_at, updated_at, id)", "deleted_at IS NOT NULL", "deleted_data_cleared_at IS NULL"} {
			if !strings.Contains(indexDefinition, part) {
				t.Fatalf("index missing %q: %s", part, indexDefinition)
			}
		}
		var taskIndexDefinition string
		if err := td.DB.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'juhe_business' AND indexname = 'idx_account_test_tasks_account_id'`).Scan(&taskIndexDefinition); err != nil {
			t.Fatalf("read test task index shape: %v", err)
		}
		if !strings.Contains(taskIndexDefinition, "ON juhe_business.account_test_tasks USING btree (account_id)") {
			t.Fatalf("test task index drifted: %s", taskIndexDefinition)
		}
	}
	checkShape() // fresh
	exec(`DROP INDEX juhe_business.idx_account_test_tasks_account_id`)
	exec(`DROP INDEX juhe_business.idx_accounts_deleted_redaction_pending`)
	exec(`ALTER TABLE juhe_business.accounts DROP COLUMN deleted_data_cleared_at`)
	for i := 0; i < 2; i++ {
		if _, err := schema.EnsurePostgres(ctx, td.DB); err != nil {
			t.Fatalf("upgrade/retry %d: %v", i, err)
		}
		checkShape()
	}
	exec(`INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('sys-r48', 'sys-r48', 'sys-r48', 'user', 'active', 'x', '2026-01-01', '2026-01-01')`)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, capability_domain, protocol_face, status,
		 credentials_encrypted, deleted_at, deleted_data_cleared_at, created_at, updated_at)
		VALUES ('cleared', 'sys-r48', 'gpt', '账户已删除', 'chat', 'responses', 'disabled', '', '2026-01-01', '2026-02-01', '2026-01-01', '2026-02-01'),
		       ('pending', 'sys-r48', 'gpt', 'pending', 'chat', 'responses', 'disabled', '', '2026-01-01', NULL, '2026-01-01', '2026-02-01')`)
	options := accountsingleprotocol.Options{Secret: "test"}
	if err := accountsingleprotocol.Preflight(ctx, td.DB, options); err == nil || !strings.Contains(err.Error(), "pending") || strings.Contains(err.Error(), "cleared") {
		t.Fatalf("only unredacted deleted account must fail preflight: %v", err)
	}
	exec(`UPDATE juhe_business.accounts SET deleted_data_cleared_at = '2026-02-01' WHERE id = 'pending'`)
	if err := accountsingleprotocol.Preflight(ctx, td.DB, options); err != nil {
		t.Fatalf("cleared accounts preflight: %v", err)
	}
	if err := accountsingleprotocol.Verify(ctx, td.DB, options); err != nil {
		t.Fatalf("cleared accounts historical postflight: %v", err)
	}
	domainReport, err := capabilitydomain.Verify(ctx, td.DB, capabilitydomain.Options{
		Secret: "test", Target: capdomain.TargetM2Cutover, Check: capabilitydomain.CheckPostflight,
	})
	if err != nil || !domainReport.Ready() {
		t.Fatalf("revision 4 verify with cleared accounts: report=%+v err=%v", domainReport, err)
	}
	v2Report, err := capabilitydomain.VerifyRuleVersionV2(ctx, td.DB, capabilitydomain.V2UpgradeOptions{Secret: "test"})
	if err != nil || !v2Report.Ready() {
		t.Fatalf("revision 29 verify with cleared accounts: report=%+v err=%v", v2Report, err)
	}

	// 源已清敏但实例的一个月等待期还没结束：实例仍有历史引用，不能误报来源不存在。
	exec(`INSERT INTO juhe_business.resource_authorizations
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id, scope, status, created_by, created_at, updated_at)
		VALUES ('auth-pending', 'account', 'cleared', 'sys-r48', 'sys-r48', 'use', 'revoked', 'sys-r48', '2026-01-01', '2026-01-01')`)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, capability_domain, protocol_face, status,
		 credentials_encrypted, authorization_instance_source_account_id, authorization_instance_authorization_id, deleted_at, created_at, updated_at)
		VALUES ('pending-instance', 'sys-r48', 'gpt', 'pending-instance', 'chat', 'responses', 'disabled', '{}', 'cleared', 'auth-pending', '2026-02-01', '2026-01-01', '2026-02-01')`)
	verifyAll := func(stage string) {
		t.Helper()
		if err := accountsingleprotocol.Preflight(ctx, td.DB, options); err != nil {
			t.Fatalf("%s rev41 preflight: %v", stage, err)
		}
		if err := accountsingleprotocol.Verify(ctx, td.DB, options); err != nil {
			t.Fatalf("%s rev41 verify: %v", stage, err)
		}
		r4, err := capabilitydomain.Verify(ctx, td.DB, capabilitydomain.Options{Secret: "test", Target: capdomain.TargetM2Cutover, Check: capabilitydomain.CheckPostflight})
		if err != nil || !r4.Ready() {
			t.Fatalf("%s rev4: report=%+v err=%v", stage, r4, err)
		}
		r29, err := capabilitydomain.VerifyRuleVersionV2(ctx, td.DB, capabilitydomain.V2UpgradeOptions{Secret: "test"})
		if err != nil || !r29.Ready() {
			t.Fatalf("%s rev29: report=%+v err=%v", stage, r29, err)
		}
	}
	verifyAll("redacted source with pending instance")
	// 活跃实例不得借助此豁免掩盖已清敏来源。
	exec(`UPDATE juhe_business.accounts SET deleted_at = NULL WHERE id = 'pending-instance'`)
	if err := accountsingleprotocol.Preflight(ctx, td.DB, options); err == nil || !strings.Contains(err.Error(), "pending-instance") {
		t.Fatalf("active instance with cleared source must fail: %v", err)
	}
	for _, verify := range []func() bool{
		func() bool {
			r, e := capabilitydomain.Verify(ctx, td.DB, capabilitydomain.Options{Secret: "test", Target: capdomain.TargetM2Cutover, Check: capabilitydomain.CheckPostflight})
			return e == nil && !r.Ready()
		},
		func() bool {
			r, e := capabilitydomain.VerifyRuleVersionV2(ctx, td.DB, capabilitydomain.V2UpgradeOptions{Secret: "test"})
			return e == nil && !r.Ready()
		},
	} {
		if !verify() {
			t.Fatal("active instance with cleared source must fail capability verification")
		}
	}
	exec(`UPDATE juhe_business.accounts SET deleted_at = '2026-02-01' WHERE id = 'pending-instance'`)

	// 合法重新授权：来源有正常连接与凭据，活跃实例清空完成标记并复用空信封。
	sealed, err := accountcrypto.EncryptJSON("test", map[string]any{"api_key": "r48-test", "supported_endpoint_modes": []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}})
	if err != nil {
		t.Fatalf("seal test source: %v", err)
	}
	exec(`INSERT INTO juhe_business.system_accounts (id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('sys-grantee-r48', 'sys-grantee-r48', 'sys-grantee-r48', 'user', 'active', 'x', '2026-01-01', '2026-01-01')`)
	exec(`INSERT INTO juhe_business.accounts (id, system_account_id, connection_driver_code, name, capability_domain, protocol_face, status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('source-live', 'sys-r48', 'gpt', 'source-live', 'chat', 'responses', 'active', $1, '2026-01-01', '2026-01-01', '2026-01-01')`, sealed)
	exec(`INSERT INTO juhe_business.account_connections (id, account_id, connection_preset_code, base_url, created_at, updated_at)
		VALUES ('conn-r48', 'source-live', 'gpt_openai_v1', 'https://example.invalid', '2026-01-01', '2026-01-01')`)
	exec(`INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode) VALUES ('conn-r48','chat_json'),('conn-r48','chat_sse'),('conn-r48','responses_json'),('conn-r48','responses_sse')`)
	exec(`INSERT INTO juhe_business.account_supported_models (account_id, id, upstream_model, created_at, updated_at)
		VALUES ('source-live', 'model-r48', 'model-r48', '2026-01-01', '2026-01-01')`)
	exec(`UPDATE juhe_business.accounts SET deleted_at = NULL, health_check_connection_id = 'conn-r48', health_check_supported_model_id = 'model-r48', health_check_endpoint_mode = 'responses_sse' WHERE id = 'source-live'`)
	exec(`INSERT INTO juhe_business.resource_authorizations (id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id, scope, status, created_by, created_at, updated_at)
		VALUES ('auth-live', 'account', 'source-live', 'sys-r48', 'sys-grantee-r48', 'use', 'active', 'sys-r48', '2026-01-01', '2026-01-01')`)
	exec(`INSERT INTO juhe_business.accounts (id, system_account_id, connection_driver_code, name, capability_domain, protocol_face, status, credentials_encrypted,
		authorization_instance_source_account_id, authorization_instance_authorization_id, deleted_at, deleted_data_cleared_at, created_at, updated_at)
		VALUES ('restored-instance', 'sys-grantee-r48', 'gpt', 'restored-instance', 'chat', 'responses', 'disabled', '', 'source-live', 'auth-live', '2026-01-01', '2026-02-01', '2026-01-01', '2026-02-01')`)
	exec(`UPDATE juhe_business.accounts SET status = 'active', deleted_at = NULL, deleted_data_cleared_at = NULL WHERE id = 'restored-instance'`)
	for _, credentials := range []string{"", "{}"} {
		exec(`UPDATE juhe_business.accounts SET credentials_encrypted = $1 WHERE id = 'restored-instance'`, credentials)
		verifyAll("restored instance empty envelope " + credentials)
	}
	// 同样的空凭据不放宽普通账户：来源空串必须阻断能力域核验。
	exec(`UPDATE juhe_business.accounts SET credentials_encrypted = '' WHERE id = 'source-live'`)
	r29, err := capabilitydomain.VerifyRuleVersionV2(ctx, td.DB, capabilitydomain.V2UpgradeOptions{Secret: "test"})
	if err != nil || r29.Ready() {
		t.Fatalf("ordinary empty credentials must fail revision 29: %+v err=%v", r29, err)
	}
	exec(`UPDATE juhe_business.accounts SET credentials_encrypted = $1 WHERE id = 'source-live'`, sealed)

	// 模拟存量已清敏行远多于待处理行的日常场景。保留所有旧索引与默认
	// planner 选项，验证首批候选的投影、过滤、排序与限制可一并命中。
	tx, err := td.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.accounts
		(id, system_account_id, connection_driver_code, name, capability_domain, protocol_face, status,
		 credentials_encrypted, deleted_at, deleted_data_cleared_at, created_at, updated_at)
		SELECT 'sample-' || i, 'sys-r48', 'gpt', '账户已删除', 'chat', 'responses', 'disabled', '',
		       '2026-01-01', CASE WHEN i <= 2048 THEN '2026-02-01' END, '2026-01-01', '2026-02-01'
		FROM generate_series(1, 2088) AS i`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `ANALYZE juhe_business.accounts`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF)
		SELECT id, deleted_at, updated_at FROM juhe_business.accounts
		WHERE deleted_at IS NOT NULL AND deleted_at <= $1 AND deleted_data_cleared_at IS NULL
		ORDER BY deleted_at ASC, updated_at ASC, id ASC LIMIT $2`, "2026-12-01", 20)
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		t.Log(line)
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !strings.Contains(plan.String(), "idx_accounts_deleted_redaction_pending") || strings.Contains(plan.String(), "Sort") {
		t.Fatalf("pending index cannot serve filter/order/limit: %s", plan.String())
	}
}
