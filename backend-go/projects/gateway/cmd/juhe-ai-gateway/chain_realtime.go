package main

// M5b2 realtime WS 桥接 handler（实时语音Realtime网关设计 §2/§3/§5，契约
// §4.4）：GET /v1/realtime 的 WebSocket 升级请求在协议门后短路进本面，
// 不进 chain 响应管道（流式管道是 HTTP 语义，WS 是新面）。
//
// 处理流（设计 §3 顺序）：
//
//	认证（API Key Bearer，preauth 全套守卫；或 ?token= ephemeral——Verify 含
//	model 一致性，按 api_key_id 解析运行时后同样过 preauth 守卫；两源二选
//	一，Bearer 优先）→ 模型解析（可见 audio 域账户支持项 exact/prefix；目录
//	只作计价/元数据）→ 每 API Key 并发连接数检查 → 派发循环选账户（audio 域
//	+ 支持项声明 + realtime_session endpoint mode + 可用 Bearer 凭据过滤；
//	候选耗尽 503）→ 拨号上游 wss://<base>/v1/realtime（Bearer 账户凭据，代理
//	沿账户 ProxyURL）→ 升级客户端（101）→ 双向泵。
//
// 受理边界（设计 §3，M1 §7 裁决的 WS 版）：拨号/握手/升级拒绝失败=受理前，
// 释放该候选并发槽换下一候选；上游 101 成功=受理，此后连接存活期绑定账
// 户，任一侧断开只关另一侧不换账户。
//
// usage（设计 §5）：上游→客户端方向挂旁路观测器，只解析文本帧 JSON 的
// response.done.response.usage 累计会话汇总（解析失败静默忽略不影响转发）；
// 连接关闭终态落 usage_records（endpoint=/v1/realtime、audio token 计量、
// 空会话 0 计费 + usage_missing），经既有 spool 链（沿 media job 先例）。
// 受理前失败（候选耗尽等）不落 usage 行——无会话无账户归属（engine 失败
// 派发器的失败 usage 行属 HTTP 尝试记账面，WS 面首版不引入）。
//
// 零存储（设计 §1）：审计只记会话元数据（模型/账户/时长/断开原因/usage 事
// 件数），音频字节与事件序列不落任何存储。
//
// 注意：gorilla Upgrade 直接 hijack 后把 101 写进裸连接，不经
// kernel.compressionWriter 的 WriteHeader；中间件 defer 的 finish() 在会话
// 结束后对已 hijack 连接补写状态只产生一条 net/http 告警日志，无协议影响。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaysession"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/realtimetoken"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// ---- 设计常量（Realtime 设计 §3/§4）----

const (
	// realtimePingInterval WS 保活 ping 间隔（设计 §3：20s）。
	realtimePingInterval = 20 * time.Second
	// realtimePingMissLimit 连续无 pong 次数上限（设计 §3：3 次）。
	realtimePingMissLimit = 3
	// realtimeUpstreamHandshakeTimeout 上游拨号/握手预算（受理前边界内的
	// 单候选等待；设计未定值，取网关链上游建连的常用量级）。
	realtimeUpstreamHandshakeTimeout = 20 * time.Second
	// realtimeIdleTimeoutDefault / realtimeMaxSessionDefault /
	// realtimeMaxConnectionsDefault 是设置键缺省（手构零值）时的设计默认；
	// 生产值恒经 settings 种子默认到达（M5b1 落键，Store 兼容默认兜底）。
	realtimeIdleTimeoutDefault    = 120 * time.Second
	realtimeMaxSessionDefault     = 30 * time.Minute
	realtimeMaxConnectionsDefault = 5

	realtimeTokenQueryParam = "token"
	realtimeModelQueryParam = "model"
	realtimeUsageEndpoint   = "/v1/realtime"
)

// realtimeClientUpgrader 升级客户端连接。不设 origin 检查：浏览器客户端是
// 本面的目标形态（设计 §2），来源策略不在本面契约内。
var realtimeClientUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(*http.Request) bool { return true },
}

// chainRealtimeConnectionLimiter 是每 API Key 并发 WS 连接计数器（设计 §3：
// realtimeMaxConnectionsPerApiKey）。生产用 Redis 全局计数（多副本共享同一
// 上限）；remote 为 nil 时保持进程内实现，供组合测试/非生产组合使用。
//
// DD-G9：进程内计数的键生命周期整段互斥（sync.Mutex + map）。原先 sync.Map +
// atomic 的「release 只减不删」让出现过的 apiKeyID 条目在进程生命期内无界
// 累积；而直接在 release 里删键会与 acquire 的 LoadOrStore 交错出孤儿计数
// （release 删键瞬间 acquire 拿到旧 counter Add(1)，下一个 acquire 新建
// counter，两个活跃连接分属两个计数器——限额被绕过）。锁内「减到 0 即删」
// 天然排除该竞态：acquire/release/count 对同一 key 的读改删全串行化，WS
// 连接建立/断开的频率下无热点。Redis 路径由 Lua 脚本保证同一原子性。
type chainRealtimeConnectionLimiter struct {
	mutex  sync.Mutex
	counts map[string]int64 // api key id -> 活跃连接数（0/缺键=无活跃连接）
	// remote 非 nil 时使用 Redis 全局计数（多副本）；nil 保持进程内实现
	// 供组合测试/非生产组合使用。
	remote *realtimeConnectionRedis
}

// acquire 原子占一个连接位；超出 limit 回退并返回 false。Redis 错误按
// “未占位”返回；需要区分基础设施失败的调用方使用 acquireContext。
func (l *chainRealtimeConnectionLimiter) acquire(apiKeyID string, limit int64) bool {
	_, ok, _ := l.acquireContext(context.Background(), apiKeyID, limit)
	return ok
}

// acquireContext 是生产入口：Redis 故障返回 error，调用方必须 fail-closed。
// 成功时返回连接租约 token（Redis 路径），release/refresh 凭它只作用于本次
// 连接的成员，不会误放/误续其他连接。
func (l *chainRealtimeConnectionLimiter) acquireContext(ctx context.Context, apiKeyID string, limit int64) (string, bool, error) {
	if l == nil || apiKeyID == "" || limit <= 0 {
		return "", true, nil
	}
	if l.remote != nil {
		return l.remote.acquire(ctx, apiKeyID, limit)
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	if l.counts == nil {
		l.counts = map[string]int64{}
	}
	current := l.counts[apiKeyID]
	if current+1 > limit {
		return "", false, nil
	}
	l.counts[apiKeyID] = current + 1
	return "", true, nil
}

// release 释放一个连接位；减到 0 即删除键（DD-G9：键集合只反映有活跃连接
// 的 apiKeyID，不再无界累积）。Redis 路径按 token ZREM（幂等）。
func (l *chainRealtimeConnectionLimiter) release(apiKeyID, token string) {
	if l == nil || apiKeyID == "" {
		return
	}
	if l.remote != nil {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := l.remote.release(releaseCtx, apiKeyID, token); err != nil {
			slog.Warn("realtime Redis connection release failed; lease will recover",
				"apiKeyId", apiKeyID, "error", err)
		}
		return
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	if current, ok := l.counts[apiKeyID]; ok {
		if current <= 1 {
			delete(l.counts, apiKeyID)
			return
		}
		l.counts[apiKeyID] = current - 1
	}
}

// refresh 续租本连接的槽租约（Redis 路径），由 WS ping 循环周期调用。只续
// 自己的 token：槽已被过期清理/释放时不复活；失败与槽缺失都只记录日志并依
// 赖租约兜底（C12：槽缺失不留痕会掩盖 Redis 重启/泄漏回收，refreshed=false
// 同样告警）。
func (l *chainRealtimeConnectionLimiter) refresh(apiKeyID, token string) {
	if l == nil || l.remote == nil || apiKeyID == "" || token == "" {
		// 空 token（无 Redis 槽可续）不是「槽缺失」：跳过，不产生误导 WARN。
		return
	}
	refreshCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	refreshed, err := l.remote.refresh(refreshCtx, apiKeyID, token)
	if err != nil {
		slog.Warn("realtime Redis connection refresh failed; lease will recover",
			"apiKeyId", apiKeyID, "error", err)
		return
	}
	if !refreshed {
		slog.Warn("realtime connection Redis slot missing on refresh",
			"event", "realtime_connection_slot_missing_on_refresh", "apiKeyId", apiKeyID)
	}
}

// count 返回当前计数（测试断言面）。
func (l *chainRealtimeConnectionLimiter) count(apiKeyID string) int64 {
	if l == nil {
		return 0
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	return l.counts[apiKeyID]
}

// chainIsRealtimePath 报告请求路径是否 realtime WS 升级面（/v1/realtime 精确
// 路径，v1 前缀可剥；方法无关——非 GET 形态在 handler 内按 404 收敛，与
// client_secrets 非 POST 同款契约，不放落派发链）。
func chainIsRealtimePath(req *gatewaypreauth.GatewayRequest) bool {
	if req == nil {
		return false
	}
	path := gatewaypreauth.RequestPathWithoutQuery(req)
	return chainStripGatewayVersionPrefix(path) == "/realtime"
}

// serveRealtimeUpgrade 是 WS 桥接入口（chain_v1 在协议门后、preauth 前短
// 路——?token= 浏览器形态没有 Bearer，不能先过 PreResolveGatewayRuntime 的
// 强制 Bearer 认证）。traceID/stage 记录器由链入口统一装配，此处补 request
// 受理埋点、审计捕获与完成信号（镜像主链顺序）。
func (c *gatewayChain) serveRealtimeUpgrade(ctx context.Context, req *gatewaypreauth.GatewayRequest, res *gatewaypreauth.TrackingWriter, traceID, endpoint string) {
	if req.MethodUpper() != http.MethodGet {
		// 唯一合法形态是 GET 升级请求；其余方法维持链面 404 JSON 契约。
		writeChainNotFound(res)
		return
	}
	startedAt := c.preauth.NowMs()
	model := chainRealtimeRequestModel(req)
	c.observability.LogRequestStage("request.accepted", map[string]any{
		"requestId":     req.ObservedRequestID(),
		"traceId":       traceID,
		"method":        req.MethodUpper(),
		"endpoint":      endpoint,
		"requestLane":   string(gatewayproto.LaneRealtime),
		"trafficSource": gatewayTrafficSource,
		"model":         model,
		"stream":        false,
	}, "success", c.clock.Now())
	httpCompletion := newGatewayHTTPCompletion()
	if req.HTTP != nil {
		req.HTTP = req.HTTP.WithContext(context.WithValue(req.HTTP.Context(), chainHTTPCompletionKey, httpCompletion))
	}
	auditCapture := c.newAuditCapture(req, traceID, startedAt, httpCompletion)
	defer gatewaypreauth.CancelAuditCapture(auditCapture)
	defer httpCompletion.complete(time.Now().UnixMilli())

	session, failure := c.prepareRealtimeSession(ctx, req, res, auditCapture, traceID, model)
	if failure != nil {
		// prepare 已渲染错误响应；此处只做最小审计收尾（身份 + 状态码）。
		c.finalizeRealtimeUpgradeAudit(auditCapture, req, res, nil)
		return
	}
	// 资源释放（LIFO）：先释放 per-key 连接位与账户并发槽，再回收审计捕
	// 获/完成信号（上方 defer）。
	defer c.realtimeConnections.release(session.apiKeyID, session.connectionToken)
	defer func() {
		if slot := session.concurrencySlot; slot != nil && slot.Release != nil {
			slot.Release()
		}
	}()
	c.runRealtimeBridge(session)
	c.enqueueRealtimeTerminalUsage(session)
	c.finalizeRealtimeUpgradeAudit(auditCapture, req, res, session)
}

// realtimeSession 是一次已受理会话的全部状态（受理后绑定）。
type realtimeSession struct {
	c             *gatewayChain
	ctx           context.Context
	req           *gatewaypreauth.GatewayRequest
	traceID       string
	model         string
	apiKeyID      string
	systemAccount string
	groupID       string
	authSource    string // "bearer" | "token"
	account       gatewaydispatch.AccountCandidate
	upstream      *websocket.Conn
	client        *websocket.Conn
	runtime       *gatewayruntimecache.GatewayRuntime
	// concurrencySlot 是账户并发槽（受理前获取，终态释放）。
	concurrencySlot *gatewaydispatch.ConcurrencySlot
	// connections 是每 API Key 连接计数器的引用，用于 ping 周期续租 Redis
	// 连接位租约；nil 表示测试/非生产组合，无需续租。
	connections *chainRealtimeConnectionLimiter
	// connectionToken 是本次连接的槽租约标识；release/refresh 只作用于它。
	connectionToken string
	// usage 是会话级汇总器（含目录行引用，终态计费用）。
	usage          realtimeUsageAccumulator
	catalogItem    *gatewayruntimecache.ProviderModelCatalogItem
	idleTimeout    time.Duration
	maxSession     time.Duration
	usageStartedAt time.Time
	closeReason    string
	closedAt       time.Time
}

// realtimeUsageAccumulator 是会话级 usage 汇总器（设计 §5：观测器旁路累计，
// 不改动事件帧）。
type realtimeUsageAccumulator struct {
	inputTokens       int64
	outputTokens      int64
	inputTextTokens   int64
	inputAudioTokens  int64
	outputTextTokens  int64
	outputAudioTokens int64
	usageEvents       int64
}

// realtimeUsageEvent 是观测器解析的报文子集（契约 §4.4 计量点）；多余字段
// 由 json.Unmarshal 静默丢弃。
type realtimeUsageEvent struct {
	Type     string `json:"type"`
	Response *struct {
		Usage *struct {
			InputTokens       int64 `json:"input_tokens"`
			InputTokenDetails *struct {
				TextTokens  int64 `json:"text_tokens"`
				AudioTokens int64 `json:"audio_tokens"`
			} `json:"input_token_details"`
			OutputTokens       int64 `json:"output_tokens"`
			OutputTokenDetails *struct {
				TextTokens  int64 `json:"text_tokens"`
				AudioTokens int64 `json:"audio_tokens"`
			} `json:"output_token_details"`
		} `json:"usage"`
	} `json:"response"`
}

// observe 解析一帧上游→客户端方向消息：只认文本帧的 response.done.usage，
// 解析失败静默忽略（设计 §5：不影响转发）。
func (a *realtimeUsageAccumulator) observe(messageType int, payload []byte) {
	if a == nil || messageType != websocket.TextMessage {
		return
	}
	var event realtimeUsageEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return
	}
	if event.Type != "response.done" || event.Response == nil || event.Response.Usage == nil {
		return
	}
	usage := event.Response.Usage
	a.inputTokens += usage.InputTokens
	a.outputTokens += usage.OutputTokens
	if usage.InputTokenDetails != nil {
		a.inputTextTokens += usage.InputTokenDetails.TextTokens
		a.inputAudioTokens += usage.InputTokenDetails.AudioTokens
	}
	if usage.OutputTokenDetails != nil {
		a.outputTextTokens += usage.OutputTokenDetails.TextTokens
		a.outputAudioTokens += usage.OutputTokenDetails.AudioTokens
	}
	a.usageEvents++
}

// prepareRealtimeSession 完成 认证→模型解析→并发检查→派发拨号→客户端升级，
// 失败时渲染错误响应并返回 failure（调用方只做审计收尾）。成功返回的会话
// 已完成受理（上游 101 + 客户端 101），此后绑定账户。
func (c *gatewayChain) prepareRealtimeSession(ctx context.Context, req *gatewaypreauth.GatewayRequest, res *gatewaypreauth.TrackingWriter, auditCapture gatewaypreauth.AuditCaptureContext, traceID, model string) (*realtimeSession, *realtimePrepareFailure) {
	// 模型必须随升级请求显式指定（设计 §2：?model=；会话中途不可换模型）。
	if strings.TrimSpace(model) == "" {
		c.renderRealtimeError(res, http.StatusBadRequest, "Missing required query parameter 'model'.", "invalid_request_error", "missing_model")
		return nil, &realtimePrepareFailure{status: http.StatusBadRequest}
	}
	// 请求名本地语法校验（自定义模型与模型映射设计 §8.2）：非法名不进入
	// 声明判定与候选过滤，避免把星号/路径段当字面名透传上游。
	if err := accountmodel.ValidateRequestModelName(model); err != nil {
		c.renderRealtimeError(res, http.StatusBadRequest,
			fmt.Sprintf("请求模型名非法：%s", model), "invalid_request_error", "invalid_request")
		return nil, &realtimePrepareFailure{status: http.StatusBadRequest}
	}
	runtime, authSource, failure := c.resolveRealtimeIdentity(ctx, req, res, model)
	if failure != nil {
		return nil, failure
	}
	if runtime == nil || runtime.APIKey == nil {
		c.renderRealtimeError(res, http.StatusUnauthorized, "缺少网关 API Key 身份", "invalid_request_error", "invalid_api_key")
		return nil, &realtimePrepareFailure{status: http.StatusUnauthorized}
	}
	apiKey := runtime.APIKey
	auditCapture.BindContext(gatewaypreauth.AuditGatewayContext{
		SystemAccountID: apiKey.SystemAccountID,
		APIKeyID:        apiKey.ID,
		GroupID:         apiKey.SelectedGroupID,
		ProviderCode:    gatewaypreauth.ProtocolCodeOpenAI,
		TrafficSource:   gatewayTrafficSource,
	})

	// 模型门禁（自定义模型与模型映射设计 §8；2026-12-01 C284 用户裁决按
	// 支持项判定）：模型须被调用方可见的 audio 域账户支持项（exact/prefix）
	// 声明。可见性快照与 /v1/models、普通路由 404/503 同源（不含 schedulable/
	// 时间计划/cooldown）；selector 未装配或装载失败 fail-closed 503。
	declared, declarationErr := c.realtimeModelDeclared(ctx, apiKey, model)
	if declarationErr != nil {
		c.observability.Logger().Warn("realtime_model_declaration_check_failed", map[string]any{
			"event": "realtime_model_declaration_check_failed", "model": model, "error": declarationErr.Error(),
		}, "realtime 声明校验暂不可用")
		c.renderRealtimeError(res, http.StatusServiceUnavailable, "realtime 声明校验暂不可用", "service_unavailable", "service_unavailable")
		return nil, &realtimePrepareFailure{status: http.StatusServiceUnavailable}
	}
	if !declared {
		c.renderRealtimeError(res, http.StatusNotFound,
			fmt.Sprintf("请求模型不存在或不可用：%s", model), "invalid_request_error", "model_not_found")
		return nil, &realtimePrepareFailure{status: http.StatusNotFound}
	}
	// 目录行只服务终态 audio token 计价与元数据（C284 起不再门禁）：查不到或
	// 读取失败不拒绝请求，session.catalogItem 允许 nil。
	catalogItem := c.resolveRealtimeCatalogModel(ctx, apiKey.SystemAccountID, model)
	if catalogItem == nil {
		c.observability.Logger().Warn("realtime_catalog_item_missing", map[string]any{
			"event": "realtime_catalog_item_missing", "model": model,
		}, "realtime 目录行缺失（仅计价/元数据降级）")
	}

	settings := runtime.Settings
	idleTimeout := time.Duration(settings.RealtimeIdleTimeoutSeconds) * time.Second
	if idleTimeout <= 0 {
		idleTimeout = realtimeIdleTimeoutDefault
	}
	maxSession := time.Duration(settings.RealtimeMaxSessionSeconds) * time.Second
	if maxSession <= 0 {
		maxSession = realtimeMaxSessionDefault
	}
	connectionLimit := settings.RealtimeMaxConnectionsPerAPIKey
	if connectionLimit <= 0 {
		connectionLimit = realtimeMaxConnectionsDefault
	}

	// 每 API Key 并发连接数检查（受理前拒绝，不占任何账户资源）。
	connectionToken, connectionAcquired, connectionErr := c.realtimeConnections.acquireContext(ctx, apiKey.ID, connectionLimit)
	if connectionErr != nil {
		c.renderRealtimeError(res, http.StatusServiceUnavailable,
			"realtime 连接计数暂不可用，请稍后重试", "server_error", "realtime_connection_limit_unavailable")
		return nil, &realtimePrepareFailure{status: http.StatusServiceUnavailable}
	}
	if !connectionAcquired {
		c.renderRealtimeError(res, http.StatusTooManyRequests,
			fmt.Sprintf("realtime 并发连接数已达上限（%d）", connectionLimit), "invalid_request_error", "realtime_connection_limit")
		return nil, &realtimePrepareFailure{status: http.StatusTooManyRequests}
	}
	// 连接位持有标记：只有走到受理成功才移交会话接管释放。
	connectionHeld := false
	defer func() {
		if !connectionHeld {
			c.realtimeConnections.release(apiKey.ID, connectionToken)
		}
	}()

	// 派发循环：realtime_session 候选过滤 + 上游拨号；受理前失败换下一候选，
	// 候选耗尽 503。
	dial, dialFailure := c.dialRealtimeUpstream(ctx, req, runtime, model)
	if dialFailure != nil {
		c.renderRealtimeError(res, dialFailure.status, dialFailure.message, "service_unavailable", dialFailure.code)
		return nil, &realtimePrepareFailure{status: dialFailure.status}
	}

	// 上游受理确立（101），升级客户端。升级失败（客户端握手不完整）只关上
	// 游并释放槽——客户端从未建立，无会话可言。
	clientConn, upgradeErr := realtimeClientUpgrader.Upgrade(res, req.HTTP, nil)
	if upgradeErr != nil {
		_ = dial.conn.Close()
		if dial.slot.Release != nil {
			dial.slot.Release()
		}
		c.observability.Logger().Warn("realtime_client_upgrade_failed", map[string]any{
			"event": "realtime_client_upgrade_failed", "traceId": traceID, "error": upgradeErr.Error(),
		}, "realtime 客户端升级失败")
		return nil, &realtimePrepareFailure{status: http.StatusBadRequest}
	}

	session := &realtimeSession{
		c:               c,
		ctx:             ctx,
		req:             req,
		traceID:         traceID,
		model:           model,
		apiKeyID:        apiKey.ID,
		systemAccount:   apiKey.SystemAccountID,
		groupID:         apiKey.SelectedGroupID,
		authSource:      authSource,
		account:         dial.account,
		upstream:        dial.conn,
		client:          clientConn,
		runtime:         runtime,
		concurrencySlot: dial.slot,
		connections:     c.realtimeConnections,
		connectionToken: connectionToken,
		catalogItem:     catalogItem,
		idleTimeout:     idleTimeout,
		maxSession:      maxSession,
		usageStartedAt:  time.Now(),
	}
	connectionHeld = true
	return session, nil
}

// realtimePrepareFailure 标记 prepare 阶段终态（响应已渲染）。
type realtimePrepareFailure struct {
	status int
}

// realtimeDialFailure 是派发循环的终态失败（响应由调用方渲染）。
type realtimeDialFailure struct {
	status  int
	code    string
	message string
}

// realtimeDialBudget 是 realtime 面与 /v1 主链同口径的请求级真实出站预算
// （T318：账户内 API Key 故障隔离设计「64 次真实上游 attempt 安全上限」）。
// realtime 一次升级请求内的候选拨号循环共享同一 tracker，每次真实拨号前
// check-and-increment；拨号握手成功与失败都计数，未出站出口（并发占槽失败、
// 本地 URL 构造失败）不消耗额度。
type realtimeDialBudget struct {
	tracker *gatewayrouting.GatewayRequestAttemptTracker
	limit   int
}

// errRealtimeDialBudgetExhausted 标记请求级真实拨号预算截断：区别于普通
// 受理前拨号失败（后者换下一候选），预算截断是整请求终态。
var errRealtimeDialBudgetExhausted = errors.New("realtime 请求内上游真实拨号次数已达安全上限")

func (b *realtimeDialBudget) tryConsume() error {
	if b == nil || b.tracker == nil {
		return nil
	}
	if allowed, _ := b.tracker.TryRecordRealOutboundAttempt(b.limit); !allowed {
		return errRealtimeDialBudgetExhausted
	}
	return nil
}

// realtimeUpstreamDial 是一次成功拨号的产物。
type realtimeUpstreamDial struct {
	conn    *websocket.Conn
	account gatewaydispatch.AccountCandidate
	slot    *gatewaydispatch.ConcurrencySlot
}

// dialRealtimeUpstream 沿候选序拨号上游 WS：每候选先占账户并发槽（受理前
// 失败即释放），拨号/握手/升级拒绝=受理前换下一候选；候选耗尽 503。gorilla
// Dial 对非 101 响应返回 ErrBadHandshake（resp 携带状态），全部按受理前失败
// 处理（设计 §3：4xx/5xx 拒绝都可换账户重试）。
//
// T318：候选拨号循环共享请求级真实出站预算（与 /v1 主链同一 tracker 契约），
// 每次真实拨号前 check-and-increment；预算截断是整请求终态，按固定 503
// gateway_request_attempt_limit_exhausted 渲染，不再换候选。
func (c *gatewayChain) dialRealtimeUpstream(ctx context.Context, req *gatewaypreauth.GatewayRequest, runtime *gatewayruntimecache.GatewayRuntime, model string) (*realtimeUpstreamDial, *realtimeDialFailure) {
	candidates := c.realtimeSessionCandidates(ctx, runtime, model)
	if len(candidates) == 0 {
		// 声明门禁已在上游通过：走到这里说明有可见声明但被候选硬过滤
		// （域/mode/凭据/schedulable 等）清空，按 §8 返回 503 而非 404。
		return nil, &realtimeDialFailure{
			status:  http.StatusServiceUnavailable,
			code:    "model_target_group_unavailable",
			message: fmt.Sprintf("请求模型当前没有可用账号：%s", model),
		}
	}
	tracker, trackerErr := gatewayrouting.NewGatewayRequestAttemptTracker(nil)
	if trackerErr != nil {
		return nil, &realtimeDialFailure{
			status: http.StatusServiceUnavailable, code: "service_unavailable",
			message: "realtime 请求预算初始化失败: " + trackerErr.Error(),
		}
	}
	budget := &realtimeDialBudget{tracker: tracker, limit: c.engine.Config.RequestRealAttemptLimit}
	query := chainRealtimeUpstreamQuery(req, model)
	// T325：请求级代理链路失败记忆。实时链没有 /v1 引擎的代理记忆，同一坏
	// 代理若不记录会对每个同代理候选重复真实出站；只记录已由共享隧道拨号器
	// 证明的代理链路事实，不写账户/Key/共享运行态。
	failedProxyDispatchKeys := map[string]gatewaydispatch.ProxyDispatchFailure{}
	for _, account := range candidates {
		if ctx.Err() != nil {
			break
		}
		// T329：池绑定账户与 /v1 主链同一分配门/租约修复（代理池设计
		// §7.4/§10.1）。水合候选仅可分配时直接复用；不可用/缺字段时在本请求内
		// 重新解析，解析失败按池不可用 fail-closed（禁止静默直连）。
		if c.engine.ProxyTargets != nil {
			resolvedAccount, resolveErr := c.engine.ProxyTargets.ResolveAccountProxyTarget(ctx, account)
			if resolveErr != nil {
				// 客户端只收固定 503 文案；池存储/解析细节留在结构化日志。
				c.observability.Logger().Warn("realtime_proxy_target_resolve_failed", map[string]any{
					"event": "realtime_proxy_target_resolve_failed", "accountId": account.ID,
					"providerCode": account.VendorCode, "error": resolveErr.Error(),
				}, "realtime 代理目标解析失败")
				return nil, &realtimeDialFailure{
					status:  http.StatusServiceUnavailable,
					code:    "service_unavailable",
					message: "realtime 代理目标解析失败",
				}
			}
			account = resolvedAccount
		}
		if reason := gatewaydispatch.FailedProxyDispatchReason(failedProxyDispatchKeys, account); reason != "" {
			c.observability.Logger().Warn("realtime_upstream_proxy_skipped", map[string]any{
				"event": "realtime_upstream_proxy_skipped", "accountId": account.ID,
				"providerCode": account.VendorCode, "reason": reason,
			}, "同一代理已在本请求内失败，跳过实时候选")
			continue
		}
		// 代理配置不可用（档案缺失/停用/解密失败/池当前不可分配）时禁止静默
		// 直连：该候选按代理链路失败跳过，不占并发槽、不消耗真实拨号预算。
		// /v1 链由 dispatchSingleAccount 的 proxy:configured 分支承担同一契约。
		if account.ProxyProfileUnavailable != nil && *account.ProxyProfileUnavailable {
			message := "账户绑定的代理不可用"
			if account.ProxyProfileErrorMessage != nil && strings.TrimSpace(*account.ProxyProfileErrorMessage) != "" {
				message = *account.ProxyProfileErrorMessage
			}
			c.observability.Logger().Warn("realtime_upstream_proxy_unavailable", map[string]any{
				"event": "realtime_upstream_proxy_unavailable", "accountId": account.ID,
				"providerCode": account.VendorCode, "error": message,
			}, "账户绑定的代理不可用，跳过实时候选（不直连）")
			continue
		}
		// 账户并发槽：占不到视为该候选忙，换下一候选（WS 面不做有界容量
		// 等待——会话是长连接，等待语义属下一次连接请求）。RPM 与并发同一
		// 临界区判定（AI 账户每分钟请求上限设计 §4.1：realtime 拨号受理前
		// 占槽即计数）。键位与 /v1 主链路同源：授权实例按来源账户 ID 共享
		// 并发槽与 RPM 计数（此前直接用 account.ID，授权实例 realtime 会与
		// 来源账户各记一份）。
		concurrencyID := gatewaysession.GatewayAccountConcurrencyAccountID(
			gatewaysession.GatewayAccountConcurrencyIdentityOf(account))
		slot, slotErr := c.engine.Concurrency.TryAcquireAsync(ctx, concurrencyID, account.ConcurrencyLimit,
			gatewaydispatch.AccountConcurrencyAcquireOptions{Lane: string(gatewayproto.LaneRealtime), RPMLimit: account.RPMLimit})
		if slotErr != nil {
			return nil, &realtimeDialFailure{
				status: http.StatusServiceUnavailable, code: "concurrency_read_failed",
				message: "realtime 账户并发读取失败: " + slotErr.Error(),
			}
		}
		if !slot.Acquired {
			continue
		}
		conn, dialErr := c.dialRealtimeAccount(ctx, account, query, budget)
		if dialErr == nil {
			return &realtimeUpstreamDial{conn: conn, account: account, slot: &slot}, nil
		}
		// 受理前失败：释放槽换下一候选。
		if slot.Release != nil {
			slot.Release()
		}
		if errors.Is(dialErr, errRealtimeDialBudgetExhausted) {
			// T318：预算是整请求终态（后备分组/后续候选同样受同一预算约束），
			// 按固定 503 gateway_request_attempt_limit_exhausted 渲染；未尝试
			// 的账户保持未知，不写任何账户/Key/共享运行态。
			gatewayusage.RecordGatewayRequestAttemptLimitExhaustedMetric("realtime_dial")
			c.observability.Logger().Warn("realtime_upstream_attempt_limit_exhausted", map[string]any{
				"event":     "realtime_upstream_attempt_limit_exhausted",
				"limit":     budget.limit,
				"attempts":  tracker.RealOutboundAttempts(),
				"accountId": account.ID,
			}, "realtime 请求内上游真实拨号次数已达安全上限")
			return nil, &realtimeDialFailure{
				status:  http.StatusServiceUnavailable,
				code:    "gateway_request_attempt_limit_exhausted",
				message: "请求内上游尝试次数已达安全上限，请稍后重试",
			}
		}
		logFields := map[string]any{
			"event": "realtime_upstream_dial_failed", "accountId": account.ID,
			"providerCode": account.VendorCode, "error": dialErr.Error(),
		}
		if ctx.Err() == nil {
			// 客户端取消/请求超时会让正在拨号的 net.Dialer 返回
			// *net.OpError{dial}，形状与代理主机连接失败相同；取消不是代理
			// 链路事实，不得写入请求级代理记忆。
			if proxyKind, proxyScope := gatewaydispatch.ClassifyRealtimeProxyDialError(dialErr, derefString(account.ProxyURL)); proxyKind.Attributed() {
				gatewaydispatch.RememberFailedProxyForDispatch(failedProxyDispatchKeys, account, proxyKind, proxyScope)
				logFields["proxyFailure"] = proxyKind.String()
				logFields["proxyFailureScope"] = proxyScope.String()
			}
		}
		c.observability.Logger().Warn("realtime_upstream_dial_failed", logFields, "realtime 上游拨号失败（受理前，换下一候选）")
	}
	return nil, &realtimeDialFailure{
		status:  http.StatusServiceUnavailable,
		code:    "upstream_unavailable",
		message: "realtime 上游暂不可用（候选已耗尽）",
	}
}

// dialRealtimeAccount 拨号一个账户的上游 WS：wss://<base>/v1/realtime（http
// 基址换 ws scheme），Bearer 账户凭据，代理沿账户 ProxyURL，拨号取消跟随
// 请求上下文（客户端放弃升级时中止受理前等待）。目标 URL 构造失败属于
// 未出站出口，不消耗请求级真实拨号预算；真实 DialContext 前才 check-and-
// increment（T318）。
func (c *gatewayChain) dialRealtimeAccount(ctx context.Context, account gatewaydispatch.AccountCandidate, query url.Values, budget *realtimeDialBudget) (*websocket.Conn, error) {
	target, urlErr := chainRealtimeUpstreamURL(account.BaseURL, query)
	if urlErr != nil {
		return nil, urlErr
	}
	// 代理配置非法属于未出站失败：在预算 check-and-increment 之前返回，避免
	// 消耗请求级真实拨号预算（与目标 URL 构造失败同口径）。
	proxyDial, proxyErr := chainRealtimeProxyDialContext(derefString(account.ProxyURL))
	if proxyErr != nil {
		return nil, proxyErr
	}
	dialer := &websocket.Dialer{
		HandshakeTimeout: realtimeUpstreamHandshakeTimeout,
		// 代理隧道由共享 dialer 在拨号层建立（CONNECT/SOCKS5），gorilla 只负责
		// 目标 WS/TLS 握手；不再使用 gorilla 的 Proxy 路径（T327）。
		NetDialContext: proxyDial,
	}
	if budgetErr := budget.tryConsume(); budgetErr != nil {
		return nil, budgetErr
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+strings.TrimSpace(account.APIKey))
	// 代理建立 + 目标 WS/TLS 握手共享同一个受理前握手预算；gorilla 的
	// HandshakeTimeout 只覆盖 NetDialContext 返回后的目标握手，不能把两段
	// 串行等待叠加成 2×20s。
	dialCtx := ctx
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > realtimeUpstreamHandshakeTimeout {
		var cancel context.CancelFunc
		dialCtx, cancel = context.WithTimeout(ctx, realtimeUpstreamHandshakeTimeout)
		defer cancel()
	}
	conn, response, err := dialer.DialContext(dialCtx, target, header)
	if err != nil {
		if response != nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		return nil, err
	}
	return conn, nil
}

// chainRealtimeProxyDialContext 把账户 ProxyURL 适配为 gorilla Dialer 的
// NetDialContext（空串=直连；非法/不支持的 scheme 返回本地配置错误，禁止
// 静默回退直连）。隧道建立在共享 upstreamhttp dialer 上，能力与 /v1 对齐：
// http/https 走 CONNECT（https 代理带 TLS 握手），socks5 本地解析目标，
// socks5h 保留远端 DNS；CONNECT 数字状态码由该 dialer 直接保留（含空/
// 非标准 reason phrase），错误按 ProxyHostDialError / ProxyTLSHandshakeError /
// ProxyConnectRequestError / ProxyConnectStatusError 与 SOCKS5* 类型返回，
// 供 ClassifyRealtimeProxyDialError 复用共享归因（T327）。
func chainRealtimeProxyDialContext(proxyURL string) (func(context.Context, string, string) (net.Conn, error), error) {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return nil, nil
	}
	parsed, err := sharedupstreamhttp.ParseProxyURL(trimmed)
	if err != nil {
		// A bound but malformed/unsupported proxy must never silently fall back
		// to a direct connection (same contract as the /v1 transport). Surface
		// the local configuration error before the dial budget is consumed.
		return nil, fmt.Errorf("realtime proxy URL invalid: %w", err)
	}
	dialContext, err := sharedupstreamhttp.NewProxyTunnelDialContext(parsed, sharedupstreamhttp.ProxyTunnelDialerOptions{
		// 代理建立（TCP/TLS/CONNECT）与 gorilla 的目标 WS 握手各自受限，避免
		// 代理黑洞在 HandshakeTimeout 生效前无限挂起（T327 复审 P2）。
		ConnectTimeout: realtimeUpstreamHandshakeTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("realtime proxy URL invalid: %w", err)
	}
	return dialContext, nil
}

// chainRealtimeUpstreamURL 构造上游 WS URL：/realtime opPath 与 base_url 按
// v2 契约直拼（R1：版本根由 base_url 自带，如 openai 族 https://host/v1；
// 拼接走 gatewayopenai.BuildUpstreamURL → 共享 upstreamenvelope.JoinUpstreamURL，
// 原依赖 openai 归一补 /v1 的行为随 v2 删除），再把 scheme 换成 ws 族。
func chainRealtimeUpstreamURL(baseURL string, query url.Values) (string, error) {
	suffix := "/realtime"
	if encoded := query.Encode(); encoded != "" {
		suffix += "?" + encoded
	}
	httpURL, err := gatewayopenai.BuildUpstreamURL(baseURL, suffix)
	if err != nil {
		return "", err
	}
	switch {
	case strings.HasPrefix(httpURL, "https://"):
		return "wss://" + strings.TrimPrefix(httpURL, "https://"), nil
	case strings.HasPrefix(httpURL, "http://"):
		return "ws://" + strings.TrimPrefix(httpURL, "http://"), nil
	default:
		// 基址未带 scheme（测试直连形态）按 ws 处理。
		return "ws://" + strings.TrimPrefix(httpURL, "//"), nil
	}
}

// runRealtimeBridge 运行双向泵直到任一侧断开或生命周期截止（设计 §3），
// 终态把断开原因与会话结束时刻写回 session。
func (c *gatewayChain) runRealtimeBridge(session *realtimeSession) {
	bridge := newRealtimeBridge(session)
	// panic-safe 兜底：主循环 panic（由链入口 kernel recover 捕获）时确保泵
	// 退出与双侧连接关闭；正常路径所有退出分支已调用 shutdown，closeOnce
	// 幂等使本 defer 无副作用。
	defer bridge.shutdown("bridge_panic", websocket.CloseAbnormalClosure, "realtime bridge panic")
	bridge.run()
	session.closeReason = bridge.closeReason
	session.closedAt = time.Now()
}

// realtimeBridge 是双向泵 + 生命周期管理的内部载体。
type realtimeBridge struct {
	session     *realtimeSession
	closeOnce   sync.Once
	closeReason string
	done        chan struct{}

	// 双侧写互斥（gorilla Conn 单写者约束：数据帧、ping、close 都经此）。
	clientWriteMu   sync.Mutex
	upstreamWriteMu sync.Mutex

	pingMisses int64
}

func newRealtimeBridge(session *realtimeSession) *realtimeBridge {
	return &realtimeBridge{session: session, done: make(chan struct{})}
}

// realtimeReadResult 是泵读循环的一帧产物。
type realtimeReadResult struct {
	messageType int
	payload     []byte
	err         error
}

// run 阻塞直到会话终态。泵结构：
//   - goroutine A：上游→客户端转发（含 usage 观测器）
//   - goroutine B：客户端读循环（结果经 channel 回主循环）
//   - 主循环：客户端→上游转发 + ping/pong 保活（20s / 3 次未 pong）
//   - 定时器：最大会话时长（到期 close 1000，设计 §3）
func (b *realtimeBridge) run() {
	s := b.session
	// 初始读截止：空闲超时双向生效（任意一帧续期）。
	_ = s.client.SetReadDeadline(time.Now().Add(s.idleTimeout))
	_ = s.upstream.SetReadDeadline(time.Now().Add(s.idleTimeout))
	s.client.SetPongHandler(func(string) error {
		atomic.StoreInt64(&b.pingMisses, 0)
		return s.client.SetReadDeadline(time.Now().Add(s.idleTimeout))
	})

	upstreamDone := make(chan struct{})
	go func() {
		defer close(upstreamDone)
		b.pumpUpstreamToClient()
	}()
	clientReads := make(chan realtimeReadResult)
	go b.readClientLoop(clientReads)
	pingTicker := time.NewTicker(realtimePingInterval)
	defer pingTicker.Stop()
	maxSessionTimer := time.AfterFunc(s.maxSession, func() {
		b.shutdown("max_session", websocket.CloseNormalClosure, "realtime 最大会话时长已到")
	})
	defer maxSessionTimer.Stop()

	for {
		select {
		case <-b.done:
			b.shutdown("", realtimeCloseCodeOf(b.closeReason), "")
			<-upstreamDone
			return
		case <-pingTicker.C:
			b.sendClientPing()
			// 异步续租，避免 Redis 抖动阻塞帧转发；失败由短 TTL 兜底。
			if s.connections != nil {
				go s.connections.refresh(s.apiKeyID, s.connectionToken)
			}
			// 账户并发槽是租约模型（90s），长连接随 ping 周期续租；断开/进程
			// 退出后槽在租约到期时自动回收。
			if s.concurrencySlot != nil && s.concurrencySlot.Refresh != nil {
				safego.Go("juhe-ai-gateway.realtimeSlotRefresh", s.concurrencySlot.Refresh)
			}
		case result := <-clientReads:
			if result.err != nil {
				if isRealtimeTimeoutError(result.err) {
					b.shutdown("idle_timeout", websocket.CloseGoingAway, "realtime 空闲超时")
				} else {
					code, _ := realtimeCloseErrorOf(result.err)
					b.shutdown("client_closed", code, "")
				}
				<-upstreamDone
				return
			}
			_ = s.client.SetReadDeadline(time.Now().Add(s.idleTimeout))
			b.upstreamWriteMu.Lock()
			writeErr := s.upstream.WriteMessage(result.messageType, result.payload)
			b.upstreamWriteMu.Unlock()
			if writeErr != nil {
				b.shutdown("upstream_write_failed", websocket.CloseNormalClosure, "")
				<-upstreamDone
				return
			}
		}
	}
}

// readClientLoop 持续读客户端帧并投递结果 channel（错误即退出循环）。
func (b *realtimeBridge) readClientLoop(out chan<- realtimeReadResult) {
	s := b.session
	for {
		messageType, payload, err := s.client.ReadMessage()
		select {
		case out <- realtimeReadResult{messageType: messageType, payload: payload, err: err}:
		case <-b.done:
			return
		}
		if err != nil {
			return
		}
	}
}

// pumpUpstreamToClient 转发上游→客户端帧并旁路观测 usage。上游断开（含
// close_after_established 场景）时把 close 帧语义通知客户端后退出。
func (b *realtimeBridge) pumpUpstreamToClient() {
	s := b.session
	for {
		messageType, payload, err := s.upstream.ReadMessage()
		if err != nil {
			// 与客户端侧对称：读超时（空闲 deadline 到达）记 idle_timeout，
			// 其余读错误按上游 close 语义收尾。
			if isRealtimeTimeoutError(err) {
				b.shutdown("idle_timeout", websocket.CloseGoingAway, "realtime 空闲超时")
			} else {
				closeCode, closeText := realtimeCloseErrorOf(err)
				b.shutdown("upstream_closed", closeCode, closeText)
			}
			return
		}
		_ = s.upstream.SetReadDeadline(time.Now().Add(s.idleTimeout))
		s.usage.observe(messageType, payload)
		b.clientWriteMu.Lock()
		writeErr := s.client.WriteMessage(messageType, payload)
		b.clientWriteMu.Unlock()
		if writeErr != nil {
			b.shutdown("client_write_failed", websocket.CloseGoingAway, "")
			return
		}
	}
}

// sendClientPing 发一轮保活 ping；连续 realtimePingMissLimit 次未 pong 断开
// （pong handler 归零计数）。写失败按客户端断开收尾。
func (b *realtimeBridge) sendClientPing() {
	s := b.session
	misses := atomic.AddInt64(&b.pingMisses, 1)
	b.clientWriteMu.Lock()
	err := s.client.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
	b.clientWriteMu.Unlock()
	if err != nil {
		b.shutdown("client_write_failed", websocket.CloseGoingAway, "")
		return
	}
	if misses >= realtimePingMissLimit {
		b.shutdown("ping_timeout", websocket.CloseGoingAway, "realtime ping 无响应超时")
	}
}

// shutdown 幂等收尾：记录断开原因（空原因保留既有值）并双向 close——
// close 帧 + 连接关闭，两侧泵的后续读写随即错误退出。
func (b *realtimeBridge) shutdown(reason string, code int, text string) {
	b.closeOnce.Do(func() {
		if reason != "" {
			b.closeReason = reason
		}
		close(b.done)
		s := b.session
		if code <= 0 {
			code = websocket.CloseNormalClosure
		}
		deadline := time.Now().Add(time.Second)
		b.clientWriteMu.Lock()
		_ = s.client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, text), deadline)
		b.clientWriteMu.Unlock()
		b.upstreamWriteMu.Lock()
		_ = s.upstream.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, text), deadline)
		b.upstreamWriteMu.Unlock()
		_ = s.client.Close()
		_ = s.upstream.Close()
	})
}

// realtimeCloseCodeOf 归一断开原因到 close code（max_session 用 1000——设计
// §3；其余按语义就近）。
func realtimeCloseCodeOf(reason string) int {
	switch reason {
	case "idle_timeout", "ping_timeout":
		return websocket.CloseGoingAway
	default:
		return websocket.CloseNormalClosure
	}
}

// realtimeCloseErrorOf 从 gorilla 读错误提取 close 帧 code/text（非 close 错
// 误返回 1000/空——只进审计元数据，不影响转发语义）。
func realtimeCloseErrorOf(err error) (int, string) {
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		return closeErr.Code, closeErr.Text
	}
	return websocket.CloseNormalClosure, ""
}

// isRealtimeTimeoutError 报告读错误是否空闲超时（deadline 到达）。
func isRealtimeTimeoutError(err error) bool {
	return errors.Is(err, os.ErrDeadlineExceeded) || strings.Contains(err.Error(), "i/o timeout")
}

// resolveRealtimeIdentity 认证二选一（Bearer 优先）：Bearer 走 preauth 全套
// （运行时 + IP 黑名单 + 用户请求限流）；?token= 先 Verify（model 一致性），
// 按 api_key_id 解析运行时后预设 req.Runtime 再过同一 preauth 守卫（镜像
// Bearer 路径的来源保护与限流消费）。
func (c *gatewayChain) resolveRealtimeIdentity(ctx context.Context, req *gatewaypreauth.GatewayRequest, res *gatewaypreauth.TrackingWriter, model string) (*gatewayruntimecache.GatewayRuntime, string, *realtimePrepareFailure) {
	if authorization := strings.TrimSpace(req.Header("authorization")); authorization != "" {
		// Bearer 路径：完整 preauth 管道（失败响应由管道内渲染）。
		if err := c.preauth.PreResolveGatewayRuntime(ctx, res, req, func() {}); err != nil {
			c.handleOrchestratorError(err, req, res, c.preauth.NowMs(), "GET /v1/realtime")
			return nil, "", &realtimePrepareFailure{status: res.StatusCode()}
		}
		if res.HeadersSent() || writableEndedOf(res) {
			return nil, "", &realtimePrepareFailure{status: res.StatusCode()}
		}
		return reqRuntimeOf(req), "bearer", nil
	}
	// ephemeral token 路径（浏览器形态：WS 无自定义头能力）。
	if c.realtimeTokens == nil {
		c.renderRealtimeError(res, http.StatusServiceUnavailable, "realtime token 服务未装配（需要 redis 运行态驱动）", "invalid_request_error", "service_unavailable")
		return nil, "", &realtimePrepareFailure{status: http.StatusServiceUnavailable}
	}
	token := chainRealtimeQueryParam(req, realtimeTokenQueryParam)
	if token == "" {
		// DD-A3：缺 token 与 Bearer 缺失同型，计入 preauth 认证前熔断。
		if blocked, failure := c.recordRealtimeTokenPreAuthFailure(ctx, req, res, "", gatewaypreauth.PreAuthFailureMissingBearerToken); blocked || failure != nil {
			return nil, "", failure
		}
		c.renderRealtimeError(res, http.StatusUnauthorized, "缺少访问令牌", "invalid_request_error", "invalid_api_key")
		return nil, "", &realtimePrepareFailure{status: http.StatusUnauthorized}
	}
	verify, err := c.realtimeTokens.Verify(ctx, token, model)
	if err != nil {
		// DD-A3：无效/过期 token 与 Bearer 无效 API Key 同型（invalid_api_key，
		// specific 键沿 token 指纹 + spray 键沿来源 IP），计入 preauth 认证前
		// 熔断；ErrModelMismatch（token 签名有效）与基础设施错误不计。
		if errors.Is(err, realtimetoken.ErrInvalidToken) {
			if blocked, failure := c.recordRealtimeTokenPreAuthFailure(ctx, req, res, token, gatewaypreauth.PreAuthFailureInvalidAPIKey); blocked || failure != nil {
				return nil, "", failure
			}
		}
		switch {
		case errors.Is(err, realtimetoken.ErrInvalidToken):
			c.renderRealtimeError(res, http.StatusUnauthorized, "realtime token 无效或已过期", "invalid_request_error", "invalid_realtime_token")
		case errors.Is(err, realtimetoken.ErrModelMismatch):
			c.renderRealtimeError(res, http.StatusForbidden, "realtime token 与请求模型不一致", "invalid_request_error", "realtime_token_model_mismatch")
		default:
			c.renderRealtimeError(res, http.StatusServiceUnavailable, "realtime token 校验失败", "invalid_request_error", "service_unavailable")
		}
		return nil, "", &realtimePrepareFailure{status: res.StatusCode()}
	}
	if c.cache == nil {
		c.renderRealtimeError(res, http.StatusServiceUnavailable, "realtime 运行时缓存未装配", "invalid_request_error", "service_unavailable")
		return nil, "", &realtimePrepareFailure{status: http.StatusServiceUnavailable}
	}
	runtime, err := c.cache.ReadGatewayRuntimeByAPIKeyIDAsync(ctx, verify.APIKeyID)
	if err != nil {
		// 时间计划闸门（时间计划闸门与账户状态解耦设计 §5.2）：token 绑定的
		// Key 有效但当前不在可用时段，返回可区分的 401。
		if errors.Is(err, gatewayruntimecache.ErrAPIKeyOutsideSchedule) {
			c.renderRealtimeError(res, http.StatusUnauthorized, "API Key 当前不在可用时段", "invalid_request_error", "api_key_outside_schedule")
			return nil, "", &realtimePrepareFailure{status: http.StatusUnauthorized}
		}
		c.handleOrchestratorError(err, req, res, c.preauth.NowMs(), "GET /v1/realtime")
		return nil, "", &realtimePrepareFailure{status: res.StatusCode()}
	}
	if runtime.APIKey == nil {
		c.renderRealtimeError(res, http.StatusUnauthorized, "realtime token 绑定的 API Key 不可用", "invalid_request_error", "invalid_api_key")
		return nil, "", &realtimePrepareFailure{status: http.StatusUnauthorized}
	}
	// 预设运行时后走同一 preauth 守卫：ResolveGatewayRuntimeAsync 对已解析请
	// 求直接复用 req.Runtime，IP 黑名单与用户请求限流照常消费。
	req.Runtime = &runtime
	if err := c.preauth.PreResolveGatewayRuntime(ctx, res, req, func() {}); err != nil {
		c.handleOrchestratorError(err, req, res, c.preauth.NowMs(), "GET /v1/realtime")
		return nil, "", &realtimePrepareFailure{status: res.StatusCode()}
	}
	if res.HeadersSent() || writableEndedOf(res) {
		return nil, "", &realtimePrepareFailure{status: res.StatusCode()}
	}
	return reqRuntimeOf(req), "token", nil
}

// recordRealtimeTokenPreAuthFailure 把 ?token= 认证失败计入 preauth 认证前熔
// 断（DD-A3）：复用 gatewayclientip 失败计数 API（preauth.Circuits），reason
// 与 Bearer 面同款口径——缺 token 记 missing_bearer_token（进 :missing 臂），
// 无效 token 记 invalid_api_key 并合成 "Bearer <token>" 使 specific 键沿
// token 指纹、spray 键沿来源 IP 聚合；阈值与封禁语义沿用现有 specific/spray
// 常量，不新造黑名单。blocked 时渲染 realtime 面 429（熔断文案/
// Retry-After/Connection: close 与 preauth sendPreAuthCircuitResponse 同
// 口径，DD3-D3）并返回 true；记录故障按
// preauth 管道同款语义经 handleOrchestratorError 向上传播。
func (c *gatewayChain) recordRealtimeTokenPreAuthFailure(ctx context.Context, req *gatewaypreauth.GatewayRequest, res *gatewaypreauth.TrackingWriter, token string, reason gatewaypreauth.PreAuthFailureReason) (bool, *realtimePrepareFailure) {
	clientIP, _ := gatewaypreauth.ExtractClientIP(req)
	authorization := ""
	if token != "" {
		authorization = "Bearer " + token
	}
	decision, err := c.preauth.Circuits.RecordPreAuthFailure(ctx, gatewaypreauth.PreAuthFailureInput{
		ClientIP:      clientIP,
		Authorization: authorization,
		Reason:        reason,
	})
	if err != nil {
		c.handleOrchestratorError(err, req, res, c.preauth.NowMs(), "GET /v1/realtime")
		return false, &realtimePrepareFailure{status: res.StatusCode()}
	}
	if decision.Blocked {
		if decision.RetryAfterSeconds != nil && !res.HeadersSent() {
			res.Header().Set("Retry-After", fmt.Sprintf("%d", *decision.RetryAfterSeconds))
		}
		// DD3-D3：429 熔断响应补 Connection: close——与主链
		// sendPreAuthCircuitResponse 前的 prepareEarlyAuthFailureResponse
		// （preauth.go:306-310）同型守卫。
		if !res.HeadersSent() {
			res.Header().Set("Connection", "close")
		}
		c.renderRealtimeError(res, http.StatusTooManyRequests, "当前来源短时间认证失败过多，请稍后重试", "rate_limit_exceeded", "client_ip_pre_auth_circuit_open")
		return true, &realtimePrepareFailure{status: http.StatusTooManyRequests}
	}
	return false, nil
}

// reqRuntimeOf 投影 preauth 解析出的运行时（nil 安全的快照拷贝）。
func reqRuntimeOf(req *gatewaypreauth.GatewayRequest) *gatewayruntimecache.GatewayRuntime {
	if req == nil || req.Runtime == nil {
		return nil
	}
	runtime := *req.Runtime
	return &runtime
}

// realtimeSessionCandidates 解析 realtime 候选账户：优先 runtime 快照（选择
// 分组的派发集；动态路由策略为空集），为空时回退按分组模型感知加载；然后
// 按显式域前门、realtime_session endpoint mode（非空词表须包含；空=无约束，
// 沿 images/video 同款 opt-in 语义）、支持项声明（exact/prefix 经
// accountmodel.Resolve 命中；realtime 不进入映射矩阵）与可用 Bearer 凭据
// （api_key 账户——oauth 账户的活期 access token 由引擎刷新面持有，WS 首版
// 不经该面）过滤。顺序保持选择器产出（priority 升序）。
func (c *gatewayChain) realtimeSessionCandidates(ctx context.Context, runtime *gatewayruntimecache.GatewayRuntime, model string) []gatewaydispatch.AccountCandidate {
	accounts := runtime.Accounts
	if len(accounts) == 0 && runtime.APIKey != nil && runtime.APIKey.SelectedGroupID != "" {
		if loaded, err := c.cache.ListCachedOpenAIAccountsForGroupAsync(ctx, runtime.APIKey.SelectedGroupID,
			runtime.APIKey.SystemAccountID, gatewayruntimecache.CachedOpenAIAccountsForGroupOptions{
				RequestedModel: model,
			}); err == nil {
			accounts = loaded
		} else {
			c.observability.Logger().Warn("realtime_candidate_reload_failed", map[string]any{
				"event": "realtime_candidate_reload_failed", "error": err.Error(),
			}, "realtime 候选账户回退加载失败")
		}
	}
	// 显式域前门（AI账户上游接口能力设计 §4，与派发候选域闸门同语义）：
	// realtime 请求域=audio（realtime_session ∈ audio lane），账户能力域
	// ≠ audio 直接出候选（等价 capability_domain_mismatch 拒绝，本面无逐账
	// 户审计清单）。chat 账户运行时归一恒非空仍被下方 mode 过滤拒绝——账户
	// 声明 opt-in 语义保留，域门是显式前门：五域退役后 audio 账户不声明
	// modes，仅靠 mode 过滤无法区分「audio 无声明」与「chat 有其他声明」。
	requestDomain := gatewaypreauth.CapabilityDomainForEndpointMode(gatewaypreauth.EndpointModeRealtimeSession)
	out := make([]gatewaydispatch.AccountCandidate, 0, len(accounts))
	for _, account := range accounts {
		if requestDomain != "" && gatewaydispatch.AccountCapabilityDomain(account) != requestDomain {
			continue
		}
		if len(account.SupportedEndpointModes) > 0 &&
			!containsTrimmedString(account.SupportedEndpointModes, gatewaypreauth.EndpointModeRealtimeSession) {
			continue
		}
		// 支持项声明（exact/prefix）：realtime 不进入映射矩阵，family 传
		// "realtime" 使 accountmodel.Resolve 只看支持项；无 exact 锚点的纯
		// 通配账户由 Resolve 的锚点守卫整体跳过（与 §8 声明口径一致）。
		if _, resolved := accountmodel.Resolve(model, "realtime", account.SupportedModels, account.SupportedPatterns, nil); !resolved {
			continue
		}
		if strings.TrimSpace(account.APIKey) == "" {
			continue
		}
		out = append(out, account)
	}
	return out
}

// containsTrimmedString 报告 values 是否含 trimmed 精确匹配项。
func containsTrimmedString(values []string, target string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

// chainRealtimeDeclarationGroupIDs 把 API Key 的 active 分组绑定展开为声明
// 可见性判定输入（与 gatewayrouting.declarationGroupIDs 同口径）：标准组取
// 分组本身，超级组展开 enabled 成员组；非 active 绑定不贡献。
func chainRealtimeDeclarationGroupIDs(apiKey *gatewayruntimecache.GatewayAPIKeyRow) []string {
	if apiKey == nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(apiKey.GroupBindings))
	appendGroup := func(groupID string) {
		groupID = strings.TrimSpace(groupID)
		if groupID == "" || seen[groupID] {
			return
		}
		seen[groupID] = true
		out = append(out, groupID)
	}
	for _, binding := range apiKey.GroupBindings {
		if binding.Status != gatewayrouting.RowStatusActive {
			continue
		}
		if binding.GroupKind == "super" {
			for _, memberID := range binding.MemberGroupIDs {
				appendGroup(memberID)
			}
			continue
		}
		appendGroup(binding.GroupID)
	}
	return out
}

// realtimeModelDeclared 按《自定义模型与模型映射设计》§8 的可见声明口径判定
// 请求名是否被调用方可见的 audio 域账户支持项（exact/prefix）声明。realtime
// 不进入映射矩阵：source family 固定 "realtime" 使 Declares 忽略映射行。
// selector 未装配或装载失败返回 error，由调用方 fail-closed 503。
func (c *gatewayChain) realtimeModelDeclared(ctx context.Context, apiKey *gatewayruntimecache.GatewayAPIKeyRow, model string) (bool, error) {
	if c.accountSelector == nil {
		return false, errors.New("realtime 声明可见性判定缺少账户选择器")
	}
	if apiKey == nil {
		return false, errors.New("realtime 声明可见性判定缺少 API Key 身份")
	}
	set, err := c.accountSelector.loadVisibleDeclarationSet(ctx, apiKey.SystemAccountID, chainRealtimeDeclarationGroupIDs(apiKey))
	if err != nil {
		return false, err
	}
	return set.declares(model, "realtime", gatewaypreauth.CapabilityDomainAudio), nil
}

// resolveRealtimeCatalogModel 解析 realtime 目录行（active + realtime 协议；
// 沿 chain_chat 的 openai 聚合目录消费先例——自定义行 + 子供应商内置行）。
// C284 起仅服务终态 audio token 计价与元数据，不构成模型门禁；返回 nil 由
// 调用方按“无目录价/元数据”降级，不拒绝会话。
func (c *gatewayChain) resolveRealtimeCatalogModel(ctx context.Context, systemAccountID, model string) *gatewayruntimecache.ProviderModelCatalogItem {
	if c.cache == nil {
		return nil
	}
	// 目录按 vendor_code 维度读取（供应商与上游协议面重构设计 §3）：realtime
	// 账户只属于 gpt vendor；openai 兼容供应商已退役，旧 openai 聚合键不再有
	// 任何目录行，继续按协议码读取会让所有 realtime 会话失去计价/元数据行。
	items, err := c.cache.ListCachedProviderModelCatalogAsync(ctx, gatewayruntimecache.ModelCatalogListOptions{
		ProviderCode:    "gpt",
		IncludeUnpriced: true,
	})
	if err != nil {
		return nil
	}
	for index := range items {
		if items[index].Model != model || items[index].Status != "active" {
			continue
		}
		if !containsTrimmedString(items[index].SupportedAPIProtocols, "realtime") {
			continue
		}
		item := items[index]
		return &item
	}
	return nil
}

// chainRealtimeRequestModel 从升级请求查询串取 model（?model=；设计 §2）。
func chainRealtimeRequestModel(req *gatewaypreauth.GatewayRequest) string {
	return strings.TrimSpace(chainRealtimeQueryParam(req, realtimeModelQueryParam))
}

// chainRealtimeQueryParam 从请求解析首个同名查询参数（req.HTTP.URL 优先，
// PathAndQuery 手工解析兜底）。
func chainRealtimeQueryParam(req *gatewaypreauth.GatewayRequest, name string) string {
	if req == nil {
		return ""
	}
	if req.HTTP != nil && req.HTTP.URL != nil {
		if values, ok := req.HTTP.URL.Query()[name]; ok && len(values) > 0 {
			return values[0]
		}
	}
	pathAndQuery := req.PathAndQuery()
	index := strings.Index(pathAndQuery, "?")
	if index < 0 {
		return ""
	}
	for _, pair := range strings.Split(pathAndQuery[index+1:], "&") {
		key, value := pair, ""
		if eq := strings.Index(pair, "="); eq >= 0 {
			key, value = pair[:eq], pair[eq+1:]
		}
		if key != name {
			continue
		}
		if decoded, err := url.QueryUnescape(value); err == nil {
			return decoded
		}
		return value
	}
	return ""
}

// chainRealtimeUpstreamQuery 构造上游查询串：model 固定为解析模型；除 token
// （网关认证参数不得外泄上游）外的其余查询参数透传——透传代理语义（设计
// §2：网关不改写客户端的上游参数形态；mock 场景参数同通道）。
func chainRealtimeUpstreamQuery(req *gatewaypreauth.GatewayRequest, model string) url.Values {
	query := url.Values{}
	if req.HTTP != nil && req.HTTP.URL != nil {
		for name, values := range req.HTTP.URL.Query() {
			if name == realtimeTokenQueryParam {
				continue
			}
			for _, value := range values {
				query.Add(name, value)
			}
		}
	}
	query.Set(realtimeModelQueryParam, model)
	return query
}

// renderRealtimeError 渲染 OpenAI 形态错误包（沿签发面错误形态）。
func (c *gatewayChain) renderRealtimeError(res *gatewaypreauth.TrackingWriter, status int, message, errorType, code string) {
	if res.HeadersSent() || res.WritableEnded() {
		return
	}
	kernel.WriteJSON(res, status, map[string]any{
		"error": map[string]any{"message": message, "type": errorType, "code": code},
	})
}

// finalizeRealtimeUpgradeAudit 收口审计：会话元数据（模型/账户/时长/断开原
// 因/usage 事件数，无内容——设计 §1 零存储）+ 状态码 Finalize。session 为
// nil 表示 prepare 阶段失败（错误响应已渲染）；升级成功后 TrackingWriter
// 记录 gorilla 写出的 101。
func (c *gatewayChain) finalizeRealtimeUpgradeAudit(capture gatewaypreauth.AuditCaptureContext, req *gatewaypreauth.GatewayRequest, res *gatewaypreauth.TrackingWriter, session *realtimeSession) {
	if capture == nil {
		return
	}
	if session != nil {
		capture.AddGatewayMetadata("realtime_session", map[string]any{
			"model":         session.model,
			"accountId":     session.account.ID,
			"providerCode":  session.account.VendorCode,
			"authSource":    session.authSource,
			"durationMs":    session.usageDurationMs(),
			"closeReason":   session.closeReason,
			"usageEvents":   session.usage.usageEvents,
			"audioInTokens": session.usage.inputAudioTokens,
			"audioOutTkns":  session.usage.outputAudioTokens,
		})
	}
	status := res.StatusCode()
	success := status == http.StatusSwitchingProtocols || (status >= http.StatusOK && status < http.StatusBadRequest)
	capture.Finalize(gatewaypreauth.AuditFinalizeInput{
		Success:    success,
		Outcome:    chainRealtimeSecretsAuditOutcomeOf(status),
		StatusCode: status,
	})
}

// chainRealtimeSecretsAuditOutcomeOf 归一 realtime 面状态码到审计 Outcome
// 词表（签发短路面已删审计；会话收尾是真实上游流量仍落审计，4xx/5xx 统一
// gateway_failed）。
func chainRealtimeSecretsAuditOutcomeOf(status int) gatewayusage.AuditOutcome {
	if status >= http.StatusOK && status < http.StatusBadRequest {
		return gatewayusage.AuditOutcomeSuccess
	}
	return gatewayusage.AuditOutcomeGatewayFailed
}

// enqueueRealtimeTerminalUsage 终态落账（设计 §5）：endpoint=/v1/realtime、
// audio token 计量、text token 仅目录行有文本价时同报（当前 realtime 行无文
// 本价——契约 §4.4 不编造）；无 usage 事件（空会话）0 计费 + usage_missing。
// 经直投 usage 链（c.finalizationUsage 即 directUsageRecorder，沿 media job
// enqueueMediaJobTerminalUsage 先例）；cost 经同步定价面（目录 audio 单价）。
func (c *gatewayChain) enqueueRealtimeTerminalUsage(session *realtimeSession) {
	if c.finalizationUsage == nil {
		return
	}
	statusCode := http.StatusOK
	input := gatewayusage.UsageRecordInput{
		TraceID:       session.traceID,
		TrafficSource: gatewayTrafficSource,
		// 身份维度对齐既有 usage 记录约定（SystemAccountID 取 API Key 属
		// 主，AccountOwnerSystemAccountID 取账户行属主）。
		SystemAccountID:             session.systemAccount,
		APIKeyID:                    session.apiKeyID,
		AccountID:                   session.account.ID,
		AccountOwnerSystemAccountID: session.account.AccountOwnerSystemAccountID,
		Endpoint:                    realtimeUsageEndpoint,
		// ProviderCode 投影位承载 vendor 身份（供应商与上游协议面重构设计
		// §1.1/§2.1 切片；usage 行表列改造属后续 usage 列切片），同步计价目录
		// 同键查找。
		ProviderCode:              session.account.VendorCode,
		ProviderProtocolProfileID: session.account.ProviderProtocolProfileID,
		Model:                     session.model,
		UpstreamModel:             session.model,
		StatusCode:                &statusCode,
		Success:                   true,
		RequestSnapshot: map[string]any{
			"authSource":     session.authSource,
			"closeReason":    session.closeReason,
			"usageEvents":    session.usage.usageEvents,
			"sessionSeconds": session.usageSessionSeconds(),
		},
	}
	// 记账 scope 五元组：分组字段来自运行时 GroupAccess，账户字段来自候选
	// 行（归一化由 spool 链 NormalizeUsageRecordInput 完整性规则兜底）。
	if session.runtime != nil && session.runtime.GroupAccess != nil {
		access := session.runtime.GroupAccess
		input.GroupID = session.groupID
		input.GroupOwnerSystemAccountID = access.GroupOwnerSystemAccountID
		input.GroupAccessType = access.GroupAccessType
		input.GroupAuthorizationID = derefString(access.GroupAuthorizationID)
		input.GroupAuthorizationSourceType = derefString(access.GroupAuthorizationSourceType)
		input.GroupAuthorizationSourceTeamID = derefString(access.GroupAuthorizationSourceTeamID)
	}
	input.AccountAccessType = session.account.AccountAccessType
	input.AccountAuthorizationID = derefString(session.account.AccountAuthorizationID)
	input.AccountAuthorizationSourceType = derefString(session.account.AccountAuthorizationSourceType)
	input.AccountAuthorizationSourceTeamID = derefString(session.account.AccountAuthorizationSourceTeamID)

	if session.usage.usageEvents > 0 {
		inputAudio := int(session.usage.inputAudioTokens)
		outputAudio := int(session.usage.outputAudioTokens)
		input.InputAudioTokens = &inputAudio
		input.OutputAudioTokens = &outputAudio
		// text token 仅目录行有文本价时同报（任务约束；当前 realtime 行无
		// 文本价，维度留空不虚计）。
		if item := session.catalogItem; item != nil && (item.InputUsdPer1M != nil || item.OutputUsdPer1M != nil) {
			inputText := int(session.usage.inputTextTokens)
			outputText := int(session.usage.outputTextTokens)
			input.InputTokens = &inputText
			input.OutputTokens = &outputText
		}
		if c.finalizationPricing != nil {
			facts := c.finalizationPricing.ResolvePricing(gatewayusage.PricingCostInput{
				// vendor 身份（与上方 usage 行 ProviderCode 同值源）。
				ProviderCode:      session.account.VendorCode,
				SystemAccountID:   session.systemAccount,
				Model:             session.model,
				InputAudioTokens:  input.InputAudioTokens,
				OutputAudioTokens: input.OutputAudioTokens,
				InputTokens:       input.InputTokens,
				OutputTokens:      input.OutputTokens,
			})
			if input.PricingModel == "" {
				input.PricingModel = facts.PricingModel
			}
			input.PricingStatus = facts.PricingStatus
			input.PricingStatusReason = facts.PricingStatusReason
			// resolver 对 unpriced/catalog_error/free 都给出明确金额（0），
			// 直接落库；nil 只表示没有可结算行项。
			if facts.CostUsd != nil {
				value := *facts.CostUsd
				input.CostUsd = &value
			}
		}
	} else {
		input.UsageMissing = true
	}
	if duration := session.usageDurationMs(); duration != nil {
		input.DurationMs = duration
	}
	if err := c.finalizationUsage.EnqueueUsageRecord(gatewayusage.Ctx(session.ctx), input); err != nil {
		c.observability.Logger().Warn("realtime_usage_enqueue_failed", map[string]any{
			"event": "realtime_usage_enqueue_failed", "traceId": session.traceID, "error": err.Error(),
		}, "realtime 终态用量记录入队失败")
	}
}

// usageDurationMs 会话时长（受理 → 终态）。
func (s *realtimeSession) usageDurationMs() *int {
	if s.usageStartedAt.IsZero() || s.closedAt.IsZero() {
		return nil
	}
	duration := int(s.closedAt.Sub(s.usageStartedAt).Milliseconds())
	if duration < 0 {
		duration = 0
	}
	return &duration
}

// usageSessionSeconds 是快照里的秒形态（向下取整）。
func (s *realtimeSession) usageSessionSeconds() int64 {
	if s.usageStartedAt.IsZero() || s.closedAt.IsZero() {
		return 0
	}
	seconds := int64(s.closedAt.Sub(s.usageStartedAt).Seconds())
	if seconds < 0 {
		return 0
	}
	return seconds
}
