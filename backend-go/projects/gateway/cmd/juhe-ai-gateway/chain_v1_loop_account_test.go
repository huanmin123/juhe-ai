package main

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// TestV1DispatchLoopLastAttemptAccountAttribution 回归 T235：请求级失败
// usage 行在真实发起过上游尝试后应携带最近一次尝试的账号五元组；调度前
// 失败（未发起尝试）保持无账号；账号归属回填不得改动请求级分组作用域；
// 切组后新分组尚未尝试时不得回填旧分组账号；超级分组成员组按账号组记账。
func TestV1DispatchLoopLastAttemptAccountAttribution(t *testing.T) {
	loop := &v1DispatchLoop{current: &gatewaypreauth.DispatchContext{
		UsageContext: gatewaypreauth.GatewayFailureUsageContext{
			TraceID:                   "trace-account",
			GroupID:                   "group-request",
			GroupOwnerSystemAccountID: "sys-group",
			GroupAccessType:           "owner",
		},
	}}
	if context := loop.usageContextWithLastAttemptAccount(); context.AccountID != "" {
		t.Fatalf("调度前失败不应带账号，got %q", context.AccountID)
	}

	coordination := loop.newRequestCoordination()
	if coordination.OnUpstreamAttemptStarted == nil {
		t.Fatal("newRequestCoordination 必须装配 OnUpstreamAttemptStarted")
	}

	authorizationID := "authz-1"
	sourceType := "team"
	sourceTeamID := "team-1"
	coordination.OnUpstreamAttemptStarted(gatewaydispatch.AccountCandidate{
		ID:                               "acc-1",
		AccountOwnerSystemAccountID:      "sys-account-owner",
		AccountAccessType:                "account_authorized",
		AccountAuthorizationID:           &authorizationID,
		AccountAuthorizationSourceType:   &sourceType,
		AccountAuthorizationSourceTeamID: &sourceTeamID,
	}, "https://upstream.example/v1/responses")

	context := loop.usageContextWithLastAttemptAccount()
	if context.AccountID != "acc-1" ||
		context.AccountOwnerSystemAccountID != "sys-account-owner" ||
		context.AccountAccessType != "account_authorized" ||
		context.AccountAuthorizationID != "authz-1" ||
		context.AccountAuthorizationSourceType != "team" ||
		context.AccountAuthorizationSourceTeamID != "team-1" {
		t.Fatalf("account attribution = %+v", context)
	}
	if context.GroupID != "group-request" || context.GroupOwnerSystemAccountID != "sys-group" {
		t.Fatalf("普通账号不得改动请求级分组作用域: %+v", context)
	}

	// 切组失败于新分组首次尝试之前：旧分组的账号不能记到新分组上。
	loop.current.UsageContext.GroupID = "group-fallback"
	if context := loop.usageContextWithLastAttemptAccount(); context.AccountID != "" {
		t.Fatalf("切组后未发起尝试不得回填旧分组账号，got %q", context.AccountID)
	}

	// 超级分组成员组：BoundGroupID 与窗口组不同时，账号五元组与分组五元组
	// 必须成套按成员组记账，窗口组保留为 RouteGroupID。
	boundGroupID := "group-member-b"
	memberAuthorizationID := "authz-group-b"
	coordination.OnUpstreamAttemptStarted(gatewaydispatch.AccountCandidate{
		ID:                             "acc-2",
		BoundGroupID:                   &boundGroupID,
		AccountOwnerSystemAccountID:    "sys-owner-b",
		AccountAccessType:              "group_authorized",
		GroupOwnerSystemAccountID:      "sys-owner-b",
		GroupAccessType:                "authorized",
		GroupAuthorizationID:           &memberAuthorizationID,
		GroupAuthorizationSourceType:   &sourceType,
		GroupAuthorizationSourceTeamID: &sourceTeamID,
	}, "https://upstream.example/v1/responses")

	context = loop.usageContextWithLastAttemptAccount()
	if context.AccountID != "acc-2" || context.AccountAccessType != "group_authorized" ||
		context.AccountOwnerSystemAccountID != "sys-owner-b" {
		t.Fatalf("超级分组成员账号归属 = %+v", context)
	}
	if context.GroupID != "group-member-b" ||
		context.GroupOwnerSystemAccountID != "sys-owner-b" ||
		context.GroupAccessType != "authorized" ||
		context.GroupAuthorizationID != "authz-group-b" ||
		context.GroupAuthorizationSourceType != "team" ||
		context.GroupAuthorizationSourceTeamID != "team-1" {
		t.Fatalf("超级分组成员组作用域 = %+v", context)
	}
	if context.RouteGroupID != "group-fallback" {
		t.Fatalf("routeGroupId 应保留窗口组，got %q", context.RouteGroupID)
	}
}
