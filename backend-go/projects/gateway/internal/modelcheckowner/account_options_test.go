package modelcheckowner

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestListAccountOptionsFiltersAndFreezesCatalog(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range accountOptionsFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('g1','sys-1',1),('g2','sys-2', 1)`); err != nil {
		t.Fatal(err)
	}
	// 通用化准入：候选谓词 = registry 组合 (driver, preset, mode IN 8 标准文
	// 本模式)。a5 的连接 preset 不在 registry 内（preset_unknown 拒绝臂）；
	// 无 health_check_endpoint_mode 的账户同样被 mode 门排除。
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,deleted_at) VALUES ('a1','sys-1','Alpha','gpt','api_key','active', 1,'conn-a1','responses_json',NULL),('a2','sys-1','Beta','gpt','api_key','disabled', 1,'conn-a2','responses_json',NULL),('a3','sys-2','Gamma','gpt','api_key','active', 1,'conn-a3','responses_json',NULL),('a5','sys-1','Unsupported profile','gpt','api_key','active', 1,'conn-a5','responses_json',NULL),('a6','sys-1','Modeless','gpt','api_key','active', 1,'conn-a6',NULL,NULL)`)
	for _, row := range []string{
		`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a1','a1','gpt_openai_v1','https://options.invalid/v1', 1)`,
		`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a2','a2','gpt_openai_v1','https://options.invalid/v1', 1)`,
		`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a3','a3','gpt_openai_v1','https://options.invalid/v1', 1)`,
		`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a5','a5','preset_unknown','https://options.invalid/v1', 1)`,
		`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a6','a6','gpt_openai_v1','https://options.invalid/v1', 1)`,
	} {
		if _, err := db.Exec(row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,account_authorization_id,enabled) VALUES ('a1','sys-1','g1',NULL, 1),('a2','sys-1','g1',NULL, 1),('a3','sys-2','g2',NULL, 1),('a5','sys-1','g1',NULL, 1),('a6','sys-1','g1',NULL, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO resource_authorizations(id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,scope,status,expires_at) VALUES ('authz-1','account','source-1','sys-2','sys-1','use','active',NULL)`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,authorization_instance_authorization_id,authorization_instance_source_account_id,deleted_at) VALUES ('instance-1','sys-1','Shared','gpt','api_key','active', 1,'conn-instance-1','responses_json','authz-1','source-1',NULL),('source-1','sys-2','Source','gpt','api_key','active', 1,'conn-source-1','responses_json',NULL,NULL,NULL)`)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-instance-1','instance-1','gpt_openai_v1','https://options.invalid/v1', 1),('conn-source-1','source-1','gpt_openai_v1','https://options.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,group_id,enabled,system_account_id,account_authorization_id) VALUES ('instance-1','g1', 1,'sys-1','authz-1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('g3','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,group_id,enabled,system_account_id,account_authorization_id) VALUES ('instance-1','g3', 1,'sys-1','authz-1')`); err != nil {
		t.Fatal(err)
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	source.now = func() time.Time { return time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC) }
	items, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ID != "a1" || items[1].ID != "instance-1" || len(items[0].ModelCheckModels) != 0 || len(items[1].ModelCheckModels) != 0 {
		t.Fatalf("run options=%+v", items)
	}
	// mode 门：未配置健康检查形态（非 8 标准文本模式）的账户即使连接组合
	// 合法也不进入 run/schedule 候选。
	modeless, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a6", Limit: 1})
	if err != nil || len(modeless) != 0 {
		t.Fatalf("modeless account must stay excluded: %+v err=%v", modeless, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=? WHERE id='a1'`, `{"enabled":true,"timezone":"UTC","mode":"allow_windows","windows":[{"daysOfWeek":[7],"start":"11:00","end":"13:00"}]}`); err != nil {
		t.Fatal(err)
	}
	allowedSchedule, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a1", Limit: 1})
	if err != nil || len(allowedSchedule) != 1 {
		t.Fatalf("schedule-allowed account must remain runnable: %+v err=%v", allowedSchedule, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=? WHERE id='a1'`, `{"enabled":true,"timezone":"UTC","mode":"allow_windows","windows":[{"daysOfWeek":[7],"start":"13:00","end":"14:00"}]}`); err != nil {
		t.Fatal(err)
	}
	deniedSchedule, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a1", Limit: 1})
	if err != nil || len(deniedSchedule) != 0 {
		t.Fatalf("schedule-denied account must be hidden from run options: %+v err=%v", deniedSchedule, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=? WHERE id='a1'`, `{`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a1", Limit: 1}); err == nil {
		t.Fatal("invalid availability schedule must fail closed")
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=NULL WHERE id='a1'`); err != nil {
		t.Fatal(err)
	}
	// v27：候选候选必须经账户支持项声明，直查账户先补种 exact 锚点。
	seedMappingSupported(t, db, "a1", "gpt-5.6-sol")
	direct, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a1", Limit: 1})
	if err != nil || len(direct) != 1 || len(direct[0].ModelCheckModels) == 0 {
		t.Fatalf("direct account option must include modelCheckModels: %+v err=%v", direct, err)
	}
	if _, err := db.Exec(`UPDATE groups SET system_account_id='sys-2' WHERE id IN ('g1','g3')`); err != nil {
		t.Fatal(err)
	}
	wrongGroupOwner, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", Limit: 50})
	if err != nil || len(wrongGroupOwner) != 0 {
		t.Fatalf("foreign group owner must not expose options: %+v err=%v", wrongGroupOwner, err)
	}
	if _, err := db.Exec(`UPDATE groups SET system_account_id='sys-1' WHERE id IN ('g1','g3')`); err != nil {
		t.Fatal(err)
	}
	history, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "history", Keyword: "beta", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != "a2" {
		t.Fatalf("history options=%+v", history)
	}
	otherTenant, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-2", Purpose: "run", Limit: 50})
	if err != nil || len(otherTenant) != 1 || otherTenant[0].ID != "a3" {
		t.Fatalf("sys-2 options=%+v err=%v", otherTenant, err)
	}
	global, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{AllSystemAccounts: true, Purpose: "run", Limit: 50})
	if err != nil || len(global) != 2 || !containsAccountOption(global, "a1") || !containsAccountOption(global, "a3") || containsAccountOption(global, "instance-1") {
		t.Fatalf("global options=%+v err=%v", global, err)
	}
	globalInstance, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{AllSystemAccounts: true, Purpose: "run", AccountID: "instance-1", Limit: 1})
	if err != nil || len(globalInstance) != 0 {
		t.Fatalf("global options must not expose authorized instance: %+v err=%v", globalInstance, err)
	}
	globalHistory, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{AllSystemAccounts: true, Purpose: "history", Limit: 50})
	if err != nil || containsAccountOption(globalHistory, "instance-1") {
		t.Fatalf("global history must not expose authorized instance: %+v err=%v", globalHistory, err)
	}
	crossTenant, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a3", Limit: 1})
	if err != nil || len(crossTenant) != 0 {
		t.Fatalf("cross-tenant account option must be hidden: %+v err=%v", crossTenant, err)
	}
	authorizedRun, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", Limit: 50})
	if err != nil || len(authorizedRun) != 2 || authorizedRun[1].ID != "instance-1" {
		t.Fatalf("authorized run option must require matching grant and binding: %+v err=%v", authorizedRun, err)
	}
	if _, err := db.Exec(`UPDATE resource_authorizations SET scope='read' WHERE id='authz-1'`); err != nil {
		t.Fatal(err)
	}
	wrongScope, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", Limit: 50})
	if err != nil || containsAccountOption(wrongScope, "instance-1") {
		t.Fatalf("non-use authorization must stay hidden: %+v err=%v", wrongScope, err)
	}
	if _, err := db.Exec(`UPDATE resource_authorizations SET scope='use' WHERE id='authz-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE resource_authorizations SET expires_at='2000-01-01T00:00:00Z' WHERE id='authz-1'`); err != nil {
		t.Fatal(err)
	}
	expiredRun, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", Limit: 50})
	if err != nil || len(expiredRun) != 1 || expiredRun[0].ID != "a1" {
		t.Fatalf("expired authorization must not be runnable: %+v err=%v", expiredRun, err)
	}
	expiredHistory, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "history", Limit: 50})
	if err != nil || !containsAccountOption(expiredHistory, "instance-1") {
		t.Fatalf("history may retain expired authorization visibility: %+v err=%v", expiredHistory, err)
	}
	if _, err := db.Exec(`UPDATE resource_authorizations SET expires_at=NULL WHERE id='authz-1'`); err != nil {
		t.Fatal(err)
	}
	authorizedSchedule, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "schedule", Limit: 50})
	if err != nil || len(authorizedSchedule) != 1 || authorizedSchedule[0].ID != "a1" {
		t.Fatalf("schedule options must remain owner-only: %+v err=%v", authorizedSchedule, err)
	}
	limited, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", Limit: 1})
	if err != nil || len(limited) != 1 || limited[0].ID != "a1" {
		t.Fatalf("limit must apply after owner+authorized merge: %+v err=%v", limited, err)
	}
	if _, err := db.Exec(`UPDATE group_accounts SET account_authorization_id='wrong' WHERE account_id='instance-1'`); err != nil {
		t.Fatal(err)
	}
	wrongBinding, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "instance-1", Limit: 1})
	if err != nil || len(wrongBinding) != 0 {
		t.Fatalf("mismatched authorization binding must stay hidden: %+v err=%v", wrongBinding, err)
	}
	if _, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{Purpose: "run", Limit: 50}); err == nil {
		t.Fatal("unscoped account options must fail closed")
	}
	// 通用化 options：无目录模型（DefaultModel/SupportedModels 退役），档位
	// 文案为题库唯一质量分口径，缺省档位固定 quick。
	options := source.ModelCheckOptions()
	if options.DefaultProfile != "quick" || len(options.SupportedProfiles) != 2 {
		t.Fatalf("options profiles=%+v", options.SupportedProfiles)
	}
	for _, profile := range options.SupportedProfiles {
		if strings.Contains(profile.Description, "长上下文") || strings.Contains(profile.Description, "Token") {
			t.Fatalf("retired catalog semantics must leave profile copy: %+v", profile)
		}
	}
	if options.SupportedProfiles[0].Value != "quick" || !strings.Contains(options.SupportedProfiles[0].Description, "未配置题库时不产生质量分") {
		t.Fatalf("quick profile copy drifted: %+v", options.SupportedProfiles[0])
	}
	if options.SupportedProfiles[1].Value != "full" || !strings.Contains(options.SupportedProfiles[1].Description, "题库仍为唯一质量分") {
		t.Fatalf("full profile copy drifted: %+v", options.SupportedProfiles[1])
	}
}

// TestListAccountOptionsHistoryIgnoresCurrentShapeGates
// 钉住 N7：8 模式谓词与健康检查连接启停门只约束可发起检测的 run/schedule；
// history 是只读历史筛选，不得因实例当前健康形态是非文本模式或连接已停用
// 而隐藏旧运行。INNER JOIN/preset 派生仍是所有用途共用的可解析性前提。
func TestListAccountOptionsHistoryIgnoresCurrentShapeGates(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range accountOptionsFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	w11eExec(t, db, `INSERT INTO groups(id,system_account_id,enabled) VALUES ('g1','sys-1',1)`)
	w11eExec(t, db, `INSERT INTO resource_authorizations(id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,scope,status,expires_at) VALUES ('authz-media','account','source-media','sys-2','sys-1','use','active',NULL)`)
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,authorization_instance_authorization_id,authorization_instance_source_account_id,deleted_at) VALUES ('instance-media','sys-1','Media Instance','gpt','api_key','active',1,'conn-instance-media','images_json','authz-media','source-media',NULL),('source-media','sys-2','Media Source','gpt','api_key','active',1,'conn-source-media','images_json',NULL,NULL,NULL),('acct-disabled','sys-1','Disabled Conn','gpt','api_key','active',1,'conn-disabled','responses_json',NULL,NULL,NULL)`)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-instance-media','instance-media','gpt_openai_v1','https://options.invalid/v1',1),('conn-source-media','source-media','gpt_openai_v1','https://options.invalid/v1',1),('conn-disabled','acct-disabled','gpt_openai_v1','https://options.invalid/v1',0)`)
	w11eExec(t, db, `INSERT INTO group_accounts(account_id,group_id,enabled,system_account_id,account_authorization_id) VALUES ('instance-media','g1',1,'sys-1','authz-media'),('acct-disabled','g1',1,'sys-1',NULL)`)
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	history, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "history", AccountID: "instance-media", Limit: 1})
	if err != nil || len(history) != 1 || history[0].ID != "instance-media" {
		t.Fatalf("history must keep authorized instances regardless of current endpoint mode: %+v err=%v", history, err)
	}
	run, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "instance-media", Limit: 1})
	if len(run) != 0 {
		t.Fatalf("run must reject non-text endpoint mode authorized instances: %+v err=%v", run, err)
	}
	// 连接已停用：history 仍可筛选该账户的旧运行，run/schedule 不可发起。
	historyDisabled, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "history", AccountID: "acct-disabled", Limit: 1})
	if err != nil || len(historyDisabled) != 1 || historyDisabled[0].ID != "acct-disabled" {
		t.Fatalf("history must keep accounts whose health check connection is disabled: %+v err=%v", historyDisabled, err)
	}
	runDisabled, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "acct-disabled", Limit: 1})
	if err != nil || len(runDisabled) != 0 {
		t.Fatalf("run must reject accounts whose health check connection is disabled: %+v err=%v", runDisabled, err)
	}
}

func containsAccountOption(items []AccountOption, id string) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}

// TestListAccountOptionsExactCandidates 验证定点模型候选唯一来源 = 账户
// account_supported_models match_mode='exact' 具体项按当前模式派生协议解析
// （去重、字典序）：prefix 支持项不进入候选；无声明的账户候选为空；授权
// 实例支持项取物理 source 账户、模式门取实例账户本身。
func TestListAccountOptionsExactCandidates(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range accountOptionsFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('g1','sys-1',1),('g2','sys-2', 1)`); err != nil {
		t.Fatal(err)
	}
	// a2 是 Anthropic 兼容账户（deepseek driver + deepseek_anthropic_v1
	// preset + messages_json）：同一 exact 模型在 Anthropic 模式下照常解析，
	// 不再有目录协议族比对分支。
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,authorization_instance_authorization_id,authorization_instance_source_account_id,deleted_at) VALUES ('a1','sys-1','Alpha','gpt','api_key','active', 1,'conn-a1','responses_json',NULL,NULL,NULL),('a2','sys-1','Beta','deepseek','api_key','active', 1,'conn-a2','messages_json',NULL,NULL,NULL),('a3','sys-1','Gamma','gpt','api_key','active', 1,'conn-a3','responses_json',NULL,NULL,NULL),('source-1','sys-2','Source','gpt','api_key','active', 1,'conn-source-1','responses_json',NULL,NULL,NULL),('a4','sys-1','Instance','gpt','api_key','active', 1,'conn-a4','responses_json','authz-1','source-1',NULL)`)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a1','a1','gpt_openai_v1','https://options.invalid/v1', 1),('conn-a2','a2','deepseek_anthropic_v1','https://options.invalid/v1', 1),('conn-a3','a3','gpt_openai_v1','https://options.invalid/v1', 1),('conn-source-1','source-1','gpt_openai_v1','https://options.invalid/v1', 1),('conn-a4','a4','gpt_openai_v1','https://options.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,account_authorization_id,enabled) VALUES ('a1','sys-1','g1',NULL, 1),('a2','sys-1','g1',NULL, 1),('a3','sys-1','g1',NULL, 1),('source-1','sys-2','g2',NULL, 1),('a4','sys-1','g1','authz-1', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO resource_authorizations(id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,scope,status,expires_at) VALUES ('authz-1','account','source-1','sys-2','sys-1','use','active',NULL)`); err != nil {
		t.Fatal(err)
	}
	// v27 契约：支持项自持 upstream_model/match_mode，候选只取 exact 行。
	for _, pair := range [][2]string{{"a1", "gpt-5.6-sol"}, {"a1", "grok-4.6"}, {"a1", "deepseek-v4.1-flash"}, {"a1", "grok-4.5"}, {"a2", "deepseek-v4.1-flash"}, {"source-1", "grok-4.5"}} {
		seedMappingSupported(t, db, pair[0], pair[1])
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a1", Limit: 1})
	if err != nil || len(merged) != 1 {
		t.Fatalf("a1 option=%+v err=%v", merged, err)
	}
	// 候选只含 exact 支持项且按字典序返回（无目录前缀顺序）。
	wantA1 := []string{"deepseek-v4.1-flash", "gpt-5.6-sol", "grok-4.5", "grok-4.6"}
	if got := merged[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantA1, "|") {
		t.Fatalf("a1 modelCheckModels=%v, want %v", got, wantA1)
	}
	anthropic, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a2", Limit: 1})
	if err != nil || len(anthropic) != 1 {
		t.Fatalf("a2 option=%+v err=%v", anthropic, err)
	}
	// Anthropic 兼容连接（deepseek_anthropic_v1 + messages_json）下 exact
	// 支持项照常解析，profile ID 由 preset 派生。
	wantA2 := []string{"deepseek-v4.1-flash"}
	if got := anthropic[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantA2, "|") {
		t.Fatalf("a2 modelCheckModels=%v, want %v", got, wantA2)
	}
	if anthropic[0].ProviderProtocolProfile != "profile_deepseek_anthropic_v1" {
		t.Fatalf("a2 profile id=%q", anthropic[0].ProviderProtocolProfile)
	}
	empty, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a3", Limit: 1})
	if err != nil || len(empty) != 1 {
		t.Fatalf("a3 option=%+v err=%v", empty, err)
	}
	// 无支持项声明的账户候选为空（fail closed，不自动补默认模型）。
	if got := empty[0].ModelCheckModels; len(got) != 0 {
		t.Fatalf("a3 modelCheckModels=%v, want empty without declarations", got)
	}
	// prefix 支持项是通配声明，不是可探测目标，不得进入检查模型候选。
	seedMappingPrefixSupported(t, db, "a3", "glm-5-*")
	prefixSeeded, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a3", Limit: 1})
	if err != nil || len(prefixSeeded) != 1 {
		t.Fatalf("a3 prefix option=%+v err=%v", prefixSeeded, err)
	}
	if got := prefixSeeded[0].ModelCheckModels; len(got) != 0 {
		t.Fatalf("prefix supports must stay out of check-model candidates: %v", got)
	}
	instance, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a4", Limit: 1})
	if err != nil || len(instance) != 1 {
		t.Fatalf("a4 option=%+v err=%v", instance, err)
	}
	// 授权实例：支持项取物理 source 账户（仅 grok-4.5），模式门取实例账户
	// 本身（responses_json）。
	wantInstance := []string{"grok-4.5"}
	if got := instance[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantInstance, "|") {
		t.Fatalf("a4 modelCheckModels=%v, want source-merged %v", got, wantInstance)
	}
	// 模式门分歧：实例 mode 换成 preset 不允许的 messages_json（gpt_openai_v1
	// 未声明 messages 面）→ 组合谓词直接排除该实例，选项不可见。
	if _, err := db.Exec(`UPDATE accounts SET health_check_endpoint_mode='messages_json' WHERE id='a4'`); err != nil {
		t.Fatal(err)
	}
	instanceIncompatible, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a4", Limit: 1})
	if err != nil || len(instanceIncompatible) != 0 {
		t.Fatalf("a4 instance mode mismatch must exclude the option: %+v err=%v", instanceIncompatible, err)
	}
	// 反向分歧：实例兼容而 source mode 为空时，仍按实例 mode 解析 source
	// 支持项（模式门取实例账户本身）。
	if _, err := db.Exec(`UPDATE accounts SET health_check_endpoint_mode='responses_json' WHERE id='a4'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE accounts SET health_check_endpoint_mode=NULL WHERE id='source-1'`); err != nil {
		t.Fatal(err)
	}
	instanceSourceModeless, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a4", Limit: 1})
	if err != nil || len(instanceSourceModeless) != 1 {
		t.Fatalf("a4 source-modeless option=%+v err=%v", instanceSourceModeless, err)
	}
	if got := instanceSourceModeless[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantInstance, "|") {
		t.Fatalf("a4 source mode must not gate the merge: %v", got)
	}
}

// TestListAccountOptionsStandardTextModeGate 验证 8 模式门：标准文本模式账户
// 照常出候选；images_json 等非标准形态账户整体排除（不再有"目录内保留"的
// 两档协议门）。
func TestListAccountOptionsStandardTextModeGate(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range accountOptionsFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('g1','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,deleted_at) VALUES ('chat-acct','sys-1','Chat','gpt','api_key','active', 1,'conn-chat','chat_json',NULL),('images-acct','sys-1','Images','gpt','api_key','active', 1,'conn-images','images_json',NULL),('sse-acct','sys-1','SSE','gpt','api_key','active', 1,'conn-sse','chat_sse',NULL),('responses-acct','sys-1','Responses','gpt','api_key','active', 1,'conn-responses','responses_json',NULL)`)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-chat','chat-acct','gpt_openai_v1','https://options.invalid/v1', 1),('conn-images','images-acct','gpt_openai_v1','https://options.invalid/v1', 1),('conn-sse','sse-acct','gpt_openai_v1','https://options.invalid/v1', 1),('conn-responses','responses-acct','gpt_openai_v1','https://options.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,account_authorization_id,enabled) VALUES ('chat-acct','sys-1','g1',NULL, 1),('images-acct','sys-1','g1',NULL, 1),('sse-acct','sys-1','g1',NULL, 1),('responses-acct','sys-1','g1',NULL, 1)`); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"chat-acct", "gpt-5.6-sol"}, {"chat-acct", "deepseek-v4.1-flash"}, {"images-acct", "gpt-5.6-sol"}, {"images-acct", "deepseek-v4.1-flash"}, {"sse-acct", "grok-4.5"}, {"responses-acct", "deepseek-v4.1-flash"}} {
		seedMappingSupported(t, db, pair[0], pair[1])
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	options := func(accountID string) []AccountOption {
		t.Helper()
		result, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: accountID, Limit: 1})
		if err != nil {
			t.Fatalf("%s option err=%v", accountID, err)
		}
		return result
	}
	// chat_json：标准文本模式，exact 支持项按字典序返回。
	chat := options("chat-acct")
	if len(chat) != 1 {
		t.Fatalf("chat-acct option=%+v", chat)
	}
	wantChat := []string{"deepseek-v4.1-flash", "gpt-5.6-sol"}
	if got := chat[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantChat, "|") {
		t.Fatalf("chat-acct modelCheckModels=%v, want %v", got, wantChat)
	}
	// images_json：非标准形态账户整体排除，不再进入候选列表。
	images := options("images-acct")
	if len(images) != 0 {
		t.Fatalf("images-acct must be excluded by the mode gate: %+v", images)
	}
	// chat_sse：SSE 标准文本模式照常出候选。
	sse := options("sse-acct")
	if len(sse) != 1 {
		t.Fatalf("sse-acct option=%+v", sse)
	}
	wantSSE := []string{"grok-4.5"}
	if got := sse[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantSSE, "|") {
		t.Fatalf("sse-acct modelCheckModels=%v, want %v", got, wantSSE)
	}
	// responses_json：既有行为不回归。
	responses := options("responses-acct")
	if len(responses) != 1 {
		t.Fatalf("responses-acct option=%+v", responses)
	}
	wantResponses := []string{"deepseek-v4.1-flash"}
	if got := responses[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(wantResponses, "|") {
		t.Fatalf("responses-acct modelCheckModels=%v, want %v", got, wantResponses)
	}
}

// TestListAccountOptionsGenericGeminiOpen 验证 generic Gemini（registry 允许
// 面开放）：driver=generic + generic_gemini_v1beta + generate_content_json 的
// 账户进入候选，profile ID = profile_generic_gemini_v1beta，exact 模型按
// Gemini native 协议解析。
func TestListAccountOptionsGenericGeminiOpen(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range accountOptionsFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('g1','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,deleted_at) VALUES ('gg-acct','sys-1','GenericGemini','generic','api_key','active', 1,'conn-gg','generate_content_json',NULL),('gg-chat','sys-1','GenericChatShape','generic','api_key','active', 1,'conn-ggc','chat_json',NULL)`)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-gg','gg-acct','generic_gemini_v1beta','https://options.invalid/v1beta', 1),('conn-ggc','gg-chat','generic_gemini_v1beta','https://options.invalid/v1beta', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,account_authorization_id,enabled) VALUES ('gg-acct','sys-1','g1',NULL, 1),('gg-chat','sys-1','g1',NULL, 1)`); err != nil {
		t.Fatal(err)
	}
	seedMappingSupported(t, db, "gg-acct", "gemini-3.1-pro-preview")
	seedMappingSupported(t, db, "gg-chat", "gemini-3.1-pro-preview")
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	result, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "gg-acct", Limit: 1})
	if err != nil || len(result) != 1 {
		t.Fatalf("gg-acct option=%+v err=%v", result, err)
	}
	if result[0].ProviderProtocolProfile != "profile_generic_gemini_v1beta" || result[0].DriverCode != "generic" {
		t.Fatalf("gg-acct identity=%+v", result[0])
	}
	want := []string{"gemini-3.1-pro-preview"}
	if got := result[0].ModelCheckModels; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("gg-acct modelCheckModels=%v, want %v", got, want)
	}
	// 跨协议形态：gemini preset 不允许 chat_json（preset 词表门）→ 排除。
	mismatch, err := source.ListAccountOptions(context.Background(), AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "gg-chat", Limit: 1})
	if err != nil || len(mismatch) != 0 {
		t.Fatalf("gemini preset must reject chat_json shape: %+v err=%v", mismatch, err)
	}
}

// TestListAccountOptionsSingleConnectionPoolRegressions 复刻生产 Source 的
// MaxOpenConns(1) 物理文件所有者池：AccountID 路径在嵌套查询期间必须已释放
// 外层 rows，否则嵌套查询永远等不到连接，请求在池信号量上自死锁（2026-09-22
// 模型检测页 15s 超时的根因）。池上限一旦放开，本测试对死锁回归不再敏感。
func TestListAccountOptionsSingleConnectionPoolRegressions(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, ddl := range accountOptionsFixtureDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`INSERT INTO groups(id,system_account_id,enabled) VALUES ('g1','sys-1',1),('g2','sys-2', 1)`,
		`INSERT INTO accounts (id,system_account_id,name,connection_driver_code,account_type,status,schedulable,health_check_connection_id,health_check_endpoint_mode,authorization_instance_authorization_id,authorization_instance_source_account_id,deleted_at) VALUES ('a1','sys-1','Alpha','gpt','api_key','active', 1,'conn-a1','responses_json',NULL,NULL,NULL),('instance-1','sys-1','Shared','gpt','api_key','active', 1,'conn-instance-1','responses_json','authz-1','source-1',NULL),('source-1','sys-2','Source','gpt','api_key','active', 1,'conn-source-1','responses_json',NULL,NULL,NULL)`,
		`INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-a1','a1','gpt_openai_v1','https://options.invalid/v1', 1),('conn-instance-1','instance-1','gpt_openai_v1','https://options.invalid/v1', 1),('conn-source-1','source-1','gpt_openai_v1','https://options.invalid/v1', 1)`,
		`INSERT INTO group_accounts (account_id,system_account_id,group_id,account_authorization_id,enabled) VALUES ('a1','sys-1','g1',NULL, 1)`,
		`INSERT INTO resource_authorizations(id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,scope,status,expires_at) VALUES ('authz-1','account','source-1','sys-2','sys-1','use','active',NULL)`,
		`INSERT INTO group_accounts (account_id,system_account_id,group_id,account_authorization_id,enabled) VALUES ('instance-1','sys-1','g1','authz-1', 1)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	seedMappingSupported(t, db, "a1", "gpt-5.6-sol")
	seedMappingSupported(t, db, "source-1", "gpt-5.6-sol")
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	source.now = func() time.Time { return time.Date(2026, 9, 22, 9, 0, 0, 0, time.UTC) }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	direct, err := source.ListAccountOptions(ctx, AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "a1", Limit: 1})
	if err != nil {
		t.Fatalf("accountId option must not deadlock the single-connection pool: %v", err)
	}
	if len(direct) != 1 || direct[0].ID != "a1" || len(direct[0].ModelCheckModels) == 0 {
		t.Fatalf("direct account option must keep modelCheckModels: %+v", direct)
	}
	authorized, err := source.ListAccountOptions(ctx, AccountOptionsQuery{SystemAccountID: "sys-1", Purpose: "run", AccountID: "instance-1", Limit: 1})
	if err != nil {
		t.Fatalf("authorized accountId option must not deadlock the single-connection pool: %v", err)
	}
	if len(authorized) != 1 || authorized[0].ID != "instance-1" || len(authorized[0].ModelCheckModels) == 0 {
		t.Fatalf("authorized account option must keep modelCheckModels: %+v", authorized)
	}
}

// accountOptionsFixtureDDL 是 options 测试族的 v27 契约 fixture DDL（设计 §8
// 去供应商化 + revision 37）：探针身份列 connection_driver_code（revision 45 起 vendor_code 列已删）+
// health_check_connection_id；支持项自持 upstream_model/match_mode，映射目标
// 经 target_supported_model_id 复合外键指向支持项，读路径不再 JOIN models。
func accountOptionsFixtureDDL() []string {
	return []string{
		`CREATE TABLE accounts (id TEXT PRIMARY KEY,system_account_id TEXT,name TEXT,connection_driver_code TEXT,account_type TEXT,status TEXT,schedulable INTEGER,health_check_connection_id TEXT,health_check_endpoint_mode TEXT,account_expires_at TEXT,cooldown_until TEXT,last_error_code TEXT,availability_schedule_json TEXT,availability_schedule_gate INTEGER,authorization_instance_authorization_id TEXT,authorization_instance_source_account_id TEXT,deleted_at TEXT)`,
		`CREATE TABLE account_connections (id TEXT PRIMARY KEY,account_id TEXT,connection_preset_code TEXT,protocol_surface_code TEXT,base_url TEXT,enabled INTEGER)`,
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,PRIMARY KEY (account_id, id))`,
		`CREATE TABLE account_entry_mappings (id TEXT PRIMARY KEY,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER)`,
		`CREATE TABLE group_accounts (account_id TEXT,system_account_id TEXT,group_id TEXT,account_authorization_id TEXT,enabled INTEGER)`,
		`CREATE TABLE groups (id TEXT PRIMARY KEY,system_account_id TEXT,name TEXT,enabled INTEGER)`,
		`CREATE TABLE resource_authorizations (id TEXT PRIMARY KEY,resource_type TEXT,resource_id TEXT,resource_owner_system_account_id TEXT,grantee_system_account_id TEXT,scope TEXT,status TEXT,expires_at TEXT)`,
	}
}
