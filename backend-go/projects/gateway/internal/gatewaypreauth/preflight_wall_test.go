package gatewaypreauth

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestPreflightRequestWallByShape(t *testing.T) {
	const start = int64(1_700_000_000_000)
	for _, tt := range []struct {
		name, lane, finalLane string
		stream                bool
		firstSeconds, wantMs  int64
	}{
		{"非流式", "text", "text", false, 600, 720_000},
		{"自定义下界", "text", "text", false, 10, 130_000},
		{"自定义上界", "text", "text", false, 3600, 3_720_000},
		{"流式", "text", "text", true, 600, 270_000},
		{"直接图片", "image", "image", false, 600, 120_000},
		{"文本映射图片", "text", "image", false, 600, 270_000},
		{"音频", "audio", "audio", false, 600, 270_000},
		{"视频", "video", "video", false, 600, 270_000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := gatewayruntimecache.OpenAIAccountSecret{ID: "acc_1", VendorCode: "gpt"}
			candidates := whSuccessfulCandidates(account)
			service, _, _ := newTestService(t, func(s *Service) {
				s.RuntimeCache = whRuntimeCacheFor([]gatewayruntimecache.OpenAIAccountSecret{account})
				s.Candidates = candidates
				s.Images = &fakeImages{result: ImagePermissionPreflightResult{RequestLane: tt.finalLane}}
			})
			req, _, writer := whAuthorizedChatRequest()
			req.Body = whBodyFor(map[string]any{"model": "gpt-test", "stream": tt.stream})
			options := &PreflightOptions{
				RequestLane: gatewayproto.RequestLane(tt.lane),
				SettingsOverride: &gatewayruntimecache.GatewaySettings{
					TextNonStreamFirstResponseTimeoutSeconds: tt.firstSeconds,
					ImageRequestWallTimeoutSeconds:           120,
					NoAvailableAccountWaitTimeoutSeconds:     42,
				},
			}
			result, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
				Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, Options: options,
				StartedAt: start, TraceID: "wall", Endpoint: "POST /v1/chat/completions",
			})
			if err != nil || result.DispatchContext == nil {
				t.Fatalf("预检未返回派发上下文，err=%v", err)
			}
			dispatch := result.DispatchContext
			wall, plan := dispatch.GatewayRequestWallBudget, dispatch.RoutePlanSnapshot
			if wall.Unbounded || wall.BudgetMs != tt.wantMs || wall.DeadlineAtMs != start+tt.wantMs ||
				plan.GatewayRequestWallBudgetMs != tt.wantMs || plan.GatewayRequestWallDeadlineAtMs != wall.DeadlineAtMs ||
				plan.RequestPrecommitDeadlineAtMs != wall.DeadlineAtMs {
				t.Fatalf("预算或快照不符，wall=%+v plan=%+v，预期 %dms", wall, plan, tt.wantMs)
			}
			if dispatch.ServerRetryBudget.WaitBudgetMs != 42_000 || candidates.lastPrepareInput.GatewayRequestWallBudget != wall {
				t.Fatal("派发准备必须沿用请求墙钟，零账户等待预算保持独立")
			}
		})
	}
}

func TestPreflightWallByDownstreamProtocol(t *testing.T) {
	for _, tt := range []struct {
		path, protocol string
		acceptSSE      bool
		wantMs         int64
	}{
		{"/v1beta/models/m:streamGenerateContent?alt=sse", "gemini_stream_generate_content_sse", false, 270_000},
		{"/v1beta/models/m:generateContent?alt=sse", "gemini_stream_generate_content_sse", false, 270_000},
		{"/v1beta/interactions", "gemini_interactions_sse", true, 270_000},
		{"/v1/chat/completions", "chat_completions_sse", true, 270_000},
		{"/v1/messages", "messages_sse", true, 270_000},
		{"/v1beta/models/m:generateContent", "json", false, 720_000},
	} {
		t.Run(tt.path, func(t *testing.T) {
			account := gatewayruntimecache.OpenAIAccountSecret{ID: "acc_1", VendorCode: "gpt"}
			service, _, _ := newTestService(t, func(s *Service) {
				s.RuntimeCache = whRuntimeCacheFor([]gatewayruntimecache.OpenAIAccountSecret{account})
				s.Candidates = whSuccessfulCandidates(account)
				s.ClientStrategy = &fakeClientStrategy{strategy: ClientStrategyContext{DownstreamProtocol: tt.protocol}}
			})
			req, _, writer := newTestRequest("POST", tt.path)
			req.HTTP.Header.Set("Authorization", "Bearer sk-good")
			if tt.acceptSSE {
				req.HTTP.Header.Set("Accept", "text/event-stream")
			}
			req.Body = whBodyFor(map[string]any{"model": "m"})
			result, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
				Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, StartedAt: 1, TraceID: "wall", Endpoint: RequestEndpoint(req),
				Options: &PreflightOptions{SettingsOverride: &gatewayruntimecache.GatewaySettings{TextNonStreamFirstResponseTimeoutSeconds: 600}},
			})
			if err != nil || result.DispatchContext == nil {
				t.Fatalf("预检未返回派发上下文，err=%v", err)
			}
			if got := result.DispatchContext.GatewayRequestWallBudget.BudgetMs; got != tt.wantMs {
				t.Fatalf("下游协议 %q 对应预算 %dms，预期 %dms", tt.protocol, got, tt.wantMs)
			}
		})
	}
}

func TestPreflightWallCompactionAndDiagnostics(t *testing.T) {
	for _, tt := range []struct {
		name, source string
		compact      bool
		wantMs       int64
	}{
		{"网关压缩保留首次配置", TrafficSourceGateway, true, 740_000},
		{"账户检测沿用原预算", "manual_account_test", false, 270_000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := gatewayruntimecache.OpenAIAccountSecret{ID: "acc_1", VendorCode: "gpt"}
			service, _, _ := newTestService(t, func(s *Service) {
				s.RuntimeCache = whRuntimeCacheFor([]gatewayruntimecache.OpenAIAccountSecret{account})
				s.Candidates = whSuccessfulCandidates(account)
				s.Codex = &fakeCodex{compactionExpected: tt.compact}
				s.ClientStrategy = &fakeClientStrategy{strategy: ClientStrategyContext{CodexTurnPresent: tt.compact}}
			})
			req, _, writer := whAuthorizedChatRequest()
			options := &PreflightOptions{
				TrafficSource: tt.source,
				SettingsOverride: &gatewayruntimecache.GatewaySettings{
					TextNonStreamFirstResponseTimeoutSeconds: 620,
				},
			}
			result, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
				Req: req, Res: writer, AuditCapture: &fakeAuditCapture{}, Options: options,
				StartedAt: 1, TraceID: "wall", Endpoint: "POST /v1/chat/completions",
			})
			if err != nil || result.DispatchContext == nil {
				t.Fatalf("预检未返回派发上下文，err=%v", err)
			}
			wall := result.DispatchContext.GatewayRequestWallBudget
			if wall.Unbounded != tt.compact || wall.RestoreLimit().DeadlineAtMs != 1+tt.wantMs {
				t.Fatalf("观察标记或原始截止不符，预算 %+v", wall)
			}
		})
	}
}

func TestNonStreamWallSharedAcrossFallback(t *testing.T) {
	const start = int64(1_700_000_000_000)
	account := gatewayruntimecache.OpenAIAccountSecret{ID: "acc_fb", VendorCode: "gpt"}
	cache := whRuntimeCacheFor([]gatewayruntimecache.OpenAIAccountSecret{account})
	row := cache.runtimeByKey["sk-good"]
	row.Settings.TextNonStreamFirstResponseTimeoutSeconds = 600
	cache.runtimeByKey["sk-good"] = row
	candidates := whSuccessfulCandidates(account)
	candidates.filterResult.Outcome = CandidateOutcomeFallback
	service, _, _ := newTestService(t, func(s *Service) {
		s.RuntimeCache, s.Candidates = cache, candidates
	})
	req, _, writer := whAuthorizedChatRequest()
	audit := &fakeAuditCapture{}
	first, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
		Req: req, Res: writer, AuditCapture: audit, Options: &PreflightOptions{},
		StartedAt: start, TraceID: "fallback", Endpoint: "POST /v1/chat/completions",
	})
	if err != nil || first.RouteAction == nil {
		t.Fatalf("首轮未生成回退动作，err=%v", err)
	}
	action := first.RouteAction
	wall, plan := action.GatewayRequestWallBudget, action.RoutePlanSnapshot
	if wall.BudgetMs != 720_000 || plan.RequestPrecommitDeadlineAtMs != start+720_000 {
		t.Fatalf("首轮预算未传给回退动作，wall=%+v plan=%+v", wall, plan)
	}
	plan.OrderedAllowedTargets = []string{"group_1", "g2"}
	candidates.filterResult.Outcome = CandidateOutcomeAccounts
	candidates.fallbackFound = true
	candidates.fallbackCandidate = &GroupFallbackCandidate{GroupID: "g2", Accounts: []gatewayruntimecache.OpenAIAccountSecret{account}}
	options := plainPreflightOptions()
	options.GatewayRequestWallBudget = wall
	options.SettingsOverride = &gatewayruntimecache.GatewaySettings{TextNonStreamFirstResponseTimeoutSeconds: 900}
	fallback, err := service.PrepareAPIKeyGroupFallbackDispatchContext(context.Background(), APIKeyGroupFallbackDispatchInput{
		Req: req, Res: writer, AuditCapture: audit, Options: options, StartedAt: start, TraceID: "fallback",
		Endpoint: "POST /v1/chat/completions", APIKeyRecord: action.APIKeyRecord, RoutePlanSnapshot: plan,
		SystemAccountID: "sys_1", APIKeyID: "key_1", GroupID: "group_1", RequestLane: action.RequestLane,
	})
	dispatch := fallback.Context.DispatchContext
	if err != nil || dispatch == nil || dispatch.GatewayRequestWallBudget != wall ||
		dispatch.RoutePlanSnapshot.RequestPrecommitDeadlineAtMs != start+720_000 {
		t.Fatalf("回退不能重置首轮预算或截止，err=%v", err)
	}
	now := start + 600_000
	remaining, err := wall.PrecommitRemainingMs(gatewayrouting.PrecommitBudgetInput{NowMs: &now})
	if err != nil || remaining != 118_000 {
		t.Fatalf("首轮等待 600 秒后可用 %dms，预期 118000ms，err=%v", remaining, err)
	}
	for _, elapsed := range []int64{687_999, 688_000} {
		now = start + elapsed
		stop, err := wall.HandoffRequired(gatewayrouting.GatewayRequestWallBudgetDecision{
			NowMs: &now, MinimumMeaningfulAttemptMs: int64Ptr(30_000),
		})
		if err != nil || stop != (elapsed == 688_000) {
			t.Fatalf("已用 %dms 的启动门槛判断不符，stop=%v err=%v", elapsed, stop, err)
		}
	}
}
