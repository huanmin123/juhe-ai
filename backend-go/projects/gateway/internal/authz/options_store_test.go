package authz

// authorization-options 家族契约测试：grantee accounts/teams/groups 三面在
// store 层的排序、keyword 前缀、ids 白名单、limit 钳制与 groups 的 enabled +
// grantee active 门禁（Node authorization-options.repository.ts 语义）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// optionsPGFixtureSchema 是 authorization-options 家族契约测试的 PG 夹具：
// 生产 store 的 PG 臂以 juhe_business 前缀 + $n 绑定读写（store.go table/bind），
// 夹具按同构子集建表（pgtestkit 每测试独立库）。
const optionsPGFixtureSchema = `
	CREATE SCHEMA IF NOT EXISTS juhe_business;
	CREATE TABLE IF NOT EXISTS juhe_business.system_accounts (
      id text PRIMARY KEY,
      username text NOT NULL,
      display_name text NOT NULL DEFAULT '',
      status text NOT NULL DEFAULT 'active'
    );
	CREATE TABLE IF NOT EXISTS juhe_business.system_teams (
      id text PRIMARY KEY,
      name text NOT NULL,
      status text NOT NULL DEFAULT 'active',
      created_by text NOT NULL DEFAULT '',
      deleted_at text
    );
	CREATE TABLE IF NOT EXISTS juhe_business.system_team_members (
      id text PRIMARY KEY,
      team_id text NOT NULL,
      system_account_id text NOT NULL,
      status text NOT NULL DEFAULT 'active'
    );
	CREATE TABLE IF NOT EXISTS juhe_business.groups (
      id text PRIMARY KEY,
      name text NOT NULL,
      system_account_id text NOT NULL,
      enabled integer NOT NULL DEFAULT 1,
      is_default integer NOT NULL DEFAULT 0,
      group_kind text NOT NULL DEFAULT 'standard',
      updated_at text NOT NULL DEFAULT ''
    )
`

func newOptionsFixture(t *testing.T) *Store {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, optionsPGFixtureSchema)
		return err
	})
	statements := []string{
		`INSERT INTO juhe_business.system_accounts (id, username, display_name) VALUES ('sa-1', 'alice', 'Alice A'), ('sa-2', 'bob', 'Bob B'), ('sa-3', 'carol', 'Carol C')`,
		`UPDATE juhe_business.system_accounts SET status = 'disabled' WHERE id = 'sa-3'`,
		`INSERT INTO juhe_business.system_teams (id, name, created_by) VALUES ('team-1', 'Alpha', 'sa-1'), ('team-2', 'Beta', 'sa-2'), ('team-3', 'Gamma', 'sa-2')`,
		// revision 33：已解散团队不得作为授权接收方候选（§5.4）。
		`INSERT INTO juhe_business.system_teams (id, name, created_by, status) VALUES ('team-4', 'Delta', 'sa-2', 'dissolved')`,
		`INSERT INTO juhe_business.system_team_members (id, team_id, system_account_id) VALUES ('tm-1', 'team-2', 'sa-1')`,
		`INSERT INTO juhe_business.groups (id, name, system_account_id, enabled, is_default, updated_at) VALUES
			('g-1', '默认组', 'sa-1', 1, 1, '2026-01-02'),
			('g-2', '备用组', 'sa-1', 1, 0, '2026-01-03'),
			('g-3', '停用组', 'sa-1', 0, 0, '2026-01-04'),
			('g-4', '他户组', 'sa-2', 1, 0, '2026-01-05')`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(fixtureBind(statement)); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	store, err := NewStore(db, func() time.Time { return time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return store
}

func TestGranteeAccountsOptions(t *testing.T) {
	store := newOptionsFixture(t)
	options, err := store.ListAuthorizationGranteeAccounts(context.Background(), authorizationPrincipalOptionListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	// Disabled principals still list (Node returns every row, status ordered).
	if len(options) != 3 {
		t.Fatalf("options length wrong: %#v", options)
	}
	if options[0].ID != "sa-1" || options[2].Status != "disabled" {
		t.Fatalf("options order wrong: %#v", options)
	}
	// keyword 前缀过滤（username/display_name 双列）。
	keyword, err := store.ListAuthorizationGranteeAccounts(context.Background(), authorizationPrincipalOptionListOptions{Keyword: "bo", Limit: 50})
	if err != nil {
		t.Fatalf("keyword list: %v", err)
	}
	if len(keyword) != 1 || keyword[0].Username != "bob" {
		t.Fatalf("keyword filter wrong: %#v", keyword)
	}
}

func TestGranteeTeamsOptions(t *testing.T) {
	store := newOptionsFixture(t)
	teams, err := store.ListAuthorizationGranteeTeams(context.Background(), authorizationPrincipalOptionListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	// team-4 已 dissolved，发起授权团队候选必须排除（revision 33 §5.4）。
	if len(teams) != 3 || teams[0].Name != "Alpha" || teams[2].Name != "Gamma" {
		t.Fatalf("teams wrong: %#v", teams)
	}
	for _, team := range teams {
		if team.ID == "team-4" {
			t.Fatalf("dissolved team must not be listed as grantee candidate: %#v", teams)
		}
	}
	scoped, err := store.ListAuthorizationGranteeTeamsScoped(context.Background(), "sa-2", authorizationPrincipalOptionListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("scoped list: %v", err)
	}
	for _, team := range scoped {
		if team.ID == "team-4" {
			t.Fatalf("scoped grantee teams must exclude dissolved team: %#v", scoped)
		}
	}
}

func TestGranteeGroupsOptions(t *testing.T) {
	store := newOptionsFixture(t)
	groups, err := store.ListAuthorizationGranteeGroups(context.Background(), authorizationGranteeGroupOptionListOptions{
		authorizationPrincipalOptionListOptions: authorizationPrincipalOptionListOptions{Limit: 50},
		GranteeSystemAccountID:                  "sa-1",
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	// 只含 owner 命名空间内 enabled 组，is_default 优先。
	if len(groups) != 2 || groups[0].ID != "g-1" || groups[1].ID != "g-2" {
		t.Fatalf("groups wrong: %#v", groups)
	}
	// preferDefault=false 切换为 updated_at 倒序。
	reordered, err := store.ListAuthorizationGranteeGroups(context.Background(), func() authorizationGranteeGroupOptionListOptions {
		preferDefault := false
		return authorizationGranteeGroupOptionListOptions{
			authorizationPrincipalOptionListOptions: authorizationPrincipalOptionListOptions{Limit: 50},
			GranteeSystemAccountID:                  "sa-1",
			PreferDefault:                           &preferDefault,
			HasPreferDefault:                        true,
		}
	}())
	if err != nil {
		t.Fatalf("reordered: %v", err)
	}
	if len(reordered) != 2 || reordered[0].ID != "g-2" {
		t.Fatalf("reordered groups wrong: %#v", reordered)
	}
	// 空被授权用户 → 空数组（路由层 400 之前的双保险）。
	empty, err := store.ListAuthorizationGranteeGroups(context.Background(), authorizationGranteeGroupOptionListOptions{})
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty grantee should yield no rows: %#v", empty)
	}
}

func TestScopedGranteeOptionsOnlyExposeViewerRelations(t *testing.T) {
	store := newOptionsFixture(t)

	accounts, err := store.ListAuthorizationGranteeAccountsScoped(context.Background(), "sa-1", authorizationPrincipalOptionListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("scoped accounts: %v", err)
	}
	if len(accounts) != 1 || accounts[0].ID != "sa-1" {
		t.Fatalf("scoped accounts must only return viewer: %#v", accounts)
	}

	teams, err := store.ListAuthorizationGranteeTeamsScoped(context.Background(), "sa-1", authorizationPrincipalOptionListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("scoped teams: %v", err)
	}
	gotTeams := map[string]bool{}
	for _, team := range teams {
		gotTeams[team.ID] = true
	}
	// team-1 created by sa-1, team-2 joined by sa-1; team-3 belongs to sa-2.
	if len(gotTeams) != 2 || !gotTeams["team-1"] || !gotTeams["team-2"] || gotTeams["team-3"] {
		t.Fatalf("scoped teams = %#v", gotTeams)
	}
}

func TestOptionListParsing(t *testing.T) {
	values := url.Values{}
	values.Add("ids", "b,a")
	values.Add("ids", "c")
	values.Set("keyword", " ali ")
	values.Set("limit", "200")
	options := parseAuthorizationOptionListOptions(values)
	// queryTextList 保序去重（跨重复键），repo 层再排序；路由层保持保序。
	if len(options.IDs) != 3 || options.IDs[0] != "b" || options.IDs[2] != "c" {
		t.Fatalf("ids parsing wrong: %#v", options.IDs)
	}
	if options.Keyword != "ali" || options.Limit != 50 {
		t.Fatalf("keyword/limit parsing wrong: %#v", options)
	}
	missing := parseAuthorizationOptionListOptions(func() url.Values {
		values := url.Values{}
		values.Set("limit", "0")
		return values
	}())
	if missing.Limit != 1 {
		t.Fatalf("limit clamp wrong: %#v", missing.Limit)
	}
	absent := parseAuthorizationOptionListOptions(url.Values{})
	if absent.Limit != 50 {
		t.Fatalf("default limit wrong: %#v", absent.Limit)
	}
}

// providerCode 查询参数已随组供应商维度退役：授权分组下拉与管理面 groups
// options 同码拒绝（legacy_group_provider_field），不再接受忽略。
func TestRejectGroupProviderCodeQuery(t *testing.T) {
	values := url.Values{}
	values.Set("providerCode", "gpt")
	recorder := httptest.NewRecorder()
	if rejectGroupProviderCodeQuery(recorder, values) != true {
		t.Fatalf("providerCode 查询参数必须被拒绝")
	}
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", recorder.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body json: %v", err)
	}
	if body["code"] != "legacy_group_provider_field" {
		t.Fatalf("code = %v", body["code"])
	}
	clean := url.Values{}
	recorder2 := httptest.NewRecorder()
	if rejectGroupProviderCodeQuery(recorder2, clean) != false {
		t.Fatalf("无 providerCode 时不得拦截")
	}
	if recorder2.Code != http.StatusOK {
		t.Fatalf("clean recorder status = %d", recorder2.Code)
	}
}
