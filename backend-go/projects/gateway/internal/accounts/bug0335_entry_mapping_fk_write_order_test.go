package accounts

// BUG-0335 回归（v27 形态）：replaceAccountSupportedModels 的写序必须先维护
// account_entry_mappings 的复合外键不变量，再替换 account_supported_models。
// fresh DDL（maintenance 生产形态，原 SQLite 形态的 PG 对应物）声明复合外键
// (account_id, target_supported_model_id) → account_supported_models(account_id, id)
// （自定义模型与模型映射设计 §6.1，无级联动作）；修复前支持模型集合变化时先
// DELETE account_supported_models，仍指向被替换支持项的入口映射悬空，DELETE
// 被 23503 拦截（生产编辑账户保存 500）。本文件用 maintenance fresh 生产 DDL
// （bootstrap.EnsurePostgres，PG 外键恒生效——原 SQLite 臂经
// `PRAGMA foreign_keys = ON` 启用）对复合外键真实生效的写序做回归验证。

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// bug0335FreshStore 建 pgtestkit 隔离库上的生产 fresh DDL 连接（外键约束
// 恒生效，否则回归退化为纯语句序列断言）。
func bug0335FreshStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := newFreshPGDatabase(t)
	bug0335SeedOwner(t, db, "owner-bug0335")
	bug0335SeedOwner(t, db, "owner-bug0335b")
	store, err := NewStore(db, testSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, db
}

// bug0335SeedOwner 落 fresh DDL 属主行（accounts.system_account_id 生产外键，
// 种子必须满足，避免与被测复合外键混淆）。
func bug0335SeedOwner(t *testing.T, db *sql.DB, owner string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO system_accounts (id, username, display_name, password_hash, created_at, updated_at)
		VALUES ($1, $2, $3, 'hash', $4, $5)`, owner, owner, owner, "2026-01-01T00:00:00.000Z", "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatalf("seed owner %s: %v", owner, err)
	}
}

// bug0335SeedAccount 建 vendor + gpt api_key 账户（owner 即 system_account_id）。
// v27 延迟守卫触发器：账户行 + 临时锚点支持项 + 检查模型回填同事务提交
// （终态资源账户检查模型非 NULL）；锚点项名不与被测支持集合重叠，被
// replaceAccountSupportedModels 替换时随悬空清理移除。
func bug0335SeedAccount(t *testing.T, db *sql.DB, accountID, owner, now string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO vendors (id, code, name, created_at, updated_at)
		VALUES ($1, 'gpt', 'GPT', $2, $3)`, "ven-"+owner, now, now); err != nil {
		t.Fatalf("seed vendor: %v", err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// revision 41 终态：accounts.protocol_face NOT NULL，fresh DDL 裸插显式给协议。
	if _, err := tx.Exec(`INSERT INTO accounts (id, system_account_id, vendor_code, connection_driver_code,
		name, account_type, status, credentials_encrypted, capability_domain, protocol_face,
		created_at, updated_at)
		VALUES ($1, $2, 'gpt', 'gpt', $3, 'api_key', 'active', 'sealed', 'chat', 'chat_completions', $4, $5)`,
		accountID, owner, accountID, now, now); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, 'supmdl-anchor-'||$1, 'bug0335-anchor-exact', 'exact', $2, $3)`, accountID, now, now); err != nil {
		t.Fatalf("seed anchor support item: %v", err)
	}
	if _, err := tx.Exec(`UPDATE accounts SET health_check_supported_model_id = 'supmdl-anchor-'||$1
		WHERE id = $1`, accountID); err != nil {
		t.Fatalf("seed check model backfill: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed account tx（延迟守卫触发器终态）: %v", err)
	}
}

// bug0335SeedSupportItem 直插一个 v27 identity 支持项（确定性伪 ID）。
func bug0335SeedSupportItem(t *testing.T, db *sql.DB, accountID, itemID, upstreamModel, now string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', $4, $5)
		ON CONFLICT (account_id, upstream_model) DO NOTHING`, accountID, itemID, upstreamModel, now, now); err != nil {
		t.Fatalf("seed support item %s: %v", itemID, err)
	}
}

// bug0335SeedEntryMapping 直插一条入口映射行（target 指向给定支持项 id）。
// 前置：账户已有 account_connections 行 'conn-' + accountID。
func bug0335SeedEntryMapping(t *testing.T, db *sql.DB, accountID, mappingID, targetItemID, now string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO account_entry_mappings (id, account_id, source_model,
		source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id,
		target_endpoint_family, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, 'exact', 'chat_completions', $4, $5, 'chat_completions', 1, $6, $7)`,
		mappingID, accountID, "src-"+mappingID, "conn-"+accountID, targetItemID, now, now); err != nil {
		t.Fatalf("seed entry mapping %s: %v", mappingID, err)
	}
}

// TestBug0335ReplaceSupportedModelsCleansDanglingEntryMappings 是生产 500 的
// 复现场景（v27 形态）：支持项集合 {m1, m2} + 指向 m1 与 m2 的入口映射各一条，
// 替换为 {m2, m3}。修复前调用在支持项 DELETE 处因复合外键失败；修复后成功，
// 且指向被替换支持项（m1）的映射被清理、指向幸存项（m2）的映射保留。
// 检查模型引用预指向幸存项 m2（复合外键 RESTRICT：检查模型引用的支持项
// 不允许被替换移除）。
func TestBug0335ReplaceSupportedModelsCleansDanglingEntryMappings(t *testing.T) {
	store, db := bug0335FreshStore(t)
	ctx := context.Background()
	now := "2026-10-23T00:00:00.000Z"

	bug0335SeedAccount(t, db, "acc-bug0335", "owner-bug0335", now)
	bug0335SeedSupportItem(t, db, "acc-bug0335", "supmdl-33-m1", "gpt-33-m1", now)
	bug0335SeedSupportItem(t, db, "acc-bug0335", "supmdl-33-m2", "gpt-33-m2", now)
	// 检查模型引用指向幸存项（RESTRICT 外键要求引用项存活）。
	if _, err := db.Exec(`UPDATE accounts SET health_check_supported_model_id = 'supmdl-33-m2'
		WHERE id = 'acc-bug0335'`); err != nil {
		t.Fatal(err)
	}
	// 入口映射的复合外键 (account_id, target_connection_id) 要求连接行同账户。
	if _, err := db.Exec(`INSERT INTO account_connections (id, account_id, connection_preset_code,
		protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ('conn-acc-bug0335', 'acc-bug0335', 'gpt_openai_v1', 'openai_v1',
		'https://api.openai.com/v1', 1, $1, $2)`, now, now); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	bug0335SeedEntryMapping(t, db, "acc-bug0335", "em-bug0335-m1", "supmdl-33-m1", now)
	bug0335SeedEntryMapping(t, db, "acc-bug0335", "em-bug0335-m2", "supmdl-33-m2", now)

	// 回归前提自证：复合外键在测试库真实生效——修复前的旧写序第一步（未处理
	// 入口映射先删支持项集合）必须被外键拒绝（SQLite
	// "FOREIGN KEY constraint failed"，PG 即 23503/SQLSTATE 约束违反）。
	if _, err := db.Exec(`DELETE FROM account_supported_models WHERE account_id = 'acc-bug0335'`); err == nil {
		t.Fatal("悬空入口映射下的支持项删除未被外键拦截：测试库外键未生效，回归前提不成立")
	}

	// 修复对象调用：同事务内先解析 next → 清理悬空映射 → 替换支持项集合。
	if err := store.replaceAccountSupportedModels(ctx, db, "acc-bug0335", "gpt",
		[]accountscore.SupportedModelInput{
			{Model: "gpt-33-m2", MatchMode: accountscore.SupportMatchModeExact},
			{Model: "gpt-33-m3", MatchMode: accountscore.SupportMatchModeExact},
		}, now); err != nil {
		t.Fatalf("replaceAccountSupportedModels 应先清悬空映射再替换支持项：%v", err)
	}

	var supported []string
	rows, err := db.Query(`SELECT upstream_model FROM account_supported_models
		WHERE account_id = 'acc-bug0335' ORDER BY upstream_model`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		supported = append(supported, model)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(supported) != 2 || supported[0] != "gpt-33-m2" || supported[1] != "gpt-33-m3" {
		t.Fatalf("支持项集合应为 [gpt-33-m2 gpt-33-m3]：%v", supported)
	}
	var m1Mappings, m2Mappings int
	if err := db.QueryRow(`SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = 'acc-bug0335'
		AND target_supported_model_id = 'supmdl-33-m1'`).Scan(&m1Mappings); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = 'acc-bug0335'
		AND target_supported_model_id = 'supmdl-33-m2'`).Scan(&m2Mappings); err != nil {
		t.Fatal(err)
	}
	if m1Mappings != 0 || m2Mappings != 1 {
		t.Fatalf("指向被替换项 m1 的映射应清理、指向幸存项 m2 的映射应保留：m1=%d m2=%d", m1Mappings, m2Mappings)
	}
	// 检查模型引用的幸存项仍在，账户行守卫终态不受影响。
	if got := db.QueryRow(`SELECT health_check_supported_model_id FROM accounts WHERE id = 'acc-bug0335'`); got == nil {
		t.Fatal("检查模型引用不应被替换动作清除")
	}
}

// TestBug0335ReplaceSupportedModelsEmptySetRejected 是子场景 B 的 v27 契约
// （自定义模型与模型映射设计 §5.3：每个账户至少一个 exact 锚点，纯通配/空
// 集合拒绝）：next 支持项集合为空（如导入空数组）时 replaceAccountSupportedModels
// 显式报错，支持项与入口映射保持不变，不静默清空账户能力声明。
func TestBug0335ReplaceSupportedModelsEmptySetRejected(t *testing.T) {
	store, db := bug0335FreshStore(t)
	ctx := context.Background()
	now := "2026-10-23T00:00:00.000Z"

	bug0335SeedAccount(t, db, "acc-bug0335b", "owner-bug0335b", now)
	bug0335SeedSupportItem(t, db, "acc-bug0335b", "supmdl-33b-m1", "gpt-33-m1", now)
	// 检查模型引用指向被测支持项（m1）。
	if _, err := db.Exec(`UPDATE accounts SET health_check_supported_model_id = 'supmdl-33b-m1'
		WHERE id = 'acc-bug0335b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO account_connections (id, account_id, connection_preset_code,
		protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ('conn-acc-bug0335b', 'acc-bug0335b', 'gpt_openai_v1', 'openai_v1',
		'https://api.openai.com/v1', 1, $1, $2)`, now, now); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	bug0335SeedEntryMapping(t, db, "acc-bug0335b", "em-bug0335b-m1", "supmdl-33b-m1", now)

	err := store.replaceAccountSupportedModels(ctx, db, "acc-bug0335b", "gpt", nil, now)
	if err == nil || !strings.Contains(err.Error(), "账户支持模型不能为空") {
		t.Fatalf("空集合替换应按 v27 锚点契约拒绝：%v", err)
	}
	var supported, mappings int
	if err := db.QueryRow(`SELECT COUNT(*) FROM account_supported_models WHERE account_id = 'acc-bug0335b'`).Scan(&supported); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM account_entry_mappings WHERE account_id = 'acc-bug0335b'`).Scan(&mappings); err != nil {
		t.Fatal(err)
	}
	if supported != 2 || mappings != 1 {
		t.Fatalf("拒绝后支持项与入口映射应保持原状（含锚点项）：supported=%d mappings=%d", supported, mappings)
	}
}
