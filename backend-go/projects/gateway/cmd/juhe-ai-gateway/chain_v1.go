package main

// G20 phase-2 flip deliverable: the top-level /v1 HTTP orchestrator (Node
// handleOpenAIGatewayRequest, backend/src/modules/gateway/routes.ts second
// half). The stage order, error exits and SSE semantics mirror the Node call
// sequence:
//
//	preauth (runtime resolution + guards) -> body pipeline ->
//	request.accepted log -> request snapshot -> audit capture ->
//	preflight (route-action fallback loop) -> engine dispatch loop
//	(with the api-key group fallback switch) ->
//	response handling (stream pipe / non-stream) -> finalization.
//
// The preauth + body stages run first because the archived Node mounts them
// as server-level middlewares ahead of openAIGatewayRouter (server.ts
// 488-500); the accepted log (routes.ts:287), the usage request snapshot
// (:296) and the audit capture (:297) therefore observe the parsed body.
//
// The deep per-branch server-retry loops of the Node source (speed-first
// cutover, codex encrypted-content recovery, account-lock lease carry) run
// inside the frozen Go engine / response slices; this file sequences them,
// walks the Node resolveRouteAction / switchToFallbackGroup fallback loops
// and renders the Node error exits.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycallertier"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycodex"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaygemini"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/realtimetoken"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/securitypolicies"
)

// gatewayTrafficSource mirrors normalizeOpenAIGatewayTrafficSource(undefined).
const gatewayTrafficSource = "gateway"

// gatewayChain is the assembled /v1 chain.
type gatewayChain struct {
	preauth       *gatewaypreauth.Service
	engine        *gatewaydispatch.Engine
	modelDemand   *chainModelDemand
	observability gatewaypreauth.Observability
	clock         gatewaypreauth.Clock
	bodyPipeline  *gatewaybody.Middleware
	// callerTier 是调用方分级影子观测的记录器（调用方分级调度设计 §8 M1）：
	// 分母在认证成功点计入（本文件），模型过滤失败信号经 preauth CallerTier
	// 口透传，非法 JSON 信号经 bodyPipeline 组合适配透传。影子运行，零资源
	// 效果；nil 仅组合测试（信号与分母整体缺席）。
	callerTier        *gatewaycallertier.Recorder
	finalizationUsage gatewayusage.UsageRecorder
	// finalizationPricing / finalizationSyncPricingAllowed 是完成尝试记录
	// （chainFinalizationUsage）的同步定价面注入：catalog 与 usageService 共
	// 享同一实例，gate 与 ServiceConfig.SyncPricingAllowed 同源
	// （chain_compose.go 的 chainSyncPricingAllowed）。
	finalizationPricing            gatewayusage.PricingCatalog
	finalizationSyncPricingAllowed bool
	// finalizationEnqueueFailures 是完成/失败尝试用量记录入队失败的进程级
	// 计数本体（每请求构造的 chainFinalizationUsage.enqueueFailures 指向它）：
	// 计数器放链根结构体上，采样（前 10 条逐条、之后每 100 条一条）跨请求
	// 累计，不随每请求构造的 chainFinalizationUsage 归零。
	finalizationEnqueueFailures int64
	auditSettings               gatewayusage.AuditLogSettingsSource
	auditDispatcher             gatewayusage.AuditDispatcher
	usageModelResolver          gatewayusage.UsageModelResolver
	// responseAccountEffects 是 W4-B（BUG-0175 D-132）的响应层账户副作用
	// 面（配置策略避让 / 桶避让写侧）；nil 保持 finalization 的缺席守卫。
	responseAccountEffects gatewayresponse.AccountFailureEffects
	// streamFailureAvoidance 是流式换号的来源级避让入口（BUG-0298）：与 engine
	// 失败派发器同一 chainFailureDispatcher 实例，换号被接受时经它解除失败账户
	// 的会话亲和并记录来源级短 TTL 避让（含后台探活）。nil = 未装配，换号仍
	// 执行、仅不记录（组合测试降级语义）。
	streamFailureAvoidance *chainFailureDispatcher
	// mediaJobs 是 M2 媒体任务面运行时（媒体设计 §4.2/§7/§8：media_jobs
	// 仓储 + 账户亲和水合 + 上游直连传输面）。nil 仅组合测试——任务面端点
	// 显式 503 降级，创建链受理后落库失败同样显式报错。
	mediaJobs *mediaJobsRuntime
	// realtimeTokens 是 M5b realtime ephemeral token 面（Realtime 设计
	// §2/§4）：POST /v1/realtime/client_secrets 签发端点与 GET /v1/realtime
	// WS 升级面（?token= 认证）的运行时。nil（runtimeStateDriver!=='redis'
	// 或组合测试）时两端点显式 503 降级。
	realtimeTokens *realtimetoken.Service
	// cache 是网关运行时缓存句柄（M5b2 realtime 面：按 api_key_id 的运行时
	// 读、realtime 目录行解析与候选账户回退加载直接消费；此前各面经
	// preauth/engine 适配层访问，链结构体不持有）。
	cache *gatewayruntimecache.Service
	// accountSelector 是业务库账户选择器（声明可见性判定与 /v1/models 并集、
	// 普通路由终态同源）。realtime 模型门禁按可见 audio 域账户支持项
	// （exact/prefix）判定；nil（组合测试降级）时 realtime 面显式 503，
	// 不静默放行。
	accountSelector *chainAccountsSelector
	// realtimeConnections 是 M5b2 realtime 每 API Key 并发 WS 连接计数器
	//（Realtime 设计 §3：realtimeMaxConnectionsPerApiKey，进程内原子）。
	realtimeConnections *chainRealtimeConnectionLimiter
	// speed-first（D-114，routes.ts:542-546）的 per-request 状态在
	// v1DispatchLoop 上；组合级字段到此为止。
	// securityPolicyProtection 是 API Key 安全策略防护次数的 Redis 增量计数
	// 面（写后缓存设计 §4.3.1）：终态消费点（FinalizationDeps 构造点）经
	// recordSecurityPolicyProtectionOnce 以 fire-and-forget INCRBY 累加
	// TotalHits 原始命中总数，gateway 进程内刷写任务周期 GETDEL 合并进
	// security_policies.protection_count 列；与刷写任务共用组合根同一 Redis
	// 客户端与 namespace（键空间单一来源）。nil（组合测试 / 未装配 Redis）时
	// 整体无操作，请求行为不变。
	securityPolicyProtection *securitypolicies.ProtectionCountStore
}

// ServeHTTP implements http.Handler over the /v1 prefix.
func (c *gatewayChain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.handleOpenAIGatewayRequest(w, r)
}

// writeChainNotFound mirrors the Node 404 JSON contract.
func writeChainNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"message":"资源不存在"}`))
}

// handleOpenAIGatewayRequest mirrors handleOpenAIGatewayRequest (routes.ts)
// preceded by the server.ts gateway middleware chain it replaces
// (rejectUnrecognizedGatewayProtocolRequest -> preauth -> body pipeline).
func (c *gatewayChain) handleOpenAIGatewayRequest(w http.ResponseWriter, r *http.Request) {
	// Protocol gate. Non-protocol /v1 paths keep the Node 404 JSON contract.
	// E2E-FINDING #6：门面是三协议并集（Node isGatewayProtocolRequest），
	// anthropic / gemini native 面放行进同一条分发链。
	req := gatewaypreauth.NewGatewayRequest(r)
	req.HTTP = r
	if !gatewayIsProtocolRequest(req) {
		writeChainNotFound(w)
		return
	}
	// 协议门只按路径族放行；向量/重排的方法与子路径在此收口（非 POST 及
	// 未登记的 /embeddings/* 子路径按协议门同款 404 拒绝），避免进入鉴权/
	// 候选/通用派发链。
	if !chainProtocolRequestMethodPathAllowed(req) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"资源不存在"}`))
		return
	}
	ctx := r.Context()
	// SwitchTarget（切号冻结目标）请求级载体：派发链内第一个完成上游请求构造
	// 的账户在此冻结有效上游目标，此后跨账户切换 / 分组回退 / 重派窗口一律
	// 按冻结目标后置过滤（切号时有效上游目标设计 §3.1/§4）。初始 preflight
	// 无冻结目标，过滤惰性。
	ctx = gatewaydispatch.WithSwitchTargetCapture(ctx, &gatewaydispatch.SwitchTargetCapture{})
	// 请求级提前耗尽（L1）请求内计数器（请求级提前耗尽与负面缓存设计 §4）：
	// 与 SwitchTarget 载体同点安装，随请求 ctx 传播到失败派发器；纯循环内
	// 内存计数，请求结束即销毁。
	ctx = withRequestFastExhaustState(ctx)
	startedAt := c.preauth.NowMs()
	res := gatewaypreauth.NewTrackingWriter(w)
	req.ClientIP = requestClientIP(req)
	// W1a 链级 traceID 与 kernel 对齐：kernel RequestContextMiddleware 已为
	// 每请求解析 TraceID（Traceparent/X-Trace-Id/X-Correlation-Id 头优先，
	// 否则 UUID）并回写响应头 X-Trace-Id，这里改用同一来源，使
	// request.accepted/preflight 日志、审计 capture、usage 与客户端拿到的
	// X-Trace-Id 同源可查。kernel.Context 兜底恒非空；CreateTraceID 回落
	// 保留以防 kernel.Context 未来行为变化。
	requestStageCtx := kernel.Context(r)
	traceID := requestStageCtx.TraceID
	if traceID == "" {
		traceID = c.observability.CreateTraceID()
	}
	// 阶段/尝试累积器接线：kernel RequestContext 挂在本请求上下文上，经
	// 进程级 traceId 槽按 requestId 回写（gatewaypreauth.Observability.LogRequestStage
	// 签名无 ctx/req）；注销与注册在同一
	// 请求生命周期内成对，timing_summary 在链返回后的 kernel finish 点
	// 读取快照。
	req.Observer = &chainRequestObserver{request: requestStageCtx}
	chainRegisterRequestStageRecorder(traceID, requestStageCtx)
	defer chainUnregisterRequestStageRecorder(traceID, requestStageCtx)
	observationReq := gatewaypreauth.RequestForObservation(req)
	endpoint := gatewaypreauth.RequestEndpoint(observationReq)
	requestLane := gatewaypreauth.ResolveOpenAIGatewayRequestLane(req)

	// M5b2 realtime WS 升级面（Realtime 设计 §3）：GET /v1/realtime 短路进
	// 专用 WS handler（HTTP 101 hijack），不进 body 管道 / preflight / 派发
	// 链——?token= 浏览器形态没有 Bearer，不能先过 PreResolveGatewayRuntime
	// 的强制 Bearer 认证（认证在 handler 内完成：Bearer 或 ephemeral）。
	// 非 GET 的 /v1/realtime 形态同样在此收敛 404（协议门已放行该精确路径，
	// 不放落派发链）。
	if chainIsRealtimePath(req) {
		c.serveRealtimeUpgrade(ctx, req, res, traceID, endpoint)
		return
	}

	// ---- pre-auth stage (request/preauth.ts middleware order) ----
	// DispatchStaticResolution：/v1 派发链请求静态身份快照（策略路由分组会话
	// 亲和设计 §4 三阶段第 1 步）——中间件不消费 RR/weighted 状态，preflight
	// 在身份解析后经 SelectGatewayRuntimeForDispatchAsync 完成第 3 步。
	if err := c.preauth.PreResolveGatewayRuntimeWithOptions(ctx, res, req, gatewaypreauth.ResolveGatewayRuntimeOptions{
		CloseConnectionOnAuthFailure:      true,
		InspectClientIPPolicyAfterRuntime: boolPtr(false),
		DispatchStaticResolution:          true,
	}, func() {}); err != nil {
		c.handleOrchestratorError(err, req, res, startedAt, endpoint)
		return
	}
	if res.HeadersSent() || writableEndedOf(res) {
		return
	}
	// D-119（BUG-0175）recorder hunk：把 runtime 快照挂进请求上下文——
	// chainBodyRejectionRecorder 在 body 拒绝面读取身份（Node 的
	// req.gatewayRuntime 同源；gatewaybody 无法引用 gatewaypreauth 类型）。
	if req.Runtime != nil {
		r = r.WithContext(context.WithValue(r.Context(), chainGatewayRuntimeKey{}, req.Runtime))
		req.HTTP = r
		// 调用方分级影子观测请求分母（调用方分级调度设计 §3/§8 M1）：上方
		// preauth 认证阶段返回且未被提前写响应收尾——req.Runtime 恰在认证
		// （含 IP 策略 / 用户限额 / 图片车道守卫）全部通过后于 preauth.go
		// 首次赋值，认证失败路径已在上方 return，到不了这里；每请求因此恰计
		// 一次分母。best-effort 影子计数，忽略 Recorder 内部错误（分级是辅助
		// 调度不是事实门槛，设计 §6.2）。
		if c.callerTier != nil && req.Runtime.APIKey != nil {
			c.callerTier.RecordRequest(ctx, req.Runtime.APIKey.ID)
		}
	}

	// ---- body pipeline (rejectGatewayRawBodyByContentLength ->
	//      parseGatewayRawBody -> capture) ----
	if c.bodyPipeline != nil {
		if c.bodyPipeline.RejectByContentLength(w, r) {
			return
		}
		rawBody, parserErr := c.bodyPipeline.ReadRawBody(w, r)
		if parserErr != nil {
			// HandleParserRejection 对非 nil parserErr 恒写完响应并返回 true
			// （gatewaybody.Middleware 唯一 false 出口是 perr == nil），
			// 因此这里不需要回落到 orchestrator 错误路径。
			_ = c.bodyPipeline.HandleParserRejection(w, r, parserErr)
			return
		}
		bodyReq, captureErr := c.bodyPipeline.Capture(w, r, rawBody)
		if captureErr != nil {
			c.handleOrchestratorError(fmt.Errorf("网关请求体解析失败: %w", captureErr), req, res, startedAt, endpoint)
			return
		}
		if bodyReq == nil {
			// A body rejection (too large / in-flight / lane) already wrote
			// the response (Node next(false) chain exit).
			return
		}
		req.Body = bodyReq
		// 请求终态释放 in-flight 预算（Node releaseGatewayRequestBodyInFlightBytes
		// 挂 res 'finish'/'close'；Go 的等价终态是 handler 返回）：正常返回、
		// 提前 return 与 panic 展开（kernel recover 中间件兜底）都经过本 defer，
		// 通过 Capture 进入主链的请求不再泄漏预算。ReleaseInFlight 幂等
		// （InFlightLease.Release 自带 released 标志；已释放后 Lease 置 nil），
		// 413（chain_preflight rejectOversizedAutoDowngrade）等中途已释放的路径
		// 这里是 no-op，不会双重退还预算。
		defer bodyReq.ReleaseInFlight()
	}

	// ---- API Key 安全策略出站脱敏（安全策略设计 §2/§5，批B2）----
	// body 定型后的单点接入：多账户重试与协议桥接都从 sanitized body 派生
	// （UpstreamBodyCache / 读物化对象，§2），映射表请求级一次定型；RawBody
	// 保持客户端原文，紧随其后的 request.accepted 日志、usage 请求快照与审计
	// client_request 捕获看到的仍是原文契约。未绑定/内置默认/空规则集零开销
	// 返回，现有行为逐字节不变（验收 1）。
	if err := applySecurityPolicyIfNeeded(req, traceID); err != nil {
		c.handleOrchestratorError(err, req, res, startedAt, endpoint)
		return
	}

	// ---- request acceptance + audit capture (routes.ts:287 / :296 / :297) ----
	// Node runs these inside handleOpenAIGatewayRequest, i.e. after the
	// server-level preauth and body middlewares: the accepted log and the
	// capture creation see the parsed body (snapshot body state, capture
	// rawBody — capture.service.ts addClientRequestPayload reads req.rawBody
	// once the body middleware has attached it).
	model, _ := gatewaypreauth.RequestModel(observationReq)
	stream := gatewaypreauth.RequestStream(observationReq)
	c.observability.LogRequestStage("request.accepted", map[string]any{
		"requestId":     requestStageCtx.RequestID,
		"traceId":       traceID,
		"method":        req.MethodUpper(),
		"endpoint":      endpoint,
		"requestLane":   string(requestLane),
		"trafficSource": gatewayTrafficSource,
		"model":         model,
		"stream":        stream,
	}, "success", c.clock.Now())

	requestSnapshot := usageRequestSnapshotOf(observationReq, traceID)
	// HTTP 完成观测 subject：链入口 defer 处 complete 一次；audit capture
	// （http_completed_at / http_duration_ms 的 flush 等待源）与 sink 失败
	// usage（CompletedAtMs）从同一 subject 读取完成时刻。经请求上下文传递
	// 给 sink 侧 Observe（对齐上方 D-119 runtime 快照的传递模式）。
	httpCompletion := newGatewayHTTPCompletion()
	if req.HTTP != nil {
		r = req.HTTP.WithContext(context.WithValue(req.HTTP.Context(), chainHTTPCompletionKey, httpCompletion))
		req.HTTP = r
	}
	auditCapture := c.newAuditCapture(observationReq, traceID, startedAt, httpCompletion)
	// Node finally (routes.ts:2645): an un-finalized capture is canceled at
	// request end so its active-capture slot is recycled. Idempotent; the
	// failure paths below may cancel earlier.
	defer gatewaypreauth.CancelAuditCapture(auditCapture)
	// 完成信号在本 defer 注册（LIFO：先于上方 cancel defer 执行）——审计
	// flush 与 sink 失败记录先拿到真实完成时刻，再回收 capture 活跃槽。
	// complete 幂等，对 Finalize/Cancel 已收尾的路径无副作用；startedAt 取
	// c.preauth.NowMs()（UnixMilli），此处直接取 wall clock 同域绝对毫秒。
	defer httpCompletion.complete(time.Now().UnixMilli())

	// M2 视频任务面（媒体设计 §4.2/§7；M3f 起含长音频 /v1/audio/jobs* 族）：
	// GET/DELETE /v1/video/generations* 与 /v1/audio/jobs* 是受理后操作，不走派发循环
	// ——preauth 认证完成后短路到账户亲和直连（查表定位原账户原上游）。
	// 创建请求（POST /v1/video/generations 与 POST /v1/audio/jobs）继续走下方完整派发
	// 链（受理边界生效）。任务面是网关本地应答（零上游尝试），2026-10-16
	// 收窄后不再落审计。
	// M5b realtime ephemeral token 签发面（Realtime 设计 §2/§4）：POST
	// /v1/realtime/client_secrets 是无上游签发请求，不走派发循环——preauth
	// 认证（含用户请求限流消费）与 body 管道完成后短路到 token 服务，同样
	// 不再落审计。
	if chainIsRealtimeClientSecretsPath(req) {
		c.serveRealtimeClientSecrets(ctx, req, res)
		return
	}

	if chainIsMediaJobTaskPlaneRequest(req) {
		c.serveMediaJobTaskPlane(ctx, req, res, traceID)
		return
	}

	// M3f 长音频创建形态门（媒体设计 §4.2/契约 §10.2）：唯一输入形态是
	// input_url 公网音频 URL（上游只收 file_urls、网关零存储不暂存）——请求
	// 体不是 JSON 对象（multipart 文件输入）本地 400，不进派发链。不在此拦截
	// 会落入 preflight 模型门的 missing_model 503，把客户端输入形态错误误报成
	// 上游不可用（视频创建面无此门：报文本身必含 model，形态错误上游 400 透
	// 传短路承载）。该 400 属网关拦截面，不落审计。
	if chainIsAudioJobCreateRequest(req) && chainVideoRequestBodyOf(req) == nil {
		c.renderMediaVideoLocalError(res, req, http.StatusBadRequest,
			"长音频任务请求体必须是 JSON 对象（唯一输入形态 input_url 公网音频 URL，不支持 multipart 文件输入）", "invalid_request_body")
		return
	}

	// ---- preflight (request/preflight.ts) ----
	preflightOptions := c.preflightOptions(requestLane)
	preflight, err := c.preauth.PrepareOpenAIGatewayDispatchContext(ctx, gatewaypreauth.PreflightInput{
		Req:             req,
		Res:             res,
		AuditCapture:    auditCapture,
		Options:         preflightOptions,
		StartedAt:       startedAt,
		TraceID:         traceID,
		ClientIP:        req.ClientIP,
		Endpoint:        endpoint,
		RequestSnapshot: requestSnapshot,
		Signal:          ctx,
	})
	if err != nil {
		// Node routes.ts:509-517.
		gatewaypreauth.CancelAuditCapture(auditCapture)
		c.observability.LogRequestStage("preflight.failed", map[string]any{
			"requestId": requestStageCtx.RequestID,
			"traceId":   traceID, "error": err.Error(),
		}, "unexpected_failure", c.clock.Now())
		c.handleOrchestratorError(err, req, res, startedAt, endpoint)
		return
	}

	// ---- per-request coordination budgets (routes.ts:258/263) ----
	budgets, err := newRequestBudgets(traceID, startedAt, c.clock)
	if err != nil {
		c.handleOrchestratorError(err, req, res, startedAt, endpoint)
		return
	}
	// serverRetryBudget 与 budgets 先以自建实例装配（与 preflight 未装配
	// DispatchContext 的兜底同值）；loop.current 换代点（初始 resolveRouteAction
	// 产物 + dispatch 期间 switchToFallbackGroup）统一经
	// adoptDispatchContextBudgets 回收 preflight 构造/更新后的请求级实例——
	// codex 压缩请求在 preflight 内对 wall budget 调用 WithoutLimit()（Unbounded
	// 实例），RouteAction→fallback 与切组换代同样携带，统一收口避免各路径
	// 漏回收（对齐 Node routes.ts 主循环始终引用 currentPreflight 携带的
	// budget 实例）。
	serverRetryBudget := gatewaypreauth.NewServerRetryBudget(0, c.clock)

	// D-109（BUG-0175）客户端 IP 并发槽生命周期：Node
	// attachClientIpSlotRelease（routes.ts:2751-2756）把 release 以 once 语义
	// 挂到 res 的 finish/close；组切换时重新 attach（routes.ts:539/651/784）。
	// Go 的等价响应终态是 handler 返回——每个 DispatchContext 的 release 都
	// 收集进来，handler 退出时逐个调用（release 本身 once 幂等，槽不再泄漏
	// 到 180s TTL）。
	releases := &clientIPSlotReleaseList{}
	defer releases.ReleaseAll()

	loop := &v1DispatchLoop{
		c:                   c,
		req:                 req,
		res:                 res,
		auditCapture:        auditCapture,
		requestSnapshot:     requestSnapshot,
		budgets:             budgets,
		serverRetryBudget:   serverRetryBudget,
		startedAt:           startedAt,
		endpoint:            endpoint,
		traceID:             traceID,
		releases:            releases,
		actionVisitedGroups: map[string]bool{},
		enteredGroups:       map[string]bool{},
		// T324：请求级代理记忆首轮初始化，跨 fallback/重入复用。
		failedProxyDispatchKeys: map[string]gatewaydispatch.ProxyDispatchFailure{},
	}
	context, err := loop.resolveRouteAction(ctx, preflight)
	if err == nil && context != nil {
		loop.current = context
		loop.seedPreflightTargetOutcomes()
	}
	if err != nil {
		// Node runs resolveRouteAction outside the preflight try (routes.ts:
		// 518-520); a fallback preparation error propagates to the express
		// error middleware.
		c.handleOrchestratorError(err, req, res, startedAt, endpoint)
		return
	}
	if context == nil {
		// Node routes.ts:521-529: undefined after the route-action fallback
		// loop, or a preflight step completed the request.
		gatewaypreauth.CancelAuditCapture(auditCapture)
		c.observability.LogRequestStage("preflight.rejected", map[string]any{
			"requestId": requestStageCtx.RequestID,
			"traceId":   traceID, "failureReason": "preflight_rejected",
		}, "expected_failure", c.clock.Now())
		return
	}
	releases.Add(context.ReleaseClientIPConcurrency)
	// 换代点统一回收（初始 preflight 直接产出与 RouteAction→fallback 产物都在
	// 这里进入主循环）：compaction 的 Unbounded wall budget 等请求级实例随
	// context 生效，coordination 构造据此携带 TimeoutsDisabled / TotalTimeLane。
	loop.adoptDispatchContextBudgets(context)
	// 压缩等待保活判定预计算（调度内核通用化设计 5.6）：三重画像条件在初始
	// DispatchContext 上一次判定写入 loop.compactWaitKeepalive，下方预算等待
	// 心跳排除与 run 循环内的压缩保活挂载只消费该布尔。
	loop.compactWaitKeepalive = compactWaitKeepaliveOf(req, context)
	// D-120（BUG-0175）SSE 等待心跳装配（preflight.ts:855-860）：等待预算在
	// BeginNoAvailableWait/PauseNoAvailableWait 边沿起停心跳，长等待期间向
	// 下游写 SSE 保活块，防止空闲超时断连。非 SSE 下游协议心跳为 nil
	//（SetWaitObserver(nil) 清除，与 Node setWaitObserver(undefined) 一致）。
	// observer 必须挂在 adopt 后的最终实例上：初始 preflight 恒构造新
	// ServerRetryBudget（编排入口 options 不带预算），adopt 必然替换自建实例，
	// 挂载点在 adopt 之后才不会落在被丢弃的实例上（切组换代经 options 同源
	// 复用实例，observer 随之保持有效）。提交状态跨心跳与响应处理共享：
	// 心跳标记 transport committed 后，上游若返回非流式响应，由
	// finalizeNonStreamResponseAfterSseHeartbeat 收尾。
	loop.waitCommitState = &gatewayresponse.DownstreamCommitState{}
	loop.waitHeartbeat = gatewayresponse.CreateGatewaySseWaitHeartbeat(gatewayresponse.HeartbeatDeps{
		Res:                res,
		DownstreamProtocol: context.ClientStrategy.DownstreamProtocol,
		DownstreamCommit:   loop.waitCommitState,
		Signal:             ctx,
	})
	if loop.waitHeartbeat != nil && !loop.compactWaitKeepalive {
		// 预算等待心跳只在非压缩保活场景挂载（复审竞态修复）：压缩场景的
		// compact 保活心跳覆盖整个 fetch 窗口（含等待期，保活块语义更精确），
		// 是预算心跳等待期职责的超集；两个心跳 goroutine 并发写同一
		// TrackingWriter / DownstreamCommitState 在 Go 下是真实 data race
		//（Node 靠单线程事件循环天然串行），收敛为单实例。
		loop.serverRetryBudget.SetWaitObserver(&gatewaypreauth.ServerRetryBudgetWaitObserver{
			OnWaitStarted: loop.waitHeartbeat.Start,
			OnWaitPaused:  loop.waitHeartbeat.Stop,
		})
	}
	defer loop.stopWaitHeartbeat()
	c.observability.LogRequestStage("preflight.completed", map[string]any{
		"requestId":             requestStageCtx.RequestID,
		"traceId":               traceID,
		"groupId":               context.UsageContext.GroupID,
		"apiKeyId":              context.UsageContext.APIKeyID,
		"candidateAccountCount": len(context.Accounts),
		"routeStrategyId":       routeStrategyIDOf(context.APIKeyRecord),
	}, "success", c.clock.Now())

	loop.current = context
	loop.enteredGroups[context.UsageContext.GroupID] = true
	loop.run(ctx)
}

// recordUpstreamFetchHeadersStage 是 handleUpstreamResponse 的
// upstream.fetch_headers 阶段埋点（对齐 Node upstream-attempts.ts:138）：
// 每次拿到上游响应头入库一条带引擎真实 AttemptIndex / AuditAttemptIndex 的
// stage。同一 attempt 恰一条 stage：失败派发器已入库的尝试（gateway 流量
// 非 2xx 终态标记 UpstreamStageRecorded）在此不再重复发射；索引字段的入库
// 折算（max(attemptIndex+1, auditAttemptIndex)）由共享记录路径
// chainRecordRequestStageToKernel 承担。
func (c *gatewayChain) recordUpstreamFetchHeadersStage(req *gatewaypreauth.GatewayRequest, context *gatewaypreauth.DispatchContext, dispatched gatewaydispatch.UpstreamDispatchResult) {
	if dispatched.UpstreamStageRecorded {
		return
	}
	upstream := dispatched.Response
	if upstream == nil {
		return
	}
	c.observability.LogRequestStage("upstream.fetch_headers", map[string]any{
		"requestId":         req.ObservedRequestID(),
		"traceId":           context.UsageContext.TraceID,
		"accountId":         dispatched.Account.ID,
		"attemptIndex":      dispatched.AttemptIndex,
		"auditAttemptIndex": dispatched.AuditAttemptIndex,
		"statusCode":        upstream.Status(),
		"ok":                upstream.Status() >= http.StatusOK && upstream.Status() < http.StatusMultipleChoices,
	}, "success", time.UnixMilli(dispatched.AttemptStartedAt))
}

// applyDispatchedEffectiveUsageFacts 把引擎带出的「最终出站体生效档位 /
// 思考级别」回填到链面 usage 上下文。派发引擎只更新自己的值拷贝
// （upstreamdispatch.go 的 usageContext := args.UsageContext），成功终局
// 读的是链面副本；不回填会让 effective_service_tier /
// effective_reasoning_effort 恒等于客户端请求值（BUG-0343）。
// 无条件覆盖：空串代表出站体确实没有该字段，不得回落请求值。
func applyDispatchedEffectiveUsageFacts(context *gatewaypreauth.DispatchContext, dispatched gatewaydispatch.UpstreamDispatchResult) {
	if context == nil {
		return
	}
	context.UsageContext.EffectiveServiceTier = dispatched.EffectiveServiceTier
	context.UsageContext.EffectiveReasoningEffort = dispatched.EffectiveReasoningEffort
}

// HTTP 正文仍受前台许可约束。只将已确认的失租取消转成网关错误，
// 真实 EOF、超时、连接重置和下游取消均沿用原有归因。
type permitAwareResponseBody struct {
	io.ReadCloser
	client context.Context
	lost   <-chan struct{}
}

func (b *permitAwareResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, context.Canceled) && b.client.Err() == nil {
		select {
		case <-b.lost:
			return n, gatewaydispatch.ErrKeyModelPermitLost
		default:
		}
	}
	return n, err
}

// handleUpstreamResponse mirrors handleStreamUpstreamResponse /
// handleNonStreamUpstreamResponse + finalizeHandledUpstreamResponse. It
// returns the handling result so the dispatch loop can consume a
// RetryUpstream verdict (Node routes.ts:1899); the zero result means the
// request settled inside this method.
func (c *gatewayChain) handleUpstreamResponse(
	req *gatewaypreauth.GatewayRequest,
	res *gatewaypreauth.TrackingWriter,
	auditCapture gatewaypreauth.AuditCaptureContext,
	context *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	startedAt int64,
	settings gatewayruntimecache.GatewaySettings,
	budgets requestBudgets,
	commitState *gatewayresponse.DownstreamCommitState,
) (result gatewayresponse.UpstreamResponseHandlingResult) {
	ctx := req.HTTP.Context()
	var observation *gatewayresponse.StreamObservation
	coordinator := dispatched.FirstByteDeadlineCoordinator
	if coordinator != nil {
		// 覆盖早退、取消、读错及迟到 attach。已转交的预留不再归本轮释放。
		defer coordinator.Supersede()
	}
	// Only the verdict tells us whether this response is terminal. In
	// particular a parsed protocol error may still lead to a successful retry.
	defer func() {
		recordFinalGatewayResponse(req, res.StatusCode(), result, observation)
	}()
	if commitState == nil {
		commitState = &gatewayresponse.DownstreamCommitState{}
	}
	// BUG-0343：生效档位/思考级别回填必须先于任何早退分支（媒体 job、
	// 错误透传都在本函数内早退），否则对应 usage 记录仍记客户端请求值。
	applyDispatchedEffectiveUsageFacts(context, dispatched)
	upstream := dispatched.Response
	c.recordUpstreamFetchHeadersStage(req, context, dispatched)
	// M2 视频创建响应（媒体设计 §4.2/§8.2；M3f 起含长音频任务创建响应）：
	// 2xx + job id = 受理凭据确立，落 media_jobs 后返回统一 job 对象；不进
	// 通用流式/非流式管道（chat 语义的响应处理对 job 对象无意义）。网关流量
	// 的非 2xx 创建失败中，参数类 400/413/422 经失败派发器短路为
	// ReturnResponse（媒体设计 §7：确定性参数错误不换账户）到达错误透传分支
	// ——同样不进通用管道（chat 错误检查/改写会把上游参数错误吞成 502）；
	// 其余失败在引擎 attempt 语义内换候选（受理前可切换），不会到达本拦截。
	if upstream != nil && upstream.OK() && chainIsMediaJobCreateRequest(req) {
		return c.handleMediaJobCreateUpstreamResponse(ctx, req, res, auditCapture, context, dispatched, upstream)
	}
	if upstream != nil && chainIsMediaJobCreateRequest(req) && chainVideoCreateDeterministicParamStatus(upstream.Status()) {
		return c.handleVideoCreateUpstreamErrorPassthrough(res, req, auditCapture, upstream)
	}
	// BUG-0326 音频同步业务拒绝透传（问题档案修复设计）：失败派发器对音频同
	// 步 lane 的确定性业务拒绝 4xx（401/403/407/408/429 保留集外）短路为
	// ReturnResponse 后，在此错误透传分支渲染真实状态码与上游错误体——不进
	// chat 语义的 JSON 检查管道（响应检查改写会把上游业务拒绝吞成 502
	// response_inspection_failed，与上方视频创建参数短路同款裁决）。到达本
	// 拦截的非 2xx 只能是失败派发器 ReturnResponse 透传（诊断/非网关流量同
	// 臂受益：诊断必须观察上游真实终态）；401/403/407/408/429 与 5xx/网络
	// 错误维持既有派发/重试语义，不会以业务拒绝状态进入本拦截。
	if upstream != nil && chainMediaSyncAudioRejectionShortCircuit(string(context.RequestLane), upstream.Status()) {
		return c.handleAudioSyncUpstreamErrorPassthrough(res, req, upstream)
	}
	streamRequest := gatewaypreauth.IsOpenAIStreamRequest(req)
	// Node routes.ts:1550-1553: shouldHandleAsStream = upstreamResponse.ok &&
	// shouldHandle... . A complete non-2xx is already the terminal upstream
	// response; never interpret a missing/misleading SSE content type as a
	// stream and replace the provider error body (429/503 with an
	// text/event-stream content type) with a gateway event.
	handleAsStream := shouldHandleOpenAIUpstreamResponseAsStreamWithStatus(
		upstream.Status(), upstream.ContentType(), streamRequest)
	// D-97（BUG-0175）+ P2：上游响应模型归因。观察器已在 dispatch attempt 内、
	// 桥转换之前挂到原始上游流（engine.ObserveUpstreamResponseModel 钩子，
	// Node upstream-attempts.ts:180-210 观察先于 transform），归因的是上游
	// 原生模型（modelVersion / 上游 model），不是转换后的客户端形态。这里把
	// slot 的发布接入响应快照：发布发生在原始上游流 EOF / 提前关闭时——先于
	// 下游消费完成，finalization 读取字段时值已就位，与 Node getter 的惰性
	// 求值时序一致。
	responseSnapshot := &gatewayresponse.GatewayUpstreamResponse{
		Status: upstream.Status(),
		Header: upstream.Header,
	}
	dispatched.UpstreamResponseModelSlot.Bind(func(model string) {
		responseSnapshot.UpstreamResponseModel = model
	})
	body := upstream.Body
	if dispatched.KeyModelAttempt != nil && upstream.OK() && body != nil {
		body = &permitAwareResponseBody{ReadCloser: body, client: ctx, lost: dispatched.KeyModelAttempt.PermitLost()}
	}
	responseSnapshot.Body = gatewayresponse.NewReaderUpstreamBody(ctx, body)
	// 响应层超时锚点对齐 Node routes.ts:1574/:1604 的 attemptStartedAt
	// （从 dispatch 结果解构）：首字/语义结果/生命周期预算按每个 attempt 的
	// 开始时刻独立计量，不共享请求级起点——否则第一个账户耗掉的时间直接从
	// 后续账户的首字预算里扣除，换号重试的流一建立就预算耗尽秒败。
	// 首字统计口径同源 attempt 级。零值（engine 未带出）回退请求级 startedAt。
	// Prometheus 首字直方图例外（MarkFirstOutput 仍传请求级 startedAt）：
	// Node routes.ts:1507-1508 recordGatewayFirstOutputMetric 以请求入口
	// requestContext.startedAt 为锚，attempt 级只用于 :1509 markFirstByte。
	attemptStartedAt := dispatched.AttemptStartedAt
	if attemptStartedAt == 0 {
		attemptStartedAt = startedAt
	}
	// 2026-10-23 契约收口：提交后流式失败统一网络级断开。interrupt 把
	// Hijack+Close 真断开接进管道（InterruptNow 不再是 no-op），destroyed 使
	// 链面守卫（writableEndedOf / writePreCommitStreamFailureToClient /
	// SendGatewayErrorResponse）在断开后立即生效——见 chain_downstream_interrupt.go。
	interrupt, destroyed := newDownstreamInterrupt(res)
	input := &gatewayresponse.HandleUpstreamResponseInput{
		Req:              req,
		Downstream:       gatewayresponse.StreamDownstream{Res: res, Interrupt: interrupt, Destroyed: destroyed},
		Account:          gatewayresponse.OpenAIAccountView{Account: dispatched.Account},
		UpstreamResponse: responseSnapshot,
		UpstreamURL:      dispatched.UpstreamURL,
		// BUG-0289：带出本次 attempt 实际发送的请求体（引擎
		// UpstreamDispatchResult.RequestBody，attemptoutcomes.go:63/:201 由
		// c.loop.body 填充）。该 body 在 dispatchsingle.go:397 取自
		// BuildPreparedUpstreamRequestParts（模型映射宿主，accountpreparation.go
		// :455 Driver.BuildGatewayUpstreamRequestParts）之后的 :398-400——
		// RequestBodyOverride 的注入点在其后，override 体不会再次过模型映射，
		// 因此这里必须传"已映射"体：响应层恢复臂（加密上下文清理重放）以它
		// 构造重放体，传客户端 RawBody 会丢映射。
		RequestBody:                dispatched.RequestBody,
		AuditAttemptID:             dispatched.AuditAttemptID,
		AuditCapture:               responseAuditCaptureOf(auditCapture),
		Settings:                   settings,
		TimeoutProfile:             responseTimeoutProfileOf(dispatched, settings, string(context.RequestLane)),
		UsageContext:               context.UsageContext,
		StartedAtMs:                attemptStartedAt,
		Signal:                     ctx,
		SessionAffinityKey:         context.SessionAffinityKey,
		GroupAffinityKey:           context.GroupAffinityKey,
		ClientStrategy:             clientStrategyViewOf(context),
		ResponseInspectionPolicies: context.ResponseInspectionPolicies,
		// 受限重放窗口资格排除面（流式提交边界受限重放与异常终局处置设计 §3.1）：
		// 媒体域 / 桥接流 / chat_web_search 副作用子调用禁用窗口，文本主路径
		// 缺省启用。ParseError 隔离与异常终局判定不受本判定影响。
		PreCommitReplayWindowDisabled: preCommitReplayWindowDisabledOf(req, context),
		MarkFirstOutput:               firstOutputMetricMarkOf(dispatched.MarkFirstOutput, startedAt, req.MethodUpper()),
		// Gemini interactions 创建成功的提交前亲和写入回调（Node
		// finalization.ts:483/:1054）；非 create / 非 2xx / 非 gemini 时 nil。
		InteractionAffinityRemember: c.interactionAffinityRememberBeforeCommit(ctx, req, context, dispatched, auditCapture),
		DownstreamCommitState:       commitState,
		Deps: &gatewayresponse.FinalizationDeps{
			UsageRecords: &chainFinalizationUsage{
				recorder:           c.finalizationUsage,
				pricing:            c.finalizationPricing,
				syncPricingAllowed: c.finalizationSyncPricingAllowed,
				enqueueFailures:    &c.finalizationEnqueueFailures,
				// 请求模型、请求侧 endpoint family 与模型解析器按请求注入：
				// finalize 侧映射记账必须与派发链改写同源（requestedModel 供
				// 失败行使用，完成行自带 RequestedModel）。压缩期望取 preflight
				// 冻结的请求级值（用量记录压缩标记设计 §压缩请求识别）。安全
				// 策略事实取出站脱敏点定型的请求级状态（安全策略设计 §8：
				// applied 与命中无关，命中计数请求终态才完整，构造点即终态）。
				requestedModel:        requestModelHintOf(req),
				sourceEndpointFamily:  requestMappingSourceFamilyOf(req),
				compactionExpected:    context.UsageContext.CompactionExpected,
				securityPolicyApplied: req.SecurityPolicy != nil,
				piiHits:               securityPolicyHitsOf(req),
				models:                c.usageModelResolver,
			},
			Logger: gatewayResponseLogger{inner: slog.Default()},
			NowMs:  func() int64 { return c.preauth.NowMs() },
			// W4-B（BUG-0175）D-132 接线：响应检查的运行态副作用写侧
			//（avoid_account_ttl / avoid_upstream_bucket_ttl 跨请求落地）。
			AccountEffects: c.responseAccountEffects,
			// 流式 usage 估算兜底：文档 §3.2/§3.4 承诺「缺 usage 且已产生可见
			// 输出时按请求体估算」，但该 hook 此前从未在生产组合根装配，估算
			// 分支对生产流量恒空转（docs/待办与阻塞事项.md T9c）。请求事实取自
			// 客户端请求体，协议分派由 driver 适配器完成。
			UsageFallback: streamUsageFallbackHookOf(req),
		},
	}
	// 防护次数终态计数（写后缓存设计 §4.3.1）：FinalizationDeps 注入 usage
	// 的同一构造点即请求首个终态处理入口——TotalHits 已随脱敏点定型，此处
	// CAS 后 fire-and-forget INCRBY（每请求至多一次，重试/多 attempt 不重复；
	// 失败仅 debug 日志，不影响响应）。
	c.recordSecurityPolicyProtectionOnce(req, context.UsageContext.TraceID)
	if dispatched.ResponsePrecommitDeadlineAtMs != nil {
		input.ResponsePrecommitDeadlineAtMs = dispatched.ResponsePrecommitDeadlineAtMs
	}
	// 等头和正文都从本次真实出站计时。流式仅接管配置软截止，
	// 不把硬超时、已提交或不具备重放资格的流变成速度切号。
	deadline := dispatched.NormalRouteFirstByteDeadline
	streamDeadline := handleAsStream && deadline != nil && deadline.LimitingFactor == gatewayrouting.FirstByteLimitingFactorConfigured &&
		coordinator != nil && dispatched.OnFirstByteDeadline != nil && !input.PreCommitReplayWindowDisabled &&
		!commitState.SemanticCommitted && commitState.DownstreamBytesWritten == 0
	if handleAsStream && !streamDeadline && coordinator != nil {
		coordinator.Supersede()
	}
	if (!handleAsStream || streamDeadline) && deadline != nil && deadline.EffectiveDeadlineMs > 0 {
		deadlineMs := deadline.EffectiveDeadlineMs
		input.FirstByteDeadlineMs = &deadlineMs
		input.DeadlineStartedAtMs = &dispatched.AttemptStartedAt
		if dispatched.OnFirstByteDeadline != nil {
			// engine 决策回调是 dispatch 版签名（单返回值）；适配为响应面
			// 的包内签名（error 返回对齐 handler throw 决策错误）。
			onDeadline := dispatched.OnFirstByteDeadline
			input.OnFirstByteDeadline = func(in gatewayresponse.FirstByteDeadlineInput) (gatewayresponse.FirstByteDeadlineAction, error) {
				action, decisionErr := gatewayupstream.RunDeadlineHandler(onDeadline, gatewaydispatch.FirstByteDeadlineDecisionInput{
					ElapsedMs: in.ElapsedMs,
					TimeoutMs: in.TimeoutMs,
					Transport: in.Transport,
				})
				if streamDeadline && action == gatewaydispatch.FirstByteDeadlineActionAbort &&
					(ctx.Err() != nil || coordinator.ReservedTargetAccountID() == "") {
					coordinator.Supersede()
					return gatewayresponse.FirstByteDeadlineContinue, decisionErr
				}
				return gatewayresponse.FirstByteDeadlineAction(action), decisionErr
			}
		}
		if dispatched.FirstByteDeadlineCoordinator != nil {
			input.OnFirstByteDeadlineSuperseded = dispatched.FirstByteDeadlineCoordinator.Supersede
		}
	}
	var (
		handling gatewayresponse.UpstreamResponseHandlingResult
		err      error
	)
	// Gemini interactions DELETE 2xx 的提交前亲和移除（Node finalization.ts:905
	// deleteGeminiInteractionBeforeDownstreamCommit）：先于响应体处理执行；
	// 写失败以 AffinityUnavailableError 进入下方 503 分支（下游未提交）。
	if affinityErr := c.deleteInteractionAffinityBeforeCommit(ctx, req, context, dispatched, auditCapture); affinityErr != nil {
		// BUG-0329：本错误臂短路两个响应处理器——唯一会消费并关闭
		// responseSnapshot.Body（ReaderUpstreamBody → slotReleasingBody，持有
		// 全局并发槽）的管道不被调用，pump goroutine 阻塞在无缓冲 channel 的
		// 首个 chunk 发送上，slotReleasingBody 停在非 EOF 状态（槽只在 EOF /
		// Close 释放），JUHE_AI_CONCURRENCY_GLOBAL_MAX 槽永久泄漏。Close 幂等
		// （once 守卫）：取消 pump 并关闭底层体归还全局并发槽；503 渲染语义
		// 不变。BUG-0328 的引擎 transform 错误兜底只覆盖 attempt 循环内，成功
		// 返回链面后本臂没有可传导的 Close。
		responseSnapshot.Body.Close()
		err = affinityErr
	} else if handleAsStream {
		observation = &gatewayresponse.StreamObservation{
			RequestStartedAtMs: kernel.Context(req.HTTP).StartedAt.UnixMilli(),
		}
		input.StreamObservation = observation
		handling, err = gatewayresponse.HandleStreamUpstreamResponse(*input)
	} else {
		handling, err = gatewayresponse.HandleNonStreamUpstreamResponse(*input)
	}
	if err != nil {
		if errors.Is(err, gatewaydispatch.ErrKeyModelPermitLost) && ctx.Err() == nil {
			input.AuditCapture.CompleteAttempt(input.AuditAttemptID, gatewayresponse.AttemptAuditInput{
				StatusCode: responseSnapshot.Status, ResponseHeaders: responseSnapshot.Header,
				ErrorPhase: "gateway_local_dispatch", ErrorCode: gatewaydispatch.KeyModelPermitLostCode,
				ErrorMessage: gatewaydispatch.ErrKeyModelPermitLost.Error(),
			})
			return gatewayresponse.UpstreamResponseHandlingResult{
				GatewayLocalFailure: true, ErrorCode: gatewaydispatch.KeyModelPermitLostCode,
			}
		}
		// 流式主动停读是中性调度结果。只有实际交接成功才允许下一轮重派。
		var streamTimeout *gatewayresponse.FirstByteTimeoutError
		if streamDeadline && errors.As(err, &streamTimeout) && streamTimeout.Source == "configured_deadline" &&
			ctx.Err() == nil && !commitState.SemanticCommitted && commitState.DownstreamBytesWritten == 0 {
			if view := coordinator.TransferForCutover(); view != nil {
				input.AuditCapture.CompleteAttempt(input.AuditAttemptID, gatewayresponse.AttemptAuditInput{
					StatusCode: responseSnapshot.Status, ResponseHeaders: responseSnapshot.Header,
					ErrorPhase: "gateway_policy", ErrorCode: streamTimeout.Code(), ErrorMessage: streamTimeout.Message,
				})
				return gatewayresponse.UpstreamResponseHandlingResult{
					FirstByteDeadlineCutover: true, CutoverReservationView: view,
					ErrorCode: streamTimeout.Code(), Message: streamTimeout.Message,
				}
			}
		}
		var firstByteTimeoutErr *gatewaydispatch.GatewayFirstByteTimeoutError
		if !handleAsStream && errors.As(err, &firstByteTimeoutErr) &&
			firstByteTimeoutErr.Source == gatewaydispatch.FirstByteTimeoutSourceConfiguredDeadline &&
			dispatched.NormalRouteFirstByteDeadline != nil {
			var cutoverReservation any
			if dispatched.FirstByteDeadlineCoordinator != nil {
				cutoverReservation = dispatched.FirstByteDeadlineCoordinator.TransferForCutover()
			}
			return gatewayresponse.UpstreamResponseHandlingResult{
				FirstByteDeadlineCutover: true,
				CutoverReservationView:   cutoverReservation,
				ErrorCode:                firstByteTimeoutErr.Code(),
				Message:                  firstByteTimeoutErr.Message,
			}
		}
		// Gemini Interaction 亲和写失败的 503 契约（Node routes.ts:1621-1624
		// GeminiInteractionAffinityUnavailableError rethrow）：statusCode 503 /
		// type service_unavailable / code interaction_affinity_unavailable，按亲和
		// 错误自身文案渲染；写面先于首个下游写，正常必未提交（已提交保持裸断开）。
		// 结算口径与下方中性臂一致（AlreadyFinalized + GatewayLocalFailure）。
		var affinityUnavailableErr *gatewaygemini.AffinityUnavailableError
		if errors.As(err, &affinityUnavailableErr) {
			if !res.HeadersSent() && !commitState.TransportCommitted {
				gatewaypreauth.SendGatewayJSONError(res, affinityUnavailableErr.StatusCode(),
					gatewaypreauth.GatewayErrorPayloadOf(affinityUnavailableErr.Error(), affinityUnavailableErr.ErrorType(), affinityUnavailableErr.Code()),
					gatewaypreauth.SendGatewayErrorOptions{Protocol: clientErrorProtocol(req)})
			}
			return gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, GatewayLocalFailure: true}
		}
		// Node has no dedicated response-handler error exit: the failure
		// falls through to the top-level catch contract. A committed
		// downstream stays untouched (bare disconnect); an unwritten one
		// renders the fixed 503 upstream copy. (V6: the previous 502
		// 上游响应处理失败/upstream_error exit had no Node source.)
		// 非 cutover 响应管道错误兜底补关联线索：流式臂的管道层已有
		// gateway_stream_pipe_error warn；非流式臂与流式提前返回路径
		// （StreamBeforeDownstreamCommitError）无管道层 warn，本条日志
		// 即链面唯一线索。带 traceId、上游状态与 host（只记 host，不带
		// query，避免泄露）与错误分类码，供链面 trace 关联；T258 起从
		// Debug 提升为 Warn——正文阶段超时/断流的生产事故里，此前该臂
		// 只打 Debug，外部看不到任何收尾线索。下方固定 503 契约不变。
		upstreamURLHost := ""
		if parsedUpstreamURL, parseErr := url.Parse(dispatched.UpstreamURL); parseErr == nil {
			upstreamURLHost = parsedUpstreamURL.Host
		}
		errorCode, transportReason := nonStreamPipelineErrorAttribution(err)
		clientAborted := gatewayresponse.IsUpstreamRequestAbortedError(err) || ctx.Err() != nil
		if clientAborted {
			errorCode = "downstream_connection_closed"
			transportReason = ""
		}
		slog.Warn("上游响应管道处理失败，进入固定 503 兜底",
			"event", "gateway_upstream_response_pipeline_failed",
			"traceId", context.UsageContext.TraceID,
			"upstreamStatus", responseSnapshot.Status,
			"upstreamURLHost", upstreamURLHost,
			"errorCode", errorCode,
			"error", err.Error())
		if !res.HeadersSent() && !commitState.TransportCommitted {
			gatewaypreauth.SendGatewayJSONError(res, http.StatusServiceUnavailable,
				gatewaypreauth.GatewayErrorPayloadOf("上游暂时不可用，请重试", "service_unavailable", gatewaypreauth.GatewayStreamClientRetryErrorCode),
				gatewaypreauth.SendGatewayErrorOptions{Protocol: clientErrorProtocol(req)})
		}
		// T370：真实的上游响应体读取中断/空闲超时在链面补记来源待确认失败与
		// 共享上游桶（确认交给下方终态失败结算）；客户端取消、诊断流量、完整
		// 非 2xx 与协议失败不记录。GatewayLocalFailure 仍保持原有 neutral 结算
		// 口径（BUG-0267），不改变 circuit/keyModel 的既有分类。
		if !clientAborted && transportReason != "" {
			c.recordClientIPAccountTransportFailure(ctx, context, dispatched, gatewayclientip.AccountFailure{
				AccountName:  dispatched.Account.Name,
				ErrorPhase:   "upstream_response",
				ErrorCode:    errorCode,
				ErrorMessage: transportReason,
				Endpoint:     dispatched.UpstreamURL,
			})
		}
		// BUG-0267：管线错误兜底 503 已渲染即终态（AlreadyFinalized 语义），且
		// 无上游传输归因（GatewayLocalFailure）——对齐 Node 响应处理 throw 路径
		// 的 neutral 结算（routes.ts:1667-1673 reportUnknown/reportUnknown +
		// recordTerminal unknown/request_lifecycle），否则 post-verdict 结算块把
		// 零值 handling 误分类为"完整转发"（circuit framing-complete 治愈证据）。
		// T372：客户端取消/下游断开携带可识别 ErrorCode，终态结算不得确认待提交
		// 来源失败。
		handlingResult := gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, GatewayLocalFailure: true}
		if clientAborted {
			handlingResult.ErrorCode = "downstream_connection_closed"
		}
		return handlingResult
	}
	// AlreadyFinalized 生产者（finalizeStreamFailure、非流式协议失败/检查兜底
	// 等）在返回前已自写 usage 失败行并 finalize 审计：终态已写入下游
	//（handlingresult.go 三态契约），chain 层再走 FinalizeHandledUpstreamResponse
	// 会按上游 2xx 二次落库一条伪成功行（与失败行同毫秒成对出现；BUG-0289
	// 附属发现，登记 BUG-0290），必须与 RetryUpstream 同样短路。
	if handling.RetryUpstream || handling.AlreadyFinalized {
		// Node consumes the retry verdict before the finalize-usage path
		// (routes.ts:1899 vs finalizeHandledUpstreamResponse): a retrying
		// attempt records no completion usage.
		return handling
	}
	gatewayresponse.FinalizeHandledUpstreamResponse(*input, handling)
	return handling
}

// nonStreamPipelineErrorAttribution 按 T258/T370 归类非流式响应管道错误并给出
// 可写入来源回避的传输失败原因（非传输失败返回空 reason）。口径与响应层
// nonStreamPipeErrorAttribution 一致。
func nonStreamPipelineErrorAttribution(err error) (errorCode, transportReason string) {
	var timeoutErr *gatewaydispatch.UpstreamRequestTimeoutError
	if errors.As(err, &timeoutErr) {
		message := "上游响应体空闲超时"
		if timeoutErr.Message != "" {
			message += "：" + timeoutErr.Message
		}
		return "upstream_body_timeout", message
	}
	if gatewayresponse.IsStartedUpstreamBodyTransportError(err) {
		return "upstream_body_read_failed", err.Error()
	}
	return "upstream_response_error", ""
}

// shouldHandleOpenAIUpstreamResponseAsStreamWithStatus mirrors routes.ts:1550:
// shouldHandleAsStream = upstreamResponse.ok &&
// shouldHandleOpenAIUpstreamResponseAsStream({contentType, streamRequest}).
// The status gate is explicit (not gatewaydispatch.GatewayUpstreamResponse.OK)
// so the decision stays unit-testable over plain vectors.
func shouldHandleOpenAIUpstreamResponseAsStreamWithStatus(status int, contentType string, streamRequest bool) bool {
	return status >= http.StatusOK && status < http.StatusMultipleChoices &&
		gatewayresponse.ShouldHandleOpenAIUpstreamResponseAsStream(contentType, streamRequest)
}

// firstOutputMetricMarkOf wraps the dispatch first-output slot with the
// prometheus first-output histogram (D-190; Node routes.ts:1507
// recordGatewayFirstOutputMetric(Date.now() - requestContext.startedAt,
// requestContext.method)). The original slot always runs first; a nil slot
// keeps only the metric record.
func firstOutputMetricMarkOf(markFirstOutput func(), startedAt int64, method string) func() {
	return func() {
		if markFirstOutput != nil {
			markFirstOutput()
		}
		gatewayusage.RecordGatewayFirstOutputMetric(nowMillis()-startedAt, method)
	}
}

func nowMillis() int64 { return time.Now().UnixMilli() }

// dbServiceRequestTimeoutPrefix 是 DB service 请求超时的消息前缀：
// dbServiceUnavailableMessage 的 503 判定与 context 截止回落时的补前缀共用，
// 两处必须同值。
const dbServiceRequestTimeoutPrefix = "本地数据库服务请求超时"

// handleOrchestratorError mirrors handleGatewayDbServiceUnavailable + the
// express error fallback: a local db-service outage renders 503 with the
// verbatim message; everything else renders the 500 contract.
func (c *gatewayChain) handleOrchestratorError(
	err error,
	req *gatewaypreauth.GatewayRequest,
	res gatewaypreauth.GatewayResponseWriter,
	startedAt int64,
	endpoint string,
) {
	if res.HeadersSent() {
		return
	}
	message := err.Error()
	// T352②（2026-12-14）：入口依赖读取在预算内未返回（运行时解析 / preflight
	// 的 context 截止，裸值或被 %w 包裹）与 DB service 请求超时同类——依赖暂时
	// 不可用而非进程缺陷，按下方「本地数据库服务请求超时」503 口径回落并
	// 保留原始错误；此前落入 500 固定文案，客户端把存储停顿期间的依赖超时
	// 当成不可重试的服务端缺陷（网关错误处理完整链路「入口编排依赖故障」）。
	if errors.Is(err, context.DeadlineExceeded) {
		message = dbServiceRequestTimeoutPrefix + "：" + message
	}
	if dbServiceUnavailableMessage(message) {
		c.observability.Logger().Warn("gateway_db_service_unavailable", map[string]any{
			"event": "gateway_db_service_unavailable", "endpoint": endpoint, "error": message,
		}, "网关 DB service 不可用")
		gatewaypreauth.SendGatewayJSONError(res, http.StatusServiceUnavailable,
			gatewaypreauth.GatewayErrorPayloadOf(message, "service_unavailable"),
			gatewaypreauth.SendGatewayErrorOptions{Protocol: clientErrorProtocol(req)})
		return
	}
	// Express error middleware fallback (server.ts:525-539): the plain
	// {"message":"服务器内部错误"} 500 body — no gateway error envelope, no
	// invented copy. 5xx 必须自带根因：入口编排错误（body Capture /
	// newRequestBudgets / resolveRouteAction / applyChatDispatchGroupContext
	// 等分支共用本出口）在此补进程 Error 日志，并经 WriteErrorCause 把根因
	// 记入 kernel 完成日志 failureReason——该 helper 记录根因后仍复用
	// WriteError 构造响应，客户端响应体逐字节不变
	//（internal/kernel/envelope.go:102-107）。
	orchestratorTraceID := ""
	if req.HTTP != nil {
		orchestratorTraceID = kernel.Context(req.HTTP).TraceID
	}
	slog.Error("网关编排入口处理失败，已返回 500",
		"event", "gateway_orchestrator_entry_failed",
		"traceId", orchestratorTraceID,
		"endpoint", endpoint,
		"error", message)
	if req.HTTP != nil {
		kernel.WriteErrorCause(req.HTTP, res, http.StatusInternalServerError, "服务器内部错误", err)
		return
	}
	kernel.WriteError(res, http.StatusInternalServerError, "服务器内部错误")
}

// dbServiceUnavailableMessage mirrors dbServiceUnavailableMessage.
func dbServiceUnavailableMessage(message string) bool {
	prefixes := []string{
		"本地数据库服务暂时不可用",
		"本地数据库服务未就绪",
		dbServiceRequestTimeoutPrefix,
		"本地数据库服务已退出",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(message, prefix) {
			return true
		}
	}
	return false
}

// preflightOptions mirrors the OpenAIGatewayRequestPreflightOptions the /v1
// entry passes.
func (c *gatewayChain) preflightOptions(requestLane gatewayproto.RequestLane) *gatewaypreauth.PreflightOptions {
	return &gatewaypreauth.PreflightOptions{
		TrafficSource: gatewayTrafficSource,
		RequestLane:   requestLane,
		// 组级会话亲和三阶段第 1 步开关（策略路由分组会话亲和设计 §4）：/v1
		// 初始 preflight 的 runtime 解析（models 端点等中间件跳过面）走静态
		// 身份快照，与中间件静态读共用同一开关语义。
		DispatchStaticResolution: true,
	}
}

// responseTimeoutProfileOf 对齐 Node 契约：响应层原样使用 dispatch 结果携带
// 的 timeout profile（upstream-dispatch.ts 的结果字段 → routes.ts 直传
// handleStreamUpstreamResponse）——压缩等已禁超时的 profile 在 dispatch 层
// 判定后原样生效，响应层不得用 settings 重建覆盖。dispatched.TimeoutProfile
// 为零值（引擎未带出，如构造点之外的旧路径）时回退 settings 派生（与
// UpstreamDispatchResult.AttemptIndex 零值兜底的既有模式一致）。
func responseTimeoutProfileOf(dispatched gatewaydispatch.UpstreamDispatchResult, settings gatewayruntimecache.GatewaySettings, lane string) gatewayresponse.TimeoutProfile {
	profile := dispatched.TimeoutProfile
	if profile.FirstResponseTimeoutMs == 0 && profile.IdleTimeoutMs == 0 &&
		profile.UncommittedAttemptMaxLifetimeMs == 0 && !profile.TimeoutsDisabled {
		return timeoutProfileOf(settings, lane)
	}
	return dispatchTimeoutProfileOf(profile)
}

// dispatchTimeoutProfileOf 把 dispatch 层的 GatewayTimeoutProfile 投影到响应
// 层消费的字段子集（与 timeoutProfileOf 的手工映射同语义，只映射
// gatewayresponse.TimeoutProfile 的字段集）。
func dispatchTimeoutProfileOf(profile gatewayrouting.GatewayTimeoutProfile) gatewayresponse.TimeoutProfile {
	return gatewayresponse.TimeoutProfile{
		FirstResponseTimeoutMs:          profile.FirstResponseTimeoutMs,
		IdleTimeoutMs:                   profile.IdleTimeoutMs,
		UncommittedAttemptMaxLifetimeMs: profile.UncommittedAttemptMaxLifetimeMs,
		TimeoutsDisabled:                profile.TimeoutsDisabled,
	}
}

// timeoutProfileOf projects the runtime settings + lane onto the response
// timeout profile (mirrors the dispatch timeoutProfile the result carries;
// the response layer re-derives the budget values).
func timeoutProfileOf(settings gatewayruntimecache.GatewaySettings, lane string) gatewayresponse.TimeoutProfile {
	profile := gatewayrouting.GatewayTimeoutProfileForLane(gatewayrouting.GatewayTimeoutSettings{
		TextFirstResponseTimeoutSeconds:           settings.TextFirstResponseTimeoutSeconds,
		TextNonStreamFirstResponseTimeoutSeconds:  settings.TextNonStreamFirstResponseTimeoutSeconds,
		TextStreamIdleTimeoutSeconds:              settings.TextStreamIdleTimeoutSeconds,
		TextUncommittedAttemptMaxLifetimeSeconds:  settings.TextUncommittedAttemptMaxLifetimeSeconds,
		ImageFirstResponseTimeoutSeconds:          settings.ImageFirstResponseTimeoutSeconds,
		ImageStreamIdleTimeoutSeconds:             settings.ImageStreamIdleTimeoutSeconds,
		ImageUncommittedAttemptMaxLifetimeSeconds: settings.ImageUncommittedAttemptMaxLifetimeSeconds,
		AudioFirstResponseTimeoutSeconds:          settings.AudioFirstResponseTimeoutSeconds,
		VideoCreateTimeoutSeconds:                 settings.VideoCreateTimeoutSeconds,
		NoAvailableAccountWaitTimeoutSeconds:      settings.NoAvailableAccountWaitTimeoutSeconds,
	}, gatewayproto.RequestLane(lane), false)
	return gatewayresponse.TimeoutProfile{
		FirstResponseTimeoutMs:          profile.FirstResponseTimeoutMs,
		IdleTimeoutMs:                   profile.IdleTimeoutMs,
		UncommittedAttemptMaxLifetimeMs: profile.UncommittedAttemptMaxLifetimeMs,
		TimeoutsDisabled:                profile.TimeoutsDisabled,
	}
}

// clientStrategyViewOf projects the preflight client strategy into the
// finalization view (G18 frozen subset; the semantic-interpretation gate
// mirrors gatewayClientAllowsUpstreamSemanticInterpretation).
// clientStrategyViewOf 把 preflight 冻结的 G18 客户端策略上下文投影到响应层
// 消费面（Node routes.ts 的 clientStrategy 输入，finalization 侧按同名字段消费）。
// 投影源是 strategy.Opaque 携带的完整 gatewaycodex 上下文（G18 冻结快照，
// chain_v1_streamretry.go 的 clientStrategyPreCommitFailureSignal 同模式）；
// Opaque 缺失（测试 mock / 无策略装配）时仅按 ClientProfile 判定解释门，
// 压缩期望与预提交重试信号保持 false（fail-closed）。
func clientStrategyViewOf(context *gatewaypreauth.DispatchContext) *gatewayresponse.ClientStrategyView {
	strategy := context.ClientStrategy
	view := &gatewayresponse.ClientStrategyView{
		ClientProfile:      strategy.ClientProfile,
		DownstreamProtocol: strategy.DownstreamProtocol,
		// InterpretSemantics 对齐 gatewayClientAllowsUpstreamSemanticInterpretation
		//（client-profiles/strategy.ts）：仅 codex / claude_code / gemini_cli 三画像
		// 允许上游响应语义解释，普通 openai 兼容客户端不解释。
		InterpretSemantics: gatewaycodex.GatewayClientAllowsUpstreamSemanticInterpretation(
			gatewaycodex.OpenAIGatewayClientStrategyContext{ClientProfile: strategy.ClientProfile}),
	}
	resolved, ok := strategy.Opaque.(gatewaycodex.OpenAIGatewayClientStrategyContext)
	if !ok {
		return view
	}
	view.CodexCompactionExpected = resolved.CodexCompactionExpected
	view.AllowClientSourceAccountAvoidance = resolved.AllowClientSourceAccountAvoidance
	view.RetryPreCommitProtocolError = resolved.RetryCoordination.PreCommitFailureSignal == gatewaycodex.FailureSignalProtocolErrorEvent
	return view
}

// gatewayResponseLogger adapts slog to the response StreamLogger.
type gatewayResponseLogger struct{ inner *slog.Logger }

func (l gatewayResponseLogger) Debug(event string, fields map[string]any, message string) {
	l.inner.Debug(message, append([]any{"event", event}, fieldsArgs(fields)...)...)
}

func (l gatewayResponseLogger) Info(event string, fields map[string]any, message string) {
	l.inner.Info(message, append([]any{"event", event}, fieldsArgs(fields)...)...)
}

func (l gatewayResponseLogger) Warn(event string, fields map[string]any, message string) {
	l.inner.Warn(message, append([]any{"event", event}, fieldsArgs(fields)...)...)
}

// writableEndedOf mirrors res.writableEnded for the tracking writer.
func writableEndedOf(res gatewaypreauth.GatewayResponseWriter) bool {
	if tracking, ok := res.(*gatewaypreauth.TrackingWriter); ok {
		return tracking.WritableEnded()
	}
	return false
}

// requestClientIP mirrors extractClientIp over the kernel-resolved context.
// 2026-09-25：优先取内核 RequestContext 的 ClientIP（trust-proxy XFF 解析，
// 与审计/管理面同源）；preauth.ExtractClientIP 兜底只看套接字地址，在
// Edge/Caddy/Traefik 之后是内部跳板地址而非客户端（生产用量/审计实证）。
func requestClientIP(req *gatewaypreauth.GatewayRequest) string {
	if req.HTTP != nil {
		if ctx := kernel.Context(req.HTTP); ctx != nil && ctx.ClientIP != "" {
			return ctx.ClientIP
		}
	}
	if ip, ok := gatewaypreauth.ExtractClientIP(req); ok {
		return ip
	}
	return ""
}

// usageRequestSnapshotOf mirrors buildUsageRequestSnapshot.
func usageRequestSnapshotOf(req *gatewaypreauth.GatewayRequest, traceID string) gatewaypreauth.UsageRequestSnapshot {
	snapshot := gatewaypreauth.UsageRequestSnapshot{
		Method:      req.MethodUpper(),
		Path:        req.Path(),
		OriginalURL: req.PathAndQuery(),
		ClientIP:    requestClientIP(req),
		TraceID:     traceID,
	}
	if state := req.BodyState(); state != nil {
		snapshot.RequestedServiceTier = state.ServiceTier
		if state.ReasoningEffort != nil {
			snapshot.RequestedReasoningEffort = *state.ReasoningEffort
		}
	}
	return snapshot
}

// rawBodySnapshotOf mirrors the audit capture's rawBody read.
func rawBodySnapshotOf(req *gatewaypreauth.GatewayRequest) []byte {
	if req == nil || req.Body == nil {
		return nil
	}
	return req.Body.RawBody
}

// clientErrorProtocol mirrors gatewayProtocolClientErrorProtocolForRequest
// with the openai fallback for unknown requests.
func clientErrorProtocol(req *gatewaypreauth.GatewayRequest) gatewaypreauth.GatewayErrorProtocol {
	protocol, err := gatewaypreauth.GatewayProtocolClientErrorProtocolForRequest(req)
	if err != nil {
		return gatewaypreauth.GatewayErrorProtocolOpenAI
	}
	return protocol
}

// requestBudgets bundles the per-request coordination budgets.
type requestBudgets struct {
	wall         *gatewayrouting.GatewayRequestWallBudget
	coordination *gatewayrouting.RouteCoordinationBudget
	tracker      *gatewayrouting.GatewayRequestAttemptTracker
}

// newRequestBudgets mirrors the Node budget construction at the top of
// handleOpenAIGatewayRequest (RouteCoordinationBudget + wall budget +
// request attempt tracker).
func newRequestBudgets(traceID string, acceptedAtMs int64, clock gatewaypreauth.Clock) (requestBudgets, error) {
	now := func() int64 { return clock.Now().UnixMilli() }
	coordination, err := gatewayrouting.NewRouteCoordinationBudget(gatewayrouting.RouteCoordinationBudgetOptions{
		RequestID: traceID,
		Now:       now,
	})
	if err != nil {
		return requestBudgets{}, fmt.Errorf("create route coordination budget: %w", err)
	}
	wall, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
		RequestAcceptedAtMs: acceptedAtMs,
		Now:                 now,
		// G19 观测接线：budget precommit_clipped 裁剪观察（chain_obs_wiring.go
		// 进程级槽；未装配时 nil 保持既有无观察语义）。
	}, routingWallBudgetObserverOf())
	if err != nil {
		return requestBudgets{}, fmt.Errorf("create gateway request wall budget: %w", err)
	}
	tracker, err := gatewayrouting.NewGatewayRequestAttemptTracker(nil)
	if err != nil {
		return requestBudgets{}, fmt.Errorf("create gateway request attempt tracker: %w", err)
	}
	return requestBudgets{wall: wall, coordination: coordination, tracker: tracker}, nil
}

// streamUsageFallbackHookOf 构造流式 usage 估算兜底 hook（Go 落点对齐
// applyGatewayProtocolStreamUsageFallbackForRequest）。请求事实在构造时捕获，
// 协议分派由 driver 适配器完成；req 缺失时返回 nil，维持「缺省恒等」。
func streamUsageFallbackHookOf(req *gatewaypreauth.GatewayRequest) gatewayresponse.StreamUsageFallbackHook {
	if req == nil {
		return nil
	}
	return func(driver gatewayresponse.ResponseDriverPort, usage gatewayproto.ParsedUsage, input gatewayresponse.UsageFallbackInput) (gatewayproto.ParsedUsage, bool, *int, *int) {
		if driver == nil {
			return usage, false, nil, nil
		}
		return driver.ApplyStreamUsageFallback(usageFallbackFactsOf(req), usage, input)
	}
}

// usageFallbackFactsOf 取请求侧估算事实：优先已解析 JSON 对象；解析成功但非
// 对象（如数组）时置 JSONParsed 阻止字节长度兜底；未解析时回落到原始字节。
func usageFallbackFactsOf(req *gatewaypreauth.GatewayRequest) gatewayresponse.UsageFallbackFacts {
	facts := gatewayresponse.UsageFallbackFacts{}
	if req == nil || req.Body == nil {
		return facts
	}
	facts.RawBody = req.Body.RawBody
	if parsed := req.ParsedJSONObjectBody(); parsed != nil {
		facts.JSONBody = parsed
		facts.JSONParsed = true
		return facts
	}
	if state := req.BodyState(); state != nil {
		facts.JSONParsed = state.IsJSON && state.JSONParseStatus == gatewaybody.JSONParseStatusParsed
	}
	return facts
}
