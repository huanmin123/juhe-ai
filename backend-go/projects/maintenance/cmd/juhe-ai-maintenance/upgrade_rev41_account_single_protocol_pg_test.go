// revision 41 账户协议单选（account-single-protocol）的 PG 端到端测试
// （PLAN-20261201T020000000Z「数据处理策略」验收项）：在同一隔离库上把
// accounts 回拨为 pre-41 形状（protocol_face 可空 + 四面 CHECK），播种 chat
// 多面账户、anthropic 单面账户、生产形态的授权实例（没有连接行）、五域账户
// 与已锁定账户；Preflight 对无连接 chat 账户零写入阻断，清理后 Apply 单事务
// 收敛（face 回填、词表外 mode 清洗、越界凭据影子改写、检查形态回落、九值约束
// 重建 + SET NOT NULL），多协议面声明不被收窄，重复 Apply 零写入，
// Satisfied/Verify 通过，NULL face 被 NOT NULL 拒绝。revision 42 多协议语义的
// Verify/Apply 判据矩阵见 TestRev41MultiProtocolVerifyAndApply。
package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestRev41AccountSingleProtocol(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := schema.EnsurePostgres(ctx, db)
		return err
	})
	ctx := context.Background()
	// findUpgradeStep 以固定 secret 构造注册表闭包，凭据信封必须用同一
	// secret 加密（步骤闭包捕获构造时的 secret，env.Secret 不参与）。
	const secret = "rev39-secret"
	now := "2026-12-01T00:00:00Z"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := td.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	seal := func(payload map[string]any) string {
		t.Helper()
		sealed, err := accountcrypto.EncryptJSON(secret, payload)
		if err != nil {
			t.Fatalf("加密测试凭据: %v", err)
		}
		return sealed
	}

	// (0) pre-41 形状：fresh 建表已是 rev41 终态（NOT NULL + 九值），回拨为
	// revision 40 留下的可空列 + 四面 CHECK。revision 45 起 fresh 终态另删除
	// 了 vendor_code 列，rev41 执行时点形状仍带该列与一致性 CHECK，一并补回
	// （两列恒等同值）。
	exec(`ALTER TABLE juhe_business.accounts ALTER COLUMN protocol_face DROP NOT NULL`)
	exec(`ALTER TABLE juhe_business.accounts DROP CONSTRAINT ` + accountProtocolFaceConstraint)
	exec(`ALTER TABLE juhe_business.accounts ADD CONSTRAINT ` + accountProtocolFaceConstraint +
		` CHECK (protocol_face IN ('chat_completions','responses','messages','generate_content'))`)
	exec(`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS vendor_code text`)
	exec(`ALTER TABLE juhe_business.accounts
		DROP CONSTRAINT IF EXISTS accounts_vendor_driver_consistency_check`)
	exec(`ALTER TABLE juhe_business.accounts
		ADD CONSTRAINT accounts_vendor_driver_consistency_check
		CHECK (vendor_code IS NOT NULL AND connection_driver_code = vendor_code)`)

	exec(`INSERT INTO juhe_business.system_accounts
		(id, username, display_name, role, status, password_hash, created_at, updated_at)
		VALUES ('sys-rev41', 'sys-rev41', 'rev41', 'user', 'active', 'x', $1, $1),
			('sys-rev41-b', 'sys-rev41-b', 'rev41 b', 'user', 'active', 'x', $1, $1)
		ON CONFLICT (id) DO NOTHING`, now)
	exec(`INSERT INTO juhe_business.vendors (id, code, name, created_at, updated_at) VALUES
		('ven-rev41-gpt', 'gpt', 'GPT', $1, $1),
		('ven-rev41-anthropic', 'anthropic', 'Anthropic', $1, $1),
		('ven-rev41-xai', 'xai', 'xAI', $1, $1)
		ON CONFLICT (code) DO NOTHING`, now)

	gptShadow := []string{"chat_json", "chat_sse", "responses_json", "responses_sse"}
	anthropicShadow := []string{"message_token_counting", "messages_json", "messages_sse"}
	// ⑤ xai 影子缺 chat_sse（越界：不覆盖测试协议面能力集），由 Apply 改写。
	xaiShadow := []string{"chat_json"}
	gptSealed := seal(map[string]any{"api_key": "sk-rev41-gpt", "supported_endpoint_modes": gptShadow})
	anthropicSealed := seal(map[string]any{"api_key": "sk-rev41-anthropic", "supported_endpoint_modes": anthropicShadow})
	xaiSealed := seal(map[string]any{"api_key": "sk-rev41-xai", "supported_endpoint_modes": xaiShadow})

	exec(`INSERT INTO juhe_business.resource_authorizations
		(id, resource_type, resource_id, resource_owner_system_account_id,
		 grantee_system_account_id, scope, status, created_by, created_at, updated_at)
		VALUES ('auth-rev41', 'account', 'acc-rev41-gpt', 'sys-rev41',
		 'sys-rev41', 'use', 'active', 'sys-rev41', $1, $1),
			('auth-rev41-a', 'account', 'acc-rev41-anthropic', 'sys-rev41',
		 'sys-rev41', 'use', 'active', 'sys-rev41', $1, $1),
			('auth-rev41-locked', 'account', 'acc-rev41-gpt', 'sys-rev41',
		 'sys-rev41-b', 'use', 'active', 'sys-rev41', $1, $1)`, now)

	// ① gpt chat 多面账户（face NULL、四 mode、影子四值、检查形态
	// responses_sse）；② anthropic 单面账户（face NULL、三 mode）；③ 授权实例
	// 三行：③a gpt 实例、③b anthropic 实例按生产形态播种（开通链只写 accounts
	// 行：没有 account_connections、health_check_connection_id 为空、凭据占位
	// {}、自持一份开通时复制的来源检查形态）；③a 的 id 排在来源 ① 之后，③b
	// 的 id 排在来源 ② 之前——来源解析不得依赖扫描顺序；③c gpt 实例是 face
	// 已为 chat_completions 的 rev40 形态、检查形态拷贝陈旧，且自带四 mode
	// 连接行（造数/历史形态；实例不做 mode 写入，本地连接 mode 原样保留）；
	// ④ video 五域账户（face NULL）；⑤ 已锁定 chat_completions 的 xai 账户，
	// 连接带一条 preset 词表外 mode（images_json），影子缺 chat_sse；⑥ 无连接
	// chat 账户（Preflight 负例）。非实例账户软删除以绕过检查模型延迟约束（本
	// 测试不关心健康引用）。
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
		 protocol_face, status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev41-gpt', 'sys-rev41', 'gpt', 'gpt', 'rev41 gpt', 'chat',
		 NULL, 'active', $1, $2, $2, $2)`, gptSealed, now)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
		 protocol_face, status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev41-anthropic', 'sys-rev41', 'anthropic', 'anthropic', 'rev41 anthropic', 'chat',
		 NULL, 'active', $1, $2, $2, $2)`, anthropicSealed, now)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
		 protocol_face, status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev41-video', 'sys-rev41', 'gpt', 'gpt', 'rev41 video', 'video',
		 NULL, 'active', '{}', $1, $1, $1)`, now)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
		 protocol_face, status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev41-xai', 'sys-rev41', 'xai', 'xai', 'rev41 xai', 'chat',
		 'chat_completions', 'active', $1, $2, $2, $2)`, xaiSealed, now)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
		 protocol_face, status, credentials_encrypted, deleted_at, created_at, updated_at)
		VALUES ('acc-rev41-noconn', 'sys-rev41', 'gpt', 'gpt', 'rev41 no conn', 'chat',
		 NULL, 'active', '{}', $1, $1, $1)`, now)
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, vendor_code, connection_driver_code, name, capability_domain,
		 protocol_face, status, credentials_encrypted,
		 authorization_instance_source_account_id, authorization_instance_authorization_id,
		 created_at, updated_at)
		VALUES ('acc-rev41-inst', 'sys-rev41', 'gpt', 'gpt', 'rev41 instance', 'chat',
		 NULL, 'active', '{}', 'acc-rev41-gpt', 'auth-rev41', $1, $1),
			('acc-rev41-ainst', 'sys-rev41', 'anthropic', 'anthropic', 'rev41 anthropic instance', 'chat',
		 NULL, 'active', '{}', 'acc-rev41-anthropic', 'auth-rev41-a', $1, $1),
			('acc-rev41-inst-locked', 'sys-rev41-b', 'gpt', 'gpt', 'rev41 locked instance', 'chat',
		 'chat_completions', 'active', '{}', 'acc-rev41-gpt', 'auth-rev41-locked', $1, $1)`, now)

	exec(`INSERT INTO juhe_business.account_connections
		(id, account_id, connection_preset_code, base_url, created_at, updated_at) VALUES
		('conn-rev41-gpt', 'acc-rev41-gpt', 'gpt_openai_v1', 'https://example.invalid', $1, $1),
		('conn-rev41-anthropic', 'acc-rev41-anthropic', 'anthropic_v1', 'https://example.invalid', $1, $1),
		('conn-rev41-xai', 'acc-rev41-xai', 'xai_openai_v1', 'https://example.invalid', $1, $1),
		('conn-rev41-inst-locked', 'acc-rev41-inst-locked', 'gpt_openai_v1', 'https://example.invalid', $1, $1)`, now)

	seedModes := func(connectionID string, modes ...string) {
		t.Helper()
		for _, mode := range modes {
			exec(`INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode)
				VALUES ($1, $2)`, connectionID, mode)
		}
	}
	seedModes("conn-rev41-gpt", gptShadow...)
	seedModes("conn-rev41-anthropic", anthropicShadow...)
	seedModes("conn-rev41-xai", append(xaiShadow, "images_json")...)
	seedModes("conn-rev41-inst-locked", gptShadow...)

	exec(`UPDATE juhe_business.accounts
		SET health_check_connection_id = 'conn-rev41-gpt', health_check_endpoint_mode = 'responses_sse'
		WHERE id = 'acc-rev41-gpt'`)
	exec(`UPDATE juhe_business.accounts
		SET health_check_connection_id = 'conn-rev41-anthropic', health_check_endpoint_mode = 'messages_sse'
		WHERE id = 'acc-rev41-anthropic'`)
	// 生产形态实例只自持检查形态拷贝（health_check_connection_id 保持 NULL），
	// 与开通链 INSERT 的列集一致；③c 自带连接行指向自己的连接。
	exec(`UPDATE juhe_business.accounts
		SET health_check_endpoint_mode = 'responses_sse'
		WHERE id IN ('acc-rev41-inst', 'acc-rev41-inst-locked')`)
	exec(`UPDATE juhe_business.accounts
		SET health_check_connection_id = 'conn-rev41-inst-locked'
		WHERE id = 'acc-rev41-inst-locked'`)
	exec(`UPDATE juhe_business.accounts
		SET health_check_endpoint_mode = 'messages_json'
		WHERE id = 'acc-rev41-ainst'`)
	exec(`UPDATE juhe_business.accounts
		SET health_check_connection_id = 'conn-rev41-xai', health_check_endpoint_mode = 'chat_sse'
		WHERE id = 'acc-rev41-xai'`)
	exec(`UPDATE juhe_business.accounts
		SET health_check_endpoint_mode = 'video_create'
		WHERE id = 'acc-rev41-video'`)

	step := findUpgradeStep(t, td.DSN, accountSingleProtocolStepID)
	env := upgradepipeline.Env{PrimaryDSN: td.DSN, Secret: secret}

	// (1) Preflight 负例：无连接行的 chat NULL-face 账户阻断且零写入。
	err := step.Preflight(ctx, env)
	if err == nil {
		t.Fatal("无连接 chat 账户应让 Preflight 失败")
	}
	if !strings.Contains(err.Error(), "chat_connection_missing") || !strings.Contains(err.Error(), "acc-rev41-noconn") {
		t.Fatalf("Preflight 错误缺少可归因分类/账户 ID: %v", err)
	}
	var nullFaces, modeRows int
	if err := td.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.accounts WHERE protocol_face IS NULL`).Scan(&nullFaces); err != nil {
		t.Fatalf("统计 NULL face: %v", err)
	}
	if nullFaces != 6 {
		t.Fatalf("Preflight 后 NULL face 行数 = %d, want 6（零写入）", nullFaces)
	}
	if err := td.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.account_endpoint_modes`).Scan(&modeRows); err != nil {
		t.Fatalf("统计 mode 行: %v", err)
	}
	if modeRows != 13 {
		t.Fatalf("Preflight 后 mode 行数 = %d, want 13（零写入）", modeRows)
	}
	var preDef string
	if err := td.DB.QueryRowContext(ctx, `SELECT pg_get_constraintdef(c.oid)
		FROM pg_constraint AS c
		JOIN pg_class AS r ON r.oid = c.conrelid
		JOIN pg_namespace AS n ON n.oid = r.relnamespace
		WHERE n.nspname = 'juhe_business' AND r.relname = 'accounts' AND c.conname = $1`,
		accountProtocolFaceConstraint).Scan(&preDef); err != nil {
		t.Fatalf("读取 pre-41 约束: %v", err)
	}
	if strings.Contains(preDef, "video") {
		t.Fatalf("Preflight 不应改写约束（仍应为四面词表）: %s", preDef)
	}

	// 清理负例账户后 Preflight 通过。
	exec(`DELETE FROM juhe_business.accounts WHERE id = 'acc-rev41-noconn'`)
	if err := step.Preflight(ctx, env); err != nil {
		t.Fatalf("清理后 Preflight 应通过: %v", err)
	}

	// (2) Apply：单事务收敛，detail 计数逐项断言。modeRowsDeleted = ⑤ 连接上的
	// 词表外 images_json 一行（① 与 ③c 的四 mode 是词表内的多协议面声明，不删）；
	// modeRowsInserted = ⑤ 补齐测试协议面能力集缺的 chat_sse；凭据影子改写一行
	// = ⑤（缺 chat_sse，越界；① 的四值影子覆盖 chat 对且不越出已声明 mode，
	// 原样保留）；检查形态回落三行 = ① 来源 + ③a/③c 两个 gpt 实例的陈旧拷贝
	// （③b anthropic 实例拷贝已在集合内）。
	detail, err := step.Apply(ctx, env)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	wantDetail := map[string]any{
		"scannedAccounts":            7,
		"facesBackfilled":            5,
		"instanceInherited":          2,
		"modeRowsDeleted":            int64(1),
		"modeRowsInserted":           int64(1),
		"credentialShadowsRewritten": int64(1),
		"healthCheckModesMoved":      int64(3),
		"constraintRebuilt":          true,
		"notNullSet":                 true,
		"failures":                   0,
	}
	for key, want := range wantDetail {
		if got := detail[key]; got != want {
			t.Fatalf("Apply detail[%s] = %v (%T), want %v (%T)", key, got, got, want, want)
		}
	}

	// (3) 逐账户终态断言：① chat_completions（已声明 mode 支持的首个声明协议）
	// + 四 mode 原样保留 + 检查形态回落 chat_sse；② messages + 三 mode 保留；
	// ③ 继承 chat_completions；④ video；⑤ 只删词表外 mode。
	readFace := func(accountID string) string {
		t.Helper()
		var face string
		if err := td.DB.QueryRowContext(ctx,
			`SELECT protocol_face FROM juhe_business.accounts WHERE id = $1`, accountID).Scan(&face); err != nil {
			t.Fatalf("读取账户 %s protocol_face: %v", accountID, err)
		}
		return face
	}
	readModes := func(connectionID string) []string {
		t.Helper()
		rows, err := td.DB.QueryContext(ctx,
			`SELECT endpoint_mode FROM juhe_business.account_endpoint_modes
			 WHERE connection_id = $1 ORDER BY endpoint_mode`, connectionID)
		if err != nil {
			t.Fatalf("读取连接 %s mode: %v", connectionID, err)
		}
		defer rows.Close()
		modes := []string{}
		for rows.Next() {
			var mode string
			if err := rows.Scan(&mode); err != nil {
				t.Fatalf("读取连接 %s mode 行: %v", connectionID, err)
			}
			modes = append(modes, mode)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("遍历连接 %s mode: %v", connectionID, err)
		}
		return modes
	}
	assertModes := func(label, connectionID string, want ...string) {
		t.Helper()
		got := readModes(connectionID)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s mode = %v, want %v", label, got, want)
		}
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

	if face := readFace("acc-rev41-gpt"); face != "chat_completions" {
		t.Fatalf("① face = %q, want chat_completions", face)
	}
	assertModes("①", "conn-rev41-gpt", gptShadow...)
	if mode := readHealthMode("acc-rev41-gpt"); mode != "chat_sse" {
		t.Fatalf("① 检查形态 = %q, want chat_sse", mode)
	}
	if face := readFace("acc-rev41-anthropic"); face != "messages" {
		t.Fatalf("② face = %q, want messages", face)
	}
	assertModes("②", "conn-rev41-anthropic", "message_token_counting", "messages_json", "messages_sse")
	if face := readFace("acc-rev41-inst"); face != "chat_completions" {
		t.Fatalf("③a 授权实例应继承 chat_completions, got %q", face)
	}
	if mode := readHealthMode("acc-rev41-inst"); mode != "chat_sse" {
		t.Fatalf("③a 实例自身检查形态拷贝应回落 chat_sse, got %q", mode)
	}
	if face := readFace("acc-rev41-ainst"); face != "messages" {
		t.Fatalf("③b 来源排在实例之后的授权实例应继承 messages, got %q", face)
	}
	if mode := readHealthMode("acc-rev41-ainst"); mode != "messages_json" {
		t.Fatalf("③b 实例检查形态拷贝已在集合内应保持 messages_json, got %q", mode)
	}
	if face := readFace("acc-rev41-inst-locked"); face != "chat_completions" {
		t.Fatalf("③c face 已非空的实例应保持 chat_completions, got %q", face)
	}
	if mode := readHealthMode("acc-rev41-inst-locked"); mode != "chat_sse" {
		t.Fatalf("③c face 已非空实例的陈旧检查形态拷贝应回落 chat_sse, got %q", mode)
	}
	assertModes("③c", "conn-rev41-inst-locked", gptShadow...)
	// 生产形态实例始终没有连接行、凭据占位不动（升级不为实例补连接，也不改写
	// 空信封）；③c 实例行不做 mode 写入，自带连接的四 mode 原样保留。
	var productionInstanceConnections, legacyInstanceConnections int
	if err := td.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.account_connections
		 WHERE account_id IN ('acc-rev41-inst', 'acc-rev41-ainst')`).Scan(&productionInstanceConnections); err != nil {
		t.Fatalf("统计实例连接行: %v", err)
	}
	if productionInstanceConnections != 0 {
		t.Fatalf("生产形态授权实例连接行数 = %d, want 0", productionInstanceConnections)
	}
	if err := td.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.account_connections
		 WHERE account_id = 'acc-rev41-inst-locked'`).Scan(&legacyInstanceConnections); err != nil {
		t.Fatalf("统计 ③c 连接行: %v", err)
	}
	if legacyInstanceConnections != 1 {
		t.Fatalf("③c 自带连接行数 = %d, want 1", legacyInstanceConnections)
	}
	for _, instanceID := range []string{"acc-rev41-inst", "acc-rev41-ainst", "acc-rev41-inst-locked"} {
		var sealed string
		if err := td.DB.QueryRowContext(ctx,
			`SELECT credentials_encrypted FROM juhe_business.accounts WHERE id = $1`, instanceID).Scan(&sealed); err != nil {
			t.Fatalf("读取实例 %s 凭据: %v", instanceID, err)
		}
		if sealed != "{}" {
			t.Fatalf("实例 %s 凭据占位应保持 {}, got %q", instanceID, sealed)
		}
	}
	if face := readFace("acc-rev41-video"); face != "video" {
		t.Fatalf("④ 五域账户 face = %q, want video", face)
	}
	if face := readFace("acc-rev41-xai"); face != "chat_completions" {
		t.Fatalf("⑤ 已锁定账户 face 不应变化: %q", face)
	}
	assertModes("⑤", "conn-rev41-xai", "chat_json", "chat_sse")

	// 凭据影子：① 的四值影子覆盖测试协议 chat 对且不越出已声明 mode，原样
	// 保留；⑤ 越界影子改写为 chat 对。其余凭据键原样保留。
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
		if payload["api_key"] != "sk-rev41-"+strings.TrimPrefix(accountID, "acc-rev41-") {
			t.Fatalf("账户 %s 凭据其余键应原样保留: %v", accountID, payload["api_key"])
		}
		shadow, ok := payload["supported_endpoint_modes"].([]any)
		if !ok {
			t.Fatalf("账户 %s 凭据影子不是数组: %v", accountID, payload["supported_endpoint_modes"])
		}
		modes := make([]string, 0, len(shadow))
		for _, item := range shadow {
			modes = append(modes, item.(string))
		}
		return modes
	}
	if got := readShadow("acc-rev41-gpt"); strings.Join(got, ",") != strings.Join(gptShadow, ",") {
		t.Fatalf("① 凭据影子应保持四值, got %v", got)
	}
	if got := readShadow("acc-rev41-xai"); strings.Join(got, ",") != "chat_json,chat_sse" {
		t.Fatalf("⑤ 凭据影子 = %v, want [chat_json chat_sse]", got)
	}

	// (4) 列 NOT NULL + 九值具名约束。
	var nullable, constraintDef string
	if err := td.DB.QueryRowContext(ctx, `SELECT is_nullable
		FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
		  AND column_name = 'protocol_face'`).Scan(&nullable); err != nil {
		t.Fatalf("读取 protocol_face 可空性: %v", err)
	}
	if nullable != "NO" {
		t.Fatalf("revision 41 后 protocol_face 应 NOT NULL，got nullable=%s", nullable)
	}
	if err := td.DB.QueryRowContext(ctx, `SELECT pg_get_constraintdef(c.oid)
		FROM pg_constraint AS c
		JOIN pg_class AS r ON r.oid = c.conrelid
		JOIN pg_namespace AS n ON n.oid = r.relnamespace
		WHERE n.nspname = 'juhe_business' AND r.relname = 'accounts' AND c.conname = $1`,
		accountProtocolFaceConstraint).Scan(&constraintDef); err != nil {
		t.Fatalf("读取契约约束: %v", err)
	}
	for _, face := range []string{"chat_completions", "responses", "messages", "generate_content", "video", "audio", "image", "embedding", "rerank"} {
		if !strings.Contains(constraintDef, "'"+face+"'") {
			t.Fatalf("契约约束定义缺九值之一 %q: %s", face, constraintDef)
		}
	}
	// 与 fresh 建表内联 CHECK 的 pg_get_constraintdef 逐字一致（形状指纹
	// 对齐的硬验收：约束名之外的列/约束定义必须同文）。
	exec(`CREATE TABLE juhe_business._rev41_fresh_probe (
		protocol_face text NOT NULL CHECK (protocol_face IN
			('chat_completions','responses','messages','generate_content','video','audio','image','embedding','rerank'))
	)`)
	var freshDef string
	if err := td.DB.QueryRowContext(ctx, `SELECT pg_get_constraintdef(c.oid)
		FROM pg_constraint AS c
		JOIN pg_class AS r ON r.oid = c.conrelid
		JOIN pg_namespace AS n ON n.oid = r.relnamespace
		WHERE n.nspname = 'juhe_business' AND r.relname = '_rev41_fresh_probe'
		  AND c.conname = '_rev41_fresh_probe_protocol_face_check'`).Scan(&freshDef); err != nil {
		t.Fatalf("读取 fresh 内联 CHECK 定义: %v", err)
	}
	if constraintDef != freshDef {
		t.Fatalf("迁移重建约束定义与 fresh 内联不同文:\n迁移: %s\nfresh: %s", constraintDef, freshDef)
	}
	exec(`DROP TABLE juhe_business._rev41_fresh_probe`)

	// (5) 幂等：再次 Apply 零写入（扫描计数除外），Satisfied/Verify 通过。
	detail, err = step.Apply(ctx, env)
	if err != nil {
		t.Fatalf("重复 Apply: %v", err)
	}
	for _, key := range []string{"facesBackfilled", "instanceInherited"} {
		if got := detail[key]; got != 0 {
			t.Fatalf("重复 Apply detail[%s] = %v, want 0", key, got)
		}
	}
	for _, key := range []string{"modeRowsDeleted", "modeRowsInserted", "credentialShadowsRewritten", "healthCheckModesMoved"} {
		if got := detail[key]; got != int64(0) {
			t.Fatalf("重复 Apply detail[%s] = %v, want 0", key, got)
		}
	}
	if detail["constraintRebuilt"] != false || detail["notNullSet"] != false {
		t.Fatalf("重复 Apply 应零 DDL 写入: %v", detail)
	}
	satisfied, err := step.Satisfied(ctx, env)
	if err != nil || !satisfied {
		t.Fatalf("收敛后 Satisfied 应为真（err=%v satisfied=%v）", err, satisfied)
	}
	if err := step.Verify(ctx, env); err != nil {
		t.Fatalf("收敛后 Verify: %v", err)
	}

	// (6) NULL face 被 NOT NULL 拒绝。
	if _, err := td.DB.ExecContext(ctx,
		`UPDATE juhe_business.accounts SET protocol_face = NULL WHERE id = 'acc-rev41-gpt'`); err == nil {
		t.Fatal("revision 41 后 protocol_face NULL 应被 NOT NULL 拒绝")
	}
}
