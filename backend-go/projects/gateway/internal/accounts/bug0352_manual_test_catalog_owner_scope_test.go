package accounts

// BUG-0352 回归（P5c1 目标态）：人工测试目录只保留 builtin/global 两元组。
// personal scope 与 models.system_account_id 已随目标 schema 退役，目录解析
// 不再按账户所有者过滤；同名 global 行按 scope 优先级覆盖 builtin，且对所有
// 调用者一致。本文件保留目录合并、账户测试视图与已保存草稿 owner 的真实断言，
// 不再保留「他人 personal 行不遮蔽」这类已无对象的用例。

import (
	"context"
	"testing"
	"time"
)

func bug0352Contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func bug0352SameModes(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for _, value := range left {
		if !bug0352Contains(right, value) {
			return false
		}
	}
	return true
}

// TestBug0352AuthorizedInstanceTestViewUsesSourceOwner 覆盖授权实例 POST /test
// 的 owner 错配：实例行 system_account_id 是被授权用户（grantee），但人工测试
// 的目录解析必须使用来源账户 owner（FindManualTestContextRow 的 COALESCE
// 结果）。该 owner 仍用于账户级权限/上下文，不参与 models 目录过滤。
func TestBug0352AuthorizedInstanceTestViewUsesSourceOwner(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	ctx := context.Background()
	ownerID := env.login(t, "bug0352-src-owner", "bug0352-pass", "user")
	memberID := env.login(t, "bug0352-member", "bug0352-pass", "user")
	env.seedAccount(t, "acc-bug0352-src", ownerID, "bug0352-source", "active")
	env.seedProviderAndDefaultGroup(t, memberID)
	env.seedTeamMember(t, "team-bug0352", ownerID, memberID)

	// 授权大简化后团队发放不再直接落 runtime 行（成员领取时才装载）；本测
	// 只关注人工测试目录的 owner 解析，直接种一条已领取形态的 runtime 行。
	now := time.Now().UTC().Format(time.RFC3339Nano)
	env.exec(t, `INSERT INTO resource_authorizations (id, resource_type, resource_id,
		resource_owner_system_account_id, grantee_system_account_id, scope, status,
		effective_source_type, effective_source_team_id, created_by, created_at, updated_at)
		VALUES ('ra-bug0352', 'account', 'acc-bug0352-src', ?, ?, 'use', 'active',
		'manual', 'team-bug0352', ?, ?, ?)`, ownerID, memberID, ownerID, now, now)
	runtimeID := env.queryCell(t, `SELECT id FROM resource_authorizations
		WHERE grantee_system_account_id = ? AND resource_id = 'acc-bug0352-src'`, memberID)
	if runtimeID == "" {
		t.Fatal("授权运行时行缺失")
	}
	// 实例由 Node 写入被授权用户命名空间（system_account_id = grantee）。
	env.seedAuthorizationInstance(t, "acc-bug0352-inst", memberID, runtimeID, "acc-bug0352-src")
	// 人工测试的 exact 支持项必须跟随来源账户：目录外自定义模型也要能在实例
	// 测试上下文里读到（实例行自身不持有支持项）。
	env.seedSupportItem(t, "acc-bug0352-src", "src-custom-model")

	view, err := env.store.FindAccountForTestView(ctx, AccessScope{ViewerID: memberID}, "acc-bug0352-inst")
	if err != nil || view == nil {
		t.Fatalf("授权实例测试视图应返回：%v %v", err, err)
	}
	if view.item.OwnerSystemAccountID != memberID {
		t.Fatalf("实例行 owner 应为被授权用户：%s", view.item.OwnerSystemAccountID)
	}
	if view.ownerSystemAccountID != ownerID {
		t.Fatalf("测试视图应使用来源账户 owner：%s", view.ownerSystemAccountID)
	}
	if got := view.manualContext().OwnerSystemAccountID; got != ownerID {
		t.Fatalf("manualContext 应使用来源账户 owner：%s", got)
	}
	if !bug0352Contains(view.manualContext().SupportedModels, "src-custom-model") {
		t.Fatalf("实例测试上下文应读取来源账户 exact 支持项：%v", view.manualContext().SupportedModels)
	}
}

// TestBug0352SavedDraftUsesAccountOwnerNotGroupOwner 覆盖已保存账户草稿测试的
// owner 推导：prepare 链按 group.ownerAccountID 造快照，管理员用他人 groupId
// 提交时 owner 会变成 group 主；saved 链必须以账户归属覆盖。目录本身已是
// builtin/global 两元组，owner 覆盖不再影响模型可见性，但仍决定账户级上下文。
func TestBug0352SavedDraftUsesAccountOwnerNotGroupOwner(t *testing.T) {
	env := newTestEnv(t)
	env.exec(t, w14bTestCatalogRows)
	ctx := context.Background()
	adminID := env.login(t, "root", "root-pass", "super_admin")
	accountOwnerID := env.login(t, "bug0352-draft-owner", "bug0352-pass", "user")
	groupOwnerID := env.login(t, "bug0352-group-owner", "bug0352-pass", "user")
	env.seedAccount(t, "acc-bug0352-draft", accountOwnerID, "bug0352-draft", "active")
	// 协议单选：saved 草稿以账户行 protocol_face 为权威，Responses 账户的草稿
	// 只按 Responses 面解析（下方 responses 形态断言依赖该行值）。
	env.exec(t, `UPDATE accounts SET protocol_face = 'responses' WHERE id = 'acc-bug0352-draft'`)
	env.seedProviderAndDefaultGroup(t, groupOwnerID)
	groupID := "grp-default-" + groupOwnerID

	access := AccessScope{ViewerID: adminID, IsAdmin: true}
	view, err := env.store.FindAccountForTestView(ctx, access, "acc-bug0352-draft")
	if err != nil || view == nil {
		t.Fatalf("已保存账户测试视图应返回：%v %v", view, err)
	}
	draft, err := env.store.savedAccountDraftTestSnapshot(ctx, view, &TestDraftAccountInput{
		ProviderCode: "gpt", Name: "bug0352-draft",
		HealthCheckModel: "gpt-4o-mini", HealthCheckEndpointMode: "responses_sse", GroupID: groupID,
		Credentials:     Credentials{"api_key": "sk-bug0352-draft", "base_url": "https://api.openai.com/v1"},
		SupportedModels: []string{"gpt-4o-mini"},
	}, access)
	if err != nil {
		t.Fatalf("已保存账户草稿快照应成功：%v", err)
	}
	if draft.OwnerSystemAccountID != accountOwnerID {
		t.Fatalf("草稿 owner 应为账户归属（修复前为 group 主）：%s", draft.OwnerSystemAccountID)
	}
	if draft.StateTargetAccountID == nil || *draft.StateTargetAccountID != "acc-bug0352-draft" {
		t.Fatalf("草稿目标账户不符：%v", draft.StateTargetAccountID)
	}
	capabilities, err := env.store.AccountManualTestModelCapabilities(ctx,
		manualTestCapabilitiesContextFromDraft(draft), "gpt-4o-mini")
	if err != nil {
		t.Fatalf("草稿能力查询应成功：%v", err)
	}
	if !bug0352Contains(capabilities.TestEndpointModes, "responses_sse") ||
		!bug0352Contains(capabilities.TestEndpointModes, "responses_json") {
		t.Fatalf("草稿目录解析应命中 builtin 行：%+v", capabilities)
	}
}

// TestBug0352SavedDraftImagesEvidenceUsesAccountOwner 覆盖 saved draft 的
// images_json 目录证据路径：目录行只来自 builtin/global，证据查询与 owner 无关，
// 但仍必须绑定已保存账户的上下文而不是 group 主草稿上下文。
func TestBug0352SavedDraftImagesEvidenceUsesAccountOwner(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	adminID := env.login(t, "root", "root-pass", "super_admin")
	accountOwnerID := env.login(t, "bug0352-image-owner", "bug0352-pass", "user")
	groupOwnerID := env.login(t, "bug0352-image-group-owner", "bug0352-pass", "user")
	env.seedAccount(t, "acc-bug0352-image", accountOwnerID, "bug0352-image", "active")
	env.seedProviderAndDefaultGroup(t, groupOwnerID)
	groupID := "grp-default-" + groupOwnerID

	env.exec(t, `INSERT INTO models (id, vendor_code, public_model, upstream_model, scope, status,
		supported_endpoint_modes_json, release_date, catalog_visible, created_at, updated_at)
		VALUES ('mdl-bug0352-image-builtin', 'gpt', 'gpt-image-bug0352', 'gpt-image-bug0352', 'builtin', 'active',
			'["images_json"]', '2026-01-01', true, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	// 同名 global 行：同样声明 images_json，按 scope 优先级覆盖 builtin；
	// 证据查询必须命中 global 行而不是报缺失。
	env.exec(t, `INSERT INTO models (id, vendor_code, public_model, upstream_model, scope, status,
		supported_endpoint_modes_json, release_date, catalog_visible, created_at, updated_at)
		VALUES ('mdl-bug0352-image-global', 'gpt', 'gpt-image-bug0352', 'gpt-image-bug0352', 'global', 'active',
			'["images_json"]', '2026-01-01', false, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)

	access := AccessScope{ViewerID: adminID, IsAdmin: true}
	view, err := env.store.FindAccountForTestView(ctx, access, "acc-bug0352-image")
	if err != nil || view == nil {
		t.Fatalf("已保存账户测试视图应返回：%v %v", view, err)
	}
	draft, err := env.store.savedAccountDraftTestSnapshot(ctx, view, &TestDraftAccountInput{
		ProviderCode: "gpt", Name: "bug0352-image",
		HealthCheckModel: "gpt-image-bug0352", HealthCheckEndpointMode: "images_json", GroupID: groupID,
		Credentials:     Credentials{"api_key": "sk-bug0352-image", "base_url": "https://api.openai.com/v1"},
		SupportedModels: []string{"gpt-image-bug0352"},
	}, access)
	if err != nil {
		t.Fatalf("saved draft images 证据应成功：%v", err)
	}
	if draft.OwnerSystemAccountID != accountOwnerID {
		t.Fatalf("草稿 owner 应为账户归属：%s", draft.OwnerSystemAccountID)
	}
	if draft.HealthCheckEndpointMode != "images_json" {
		t.Fatalf("images 检查形态不符：%s", draft.HealthCheckEndpointMode)
	}
}
