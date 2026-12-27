package main

// v1DispatchLoop 族：/v1 请求的派发循环核心（Node routes.ts second half）——
// dispatch while(true) 循环、调度错误结算与终端渲染、route-action /
// api-key 分组回退切换、请求级耗尽集与 client-IP 并发槽释放收集。
// 自 chain_v1.go 按职责拆出（REFACTOR-0007 文件内拆分）；被移动的函数体
// 逐字节保持。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycodex"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// ---------------------------------------------------------------------------
// dispatch loop with the api-key group fallback (routes.ts second half)
// ---------------------------------------------------------------------------

// superTargetOutcome 是一次外层超级分组目标的失败分类（设计 §4.2）。
type superTargetOutcome struct {
	GroupID        string
	Classification string
	MemberSkips    []gatewaypreauth.NormalRouteMemberSkip
}

const (
	superTargetNoCandidate       = "no_candidate"
	superTargetCapacityExhausted = "capacity_exhausted"
	superTargetUpstreamExhausted = "upstream_exhausted"
	// superTargetProxyExhausted 表示目标最后一次尝试是代理链路/代理配置
	// 失败，且没有容量或真实上游耗尽等更强分类（T331）。与 upstream_exhausted
	// 并列参与聚合：任一真实上游耗尽仍按 upstream 记，只有纯代理耗尽才把
	// 审计 outcome 改判 proxy_failed；客户端 payload 不变。
	superTargetProxyExhausted = "proxy_exhausted"
	superTargetNonReplayable  = "non_replayable"
)

// v1LastAttemptAccount 是本请求最近一次真实发起上游尝试的账号归属快照
// （T235）。链面只保留失败 usage 行需要的字段，避免把完整账号密文/配置
// 挂在 loop 生命周期上；nil = 本请求尚未发起任何上游尝试。
type v1LastAttemptAccount struct {
	ID                        string
	GroupID                   string
	BoundGroupID              string
	OwnerSystemAccountID      string
	AccessType                string
	AuthorizationID           string
	AuthorizationSourceType   string
	AuthorizationSourceTeamID string
	// GroupOwnerSystemAccountID / GroupAccessType / Group* 是账号自带的
	// 分组访问五元组：BoundGroupID 非空（超级分组成员组 / 授权绑定）时，
	// 失败 usage 行必须按成员组成套记账，不能与窗口组作用域混搭。
	GroupOwnerSystemAccountID      string
	GroupAccessType                string
	GroupAuthorizationID           string
	GroupAuthorizationSourceType   string
	GroupAuthorizationSourceTeamID string
}

// v1DispatchLoop carries the mutable per-request state of the Node dispatch
// loop (routes.ts:537-566 locals): the current preflight context, the
// visited-group markers of resolveRouteAction (routeActionVisitedGroupIds) and
// switchToFallbackGroup (enteredRouteGroupIds), and the fallback hop counter.
type v1DispatchLoop struct {
	c                   *gatewayChain
	req                 *gatewaypreauth.GatewayRequest
	res                 *gatewaypreauth.TrackingWriter
	auditCapture        gatewaypreauth.AuditCaptureContext
	requestSnapshot     gatewaypreauth.UsageRequestSnapshot
	budgets             requestBudgets
	foregroundBusy      gatewaydispatch.ForegroundBusyWindow
	modelDemand         *chainDemandRound
	emergencyUsed       bool
	emergencyAccountIDs map[string]bool
	serverRetryBudget   *gatewaypreauth.ServerRetryBudget
	startedAt           int64
	endpoint            string
	traceID             string
	// lastAttemptAccount 由引擎 OnUpstreamAttemptStarted 回调刷新（T235）：
	// 请求级失败 usage 行据此补齐账号归属，避免真实调用过上游的失败被前端
	// 显示为「未分配账号」。只在请求 goroutine 内同步读写（引擎在调度调用
	// 栈内触发回调），不得被异步 goroutine 访问。
	lastAttemptAccount  *v1LastAttemptAccount
	current             *gatewaypreauth.DispatchContext
	actionVisitedGroups map[string]bool
	enteredGroups       map[string]bool
	fallbackSwitches    int
	// sessionAffinityOwnerWaitBudgetMs 是请求级 owner 等待额度：跨 attempt/
	// 回退组复用同一指针，首次按准备期剩余初始化，之后只减不增。
	sessionAffinityOwnerWaitBudgetMs *int64
	// exhaustedAccounts is the request-level exhausted set (Node
	// exhaustedAccountIds, routes.ts:568): every non-recoverable failed
	// account of an UpstreamAttemptError enters it, and switchToFallbackGroup
	// hands it to the fallback candidate window as excludedAccountIds
	// (routes.ts:625).
	exhaustedAccounts map[string]struct{}
	// streamRetryExcludedAccounts is the per-group stream server-retry
	// exclusion set (Node streamServerRetryExcludedAccountIds, routes.ts:540):
	// accounts the response layer's RetryUpstream verdict asked to avoid.
	// switchToFallbackGroup resets it on a group switch (routes.ts:652).
	streamRetryExcludedAccounts map[string]struct{}
	// failedProxyDispatchKeys 是请求级代理链路失败记忆（T324）：run 起点惰性
	// 初始化，跨 fallback 切组、强制重入、流式重试等全部引擎调用复用，保证
	// 「本轮后续绑定同一代理的账户跳过」不因分组切换失效。只在请求 goroutine
	// 内读写，容量由引擎写入侧 256 上限约束。
	failedProxyDispatchKeys map[string]gatewaydispatch.ProxyDispatchFailure
	// streamServerRetryCount mirrors Node streamServerRetryCount (routes.ts:
	// 541) for the stream_server_retry_dispatch audit metadata.
	streamServerRetryCount int
	// lastPreCommitSwitchSignature（BUG-0298）记录上一次"检查拦截命中且加密
	// 上下文信号未命中"换号的上游失败签名（错误码+文案）：连续两次签名一致
	// 判定同源（同一上游拒绝形状），停止级联候选，走既有耗尽契约。仅覆盖
	// ResponseInspection 非 nil 的换号 verdict；检查未命中换号（无决策对象可
	// 签名）与恢复臂重放（专用通道）不受影响。切组时不重置本签名——这是裁决
	// 而非遗漏：触发跨组即停需两组的首末失败逐字节同码同文案，对另一账户池
	// 仍是系统性上游故障的较强证据；勿按与 streamRetryExcludedAccounts 的
	// 对称性在此补重置。
	lastPreCommitSwitchSignature string
	// accountLockObservation 是本请求最近一次成功派发带出的锁行观察
	// （UpstreamDispatchResult.AccountLockObservation）：速度优先结算等不再
	// 持有 dispatched 的出口用它按引擎 M4 规则决定读取失败时是否 fail-closed。
	accountLockObservation *gatewaydispatch.AccountLockObservation
	// compactWaitHeartbeat 是 codex 压缩 SSE 请求在上游派发等待期的专属保活
	// 心跳（Node activeCompactSseWaitHeartbeat，routes.ts:1229-1239：10s 间隔
	// 写出 compaction 保活块，防客户端/中间层在压缩长等待期空闲断连）。
	// 每轮 fetch 前创建 Start、fetch 返回即停；nil = 非压缩等待保活场景。
	compactWaitHeartbeat *gatewayresponse.GatewaySseWaitHeartbeat
	// compactWaitKeepalive 是压缩等待保活判定的准备层预计算布尔（调度内核
	// 通用化设计 5.6）：preflight 上下文就绪后由 compactWaitKeepaliveOf 一次
	// 判定，预算等待心跳排除（handler 装配点）与每轮压缩保活挂载
	//（startCompactSseWaitHeartbeat）只消费该布尔，不再每轮重投影画像条件。
	// 判定输入（请求流式性 + codex 画像 + compaction 期望 + responses_sse
	// 协议）均为请求级冻结量，组回退换代重解析同一请求不改变取值。
	compactWaitKeepalive bool
	// forceRecoverableFailureWait 镜像 Node routes.ts:566/1483：切组未成但仍有
	// 可恢复账户且等待预算未到 recoverable_later 交接点时置位——下一轮引擎
	// 调用强制进入可恢复等待（优先等即将恢复的账户，保住亲和）。
	forceRecoverableFailureWait bool
	// recoverableFailureWaitForced 记录本请求已强制等待过一次可恢复失败。引擎
	// 重入后若仍无可切分组且再次导出可恢复账户（例如协调预算已耗尽、墙钟裁剪
	// 后容量无法再等），不得无限置位重入；此时落入耗尽渲染，保证请求有界。
	recoverableFailureWaitForced bool
	// superTargetOutcomes 记录超级分组外层目标的失败分类（超级分组设计 §4.2）：
	// no_candidate / capacity_exhausted / proxy_exhausted / upstream_exhausted /
	// non_replayable。
	// 只对含超级分组绑定的请求收集，terminal 聚合后映射 429/503 契约。
	superTargetOutcomes []superTargetOutcome
	// ---- W4-B（BUG-0175 D-114）speed-first per-request 状态
	//（routes.ts:542-546 locals）----
	// speedFirstByteRetryCount 是本请求已执行的速度优先切号次数（上限
	// maxFirstByteRetriesPerRequest）；组切换时清零（routes.ts:656/787）。
	// 主循环独占；决策闭包只读轮次快照 speedFirstCycleRetryCount。
	speedFirstByteRetryCount int
	// speedFirstRetryCandidateAccountIds 非空时把候选窗口收窄到保留目标
	//（routes.ts:921-923）。
	speedFirstRetryCandidateAccountIds map[string]struct{}
	// speedFirstCutoverReservation 携带跨次派发的切换预留（目标并发槽）；
	// 每次派发前取走（routes.ts:1103-1104）。主循环独占。
	speedFirstCutoverReservation *gatewayhotquality.SpeedFirstCutoverReservation
	// speedFirstAttachedViews 记录已 attach 到引擎协调器的视图 → 具体预留
	// 映射：cutover 错误把视图带回循环时据此恢复 TakeForAccount 能力。
	// 由 speedFirstStateMu 保护（timer 闭包写、主循环结算读）。
	speedFirstAttachedViews map[*gatewaydispatch.SpeedFirstCutoverReservationView]*gatewayhotquality.SpeedFirstCutoverReservation
	// speedFirstSlowObservedForAttempt 记录本次尝试的首字慢观察（
	// routes.ts:1109 闭包写入、2395 响应观测读取，避免重复记录）。
	// 由 speedFirstStateMu 保护。
	speedFirstSlowObservedForAttempt *gatewayproxyhealth.LatencySlowResult
	speedFirstByteSlowInFlight       bool
	speedFirstByteRecoveryClaimed    bool
	speedFirstTotalRecoveryClaimed   bool
	// 仅由响应主循环写入、读取，不含释放租约和统计写入耗时。
	speedFirstResponseEndedAtMs int64
	// speedFirstTotalTimeSlowObservedForAttempt 是总时间维度的同 attempt 去重
	// 标记（设计 6.3：每 attempt 每维度恰好一次；与首字标记按维度独立，互不
	// 吞并）。写入点：transport 总时间决策闭包、响应轮总时间软观察 timer、
	// 完成观测补记；清零点：每轮 fetch 前、组切换 resetSpeedFirstState。
	// 由 speedFirstStateMu 保护。
	speedFirstTotalTimeSlowObservedForAttempt *gatewayproxyhealth.LatencySlowResult
	// speedFirstTotalTimeSlowInFlight 标记总时间慢采样正在决策端口 IO 中：
	// 采样在锁外执行（T301 复审 P2-5），并发观测以该标记去重，避免同一
	// attempt 双记。由 speedFirstStateMu 保护。
	speedFirstTotalTimeSlowInFlight bool
	// speedFirstTotalTimeSlowInFlightGeneration 标记在途采样所属轮次；
	// 迟到回调的 IO 返回时不得清除新轮的 in-flight 标记。
	speedFirstTotalTimeSlowInFlightGeneration uint64
	// speedFirstStateMu 串行化 speed-first 闭包与主循环共享的状态（T301）：
	// 决策闭包在 transport timer goroutine 上运行，与主循环的结算/轮级清零
	// 并发。受保护字段：speedFirstAttachedViews、speedFirstSlowObservedForAttempt、
	// speedFirstTotalTimeSlowObservedForAttempt、speedFirstTotalTimeCutoverSignal、
	// speedFirstTotalTimeReservation 与三个轮次快照字段。
	speedFirstStateMu sync.Mutex
	// speedFirstGeneration 是派发轮次数；闭包捕获构造时 generation，迟到的
	// 上一轮回调按不匹配丢弃，防止把状态写进下一轮。
	speedFirstGeneration uint64
	// speedFirstCycleActive 标记当前 generation 的快照是否已冻结（run 循环
	// beginSpeedFirstCycle）。未冻结时快照返回 ok=false，调用方按 Continue
	// 处理；T301 起不再从 loop 字段即时投影（闭包不得读主循环可变状态）。
	speedFirstCycleActive bool
	// speedFirstCycleExclusions / speedFirstCycleRetryCount /
	// speedFirstCycleCommitted 是轮次开始时冻结的闭包只读快照：候选排除集、
	// 已切号次数、是否已向下游写出（闭包不直接读 streamRetryExcludedAccounts
	// / speedFirstByteRetryCount / waitCommitState 等主循环可变状态）。
	speedFirstCycleExclusions speedFirstExclusions
	speedFirstCycleRetryCount int
	speedFirstCycleCommitted  bool
	// speedFirstCycleTracker 是轮次开始时冻结的请求级 attempt tracker 指针：
	// timer 回调的候选评估只读该快照，避免与主循环切组换代写
	// loop.budgets.tracker 竞争（T301 复审 P2-1）。
	speedFirstCycleTracker *gatewayrouting.GatewayRequestAttemptTracker
	// speedFirstTotalTimeCutoverSignal 是总时间决策闭包确认切号后的载荷槽
	//（timer goroutine 写、settleDispatchError 主循环读；Abort 错误类型不携
	// 带账户信息——transport 构造点只有 handler 返回值，账户快照留在闭包）。
	// 由 speedFirstStateMu 保护。
	speedFirstTotalTimeCutoverSignal *speedFirstTotalTimeCutoverSignal
	// speedFirstTotalTimeReservation 是总时间决策闭包确认切号后占用的预留，
	// 由主循环 settleTotalTimeCutoverError 消费；未消费时随轮次清理释放。
	// 由 speedFirstStateMu 保护。
	speedFirstTotalTimeReservation *gatewayhotquality.SpeedFirstCutoverReservation
	// releases 收集每个 DispatchContext 的 client-IP 并发槽释放闭包
	//（D-109；Node attachClientIpSlotRelease 在组切换时重新 attach）。
	releases *clientIPSlotReleaseList
	// waitCommitState / waitHeartbeat 是 D-120 SSE 等待心跳的请求级共享状态：
	// 心跳写出的 transport-commit 标记必须与响应处理看到的是同一个实例。
	waitCommitState *gatewayresponse.DownstreamCommitState
	waitHeartbeat   *gatewayresponse.GatewaySseWaitHeartbeat
	// roundStartedAtMs 是本轮上游派发的起点毫秒（每轮 FetchFirstAvailableUpstream
	// 调用前刷新）：upstream.dispatch.failed 耗尽埋点的阶段起点口径仍含引擎内
	// 候选/排队，但远小于整请求 startedAt 口径；0 表示未记录（回落 startedAt）。
	roundStartedAtMs int64
	// 每次 Fetch 返回时保存首次进入锁死族的边界；其余协调状态按轮构造。
	familyLockFamilyID  string
	familyLockAccountID string
	// pendingCodexRecovery 携带 BUG-0289 流内加密上下文恢复的一次性同账户
	// 重放载荷：settleResponseStreamServerRetry 恢复臂写入，下一轮
	// newRequestCoordination 注入 RequestBodyOverride / SameAccountRetry /
	// SemanticRetryID 后一次性清空。nil = 无待重放。
	pendingCodexRecovery *v1PendingCodexEncryptedContentRecovery
}

// v1PendingCodexEncryptedContentRecovery 是恢复重放载荷（BUG-0289）。AccountID
// 取当前 dispatched.Account.ID；Body 是响应层基于引擎实际发送体清理后的重放体
// （已过模型映射，RequestBodyOverride 注入点在其后、不会二次映射，见
// dispatchsingle.go:397-400）；SemanticRetryID 作请求级 attempt 去重键。
type v1PendingCodexEncryptedContentRecovery struct {
	AccountID       string
	Body            []byte
	SemanticRetryID string
	Metadata        *gatewaycodex.CodexEncryptedContentRecoveryMetadata
	Signal          string
}

// v1FallbackSwitch mirrors the switchToFallbackGroup return union
// (routes.ts:570-572).
type v1FallbackSwitch string

const (
	v1FallbackNone      v1FallbackSwitch = "none"
	v1FallbackSwitched  v1FallbackSwitch = "switched"
	v1FallbackCompleted v1FallbackSwitch = "completed"
	// v1FallbackLockHold 表示切组被锁死门否决：这是非终态 hold，调用方必须
	// 走客户端交接（断连重试），不得落到终态耗尽 503。
	v1FallbackLockHold v1FallbackSwitch = "lock_hold"
)

// stopWaitHeartbeat 终止 D-120 等待心跳：请求 handler 返回即下游终态
// （Node 由 res 的 close/error 监听承载），防止心跳 goroutine 泄漏或在
// 响应结束后继续写出。
func (l *v1DispatchLoop) stopWaitHeartbeat() {
	if l != nil && l.waitHeartbeat != nil {
		l.waitHeartbeat.Stop()
	}
}

func (l *v1DispatchLoop) rememberFamilyLock(coordination *gatewaydispatch.RequestCoordinationContext) {
	if l.familyLockFamilyID == "" && coordination.FamilyLockFamilyID != "" {
		l.familyLockFamilyID = coordination.FamilyLockFamilyID
		l.familyLockAccountID = coordination.FamilyLockAccountID
	}
}

// 已锁族时只把仍可尝试的同族账户交给引擎，并按同一范围判断是否耗尽。
func (l *v1DispatchLoop) remainingDispatchAccounts() []gatewaydispatch.AccountCandidate {
	if l.familyLockFamilyID == "" && l.emergencyAccountIDs == nil {
		return streamRetryDispatchAccounts(l.current.Accounts, l.streamRetryExcludedAccounts)
	}
	var remaining []gatewaydispatch.AccountCandidate
	for i := range l.current.Accounts {
		account := &l.current.Accounts[i]
		if _, excluded := l.streamRetryExcludedAccounts[account.ID]; excluded ||
			(l.familyLockFamilyID != "" && account.FamilyID != l.familyLockFamilyID) ||
			(l.emergencyAccountIDs != nil && !l.emergencyAccountIDs[account.ID]) {
			continue
		}
		remaining = append(remaining, *account)
	}
	return remaining
}

// 速度优先切换先试预占目标，目标耗尽后再按原顺序恢复其余候选。
func (l *v1DispatchLoop) dispatchAccountsForRound() []gatewaydispatch.AccountCandidate {
	remaining := l.remainingDispatchAccounts()
	if l.speedFirstRetryCandidateAccountIds == nil {
		return remaining
	}
	narrowed := make([]gatewaydispatch.AccountCandidate, 0, len(l.speedFirstRetryCandidateAccountIds))
	for _, account := range remaining {
		if _, reserved := l.speedFirstRetryCandidateAccountIds[account.ID]; reserved {
			narrowed = append(narrowed, account)
		}
	}
	return narrowed
}

func (l *v1DispatchLoop) restoreSpeedFirstWindow(failed, recoverable []string) bool {
	for _, id := range failed {
		if l.streamRetryExcludedAccounts == nil {
			l.streamRetryExcludedAccounts = map[string]struct{}{}
		}
		l.streamRetryExcludedAccounts[id] = struct{}{}
	}
	l.speedFirstRetryCandidateAccountIds = nil
	remaining := l.remainingDispatchAccounts()
	l.auditCapture.AddGatewayMetadata("normal_route_speed_first_reserved_target_exhausted", map[string]any{
		"failedAccountIds":             failed,
		"recoverableAccountIds":        recoverable,
		"remainingCandidateAccountIds": chainAccountIDsOf(remaining),
	})
	return len(remaining) > 0
}

// newRequestCoordination 构造每轮派发的引擎协调上下文（Node routes.ts 主循环
// 顶部的 coordination 装配）。超时豁免与总时间档位是链面预算好的参数（调度
// 内核通用化设计 5.2 三轨合一）：压缩豁免以 preflight 单点判定经 wall budget
// Unbounded 承载（compaction 请求在 preflight 内 WithoutLimit），coordination
// 据此携带 TimeoutsDisabled / TotalTimeLane，引擎不再感知"压缩"概念、不做
// 请求形状扫描；其余请求保持零值（normal 档、不豁免）。
func (l *v1DispatchLoop) newRequestCoordination() *gatewaydispatch.RequestCoordinationContext {
	coordination := &gatewaydispatch.RequestCoordinationContext{
		Scope:                    gatewaydispatch.CoordinationScopeGatewayRequest,
		ServerRetryBudget:        l.serverRetryBudget,
		GatewayRequestWallBudget: l.budgets.wall,
		RouteCoordinationBudget:  l.budgets.coordination,
		RequestAttemptTracker:    l.budgets.tracker,
		ForegroundBusy:           &l.foregroundBusy,
		FamilyLockFamilyID:       l.familyLockFamilyID,
		FamilyLockAccountID:      l.familyLockAccountID,
	}
	coordination.TimeoutsDisabled = l.budgets.wall != nil && l.budgets.wall.Unbounded
	coordination.TotalTimeLane = speedFirstTotalTimeLaneOf(l.budgets.wall, l.req)
	// BUG-0289 一次性消费：待重放的加密上下文清理体钉回同账户。钉住与去重
	// 走两个正交通道：SameAccountRetry 把候选窗口塌缩到该账户并放行注册
	// 预检（upstreamdispatch.go:536-538/:591-593），RetryID 必须留空——
	// SameAccountRetryID 注册通道与 SemanticRetryID 互斥（routecoordination.go
	// :1076 mode conflict），且同账户重试模式还要求引擎内预留（:1084 not
	// registered）；去重经 SemanticRetryID 通道（dispatchsingle.go:754 →
	// CanAttemptAccount :897-906，(SemanticRetryID, accountRuntimeKey,
	// physicalCredentialKey) 首次出现即放行——首次尝试未携带语义 ID）。
	// RetryID 留空还使引擎 activeSameAccountRetryID 为空，API Key 选择按
	// SameAccountRetry!=nil 语义剥掉旧指纹重选（dispatchsingle.go:291-302，
	// 排除集按引擎调用重置，同 Key 可再选）。override 体注入在模型映射之后
	// （dispatchsingle.go:398-400，不再二次映射）。注入后立即清空，后续轮次
	// （含组切换）不再携带。
	if l.pendingCodexRecovery != nil {
		pending := l.pendingCodexRecovery
		l.pendingCodexRecovery = nil
		coordination.SemanticRetryID = pending.SemanticRetryID
		coordination.RequestBodyOverride = &gatewaydispatch.RequestBodyOverride{
			AccountID: pending.AccountID,
			Body:      pending.Body,
		}
		sameAccount := gatewaydispatch.AccountCandidate{}
		if l.current != nil {
			for _, account := range l.current.Accounts {
				if account.ID == pending.AccountID {
					sameAccount = account
					break
				}
			}
		}
		if sameAccount.ID != "" {
			coordination.SameAccountRetry = &gatewaydispatch.SameAccountRetry{
				// RetryID 留空：见上方通道互斥注释。
				RetryID: "",
				Account: sameAccount,
			}
		}
	}
	// T235：记录本请求最近一次真实发起上游尝试的账号归属。引擎在每次出站
	// 尝试起点同步回调；失败在本地阶段 rethrow 时，请求级失败 usage 行据此
	// 补齐账号，前端不再把已调用上游的失败显示为「未分配账号」。
	coordination.OnUpstreamAttemptStarted = l.rememberUpstreamAttemptStarted
	return coordination
}

// rememberUpstreamAttemptStarted 是引擎 OnUpstreamAttemptStarted 的链面实现
// （T235）：只保留失败 usage 行需要的归属字段，账号密文不进入 loop 状态。
func (l *v1DispatchLoop) rememberUpstreamAttemptStarted(account gatewaydispatch.AccountCandidate, _ string) {
	groupID := ""
	if l.current != nil {
		groupID = l.current.UsageContext.GroupID
	}
	l.lastAttemptAccount = &v1LastAttemptAccount{
		ID:                             account.ID,
		GroupID:                        groupID,
		BoundGroupID:                   derefStringPtr(account.BoundGroupID),
		OwnerSystemAccountID:           account.AccountOwnerSystemAccountID,
		AccessType:                     account.AccountAccessType,
		AuthorizationID:                derefStringPtr(account.AccountAuthorizationID),
		AuthorizationSourceType:        derefStringPtr(account.AccountAuthorizationSourceType),
		AuthorizationSourceTeamID:      derefStringPtr(account.AccountAuthorizationSourceTeamID),
		GroupOwnerSystemAccountID:      account.GroupOwnerSystemAccountID,
		GroupAccessType:                account.GroupAccessType,
		GroupAuthorizationID:           derefStringPtr(account.GroupAuthorizationID),
		GroupAuthorizationSourceType:   derefStringPtr(account.GroupAuthorizationSourceType),
		GroupAuthorizationSourceTeamID: derefStringPtr(account.GroupAuthorizationSourceTeamID),
	}
}

// OAuth 账户退场后，所有压缩尝试都恢复首次预检时冻结的有界预算。
// 仅替换本轮 coordination。保活、用量和速度优先观察仍使用原压缩标记与档位。
func (l *v1DispatchLoop) applyCompactionExemptionAccountGate(coordination *gatewaydispatch.RequestCoordinationContext, dispatchAccounts []gatewaydispatch.AccountCandidate) {
	if coordination == nil || l.budgets.wall == nil || !l.budgets.wall.Unbounded {
		return
	}
	coordination.GatewayRequestWallBudget = l.budgets.wall.RestoreLimit()
	coordination.TimeoutsDisabled = false
}

// engineSchedulingExclusionsOf 把 preauth 端口镜像的通用调度排除集投影为引擎
// 入参形状（调度内核通用化设计 5.1；两包镜像类型逐字段复制）。nil 保持 nil。
func engineSchedulingExclusionsOf(exclusions *gatewaypreauth.SchedulingExclusions) *gatewaydispatch.SchedulingExclusions {
	if exclusions == nil {
		return nil
	}
	return &gatewaydispatch.SchedulingExclusions{
		ExcludedAccountIDs: append([]string(nil), exclusions.ExcludedAccountIDs...),
	}
}

// engineDispatchSegmentsOf 把 preauth 端口镜像的分派段列表投影为引擎入参形状
// （逐字段复制；AccountCandidate 两侧同为 gatewayruntimecache.OpenAIAccountSecret
// 别名，切片只读复用）。空列表保持 nil，引擎按未携带段元数据合成单一活动段。
func engineDispatchSegmentsOf(segments []gatewaypreauth.DispatchSegment) []gatewaydispatch.DispatchSegment {
	if len(segments) == 0 {
		return nil
	}
	out := make([]gatewaydispatch.DispatchSegment, 0, len(segments))
	for _, segment := range segments {
		out = append(out, gatewaydispatch.DispatchSegment{
			OpaqueSegmentID: segment.OpaqueSegmentID,
			Tier: gatewaydispatch.DispatchPriorityTier{
				ModelRank:          segment.Tier.ModelRank,
				FamilyFallbackRank: segment.Tier.FamilyFallbackRank,
				FamilySuperRank:    segment.Tier.FamilySuperRank,
				FamilyTier:         segment.Tier.FamilyTier,
				ChildFallbackRank:  segment.Tier.ChildFallbackRank,
				ChildSuperRank:     segment.Tier.ChildSuperRank,
				ChildPriority:      segment.Tier.ChildPriority,
			},
			Accounts: segment.Accounts,
		})
	}
	return out
}

// compactWaitKeepaliveOf 对齐 Node routes.ts:2939-2948
// shouldKeepCodexCompactSseAliveDuringUpstreamWait：流式 codex 压缩请求（G18
// 上下文 codexCompactionExpected）且下游 responses_sse。这是保活判定的唯一
// 推导点（调度内核通用化设计 5.6）：preflight 上下文就绪后调用一次写入
// loop.compactWaitKeepalive，链面消费点只读该预计算布尔——三要素均为请求级
// 冻结量（画像/压缩期望/协议来自 ClientStrategy 对同一请求的冻结解析，组回退
// 换代重解析不改变取值），单次判定与既有每轮重判行为等价。
func compactWaitKeepaliveOf(req *gatewaypreauth.GatewayRequest, context *gatewaypreauth.DispatchContext) bool {
	view := clientStrategyViewOf(context)
	return gatewaypreauth.RequestStream(req) &&
		view.ClientProfile == "codex" && view.CodexCompactionExpected &&
		view.DownstreamProtocol == "responses_sse"
}

// startCompactSseWaitHeartbeat 对齐 Node routes.ts:1229-1239：满足挂载条件时
// 挂 10s 间隔的 compaction 保活心跳并立即 Start（首个保活块即刻写出）。
// 提交状态与预算心跳共享 loop.waitCommitState 单实例（语义已提交后心跳自动
// 停写）。挂载门是准备层预计算布尔 loop.compactWaitKeepalive（设计 5.6）。
func (l *v1DispatchLoop) startCompactSseWaitHeartbeat(ctx context.Context, current *gatewaypreauth.DispatchContext) {
	if !l.compactWaitKeepalive {
		return
	}
	heartbeat := gatewayresponse.CreateGatewaySseWaitHeartbeat(gatewayresponse.HeartbeatDeps{
		Res:                          l.res,
		DownstreamProtocol:           clientStrategyViewOf(current).DownstreamProtocol,
		DownstreamCommit:             l.waitCommitState,
		Signal:                       ctx,
		IntervalMs:                   10_000,
		EmitCodexCompactionKeepalive: true,
	})
	if heartbeat == nil {
		return
	}
	l.compactWaitHeartbeat = heartbeat
	heartbeat.Start()
}

// stopCompactSseWaitHeartbeat 停止本轮压缩等待保活（Stop 幂等）：fetch 返回
// 即上游等待期结束，真实流转发由响应管道接管；请求终态由 run 收尾兜底。
func (l *v1DispatchLoop) stopCompactSseWaitHeartbeat() {
	if l.compactWaitHeartbeat != nil {
		l.compactWaitHeartbeat.Stop()
		l.compactWaitHeartbeat = nil
	}
}

// dispatchDomainStatelessMediaOf 判定当前派发上下文是否属于媒体创建调度域
// （对话与非对话媒体调度分离设计 §5）。nil 上下文按对话域处理。
func dispatchDomainStatelessMediaOf(current *gatewaypreauth.DispatchContext) bool {
	return current != nil &&
		gatewayproto.DispatchDomainOfLane(current.RequestLane) == gatewayproto.DispatchDomainStatelessMedia
}

// streamBridgeDownstreamProtocolOf 判定下游协议是否属于受限窗口排除面（流式
// 提交边界受限重放与异常终局处置设计 §3.1 窗口资格）：messages_sse / gemini
// 系 SSE 保持既有排除语义（窗口资格不随协议退役改变）。2026-11-07 跨协议
// Responses→Chat 桥退役：原 responses_sse 桥回转臂（账户无原生 Responses
// 端点时排除窗口）随桥删除——Responses 下游恒原生直通，恢复窗口资格。
func streamBridgeDownstreamProtocolOf(downstreamProtocol string) bool {
	switch downstreamProtocol {
	case gatewaycodex.DownstreamMessagesSSE,
		gatewaycodex.DownstreamGeminiStreamGenerateSSE,
		gatewaycodex.DownstreamGeminiInteractionsSSE:
		return true
	default:
		return false
	}
}

// preCommitReplayWindowDisabledOf 投影受限重放窗口的资格排除面（流式提交边界
// 受限重放与异常终局处置设计 §3.1 窗口资格）：缺省启用（文本主路径），显式
// 排除——①媒体创建域请求（与 settleResponseStreamServerRetry 媒体域切断同源
// 判定）；②桥接流（EOF 合成收尾契约）；③AI 问答 web_search hosted tool 子调用
// （身份头 x-juhe-ai-purpose: chat_web_search；原 internal/chat 生成链的读取点
// 已随该包退役，头部消费语义由本闸门与 gatewayresponse 保留）：副作用请求即
// 使尚未输出也禁止隐式重放（调研文档 L123 硬禁令）。
// nil 上下文按对话域处理；ParseError 隔离与异常终局判定不受本判定影响。
func preCommitReplayWindowDisabledOf(req *gatewaypreauth.GatewayRequest, context *gatewaypreauth.DispatchContext) bool {
	if dispatchDomainStatelessMediaOf(context) {
		return true
	}
	if streamBridgeDownstreamProtocolOf(clientStrategyViewOf(context).DownstreamProtocol) {
		return true
	}
	return req != nil &&
		strings.EqualFold(strings.TrimSpace(req.Header("x-juhe-ai-purpose")), "chat_web_search")
}

// fallbackGroupBindingCount 返回未收窄的跨组回退绑定数：正常路由把
// current.APIKeyRecord 收窄为选中分组的单绑定（gatewayrouting normalroute.go），
// 完整绑定序只保留在 preflight 入口别名的 GroupFallbackAPIKeyRecord；只看
// 收窄记录会把多分组请求误判成单分组，使「先切组」偏好失效（T302 复审 P1-1）。
func (l *v1DispatchLoop) fallbackGroupBindingCount(current *gatewaypreauth.DispatchContext) int {
	if current == nil {
		return 0
	}
	record := current.APIKeyRecord
	if current.GroupFallbackAPIKeyRecord != nil {
		record = current.GroupFallbackAPIKeyRecord
	}
	if record == nil {
		return 0
	}
	return len(record.GroupBindings)
}

// clearProxyMemoryForForcedRetry 在链面强制可恢复等待后的重入前撤销连接级
// 代理记忆；未置位时保持原记忆（fallback 切组横向推进，不撤销）。
func (l *v1DispatchLoop) clearProxyMemoryForForcedRetry() {
	if l.forceRecoverableFailureWait {
		gatewaydispatch.ClearRecoverableProxyDispatchFailures(l.failedProxyDispatchKeys)
	}
}

// waitForRecoverableFailures 镜像 Node routes.ts:1281-1283：单分组（无备用
// 可切）、切组跳数已达分组上限、或强制等待置位（账户即将恢复且预算未到
// recoverable_later 交接点）时，引擎在本轮内等待可恢复失败；多分组未切完
// 的默认是 false——引擎立即上抛，链面先切备用分组（横向有健康账户时明显
// 优于干等当前组恢复）。此前恒 true，多分组请求在备用分组健康时也要干等
// 到当前组预算交接才切组。媒体创建域恒 false（对话与非对话媒体调度分离设计
// §3.2/§4.1：不等待账户恢复，候选耗尽立即返回最终错误）。Gemini interaction
// 亲和锚定必须等待：switchToFallbackGroup 对亲和直接返回 none，若这里也
// 返回 false，账户被本地短屏蔽/预检半开时会既不等待也不切组、直接 503
// （T302 复审 N-5）。绑定数取未收窄的回退记录（T302 复审 P1-1）。
func (l *v1DispatchLoop) waitForRecoverableFailures(current *gatewaypreauth.DispatchContext) bool {
	if dispatchDomainStatelessMediaOf(current) {
		return false
	}
	if current != nil && current.InteractionResourceAffinity != nil {
		return true
	}
	bindings := l.fallbackGroupBindingCount(current)
	return l.forceRecoverableFailureWait ||
		bindings <= 1 ||
		l.fallbackSwitches >= bindings-1
}

// capacityWaitSingleRound 表示「多分组且仍有未耗尽后备分组」：整池容量失败
// 只做一轮短退避后交回链面 switchToFallbackGroup（T302）。媒体创建域虽然
// 不等待可恢复失败（waitForRecoverableFailures=false），但容量等待不属于
// 该豁免——不能把媒体域的 false 误当成切组信号（T302 复审 P0-2）。Gemini
// interaction 亲和锚定同理：候选只有单一账户且 switchToFallbackGroup 对
// InteractionResourceAffinity 直接返回 none，置位会把既有「引擎内等待容量
// 恢复」改成 500ms 后终态（T302 复审 P1-2）。
func (l *v1DispatchLoop) capacityWaitSingleRound(current *gatewaypreauth.DispatchContext) bool {
	if dispatchDomainStatelessMediaOf(current) {
		return false
	}
	if current == nil || current.InteractionResourceAffinity != nil {
		return false
	}
	return !l.waitForRecoverableFailures(current)
}

// adoptDispatchContextBudgets 在 loop.current 换代点（初始 resolveRouteAction
// 产物 + dispatch 期间 switchToFallbackGroup 切组）回收 preflight 构造/更新后
// 的请求级预算实例（对齐 Node routes.ts 主循环始终引用 currentPreflight 携带
// 的 budget）：RouteAction→fallback 与切组路径的 fallback preflight 同样会在
// compaction 分支产出 WithoutLimit 的 Unbounded wall budget，统一在此收口，
// 防止 coordination 继续引用换代前的自建/旧实例。字段为 nil 时保持原值
// （preflight 保证恒填，防御保持兜底实例）。
func (l *v1DispatchLoop) adoptDispatchContextBudgets(context *gatewaypreauth.DispatchContext) {
	if context == nil {
		return
	}
	if context.ServerRetryBudget != nil {
		l.serverRetryBudget = context.ServerRetryBudget
	}
	if context.GatewayRequestWallBudget != nil {
		l.budgets.wall = context.GatewayRequestWallBudget
	}
	if context.RouteCoordinationBudget != nil {
		l.budgets.coordination = context.RouteCoordinationBudget
	}
	if context.RequestAttemptTracker != nil {
		l.budgets.tracker = context.RequestAttemptTracker
	}
}

// run mirrors the Node while(true) dispatch loop: fetch the first available
// upstream for the current group context and hand the response to the
// response layer; classify dispatch errors, switching to the fallback group
// before rendering the terminal exits.
func (l *v1DispatchLoop) run(ctx context.Context) {
	if l.failedProxyDispatchKeys == nil {
		l.failedProxyDispatchKeys = map[string]gatewaydispatch.ProxyDispatchFailure{}
	}
	// routes.ts:2643: a leftover cutover reservation releases with the request.
	defer l.releasePendingSpeedFirstReservation()
	// routes.ts:2640 finally：压缩等待保活心跳随请求终态兜底停止（Stop 幂等，
	// 常规路径已在 fetch 返回时停止）。
	defer l.stopCompactSseWaitHeartbeat()
	for {
		current := l.current
		coordination := l.newRequestCoordination()
		// T301：派发轮次开始时冻结闭包只读快照并递增 generation；上一轮迟到
		// 回调按 generation 不匹配丢弃。必须在构造决策闭包前执行。
		l.beginSpeedFirstCycle()
		// W4-B（BUG-0175）D-114 接线：普通路由首字截止配置与速度优先决策
		// 闭包（Node normalRouteFirstByteConfig / onNormalRouteFirstByteDeadline，
		// routes.ts:1272-1273 的 coordination 注入）。
		if current.NormalRouteFirstByteConfig != nil && !preCommitReplayWindowDisabledOf(l.req, current) {
			coordination.NormalRouteFirstByteConfig = chainFirstByteConfigOf(current.NormalRouteFirstByteConfig)
		}
		coordination.OnNormalRouteFirstByteDeadline = l.onNormalRouteFirstByteDeadline(ctx, current)
		// 总时间兜底截止接线（设计 6.3/6.6）：速度优先运行态配置原样透传，
		// 到期决策闭包镜像首字（记慢样本 → 安全切号裁决）。
		coordination.NormalRouteSpeedFirstConfig = current.NormalRouteSpeedFirstConfig
		coordination.OnNormalRouteTotalTimeDeadline = l.onNormalRouteTotalTimeDeadline(ctx, current)
		// W4-B（BUG-0175）D-114 接线：取走上次切号留下的并发槽预留
		//（routes.ts:1103-1104 dispatchCutoverReservation）。
		dispatchReservation := l.speedFirstCutoverReservation
		l.speedFirstCutoverReservation = nil
		// Node dispatches streamRetryDispatchAccounts(accounts,
		// streamServerRetryExcludedAccountIds) (routes.ts:942): the accounts a
		// previous response-layer RetryUpstream verdict excluded never re-enter
		// the candidate window of the current group.
		dispatchAccounts := l.dispatchAccountsForRound()
		// SwitchTarget（切号冻结目标）：本请求一旦有账户完成上游请求构造，所有
		// 重派窗口（流式重试、速度优先切换、调度错误重派、分组回退）在推进前
		// 按冻结目标后置过滤；首个候选选择（无冻结目标）不受影响。
		dispatchAccounts = l.filterAccountsForFrozenSwitchTarget(ctx, dispatchAccounts)
		// DD2-A1 预算豁免账户锚闸：豁免锚从客户端自述 codexTurn 身份收窄为
		// 服务端认定的真实上游账户（见 applyCompactionExemptionAccountGate）。
		// 在候选窗口全部过滤完成后、引擎调用前执行——coordination 的预算字段
		// 在此定稿为本轮 attempt 的最终装配值。
		l.applyCompactionExemptionAccountGate(coordination, dispatchAccounts)
		// 本轮上游派发起点：引擎调用单点在循环体内，每轮刷新（含回退分组
		// 切换后的下一轮），供耗尽埋点的阶段起点口径使用。
		l.roundStartedAtMs = time.Now().UnixMilli()
		// owner 等待额度跨 attempt 复用：首次按当前准备期剩余初始化，后续
		// attempt 若名额等待已消耗更多则收紧，但已于本次请求消耗的额度不回增。
		if l.sessionAffinityOwnerWaitBudgetMs == nil {
			budget := gatewaydispatch.SessionAffinityOwnerWaitBudget(
				l.c.engine.Config.SessionAffinityOwnerWaitBudgetMs,
				current.SessionAffinityWaitPlanned,
				current.SessionAffinityWaitRemainingMs,
			)
			l.sessionAffinityOwnerWaitBudgetMs = &budget
		} else if current.SessionAffinityWaitPlanned && current.SessionAffinityWaitRemainingMs < *l.sessionAffinityOwnerWaitBudgetMs {
			*l.sessionAffinityOwnerWaitBudgetMs = current.SessionAffinityWaitRemainingMs
		}
		// codex 压缩 SSE 的派发等待期保活（Node routes.ts:1229-1239）：fetch
		// 前挂 10s compaction 保活心跳，fetch 返回（等待期结束）即停。
		l.startCompactSseWaitHeartbeat(ctx, current)
		// T324 复审 P1：链面强制可恢复等待后的重入就是“整池重扫”边界。连接级
		// 代理记忆必须在此撤销，否则上一轮到代理主机的连接失败会让同一账户在
		// 新一轮引擎调用入口直接 proxy:skipped，RecoverableAccountIDs 导出的
		// “请求内可恢复”永远没有真实重拨机会。握手/隧道/配置终态保留，与引擎
		// 内 clearRecoverableProxyDispatchFailures 同口径。
		l.clearProxyMemoryForForcedRetry()
		l.bindModelDemand(coordination, dispatchAccounts)
		dispatched, dispatchErr := l.c.engine.FetchFirstAvailableUpstream(ctx, gatewaydispatch.FetchFirstAvailableUpstreamArgs{
			Req:                              l.req,
			Accounts:                         dispatchAccounts,
			Settings:                         current.ActiveGatewaySettings,
			UsageContext:                     current.UsageContext,
			AuditCapture:                     l.c.engineAuditCapture(l.auditCapture),
			SessionAffinityKey:               current.SessionAffinityKey,
			SessionAffinityOwnerAccountID:    current.SessionAffinityOwnerAccountID,
			SessionAffinityOwnerEstablished:  current.SessionAffinityOwnerEstablished,
			SessionAffinityOwnerBusy:         current.SessionAffinityOwnerBusy,
			SessionAffinityOwnerSoftBusy:     current.SessionAffinityOwnerSoftBusy,
			SessionAffinitySlotFallback:      current.SessionAffinitySlotFallback,
			SessionAffinityWaitPlanned:       current.SessionAffinityWaitPlanned,
			SessionAffinityWaitRemainingMs:   current.SessionAffinityWaitRemainingMs,
			SessionAffinityOwnerWaitBudgetMs: l.sessionAffinityOwnerWaitBudgetMs,
			GroupAffinityKey:                 current.GroupAffinityKey,
			RouteStrategyID:                  current.RouteStrategyID,
			Signal:                           ctx,
			ClientIPAccountAvoidanceTracker:  current.ClientIPAccountAvoidance,
			// B1 记账回调（调度慢失败直切与墙钟收尾修复设计 §3）：从请求级来源
			// 避让 tracker 构造；tracker 缺席或探针/诊断流量返回 nil（不记账）。
			RememberUpstreamAttemptFailure: l.clientIPAccountAvoidanceRememberFunc(current),
			RequestLane:                    string(current.RequestLane),
			DownstreamProtocol:             current.ClientStrategy.DownstreamProtocol,
			ForegroundTargetPinned:         current.InteractionResourceAffinity != nil || l.speedFirstRetryCandidateAccountIds != nil,
			GroupSchedulingPolicy:          current.GroupSchedulingPolicy,
			AccountStateMutationEnabled:    current.UsageContext.TrafficSource == gatewayTrafficSource,
			RequestClientCompatibility:     current.ClientStrategy.RequestClientCompatibility,
			ModelPriority:                  current.ModelPriority,
			AllowPrecheckHalfOpen:          current.PrecheckHalfOpenEligible,
			// 通用调度排除集 + 分派段（调度内核通用化设计 5.1，批次 1）：内核
			// 按分派段推进，段内让位、普通候选耗尽后翻回，替代原 Codex turn
			// 避让的整体过滤 + last-resort 翻回两段画像分支。
			SchedulingExclusions:       engineSchedulingExclusionsOf(current.SchedulingExclusions),
			DispatchSegments:           engineDispatchSegmentsOf(current.DispatchSegments),
			RequestCoordination:        coordination,
			WaitForRecoverableFailures: l.waitForRecoverableFailures(current),
			CapacityWaitSingleRound:    l.capacityWaitSingleRound(current),
			// W4-B（BUG-0175）D-114：速度优先切换预留（Node
			// preAcquiredConcurrency 参数）。
			PreAcquiredConcurrency:  speedFirstReservationHandleOf(dispatchReservation),
			FailedProxyDispatchKeys: l.failedProxyDispatchKeys,
		})
		l.rememberFamilyLock(coordination)
		l.stopCompactSseWaitHeartbeat()
		// 切号预留所有权收口：预留已在目标账户上占了一个并发槽，只有引擎在
		// 本轮通过 PreAcquiredConcurrency.TakeForAccount 选中该账户时才把槽
		// 转交给响应链释放（dispatched.ReleaseConcurrency）。若本轮候选窗口
		// 没有该账户（调度排除、代理/抑制过滤、冻结目标等），预留从未被
		// 消费；循环开头已把 l.speedFirstCutoverReservation 置 nil，请求级
		// defer releasePendingSpeedFirstReservation 无法兜底，必须在此确定性
		// 释放，否则目标账户的并发计数永久 +1（泄漏到 6h key TTL）。
		releaseUnconsumedCutoverReservation(dispatchReservation)
		if dispatchErr == nil {
			// 锁行观察随成功派发带出：后续速度优先结算等出口用它做 M4 收窄。
			l.accountLockObservation = dispatched.AccountLockObservation
			// ---- response piping + finalization (response/finalization.ts) ----
			// F13（E2E-FINDING #13 第二层）：账户并发槽随本轮派发迭代释放。
			// keepConcurrencySlot=true 时 dispatch 内 releaseTransientState 是空操作，
			// 槽必须在响应管道结束后交给排队者（Node attachAccountSlotRelease
			// 挂在 res finish/close；Go 等价点是 handleUpstreamResponse 返回）。
			// 嵌套函数 + defer：循环体内不能用函数级 defer（会拖到 run 返回），
			// onceFunc 幂等，panic 与 RetryUpstream 切号都不会漏槽或双释放。
			//
			// BUG-0267：整个响应轮（handling 消费 → post-verdict 结算 → 分支树）
			// 包进 responseRound 闭包，defer 承载 Node routes.ts:2495-2521 attempt
			// finally 的兜底结算（settleTransferredUpstreamAttemptsSafely）。闭包
			// 返回 true = 请求已终态（run 返回），false = 继续下一轮派发（等价
			// 原先各分支的 return / continue）。
			responseRoundTerminal := func() (settled bool) {
				// typed nil 防御：*gatewaycircuit.Attempt(nil) /
				// *gatewayaccounteffects.GatewayKeyModelAttempt(nil) 直接装箱进
				// 接口会得到非 nil 接口（方法调用 nil receiver panic），引擎
				// 未装配时字段为 nil 的路径必须保持接口 nil。
				circuitHandle := postVerdictCircuitHandle(dispatched.AccountCircuitAttempt)
				keyModelHandle := postVerdictKeyModelHandle(dispatched.KeyModelAttempt)
				// 总时间兜底截止的响应轮软观察 timer（设计 6.3 采样点 1 的
				// body 阶段承接）：transport 总时间 timer 只覆盖响应头之前的
				// 请求阶段（startRequestPhaseTimer 的头部阶段守卫），
				// 响应头到达后的到期观察由本 timer 承接——只记慢样本（软观察
				// 采样点 1），不中断当前响应轮；完成时采样点 2/3 由
				// observeSpeedFirstResponseOutcome 承接。attempt 生命周期销毁：
				// 响应处理返回即停止，后续结算不得触发慢样本。
				totalTimeObserverFinished := &atomic.Int32{}
				stopTotalTimeObserver := l.armTotalTimeDeadlineObserver(ctx, current, dispatched, totalTimeObserverFinished)
				defer l.settleTransferredUpstreamAttemptsSafely(ctx, dispatched.Account.ID, circuitHandle, keyModelHandle)
				// T300（BUG-0377）终态租约释放（BUG-0247 项 1 的消费点迁移）：
				// 重试租约释放与半开租约释放从 handling defer 上移到响应轮出口。
				// 成功路径最先执行租约相关确认集（confirmLeaseBoundSuccessSideEffects：
				// 锁复位 + 半开确认），返回后立即显式释放；热质量、速度优先、
				// 来源避让、Key 确认与亲和写回等其余结算全部后置（见
				// settleSuccessSideEffects）。租约在持窗口的终点因此是锁复位
				// UPDATE 本身——CompleteSuccessAsync 的 UPDATE 自身清空
				// lease_id，它就是并发同账户重试的阻塞终点；窗口内仍包含
				// post-verdict circuit/keyModel 结算（Node :1780-1877 同序，
				// 属固定成本，不在本次可移动范围）。
				// （Confirm 先行，Node 同构顺序：锁复位 confirm routes.ts:2482、
				// 半开 confirm :2484 均先于对应 release——重试租约 finally :2501、
				// 半开 finally :2494/:2520）——原 handling defer 先于链面 Confirm
				// 执行，Release 清掉行上 lease_id 后，带租约 observation 的
				// CompleteSuccessAsync 围栏（lease_id = ? AND lease_until_ms > ?）
				// 恒不匹配，同账户重试成功路径的 ENGAGED 锁复位静默 no-op。链面
				// 调用顺序由真实 PG 测试
				// TestV1DispatchLoopConsumesAccountLockRetryLeaseAfterResponseHandling
				// 事件序 [release confirm] 红灯复现；围栏失配的静默 no-op 语义与
				// 窗口交错（acquire 等待 → 带租约复位 → 释放幂等 no-op → 放行）由
				// port 级用例 TestChainAccountLocksCompleteSuccessLeaseFenceOrdering /
				// TestChainAccountLocksLeaseWindowInterleaving 固定；成功分支的
				// 结算先后由 TestV1SuccessSettlementOrderKeepsLeaseWindowMinimal
				// 行为级锁定（其余结算钩子执行时租约必已释放）。双调用安全：
				// 重试租约闭包 sync.Once，半开租约闭包依赖
				// leaseID 匹配幂等（第二次 no-op）——成功路径显式消费后出口 defer
				// 兜底无副作用；非成功终态（cutover / 重派 / panic / 早退）由出口
				// defer 统一收口。scheduleNextRetry 恒 false 对齐 Node（Go 链面无
				// same-account 携带路径，Node 对应分支同样以 false 释放；引擎构造
				// 结果时已摘走 activeAccountLockRetryLease，引擎出口 defer 不兜底
				// ——消费点只在链面）。半开租约同理：引擎 releaseTransientState
				// 不释放、所有权移交链面，缺失消费会使 2xx 尝试的半开认领悬挂至
				// 180s TTL；成功侧 ConfirmHalfOpenSuccess 现在真正先于 Release
				// 执行（原注释预告的顺序敏感点就此关闭）。
				releaseTerminalLockLeases := func() {
					if dispatched.ReleaseAccountLockRetryLease != nil {
						dispatched.ReleaseAccountLockRetryLease(false)
					}
					if dispatched.ReleaseHalfOpenLease != nil {
						dispatched.ReleaseHalfOpenLease()
					}
				}
				defer releaseTerminalLockLeases()
				handling := func() gatewayresponse.UpstreamResponseHandlingResult {
					defer func() {
						totalTimeObserverFinished.Store(1)
						stopTotalTimeObserver()
						if current.NormalRouteSpeedFirstConfig != nil {
							l.speedFirstResponseEndedAtMs = l.c.preauth.NowMs()
						}
						if dispatched.ReleaseConcurrency != nil {
							dispatched.ReleaseConcurrency()
						}
					}()
					return l.c.handleUpstreamResponse(l.req, l.res, l.auditCapture, current, dispatched, l.startedAt, current.ActiveGatewaySettings, l.budgets, l.waitCommitState)
				}()
				if l.req.Observer != nil {
					l.req.Observer.OutboundFinished()
				}
				// BUG-0267 post-verdict 结算块（Node routes.ts:1780-1877）：引擎
				// OK 臂已收回前置 ReportFramingComplete，circuit confirmation 与
				// keyModel 尝试在此按 body 处理后的实际结局分类结算；账户锁的
				// upstream_body_transport_failure 失败记录同点补齐（Node :1813-
				// 1823）。结算先于下方分支树（Node 的结算块在 alreadyFinalized
				// 早退与 retryUpstream 消费之前），三类分支（cutover / 终态 /
				// 重派）统一经过。
				var postVerdictLockRecorder postVerdictAccountLockFailureRecorder
				if l.c != nil && l.c.engine != nil {
					postVerdictLockRecorder = l.c.engine.Locks
				}
				l.settlePostVerdictUpstreamAttempts(ctx, dispatched, handling, circuitHandle, keyModelHandle, postVerdictLockRecorder)
				if handling.GatewayLocalFailure && handling.ErrorCode == gatewaydispatch.KeyModelPermitLostCode {
					l.settleHotQualityTerminal(ctx, dispatched, handling)
					return l.settleDispatchError(ctx, gatewaydispatch.ErrKeyModelPermitLost)
				}
				if handling.FirstByteDeadlineCutover {
					// BUG-0241 留档收口：首字截止切号的本 attempt 以 timeout 终态
					// 结算（Node catch 响应段 timeout 族；速度优先排序正依赖该
					// 信号识别慢账户），再走 cutover 消费端。
					if dispatched.HotQualityAttempt != nil {
						dispatched.HotQualityAttempt.RecordTerminal(ctx, gatewaydispatch.HotQualityTerminal{
							OutcomeClass: gatewaydispatch.HotQualityOutcomeTimeout,
							FailureScope: "protocol_model",
							Source:       "gateway_transport",
						})
					}
					// 响应管线 configured_deadline 首字超时的切号 verdict
					// （Node routes.ts catch 响应段）交给既有 cutover 消费端：
					// 收窄到保留目标重派（false → continue）或耗尽退出（true）。
					// 预留已在响应面 TransferForCutover 转移进 verdict，此处只
					// 消费、不重复转移（Transfer 为 active→transferred once 语义）。
					if l.settleFirstByteDeadlineCutoverVerdict(ctx, dispatched, handling) {
						return true
					}
					return false
				}
				if !handling.RetryUpstream {
					// 已终态响应的来源回避结算（T362/T363 复审 A-2、T372）：客户端
					// 取消/下游断开携带 downstream_connection_closed，不确认待提交
					// 失败而显式丢弃；真实传输失败补记并随最终失败确认；其余已终结
					// 协议失败/502/本地失败确认待提交，但不清理成功侧状态（复审 B-2）。
					l.settleTerminalResponseClientIPAvoidance(ctx, current, dispatched, handling)
					// 成功分支结算序列见 settleSuccessSideEffects：BUG-0377 P3-6
					// 收敛后租约相关确认与释放最先执行，其余结算不再持有租约
					// （窗口终点是锁复位 UPDATE 本身，详见函数注释）。
					l.settleSuccessSideEffects(ctx, current, dispatched, handling, releaseTerminalLockLeases)
					return true
				}
				// BUG-0241 留档收口：响应期重试族的当前 attempt 在换号前结算诊断
				// 终态（重试轮次是新 attempt 与新 lifecycle），对齐 Node 统一
				// 结算点对所有响应轮生效的语义。
				l.settleHotQualityTerminal(ctx, dispatched, handling)
				// pre-commit 流式读取中断（RetryUpstream + TransportFailure）：
				// 请求仍在继续，只写待确认来源失败与共享上游桶，不确认；后续
				// 成功结算或最终失败结算按既有语义确认（复审 A-2 残余）。
				l.recordStreamTransportFailure(ctx, current, dispatched, handling)
				// D1: the response layer asked for a server-side account switch
				// (Node routes.ts:1899 `if (handledResponse.retryUpstream)`); the
				// loop continues on the remaining candidates or settles the
				// exhausted exit — never an empty 200.
				if l.settleResponseStreamServerRetry(ctx, dispatched, handling) {
					return true
				}
				return false
			}()
			if responseRoundTerminal {
				return
			}
			continue
		}
		if l.settleDispatchError(ctx, dispatchErr) {
			return
		}
	}
}

// settleResponseStreamServerRetry mirrors the Node retryUpstream consumption
// (routes.ts:1899-2398) for the reasons the Go response layer produces
// (response_inspection / pre_commit_stream_failure). The deep per-branch
// server-retry loops that stay engine-internal in Go (speed-first cutover,
// codex encrypted-content recovery, account-lock lease carry)
// never reach this method, and the same-account retry reservation
// (routes.ts:2245-2300) is a Node dispatch-loop nicety the Go chain does not
// carry: the verdict rotates to the next account instead. Returns true when
// the request settled (terminal response rendered) and false when the loop
// should re-dispatch on the remaining candidates.
func (l *v1DispatchLoop) settleResponseStreamServerRetry(
	ctx context.Context,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) bool {
	// A RetryUpstream verdict is a pre-commit decision (the response layer only
	// produces it while canRetryUpstream); a writable-ended downstream can no
	// longer take a different account's response.
	if writableEndedOf(l.res) {
		// T372：RetryUpstream 臂已登记到请求级待确认列表的失败在早退后既无成功
		// 也无最终失败结算，显式丢弃并留痕，不确认、不推进来源回避计数。
		l.discardClientIPAccountAvoidancePending(l.current, "writable_ended")
		return true
	}
	// 对话与非对话媒体调度分离设计 §5：媒体创建不进入流式服务端重试出口。
	// 实施前核实（2026-10-19）：媒体 JSON 响应当前可达该判定面——媒体创建 2xx
	// 在 chain_v1.go handleUpstreamResponse 已被拦截（job 对象直渲染），但同步
	// 音频 STT 与图像 JSON 的 2xx 响应走通用非流式管道，命中响应检查策略时经
	// inspectBufferedGatewayJSONResponse 产生 StreamServerRetryResponseInspection
	// 换号 verdict（nonstreaminspection.go）。按设计在消费面切断：媒体域的
	// RetryUpstream verdict 不换号、不写排除集，按既有耗尽契约渲染终态（用法
	// 失败行与审计已由 verdict 生产面落库，此处 recordUsage:false 不重复计费）。
	// codex 加密上下文恢复臂在媒体域不可达（恢复臂只由 codex 客户端画像产生）。
	if dispatchDomainStatelessMediaOf(l.current) {
		l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "media_dispatch_server_retry_cut")
		l.auditCapture.AddGatewayMetadata("media_dispatch_server_retry_cut", map[string]any{
			"retryReason":      handling.RetryReason,
			"accountId":        dispatched.Account.ID,
			"errorCode":        handling.ErrorCode,
			"candidateCount":   len(l.current.Accounts),
			"excludedAccounts": false,
		})
		l.sendStreamServerRetryExhaustedResponse(streamServerRetryExhaustedInput{
			message:        handling.Message,
			retryReason:    handling.RetryReason,
			errorCode:      handling.ErrorCode,
			decision:       handling.ResponseInspection,
			usageContext:   l.current.UsageContext,
			clientStrategy: &l.current.ClientStrategy,
		})
		return true
	}
	// BUG-0289 恢复臂：codex 加密上下文流内失败的清理重放 verdict。挂在既有
	// 排除集/计数/metadata 之前——恢复轮钉回同账户（下一轮
	// newRequestCoordination 消费 pending 状态注入 override/钉住/语义重试 ID），
	// 既不把当前账户加入 streamRetryExcludedAccounts，也不计入
	// stream_server_retry_dispatch 的换号重试计数。恢复重放是一轮：pending
	// 注入即清空，重放再失败走既有派发错误结算（含换号/切组）。
	if handling.RetryReason == gatewayresponse.StreamServerRetryCodexEncryptedContentRecovery {
		metadata := recoveryMetadataOrZero(handling.RecoveryMetadata)
		l.auditCapture.AddGatewayMetadata("codex_encrypted_content_recovery_retry", map[string]any{
			"accountId":                             dispatched.Account.ID,
			"retryCount":                            l.streamServerRetryCount + 1,
			"signal":                                handling.CompatibilityRecoverySignal,
			"strategy":                              metadata.Strategy,
			"removedReasoningEncryptedContentCount": metadata.RemovedReasoningEncryptedContentCount,
			"removedFunctionOutputEncryptedContentCount": metadata.RemovedFunctionOutputEncryptedContentCount,
			"removedAgentMessageEncryptedContentCount":   metadata.RemovedAgentMessageEncryptedContentCount,
			"removedCompactionEncryptedContentCount":     metadata.RemovedCompactionEncryptedContentCount,
			"removedReasoningItemCount":                  metadata.RemovedReasoningItemCount,
			"removedAgentMessageItemCount":               metadata.RemovedAgentMessageItemCount,
			"removedCompactionItemCount":                 metadata.RemovedCompactionItemCount,
			"bodyBytesBefore":                            metadata.BodyBytesBefore,
			"bodyBytesAfter":                             metadata.BodyBytesAfter,
		})
		l.pendingCodexRecovery = &v1PendingCodexEncryptedContentRecovery{
			AccountID:       dispatched.Account.ID,
			Body:            handling.RecoveryBody,
			SemanticRetryID: handling.RecoverySemanticRetryID,
			Metadata:        handling.RecoveryMetadata,
			Signal:          handling.CompatibilityRecoverySignal,
		}
		return false
	}
	current := l.current
	accountID := dispatched.Account.ID
	// ---- BUG-0298：信号未命中换号的同签名即停与会话级避让 ----
	// 该换号面（检查拦截命中且加密上下文信号未命中）的失败与"来源×账户"绑定：
	// 加密续状态仅生成它的上游会话可验证。①换号被接受时解除失败账户的会话
	// 亲和并记录来源级短 TTL 避让（含后台探活），同一会话的后续请求把该账户
	// 排到同层候选之后，不再反复先撞它；②连续两次换号失败且上游错误码+文案
	// 完全一致判定同源，停止级联候选，走既有耗尽契约。签名与避让仅覆盖
	// ResponseInspection 非 nil 的换号；恢复臂重放（上方专用通道）与检查未
	// 命中换号（无决策对象可签名）行为不变。避让不写账户健康/熔断状态
	// （预提交零输出失败契约不变），协作方未装配时显式降级。
	var preCommitSwitchSignature string
	preCommitSwitchEligible := handling.RetryReason == gatewayresponse.StreamServerRetryPreCommitStreamFailure && handling.ResponseInspection != nil
	if preCommitSwitchEligible {
		preCommitSwitchSignature = handling.ResponseInspection.UpstreamErrorCode + "\x1f" + handling.ResponseInspection.UpstreamErrorMessage
		if preCommitSwitchSignature == l.lastPreCommitSwitchSignature {
			l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, current, "pre_commit_switch_same_signature")
			l.auditCapture.AddGatewayMetadata("pre_commit_stream_server_retry_stopped", map[string]any{
				"reason":    "same_signature",
				"accountId": accountID,
				"errorCode": handling.ErrorCode,
			})
			l.sendStreamServerRetryExhaustedResponse(streamServerRetryExhaustedInput{
				message:        handling.Message,
				retryReason:    handling.RetryReason,
				errorCode:      handling.ErrorCode,
				decision:       handling.ResponseInspection,
				usageContext:   current.UsageContext,
				clientStrategy: &current.ClientStrategy,
			})
			return true
		}
		// 签名与来源级避让只在换号真正被接受后登记（锁死门可能否决换号，
		// 见下方）；锁死 hold 不应让后续请求绕开该账号。
	}
	// Node 2301-2307: a policy-requested exclusion puts the current account
	// into the per-group stream-retry excluded set.
	policyRequestedAccountExclusion := handling.ExcludeCurrentAccount
	// 锁死窗口（设计 §3.4）：当前账号处于锁死策略（LOCKED_IDLE / ENGAGED）且
	// 响应检查要求换号时，200 内容失败不是 complete_success——先推进锁死窗口
	// 并按死期结算，再否决换号；不写排除集、不增加服务端重试计数、不切组，
	// 直接按客户端交接把请求交还客户端重试。engine / Locks 未装配（大量链面
	// 单测使用 newV1TestLoop）时保持既有行为；运行态读取失败按 M4 收窄规则
	// 处理（仅本请求已观察到锁行时 fail-closed）。
	if policyRequestedAccountExclusion && l.c != nil && l.c.engine != nil && l.c.engine.Locks != nil {
		if err := l.c.engine.Locks.RecordFailureAsync(ctx, accountID, "upstream_http_response", nil); err != nil {
			l.auditCapture.AddGatewayMetadata("account_lock_failure_record_error", map[string]any{
				"accountId": accountID,
				"phase":     "record_failure",
				"error":     err.Error(),
			})
		}
		nowMs := int64(0)
		if l.c.preauth != nil {
			nowMs = l.c.preauth.NowMs()
		}
		if err := l.c.engine.Locks.SettleDeadlineAsync(ctx, accountID, nowMs, nil); err != nil {
			l.auditCapture.AddGatewayMetadata("account_lock_failure_record_error", map[string]any{
				"accountId": accountID,
				"phase":     "settle_deadline",
				"error":     err.Error(),
			})
		}
		lockState, stateErr := l.c.engine.Locks.FindStateAsync(ctx, accountID)
		// M4 收窄（与引擎 attemptoutcomes 同规则）：读取失败时只有本请求已
		// 观察到该账户锁行的才 fail-closed；从未观察到锁行的账户按既有换号
		// 行为 fail-open，避免锁运行态抖动把未锁账户的请求钉住。
		accountLocked := false
		if stateErr != nil {
			accountLocked = dispatched.AccountLockObservation != nil
		} else {
			accountLocked = lockState != nil && lockState.BlocksCrossAccount
		}
		if accountLocked {
			// 与锁死 hold 同源：流式请求先提交 SSE 头再断开（避免 Caddy 合成
			// 502），非流式请求直接 Hijack+Close；都不可用时回退 503。
			metadata := map[string]any{
				"accountId":   accountID,
				"retryReason": handling.RetryReason,
				"errorCode":   handling.ErrorCode,
			}
			if stateErr != nil {
				metadata["readFailed"] = true
				metadata["error"] = stateErr.Error()
			}
			if handling.ResponseInspection != nil {
				metadata["policyId"] = handling.ResponseInspection.PolicyID
				metadata["policyName"] = handling.ResponseInspection.PolicyName
			}
			return l.renderClientHandoffWithMetadata(streamServerRetryExhaustedInput{
				message:        "账户处于锁死窗口，窗口内不切换其他账户，请客户端重试",
				retryReason:    "account_lock_hold",
				errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
				decision:       handling.ResponseInspection,
				usageContext:   current.UsageContext,
				clientStrategy: &current.ClientStrategy,
			}, "account_lock_response_inspection_retry_denied", metadata)
		}
	}
	if preCommitSwitchEligible {
		// 换号已被接受（锁死门未否决）：登记同签名状态与来源级短 TTL 避让。
		l.lastPreCommitSwitchSignature = preCommitSwitchSignature
		if l.c.streamFailureAvoidance != nil {
			l.c.streamFailureAvoidance.scheduleStreamSwitchClientSourceAvoidance(ctx, l.req, current.UsageContext, current.SessionAffinityKey, dispatched.Account, handling.ResponseInspection.UpstreamErrorCode, handling.ResponseInspection.UpstreamErrorMessage, dispatched.AuditAttemptID)
		}
	}
	if policyRequestedAccountExclusion {
		if l.streamRetryExcludedAccounts == nil {
			l.streamRetryExcludedAccounts = map[string]struct{}{}
		}
		l.streamRetryExcludedAccounts[accountID] = struct{}{}
		// 已排除预占目标时，下一轮必须恢复其余同族候选。
		if l.familyLockFamilyID != "" {
			l.speedFirstRetryCandidateAccountIds = nil
		}
	}
	l.streamServerRetryCount++
	remaining := l.remainingDispatchAccounts()
	l.auditCapture.AddGatewayMetadata("stream_server_retry_dispatch", map[string]any{
		"retryReason":                     handling.RetryReason,
		"retryCount":                      l.streamServerRetryCount,
		"candidateCount":                  len(current.Accounts),
		"remainingCandidateCount":         len(remaining),
		"elapsedMs":                       l.c.preauth.NowMs() - l.startedAt,
		"accountId":                       accountID,
		"excludedAccountIds":              stringSetKeys(l.streamRetryExcludedAccounts),
		"excludeCurrentAccount":           handling.ExcludeCurrentAccount,
		"currentRequestAccountExcluded":   policyRequestedAccountExclusion,
		"policyRequestedAccountExclusion": policyRequestedAccountExclusion,
		"errorCode":                       handling.ErrorCode,
	})
	if handling.ResponseInspection != nil {
		l.auditCapture.AddGatewayMetadata("stream_server_retry_policy", map[string]any{
			"policyId":      handling.ResponseInspection.PolicyID,
			"policyName":    handling.ResponseInspection.PolicyName,
			"accountSwitch": handling.ResponseInspection.AccountSwitch,
			"retryEnabled":  handling.ResponseInspection.RetryEnabled,
		})
	}
	// Node 2326-2356: a response-inspection retry that does not change the
	// dispatch (no account exclusion) stops with the exhausted contract.
	if handling.RetryReason == gatewayresponse.StreamServerRetryResponseInspection &&
		handling.ResponseInspection != nil && !policyRequestedAccountExclusion {
		// Node routes.ts:2332: the terminal failure confirms the pending
		// client-IP account failures before the response renders.
		l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, current, "response_inspection_no_dispatch_change")
		l.auditCapture.AddGatewayMetadata("response_inspection_server_retry_stopped", map[string]any{
			"reason":        "no_dispatch_change",
			"accountId":     accountID,
			"policyId":      handling.ResponseInspection.PolicyID,
			"policyName":    handling.ResponseInspection.PolicyName,
			"accountSwitch": handling.ResponseInspection.AccountSwitch,
			"retryEnabled":  handling.ResponseInspection.RetryEnabled,
			"errorCode":     handling.ErrorCode,
		})
		l.sendStreamServerRetryExhaustedResponse(streamServerRetryExhaustedInput{
			message:        handling.Message,
			retryReason:    handling.RetryReason,
			errorCode:      handling.ErrorCode,
			decision:       handling.ResponseInspection,
			usageContext:   current.UsageContext,
			clientStrategy: &current.ClientStrategy,
		})
		return true
	}
	if len(remaining) == 0 {
		// Node 2362-2366: the group's candidate window is empty — the excluded
		// accounts join the request-level exhausted set and the fallback group
		// gets its chance before the exhausted exit.
		for accountID := range l.streamRetryExcludedAccounts {
			if l.exhaustedAccounts == nil {
				l.exhaustedAccounts = map[string]struct{}{}
			}
			l.exhaustedAccounts[accountID] = struct{}{}
		}
		fallbackReason := streamServerRetryFallbackReason(handling.RetryReason)
		switch fallback, fallbackErr := l.switchToFallbackGroup(ctx, fallbackReason); {
		case fallbackErr != nil:
			// Node: the switch error propagates to the top-level catch.
			l.renderUnexpectedDispatchFailure(ctx, fallbackErr)
			return true
		case fallback == v1FallbackCompleted:
			return true
		case fallback == v1FallbackSwitched:
			return false
		case fallback == v1FallbackLockHold:
			// 切组被锁死门否决：非终态 hold，客户端重试可重新选号；交接断连，
			// 不得落到终态耗尽 503。
			return l.renderClientHandoff(streamServerRetryExhaustedInput{
				message:        "账户处于锁死窗口，窗口内不切换其他账户，请客户端重试",
				retryReason:    "account_lock_hold",
				errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
				decision:       handling.ResponseInspection,
				usageContext:   current.UsageContext,
				clientStrategy: &current.ClientStrategy,
			})
		}
		// Node 2386-2397: no fallback switch → the stream server-retry
		// exhausted contract (503, recordUsage:false), never an empty 200.
		// Node routes.ts:2374: the pending client-IP account failures are
		// confirmed before the exhausted response renders.
		l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, current, "stream_server_retry_exhausted")
		l.sendStreamServerRetryExhaustedResponse(streamServerRetryExhaustedInput{
			message:        handling.Message,
			retryReason:    handling.RetryReason,
			errorCode:      handling.ErrorCode,
			decision:       handling.ResponseInspection,
			usageContext:   current.UsageContext,
			clientStrategy: &current.ClientStrategy,
		})
		return true
	}
	// Node 2398: candidates remain — continue the dispatch loop.
	return false
}

// recoveryMetadataOrZero 是恢复臂 metadata 读取的 nil 安全视图：verdict 正常
// 携带 BuildCodexEncryptedContentRecoveryRetry 产出的 Metadata，nil 仅是旧
// 构造路径的防御形态。
func recoveryMetadataOrZero(metadata *gatewaycodex.CodexEncryptedContentRecoveryMetadata) gatewaycodex.CodexEncryptedContentRecoveryMetadata {
	if metadata == nil {
		return gatewaycodex.CodexEncryptedContentRecoveryMetadata{}
	}
	return *metadata
}

// settleDispatchError maps one dispatch-loop error onto the Node error
// handling (routes.ts:1285-1487 catch + the top-level catch 2532-2638). It
// returns true when the request is settled (response written, aborted, or
// terminal exit rendered) and false when the loop should continue on the
// switched fallback group.
func (l *v1DispatchLoop) settleDispatchError(ctx context.Context, dispatchErr error) bool {
	// T93-1（C3-H1）+ T93-4（C3-H8）：派发期在途额度拒绝（选定账户、拿到
	// vendor 与上游映射模型之后按真实请求规模预占）。整请求终态、不切号；
	// 429 文案与错误码沿用 preflight 已结算额度拒绝的同源口径，用户可感知
	// 契约不变（拒绝点仍在上游请求之前）。
	var inflightQuota *gatewaydispatch.GatewayInflightQuotaExceededError
	if errors.As(dispatchErr, &inflightQuota) {
		status, errorType, errorCode, message := inflightQuota.GatewayQuotaRejection()
		if inflightQuota.HasEstimate {
			l.auditCapture.AddGatewayMetadata("inflight_quota_estimate_usd", map[string]any{
				"deniedKind":  inflightQuota.DeniedKind,
				"estimateUsd": inflightQuota.EstimateUSD,
			})
		}
		l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
			Req:             l.req,
			Res:             l.res,
			AuditCapture:    l.auditCapture,
			UsageContext:    l.current.UsageContext,
			StartedAt:       l.startedAt,
			StatusCode:      status,
			ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(message, errorType),
			Audit: gatewaypreauth.FailureAudit{
				Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
				ErrorPhase:   "quota",
				ErrorCode:    errorCode,
				ErrorMessage: message,
			},
		})
		return true
	}
	// 总时间兜底截止切号（设计 6.6）：transport 总时间 timer 到点决策确认切
	// 号后销毁请求，NormalRouteTotalTimeTimeoutError 沿引擎错误通路原样上抛
	// （引擎以独立策略码完成尝试审计），此处凭决策闭包写
	// 下的载荷槽构造 cutover 消费（收窄到保留目标重派或耗尽退出）。首字截止
	// 的分支在下方既有 errors.As 臂；两维度共享切号链与上限。
	var totalTimeout *gatewaydispatch.NormalRouteTotalTimeTimeoutError
	if errors.As(dispatchErr, &totalTimeout) {
		if l.settleTotalTimeCutoverError(ctx, totalTimeout) {
			return true
		}
		return false
	}
	// W4-B（BUG-0175）D-114：速度优先切号错误（routes.ts:1295-1345）。持有
	// 切换预留时收窄到保留目标重派；预留缺席/已锁定走耗尽退出。
	var cutover *gatewaydispatch.NormalRouteFirstByteCutoverError
	if errors.As(dispatchErr, &cutover) {
		if l.settleSpeedFirstCutoverError(ctx, cutover, gatewayproxyhealth.LatencyDimensionFirstByte, 0) {
			return true
		}
		return false
	}
	// Node top-level catch: known errors (downstream closed,
	// validation / codex adapter, diagnostic timeout/cancel) render their own
	// contracts before the exhaustion exits.
	clientAborted := gatewayresponse.IsUpstreamRequestAbortedError(dispatchErr) || (ctx != nil && ctx.Err() != nil)
	if l.c.preauth.HandleGatewayRequestKnownErrorResponse(gatewaypreauth.KnownErrorResponseInput{
		Req:          l.req,
		Res:          l.res,
		AuditCapture: l.auditCapture,
		Err:          dispatchErr,
		Signal:       ctx,
	}) {
		if clientAborted {
			// T372：客户端取消/下游断开没有最终失败交付，待确认来源失败显式
			// 丢弃，与响应阶段取消同语义。
			l.discardClientIPAccountAvoidancePending(l.current, "request_aborted")
		}
		return true
	}
	var aborted *gatewaydispatch.UpstreamRequestAbortedError
	if errors.As(dispatchErr, &aborted) {
		// Downstream closed / request aborted: no response contract. 同样显式
		// 丢弃待确认来源失败（T372）。
		l.discardClientIPAccountAvoidancePending(l.current, "request_aborted")
		return true
	}
	if errors.Is(dispatchErr, gatewaydispatch.ErrKeyModelPermitLost) {
		// 上游已收到请求，不能在本次请求内自动重放。已断开的客户端
		// 已由上方已知错误出口处理，仍在线时沿用网关重试交接。
		const code = gatewaydispatch.KeyModelPermitLostCode
		message := gatewaydispatch.ErrKeyModelPermitLost.Error()
		failure := gatewaypreauth.FailureResponseInput{
			Req:             l.req,
			Res:             l.res,
			AuditCapture:    l.auditCapture,
			UsageContext:    l.usageContextWithLastAttemptAccount(),
			StartedAt:       l.startedAt,
			StatusCode:      http.StatusServiceUnavailable,
			ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf("网关暂时不可用，请重试", "service_unavailable", gatewaypreauth.GatewayStreamClientRetryErrorCode),
			Audit: gatewaypreauth.FailureAudit{
				Outcome: gatewaypreauth.AuditOutcomeGatewayFailed, ErrorPhase: "dispatch",
				ErrorCode: code, ErrorMessage: message,
			},
			FailureAttribution: "gateway_capacity",
			UsageErrorMessage:  message,
		}
		if l.waitCommitState != nil && l.waitCommitState.SemanticCommitted {
			// 已产生语义输出，不能再给同一响应附加错误体或发起重试。
			interrupt, _ := newDownstreamInterrupt(l.res)
			interrupt()
			l.recordGatewayFailureWithoutResponse(failure)
			l.confirmClientIPAccountAvoidanceAfterFinalFailure(context.WithoutCancel(ctx), l.current, "gateway_failure_response")
			return true
		}
		handled := l.renderClientHandoffFailure(failure, code, gatewaypreauth.GatewayStreamClientRetryErrorCode, "", nil)
		if handled {
			l.confirmClientIPAccountAvoidanceAfterFinalFailure(context.WithoutCancel(ctx), l.current, "gateway_failure_response")
		}
		return handled
	}
	var wall *gatewaydispatch.GatewayRequestWallBudgetExhaustedError
	if errors.As(dispatchErr, &wall) {
		if wall.BudgetKind == gatewaydispatch.WallBudgetKindCoordination {
			// Node routes.ts:1346-1370: the coordination kind hands the
			// request back to the client instead of the wall 503.
			l.auditCapture.AddGatewayMetadata("gateway_request_client_handoff", map[string]any{
				"reason":          "route_coordination_budget_exhausted",
				"wallRemainingMs": wall.WallRemainingMs,
			})
			handled := l.renderClientHandoff(streamServerRetryExhaustedInput{
				message:        "网关请求协调预算已到，请客户端重试并重新选择可用账户",
				retryReason:    "pre_commit_stream_failure",
				errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
				usageContext:   l.current.UsageContext,
				clientStrategy: &l.current.ClientStrategy,
			})
			if handled {
				// 墙钟交接也是本请求的最终失败出口：已登记的待确认来源失败按
				// 最终失败确认（T372 复审，客户端交接断连不得丢计数）。
				l.confirmClientIPAccountAvoidanceAfterFinalFailure(context.WithoutCancel(ctx), l.current, "gateway_failure_response")
			}
			return handled
		}
		// The wall kind is also a non-terminal handoff: a new request may pick
		// another account. 现有客户端只在断连时重试，因此与 coordination 同走
		// 交接；503 回退与断连记账都保留墙钟专用的错误码、文案与
		// gateway_failed 语义（与改动前的 503 契约一致）。
		l.auditCapture.AddGatewayMetadata("gateway_request_client_handoff", map[string]any{
			"reason":          "gateway_request_wall_budget_exhausted",
			"wallRemainingMs": wall.WallRemainingMs,
		})
		message := "网关请求时间预算已用尽，请稍后重试"
		handled := l.renderClientHandoffFailure(gatewaypreauth.FailureResponseInput{
			Req:             l.req,
			Res:             l.res,
			AuditCapture:    l.auditCapture,
			UsageContext:    l.usageContextWithLastAttemptAccount(),
			StartedAt:       l.startedAt,
			StatusCode:      http.StatusServiceUnavailable,
			ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(message, "service_unavailable", "gateway_request_wall_budget_exhausted"),
			Audit: gatewaypreauth.FailureAudit{
				Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
				ErrorPhase:   "dispatch",
				ErrorCode:    "gateway_request_wall_budget_exhausted",
				ErrorMessage: message,
			},
			FailureScope: "upstream",
		}, "pre_commit_stream_failure", "gateway_request_wall_budget_exhausted", "", nil)
		if handled {
			// 墙钟 503 已写出/交接断连均属于本请求的最终失败出口：确认既有
			// 待提交来源失败，不得因请求上下文取消而漏确认（T372 复审）。
			l.confirmClientIPAccountAvoidanceAfterFinalFailure(context.WithoutCancel(ctx), l.current, "gateway_failure_response")
		}
		return handled
	}
	// 锁死窗口（设计 §3.4）：账号处于 ENGAGED 且未到死亡窗口时，本次请求已在
	// 锁死账号上真实失败，禁止切换到同组其他账号或后备分组。优先按客户端真实
	// 重试条件交还：流式请求先提交 SSE 头再断开（避免 Caddy 合成 502），非流式
	// 请求直接 Hijack+Close；都不可用时才回退 503 client retry 契约。
	var lockHold *gatewaydispatch.AccountLockHoldError
	if errors.As(dispatchErr, &lockHold) {
		return l.renderClientHandoffWithMetadata(streamServerRetryExhaustedInput{
			message:        "账户处于锁死窗口，窗口内不切换其他账户，请客户端重试",
			retryReason:    "account_lock_hold",
			errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
			usageContext:   l.current.UsageContext,
			clientStrategy: &l.current.ClientStrategy,
		}, "account_lock_hold_dispatch_denied", map[string]any{
			"accountId":    lockHold.AccountID,
			"errorMessage": lockHold.Error(),
		})
	}
	// 预占目标单独耗尽不代表整族耗尽。排除已试目标，再恢复同族窗口。
	var familyLockHold *gatewaydispatch.FamilyLockHoldError
	if errors.As(dispatchErr, &familyLockHold) {
		if l.speedFirstRetryCandidateAccountIds != nil && !familyLockHold.TerminalUpstreamFailure &&
			l.restoreSpeedFirstWindow(stringSetKeys(l.speedFirstRetryCandidateAccountIds), nil) {
			return false
		}
		return l.renderFamilyLockHold(familyLockHold.FamilyID, familyLockHold.AccountID, familyLockHold.Error())
	}
	var attempt *gatewaydispatch.UpstreamAttemptError
	if errors.As(dispatchErr, &attempt) {
		// C308-1（账户内 API Key 故障隔离设计「64 次真实上游 attempt 安全上限」）：
		// 请求级真实出站预算到达是整个请求的终态——后备分组同样受同一请求预算
		// 约束，不进 failed 账户排除集、不切后备分组、不进入可恢复等待，直接
		// 渲染固定 503 gateway_request_attempt_limit_exhausted 契约。终态族判定
		// 只走 attemptTerminalKindOf（T316），渲染只走 renderAttemptTerminal。
		if attemptTerminalKindOf(attempt) == attemptTerminalBudgetExhausted {
			l.renderAttemptTerminal(ctx, attempt)
			return true
		}
		if !attempt.TerminalUpstreamFailure {
			// Node 1425-1433: only the non-recoverable failed accounts enter
			// the exhausted set; recoverable failures stay retryable.
			l.exhaustDispatchFailedAccounts(attempt)
			// routes.ts:1432-1452: a narrowed speed-first window whose target
			// failed falls back to the full candidate window (failed accounts
			// excluded); an empty window continues to the fallback below.
			if l.speedFirstRetryCandidateAccountIds != nil && l.restoreSpeedFirstWindow(attempt.FailedAccountIDs, attempt.RecoverableAccountIDs) {
				return false
			}
			// Node 1469-1478: try the fallback group before the exhaustion
			// exit. A switched fallback continues the loop; a completed one
			// means the fallback preflight settled the request.
			// （原 agent guidance 耗尽的 reason 覆盖随 guidance 死链退役删除，
			// 待办 T176；生产无任何 guidance 错误生产者。）
			reason := "upstream_accounts_exhausted"
			classification := superTargetClassificationFromReason(reason)
			// 代理链路/配置失败作为末次尝试时，当前目标的分类必须是
			// proxy_exhausted；继续用通用 upstream_accounts_exhausted 预登记会
			// 因优先级更高而压住渲染阶段的代理分类（T331）。
			switch failureReason, _ := classifyGatewayDispatchExhaustion(attempt.LastAttempt); failureReason {
			case "proxy_link_failed", "proxy_unavailable":
				classification = superTargetProxyExhausted
			}
			switch fallback, fallbackErr := l.switchToFallbackGroupWithClassification(ctx, reason, classification); {
			case fallbackErr != nil:
				// Node: the switch error propagates to the top-level catch.
				l.renderUnexpectedDispatchFailure(ctx, fallbackErr)
				return true
			case fallback == v1FallbackCompleted:
				return true
			case fallback == v1FallbackSwitched:
				return false
			case fallback == v1FallbackLockHold:
				// 切组被锁死门否决：非终态 hold，交接断连让客户端重试。
				return l.renderClientHandoff(streamServerRetryExhaustedInput{
					message:        "账户处于锁死窗口，窗口内不切换其他账户，请客户端重试",
					retryReason:    "account_lock_hold",
					errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
					usageContext:   l.current.UsageContext,
					clientStrategy: &l.current.ClientStrategy,
				})
			case fallback == v1FallbackNone && len(attempt.RecoverableAccountIDs) > 0 &&
				!l.recoverableFailureWaitForced &&
				!dispatchDomainStatelessMediaOf(l.current) &&
				!l.serverRetryBudget.HandoffRequired(gatewaypreauth.AvailabilityRecoverableLater, nil):
				// Node routes.ts:1479-1486：切组未成但仍有可恢复账户、等待预算
				// 未到 recoverable_later 交接点——置强制等待并继续循环，下一轮
				// 引擎调用进入可恢复等待（优先等即将恢复的账户，保住亲和）；
				// 预算已到交接点则落入下方耗尽渲染。媒体创建域不进入该臂
				// （设计 §4.1 不等待账户恢复），直接耗尽渲染。
				l.forceRecoverableFailureWait = true
				l.recoverableFailureWaitForced = true
				return false
			case fallback == v1FallbackNone && len(attempt.RecoverableAccountIDs) == 0 && l.tryModelEmergency(ctx, attempt):
				// 恢复信号只允许回到完整派发入口，不能继承本轮槽位或绕过准入。
				return false
			}
		}
		l.renderAttemptTerminal(ctx, attempt)
		return true
	}
	// 超级分组：非 attempt 的派发错误代表传输层/响应层已进入不可安全重放
	// 的终态（如上游 2xx 后正文截断），标记 non_replayable 后直接结束，
	// 不尝试外层切目标（设计 §4.2）。
	if l.superTargetTrackingEnabled() {
		l.trackSuperTargetOutcome(l.current.UsageContext.GroupID, superTargetNonReplayable, nil)
		l.auditCapture.AddGatewayMetadata("super_group_target_outcome", map[string]any{
			"groupId":        l.current.UsageContext.GroupID,
			"classification": superTargetNonReplayable,
			"reason":         "unexpected_dispatch_error",
		})
	}
	// Node top-level catch: an unexpected dispatch error keeps the 503
	// upstream contract — never the orchestrator 500 (V5).
	l.renderUnexpectedDispatchFailure(ctx, dispatchErr)
	return true
}

// superTargetTrackingEnabled 判断本次请求是否涉及超级分组绑定；只有涉及
// 超级分组时才启用外层目标分类，避免改变普通分组既有耗尽契约。
func (l *v1DispatchLoop) superTargetTrackingEnabled() bool {
	if l.current == nil {
		return false
	}
	records := []*gatewayruntimecache.GatewayAPIKeyRow{l.current.APIKeyRecord, l.current.GroupFallbackAPIKeyRecord}
	for _, record := range records {
		if record == nil {
			continue
		}
		for _, binding := range record.GroupBindings {
			if binding.GroupKind == "super" {
				return true
			}
		}
	}
	return false
}

// superTargetClassificationPriority 是同一目标多次分类时的保留优先级
// （设计 §4.2：non_replayable > no_candidate > capacity_exhausted >
// upstream_exhausted > proxy_exhausted），避免后到的弱分类覆盖强分类。
func superTargetClassificationPriority(classification string) int {
	switch classification {
	case superTargetNonReplayable:
		return 4
	case superTargetNoCandidate:
		return 3
	case superTargetCapacityExhausted:
		return 2
	case superTargetUpstreamExhausted:
		return 1
	case superTargetProxyExhausted:
		return 0
	}
	return 0
}

// trackSuperTargetOutcome 按目标分组记录一次失败分类；同组已有更强分类时
// 保留原值（固定优先级合并，不采用 last-write-wins）。分类升级时同步采用
// 新分类的成员跳过原因，同级时补齐缺失的成员投影。
func (l *v1DispatchLoop) trackSuperTargetOutcome(groupID, classification string, memberSkips []gatewaypreauth.NormalRouteMemberSkip) {
	if groupID == "" || classification == "" || !l.superTargetTrackingEnabled() {
		return
	}
	for index := range l.superTargetOutcomes {
		if l.superTargetOutcomes[index].GroupID == groupID {
			currentPriority := superTargetClassificationPriority(l.superTargetOutcomes[index].Classification)
			nextPriority := superTargetClassificationPriority(classification)
			if nextPriority > currentPriority {
				l.superTargetOutcomes[index].Classification = classification
				l.superTargetOutcomes[index].MemberSkips = memberSkips
			} else if nextPriority == currentPriority && len(l.superTargetOutcomes[index].MemberSkips) == 0 {
				l.superTargetOutcomes[index].MemberSkips = memberSkips
			}
			return
		}
	}
	l.superTargetOutcomes = append(l.superTargetOutcomes, superTargetOutcome{
		GroupID: groupID, Classification: classification, MemberSkips: memberSkips,
	})
}

// seedPreflightTargetOutcomes 把解析期已尝试但未选中的目标分类并入循环期
// 聚合（设计 §4.2：外层终态按全体目标聚合，任一 capacity 即 429）。
func (l *v1DispatchLoop) seedPreflightTargetOutcomes() {
	if l.current == nil || len(l.current.TargetOutcomes) == 0 {
		return
	}
	for _, outcome := range l.current.TargetOutcomes {
		l.trackSuperTargetOutcome(outcome.GroupID, outcome.Classification, outcome.MemberSkips)
	}
}

// currentMemberSkips 把当前目标的候选账号按成员组投影为同一失败原因
// （设计 §4.2 成员级投影）；标准目标无成员组标时返回 nil。
func (l *v1DispatchLoop) currentMemberSkips(reason string) []gatewaypreauth.NormalRouteMemberSkip {
	if l.current == nil || reason == "" {
		return nil
	}
	seen := make(map[string]struct{}, len(l.current.Accounts))
	skips := make([]gatewaypreauth.NormalRouteMemberSkip, 0, len(l.current.Accounts))
	for _, account := range l.current.Accounts {
		if account.BoundGroupID == nil || *account.BoundGroupID == "" {
			continue
		}
		memberID := *account.BoundGroupID
		if _, ok := seen[memberID]; ok {
			continue
		}
		seen[memberID] = struct{}{}
		skips = append(skips, gatewaypreauth.NormalRouteMemberSkip{GroupID: memberID, Reason: reason})
	}
	return skips
}

// superTargetClassificationFromReason 把切组原因映射为目标级分类（设计 §4.2）。
func superTargetClassificationFromReason(reason string) string {
	switch reason {
	case "upstream_accounts_exhausted", "normal_route_speed_first_exhausted", "stream_server_retry_exhausted":
		return superTargetUpstreamExhausted
	case "no_candidate_accounts", "all_accounts_cooldown":
		return superTargetNoCandidate
	case "group_capacity_busy":
		return superTargetCapacityExhausted
	}
	return ""
}

// aggregateSuperTargetOutcomes 按设计 §4.2 的固定优先级聚合：
// non_replayable > capacity_exhausted > 全 no_candidate > upstream_exhausted >
// proxy_exhausted。
func (l *v1DispatchLoop) aggregateSuperTargetOutcomes() (string, bool) {
	if len(l.superTargetOutcomes) == 0 {
		return "", false
	}
	allNoCandidate := true
	hasCapacity := false
	hasUpstream := false
	hasProxy := false
	for _, outcome := range l.superTargetOutcomes {
		switch outcome.Classification {
		case superTargetNonReplayable:
			return superTargetNonReplayable, true
		case superTargetCapacityExhausted:
			hasCapacity = true
			allNoCandidate = false
		case superTargetUpstreamExhausted:
			hasUpstream = true
			allNoCandidate = false
		case superTargetProxyExhausted:
			hasProxy = true
			allNoCandidate = false
		case superTargetNoCandidate:
		default:
			allNoCandidate = false
		}
	}
	if hasCapacity {
		return superTargetCapacityExhausted, true
	}
	if allNoCandidate {
		return superTargetNoCandidate, true
	}
	if hasUpstream {
		return superTargetUpstreamExhausted, true
	}
	if hasProxy {
		return superTargetProxyExhausted, true
	}
	return "", false
}

// renderSuperTargetExhausted 在超级分组请求耗尽时按聚合分类渲染终态：
// capacity → 429 rate_limit_exceeded；全 no_candidate → 503
// model_target_group_unavailable；upstream/proxy → 503
// upstream_candidates_exhausted（proxy 分支只改审计归因）。
// non_replayable 保留既有传输终态（返回 false 交回既有渲染）。
func (l *v1DispatchLoop) renderSuperTargetExhausted(attempt *gatewaydispatch.UpstreamAttemptError) bool {
	if !l.superTargetTrackingEnabled() {
		return false
	}
	if attempt != nil {
		classification := superTargetUpstreamExhausted
		switch {
		case attempt.TerminalUpstreamFailure:
			classification = superTargetNonReplayable
		case attempt.LastAttempt == nil:
			classification = superTargetNoCandidate
		default:
			// 引擎内全部候选因并发上限（含 RPM 耗尽，AI 账户每分钟请求上限设计
			// §5.4）失败属容量侧，与配额拒绝同归 capacity_exhausted；最后一次
			// 尝试是代理链路/配置失败时按 proxy_exhausted 记录，审计改判
			// proxy_failed（T331）。
			switch reason, _ := classifyGatewayDispatchExhaustion(attempt.LastAttempt); reason {
			case "account_concurrency_exhausted", "account_rpm_exhausted":
				classification = superTargetCapacityExhausted
			case "proxy_link_failed", "proxy_unavailable":
				classification = superTargetProxyExhausted
			}
		}
		memberSkipReason := ""
		switch classification {
		case superTargetUpstreamExhausted:
			memberSkipReason = "upstream_exhausted"
		case superTargetProxyExhausted:
			memberSkipReason = "proxy_exhausted"
		case superTargetCapacityExhausted:
			memberSkipReason = "capacity_exhausted"
		}
		l.trackSuperTargetOutcome(l.current.UsageContext.GroupID, classification, l.currentMemberSkips(memberSkipReason))
	}
	classification, ok := l.aggregateSuperTargetOutcomes()
	if !ok {
		return false
	}
	outcomes := make([]map[string]any, 0, len(l.superTargetOutcomes))
	for _, outcome := range l.superTargetOutcomes {
		row := map[string]any{
			"groupId": outcome.GroupID, "classification": outcome.Classification,
		}
		if len(outcome.MemberSkips) > 0 {
			members := make([]map[string]string, 0, len(outcome.MemberSkips))
			for _, skip := range outcome.MemberSkips {
				members = append(members, map[string]string{"memberGroupId": skip.GroupID, "reason": skip.Reason})
			}
			row["memberSkips"] = members
		}
		outcomes = append(outcomes, row)
	}
	l.auditCapture.AddGatewayMetadata("super_group_target_outcomes", map[string]any{"targets": outcomes})
	statusCode := http.StatusServiceUnavailable
	message := "上游候选已耗尽，请重试"
	errorType := "service_unavailable"
	errorCode := "upstream_candidates_exhausted"
	errorPhase := "dispatch"
	recordUsage := false
	switch classification {
	case superTargetCapacityExhausted:
		statusCode = http.StatusTooManyRequests
		message = gatewayCapacityQuotaExceededMessage
		errorType = "rate_limit_exceeded"
		errorCode = "rate_limit_exceeded"
		errorPhase = "quota"
		recordUsage = true
	case superTargetNoCandidate:
		requestedModel, _ := gatewaypreauth.RequestModel(l.req)
		message = "请求模型当前没有可用账号：" + requestedModel
		errorCode = "model_target_group_unavailable"
		recordUsage = true
	case superTargetNonReplayable:
		return false
	}
	auditOutcome := gatewaypreauth.AuditOutcomeUpstreamFailed
	auditErrorCode := errorCode
	failureScope := "upstream"
	if classification == superTargetCapacityExhausted {
		// 配额/并发拒绝不是上游失败：审计归因落在网关容量侧，避免污染上游
		// 失败率指标（与既有 429 配额终态一致）。
		auditOutcome = gatewaypreauth.AuditOutcomeGatewayFailed
		failureScope = "capacity"
	}
	if classification == superTargetProxyExhausted {
		// 纯代理链路/配置耗尽：客户端仍收固定的上游候选耗尽 503，审计改判
		// proxy_failed，errorCode 与最后一次代理尝试分类同源（T331）。
		auditOutcome = gatewaypreauth.AuditOutcomeProxyFailed
		failureScope = "proxy"
		auditErrorCode = "proxy_link_failed"
		if attempt != nil {
			if reason, _ := classifyGatewayDispatchExhaustion(attempt.LastAttempt); reason == "proxy_unavailable" {
				auditErrorCode = reason
			}
		}
	}
	l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
		Req:             l.req,
		Res:             l.res,
		AuditCapture:    l.auditCapture,
		UsageContext:    l.current.UsageContext,
		StartedAt:       l.startedAt,
		StatusCode:      statusCode,
		ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(message, errorType, errorCode),
		Audit: gatewaypreauth.FailureAudit{
			Outcome:      auditOutcome,
			ErrorPhase:   errorPhase,
			ErrorCode:    auditErrorCode,
			ErrorMessage: message,
		},
		RecordUsage:  boolPtr(recordUsage),
		FailureScope: failureScope,
	})
	return true
}

// attemptTerminalKind 是链面对 UpstreamAttemptError 终态族的唯一判定入口
// （T316）。族内只有两态：请求级真实出站预算截断（独立 payload/审计，且
// 跳过账户排除与超级分组聚合）与常规候选池耗尽。任何新终态必须扩展这里，
// 不得在各渲染/结算分支各写一遍字段判断。
type attemptTerminalKind int

const (
	attemptTerminalExhausted attemptTerminalKind = iota
	attemptTerminalBudgetExhausted
)

func attemptTerminalKindOf(attempt *gatewaydispatch.UpstreamAttemptError) attemptTerminalKind {
	if attempt != nil && attempt.AttemptBudgetExhausted {
		return attemptTerminalBudgetExhausted
	}
	return attemptTerminalExhausted
}

// renderAttemptTerminal 是 UpstreamAttemptError 终态族的唯一渲染入口（T316）：
// 预算截断走 renderRequestAttemptLimitExhausted 的固定 503 契约；常规耗尽走
// renderDispatchExhausted（超级分组聚合 / 固定文案 / RPM 429 / 未命中账户）。
func (l *v1DispatchLoop) renderAttemptTerminal(ctx context.Context, attempt *gatewaydispatch.UpstreamAttemptError) {
	switch attemptTerminalKindOf(attempt) {
	case attemptTerminalBudgetExhausted:
		l.renderRequestAttemptLimitExhausted(ctx, attempt)
	default:
		l.renderDispatchExhausted(ctx, attempt)
	}
}

// renderDispatchExhausted mirrors the Node top-level catch for the
// UpstreamAttemptError branch (routes.ts:2551-2638): the client payload is
// the fixed copy pair (no candidate accounts vs. retryable upstream), the
// detailed last-attempt diagnostics stay on the audit/log surface
// (upstream-dispatch.ts buildUpstreamAttemptFailureMessage,
// dispatch-exhaustion-classifier.ts). 本函数只承接常规池穷尽；预算截断由
// renderAttemptTerminal 在入口处分派到专用渲染（T316）。
func (l *v1DispatchLoop) renderDispatchExhausted(ctx context.Context, attempt *gatewaydispatch.UpstreamAttemptError) {
	if l.renderSuperTargetExhausted(attempt) {
		l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "gateway_failure_response")
		return
	}
	lastAttempt := attempt.LastAttempt
	fields := map[string]any{
		"event":         "gateway_dispatch_exhausted",
		"traceId":       l.traceID,
		"endpoint":      l.current.UsageContext.Endpoint,
		"apiKeyId":      l.current.UsageContext.APIKeyID,
		"groupId":       l.current.UsageContext.GroupID,
		"trafficSource": l.current.UsageContext.TrafficSource,
	}
	failureReason, upstreamStatus := classifyGatewayDispatchExhaustion(lastAttempt)
	fields["failureReason"] = failureReason
	if upstreamStatus != nil {
		fields["upstreamStatus"] = upstreamStatus
	}
	// T342——0 尝试耗尽的真因观测入口：marker 与 phase/reason 文本直读（本地门拦截
	// vs 真实传输失败）；同族 per-attempt 诊断一致走诊断脱敏，不新创暴露面。
	if lastAttempt != nil {
		fields["lastAttemptAccountId"] = lastAttempt.AccountID
		fields["lastAttemptUpstreamURL"] = gatewayusage.SanitizeDiagnosticString(lastAttempt.UpstreamURL)
		fields["lastAttemptMessage"] = gatewayusage.SanitizeDiagnosticString(lastAttempt.Message)
	}
	fields["failedAccountIds"] = attempt.FailedAccountIDs
	l.c.observability.Logger().Warn("gateway_dispatch_exhausted", fields, "网关上游调度已耗尽")
	// upstream.dispatch.failed 耗尽点埋点（对齐 Node routes.ts:1383）：调度
	// 错误确认为 UpstreamAttemptError 终态时登记一条。阶段起点口径：本轮
	// 上游派发起点 roundStartedAtMs（每轮 FetchFirstAvailableUpstream 前刷新，
	// 仍含引擎内候选/排队耗时，但远小于整请求 startedAt 口径）；
	// roundStartedAtMs 未记录（0）时回落请求开始时刻（旧行为）。Go 派发循环
	// 没有 Node 每轮的 upstreamDispatchStartedAt 计时；expected_failure 恒为
	// warn 级，不受该时长影响。
	stageStartedAt := time.UnixMilli(l.startedAt)
	if l.roundStartedAtMs > 0 {
		stageStartedAt = time.UnixMilli(l.roundStartedAtMs)
	}
	chainEmitGatewayRequestStage(slog.Default(), "upstream.dispatch.failed", map[string]any{
		"requestId":       l.req.ObservedRequestID(),
		"traceId":         l.traceID,
		"failureReason":   failureReason,
		"expectedFailure": true,
	}, "expected_failure", stageStartedAt)

	// AI 账户每分钟请求上限设计 §5.4：个人分组最后容量失败为 RPM 时终态改判
	// 429 —— payload 固定频次文案、type/code=rate_limit_exceeded，Retry-After
	// 按 ceil(RetryAfterMs/1000) 收敛到 1..60 秒；审计归网关容量侧。其余耗尽
	// 保持既有 503 upstream 契约（并发耗尽终态不变）。
	statusCode := http.StatusServiceUnavailable
	payloadMessage := "上游暂时不可用，请重试"
	payloadCode := gatewaypreauth.GatewayStreamClientRetryErrorCode
	auditOutcome := gatewaypreauth.AuditOutcomeUpstreamFailed
	auditErrorCode := payloadCode
	failureScope := "upstream"
	recordUsage := lastAttempt == nil
	if failureReason == "account_rpm_exhausted" && lastAttempt != nil {
		statusCode = http.StatusTooManyRequests
		payloadMessage = "上游账户每分钟请求数已达上限，请稍后重试"
		payloadCode = "rate_limit_exceeded"
		auditOutcome = gatewaypreauth.AuditOutcomeGatewayFailed
		auditErrorCode = "account_rpm_limit"
		failureScope = "capacity"
		recordUsage = false
		if !l.res.HeadersSent() {
			retryAfterSeconds := (maxInt64(1, lastAttempt.RetryAfterMs) + 999) / 1000
			if retryAfterSeconds < 1 {
				retryAfterSeconds = 1
			}
			if retryAfterSeconds > 60 {
				retryAfterSeconds = 60
			}
			l.res.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSeconds))
		}
	}
	// T331：最后一次尝试是代理链路/代理配置失败时，客户端契约保持不变
	// （503 固定文案），但审计不再记成上游故障：outcome=proxy_failed，
	// errorCode 与 usage 归因同源，failureScope=proxy。
	if failureReason == "proxy_link_failed" || failureReason == "proxy_unavailable" {
		auditOutcome = gatewaypreauth.AuditOutcomeProxyFailed
		auditErrorCode = failureReason
		failureScope = "proxy"
	}
	if lastAttempt == nil {
		// Node: message === '没有可用的上游账户' — the no-candidate attempt
		// error carries no last attempt.
		payloadMessage = "没有可用的上游账户"
		payloadCode = "no_available_upstream_account"
		auditErrorCode = payloadCode
	}
	// Node routes.ts:2619: the gateway failure response confirms the pending
	// client-IP account failures first (the dispatch_exhausted_protocol_retry
	// branch at routes.ts:2576 has no Go rendering — V5 kept the fixed 503
	// upstream contract — so this single confirm covers the terminal exit).
	l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "gateway_failure_response")
	l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
		Req:             l.req,
		Res:             l.res,
		AuditCapture:    l.auditCapture,
		UsageContext:    l.current.UsageContext,
		StartedAt:       l.startedAt,
		StatusCode:      statusCode,
		ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(payloadMessage, payloadTypeOf(statusCode), payloadCode),
		Audit: gatewaypreauth.FailureAudit{
			Outcome:      auditOutcome,
			ErrorPhase:   "dispatch",
			ErrorCode:    auditErrorCode,
			ErrorMessage: attempt.Message,
		},
		RecordUsage:  boolPtr(recordUsage),
		FailureScope: failureScope,
	})
}

// renderRequestAttemptLimitExhausted 渲染请求级真实上游 attempt 安全上限截断
// 的固定终态（C308-1，账户内 API Key 故障隔离设计「64 次真实上游 attempt
// 安全上限」）：终态固定 503，payload message/type=service_unavailable/
// code=gateway_request_attempt_limit_exhausted；审计 outcome=gateway_failed、
// errorCode 同名、failureScope=upstream。已达上限不等于真实池穷尽——未尝试
// 的 Key/账户保持未知（attempt.FailedAccountIDs 由引擎置空），不写任何
// Key/账户/共享运行态；与真实池穷尽、墙钟截断可区分。
func (l *v1DispatchLoop) renderRequestAttemptLimitExhausted(ctx context.Context, attempt *gatewaydispatch.UpstreamAttemptError) {
	lastAttempt := attempt.LastAttempt
	failureReason, upstreamStatus := classifyGatewayDispatchExhaustion(lastAttempt)
	l.c.observability.Logger().Warn("gateway_dispatch_exhausted", map[string]any{
		"event":          "gateway_dispatch_exhausted",
		"traceId":        l.traceID,
		"endpoint":       l.current.UsageContext.Endpoint,
		"apiKeyId":       l.current.UsageContext.APIKeyID,
		"groupId":        l.current.UsageContext.GroupID,
		"trafficSource":  l.current.UsageContext.TrafficSource,
		"failureReason":  failureReason,
		"upstreamStatus": upstreamStatus,
		"lastAttemptAccountId": func() string {
			if lastAttempt != nil {
				return lastAttempt.AccountID
			}
			return ""
		}(),
		"failedAccountIds": attempt.FailedAccountIDs,
	}, "网关请求真实上游尝试次数已达安全上限")
	stageStartedAt := time.UnixMilli(l.startedAt)
	if l.roundStartedAtMs > 0 {
		stageStartedAt = time.UnixMilli(l.roundStartedAtMs)
	}
	chainEmitGatewayRequestStage(slog.Default(), "upstream.dispatch.failed", map[string]any{
		"requestId":       l.req.ObservedRequestID(),
		"traceId":         l.traceID,
		"failureReason":   failureReason,
		"expectedFailure": true,
	}, "expected_failure", stageStartedAt)
	payloadMessage := "请求内上游尝试次数已达安全上限，请稍后重试"
	// Node routes.ts:2619: the gateway failure response confirms the pending
	// client-IP account failures first（与既有耗尽终态同一确认口径）。
	l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "gateway_failure_response")
	l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
		Req:             l.req,
		Res:             l.res,
		AuditCapture:    l.auditCapture,
		UsageContext:    l.current.UsageContext,
		StartedAt:       l.startedAt,
		StatusCode:      http.StatusServiceUnavailable,
		ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(payloadMessage, "service_unavailable", "gateway_request_attempt_limit_exhausted"),
		Audit: gatewaypreauth.FailureAudit{
			Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
			ErrorPhase:   "dispatch",
			ErrorCode:    "gateway_request_attempt_limit_exhausted",
			ErrorMessage: attempt.Message,
		},
		// 真实出站尝试已由引擎逐次记录 usage 行；预算截断本身不再补一条
		// usage（与既有 lastAttempt 存在时的耗尽渲染口径一致）。
		RecordUsage:  boolPtr(false),
		FailureScope: "upstream",
	})
}

// payloadTypeOf 返回耗尽终态 payload 的 type 字段：429 频次终态与既有 503
// upstream 终态分别使用 rate_limit_exceeded / service_unavailable（设计 §5.4）。
func payloadTypeOf(statusCode int) string {
	if statusCode == http.StatusTooManyRequests {
		return "rate_limit_exceeded"
	}
	return "service_unavailable"
}

// renderUnexpectedDispatchFailure mirrors the Node top-level catch for
// non-attempt errors (routes.ts:2564-2572 + 2616-2638): the 503 upstream
// contract with the fixed copy; the error detail stays on the log/audit
// surface.
func (l *v1DispatchLoop) renderUnexpectedDispatchFailure(ctx context.Context, dispatchErr error) {
	usageContext := l.usageContextWithLastAttemptAccount()
	l.c.observability.Logger().Warn("gateway_request_unexpected_error", map[string]any{
		"event":     "gateway_request_unexpected_error",
		"traceId":   l.traceID,
		"endpoint":  usageContext.Endpoint,
		"apiKeyId":  usageContext.APIKeyID,
		"groupId":   usageContext.GroupID,
		"accountId": usageContext.AccountID,
		"error":     dispatchErr.Error(),
	}, "网关请求处理出现未预期异常")
	payload := gatewaypreauth.GatewayErrorPayloadOf("上游暂时不可用，请重试", "service_unavailable", gatewaypreauth.GatewayStreamClientRetryErrorCode)
	// Node routes.ts:2619: the same terminal confirm precedes the gateway
	// failure response.
	l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "gateway_failure_response")
	l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
		Req:             l.req,
		Res:             l.res,
		AuditCapture:    l.auditCapture,
		UsageContext:    usageContext,
		StartedAt:       l.startedAt,
		StatusCode:      http.StatusServiceUnavailable,
		ResponsePayload: payload,
		Audit: gatewaypreauth.FailureAudit{
			Outcome:      gatewaypreauth.AuditOutcomeUpstreamFailed,
			ErrorPhase:   "dispatch",
			ErrorCode:    gatewaypreauth.GatewayStreamClientRetryErrorCode,
			ErrorMessage: dispatchErr.Error(),
		},
		// 客户端仍收到固定 503 文案（上游错误语义不外泄）；usage 行记录
		// 脱敏后的真实诊断原因，前端失败详情可直接看到「不支持的上游响应
		// 压缩编码: zstd」这类根因（T235）。
		UsageErrorMessage: gatewayusage.SanitizeDiagnosticString(dispatchErr.Error()),
		RecordUsage:       boolPtr(true),
		FailureScope:      "upstream",
	})
}

// usageContextWithLastAttemptAccount 把本请求最近一次真实上游尝试的账号归属
// 带入请求级失败 usage 行（T235）。未发起过尝试（调度前失败）时保持原样，
// 仍显示「未分配账号」。
func (l *v1DispatchLoop) usageContextWithLastAttemptAccount() gatewaypreauth.GatewayFailureUsageContext {
	context := l.current.UsageContext
	account := l.lastAttemptAccount
	if account == nil || account.ID == "" {
		return context
	}
	// 切组后新分组尚未发起任何尝试就失败时，上一次尝试属于旧分组，不能把
	// 旧分组的账号记到新分组的请求级失败行上。两边分组都已知且不同才抑制。
	if account.GroupID != "" && context.GroupID != "" && context.GroupID != account.GroupID {
		return context
	}
	context.AccountID = account.ID
	context.AccountOwnerSystemAccountID = account.OwnerSystemAccountID
	context.AccountAccessType = account.AccessType
	context.AccountAuthorizationID = account.AuthorizationID
	context.AccountAuthorizationSourceType = account.AuthorizationSourceType
	context.AccountAuthorizationSourceTeamID = account.AuthorizationSourceTeamID
	// 超级分组成员组 / 授权绑定：按账号实际服务组记账，组 ID 与访问五元组
	// 整体替换（与 applyUsageAccountScope、usageContextForAccount 同口径），
	// 避免 account_access_type=group_authorized 撞上窗口组的 owner 五元组后
	// 被归一化清空账号。
	if account.BoundGroupID != "" && account.BoundGroupID != context.GroupID {
		context.RouteGroupID = firstNonEmptyString(context.RouteGroupID, context.GroupID)
		context.GroupID = account.BoundGroupID
		context.GroupOwnerSystemAccountID = account.GroupOwnerSystemAccountID
		context.GroupAccessType = account.GroupAccessType
		context.GroupAuthorizationID = account.GroupAuthorizationID
		context.GroupAuthorizationSourceType = account.GroupAuthorizationSourceType
		context.GroupAuthorizationSourceTeamID = account.GroupAuthorizationSourceTeamID
	}
	return context
}

// resolveRouteAction mirrors resolveRouteAction (routes.ts:433-487): walk
// route actions, attempting the api-key group fallback before rendering a
// terminal action. A nil result means the request ended inside the loop
// (terminal action rendered, or the fallback preflight completed/rejected it).
func (l *v1DispatchLoop) resolveRouteAction(ctx context.Context, initial gatewaypreauth.PreflightResult) (*gatewaypreauth.DispatchContext, error) {
	result := initial
	for result.IsRouteAction() {
		action := result.RouteAction
		groupID := action.UsageContext.GroupID
		mayTryFallback := action.Coordination.Outcome != gatewaypreauth.RouteOutcomeClientHandoff &&
			action.InteractionResourceAffinity == nil &&
			!l.actionVisitedGroups[groupID]
		l.actionVisitedGroups[groupID] = true
		if mayTryFallback {
			actionAPIKeyRecord := action.APIKeyRecord
			if action.GroupFallbackAPIKeyRecord != nil {
				actionAPIKeyRecord = action.GroupFallbackAPIKeyRecord
			}
			wasEnded := writableEndedOf(l.res)
			fallback, err := l.c.preauth.PrepareAPIKeyGroupFallbackDispatchContext(ctx, gatewaypreauth.APIKeyGroupFallbackDispatchInput{
				Req:                        l.req,
				Res:                        l.res,
				AuditCapture:               l.auditCapture,
				Options:                    l.actionFallbackOptions(action),
				StartedAt:                  l.startedAt,
				TraceID:                    l.traceID,
				ClientIP:                   l.req.ClientIP,
				Endpoint:                   l.endpoint,
				RequestSnapshot:            l.requestSnapshot,
				Signal:                     ctx,
				Reason:                     action.Coordination.Reason,
				APIKeyRecord:               actionAPIKeyRecord,
				GroupFallbackAPIKeyRecord:  actionAPIKeyRecord,
				SystemAccountID:            action.UsageContext.SystemAccountID,
				APIKeyID:                   action.UsageContext.APIKeyID,
				GroupID:                    groupID,
				TrafficSource:              action.UsageContext.TrafficSource,
				RequestLane:                action.RequestLane,
				RequestClientCompatibility: action.ClientStrategy.RequestClientCompatibility,
				RoutePlanSnapshot:          action.RoutePlanSnapshot,
			})
			if l.stopCancelledFallback(ctx, fallback.Context.DispatchContext) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			if fallback.Attempted {
				if !isEmptyPreflightResult(fallback.Context) {
					result = fallback.Context
					continue
				}
				// 预检直接结束时，只有实际写出的失败响应才结算旧组 pending。
				l.settleFallbackPreflightExit(ctx, wasEnded)
				return nil, nil
			}
		}
		if l.stopCancelledFallback(ctx, nil) {
			return nil, nil
		}
		wasEnded := writableEndedOf(l.res)
		terminal := l.finalizeRouteAction(action)
		if terminal || wasEnded || ctx.Err() != nil {
			l.settleFallbackPreflightExit(ctx, wasEnded)
		}
		return nil, nil
	}
	return result.DispatchContext, nil
}

// stopCancelledFallback 处理旧组尚未交接时的请求取消。候选读取可以正常
// 返回空结果，不能用 err 判断取消。此时新组的并发释放尚未注册到请求尾声。
func (l *v1DispatchLoop) stopCancelledFallback(ctx context.Context, next *gatewaypreauth.DispatchContext) bool {
	if l.current == nil || ctx.Err() == nil {
		return false
	}
	if next != nil && next.ReleaseClientIPConcurrency != nil {
		next.ReleaseClientIPConcurrency()
	}
	l.discardClientIPAccountAvoidancePending(l.current, "fallback_client_aborted")
	if !writableEndedOf(l.res) {
		l.c.preauth.HandleGatewayRequestKnownErrorResponse(gatewaypreauth.KnownErrorResponseInput{
			Req: l.req, Res: l.res, AuditCapture: l.auditCapture, Err: ctx.Err(), Signal: ctx,
		})
	}
	return true
}

// settleFallbackPreflightExit 统一处理路由动作和预检直接返回的失败响应。
// 空结果也可能代表中止或没有响应，不能仅凭 Completed 确认。
func (l *v1DispatchLoop) settleFallbackPreflightExit(ctx context.Context, wasEnded bool) {
	if l.current == nil {
		return
	}
	if ctx.Err() != nil || wasEnded {
		l.discardClientIPAccountAvoidancePending(l.current, "fallback_client_aborted")
		return
	}
	if l.res.StreamFailureWritten() || (l.res.HeadersSent() && l.res.StatusCode() >= http.StatusBadRequest) {
		l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "fallback_preflight_failure")
	}
}

// actionFallbackOptions mirrors the option bag Node passes from the route
// action (routes.ts:449-459): the shared budgets and the per-group runtime
// fields travel into the fallback preflight.
func (l *v1DispatchLoop) actionFallbackOptions(action *gatewaypreauth.RouteAction) *gatewaypreauth.PreflightOptions {
	return &gatewaypreauth.PreflightOptions{
		TrafficSource:              gatewayTrafficSource,
		RequestLane:                action.RequestLane,
		ServerRetryBudget:          action.ServerRetryBudget,
		GatewayRequestWallBudget:   action.GatewayRequestWallBudget,
		RouteCoordinationBudget:    action.RouteCoordinationBudget,
		RequestAttemptTracker:      action.RequestAttemptTracker,
		DownstreamCommitState:      action.DownstreamCommitState,
		NormalRouteFirstByteConfig: action.NormalRouteFirstByteConfig,
		// 组级会话亲和（策略路由分组会话亲和设计 §4 关键点 2）：回退重入不重
		// 查组亲和，初始查询结果原样种子化供 DispatchContext 带出与写回消费。
		GroupAffinityKey: action.GroupAffinityKey,
	}
}

// exhaustDispatchFailedAccounts adds the attempt's non-recoverable failed
// accounts to the request-level exhausted set (Node routes.ts:1425-1433:
// failedAccountIds minus recoverableAccountIds; recoverable failures keep the
// account retryable).
func (l *v1DispatchLoop) exhaustDispatchFailedAccounts(attempt *gatewaydispatch.UpstreamAttemptError) {
	if len(attempt.FailedAccountIDs) == 0 {
		return
	}
	recoverable := make(map[string]struct{}, len(attempt.RecoverableAccountIDs))
	for _, id := range attempt.RecoverableAccountIDs {
		recoverable[id] = struct{}{}
	}
	if l.exhaustedAccounts == nil {
		l.exhaustedAccounts = make(map[string]struct{})
	}
	for _, id := range attempt.FailedAccountIDs {
		if _, isRecoverable := recoverable[id]; isRecoverable {
			continue
		}
		l.exhaustedAccounts[id] = struct{}{}
	}
}

func (l *v1DispatchLoop) renderFamilyLockHold(familyID, accountID, reason string) bool {
	return l.renderClientHandoffWithMetadata(streamServerRetryExhaustedInput{
		message:        "账户所属族已锁死，族内无可用账户，请客户端重试",
		retryReason:    "family_lock_hold",
		errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
		usageContext:   l.current.UsageContext,
		clientStrategy: &l.current.ClientStrategy,
	}, "family_lock_hold_dispatch_denied", map[string]any{
		"familyId":     familyID,
		"accountId":    accountID,
		"errorMessage": reason,
	})
}

// switchToFallbackGroup mirrors switchToFallbackGroup (routes.ts:570-662).
func (l *v1DispatchLoop) switchToFallbackGroup(ctx context.Context, reason string) (v1FallbackSwitch, error) {
	return l.switchToFallbackGroupWithClassification(ctx, reason, superTargetClassificationFromReason(reason))
}

// switchToFallbackGroupWithClassification 允许调用方显式指定当前目标的耗尽
// 分类：调度耗尽时 reason 仍是通用的 upstream_accounts_exhausted（后备
// preflight 契约），但末次 attempt 为代理失败时分类必须是 proxy_exhausted；
// 若继续用 reason 推导并先登记 upstream_exhausted，优先级更高会把后续渲染
// 的代理分类压住，使 super proxy_exhausted 不可达（T331）。
func (l *v1DispatchLoop) switchToFallbackGroupWithClassification(ctx context.Context, reason, classification string) (v1FallbackSwitch, error) {
	current := l.current
	if l.stopCancelledFallback(ctx, nil) {
		return v1FallbackCompleted, nil
	}
	// 锁死窗口后备分组门（设计 §3.4 第 3 条）：请求级耗尽集里任一账号仍处于
	// 锁死窗口（ENGAGED 且未到死亡窗口）时，禁止切组。读取失败按 fail-closed
	// 处理（不得切组）；engine / Locks 未装配时保持既有行为。返回
	// v1FallbackLockHold 让调用方转入客户端交接，而不是终态耗尽 503。
	if l.c != nil && l.c.engine != nil && l.c.engine.Locks != nil && len(l.exhaustedAccounts) > 0 {
		exhaustedAccountIDs := stringSetKeys(l.exhaustedAccounts)
		states, stateErr := l.c.engine.Locks.ListStatesAsync(ctx, exhaustedAccountIDs)
		if l.stopCancelledFallback(ctx, nil) {
			return v1FallbackCompleted, nil
		}
		if stateErr != nil {
			l.auditCapture.AddGatewayMetadata("account_lock_fallback_denied", map[string]any{
				"reason":              reason,
				"exhaustedAccountIds": exhaustedAccountIDs,
				"readFailed":          true,
				"error":               stateErr.Error(),
			})
			return v1FallbackLockHold, nil
		}
		for _, accountID := range exhaustedAccountIDs {
			state, ok := states[accountID]
			if ok && state.BlocksCrossAccount {
				l.auditCapture.AddGatewayMetadata("account_lock_fallback_denied", map[string]any{
					"reason":              reason,
					"exhaustedAccountIds": exhaustedAccountIDs,
					"lockedAccountId":     accountID,
				})
				return v1FallbackLockHold, nil
			}
		}
	}
	// 流式重试排空本组时不会再次进入引擎。账户锁检查后、后备预检前
	// 直接交接，避免跨组或将锁死误计为普通目标耗尽。
	if l.familyLockFamilyID != "" {
		l.renderFamilyLockHold(l.familyLockFamilyID, l.familyLockAccountID, "账户所属族已锁死，本次请求不切换到后备分组")
		return v1FallbackCompleted, nil
	}
	if classification != "" {
		l.trackSuperTargetOutcome(current.UsageContext.GroupID, classification, l.currentMemberSkips(classification))
		l.auditCapture.AddGatewayMetadata("super_group_target_outcome", map[string]any{
			"groupId":        current.UsageContext.GroupID,
			"classification": classification,
			"reason":         reason,
		})
	}
	if current.InteractionResourceAffinity != nil {
		return v1FallbackNone, nil
	}
	// Node 576-578 + 624: both key records default to the current one.
	// 供应商解耦切片后 normalRoute 随行绑定收窄为选中分组单绑定
	//（gatewayrouting normalroute.go），current.APIKeyRecord 不再携带跨组回退
	// 候选序——回退基记录改用 preflight 入口别名的未收窄记录
	//（DispatchContext.GroupFallbackAPIKeyRecord，preflight.go 入口即
	// apiKeyRecord 别名，先于收窄赋值），恢复 Node groupBindings 多绑定回退
	// 语义。（原 agent-guidance 升档分支随 guidance 死链退役删除，待办 T176。）
	groupFallbackRecord := current.APIKeyRecord
	if current.GroupFallbackAPIKeyRecord != nil {
		groupFallbackRecord = current.GroupFallbackAPIKeyRecord
	}
	fallbackAPIKeyRecord := groupFallbackRecord
	groupBindingCount := 0
	if fallbackAPIKeyRecord != nil {
		groupBindingCount = len(fallbackAPIKeyRecord.GroupBindings)
	}
	if groupBindingCount > 0 && l.fallbackSwitches >= groupBindingCount {
		l.auditCapture.AddGatewayMetadata("api_key_group_route_fallback_skipped", map[string]any{
			"reason":              reason,
			"groupBindingCount":   groupBindingCount,
			"fallbackSwitchCount": l.fallbackSwitches,
			"skippedReason":       "fallback_hop_limit",
		})
		return v1FallbackNone, nil
	}
	wasEnded := writableEndedOf(l.res)
	fallback, err := l.c.preauth.PrepareAPIKeyGroupFallbackDispatchContext(ctx, gatewaypreauth.APIKeyGroupFallbackDispatchInput{
		Req:                        l.req,
		Res:                        l.res,
		AuditCapture:               l.auditCapture,
		Options:                    l.fallbackOptions(current),
		StartedAt:                  l.startedAt,
		TraceID:                    l.traceID,
		ClientIP:                   l.req.ClientIP,
		Endpoint:                   l.endpoint,
		RequestSnapshot:            l.requestSnapshot,
		Signal:                     ctx,
		Reason:                     reason,
		APIKeyRecord:               fallbackAPIKeyRecord,
		GroupFallbackAPIKeyRecord:  groupFallbackRecord,
		SystemAccountID:            current.UsageContext.SystemAccountID,
		APIKeyID:                   current.UsageContext.APIKeyID,
		GroupID:                    current.UsageContext.GroupID,
		TrafficSource:              current.UsageContext.TrafficSource,
		RequestLane:                current.RequestLane,
		RequestClientCompatibility: current.ClientStrategy.RequestClientCompatibility,
		// Node 625: the request-level exhausted set filters every fallback
		// candidate group window.
		ExcludedAccountIDs: l.exhaustedAccounts,
		RoutePlanSnapshot:  current.RoutePlanSnapshot,
	})
	if l.stopCancelledFallback(ctx, fallback.Context.DispatchContext) {
		return v1FallbackCompleted, nil
	}
	if err != nil {
		return "", err
	}
	if !fallback.Attempted {
		return v1FallbackNone, nil
	}
	// An empty fallback context means the fallback preflight completed the
	// request (Node 630-633).
	if isEmptyPreflightResult(fallback.Context) {
		l.settleFallbackPreflightExit(ctx, wasEnded)
		return v1FallbackCompleted, nil
	}
	next, err := l.resolveRouteAction(ctx, fallback.Context)
	if err != nil {
		return "", err
	}
	if next == nil || l.stopCancelledFallback(ctx, next) {
		return v1FallbackCompleted, nil
	}
	l.fallbackSwitches++
	// Node 640-642: a repeated group target stops the switch (the hop still
	// counts).
	if l.enteredGroups[next.UsageContext.GroupID] {
		return v1FallbackNone, nil
	}
	l.enteredGroups[next.UsageContext.GroupID] = true
	// D-109（BUG-0175）：新分组的 DispatchContext 带新的 client-IP 并发槽
	//（Node routes.ts:651 重新 attach release；旧槽在 handler 终态统一释放）。
	l.releases.Add(next.ReleaseClientIPConcurrency)
	// Node 644-651 transfers the client-ip slot and settles the hot-quality
	// reservation; those lifecycle ports stay engine-internal in Go. The
	// per-group retry resets ride on the fresh DispatchContext.
	// 换代点预算回收：切组 fallback preflight 产出的请求级实例（compaction 时
	// 含 WithoutLimit 的 Unbounded wall budget）随之生效。
	l.adoptDispatchContextBudgets(next)
	// I2/T362：跨组回退只更换分组，来源作用域（系统账户、API Key、来源 IP）
	// 不变；预检为 next 新建了 tracker，必须把旧组的待确认失败交接过去，否则
	// 同来源的传输失败证据在切换点丢失。
	l.transferClientIPAccountAvoidancePending(l.current, next)
	l.current = next
	l.emergencyAccountIDs = nil
	l.seedPreflightTargetOutcomes()
	// Node 652-657: a switched fallback resets the per-group stream server-
	// retry bookkeeping (streamServerRetryExcludedAccountIds /
	// streamServerRetryCount) and the W4-B speed-first cutover state
	// (routes.ts:654-659).
	l.streamRetryExcludedAccounts = map[string]struct{}{}
	l.streamServerRetryCount = 0
	l.resetSpeedFirstState()
	return v1FallbackSwitched, nil
}

// filterAccountsForFrozenSwitchTarget 在重派前按本请求已冻结的切号目标后置
// 过滤候选窗口：与冻结源同账户的候选（同账户 Key 轮换 / 同账户重试）不是
// 切换点，语义不变。冻结目标不可解析（不变量违规）时 fail-closed——停止跨
// 账户切号，仅保留冻结源账户，并输出一次 switch_target_unresolved 结构化
// 诊断（设计文档 §4/§6）。
func (l *v1DispatchLoop) filterAccountsForFrozenSwitchTarget(ctx context.Context, accounts []gatewaydispatch.AccountCandidate) []gatewaydispatch.AccountCandidate {
	gate := gatewaydispatch.SwitchTargetGateFromContext(ctx)
	if gate == nil || !gate.Frozen() {
		return accounts
	}
	filtered := gate.FilterAccounts(accounts)
	if gate.Unresolved() && gate.MarkUnresolvedDiagnosed() {
		fields := map[string]any{
			"event":    "switch_target_unresolved",
			"endpoint": l.current.UsageContext.Endpoint,
			"apiKeyId": l.current.UsageContext.APIKeyID,
			"groupId":  l.current.UsageContext.GroupID,
			"traceId":  l.traceID,
		}
		if sourceID := gatewaydispatch.SwitchTargetGateSourceOf(gate); sourceID != "" {
			fields["sourceAccountId"] = sourceID
		}
		l.auditCapture.AddGatewayMetadata("switch_target_unresolved", fields)
		l.c.observability.Logger().Warn("switch_target_unresolved", fields, "切号冻结目标不可解析，已停止跨账户切号")
	}
	return filtered
}

// chainAccountIDsOf 投影候选 id 列表（审计元数据用）。
func chainAccountIDsOf(accounts []gatewaydispatch.AccountCandidate) []string {
	out := make([]string, 0, len(accounts))
	for _, account := range accounts {
		out = append(out, account.ID)
	}
	return out
}

// exhaustDispatchFailedAccountID 把单个账号加入请求级耗尽集。
func (l *v1DispatchLoop) exhaustDispatchFailedAccountID(accountID string) {
	if accountID == "" {
		return
	}
	if l.exhaustedAccounts == nil {
		l.exhaustedAccounts = make(map[string]struct{})
	}
	l.exhaustedAccounts[accountID] = struct{}{}
}

// renderDispatchExhaustedWithMessage 渲染速度优先耗尽的固定 503 契约
// （Node UpstreamAttemptError transportFailureKind=timeout 的顶层 catch）。
func (l *v1DispatchLoop) renderDispatchExhaustedWithMessage(ctx context.Context, message, accountID, accountName, failureReason string) {
	l.c.observability.Logger().Warn("gateway_dispatch_exhausted", map[string]any{
		"event":                  "gateway_dispatch_exhausted",
		"traceId":                l.traceID,
		"failureReason":          failureReason,
		"lastAttemptAccountId":   accountID,
		"lastAttemptAccountName": accountName,
		"endpoint":               l.current.UsageContext.Endpoint,
		"apiKeyId":               l.current.UsageContext.APIKeyID,
		"groupId":                l.current.UsageContext.GroupID,
		"trafficSource":          l.current.UsageContext.TrafficSource,
	}, "网关上游调度已耗尽")
	l.confirmClientIPAccountAvoidanceAfterFinalFailure(ctx, l.current, "gateway_failure_response")
	l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
		Req:          l.req,
		Res:          l.res,
		AuditCapture: l.auditCapture,
		UsageContext: l.current.UsageContext,
		StartedAt:    l.startedAt,
		StatusCode:   http.StatusServiceUnavailable,
		ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(
			"上游暂时不可用，请重试", "service_unavailable", gatewaypreauth.GatewayStreamClientRetryErrorCode),
		Audit: gatewaypreauth.FailureAudit{
			Outcome:      gatewaypreauth.AuditOutcomeUpstreamFailed,
			ErrorPhase:   "dispatch",
			ErrorCode:    gatewaypreauth.GatewayStreamClientRetryErrorCode,
			ErrorMessage: message,
		},
		RecordUsage:  boolPtr(false),
		FailureScope: "upstream",
	})
}

// settleHotQualityTerminal 镜像 Node routes.ts:1841-1860 响应体处理完成后的
// 统一热质量终态结算点（BUG-0241：链面消费引擎经 UpstreamDispatchResult 带出的
// HotQualityAttempt 句柄；留档收口批次放开 AlreadyFinalized 渲染族与
// RetryUpstream 响应期重试族的结算，分派对齐 Node 五臂）：
//   - 响应期重试族（RetryUpstream：response_inspection / pre_commit 等 2xx
//     提交前校验失败被重试，不经 attemptoutcomes 两条引擎失败路径）→
//     upstream_response_failure / none / upstream_response；其中用户配置的
//     响应检查策略（configured_response_policy，Node 的
//     explicitUserPolicyRetry）→ explicit_policy_failure / account /
//     explicit_policy；重试轮次是新的 attempt 与新 lifecycle（attemptId 含
//     attemptIndex，Node 同构），本 attempt 以诊断失败终态收口；
//   - AlreadyFinalized 渲染族的传输失败（TransportFailure.Kind）→
//     timeout / read_interruption / transport_failure，failureScope
//     protocol_model、source gateway_transport（Node
//     hotQualityOutcomeForTransportFailure）；
//   - AlreadyFinalized 渲染族的本地失败/下游冲突（无 TransportFailure）→
//     unknown / none / request_lifecycle（Node neutral /
//     requestLocalProtocolFailure 臂）；
//   - 协议验证成功（ProtocolValidatedSuccess 隐含 2xx + 校验通过 + 非透传
//     失败）→ completed_response / none / request_lifecycle；
//   - 未验证但完整转发的响应（非 2xx 透传 / 校验未过的转发）→
//     upstream_response_failure / none / upstream_response。
//
// 引擎失败路径的重试（非 2xx 失败响应 / 传输错误）已在 attemptoutcomes.go
// 两条失败路径（:163/:347）结算，本函数不与其重叠（lifecycle terminalOnce
// 幂等，首个结算生效）；载荷统一携带显式首字样本 FirstTokenMs（Node 的
// firstByteMs 对所有 outcomeClass 臂统一求值）。句柄 nil（引擎未装配热质量
// 工厂）时为中性 no-op。
func (l *v1DispatchLoop) settleHotQualityTerminal(
	ctx context.Context,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) {
	if dispatched.HotQualityAttempt == nil {
		return
	}
	terminal := gatewaydispatch.HotQualityTerminal{
		OutcomeClass: gatewaydispatch.HotQualityOutcomeUpstreamResponseFailure,
		FailureScope: "none",
		Source:       "upstream_response",
	}
	switch {
	case handling.RetryUpstream && isExplicitPolicyRetry(handling):
		terminal = gatewaydispatch.HotQualityTerminal{
			OutcomeClass: gatewaydispatch.HotQualityOutcomeExplicitPolicyFailure,
			FailureScope: "account",
			Source:       "explicit_policy",
		}
	case handling.RetryUpstream:
		// response_inspection（非用户策略）/ pre_commit_stream_failure 等
		// 响应期重试的当前 attempt 诊断终态。
	case handling.ErrorCode == gatewayresponse.UpstreamStreamAbnormalEOFCode ||
		handling.ErrorCode == gatewayresponse.UpstreamStreamEmptyCompletionCode:
		// 流异常终局失败（设计 §3.2.2）与上游空完成失败（设计 §3.2.3 v2.3）：
		// 热质量终态归上游响应面（upstream_response_failure / none /
		// upstream_response），提交前换号与提交后断开两形态一致；AlreadyFinalized
		// 渲染族的 unknown / request_lifecycle 臂不适用于该失败族（它有明确的上游
		// 归因），显式分支保持缺省终态。
	case handling.TransportFailure != nil:
		terminal = gatewaydispatch.HotQualityTerminal{
			OutcomeClass: transportFailureOutcomeClass(handling.TransportFailure.Kind),
			FailureScope: "protocol_model",
			Source:       "gateway_transport",
		}
	case handling.AlreadyFinalized || handling.GatewayLocalFailure:
		// 本地渲染族（网关本地失败 / 下游冲突 / neutral 终止）。
		terminal = gatewaydispatch.HotQualityTerminal{
			OutcomeClass: gatewaydispatch.HotQualityOutcomeUnknown,
			FailureScope: "none",
			Source:       "request_lifecycle",
		}
	case handling.ProtocolValidatedSuccess:
		terminal = gatewaydispatch.HotQualityTerminal{
			OutcomeClass: gatewaydispatch.HotQualityOutcomeCompletedResponse,
			FailureScope: "none",
			Source:       "request_lifecycle",
		}
	}
	if handling.FirstTokenMs != nil {
		value := float64(*handling.FirstTokenMs)
		terminal.FirstByteMs = &value
	}
	dispatched.HotQualityAttempt.RecordTerminal(ctx, terminal)
}

// isExplicitPolicyRetry 识别用户配置的响应检查策略触发的重试（Node
// routes.ts 的 explicitUserPolicyRetry）。判定载体是响应层决策的
// ReplayAuthority：用户配置策略（account/management 来源）被授予
// explicit_user_policy，系统默认策略授予 system_default_retry_next_account
// ——原先按 Reason == "configured_response_policy" 判定会把系统默认策略的
// 重试也计成显式策略失败（BUG-0267 判定差登记；影响面仅热质量
// outcomeClass/failureScope）。非空 ReplayAuthority 只由响应检查决策产生，
// 无需再叠加 RetryReason 前置条件。
func isExplicitPolicyRetry(handling gatewayresponse.UpstreamResponseHandlingResult) bool {
	return handling.RetryUpstream &&
		handling.ResponseInspection != nil &&
		handling.ResponseInspection.ReplayAuthority == "explicit_user_policy"
}

// transportFailureOutcomeClass mirrors hotQualityOutcomeForTransportFailure
// （Node routes.ts:2747-2749）：timeout→timeout、read_incomplete→
// read_interruption、其余→transport_failure。
func transportFailureOutcomeClass(kind string) string {
	switch kind {
	case "timeout":
		return gatewaydispatch.HotQualityOutcomeTimeout
	case "read_incomplete":
		return gatewaydispatch.HotQualityOutcomeReadInterruption
	default:
		return gatewaydispatch.HotQualityOutcomeTransportFailure
	}
}

// settleSuccessSideEffects 执行响应轮终局（!RetryUpstream，成功或已终态失败）
// 的结算序列；成功侧清理另由 settleSuccessDeliverySideEffects 按完整交付门控。
// BUG-0377 P3-6 窗口收敛：租约相关确认（锁复位 + 半开确认）与随后的租约
// 释放排在所有其他结算之前——锁复位 UPDATE 自身清空行上 lease_id，是并发
// 同账户重试 AcquireRetryLease 的阻塞终点；热质量、速度优先、来源避让、
// Key 确认、亲和写回等 IO 若排在前面，都会延长租约在持窗口（P3-6 复审项）。
// 其余结算只消费 dispatched/current/handling 上下文，不依赖行上租约；其中
// Node 全序里 Key 成功记录（routes.ts:2476）、热质量终态（:1841）与速度优先
// 观测（:2394-2455）先于锁复位（:2482），Go 把它们后置是窗口收敛的有意取舍
// （与锁/租约无数据依赖，非全序同构）。本函数之前已执行的 post-verdict
// circuit/keyModel 结算（Node :1780-1877）仍留在窗口内，属固定成本。
func (l *v1DispatchLoop) settleSuccessSideEffects(
	ctx context.Context,
	current *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
	releaseLeases func(),
) {
	l.confirmLeaseBoundSuccessSideEffects(dispatched, handling)
	releaseLeases()
	// routes.ts:1841-1860: the unified hot-quality terminal settlement
	// （BUG-0241）：completed_response on protocol-validated success（含显式
	// 首字样本）/ upstream_response_failure on the diagnostic forwarded response。
	l.settleHotQualityTerminal(ctx, dispatched, handling)
	// routes.ts:2393-2455: the speed-first response observation（slow/success
	// sampling）runs once the response completed without a server-retry verdict。
	l.observeSpeedFirstResponseOutcome(ctx, current, dispatched, handling)
	// 成功侧清理（来源避让确认/上游桶恢复）只对完整交付生效，终态失败不清理
	// （T362/T363 复审 A-1）。
	l.settleSuccessDeliverySideEffects(ctx, current, dispatched, handling)
	// routes.ts:2478-2486: the final protocol oracle confirms the pending
	// sibling Key failures + the winning Key success（D-111）。
	l.confirmProtocolSuccessSideEffects(ctx, dispatched, handling)
}

// settleSuccessDeliverySideEffects 执行完整交付后的成功侧清理（T362/T363 复审
// A-1）：终态失败（AlreadyFinalized，含已提交流读取中断 / 非流式 502 body
// 失败）、传输中断与本地失败都不算成功，不能清除获胜账户的 IP 回避或上游桶；
// 完整 2xx + 业务错误透传仍是完整 framing，进入本函数（上游桶是否清理由
// recordProxyHealthUpstreamSuccess 按响应状态过滤）。成功 IO 使用 WithoutCancel：
// 客户端交付后立即断开不应让 Redis 清理失败（复审 B-1）。
func (l *v1DispatchLoop) settleSuccessDeliverySideEffects(
	ctx context.Context,
	current *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) {
	if !responseHandlingDeliveredComplete(handling, dispatched.Response != nil && dispatched.Response.OK()) {
		return
	}
	successCtx := context.WithoutCancel(ctx)
	// B2 成功侧来源避让确认（调度慢失败直切与墙钟收尾修复设计 §3，2026-12-15
	// 裁决）：清除获胜账户已有的避让记录，并确认其余待确认失败；获胜账户自身
	// 早先的失败被成功交付取信，不再计入来源回避。
	l.confirmClientIPAccountAvoidanceAfterSuccess(successCtx, current, dispatched.Account.ID)
	// T363/F1：完整成功交付清理同账号上游桶运行态（baseUrl / provider）；显式
	// 策略期限由服务侧保护，诊断转发失败与诊断流量不清理。
	l.recordProxyHealthUpstreamSuccess(successCtx, current, dispatched, handling)
}

// responseHandlingDeliveredComplete 判定响应轮是否完整交付到客户端（T362/T363
// 复审 A-1）：AlreadyFinalized 终态失败（含已提交流读取中断、非流式 502 body
// 失败）、重试裁决、传输中断、网关本地失败与完整非 2xx 终态都不算成功；完整
// 2xx + 业务错误透传仍是完整 framing，算交付（上游桶是否清理另行按响应状态
// 过滤）。ErrorPayload-only 的协议失败（如 204/205 空体）没有 AlreadyFinalized
// 标记，但后续会渲染 502，同样不是成功交付（T373）。
func responseHandlingDeliveredComplete(handling gatewayresponse.UpstreamResponseHandlingResult, upstreamOK bool) bool {
	if !upstreamOK {
		return false
	}
	if handling.RetryUpstream || handling.TransportFailure != nil || handling.GatewayLocalFailure {
		return false
	}
	// AlreadyFinalized 只表示「终态已写入下游」，不是失败标志：媒体任务创建
	// 成功同样以终端响应返回（ProtocolValidatedSuccess=true）。终态协议失败/
	// 502/本地失败（ProtocolValidatedSuccess=false）不清理成功侧状态。
	if handling.AlreadyFinalized {
		return handling.ProtocolValidatedSuccess
	}
	// 2xx 业务错误透传（PassthroughUpstreamFailure）仍是完整 framing；非透传的
	// upstream_protocol_failure 会由 finalize 渲染为 502，不算成功交付。
	if responseHandlingErrorPayloadProtocolFailure(handling) {
		return false
	}
	return true
}

// responseHandlingErrorPayloadProtocolFailure 判定 ErrorPayload-only 协议失败
// （如 204/205 空体）：没有 AlreadyFinalized 标记，但后续会渲染 502，既不是
// 成功交付，也属于请求的最终失败出口（T373/T372 复审）。
func responseHandlingErrorPayloadProtocolFailure(handling gatewayresponse.UpstreamResponseHandlingResult) bool {
	return !handling.PassthroughUpstreamFailure && handling.ErrorPayload.Code == "upstream_protocol_failure"
}

// confirmLeaseBoundSuccessSideEffects 执行必须「租约仍在行上」的成功确认：
// ENGAGED 锁复位（Node routes.ts:2481-2483 completeAccountLockSuccessAsync）
// 与半开探测成功确认（Node :2484 confirmHalfOpenSuccess）。与
// confirmProtocolSuccessSideEffects 拆开是为了让响应轮在租约相关确认完成后
// 立即释放租约（BUG-0377 P3-6 收敛）：CompleteSuccessAsync 的 observation
// 租约围栏要求行上租约仍是本请求的租约，释放必须晚于本函数；本函数只含两个
// 幂等确认（once/leaseID 幂等、失败只告警），不依赖其余成功结算。
func (l *v1DispatchLoop) confirmLeaseBoundSuccessSideEffects(dispatched gatewaydispatch.UpstreamDispatchResult, handling gatewayresponse.UpstreamResponseHandlingResult) {
	if !handling.ProtocolValidatedSuccess {
		return
	}
	// 成功侧结算：把 ENGAGED 锁复位为 LOCKED_IDLE
	// 与 Node routes.ts:2481-2483 completeAccountLockSuccessAsync 行为一致。
	if dispatched.ConfirmAccountLockSuccess != nil {
		if err := dispatched.ConfirmAccountLockSuccess(); err != nil {
			l.c.observability.Logger().Warn("gateway_account_lock_success_settlement_failed", map[string]any{
				"event":     "gateway_account_lock_success_settlement_failed",
				"traceId":   l.traceID,
				"accountId": dispatched.Account.ID,
				"error":     err.Error(),
			}, "账户锁成功结算未完成")
		}
	}
	// 半开探测的成功确认（Node routes.ts:2484 confirmHalfOpenSuccess）：
	// 引擎对 gateway 流量的回调受 automaticAccountStateMutationAllowed 门
	// 约束（探针流量 only），此处对齐 Node 调用形态——回调为 nil 或 no-op
	// 时自然无害，协议成功即释放半开租约的成功语义不再依赖 finally 兜底。
	if dispatched.ConfirmHalfOpenSuccess != nil {
		dispatched.ConfirmHalfOpenSuccess()
	}
}

// confirmProtocolSuccessSideEffects 镜像 routes.ts:2478-2486 的最终协议
// 成功结算。原挂起同账户 Key 轮转失败确认（ConfirmSameAccountApiKeyFailures）、
// 胜出 Key 成功记录（ConfirmAccountAPIKeySuccess）与 Key 指纹会话黏性写回
// （ConfirmSessionApiKeyFingerprint）已随账户内多 Key 机制退役删除。
// 结算错误不改写已提交的下游响应（Node 顶层 catch 同样只记日志）。
func (l *v1DispatchLoop) confirmProtocolSuccessSideEffects(ctx context.Context, dispatched gatewaydispatch.UpstreamDispatchResult, handling gatewayresponse.UpstreamResponseHandlingResult) {
	if !handling.ProtocolValidatedSuccess {
		return
	}
	// 组级会话亲和（策略路由分组会话亲和设计 §5）：最终协议成功把最终成功派发
	// 账户所属分组写回/创建组绑定；写回顺序固定为组 → 账户，本句柄最先
	// 消费。nil = 无组亲和键（范围外）/ 端口未装配。
	if dispatched.ConfirmGroupAffinity != nil {
		dispatched.ConfirmGroupAffinity()
	}
	// 账户亲和同层 latch（设计 §5.5）：最终协议成功刷新 30 分钟 lease；owner
	// 变化且本请求容量拒绝 + 同层时 CAS 重绑到成功账户。组 → 账户顺序；
	// 失败只告警，不改写已完成响应。
	if dispatched.ConfirmSessionAffinityRebind != nil {
		dispatched.ConfirmSessionAffinityRebind()
	}
	// 会话名额（P1）：账户重绑后写入成功账户名额并释放旧名额；失败只告警。
	if dispatched.ConfirmSessionAffinitySlot != nil {
		dispatched.ConfirmSessionAffinitySlot()
	}
}

// ---------------------------------------------------------------------------
// BUG-0267 post-verdict 结算块（Node routes.ts:1780-1877 + :2509-2521）
// ---------------------------------------------------------------------------

// postVerdictCircuitAttempt 是 post-verdict 结算块消费的熔断尝试句柄面
// （生产为引擎带出的 *gatewaycircuit.Attempt，UpstreamDispatchResult 字段的
// 方法子集；测试注入计数闭包）。方法语义与 gatewaycircuit.Attempt 一致。
type postVerdictCircuitAttempt interface {
	IsConfirmation() bool
	ReportTransportFailure(ctx context.Context, failure gatewaycircuit.TransportFailure) (gatewaycircuit.FailureDecision, error)
	ReportFramingComplete(ctx context.Context) (*gatewaycircuit.MutationResult, error)
	ReportUnknown(ctx context.Context) (*gatewaycircuit.MutationResult, error)
}

// postVerdictKeyModelAttempt 是 post-verdict 结算块消费的 key-model 尝试
// 句柄面（生产为 *gatewayaccounteffects.GatewayKeyModelAttempt 的方法子集；
// 测试注入计数闭包）。Report 族是 terminalOnce 幂等结算（首个终态生效）。
type postVerdictKeyModelAttempt interface {
	ReportCompleteSuccess(ctx context.Context) error
	ReportUpstreamNotComplete(ctx context.Context) error
	ReportUnknown(ctx context.Context) error
}

// postVerdictAccountLockFailureRecorder 是账户锁失败记录的消费面（生产为
// gatewaydispatch.AccountLocks 的方法子集；测试注入计数闭包）。
type postVerdictAccountLockFailureRecorder interface {
	RecordFailureAsync(ctx context.Context, accountID, reason string, observation *gatewaydispatch.AccountLockObservation) error
}

// postVerdictClassification 承载 Node routes.ts:1750-1803 判定变量组的 Go 投影。
type postVerdictClassification struct {
	neutralSchedulingTermination bool
	hardFirstByteCutover         bool
	transportFailure             *gatewayresponse.StreamTransportFailure
	explicitUserPolicyRetry      bool
	requestLocalProtocolFailure  bool
	protocolValidatedSuccess     bool
	// upstreamStreamAbnormalEOF 标记流异常终局失败（error_code =
	// upstream_stream_abnormal_eof，流式提交边界受限重放与异常终局处置设计
	// §3.2.2）：circuit ReportUnknown（中性臂，不进 ReportFramingComplete——
	// 干净 EOF 非 transport 失败，传输/opaque 分离契约保持，也不再当治愈证据）；
	// 账户锁 RecordFailureAsync('upstream_stream_abnormal_eof') 计入失败统计
	//（不直接熔断，阈值由既有机制管）；keyModel 维持默认臂
	// ReportUpstreamNotComplete（ProtocolValidatedSuccess=false 既有落点）。
	upstreamStreamAbnormalEOF bool
	// upstreamStreamEmptyCompletion 标记上游空完成失败（error_code =
	// upstream_stream_empty_completion，同设计 §3.2.3 v2.3 增量）：归因三面与
	// upstreamStreamAbnormalEOF 同构——circuit ReportUnknown、账户锁按本码
	// RecordFailureAsync、keyModel 默认臂、热质量 upstream_response_failure。
	upstreamStreamEmptyCompletion bool
}

// classifyPostVerdictOutcome 对齐 Node routes.ts:1750-1803 的判定组。字段映射：
//   - responseRetryUpstream / responseErrorCode → handling.RetryUpstream /
//     handling.ErrorCode；neutralRequestWallTermination（:1752）→ ErrorCode 等于
//     gateway_request_wall_budget_exhausted（GatewayRequestWallBudgetExhaustedCode）；
//     gatewayLocalFailure（:1753）→ handling.GatewayLocalFailure；
//   - normalRouteFirstByteCutover（:1754-1756，Node 是 retryUpstream &&
//     retryReason==='normal_route_first_byte_timeout'）→ Go 响应面把同一场景
//     编码为 handling.FirstByteDeadlineCutover（chain_v1.go 的 cutover verdict
//     构造点），limiting factor 取尝试级 dispatched.NormalRouteFirstByteDeadline；
//   - hard/neutral cutover 按 limitingFactor 划分（:1768-1775）：
//     configured / wall_precommit → neutral（调度决策，网关主动停读仍在存活的
//     响应——既非传输失败也非帧完成证据）；lane_timeout / uncommitted_attempt
//     → hard（合成 {kind:'timeout', reason} 传输失败，:1781-1787）；
//   - transportFailure 三元（:1777-1790）：neutral → nil；hard → 原生
//     TransportFailure 或合成 timeout；其余（非 neutral cutover）→ 原生
//     TransportFailure（含 nil）。
//   - BUG-0289 增补：codex 加密上下文清理重放轮（RetryReason =
//     StreamServerRetryCodexEncryptedContentRecovery）并入 neutral
//     （网关主动的同账户 body 变体重放，非传输失败也非帧完成证据）。
//   - 流式提交边界受限重放与异常终局处置设计 §3.2.2 增补：error_code =
//     upstream_stream_abnormal_eof（提交前换号与提交后断开两形态共用）→
//     upstreamStreamAbnormalEOF，失败归因三面见该字段注释；§3.2.3 v2.3 增补：
//     error_code = upstream_stream_empty_completion（上游空完成）→
//     upstreamStreamEmptyCompletion，归因三面同构。
func classifyPostVerdictOutcome(
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) postVerdictClassification {
	neutralRequestWallTermination := handling.ErrorCode == gatewayresponse.GatewayRequestWallBudgetExhaustedCode
	gatewayLocalFailure := handling.GatewayLocalFailure
	normalRouteFirstByteCutover := handling.FirstByteDeadlineCutover
	// BUG-0289：codex 加密上下文清理重放轮是网关主动发起的请求体变体重放
	//（同账户、body 去加密上下文），本 attempt 的失败是"加密上下文被拒"的
	// 确定性上游拒绝，既非传输失败、也非帧完成治愈证据——归入中性
	// （circuit ReportUnknown / keyModel ReportUnknown / 账户锁不记失败），
	// 与既有注释表口径一致；不得落入 transportFailure==nil 的
	// ReportFramingComplete 臂把 SUSPECT 推进 RECOVERING。
	codexEncryptedContentRecoveryRetry := handling.RetryUpstream &&
		handling.RetryReason == gatewayresponse.StreamServerRetryCodexEncryptedContentRecovery
	limitingFactor := ""
	if dispatched.NormalRouteFirstByteDeadline != nil {
		limitingFactor = dispatched.NormalRouteFirstByteDeadline.LimitingFactor
	}
	neutralNormalRouteFirstByteCutover := normalRouteFirstByteCutover &&
		(limitingFactor == gatewayrouting.FirstByteLimitingFactorConfigured ||
			limitingFactor == gatewayrouting.FirstByteLimitingFactorWallPrecommit)
	hardNormalRouteFirstByteCutover := normalRouteFirstByteCutover &&
		(limitingFactor == gatewayrouting.FirstByteLimitingFactorLaneTimeout ||
			limitingFactor == gatewayrouting.FirstByteLimitingFactorUncommittedAttempt)
	neutralSchedulingTermination := neutralRequestWallTermination || neutralNormalRouteFirstByteCutover || gatewayLocalFailure ||
		codexEncryptedContentRecoveryRetry
	var transportFailure *gatewayresponse.StreamTransportFailure
	switch {
	case neutralSchedulingTermination:
		// A configured speed-first deadline is a scheduling decision. The
		// gateway deliberately stopped reading this otherwise-live response,
		// so it is neither transport-failure nor framing-complete evidence.
		transportFailure = nil
	case hardNormalRouteFirstByteCutover:
		if handling.TransportFailure != nil {
			transportFailure = handling.TransportFailure
		} else {
			reason := handling.Message
			if reason == "" {
				reason = "普通路由首字硬截止已到达"
			}
			transportFailure = &gatewayresponse.StreamTransportFailure{Kind: "timeout", Reason: reason}
		}
	case handling.TransportFailure != nil:
		transportFailure = handling.TransportFailure
	}
	// explicitUserPolicyRetry（:1791-1796）：Node 判 responseInspection.
	// replayAuthority === 'explicit_user_policy'（注意区别于热质量结算用的
	// isExplicitPolicyRetry 的 Reason 字段——ReplayAuthority 还要求决策携带
	// 账户切换语义，是它的真子集）。
	explicitUserPolicyRetry := handling.RetryUpstream &&
		handling.RetryReason == gatewayresponse.StreamServerRetryResponseInspection &&
		handling.ResponseInspection != nil &&
		handling.ResponseInspection.ReplayAuthority == "explicit_user_policy"
	requestLocalProtocolFailure := handling.RetryUpstream &&
		handling.RetryReason == gatewayresponse.StreamServerRetryUpstreamProtocolFailure
	protocolValidatedSuccess := !handling.RetryUpstream && handling.ProtocolValidatedSuccess
	return postVerdictClassification{
		neutralSchedulingTermination: neutralSchedulingTermination,
		hardFirstByteCutover:         hardNormalRouteFirstByteCutover,
		transportFailure:             transportFailure,
		explicitUserPolicyRetry:      explicitUserPolicyRetry,
		requestLocalProtocolFailure:  requestLocalProtocolFailure,
		protocolValidatedSuccess:     protocolValidatedSuccess,
		upstreamStreamAbnormalEOF:    handling.ErrorCode == gatewayresponse.UpstreamStreamAbnormalEOFCode,
		upstreamStreamEmptyCompletion: handling.ErrorCode ==
			gatewayresponse.UpstreamStreamEmptyCompletionCode,
	}
}

// settlePostVerdictUpstreamAttempts 镜像 Node routes.ts:1780-1877 的 post-verdict
// 结算块（结算错误只记日志不改写已提交的下游，与 confirmProtocolSuccess
// SideEffects 同风格）。三类消费者的分类表（Node :1813-1823 / :1839-1848 /
// :1865-1876）：
//
//	circuit  = transportFailure 且未中止且非 downstream_connection_closed →
//	           ReportTransportFailure(kind, reason)；neutral → ReportUnknown；
//	           其余非 transportFailure → ReportFramingComplete；transportFailure
//	           但已中止/下游关闭 → 不结算（兜底 defer 以 unknown 收口，对齐
//	           Node 同形态下 circuitDecision undefined 且第二支不触发）；
//	           BUG-0289：codex 加密上下文清理重放轮并入 neutral（ReportUnknown），
//	           不计治愈证据；upstream_stream_abnormal_eof（流式提交边界受限
//	           重放与异常终局处置设计 §3.2.2）与 upstream_stream_empty_completion
//	           （同设计 §3.2.3 v2.3）同走 ReportUnknown 中性臂；
//	keyModel = neutral || requestLocalProtocolFailure || explicitUserPolicyRetry
//	           → ReportUnknown；protocolValidatedSuccess → ReportCompleteSuccess；
//	           其余（含 upstream_stream_abnormal_eof /
//	           upstream_stream_empty_completion）→ ReportUpstreamNotComplete；
//	账户锁   = transportFailure 且未中止且非 downstream_connection_closed 且
//	           !neutral 且 !requestLocalProtocolFailure 且 !hardCutover →
//	           RecordFailureAsync('upstream_body_transport_failure')；
//	           upstream_stream_abnormal_eof / upstream_stream_empty_completion
//	           且未中止且非 downstream_connection_closed →
//	           RecordFailureAsync(各自 error_code)。
//
// 与 Node 的顺序偏差（无行为耦合，各消费者独立记账）：Node 先锁记录（:1813）
// 再 circuit transport-failure（:1839）；Go 本块整体在 settleHotQualityTerminal
// 之后执行。cutover 分支内本块先于 BUG-0241 的 hotQuality timeout 终态执行
// （Node :1841 在 :1865 前），hotQuality 与 circuit/keyModel 为独立句柄。
func (l *v1DispatchLoop) settlePostVerdictUpstreamAttempts(
	ctx context.Context,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
	circuitAttempt postVerdictCircuitAttempt,
	keyModelAttempt postVerdictKeyModelAttempt,
	lockRecorder postVerdictAccountLockFailureRecorder,
) {
	class := classifyPostVerdictOutcome(dispatched, handling)
	aborted := ctx.Err() != nil
	downstreamClosed := handling.ErrorCode == "downstream_connection_closed"

	// 账户锁失败侧（Node :1813-1823）：accountLockTrafficEnabled 与引擎同源
	//（TrafficSource == gateway，即链面传给引擎的 AccountStateMutationEnabled）。
	if class.transportFailure != nil && !aborted && !downstreamClosed &&
		!class.neutralSchedulingTermination && !class.requestLocalProtocolFailure && !class.hardFirstByteCutover &&
		lockRecorder != nil &&
		l.current != nil && l.current.UsageContext.TrafficSource == gatewayTrafficSource {
		if err := lockRecorder.RecordFailureAsync(ctx, dispatched.Account.ID, "upstream_body_transport_failure", dispatched.AccountLockObservation); err != nil {
			l.c.observability.Logger().Warn("gateway_account_lock_failure_record_failed", map[string]any{
				"event":     "gateway_account_lock_failure_record_failed",
				"traceId":   l.traceID,
				"accountId": dispatched.Account.ID,
				"error":     err.Error(),
			}, "响应期传输失败的账户锁失败记录未完成")
		}
	}
	// 流异常终局失败侧（设计 §3.2.2）与上游空完成失败侧（设计 §3.2.3 v2.3）：
	// RecordFailureAsync 按各自 error_code 归因计入失败统计（不直接熔断，阈值
	// 由既有机制管），修正「断流被记为治愈证据」的记账倒挂。
	structuralStreamFailure := class.upstreamStreamAbnormalEOF || class.upstreamStreamEmptyCompletion
	structuralFailureReason := gatewayresponse.UpstreamStreamAbnormalEOFCode
	if class.upstreamStreamEmptyCompletion {
		structuralFailureReason = gatewayresponse.UpstreamStreamEmptyCompletionCode
	}
	if structuralStreamFailure && !aborted && !downstreamClosed &&
		lockRecorder != nil &&
		l.current != nil && l.current.UsageContext.TrafficSource == gatewayTrafficSource {
		if err := lockRecorder.RecordFailureAsync(ctx, dispatched.Account.ID, structuralFailureReason, dispatched.AccountLockObservation); err != nil {
			l.c.observability.Logger().Warn("gateway_account_lock_failure_record_failed", map[string]any{
				"event":     "gateway_account_lock_failure_record_failed",
				"traceId":   l.traceID,
				"accountId": dispatched.Account.ID,
				"error":     err.Error(),
			}, "流异常终局失败的账户锁失败记录未完成")
		}
	}

	// circuit 结算（Node :1839-1848 + :1865-1869）。upstream_stream_abnormal_eof
	// 与 upstream_stream_empty_completion（设计 §3.2.3 v2.3）走中性臂
	// ReportUnknown（设计 §3.2.2：干净 EOF 非 transport 失败，不进
	// ReportTransportFailure；也不得落入 transportFailure==nil 的
	// ReportFramingComplete 治愈证据臂，BUG-0289 注释口径同源）。
	if circuitAttempt != nil {
		if class.transportFailure != nil && !aborted && !downstreamClosed {
			if _, err := circuitAttempt.ReportTransportFailure(ctx, gatewaycircuit.TransportFailure{
				Kind:   class.transportFailure.Kind,
				Reason: class.transportFailure.Reason,
			}); err != nil {
				l.c.observability.Logger().Warn("gateway_account_circuit_transport_failure_report_failed", map[string]any{
					"event":     "gateway_account_circuit_transport_failure_report_failed",
					"traceId":   l.traceID,
					"accountId": dispatched.Account.ID,
					"error":     err.Error(),
				}, "账户熔断传输失败结算未完成")
			}
		} else if class.neutralSchedulingTermination || class.upstreamStreamAbnormalEOF || class.upstreamStreamEmptyCompletion {
			if _, err := circuitAttempt.ReportUnknown(ctx); err != nil {
				l.c.observability.Logger().Warn("gateway_account_circuit_unknown_report_failed", map[string]any{
					"event":     "gateway_account_circuit_unknown_report_failed",
					"traceId":   l.traceID,
					"accountId": dispatched.Account.ID,
					"error":     err.Error(),
				}, "账户熔断中性结算未完成")
			}
		} else if class.transportFailure == nil {
			if _, err := circuitAttempt.ReportFramingComplete(ctx); err != nil {
				l.c.observability.Logger().Warn("gateway_account_circuit_framing_complete_report_failed", map[string]any{
					"event":     "gateway_account_circuit_framing_complete_report_failed",
					"traceId":   l.traceID,
					"accountId": dispatched.Account.ID,
					"error":     err.Error(),
				}, "账户熔断帧完成结算未完成")
			}
		}
	}

	// keyModel 结算（Node :1870-1876）。
	if keyModelAttempt != nil {
		var err error
		switch {
		case class.neutralSchedulingTermination || class.requestLocalProtocolFailure || class.explicitUserPolicyRetry:
			err = keyModelAttempt.ReportUnknown(ctx)
		case class.protocolValidatedSuccess:
			err = keyModelAttempt.ReportCompleteSuccess(ctx)
		default:
			err = keyModelAttempt.ReportUpstreamNotComplete(ctx)
		}
		if err != nil {
			l.c.observability.Logger().Warn("gateway_key_model_attempt_report_failed", map[string]any{
				"event":     "gateway_key_model_attempt_report_failed",
				"traceId":   l.traceID,
				"accountId": dispatched.Account.ID,
				"error":     err.Error(),
			}, "key-model 尝试终态结算未完成")
		}
	}
}

// settleTransferredUpstreamAttemptsSafely 镜像 Node routes.ts:2509-2521 finally +
// :2649-2666 settleTransferredAccountCircuitAttemptSafely：引擎 OK 臂不再前置
// 结算（BUG-0267），句柄移交链面后，主结算块（settlePostVerdictUpstreamAttempts）
// 未覆盖的路径（panic、分支树早退）由本兜底收口。circuit 仅对 confirmation 尝试
// 结算（observer 尝试 no-op）；reportUnknown 重试首个 pin 定的终态意图——Go 的
// settleConfirmation 与 Node 同构（confirmationSettlementIntent 先到先得、二次
// 调用返回同一 memoized 结果，首个终态不被推翻），失败重试一次后告警留痕并
// 等待租约到期；keyModel 无条件 reportUnknown（terminalOnce 幂等，主结算已定
// 终态时为 no-op）。挂在响应轮闭包的 defer 上，即 Node 的 attempt 作用域终点。
func (l *v1DispatchLoop) settleTransferredUpstreamAttemptsSafely(
	ctx context.Context,
	accountID string,
	circuitAttempt postVerdictCircuitAttempt,
	keyModelAttempt postVerdictKeyModelAttempt,
) {
	if circuitAttempt != nil && circuitAttempt.IsConfirmation() {
		// 复审对齐：兜底结算用 WithoutCancel——请求 ctx 取消（客户端断开）时
		// 结算仍须落库释放租约（引擎侧同模式 business/gateway_dispatch），用
		// 原 ctx 会退到告警+租约到期，R2 的悬挂担忧在此路径复发。
		settleCtx := context.WithoutCancel(ctx)
		settled := false
		var lastErr error
		for retry := 0; retry < 2 && !settled; retry++ {
			if _, err := circuitAttempt.ReportUnknown(settleCtx); err != nil {
				lastErr = err
			} else {
				settled = true
			}
		}
		if !settled {
			l.c.observability.Logger().Warn("gateway_account_circuit_transferred_confirmation_settlement_failed", map[string]any{
				"event":     "gateway_account_circuit_transferred_confirmation_settlement_failed",
				"traceId":   l.traceID,
				"accountId": accountID,
				"error":     lastErr.Error(),
			}, "账户 confirmation 在上游处理结束后结算失败，保留原终态意图并等待租约到期")
		}
	}
	if keyModelAttempt != nil {
		_ = keyModelAttempt.ReportUnknown(context.WithoutCancel(ctx))
	}
}

// postVerdictCircuitHandle 把引擎带出的具体熔断句柄装箱为结算接口；nil 指针
// 保持接口 nil（typed nil 装箱陷阱见调用点注释）。
func postVerdictCircuitHandle(attempt *gatewaycircuit.Attempt) postVerdictCircuitAttempt {
	if attempt == nil {
		return nil
	}
	return attempt
}

// postVerdictKeyModelHandle 把引擎带出的具体 key-model 句柄装箱为结算接口；
// nil 指针保持接口 nil。
func postVerdictKeyModelHandle(attempt *gatewayaccounteffects.GatewayKeyModelAttempt) postVerdictKeyModelAttempt {
	if attempt == nil {
		return nil
	}
	return attempt
}

// fallbackOptions mirrors the option bag Node passes from the current
// preflight (routes.ts:597-607).
func (l *v1DispatchLoop) fallbackOptions(current *gatewaypreauth.DispatchContext) *gatewaypreauth.PreflightOptions {
	return &gatewaypreauth.PreflightOptions{
		TrafficSource:              gatewayTrafficSource,
		RequestLane:                current.RequestLane,
		ServerRetryBudget:          current.ServerRetryBudget,
		GatewayRequestWallBudget:   current.GatewayRequestWallBudget,
		RouteCoordinationBudget:    current.RouteCoordinationBudget,
		RequestAttemptTracker:      current.RequestAttemptTracker,
		DownstreamCommitState:      current.DownstreamCommitState,
		NormalRouteFirstByteConfig: current.NormalRouteFirstByteConfig,
		// 组级会话亲和（策略路由分组会话亲和设计 §4 关键点 2）：回退重入不重
		// 查组亲和，初始查询结果原样种子化供 DispatchContext 带出与写回消费。
		GroupAffinityKey: current.GroupAffinityKey,
	}
}

// confirmClientIPAccountAvoidanceAfterFinalFailure mirrors
// confirmCurrentClientIpAccountAvoidanceAfterFinalFailure (routes.ts:2690-2725):
// once the request failed back to the client, the tracker's pending account
// failures become client-IP avoidance entries immediately instead of waiting
// for the next request's success confirm. The tracker rides the DispatchContext
// (Node preflight.clientIpAccountAvoidanceTracker) and the avoidance service is
// the G05 factory the preauth service was assembled with.
func (l *v1DispatchLoop) confirmClientIPAccountAvoidanceAfterFinalFailure(ctx context.Context, context *gatewaypreauth.DispatchContext, reason string) {
	if gatewayusage.IsAccountDiagnosticTrafficSource(context.UsageContext.TrafficSource) {
		return
	}
	avoidance, _ := l.c.preauth.AccountAvoidance.(*gatewayclientip.Avoidance)
	tracker, _ := context.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	if avoidance == nil || tracker == nil {
		return
	}
	settings := context.ActiveGatewaySettings
	result, err := avoidance.ConfirmAfterFinalFailureAsync(ctx, tracker, &settings)
	if err != nil {
		// Node: a rejection here would abandon the terminal render and jump to
		// the finally block. Go keeps the terminal render (a failed avoidance
		// confirmation must not swallow the client exit) and logs instead.
		l.c.observability.Logger().Warn("gateway_client_ip_account_avoidance_confirm_failed", map[string]any{
			"event":  "gateway_client_ip_account_avoidance_confirm_failed",
			"reason": reason,
			"error":  err.Error(),
		}, "客户端 IP 级账号回避终态确认失败")
		return
	}
	if len(result.ConfirmedAccountIDs) == 0 {
		return
	}
	l.c.observability.Logger().Warn("gateway_client_ip_account_failure_confirmed_after_final_failure", map[string]any{
		"event":               "gateway_client_ip_account_failure_confirmed_after_final_failure",
		"reason":              reason,
		"confirmedAccountIds": result.ConfirmedAccountIDs,
		"systemAccountId":     context.UsageContext.SystemAccountID,
		"apiKeyId":            context.UsageContext.APIKeyID,
		"groupId":             context.UsageContext.GroupID,
		"clientIp":            context.UsageContext.ClientIP,
	}, "请求失败已返回客户端，客户端 IP 级账号回避状态已立即确认")
	l.auditCapture.AddGatewayMetadata("client_ip_account_avoidance_update", map[string]any{
		"reason":              reason,
		"confirmedAccountIds": result.ConfirmedAccountIDs,
	})
}

// clientIPAccountAvoidanceRememberFunc 从请求级来源避让 tracker 构造引擎失败
// 记账回调（调度慢失败直切与墙钟收尾修复设计 §3 B1）：探针/诊断流量与 tracker
// 缺席返回 nil（不记账，测试/内部派发同形）；闭包只写 PendingFailures，排序
// 仍由下一次请求的读侧消费。
func (l *v1DispatchLoop) clientIPAccountAvoidanceRememberFunc(current *gatewaypreauth.DispatchContext) func(accountID string, failure gatewayclientip.AccountFailure) {
	if l == nil || l.c == nil {
		return nil
	}
	return l.c.clientIPAccountAvoidanceRememberFunc(current)
}

func (c *gatewayChain) clientIPAccountAvoidanceRememberFunc(current *gatewaypreauth.DispatchContext) func(accountID string, failure gatewayclientip.AccountFailure) {
	if c == nil || c.preauth == nil || current == nil ||
		gatewayusage.IsAccountDiagnosticTrafficSource(current.UsageContext.TrafficSource) {
		return nil
	}
	avoidance, _ := c.preauth.AccountAvoidance.(*gatewayclientip.Avoidance)
	tracker, _ := current.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	if avoidance == nil || tracker == nil {
		return nil
	}
	return func(accountID string, failure gatewayclientip.AccountFailure) {
		avoidance.RememberPendingFailure(tracker, accountID, failure.AccountName, failure)
	}
}

// recordClientIPAccountTransportFailure 记录一次已证实的上游响应阶段传输失败
// （T370）：写入请求级来源待确认列表与共享上游桶（不确认）；诊断流量不记账。
func (c *gatewayChain) recordClientIPAccountTransportFailure(
	ctx context.Context,
	current *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	failure gatewayclientip.AccountFailure,
) {
	if c == nil || current == nil {
		return
	}
	if remember := c.clientIPAccountAvoidanceRememberFunc(current); remember != nil {
		remember(dispatched.Account.ID, failure)
	}
	if !gatewayusage.IsAccountDiagnosticTrafficSource(current.UsageContext.TrafficSource) &&
		c.engine != nil && c.engine.ProxyHealth != nil {
		if err := c.engine.ProxyHealth.RecordUpstreamFailureAsync(ctx, dispatched.Account, "upstream_transport_failure"); err != nil {
			if c.observability != nil {
				c.observability.Logger().Warn("gateway_upstream_bucket_failure_record_failed", map[string]any{
					"traceId":   current.UsageContext.TraceID,
					"accountId": dispatched.Account.ID,
				}, "上游传输失败写入共享桶失败")
			}
		}
	}
}

// settleTerminalResponseClientIPAvoidance 是已终态响应（!RetryUpstream）的
// 来源回避结算唯一入口（T362/T363 复审 A-2、T372）：
//   - downstream_connection_closed（客户端取消/下游断开）：不确认待提交失败，
//     显式丢弃并留痕，与派发 abort 同语义；
//   - 真实已终态流式传输失败：补记来源避让与共享上游桶并随最终失败确认；
//   - 其余已终结协议失败/502/本地失败（含墙钟 503 已写出）：确认待提交失败，
//     不清理成功侧状态。
//
// 客户端中止只通过可识别 ErrorCode 判定，不用裸 ctx.Err()，避免墙钟 503 已写出
// 时因请求上下文取消而漏确认。
func (l *v1DispatchLoop) settleTerminalResponseClientIPAvoidance(
	ctx context.Context,
	current *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) {
	upstreamOK := dispatched.Response != nil && dispatched.Response.OK()
	if !handling.AlreadyFinalized {
		// ErrorPayload-only 协议失败（如 204/205 空体）与完整非 2xx 终态没有
		// AlreadyFinalized 标记，但都属于本请求的最终失败出口：确认既有待提交
		// 来源失败，避免非 2xx 漏确认或落入成功侧清理（T372 复审）。
		if responseHandlingErrorPayloadProtocolFailure(handling) || !upstreamOK {
			l.confirmClientIPAccountAvoidanceAfterFinalFailure(context.WithoutCancel(ctx), current, "terminal_response_failure")
		}
		return
	}
	if handling.ErrorCode == "downstream_connection_closed" {
		l.discardClientIPAccountAvoidancePending(current, "downstream_connection_closed")
		return
	}
	if handling.TransportFailure != nil && !handling.GatewayLocalFailure {
		l.settleTerminalStreamTransportFailure(ctx, current, dispatched, handling)
		return
	}
	if handling.ProtocolValidatedSuccess && upstreamOK {
		return
	}
	l.confirmClientIPAccountAvoidanceAfterFinalFailure(context.WithoutCancel(ctx), current, "terminal_response_failure")
}

// discardClientIPAccountAvoidancePending 显式丢弃请求级待确认来源失败（T372）：
// 客户端取消/下游断开、dispatched abort 或 writableEnded 早退时请求不会再有成功
// 或最终失败结算，待确认 transport failure 不确认、不推进来源回避计数；仅在有
// 丢弃项时记录日志与审计元数据。
func (l *v1DispatchLoop) discardClientIPAccountAvoidancePending(context *gatewaypreauth.DispatchContext, reason string) {
	if l == nil || l.c == nil || l.c.preauth == nil || context == nil {
		return
	}
	if gatewayusage.IsAccountDiagnosticTrafficSource(context.UsageContext.TrafficSource) {
		return
	}
	avoidance, _ := l.c.preauth.AccountAvoidance.(*gatewayclientip.Avoidance)
	tracker, _ := context.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	if avoidance == nil || tracker == nil {
		return
	}
	discarded := avoidance.DiscardPendingFailures(tracker)
	if len(discarded) == 0 {
		return
	}
	accountIDs := make([]string, 0, len(discarded))
	for _, failure := range discarded {
		accountIDs = append(accountIDs, failure.AccountID)
	}
	if l.c.observability != nil {
		l.c.observability.Logger().Warn("gateway_client_ip_account_avoidance_pending_discarded", map[string]any{
			"event":             "gateway_client_ip_account_avoidance_pending_discarded",
			"reason":            reason,
			"traceId":           context.UsageContext.TraceID,
			"pendingAccountIds": accountIDs,
			"pendingCount":      len(discarded),
			"systemAccountId":   context.UsageContext.SystemAccountID,
			"apiKeyId":          context.UsageContext.APIKeyID,
			"groupId":           context.UsageContext.GroupID,
			"clientIp":          context.UsageContext.ClientIP,
		}, "请求提前终止，客户端 IP 级账号回避待确认失败已显式丢弃")
	}
	l.auditCapture.AddGatewayMetadata("client_ip_account_avoidance_pending_discarded", map[string]any{
		"reason":              reason,
		"discardedAccountIds": accountIDs,
	})
}

// settleTerminalStreamTransportFailure 把「响应头已到、正文读取中断/超时」的
// 已终态失败写回来源避让与共享上游桶（T362/T363 复审 A-2）：这类失败在响应
// 层终结（AlreadyFinalized），不再回到引擎派发臂，只能在链面结算点补记。
// TransportFailure 非 nil 已排除客户端取消与本地失败；代理建立失败发生在响应
// 头之前，不会到这里。已终态失败即请求最终失败：记账后立即确认待提交列表，
// 与既有最终失败确认路径同语义（重复调用在 pending 清空后为空操作）。
func (l *v1DispatchLoop) settleTerminalStreamTransportFailure(
	ctx context.Context,
	current *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) {
	if l.c == nil || current == nil || handling.TransportFailure == nil {
		return
	}
	if handling.ErrorCode == "downstream_connection_closed" {
		l.discardClientIPAccountAvoidancePending(current, "stream_transport_failure_downstream_closed")
		return
	}
	// 客户端已收到终态，后续记账/确认不应被其断开取消（与成功侧同语义）。
	settleCtx := context.WithoutCancel(ctx)
	l.recordStreamTransportFailure(settleCtx, current, dispatched, handling)
	l.confirmClientIPAccountAvoidanceAfterFinalFailure(settleCtx, current, "stream_transport_failure")
}

// recordStreamTransportFailure 记录响应头已到后的流式传输中断/超时（不确认），
// 覆盖首字前 pre-commit 与首字后读取中断两类臂。RetryUpstream 臂请求仍在继续，
// 只写待确认列表与共享桶，确认交给后续成功结算（清除获胜账户 + 确认其余）或
// 最终失败结算（确认全部）。
func (l *v1DispatchLoop) recordStreamTransportFailure(
	ctx context.Context,
	current *gatewaypreauth.DispatchContext,
	dispatched gatewaydispatch.UpstreamDispatchResult,
	handling gatewayresponse.UpstreamResponseHandlingResult,
) {
	if l.c == nil || current == nil || handling.TransportFailure == nil {
		return
	}
	failure := gatewayclientip.AccountFailure{
		AccountName:  dispatched.Account.Name,
		ErrorPhase:   "stream",
		ErrorCode:    handling.ErrorCode,
		ErrorMessage: handling.TransportFailure.Reason,
		Endpoint:     dispatched.UpstreamURL,
	}
	l.c.recordClientIPAccountTransportFailure(ctx, current, dispatched, failure)
}

// recordProxyHealthUpstreamSuccess 是完整成功交付后的上游桶恢复（T363/F1）：
// 只清理同账号的 baseUrl / provider 运行态；上游失败透传、非 2xx 与诊断流量
// 不清理。用户显式策略期限由服务侧 ExplicitUntilMs 保护，普通成功不会提前
// 解除。
func (l *v1DispatchLoop) recordProxyHealthUpstreamSuccess(ctx context.Context, current *gatewaypreauth.DispatchContext, dispatched gatewaydispatch.UpstreamDispatchResult, handling gatewayresponse.UpstreamResponseHandlingResult) {
	if l.c == nil || l.c.engine == nil || l.c.engine.ProxyHealth == nil {
		return
	}
	if handling.PassthroughUpstreamFailure || !dispatched.Response.OK() {
		return
	}
	if gatewayusage.IsAccountDiagnosticTrafficSource(current.UsageContext.TrafficSource) {
		return
	}
	if err := l.c.engine.ProxyHealth.RecordUpstreamSuccessAsync(ctx, dispatched.Account); err != nil {
		l.c.observability.Logger().Warn("gateway_upstream_bucket_success_cleanup_failed", map[string]any{
			"event":     "gateway_upstream_bucket_success_cleanup_failed",
			"traceId":   l.traceID,
			"accountId": dispatched.Account.ID,
			"error":     err.Error(),
		}, "上游桶成功恢复清理失败")
	}
}

// transferClientIPAccountAvoidancePending 在跨组回退切换点把旧上下文的请求级
// 待确认失败交接给新上下文（I2/T362）：预检为重入分组新建 tracker，而来源
// 作用域（系统账户、API Key、来源 IP）不随分组变化；只交接同作用域记录，
// 目标已有同账户记录时由 RememberPendingFailure 去重覆盖。诊断流量不记账，
// 无待交接项，直接跳过。
func (l *v1DispatchLoop) transferClientIPAccountAvoidancePending(source, target *gatewaypreauth.DispatchContext) {
	if source == nil || target == nil {
		return
	}
	if gatewayusage.IsAccountDiagnosticTrafficSource(source.UsageContext.TrafficSource) {
		return
	}
	avoidance, _ := l.c.preauth.AccountAvoidance.(*gatewayclientip.Avoidance)
	sourceTracker, _ := source.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	targetTracker, _ := target.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	if avoidance == nil || sourceTracker == nil || targetTracker == nil {
		return
	}
	avoidance.TransferPendingFailures(sourceTracker, targetTracker)
}

// confirmClientIPAccountAvoidanceAfterSuccess 是请求最终成功结算点的来源避让
// 确认（调度慢失败直切与墙钟收尾修复设计 §3 B2，2026-12-15 裁决）：成功交付
// 时清除获胜账户已有的避让记录，并确认其余待确认失败；获胜账户自身早先的
// 失败被成功交付取信，跳过不确认（不受协议验证成功门限制，2xx 透传亦算交付）。
// 无 pending 且无既有记录的确认是幂等空操作，正常号零扰动。
func (l *v1DispatchLoop) confirmClientIPAccountAvoidanceAfterSuccess(ctx context.Context, context *gatewaypreauth.DispatchContext, successAccountID string) {
	if gatewayusage.IsAccountDiagnosticTrafficSource(context.UsageContext.TrafficSource) {
		return
	}
	avoidance, _ := l.c.preauth.AccountAvoidance.(*gatewayclientip.Avoidance)
	tracker, _ := context.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	if avoidance == nil || tracker == nil {
		return
	}
	settings := context.ActiveGatewaySettings
	result, err := avoidance.ConfirmAfterSuccessAsync(ctx, tracker, successAccountID, &settings)
	if err != nil {
		// 与失败确认同语义：确认失败不得吞掉已完成响应，保留终态并留痕。
		l.c.observability.Logger().Warn("gateway_client_ip_account_avoidance_confirm_failed", map[string]any{
			"event":  "gateway_client_ip_account_avoidance_confirm_failed",
			"reason": "request_success",
			"error":  err.Error(),
		}, "请求成功侧客户端 IP 级账号回避确认失败")
		return
	}
	if len(result.ConfirmedAccountIDs) == 0 && !result.Cleared {
		return
	}
	l.c.observability.Logger().Warn("gateway_client_ip_account_failure_confirmed_after_success", map[string]any{
		"event":               "gateway_client_ip_account_failure_confirmed_after_success",
		"confirmedAccountIds": result.ConfirmedAccountIDs,
		"clearedAccountId":    result.ClearedAccountID,
		"cleared":             result.Cleared,
		"systemAccountId":     context.UsageContext.SystemAccountID,
		"apiKeyId":            context.UsageContext.APIKeyID,
		"groupId":             context.UsageContext.GroupID,
		"clientIp":            context.UsageContext.ClientIP,
	}, "请求成功交付，来源避让记录已按获胜账户清理并确认其余失败")
	l.auditCapture.AddGatewayMetadata("client_ip_account_avoidance_update", map[string]any{
		"reason":              "request_success",
		"confirmedAccountIds": result.ConfirmedAccountIDs,
		"clearedAccountId":    result.ClearedAccountID,
		"cleared":             result.Cleared,
	})
}

// finalizeRouteAction mirrors the Node finalizeRouteAction: the route-action
// failure / client-handoff / blocked / exhausted exits (routes.ts:373-432).
// 仅普通失败响应返回 true。交接（包括无法断开时的 503 兜底）不确认来源失败。
func (l *v1DispatchLoop) finalizeRouteAction(action *gatewaypreauth.RouteAction) bool {
	res := l.res
	if writableEndedOf(res) {
		return false
	}
	if action.Failure != nil {
		failure := action.Failure
		if failure.RetryAfterMs != nil && !res.HeadersSent() {
			retryAfterSeconds := (*failure.RetryAfterMs + 999) / 1000
			if retryAfterSeconds < 1 {
				retryAfterSeconds = 1
			}
			res.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSeconds))
		}
		if failure.StatusCode == http.StatusServiceUnavailable && failure.ErrorCode == gatewaypreauth.GatewayStreamClientRetryErrorCode {
			// 全部上游账户处于临时隔离（local suppression 耗尽）：非终态，
			// 客户端重试可重新选号，不得把失败写给客户端——走客户端交接；
			// Hijack 不可用时回退既有 503 契约。交接两臂都保留 failure 原始
			// 语义（gateway_failed / dispatch / upstream_retryable_error /
			// gateway_capacity 归因与原文案），不得沿用流式重试耗尽口径。
			metadata := map[string]any{
				"reason":     failure.ErrorCode,
				"statusCode": failure.StatusCode,
				"message":    failure.Message,
			}
			if failure.RetryAfterMs != nil {
				metadata["retryAfterMs"] = *failure.RetryAfterMs
			}
			l.renderClientHandoffFailure(gatewaypreauth.FailureResponseInput{
				Req:             l.req,
				Res:             res,
				AuditCapture:    l.auditCapture,
				UsageContext:    action.UsageContext,
				StartedAt:       l.startedAt,
				StatusCode:      failure.StatusCode,
				ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(failure.Message, failure.ErrorType, failure.ErrorCode),
				Audit: gatewaypreauth.FailureAudit{
					Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
					ErrorPhase:   failure.ErrorPhase,
					ErrorCode:    failure.ErrorCode,
					ErrorMessage: failure.Message,
				},
				FailureAttribution: failure.FailureAttribution,
			}, "pre_commit_stream_failure", failure.ErrorCode, "route_action_temporarily_blocked_handoff", metadata)
			return false
		}
		l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
			Req:             l.req,
			Res:             res,
			AuditCapture:    l.auditCapture,
			UsageContext:    action.UsageContext,
			StartedAt:       l.startedAt,
			StatusCode:      failure.StatusCode,
			ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(failure.Message, failure.ErrorType, failure.ErrorCode),
			Audit: gatewaypreauth.FailureAudit{
				Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
				ErrorPhase:   failure.ErrorPhase,
				ErrorCode:    failure.ErrorCode,
				ErrorMessage: failure.Message,
			},
			FailureAttribution: failure.FailureAttribution,
		})
		return true
	}
	if action.Coordination.Outcome == gatewaypreauth.RouteOutcomeClientHandoff {
		// Node 398-411: the client-handoff outcome renders the stream server
		// retry exhausted contract instead of the exhausted-accounts copy.
		// pre-commit 交接必须真断开（客户端只在断连时重试），503 仅作回退。
		l.renderClientHandoff(streamServerRetryExhaustedInput{
			message:        "当前路由暂时无法继续派发，请客户端重试并重新选择可用账户",
			retryReason:    "pre_commit_stream_failure",
			errorCode:      gatewaypreauth.GatewayStreamClientRetryErrorCode,
			usageContext:   action.UsageContext,
			clientStrategy: &action.ClientStrategy,
		})
		return false
	}
	temporarilyBlocked := action.Coordination.Outcome == "temporarily_blocked"
	if temporarilyBlocked {
		// temporarily_blocked 是非终态（等待资源可恢复），不得把失败写给客户端；
		// 走统一 client handoff 让客户端断连后重试；503 回退与记账保留该出口
		// 历史语义（gateway_failed / dispatch / upstream_retryable_error）。
		message := "当前路由暂时没有可派发账户，请稍后重试"
		l.renderClientHandoffFailure(gatewaypreauth.FailureResponseInput{
			Req:             l.req,
			Res:             l.res,
			AuditCapture:    l.auditCapture,
			UsageContext:    action.UsageContext,
			StartedAt:       l.startedAt,
			StatusCode:      http.StatusServiceUnavailable,
			ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf(message, "service_unavailable", gatewaypreauth.GatewayStreamClientRetryErrorCode),
			Audit: gatewaypreauth.FailureAudit{
				Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
				ErrorPhase:   "dispatch",
				ErrorCode:    gatewaypreauth.GatewayStreamClientRetryErrorCode,
				ErrorMessage: message,
			},
			FailureScope: "upstream",
		}, "pre_commit_stream_failure", gatewaypreauth.GatewayStreamClientRetryErrorCode, "", nil)
		return false
	}
	// 终态：当前路由没有可用的上游账户，可以返回错误。
	l.c.preauth.Responses.SendGatewayFailureResponse(gatewaypreauth.FailureResponseInput{
		Req:             l.req,
		Res:             res,
		AuditCapture:    l.auditCapture,
		UsageContext:    action.UsageContext,
		StartedAt:       l.startedAt,
		StatusCode:      http.StatusServiceUnavailable,
		ResponsePayload: gatewaypreauth.GatewayErrorPayloadOf("当前路由没有可用的上游账户", "service_unavailable", "no_available_upstream_account"),
		Audit: gatewaypreauth.FailureAudit{
			Outcome:      gatewaypreauth.AuditOutcomeGatewayFailed,
			ErrorPhase:   "dispatch",
			ErrorCode:    "no_available_upstream_account",
			ErrorMessage: "当前路由没有可用的上游账户",
		},
		FailureScope: "upstream",
	})
	return true
}

// classifyGatewayDispatchExhaustion mirrors
// response/dispatch-exhaustion-classifier.ts.
func classifyGatewayDispatchExhaustion(lastAttempt *gatewaydispatch.UpstreamAttempt) (string, any) {
	if lastAttempt == nil {
		return "no_available_account", nil
	}
	// 真实代理链路建立失败（已由传输层类型化确认）与本地 proxy:skipped /
	// proxy:configured marker 同属代理事实；末次尝试是它时，耗尽审计必须
	// 改判 proxy_failed，而不是 upstream_transport_error（T331）。
	if lastAttempt.ProxyFailure.Attributed() {
		return "proxy_link_failed", nil
	}
	switch lastAttempt.UpstreamURL {
	case "account:locally_suppressed":
		return "all_accounts_locally_suppressed", nil
	// T331：代理链路/配置失败不得记成上游传输失败。usage 侧已归因
	// proxy_link；审计 outcome 与 errorCode 由 render* 按这两个分类改判。
	case "proxy:skipped":
		return "proxy_link_failed", nil
	case "proxy:configured":
		return "proxy_unavailable", nil
	case "concurrency:limit":
		return "account_concurrency_exhausted", nil
	// AI 账户每分钟请求上限设计 §5.5：RPM 耗尽独立分类，终态 429 + Retry-After。
	case "rpm:limit":
		return "account_rpm_exhausted", nil
	// C308-1（账户内 API Key 故障隔离设计「64 次真实上游 attempt 安全上限」）：
	// 请求级真实出站预算截断独立分类，终态固定 503
	// gateway_request_attempt_limit_exhausted（与真实池穷尽、墙钟截断可区分）。
	case "account:request_attempt_limit_exhausted":
		return "request_attempt_limit_exhausted", nil
	// 账户短电路 PrepareBlocked 本地拦截（候选循环逐候选跳过，未发生出站），T342。
	case "account:circuit_blocked":
		return "account_circuit_blocked", nil
	// 键模前台准入 Busy（请求级等待窗耗尽）/Blocked/state_unavailable 候选跳过，T342。
	case "account:key_model_unavailable":
		return "account_key_model_unavailable", nil
	// 请求内候选去重拒绝，T342。
	case "account:request_deduplicated":
		return "account_request_deduplicated", nil
	}
	if lastAttempt.HasStatus && lastAttempt.Status > 0 {
		return "upstream_http_error", lastAttempt.Status
	}
	return "upstream_transport_error", nil
}

// isEmptyPreflightResult mirrors the Node undefined member of the
// DispatchContext | RouteAction | undefined union.
func isEmptyPreflightResult(result gatewaypreauth.PreflightResult) bool {
	return result.DispatchContext == nil && result.RouteAction == nil
}

// routeStrategyIDOf mirrors routes.ts:535 preflight.apiKeyRecord?.route_strategy_id.
func routeStrategyIDOf(record *gatewayruntimecache.GatewayAPIKeyRow) string {
	if record == nil {
		return ""
	}
	return record.RouteStrategyID
}

// clientIPSlotReleaseList 收集每个 DispatchContext 的 client-IP 并发槽释放
// 闭包（D-109，BUG-0175；Node routes.ts attachClientIpSlotRelease 的
// res.once('finish'/'close') 语义：每次 preflight / 组切换都会追加一个
// release，响应终态统一触发）。release 本身是 once 幂等的。
type clientIPSlotReleaseList struct {
	mu       sync.Mutex
	releases []func()
}

// Add appends one release closure; nil releases are skipped.
func (l *clientIPSlotReleaseList) Add(release func()) {
	if release == nil {
		return
	}
	l.mu.Lock()
	l.releases = append(l.releases, release)
	l.mu.Unlock()
}

// ReleaseAll runs every collected release once (idempotent per slot).
func (l *clientIPSlotReleaseList) ReleaseAll() {
	l.mu.Lock()
	releases := l.releases
	l.releases = nil
	l.mu.Unlock()
	for _, release := range releases {
		release()
	}
}
