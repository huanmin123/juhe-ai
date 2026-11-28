package main

// §8 声明可见性快照与 /v1/models 展示投影的定向回归：
//   - 可见性只读分组绑定/访问/授权/静态状态白名单/到期，不读 schedulable/
//     时间计划/cooldown；pending_test/disabled/删除/过期不贡献声明；
//   - 支持项 exact/prefix 与启用映射源（exact/prefix）都构成声明，停用映射
//     与纯通配无 exact 锚点账户不构成声明；
//   - /v1/models 成员是声明投影：exact 目录外也展示，prefix 只投影目录 active
//     具体名，prefix 映射源按目标前缀替换，星号字面量与停用目录名不出现。

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
)

func gkmDeclarationSelector(t *testing.T, fixture *chainFixture) *chainAccountsSelector {
	t.Helper()
	selector, err := newChainAccountsSelectorWithStats(fixture.db, fixture.statsDB, "", gkmNow, 20)
	if err != nil {
		t.Fatalf("create selector: %v", err)
	}
	return selector
}

func gkmAssertDeclared(t *testing.T, visibility chainModelDeclarationVisibility, caller, groupID, model, family string, want bool) {
	t.Helper()
	got, err := visibility.ModelDeclaredForGroups(context.Background(), caller, []string{groupID}, model, family)
	if err != nil {
		t.Fatalf("ModelDeclaredForGroups(%s, %s): %v", model, family, err)
	}
	if got != want {
		t.Fatalf("ModelDeclaredForGroups(%s, %s) = %v, want %v", model, family, got, want)
	}
}

func gkmExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(fixtureBind(query), args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}

func TestChainModelDeclarationVisibilityStaticGate(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	visibility := chainModelDeclarationVisibility{selector: gkmDeclarationSelector(t, fixture)}

	gkmSeedGroup(t, db, "vis_gate", "sys_owner", 1)
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_acc", owner: "sys_owner", schedDisabled: true, cooldownUntil: gkmBase.Add(time.Hour)})
	gkmSeedSupportedModel(t, db, "vis_acc", "openai", "vis-model")
	gkmSeedBinding(t, db, "vis_gate", "sys_owner", "vis_acc", "", 1)

	// schedulable=0 与未来 cooldown 不影响可见声明（它们是候选硬过滤）。
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_gate", "vis-model", accountmodel.FamilyChatCompletions, true)

	for _, status := range []string{"rate_limited", "temporary_unavailable"} {
		gkmExec(t, db, `UPDATE accounts SET status = ? WHERE id = 'vis_acc'`, status)
		gkmAssertDeclared(t, visibility, "sys_owner", "vis_gate", "vis-model", accountmodel.FamilyChatCompletions, true)
	}
	for _, status := range []string{"pending_test", "disabled", "error", "quality_isolated"} {
		gkmExec(t, db, `UPDATE accounts SET status = ? WHERE id = 'vis_acc'`, status)
		gkmAssertDeclared(t, visibility, "sys_owner", "vis_gate", "vis-model", accountmodel.FamilyChatCompletions, false)
	}
	gkmExec(t, db, `UPDATE accounts SET status = 'active', account_expires_at = ? WHERE id = 'vis_acc'`, gkmTS(gkmBase.Add(-time.Minute)))
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_gate", "vis-model", accountmodel.FamilyChatCompletions, false)

	gkmExec(t, db, `UPDATE accounts SET account_expires_at = NULL, deleted_at = ? WHERE id = 'vis_acc'`, gkmTS(gkmBase))
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_gate", "vis-model", accountmodel.FamilyChatCompletions, false)

	// 分组禁用 → 整组不可见。
	gkmExec(t, db, `UPDATE accounts SET deleted_at = NULL WHERE id = 'vis_acc'`)
	gkmSeedGroup(t, db, "vis_gate_off", "sys_owner", 0)
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_acc_off", owner: "sys_owner"})
	gkmSeedSupportedModel(t, db, "vis_acc_off", "openai", "vis-off-model")
	gkmSeedBinding(t, db, "vis_gate_off", "sys_owner", "vis_acc_off", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_gate_off", "vis-off-model", accountmodel.FamilyChatCompletions, false)

	// 未授权分组不可见。
	gkmSeedGroup(t, db, "vis_grp_other", "sys_other", 1)
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_acc_other", owner: "sys_other"})
	gkmSeedSupportedModel(t, db, "vis_acc_other", "openai", "vis-other-model")
	gkmSeedBinding(t, db, "vis_grp_other", "sys_other", "vis_acc_other", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_grp_other", "vis-other-model", accountmodel.FamilyChatCompletions, false)
}

func TestChainModelDeclarationVisibilityPatternsAndMappings(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	visibility := chainModelDeclarationVisibility{selector: gkmDeclarationSelector(t, fixture)}

	gkmSeedGroup(t, db, "vis_decl", "sys_owner", 1)
	// exact 锚点 + prefix 支持项。
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_prefix", owner: "sys_owner"})
	gkmSeedSupportedModel(t, db, "vis_prefix", "openai", "anchor-model")
	gkmSeedSupportedPattern(t, db, "vis_prefix", "vis-*")
	gkmSeedBinding(t, db, "vis_decl", "sys_owner", "vis_prefix", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "vis-anything", accountmodel.FamilyChatCompletions, true)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "vis-", accountmodel.FamilyChatCompletions, false)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "other-model", accountmodel.FamilyChatCompletions, false)

	// 纯通配账户（无 exact 锚点）属数据异常，不构成任何声明。
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_evil", owner: "sys_owner"})
	gkmSeedSupportedPattern(t, db, "vis_evil", "evil-*")
	gkmSeedBinding(t, db, "vis_decl", "sys_owner", "vis_evil", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "evil-1", accountmodel.FamilyChatCompletions, false)

	// 启用映射源（exact）构成声明，源族必须等于请求族；停用映射不算。
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_map", owner: "sys_owner", capabilityDomain: "chat"})
	gkmSeedSupportedModel(t, db, "vis_map", "openai", "up-model")
	gkmSeedMapping(t, db, "vis_map", "openai", "alias-model", "chat_completions", "up-model", "chat_completions", 1)
	gkmSeedMapping(t, db, "vis_map", "openai", "off-model", "chat_completions", "up-model", "chat_completions", 0)
	gkmSeedBinding(t, db, "vis_decl", "sys_owner", "vis_map", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "alias-model", accountmodel.FamilyChatCompletions, true)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "alias-model", accountmodel.FamilyResponses, false)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "off-model", accountmodel.FamilyChatCompletions, false)

	// 能力域按请求域收窄（账户模型限制设计 §8）：chat 域账户的 exact 支持项
	// 不声明视频域请求，反之 video 域账户不声明 chat 请求。
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_video", owner: "sys_owner", capabilityDomain: "video"})
	gkmSeedSupportedModel(t, db, "vis_video", "openai", "video-only-model")
	gkmSeedBinding(t, db, "vis_decl", "sys_owner", "vis_video", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "video-only-model", accountmodel.FamilyChatCompletions, false)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "video-only-model", accountmodel.FamilyVideoGeneration, true)

	// prefix 映射源：源前缀命中即声明（目标 exact 固定名也不影响声明资格），
	// 但同样按账户能力域与请求域收窄。
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_img", owner: "sys_owner", capabilityDomain: "image"})
	gkmSeedSupportedModel(t, db, "vis_img", "openai", "img-up-model")
	gkmSeedMappingWithMode(t, db, "vis_img", "openai", "company-*", "prefix", "images", "img-up-model", "exact", "images", 1)
	gkmSeedBinding(t, db, "vis_decl", "sys_owner", "vis_img", "", 1)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "company-image", accountmodel.FamilyImages, true)
	gkmAssertDeclared(t, visibility, "sys_owner", "vis_decl", "company-image", accountmodel.FamilyChatCompletions, false)
}

func TestGKMUnionLoaderDeclarationProjection(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	loader := gkmUnionLoader(t, fixture)

	gkmSeedGroup(t, db, "vis_proj", "sys_owner", 1)
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_proj_acc", owner: "sys_owner"})
	gkmSeedSupportedModel(t, db, "vis_proj_acc", "openai", "exact-model")
	// 目录外 exact 支持项：无 models 行也必须展示。
	gkmExec(t, db, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id, created_at, updated_at)
		VALUES ('vis_proj_acc', 'sm_outside', 'outside-model', 'exact', NULL, ?, ?)`, gkmTS(gkmBase), gkmTS(gkmBase))
	gkmSeedSupportedPattern(t, db, "vis_proj_acc", "part-*")
	gkmSeedMapping(t, db, "vis_proj_acc", "openai", "alias-image", "images", "exact-model", "images", 1)
	gkmSeedMappingWithMode(t, db, "vis_proj_acc", "openai", "company-*", "prefix", "video_generation", "part-*", "prefix", "video_generation", 1)
	gkmSeedBinding(t, db, "vis_proj", "sys_owner", "vis_proj_acc", "", 1)

	// 纯通配账户即使目录命中也不贡献成员。
	gkmSeedAccount(t, db, gkmAccountSeed{id: "vis_proj_evil", owner: "sys_owner"})
	gkmSeedSupportedPattern(t, db, "vis_proj_evil", "evil-*")
	gkmSeedBinding(t, db, "vis_proj", "sys_owner", "vis_proj_evil", "", 1)

	// 平台目录：part-one active；part-two 停用；evil-1 active（纯通配账户引用）。
	gkmSeedModelRow(t, db, "openai", "part-one")
	gkmExec(t, db, `INSERT INTO models (id, vendor_code, public_model, upstream_model, scope, status, supported_endpoint_modes_json, created_at, updated_at)
		VALUES ('mdl_part-two', 'openai', 'part-two', 'part-two', 'builtin', 'disabled', '["chat_json"]', ?, ?)`, gkmTS(gkmBase), gkmTS(gkmBase))
	gkmSeedModelRow(t, db, "openai", "evil-1")

	entry := gkmLoad(t, loader, "sys_owner", "vis_proj")
	want := []string{"alias-image", "company-one", "exact-model", "outside-model", "part-one"}
	if !reflect.DeepEqual(entry.Models, want) {
		t.Fatalf("models = %#v, want %#v", entry.Models, want)
	}
	for _, name := range entry.Models {
		if name == "part-*" || name == "company-*" || name == "part-two" || name == "evil-1" {
			t.Fatalf("投影不得包含星号字面量/停用目录名/纯通配账户成员：%v", entry.Models)
		}
	}
}
