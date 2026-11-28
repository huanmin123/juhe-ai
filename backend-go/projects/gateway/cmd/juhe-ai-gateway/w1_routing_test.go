package main

// w1: chain_routing.go 的路由投影与 rehydrate 适配层单测。RequestEndpointFamily
// 的全家族分支、请求视图投影与 key 行投影全部进程内断言。

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestW1ProjectGroupAccessForRoutingAndRuntime(t *testing.T) {
	groupType := "personal"
	authzID := "authz_1"
	meta := gatewayruntimecache.GroupUsageAccessMetadata{
		GroupOwnerSystemAccountID: "sys_owner",
		GroupAccessType:           "shared",
		GroupType:                 &groupType,
		SchedulingPolicy:          &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 5},
		GroupAuthorizationID:      &authzID,
	}
	projected := projectGroupAccessForRouting(meta)
	if projected.GroupOwnerSystemAccountID != "sys_owner" || projected.GroupType != "personal" {
		t.Fatalf("projection = %+v", projected)
	}
	if !strings.Contains(projected.SchedulingPolicy, "defaultSoftConcurrency") {
		t.Fatalf("scheduling policy = %q", projected.SchedulingPolicy)
	}
	if projected.GroupAuthorizationID != "authz_1" {
		t.Fatalf("authz id = %q", projected.GroupAuthorizationID)
	}
	// 反向投影：identity 字段、空值 nil 指针、policy JSON 往返。
	back := projectGroupAccessForRuntime(projected)
	if back.GroupType == nil || *back.GroupType != "personal" {
		t.Fatalf("runtime group type = %v", back.GroupType)
	}
	if back.SchedulingPolicy == nil {
		t.Fatal("runtime scheduling policy 缺失")
	}
	rendered := renderSchedulingPolicy(back.SchedulingPolicy)
	if !strings.Contains(rendered, "defaultSoftConcurrency") {
		t.Fatalf("policy 往返 = %q", rendered)
	}
	// 非法 policy JSON：保持 nil（不再伪造 schedulingPreference 单键）。
	broken := projected
	broken.SchedulingPolicy = "{not-json"
	back = projectGroupAccessForRuntime(broken)
	if back.SchedulingPolicy != nil {
		t.Fatalf("非法 policy 必须保持 nil: %+v", *back.SchedulingPolicy)
	}
	// 空 scheduling policy：nil。
	empty := projectGroupAccessForRuntime(gatewayrouting.GroupUsageAccessMetadata{GroupType: ""})
	if empty.SchedulingPolicy != nil || empty.GroupType != nil {
		t.Fatalf("空投影 = %+v", empty)
	}
	// nil 指针的 deref 投影。
	bare := projectGroupAccessForRouting(gatewayruntimecache.GroupUsageAccessMetadata{})
	if bare.GroupType != "" || bare.SchedulingPolicy != "" || bare.GroupAuthorizationID != "" {
		t.Fatalf("nil 指针投影 = %+v", bare)
	}
}

func TestW1RequestEndpointFamily(t *testing.T) {
	cases := []struct {
		name   string
		method string
		url    string
		want   string
	}{
		{"chat", "POST", "/v1/chat/completions", gatewayrouting.EndpointFamilyChatCompletions},
		{"chat 带 query", "POST", "/v1/chat/completions?x=1", gatewayrouting.EndpointFamilyChatCompletions},
		{"responses", "POST", "/v1/responses", gatewayrouting.EndpointFamilyResponses},
		{"messages", "POST", "/v1/messages", gatewayrouting.EndpointFamilyMessages},
		{"images generations", "POST", "/v1/images/generations", gatewayrouting.EndpointFamilyImages},
		{"images edits", "POST", "/v1/images/edits", gatewayrouting.EndpointFamilyImages},
		{"embeddings", "POST", "/v1/embeddings", gatewayrouting.EndpointFamilyEmbeddings},
		{"embeddings multimodal 透传子路径", "POST", "/v1/embeddings/multimodal", ""},
		{"rerank", "POST", "/v1/rerank", gatewayrouting.EndpointFamilyRerank},
		{"generateContent", "POST", "/v1beta/models/gemini:generateContent", gatewayrouting.EndpointFamilyGenerateContent},
		{"streamGenerateContent", "POST", "/v1beta/models/gemini:streamGenerateContent", gatewayrouting.EndpointFamilyStreamGenerate},
		{"countTokens", "POST", "/v1beta/models/gemini:countTokens", gatewayrouting.EndpointFamilyCountTokens},
		{"embedContent", "POST", "/v1beta/models/gemini:embedContent", gatewayrouting.EndpointFamilyEmbedContent},
		{"gemini models 列表", "GET", "/v1beta/models", ""},
		{"未识别", "POST", "/v1/other", ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			view := gatewayrouting.RequestView{Method: testCase.method, OriginalURL: testCase.url}
			if got := view.RequestEndpointFamily(); got != testCase.want {
				t.Fatalf("family = %q，want %q", got, testCase.want)
			}
		})
	}
	// 媒体映射族 override（video/tts）优先于路径词表：与派发侧
	// requestMappingSourceFamilyOf 同词表，重水合候选窗口才能命中媒体映射。
	view := gatewayrouting.RequestView{Method: "POST", OriginalURL: "/v1/video/generations", EndpointFamilyOverride: "video_generation"}
	if got := view.RequestEndpointFamily(); got != "video_generation" {
		t.Fatalf("video override = %q", got)
	}
	// OriginalURL 为空时回落 Path。
	view = gatewayrouting.RequestView{Method: "POST", Path: "/v1/chat/completions"}
	if got := view.RequestEndpointFamily(); got != gatewayrouting.EndpointFamilyChatCompletions {
		t.Fatalf("path 回落 = %q", got)
	}
	// 非 POST 的 messages 不识别。
	view = gatewayrouting.RequestView{Method: "GET", OriginalURL: "/v1/messages"}
	if got := view.RequestEndpointFamily(); got != "" {
		t.Fatalf("GET messages = %q", got)
	}
	// 非斜杠前缀输入补齐。
	view = gatewayrouting.RequestView{Method: "POST", OriginalURL: "v1/chat/completions"}
	if got := view.RequestEndpointFamily(); got != gatewayrouting.EndpointFamilyChatCompletions {
		t.Fatalf("无斜杠 = %q", got)
	}
}

func TestW1ProjectAPIKeyRowProjections(t *testing.T) {
	if projectAPIKeyRowForRouting(nil) != nil {
		t.Fatal("nil record 必须投影 nil")
	}
	configJSON := `{"priority":1}`
	record := &gatewayruntimecache.GatewayAPIKeyRow{
		ID:                      "key_1",
		SystemAccountID:         "sys_1",
		RouteStrategyID:         "rs_1",
		RouteStrategyMode:       "normal",
		RouteStrategyConfigJSON: &configJSON,
		SelectedGroupID:         "grp_1",
		Status:                  "active",
		GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
			{ID: "rsg_1", APIKeyID: "key_1", SystemAccountID: "sys_1", GroupID: "grp_1",
				Priority: 2, Weight: 3, Status: "active", GroupEnabled: 1},
			{ID: "rsg_2", APIKeyID: "key_1", SystemAccountID: "sys_1", GroupID: "grp_2",
				Priority: 4, Weight: 1, Status: "active", GroupEnabled: 1},
		},
	}
	projected := projectAPIKeyRowForRouting(record)
	if projected.ID != "key_1" || projected.RouteStrategyConfigJSON != configJSON || len(projected.GroupBindings) != 2 {
		t.Fatalf("projected = %+v", projected)
	}
	if projected.GroupBindings[0].Weight == nil || *projected.GroupBindings[0].Weight != 3 {
		t.Fatalf("weight = %v", projected.GroupBindings[0].Weight)
	}
	// 等长路径：原样返回副本。
	same := projectBindingsForRuntime(projected.GroupBindings, record.GroupBindings)
	if len(same) != 2 || same[0].ID != record.GroupBindings[0].ID ||
		same[0].GroupKind != record.GroupBindings[0].GroupKind ||
		len(same[0].MemberGroupIDs) != len(record.GroupBindings[0].MemberGroupIDs) {
		t.Fatalf("等长恢复 = %+v", same)
	}
	// 短投影按 ID 恢复原始行（第一条保留原值，未知 ID 构造 runtime 行）。
	extra := []gatewayrouting.GroupBindingRow{
		{ID: "rsg_new", APIKeyID: "key_1", SystemAccountID: "sys_1", GroupID: "grp_9",
			Priority: 5, Status: "active", GroupEnabled: 0},
	}
	rebuilt := projectBindingsForRuntime(extra, record.GroupBindings)
	if len(rebuilt) != 1 {
		t.Fatalf("重建长度 = %d", len(rebuilt))
	}
	if rebuilt[0].ID != "rsg_new" || rebuilt[0].Priority != 5 || rebuilt[0].Weight != 0 {
		t.Fatalf("未知 ID 重建 = %+v", rebuilt[0])
	}
	matched := projectBindingsForRuntime([]gatewayrouting.GroupBindingRow{{ID: "rsg_1", Priority: 9}}, record.GroupBindings)
	if len(matched) != 1 || matched[0].ID != record.GroupBindings[0].ID || matched[0].Priority != record.GroupBindings[0].Priority {
		t.Fatalf("按 ID 恢复 = %+v", matched)
	}
}

func TestW1ProjectAPIKeyRowHelperArms(t *testing.T) {
	account := accountFromRoutingProjection(gatewayrouting.UpstreamAccount{
		ID: "acc_1", ProviderCode: "openai", ProtocolCode: "openai",
		ProviderProtocolProfileID: "prof_1", ProtocolVersion: "v1", SupportedModels: []string{"gpt-test"},
	})
	if account.ID != "acc_1" || len(account.SupportedModels) != 1 {
		t.Fatalf("account = %+v", account)
	}
	if stringPtr("  ") != nil {
		t.Fatal("空白 stringPtr 必须 nil")
	}
	value := "x"
	if deref(nil) != "" || deref(&value) != "x" {
		t.Fatal("deref 错误")
	}
	if renderSchedulingPolicy(nil) != "" {
		t.Fatal("nil policy 渲染必须为空")
	}
	if !strings.Contains(renderSchedulingPolicy(&gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 5}), "defaultSoftConcurrency") {
		t.Fatal("policy 渲染丢失")
	}
	result := (chainCapabilityFilter{}).FilterAccountsByRequestCapability(context.Background(),
		[]gatewayrouting.UpstreamAccount{{ID: "a"}}, gatewayrouting.CapabilityFilterInput{})
	if len(result.Accounts) != 1 || result.Accounts[0].ID != "a" {
		t.Fatalf("capability filter = %+v", result)
	}
	full := projectAccountForRouting(gatewayruntimecache.OpenAIAccountSecret{ID: "acc_2", VendorCode: "openai", SupportedModels: []string{"m"}})
	if full.ID != "acc_2" || len(full.SupportedModels) != 1 {
		t.Fatalf("full = %+v", full)
	}
}

func TestW1ChainRouteResolverGuards(t *testing.T) {
	resolver := &chainRouteResolver{}
	if _, err := resolver.ResolveNormalGatewayModelRoute(context.Background(), gatewaypreauth.NormalRouteInput{}); err == nil {
		t.Fatal("nil normal 必须报错")
	}
	empty := resolver.rehydrateGroupAccess(context.Background(), "", "sys_1", gatewayrouting.GroupUsageAccessMetadata{GroupType: "personal"})
	if empty == nil || empty.GroupType == nil || *empty.GroupType != "personal" {
		t.Fatalf("empty group access = %+v", empty)
	}
	if got := resolver.listFullAccounts(context.Background(), "", "sys_1", "m", ""); got != nil {
		t.Fatalf("空 group 列表 = %v", got)
	}
	resolver.cache = nil
	accounts, routeSource := resolver.rehydrateAccounts(context.Background(), "", "sys_1",
		[]gatewayrouting.UpstreamAccount{{ID: "acc_x", ProviderCode: "openai"}}, "m", "", "source")
	if len(accounts) != 1 || accounts[0].ID != "acc_x" || routeSource != "source" {
		t.Fatalf("rehydrate = %+v %q", accounts, routeSource)
	}
}

func TestW1RoutingRequestView(t *testing.T) {
	empty := routingRequestView(nil, nil)
	if empty.Method != "" || empty.Path != "" {
		t.Fatalf("nil view = %+v", empty)
	}
	request := gatewaypreauth.NewGatewayRequest(httptest.NewRequest("POST", "/v1/chat/completions?q=1", nil))
	view := routingRequestView(request, nil)
	if view.Method != "POST" || view.OriginalURL != "/v1/chat/completions?q=1" || view.Path != "/v1/chat/completions" {
		t.Fatalf("view = %+v", view)
	}
	model := "gpt-test"
	stream := true
	request2 := gatewaypreauth.NewGatewayRequest(httptest.NewRequest("POST", "/v1/chat/completions", nil))
	request2.HTTP.Header.Set("content-type", "application/json")
	request2.HTTP.Header.Set("x-conversation-key", "conv_1")
	request2.Body = &gatewaybody.Request{
		RawBody: []byte(`{"model":"gpt-test"}`),
		Body:    map[string]any{"model": "gpt-test"},
		State: &gatewaybody.BodyState{
			Model: &model, Stream: &stream, ContentType: "application/json",
			ImageGeneration: true, ImageGenerationForced: true, StrictOutputRequirement: true,
		},
	}
	// 状态缺席投影：BodyState 为 nil、model 缺席。
	request3 := gatewaypreauth.NewGatewayRequest(httptest.NewRequest("POST", "/v1/chat/completions", nil))
	request3.Body = &gatewaybody.Request{RawBody: []byte("{}")}
	view3 := routingRequestView(request3, nil)
	if view3.Method != "POST" {
		t.Fatalf("无 state view = %+v", view3)
	}
}

func TestW1ChainRoutingCacheBridge(t *testing.T) {
	fixture := newChainFixture(t)
	bridge := chainRoutingCache{cache: fixture.cache}
	ctx := context.Background()
	meta, ok, err := bridge.ResolveCachedGroupUsageAccessMetadataAsync(ctx, fixture.groupID, fixture.systemAccount)
	if err != nil || !ok || meta.GroupAccessType != "owner" {
		t.Fatalf("group access = %+v, %v, %v", meta, ok, err)
	}
	accounts, err := bridge.ListCachedOpenAIAccountsForGroupAsync(ctx, fixture.groupID, fixture.systemAccount, gatewayrouting.CachedAccountsForGroupOptions{})
	if err != nil || len(accounts) != 1 || accounts[0].ID != fixture.accountID {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	resolution, err := bridge.ResolveCachedProviderModelRouteAsync(ctx, gatewayrouting.ProviderModelRouteInput{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("model route: %v", err)
	}
	if resolution.ModelKey == "" {
		t.Fatalf("resolution = %+v", resolution)
	}
	if _, ok, err := bridge.ResolveCachedGroupUsageAccessMetadataAsync(ctx, "grp_missing", fixture.systemAccount); err != nil || ok {
		t.Fatalf("缺失组 = %v, %v", ok, err)
	}
	resolver := &chainRouteResolver{cache: fixture.cache}
	hydrated := resolver.rehydrateGroupAccess(ctx, fixture.groupID, fixture.systemAccount, gatewayrouting.GroupUsageAccessMetadata{GroupAccessType: "owner"})
	if hydrated == nil || hydrated.GroupAccessType != "owner" {
		t.Fatalf("hydrated = %+v", hydrated)
	}
	full, _ := resolver.rehydrateAccounts(ctx, fixture.groupID, fixture.systemAccount,
		[]gatewayrouting.UpstreamAccount{{ID: fixture.accountID}}, "", "", "")
	if len(full) != 1 || full[0].ID != fixture.accountID || full[0].APIKey != "sk-upstream-account-key" {
		t.Fatalf("rehydrated = %+v", full)
	}
}
