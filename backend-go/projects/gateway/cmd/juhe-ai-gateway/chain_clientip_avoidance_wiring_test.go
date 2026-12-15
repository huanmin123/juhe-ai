package main

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// TestComposeGatewayChainWiresClientIPAvoidanceOrderingToPreflightService 是
// T362 的组合根回归：预检/记账与候选排序必须共用同一个来源回避服务。
// 只给 chainRuntimeDeps.Avoidance（生产组合根的唯一注入口）时，排序端口
// 也必须读到同一实例；否则已确认的两次来源失败在下一请求仍原序返回
// （I1：写入侧生效、读取侧恒 no-op）。
func TestComposeGatewayChainWiresClientIPAvoidanceOrderingToPreflightService(t *testing.T) {
	fixture := newChainFixture(t)
	chain, _, shutdown := composeChainWithSpool(t, fixture, nil)
	defer shutdown()

	avoidance, ok := chain.preauth.AccountAvoidance.(*gatewayclientip.Avoidance)
	if !ok || avoidance == nil {
		t.Fatalf("preauth.AccountAvoidance 必须是生产回避服务，实际 %T", chain.preauth.AccountAvoidance)
	}
	scope := gatewaydispatch.ClientIPAvoidanceScope{
		SystemAccountID: fixture.systemAccount,
		APIKeyID:        "key_wiring",
		GroupID:         fixture.groupID,
		ClientIP:        "203.0.113.9",
	}
	settings := gatewayruntimecache.GatewaySettings{}
	// 两次独立确认把 acc_A 推到阈值 2（首次确认后仍给一次机会）。
	for attempt := 0; attempt < 2; attempt++ {
		tracker := avoidance.CreateAvoidanceTracker(gatewayclientip.AvoidanceScopeInput{
			SystemAccountID: scope.SystemAccountID,
			GroupID:         scope.GroupID,
			APIKeyID:        scope.APIKeyID,
			ClientIP:        scope.ClientIP,
		})
		avoidance.RememberPendingFailure(tracker, "acc_A", "账户A", gatewayclientip.AccountFailure{
			ErrorPhase: "upstream_request",
			ErrorCode:  "upstream_transport_failure",
		})
		if _, err := avoidance.ConfirmAfterFinalFailureAsync(context.Background(), tracker, &settings); err != nil {
			t.Fatalf("第 %d 次确认来源失败: %v", attempt+1, err)
		}
	}

	accounts := []gatewaydispatch.AccountCandidate{
		{ID: "acc_A", Name: "账户A"},
		{ID: "acc_B", Name: "账户B"},
	}
	result, err := chain.engine.ClientIPAvoidance.OrderAsync(context.Background(), accounts, scope, nil)
	if err != nil {
		t.Fatalf("来源回避排序: %v", err)
	}
	if !result.Applied || result.BypassedAllAvoided {
		t.Fatalf("组合根排序未应用来源回避：applied=%v bypassed=%v avoided=%v",
			result.Applied, result.BypassedAllAvoided, result.AvoidedAccountIDs)
	}
	if got := accountSecretIDs(result.Accounts); len(got) != 2 || got[0] != "acc_B" {
		t.Fatalf("首选应为未回避的 acc_B，实际顺序=%v", got)
	}
}
