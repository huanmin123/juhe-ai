package gatewaydispatch

import (
	"context"
	"encoding/json"
	"sort"
	"sync"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// prepareOpenAIGatewayDispatchAccounts, migrated from dispatch/preparation.ts.
// Every stage hook, log event and Chinese message mirrors the Node
// implementation; the collaborator services arrive through the ports.

// Preparation outcome union (Node outcome tags + 'ready').
const (
	PreparationOutcomeReady     = "ready"
	PreparationOutcomeFallback  = "fallback"
	PreparationOutcomeCompleted = "completed"
)

// PreparationResult mirrors DispatchPreparationResult.
type PreparationResult struct {
	// Outcome is 'ready' | 'fallback' | 'completed'.
	Outcome string
	// ready variant
	Accounts                   []AccountCandidate
	ReleaseClientIPConcurrency func()
	// SessionAffinityOwnerAccountID 是准备期 claim 得到的账户亲和 owner
	// （同层 latch 的 expectedOwner）。空串 = 无会话键/claim 失败；最终协议
	// 成功结算据此判断是否重绑。
	SessionAffinityOwnerAccountID string
	// SessionAffinityOwnerEstablished 表示 claim 前该会话已有绑定（既有会话）；
	// false = 新会话占位 owner。会话-账户命中/未命中指标只对既有会话采样，
	// 避免把新会话首次请求的成功计入命中率（T308）。
	SessionAffinityOwnerEstablished bool
	// SessionAffinityOwnerBusy 表示 claim 得到的 owner 在准备期已处于硬并发
	// 繁忙（容量排序把它降位，请求可能直接成功在其他同层账户上而不经过 owner
	// 的容量失败）。最终成功结算必须把它与派发期容量拒绝合并，否则准备期跳过
	// owner 的成功请求不会重绑，下一次 owner 空闲时仍会回切。
	SessionAffinityOwnerBusy bool
	// SessionAffinityOwnerSoftBusy 表示 owner 达到普通分组 defaultSoftConcurrency
	// 阈值。它不产生容量失败，但同层后继成功时必须按 soft_threshold 重绑，
	// 否则每次请求都会重新落回 owner，阈值无法真正分流。
	SessionAffinityOwnerSoftBusy bool
	// SessionAffinitySlotFallback 表示准备期名额规划已把会话首选从原 owner
	// 回退到其他空闲名额账户；最终成功按 slot_fallback 重绑（允许跨层）。
	SessionAffinitySlotFallback bool
	// SessionAffinityWaitPlanned / SessionAffinityWaitRemainingMs 是名额等待
	// 与 owner 并发等待共享的 1-2s 预算：准备期消耗等待后，dispatch 只使用
	// 剩余额度，避免两段等待叠加。
	SessionAffinityWaitPlanned     bool
	SessionAffinityWaitRemainingMs int64
	// SchedulingExclusions 是通用调度排除集（设计 5.1）：来源避让（turn /
	// client-source）与未来来源级排除统一在准备层算出最终排除集合；nil = 无
	// 排除。画像语义（阈值、TTL、状态键）留在准备层之前的来源服务。
	SchedulingExclusions *SchedulingExclusions
	// DispatchSegments 是最终候选顺序上的连续分派段（设计 5.1）：只投影既有
	// 顺序与元数据，不触发硬门；随 ready 结果固化供内核逐段状态机消费。
	DispatchSegments                         []DispatchSegment
	PrecheckHalfOpenEligible                 bool
	HotQualityExplorationReservation         *HotQualityReservation
	SettleHotQualityExplorationAfterDispatch func(ctx context.Context, outcome string) error
	// W1b 决策摘要带出：lane 容量快照中繁忙的候选 ID（busy 候选仍留在窗口
	// 内，仅排序降位）。ready 出口摘要以此为数据源；fallback/completed 终态
	// 出口的决策摘要（2026-10-02 起）由 emitTerminalDispatchDecision 在各出
	// 口直接产出，不经该字段（见 docs/functions/网关全链路轨迹日志设计.md
	// 能力二）。
	CapacityBusyAccountIDs []string
	// 期二（缓存率设计 5.6）：最终生效那次 OrderAsync 排序的决策解释；
	// 未执行质量排序（媒体车道/降级端口/排序失败）时为 nil。
	HotQualityOrderExplanation *gatewayhotquality.HotQualityCandidateSelectionExplanation
	// fallback variant
	Reason  string
	Context any
}

// localSuppressionBypassResult mirrors localSuppressionBypassResult.
func localSuppressionBypassResult(accounts []AccountCandidate) SuppressionFilterResult {
	return SuppressionFilterResult{
		Accounts:               accounts,
		SuppressedCount:        0,
		AllSuppressed:          false,
		SuppressedAccountIDs:   []string{},
		AcquiredHalfOpenLeases: []HalfOpenLease{},
	}
}

// ---------------------------------------------------------------------------
// W1b：网关调度决策摘要（candidate-window explainability）
//
// 目标是把一次候选准备窗口的既有决策数据（总量/入选/首选账户、跳过明细、
// busy 候选、被抑制/降级/回避 ID）汇成一个可序列化结构，经审计 metadata
// 标签 gateway_dispatch_candidates 与进程级观察槽（组合根装配的
// gateway_dispatch_decision slog 日志）带出。只读既有决策数据，不改变任何
// 过滤/排序行为；纯内存切片组装，O(n)，无锁无 IO；引擎包保持零 slog 依赖。
// ---------------------------------------------------------------------------

// 摘要跳过原因稳定常量（准备阶段可判定的粒度；模型过滤三分支细分原因在
// candfilters 的 ModelSkipReason* 常量与 account_model_filter 审计标签上）。
const (
	// DispatchSkipReasonModelUnsupported：模型秩判定为 unsupported 的被跳
	// 账户（从未进入候选准备窗口）。
	DispatchSkipReasonModelUnsupported = "model_unsupported"
)

// dispatchDecisionSummaryListCap 是摘要各列表字段的截断上限：大分组不得
// 爆炸审计记录与决策日志；被截断时对应 Truncated 字段置位。
const dispatchDecisionSummaryListCap = 20

// DispatchDecisionSkip 是摘要里的一条跳过明细（与 candfilters.AccountSkip
// 同形；JSON 键名即日志/审计形状）。
type DispatchDecisionSkip struct {
	AccountID string `json:"id"`
	Reason    string `json:"reason"`
}

// DispatchDecisionCandidateOrderDetail 是摘要里的一条候选排序明细（缓存率
// 设计 5.6：候选级 cacheHitRate / cacheQuantum / speedQualified；JSON 键名
// 即决策日志/审计形状，AccountID 沿用既有明细的 id 键）。
type DispatchDecisionCandidateOrderDetail struct {
	AccountID      string   `json:"id"`
	CacheHitRate   *float64 `json:"cacheHitRate,omitempty"`
	CacheQuantum   int      `json:"cacheQuantum"`
	SpeedQualified bool     `json:"speedQualified"`
}

// DispatchDecisionSummary 汇总一次候选准备窗口的调度决策。JSON 形状即
// gateway_dispatch_candidates 审计标签值与 gateway_dispatch_decision 日志
// 的摘要形状；空列表/零值字段经 omitempty 保持紧凑。
type DispatchDecisionSummary struct {
	// Outcome 是准备窗口结局：ready | fallback | completed（2026-10-02 起
	// ready 显式标记，终态出口同构产出；空值仅出现在直接构造事件的旧调用
	// 方，投影层按 omitempty 省略）。
	Outcome string `json:"outcome,omitempty"`
	// ExitReason 是 fallback 出口的既有 Reason 值（local_account_suppressed
	// 等）或 completed 出口的空串；ready 出口恒空。
	ExitReason string `json:"exitReason,omitempty"`
	// CandidateTotal 是进入候选准备的窗口总量。能力/模型过滤发生在窗口
	// 之前：其逐账户明细现随 PreFilterSkipped/PreFilterSkippedCount 进本
	// 摘要（既有审计标签 account_request_capability_filter /
	// account_model_filter 保持不变）；模型过滤被跳账户同时以
	// reason=model_unsupported 汇入本摘要 skipped。
	CandidateTotal        int                    `json:"candidateTotal"`
	EligibleCount         int                    `json:"eligibleCount"`
	SelectedAccountID     string                 `json:"selectedAccountId,omitempty"`
	ModelRankAvailable    bool                   `json:"modelRankAvailable"`
	PreFilterSkippedCount int                    `json:"preFilterSkippedCount,omitempty"`
	PreFilterSkipped      []DispatchDecisionSkip `json:"preFilterSkipped,omitempty"`
	PreFilterSkippedTrunc bool                   `json:"preFilterSkippedTruncated,omitempty"`
	SkippedCount          int                    `json:"skippedCount,omitempty"`
	Skipped               []DispatchDecisionSkip `json:"skipped,omitempty"`
	SkippedTruncated      bool                   `json:"skippedTruncated,omitempty"`
	Busy                  []string               `json:"busy,omitempty"`
	BusyTruncated         bool                   `json:"busyTruncated,omitempty"`
	Suppressed            []string               `json:"suppressedAccountIds,omitempty"`
	SuppressedTruncated   bool                   `json:"suppressedTruncated,omitempty"`
	Degraded              []string               `json:"degradedAccountIds,omitempty"`
	DegradedTruncated     bool                   `json:"degradedTruncated,omitempty"`
	Avoided               []string               `json:"avoidedAccountIds,omitempty"`
	AvoidedTruncated      bool                   `json:"avoidedTruncated,omitempty"`
	// 期二缓存率排序块（设计 5.6，全部来自最终生效那次排序的解释；未执行
	// 质量排序时整体缺省）：决策级速度基准（层内最小已知 EWMA，无已知
	// EWMA 为 nil）、基准层生效速度合格窗口 W（override 优先，否则
	// max(k×基准 EWMA, 1s 下限)；层内无已知 EWMA 时为 0 并经 omitempty
	// 省略）、快照失效标记（8.1：stale 时缓存率维度中性）与缓存档位键
	// 是否参与。
	SpeedBaseEwmaMs  *float64 `json:"speedBaseEwmaMs,omitempty"`
	SpeedThresholdMs int64    `json:"speedThresholdMs,omitempty"`
	CacheRateStale   bool     `json:"cacheRateStale,omitempty"`
	CacheRateEnabled bool     `json:"cacheRateEnabled,omitempty"`
	// CandidateOrder 解释首个协议分组的热质量顺序，后续探索和亲和等步骤可改选。
	CandidateOrder          []DispatchDecisionCandidateOrderDetail `json:"candidateOrder,omitempty"`
	CandidateOrderTruncated bool                                   `json:"candidateOrderTruncated,omitempty"`
}

// DispatchDecisionSummaryInput 是汇总组装输入：全部为既有决策数据的只读
// 投影（与 PrepareOpenAIGatewayDispatchAccounts 内现成变量一一对应）。
type DispatchDecisionSummaryInput struct {
	CandidateTotal int
	// Outcome/ExitReason 是准备窗口结局标记（ready | fallback | completed
	// 及 fallback 的既有 Reason；终态出口经 emitTerminalDispatchDecision
	// 统一覆写，调用方不必填写）。
	Outcome    string
	ExitReason string
	// Eligible 是准备完成的可派发账户（含 busy 降位候选）；首选账户取
	// 首位（session affinity claim 之后的最终次序）。
	Eligible      []AccountCandidate
	ModelPriority *gatewayrouting.GatewayAccountModelPriority
	// PreFilterSkipped 是窗口之前能力/模型过滤的逐账户跳过明细（W1b 续：
	// 使决策日志自含"为什么不在窗口里"的完整答案）。
	PreFilterSkipped []AccountSkip
	Busy             []string
	Suppressed       []string
	Degraded         []string
	Avoided          []string
	// HotQualityExplanation 是最终生效那次热质量排序的决策解释（缓存率设
	// 计 5.6；nil = 本窗口未执行质量排序，缓存率排序块整体缺省）。
	HotQualityExplanation *gatewayhotquality.HotQualityCandidateSelectionExplanation
}

// BuildDispatchDecisionSummary 把候选窗口既有决策数据汇成可序列化摘要。
// skipped 为模型秩 unsupported 的账户，按账户 ID 稳定排序——截断窗口对同一
// 输入确定可回放（Mock/回归可回放约束）。
func BuildDispatchDecisionSummary(input DispatchDecisionSummaryInput) DispatchDecisionSummary {
	summary := DispatchDecisionSummary{
		Outcome:            input.Outcome,
		ExitReason:         input.ExitReason,
		CandidateTotal:     input.CandidateTotal,
		EligibleCount:      len(input.Eligible),
		ModelRankAvailable: input.ModelPriority != nil,
	}
	if len(input.Eligible) > 0 {
		summary.SelectedAccountID = input.Eligible[0].ID
	}
	// W1b 续：预过滤层（能力/模型）跳过明细保持输入顺序（能力在前、模型
	// 在后；candfilters 的产出顺序即过滤执行顺序），截断保护同其余列表。
	if len(input.PreFilterSkipped) > 0 {
		preFilterSkipped := make([]DispatchDecisionSkip, 0, len(input.PreFilterSkipped))
		for _, skip := range input.PreFilterSkipped {
			preFilterSkipped = append(preFilterSkipped, DispatchDecisionSkip{AccountID: skip.AccountID, Reason: skip.Reason})
		}
		summary.PreFilterSkippedCount = len(preFilterSkipped)
		summary.PreFilterSkipped, summary.PreFilterSkippedTrunc = cappedSlice(preFilterSkipped)
	}
	modelSkipped := modelRankSkippedIDs(input.ModelPriority)
	skipped := make([]DispatchDecisionSkip, 0, len(modelSkipped))
	for _, accountID := range modelSkipped {
		skipped = append(skipped, DispatchDecisionSkip{AccountID: accountID, Reason: DispatchSkipReasonModelUnsupported})
	}
	summary.SkippedCount = len(skipped)
	summary.Skipped, summary.SkippedTruncated = cappedSlice(skipped)
	summary.Busy, summary.BusyTruncated = cappedCopy(input.Busy)
	summary.Suppressed, summary.SuppressedTruncated = cappedSortedUniqueIDs(input.Suppressed)
	summary.Degraded, summary.DegradedTruncated = cappedSortedUniqueIDs(input.Degraded)
	summary.Avoided, summary.AvoidedTruncated = cappedSortedUniqueIDs(input.Avoided)
	// 期二缓存率排序块（设计 5.6）：全部字段取自最终生效那次排序的解释，
	// 未执行质量排序时保持缺省——不用零值占位伪造数据源。
	if explanation := input.HotQualityExplanation; explanation != nil {
		summary.SpeedBaseEwmaMs = explanation.SpeedBaseEwmaMs
		summary.SpeedThresholdMs = explanation.SpeedThresholdMs
		summary.CacheRateStale = explanation.CacheRateStale
		summary.CacheRateEnabled = explanation.CacheRateEnabled
		details := make([]DispatchDecisionCandidateOrderDetail, 0, len(explanation.CandidateOrderDetails))
		for _, detail := range explanation.CandidateOrderDetails {
			details = append(details, DispatchDecisionCandidateOrderDetail{
				AccountID:      detail.AccountID,
				CacheHitRate:   detail.CacheHitRate,
				CacheQuantum:   detail.CacheQuantum,
				SpeedQualified: detail.SpeedQualified,
			})
		}
		summary.CandidateOrder, summary.CandidateOrderTruncated = cappedSlice(details)
	}
	return summary
}

// AuditMetadata 把摘要投影为 AddGatewayMetadata 的 map 值形状（JSON 往返，
// 保证与决策日志序列化形状一致）。结构只含 string/int/bool/切片，
// json.Marshal 不可能失败；错误分支仅兜底空 map，不影响审计主流程。
func (s DispatchDecisionSummary) AuditMetadata() map[string]any {
	encoded, _ := json.Marshal(s)
	metadata := map[string]any{}
	_ = json.Unmarshal(encoded, &metadata)
	return metadata
}

// modelRankSkippedIDs 投影模型秩为 unsupported 的账户 ID（稳定排序）。
func modelRankSkippedIDs(priority *gatewayrouting.GatewayAccountModelPriority) []string {
	if priority == nil || len(priority.RankByAccountID) == 0 {
		return nil
	}
	ids := make([]string, 0, len(priority.RankByAccountID))
	for accountID, rank := range priority.RankByAccountID {
		if rank == ModelPriorityRankUnsupported {
			ids = append(ids, accountID)
		}
	}
	sort.Strings(ids)
	return ids
}

// cappedSortedUniqueIDs 去重、稳定排序并截断保护。
func cappedSortedUniqueIDs(ids []string) ([]string, bool) {
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, accountID := range ids {
		if accountID == "" {
			continue
		}
		if _, dup := seen[accountID]; dup {
			continue
		}
		seen[accountID] = struct{}{}
		unique = append(unique, accountID)
	}
	sort.Strings(unique)
	return cappedCopy(unique)
}

// cappedCopy 截断保护：最多 dispatchDecisionSummaryListCap 条 + truncated
// 标记；保持给定顺序（busy 的输入顺序即并发快照扫描顺序，确定可回放）。
func cappedCopy(ids []string) ([]string, bool) {
	if len(ids) == 0 {
		return nil, false
	}
	if len(ids) > dispatchDecisionSummaryListCap {
		return append([]string(nil), ids[:dispatchDecisionSummaryListCap]...), true
	}
	return append([]string(nil), ids...), false
}

func cappedSlice[T any](items []T) ([]T, bool) {
	if len(items) == 0 {
		return nil, false
	}
	if len(items) > dispatchDecisionSummaryListCap {
		return items[:dispatchDecisionSummaryListCap], true
	}
	return items, false
}

// DispatchDecisionEvent 是候选准备决策事件的链侧投影：引擎在候选准备完成
// （ready 出口）或 fallback/completed 终态出口（2026-10-02 起，两者互斥）
// 时发出，组合根据此输出一条 gateway_dispatch_decision slog 结构化日志
// （每请求含每次重派至多一条）。
type DispatchDecisionEvent struct {
	// Outcome 是准备窗口结局：ready | fallback | completed；ExitReason 是
	// fallback 出口的既有 Reason（completed 可为空）。与 Summary 上的同名
	// 字段同值，链侧投影直接读取。
	Outcome         string
	ExitReason      string
	TraceID         string
	SystemAccountID string
	APIKeyID        string
	GroupID         string
	TrafficSource   string
	DurationMs      int64
	Summary         DispatchDecisionSummary
}

// notifyDispatchDecisionObserver 是进程级决策观察槽（与
// notifyOneRecoverableUnavailableRuntimeWaiter 同模式）：默认 no-op；
// 组合根经 SetDispatchDecisionObserver 装配 slog 投影。panic-safe 契约由
// 观察者实现方承担（cmd 侧 adapter 整体 recover，观测故障绝不影响主链路）。
var notifyDispatchDecisionObserver = func(DispatchDecisionEvent) {}

// SetDispatchDecisionObserver 装配候选准备决策观察者（组合根启动期调用；
// nil 显式降级为 no-op）。
func SetDispatchDecisionObserver(observer func(DispatchDecisionEvent)) {
	if observer == nil {
		observer = func(DispatchDecisionEvent) {}
	}
	notifyDispatchDecisionObserver = observer
}

// emitTerminalDispatchDecision 是准备期 fallback/completed 终态出口的共享
// 决策事件发射器（2026-10-02 起，与 ready 出口同构；见设计文档能力二
// "准备期终态出口摘要"）。契约：
//   - 摘要只按该出口作用域内实际可得的数据填充：CandidateTotal 统一取窗口
//     总量，调用方只传该出口主导的跳过列表（本地抑制出口填 Suppressed、
//     降级出口填 Degraded），拿不到的保持空，
//     Eligible/SelectedAccountID 恒空——不得为凑字段伪造数据；
//   - 审计写入与 ready 出口同名的 gateway_dispatch_candidates 标签（同一
//     AuditCapture 开关门控），是对既有 local_account_suppression 等专项
//     标签的汇总入口而非替代；
//   - 每个准备窗口至多一条决策事件：终态出口 return 后不再回到 ready 发射
//     点，天然互斥；error 路径不产出事件。
func emitTerminalDispatchDecision(
	input gatewaypreauth.DispatchPreparationInput,
	prepareStartedAtMs int64,
	outcome string,
	exitReason string,
	summaryInput DispatchDecisionSummaryInput,
) {
	summaryInput.CandidateTotal = len(input.CandidateAccounts)
	summaryInput.Outcome = outcome
	summaryInput.ExitReason = exitReason
	summary := BuildDispatchDecisionSummary(summaryInput)
	input.AuditCapture.AddGatewayMetadata("gateway_dispatch_candidates", summary.AuditMetadata())
	notifyDispatchDecisionObserver(DispatchDecisionEvent{
		Outcome:         outcome,
		ExitReason:      exitReason,
		TraceID:         input.UsageContext.TraceID,
		SystemAccountID: input.SystemAccountID,
		APIKeyID:        input.APIKeyID,
		GroupID:         input.GroupID,
		TrafficSource:   input.UsageContext.TrafficSource,
		DurationMs:      gatewayupstream.NowMs() - prepareStartedAtMs,
		Summary:         summary,
	})
}

// releaseHalfOpenLease mirrors releaseHalfOpenLease.
func releaseHalfOpenLease(ctx context.Context, lease HalfOpenLease) bool {
	if lease == nil {
		return false
	}
	released, err := lease.Release()
	if released && err == nil {
		notifyOneRecoverableUnavailableRuntimeWaiter(lease.RuntimeKey())
	}
	return released
}

// completeHalfOpenLeaseSuccess mirrors completeHalfOpenLeaseSuccess.
func completeHalfOpenLeaseSuccess(ctx context.Context, lease HalfOpenLease) bool {
	if lease == nil {
		return false
	}
	completed, err := lease.CompleteSuccess()
	if completed && err == nil {
		notifyOneRecoverableUnavailableRuntimeWaiter(lease.RuntimeKey())
	}
	return completed
}

// notifyOneRecoverableUnavailableRuntimeWaiter is the waiter wake hook (Node
// runtime/recoverable-unavailable-wait.ts); the concrete wake surface is
// wired by G20, nil = no-op.
var notifyOneRecoverableUnavailableRuntimeWaiter = func(runtimeKey string) {}

// SetRecoverableUnavailableRuntimeWaiterNotifier wires the half-open lease
// wake hook (D-134, BUG-0175): releasing or completing a half-open lease
// wakes the recoverable waiters parked on that runtime key. The composition
// root binds it to the shared wait coordinator.
func SetRecoverableUnavailableRuntimeWaiterNotifier(notify func(runtimeKey string)) {
	if notify == nil {
		notify = func(string) {}
	}
	notifyOneRecoverableUnavailableRuntimeWaiter = notify
}

// requestRouteFallback mirrors requestRouteFallback with the account-lock
// guard from preparation.ts（授权额度出口已随额度退役移除，锁死守卫对其余
// 全部出口生效）.
func (p *CandidatePipeline) requestRouteFallback(
	ctx context.Context,
	input gatewaypreauth.DispatchPreparationInput,
	candidateAccounts []AccountCandidate,
	reason string,
) (attempted bool, contextValue any, err error) {
	if p.engine.Locks != nil {
		ids := make([]string, 0, len(candidateAccounts))
		for _, account := range candidateAccounts {
			ids = append(ids, account.ID)
		}
		states, stateErr := p.engine.Locks.ListStatesAsync(ctx, ids)
		if stateErr != nil {
			return false, nil, stateErr
		}
		for _, state := range states {
			if accountLockBlocksCrossAccount(state) {
				return false, nil, nil
			}
		}
	}
	fallback, err := input.RouteCoordinator.RequestFallback(ctx, reason)
	if err != nil {
		return false, nil, err
	}
	return fallback.Attempted, fallback.Context, nil
}

// PrepareOpenAIGatewayDispatchAccounts mirrors
// prepareOpenAIGatewayDispatchAccounts.
func (p *CandidatePipeline) PrepareOpenAIGatewayDispatchAccounts(ctx context.Context, input gatewaypreauth.DispatchPreparationInput) (PreparationResult, error) {
	e := p.engine
	// W1b：决策摘要的 stage 时长起点（gateway_dispatch_decision.durationMs）。
	prepareStartedAtMs := gatewayupstream.NowMs()
	dispatchOrderingOptions := AffinityOrderingOptions{
		GroupType:        groupTypeOf(input.GroupAccess),
		SchedulingPolicy: input.GroupAccess.SchedulingPolicy,
		ModelPriority:    input.ModelPriority,
		TrafficMigrationScope: &AffinityScope{
			SystemAccountID: input.SystemAccountID,
			APIKeyID:        input.APIKeyID,
			GroupID:         input.GroupID,
		},
	}

	orderedCandidateAccounts, err := e.Affinity.OrderAsync(ctx, input.CandidateAccounts, input.SessionAffinityKey, dispatchOrderingOptions)
	if err != nil {
		return PreparationResult{}, err
	}

	bypassLocalSuppression := input.IgnoreAccountRuntimeSuppression || isAccountProbeTrafficSource(input.UsageContext.TrafficSource)
	var initialLocalSuppressionFilter SuppressionFilterResult
	if bypassLocalSuppression {
		initialLocalSuppressionFilter = localSuppressionBypassResult(orderedCandidateAccounts)
	} else {
		initialLocalSuppressionFilter, err = e.Suppression.FilterAsync(ctx, orderedCandidateAccounts, SuppressionFilterOptions{})
		if err != nil {
			return PreparationResult{}, err
		}
	}

	precheckHalfOpenEligible := false
	if initialLocalSuppressionFilter.AllSuppressed {
		fallbackAttempted, fallbackContext, err := p.requestRouteFallback(ctx, input, orderedCandidateAccounts, "local_account_suppressed")
		if err != nil {
			return PreparationResult{}, err
		}
		if fallbackAttempted {
			input.AuditCapture.AddGatewayMetadata("local_account_suppression", map[string]any{
				"suppressedCount":      initialLocalSuppressionFilter.SuppressedCount,
				"suppressedAccountIds": initialLocalSuppressionFilter.SuppressedAccountIDs,
				"allSuppressed":        true,
				"nextRetryAfterMs":     initialLocalSuppressionFilter.NextRetryAfterMs,
				"fallbackAttempted":    true,
			})
			emitTerminalDispatchDecision(input, prepareStartedAtMs, PreparationOutcomeFallback, "local_account_suppressed", DispatchDecisionSummaryInput{
				Suppressed: initialLocalSuppressionFilter.SuppressedAccountIDs,
			})
			return PreparationResult{Outcome: PreparationOutcomeFallback, Reason: "local_account_suppressed", Context: fallbackContext}, nil
		}
		precheckHalfOpenEligible = initialLocalSuppressionFilter.PrecheckSuppressedAccountIDs != nil &&
			len(initialLocalSuppressionFilter.PrecheckSuppressedAccountIDs) == len(orderedCandidateAccounts) &&
			len(initialLocalSuppressionFilter.ConfiguredPolicySuppressedAccountIDs) == 0
	}

	var localSuppressionFilter *SuppressionFilterResult
	if bypassLocalSuppression {
		bypassed := localSuppressionBypassResult(orderedCandidateAccounts)
		localSuppressionFilter = &bypassed
	} else if isNonConversationDispatchLane(input.RequestLane) {
		// 媒体创建域不进入本地恢复等待窗口（对话与非对话媒体调度分离设计
		// §3.2/§4.1：不等待账户恢复）：直接消费首趟过滤结果（硬门保留、账户
		// 照常排除），全部被屏蔽时沿既有候选耗尽/切组路径快速失败。
		filtered := initialLocalSuppressionFilter
		localSuppressionFilter = &filtered
	} else if precheckHalfOpenEligible {
		bypassed := localSuppressionBypassResult(orderedCandidateAccounts)
		localSuppressionFilter = &bypassed
	} else {
		resolved, completed, err := e.Suppression.ResolveLocalSuppressionFilter(ctx, LocalSuppressionPreflightInput{
			Req:                      input.Req,
			UsageContext:             input.UsageContext,
			AuditCapture:             p.engine.auditCaptureOf(input.AuditCapture),
			StartedAt:                input.StartedAt,
			Accounts:                 orderedCandidateAccounts,
			SystemAccountID:          input.SystemAccountID,
			APIKeyID:                 input.APIKeyID,
			GroupID:                  input.GroupID,
			ServerRetryBudget:        input.ServerRetryBudget,
			RouteCoordinationBudget:  input.RouteCoordinationBudget,
			GatewayRequestWallBudget: input.GatewayRequestWallBudget,
			RouteCoordinator:         input.RouteCoordinator,
			Signal:                   input.Signal,
		})
		if err != nil {
			return PreparationResult{}, err
		}
		if completed {
			emitTerminalDispatchDecision(input, prepareStartedAtMs, PreparationOutcomeCompleted, "", DispatchDecisionSummaryInput{
				Suppressed: initialLocalSuppressionFilter.SuppressedAccountIDs,
			})
			return PreparationResult{Outcome: PreparationOutcomeCompleted}, nil
		}
		localSuppressionFilter = resolved
	}
	if localSuppressionFilter == nil {
		emitTerminalDispatchDecision(input, prepareStartedAtMs, PreparationOutcomeCompleted, "", DispatchDecisionSummaryInput{
			Suppressed: initialLocalSuppressionFilter.SuppressedAccountIDs,
		})
		return PreparationResult{Outcome: PreparationOutcomeCompleted}, nil
	}

	modelRankByAccountID := modelPriorityRankMap(input.ModelPriority)
	runtimeDegradationOrder := e.Degradation.OrderGatewayAccountsByRuntimeDegradation(localSuppressionFilter.Accounts, modelRankByAccountID)
	if runtimeDegradationOrder.Applied || runtimeDegradationOrder.BypassedAllDegraded {
		input.AuditCapture.AddGatewayMetadata("runtime_account_degradation", map[string]any{
			"applied":             runtimeDegradationOrder.Applied,
			"degradedCount":       runtimeDegradationOrder.DegradedCount,
			"degradedAccountIds":  runtimeDegradationOrder.DegradedAccountIDs,
			"bypassedAllDegraded": runtimeDegradationOrder.BypassedAllDegraded,
		})
	}
	if runtimeDegradationOrder.BypassedAllDegraded {
		fallbackAttempted, fallbackContext, err := p.requestRouteFallback(ctx, input, orderedCandidateAccounts, "runtime_degraded")
		if err != nil {
			return PreparationResult{}, err
		}
		if fallbackAttempted {
			emitTerminalDispatchDecision(input, prepareStartedAtMs, PreparationOutcomeFallback, "runtime_degraded", DispatchDecisionSummaryInput{
				Degraded: runtimeDegradationOrder.DegradedAccountIDs,
			})
			return PreparationResult{Outcome: PreparationOutcomeFallback, Reason: "runtime_degraded", Context: fallbackContext}, nil
		}
	}

	latencyDegradationOrder, err := e.Latency.OrderAsync(ctx, runtimeDegradationOrder.Accounts, &LatencyScopeInput{
		SystemAccountID: input.SystemAccountID,
		RouteStrategyID: input.RouteStrategyID,
		GroupID:         input.GroupID,
	}, input.NormalRouteSpeedFirstConfig, input.ModelPriority)
	if err != nil {
		return PreparationResult{}, err
	}
	if latencyDegradationOrder.Applied || latencyDegradationOrder.BypassedAllDegraded {
		input.AuditCapture.AddGatewayMetadata("normal_route_latency_degradation", map[string]any{
			"applied":             latencyDegradationOrder.Applied,
			"degradedAccountIds":  latencyDegradationOrder.DegradedAccountIDs,
			"bypassedAllDegraded": latencyDegradationOrder.BypassedAllDegraded,
		})
	}

	proxyHealthOrder, err := e.ProxyHealth.OrderAsync(ctx, latencyDegradationOrder.Accounts, input.ModelPriority)
	if err != nil {
		return PreparationResult{}, err
	}
	if proxyHealthOrder.Applied || proxyHealthOrder.BypassedAllAvoided {
		input.AuditCapture.AddGatewayMetadata("upstream_bucket_health_avoidance", map[string]any{
			"applied":            proxyHealthOrder.Applied,
			"avoidedBucketKeys":  proxyHealthOrder.AvoidedBucketKeys,
			"avoidedProxyKeys":   proxyHealthOrder.AvoidedProxyKeys,
			"avoidedAccountIds":  proxyHealthOrder.AvoidedAccountIDs,
			"halfOpenBucketKeys": proxyHealthOrder.HalfOpenBucketKeys,
			"halfOpenAccountIds": proxyHealthOrder.HalfOpenAccountIDs,
			"bypassedAllAvoided": proxyHealthOrder.BypassedAllAvoided,
		})
	}

	clientIpAccountAvoidance, err := e.ClientIPAvoidance.OrderAsync(ctx, proxyHealthOrder.Accounts, ClientIPAvoidanceScope{
		SystemAccountID: input.SystemAccountID,
		APIKeyID:        input.APIKeyID,
		GroupID:         input.GroupID,
		ClientIP:        input.ClientIP,
	}, input.ModelPriority)
	if err != nil {
		return PreparationResult{}, err
	}
	if clientIpAccountAvoidance.Applied || clientIpAccountAvoidance.BypassedAllAvoided {
		input.AuditCapture.AddGatewayMetadata("client_ip_account_avoidance", map[string]any{
			"applied":            clientIpAccountAvoidance.Applied,
			"avoidedAccountIds":  clientIpAccountAvoidance.AvoidedAccountIDs,
			"bypassedAllAvoided": clientIpAccountAvoidance.BypassedAllAvoided,
		})
	}

	// 客户端来源级失败避让是文本对话调度维度（对话与非对话媒体调度分离设计
	// §3.2）：媒体创建域不消费来源避让排序，也不产生来源避让写面（失败派发
	// 器媒体域切断记录）。
	clientSourceAvoidance := AvoidanceOrder{Accounts: clientIpAccountAvoidance.Accounts}
	if !isNonConversationDispatchLane(input.RequestLane) {
		clientSourceAvoidance, err = e.ClientSourceAvoidance.OrderAsync(ctx, clientIpAccountAvoidance.Accounts, input.ClientStrategy, input.ModelPriority)
		if err != nil {
			return PreparationResult{}, err
		}
	}
	if clientSourceAvoidance.Applied || clientSourceAvoidance.BypassedAllAvoided {
		input.AuditCapture.AddGatewayMetadata("client_source_account_avoidance", map[string]any{
			"applied":            clientSourceAvoidance.Applied,
			"failureCount":       clientSourceAvoidance.FailureCount,
			"avoidedAccountIds":  clientSourceAvoidance.AvoidedAccountIDs,
			"bypassedAllAvoided": clientSourceAvoidance.BypassedAllAvoided,
		})
	}

	latencyDegradedAccountIDs := make(map[string]struct{}, len(latencyDegradationOrder.DegradedAccountIDs))
	for _, id := range latencyDegradationOrder.DegradedAccountIDs {
		latencyDegradedAccountIDs[id] = struct{}{}
	}
	// C308-2：层内统一尾部分区使用的降级/回避集合。降级来源「全员降级」旁路
	// 时不参与分区（保留原顺序）；回避来源各自「全员回避」旁路时不参与合并。
	partitionDegradedAccountIDs := latencyDegradedAccountIDs
	if hotQualityModeFor(input.NormalRouteSpeedFirstConfig) != HotQualityModeSpeedFirst ||
		latencyDegradationOrder.BypassedAllDegraded {
		partitionDegradedAccountIDs = nil
	}
	avoidedAccountIDs := mergedAvoidedAccountIDs(
		proxyHealthOrder.AvoidedAccountIDs, proxyHealthOrder.BypassedAllAvoided,
		clientIpAccountAvoidance.AvoidedAccountIDs, clientIpAccountAvoidance.BypassedAllAvoided,
		clientSourceAvoidance.AvoidedAccountIDs, clientSourceAvoidance.BypassedAllAvoided,
	)
	readyPreparation, err := p.prepareQuotaAndCapacityReadyAccounts(ctx, quotaCapacityInput{
		input:                        input,
		accounts:                     clientSourceAvoidance.Accounts,
		dispatchOrderingOptions:      dispatchOrderingOptions,
		latencyDegradedAccountIDs:    latencyDegradedAccountIDs,
		partitionDegradedAccountIDs:  partitionDegradedAccountIDs,
		avoidedAccountIDs:            avoidedAccountIDs,
		hotQualityMode:               hotQualityModeFor(input.NormalRouteSpeedFirstConfig),
		eligibleFirstPrimaryDispatch: input.UsageContext.TrafficSource == "gateway",
		prepareStartedAtMs:           prepareStartedAtMs,
	})
	if err != nil {
		return PreparationResult{}, err
	}
	if readyPreparation.Outcome != PreparationOutcomeReady {
		return readyPreparation, nil
	}
	readyAccounts := readyPreparation.Accounts

	// Session affinity claim (Node: claimOpenAIAccountForSessionAsync).
	{
		accountsBeforeSessionAffinityClaim := readyAccounts
		proposedAccountID := ""
		if len(readyAccounts) > 0 {
			proposedAccountID = readyAccounts[0].ID
		}
		claimedAccountID := ""
		ownerEstablished := true
		if proposedAccountID != "" {
			claimScope := AffinityScope{
				SystemAccountID: input.SystemAccountID,
				APIKeyID:        input.APIKeyID,
				GroupID:         input.GroupID,
			}
			if claimState, ok := e.Affinity.(SessionAffinityClaimStatePort); ok {
				claimedAccountID, ownerEstablished, _ = claimState.ClaimWithStateAsync(ctx, input.SessionAffinityKey, proposedAccountID, claimScope)
			} else {
				claimedAccountID, _ = e.Affinity.ClaimAsync(ctx, input.SessionAffinityKey, proposedAccountID, claimScope)
			}
		}
		containsClaimed := false
		for _, account := range readyAccounts {
			if account.ID == claimedAccountID {
				containsClaimed = true
				break
			}
		}
		// 硬满 owner 不重排：容量排序已把它降位，claim 重排若再把它提回首位会
		// 让每个请求先撞满账户；同层 latch 由最终成功重绑收敛。
		claimedBusy := false
		if claimedAccountID != "" {
			for _, accountID := range readyPreparation.CapacityBusyAccountIDs {
				if accountID == claimedAccountID {
					claimedBusy = true
					break
				}
			}
			if !claimedBusy {
				for _, account := range readyAccounts {
					if account.ID != claimedAccountID || account.CurrentConcurrency == nil {
						continue
					}
					if *account.CurrentConcurrency >= accountHardConcurrencyLimit(account) {
						claimedBusy = true
					}
					break
				}
			}
		}
		// T304（账户亲和同层单向粘性与会话名额设计）：准备管线前半段（热质量
		// 排序 + 降级尾分区）已把运行态降级账户排到尾部；其后的亲和 claim 二次
		// 排序与名额前移不得再把降级 owner 提回首部。守卫只在 speed_first、该
		// owner 确实在降级集合内、且不是「全员降级旁路」时生效：全员降级时
		// 降级尾分区本身被旁路（保留原候选顺序），亲和仍应在原顺序内生效，
		// 否则全量降级分组的 owner 会被误抑制、每请求跨账户切换（T304 复审
		// P1-1）。
		latencyDegradedOwner := false
		if claimedAccountID != "" && hotQualityModeFor(input.NormalRouteSpeedFirstConfig) == HotQualityModeSpeedFirst &&
			!latencyDegradationOrder.BypassedAllDegraded {
			_, latencyDegradedOwner = latencyDegradedAccountIDs[claimedAccountID]
		}
		// C308-2：被回避的 owner 与降级 owner 同权，不得由亲和/名额前移提回同层
		// 非回避 peer 之前。分区本身也会把 owner 压到回避桶，这里的守卫只负责
		// 阻止「无条件提首」的 moveAccountToFront 与 ownerEstablished 误判。
		_, avoidedOwner := avoidedAccountIDs[claimedAccountID]
		claimedSoftBusy := false
		if !claimedBusy && claimedAccountID != "" && input.GroupAccess.SchedulingPolicy != nil {
			for _, account := range readyAccounts {
				if account.ID != claimedAccountID || account.CurrentConcurrency == nil {
					continue
				}
				claimedSoftBusy = input.GroupAccess.SchedulingPolicy.SoftBusy(*account.CurrentConcurrency, accountHardConcurrencyLimit(account))
				break
			}
		}
		if claimedAccountID != "" && claimedAccountID != proposedAccountID && containsClaimed && !claimedBusy && !latencyDegradedOwner {
			readyAccounts, err = e.Affinity.OrderAsync(ctx, readyAccounts, input.SessionAffinityKey, dispatchOrderingOptions)
			if err != nil {
				readyPreparation.ReleaseClientIPConcurrency()
				if readyPreparation.SettleHotQualityExplorationAfterDispatch != nil {
					_ = readyPreparation.SettleHotQualityExplorationAfterDispatch(ctx, "not_dispatched")
				}
				return PreparationResult{}, err
			}
			// T304 复审 N1 / C308-2：亲和比较器没有回避/降级/硬忙维度，二次排序
			// 会跨分区把降级/回避账户提回同层正常账户之前。排序后统一重做层内
			// 尾部分区（三类不良标记同权、硬忙最后；桶内保持亲和排序的相对顺序）。
			readyAccounts = partitionDispatchCandidatesByTier(readyAccounts, input.ModelPriority, partitionDegradedAccountIDs, avoidedAccountIDs)
			_ = accountsBeforeSessionAffinityClaim
		}
		readyPreparation.SessionAffinityOwnerAccountID = claimedAccountID
		readyPreparation.SessionAffinityOwnerEstablished = claimedAccountID != "" && ownerEstablished
		readyPreparation.SessionAffinityOwnerBusy = claimedBusy
		readyPreparation.SessionAffinityOwnerSoftBusy = claimedSoftBusy
		if input.SessionAffinityKey != "" && proposedAccountID != "" {
			winnerAvailable := false
			if claimedAccountID != "" {
				for _, account := range readyAccounts {
					if account.ID == claimedAccountID {
						winnerAvailable = true
						break
					}
				}
			}
			applied := len(readyAccounts) > 0 && readyAccounts[0].ID == claimedAccountID
			input.AuditCapture.AddGatewayMetadata("session_affinity_claim", map[string]any{
				"proposedAccountId":    proposedAccountID,
				"claimedAccountId":     claimedAccountID,
				"winnerAvailable":      winnerAvailable,
				"applied":              applied,
				"claimedBusy":          claimedBusy,
				"claimedSoftBusy":      claimedSoftBusy,
				"latencyDegradedOwner": latencyDegradedOwner,
				"avoidedOwner":         avoidedOwner,
			})
		}
		// 会话名额（P1）：owner 名额满时先等待，再回退到同层/其他层空闲名额。
		// preferred 提到候选首位：活跃会话优先原账户，新会话按名额分布。
		// T389：planSessionAffinitySlot 在 owner 层自身可选且其前存在可选层时
		// 返回未规划，避免此处的首选前移越过更高层或迁移等显式覆盖。
		slotPlan, preferredIndex, waitRemainingMs, slotPlanned := p.planSessionAffinitySlot(ctx, input, claimedAccountID, ownerEstablished && !claimedBusy && !latencyDegradedOwner && !avoidedOwner, latencyDegradedAccountIDs, avoidedAccountIDs, readyAccounts)
		// 名额首选前移的独立守卫：claim 重排走 OrderAsync（其比较器已对
		// softBusy 降位），而 moveAccountToFront 是无条件提首，所以这里必须
		// 同时挡硬忙、软阈值让位 owner 与运行态降级/回避 owner。硬忙会先撞满
		// owner；软忙会让软阈值让位失效、soft_threshold 重绑无从触发；降级/
		// 回避 owner 会被提回同层正常 peer 之前、使尾部分区失效（T304/C308-2）。
		// 名额回退到其他账户（preferred != owner）仍可前移。
		if preferredIndex > 0 && !((claimedBusy || claimedSoftBusy || latencyDegradedOwner || avoidedOwner) && slotPlan.PreferredAccountID == claimedAccountID) {
			readyAccounts = moveAccountToFront(readyAccounts, preferredIndex)
		}
		// 前移后重做统一层内分区：名额首选是软分配，不得把回避/降级账户提回
		// 同层正常账户之前（C308-2）。
		readyAccounts = partitionDispatchCandidatesByTier(readyAccounts, input.ModelPriority, partitionDegradedAccountIDs, avoidedAccountIDs)
		if slotPlanned {
			readyPreparation.SessionAffinityWaitPlanned = true
			readyPreparation.SessionAffinityWaitRemainingMs = waitRemainingMs
			if slotPlan.Fallback {
				readyPreparation.SessionAffinitySlotFallback = true
			}
			input.AuditCapture.AddGatewayMetadata("session_affinity_slot", map[string]any{
				"ownerAccountId":     claimedAccountID,
				"preferredAccountId": slotPlan.PreferredAccountID,
				"slotActive":         slotPlan.SlotActive,
				"fallback":           slotPlan.Fallback,
				"waitedMs":           slotPlan.WaitedMs,
			})
		}
	}

	readyPreparation.Accounts = readyAccounts
	readyPreparation.PrecheckHalfOpenEligible = precheckHalfOpenEligible
	// 通用调度排除集（设计 5.1）：来源避让阈值达成且排除集非空时固化排除集
	//（激活条件与原 turn 避让内核分支一致：阈值达成 && 排除账号非空）。
	if clientSourceAvoidance.ThresholdReached && len(clientSourceAvoidance.AvoidedAccountIDs) > 0 {
		readyPreparation.SchedulingExclusions = &SchedulingExclusions{
			ExcludedAccountIDs: append([]string(nil), clientSourceAvoidance.AvoidedAccountIDs...),
		}
	}
	// 分派段产出（设计 5.1）：在最终候选顺序（session affinity claim 之后）上
	// 沿序列切段。外层段类来源与切段规则见 buildDispatchSegments 注释；生成
	// 只投影既有顺序与元数据，不触发任何硬门。
	readyPreparation.DispatchSegments = buildDispatchSegments(readyAccounts, input.ModelPriority, dispatchOuterSegmentClassOf(
		hotQualityModeFor(input.NormalRouteSpeedFirstConfig) == HotQualityModeSpeedFirst && len(latencyDegradedAccountIDs) > 0,
		latencyDegradedAccountIDs,
		clientIpAccountAvoidance.Applied,
		newAccountIDSet(clientIpAccountAvoidance.AvoidedAccountIDs),
	))

	// W1b：候选准备完成——把窗口既有决策数据汇成可序列化摘要。写入审计
	// metadata 标签（门控沿用现有审计开关，不绕过），并经进程级观察槽发出
	//（组合根装配 gateway_dispatch_decision slog 日志；每请求含每次重派
	// 至多一条）。fallback/completed 终态出口的同构决策事件由
	// emitTerminalDispatchDecision 在各自出口直接产出（2026-10-02 起，见
	// docs/functions/网关全链路轨迹日志设计.md 能力二"准备期终态出口摘要"），
	// 与本 ready 出口互斥。
	decisionSummary := BuildDispatchDecisionSummary(DispatchDecisionSummaryInput{
		Outcome:        PreparationOutcomeReady,
		CandidateTotal: len(input.CandidateAccounts),
		Eligible:       readyAccounts,
		ModelPriority:  input.ModelPriority,
		// W1b 续：预过滤跳过明细从端口类型投影回引擎侧同形结构。
		PreFilterSkipped: accountSkipsOfPreFilter(input.PreFilterSkipped),
		Busy:             readyPreparation.CapacityBusyAccountIDs,
		Suppressed:       localSuppressionFilter.SuppressedAccountIDs,
		Degraded: append(append([]string{}, runtimeDegradationOrder.DegradedAccountIDs...),
			latencyDegradationOrder.DegradedAccountIDs...),
		Avoided: append(append(append([]string{},
			proxyHealthOrder.AvoidedAccountIDs...),
			clientIpAccountAvoidance.AvoidedAccountIDs...),
			clientSourceAvoidance.AvoidedAccountIDs...),
		// 期二（缓存率设计 5.6）：最终生效那次 OrderAsync 排序的解释，
		// 来自准备结果，不用零值占位。
		HotQualityExplanation: readyPreparation.HotQualityOrderExplanation,
	})
	input.AuditCapture.AddGatewayMetadata("gateway_dispatch_candidates", decisionSummary.AuditMetadata())
	notifyDispatchDecisionObserver(DispatchDecisionEvent{
		Outcome:         PreparationOutcomeReady,
		TraceID:         input.UsageContext.TraceID,
		SystemAccountID: input.SystemAccountID,
		APIKeyID:        input.APIKeyID,
		GroupID:         input.GroupID,
		TrafficSource:   input.UsageContext.TrafficSource,
		DurationMs:      gatewayupstream.NowMs() - prepareStartedAtMs,
		Summary:         decisionSummary,
	})
	return readyPreparation, nil
}

// quotaCapacityInput mirrors prepareQuotaAndCapacityReadyAccounts' input.
type quotaCapacityInput struct {
	input                        gatewaypreauth.DispatchPreparationInput
	accounts                     []AccountCandidate
	dispatchOrderingOptions      AffinityOrderingOptions
	latencyDegradedAccountIDs    map[string]struct{}
	partitionDegradedAccountIDs  map[string]struct{}
	avoidedAccountIDs            map[string]struct{}
	hotQualityMode               string
	eligibleFirstPrimaryDispatch bool
	// prepareStartedAtMs 是准备窗口起点（终态出口决策事件的 durationMs 基准，
	// 与 ready 出口同一窗口起点）。
	prepareStartedAtMs int64
}

// accountSkipsOfPreFilter 把端口层的预过滤跳过明细投影回引擎侧同形结构
// （gatewaypreauth.AccountSkipDetail 与 AccountSkip 的 id/reason 键一致）。
func accountSkipsOfPreFilter(details []gatewaypreauth.AccountSkipDetail) []AccountSkip {
	if len(details) == 0 {
		return nil
	}
	out := make([]AccountSkip, 0, len(details))
	for _, detail := range details {
		out = append(out, AccountSkip{AccountID: detail.AccountID, Reason: detail.Reason})
	}
	return out
}

// hotQualityModeFor mirrors hotQualityModeFor.
func hotQualityModeFor(config *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig) string {
	if config != nil {
		return HotQualityModeSpeedFirst
	}
	return HotQualityModeCostFirst
}

func groupTypeOf(groupAccess gatewayruntimecache.GroupUsageAccessMetadata) string {
	if groupAccess.GroupType == nil {
		return ""
	}
	return *groupAccess.GroupType
}

func isAccountProbeTrafficSource(trafficSource string) bool {
	// usage/traffic-source.ts isAccountProbeTrafficSource.
	return trafficSource == "probe" || trafficSource == "health_check"
}

// partitionDispatchCandidatesByTier 在调度层内执行统一尾部分区（C308-2）：
// 层内顺序为「无不良标记 → 单一不良标记（回避或降级）→ 双重不良标记 →
// 硬忙」。硬忙始终位于同层最后；回避（代理健康/ClientIP/客户端来源三类并集）
// 与运行态降级同权，按标记数量分桶，桶内保持传入相对顺序（热质量/亲和/名额
// 排序只在桶内生效）。层序沿用候选首次出现顺序，不跨层提拔或合并。
//
// 只有存在降级或回避标记时才重排；两个集合都为空时原样返回，避免无标记的
// 常规请求为分区付出分配成本。降级集合的「全员降级旁路」由调用方先行清空，
// 回避集合里已旁路的来源也由调用方排除。
func partitionDispatchCandidatesByTier(
	candidates []AccountCandidate,
	modelPriority *gatewayrouting.GatewayAccountModelPriority,
	degradedIDs map[string]struct{},
	avoidedIDs map[string]struct{},
) []AccountCandidate {
	if len(candidates) < 2 || (len(degradedIDs) == 0 && len(avoidedIDs) == 0) {
		return candidates
	}
	tierOrder := make([]DispatchPriorityTier, 0, len(candidates))
	groups := make(map[DispatchPriorityTier][]AccountCandidate, len(candidates))
	for _, account := range candidates {
		tier := dispatchPriorityTierOf(account, modelPriority)
		if _, seen := groups[tier]; !seen {
			tierOrder = append(tierOrder, tier)
		}
		groups[tier] = append(groups[tier], account)
	}
	ordered := make([]AccountCandidate, 0, len(candidates))
	buckets := make([][]AccountCandidate, 4)
	for _, tier := range tierOrder {
		for index := range buckets {
			buckets[index] = buckets[index][:0]
		}
		for _, account := range groups[tier] {
			bucket := candidateTailBucket(account, degradedIDs, avoidedIDs)
			buckets[bucket] = append(buckets[bucket], account)
		}
		for index := range buckets {
			ordered = append(ordered, buckets[index]...)
		}
	}
	return ordered
}

// candidateTailBucket 返回层内分区桶位：0 正常、1 单一不良标记、2 双重不良
// 标记、3 硬忙。回避与降级同为不良标记，不设域间优先级。
func candidateTailBucket(account AccountCandidate, degradedIDs, avoidedIDs map[string]struct{}) int {
	current := 0
	if account.CurrentConcurrency != nil {
		current = *account.CurrentConcurrency
	}
	if current >= accountHardConcurrencyLimit(account) {
		return 3
	}
	bucket := 0
	if _, avoided := avoidedIDs[account.ID]; avoided {
		bucket++
	}
	if _, degraded := degradedIDs[account.ID]; degraded {
		bucket++
	}
	return bucket
}

// mergedAvoidedAccountIDs 合并三类回避来源的账户集；已「全员回避」旁路的
// 来源不参与合并——该来源当轮不重排，不应以全员标记压制其他来源的回避信号。
func mergedAvoidedAccountIDs(proxyHealthIDs []string, proxyHealthBypassed bool, clientIPIDs []string, clientIPBypassed bool, clientSourceIDs []string, clientSourceBypassed bool) map[string]struct{} {
	merged := make(map[string]struct{})
	appendIDs := func(ids []string, bypassed bool) {
		if bypassed {
			return
		}
		for _, id := range ids {
			if id != "" {
				merged[id] = struct{}{}
			}
		}
	}
	appendIDs(proxyHealthIDs, proxyHealthBypassed)
	appendIDs(clientIPIDs, clientIPBypassed)
	appendIDs(clientSourceIDs, clientSourceBypassed)
	if len(merged) == 0 {
		return nil
	}
	return merged
}

// prepareQuotaAndCapacityReadyAccounts mirrors
// prepareQuotaAndCapacityReadyAccounts（窗口级授权配额批查已随授权额度退役
// 移除；候选直通容量排序）.
func (p *CandidatePipeline) prepareQuotaAndCapacityReadyAccounts(ctx context.Context, input quotaCapacityInput) (PreparationResult, error) {
	e := p.engine
	req := input.input
	var capacityBusyAccountIDs []string
	accounts := input.accounts
	var hotQualityExplorationReservation *HotQualityReservation
	var settleHotQualityExplorationAfterDispatch func(ctx context.Context, outcome string) error
	// 期二（缓存率设计 5.6）：最终生效排序的解释，随 ready 出口/终态决策
	// 摘要带出。
	var hotQualityExplanation *gatewayhotquality.HotQualityCandidateSelectionExplanation
	var err error

	if len(accounts) == 0 {
		if err := req.RouteCoordinator.CompleteFailure(ctx, gatewayrouting.GatewayRouteFinalFailure{
			StatusCode: 503,
			Message:    "没有可用的上游账户",
			ErrorType:  "service_unavailable",
			ErrorCode:  "no_available_upstream_account",
			ErrorPhase: "dispatch",
		}); err != nil {
			return PreparationResult{}, err
		}
		emitTerminalDispatchDecision(req, input.prepareStartedAtMs, PreparationOutcomeCompleted, "", DispatchDecisionSummaryInput{
			HotQualityExplanation: hotQualityExplanation,
		})
		return PreparationResult{Outcome: PreparationOutcomeCompleted}, nil
	}

	// tierTailPartition 是热质量排序后的统一层内尾部分区（C308-2）：回避、
	// 降级、硬忙共用同一分区语义。降级集合已按「全员降级旁路」过滤；两个
	// 集合都为空时原样返回（无标记常规请求零额外分配）。
	tierTailPartition := func(candidates []AccountCandidate) []AccountCandidate {
		return partitionDispatchCandidatesByTier(candidates, req.ModelPriority, input.partitionDegradedAccountIDs, input.avoidedAccountIDs)
	}
	applyHotQualityOrder := func() error {
		// 非对话调度域豁免文本调度优化机制（对话与非对话媒体调度分离设计
		// §3.2 + 音频视频模型接入与统一媒体网关设计 §3 车道行为规则 +
		// 2026-10-04 主代理裁决）：audio/video/realtime lane 沿 2026-10-04
		// 裁决豁免；T10 落地后图像创建同属 StatelessMediaDispatch 域一并豁免
		// ——不排序、不报错、不归并 text、不污染文本质量统计，候选保持既有
		// 顺序走普通派发；独立媒体质量维度留作后续增强。
		if isNonConversationDispatchLane(req.RequestLane) {
			return nil
		}
		// 硬忙候选不进入热质量比较：否则层内质量重排会把硬忙账户提回健康
		// peer 之前；排序完成后整体追加到尾部，保持「hardBusy 永远最后」。
		var hardBusyAccounts []AccountCandidate
		accounts, hardBusyAccounts = splitHardBusyForHotQuality(accounts)
		// 软阈值是层内第一顺位键：热质量排序必须感知 softBusy，否则层内
		// 质量重排会把软忙账户重新提到非软忙 peer 之前（契约 §3.1）。
		softBusyAccountIDs := softBusyAccountIDsFor(accounts, req.GroupAccess.SchedulingPolicy)
		hotQualityOrder, err := e.HotQuality.OrderAsync(ctx, HotQualityOrderInput{
			Accounts:                     accounts,
			ModelPriority:                req.ModelPriority,
			Mode:                         input.hotQualityMode,
			SystemAccountID:              req.SystemAccountID,
			RouteStrategyID:              req.RouteStrategyID,
			GroupID:                      req.GroupID,
			RequestLane:                  req.RequestLane,
			Model:                        requestModelOrEmpty(req.Req),
			RequestID:                    req.UsageContext.TraceID,
			LatencyDegradedAccountIDs:    input.latencyDegradedAccountIDs,
			SoftBusyAccountIDs:           softBusyAccountIDs,
			EligibleFirstPrimaryDispatch: input.eligibleFirstPrimaryDispatch,
		})
		if err != nil {
			return err
		}
		accounts = hotQualityOrder.Accounts
		if len(hardBusyAccounts) > 0 {
			combined := make([]AccountCandidate, 0, len(accounts)+len(hardBusyAccounts))
			combined = append(combined, accounts...)
			combined = append(combined, hardBusyAccounts...)
			accounts = combined
		}
		// C308-2：热质量只在层内桶内排序；排序完成后统一执行层内尾部分区
		//（降级/回避/硬忙）。无标记时原样返回既有顺序（硬忙仍按上面的显式
		// 追加保持最后）。
		accounts = tierTailPartition(accounts)
		hotQualityExplorationReservation = hotQualityOrder.ExplorationReservation
		settleHotQualityExplorationAfterDispatch = hotQualityOrder.SettleExplorationAfterDispatch
		// 期二（设计 5.6）：带出该次排序的决策解释，作为最终生效排序事实。
		hotQualityExplanation = hotQualityOrder.Explanation
		if hotQualityOrder.DispatchIntent == "same_tier_exploration" || len(hotQualityOrder.QualityReorderedTierKeys) > 0 {
			req.AuditCapture.AddGatewayMetadata("hot_quality_candidate_selection", map[string]any{
				"dispatchIntent":                 hotQualityOrder.DispatchIntent,
				"selectedAccountId":              hotQualityOrder.SelectedAccountID,
				"explorationStatus":              hotQualityOrder.ExplorationStatus,
				"qualityReorderedTierKeys":       hotQualityOrder.QualityReorderedTierKeys,
				"latencyDegradedOverrideApplied": hotQualityOrder.LatencyDegradedOverrideApplied,
			})
		}
		return nil
	}

	capacityBusy, err := AreGatewayAccountsCapacityBusyForLaneAsync(ctx, e.Concurrency, accounts, gatewayprotoLane(req.RequestLane), req.GroupAccess.SchedulingPolicy)
	if err != nil {
		return PreparationResult{}, err
	}
	if capacityBusy {
		fallbackAttempted, fallbackContext, err := p.requestRouteFallback(ctx, req, accounts, "group_capacity_busy")
		if err != nil {
			return PreparationResult{}, err
		}
		if fallbackAttempted {
			emitTerminalDispatchDecision(req, input.prepareStartedAtMs, PreparationOutcomeFallback, "group_capacity_busy", DispatchDecisionSummaryInput{
				HotQualityExplanation: hotQualityExplanation,
			})
			return PreparationResult{Outcome: PreparationOutcomeFallback, Reason: "group_capacity_busy", Context: fallbackContext}, nil
		}
	}
	// W1b：lane 容量排序同时带出排序前快照中的 busy 候选 ID（busy 候选
	// 仍留在窗口内，仅排序降位）。
	accounts, capacityBusyAccountIDs, err = OrderGatewayAccountsByLaneCapacityAvailabilityWithBusyAsync(ctx, e.Concurrency, accounts, gatewayprotoLane(req.RequestLane), req.GroupAccess.SchedulingPolicy, req.ModelPriority)
	if err != nil {
		return PreparationResult{}, err
	}
	if err := applyHotQualityOrder(); err != nil {
		return PreparationResult{}, err
	}
	// Keep busy candidates in the dispatch context (the upstream dispatcher
	// owns bounded capacity waiting).

	var releaseClientIPConcurrency func() = noopRelease
	var releaseOnce sync.Once
	releaseClientIPConcurrencyOnce := func() {
		releaseOnce.Do(func() {
			releaseClientIPConcurrency()
		})
	}

	// 单 IP 并发闸口：API Key 级 clientIpConcurrencyLimit 生效，-1 时服务
	// 直接返回 disabled/acquired，零额外开销。未装配（组合测试/降级）时跳过。
	if e.ClientIPConcurrency != nil {
		clientIpConcurrency, err := e.ClientIPConcurrency.Acquire(ctx, ClientIPConcurrencyInput{
			SystemAccountID: req.SystemAccountID,
			GroupID:         req.GroupID,
			APIKeyID:        req.APIKeyID,
			ClientIP:        req.ClientIP,
			Limit:           req.APIKeyClientIPConcurrencyLimit,
			Signal:          req.Signal,
		})
		if err != nil {
			return PreparationResult{}, err
		}
		if clientIpConcurrency.Acquired && clientIpConcurrency.Release != nil {
			releaseClientIPConcurrency = clientIpConcurrency.Release
		}
		if clientIpConcurrency.Enabled {
			req.AuditCapture.AddGatewayMetadata("client_ip_concurrency", clientIpConcurrencyAuditMetadata(clientIpConcurrency))
		}
		if !clientIpConcurrency.Acquired {
			if signalAborted(req.Signal) || resWritableEnded(ctx) {
				emitTerminalDispatchDecision(req, input.prepareStartedAtMs, PreparationOutcomeCompleted, "", DispatchDecisionSummaryInput{
					HotQualityExplanation: hotQualityExplanation,
				})
				return PreparationResult{Outcome: PreparationOutcomeCompleted}, nil
			}
			if err := req.RouteCoordinator.CompleteFailure(ctx, gatewayrouting.GatewayRouteFinalFailure{
				StatusCode:         429,
				Message:            clientIpConcurrencyFailureMessage(clientIpConcurrency),
				ErrorType:          "rate_limit_exceeded",
				ErrorCode:          "rate_limit_exceeded",
				ErrorPhase:         "dispatch",
				FailureAttribution: "gateway_capacity",
			}); err != nil {
				return PreparationResult{}, err
			}
			emitTerminalDispatchDecision(req, input.prepareStartedAtMs, PreparationOutcomeCompleted, "", DispatchDecisionSummaryInput{
				HotQualityExplanation: hotQualityExplanation,
			})
			return PreparationResult{Outcome: PreparationOutcomeCompleted}, nil
		}
		if signalAborted(req.Signal) || resWritableEnded(ctx) {
			releaseClientIPConcurrencyOnce()
			emitTerminalDispatchDecision(req, input.prepareStartedAtMs, PreparationOutcomeCompleted, "", DispatchDecisionSummaryInput{
				HotQualityExplanation: hotQualityExplanation,
			})
			return PreparationResult{Outcome: PreparationOutcomeCompleted}, nil
		}
	}

	return PreparationResult{
		Outcome:                                  PreparationOutcomeReady,
		Accounts:                                 accounts,
		ReleaseClientIPConcurrency:               releaseClientIPConcurrencyOnce,
		HotQualityExplorationReservation:         hotQualityExplorationReservation,
		SettleHotQualityExplorationAfterDispatch: settleHotQualityExplorationAfterDispatch,
		CapacityBusyAccountIDs:                   capacityBusyAccountIDs,
		HotQualityOrderExplanation:               hotQualityExplanation,
	}, nil
}

func clientIpConcurrencyAuditMetadata(decision ClientIPConcurrencyDecision) map[string]any {
	if !decision.Enabled {
		return map[string]any{"enabled": false}
	}
	if decision.Acquired {
		return map[string]any{
			"enabled":                true,
			"acquired":               true,
			"current":                decision.Current,
			"limit":                  decision.Limit,
			"waitedMs":               decision.WaitedMs,
			"queued":                 decision.Queued,
			"queueSizeBeforeAcquire": decision.QueueSizeBeforeAcquire,
		}
	}
	return map[string]any{
		"enabled":   true,
		"acquired":  false,
		"reason":    decision.Reason,
		"current":   decision.Current,
		"limit":     decision.Limit,
		"waitedMs":  decision.WaitedMs,
		"queueSize": decision.QueueSize,
	}
}

func clientIpConcurrencyFailureMessage(decision ClientIPConcurrencyDecision) string {
	// 限制自 2026-11-19 起配置在 API Key（API Key 单 IP 并发限制设计 §2.1），
	// 文案不再指向分组，避免用户误以为要改分组策略。
	return "当前 IP 并发已达到限制，请稍后重试"
}

func noopRelease() {}

func signalAborted(signal context.Context) bool {
	return signal != nil && signal.Err() != nil
}

// resWritableEnded mirrors input.res.writableEnded: the Go response writer
// closure is injected on the engine (G20 wires the downstream writer state).
var resWritableEnded = func(ctx context.Context) bool { return false }

func requestModelOrEmpty(req *gatewaypreauth.GatewayRequest) string {
	if model, ok := gatewaypreauth.RequestModel(req); ok {
		return model
	}
	return ""
}

// isNonConversationDispatchLane 判定非对话调度域车道（对话与非对话媒体调度
// 分离设计 §1/§5：StatelessMediaDispatch = 图像/音频/视频；realtime 沿
// 2026-10-04 热质量豁免裁决一并豁免）。lane → 域映射唯一权威源是
// gatewayproto.DispatchDomainOfLane，不在此重复维护词表。
func isNonConversationDispatchLane(lane string) bool {
	return gatewayproto.DispatchDomainOfLane(gatewayproto.RequestLane(lane)) != gatewayproto.DispatchDomainConversation
}
