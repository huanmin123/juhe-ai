package accounts

// T286 授权实例协议读面投影：授权实例账户（authorization_instance_* 标记）自身
// 没有连接行，上游连接来自来源账户。被授权用户自助视图（accessType=authorized）
// 的 protocols 按来源账户当前启用连接并集投影；testProtocol / protocolFace 恒
// 保持实例自身 protocol_face，不随来源回写。来源已逻辑删除或没有启用连接时回落
// [protocol_face]；管理员视图的实例行不做授权投影，仍按实例行原样返回。

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestT286AuthorizedInstanceProtocolsProjectSource(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	memberID := env.login(t, "member", "member-pass", "user")
	env.seedProviderAndDefaultGroup(t, adminID)
	env.seedVendor(t, "generic")

	// 来源账户：generic 多协议（chat_completions + messages，测试协议 messages）。
	env.login(t, "root", "root-pass", "super_admin")
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		genericCreateBody(t, "t286-source", []string{"gpt-4o-mini"},
			[]string{"chat_completions", "messages"}, "messages"))
	if code != http.StatusCreated {
		t.Fatalf("来源账户创建失败：%d %v", code, payload)
	}
	sourceID := dataMap(t, payload)["id"].(string)

	// 授权实例在接收方命名空间，自身无连接行；生产在装载时从来源复制
	// protocol_face，夹具直插不写该列，按同一形态补写。
	env.seedTeamMember(t, "team-t286", adminID, memberID)
	runtimeID := env.seedAcceptedRuntimeAuthorization(t, "ra-t286", sourceID, adminID, memberID, "team", "team-t286")
	env.seedAuthorizationInstance(t, "acc-t286-inst", memberID, runtimeID, sourceID)
	env.exec(t, `UPDATE accounts SET protocol_face = 'messages' WHERE id = ?`, "acc-t286-inst")

	memberInstance := func() map[string]any {
		t.Helper()
		env.login(t, "member", "member-pass", "user")
		listCode, listed := env.do(t, http.MethodGet, "/__aisys__/api/my-accounts", "")
		if listCode != http.StatusOK {
			t.Fatalf("接收方列表失败：%d %v", listCode, listed)
		}
		item := listItems(t, listed)["acc-t286-inst"]
		if item == nil {
			t.Fatalf("接收方列表缺少授权实例：%v", listed)
		}
		return item
	}

	// 1) 接收方视图：protocols 投影来源启用连接并集；测试协议/协议面保持实例值。
	instance := memberInstance()
	if got := testStringsFromAny(t, instance["protocols"]); !slices.Equal(got,
		[]string{"chat_completions", "messages"}) {
		t.Fatalf("接收方实例 protocols = %v，want [chat_completions messages]", instance["protocols"])
	}
	if instance["testProtocol"] != "messages" || instance["protocolFace"] != "messages" {
		t.Fatalf("接收方实例 testProtocol/protocolFace = %v/%v，want messages",
			instance["testProtocol"], instance["protocolFace"])
	}

	// 2) 管理员未限定系统账户的总览：实例行原样（[protocol_face]），不投影来源。
	env.login(t, "root", "root-pass", "super_admin")
	code, adminListed := env.do(t, http.MethodGet, "/__aisys__/api/accounts", "")
	if code != http.StatusOK {
		t.Fatalf("管理员总览失败：%d %v", code, adminListed)
	}
	adminInstance := listItems(t, adminListed)["acc-t286-inst"]
	if adminInstance == nil {
		t.Fatalf("管理员总览缺少实例行：%v", adminListed)
	}
	if got := testStringsFromAny(t, adminInstance["protocols"]); !slices.Equal(got, []string{"messages"}) {
		t.Fatalf("管理员总览实例 protocols = %v，want [messages]（不得改写）", adminInstance["protocols"])
	}

	// 3) 来源 PATCH 新增协议族后，接收方视图即时反映；实例测试协议不回写。
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+sourceID,
		`{"expectedConfigRevision":1,"protocols":["chat_completions","messages","generate_content"],"testProtocol":"messages"}`)
	if code != http.StatusOK {
		t.Fatalf("来源新增协议族失败：%d %v", code, patched)
	}
	instance = memberInstance()
	if got := testStringsFromAny(t, instance["protocols"]); !slices.Equal(got,
		[]string{"chat_completions", "messages", "generate_content"}) {
		t.Fatalf("来源新增协议族后实例 protocols = %v，want [chat_completions messages generate_content]",
			instance["protocols"])
	}
	if instance["testProtocol"] != "messages" {
		t.Fatalf("实例 testProtocol 随来源改写：%v", instance["testProtocol"])
	}

	// 4) 详情装载读面直接调用：来源并集 + 实例自身测试协议；删除来源 messages
	// 族后实例测试协议已不在来源集合内，也不归一为 selected[0]。
	protocols, testProtocol, err := env.store.loadAccountProtocolSelection(context.Background(), env.db, "acc-t286-inst")
	if err != nil {
		t.Fatalf("详情装载读面失败：%v", err)
	}
	if !slices.Equal(protocols, []string{"chat_completions", "messages", "generate_content"}) ||
		testProtocol != "messages" {
		t.Fatalf("详情装载 = %v / %q，want [chat_completions messages generate_content] / messages",
			protocols, testProtocol)
	}
	env.exec(t, `DELETE FROM account_connections
		WHERE account_id = ? AND connection_preset_code = 'generic_anthropic_v1'`, sourceID)
	protocols, testProtocol, err = env.store.loadAccountProtocolSelection(context.Background(), env.db, "acc-t286-inst")
	if err != nil {
		t.Fatalf("删除来源 messages 族后详情装载失败：%v", err)
	}
	if !slices.Equal(protocols, []string{"chat_completions", "generate_content"}) || testProtocol != "messages" {
		t.Fatalf("删除来源 messages 族后详情装载 = %v / %q，want [chat_completions generate_content] / messages",
			protocols, testProtocol)
	}

	// 4b) 来源连接全部停用：接收方视图回落实例自身 [protocol_face]；恢复启用后
	// 投影恢复。
	env.exec(t, `UPDATE account_connections SET enabled = 0 WHERE account_id = ?`, sourceID)
	if got := testStringsFromAny(t, memberInstance()["protocols"]); !slices.Equal(got, []string{"messages"}) {
		t.Fatalf("来源连接全部停用后实例 protocols = %v，want [messages]", got)
	}
	env.exec(t, `UPDATE account_connections SET enabled = 1 WHERE account_id = ?`, sourceID)
	if got := testStringsFromAny(t, memberInstance()["protocols"]); !slices.Equal(got,
		[]string{"chat_completions", "generate_content"}) {
		t.Fatalf("来源连接恢复后实例 protocols = %v，want [chat_completions generate_content]", got)
	}

	// 5) 来源逻辑删除：详情装载与接收方列表都回落 [protocol_face]。
	env.exec(t, `UPDATE accounts SET deleted_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), sourceID)
	protocols, testProtocol, err = env.store.loadAccountProtocolSelection(context.Background(), env.db, "acc-t286-inst")
	if err != nil {
		t.Fatalf("来源删除后详情装载失败：%v", err)
	}
	if !slices.Equal(protocols, []string{"messages"}) || testProtocol != "messages" {
		t.Fatalf("来源删除后详情装载 = %v / %q，want [messages] / messages", protocols, testProtocol)
	}
	if got := testStringsFromAny(t, memberInstance()["protocols"]); !slices.Equal(got, []string{"messages"}) {
		t.Fatalf("来源删除后接收方列表实例 protocols = %v，want [messages]", got)
	}
}
