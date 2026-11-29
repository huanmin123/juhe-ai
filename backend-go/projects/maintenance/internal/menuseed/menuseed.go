// Package menuseed 实现用户菜单功能管理的上线初始化播种（一次性命令
// seed-menu-visibility，设计见 docs/functions/用户菜单功能管理设计.md §11）：
// 对不存在 menuVisibility 偏好行的系统账户，按名下使用记录证据（资产归属、
// 持久化作业产物、授权关系）计算隐藏清单并补写 system_settings 行；无使用
// 记录的账户跳过（保持前端内置默认渲染），已有偏好行的账户一律不动。
//
// 默认隐藏清单是 frontend/src/layouts/menuCatalog.ts DEFAULT_HIDDEN_MENU_PATHS
// （19 项）的 Go 侧同序镜像；菜单键增删时两处必须同改。
package menuseed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// DefaultHiddenPaths 与前端 menuCatalog.ts DEFAULT_HIDDEN_MENU_PATHS 同序镜像
// （用户菜单功能管理设计 §5）；菜单键增删时两处同改。
func DefaultHiddenPaths() []string {
	return append([]string(nil), defaultHiddenPaths...)
}

var defaultHiddenPaths = []string{
	"/my-accounts/embedding",
	"/my-accounts/rerank",
	"/my-accounts/video",
	"/my-accounts/audio",
	"/my-accounts/image",
	"/my-media-jobs",
	"/playground/images",
	"/playground/videos",
	"/playground/speech",
	"/playground/embeddings",
	"/playground/rerank",
	"/my-authorizations",
	"/my-authorization-team-usage",
	"/my-authorization-user-usage",
	"/my-teams",
	"/my-model-checks",
	"/my-groups",
	"/my-scheduling-preferences",
	"/my-security-policies",
}

// menuVisibilitySettingKey 与 gateway/internal/authsys 的偏好键一致。
const menuVisibilitySettingKey = "menuVisibility"

// Options 控制播种行为；DryRun=true 时全程只读（零库写入）。
type Options struct {
	DryRun bool
}

// AccountPlan 是单账户的播种计划；Enabled 是按使用记录点亮的开关（hidden −
// 默认集），Hidden 是写行的 value_json 内容（按默认清单顺序）。
type AccountPlan struct {
	AccountID string   `json:"accountId"`
	Enabled   []string `json:"enabled"`
	Hidden    []string `json:"hidden"`
}

// Report 是播种报告（stdout JSON）；DryRun 时 Written 恒为 0，Accounts 即
// 可审阅的计划明细。
type Report struct {
	Database       string         `json:"database"`
	DryRun         bool           `json:"dryRun"`
	AccountsTotal  int            `json:"accountsTotal"`
	RowsExisting   int            `json:"rowsExisting"`
	Candidates     int            `json:"candidates"`
	Written        int            `json:"written"`
	SkippedNoUsage int            `json:"skippedNoUsage"`
	EnabledCounts  map[string]int `json:"enabledCounts"`
	Accounts       []AccountPlan  `json:"accounts"`
}

// Seed 按 Options 执行播种：单事务内完成证据盘点与补写（apply），dry-run
// 只读盘点后回滚。INSERT … ON CONFLICT DO NOTHING 保证与并发用户首次保存
// 竞态时不覆盖（用户端按既有 409 刷新语义继续）。
func Seed(ctx context.Context, db *sql.DB, options Options) (Report, error) {
	if db == nil {
		return Report{}, errors.New("menuseed database is required")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Report{}, err
	}
	defer tx.Rollback()

	report, err := seedWith(ctx, tx, options)
	if err != nil {
		return Report{}, err
	}
	if options.DryRun {
		return report, tx.Rollback()
	}
	if err := tx.Commit(); err != nil {
		return Report{}, err
	}
	return report, nil
}

func seedWith(ctx context.Context, tx *sql.Tx, options Options) (Report, error) {
	database := ""
	if err := tx.QueryRowContext(ctx, "SELECT current_database()").Scan(&database); err != nil {
		return Report{}, err
	}
	report := Report{Database: database, DryRun: options.DryRun, EnabledCounts: map[string]int{}}

	accountIDs, err := scanStringColumn(ctx, tx, "SELECT id FROM juhe_business.system_accounts")
	if err != nil {
		return Report{}, fmt.Errorf("盘点系统账户失败: %w", err)
	}
	report.AccountsTotal = len(accountIDs)

	existing, err := scanStringColumn(ctx, tx,
		"SELECT system_account_id FROM juhe_business.system_settings WHERE key=$1", menuVisibilitySettingKey)
	if err != nil {
		return Report{}, fmt.Errorf("盘点既有菜单偏好行失败: %w", err)
	}
	report.RowsExisting = len(existing)
	customized := make(map[string]bool, len(existing))
	for _, accountID := range existing {
		customized[accountID] = true
	}

	evidence, err := collectEvidence(ctx, tx)
	if err != nil {
		return Report{}, err
	}

	for _, accountID := range accountIDs {
		if customized[accountID] {
			continue
		}
		report.Candidates++
		enabled := enabledPaths(evidence, accountID)
		if len(enabled) == 0 {
			report.SkippedNoUsage++
			continue
		}
		plan := AccountPlan{AccountID: accountID, Enabled: enabled, Hidden: hiddenWithout(enabled)}
		report.Accounts = append(report.Accounts, plan)
		for _, path := range enabled {
			report.EnabledCounts[path]++
		}
	}

	if options.DryRun {
		return report, nil
	}
	for _, plan := range report.Accounts {
		valueJSON, encodeErr := json.Marshal(menuVisibilityValue{Hidden: plan.Hidden})
		if encodeErr != nil {
			return Report{}, fmt.Errorf("编码菜单偏好值失败: %w", encodeErr)
		}
		result, execErr := tx.ExecContext(ctx,
			"INSERT INTO juhe_business.system_settings(system_account_id,key,value_json,updated_at) VALUES($1,$2,$3,$4) ON CONFLICT (system_account_id,key) DO NOTHING",
			plan.AccountID, menuVisibilitySettingKey, string(valueJSON), time.Now().UTC().Format(time.RFC3339Nano))
		if execErr != nil {
			return Report{}, fmt.Errorf("写入菜单偏好行失败 account=%s: %w", plan.AccountID, execErr)
		}
		if affected, affectErr := result.RowsAffected(); affectErr == nil && affected > 0 {
			report.Written++
		}
	}
	return report, nil
}

// menuVisibilityValue 是 system_settings.menuVisibility 的 value JSON 形状，
// 与 gateway/internal/authsys 的 menuVisibilityValue 一致。
type menuVisibilityValue struct {
	Hidden []string `json:"hidden"`
}

// evidence 把每个可点亮开关映射到「有使用记录的账户集合」；谓词即用户菜单
// 功能管理设计 §11.2。演练场向量生成/重排测试无落库面，不在本表（永不点亮）。
type evidence map[string]map[string]bool

func collectEvidence(ctx context.Context, tx *sql.Tx) (evidence, error) {
	sets := evidence{}
	add := func(path string, ids []string) {
		set := sets[path]
		if set == nil {
			set = map[string]bool{}
			sets[path] = set
		}
		for _, id := range ids {
			set[id] = true
		}
	}
	type query struct {
		path string
		sql  string
	}
	queries := []query{
		{"/my-accounts/embedding", "SELECT DISTINCT system_account_id FROM juhe_business.accounts WHERE capability_domain='embedding'"},
		{"/my-accounts/rerank", "SELECT DISTINCT system_account_id FROM juhe_business.accounts WHERE capability_domain='rerank'"},
		{"/my-accounts/video", "SELECT DISTINCT system_account_id FROM juhe_business.accounts WHERE capability_domain='video'"},
		{"/my-accounts/audio", "SELECT DISTINCT system_account_id FROM juhe_business.accounts WHERE capability_domain='audio'"},
		{"/my-accounts/image", "SELECT DISTINCT system_account_id FROM juhe_business.accounts WHERE capability_domain='image'"},
		{"/my-media-jobs", "SELECT DISTINCT owner_system_account_id FROM juhe_business.media_jobs WHERE owner_system_account_id <> ''"},
		{"/playground/images", "SELECT DISTINCT system_account_id FROM juhe_business.playground_image_jobs"},
		{"/playground/videos", "SELECT DISTINCT system_account_id FROM juhe_business.playground_video_generations UNION SELECT DISTINCT system_account_id FROM juhe_business.playground_video_sets"},
		{"/playground/speech", "SELECT DISTINCT system_account_id FROM juhe_business.playground_artifacts WHERE kind='speech'"},
		{"/my-authorizations", "SELECT DISTINCT grantee_system_account_id FROM juhe_business.resource_authorizations UNION SELECT DISTINCT resource_owner_system_account_id FROM juhe_business.resource_authorizations"},
		{"/my-authorization-team-usage", "SELECT DISTINCT resource_owner_system_account_id FROM juhe_business.resource_authorizations WHERE effective_source_type='team'"},
		{"/my-authorization-user-usage", "SELECT DISTINCT resource_owner_system_account_id FROM juhe_business.resource_authorizations"},
		{"/my-teams", "SELECT DISTINCT system_account_id FROM juhe_business.system_team_members UNION SELECT DISTINCT created_by FROM juhe_business.system_teams"},
		{"/my-model-checks", "SELECT DISTINCT created_by FROM juhe_business.model_check_question_bank UNION SELECT DISTINCT created_by FROM juhe_business.model_check_question_tests"},
		// 建户链自动创建的默认分组/默认路由（is_default=1）不算使用记录
		// （2026-11-30 用户裁决）；只有用户主动创建的非默认行才点亮合并开关。
		{"/my-groups", "SELECT DISTINCT system_account_id FROM juhe_business.groups WHERE is_default = 0 UNION SELECT DISTINCT system_account_id FROM juhe_business.route_strategies WHERE is_default = 0"},
		{"/my-scheduling-preferences", "SELECT DISTINCT system_account_id FROM juhe_business.scheduling_preferences WHERE system_account_id IS NOT NULL"},
		{"/my-security-policies", "SELECT DISTINCT system_account_id FROM juhe_business.security_policies WHERE system_account_id IS NOT NULL"},
	}
	for _, item := range queries {
		ids, err := scanStringColumn(ctx, tx, item.sql)
		if err != nil {
			return nil, fmt.Errorf("盘点使用记录证据失败 path=%s: %w", item.path, err)
		}
		add(item.path, ids)
	}
	return sets, nil
}

// enabledPaths 返回 accountID 命中证据的开关，按默认清单顺序排列。
func enabledPaths(evidence evidence, accountID string) []string {
	var enabled []string
	for _, path := range defaultHiddenPaths {
		if evidence[path][accountID] {
			enabled = append(enabled, path)
		}
	}
	return enabled
}

// hiddenWithout 计算默认清单减去点亮开关后的隐藏清单（保持默认顺序；
// 演练场向量生成/重排测试无证据来源，恒保留在隐藏清单中）。
func hiddenWithout(enabled []string) []string {
	enabledSet := make(map[string]bool, len(enabled))
	for _, path := range enabled {
		enabledSet[path] = true
	}
	hidden := make([]string, 0, len(defaultHiddenPaths))
	for _, path := range defaultHiddenPaths {
		if !enabledSet[path] {
			hidden = append(hidden, path)
		}
	}
	return hidden
}

func scanStringColumn(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		if strings.TrimSpace(value) != "" {
			values = append(values, value)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(values)
	return values, nil
}
