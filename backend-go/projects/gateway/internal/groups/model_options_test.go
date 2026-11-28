package groups

import (
	"context"
	"testing"
)

// T34 / revision 37：分组模型参考候选是分组内启用账户的声明投影（与
// /v1/models 共用 accountmodel.ProjectDeclaredModels）：exact 支持项直接加入
// （目录外也加入）、prefix 支持项只投影目录 status='active' 的具体
// upstream_model、映射源按 exact 加入 / prefix 替换；不返回星号字面量。
// 标准组与超级分组（成员并集）都覆盖；授权实例走来源账户事实主体。
func TestListGroupModelOptions(t *testing.T) {
	env := newTestEnv(t)
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS juhe_business.models (
			id TEXT PRIMARY KEY, vendor_code TEXT, public_model TEXT NOT NULL,
			upstream_model TEXT NOT NULL, scope TEXT NOT NULL DEFAULT 'builtin',
			status TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS juhe_business.account_supported_models (
			account_id TEXT NOT NULL, id TEXT NOT NULL, upstream_model TEXT NOT NULL,
			match_mode TEXT NOT NULL DEFAULT 'exact', catalog_model_id TEXT,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
			PRIMARY KEY (account_id, id))`,
		`CREATE TABLE IF NOT EXISTS juhe_business.account_entry_mappings (
			id TEXT NOT NULL PRIMARY KEY, account_id TEXT NOT NULL, source_model TEXT NOT NULL,
			source_match_mode TEXT NOT NULL DEFAULT 'exact', source_endpoint_family TEXT NOT NULL,
			target_connection_id TEXT NOT NULL, target_supported_model_id TEXT NOT NULL,
			target_endpoint_family TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
	} {
		if _, err := env.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, is_default, group_type, group_kind, created_at, updated_at)
		VALUES ('g-std', 'owner', '标准组', 1, 0, 'personal', 'standard', '2026-01-01', '2026-01-01'),
		       ('g-super', 'owner', '超级组', 1, 0, 'personal', 'super', '2026-01-01', '2026-01-01'),
		       ('g-member', 'owner', '成员组', 1, 0, 'personal', 'standard', '2026-01-01', '2026-01-01')`)
	env.exec(t, `INSERT INTO super_group_members (id, super_group_id, member_group_id, priority, enabled, created_at, updated_at)
		VALUES ('sgm-1', 'g-super', 'g-member', 0, 1, '2026-01-01', '2026-01-01')`)
	env.exec(t, `INSERT INTO accounts (id, system_account_id, deleted_at, created_at) VALUES
		('a-std', 'owner', NULL, '2026-01-01'), ('a-member', 'owner', NULL, '2026-01-01'),
		('a-prefix-only', 'owner', NULL, '2026-01-01')`)
	env.exec(t, `INSERT INTO group_accounts (system_account_id, group_id, account_id, enabled, created_at, updated_at) VALUES
		('owner', 'g-std', 'a-std', 1, '2026-01-01', '2026-01-01'),
		('owner', 'g-std', 'a-prefix-only', 1, '2026-01-01', '2026-01-01'),
		('owner', 'g-member', 'a-member', 1, '2026-01-01', '2026-01-01')`)
	env.exec(t, `INSERT INTO models (id, vendor_code, public_model, upstream_model, scope, status, created_at, updated_at) VALUES
		('m-1', NULL, '显示名一', 'generic-model', 'builtin', 'active', '2026-01-01', '2026-01-01'),
		('m-2', NULL, '显示名二', 'generic-v2', 'global', 'active', '2026-01-01', '2026-01-01'),
		('m-3', NULL, '显示名三', 'generic-other', 'builtin', 'active', '2026-01-01', '2026-01-01'),
		('m-4', NULL, '显示名四', 'generic-disabled', 'builtin', 'disabled', '2026-01-01', '2026-01-01'),
		('m-5', 'gpt', 'gpt-model-display', 'gpt-model', 'builtin', 'active', '2026-01-01', '2026-01-01'),
		('m-6', NULL, '显示名六', 'evil-1', 'builtin', 'active', '2026-01-01', '2026-01-01')`)
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id, created_at, updated_at) VALUES
		('a-std', 'sm-exact', 'generic-model', 'exact', 'm-1', '2026-01-01', '2026-01-01'),
		('a-std', 'sm-prefix', 'generic-*', 'prefix', NULL, '2026-01-01', '2026-01-01'),
		('a-std', 'sm-outside', 'outside-model', 'exact', NULL, '2026-01-01', '2026-01-01'),
		('a-prefix-only', 'sm-evil', 'evil-*', 'prefix', NULL, '2026-01-01', '2026-01-01'),
		('a-member', 'sm-gpt', 'gpt-model', 'exact', 'm-5', '2026-01-01', '2026-01-01')`)
	env.exec(t, `INSERT INTO account_entry_mappings (id, account_id, source_model, source_match_mode,
		source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family,
		enabled, created_at, updated_at) VALUES
		('map-alias', 'a-std', 'alias-image', 'exact', 'images', 'conn-1', 'sm-exact', 'images', 1, '2026-01-01', '2026-01-01'),
		('map-company', 'a-std', 'company-*', 'prefix', 'video_generation', 'conn-1', 'sm-prefix', 'video_generation', 1, '2026-01-01', '2026-01-01'),
		('map-off', 'a-std', 'off-*', 'prefix', 'video_generation', 'conn-1', 'sm-prefix', 'video_generation', 0, '2026-01-01', '2026-01-01')`)

	store, err := NewStore(env.db, nil, nil, env.inval)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	access := AccessScope{ViewerID: "owner"}
	std, err := store.ListGroupModelOptions(ctx, "g-std", "", 50, access)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"alias-image",
		"company-model", "company-other", "company-v2",
		"generic-model", "generic-other", "generic-v2",
		"outside-model",
	}
	if len(std) != len(want) {
		t.Fatalf("standard options = %+v, want %v", std, want)
	}
	for index := range want {
		if std[index].Name != want[index] {
			t.Fatalf("standard options[%d] = %q, want %q（全量 %+v）", index, std[index].Name, want[index], std)
		}
	}
	for _, item := range std {
		if item.Name == "generic-*" || item.Name == "off-" || item.Name == "generic-disabled" || item.Name == "evil-1" {
			t.Fatalf("不得返回星号字面量、停用映射、目录非 active 名或无 exact 锚点账户的投影：%+v", item)
		}
	}

	super, err := store.ListGroupModelOptions(ctx, "g-super", "", 50, access)
	if err != nil || len(super) != 1 || super[0].Name != "gpt-model" {
		t.Fatalf("super options = %+v err=%v", super, err)
	}
	filtered, err := store.ListGroupModelOptions(ctx, "g-std", "GENERIC", 50, access)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 3 || filtered[0].Name != "generic-model" || filtered[1].Name != "generic-other" || filtered[2].Name != "generic-v2" {
		t.Fatalf("keyword 投影过滤错误: %+v", filtered)
	}
	limited, err := store.ListGroupModelOptions(ctx, "g-std", "", 2, access)
	if err != nil || len(limited) != 2 || limited[0].Name != "alias-image" || limited[1].Name != "company-model" {
		t.Fatalf("limit 错误: %+v err=%v", limited, err)
	}
}
