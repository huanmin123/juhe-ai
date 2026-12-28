package gatewaydispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// fetchFirstAvailableUpstream, migrated from dispatch/upstream-dispatch.ts.
// The candidate loop, attempt lifecycle, retry classification, same-account
// retry, account-lock lease wait, API-key rotation budget, wall-budget
// assertion, capacity queue wait and recoverable-suppression wait mirror the
// Node implementation; every user-facing message is byte-identical.

// UpstreamDispatchResult mirrors OpenAIUpstreamDispatchResult.
type UpstreamDispatchResult struct {
	Account              AccountCandidate
	Response             *GatewayUpstreamResponse
	RequestBody          []byte
	UpstreamURL          string
	AuditAttemptID       string
	AttemptStartedAt     int64
	EffectiveServiceTier string
	// EffectiveReasoningEffort 是本尝试最终出站体中的实际思考级别
	// （PreparedRequestParts.EffectiveReasoningEffort 的引擎带出值，见
	// accountpreparation.go BuildPreparedUpstreamRequestParts 的出站体元数据
	// 提取）。链面成功终局必须经 applyDispatchedEffectiveUsageFacts 回填
	// usage 上下文：派发引擎只更新自己的值拷贝，不回填会让用量记录的
	// effective_reasoning_effort 恒等于客户端请求值（BUG-0343）。
	EffectiveReasoningEffort string
	TimeoutProfile           gatewayrouting.GatewayTimeoutProfile
	// AttemptIndex / AuditAttemptIndex 带出本尝试的引擎索引（构造点
	// attemptoutcomes.go 的 c.attemptIndex 与 in.auditAttemptIndex 作用域，
	// 与失败派发器输入同值域：auditAttemptIndex 是该尝试的 1-based 序数）。
	// 零值 = 引擎未带出（构造点之外的旧路径），链面观测不得据此编造计数。
	AttemptIndex      int
	AuditAttemptIndex int
	// UpstreamStageRecorded 标记该上游响应的 upstream.fetch_headers 阶段已由
	// 失败派发器入库（gateway 流量非 2xx 终态交回链面的情形），链面不得对
	// 同一 attempt 重复发射 stage。零值 = 未记录，链面照常发射。
	UpstreamStageRecorded bool
	ReleaseConcurrency    func()
	MarkFirstOutput       func()
	// ConfirmGroupAffinity 是组级会话黏性的最终成功写回句柄（策略路由分组会话
	// 亲和设计 §5）：链面在 confirmProtocolSuccessSideEffects 中按组 → 账户
	// 顺序消费（本句柄最先），把最终成功派发账户所属分组写回/创建组绑定；
	// 2xx 响应头阶段不执行。nil = 无组亲和键 / 端口未装配。
	ConfirmGroupAffinity func()
	// ConfirmSessionAffinityRebind 是账户亲和同层 latch 的最终成功结算句柄：
	// 同 owner 时刷新 30 分钟 lease；owner 变化且本请求容量拒绝 + 同层时 CAS
	// 重绑到最终成功账户。链面在组亲和之后消费一次；2xx 头阶段不执行。
	// nil = 无会话键/无 owner/端口未装配。
	ConfirmSessionAffinityRebind func()
	// ConfirmSessionAffinitySlot 是最终成功后的会话名额结算句柄：写入/刷新
	// 成功账户名额，owner 变化时释放旧名额；名额满时 LRU 驱逐。链面在账户
	// 重绑之后消费一次；nil = 无会话键/端口未装配。
	ConfirmSessionAffinitySlot func()
	// SessionAffinityOwnerAccountID / SessionAffinityOwnerCapacityRejected /
	// SessionAffinitySameLayer 是上述结算的观测字段（审计/测试用）。
	SessionAffinityOwnerAccountID        string
	SessionAffinityOwnerCapacityRejected bool
	SessionAffinitySameLayer             bool
	// ConfirmAccountLockSuccess 镜像 completeAccountLockSuccessAsync：上游响应
	// 协议成功后，把 ENGAGED 账户锁 CAS 复位为 LOCKED_IDLE（Node
	// account-lock.repository.ts:completeAccountLockSuccessAsync,
	// routes.ts:2481-2483）。nil = 账户锁未启用或引擎未装配。
	ConfirmAccountLockSuccess func() error
	ConfirmHalfOpenSuccess    func() bool
	ReleaseHalfOpenLease      func() bool
	// HotQualityAttempt 携带本尝试的热质量结算句柄（引擎每次真实尝试惰性创建）。
	// 声明为接口而非 *hotQualityAttemptHandle：链面（BUG-0241 成功终态结算）
	// 与链面测试需要在该字段上消费/注入生命周期，具体句柄保持包内。
	// nil = 引擎未装配热质量工厂。
	HotQualityAttempt             HotQualityAttemptLifecycle
	NormalRouteFirstByteDeadline  *gatewayrouting.NormalRouteAttemptFirstByteDeadline
	ResponsePrecommitDeadlineAtMs *int64
	OnFirstByteDeadline           FirstByteDeadlineHandler
	FirstByteDeadlineCoordinator  *NormalRouteFirstByteAttemptCoordinator
	AccountLockObservation        *AccountLockObservation
	AccountLockRetryLease         *AccountLockRetryLease
	ReleaseAccountLockRetryLease  func(scheduleNextRetry bool) bool
	// UpstreamResponseModelSlot 携带本尝试的原始上游模型归因（Node
	// upstream-attempts.ts:180-198 观察器在 fetch 后、transform 前挂载，观察
	// 的是原始上游流而非转换后的客户端形态）。nil = 引擎未装配观察钩子。
	UpstreamResponseModelSlot *UpstreamResponseModelSlot
	// AccountCircuitAttempt / KeyModelAttempt 携带本尝试的熔断 confirmation 与
	// key-model 前台准入句柄（BUG-0267 post-verdict 结算块）：引擎 OK 臂不再
	// 在拿到 2xx 头部时前置 ReportFramingComplete——Node 在 body 处理完成后按
	// 实际结局分类结算（routes.ts:1865-1877），"2xx 但 body 中途死亡"被前置
	// 结算记成治愈证据（framing_complete → RECOVERING）是方向性错误；keyModel
	// 选中轮的终态（ReportCompleteSuccess / ReportUpstreamNotComplete /
	// ReportUnknown）同点结算。R2 当年修的 confirmation 租约悬挂担忧由链面
	// 响应轮 defer 的兜底结算覆盖（Node :2509-2521）。nil = 本尝试未参与熔断
	// / 未创建 key-model 尝试（含 key-model 准入后 circuit 已让位置 nil 的
	// 互斥路径，dispatchsingle.go 对齐 upstream-dispatch.ts:1229-1234），链面
	// nil 检查自然跳过。
	AccountCircuitAttempt *gatewaycircuit.Attempt
	KeyModelAttempt       *gatewayaccounteffects.GatewayKeyModelAttempt
}

// UpstreamResponseModelSlot 携带单次上游尝试观察到的原始响应模型：dispatch
// 侧在 fetch 之后、桥转换之前把观察钩子挂到原始上游流，观察器在干净 EOF /
// 提前关闭时经 Set 发布；调用方（chain 响应面）经 Bind 把发布接入响应快照
// （发布发生在下游消费完成之前，与 Node getter 惰性求值时序一致）。Set /
// Get / Bind 均 nil 安全。
type UpstreamResponseModelSlot struct {
	mu       sync.Mutex
	model    string
	consumer func(model string)
}

// Set 发布观察到的模型；已绑定消费方时同步转发（互斥锁提供 happens-before）。
func (s *UpstreamResponseModelSlot) Set(model string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.model = model
	consumer := s.consumer
	s.mu.Unlock()
	if consumer != nil {
		consumer(model)
	}
}

// Get 返回已观察到的模型（未发布时为空串）。
func (s *UpstreamResponseModelSlot) Get() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

// Bind 绑定模型发布消费方（响应快照的 UpstreamResponseModel 字段）。发布
// 先于绑定时立即补发一次，保证绑定后读取必然看到已发布值。
func (s *UpstreamResponseModelSlot) Bind(consumer func(model string)) {
	if s == nil || consumer == nil {
		return
	}
	s.mu.Lock()
	s.consumer = consumer
	model := s.model
	s.mu.Unlock()
	if model != "" {
		consumer(model)
	}
}

// RequestCoordinationContext mirrors GatewayUpstreamRequestCoordinationContext.
type RequestCoordinationContext struct {
	Scope  string // 'gateway_request'
	Reason string
	// TimeoutsDisabled 是链面传入的超时豁免参数（调度内核通用化设计 5.2：
	// 压缩豁免在 preflight 单点判定、经 wall budget Unbounded 由链面投影；
	// 内核不感知"压缩"概念、不做请求形状扫描）。true = wall 整体预算、
	// 首响应等待、首字截止与 attempt 生命周期豁免（raw stream idle 保留，
	// 重试 backoff 与 NoAvailableAccountWait 不豁免），总时间软观察转
	// extended 档（TotalTimeLane）。
	TimeoutsDisabled bool
	// TotalTimeLane 是总时间软观察的档位输入（设计 5.2）：链面以超时豁免
	// 布尔 + 估算输入 token 与 SpeedFirstLargeInputTokenThreshold 比较算好
	// 后传入；零值 = normal 档。
	TotalTimeLane            TotalTimeLane
	ServerRetryBudget        *gatewaypreauth.ServerRetryBudget
	GatewayRequestWallBudget *gatewayrouting.GatewayRequestWallBudget
	RouteCoordinationBudget  *gatewayrouting.RouteCoordinationBudget
	RequestAttemptTracker    *gatewayrouting.GatewayRequestAttemptTracker
	ForegroundBusy           *ForegroundBusyWindow
	ModelDemand              ModelDemandObserver
	SameAccountRetry         *SameAccountRetry
	AccountLockRetryLease    *AccountLockRetryLease
	// FamilyLockFamilyID / FamilyLockAccountID 是请求级族级锁死边界（父子账户
	// 设计 §16.3）：首次派发进入 lock_enabled 族后由引擎写回，后续引擎重试
	// （流式重派、速度优先切换、分组回退）继续沿用，不得因重入而重新选族。
	FamilyLockFamilyID             string
	FamilyLockAccountID            string
	SemanticRetryID                string
	RequestBodyOverride            *RequestBodyOverride
	NormalRouteFirstByteConfig     *gatewayrouting.NormalRouteFirstByteRuntimeConfig
	OnNormalRouteFirstByteDeadline func(input FirstByteDeadlineDecisionInput, account AccountCandidate, deadline gatewayrouting.NormalRouteAttemptFirstByteDeadline, coordinator *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineAction
	// NormalRouteSpeedFirstConfig 是普通路由速度优先运行态配置（preauth 投影
	// 原样透传）：总时间兜底截止的装配前提（设计 6.3）；nil = 不装配总时间
	// timer。压缩请求 FirstByteDeadlineMs 为 nil 时本配置照常携带（A 分片
	// chainSpeedFirstRuntimeConfigOf 已按维度分开判活）。
	NormalRouteSpeedFirstConfig *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig
	// OnNormalRouteTotalTimeDeadline 是总时间截止到期决策回调（签名镜像
	// OnNormalRouteFirstByteDeadline；thresholdMs 是该 attempt 选定的档位阈
	// 值）。nil = 观测未接线，transport 侧默认软观察继续。
	OnNormalRouteTotalTimeDeadline func(input gatewayupstream.TotalTimeDeadlineDecisionInput, account AccountCandidate, thresholdMs int64) FirstByteDeadlineAction
	// OnUpstreamAttemptStarted is invoked once per upstream attempt start.
	OnUpstreamAttemptStarted func(account AccountCandidate, upstreamURL string)
}

// Coordination scopes.
const (
	CoordinationScopeGatewayRequest = "gateway_request"
)

// TotalTimeLane 是总时间软观察的档位输入（调度内核通用化设计 5.2）：normal
// 普通档、extended 压缩/大输入档。档位判定（超时豁免布尔 + 估算输入 token
// 与 SpeedFirstLargeInputTokenThreshold 比较）由链面完成后传入，内核不感知
// "压缩"概念。零值 = normal。
type TotalTimeLane int

const (
	TotalTimeLaneNormal TotalTimeLane = iota
	TotalTimeLaneExtended
)

// NormalRouteTotalTimeTimeoutError 与其谓词的包内桥接（gatewayupstream 传输
// 族叶子类型的 alias，REFACTOR-0006 门面模式；总时间截止族随设计 6.x 新增，
// 桥接随消费面落在 upstreamdispatch.go 以保持 gatewayupstream_bridge.go
// 既有内容不动）。chain 层（cmd/juhe-ai-gateway）经 gatewaydispatch 前缀
// 消费，不直接依赖叶子包。
type NormalRouteTotalTimeTimeoutError = gatewayupstream.NormalRouteTotalTimeTimeoutError

type TotalTimeDeadlineDecisionInput = gatewayupstream.TotalTimeDeadlineDecisionInput

type TotalTimeDeadlineHandler = gatewayupstream.TotalTimeDeadlineHandler

func IsNormalRouteTotalTimeTimeoutError(err error) bool {
	return gatewayupstream.IsNormalRouteTotalTimeTimeoutError(err)
}

// SameAccountRetry mirrors the same-account retry carry.
type SameAccountRetry struct {
	RetryID            string
	Account            AccountCandidate
	AccountLockLeaseID string
}

// RequestBodyOverride mirrors requestBodyOverride.
type RequestBodyOverride struct {
	AccountID string
	Body      []byte
}

// NormalRouteFirstByteAttemptCoordinator mirrors the coordinator class: a
// reservation covers exactly one physical upstream attempt.
type NormalRouteFirstByteAttemptCoordinator struct {
	mu          sync.Mutex
	state       string // 'active' | 'superseded' | 'transferred'
	reservation *SpeedFirstCutoverReservationView
}

// NewNormalRouteFirstByteAttemptCoordinator builds the coordinator in the
// active state. Node's constructor produces an active coordinator, so the
// zero value (state "") must not reach production: dispatchsingle.go used to
// build `&NormalRouteFirstByteAttemptCoordinator{}`, which made
// AttachReservation/CanCutover/TransferForCutover permanently false and kept
// the speed-first same-request cutover unreachable (R5 E2E FINDING #4 root
// cause). Keep the zero value rejecting for direct literals in tests.
func NewNormalRouteFirstByteAttemptCoordinator() *NormalRouteFirstByteAttemptCoordinator {
	return &NormalRouteFirstByteAttemptCoordinator{state: "active"}
}

// SpeedFirstCutoverReservationView is the reservation view the engine owns
// (gatewayhotquality.SpeedFirstCutoverReservation projected for the engine).
type SpeedFirstCutoverReservationView struct {
	TargetAccountIDValue string
	ReleaseFunc          func()
	ConsumedValue        bool
}

// AttachReservation mirrors attachReservation.
func (c *NormalRouteFirstByteAttemptCoordinator) AttachReservation(reservation *SpeedFirstCutoverReservationView) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != "active" {
		if reservation != nil && reservation.ReleaseFunc != nil {
			reservation.ReleaseFunc()
		}
		return false
	}
	previous := c.reservation
	c.reservation = reservation
	if previous != nil && previous.ReleaseFunc != nil {
		previous.ReleaseFunc()
	}
	return true
}

// ReleaseReservation mirrors releaseReservation.
func (c *NormalRouteFirstByteAttemptCoordinator) ReleaseReservation() {
	c.mu.Lock()
	reservation := c.reservation
	c.reservation = nil
	c.mu.Unlock()
	if reservation != nil && reservation.ReleaseFunc != nil {
		reservation.ReleaseFunc()
	}
}

// Supersede mirrors supersede().
func (c *NormalRouteFirstByteAttemptCoordinator) Supersede() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != "active" {
		return
	}
	c.state = "superseded"
	reservation := c.reservation
	c.reservation = nil
	if reservation != nil && reservation.ReleaseFunc != nil {
		reservation.ReleaseFunc()
	}
}

// CanCutover mirrors the canCutover getter.
func (c *NormalRouteFirstByteAttemptCoordinator) CanCutover() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state == "active" && c.reservation != nil
}

// ReservedTargetAccountID mirrors the reservedTargetAccountId getter.
func (c *NormalRouteFirstByteAttemptCoordinator) ReservedTargetAccountID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == "active" && c.reservation != nil {
		return c.reservation.TargetAccountIDValue
	}
	return ""
}

// TransferForCutover mirrors transferForCutover().
func (c *NormalRouteFirstByteAttemptCoordinator) TransferForCutover() *SpeedFirstCutoverReservationView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != "active" {
		return nil
	}
	c.state = "transferred"
	reservation := c.reservation
	c.reservation = nil
	return reservation
}

// hotQualityAttemptHandle mirrors the lazy GatewayHotQualityAttemptLifecycle
// wrapper (created on first terminal/first-byte use).
type hotQualityAttemptHandle struct {
	once    sync.Once
	attempt *attemptLifecycleFacade
	input   HotQualityLifecycleInput
	// factory is the G20 runtime wiring (Engine.HotQualityAttemptFactory);
	// nil keeps the neutral no-op lifecycle (runtime absent).
	factory HotQualityAttemptLifecycleFactory
}

// HotQualityLifecycleInput carries the lifecycle construction inputs.
type HotQualityLifecycleInput struct {
	AttemptID   string
	AccountID   string
	RequestLane string
	Model       string
	// ProtocolProfile 是协议画像键（ProviderProtocolProfileID，缺省回落
	// protocolCode:protocolVersion）：热质量 scope 的必需字段（Node 传入
	// 整个 account 对象，Go 用输入携带的投影）。
	ProtocolProfile string
	// 授权绑定上下文四元组（BUG-0241 留档收口）：读侧 GatewayAccountRuntimeKey
	// 对 account_authorized/authorized 账户要求三元组全非空，写侧投影必须
	// 同源携带，否则授权账户 attempt 落在裸 ID key 下排序读不到。
	AccountAccessType      string
	BindingSystemAccountID string
	BoundGroupID           string
	AccountAuthorizationID string
}

// attemptLifecycleFacade mirrors the lifecycle surface the engine consumes.
type attemptLifecycleFacade struct {
	MarkFirstByteFunc  func(firstByteMs *float64)
	RecordTerminalFunc func(ctx context.Context, terminal HotQualityTerminal)
}

// MarkFirstByte implements HotQualityAttemptLifecycle.
func (f *attemptLifecycleFacade) MarkFirstByte(firstByteMs *float64) {
	f.MarkFirstByteFunc(firstByteMs)
}

// RecordTerminal implements HotQualityAttemptLifecycle.
func (f *attemptLifecycleFacade) RecordTerminal(ctx context.Context, terminal HotQualityTerminal) {
	f.RecordTerminalFunc(ctx, terminal)
}

// HotQualityAttemptLifecycle is the hot-quality attempt accounting surface
// the engine consumes (G12 attempt lifecycle: attempt record on first use,
// first-byte stamp and terminal outcome).
type HotQualityAttemptLifecycle interface {
	MarkFirstByte(firstByteMs *float64)
	RecordTerminal(ctx context.Context, terminal HotQualityTerminal)
}

// HotQualityAttemptLifecycleFactory builds the lifecycle for one dispatch
// attempt (D-137, BUG-0175: the composition root mounts the gatewayhotquality
// runtime here; returning nil keeps the no-op lifecycle).
type HotQualityAttemptLifecycleFactory func(HotQualityLifecycleInput) HotQualityAttemptLifecycle

// HotQualityTerminal mirrors the recordTerminal input.
type HotQualityTerminal struct {
	OutcomeClass string
	FailureScope string
	Source       string
	// FirstByteMs 镜像 Node recordTerminal 的 firstByteMs：终态显式携带的首字
	// 样本（lifecycle 内显式值优先于 MarkFirstByte 缓存，且不在此预校验——
	// 校验由存储层完成）。nil = 无显式样本。
	FirstByteMs *float64
}

// Terminal outcome classes mirror the Node union.
const (
	HotQualityOutcomeUnknown                 = "unknown"
	HotQualityOutcomeTimeout                 = "timeout"
	HotQualityOutcomeTransportFailure        = "transport_failure"
	HotQualityOutcomeReadInterruption        = "read_interruption"
	HotQualityOutcomeIncompleteResponse      = "incomplete_response"
	HotQualityOutcomeClientCancellation      = "client_cancellation"
	HotQualityOutcomeExplicitPolicyFailure   = "explicit_policy_failure"
	HotQualityOutcomeUpstreamResponseFailure = "upstream_response_failure"
	HotQualityOutcomeCompletedResponse       = "completed_response"
)

func (h *hotQualityAttemptHandle) lifecycle() *attemptLifecycleFacade {
	h.once.Do(func() {
		if h.attempt == nil {
			var lifecycle HotQualityAttemptLifecycle
			if h.factory != nil {
				lifecycle = h.factory(h.input)
			}
			// The factory (Engine.HotQualityAttemptFactory) mounts the G12
			// runtime lifecycle; a nil factory or nil product keeps the
			// engine's neutral no-op lifecycle (runtime absent).
			if concrete, ok := lifecycle.(*attemptLifecycleFacade); ok && concrete != nil {
				h.attempt = concrete
			} else if lifecycle != nil {
				h.attempt = &attemptLifecycleFacade{
					MarkFirstByteFunc:  lifecycle.MarkFirstByte,
					RecordTerminalFunc: lifecycle.RecordTerminal,
				}
			} else {
				h.attempt = &attemptLifecycleFacade{
					MarkFirstByteFunc:  func(*float64) {},
					RecordTerminalFunc: func(context.Context, HotQualityTerminal) {},
				}
			}
		}
	})
	return h.attempt
}

// MarkFirstByte mirrors markFirstByte.
func (h *hotQualityAttemptHandle) MarkFirstByte(firstByteMs *float64) {
	h.lifecycle().MarkFirstByteFunc(firstByteMs)
}

// RecordTerminal mirrors recordTerminal.
func (h *hotQualityAttemptHandle) RecordTerminal(ctx context.Context, terminal HotQualityTerminal) {
	h.lifecycle().RecordTerminalFunc(ctx, terminal)
}

// FetchFirstAvailableUpstreamArgs mirrors the fetchFirstAvailableUpstream
// parameter list (Go groups them; the doc comments name each Node arg).
type FetchFirstAvailableUpstreamArgs struct {
	Req                *gatewaypreauth.GatewayRequest
	Accounts           []AccountCandidate
	Settings           gatewayruntimecache.GatewaySettings
	UsageContext       gatewaypreauth.GatewayFailureUsageContext
	AuditCapture       AuditCapture
	SessionAffinityKey string
	// SessionAffinityOwnerAccountID 是准备期 claim 的账户亲和 owner（同层
	// latch 的 expectedOwner）；空串 = 无会话键/claim 失败。最终成功结算用它
	// 判断是否把绑定重绑到实际成功账户。
	SessionAffinityOwnerAccountID string
	// SessionAffinityOwnerEstablished 表示 claim 前会话已有绑定；新会话占位
	// owner 不参与会话-账户命中/未命中采样（T308）。
	SessionAffinityOwnerEstablished bool
	// SessionAffinityOwnerBusy 表示准备期 claim 的 owner 已硬并发繁忙：容量排序
	// 已把它降位，请求可能不经过 owner 直接成功在其他同层账户上。最终结算按
	// “owner 容量不可用”处理，保证这种跳过路径也会重绑。
	SessionAffinityOwnerBusy bool
	// SessionAffinityOwnerSoftBusy 表示准备期 owner 达到普通分组软阈值；
	// 同层后继成功时按 soft_threshold 重绑。
	SessionAffinityOwnerSoftBusy bool
	// SessionAffinitySlotFallback 表示准备期名额规划已回退到其他账户；成功
	// 结算按 slot_fallback 重绑（允许跨层）。
	SessionAffinitySlotFallback bool
	// SessionAffinityWaitPlanned / SessionAffinityWaitRemainingMs 是准备期名额
	// 等待后的剩余共享预算；planned=true 时 owner 并发等待只能用剩余额度。
	SessionAffinityWaitPlanned     bool
	SessionAffinityWaitRemainingMs int64
	// SessionAffinityOwnerWaitBudgetMs 可选：请求级 owner 等待剩余额度指针。
	// 链面跨 attempt 传入同一指针，使总 owner 等待按请求累计递减；nil 时按
	// 本次 args 的准备期剩余从头初始化（测试/单次 dispatch 兼容）。
	SessionAffinityOwnerWaitBudgetMs *int64
	// GroupAffinityKey / RouteStrategyID 承载组级会话黏性写回上下文（策略路由
	// 分组会话亲和设计 §5.1）：键空串 = 范围外（无会话键 / 模式不在范围 /
	// 绑定数不足），写回静默跳过。写回组取本尝试派发上下文的组。
	GroupAffinityKey                string
	RouteStrategyID                 string
	Signal                          context.Context
	ClientIPAccountAvoidanceTracker gatewaypreauth.ClientIPAccountAvoidanceTracker
	// RememberUpstreamAttemptFailure 是来源避让记账回调（调度慢失败直切与墙钟
	// 收尾修复设计 §3 B1）：chain 层从 DispatchContext.ClientIPAccountAvoidance
	// tracker 构造闭包注入；nil = 不记账（测试/内部派发）。引擎只在失败结算点
	// 对上游归因失败（upstream_request / upstream_response）调用；纯
	// downstream_closed 不记。
	RememberUpstreamAttemptFailure func(accountID string, failure gatewayclientip.AccountFailure)
	RequestLane                    string // default 'text'
	DownstreamProtocol             string
	ForegroundTargetPinned         bool // 资源亲和或速度优先锁定的目标
	GroupSchedulingPolicy          *gatewayruntimecache.GroupSchedulingPolicy
	AccountStateMutationEnabled    bool
	RequestClientCompatibility     string
	ModelPriority                  *gatewayrouting.GatewayAccountModelPriority
	PreAcquiredConcurrency         *SpeedFirstCutoverReservationHandle
	AllowPrecheckHalfOpen          bool
	RequestCoordination            *RequestCoordinationContext
	WaitForRecoverableFailures     bool
	// CapacityWaitSingleRound 表示多分组且仍有未耗尽后备分组：整池容量失败
	// 只做一轮短退避即结束本组，由链面先切后备分组（T302）。与
	// WaitForRecoverableFailures 解耦——媒体创建域虽不等待可恢复失败，但
	// 容量等待仍按既有预算语义进行（T302 复审 P0-2）。
	CapacityWaitSingleRound    bool
	AccountCircuitConfirmation *gatewaycircuit.Confirmation
	BypassKeyModelAdmission    bool
	// SchedulingExclusions 是准备层固化的通用调度排除集（设计 5.1）：nil =
	// 无排除。SameAccountRetry 钉住目标与熔断确认路径豁免排除集（引擎内
	// 清空，钉住/确认把候选窗口塌缩到单一账户）。
	SchedulingExclusions *SchedulingExclusions
	// DispatchSegments 是准备层最终候选顺序上的有序分派段（设计 5.1）；
	// nil/空 = 未携带段元数据，引擎合成单一活动段（既有扁平行为不变）。
	// OpaqueSegmentID 只用于审计关联，不参与排序。
	DispatchSegments []DispatchSegment
	// FailedProxyDispatchKeys 是请求级代理链路失败记忆（T324）。链面首次
	// 调用时惰性初始化并在 fallback 切组、强制重入、流式重试等所有后续引擎
	// 调用间复用；nil = 引擎自建（单次 dispatch / 测试兼容）。只由请求
	// goroutine 读写，不做复制。
	FailedProxyDispatchKeys map[string]ProxyDispatchFailure
}

// SpeedFirstCutoverReservationHandle mirrors preAcquiredConcurrency.
type SpeedFirstCutoverReservationHandle struct {
	TakeForAccount func(account AccountCandidate) (ConcurrencySlot, bool)
}

// FetchFirstAvailableUpstream mirrors fetchFirstAvailableUpstream: the
// candidate dispatch loop.
func (e *Engine) FetchFirstAvailableUpstream(ctx context.Context, args FetchFirstAvailableUpstreamArgs) (UpstreamDispatchResult, error) {
	startedAt := time.Now()
	var capacityWaitTotalMs int64
	var candidateTotalAccumMs int64
	defer func() {
		gatewayusage.RecordGatewayStageDurationMetric("upstream_dispatch_total", time.Since(startedAt).Milliseconds())
		gatewayusage.RecordGatewayStageDurationMetric("capacity_wait_total", capacityWaitTotalMs)
	}()
	coordination := args.RequestCoordination
	if coordination == nil {
		return UpstreamDispatchResult{}, errMissingCoordination
	}
	requestLane := args.RequestLane
	if requestLane == "" {
		requestLane = "text"
	}
	signal := args.Signal
	if signal == nil {
		signal = ctx
	}
	usageContext := args.UsageContext
	auditCapture := args.AuditCapture
	settings := args.Settings
	serverRetryBudget := coordination.ServerRetryBudget
	gatewayRequestWallBudget := coordination.GatewayRequestWallBudget
	requestAttemptTracker := coordination.RequestAttemptTracker
	semanticRetryID := coordination.SemanticRetryID

	// T302 复审 P1-1（C308-1）：预算已满时在引擎入口直接截断。响应层重派
	// （流中断、首字截止切号等）成功后可能再次调用本函数，此时计数已达上限；
	// 若等候选循环才检查，会先经过容量拒绝/本地抑制/熔断/Key 池等本地出口，
	// 返回不带 AttemptBudgetExhausted 的普通错误，链面据此仍会切后备分组或
	// 进入容量等待，绕过「达到上限不得再切后备分组」的契约。入口截断不占槽、
	// 不消费 RPM、不读任何候选状态。
	if requestAttemptTracker != nil {
		if attempts := requestAttemptTracker.RealOutboundAttempts(); attempts >= e.Config.RequestRealAttemptLimit {
			lastAttempt := e.recordRequestRealAttemptLimitExhausted(AccountCandidate{}, attempts, "engine_entry", "", auditCapture)
			return UpstreamDispatchResult{}, &UpstreamAttemptError{
				Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
				LastAttempt:            lastAttempt,
				AttemptBudgetExhausted: true,
			}
		}
	}

	// 超时豁免面为链面传入参数（设计 5.2）：preflight 单点压缩判定经 wall
	// budget Unbounded 由链面投影到 TimeoutsDisabled / TotalTimeLane，引擎
	// 不再做请求形状扫描。
	timeoutsDisabled := coordination.TimeoutsDisabled
	timeoutProfile := gatewayrouting.GatewayTimeoutProfileForLane(gatewayrouting.GatewayTimeoutSettings{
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
	}, gatewayprotoLane(requestLane), timeoutsDisabled)

	accountCircuitFailureEvidenceKey := e.gatewayForegroundAccountCircuitFailureEvidenceKey(args.Req, usageContext)
	automaticAccountStateMutationAllowed := args.AccountStateMutationEnabled && isAccountProbeTrafficSource(usageContext.TrafficSource)
	accountLockTrafficEnabled := args.AccountStateMutationEnabled && usageContext.TrafficSource == "gateway"
	busy := e.foregroundWindow(&args, requestLane)
	var foregroundRetryID string
	var retryOnlyForeground bool

	var lastAttempt *UpstreamAttempt
	terminalUpstreamFailure := false
	auditAttemptIndex := 0
	// lockedFamilyID 是族级锁死边界（父子账户设计 §16.3）：本请求首次真正
	// 派发到 lock_enabled 族后即钉住该族，后续候选只允许同族子账户；整池耗尽
	// 仍无成功时返回 FamilyLockHoldError（不切后备分组）。空串表示尚未进入
	// 任何锁死族。边界存入请求级 coordination，跨引擎重试保持，不因重入选族。
	lockedFamilyID := coordination.FamilyLockFamilyID
	lockedFamilyAccountID := coordination.FamilyLockAccountID
	defer func() {
		coordination.FamilyLockFamilyID = lockedFamilyID
		coordination.FamilyLockAccountID = lockedFamilyAccountID
	}()
	concurrencyRetryWaitBudgetMs := e.Config.AccountConcurrencyRetryBudgetMs
	// 账户亲和 owner 使用独立于通用 1.2s 的共享 1-2s 预算：请求开始时按
	// 配置与名额规划剩余额度初始化，key 重取/整池重试共用同一递减值，避免
	// 每次重取重新获得完整 owner 等待。
	ownerAffinityWaitBudgetMs := args.SessionAffinityOwnerWaitBudgetMs
	if ownerAffinityWaitBudgetMs == nil {
		budget := sessionAffinityOwnerWaitBudgetMs(e.Config.SessionAffinityOwnerWaitBudgetMs, args.SessionAffinityWaitPlanned, args.SessionAffinityWaitRemainingMs)
		ownerAffinityWaitBudgetMs = &budget
	}
	failedProxyDispatchKeys := args.FailedProxyDispatchKeys
	if failedProxyDispatchKeys == nil {
		failedProxyDispatchKeys = map[string]ProxyDispatchFailure{}
	}
	failedAccountIDs := map[string]struct{}{}
	keyModelFailureBudget := gatewayaccounteffects.NewGatewayKeyModelFailureBudget()
	recoverableFailedAccountIDs := map[string]struct{}{}
	bypassLocalSuppression := isAccountProbeTrafficSource(usageContext.TrafficSource)

	confirmationLeaseDurationMs := maxInt64(
		timeoutProfile.FirstResponseTimeoutMs,
		timeoutProfile.UncommittedAttemptMaxLifetimeMs,
	) + 5_000

	orderStartedAt := time.Now()
	degradation, err := e.Degradation.OrderWithLaneAsync(ctx, args.Accounts, requestLane, args.GroupSchedulingPolicy, args.ModelPriority)
	gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_order", time.Since(orderStartedAt).Milliseconds())
	if err != nil {
		return UpstreamDispatchResult{}, err
	}
	dispatchAccounts := degradation.Accounts
	if coordination.SameAccountRetry != nil {
		dispatchAccounts = []AccountCandidate{coordination.SameAccountRetry.Account}
	}
	if args.AccountCircuitConfirmation != nil {
		confirmationRuntimeKey := args.AccountCircuitConfirmation.AccountRuntimeKey
		filtered := make([]AccountCandidate, 0, len(dispatchAccounts))
		for _, account := range dispatchAccounts {
			accountKey, keyErr := gatewayAccountRuntimeKey(account)
			if keyErr != nil {
				return UpstreamDispatchResult{}, keyErr
			}
			if accountKey == confirmationRuntimeKey {
				filtered = append(filtered, account)
			}
		}
		dispatchAccounts = filtered
	}
	// 通用调度排除集（设计 5.1）：入口由准备层固化。SameAccountRetry 钉住目标
	// 与熔断确认路径豁免排除集（现状 AccountCircuitConfirmation == nil 豁免
	// 语义 + 钉住窗口塌缩到单一账户），排除集不参与其裁决。
	schedulingExclusionIDs := map[string]struct{}{}
	if coordination.SameAccountRetry == nil && args.AccountCircuitConfirmation == nil && args.SchedulingExclusions != nil {
		schedulingExclusionIDs = newAccountIDSet(args.SchedulingExclusions.ExcludedAccountIDs)
	}
	{
		filtered := make([]AccountCandidate, 0, len(dispatchAccounts))
		for _, account := range dispatchAccounts {
			// 软排除账号保留在候选序列（不参加入口准入注册，由分派段状态机在
			// 翻回时解除软排除后走真实尝试路径的硬门；设计 5.1 硬门边界）。
			if _, excluded := schedulingExclusionIDs[account.ID]; excluded {
				filtered = append(filtered, account)
				continue
			}
			accountRuntimeKey, keyErr := gatewayAccountRuntimeKey(account)
			if keyErr != nil {
				return UpstreamDispatchResult{}, keyErr
			}
			registration, regErr := requestAttemptTracker.CanAttemptAccount(gatewayrouting.CanAttemptAccountInput{
				AccountRuntimeKey:     accountRuntimeKey,
				PhysicalCredentialKey: accountPhysicalCredentialKey(account),
				MatchingConfirmation:  args.AccountCircuitConfirmation != nil && args.AccountCircuitConfirmation.AccountRuntimeKey == accountRuntimeKey,
				SemanticRetryID:       semanticRetryID,
			})
			if regErr != nil {
				return UpstreamDispatchResult{}, regErr
			}
			sameAccountCarry := coordination.SameAccountRetry != nil && coordination.SameAccountRetry.Account.ID == account.ID
			if registration.Allowed || sameAccountCarry {
				filtered = append(filtered, account)
			}
		}
		dispatchAccounts = filtered
	}
	candidateLoopStartedAt := time.Now()
	defer func() {
		loopTotalMs := time.Since(candidateLoopStartedAt).Milliseconds()
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_loop_total", loopTotalMs)
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_inter_candidate_gap", maxInt64(loopTotalMs-candidateTotalAccumMs, 0))
	}()

	primaryDispatchTier := ""
	for _, account := range dispatchAccounts {
		if _, excluded := schedulingExclusionIDs[account.ID]; excluded {
			continue
		}
		primaryDispatchTier = gatewayAccountDispatchPriorityTier(account, args.ModelPriority)
		break
	}
	// 分派段状态机（设计 5.1）：入口由当前有序候选按分派段来源推导活动段；
	// releasedAccountIDs 初始为空，在段之间、外层等待和同一次调用内的
	// reload/reorder 中持续保留，新的引擎调用重新开始。释放只解除软排除。
	dispatchSegmentIdentityGen := 0
	activeSegments := deriveActiveDispatchSegments(
		dispatchAccounts,
		args.DispatchSegments,
		schedulingExclusionIDs,
		map[string]struct{}{},
		args.ModelPriority,
	)
	releasedAccountIDs := map[string]struct{}{}
	observedEscapedTiers := map[string]struct{}{}
	// T302（AI 账户每分钟请求上限设计 §5.2）：本次整池派发内的本地耗尽账户
	// 集合——只登记「本次引擎调用内已无后续可发送尝试」的本地跳过出口（空上游
	// URL、Key 池不可用、attempt 去重拒绝、代理失败/不可用、准备失败最终失败
	// 等）；容量失败与可恢复屏蔽账户不登记。候选循环在占槽前跳过集合内账户，
	// 每轮重扫不再空耗并发槽与 RPM 预记。rescanSkippedAccountIDs 按整池轮次
	// 累计本轮被集合跳过的账户，每轮至多写一条审计 metadata。
	requestLocalExhaustedAccountIDs := map[string]struct{}{}
	proxyExhaustedAccountIDs := map[string]struct{}{}
	var rescanSkippedAccountIDs []string
	activeSameAccountRetryID := ""
	if coordination.SameAccountRetry != nil {
		activeSameAccountRetryID = coordination.SameAccountRetry.RetryID
	}
	activeAccountLockRetryLease := coordination.AccountLockRetryLease
	if activeAccountLockRetryLease == nil && coordination.SameAccountRetry != nil && coordination.SameAccountRetry.AccountLockLeaseID != "" {
		activeAccountLockRetryLease = &AccountLockRetryLease{
			AccountID: coordination.SameAccountRetry.Account.ID,
			LeaseID:   coordination.SameAccountRetry.AccountLockLeaseID,
		}
	}
	var activeAccountLockObservation *AccountLockObservation
	maxSameAccountRetries := int(minInt64(2, settings.TemporaryUnschedulableRetryAttempts))
	trackConsumedLease := func(accountID string, acquired LockLeaseAcquire) {
		lease := &AccountLockRetryLease{AccountID: accountID, LeaseID: acquired.LeaseID}
		if acquired.StartRenewal != nil && requestLane == "text" && gatewaypreauth.NonStreamForDispatch(args.Req, args.DownstreamProtocol) {
			lease.stopRenewal = acquired.StartRenewal(signal)
		}
		activeAccountLockRetryLease = lease
	}
	releaseActiveAccountLockLease := func(scheduleNextRetry bool) error {
		lease := activeAccountLockRetryLease
		if lease == nil {
			return nil
		}
		activeAccountLockRetryLease = nil
		if lease.stopRenewal != nil {
			lease.stopRenewal()
		}
		// 租约释放是清理 IO，不能随请求取消而失效（与 createAccountLockLeaseRelease
		// 的 WithoutCancel 口径一致；T302 复审 P2-7）。
		_, err := e.Locks.ReleaseRetryLeaseAsync(context.WithoutCancel(ctx), ReleaseRetryLeaseInput{
			AccountID:         lease.AccountID,
			LeaseID:           lease.LeaseID,
			GlobalDelayMs:     settings.TemporaryUnschedulableRetryIntervalSeconds * 1000,
			ScheduleNextRetry: scheduleNextRetry,
		})
		return err
	}
	createAccountLockLeaseRelease := func() func(scheduleNextRetry bool) bool {
		lease := activeAccountLockRetryLease
		activeAccountLockRetryLease = nil
		var releaseOnce sync.Once
		return func(scheduleNextRetry bool) bool {
			released := true
			releaseOnce.Do(func() {
				if lease == nil {
					return
				}
				if lease.stopRenewal != nil {
					lease.stopRenewal()
				}
				// BUG-0376：释放闭包在链面响应轮出口消费（BUG-0247 统一终态释放
				// 点；BUG-0377 后上移至响应轮出口——成功路径在租约相关确认
				// （锁复位 + 半开确认）后立即显式调用、其余终态 defer 兜底；
				// P3-6 收敛保证 Key/亲和结算不再延长租约在持窗口），客户端断连
				// 取消请求 ctx 会让释放 IO 以
				// context canceled 失败且错误在此按既有设计吞掉——租约悬挂至
				// lease_until（派发租约 300s），后续同账户重试空耗墙钟预算。
				// 脱离请求生命周期执行。
				_, err := e.Locks.ReleaseRetryLeaseAsync(context.WithoutCancel(ctx), ReleaseRetryLeaseInput{
					AccountID:         lease.AccountID,
					LeaseID:           lease.LeaseID,
					GlobalDelayMs:     settings.TemporaryUnschedulableRetryIntervalSeconds * 1000,
					ScheduleNextRetry: scheduleNextRetry,
				})
				_ = err
			})
			return released
		}
	}

	reserveSameAccountRetry := func(identity gatewayrouting.GatewayDispatchAttemptIdentity, reason, accountID string) (retryID string, retryErr error) {
		// 请求级真实出站预算已满（T302 复审 P2-3）：第 N 次发送后的瞬态失败
		// 不再预约同账户重试（会写 same_account_retry 审计，但重试必然被循环头
		// 预算截断）。直接上抛请求级截断终态，避免终态被后续账户跳过出口降级
		// 成普通上游失败。
		if requestAttemptTracker != nil && requestAttemptTracker.RealOutboundAttempts() >= e.Config.RequestRealAttemptLimit {
			attempts := requestAttemptTracker.RealOutboundAttempts()
			auditCapture.AddGatewayMetadata("same_account_retry_skipped_request_attempt_limit", map[string]any{
				"accountId":   identity.AccountRuntimeKey,
				"retryReason": reason,
				"reason":      "request_attempt_limit_exhausted",
			})
			lastAttempt := e.recordRequestRealAttemptLimitExhausted(AccountCandidate{ID: accountID}, attempts, "same_account_retry", "", auditCapture)
			// 与循环头/容量门/抑制门同口径：按 resumed（true）释放活动账户锁
			// 租约，让锁死账户保留 next_retry_at_ms；defer 兜底的 false 会清除
			// 下次重试安排（T302 复审 P2）。
			_ = releaseActiveAccountLockLease(true)
			return "", &UpstreamAttemptError{
				Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
				LastAttempt:            lastAttempt,
				AttemptBudgetExhausted: true,
			}
		}
		configuredDelayMs := maxInt64(0, settings.TemporaryUnschedulableRetryIntervalSeconds*1000)
		delayMs := configuredDelayMs
		if delayMs > 0 {
			delayMs = upstreamRetryBackoffCap(e.Config.UpstreamRetryBackoffDelaysMs, 3, delayMs)
		}
		canWait := func(waitMs int64) bool {
			remaining := gatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs())
			if coordination.Scope != CoordinationScopeGatewayRequest {
				return remaining-gatewayrouting.DefaultGatewayFinalResponseReserveMs >= waitMs
			}
			return sameAccountRetryFits(remaining, waitMs, settings.GatewayAttemptStartMinWindowMs)
		}
		skipWait := func() {
			auditCapture.AddGatewayMetadata("same_account_retry_exhausted", map[string]any{
				"accountId":   identity.AccountRuntimeKey,
				"retryReason": reason,
				"reason":      "gateway_request_wall_budget_exhausted",
			})
		}
		// 只有普通退避放不下、仍能立即出站时才复查锁。失败记账可能刚刚
		// 推进锁态，已锁账户的到期时间可能早于普通退避，以下方实际排程为准。
		retryFits := canWait(delayMs)
		if !retryFits && coordination.Scope == CoordinationScopeGatewayRequest && accountLockTrafficEnabled && accountID != "" && canWait(0) {
			state, err := e.Locks.FindStateAsync(ctx, accountID)
			if err != nil {
				// 此处只判断是否值得预约。读失败仍由调用方按既有锁死门裁决。
				auditCapture.AddGatewayMetadata("account_lock_state_read_failed", map[string]any{
					"accountId": accountID, "reason": "lock_state_read_failed", "error": err.Error(),
				})
			} else if state != nil {
				// 若派发前尚未看到锁行，后续锁死门读失败也要遵守 M4。
				// 已有观察携带本次派发的围栏，不能被新读到的代次替换。
				if activeAccountLockObservation == nil {
					activeAccountLockObservation = &AccountLockObservation{Generation: state.Generation, IncidentID: state.IncidentID}
				}
				retryFits = accountLockBlocksCrossAccount(*state) && canWait(0)
			}
		}
		if !retryFits {
			skipWait()
			if activeAccountLockRetryLease != nil && activeAccountLockRetryLease.AccountID == accountID {
				return "", releaseActiveAccountLockLease(true)
			}
			return "", nil
		}
		reservation, err := requestAttemptTracker.TryReserveSameAccountRetry(gatewayrouting.GatewaySameAccountRetryReservationInput{
			GatewayDispatchAttemptIdentity: identity,
			MaxRetries:                     maxSameAccountRetries,
		})
		if err != nil {
			return "", err
		}
		if !reservation.Reserved {
			auditCapture.AddGatewayMetadata("same_account_retry_exhausted", map[string]any{
				"accountId":   identity.AccountRuntimeKey,
				"retryReason": reason,
				"retryNumber": reservation.Remaining,
				"reason":      reservation.Reason,
			})
			return "", nil
		}
		if accountLockTrafficEnabled && accountID != "" && activeAccountLockRetryLease != nil && activeAccountLockRetryLease.AccountID == accountID {
			if err := releaseActiveAccountLockLease(true); err != nil {
				return "", err
			}
		}
		if accountLockTrafficEnabled && accountID != "" && reason == "upstream_transport_failure" {
			if err := e.Locks.RecordFailureAsync(ctx, accountID, reason, activeAccountLockObservation); err != nil {
				return "", err
			}
		}
		lockRetryScheduled := false
		if accountLockTrafficEnabled && accountID != "" {
			lockLease, err := e.Locks.AcquireRetryLeaseAsync(ctx, accountID, configuredDelayMs)
			if err != nil {
				return "", err
			}
			// 只归还本轮实际取得且未消费的预约。首次未获准时可能在等待后
			// 重取，因此在退出时检查最终的 lockLease。已消费租约由原释放链负责。
			defer func() {
				if !lockLease.Allowed || lockLease.LeaseID == "" || lockRetryScheduled {
					return
				}
				lease := AccountLockRetryLease{AccountID: accountID, LeaseID: lockLease.LeaseID}
				if err := e.Locks.AbandonRetryReservationAsync(context.WithoutCancel(ctx), lease); err != nil {
					if retryErr == nil {
						retryErr = err
					} else {
						retryErr = errors.Join(retryErr, err)
					}
				}
			}()
			if lockLease.WaitMs > 0 && coordination.Scope == CoordinationScopeGatewayRequest && !canWait(lockLease.WaitMs) {
				skipWait()
				return "", &GatewayRequestWallBudgetExhaustedError{
					WallRemainingMs:            gatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()),
					MinimumMeaningfulAttemptMs: settings.GatewayAttemptStartMinWindowMs,
					BudgetKind:                 WallBudgetKindWall,
				}
			}
			if !lockLease.Allowed && lockLease.WaitMs > 0 {
				waitResult, err := e.waitForAccountLockDelay(signal, accountID, lockLease.LeaseID, lockLease.WaitMs, gatewayRequestWallBudget, coordination.RouteCoordinationBudget)
				if err != nil {
					return "", err
				}
				if waitResult != accountLockWaitCompleted {
					switch waitResult {
					case accountLockWaitAborted:
						return "", nil
					case accountLockWaitWall:
						return "", &GatewayRequestWallBudgetExhaustedError{
							WallRemainingMs:            gatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()),
							MinimumMeaningfulAttemptMs: lockLease.WaitMs,
							BudgetKind:                 WallBudgetKindWall,
						}
					default:
						return "", &GatewayRequestWallBudgetExhaustedError{
							WallRemainingMs: gatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()),
							BudgetKind:      WallBudgetKindCoordination,
						}
					}
				}
				if lockLease.LeaseID == "" {
					lockLease, err = e.Locks.AcquireRetryLeaseAsync(ctx, accountID, configuredDelayMs)
					if err != nil {
						return "", err
					}
					if !lockLease.Allowed || lockLease.LeaseID == "" || lockLease.WaitMs > 0 {
						return "", nil
					}
				}
				consumed, err := e.Locks.ConsumeRetryLeaseAsync(ctx, accountID, lockLease.LeaseID)
				if err != nil {
					return "", err
				}
				if !consumed {
					return "", nil
				}
				lockRetryScheduled = true
				if lockLease.LeaseID != "" {
					trackConsumedLease(accountID, lockLease)
				}
			}
			if !lockRetryScheduled {
				if !lockLease.Allowed {
					return "", nil
				}
				handoff, err := gatewayRequestWallBudget.HandoffRequired(gatewayrouting.GatewayRequestWallBudgetDecision{
					FinalResponseReserveMs:     ptrInt64(gatewayrouting.DefaultGatewayFinalResponseReserveMs),
					MinimumMeaningfulAttemptMs: ptrInt64(lockLease.WaitMs),
				})
				if err != nil {
					return "", err
				}
				if handoff {
					return "", nil
				}
				if lockLease.WaitMs > 0 {
					waitResult, err := e.waitForAccountLockDelay(signal, accountID, lockLease.LeaseID, lockLease.WaitMs, gatewayRequestWallBudget, coordination.RouteCoordinationBudget)
					if err != nil {
						return "", err
					}
					if waitResult != accountLockWaitCompleted {
						switch waitResult {
						case accountLockWaitAborted:
							return "", nil
						case accountLockWaitWall:
							return "", &GatewayRequestWallBudgetExhaustedError{
								WallRemainingMs:            gatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()),
								MinimumMeaningfulAttemptMs: lockLease.WaitMs,
								BudgetKind:                 WallBudgetKindWall,
							}
						default:
							return "", &GatewayRequestWallBudgetExhaustedError{
								WallRemainingMs: gatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()),
								BudgetKind:      WallBudgetKindCoordination,
							}
						}
					}
				}
				if lockLease.LeaseID != "" {
					consumed, err := e.Locks.ConsumeRetryLeaseAsync(ctx, accountID, lockLease.LeaseID)
					if err != nil {
						return "", err
					}
					if !consumed {
						return "", nil
					}
					lockRetryScheduled = true
					trackConsumedLease(accountID, lockLease)
				}
			}
		}
		if !lockRetryScheduled && delayMs > 0 {
			// 预约和锁查询也在消耗墙钟，不能沿用预约前的剩余值。
			if !canWait(delayMs) {
				skipWait()
				return "", nil
			}
			if err := waitForDelayMs(signal, delayMs); err != nil {
				return "", &UpstreamRequestAbortedError{Message: "请求已取消"}
			}
		}
		auditCapture.AddGatewayMetadata("same_account_retry_dispatch", map[string]any{
			"accountId":                   identity.AccountRuntimeKey,
			"retryNumber":                 reservation.RetryNumber,
			"remainingSameAccountRetries": reservation.Remaining,
			"retryReason":                 reason,
			"delayMs":                     configuredDelayMs,
		})
		return reservation.RetryID, nil
	}

	defer func() {
		_ = releaseActiveAccountLockLease(false)
	}()

	var capacityLimitFailures []AccountCapacityLimitFailure

	// 逐段状态机（设计 5.1）：按分派段顺序推进。每段先按原顺序处理普通候选
	// （可调度性只由真实尝试路径的既有硬门决定）；段内普通候选真实耗尽或被
	// 硬门逐个跳过、且段内仍有未释放排除账号时，解除这些账号的软排除并按原
	// 顺序尝试（段入口即无普通候选同样触发；中途腾空不得先进入下一段）。
	// 排除集不影响熔断确认路径的既有语义，SameAccountRetry 钉住目标豁免排除集。
	//
	// 整池等待域（批次 1 回炉裁决，恢复无排除场景行为等价）：外层容量等待、
	// 可恢复等待与 Ready/恢复后的重排重跑统一在本轮全部段候选打完后执行
	// （wholePoolRound 尾部的整池 post-cycle），等待/重排域聚合全部活动段的
	// working 候选（等价旧 dispatchAccounts——不含尚未释放的排除账号，释放后
	// 的账号按释放门规则已在 working）。单一活动段周期结束不得提前进入外层
	// 等待：高优段的容量/可恢复等待会把低优段首试推迟到等待之后，旧行为是
	// 单周期内继续尝试后续候选。
	releaseSegmentExclusions := func(seg *activeDispatchSegment, reason string) []AccountCandidate {
		candidateIDs := accountIDList(seg.pendingExclusions)
		releasedCandidates := make([]AccountCandidate, 0, len(seg.pendingExclusions))
		for _, account := range seg.pendingExclusions {
			if _, alreadyReleased := releasedAccountIDs[account.ID]; alreadyReleased {
				continue
			}
			releasedAccountIDs[account.ID] = struct{}{}
			releasedCandidates = append(releasedCandidates, account)
		}
		seg.pendingExclusions = nil
		if len(releasedCandidates) == 0 {
			return nil
		}
		auditCapture.AddGatewayMetadata("gateway_dispatch_exclusion_release", map[string]any{
			"opaqueSegmentId":     seg.opaqueSegmentID,
			"tier":                seg.tier.String(),
			"candidateAccountIds": candidateIDs,
			"releasedAccountIds":  accountIDList(releasedCandidates),
			"reason":              reason,
		})
		return releasedCandidates
	}
	// rebuildSegmentsAfterPoolReorder 在整池等待恢复/reload 重排后按新顺序重建
	// 活动段（设计 5.1：新顺序必须重新生成外层段边界与 OpaqueSegmentID，不得
	// 复用旧段）。releasedAccountIDs 持续保留，未释放排除账号随新顺序重新归段。
	rebuildSegmentsAfterPoolReorder := func(reordered []AccountCandidate) {
		nextSegments := deriveActiveDispatchSegments(reordered, args.DispatchSegments, schedulingExclusionIDs, releasedAccountIDs, args.ModelPriority)
		for i := range nextSegments {
			nextSegments[i].regenerateIdentity(&dispatchSegmentIdentityGen)
		}
		activeSegments = nextSegments
	}
wholePoolRound:
	for {
		if !activeSegmentsHaveRoundCandidates(activeSegments) {
			break
		}
		// 旧整池循环的周期头重置原位恢复：容量失败按整池周期聚合，不按段
		// 截断（段级重置会让后续段周期丢失前段容量失败证据，整池容量等待不
		// 再触发）。可恢复失败统一由请求级 recoverableFailedAccountIDs 承载
		//（T317：单一集合，不再维护周期镜像）。
		capacityLimitFailures = nil
		rescanSkippedAccountIDs = nil
		var foregroundSuppression foregroundSuppressionRound
	segmentLoop:
		for segIdx := range activeSegments {
			seg := &activeSegments[segIdx]
			segCycleEntered := false
			// 本轮尝试队列：普通候选在前，段内释放账号结算后仅追加进队列。
			// working 保持整池成员不因段结算腾空，整池聚合与旧 dispatchAccounts
			// 同口径。
			roundQueue := seg.working
			for {
				if len(roundQueue) == 0 {
					if len(seg.pendingExclusions) == 0 {
						// 本段普通候选与待释放排除账号均无：进入下一段。
						continue segmentLoop
					}
					// 翻回触发：解除本段未释放排除账号的软排除并按原顺序尝试。
					// 释放资格每账号每次引擎调用至多一次；释放只解除软排除，不
					// 绕过硬门、不新增尝试预算。
					releaseReason := "segment_ordinary_candidates_exhausted"
					if !segCycleEntered {
						releaseReason = "segment_entry_no_ordinary_candidate"
					}
					releasedCandidates := releaseSegmentExclusions(seg, releaseReason)
					if len(releasedCandidates) == 0 {
						continue segmentLoop
					}
					// 释放账号并入整池 working；本轮只尝试新释放账号。
					seg.working = append(seg.working, releasedCandidates...)
					roundQueue = releasedCandidates
				}
				segCycleEntered = true

				// SwitchTarget（切号冻结目标）：本请求一旦有账户完成上游请求构造，推进
				// 到不同账户前必须按冻结目标过滤（与冻结源同账户的 Key 轮换 / 重试不是
				// 切换点）。目标不可解析时 fail-closed：所有跨账户候选被拒，走既有
				// UpstreamAttemptError 最终失败路径。
				switchTargetGate := SwitchTargetGateFromContext(ctx)

				for _, originalAccount := range roundQueue {
					if err := throwIfRequestAborted(signal); err != nil {
						return UpstreamDispatchResult{}, err
					}
					if retryOnlyForeground && originalAccount.ID != foregroundRetryID {
						continue
					}
					if busy != nil && busy.contains(originalAccount.ID) {
						// 未轮到或只读复查仍满，不能在容量重扫中反复取槽。
						continue
					}
					if switchTargetGate != nil && switchTargetGate.Frozen() {
						if len(switchTargetGate.FilterAccounts([]AccountCandidate{originalAccount})) == 0 {
							if switchTargetGate.Unresolved() && switchTargetGate.MarkUnresolvedDiagnosed() {
								auditCapture.AddGatewayMetadata("switch_target_unresolved", map[string]any{
									"accountId":       originalAccount.ID,
									"sourceAccountId": SwitchTargetGateSourceOf(switchTargetGate),
									"traceId":         usageContext.TraceID,
									"apiKeyId":        usageContext.APIKeyID,
									"groupId":         usageContext.GroupID,
									"reason":          "frozen_switch_target_unresolvable",
								})
							}
							continue
						}
					}
					// T302 重扫过滤：请求级本地耗尽账户在占槽（并发获取）前跳过，
					// 不再空耗并发槽与 RPM 预记；按整池轮次累计，轮次尾统一写一条
					// 审计 metadata。容量失败与可恢复屏蔽账户不在集合内，照常重试。
					if _, locallyExhausted := requestLocalExhaustedAccountIDs[originalAccount.ID]; locallyExhausted {
						rescanSkippedAccountIDs = append(rescanSkippedAccountIDs, originalAccount.ID)
						continue
					}
					// 族级锁死切换边界（父子账户设计 §16.3）：请求首次进入锁死族
					// 后，其余族的候选一律跳过；族内候选照常尝试。族内耗尽由整池
					// 尾部 FamilyLockHoldError 失败闭合，不跨族、不切后备分组。
					if lockedFamilyID != "" && originalAccount.FamilyID != lockedFamilyID {
						continue
					}
					var accountCircuitAttempt *gatewaycircuitAttemptFacade
					if e.Circuits != nil {
						model := requestModelOrEmpty(args.Req)
						confirmationEligible := !timeoutsDisabled
						var confirmationFailuresRequired *int64
						if e.Config.AccountCircuitConfirmationFailuresRequired != nil {
							confirmationFailuresRequired = e.Config.AccountCircuitConfirmationFailuresRequired
						} else {
							confirmationFailuresRequired = ptrInt64(settings.AccountCircuitConfirmationFailuresRequired)
						}
						circuitInput := gatewaycircuit.PrepareAttemptInput{
							Account:                      originalAccount,
							RequestLane:                  requestLane,
							Model:                        stringPtrOrNil(model),
							ConfirmationLeaseDurationMs:  confirmationLeaseDurationMs,
							ConfirmationEligible:         &confirmationEligible,
							ConfirmationFailuresRequired: confirmationFailuresRequired,
							Confirmation:                 args.AccountCircuitConfirmation,
							FailureEvidenceKey:           ptrString(accountCircuitFailureEvidenceKey),
						}
						// T91-6 / B2-M5：同账户安全重试臂也过电路门，但只做准入
						// 判定（CheckDispatchAdmission 不返回 Attempt）：不重复
						// 结算失败、不重复写 confirmation；重试预算、总墙钟与审计
						// 维持既有语义。常规候选仍走完整 PrepareAttempt。
						var preparation gatewaycircuit.PrepareResult
						var preparationErr error
						if coordination.SameAccountRetry != nil {
							preparation, preparationErr = e.Circuits.CheckDispatchAdmission(ctx, circuitInput)
						} else {
							preparation, preparationErr = e.Circuits.PrepareAttempt(ctx, circuitInput)
						}
						if preparationErr != nil {
							return UpstreamDispatchResult{}, preparationErr
						}
						if preparation.Outcome == gatewaycircuit.PrepareBlocked {
							// 熔断拦截是候选跳过的独立原因（区别于请求失败路径的
							// gateway_upstream_response_failed 家族）。Warn 按
							// (accountId, phase) 30s 节流（引擎循环对被拦候选逐次
							// 触发，不节流会随 RPS 线性刷屏）；被拦的每次尝试仍由
							// lastAttempt/audit metadata 完整承载。waitToken 无对应
							// 出参，线索以 accountId + phase 承载（phase 取值
							// CLOSED/SUSPECT/OPEN/HALF_OPEN，罕见 confirmation 不合格
							// 分支可为 CLOSED）。
							e.warnCircuitBlocked(originalAccount.ID, preparation.State.Phase)
							lastAttempt = accountCircuitBlockedAttempt(originalAccount, preparation.State.Phase)
							failedAccountIDs[originalAccount.ID] = struct{}{}
							continue
						}
						accountCircuitAttempt = preparation.Attempt
					}
					// 族级锁死在真正派发前钉住（电路拦截等未派发出口不锁定，
					// 仍允许换族）：之后本请求只在本族子账户之间切换。
					if lockedFamilyID == "" && originalAccount.FamilyLockEnabled && originalAccount.FamilyID != "" {
						lockedFamilyID = originalAccount.FamilyID
						lockedFamilyAccountID = originalAccount.ID
						auditCapture.AddGatewayMetadata("family_lock_engaged", map[string]any{
							"familyId":  lockedFamilyID,
							"accountId": lockedFamilyAccountID,
						})
					}
					kind, singleResult, loopErr := e.dispatchSingleAccount(ctx, dispatchSingleAccountInput{
						args:                                 &args,
						foregroundBusy:                       busy,
						foregroundSuppression:                &foregroundSuppression,
						foregroundRecheck:                    foregroundRetryID == originalAccount.ID,
						familyLocked:                         lockedFamilyID != "",
						coordination:                         coordination,
						originalAccount:                      originalAccount,
						usageContext:                         &usageContext,
						auditCapture:                         auditCapture,
						settings:                             settings,
						timeoutProfile:                       timeoutProfile,
						signal:                               signal,
						requestLane:                          requestLane,
						semanticRetryID:                      semanticRetryID,
						bypassLocalSuppression:               bypassLocalSuppression,
						automaticAccountStateMutationAllowed: automaticAccountStateMutationAllowed,
						accountLockTrafficEnabled:            accountLockTrafficEnabled,
						timeoutsDisabled:                     timeoutsDisabled,
						requestLocalExhaustedAccountIDs:      requestLocalExhaustedAccountIDs,
						proxyExhaustedAccountIDs:             proxyExhaustedAccountIDs,
						activeSameAccountRetryID:             &activeSameAccountRetryID,
						activeAccountLockRetryLease:          &activeAccountLockRetryLease,
						activeAccountLockObservation:         &activeAccountLockObservation,
						primaryDispatchTier:                  primaryDispatchTier,
						observedEscapedTiers:                 observedEscapedTiers,
						failedProxyDispatchKeys:              failedProxyDispatchKeys,
						failedAccountIDs:                     failedAccountIDs,
						recoverableFailedAccountIDs:          recoverableFailedAccountIDs,
						capacityLimitFailures:                &capacityLimitFailures,
						lastAttempt:                          &lastAttempt,
						semanticCommitFailure:                &terminalUpstreamFailure,
						auditAttemptIndex:                    &auditAttemptIndex,
						concurrencyRetryWaitBudgetMs:         &concurrencyRetryWaitBudgetMs,
						capacityWaitTotalMs:                  &capacityWaitTotalMs,
						candidateTotalAccumMs:                &candidateTotalAccumMs,
						sessionAffinityOwnerWaitBudgetMs:     ownerAffinityWaitBudgetMs,
						keyModelFailureBudget:                keyModelFailureBudget,
						accountCircuitAttempt:                accountCircuitAttempt,
						reserveSameAccountRetry:              reserveSameAccountRetry,
						createAccountLockLeaseRelease:        func(bool) func(bool) bool { return createAccountLockLeaseRelease() },
					})
					// BUG-0379（T306）：未派发候选的电路确认句柄兜底结算。放在
					// dispatchSingleAccount 返回之后、分支之前，一处覆盖现在与
					// 将来的全部未派发出口（容量拒绝、Key 池不可用、去重拒绝、
					// 锁行读失败、请求取消、错误上抛、锁死终止等）。结算用
					// WithoutCancel（结算 IO 不随请求取消失效，与
					// attemptoutcomes.go 成功侧结算闭包同口径），失败只记 warn
					// 不改变请求结果；实现首个终态拥有租约（幂等），句柄已被
					// 准入互斥等显式结算点结算时退化为幂等回读。已选中候选的
					// 句柄所有权随结果转出链面 post-verdict，不在此结算。
					if kind != dispatchResultSelected && accountCircuitAttempt != nil {
						_, settleErr := accountCircuitAttempt.ReportUnknown(context.WithoutCancel(ctx))
						if settleErr != nil {
							// 复审 C6：与 gatewaycircuit 内部 releaseAcquiredConfirmation
							// 的既有做法一致，瞬态存储失败重放一次；仍失败只记 warn，
							// 租约由到期回收兜底，不改变请求结果。
							_, settleErr = accountCircuitAttempt.ReportUnknown(context.WithoutCancel(ctx))
						}
						if settleErr != nil {
							slog.Warn("未派发候选的电路确认句柄兜底结算失败",
								"event", "gateway_dispatch_undispatched_circuit_settle_failed",
								"accountId", originalAccount.ID,
								"error", settleErr.Error())
						}
					}
					if loopErr != nil {
						return UpstreamDispatchResult{}, loopErr
					}
					// M-2（BUG-0174）: a single-account terminal skip only ends that
					// account's API-key rotation do/while (upstream-dispatch.ts:619-1859);
					// the candidate for-of loop continues with the next account. There
					// is no "skip rest of cycle" concept in Node — whole-cycle
					// termination happens exclusively through thrown errors (loopErr)
					// or the post-cycle recoverable-wait logic below.
					// BUG-0247 项 3 → BUG-0379：Node :1855 的
					// if (!accountCircuitAttemptTransferred)
					// settleUndispatchedAccountCircuitAttempt 在 Go 引擎曾无对应实现
					// （transferred 标志从无读者，迁移遗留死数据流已删）；现行规则
					// 即上方未选中候选的 ReportUnknown 兜底——每个候选的
					// dispatchSingleAccount 返回后，只要结果未选中就按 unknown
					// 结算该候选的确认句柄。
					if kind == dispatchResultSelected {
						return *singleResult, nil
					}
					if kind == dispatchResultRequestAttemptLimit {
						// C308-1（账户内 API Key 故障隔离设计「64 次真实上游 attempt
						// 安全上限」）：请求级真实出站预算到达是整个请求的终态。在
						// 电路确认句柄兜底结算之后（上方已统一结算）、锁死分支之前
						// 强制释放当前活动锁租约并直接上抛预算终态：不返回
						// AccountLockHoldError，不继续候选/段/整池，由链面渲染固定
						// 503 gateway_request_attempt_limit_exhausted 契约（不切
						// 后备分组——后备分组同样受同一请求预算约束）。
						_ = releaseActiveAccountLockLease(true)
						return UpstreamDispatchResult{}, &UpstreamAttemptError{
							Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
							LastAttempt:            lastAttempt,
							AttemptBudgetExhausted: true,
						}
					}
					if kind == dispatchResultLocked {
						// 锁死门（设计 §3.4）：账号处于 ENGAGED 且未到死亡窗口，
						// 本次真实失败后本请求不得继续同组其他候选、后续分派段
						// 或后备分组。释放发送租约并让下一次预约按 nextRetryAt
						// 等待（§3.5-9），由链面渲染 handoff / 503 交给客户端。
						_ = releaseActiveAccountLockLease(true)
						return UpstreamDispatchResult{}, &AccountLockHoldError{
							AccountID: originalAccount.ID,
							Message:   "账户处于锁死窗口，窗口内不切换其他账户",
						}
					}
				}

				// 段周期结束：本段仍有未释放排除账号时先腾空本轮队列回段释放门结算
				// 翻回（设计 5.1：进入下一段或外层等待前先结算本段软排除）；否则本段
				// 本轮完成，working（整池成员）保持不变，进入下一段。外层等待统一在
				// 全部段候选打完后执行（下方整池 post-cycle）。
				if len(seg.pendingExclusions) > 0 {
					roundQueue = nil
					continue
				}
				continue segmentLoop
			}
		}

		// 整池 post-cycle：外层容量等待 + 抑制复查与可恢复等待（旧实现原位，等待域
		// 从单一活动段恢复为整池 pool；Node postCycleSuppressionFilter ...
		// waitForRecoverableUnavailableState）。
		pool := activeSegmentsPool(activeSegments)
		// T302 重扫过滤审计：本轮候选循环中被请求级本地耗尽集合跳过的账户统一
		// 记一条 metadata（每整池轮次至多一条）。
		if len(rescanSkippedAccountIDs) > 0 {
			auditCapture.AddGatewayMetadata("gateway_dispatch_rescan_skipped_local_exhausted", map[string]any{
				"accountIds": rescanSkippedAccountIDs,
			})
		}
		foregroundRetryID, retryOnlyForeground = "", false
		hasBusy := false
		if busy != nil && len(busy.pending) > 0 && lockedFamilyID == "" && requestAttemptTracker.RealOutboundAttempts() == 0 {
			// 切组未成时本轮可能没有新候选，保留原暂忙归因。
			candidate, index := busy.next(pool)
			hasBusy = index >= 0 && busy.remaining(&args) > 0
			if index >= 0 && lastAttempt == nil {
				lastAttempt = keyModelUnavailableAttempt(candidate, "busy")
			}
		}
		if len(capacityLimitFailures) > 0 || hasBusy {
			// 请求级真实出站预算在容量等待期间已满（T302 复审 P2-2）：本块在
			// 候选循环头之外，最后几次候选可能先以容量拒绝/本地跳过收尾而不再
			// 经过循环头预算检查。预算已满时任何等待都不可能再有出站，直接按
			// 截断终态返回，避免先做整池等待或让链面再进一次后备分组 preflight。
			if requestAttemptTracker != nil && requestAttemptTracker.RealOutboundAttempts() >= e.Config.RequestRealAttemptLimit {
				attempts := requestAttemptTracker.RealOutboundAttempts()
				lastUpstreamURL := ""
				if lastAttempt != nil {
					lastUpstreamURL = lastAttempt.UpstreamURL
				}
				lastAttempt = e.recordRequestRealAttemptLimitExhausted(AccountCandidate{}, attempts, "capacity_wait", lastUpstreamURL, auditCapture)
				// 与循环头截断分支同口径：显式按 resumed（true）释放活动锁租约，
				// 让锁死账户保留 next_retry_at_ms；defer 兜底的 false 会清除下次
				// 重试安排（T302 复审 N-4）。
				_ = releaseActiveAccountLockLease(true)
				return UpstreamDispatchResult{}, &UpstreamAttemptError{
					Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
					LastAttempt:            lastAttempt,
					AttemptBudgetExhausted: true,
				}
			}
			if !serverRetryBudget.HandoffRequired(gatewaypreauth.AvailabilityRecoverableLater, nil) {
				// T302（AI 账户每分钟请求上限设计 §5.2）：容量等待受请求墙钟约束。
				// 单次等待时长取「退避 / RPM 重置剩余」与服务端重试预算剩余、墙钟
				// 可决策预算（GatewayRequestWallBudget.AvailableDecisionMs，扣除
				// 最终响应保留）三者的最小值；nil wall budget 视为无限。墙钟可决策
				// 预算不足以支撑一次有意义尝试（GatewayAttemptStartMinWindowMs）
				// 或裁剪后等待 <=0 时不再等待，结束引擎内整池重试（交链面按既有
				// 终态渲染，不伪造墙钟错误）。
				wallDecisionRemainingMs := int64(math.MaxInt64)
				if gatewayRequestWallBudget != nil {
					waitNowMs := gatewayupstream.NowMs()
					wallRemainingMs, wallErr := gatewayRequestWallBudget.AvailableDecisionMs(gatewayrouting.GatewayRequestWallBudgetDecision{
						NowMs:                  &waitNowMs,
						FinalResponseReserveMs: ptrInt64(gatewayrouting.DefaultGatewayFinalResponseReserveMs),
					})
					if wallErr != nil {
						return UpstreamDispatchResult{}, wallErr
					}
					wallDecisionRemainingMs = wallRemainingMs
				}
				capacityWaitBreak := wallDecisionRemainingMs <= settings.GatewayAttemptStartMinWindowMs
				capacityExitReason := ""
				if capacityWaitBreak {
					capacityExitReason = "wall_budget"
				}
				retryDelayMs := int64(0)
				if !capacityWaitBreak {
					// AI 账户每分钟请求上限设计 §5.2/§5.3：本轮容量失败全部为
					// RPM 且链面未置位单轮切组信号时，保留「等到最近重置点」语义
					// （受墙钟/服务端预算裁剪）——单分组/后备耗尽、媒体创建域与
					// interaction 亲和锚定都属于这一类（T302 复审 P2-1 恢复媒体域
					// 既有等重置点语义）。单轮切组信号置位时改用既有 500ms 级短
					// 退避后交链面切组，不能先等完整的重置窗口。并发或混合失败
					// 始终短退避：并发槽可能随时释放，不盲目长等。
					retryDelayMs = minInt64(upstreamRetryBackoffCap(e.Config.UpstreamRetryBackoffDelaysMs, 1, 500), serverRetryBudget.RemainingMs(nil))
					if !args.CapacityWaitSingleRound && len(capacityLimitFailures) > 0 && allCapacityLimitFailuresAreRPM(capacityLimitFailures) {
						if earliestResetMs := earliestRPMResetWaitMs(capacityLimitFailures); earliestResetMs > 0 {
							// 模型许可可能更早释放。此时不能仅凭较晚的 RPM 重置点结束等待。
							if !hasBusy && earliestResetMs+settings.GatewayAttemptStartMinWindowMs >= wallDecisionRemainingMs {
								// 重置点加启动门槛晚于墙钟可决策窗口：等待后即使容量
								// 恢复也没有足够窗口发起尝试，直接按容量终态返回
								// （T302 复审 N-2：只比较重置点会白等到墙钟耗尽）。
								capacityWaitBreak = true
								capacityExitReason = "reset_beyond_wall"
							} else {
								retryDelayMs = minInt64(earliestResetMs, serverRetryBudget.RemainingMs(nil))
							}
						}
					}
					if !capacityWaitBreak {
						retryDelayMs = minInt64(retryDelayMs, wallDecisionRemainingMs)
						capacityWaitBreak = retryDelayMs <= 0
						if capacityWaitBreak {
							capacityExitReason = "budget_exhausted"
						}
					}
				}
				if capacityWaitBreak {
					if capacityExitReason == "" {
						capacityExitReason = "budget_exhausted"
					}
					// T315：容量等待裁剪出口从审计扩展到进程指标，面板可按原因
					// 区分墙钟不足、重置点超出窗口与预算耗尽。
					gatewayusage.RecordGatewayCapacityWaitExitMetric(capacityExitReason)
					// 不再等待：与 handoff 分支同口径记录容量失败证据后结束整池，
					// 交链面按既有终态渲染（普通分组 RPM 429，其余 503）。
					// 墙钟可决策预算已不足以支撑一次有意义尝试：重入本引擎仍会
					// 在同一边界立即裁剪，导出可恢复账户只会让链面强制等待臂
					// 空转。直接按容量终态结束（T302 复审 P0）。
					if failure := lastCapacityLimitFailure(capacityLimitFailures); failure != nil {
						lastAttempt = capacityLimitFailureAttempt(*failure)
						auditAttemptIndex++
						if err := e.recordAccountCapacityLimitFailure(ctx, usageContext, *failure, auditCapture, auditAttemptIndex); err != nil {
							return UpstreamDispatchResult{}, err
						}
					}
					break wholePoolRound
				}
				if args.CapacityWaitSingleRound {
					// 多分组且仍有未耗尽后备分组：容量失败只做一轮短退避后结束
					// 整池，由链面 switchToFallbackGroup 先切后备分组，避免主组
					// 饱和把墙钟耗尽、健康后备组用不上（设计 §5.2）。媒体创建域
					// 不置位，容量等待仍按既有预算语义进行。
					if hasBusy {
						retryDelayMs = min(foregroundSuppression.clip(retryDelayMs), busy.remaining(&args))
					}
					if err := waitCapacityDelay(signal, serverRetryBudget, retryDelayMs); err != nil {
						return UpstreamDispatchResult{}, err
					}
					if hasBusy {
						for _, id := range foregroundSuppression.ids {
							registerRecoverableAccountFailure(recoverableFailedAccountIDs, id, accountFailureLocalSuppression)
						}
					}
					if hasBusy && busy.remaining(&args) > 0 {
						for _, candidate := range pool {
							if busy.contains(candidate.ID) {
								registerRecoverableAccountFailure(recoverableFailedAccountIDs, candidate.ID, accountFailureCapacity)
							}
						}
					}
					// T302 复审 N-1/P1：多分组单轮出口先把容量失败账户导出；
					// 链面切组未成（下一分组无候选）时可强制回到本组按完整
					// 等待语义恢复，而不是直接 429/503。切组成功时链面不复用
					// 该集合。
					for index := range capacityLimitFailures {
						registerRecoverableAccountFailure(recoverableFailedAccountIDs, capacityLimitFailures[index].account.ID, accountFailureCapacity)
					}
					if failure := lastCapacityLimitFailure(capacityLimitFailures); failure != nil {
						lastAttempt = capacityLimitFailureAttempt(*failure)
						auditAttemptIndex++
						if err := e.recordAccountCapacityLimitFailure(ctx, usageContext, *failure, auditCapture, auditAttemptIndex); err != nil {
							return UpstreamDispatchResult{}, err
						}
					}
					gatewayusage.RecordGatewayCapacityWaitExitMetric("single_round")
					break wholePoolRound
				}
				if hasBusy {
					retryOnlyForeground = len(capacityLimitFailures) == 0 && len(foregroundSuppression.ids) == 0
					switch {
					case retryOnlyForeground:
						retryDelayMs = 0
					case len(capacityLimitFailures) == 0 && foregroundSuppression.retryAt != 0:
						retryDelayMs = foregroundSuppression.clip(max(1, busy.remaining(&args)))
					default:
						retryDelayMs = foregroundSuppression.clip(retryDelayMs)
					}
					id, err := busy.wait(signal, &args, pool, e.KeyModelStore.(foregroundPeeker), retryDelayMs, &lastAttempt)
					if err != nil {
						return UpstreamDispatchResult{}, err
					}
					if id != "" || !retryOnlyForeground {
						foregroundRetryID = id
						continue wholePoolRound
					}
					// 结束模型等待，保留其他可恢复屏蔽的既有收尾。
					retryOnlyForeground = false
				} else {
					if err := waitCapacityDelay(signal, serverRetryBudget, retryDelayMs); err != nil {
						return UpstreamDispatchResult{}, err
					}
					// BUG-0247 项 2：外环容量等待重试刷新预算（Node :1926）。
					concurrencyRetryWaitBudgetMs = e.Config.AccountConcurrencyRetryBudgetMs
					continue wholePoolRound
				}
			}
			if failure := lastCapacityLimitFailure(capacityLimitFailures); failure != nil {
				lastAttempt = capacityLimitFailureAttempt(*failure)
				auditAttemptIndex++
				if err := e.recordAccountCapacityLimitFailure(ctx, usageContext, *failure, auditCapture, auditAttemptIndex); err != nil {
					return UpstreamDispatchResult{}, err
				}
			}
			// 服务端预算已交接：容量终态已定，不再进入后续抑制复查——否则混合池
			// （容量拒绝 + 本地抑制）下 all-suppressed 出口会把 lastAttempt 改写
			// 成 account:locally_suppressed，把 RPM 429 误渲染成 503（T302 复审
			// P2-4）。
			if len(capacityLimitFailures) > 0 {
				gatewayusage.RecordGatewayCapacityWaitExitMetric("handoff")
				break wholePoolRound
			}
		}

		// Post-cycle suppression re-check + recoverable wait (Node
		// postCycleSuppressionFilter ... waitForRecoverableUnavailableState).
		// 等待域为整池 pool（批次 1 回炉裁决）。
		// T302 复审 N-3：整池都是本地抑制/预检半开、没有容量失败时不会进入
		// 上方容量块，但抑制复查与可恢复等待同样会等；预算已满时必须先截断，
		// 否则截断被推迟到等待之后或终态被改写成 locally_suppressed。
		if requestAttemptTracker != nil && requestAttemptTracker.RealOutboundAttempts() >= e.Config.RequestRealAttemptLimit {
			attempts := requestAttemptTracker.RealOutboundAttempts()
			lastUpstreamURL := ""
			if lastAttempt != nil {
				lastUpstreamURL = lastAttempt.UpstreamURL
			}
			lastAttempt = e.recordRequestRealAttemptLimitExhausted(AccountCandidate{}, attempts, "suppression_wait", lastUpstreamURL, auditCapture)
			_ = releaseActiveAccountLockLease(true)
			return UpstreamDispatchResult{}, &UpstreamAttemptError{
				Message:                "请求内上游真实尝试次数已达安全上限，停止后续尝试",
				LastAttempt:            lastAttempt,
				AttemptBudgetExhausted: true,
			}
		}
		var postCycleSuppressionFilter SuppressionFilterResult
		if bypassLocalSuppression {
			postCycleSuppressionFilter = localSuppressionBypassResult(pool)
		} else {
			filter, err := e.Suppression.FilterAsync(ctx, pool, SuppressionFilterOptions{})
			if err != nil {
				return UpstreamDispatchResult{}, err
			}
			postCycleSuppressionFilter = filter
		}
		recoverableAccountIDs := map[string]struct{}{}
		for _, id := range postCycleSuppressionFilter.SuppressedAccountIDs {
			recoverableAccountIDs[id] = struct{}{}
		}
		for _, id := range postCycleSuppressionFilter.PrecheckSuppressedAccountIDs {
			recoverableAccountIDs[id] = struct{}{}
		}
		var recoverableAccounts []AccountCandidate
		for _, account := range pool {
			if _, recoverable := recoverableAccountIDs[account.ID]; recoverable {
				recoverableAccounts = append(recoverableAccounts, account)
			}
		}
		if len(recoverableAccounts) == 0 || !args.WaitForRecoverableFailures {
			// 旧整池终止分支原位恢复：无可恢复失败即最终失败。段候选已在同一整池
			// 周期内逐段打过，不再存在"段级终止进入下一段"的中间态。
			// T302 复审 N-1：单轮切组信号使 WaitForRecoverableFailures=false 时，
			// 本地抑制/预检半开账户仍应作为可恢复失败导出，链面切组未成后可回到
			// 本组等待恢复（未导出会直接 503）。
			if !args.WaitForRecoverableFailures {
				for _, account := range recoverableAccounts {
					registerRecoverableAccountFailure(recoverableFailedAccountIDs, account.ID, accountFailureLocalSuppression)
				}
			}
			break wholePoolRound
		}
		var suppressionFilter SuppressionFilterResult
		if len(recoverableAccounts) == len(pool) {
			suppressionFilter = postCycleSuppressionFilter
		} else {
			filter, err := e.Suppression.FilterAsync(ctx, recoverableAccounts, SuppressionFilterOptions{})
			if err != nil {
				return UpstreamDispatchResult{}, err
			}
			suppressionFilter = filter
		}
		if !suppressionFilter.AllSuppressed {
			if serverRetryBudget.HandoffRequired(gatewaypreauth.AvailabilityRecoverableLater, nil) {
				break wholePoolRound
			}
			retryDelayMs := minInt64(upstreamRetryBackoffCap(e.Config.UpstreamRetryBackoffDelaysMs, 2, 3000), serverRetryBudget.RemainingMs(nil))
			accountIDs := make([]string, 0, len(suppressionFilter.Accounts))
			for _, account := range suppressionFilter.Accounts {
				accountIDs = append(accountIDs, account.ID)
			}
			auditCapture.AddGatewayMetadata("recoverable_upstream_failure_dispatch_wait", map[string]any{
				"accountIds":            accountIDs,
				"retryDelayMs":          retryDelayMs,
				"remainingWaitBudgetMs": serverRetryBudget.RemainingMs(nil),
			})
			serverRetryBudget.BeginNoAvailableWait(nil)
			if err := waitForDelayMs(signal, retryDelayMs); err != nil {
				serverRetryBudget.PauseNoAvailableWait(nil)
				if err == context.Canceled {
					return UpstreamDispatchResult{}, &UpstreamRequestAbortedError{Message: "请求已取消"}
				}
				return UpstreamDispatchResult{}, err
			}
			serverRetryBudget.PauseNoAvailableWait(nil)
			if serverRetryBudget.HandoffRequired(gatewaypreauth.AvailabilityRecoverableLater, nil) {
				break wholePoolRound
			}
			clearRecoverableProxyDispatchFailures(failedProxyDispatchKeys)
			// 代理记忆撤销意味着这些账户允许重新评估：同步撤销本地耗尽登记，
			// 否则重扫过滤器会继续跳过它们（T302 复审 P2-1）。仍保留终态记忆
			// 的账户会在重扫时再次以 proxy:skipped 结束。
			for accountID := range proxyExhaustedAccountIDs {
				delete(requestLocalExhaustedAccountIDs, accountID)
				delete(proxyExhaustedAccountIDs, accountID)
			}
			degradation := e.Degradation.OrderSync(suppressionFilter.Accounts, args.ModelPriority)
			rebuildSegmentsAfterPoolReorder(degradation.Accounts)
			continue wholePoolRound
		}
		precheckRuntimeScopes := suppressionFilter.PrecheckSuppressedRuntimeScopes
		allBlockedByPrecheck := len(precheckRuntimeScopes) > 0 &&
			suppressionFilter.PrecheckSuppressedAccountIDs != nil &&
			len(suppressionFilter.PrecheckSuppressedAccountIDs) == len(pool)
		waitStartedAtMs := gatewayupstream.NowMs()
		deadlineAtMs := serverRetryBudget.DeadlineAtMs(&waitStartedAtMs)
		scopeCandidates := make([]string, 0, len(precheckRuntimeScopes))
		for _, scope := range precheckRuntimeScopes {
			scopeCandidates = append(scopeCandidates, scope.RuntimeKey+"@"+formatInt64(scope.Generation))
		}
		sort.Strings(scopeCandidates)
		scopeKey := recoverableDispatchSuppressionScopeKey(
			usageContext.SystemAccountID,
			usageContext.APIKeyID,
			usageContext.GroupID,
			requestModelOrEmpty(args.Req),
			strings.Join(scopeCandidates, ","),
		)
		var waitState SuppressionFilterResult
		if e.RecoverableWait != nil {
			waitErr := func() error {
				defer serverRetryBudget.PauseNoAvailableWait(&waitStartedAtMs)
				state, err := e.RecoverableWait.WaitForState(ctx, SuppressionWaitInput{
					ScopeKey: scopeKey,
					Reason:   waitReason(allBlockedByPrecheck),
					Refresh: func(ctx context.Context) (SuppressionFilterResult, error) {
						return e.Suppression.FilterAsync(ctx, recoverableAccounts, SuppressionFilterOptions{})
					},
					IsReady:                  func(state SuppressionFilterResult) bool { return !state.AllSuppressed },
					NextRetryAfterMs:         func(state SuppressionFilterResult) *int64 { return state.NextRetryAfterMs },
					AuditCapture:             auditCapture,
					MaxWaitMs:                serverRetryBudget.RemainingMs(&waitStartedAtMs),
					RequestStartedAtMs:       waitStartedAtMs,
					DeadlineAtMs:             deadlineAtMs,
					RouteCoordinationBudget:  coordination.RouteCoordinationBudget,
					GatewayRequestWallBudget: gatewayRequestWallBudget,
					Signal:                   signal,
				})
				if err != nil {
					return err
				}
				waitState = state
				return nil
			}()
			if waitErr != nil {
				if waitErr == context.Canceled {
					return UpstreamDispatchResult{}, &UpstreamRequestAbortedError{Message: "请求已取消"}
				}
				return UpstreamDispatchResult{}, waitErr
			}
		} else {
			serverRetryBudget.PauseNoAvailableWait(&waitStartedAtMs)
			waitState = suppressionFilter
		}
		if !waitState.AllSuppressed {
			clearRecoverableProxyDispatchFailures(failedProxyDispatchKeys)
			// 同 P2-1：代理记忆撤销时同步撤销本地耗尽登记，允许这些账户重试；
			// 终态代理记忆仍会让对应账户在重扫时以 proxy:skipped 结束。
			for accountID := range proxyExhaustedAccountIDs {
				delete(requestLocalExhaustedAccountIDs, accountID)
				delete(proxyExhaustedAccountIDs, accountID)
			}
			degradationWait := e.Degradation.OrderSync(waitState.Accounts, args.ModelPriority)
			rebuildSegmentsAfterPoolReorder(degradationWait.Accounts)
			continue wholePoolRound
		}

		auditCapture.AddGatewayMetadata("local_account_suppression_dispatch_exhausted", map[string]any{
			"suppressedCount": suppressionFilter.SuppressedCount,
			"accountCount":    len(args.Accounts),
		})
		// T302 复审 N-1：等待耗尽后仍被本地短屏蔽/预检半开的账户是可恢复失败，
		// 导出给链面；切组未成且预算未交接时可强制等待恢复，而不是直接 503。
		for _, accountID := range suppressionFilter.SuppressedAccountIDs {
			registerRecoverableAccountFailure(recoverableFailedAccountIDs, accountID, accountFailureLocalSuppression)
		}
		for _, accountID := range suppressionFilter.PrecheckSuppressedAccountIDs {
			registerRecoverableAccountFailure(recoverableFailedAccountIDs, accountID, accountFailureLocalSuppression)
		}
		if err := throwIfRequestAborted(signal); err != nil {
			return UpstreamDispatchResult{}, err
		}
		first := firstAccountOr(args.Accounts)
		lastAttempt = &UpstreamAttempt{
			AccountID:                 firstAccountIDOr(args.Accounts, "local_suppression"),
			AccountName:               firstAccountNameOr(args.Accounts),
			ProviderCode:              first.VendorCode,
			ProviderProtocolProfileID: first.ProviderProtocolProfileID,
			ProtocolCode:              first.ProtocolCode,
			ProtocolVersion:           first.ProtocolVersion,
			UpstreamURL:               "account:locally_suppressed",
			Message:                   "所有上游账户仍处于本地短期屏蔽",
		}
		break wholePoolRound
	}
	// 周期后的 continue/break 语义映射（设计 5.1 逐段状态机 + 整池等待域）：
	//   - 段内 continue → 回段释放门：先结算本段未释放排除账号（翻回），随后
	//     进入下一段；
	//   - 整池 continue（容量等待重试/Ready 重排、可恢复等待恢复）→ 按整池新
	//     顺序重建段后重新进入段循环（reload 顺序重新生成 opaque 段 ID）；
	//   - 整池 break（无可恢复失败、等待预算移交、本地抑制耗尽）→ 走既有
	//     UpstreamAttemptError 最终失败路径。

	// 速度优先可能只传入预占目标。锁死族与普通耗尽共用不可重放判定，
	// 避免在语义提交后恢复本轮窗口外的同族候选。
	terminalUpstreamFailure = terminalUpstreamFailure || (lastAttempt != nil && lastAttempt.SemanticCommitted)
	if lockedFamilyID != "" {
		return UpstreamDispatchResult{}, &FamilyLockHoldError{
			FamilyID:                lockedFamilyID,
			AccountID:               lockedFamilyAccountID,
			Message:                 "账户所属族已锁死，族内无可用账户，本次请求不切换到其他族",
			TerminalUpstreamFailure: terminalUpstreamFailure,
		}
	}

	return UpstreamDispatchResult{}, &UpstreamAttemptError{
		Message:                 buildUpstreamAttemptFailureMessage(len(args.Accounts), lastAttempt),
		LastAttempt:             lastAttempt,
		FailedAccountIDs:        setToSlice(failedAccountIDs),
		RecoverableAccountIDs:   setToSlice(recoverableFailedAccountIDs),
		TerminalUpstreamFailure: terminalUpstreamFailure,
	}
}

// waitReason mirrors the reason ternary.
func waitReason(allBlockedByPrecheck bool) string {
	if allBlockedByPrecheck {
		return "precheck_half_open"
	}
	return "local_account_suppression_dispatch"
}

// sameAccountRetryFits 与下一次出站的严格大于边界一致。先扣收尾，
// 再做减法，避免将外部锁时长与启动窗口相加时溢出。
func sameAccountRetryFits(remainingMs, delayMs, minimumMs int64) bool {
	available := remainingMs - gatewayrouting.DefaultGatewayFinalResponseReserveMs
	return available > minimumMs && available-minimumMs > delayMs
}

// upstreamRetryBackoffCap selects the attempt-loop backoff cap at the given
// semantic slot (EngineConfig.UpstreamRetryBackoffDelaysMs, R4 test injection
// point). A nil slice or a missing index falls back to the production
// hardcoded value, so the default construction stays byte-identical with the
// pre-injection behaviour.
func upstreamRetryBackoffCap(delays []int64, index int, fallback int64) int64 {
	if index >= 0 && index < len(delays) {
		return delays[index]
	}
	return fallback
}

// Account lock wait outcomes.
const (
	accountLockWaitCompleted    = "completed"
	accountLockWaitWall         = "wall"
	accountLockWaitCoordination = "coordination"
	accountLockWaitAborted      = "aborted"
)

// waitForAccountLockDelay mirrors waitForAccountLockDelay.
func (e *Engine) waitForAccountLockDelay(
	signal context.Context,
	accountID, leaseID string,
	delayMs int64,
	gatewayRequestWallBudget *gatewayrouting.GatewayRequestWallBudget,
	routeCoordinationBudget *gatewayrouting.RouteCoordinationBudget,
) (string, error) {
	delayMs = maxInt64(0, delayMs)
	if delayMs <= 0 {
		return accountLockWaitCompleted, nil
	}
	nowMs := gatewayupstream.NowMs()
	wallRemainingMs, err := gatewayRequestWallBudget.AvailableDecisionMs(gatewayrouting.GatewayRequestWallBudgetDecision{
		NowMs:                  &nowMs,
		FinalResponseReserveMs: ptrInt64(gatewayrouting.DefaultGatewayFinalResponseReserveMs),
	})
	if err != nil {
		return "", err
	}
	coordinationRemainingMs := routeCoordinationBudget.RemainingMs(nowMs)
	if delayMs > wallRemainingMs {
		return accountLockWaitWall, nil
	}
	if delayMs > coordinationRemainingMs {
		return accountLockWaitCoordination, nil
	}
	snapshot := routeCoordinationBudget.Snapshot(nowMs)
	waitToken := "account-lock:" + accountID + ":" + firstNonEmpty(leaseID, uuid4String())
	started, err := routeCoordinationBudget.BeginWait(gatewayrouting.RouteCoordinationBudgetTransitionInput{
		WaitToken:       waitToken,
		ExpectedVersion: snapshot.Version,
		NowMs:           &nowMs,
	})
	if err != nil {
		return "", err
	}
	if started.Outcome != gatewayrouting.BudgetTransitionApplied {
		return accountLockWaitCoordination, nil
	}
	defer func() {
		pauseNow := gatewayupstream.NowMs()
		// 版本冲突等 outcome 属预期业务态（等待预算语义），维持既有静默；
		// 真实 error 路径不允许静默——等待时长未被登记，告警留痕。
		if _, err := routeCoordinationBudget.PauseWait(gatewayrouting.RouteCoordinationBudgetTransitionInput{
			WaitToken:       waitToken,
			ExpectedVersion: started.Snapshot.Version,
			NowMs:           &pauseNow,
		}); err != nil {
			slog.Warn("账户锁等待的路由协调预算暂停失败，等待时长未被登记",
				"event", "gateway_route_coordination_pause_wait_failed",
				"waitToken", waitToken,
				"version", started.Snapshot.Version,
				"error", err.Error())
		}
	}()
	if err := waitForDelayMs(signal, delayMs); err != nil {
		return accountLockWaitAborted, nil
	}
	return accountLockWaitCompleted, nil
}

// 本地容量拒绝 attempt 的 upstreamURL 标记（设计 §5.1/§5.5）：分类器
// classifyGatewayDispatchExhaustion 与审计/usage 投影按标记分流。
const (
	capacityLimitUpstreamURLConcurrency = "concurrency:limit"
	capacityLimitUpstreamURLRPM         = "rpm:limit"
)

// AccountCapacityLimitFailure mirrors the local type. kind 区分并发与 RPM 归属
// （设计 §5.1），retryAfterMs 是 RPM 拒绝的重置等待（毫秒，最小 1；并发为 0）。
type AccountCapacityLimitFailure struct {
	account      AccountCandidate
	message      string
	kind         string
	retryAfterMs int64
}

func lastCapacityLimitFailure(failures []AccountCapacityLimitFailure) *AccountCapacityLimitFailure {
	if len(failures) == 0 {
		return nil
	}
	return &failures[len(failures)-1]
}

// capacityLimitFailureAttempt 由容量失败记录恢复终态 lastAttempt（T302 复审
// P1-2）：单轮退出前若后续候选留下本地跳过标记（Key 池不可用/去重拒绝/代理
// 不可用等），客户端会拿到 503 而非容量失败应有的 429 + Retry-After。容量失败
// 是引擎耗尽本轮的真实原因，退出前必须把它放回 lastAttempt。
func capacityLimitFailureAttempt(failure AccountCapacityLimitFailure) *UpstreamAttempt {
	upstreamURL := capacityLimitUpstreamURLConcurrency
	if failure.kind == AccountCapacityFailureKindRPM {
		upstreamURL = capacityLimitUpstreamURLRPM
	}
	attempt := accountCapacityLimitAttempt(failure.account, upstreamURL, failure.message)
	attempt.RetryAfterMs = failure.retryAfterMs
	return attempt
}

// allCapacityLimitFailuresAreRPM 判定本轮容量失败是否全部为 RPM（设计 §5.2/
// §5.3：全 RPM 才允许把等待封顶到最近重置点，混合失败保持既有短退避）。
func allCapacityLimitFailuresAreRPM(failures []AccountCapacityLimitFailure) bool {
	for _, failure := range failures {
		if failure.kind != AccountCapacityFailureKindRPM {
			return false
		}
	}
	return len(failures) > 0
}

// earliestRPMResetWaitMs 返回本轮 RPM 失败中最小的重置等待（毫秒；无 RPM 失败
// 返回 0），供分组整池等待的“封顶到最近重置点”消费。
func earliestRPMResetWaitMs(failures []AccountCapacityLimitFailure) int64 {
	earliest := int64(0)
	for _, failure := range failures {
		if failure.kind != AccountCapacityFailureKindRPM || failure.retryAfterMs <= 0 {
			continue
		}
		if earliest == 0 || failure.retryAfterMs < earliest {
			earliest = failure.retryAfterMs
		}
	}
	return earliest
}

// recordAccountCapacityLimitFailure mirrors recordAccountCapacityLimitFailure.
// 审计/usage 字段按设计 §5.5 分流：RPM 走 errorCode="account_rpm_limit" +
// upstreamURL="rpm:limit"，并发保持既有 account_concurrency_limit；失败归因
// 均为 gateway_capacity。
func (e *Engine) recordAccountCapacityLimitFailure(
	ctx context.Context,
	usageContext gatewaypreauth.GatewayFailureUsageContext,
	failure AccountCapacityLimitFailure,
	auditCapture AuditCapture,
	auditAttemptIndex int,
) error {
	attemptStartedAt := gatewayupstream.NowMs()
	upstreamURL := capacityLimitUpstreamURLConcurrency
	errorCode := "account_concurrency_limit"
	if failure.kind == AccountCapacityFailureKindRPM {
		upstreamURL = capacityLimitUpstreamURLRPM
		errorCode = "account_rpm_limit"
	}
	if e.Usage != nil {
		if err := e.Usage.RecordFailedUpstreamAttempt(ctx, nil, usageContext, failure.account, FailedAttemptRecord{
			UpstreamURL:        upstreamURL,
			StartedAt:          attemptStartedAt,
			ErrorMessage:       failure.message,
			FailureAttribution: "gateway_capacity",
		}); err != nil {
			return err
		}
	}
	auditCapture.RecordFailedDispatchAttempt(FailedDispatchAttemptInput{
		Account:      failure.account,
		AttemptIndex: auditAttemptIndex,
		UpstreamURL:  upstreamURL,
		StartedAtMs:  attemptStartedAt,
		ErrorPhase:   "dispatch",
		ErrorCode:    errorCode,
		ErrorMessage: failure.message,
	})
	return nil
}

// buildUpstreamAttemptFailureMessage mirrors buildUpstreamAttemptFailureMessage.
func buildUpstreamAttemptFailureMessage(accountCount int, lastAttempt *UpstreamAttempt) string {
	prefix := "所有上游账户均失败"
	if accountCount == 1 {
		prefix = "上游账户请求失败"
	}
	if lastAttempt == nil {
		return prefix
	}
	result := lastAttempt.Message
	if result == "" && lastAttempt.HasStatus {
		result = formatInt64(int64(lastAttempt.Status))
	}
	if result == "" {
		result = "未知错误"
	}
	upstreamURL := lastAttempt.UpstreamURL
	return prefix + "；最后一次尝试 " + lastAttempt.AccountName + " " + upstreamURL + " 返回 " + result
}

// recoverableDispatchSuppressionScopeKey mirrors
// recoverableDispatchSuppressionScopeKey.
func recoverableDispatchSuppressionScopeKey(systemAccountID, apiKeyID, groupID, model, candidates string) string {
	return strings.Join([]string{systemAccountID, apiKeyID, groupID, model, candidates}, ":")
}

// accountPhysicalCredentialKey mirrors accountPhysicalCredentialKey.
func accountPhysicalCredentialKey(account AccountCandidate) string {
	if account.CredentialSourceAccountID != nil {
		if trimmed := trimString(*account.CredentialSourceAccountID); trimmed != "" {
			return trimmed
		}
	}
	return account.ID
}

// gatewayAccountRuntimeKey mirrors gatewayAccountRuntimeKey
// (runtime/account-runtime-keys.ts) via the shared gatewaycircuit contract:
// a bare account keys as `id`, an authorized binding keys as
// `id:authorized:system:group:authz`. M-9（BUG-0174）: the previous five-part
// `system:owner:provider:profile:id` composite is retired so dispatch
// identities match gatewaycircuit confirmations (and the Node baseline);
// per-authorized-binding attempt identity therefore distinguishes bindings
// of the same account. Authorized accounts missing the binding context
// return the Node error ('授权账户运行态键缺少绑定上下文').
func gatewayAccountRuntimeKey(account AccountCandidate) (string, error) {
	bindingSystemAccountID := ""
	if account.BindingSystemAccountID != nil {
		bindingSystemAccountID = *account.BindingSystemAccountID
	}
	boundGroupID := ""
	if account.BoundGroupID != nil {
		boundGroupID = *account.BoundGroupID
	}
	authorizationID := ""
	if account.AccountAuthorizationID != nil {
		authorizationID = *account.AccountAuthorizationID
	}
	return gatewaycircuit.GatewayAccountRuntimeKey(gatewaycircuit.SuppressibleGatewayAccount{
		ID:                     account.ID,
		AccountAccessType:      account.AccountAccessType,
		BindingSystemAccountID: bindingSystemAccountID,
		BoundGroupID:           boundGroupID,
		AccountAuthorizationID: authorizationID,
	})
}

// gatewayAccountDispatchPriorityTier adapts the gatewayproxyhealth tier.
func gatewayAccountDispatchPriorityTier(account AccountCandidate, priority *gatewayrouting.GatewayAccountModelPriority) string {
	priorityValue := float64(account.Priority)
	return gatewayproxyhealthTierOf(gatewayproxyhealthViewOf(account), priorityValue, priority)
}

// gatewayForegroundAccountCircuitFailureEvidenceKey mirrors
// gatewayForegroundAccountCircuitFailureEvidenceKey.
func (e *Engine) gatewayForegroundAccountCircuitFailureEvidenceKey(req *gatewaypreauth.GatewayRequest, usageContext gatewaypreauth.GatewayFailureUsageContext) string {
	if session := e.explicitAccountCircuitSessionIdentity(req); session.source != "" && session.value != "" {
		return accountCircuitEvidenceDigest(map[string]any{
			"source":          "explicit_session",
			"systemAccountId": usageContext.SystemAccountID,
			"session":         session.value,
		})
	}
	clientIP := strings.ToLower(trimString(usageContext.ClientIP))
	if clientIP != "" {
		return accountCircuitEvidenceDigest(map[string]any{
			"source":          "gateway_caller",
			"systemAccountId": usageContext.SystemAccountID,
			"clientIp":        clientIP,
		})
	}
	return accountCircuitEvidenceDigest(map[string]any{
		"source":          "gateway_unknown_caller",
		"systemAccountId": usageContext.SystemAccountID,
	})
}

type circuitSessionIdentity struct {
	source string
	value  string
}

func (e *Engine) explicitAccountCircuitSessionIdentity(req *gatewaypreauth.GatewayRequest) circuitSessionIdentity {
	if e.SessionIdentity == nil {
		return circuitSessionIdentity{}
	}
	identity := e.SessionIdentity(req)
	value := trimString(identity.SessionID)
	if value == "" {
		return circuitSessionIdentity{}
	}
	source := identity.SemanticNamespace
	if source == "" {
		source = "gateway_session"
	}
	return circuitSessionIdentity{source: source, value: value}
}

// SessionIdentityView mirrors the consumed session identity fields.
type SessionIdentityView struct {
	SessionID         string
	SemanticNamespace string
}

func accountCircuitEvidenceDigest(value any) string {
	payload, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

func setToSlice(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	return out
}

func firstAccountOr(accounts []AccountCandidate) AccountCandidate {
	if len(accounts) > 0 {
		return accounts[0]
	}
	return AccountCandidate{}
}

func firstAccountIDOr(accounts []AccountCandidate, fallback string) string {
	if len(accounts) > 0 {
		return accounts[0].ID
	}
	return fallback
}

func firstAccountNameOr(accounts []AccountCandidate) string {
	if len(accounts) == 1 {
		if accounts[0].Name != "" {
			return accounts[0].Name
		}
		return "上游账户"
	}
	return "上游账户"
}

func formatInt64(value int64) string {
	return int64ToString(value)
}

func int64ToString(value int64) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits []byte
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

func ptrInt64(value int64) *int64 { return &value }

func ptrString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func stringPtrOrNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

var errMissingCoordination = &upstreamDispatchConfigError{message: "fetchFirstAvailableUpstream requires shared request coordination context"}

type upstreamDispatchConfigError struct{ message string }

func (e *upstreamDispatchConfigError) Error() string { return e.message }

// isTransientSameAccountHttpStatus mirrors isTransientSameAccountHttpStatus.
func isTransientSameAccountHttpStatus(status int) bool {
	return status == 408 || status == 425 || status == 429 || (status >= 500 && status <= 599)
}
