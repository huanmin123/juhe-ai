package gatewaypreauth

// 可靠性批次2测试：
//  3. chat 覆盖候选（provided 且无 Identity）跳过 Key 策略面的 normal 路由
//     判定，不再按 Key 绑定面 400；外部 /v1（无注入候选）语义不变。
//
// 原缺陷5（provided 候选按注入作用域可恢复等待）已随 chat 调度覆盖退役删除
// （待办 T231）：生产组合根从不注入等待作用域，provided 路径保持短路语义。

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// batch2CountingRouteResolver 统计调用的 normal 路由 fake。
type batch2CountingRouteResolver struct {
	normal NormalRouteResult
	calls  int32
}

func (f *batch2CountingRouteResolver) ResolveNormalGatewayModelRoute(context.Context, NormalRouteInput) (NormalRouteResult, error) {
	atomic.AddInt32(&f.calls, 1)
	return f.normal, nil
}

// TestPreflightSkipsNormalRouteForChatProvidedCandidatesBatch2 覆盖缺陷3：
// chat 调度覆盖注入候选（CandidateAccounts 非 nil、无 Identity）时跳过 normal
// 路由判定；同一配置去掉注入候选则恢复既有 404 失败路径（对照组）。
func TestPreflightSkipsNormalRouteForChatProvidedCandidatesBatch2(t *testing.T) {
	run := func(withProvided bool) (*batch2CountingRouteResolver, *fakeResponseSink) {
		resolver := &batch2CountingRouteResolver{normal: NormalRouteResult{
			Outcome: NormalRouteOutcomeFailed, StatusCode: 404, Type: "invalid_request_error",
			Code: "model_not_routable_for_api_key", Message: "当前 API Key 无法路由该模型",
			RequestedModel: "gpt-x",
		}}
		service, _, sink := newTestService(t, func(s *Service) {
			s.RouteResolver = resolver
			s.RuntimeCache = &fakeRuntimeCache{
				runtimeByKey: map[string]gatewayruntimecache.GatewayRuntime{"sk-good": validRuntime()},
				groupAccess:  &gatewayruntimecache.GroupUsageAccessMetadata{},
			}
			s.Candidates = &fakeCandidates{filterResult: CandidateFilterResult{Outcome: CandidateOutcomeCompleted}}
		})
		audit := &fakeAuditCapture{}
		req, _, writer := newTestRequest("POST", "/v1/chat/completions")
		req.HTTP.Header.Set("Authorization", "Bearer sk-good")
		bodyReq := bodyRequestForBody(map[string]any{"model": "gpt-x"})
		req.Body = &bodyReq
		options := &PreflightOptions{}
		if withProvided {
			// chat 覆盖注入形态：不设 Identity，仅注入绑定作用域收敛的候选。
			options.CandidateAccounts = []gatewayruntimecache.OpenAIAccountSecret{{ID: "acc-bound", VendorCode: "openai"}}
		}
		result, err := service.PrepareOpenAIGatewayDispatchContext(context.Background(), PreflightInput{
			Req: req, Res: writer, AuditCapture: audit, Options: options,
			StartedAt: 1, TraceID: "trace", ClientIP: "203.0.113.9",
			Endpoint: "POST /v1/chat/completions", RequestSnapshot: UsageRequestSnapshot{},
		})
		if err != nil {
			t.Fatalf("PrepareOpenAIGatewayDispatchContext err = %v", err)
		}
		if result.DispatchContext != nil {
			t.Fatalf("fakeCandidates Completed 语义下不应产出 DispatchContext")
		}
		return resolver, sink
	}

	t.Run("注入候选跳过 normal 路由判定", func(t *testing.T) {
		resolver, sink := run(true)
		if atomic.LoadInt32(&resolver.calls) != 0 {
			t.Fatalf("chat 覆盖候选注入时不应调用 normal 路由判定: %d", resolver.calls)
		}
		if failure, ok := sink.lastFailure(); ok {
			t.Fatalf("不应发送失败响应: %+v", failure)
		}
	})
	t.Run("无注入候选保持既有判定", func(t *testing.T) {
		resolver, sink := run(false)
		if atomic.LoadInt32(&resolver.calls) != 1 {
			t.Fatalf("外部请求应调用 normal 路由判定: %d", resolver.calls)
		}
		failure, ok := sink.lastFailure()
		if !ok || failure.StatusCode != 404 {
			t.Fatalf("应保留 404 normal 路由失败: %+v ok=%v", failure, ok)
		}
	})
}

// TestRecoverableLoaderProvidedScopeBatch2 覆盖 recoverableLoader 的 provided
// 分支：provided（API Key 分组回退注入）保持短路；非 provided 保持按窗口组
// 等待。（原「provided + 作用域注入 → 接入等待」臂随 T231 退役删除。）
func TestRecoverableLoaderProvidedScopeBatch2(t *testing.T) {
	service := &Service{}
	options := &PreflightOptions{CandidateAccounts: []gatewayruntimecache.OpenAIAccountSecret{{ID: "acc-1"}}}
	provided := recoverableLoader(t.Context(), service, options, nil, validRuntimeRow(), recoveryInput{groupID: "group_1"})
	if provided != nil {
		t.Fatalf("provided 应保持短路: %v", provided != nil)
	}
	external := recoverableLoader(t.Context(), service, &PreflightOptions{}, nil, validRuntimeRow(), recoveryInput{groupID: "group_1"})
	if external == nil {
		t.Fatalf("外部请求应保持按窗口组等待")
	}
}
