package menuseed

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// fixtureDDL 只建种子命令读写的最小列集（无外键，夹具惯例同 keyipmigration）；
// 所有表与真实库同 schema（juhe_business）。
const fixtureDDL = `
CREATE SCHEMA juhe_business;
CREATE TABLE juhe_business.system_accounts (id TEXT PRIMARY KEY);
CREATE TABLE juhe_business.system_settings (
  system_account_id TEXT NOT NULL, key TEXT NOT NULL, value_json TEXT NOT NULL, updated_at TEXT NOT NULL,
  PRIMARY KEY (system_account_id, key));
CREATE TABLE juhe_business.accounts (
  id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, capability_domain TEXT NOT NULL);
CREATE TABLE juhe_business.media_jobs (
  id TEXT PRIMARY KEY, owner_system_account_id TEXT NOT NULL DEFAULT '');
CREATE TABLE juhe_business.playground_image_jobs (
  system_account_id TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (system_account_id, id));
CREATE TABLE juhe_business.playground_video_generations (
  system_account_id TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (system_account_id, id));
CREATE TABLE juhe_business.playground_video_sets (
  system_account_id TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (system_account_id, id));
CREATE TABLE juhe_business.playground_artifacts (
  system_account_id TEXT NOT NULL, id TEXT NOT NULL, kind TEXT NOT NULL, PRIMARY KEY (system_account_id, id));
CREATE TABLE juhe_business.resource_authorizations (
  id TEXT PRIMARY KEY, grantee_system_account_id TEXT NOT NULL,
  resource_owner_system_account_id TEXT NOT NULL, effective_source_type TEXT);
CREATE TABLE juhe_business.system_team_members (
  id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL);
CREATE TABLE juhe_business.system_teams (
  id TEXT PRIMARY KEY, created_by TEXT NOT NULL);
CREATE TABLE juhe_business.model_check_question_bank (
  id TEXT PRIMARY KEY, created_by TEXT NOT NULL);
CREATE TABLE juhe_business.model_check_question_tests (
  id TEXT PRIMARY KEY, created_by TEXT NOT NULL);
CREATE TABLE juhe_business.groups (
  id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, is_default INTEGER NOT NULL DEFAULT 0);
CREATE TABLE juhe_business.route_strategies (
  id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, is_default INTEGER NOT NULL DEFAULT 0);
CREATE TABLE juhe_business.scheduling_preferences (
  id TEXT PRIMARY KEY, system_account_id TEXT);
CREATE TABLE juhe_business.security_policies (
  id TEXT PRIMARY KEY, system_account_id TEXT);
`

const fixtureNow = "2026-11-01T00:00:00Z"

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

func insertAccount(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	execFixture(t, db, `INSERT INTO juhe_business.system_accounts (id) VALUES ($1)`, id)
}

func insertRow(t *testing.T, db *sql.DB, accountID, valueJSON, updatedAt string) {
	t.Helper()
	execFixture(t, db, `INSERT INTO juhe_business.system_settings (system_account_id, key, value_json, updated_at) VALUES ($1, 'menuVisibility', $2, $3)`,
		accountID, valueJSON, updatedAt)
}

func countSettingsRows(t *testing.T, db *sql.DB) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM juhe_business.system_settings`).Scan(&count); err != nil {
		t.Fatalf("count system_settings: %v", err)
	}
	return count
}

func readRow(t *testing.T, db *sql.DB, accountID string) (string, string) {
	t.Helper()
	var valueJSON, updatedAt string
	if err := db.QueryRow(`SELECT value_json, updated_at FROM juhe_business.system_settings WHERE system_account_id=$1 AND key='menuVisibility'`, accountID).
		Scan(&valueJSON, &updatedAt); err != nil {
		t.Fatalf("读取 %s 偏好行失败: %v", accountID, err)
	}
	return valueJSON, updatedAt
}

func mustHidden(t *testing.T, valueJSON string) []string {
	t.Helper()
	var stored menuVisibilityValue
	if err := json.Unmarshal([]byte(valueJSON), &stored); err != nil {
		t.Fatalf("value_json 非法: %v (%s)", err, valueJSON)
	}
	return stored.Hidden
}

func assertHiddenEquals(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("hidden 清单长度不符: got %d (%v) want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hidden 清单项不符 at %d: got %v want %v", i, got, want)
		}
	}
}

// TestSeedEnablesByUsage 覆盖设计 §11.4 验收 2/5：视频账户 + 演练场语音产物
// 点亮两项；route_strategies 归属点亮合并开关主 path /my-groups；安全策略
// 内置行（system_account_id NULL）不点亮任何人。
func TestSeedEnablesByUsage(t *testing.T) {
	db := openFixture(t)
	for _, id := range []string{"u_video", "u_group", "u_plain"} {
		insertAccount(t, db, id)
	}
	execFixture(t, db, `INSERT INTO juhe_business.accounts (id, system_account_id, capability_domain) VALUES ('acc_v', 'u_video', 'video')`)
	execFixture(t, db, `INSERT INTO juhe_business.playground_artifacts (system_account_id, id, kind) VALUES ('u_video', 'art1', 'speech')`)
	execFixture(t, db, `INSERT INTO juhe_business.route_strategies (id, system_account_id) VALUES ('rs1', 'u_group')`)
	// 默认链自动创建行（is_default=1）单独存在不点亮合并开关（2026-11-30 用户裁决）。
	insertAccount(t, db, "u_defaultonly")
	execFixture(t, db, `INSERT INTO juhe_business.groups (id, system_account_id, is_default) VALUES ('g_def', 'u_defaultonly', 1)`)
	execFixture(t, db, `INSERT INTO juhe_business.route_strategies (id, system_account_id, is_default) VALUES ('rs_def', 'u_defaultonly', 1)`)
	// 默认分组 + 用户自建路由：非默认行点亮。
	insertAccount(t, db, "u_mixed")
	execFixture(t, db, `INSERT INTO juhe_business.groups (id, system_account_id, is_default) VALUES ('g_mix_def', 'u_mixed', 1)`)
	execFixture(t, db, `INSERT INTO juhe_business.route_strategies (id, system_account_id, is_default) VALUES ('rs_mix_own', 'u_mixed', 0)`)
	// 内置安全策略行与内置调度偏好行：owner 为 NULL，不构成任何账户的证据。
	execFixture(t, db, `INSERT INTO juhe_business.security_policies (id, system_account_id) VALUES ('sp_builtin', NULL)`)
	execFixture(t, db, `INSERT INTO juhe_business.scheduling_preferences (id, system_account_id) VALUES ('schp_builtin', NULL)`)

	report, err := Seed(context.Background(), db, Options{})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if report.AccountsTotal != 5 || report.RowsExisting != 0 || report.Candidates != 5 {
		t.Fatalf("盘点计数不符: %+v", report)
	}
	if report.Written != 3 || report.SkippedNoUsage != 2 || len(report.Accounts) != 3 {
		t.Fatalf("写入计数不符: %+v", report)
	}
	if countSettingsRows(t, db) != 3 {
		t.Fatalf("system_settings 行数应为 3")
	}

	byAccount := map[string]AccountPlan{}
	for _, plan := range report.Accounts {
		byAccount[plan.AccountID] = plan
	}
	videoPlan := byAccount["u_video"]
	assertHiddenEquals(t, videoPlan.Enabled, "/my-accounts/video", "/playground/speech")
	wantHidden := hiddenWithout(videoPlan.Enabled)
	assertHiddenEquals(t, videoPlan.Hidden, wantHidden...)
	valueJSON, _ := readRow(t, db, "u_video")
	assertHiddenEquals(t, mustHidden(t, valueJSON), wantHidden...)

	groupPlan := byAccount["u_group"]
	assertHiddenEquals(t, groupPlan.Enabled, "/my-groups")
	valueJSON, _ = readRow(t, db, "u_group")
	assertHiddenEquals(t, mustHidden(t, valueJSON), hiddenWithout([]string{"/my-groups"})...)

	// 默认分组 + 用户自建路由：非默认路由点亮合并开关。
	mixedPlan := byAccount["u_mixed"]
	assertHiddenEquals(t, mixedPlan.Enabled, "/my-groups")

	if report.EnabledCounts["/my-accounts/video"] != 1 || report.EnabledCounts["/playground/speech"] != 1 || report.EnabledCounts["/my-groups"] != 2 {
		t.Fatalf("逐开关点亮计数不符: %v", report.EnabledCounts)
	}
	// 无证据账户与仅默认链自动行的账户保持无行（「未定制」语义），
	// 演练场向量生成/重排测试永不点亮。
	if _, ok := byAccount["u_plain"]; ok {
		t.Fatalf("无使用记录账户不应出现在计划中")
	}
	if _, ok := byAccount["u_defaultonly"]; ok {
		t.Fatalf("仅默认链自动行（is_default=1）不应点亮：不应出现在计划中")
	}
	for _, path := range []string{"/playground/embeddings", "/playground/rerank"} {
		if report.EnabledCounts[path] != 0 {
			t.Fatalf("%s 无落库面，不应点亮", path)
		}
	}
}

// TestSeedExistingRowUntouched 覆盖验收 3：已定制账户（含「恢复默认」行）
// 值与 updated_at 一律不动。
func TestSeedExistingRowUntouched(t *testing.T) {
	db := openFixture(t)
	insertAccount(t, db, "u_custom")
	insertRow(t, db, "u_custom", `{"hidden":["/my-api-keys","/whatever-legacy"]}`, fixtureNow)
	execFixture(t, db, `INSERT INTO juhe_business.accounts (id, system_account_id, capability_domain) VALUES ('acc_r', 'u_custom', 'rerank')`)

	report, err := Seed(context.Background(), db, Options{})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if report.RowsExisting != 1 || report.Candidates != 0 || report.Written != 0 || len(report.Accounts) != 0 {
		t.Fatalf("已定制账户应零写入: %+v", report)
	}
	valueJSON, updatedAt := readRow(t, db, "u_custom")
	if valueJSON != `{"hidden":["/my-api-keys","/whatever-legacy"]}` || updatedAt != fixtureNow {
		t.Fatalf("既有行被改动: %s @ %s", valueJSON, updatedAt)
	}
}

// TestSeedIdempotentRerun 覆盖验收 4 后半：正式执行后重跑零写入。
func TestSeedIdempotentRerun(t *testing.T) {
	db := openFixture(t)
	insertAccount(t, db, "u_media")
	execFixture(t, db, `INSERT INTO juhe_business.media_jobs (id, owner_system_account_id) VALUES ('mj1', 'u_media')`)

	first, err := Seed(context.Background(), db, Options{})
	if err != nil {
		t.Fatalf("首次 Seed: %v", err)
	}
	if first.Written != 1 {
		t.Fatalf("首次写入应为 1: %+v", first)
	}
	second, err := Seed(context.Background(), db, Options{})
	if err != nil {
		t.Fatalf("重跑 Seed: %v", err)
	}
	if second.Written != 0 || len(second.Accounts) != 0 || second.RowsExisting != 1 || second.SkippedNoUsage != 0 {
		t.Fatalf("重跑应幂等零写入: %+v", second)
	}
}

// TestSeedDryRunZeroWrite 覆盖验收 4 前半：dry-run 盘点出计划但库内零写入。
func TestSeedDryRunZeroWrite(t *testing.T) {
	db := openFixture(t)
	insertAccount(t, db, "u_auth")
	execFixture(t, db, `INSERT INTO juhe_business.resource_authorizations (id, grantee_system_account_id, resource_owner_system_account_id, effective_source_type) VALUES ('ra1', 'u_auth', 'u_owner', 'team')`)
	insertAccount(t, db, "u_owner")

	report, err := Seed(context.Background(), db, Options{DryRun: true})
	if err != nil {
		t.Fatalf("Seed dry-run: %v", err)
	}
	if !report.DryRun || report.Written != 0 || len(report.Accounts) != 2 {
		t.Fatalf("dry-run 报告不符: %+v", report)
	}
	byAccount := map[string]AccountPlan{}
	for _, plan := range report.Accounts {
		byAccount[plan.AccountID] = plan
	}
	// 授权中心点亮收授权方；发授权方按 §11.2 owner 臂同样点亮授权中心，
	// 另加团队消耗明细（team 来源）与用户消耗明细（任意来源）。
	assertHiddenEquals(t, byAccount["u_auth"].Enabled, "/my-authorizations")
	assertHiddenEquals(t, byAccount["u_owner"].Enabled, "/my-authorizations", "/my-authorization-team-usage", "/my-authorization-user-usage")
	if countSettingsRows(t, db) != 0 {
		t.Fatalf("dry-run 不得写库")
	}
}

// TestSeedMissingTableFails 证据表缺失时显式失败（不静默降级）。
func TestSeedMissingTableFails(t *testing.T) {
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.Exec(`CREATE SCHEMA juhe_business;
CREATE TABLE juhe_business.system_accounts (id TEXT PRIMARY KEY);
CREATE TABLE juhe_business.system_settings (
  system_account_id TEXT NOT NULL, key TEXT NOT NULL, value_json TEXT NOT NULL, updated_at TEXT NOT NULL,
  PRIMARY KEY (system_account_id, key));`)
		return err
	})
	if _, err := Seed(context.Background(), db, Options{DryRun: true}); err == nil {
		t.Fatalf("证据表缺失应报错而非静默跳过")
	}
}

// TestComputeHiddenUnit 纯函数边界：空证据还原默认 19 项；点亮清单只可能
// 来自默认清单内的开关。
func TestComputeHiddenUnit(t *testing.T) {
	full := hiddenWithout(nil)
	assertHiddenEquals(t, full, DefaultHiddenPaths()...)
	if len(full) != 19 {
		t.Fatalf("默认隐藏清单应 19 项: %d", len(full))
	}
	// 演练场向量生成/重排测试不在证据来源表里，即使外部误传也只会得到
	// 「点亮但 hidden 仍含两项」之外的正常减法结果——这里验证减法本身。
	assertHiddenEquals(t, hiddenWithout([]string{"/my-groups"}),
		"/my-accounts/embedding", "/my-accounts/rerank", "/my-accounts/video", "/my-accounts/audio",
		"/my-accounts/image", "/my-media-jobs", "/playground/images", "/playground/videos",
		"/playground/speech", "/playground/embeddings", "/playground/rerank", "/my-authorizations",
		"/my-authorization-team-usage", "/my-authorization-user-usage", "/my-teams", "/my-model-checks",
		"/my-scheduling-preferences", "/my-security-policies")
	// 默认清单顺序与前端 menuCatalog.ts DEFAULT_HIDDEN_MENU_PATHS 同序镜像。
	want := []string{
		"/my-accounts/embedding", "/my-accounts/rerank", "/my-accounts/video", "/my-accounts/audio",
		"/my-accounts/image", "/my-media-jobs", "/playground/images", "/playground/videos",
		"/playground/speech", "/playground/embeddings", "/playground/rerank", "/my-authorizations",
		"/my-authorization-team-usage", "/my-authorization-user-usage", "/my-teams", "/my-model-checks",
		"/my-groups", "/my-scheduling-preferences", "/my-security-policies",
	}
	assertHiddenEquals(t, DefaultHiddenPaths(), want...)
	if _, err := time.Parse(time.RFC3339Nano, fixtureNow); err != nil {
		t.Fatalf("夹具时间格式: %v", err)
	}
}
