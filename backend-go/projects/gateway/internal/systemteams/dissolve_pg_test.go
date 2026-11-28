package systemteams

// 团队解散钉值测试（revision 33，授权发送与领取设计 §5.4/§10）：owner 专属
// dissolve 的守卫（不存在 404 / 非 owner 403 / 零写面）、单事务级联（team
// 来源 revoked + ended_reason='team_dissolved' → grant revoked → runtime
// revoked，成员行硬删，status='dissolved'）、已 dissolved 幂等 no-op、
// my-teams 列表排除 dissolved 且行投影 createdBy。
import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authz"
)

func TestDissolveTeamCascadeAndGuards(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "admin", "admin-pass", "super_admin")
	grantee := env.login(t, "grantee", "grantee-pass", "user")

	mustExec(t, env, `INSERT INTO groups (id, name, system_account_id) VALUES ('grp_dis', 'Group grp_dis', 'admin-id')`)

	// admin 建团队并加入 grantee。
	env.user = "admin"
	teamID, revision := env.createTeamViaRoute(t, "解散组")
	code, added := env.do(t, http.MethodPost, "/__aisys__/api/system-teams/"+teamID+"/members",
		`{"systemAccountIds":["`+grantee+`"],"expectedUpdatedAt":"`+revision+`"}`)
	if code != 200 {
		t.Fatalf("add member: %d %v", code, added)
	}

	// 团队授权发放 + 成员领取 → active 来源与 runtime。（grantor 用夹具组属主
	// 字面量 admin-id，与组行的 system_account_id 同源；adminID 只用于 createdBy
	// 投影断言，账户表 id 由 newID 随机生成。）
	offer, err := env.authz.CreateOffer(context.Background(), authz.OfferInput{
		ResourceType: "group", ResourceID: "grp_dis",
		GranteeType: "team", TeamID: teamID,
	}, "admin-id", true, "admin-id")
	if err != nil || offer == nil || !offer.Created || offer.Status != "pending" {
		t.Fatalf("team offer: %+v, %v", offer, err)
	}
	sourceID := mustQueryString(t, env, `SELECT id FROM resource_authorization_sources
		WHERE grant_id = ? AND source_type = 'team' AND status = 'pending'`, offer.GrantID)
	accepted, err := env.authz.AcceptSource(context.Background(), grantee, sourceID,
		authz.AcceptInput{}, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil || accepted == nil || accepted.Status != "active" {
		t.Fatalf("grantee accept: %+v, %v", accepted, err)
	}
	runtimeID := mustQueryString(t, env, `SELECT id FROM resource_authorizations
		WHERE resource_type = 'group' AND resource_id = 'grp_dis' AND grantee_system_account_id = ?`, grantee)

	// 404：团队不存在。
	env.user = "admin"
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/my-teams/team_absent/dissolve", "")
	if code != http.StatusNotFound || payload["message"] != "团队不存在" {
		t.Fatalf("dissolve unknown team: %d %v", code, payload)
	}

	// 403：非 owner（created_by=admin，actor=grantee），且零写面。
	env.user = "grantee"
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/my-teams/"+teamID+"/dissolve", "")
	if code != http.StatusForbidden || payload["message"] != "只有团队创建者可以解散团队" {
		t.Fatalf("non-owner dissolve: %d %v", code, payload)
	}
	if got := mustQueryString(t, env, `SELECT status FROM resource_authorization_sources WHERE id = ?`, sourceID); got != "active" {
		t.Fatalf("forbidden dissolve must not touch the source, got %s", got)
	}
	if got := mustQueryInt(t, env, `SELECT COUNT(*) FROM system_team_members WHERE team_id = ?`, teamID); got != 1 {
		t.Fatalf("forbidden dissolve must not touch members, got %d", got)
	}
	if got := mustQueryString(t, env, `SELECT status FROM system_teams WHERE id = ?`, teamID); got != "active" {
		t.Fatalf("forbidden dissolve must not touch the team, got %s", got)
	}

	// owner 解散 → 200 dissolved。
	env.user = "admin"
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/my-teams/"+teamID+"/dissolve", "")
	if code != 200 {
		t.Fatalf("owner dissolve: %d %v", code, payload)
	}
	data := payload["data"].(map[string]any)
	if data["id"] != teamID || data["status"] != "dissolved" {
		t.Fatalf("dissolve payload: %v", data)
	}

	// 单事务级联：来源 revoked + team_dissolved；grant revoked + team_dissolved；
	// runtime revoked（路由摘除/账户停用联动随投影触发，本例组授权无绑定行）；
	// 成员行硬删；status='dissolved'。
	if status, reason := mustQueryString(t, env, `SELECT status FROM resource_authorization_sources WHERE id = ?`, sourceID),
		mustQueryString(t, env, `SELECT COALESCE(ended_reason,'') FROM resource_authorization_sources WHERE id = ?`, sourceID); status != "revoked" || reason != "team_dissolved" {
		t.Fatalf("team source after dissolve = %s/%s, want revoked/team_dissolved", status, reason)
	}
	if status, reason := mustQueryString(t, env, `SELECT status FROM resource_authorization_grants WHERE id = ?`, offer.GrantID),
		mustQueryString(t, env, `SELECT COALESCE(ended_reason,'') FROM resource_authorization_grants WHERE id = ?`, offer.GrantID); status != "revoked" || reason != "team_dissolved" {
		t.Fatalf("team grant after dissolve = %s/%s, want revoked/team_dissolved", status, reason)
	}
	if got := mustQueryString(t, env, `SELECT status FROM resource_authorizations WHERE id = ?`, runtimeID); got != "revoked" {
		t.Fatalf("runtime after dissolve = %s, want revoked", got)
	}
	if got := mustQueryInt(t, env, `SELECT COUNT(*) FROM system_team_members WHERE team_id = ?`, teamID); got != 0 {
		t.Fatalf("dissolve must hard delete member rows, got %d", got)
	}
	if got := mustQueryString(t, env, `SELECT status FROM system_teams WHERE id = ?`, teamID); got != "dissolved" {
		t.Fatalf("team status after dissolve = %s, want dissolved", got)
	}
	if got := mustQueryInt(t, env, `SELECT COUNT(*) FROM group_authorization_settings WHERE authorization_id = ?`, runtimeID); got != 1 {
		t.Fatalf("dissolve must keep the group authorization settings row, got %d", got)
	}

	// 幂等 no-op：再次解散 200，updated_at 原样。
	updatedAt := data["updatedAt"].(string)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/my-teams/"+teamID+"/dissolve", "")
	if code != 200 {
		t.Fatalf("idempotent dissolve: %d %v", code, payload)
	}
	again := payload["data"].(map[string]any)
	if again["status"] != "dissolved" || again["updatedAt"] != updatedAt {
		t.Fatalf("idempotent dissolve must return the same state: %v", again)
	}

	// my-teams 列表：排除 dissolved、行投影 createdBy。建第二个存活团队并加入
	// grantee，成员视角列表只剩该团队且 createdBy=admin。
	env.user = "admin"
	teamID2, revision2 := env.createTeamViaRoute(t, "存活组")
	code, _ = env.do(t, http.MethodPost, "/__aisys__/api/system-teams/"+teamID2+"/members",
		`{"systemAccountIds":["`+grantee+`"],"expectedUpdatedAt":"`+revision2+`"}`)
	if code != 200 {
		t.Fatalf("add member to team2: %d", code)
	}
	env.user = "grantee"
	code, list := env.do(t, http.MethodGet, "/__aisys__/api/my-teams", "")
	if code != 200 {
		t.Fatalf("my-teams: %d %v", code, list)
	}
	items := list["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("my-teams must exclude the dissolved team, got %v", items)
	}
	item := items[0].(map[string]any)
	if item["id"] != teamID2 || item["createdBy"] != adminID {
		t.Fatalf("my-teams item = %v, want id=%s createdBy=%s", item, teamID2, adminID)
	}
}
