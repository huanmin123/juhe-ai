// 复审修复回归（超级分组设计 §4.2/§6.5）：
//   - 迁移生成的超级分组必须 enabled=1 才能被 normal 策略绑定；
//   - 外层目标快照必须包含普通分组目标，不能把 429 写死；
//   - 未知/退役路由模式不得静默降级为 normal；
//   - 组回退候选必须展开超级分组成员。
package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// 首个超级分组成员全部无候选时（解析期配额门已随授权额度域退役，成员级
// 剔除通道只剩模型/能力过滤与成员停用），外层快照必须继续尝试普通分组目标。
func TestSuperGroupOuterSnapshotFallsThroughToStandardTarget(t *testing.T) {
	fixture := seedSuperOuterFixture(t, "weighted",
		superOuterTarget{groupID: "grp_super_a", kind: "super", members: []superOuterMember{
			{groupID: "group_sa1", accountID: "acc_sa1"},
			{groupID: "group_sa2", accountID: "acc_sa2"},
		}},
		superOuterTarget{groupID: "group_standard_b", kind: "standard", accountID: "acc_sb"},
	)
	// 两个超级成员删支持模型 → 成员级 no_candidate，目标整段被剔空。
	if _, err := fixture.db.Exec(`DELETE FROM account_supported_models WHERE account_id IN ('acc_sa1','acc_sa2')`); err != nil {
		t.Fatal(err)
	}
	fixture.cache = w1FreshCacheFor(t, fixture)
	normal := gatewayrouting.NewNormalModelRouteService(chainRoutingCache{cache: fixture.cache}, chainCapabilityFilter{})
	record := &gatewayruntimecache.GatewayAPIKeyRow{
		ID: "key_1", SystemAccountID: fixture.systemAccount,
		RouteStrategyID: "rs_outer", RouteStrategyMode: gatewayruntimecache.RouteStrategyModeWeighted,
		SelectedGroupID: "grp_super_a", Status: "active",
		GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
			{ID: "rsg_a", APIKeyID: "key_1", GroupID: "grp_super_a", Status: "active", GroupEnabled: 1, Priority: 1,
				GroupKind: "super", MemberGroupIDs: []string{"group_sa1", "group_sa2"}},
			{ID: "rsg_b", APIKeyID: "key_1", GroupID: "group_standard_b", Status: "active", GroupEnabled: 1, Priority: 2},
		},
	}
	resolver := &chainRouteResolver{cache: fixture.cache, normal: normal}
	result, err := resolver.ResolveNormalGatewayModelRoute(t.Context(), gatewaypreauth.NormalRouteInput{
		Req: superReviewRouteRequest("gpt-test"), APIKeyRecord: record,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.Outcome != gatewaypreauth.NormalRouteOutcomeSelected {
		t.Fatalf("outcome = %s (targets=%+v), want selected via standard fallback", result.Outcome, result.TargetOutcomes)
	}
	if result.GroupID != "group_standard_b" {
		t.Fatalf("window group = %q, want group_standard_b", result.GroupID)
	}
	if len(result.TargetOutcomes) != 1 || result.TargetOutcomes[0].Classification != "no_candidate" {
		t.Fatalf("target outcomes = %+v, want super target no_candidate", result.TargetOutcomes)
	}
	//（成员明细不随预选跳过投影：skippedSuperTargetOutcomes 只投影
	// no_candidate 分类，成员级留证由 selected 通道 MemberSkips 承载。）
	if len(result.TargetOutcomes[0].MemberSkips) != 0 {
		t.Fatalf("member skips = %+v, want empty on skipped super projection", result.TargetOutcomes[0].MemberSkips)
	}
}

// 全部目标都是 capacity 时终态必须是 429；全部 no_candidate 时是 503
// model_target_group_unavailable（解析期配额门退役后，429 侧由纯函数钉值
// 承载，HTTP 面可达通道为全 no_candidate）。
//
// §7 夹具锚点：fixture:outer-429-rate-limit（任一 capacity_exhausted → 终态
// 429 固定优先级）；fixture:dispatch-member-quota（成员配额/并发拒绝同归
// capacity_exhausted、S 内继续可用成员的分类契约——解析期配额门退役后由本
// 钉值与 chain_v1_loop 的分类实现承载）。
func TestSuperGroupOuterTerminalClassification(t *testing.T) {
	fixture := seedSuperOuterFixture(t, "weighted",
		superOuterTarget{groupID: "grp_super_a", kind: "super", members: []superOuterMember{
			{groupID: "group_sa1", accountID: "acc_sa1"},
			{groupID: "group_sa2", accountID: "acc_sa2"},
		}},
		superOuterTarget{groupID: "grp_super_b", kind: "super", members: []superOuterMember{
			{groupID: "group_sb1", accountID: "acc_sb1"},
			{groupID: "group_sb2", accountID: "acc_sb2"},
		}},
	)
	record := &gatewayruntimecache.GatewayAPIKeyRow{
		ID: "key_1", SystemAccountID: fixture.systemAccount,
		RouteStrategyID: "rs_outer", RouteStrategyMode: gatewayruntimecache.RouteStrategyModeWeighted,
		SelectedGroupID: "grp_super_a", Status: "active",
		GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
			{ID: "rsg_a", APIKeyID: "key_1", GroupID: "grp_super_a", Status: "active", GroupEnabled: 1, Priority: 1,
				GroupKind: "super", MemberGroupIDs: []string{"group_sa1", "group_sa2"}},
			{ID: "rsg_b", APIKeyID: "key_1", GroupID: "grp_super_b", Status: "active", GroupEnabled: 1, Priority: 2,
				GroupKind: "super", MemberGroupIDs: []string{"group_sb1", "group_sb2"}},
		},
	}

	// 终态聚合直接钉值（解析期配额门已退役，成员级 capacity 通道随之删除；
	// 任一 capacity_exhausted → 429 的固定优先级由 superTargetExhaustedResult
	// 纯函数承载，HTTP 面可达的全 no_candidate 形态走下方解析臂）。
	allSuper := *record
	allSuper.GroupBindings = []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
		record.GroupBindings[0],
		{ID: "rsg_b", APIKeyID: "key_1", GroupID: "grp_super_b", Status: "active", GroupEnabled: 1, Priority: 2,
			GroupKind: "super", MemberGroupIDs: []string{"group_sb1", "group_sb2"}},
	}
	record = &allSuper
	aggregated := superTargetExhaustedResult("gpt-test", record, []gatewaypreauth.NormalRouteTargetOutcome{
		{GroupID: "grp_super_a", Classification: "capacity_exhausted"},
		{GroupID: "grp_super_b", Classification: "no_candidate"},
	})
	if aggregated.Outcome != gatewaypreauth.NormalRouteOutcomeFailed || aggregated.StatusCode != http.StatusTooManyRequests ||
		aggregated.Code != "rate_limit_exceeded" || aggregated.Message != gatewayCapacityQuotaExceededMessage {
		t.Fatalf("capacity terminal = %+v, want 429 rate_limit_exceeded", aggregated)
	}

	// 全 no_candidate → 503 model_target_group_unavailable。
	allNoCandidate := superTargetExhaustedResult("gpt-test", record, []gatewaypreauth.NormalRouteTargetOutcome{
		{GroupID: "grp_super_a", Classification: "no_candidate"},
		{GroupID: "grp_super_b", Classification: "no_candidate"},
	})
	if allNoCandidate.StatusCode != http.StatusServiceUnavailable || allNoCandidate.Code != "model_target_group_unavailable" {
		t.Fatalf("no-candidate terminal = %+v", allNoCandidate)
	}

	// 普通分组目标也没有模型能力（§8 声明可见性终态二分，revision 38）：
	// 成员支持模型删光且无映射 → 无可见声明 → 404 model_not_found；目标级
	// 503 聚合只在「选中目标后成员被剔空」路径可达，本场景首轮解析即无候选。
	if _, err := fixture.db.Exec(`DELETE FROM account_supported_models WHERE account_id IN ('acc_sa1','acc_sa2','acc_sb1','acc_sb2')`); err != nil {
		t.Fatal(err)
	}
	fixture.cache = w1FreshCacheFor(t, fixture)
	noCandidateNormal := gatewayrouting.NewNormalModelRouteService(chainRoutingCache{cache: fixture.cache}, chainCapabilityFilter{})
	// §8 声明可见性端口与生产组合根同形（chain_compose.go）。
	noCandidateNormal.SetDeclarationVisibility(chainModelDeclarationVisibility{selector: fixture.selector})
	noCandidate := (&chainRouteResolver{cache: fixture.cache, normal: noCandidateNormal})
	noCandidateResult, err := noCandidate.ResolveNormalGatewayModelRoute(t.Context(), gatewaypreauth.NormalRouteInput{
		Req: superReviewRouteRequest("gpt-test"), APIKeyRecord: record,
	})
	if err != nil {
		t.Fatalf("resolve no-candidate: %v", err)
	}
	if noCandidateResult.StatusCode != http.StatusNotFound || noCandidateResult.Code != "model_not_found" {
		t.Fatalf("no-candidate terminal = %+v, want 404 model_not_found", noCandidateResult)
	}
}

// superReviewRouteRequest 构造带模型的最小链级请求。
func superReviewRouteRequest(model string) *gatewaypreauth.GatewayRequest {
	request := gatewaypreauth.NewGatewayRequest(httptest.NewRequest("POST", "/v1/chat/completions", nil))
	request.Body = &gatewaybody.Request{
		RawBody: []byte(`{"model":"` + model + `"}`),
		Body:    map[string]any{"model": model},
		State:   &gatewaybody.BodyState{Model: &model},
	}
	return request
}

// 未知模式（含退役 merge）在运行时装载侧必须显式失败，不得静默按 normal 服务。
func TestRuntimeCacheRejectsRetiredRouteMode(t *testing.T) {
	if gatewayruntimecache.IsSupportedRouteStrategyMode("merge") {
		t.Fatal("merge 不得判定为受支持模式")
	}
	if got := gatewayruntimecache.NormalizeRouteStrategyMode("merge"); got != "merge" {
		t.Fatalf("merge 归一 = %q，必须原样返回交由装载侧拒绝", got)
	}
}
