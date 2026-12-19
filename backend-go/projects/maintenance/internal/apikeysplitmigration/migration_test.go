package apikeysplitmigration

// 账户多 key 拆分迁移测试：
//   - 纯函数单测钉住派生口径（池键解析、三键删除、编号名、掩码/指纹与 gateway
//     逐字节等价、连接行 ID 确定性）；
//   - PG 用例（pgtestkit 门控：默认跳过，设 JUHE_AI_TEST_EXTERNAL=1 连真实
//     PostgreSQL）覆盖解密拆分、继承复制、名称冲突中止、授权实例/解密失败
//     中止、已删除剥键、key incident 删除与幂等重跑收敛。
//
// 夹具列形状与生产业务库同构的测试子集，不建外键/触发器以简化夹具（与
// keyipmigration 夹具同口径）。

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"

	_ "github.com/jackc/pgx/v5/stdlib"
)

const testSecret = "test-apikey-split-secret"

var (
	testNow      = time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)
	testNowText  = "2026-12-10T08:30:00.000Z"
	seedTimeText = "2026-01-01T00:00:00.000Z"
)

// ---------- 纯函数口径 ----------

func TestCredentialPoolKeys(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		keys    []string
		hasPool bool
	}{
		{name: "无池键", payload: map[string]any{"api_key": "sk-solo"}, keys: nil, hasPool: false},
		{name: "空信封", payload: map[string]any{}, keys: nil, hasPool: false},
		{name: "池键为空", payload: map[string]any{"api_keys": nil}, keys: nil, hasPool: false},
		{name: "池键非列表", payload: map[string]any{"api_keys": "sk-x"}, keys: nil, hasPool: false},
		{name: "全空列表", payload: map[string]any{"api_keys": []any{}}, keys: nil, hasPool: false},
		{name: "全空白列表", payload: map[string]any{"api_keys": []any{"", "  "}}, keys: nil, hasPool: false},
		{
			name:    "trim 去重保序",
			payload: map[string]any{"api_keys": []any{" k1 ", "k1", "k2", "", "k1"}},
			keys:    []string{"k1", "k2"}, hasPool: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keys, hasPool := credentialPoolKeys(tc.payload)
			if hasPool != tc.hasPool || !reflect.DeepEqual(keys, tc.keys) {
				t.Fatalf("credentialPoolKeys = (%v, %t), want (%v, %t)", keys, hasPool, tc.keys, tc.hasPool)
			}
		})
	}
}

func TestRewrittenPayload(t *testing.T) {
	input := map[string]any{
		"api_key":          "sk-old",
		"api_keys":         []any{"a", "b"},
		"api_key_strategy": "round_robin",
		"api_key_weights":  []any{1, 2},
		"base_url":         "https://api.example.com/v1",
		"model":            "gpt-4o",
		"extra_nested":     map[string]any{"keep": true},
	}
	rewritten := rewrittenPayload(input, "sk-new")
	if len(rewritten) != 4 {
		t.Fatalf("重写后键数 = %d, want 4（api_key + 保留键）", len(rewritten))
	}
	if rewritten["api_key"] != "sk-new" {
		t.Fatalf("api_key = %v, want sk-new", rewritten["api_key"])
	}
	for _, retired := range []string{"api_keys", "api_key_strategy", "api_key_weights"} {
		if _, hit := rewritten[retired]; hit {
			t.Fatalf("退役键 %s 未删除", retired)
		}
	}
	if rewritten["base_url"] != input["base_url"] || rewritten["model"] != input["model"] {
		t.Fatal("其余键必须原样保留")
	}
	// 原信封不得被就地改写。
	if input["api_key"] != "sk-old" {
		t.Fatalf("原 payload 被污染: api_key = %v", input["api_key"])
	}
	if _, hit := input["api_keys"]; !hit {
		t.Fatal("原 payload 被污染: api_keys 被删除")
	}
	// apiKey 为空时不写 api_key（已删除账户纯剥三键形态）；原 api_key 不是
	// 退役键，未提供新值时按原值保留（剥键补齐与否由 Apply 层 blankString 判定）。
	emptied := rewrittenPayload(input, "")
	if len(emptied) != 4 {
		t.Fatalf("纯剥键形态键数 = %d, want 4", len(emptied))
	}
	if emptied["api_key"] != "sk-old" {
		t.Fatalf("空 apiKey 时原 api_key 应保留原值: %v", emptied["api_key"])
	}
}

func TestNumberedNames(t *testing.T) {
	if got := numberedNames("acct", 3); !reflect.DeepEqual(got, []string{"acct-1", "acct-2", "acct-3"}) {
		t.Fatalf("numberedNames = %v", got)
	}
	if got := numberedNames("多key主账户", 1); !reflect.DeepEqual(got, []string{"多key主账户-1"}) {
		t.Fatalf("numberedNames 单把 = %v", got)
	}
}

// TestMaskSecretGatewayByteEquivalence 钉住与 gateway MaskSecret 的逐字节等价
// （gateway/internal/accounts/crypto.go MaskSecret：rune 语义，1 字符头 1 位、
// ≤10 头尾各 2 位、否则 6/4 切分）。
func TestMaskSecretGatewayByteEquivalence(t *testing.T) {
	cases := map[string]string{
		"":               "",
		"a":              "a***",
		"ab":             "ab***ab",
		"sk-key-1":       "sk***-1",
		"abcdefghij":     "ab***ij",
		"abcdefghijk":    "abcdef***hijk",
		"密钥测试密钥":         "密钥***密钥",
		"sk-key-1-extra": "sk-key***xtra",
	}
	for value, want := range cases {
		if got := maskSecret(value); got != want {
			t.Fatalf("maskSecret(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestCredentialFingerprint(t *testing.T) {
	// sha256("abc") 公开已知值，同时钉住 hex 小写形态。
	if got := credentialFingerprint("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("credentialFingerprint(abc) = %s", got)
	}
}

// TestConnectionRowID 钉住 gateway 确定性派生口径（sha256(accountID+"\x00"+preset)
// 前 12 字节 hex；已知值由 sha256sum 独立计算）。
func TestConnectionRowID(t *testing.T) {
	if got := connectionRowID("acc_x", "chat_completions"); got != "conn-148ac9b8f9df21138204d29d" {
		t.Fatalf("connectionRowID(acc_x, chat_completions) = %s", got)
	}
	if got := connectionRowID("acc_x", "responses"); got != "conn-a18c7d3420a52c409c7dc468" {
		t.Fatalf("connectionRowID(acc_x, responses) = %s", got)
	}
	// 同输入确定性 + 不同输入不碰撞。
	if connectionRowID("acc_x", "chat_completions") != connectionRowID("acc_x", "chat_completions") {
		t.Fatal("同输入必须确定性")
	}
	if connectionRowID("acc_x", "chat_completions") == connectionRowID("acc_y", "chat_completions") {
		t.Fatal("不同账户必须派生不同行 ID")
	}
}

// TestEntryMappingRowID 钉住 gateway entryMappingRowID 派生口径
// （sha256(accountID+"\x00"+sourceModel+"\x00"+sourceFamily) 前 12 字节 hex；
// 已知值由 sha256sum 独立计算）。
func TestEntryMappingRowID(t *testing.T) {
	if got := entryMappingRowID("acc_x", "gpt-4o", "chat_completions"); got != "entmap-abb81c005cd49f9eee741f90" {
		t.Fatalf("entryMappingRowID(acc_x, gpt-4o, chat_completions) = %s", got)
	}
	// 同输入确定性 + 自然键不同输入不碰撞。
	if entryMappingRowID("acc_x", "gpt-4o", "chat_completions") != entryMappingRowID("acc_x", "gpt-4o", "chat_completions") {
		t.Fatal("同输入必须确定性")
	}
	if entryMappingRowID("acc_x", "gpt-4o", "chat_completions") == entryMappingRowID("acc_y", "gpt-4o", "chat_completions") {
		t.Fatal("不同账户必须派生不同行 ID")
	}
}

func TestIsoMillis(t *testing.T) {
	if got := isoMillis(testNow); got != testNowText {
		t.Fatalf("isoMillis = %s, want %s", got, testNowText)
	}
	// 非 UTC 输入归一到 UTC 毫秒口径（gateway IsoMillis 语义）。
	zone := time.FixedZone("UTC+8", 8*3600)
	if got := isoMillis(testNow.In(zone)); got != testNowText {
		t.Fatalf("isoMillis(非 UTC) = %s, want %s", got, testNowText)
	}
}

// ---------- PG 夹具 ----------

const fixtureDDL = `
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
CREATE TABLE account_api_key_runtime_states (
  account_id TEXT NOT NULL,
  key_fingerprint TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  PRIMARY KEY (account_id, key_fingerprint)
);
`

func openFixture(t *testing.T) *sql.DB {
	t.Helper()
	return pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.Exec(fixtureDDL)
		return err
	})
}

func execFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("fixture 写入失败 %s: %v", query, err)
	}
}

type seedColumn struct {
	name  string
	value any
}

// seedAccount 插入账户行并加密凭证；payload 为 map[string]any（正常信封）或
// string（畸形信封，用于解密失败中止用例）。
func seedAccount(t *testing.T, db *sql.DB, id, owner, name string, payload any, columns ...seedColumn) {
	t.Helper()
	envelope := ""
	switch value := payload.(type) {
	case map[string]any:
		encrypted, err := accountcrypto.EncryptJSON(testSecret, value)
		if err != nil {
			t.Fatalf("加密账户 %s 凭据: %v", id, err)
		}
		envelope = encrypted
	case string:
		envelope = value
	default:
		t.Fatalf("账户 %s 的 payload 形态不支持: %T", id, payload)
	}
	names := []string{"id", "system_account_id", "name", "credentials_encrypted", "created_at", "updated_at"}
	args := []any{id, owner, name, envelope, seedTimeText, seedTimeText}
	for _, column := range columns {
		names = append(names, column.name)
		args = append(args, column.value)
	}
	placeholders := make([]string, len(names))
	for i := range names {
		placeholders[i] = "$" + strconv.Itoa(i+1)
	}
	execFixture(t, db, "INSERT INTO juhe_business.accounts ("+strings.Join(names, ", ")+
		") VALUES ("+strings.Join(placeholders, ", ")+")", args...)
}

func fetchPayload(t *testing.T, db *sql.DB, accountID string) map[string]any {
	t.Helper()
	var envelope string
	if err := db.QueryRow(`SELECT credentials_encrypted FROM juhe_business.accounts WHERE id = $1`, accountID).
		Scan(&envelope); err != nil {
		t.Fatalf("读取账户 %s 凭据: %v", accountID, err)
	}
	var payload map[string]any
	if err := accountcrypto.DecryptJSON(testSecret, envelope, &payload); err != nil {
		t.Fatalf("解密账户 %s 凭据: %v", accountID, err)
	}
	return payload
}

func queryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var value int
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("查询 %s: %v", query, err)
	}
	return value
}

func queryString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var value string
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("查询 %s: %v", query, err)
	}
	return value
}

func queryNullString(t *testing.T, db *sql.DB, query string, args ...any) sql.NullString {
	t.Helper()
	var value sql.NullString
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("查询 %s: %v", query, err)
	}
	return value
}

// assertNoPoolKeys 断言解密后的信封已收敛到单 key 契约（三键退役、api_key 命中
// 期望值、其余键保留）。
func assertNoPoolKeys(t *testing.T, payload map[string]any, accountID, wantAPIKey string, keepKeys ...string) {
	t.Helper()
	if payload["api_key"] != wantAPIKey {
		t.Fatalf("账户 %s api_key = %v, want %s", accountID, payload["api_key"], wantAPIKey)
	}
	for _, retired := range []string{"api_keys", "api_key_strategy", "api_key_weights"} {
		if _, hit := payload[retired]; hit {
			t.Fatalf("账户 %s 退役键 %s 未删除", accountID, retired)
		}
	}
	for _, keep := range keepKeys {
		if _, hit := payload[keep]; !hit {
			t.Fatalf("账户 %s 保留键 %s 丢失", accountID, keep)
		}
	}
}

func TestSplitAccountInsertProxyColumns(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		query := strings.Join(strings.Fields(splitAccountInsertSQL(legacy)), " ")
		columns := "proxy_pool_id"
		if legacy {
			columns += ", proxy_profile_id"
		}
		if !strings.Contains(query, "credential_mask, "+columns+", concurrency_limit") ||
			!strings.Contains(query, "$8, "+columns+", $10") ||
			!strings.HasSuffix(query, "FROM juhe_business.accounts WHERE id = $9") ||
			strings.Contains(query, "proxy_profile_id") != legacy {
			t.Fatalf("wrong proxy projection (legacy=%v): %s", legacy, query)
		}
	}
}

func TestLegacyProxyProbeFailureIsNotMissingColumn(t *testing.T) {
	db, err := sql.Open("pgx", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := hasLegacyProxyColumn(context.Background(), db); err == nil || !strings.Contains(err.Error(), "database is closed") {
		t.Fatalf("expected original probe error, got %v", err)
	}
}

// ---------- PG 用例 ----------

func TestMigrateSplitLegacyProxyBindings(t *testing.T) {
	db := openFixture(t)
	execFixture(t, db, "ALTER TABLE juhe_business.accounts ADD COLUMN proxy_profile_id TEXT")
	options := Options{Secret: testSecret, Now: testNow}
	for _, name := range []string{"legacy", "pool", "direct"} {
		var binding []seedColumn
		switch name {
		case "legacy":
			binding = []seedColumn{{"proxy_profile_id", "proxy-1"}}
		case "pool":
			binding = []seedColumn{{"proxy_pool_id", "pool-1"}}
		}
		seedAccount(t, db, name, "sys-1", name, map[string]any{
			"api_keys": []any{"sk-" + name + "-a", "sk-" + name + "-b"},
		}, binding...)
	}
	manifest, err := Apply(context.Background(), db, options)
	if err != nil || len(manifest.Splits) != 3 {
		t.Fatalf("split count=%d err=%v", len(manifest.Splits), err)
	}
	for _, name := range []string{"legacy", "pool", "direct"} {
		if got := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts src
			JOIN juhe_business.accounts dst ON dst.name = src.id || '-2'
			WHERE src.id = $1 AND dst.proxy_profile_id IS NOT DISTINCT FROM src.proxy_profile_id
			  AND dst.proxy_pool_id IS NOT DISTINCT FROM src.proxy_pool_id`, name); got != 1 {
			t.Fatalf("%s proxy binding not inherited", name)
		}
	}
	if rerun, err := Apply(context.Background(), db, options); err != nil || len(rerun.Splits) != 0 {
		t.Fatalf("rerun split count=%d err=%v", len(rerun.Splits), err)
	}
}

// TestMigrateSplitApplyAndIdempotentRerun 主链路：多 key 账户解密拆分（原账户转
// 首把 + 新建 N-1 继承列与子资源）、单把池键/已删除剥键补齐、key incident 删除，
// 幂等重跑零写入。
func TestMigrateSplitApplyAndIdempotentRerun(t *testing.T) {
	db := openFixture(t)
	options := Options{Secret: testSecret, Now: testNow}

	// 多 key 源账户：4 项含 trim 与重复 → 去重后 3 把。
	seedAccount(t, db, "acc_src", "sys-1", "多key主账户", map[string]any{
		"api_key":          "sk-legacy-single",
		"api_keys":         []any{"sk-key-1", " sk-key-2 ", "sk-key-3", "sk-key-1"},
		"api_key_strategy": "round_robin",
		"api_key_weights":  []any{1, 2, 3, 4},
		"base_url":         "https://api.example.com/v1",
		"model":            "gpt-4o",
	},
		seedColumn{"connection_driver_code", "single_protocol"},
		seedColumn{"status", "active"},
		seedColumn{"schedulable", 0},
		seedColumn{"super_priority_enabled", 1},
		seedColumn{"fallback_enabled", 1},
		seedColumn{"concurrency_limit", 20},
		seedColumn{"rpm_limit", 60},
		seedColumn{"priority", 50},
		seedColumn{"proxy_pool_id", "pool-1"},
		seedColumn{"notes", "原始备注"},
		seedColumn{"availability_schedule_json", `{"mode":"always"}`},
		seedColumn{"availability_schedule_gate", 3},
		seedColumn{"account_expires_at", "2027-01-01T00:00:00.000Z"},
		seedColumn{"background_probe_enabled", 1},
		seedColumn{"temporary_unavailable_continuous_probe_enabled", 1},
		seedColumn{"expedited_recovery_enabled", 1},
		seedColumn{"health_check_endpoint_mode", "chat_completions"},
		seedColumn{"balance_query_enabled", 1},
		seedColumn{"config_revision", 5},
		seedColumn{"health_check_connection_id", "conn-fixed-1"},
		seedColumn{"health_check_supported_model_id", "mdl-a"},
	)
	execFixture(t, db, `INSERT INTO juhe_business.account_connections
		(id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at) VALUES
		('conn-fixed-1', 'acc_src', 'chat_completions', NULL, 'https://api.example.com/v1', 1, $1, $1),
		('conn-fixed-2', 'acc_src', 'responses', 'responses', 'https://api.example.com/v2', 0, $1, $1)`, seedTimeText)
	execFixture(t, db, `INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode) VALUES
		('conn-fixed-1', 'chat_completions'), ('conn-fixed-2', 'responses')`)
	execFixture(t, db, `INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at) VALUES
		('acc_src', 'mdl-a', 'gpt-4o', 'exact', $1, $1),
		('acc_src', 'mdl-b', 'gpt-4o-mini', 'exact', $1, $1)`, seedTimeText)
	execFixture(t, db, `INSERT INTO juhe_business.group_accounts
		(system_account_id, group_id, account_id, local_priority, enabled, created_at, updated_at) VALUES
		('sys-1', 'grp-1', 'acc_src', 5, 1, $1, $1),
		('sys-1', 'grp-2', 'acc_src', 1, 0, $1, $1)`, seedTimeText)
	execFixture(t, db, `INSERT INTO juhe_business.account_entry_mappings
		(id, account_id, source_model, source_match_mode, source_endpoint_family,
		 target_connection_id, target_supported_model_id, target_endpoint_family, enabled, created_at, updated_at) VALUES
		('entmap-src-1', 'acc_src', 'gpt-4o-2024-08-06', 'exact', 'chat_completions',
		 'conn-fixed-1', 'mdl-a', 'chat_completions', 1, $1, $1),
		('entmap-src-2', 'acc_src', 'gpt-4o*', 'prefix', 'chat_completions',
		 'conn-fixed-2', 'mdl-b', 'responses', 0, $1, $1)`, seedTimeText)
	execFixture(t, db, `INSERT INTO juhe_business.account_api_key_runtime_states (account_id, key_fingerprint, status) VALUES
		('acc_src', 'fp-a', 'active'), ('acc_src', 'fp-b', 'active'), ('acc_src', 'fp-c', 'disabled')`)
	execFixture(t, db, `INSERT INTO juhe_business.account_circuit_incidents (circuit_scope_key, scope_kind) VALUES
		('key::fp-a', 'key'), ('key::fp-b', 'key'), ('account::acc_src', 'account')`)

	// 未删除单把池键账户（api_key 缺失 → 剥键补齐首把）。
	seedAccount(t, db, "acc_sp", "sys-1", "单把池键账户", map[string]any{
		"api_keys": []any{"sk-sp-1"},
		"base_url": "https://sp.example.com",
	}, seedColumn{"config_revision", 2})
	// 已删除多 key 账户：仅剥键、不改名不建户。
	seedAccount(t, db, "acc_del", "sys-1", "已删多key账户", map[string]any{
		"api_keys":         []any{"sk-d1", "sk-d2"},
		"api_key_strategy": "failover",
	}, seedColumn{"deleted_at", seedTimeText}, seedColumn{"config_revision", 2})
	// 无池键账户：no-op。
	seedAccount(t, db, "acc_plain", "sys-1", "普通账户", map[string]any{
		"api_key": "sk-plain", "base_url": "https://plain.example.com",
	})

	// ---- 盘点 ----
	manifest, err := Plan(context.Background(), db, options)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if manifest.AccountsTotal != 4 || manifest.AliveMultiKey != 1 ||
		manifest.AliveSinglePool != 1 || manifest.DeletedMultiKey != 1 {
		t.Fatalf("盘点计数 = %+v", manifest)
	}
	if !manifest.DryRun || manifest.Applied {
		t.Fatalf("Plan 报告形态错误: %+v", manifest)
	}
	if len(manifest.Splits) != 1 {
		t.Fatalf("拆分计划数 = %d, want 1", len(manifest.Splits))
	}
	split := manifest.Splits[0]
	if split.AccountID != "acc_src" || split.OwnerID != "sys-1" || split.Name != "多key主账户" {
		t.Fatalf("拆分计划头 = %+v", split)
	}
	if split.KeyCount != 3 || !reflect.DeepEqual(split.NewNames, []string{"多key主账户-1", "多key主账户-2", "多key主账户-3"}) {
		t.Fatalf("编号名计划 = keys %d names %v", split.KeyCount, split.NewNames)
	}
	if split.Copies.SupportedModels != 2 || split.Copies.Connections != 2 ||
		split.Copies.EndpointModes != 2 || split.Copies.GroupBindings != 2 || split.Copies.EntryMappings != 2 {
		t.Fatalf("继承项计数 = %+v", split.Copies)
	}
	if !split.KeyRuntimeAvailable || split.KeyRuntimeRows != 3 || split.KeyRuntimeInactive != 1 {
		t.Fatalf("key 运行态标注 = %+v", split)
	}
	if len(split.AuthzInstanceIDs) != 0 || manifest.AuthzInstanceHits != 0 {
		t.Fatalf("授权实例命中 = %d %v", manifest.AuthzInstanceHits, split.AuthzInstanceIDs)
	}
	if len(manifest.Strips) != 2 {
		t.Fatalf("剥键计划数 = %d, want 2", len(manifest.Strips))
	}
	if manifest.Strips[0].AccountID != "acc_del" || !manifest.Strips[0].Deleted || manifest.Strips[0].KeyCount != 2 {
		t.Fatalf("已删除剥键计划 = %+v", manifest.Strips[0])
	}
	if manifest.Strips[1].AccountID != "acc_sp" || manifest.Strips[1].Deleted || manifest.Strips[1].KeyCount != 1 {
		t.Fatalf("单把剥键计划 = %+v", manifest.Strips[1])
	}
	if len(manifest.Aborts) != 0 {
		t.Fatalf("不应有中止户: %+v", manifest.Aborts)
	}
	if manifest.KeyCircuitIncidents != 2 {
		t.Fatalf("key incident 统计 = %d, want 2", manifest.KeyCircuitIncidents)
	}
	if manifest.Pending() != 3 {
		t.Fatalf("Pending = %d, want 3", manifest.Pending())
	}
	hasFollowNote := false
	for _, note := range manifest.Notes {
		if note == AuthzFollowNote {
			hasFollowNote = true
		}
	}
	if !hasFollowNote {
		t.Fatalf("缺授权实例跟随说明: %v", manifest.Notes)
	}
	// 盘点必须零写入：账户数不变、原信封未动。
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts`); n != 4 {
		t.Fatalf("盘点后账户数 = %d, want 4", n)
	}
	if name := queryString(t, db, `SELECT name FROM juhe_business.accounts WHERE id = 'acc_src'`); name != "多key主账户" {
		t.Fatalf("盘点改写了账户名: %s", name)
	}

	// ---- 正式执行 ----
	report, err := Apply(context.Background(), db, options)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !report.Applied || !report.Splits[0].Applied || !report.Strips[0].Applied || !report.Strips[1].Applied {
		t.Fatalf("apply 报告未标记写入: %+v", report)
	}
	if report.DeletedCircuitIncidents != 2 {
		t.Fatalf("incident 删除行数 = %d, want 2", report.DeletedCircuitIncidents)
	}

	// 原账户：转首把 key、改名 -1、指纹/掩码重算、revision+1。
	original := fetchPayload(t, db, "acc_src")
	assertNoPoolKeys(t, original, "acc_src", "sk-key-1", "base_url", "model")
	if name := queryString(t, db, `SELECT name FROM juhe_business.accounts WHERE id = 'acc_src'`); name != "多key主账户-1" {
		t.Fatalf("原账户名 = %s, want 多key主账户-1", name)
	}
	if fp := queryString(t, db, `SELECT credential_fingerprint FROM juhe_business.accounts WHERE id = 'acc_src'`); fp != credentialFingerprint("sk-key-1") {
		t.Fatalf("原账户指纹 = %s", fp)
	}
	if mask := queryString(t, db, `SELECT credential_mask FROM juhe_business.accounts WHERE id = 'acc_src'`); mask != maskSecret("sk-key-1") {
		t.Fatalf("原账户掩码 = %s", mask)
	}
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_src'`); rev != 6 {
		t.Fatalf("原账户 config_revision = %d, want 6", rev)
	}
	if updated := queryString(t, db, `SELECT updated_at FROM juhe_business.accounts WHERE id = 'acc_src'`); updated != testNowText {
		t.Fatalf("原账户 updated_at = %s, want %s", updated, testNowText)
	}
	if created := queryString(t, db, `SELECT created_at FROM juhe_business.accounts WHERE id = 'acc_src'`); created != seedTimeText {
		t.Fatalf("原账户 created_at 被改写: %s", created)
	}

	// 新账户 ×2：继承列、单 key 凭证、迁移时刻时间戳。
	millis := testNow.UnixMilli()
	newRows, err := db.Query(`SELECT id, name FROM juhe_business.accounts
		WHERE system_account_id = 'sys-1' AND name IN ('多key主账户-2','多key主账户-3') ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	type namedRow struct{ id, name string }
	var newAccounts []namedRow
	for newRows.Next() {
		var row namedRow
		if err := newRows.Scan(&row.id, &row.name); err != nil {
			t.Fatal(err)
		}
		newAccounts = append(newAccounts, row)
	}
	if err := newRows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(newAccounts) != 2 {
		t.Fatalf("新建账户数 = %d, want 2", len(newAccounts))
	}
	wantKeys := map[string]string{"多key主账户-2": "sk-key-2", "多key主账户-3": "sk-key-3"}
	for _, row := range newAccounts {
		id := row.id
		millisText := strconv.FormatInt(millis, 10)
		if !strings.HasPrefix(id, "acc_"+millisText+"_") || len(id) != 4+len(millisText)+1+8 {
			t.Fatalf("新账户 ID 形态不符 gateway 口径: %s", id)
		}
		payload := fetchPayload(t, db, id)
		assertNoPoolKeys(t, payload, id, wantKeys[row.name], "base_url", "model")
		if fp := queryString(t, db, `SELECT credential_fingerprint FROM juhe_business.accounts WHERE id = $1`, id); fp != credentialFingerprint(wantKeys[row.name]) {
			t.Fatalf("新账户 %s 指纹不符", row.name)
		}
		// 继承矩阵（业务列逐列继承；id/时间戳/revision 为新行口径）。
		inherited := func(query string, want any) {
			t.Helper()
			var got any
			if err := db.QueryRow(query, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			// 数值列经 database/sql 回读为 int64，与字面量 int 按 sprint 比较。
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("新账户 %s %s = %v, want %v", row.name, query[strings.Index(query, "SELECT ")+7:strings.Index(query, " FROM")], got, want)
			}
		}
		inherited(`SELECT system_account_id FROM juhe_business.accounts WHERE id = $1`, "sys-1")
		inherited(`SELECT status FROM juhe_business.accounts WHERE id = $1`, "active")
		inherited(`SELECT connection_driver_code FROM juhe_business.accounts WHERE id = $1`, "single_protocol")
		inherited(`SELECT schedulable FROM juhe_business.accounts WHERE id = $1`, 0)
		inherited(`SELECT super_priority_enabled FROM juhe_business.accounts WHERE id = $1`, 1)
		inherited(`SELECT fallback_enabled FROM juhe_business.accounts WHERE id = $1`, 1)
		inherited(`SELECT concurrency_limit FROM juhe_business.accounts WHERE id = $1`, 20)
		inherited(`SELECT rpm_limit FROM juhe_business.accounts WHERE id = $1`, 60)
		inherited(`SELECT priority FROM juhe_business.accounts WHERE id = $1`, 50)
		inherited(`SELECT proxy_pool_id FROM juhe_business.accounts WHERE id = $1`, "pool-1")
		inherited(`SELECT notes FROM juhe_business.accounts WHERE id = $1`, "原始备注")
		inherited(`SELECT availability_schedule_json FROM juhe_business.accounts WHERE id = $1`, `{"mode":"always"}`)
		inherited(`SELECT availability_schedule_gate FROM juhe_business.accounts WHERE id = $1`, 3)
		inherited(`SELECT account_expires_at FROM juhe_business.accounts WHERE id = $1`, "2027-01-01T00:00:00.000Z")
		inherited(`SELECT background_probe_enabled FROM juhe_business.accounts WHERE id = $1`, 1)
		inherited(`SELECT temporary_unavailable_continuous_probe_enabled FROM juhe_business.accounts WHERE id = $1`, 1)
		inherited(`SELECT expedited_recovery_enabled FROM juhe_business.accounts WHERE id = $1`, 1)
		inherited(`SELECT health_check_endpoint_mode FROM juhe_business.accounts WHERE id = $1`, "chat_completions")
		inherited(`SELECT balance_query_enabled FROM juhe_business.accounts WHERE id = $1`, 1)
		inherited(`SELECT capability_domain FROM juhe_business.accounts WHERE id = $1`, "chat")
		inherited(`SELECT config_revision FROM juhe_business.accounts WHERE id = $1`, 1)
		if got := queryString(t, db, `SELECT created_at FROM juhe_business.accounts WHERE id = $1`, id); got != testNowText {
			t.Fatalf("新账户 %s created_at = %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT updated_at FROM juhe_business.accounts WHERE id = $1`, id); got != testNowText {
			t.Fatalf("新账户 %s updated_at = %s", row.name, got)
		}
		if got := queryNullString(t, db, `SELECT authorization_instance_source_account_id FROM juhe_business.accounts WHERE id = $1`, id); got.Valid {
			t.Fatalf("新账户 %s 不得进入授权实例: %s", row.name, got.String)
		}
		if got := queryNullString(t, db, `SELECT deleted_at FROM juhe_business.accounts WHERE id = $1`, id); got.Valid {
			t.Fatalf("新账户 %s deleted_at 非空: %s", row.name, got.String)
		}
		// 子资源副本：连接行确定性 ID、endpoint modes、支持项、分组绑定。
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_connections WHERE account_id = $1`, id); n != 2 {
			t.Fatalf("新账户 %s 连接行数 = %d, want 2", row.name, n)
		}
		if got := queryString(t, db, `SELECT id FROM juhe_business.account_connections
			WHERE account_id = $1 AND connection_preset_code = 'chat_completions'`, id); got != connectionRowID(id, "chat_completions") {
			t.Fatalf("新账户 %s 连接行 ID 非确定性派生: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT base_url FROM juhe_business.account_connections
			WHERE account_id = $1 AND connection_preset_code = 'responses'`, id); got != "https://api.example.com/v2" {
			t.Fatalf("新账户 %s 连接 base_url 未继承: %s", row.name, got)
		}
		if got := queryInt(t, db, `SELECT enabled FROM juhe_business.account_connections
			WHERE account_id = $1 AND connection_preset_code = 'responses'`, id); got != 0 {
			t.Fatalf("新账户 %s 连接 enabled 未继承: %d", row.name, got)
		}
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_endpoint_modes em
			JOIN juhe_business.account_connections c ON c.id = em.connection_id WHERE c.account_id = $1`, id); n != 2 {
			t.Fatalf("新账户 %s endpoint modes = %d, want 2", row.name, n)
		}
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_supported_models WHERE account_id = $1`, id); n != 2 {
			t.Fatalf("新账户 %s 支持项数 = %d, want 2", row.name, n)
		}
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_supported_models
			WHERE account_id = $1 AND id = 'mdl-a' AND upstream_model = 'gpt-4o'`, id); n != 1 {
			t.Fatalf("新账户 %s 支持项副本不符", row.name)
		}
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.group_accounts WHERE account_id = $1`, id); n != 2 {
			t.Fatalf("新账户 %s 分组绑定数 = %d, want 2", row.name, n)
		}
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.group_accounts
			WHERE account_id = $1 AND group_id = 'grp-1' AND local_priority = 5 AND enabled = 1`, id); n != 1 {
			t.Fatalf("新账户 %s grp-1 绑定副本不符", row.name)
		}
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.group_accounts
			WHERE account_id = $1 AND group_id = 'grp-2' AND enabled = 0`, id); n != 1 {
			t.Fatalf("新账户 %s grp-2 绑定副本不符", row.name)
		}
		// entry mapping 副本：行 ID 按 gateway entryMappingRowID 重派、连接目标
		// 重指新账户连接副本、支持项同 ID、其余列保持。
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_entry_mappings WHERE account_id = $1`, id); n != 2 {
			t.Fatalf("新账户 %s entry mapping 副本数 = %d, want 2", row.name, n)
		}
		if got := queryString(t, db, `SELECT id FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o-2024-08-06'`, id); got != entryMappingRowID(id, "gpt-4o-2024-08-06", "chat_completions") {
			t.Fatalf("新账户 %s 映射行 ID 非确定性派生: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT target_connection_id FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o-2024-08-06'`, id); got != connectionRowID(id, "chat_completions") {
			t.Fatalf("新账户 %s 映射连接目标未重指新副本: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT target_connection_id FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o*'`, id); got != connectionRowID(id, "responses") {
			t.Fatalf("新账户 %s 第二映射连接目标未重指: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT target_supported_model_id FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o*'`, id); got != "mdl-b" {
			t.Fatalf("新账户 %s 映射支持项目标不符: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT source_match_mode FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o*'`, id); got != "prefix" {
			t.Fatalf("新账户 %s 映射 match_mode 未保持: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT target_endpoint_family FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o*'`, id); got != "responses" {
			t.Fatalf("新账户 %s 映射目标族未保持: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT enabled FROM juhe_business.account_entry_mappings
			WHERE account_id = $1 AND source_model = 'gpt-4o*'`, id); got != "0" {
			t.Fatalf("新账户 %s 映射 enabled 未保持: %s", row.name, got)
		}
		// 健康检查外键重指到新副本。
		if got := queryString(t, db, `SELECT health_check_supported_model_id FROM juhe_business.accounts WHERE id = $1`, id); got != "mdl-a" {
			t.Fatalf("新账户 %s 检查模型未回填: %s", row.name, got)
		}
		if got := queryString(t, db, `SELECT health_check_connection_id FROM juhe_business.accounts WHERE id = $1`, id); got != connectionRowID(id, "chat_completions") {
			t.Fatalf("新账户 %s 检查连接未重指: %s", row.name, got)
		}
		// key 运行态不复制。
		if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_api_key_runtime_states WHERE account_id = $1`, id); n != 0 {
			t.Fatalf("新账户 %s 不得复制 key 运行态", row.name)
		}
	}
	// entry mapping：源账户 2 行原样保留 + 每个新账户 2 行副本 = 6 行。
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_entry_mappings`); n != 6 {
		t.Fatalf("entry mapping 总行数 = %d, want 6（源 2 + 新账户 2×2）", n)
	}
	for _, sourceID := range []string{"entmap-src-1", "entmap-src-2"} {
		var accountID, targetConn string
		if err := db.QueryRow(`SELECT account_id, target_connection_id FROM juhe_business.account_entry_mappings
			WHERE id = $1`, sourceID).Scan(&accountID, &targetConn); err != nil {
			t.Fatalf("读源映射行 %s: %v", sourceID, err)
		}
		if accountID != "acc_src" {
			t.Fatalf("源映射行 %s 被改写账户: %s", sourceID, accountID)
		}
		wantConn := "conn-fixed-1"
		if sourceID == "entmap-src-2" {
			wantConn = "conn-fixed-2"
		}
		if targetConn != wantConn {
			t.Fatalf("源映射行 %s 连接目标被改写: %s, want %s", sourceID, targetConn, wantConn)
		}
	}
	// key 运行态全表仍 3 行且都挂在原账户。
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_api_key_runtime_states`); n != 3 {
		t.Fatalf("key 运行态总行数 = %d, want 3", n)
	}
	// 原账户健康外键未被改写。
	if got := queryString(t, db, `SELECT health_check_connection_id FROM juhe_business.accounts WHERE id = 'acc_src'`); got != "conn-fixed-1" {
		t.Fatalf("原账户检查连接被改写: %s", got)
	}

	// 单把池键账户：剥键补齐 api_key。
	sp := fetchPayload(t, db, "acc_sp")
	assertNoPoolKeys(t, sp, "acc_sp", "sk-sp-1", "base_url")
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_sp'`); rev != 3 {
		t.Fatalf("acc_sp config_revision = %d, want 3", rev)
	}
	if fp := queryString(t, db, `SELECT credential_fingerprint FROM juhe_business.accounts WHERE id = 'acc_sp'`); fp != credentialFingerprint("sk-sp-1") {
		t.Fatalf("acc_sp 指纹未重算")
	}

	// 已删除账户：仅剥键，名称与删除时间戳不动。
	del := fetchPayload(t, db, "acc_del")
	assertNoPoolKeys(t, del, "acc_del", "sk-d1")
	if name := queryString(t, db, `SELECT name FROM juhe_business.accounts WHERE id = 'acc_del'`); name != "已删多key账户" {
		t.Fatalf("已删除账户名被改写: %s", name)
	}
	if deleted := queryString(t, db, `SELECT deleted_at FROM juhe_business.accounts WHERE id = 'acc_del'`); deleted != seedTimeText {
		t.Fatalf("已删除账户 deleted_at 被改写: %s", deleted)
	}
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_del'`); rev != 3 {
		t.Fatalf("acc_del config_revision = %d, want 3", rev)
	}

	// 无池键账户完全不动。
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_plain'`); rev != 1 {
		t.Fatalf("acc_plain config_revision 被改写: %d", rev)
	}
	if updated := queryString(t, db, `SELECT updated_at FROM juhe_business.accounts WHERE id = 'acc_plain'`); updated != seedTimeText {
		t.Fatalf("acc_plain updated_at 被改写: %s", updated)
	}

	// key 作用域 incident 删除、账户级保留。
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_circuit_incidents WHERE scope_kind = 'key'`); n != 0 {
		t.Fatalf("key incident 未删除: %d", n)
	}
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.account_circuit_incidents WHERE scope_kind = 'account'`); n != 1 {
		t.Fatalf("account incident 应保留: %d", n)
	}

	// 幂等重跑：全量收敛态，0 行写入。
	totalAfterFirst := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts`)
	rerun, err := Apply(context.Background(), db, options)
	if err != nil {
		t.Fatalf("幂等重跑 Apply: %v", err)
	}
	if rerun.Pending() != 0 || !rerun.Applied || rerun.AccountsTotal != totalAfterFirst {
		t.Fatalf("幂等重跑报告 = %+v（账户总数 %d）", rerun, totalAfterFirst)
	}
	if len(rerun.Splits) != 0 || len(rerun.Strips) != 0 || len(rerun.Aborts) != 0 {
		t.Fatalf("幂等重跑仍有计划: splits %d strips %d aborts %d", len(rerun.Splits), len(rerun.Strips), len(rerun.Aborts))
	}
	if rerun.KeyCircuitIncidents != 0 || rerun.DeletedCircuitIncidents != 0 {
		t.Fatalf("幂等重跑 incident 计数 = %d/%d, want 0/0", rerun.KeyCircuitIncidents, rerun.DeletedCircuitIncidents)
	}
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts`); n != totalAfterFirst {
		t.Fatalf("幂等重跑新增账户行: %d -> %d", totalAfterFirst, n)
	}
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_src'`); rev != 6 {
		t.Fatalf("幂等重跑改写了原账户 revision: %d", rev)
	}
}

// TestNameConflictBatchInternalAndOwnerScoping 名称冲突预检：现有名冲突按 owner
// 隔离、批内编号名互查、冲突户零落库且不误伤其他账户。
func TestNameConflictBatchInternalAndOwnerScoping(t *testing.T) {
	db := openFixture(t)
	options := Options{Secret: testSecret, Now: testNow}

	// sys-1：两个同名多 key 账户，编号名集合重叠 → 先者拆分、后者批内中止。
	seedAccount(t, db, "acc_a", "sys-1", "acct", map[string]any{"api_keys": []any{"sk-a1", "sk-a2"}})
	seedAccount(t, db, "acc_b", "sys-1", "acct", map[string]any{"api_keys": []any{"sk-b1", "sk-b2"}})
	// sys-2：现有行 acct-1 占用编号名 → 冲突中止（owner 隔离：sys-1 的占用不外溢）。
	seedAccount(t, db, "acc_blocker", "sys-2", "acct-1", map[string]any{"api_key": "sk-blocker"})
	seedAccount(t, db, "acc_c", "sys-2", "acct", map[string]any{"api_keys": []any{"sk-c1", "sk-c2"}})

	manifest, err := Plan(context.Background(), db, options)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(manifest.Splits) != 1 || manifest.Splits[0].AccountID != "acc_a" {
		t.Fatalf("拆分计划 = %+v", manifest.Splits)
	}
	if len(manifest.Aborts) != 2 {
		t.Fatalf("中止计划数 = %d, want 2: %+v", len(manifest.Aborts), manifest.Aborts)
	}
	byAccount := map[string]AbortPlan{}
	for _, abort := range manifest.Aborts {
		if abort.Reason != AbortNameConflict {
			t.Fatalf("中止原因 = %s, want %s", abort.Reason, AbortNameConflict)
		}
		byAccount[abort.AccountID] = abort
	}
	// 批内互查：acc_b 撞上 acc_a 预留的编号名。
	abortB, ok := byAccount["acc_b"]
	if !ok || len(abortB.Conflicts) == 0 || !strings.Contains(abortB.Conflicts[0], "acct-1（现有账户 acct）") {
		t.Fatalf("acc_b 批内冲突明细 = %+v", abortB)
	}
	// 现有名冲突：acc_c 撞上同 owner 的 acct-1 现有行。
	abortC, ok := byAccount["acc_c"]
	if !ok || len(abortC.Conflicts) == 0 || !strings.Contains(abortC.Conflicts[0], "acct-1（现有账户 acct-1）") {
		t.Fatalf("acc_c 现有名冲突明细 = %+v", abortC)
	}

	if _, err := Apply(context.Background(), db, options); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// 只有 acc_a 拆分落库；acc_b/acc_c 零写入。
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE system_account_id = 'sys-1' AND name = 'acct'`); n != 1 {
		t.Fatalf("sys-1 原名 acct 行数 = %d, want 1（仅 acc_b 未动）", n)
	}
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE system_account_id = 'sys-1' AND name IN ('acct-1','acct-2')`); n != 2 {
		t.Fatalf("acc_a 拆分结果 = %d, want 2（原名 acct-1 + 新建 acct-2）", n)
	}
	payloadB := fetchPayload(t, db, "acc_b")
	if keysB, _ := credentialPoolKeys(payloadB); len(keysB) != 2 {
		t.Fatalf("中止户 acc_b 凭据被改写: %v", payloadB)
	}
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_b'`); rev != 1 {
		t.Fatalf("中止户 acc_b revision 被改写: %d", rev)
	}
	payloadC := fetchPayload(t, db, "acc_c")
	if keysC, _ := credentialPoolKeys(payloadC); len(keysC) != 2 {
		t.Fatalf("中止户 acc_c 凭据被改写: %v", payloadC)
	}
	// sys-2 只有 blocker + acc_c，无新建行。
	if n := queryInt(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE system_account_id = 'sys-2'`); n != 2 {
		t.Fatalf("sys-2 账户数 = %d, want 2", n)
	}
	if payload := fetchPayload(t, db, "acc_blocker"); payload["api_key"] != "sk-blocker" {
		t.Fatalf("blocker 凭据被改写: %v", payload)
	}
}

// TestAuthzInstanceAndDecryptFailureAborts 授权实例 fail-closed 与解密失败中止：
// 两类中止户零写入，其余账户正常拆分；实例命中统计与跟随说明齐备。
func TestAuthzInstanceAndDecryptFailureAborts(t *testing.T) {
	db := openFixture(t)
	options := Options{Secret: testSecret, Now: testNow}

	seedAccount(t, db, "acc_src", "sys-1", "带实例的账户", map[string]any{
		"api_keys": []any{"sk-s1", "sk-s2"},
		"base_url": "https://src.example.com",
	})
	// 引用 acc_src 的授权实例（无池键，不触发拆分）。
	seedAccount(t, db, "acc_inst2", "sys-1", "来源实例", map[string]any{
		"api_key": "sk-inst2",
	}, seedColumn{"authorization_instance_source_account_id", "acc_src"})
	// 持有池键的授权实例：fail-closed 按户中止。
	seedAccount(t, db, "acc_inst", "sys-1", "异常实例", map[string]any{
		"api_keys": []any{"sk-i1", "sk-i2"},
	}, seedColumn{"authorization_instance_source_account_id", "acc_other"})
	// 解密失败户：fail-closed 按户中止。
	seedAccount(t, db, "acc_bad", "sys-1", "坏信封账户", "not-an-envelope")

	manifest, err := Plan(context.Background(), db, options)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(manifest.Splits) != 1 || manifest.Splits[0].AccountID != "acc_src" {
		t.Fatalf("拆分计划 = %+v", manifest.Splits)
	}
	if manifest.AuthzInstanceHits != 1 || !reflect.DeepEqual(manifest.Splits[0].AuthzInstanceIDs, []string{"acc_inst2"}) {
		t.Fatalf("授权实例命中 = %d %v", manifest.AuthzInstanceHits, manifest.Splits[0].AuthzInstanceIDs)
	}
	if len(manifest.Aborts) != 2 {
		t.Fatalf("中止计划数 = %d, want 2: %+v", len(manifest.Aborts), manifest.Aborts)
	}
	byAccount := map[string]AbortPlan{}
	for _, abort := range manifest.Aborts {
		byAccount[abort.AccountID] = abort
	}
	if abort, ok := byAccount["acc_inst"]; !ok || abort.Reason != AbortAuthzInstance {
		t.Fatalf("acc_inst 中止 = %+v", abort)
	}
	abortBad, ok := byAccount["acc_bad"]
	if !ok || abortBad.Reason != AbortDecryptFailed || !strings.Contains(abortBad.Detail, "解密失败") {
		t.Fatalf("acc_bad 中止 = %+v", abortBad)
	}
	hasAbortNote := false
	for _, note := range manifest.Notes {
		if strings.Contains(note, "中止") {
			hasAbortNote = true
		}
	}
	if !hasAbortNote {
		t.Fatalf("缺中止说明: %v", manifest.Notes)
	}

	if _, err := Apply(context.Background(), db, options); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// acc_src 正常拆分；新账户不进入授权实例。
	newID := queryString(t, db, `SELECT id FROM juhe_business.accounts WHERE name = '带实例的账户-2'`)
	if newID == "" {
		t.Fatal("acc_src 拆分未落库")
	}
	if got := queryNullString(t, db, `SELECT authorization_instance_source_account_id FROM juhe_business.accounts WHERE id = $1`, newID); got.Valid {
		t.Fatalf("新账户误入授权实例: %s", got.String)
	}
	// 三类特殊户零写入。
	payloadInst := fetchPayload(t, db, "acc_inst")
	if keysI, _ := credentialPoolKeys(payloadInst); len(keysI) != 2 {
		t.Fatalf("授权实例中止户凭据被改写: %v", payloadInst)
	}
	if rev := queryInt(t, db, `SELECT config_revision FROM juhe_business.accounts WHERE id = 'acc_inst'`); rev != 1 {
		t.Fatalf("授权实例中止户 revision 被改写: %d", rev)
	}
	var badEnvelope string
	if err := db.QueryRow(`SELECT credentials_encrypted FROM juhe_business.accounts WHERE id = 'acc_bad'`).Scan(&badEnvelope); err != nil {
		t.Fatal(err)
	}
	if badEnvelope != "not-an-envelope" {
		t.Fatalf("解密失败中止户凭据被改写: %s", badEnvelope)
	}
	if payload := fetchPayload(t, db, "acc_inst2"); payload["api_key"] != "sk-inst2" {
		t.Fatalf("普通实例户凭据被改写: %v", payload)
	}
	// 拆分子账户凭证继承除池键外的保留键。
	origin := fetchPayload(t, db, "acc_src")
	assertNoPoolKeys(t, origin, "acc_src", "sk-s1", "base_url")
}
