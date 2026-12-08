// revision 41 账户协议单选步骤在 revision 42 多协议语义下的判据矩阵（PG）：
// Verify 在每次升级 postflight 对全库复核，必须是运行时合法写法的上界；Apply
// 只做加法式修复与词表清洗，不收窄账户已声明的多协议面 mode。
package main

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountsingleprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// TestRev41MultiProtocolVerifyAndApply 逐步加料验证：
//   - 凭据影子两种运行时写法都合法：协议编辑后 = 测试协议所属连接的 mode 集
//     （同族多协议即并集），凭据/Base URL 变更的 PATCH 与批量编辑后 = 测试协议
//     面能力集；通用中转跨协议族账户的影子 = 测试协议所属连接的 mode 集；
//   - 影子越界（缺测试协议面的 mode、或声明了账户未声明的 mode）阻断，并由
//     Apply 改写为测试协议面能力集，连接 mode 不动；
//   - 测试协议不在连接 mode 派生的支持协议集合内阻断，Apply 只补齐该协议面
//     能力集（只增不删）；
//   - 词表外 mode 不阻断 Preflight、阻断 Verify，Apply 只删词表外行；
//   - 授权实例行的 protocol_face / 检查形态是开通时拷贝、不随来源回写：
//     实例测试协议不同于来源测试协议、乃至来源事后收窄协议后不再支持该
//     协议，都不阻断；实例检查形态拷贝落在自身测试协议面能力集之外时阻断
//     并回落。
func TestRev41MultiProtocolVerifyAndApply(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := schema.EnsurePostgres(ctx, db)
		return err
	})
	ctx := context.Background()
	const secret = "rev42-matrix-secret"
	now := "2026-12-05T00:00:00Z"
	options := accountsingleprotocol.Options{Secret: secret}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := td.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	seal := func(modes ...string) string {
		t.Helper()
		sealed, err := accountcrypto.EncryptJSON(secret, map[string]any{
			"api_key": "sk-mp", "supported_endpoint_modes": modes,
		})
		if err != nil {
			t.Fatalf("加密测试凭据: %v", err)
		}
		return sealed
	}

	exec(`INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('sys-mp', 'sys-mp', 'mp', 'user', 'active', 'x', $1, $1)
		ON CONFLICT (id) DO NOTHING`, now)
	exec(`INSERT INTO juhe_business.vendors (id, code, name, created_at, updated_at) VALUES
		('ven-mp-gpt', 'gpt', 'GPT', $1, $1),
		('ven-mp-generic', 'generic', '通用中转', $1, $1)
		ON CONFLICT (code) DO NOTHING`, now)
	// pre-45 形状回拨：vendor_code 列已在 fresh 终态删除（revision 45 由升级
	// 链 DROP），rev41-44 存量形状仍带该列与一致性 CHECK，夹具补回（两列
	// 恒等同值）。
	exec(`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS vendor_code text`)
	exec(`ALTER TABLE juhe_business.accounts
		DROP CONSTRAINT IF EXISTS accounts_vendor_driver_consistency_check`)
	exec(`ALTER TABLE juhe_business.accounts
		ADD CONSTRAINT accounts_vendor_driver_consistency_check
		CHECK (vendor_code IS NOT NULL AND connection_driver_code = vendor_code)`)
	type seedConnection struct {
		id     string
		preset string
		modes  []string
	}
	// seed 写入一个 chat 账户：资源行软删除以绕过检查模型延迟约束；实例行
	// 凭据占位 {}、不带连接。healthConnID 为空时取首条连接。
	seed := func(id, vendor, face, healthMode, healthConnID, instanceSource, credentials string, connections ...seedConnection) {
		t.Helper()
		// 同一来源对同一被授权人只能有一条授权、每个授权只能有一个活跃实例：
		// 实例行各自配一条被授权人系统账户与授权记录。
		exec(`INSERT INTO juhe_business.system_accounts
			(id, username, display_name, role, status, password_hash, created_at, updated_at)
			VALUES ($1, $1, $1, 'user', 'active', 'x', $2, $2)
			ON CONFLICT (id) DO NOTHING`, "grantee-"+id, now)
		exec(`INSERT INTO juhe_business.resource_authorizations
			(id, resource_type, resource_id, resource_owner_system_account_id,
			 grantee_system_account_id, scope, status, created_by, created_at, updated_at)
			VALUES ($1, 'account', $2, 'sys-mp', $3, 'use', 'active', 'sys-mp', $4, $4)
			ON CONFLICT (id) DO NOTHING`, "auth-"+id, instanceSource, "grantee-"+id, now)
		exec(`INSERT INTO juhe_business.accounts
			(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
			 protocol_face, status, credentials_encrypted,
			 authorization_instance_source_account_id, authorization_instance_authorization_id,
			 deleted_at, created_at, updated_at)
			VALUES ($1, 'sys-mp', $2, $2, $1, 'chat', $3, 'active', $4,
				NULLIF($5, ''), CASE WHEN $5 = '' THEN NULL ELSE 'auth-' || $1 END,
				CASE WHEN $5 = '' THEN $6 ELSE NULL END, $6, $6)`,
			id, vendor, face, credentials, instanceSource, now)
		for _, connection := range connections {
			exec(`INSERT INTO juhe_business.account_connections
				(id, account_id, connection_preset_code, base_url, created_at, updated_at)
				VALUES ($1, $2, $3, 'https://example.invalid', $4, $4)`, connection.id, id, connection.preset, now)
			for _, mode := range connection.modes {
				exec(`INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode)
					VALUES ($1, $2)`, connection.id, mode)
			}
		}
		if len(connections) > 0 {
			if healthConnID == "" {
				healthConnID = connections[0].id
			}
			exec(`UPDATE juhe_business.accounts
				SET health_check_connection_id = $2, health_check_endpoint_mode = $3 WHERE id = $1`,
				id, healthConnID, healthMode)
			return
		}
		exec(`UPDATE juhe_business.accounts SET health_check_endpoint_mode = $2 WHERE id = $1`, id, healthMode)
	}
	readShadow := func(accountID string) []string {
		t.Helper()
		var sealed string
		if err := td.DB.QueryRowContext(ctx,
			`SELECT credentials_encrypted FROM juhe_business.accounts WHERE id = $1`, accountID).Scan(&sealed); err != nil {
			t.Fatalf("读取账户 %s 凭据: %v", accountID, err)
		}
		var payload map[string]any
		if err := accountcrypto.DecryptJSON(secret, sealed, &payload); err != nil {
			t.Fatalf("解密账户 %s 凭据: %v", accountID, err)
		}
		shadow := payload["supported_endpoint_modes"].([]any)
		modes := make([]string, 0, len(shadow))
		for _, item := range shadow {
			modes = append(modes, item.(string))
		}
		return modes
	}
	readModes := func(connectionID string) []string {
		t.Helper()
		rows, err := td.DB.QueryContext(ctx,
			`SELECT endpoint_mode FROM juhe_business.account_endpoint_modes
			 WHERE connection_id = $1 ORDER BY endpoint_mode`, connectionID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		modes := []string{}
		for rows.Next() {
			var mode string
			if err := rows.Scan(&mode); err != nil {
				t.Fatal(err)
			}
			modes = append(modes, mode)
		}
		return modes
	}
	readHealthMode := func(accountID string) string {
		t.Helper()
		var mode sql.NullString
		if err := td.DB.QueryRowContext(ctx,
			`SELECT health_check_endpoint_mode FROM juhe_business.accounts WHERE id = $1`, accountID).Scan(&mode); err != nil {
			t.Fatalf("读取账户 %s 检查形态: %v", accountID, err)
		}
		return mode.String
	}
	assertModes := func(label string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s mode = %v, want %v", label, got, want)
		}
	}
	expectVerifyPass := func(stage string) {
		t.Helper()
		if err := accountsingleprotocol.Verify(ctx, td.DB, options); err != nil {
			t.Fatalf("%s: Verify 应通过: %v", stage, err)
		}
	}
	expectVerifyBlocked := func(accountID, keyword string) {
		t.Helper()
		err := accountsingleprotocol.Verify(ctx, td.DB, options)
		if err == nil || !strings.Contains(err.Error(), accountID) || !strings.Contains(err.Error(), keyword) {
			t.Fatalf("Verify 应以账户 %s 的「%s」问题阻断，got: %v", accountID, keyword, err)
		}
	}
	// expectApply 断言本次 Apply 只产生 want 列出的写入，且其后 Verify 通过。
	expectApply := func(want accountsingleprotocol.Report) {
		t.Helper()
		report, err := accountsingleprotocol.Apply(ctx, td.DB, options)
		if err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if report.ScannedAccounts != want.ScannedAccounts || report.FacesBackfilled != want.FacesBackfilled ||
			report.InstanceInherited != want.InstanceInherited || report.ModeRowsDeleted != want.ModeRowsDeleted ||
			report.ModeRowsInserted != want.ModeRowsInserted || report.CredentialShadowsRewritten != want.CredentialShadowsRewritten ||
			report.HealthCheckModesMoved != want.HealthCheckModesMoved || report.ConstraintRebuilt != want.ConstraintRebuilt ||
			report.NotNullSet != want.NotNullSet || len(report.Failures) != 0 {
			t.Fatalf("Apply 报告 = %+v, want %+v", report, want)
		}
		expectVerifyPass("Apply 后")
	}

	chatPair := []string{"chat_json", "chat_sse"}
	responsesPair := []string{"responses_json", "responses_sse"}
	gptFaces := []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}
	messagesTrio := []string{"message_token_counting", "messages_json", "messages_sse"}

	// 基线：全部是运行时合法终态。
	seed("acc-mp-union", "gpt", "responses", "responses_sse", "", "", seal(gptFaces...),
		seedConnection{"conn-mp-union", "gpt_openai_v1", gptFaces})
	seed("acc-mp-face", "gpt", "responses", "responses_sse", "", "", seal(responsesPair...),
		seedConnection{"conn-mp-face", "gpt_openai_v1", gptFaces})
	seed("acc-mp-generic", "generic", "chat_completions", "chat_sse", "conn-mp-generic-openai", "", seal(chatPair...),
		seedConnection{"conn-mp-generic-openai", "generic_openai_v1", chatPair},
		seedConnection{"conn-mp-generic-anthropic", "generic_anthropic_v1", messagesTrio})
	seed("acc-mp-src", "gpt", "chat_completions", "chat_sse", "", "", seal(gptFaces...),
		seedConnection{"conn-mp-src", "gpt_openai_v1", gptFaces})
	seed("acc-mp-inst", "gpt", "responses", "responses_sse", "", "acc-mp-src", "{}")

	if err := accountsingleprotocol.Preflight(ctx, td.DB, options); err != nil {
		t.Fatalf("基线 Preflight: %v", err)
	}
	expectVerifyPass("基线")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 5})

	// 影子缺测试协议面的 mode（2026-12-05 生产 1005 个账户的形态）：阻断并改写，
	// 四 mode 连接声明不动。
	seed("acc-mp-stale", "gpt", "responses", "responses_sse", "", "", seal(chatPair...),
		seedConnection{"conn-mp-stale", "gpt_openai_v1", gptFaces})
	expectVerifyBlocked("acc-mp-stale", "影子")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 6, CredentialShadowsRewritten: 1})
	assertModes("acc-mp-stale 连接", readModes("conn-mp-stale"), gptFaces)
	assertModes("acc-mp-stale 影子", readShadow("acc-mp-stale"), responsesPair)

	// 影子声明了账户未声明的 mode：阻断并改写为测试协议面能力集。
	seed("acc-mp-over", "gpt", "chat_completions", "chat_sse", "", "", seal(gptFaces...),
		seedConnection{"conn-mp-over", "gpt_openai_v1", chatPair})
	expectVerifyBlocked("acc-mp-over", "影子")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 7, CredentialShadowsRewritten: 1})
	assertModes("acc-mp-over 影子", readShadow("acc-mp-over"), chatPair)

	// 测试协议不在连接声明的支持协议集合内：阻断；Apply 只补齐该协议面能力集。
	seed("acc-mp-unsupported", "gpt", "responses", "responses_sse", "", "", seal(responsesPair...),
		seedConnection{"conn-mp-unsupported", "gpt_openai_v1", chatPair})
	expectVerifyBlocked("acc-mp-unsupported", "不在支持协议集合")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 8, ModeRowsInserted: 2})
	assertModes("acc-mp-unsupported 连接", readModes("conn-mp-unsupported"), gptFaces)

	// 词表外 mode：Preflight 放行（Apply 可清洗）、Verify 阻断；Apply 只删词表外
	// 行，同连接上的多协议面声明保留，并集影子不动。
	seed("acc-mp-foreign", "gpt", "chat_completions", "chat_sse", "", "", seal(gptFaces...),
		seedConnection{"conn-mp-foreign", "gpt_openai_v1", append(slices.Clone(gptFaces), "images_json")})
	if err := accountsingleprotocol.Preflight(ctx, td.DB, options); err != nil {
		t.Fatalf("词表外 mode 不应阻断 Preflight: %v", err)
	}
	expectVerifyBlocked("acc-mp-foreign", "词表外")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 9, ModeRowsDeleted: 1})
	assertModes("acc-mp-foreign 连接", readModes("conn-mp-foreign"), gptFaces)
	assertModes("acc-mp-foreign 影子", readShadow("acc-mp-foreign"), gptFaces)

	// 实例检查形态拷贝落在实例自身测试协议面能力集之外：阻断并回落到自身
	// 测试协议的 SSE 形态。
	seed("acc-mp-inst-health", "gpt", "chat_completions", "responses_sse", "", "acc-mp-src", "{}")
	expectVerifyBlocked("acc-mp-inst-health", "检查形态")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 10, HealthCheckModesMoved: 1})
	if mode := readHealthMode("acc-mp-inst-health"); mode != "chat_sse" {
		t.Fatalf("acc-mp-inst-health 检查形态 = %q, want chat_sse", mode)
	}

	// 来源事后收窄协议（运行时协议编辑会同步影子）：实例 protocol_face 与检查
	// 形态不随来源回写，实例测试协议已不在来源支持协议集合内也不阻断，Apply
	// 对实例行零写入。
	exec(`DELETE FROM juhe_business.account_endpoint_modes
		WHERE connection_id = 'conn-mp-src' AND endpoint_mode IN ('responses_json', 'responses_sse')`)
	exec(`UPDATE juhe_business.accounts SET credentials_encrypted = $1 WHERE id = 'acc-mp-src'`, seal(chatPair...))
	expectVerifyPass("来源收窄协议后")
	expectApply(accountsingleprotocol.Report{ScannedAccounts: 10})
	if mode := readHealthMode("acc-mp-inst"); mode != "responses_sse" {
		t.Fatalf("来源收窄后实例检查形态应保持开通时拷贝, got %q", mode)
	}
}
