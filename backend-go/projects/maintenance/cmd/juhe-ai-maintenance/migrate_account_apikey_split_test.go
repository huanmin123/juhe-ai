package main

// migrate-account-apikey-split CLI 测试：用法门禁（exit 2）与真实 PG 端到端
// （pgtestkit 门控：默认跳过，设 JUHE_AI_TEST_EXTERNAL=1 连真实 PostgreSQL）。
// 端到端覆盖 dry-run manifest 唯一写入、缺密钥失败、apply 门禁与拆分落库、
// 幂等重跑；夹具不带 account_api_key_runtime_states（rev46 终态），顺带覆盖
// 运行态标注表缺席路径。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// cliConnectionRowID / cliEntryMappingRowID 按迁移与 gateway 的确定性派生口径
// 复算期望行 ID（sha256 前 12 字节 hex 前缀），用于 CLI 端到端断言。
func cliConnectionRowID(accountID, preset string) string {
	sum := sha256.Sum256([]byte(accountID + "\x00" + preset))
	return "conn-" + hex.EncodeToString(sum[:12])
}

func cliEntryMappingRowID(accountID, sourceModel, sourceFamily string) string {
	sum := sha256.Sum256([]byte(accountID + "\x00" + sourceModel + "\x00" + sourceFamily))
	return "entmap-" + hex.EncodeToString(sum[:12])
}

const accountAPIKeySplitCLIFixtureDDL = `
CREATE SCHEMA juhe_business;
SET search_path = juhe_business;
CREATE TABLE accounts (
  id TEXT PRIMARY KEY,
  system_account_id TEXT NOT NULL,
  connection_driver_code TEXT NOT NULL DEFAULT 'single_protocol',
  name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  credentials_encrypted TEXT NOT NULL,
  credential_fingerprint TEXT NOT NULL DEFAULT '',
  credential_mask TEXT NOT NULL DEFAULT '',
  proxy_profile_id TEXT,
  proxy_pool_id TEXT,
  concurrency_limit INTEGER NOT NULL DEFAULT 10,
  rpm_limit INTEGER NOT NULL DEFAULT -1,
  priority INTEGER NOT NULL DEFAULT 100,
  super_priority_enabled INTEGER NOT NULL DEFAULT 0,
  fallback_enabled INTEGER NOT NULL DEFAULT 0,
  schedulable INTEGER NOT NULL DEFAULT 1,
  availability_schedule_json TEXT,
  availability_schedule_gate INTEGER,
  notes TEXT,
  account_expires_at TEXT,
  background_probe_enabled INTEGER NOT NULL DEFAULT 0,
  temporary_unavailable_continuous_probe_enabled INTEGER NOT NULL DEFAULT 0,
  expedited_recovery_enabled INTEGER NOT NULL DEFAULT 0,
  capability_domain TEXT NOT NULL DEFAULT 'chat',
  protocol_face TEXT NOT NULL DEFAULT 'chat_completions',
  health_check_connection_id TEXT,
  health_check_supported_model_id TEXT,
  health_check_endpoint_mode TEXT,
  balance_query_enabled INTEGER NOT NULL DEFAULT 0,
  balance_query_config_json TEXT NOT NULL DEFAULT '{}',
  authorization_instance_source_account_id TEXT,
  authorization_instance_authorization_id TEXT,
  config_revision INTEGER NOT NULL DEFAULT 1,
  deleted_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE account_connections (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  connection_preset_code TEXT NOT NULL,
  protocol_surface_code TEXT,
  base_url TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE account_endpoint_modes (
  connection_id TEXT NOT NULL,
  endpoint_mode TEXT NOT NULL,
  PRIMARY KEY (connection_id, endpoint_mode)
);
CREATE TABLE account_supported_models (
  account_id TEXT NOT NULL,
  id TEXT NOT NULL,
  upstream_model TEXT NOT NULL,
  match_mode TEXT NOT NULL DEFAULT 'exact',
  catalog_model_id TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (account_id, id)
);
CREATE TABLE group_accounts (
  system_account_id TEXT NOT NULL,
  group_id TEXT NOT NULL,
  account_id TEXT NOT NULL,
  account_authorization_id TEXT,
  local_priority INTEGER NOT NULL DEFAULT 1,
  local_super_priority_enabled INTEGER NOT NULL DEFAULT 0,
  local_fallback_enabled INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (group_id, account_id)
);
CREATE TABLE account_entry_mappings (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  source_model TEXT NOT NULL,
  source_match_mode TEXT NOT NULL DEFAULT 'exact',
  source_endpoint_family TEXT NOT NULL,
  target_connection_id TEXT NOT NULL,
  target_supported_model_id TEXT NOT NULL,
  target_endpoint_family TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE account_circuit_incidents (
  circuit_scope_key TEXT PRIMARY KEY,
  scope_kind TEXT NOT NULL
);
`

// TestMigrateAccountAPIKeySplitUsageGates 钉住参数与停写/备份门禁：apply 缺任一
// 确认必须 exit 2。
func TestMigrateAccountAPIKeySplitUsageGates(t *testing.T) {
	argv := func(extra ...string) []string {
		args := []string{"migrate-account-apikey-split", "--dsn", "postgres://u:p@127.0.0.1:5432/db"}
		return append(args, extra...)
	}
	cases := []struct {
		name string
		argv []string
	}{
		{name: "缺dsn", argv: []string{"migrate-account-apikey-split", "--dry-run", "--manifest-out", "x.json"}},
		{name: "dry-run缺manifest", argv: argv("--dry-run")},
		{name: "apply缺停写备份确认", argv: argv()},
		{name: "apply仅停写确认", argv: argv("--stop-write-confirmed")},
		{name: "apply仅备份确认", argv: argv("--backup-confirmed")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code := runMaintenance(tc.argv); code != 2 {
				t.Fatalf("exit = %d, want 2", code)
			}
		})
	}
}

func TestMigrateAccountAPIKeySplitCLIPostgres(t *testing.T) {
	tdb := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.Exec(accountAPIKeySplitCLIFixtureDDL)
		return err
	})
	dsn := tdb.DSN
	db := tdb.DB
	// 密钥只从测试常量取；清掉环境变量避免外部环境干扰 secret 门禁用例。
	previousSecret, hadSecret := os.LookupEnv("JUHE_AI_SECRET")
	if err := os.Unsetenv("JUHE_AI_SECRET"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hadSecret {
			_ = os.Setenv("JUHE_AI_SECRET", previousSecret)
		}
	})

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	envelope, err := accountcrypto.EncryptJSON("test-secret", map[string]any{
		"api_key":          "sk-legacy",
		"api_keys":         []any{"sk-a1", "sk-a2"},
		"api_key_strategy": "round_robin",
		"base_url":         "https://api.example.com/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO juhe_business.accounts
		(id, system_account_id, name, credentials_encrypted, created_at, updated_at)
		VALUES ('acc_multi', 'u1', 'acct', $1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, envelope)
	exec(`INSERT INTO juhe_business.account_connections
		(id, account_id, connection_preset_code, base_url, enabled, created_at, updated_at)
		VALUES ('conn-fixed-1', 'acc_multi', 'chat_completions', 'https://api.example.com/v1', 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`)
	exec(`INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode)
		VALUES ('conn-fixed-1', 'chat_completions')`)
	exec(`INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ('acc_multi', 'mdl-a', 'gpt-4o', 'exact', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`)
	exec(`INSERT INTO juhe_business.group_accounts
		(system_account_id, group_id, account_id, created_at, updated_at)
		VALUES ('u1', 'grp-1', 'acc_multi', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`)
	exec(`INSERT INTO juhe_business.account_entry_mappings
		(id, account_id, source_model, source_match_mode, source_endpoint_family,
		 target_connection_id, target_supported_model_id, target_endpoint_family, enabled, created_at, updated_at)
		VALUES ('entmap-src-1', 'acc_multi', 'gpt-4o-2024-08-06', 'exact', 'chat_completions',
		 'conn-fixed-1', 'mdl-a', 'chat_completions', 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`)
	exec(`INSERT INTO juhe_business.account_circuit_incidents (circuit_scope_key, scope_kind) VALUES
		('key::fp-a', 'key'), ('account::acc_multi', 'account')`)

	accountCount := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM juhe_business.accounts`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// dry-run：manifest 是唯一写入，库零写入；运行态表缺席时标注省略（报告可
	// 解析即视为合法形态）。
	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	if code := runMaintenance([]string{"migrate-account-apikey-split", "--dsn", dsn,
		"--dry-run", "--manifest-out", manifestPath, "--secret", "test-secret"}); code != 0 {
		t.Fatalf("dry-run exit = %d", code)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		Mode          string   `json:"mode"`
		DryRun        bool     `json:"dryRun"`
		AccountsTotal int      `json:"accountsTotal"`
		Splits        []any    `json:"splits"`
		Strips        []any    `json:"strips"`
		Applied       bool     `json:"applied"`
		Notes         []string `json:"notes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if manifest.Mode != "dry-run" || !manifest.DryRun || manifest.AccountsTotal != 1 ||
		len(manifest.Splits) != 1 || len(manifest.Strips) != 0 || manifest.Applied {
		t.Fatalf("manifest = %+v", manifest)
	}
	if n := accountCount(); n != 1 {
		t.Fatalf("dry-run 后账户数 = %d, want 1", n)
	}
	var dryRunName string
	if err := db.QueryRow(`SELECT name FROM juhe_business.accounts WHERE id = 'acc_multi'`).Scan(&dryRunName); err != nil {
		t.Fatal(err)
	}
	if dryRunName != "acct" {
		t.Fatalf("dry-run 改写了账户名: %s", dryRunName)
	}

	// dry-run 缺密钥：盘点必须解密凭证 → exit 1，库零写入。
	if code := runMaintenance([]string{"migrate-account-apikey-split", "--dsn", dsn,
		"--dry-run", "--manifest-out", filepath.Join(t.TempDir(), "m2.json")}); code != 1 {
		t.Fatalf("dry-run without secret exit = %d, want 1", code)
	}
	if n := accountCount(); n != 1 {
		t.Fatalf("缺密钥 dry-run 后账户数 = %d, want 1", n)
	}

	// apply 缺门禁：exit 2 且零写入（门禁在连接库之前判定）。
	if code := runMaintenance([]string{"migrate-account-apikey-split", "--dsn", dsn,
		"--secret", "test-secret"}); code != 2 {
		t.Fatalf("apply without gates exit = %d, want 2", code)
	}
	if n := accountCount(); n != 1 {
		t.Fatalf("缺门禁不得写库: 账户数 = %d", n)
	}

	// apply：单事务拆分落库。
	if code := runMaintenance([]string{"migrate-account-apikey-split", "--dsn", dsn,
		"--secret", "test-secret", "--stop-write-confirmed", "--backup-confirmed"}); code != 0 {
		t.Fatalf("apply exit = %d", code)
	}
	if n := accountCount(); n != 2 {
		t.Fatalf("apply 后账户数 = %d, want 2（原账户 + 1 新账户）", n)
	}
	// 原账户转首把：改名 -1、三键退役、api_key = sk-a1。
	var firstEnvelope string
	if err := db.QueryRow(`SELECT credentials_encrypted FROM juhe_business.accounts WHERE name = 'acct-1'`).Scan(&firstEnvelope); err != nil {
		t.Fatalf("读原账户改名结果: %v", err)
	}
	var firstPayload map[string]any
	if err := accountcrypto.DecryptJSON("test-secret", firstEnvelope, &firstPayload); err != nil {
		t.Fatal(err)
	}
	if firstPayload["api_key"] != "sk-a1" || firstPayload["api_keys"] != nil || firstPayload["api_key_strategy"] != nil {
		t.Fatalf("原账户凭据 = %v", firstPayload)
	}
	// 新账户 acct-2 单 key = sk-a2。
	var secondEnvelope string
	if err := db.QueryRow(`SELECT credentials_encrypted FROM juhe_business.accounts WHERE name = 'acct-2'`).Scan(&secondEnvelope); err != nil {
		t.Fatalf("读新账户: %v", err)
	}
	var secondPayload map[string]any
	if err := accountcrypto.DecryptJSON("test-secret", secondEnvelope, &secondPayload); err != nil {
		t.Fatal(err)
	}
	if secondPayload["api_key"] != "sk-a2" || secondPayload["api_keys"] != nil {
		t.Fatalf("新账户凭据 = %v", secondPayload)
	}
	// 连接/支持项/绑定/模型映射副本落库。
	var secondID string
	if err := db.QueryRow(`SELECT id FROM juhe_business.accounts WHERE name = 'acct-2'`).Scan(&secondID); err != nil {
		t.Fatal(err)
	}
	// 映射副本：行 ID 按 gateway entryMappingRowID 重派、连接目标重指新账户
	// 连接副本、支持项目标同 ID。
	var mappingID, mappingTargetConn string
	if err := db.QueryRow(`SELECT id, target_connection_id FROM juhe_business.account_entry_mappings
		WHERE account_id = $1 AND source_model = 'gpt-4o-2024-08-06'`, secondID).Scan(&mappingID, &mappingTargetConn); err != nil {
		t.Fatalf("读新账户映射副本: %v", err)
	}
	if mappingID != cliEntryMappingRowID(secondID, "gpt-4o-2024-08-06", "chat_completions") ||
		mappingTargetConn != cliConnectionRowID(secondID, "chat_completions") {
		t.Fatalf("映射副本派生不符: id=%s target=%s", mappingID, mappingTargetConn)
	}
	for _, check := range []struct {
		query string
		want  int
	}{
		{`SELECT count(*) FROM juhe_business.account_connections WHERE account_id = $1`, 1},
		{`SELECT count(*) FROM juhe_business.account_supported_models WHERE account_id = $1`, 1},
		{`SELECT count(*) FROM juhe_business.group_accounts WHERE account_id = $1`, 1},
		{`SELECT count(*) FROM juhe_business.account_endpoint_modes em
			JOIN juhe_business.account_connections c ON c.id = em.connection_id WHERE c.account_id = $1`, 1},
		{`SELECT count(*) FROM juhe_business.account_entry_mappings WHERE account_id = $1`, 1},
	} {
		var n int
		if err := db.QueryRow(check.query, secondID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != check.want {
			t.Fatalf("新账户子资源 %s = %d, want %d", check.query, n, check.want)
		}
	}
	// key incident 删除、账户级保留。
	var keyIncidents int
	if err := db.QueryRow(`SELECT count(*) FROM juhe_business.account_circuit_incidents WHERE scope_kind = 'key'`).Scan(&keyIncidents); err != nil {
		t.Fatal(err)
	}
	if keyIncidents != 0 {
		t.Fatalf("key incident 未删除: %d", keyIncidents)
	}

	// 幂等重跑：完成态零写入，exit 0。
	if code := runMaintenance([]string{"migrate-account-apikey-split", "--dsn", dsn,
		"--secret", "test-secret", "--stop-write-confirmed", "--backup-confirmed"}); code != 0 {
		t.Fatalf("idempotent rerun exit = %d", code)
	}
	if n := accountCount(); n != 2 {
		t.Fatalf("幂等重跑后账户数 = %d, want 2", n)
	}
}
