package accounts

// w13a list.go 未覆盖臂补齐：列表/选项查询的过滤器矩阵、代理投影（拥有者
// 启用/停用/缺失、授权实例来源代理）、标签/锁态/用量快照水合、分页边界。

import (
	"net/http"
	"testing"
)

func TestW13AListFilterMatrixAndHydration(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	now := "2026-09-17T00:00:00.000Z"

	// 池三态：启用 / 停用 / 缺失。
	seedProxyPoolFixture(t, env, adminID, "prof-w13a-on", "w13a-on", true, "", "pool-w13a-on", "w13a-on-pool", "round_robin", true, true, 0, 1)
	seedProxyPoolFixture(t, env, adminID, "prof-w13a-off", "w13a-off", true, "", "pool-w13a-off", "w13a-off-pool", "round_robin", false, true, 0, 1)
	// 夹具模拟历史脏数据（账户绑定不存在的池）：生产 FK 阻止该形态，测试库
	// 拆除 FK 以覆盖列表的缺失池防御分支。
	env.exec(t, `ALTER TABLE juhe_business.accounts DROP CONSTRAINT IF EXISTS accounts_proxy_pool_id_fkey`)

	env.seedAccount(t, "acc-w13a-l1", adminID, "w13a-l1", "active")
	env.exec(t, `UPDATE accounts SET proxy_pool_id = 'pool-w13a-on' WHERE id = 'acc-w13a-l1'`)
	env.exec(t, `INSERT INTO account_proxy_leases (account_id, pool_id, proxy_profile_id, assignment_reason, assigned_at, updated_at)
		VALUES ('acc-w13a-l1', 'pool-w13a-on', 'prof-w13a-on', 'initial', NOW(), NOW())`)
	env.seedAccount(t, "acc-w13a-l2", adminID, "w13a-l2", "active")
	env.exec(t, `UPDATE accounts SET proxy_pool_id = 'pool-w13a-off' WHERE id = 'acc-w13a-l2'`)
	env.seedAccount(t, "acc-w13a-l3", adminID, "w13a-l3", "active")
	env.exec(t, `UPDATE accounts SET proxy_pool_id = 'pool-w13a-gone' WHERE id = 'acc-w13a-l3'`)
	env.seedAccount(t, "acc-w13a-l4", adminID, "w13a-l4", "active")
	env.seedAccount(t, "acc-w13a-l5", adminID, "w13a-l5", "rate_limited")
	env.exec(t, `UPDATE accounts SET cooldown_until = '2030-01-01T00:00:00Z' WHERE id = 'acc-w13a-l5'`)

	// 标签与绑定（水合）。
	env.exec(t, `INSERT INTO account_tags (id, system_account_id, name, created_at, updated_at)
		VALUES ('acctag-w13a-l', ?, 'w13a-ltag', ?, ?)`, adminID, now, now)
	env.exec(t, `INSERT INTO account_tag_bindings (account_id, tag_id, system_account_id, created_at)
		VALUES ('acc-w13a-l1', 'acctag-w13a-l', ?, ?)`, adminID, now)
	// 锁态（水合）。
	env.exec(t, `INSERT INTO account_lock_states (account_id, enabled, lock_state, updated_at)
		VALUES ('acc-w13a-l4', 1, 'LOCKED_IDLE', ?)`, now)
	// OAuth 用量快照（水合）。
	env.exec(t, `INSERT INTO account_usage_snapshots (system_account_id, account_id, kind, snapshot_json, updated_at, created_at)
		VALUES (?, 'acc-w13a-l1', 'relay_balance', '{"balance":1}', ?, ?)`, adminID, now, now)

	// 全量列表：代理投影 + 水合。
	code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts", "")
	if code != http.StatusOK {
		t.Fatalf("列表应 200：%d %v", code, payload)
	}
	items := listItems(t, payload)
	l1 := items["acc-w13a-l1"]
	if l1["proxyTargetType"] != "pool" || l1["proxyPoolId"] != "pool-w13a-on" ||
		l1["proxyPoolName"] != "w13a-on-pool" || l1["proxyPoolEnabled"] != true ||
		l1["proxyMemberProfileId"] != "prof-w13a-on" || l1["proxyMemberProfileName"] != "w13a-on" {
		t.Fatalf("启用池/有效成员投影不一致：%v", l1)
	}
	if items["acc-w13a-l2"]["proxyProfileUnavailable"] != true {
		t.Fatalf("停用代理应标记不可用：%v", items["acc-w13a-l2"])
	}
	if items["acc-w13a-l3"]["proxyProfileUnavailable"] != true || items["acc-w13a-l3"]["proxyProfileErrorMessage"] == nil {
		t.Fatalf("缺失代理应不可用并带管理员文案：%v", items["acc-w13a-l3"])
	}
	if tags, ok := items["acc-w13a-l1"]["tags"].([]any); !ok || len(tags) != 1 {
		t.Fatalf("标签应水合：%v", items["acc-w13a-l1"]["tags"])
	}
	if _, ok := items["acc-w13a-l1"]["usage"]; !ok {
		t.Fatal("用量汇总应存在")
	}

	// 过滤矩阵：status、schedulable=disabled（含冷却）、keyword、type、分组。
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?status=rate_limited", ""); code != http.StatusOK {
		t.Fatalf("status 过滤应 200：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?schedulable=cooling", ""); code != http.StatusOK {
		t.Fatalf("cooling 过滤应 200：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?keyword=w13a-l1", ""); code != http.StatusOK {
		t.Fatalf("keyword 过滤应 200：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?tagIds=acctag-w13a-l", ""); code != http.StatusOK {
		t.Fatalf("tagIds 过滤应 200：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?groupId=grp-default-"+adminID, ""); code != http.StatusOK {
		t.Fatalf("groupId 过滤应 200：%d %v", code, payload)
	}
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?type=api_key&modelPrefix=gpt", ""); code != http.StatusOK {
		t.Fatalf("组合过滤应 200：%d %v", code, payload)
	}
	// 协议档案筛选按健康检查连接的 preset 反解命中：仅显式挂档案连接的行返回。
	env.seedAccount(t, "acc-w13a-profile", adminID, "w13a-profile", "active")
	env.seedAccountConnection(t, "acc-w13a-profile", "gpt_openai_v1")
	env.exec(t, `UPDATE accounts SET health_check_connection_id = 'conn-acc-w13a-profile-gpt_openai_v1' WHERE id = 'acc-w13a-profile'`)
	code, payload = env.do(t, http.MethodGet, "/__aisys__/api/accounts?providerProtocolProfileId=profile_gpt_openai_v1", "")
	if code != http.StatusOK {
		t.Fatalf("协议档案筛选应 200：%d %v", code, payload)
	}
	if matched := listItems(t, payload); len(matched) != 1 || matched["acc-w13a-profile"] == nil {
		t.Fatalf("协议档案筛选应只命中挂该档案连接的账户：%v", matched)
	} else if matched["acc-w13a-profile"]["providerProtocolProfileId"] != "profile_gpt_openai_v1" {
		t.Fatalf("列表行必须按健康检查连接 preset 派生档案身份：%v", matched["acc-w13a-profile"])
	}
	// 未注册档案不匹配任何行（不再静默返回空集以外的行为）。
	code, payload = env.do(t, http.MethodGet, "/__aisys__/api/accounts?providerProtocolProfileId=profile_unregistered_v1", "")
	if code != http.StatusOK || len(listItems(t, payload)) != 0 {
		t.Fatalf("未注册档案应返回空列表：%d %v", code, payload)
	}
	// 分页边界：pageSize=1 触发 hasMore。
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts?page=1&pageSize=1", ""); code != http.StatusOK {
		t.Fatalf("分页应 200：%d %v", code, payload)
	}

	// 选项查询：过滤器矩阵 + limit（含已实现真实筛选的协议档案/模型系列参数）。
	for _, query := range []string{
		"?keyword=w13a", "?ids=acc-w13a-l1", "?groupId=" + "grp-default-" + adminID,
		"?tagIds=acctag-w13a-l", "?type=api_key", "?modelPrefix=gpt",
		"?providerProtocolProfileId=profile_gpt_openai_v1",
		"?status=active", "?schedulable=enabled",
		"?schedulable=disabled", "?limit=3",
	} {
		if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/accounts/options"+query, ""); code != http.StatusOK {
			t.Fatalf("options %s 应 200：%d %v", query, code, payload)
		}
	}
	// options 的协议档案筛选同样必须是数据级命中，而不是仅 200。
	code, payload = env.do(t, http.MethodGet, "/__aisys__/api/accounts/options?providerProtocolProfileId=profile_gpt_openai_v1", "")
	optionData, _ := payload["data"].([]any)
	if code != http.StatusOK || len(optionData) != 1 {
		t.Fatalf("options 协议档案筛选应只命中 1 条：%d %v", code, payload)
	}
	optionRow, _ := optionData[0].(map[string]any)
	if optionRow["id"] != "acc-w13a-profile" {
		t.Fatalf("options 协议档案筛命中错误：%v", optionRow)
	}
	if optionRow["providerProtocolProfileId"] != "profile_gpt_openai_v1" {
		t.Fatalf("options 行必须按健康检查连接 preset 派生档案身份：%v", optionRow)
	}
}

func TestW13AListAuthorizedProxyProjection(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	ownerID := env.login(t, "w13a-lo", "owner-pass", "user")
	memberID := env.login(t, "w13a-me", "member-pass", "user")
	env.seedAccount(t, "acc-w13a-lsrc", ownerID, "w13a-lsrc", "active")
	// 来源账户绑定启用池。
	seedProxyPoolFixture(t, env, ownerID, "prof-w13a-lsrc", "w13a-lsrc-proxy", true, "", "pool-w13a-lsrc", "w13a-lsrc-pool", "round_robin", true, true, 0, 1)
	env.exec(t, `UPDATE accounts SET proxy_pool_id = 'pool-w13a-lsrc' WHERE id = 'acc-w13a-lsrc'`)
	env.seedProviderAndDefaultGroup(t, memberID)
	env.seedTeamMember(t, "team-w13a-list", ownerID, memberID)
	// 授权大简化后团队发放不直接落 runtime 行；直接种已领取形态行。
	runtimeID := env.seedAcceptedRuntimeAuthorization(t, "ra-w13a-linst", "acc-w13a-lsrc", ownerID, memberID, "team", "team-w13a-list")
	env.seedAuthorizationInstance(t, "acc-w13a-linst", memberID, runtimeID, "acc-w13a-lsrc")

	// 成员面读取实例：来源代理已解析且启用 → 投影名称/类型/启用。
	env.login(t, "w13a-me", "member-pass", "user")
	code, payload := env.do(t, http.MethodGet, "/__aisys__/api/my-accounts", "")
	if code != http.StatusOK {
		t.Fatalf("成员列表应 200：%d %v", code, payload)
	}
	items := listItems(t, payload)
	instance, ok := items["acc-w13a-linst"]
	if !ok {
		t.Fatalf("实例应可见：%v", items)
	}
	if instance["proxyTargetType"] != "pool" || instance["proxyPoolId"] != "pool-w13a-lsrc" ||
		instance["proxyPoolName"] != "w13a-lsrc-pool" || instance["proxyPoolEnabled"] != true {
		t.Fatalf("来源池投影不一致：%v", instance)
	}

	// 来源池停用 → 实例侧不可用（无管理员文案）。
	env.exec(t, `UPDATE proxy_pools SET enabled = false WHERE id = 'pool-w13a-lsrc'`)
	if code, payload := env.do(t, http.MethodGet, "/__aisys__/api/my-accounts", ""); code != http.StatusOK {
		t.Fatalf("成员列表二应 200：%d %v", code, payload)
	} else {
		items = listItems(t, payload)
		if items["acc-w13a-linst"]["proxyProfileUnavailable"] != true {
			t.Fatalf("停用来源池应不可用：%v", items["acc-w13a-linst"])
		}
		if items["acc-w13a-linst"]["proxyProfileErrorMessage"] != nil {
			t.Fatalf("非管理员不应带修复文案：%v", items["acc-w13a-linst"])
		}
	}
}
