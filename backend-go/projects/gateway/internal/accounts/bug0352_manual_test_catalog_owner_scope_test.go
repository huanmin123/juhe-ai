package accounts

// BUG-0352 回归（P5c1 目标态）：人工测试目录只保留 builtin/global 两元组。
// personal scope 与 models.system_account_id 已随目标 schema 退役，目录解析
// 不再按账户所有者过滤；同名 global 行按 scope 优先级覆盖 builtin，且对所有
// 调用者一致。本文件保留目录合并、账户测试视图与已保存草稿 owner 的真实断言，
// 不再保留「他人 personal 行不遮蔽」这类已无对象的用例。

import (
	"context"
	"strings"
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

func TestBug0352ManualTestCatalogGlobalScopeWins(t *testing.T) {
	env := newTestEnv(t)
	env.exec(t, w14bTestCatalogRows)
	ownerID := w14bSeedTestAccount(t, env, "acc-bug0352-oauth", "bug0352-oauth")
	// 生产账户为 OAuth（凭证无 supported_endpoint_modes，默认集为 responses 双形态）。
	env.exec(t, `UPDATE accounts SET account_type = 'oauth' WHERE id = 'acc-bug0352-oauth'`)

	ctx := context.Background()
	scope := AccessScope{ViewerID: ownerID, IsAdmin: true}
	got, err := env.store.FindManualTestOptionsContext(ctx, "acc-bug0352-oauth", &scope)
	if err != nil || got == nil {
		t.Fatalf("测试上下文应返回：%v %v", got, err)
	}
	if got.OwnerSystemAccountID != ownerID {
		t.Fatalf("账户归属不符：%s", got.OwnerSystemAccountID)
	}

	// 无 global 行时命中 builtin 行：OAuth 账户保持 responses 双形态。
	item, err := env.store.findTestCatalogItem(ctx, "gpt", "gpt-4o-mini")
	if err != nil || item == nil {
		t.Fatalf("目录解析应返回 builtin 行：%v %v", item, err)
	}
	if item.Mode != "responses" || !bug0352Contains(item.SupportedAPIProtocols, "responses") {
		t.Fatalf("builtin 行解析不符：%+v", *item)
	}

	// 列表路径与能力路径共用单一 loader：选项形态必须与能力解析一致。
	// OAuth 形态契约未变（AccountTestEndpointModeOrder /
	// DefaultOpenAIEndpointModes 对 oauth 只产出 responses 双形态）：能力断言
	// 只能落在 builtin 四形态行下取 responses 双形态。73b1cb8b1 P5c1 重写把该
	// 断言移到 global chat-only 行胜出之后并改为 chat 双形态，与 OAuth 形态
	// 契约冲突（收口欠账），此处按生产行为回正：chat-only 目录行对 OAuth 账户
	// 本就无可测形态（BUG-0352 生产现象在 P5c1 语义下的保留臂——行对所有人
	// 可见，但仍不可测）。
	capabilities, err := env.store.AccountManualTestModelCapabilities(ctx, got, "gpt-4o-mini")
	if err != nil {
		t.Fatalf("账户能力查询应成功：%v", err)
	}
	if !bug0352Contains(capabilities.TestEndpointModes, "responses_sse") ||
		!bug0352Contains(capabilities.TestEndpointModes, "responses_json") {
		t.Fatalf("builtin 目录下 OAuth 测试形态应为 responses 双形态：%+v", capabilities)
	}
	options, err := env.store.AccountManualTestOptions(ctx, got, ManualTestOptionsQuery{Limit: 50})
	if err != nil {
		t.Fatalf("测试选项列表应成功：%v", err)
	}
	var optionModes []string
	for _, option := range options {
		if option.ID == "gpt-4o-mini" {
			optionModes = option.TestEndpointModes
			break
		}
	}
	if optionModes == nil {
		t.Fatalf("选项列表缺少 gpt-4o-mini：%+v", options)
	}
	if !bug0352SameModes(optionModes, capabilities.TestEndpointModes) {
		t.Fatalf("列表形态与能力形态应一致：options=%v capabilities=%v",
			optionModes, capabilities.TestEndpointModes)
	}

	// 同名 global 行：只有 chat 双形态，status active、catalog_visible=false
	// （custom 目录臂沿旧表语义不看可见性）。global 优先级高于 builtin，且不再
	// 按 system_account_id 过滤——不同用户看到同一结果。
	env.exec(t, `INSERT INTO models (id, vendor_code, public_model, upstream_model, scope, status,
		supported_endpoint_modes_json, release_date, catalog_visible, created_at, updated_at)
		VALUES ('mdl-bug0352-global', 'gpt', 'gpt-4o-mini', 'gpt-4o-mini', 'global', 'active',
			'["chat_json","chat_sse"]', '2026-01-01', false, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)

	item, err = env.store.findTestCatalogItem(ctx, "gpt", "gpt-4o-mini")
	if err != nil || item == nil {
		t.Fatalf("全局目录解析应返回 global 行：%v %v", item, err)
	}
	if item.Mode != "chat" || len(item.SupportedAPIProtocols) != 1 ||
		item.SupportedAPIProtocols[0] != "chat_completions" {
		t.Fatalf("global 行应按优先级胜出：%+v", *item)
	}

	// global chat-only 行胜出后：OAuth 账户形态集（responses 双形态）与目录
	// 协议（chat_completions）无交集，能力查询显式 400，选项列表同步剔除该
	// 模型（空形态不进候选——列表可见 = 能力可测）。
	_, err = env.store.AccountManualTestModelCapabilities(ctx, got, "gpt-4o-mini")
	if err == nil || !strings.Contains(err.Error(), "没有可用于连接测试的请求形态") {
		t.Fatalf("chat-only global 行对 OAuth 账户应无可测形态 400：%v", err)
	}
	options, err = env.store.AccountManualTestOptions(ctx, got, ManualTestOptionsQuery{Limit: 50})
	if err != nil {
		t.Fatalf("测试选项列表应成功：%v", err)
	}
	for _, option := range options {
		if option.ID == "gpt-4o-mini" {
			t.Fatalf("无可测形态的模型不应进选项列表：%+v", option)
		}
	}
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

	view, err := env.store.FindAccountForTestView(ctx, AccessScope{ViewerID: memberID}, "acc-bug0352-inst")
	if err != nil || view == nil {
		t.Fatalf("授权实例测试视图应返回：%v %v", view, err)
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
	env.seedProviderAndDefaultGroup(t, groupOwnerID)
	groupID := "grp-default-" + groupOwnerID

	access := AccessScope{ViewerID: adminID, IsAdmin: true}
	view, err := env.store.FindAccountForTestView(ctx, access, "acc-bug0352-draft")
	if err != nil || view == nil {
		t.Fatalf("已保存账户测试视图应返回：%v %v", view, err)
	}
	draft, err := env.store.savedAccountDraftTestSnapshot(ctx, view, &TestDraftAccountInput{
		ProviderCode: "gpt", Name: "bug0352-draft", Type: "api_key",
		HealthCheckModel: "gpt-4o-mini", HealthCheckEndpointMode: "chat_json", GroupID: groupID,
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
		ProviderCode: "gpt", Name: "bug0352-image", Type: "api_key",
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
