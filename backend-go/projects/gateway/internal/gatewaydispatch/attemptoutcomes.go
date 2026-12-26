package gatewaydispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaysession"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// handleUpstreamAttemptResponse + handleUpstreamAttemptError: the response-ok
// / failed-response / error branches of the attempt loop
// (dispatch/upstream-dispatch.ts).

// newConfirmGroupAffinityFunc 构造组级会话黏性的最终成功写回闭包（策略路由分
// 组会话亲和设计 §5）：把最终成功派发账户所属分组写回/创建组绑定。无组亲和键、
// 无落组或端口未装配时返回 nil。捕获 WithoutCancel 上下文，与 Key 指纹写回同
// 一请求生命周期语义。
func newConfirmGroupAffinityFunc(port GroupAffinityPort, ctx context.Context, groupAffinityKey, routeStrategyID, groupID string) func() {
	if port == nil || groupAffinityKey == "" || groupID == "" {
		return nil
	}
	writeCtx := context.WithoutCancel(ctx)
	return func() {
		port.RememberGroupAsync(writeCtx, groupAffinityKey, routeStrategyID, groupID)
	}
}

// newConfirmSessionAffinityRebindFunc 构造账户亲和同层 latch 的最终成功结算
// 闭包：同 owner 刷新 30 分钟 lease；owner 变化时先记跨账户切换，容量拒绝 +
// 同层且端口实现 RebindAsync 时 CAS 重绑到成功账户（跨层/非容量变化只记指标，
// 不改绑）。端口未实现可选 RebindAsync 面（测试 fake/降级）时仅保留跨账户计数
// 句柄；无会话键/owner/成功账户时返回 nil，链面 nil 检查自然跳过。
func newConfirmSessionAffinityRebindFunc(port SessionAffinityPort, ctx context.Context, sessionAffinityKey, expectedOwner, newOwner string, expectedOwnerEstablished, expectedOwnerUnavailable, expectedOwnerSoftBusy, slotFallback, sameLayer bool, scope AffinityScope, auditCapture AuditCapture) func() {
	if port == nil || sessionAffinityKey == "" || expectedOwner == "" || newOwner == "" {
		return nil
	}
	rebind, canRebind := port.(SessionAffinityRebindPort)
	writeCtx := context.WithoutCancel(ctx)
	if expectedOwner != newOwner {
		eligible := (expectedOwnerUnavailable || expectedOwnerSoftBusy || slotFallback) && (sameLayer || slotFallback) && canRebind
		reason := "capacity"
		switch {
		case slotFallback:
			reason = "slot_fallback"
		case !expectedOwnerUnavailable && expectedOwnerSoftBusy:
			reason = "soft_threshold"
		}
		return func() {
			// T308：既有会话的相邻请求未命中（成功账户 != claim owner）。
			// 新会话（established=false）首次请求不采样。
			if expectedOwnerEstablished {
				gatewayusage.RecordGatewaySessionAffinityAccountMissMetric()
			}
			gatewayusage.RecordGatewaySessionAffinityCrossAccountSwitchMetric()
			if !eligible {
				return
			}
			applied := rebind.RebindAsync(writeCtx, sessionAffinityKey, expectedOwner, newOwner, scope)
			gatewayusage.RecordGatewaySessionAffinityRebindMetric(reason, applied)
			if auditCapture.Nil() {
				return
			}
			auditCapture.AddGatewayMetadata("session_affinity_rebind", map[string]any{
				"fromAccountId": expectedOwner,
				"toAccountId":   newOwner,
				"reason":        reason,
				"sameLayer":     sameLayer,
				"slotFallback":  slotFallback,
				"applied":       applied,
			})
		}
	}
	if expectedOwner == newOwner {
		return func() {
			// T308：既有会话的相邻请求命中（成功账户 == claim owner）。新会话
			// 首次请求只是 claim 占位，不采样。
			if expectedOwnerEstablished {
				gatewayusage.RecordGatewaySessionAffinityAccountHitMetric()
			}
			if !canRebind {
				return
			}
			applied := rebind.RebindAsync(writeCtx, sessionAffinityKey, expectedOwner, newOwner, scope)
			gatewayusage.RecordGatewaySessionAffinityRebindMetric("success", applied)
			if auditCapture.Nil() {
				return
			}
			auditCapture.AddGatewayMetadata("session_affinity_rebind", map[string]any{
				"fromAccountId": expectedOwner,
				"toAccountId":   newOwner,
				"reason":        "success",
				"sameLayer":     sameLayer,
				"slotFallback":  false,
				"applied":       applied,
			})
		}
	}
	return nil
}

// newConfirmSessionAffinitySlotFunc 构造最终成功后的名额结算闭包：把成功
// 账户写入/刷新名额表，owner 变化时释放旧名额；名额满时 LRU 驱逐最久空闲
// 会话。端口未实现（memory 降级/测试）返回 nil。
func newConfirmSessionAffinitySlotFunc(port SessionAffinityPort, ctx context.Context, sessionAffinityKey, expectedOwner, newOwner string, concurrencyLimit, rpmLimit int, slotFallback bool, auditCapture AuditCapture) func() {
	slotPort, ok := port.(SessionAffinitySlotPort)
	if !ok || sessionAffinityKey == "" || newOwner == "" {
		return nil
	}
	writeCtx := context.WithoutCancel(ctx)
	cap := gatewaysession.SessionSlotCap(concurrencyLimit, rpmLimit)
	return func() {
		applied := slotPort.ConfirmSessionSlot(writeCtx, sessionAffinityKey, expectedOwner, newOwner, cap)
		// 只在实际成功账户不同于原 owner 且名额结算应用成功时计名额回退，
		// 与 rebind reason=slot_fallback 的 applied 口径对齐。
		if applied && slotFallback && expectedOwner != "" && expectedOwner != newOwner {
			gatewayusage.RecordGatewaySessionAffinitySlotFallbackMetric()
		}
		if auditCapture.Nil() {
			return
		}
		auditCapture.AddGatewayMetadata("session_affinity_slot_confirm", map[string]any{
			"fromAccountId": expectedOwner,
			"toAccountId":   newOwner,
			"cap":           cap,
			"slotFallback":  slotFallback,
			"applied":       applied,
		})
	}
}

// sessionAffinityOwnerWasCapacityRejected 报告 owner 是否在本请求被本地容量
// 拒绝（当前整池轮次的失败集合；owner 在成功轮次仍被排到前面时即可命中）。
func sessionAffinityOwnerWasCapacityRejected(failures []AccountCapacityLimitFailure, ownerID string) bool {
	if ownerID == "" {
		return false
	}
	for _, failure := range failures {
		if failure.account.ID == ownerID {
			return true
		}
	}
	return false
}

// sessionAffinitySameLayer 用四元调度层比较 owner 与最终成功账户；owner 不在
// 本请求候选窗口（硬过滤/已删除）时返回 false，P0 不重绑。
func sessionAffinitySameLayer(accounts []AccountCandidate, ownerID string, success AccountCandidate, priority *gatewayrouting.GatewayAccountModelPriority) bool {
	if ownerID == "" || ownerID == success.ID {
		return true
	}
	for _, account := range accounts {
		if account.ID != ownerID {
			continue
		}
		return dispatchPriorityTierOf(account, priority) == dispatchPriorityTierOf(success, priority)
	}
	return false
}

// rememberUpstreamAttemptFailure 结算现场构造来源避让 AccountFailure（调度慢
// 失败直切与墙钟收尾修复设计 §3 B1；2026-12-15 裁决收紧为真实传输失败）：
// 只有连接/首字节超时/读取中断/帧不完整等已证实的上游传输失败进入跨请求累计；
// 完整 HTTP 响应、代理建立失败、客户端取消、诊断流量与内部派发均不记账。
// 回调未注入（测试/内部派发）时 no-op；状态码取自结算后的 lastAttempt（传输
// 失败无状态码保持 nil），消息优先取 lastAttempt.Message，缺失回落调用方给定
// 的原始错误文案。
func rememberUpstreamAttemptFailure(args *FetchFirstAvailableUpstreamArgs, account AccountCandidate, upstreamURL, errorPhase string, lastAttempt *UpstreamAttempt, fallbackMessage string) {
	if args == nil || args.RememberUpstreamAttemptFailure == nil {
		return
	}
	failure := gatewayclientip.AccountFailure{
		AccountName:  account.Name,
		ErrorPhase:   errorPhase,
		ErrorMessage: fallbackMessage,
		Endpoint:     upstreamURL,
	}
	if lastAttempt != nil {
		if lastAttempt.HasStatus && lastAttempt.Status > 0 {
			status := int64(lastAttempt.Status)
			failure.StatusCode = &status
		}
		failure.ErrorCode = lastAttempt.ErrorCode
		if lastAttempt.Message != "" {
			failure.ErrorMessage = lastAttempt.Message
		}
	}
	args.RememberUpstreamAttemptFailure(account.ID, failure)
}

// 共享桶是旁路；只报告固定错误事件，避免底层错误泄露连接串等敏感信息。
func (e *Engine) recordUpstreamBucketFailure(ctx context.Context, account AccountCandidate, traceID string) {
	if e.ProxyHealth == nil {
		return
	}
	if err := e.ProxyHealth.RecordUpstreamFailureAsync(ctx, account, "upstream_transport_failure"); err != nil {
		slog.Warn("上游传输失败写入共享桶失败", "event", "gateway_upstream_bucket_failure_record_failed", "traceId", traceID, "accountId", account.ID)
	}
}

// 代理记忆原因常量。整池可恢复等待后的重扫只撤销连接级记忆（代理主机可能
// 在请求墙钟内恢复，允许重新解析/拨号），握手/隧道拒绝等终态必须保留。
const (
	proxyDispatchReasonConnect   = "代理连接失败"
	proxyDispatchReasonHandshake = "代理 TLS/握手失败"
	proxyDispatchReasonTunnel    = "代理隧道拒绝"
	proxyDispatchReasonTarget    = "代理无法到达目标"
	proxyDispatchReasonFallback  = "代理链路失败"
)

// ProxyFailureDispatchReason 是代理记忆在 proxy:skipped 尝试里展示的原因，
// 按两轴分类保留可诊断性（连接 / 握手 / 隧道范围）。导出给实时链复用同一
// 词表，避免两处文案漂移。
func ProxyFailureDispatchReason(kind ProxyFailureKind, scope ProxyFailureScope) string {
	switch kind {
	case ProxyFailureConnect:
		return proxyDispatchReasonConnect
	case ProxyFailureHandshake:
		return proxyDispatchReasonHandshake
	case ProxyFailureTunnel:
		if scope == ProxyFailureScopeTarget {
			return proxyDispatchReasonTarget
		}
		return proxyDispatchReasonTunnel
	default:
		return proxyDispatchReasonFallback
	}
}

// settleHandedOffKeyModelAttempt 结算「已交接给出站执行/响应处理链」的 Key
// 模型前台许可（BUG-0379 交接后出口收口）。许可交接（dispatchsingle.go
// pendingKeyModelAttempt = nil）之后，handleUpstreamAttemptResponse /
// handleUpstreamAttemptError 里既不随结果转出、也不落既有显式结算点的出口，
// 必须就地结算，否则前台许可与续租悬挂至 lease 过期。settle-once 幂等（首个
// 终态拥有租约，与既有结算点重复调用退化为回读）；outcome 沿用同处理链最近
// 兄弟分支（拿到响应 / 生命周期中止 → unknown，已证实上游启动未完成 →
// upstream_not_complete）；ctx 用 WithoutCancel（结算 IO 不随请求取消失效），
// 结算失败只记 warn，不改变请求结果与错误分类。
func settleHandedOffKeyModelAttempt(ctx context.Context, attempt *gatewayaccounteffects.GatewayKeyModelAttempt, upstreamNotComplete bool, exit string) {
	if attempt == nil {
		return
	}
	settleCtx := context.WithoutCancel(ctx)
	var err error
	if upstreamNotComplete {
		err = attempt.ReportUpstreamNotComplete(settleCtx)
	} else {
		err = attempt.ReportUnknown(settleCtx)
	}
	if err != nil {
		slog.Warn("交接后出口的 Key 模型前台许可结算失败",
			"event", "gateway_dispatch_post_handoff_key_model_permit_settle_failed",
			"exit", exit,
			"error", err.Error())
	}
}

// handleUpstreamAttemptResponse mirrors the `if (response.ok) {...}` block
// plus the failed-response tail of the attempt loop.
func (e *Engine) handleUpstreamAttemptResponse(ctx context.Context, c upstreamAttemptResponseContext) (responseKind, responseStopKind, error) {
	in := c.loop.in
	usageContext := c.loop.usageContext
	auditCapture := c.loop.auditCapture
	response := c.response

	*in.lastAttempt = &UpstreamAttempt{
		AccountID:                 c.account.ID,
		AccountName:               c.account.Name,
		ProviderCode:              c.account.VendorCode,
		ProviderProtocolProfileID: c.account.ProviderProtocolProfileID,
		ProtocolCode:              c.account.ProtocolCode,
		ProtocolVersion:           c.account.ProtocolVersion,
		UpstreamURL:               c.upstreamURL,
		Status:                    response.Status(),
		HasStatus:                 true,
	}

	if response.OK() {
		e.Affinity.RememberAsync(ctx, in.args.SessionAffinityKey, c.account.ID, AffinityScope{
			SystemAccountID: usageContext.SystemAccountID,
			APIKeyID:        usageContext.APIKeyID,
			GroupID:         usageContext.GroupID,
		})
		*c.loop.keepConcurrencySlotRef = true
		// R2 前移收回（BUG-0267 post-verdict 结算块）：confirmation 不再在拿到
		// 2xx 头部时前置 ReportFramingComplete——Node 在 body 处理完成后按实际
		// 结局分类结算（routes.ts:1865-1869），"2xx 但 body 中途死亡"被前置
		// 结算记成治愈证据（framing_complete → RECOVERING、失败证据清零）是
		// 方向性错误。结算移交链面 post-verdict 块（Node :1865-1877），句柄经
		// UpstreamDispatchResult 带出；R2 的租约悬挂担忧由链面响应轮 defer 的
		// 兜底结算覆盖（settleTransferredUpstreamAttemptsSafely，对齐 Node
		// :2509-2521）。失败/错误分支的前置结算保持不变（各分支的
		// ReportUnknown / ReportTransportFailure 见下文与 handleUpstreamAttemptError）。
		var responsePrecommitDeadlineAtMs *int64
		if in.requestLane != "image" && !in.coordination.GatewayRequestWallBudget.Unbounded {
			value := in.coordination.GatewayRequestWallBudget.DeadlineAtMs - gatewayrouting.DefaultGatewayFinalResponseReserveMs
			responsePrecommitDeadlineAtMs = &value
		}
		accountLockLeaseRelease := in.createAccountLockLeaseRelease(false)
		affinityOwnerID := in.args.SessionAffinityOwnerAccountID
		var affinityFailures []AccountCapacityLimitFailure
		if in.capacityLimitFailures != nil {
			affinityFailures = *in.capacityLimitFailures
		}
		affinityOwnerCapacityRejected := in.args.SessionAffinityOwnerBusy ||
			sessionAffinityOwnerWasCapacityRejected(affinityFailures, affinityOwnerID)
		affinitySameLayer := sessionAffinitySameLayer(in.args.Accounts, affinityOwnerID, c.account, in.args.ModelPriority)
		affinityScope := AffinityScope{
			SystemAccountID: usageContext.SystemAccountID,
			APIKeyID:        usageContext.APIKeyID,
			GroupID:         usageContext.GroupID,
		}
		// 成功侧结算闭包与请求生命周期解耦（BUG-0376）：本组闭包在链面成功
		// 结算块（响应已提交后）消费，客户端断连/请求截止会取消请求 ctx，
		// 闭包内的 DB/Redis 结算 IO 随之 context canceled 失败——生产表现为
		// ENGAGED 锁复位被跳过（gateway_account_lock_success_settlement_failed）
		// 与派发租约悬挂至 lease_until。成功证据在上游协议成功时已成立，不应
		// 依赖客户端连接存活；WithoutCancel 只解除取消/截止传播（保留 context
		// 值，仍随进程退出终止）。失败侧 aborted 跳过与 finally 兜底语义不变
		// （Node 对齐）。
		settleCtx := context.WithoutCancel(ctx)
		*c.loop.resultRef = &UpstreamDispatchResult{
			Account:              c.account,
			Response:             response,
			RequestBody:          c.loop.body,
			UpstreamURL:          c.upstreamURL,
			AuditAttemptID:       c.auditAttemptID,
			AttemptStartedAt:     c.attemptStartedAt,
			EffectiveServiceTier: c.loop.effectiveServiceTier,
			// BUG-0343：生效档位/思考级别随结果带出，链面成功终局回填 usage
			// 上下文（引擎只更新自己的值拷贝，链面读的是原始副本）。
			EffectiveReasoningEffort: c.loop.effectiveReasoningEffort,
			TimeoutProfile:           in.timeoutProfile,
			// BUG-0267：circuit/keyModel 句柄带出——链面 post-verdict 结算块按
			// body 实际结局分类结算（Node routes.ts:1865-1877）。key-model 准入
			// 让位路径（dispatchsingle.go 准入互斥）已把 circuit 句柄置 nil 并在
			// 引擎内 ReportUnknown，链面 nil 跳过语义自洽。
			AccountCircuitAttempt: in.accountCircuitAttempt,
			KeyModelAttempt:       c.keyModelAttempt,
			// 观测面带出本尝试的真实索引（与失败派发器输入同值域：
			// auditAttemptIndex 在每次真实尝试前自增，是该尝试的 1-based 序数）。
			AttemptIndex:       *c.attemptIndex,
			AuditAttemptIndex:  *in.auditAttemptIndex,
			ReleaseConcurrency: onceFunc(c.loop.concurrencySlot.Release),
			MarkFirstOutput:    c.markFirstOutput,
			// 组级会话黏性（策略路由分组会话亲和设计 §5）：闭包携带本尝试落组
			// 的组绑定写回，链面仅在最终协议成功结算消费一次（组 → 账户顺序
			// 由链面结算块保证）；写回失败只告警，不改写已完成响应。
			ConfirmGroupAffinity: newConfirmGroupAffinityFunc(e.GroupAffinity, settleCtx, in.args.GroupAffinityKey, in.args.RouteStrategyID, usageContext.GroupID),
			// 账户亲和同层 latch（同层单向粘性设计 §5.5）：同 owner 刷新 lease；
			// owner 变化且本请求容量拒绝 + 同层时 CAS 重绑到成功账户。链面仅在
			// 最终协议成功结算消费一次（组 → 账户顺序中的“账户”层）。
			ConfirmSessionAffinityRebind:         newConfirmSessionAffinityRebindFunc(e.Affinity, settleCtx, in.args.SessionAffinityKey, affinityOwnerID, c.account.ID, in.args.SessionAffinityOwnerEstablished, affinityOwnerCapacityRejected, in.args.SessionAffinityOwnerSoftBusy, in.args.SessionAffinitySlotFallback, affinitySameLayer, affinityScope, in.args.AuditCapture),
			ConfirmSessionAffinitySlot:           newConfirmSessionAffinitySlotFunc(e.Affinity, settleCtx, in.args.SessionAffinityKey, affinityOwnerID, c.account.ID, accountHardConcurrencyLimit(c.account), c.account.RPMLimit, in.args.SessionAffinitySlotFallback, in.args.AuditCapture),
			SessionAffinityOwnerAccountID:        affinityOwnerID,
			SessionAffinityOwnerCapacityRejected: affinityOwnerCapacityRejected,
			SessionAffinitySameLayer:             affinitySameLayer,
			// 成功侧结算：ENGAGED 锁复位（Node 完全成功后调用
			// completeAccountLockSuccessAsync，routes.ts:2481-2483）。
			ConfirmAccountLockSuccess: func() error {
				if in.accountLockTrafficEnabled && e.Locks != nil {
					var obs *AccountLockObservation
					if in.activeAccountLockObservation != nil {
						obs = *in.activeAccountLockObservation
					}
					return e.Locks.CompleteSuccessAsync(settleCtx, c.account.ID, "", obs)
				}
				return nil
			},
			ConfirmHalfOpenSuccess: func() bool {
				if !in.automaticAccountStateMutationAllowed {
					return false
				}
				return completeHalfOpenLeaseSuccess(ctx, c.loop.halfOpenLease)
			},
			ReleaseHalfOpenLease: func() bool {
				return releaseHalfOpenLease(ctx, c.loop.halfOpenLease)
			},
			HotQualityAttempt:             c.hotQualityAttempt,
			NormalRouteFirstByteDeadline:  c.normalRouteFirstByteDeadline,
			ResponsePrecommitDeadlineAtMs: responsePrecommitDeadlineAtMs,
			OnFirstByteDeadline:           c.onFirstByteDeadline,
			FirstByteDeadlineCoordinator:  c.firstByteDeadlineCoordinator,
			AccountLockObservation:        *in.activeAccountLockObservation,
			AccountLockRetryLease:         *in.activeAccountLockRetryLease,
			ReleaseAccountLockRetryLease:  accountLockLeaseRelease,
			UpstreamResponseModelSlot:     c.upstreamResponseModelSlot,
		}
		return responseKindSelected, responseStopNone, nil
	}

	// Failed HTTP response path.
	if c.firstByteDeadlineCoordinator != nil {
		c.firstByteDeadlineCoordinator.Supersede()
	}
	var bodyTransportFailure bool
	failedResponseResult, handleErr := e.FailureDispatcher.HandleFailedUpstreamResponse(ctx, FailedUpstreamResponseInput{
		Req:                                  in.args.Req,
		RequestLane:                          in.requestLane,
		UsageContext:                         *usageContext,
		AuditCapture:                         auditCapture,
		AuditAttemptID:                       c.auditAttemptID,
		Account:                              c.account,
		UpstreamURL:                          c.upstreamURL,
		Response:                             response,
		RequestBody:                          c.loop.body,
		Settings:                             in.settings,
		AttemptStartedAt:                     c.attemptStartedAt,
		AttemptIndex:                         *c.attemptIndex,
		AuditAttemptIndex:                    *in.auditAttemptIndex,
		SessionAffinityKey:                   in.args.SessionAffinityKey,
		LastAttempt:                          *in.lastAttempt,
		RequestClientCompatibility:           in.args.RequestClientCompatibility,
		ClientIPAccountAvoidance:             in.args.ClientIPAccountAvoidanceTracker,
		RecordBodyTransportFailure:           func(error) { bodyTransportFailure = true },
		AccountStateMutationEnabled:          in.args.AccountStateMutationEnabled,
		AutomaticAccountStateMutationEnabled: in.automaticAccountStateMutationAllowed,
	})
	// The failed response body is now consumed. The next real send, if any,
	// closes this interval after backoff, selection and admission.
	if req := in.args.Req; req != nil && req.Observer != nil {
		req.Observer.OutboundFinished()
	}
	if handleErr != nil {
		auditCapture.CompleteAttempt(c.auditAttemptID, CompleteAttemptInput{
			Success: false, ErrorPhase: "upstream_request", ErrorMessage: handleErr.Error(),
		})
		// BUG-0379 收口：失败响应处理内部错误的出口把错误直接上抛出引擎，许可
		// 引用已在交接时清空（引擎兜底只覆盖电路句柄）。响应已收到、协议结局
		// 无法判定，与下方拿到响应的失败分支（ReportUnknown）同语义就地结算。
		settleHandedOffKeyModelAttempt(ctx, c.keyModelAttempt, false, "failed_response_handle_error")
		return responseKindContinue, responseStopNone, handleErr
	}
	// 完整非 2xx 响应失败（透传）不是跨请求来源回避证据（IP级账号回避与自动
	// 切号设计「不记录回避的场景」，2026-12-15 裁决）：请求内慢失败直切/换号
	// 仍由 FailedResponseResult 驱动，但不写 PendingFailures；2xx 协议失败在
	// 响应层终结，同样不写。
	explicitPolicyFailure := failedResponseResult.Action != FailedResponseActionReturnResponse &&
		failedResponseResult.FailureKind == FailureKindExplicitPolicy
	if failedResponseResult.Action != FailedResponseActionReturnResponse {
		outcomeClass := HotQualityOutcomeUpstreamResponseFailure
		failureScope := "none"
		source := "upstream_response"
		if explicitPolicyFailure {
			outcomeClass = HotQualityOutcomeExplicitPolicyFailure
			failureScope = "account"
			source = "explicit_policy"
		}
		c.hotQualityAttempt.RecordTerminal(ctx, HotQualityTerminal{
			OutcomeClass: outcomeClass, FailureScope: failureScope, Source: source,
		})
	}
	if failedResponseResult.Action == FailedResponseActionReturnResponse {
		*c.loop.keepConcurrencySlotRef = true
		// R2 修复（透传侧结算）：失败响应直接透传给客户端的分支（真实触发面：
		// 账号诊断流量 chain_ports.go:305 与非网关流量 :314 的 ReturnResponse
		// 配置）原先不结算 confirmation，租约悬挂至 30s leaseUntil 过期。该
		// 分支只可能在非 2xx 失败响应时到达（成功早已走 response.OK() 分支），
		// 故与失败分支同构调 ReportUnknown：立即释放租约、保持 SUSPECT、不新
		// 增失败证据；observer 尝试为 no-op。nil 句柄自然跳过。
		if in.accountCircuitAttempt != nil {
			_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
		}
		// BUG-0267（ReturnResponse 臂 keyModel 结算）：keyModel 原结算位于
		// 本分支 return 之后的公共路径，对透传路径不可达，准入许可永不释放
		// （settle 前 renewal 持续续租）。与上方 circuit 同构就地
		// ReportUnknown（Node :1876 reportUpstreamNotComplete 同分支语义）；
		// settle-once 幂等，公共路径对已结算句柄不再重复结算。
		if c.keyModelAttempt != nil {
			_ = c.keyModelAttempt.ReportUnknown(ctx)
		}
		var responsePrecommitDeadlineAtMs *int64
		if in.requestLane != "image" && !in.coordination.GatewayRequestWallBudget.Unbounded {
			value := in.coordination.GatewayRequestWallBudget.DeadlineAtMs - gatewayrouting.DefaultGatewayFinalResponseReserveMs
			responsePrecommitDeadlineAtMs = &value
		}
		// 透传臂锁确认与成功臂同构脱离请求生命周期（BUG-0376）。
		settleCtx := context.WithoutCancel(ctx)
		accountLockLeaseRelease := in.createAccountLockLeaseRelease(false)
		*c.loop.resultRef = &UpstreamDispatchResult{
			Account:              c.account,
			Response:             failedResponseResult.Response,
			RequestBody:          c.loop.body,
			UpstreamURL:          c.upstreamURL,
			AuditAttemptID:       c.auditAttemptID,
			AttemptStartedAt:     c.attemptStartedAt,
			EffectiveServiceTier: c.loop.effectiveServiceTier,
			// BUG-0343：同成功臂，生效思考级别随结果带出供链面回填。
			EffectiveReasoningEffort: c.loop.effectiveReasoningEffort,
			TimeoutProfile:           in.timeoutProfile,
			AttemptIndex:             *c.attemptIndex,
			AuditAttemptIndex:        *in.auditAttemptIndex,
			UpstreamStageRecorded:    failedResponseResult.UpstreamStageRecorded,
			ReleaseConcurrency:       onceFunc(c.loop.concurrencySlot.Release),
			MarkFirstOutput:          c.markFirstOutput,
			// BUG-0247 项 1：ReturnResponse 分支补齐成功侧结算回调，与
			// response.OK() 分支同构（Node 的调用点是 routes.ts:2481-2483
			// protocolValidatedSuccess 时 completeAccountLockSuccessAsync；Go
			// 以结果字段承载，chain 面租约相关确认集
			// confirmLeaseBoundSuccessSideEffects 消费——BUG-0377 P3-6 后与
			// 亲和结算分离，保证确认先于租约释放）。
			// 本分支只承载非 2xx 透传（协议验证成功在链上恒为 false，回调
			// 当面不会被触发），字段补齐是结构对齐：透传响应若未来通过协议
			// 校验，锁复位随结果可达，无需再造分支。
			ConfirmAccountLockSuccess: func() error {
				if in.accountLockTrafficEnabled && e.Locks != nil {
					var obs *AccountLockObservation
					if in.activeAccountLockObservation != nil {
						obs = *in.activeAccountLockObservation
					}
					return e.Locks.CompleteSuccessAsync(settleCtx, c.account.ID, "", obs)
				}
				return nil
			},
			ConfirmHalfOpenSuccess: func() bool { return false },
			ReleaseHalfOpenLease: func() bool {
				return releaseHalfOpenLease(ctx, c.loop.halfOpenLease)
			},
			HotQualityAttempt:             c.hotQualityAttempt,
			NormalRouteFirstByteDeadline:  c.normalRouteFirstByteDeadline,
			ResponsePrecommitDeadlineAtMs: responsePrecommitDeadlineAtMs,
			OnFirstByteDeadline:           c.onFirstByteDeadline,
			AccountLockObservation:        *in.activeAccountLockObservation,
			AccountLockRetryLease:         *in.activeAccountLockRetryLease,
			ReleaseAccountLockRetryLease:  accountLockLeaseRelease,
			UpstreamResponseModelSlot:     c.upstreamResponseModelSlot,
		}
		return responseKindSelected, responseStopNone, nil
	}
	if c.keyModelAttempt != nil {
		_ = c.keyModelAttempt.ReportUnknown(ctx)
	}
	if failedResponseResult.Action == FailedResponseActionRetryWithCompatibilityRecovery {
		c.loop.body = failedResponseResult.Recovery.Body
		// Node keeps the recovery semantic-retry id in the local
		// `activeSemanticRetryId` and the next attempt registration consumes
		// it (upstream-dispatch.ts:1488/1257); the per-dispatch input field is
		// that local, not the shared coordination context.
		in.semanticRetryID = failedResponseResult.Recovery.SemanticRetryID
		return responseKindContinue, responseStopSemanticRetry, nil
	}
	// R2 修复（失败侧结算）：返回 429/500 的失败响应不再走
	// ReportFramingComplete（原调用把 SUSPECT 推进 RECOVERING、失败证据清零，
	// observer 尝试还会被失败响应直接关成 CLOSED——失败上游反向治愈熔断），
	// 改为 ReportUnknown：租约立即释放、保持 SUSPECT、不新增失败证据、退避
	// 后允许下一次 confirmation 认领（memory 与 redis/Lua 行为一致）。
	if in.accountCircuitAttempt != nil {
		_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
	}
	*in.lastAttempt = failedResponseResult.LastAttempt
	// 锁死窗口推进（设计 §3.3/§3.4）：完整非 2xx 不是有效成功，必须作为真实
	// 失败写入锁死运行态并把 LOCKED_IDLE 推进到 ENGAGED（已有 ENGAGED 窗口时
	// 幂等），然后按死期结算。只有 complete_success 能清窗；Key 轮换 / 同账号
	// 有界重试等后续分支照常执行，锁死门只否决跨账号切换。
	//
	// M1（复审）：锁死记账是运行态观测，best-effort 失败只落审计，不得否决
	// 既有 Key 轮换 / 同账号重试 / 锁死判断。
	// M2（复审）：显式策略失败已由失败派发器把账户置为不可调度，不再写锁死
	// 运行态，也不参与末尾锁死门（按原机制换号/结束）。
	if in.accountLockTrafficEnabled && e.Locks != nil && !explicitPolicyFailure {
		if err := e.Locks.RecordFailureAsync(ctx, c.account.ID, "upstream_http_response", *in.activeAccountLockObservation); err != nil {
			auditCapture.AddGatewayMetadata("account_lock_failure_record_error", map[string]any{
				"accountId": c.account.ID,
				"phase":     "record_failure",
				"error":     err.Error(),
			})
		}
		if err := e.Locks.SettleDeadlineAsync(ctx, c.account.ID, gatewayupstream.NowMs(), *in.activeAccountLockObservation); err != nil {
			auditCapture.AddGatewayMetadata("account_lock_failure_record_error", map[string]any{
				"accountId": c.account.ID,
				"phase":     "settle_deadline",
				"error":     err.Error(),
			})
		}
	}
	in.failedAccountIDs[c.account.ID] = struct{}{}
	delete(in.recoverableFailedAccountIDs, c.account.ID)

	if in.requestLane == "text" &&
		halfOpenLeaseUnclaimed(c.loop.halfOpenLease) &&
		failedResponseResult.Action == FailedResponseActionSkipAccount &&
		failedResponseResult.FailureKind != FailureKindExplicitPolicy &&
		isTransientSameAccountHttpStatus(lastStatusOf(failedResponseResult.LastAttempt)) {
		// 慢失败直切（调度慢失败直切与墙钟收尾修复设计 §2）：耗时达到
		// SameAccountRetryFastFailMaxMs 的失败不再原地重试，直接轮换下一候选；
		// 同账户重试预算上限 min(2, temporaryUnschedulableRetryAttempts) 不变。
		if elapsedMs := gatewayupstream.NowMs() - c.attemptStartedAt; elapsedMs >= in.settings.SameAccountRetryFastFailMaxMs {
			auditCapture.AddGatewayMetadata("same_account_retry_skipped_slow_failure", map[string]any{
				"accountId":   c.account.ID,
				"elapsedMs":   elapsedMs,
				"thresholdMs": in.settings.SameAccountRetryFastFailMaxMs,
				"retryReason": "upstream_http_response",
			})
		} else {
			sameAccountRetryID, retryErr := in.reserveSameAccountRetry(c.dispatchAttemptIdentity, "upstream_http_response", c.account.ID)
			if retryErr != nil {
				// 与传输失败侧同型：预约失败（含请求级预算截断）出口早于
				// post-verdict 结算，Key 模型前台许可按 unknown 结算，避免悬挂。
				settleHandedOffKeyModelAttempt(ctx, c.keyModelAttempt, false, "same_account_retry_reserve_error")
				return responseKindContinue, responseStopNone, retryErr
			}
			if sameAccountRetryID != "" {
				*in.activeSameAccountRetryID = sameAccountRetryID
				return responseKindContinue, responseStopRetrySameAccount, nil
			}
		}
	}
	// 仅终态跳过账户时结算当前尝试；安全原地重试、取消与锁死不写共享状态。
	settleBodyTransportFailure := func() {
		if !bodyTransportFailure || ctx.Err() != nil || c.loop.signal.Err() != nil || gatewayusage.IsAccountDiagnosticTrafficSource(usageContext.TrafficSource) {
			return
		}
		if gatewayproto.DispatchDomainOfLane(gatewayproto.RequestLane(in.requestLane)) != gatewayproto.DispatchDomainStatelessMedia {
			rememberUpstreamAttemptFailure(in.args, c.account, c.upstreamURL, "upstream_response", *in.lastAttempt, "上游响应正文传输中断")
		}
		e.recordUpstreamBucketFailure(ctx, c.account, usageContext.TraceID)
	}
	// M2（复审）：显式策略失败已把账户置为不可调度，末尾不再走锁死门，直接
	// 按原有跳过出口换号/结束。
	if in.accountLockTrafficEnabled && e.Locks != nil && !explicitPolicyFailure {
		lockState, stateErr := e.Locks.FindStateAsync(ctx, c.account.ID)
		if stateErr != nil {
			// 锁死门 fail-closed 收窄（M4 复审）：只有本请求已观察到该账户的锁行
			// 时才按锁死有效处理；从未观察到锁行的账户没有被锁死证据，按既有
			// 跳过出口 fail-open，避免锁运行态读取抖动把请求钉在未锁账户上。
			auditCapture.AddGatewayMetadata("account_lock_state_read_failed", map[string]any{
				"accountId": c.account.ID,
				"reason":    "lock_state_read_failed",
				"error":     stateErr.Error(),
			})
			if accountLockObservationPresent(in.activeAccountLockObservation) {
				return responseKindContinue, responseStopAccountLocked, nil
			}
			settleBodyTransportFailure()
			return responseKindContinue, responseStopSkipAccount, nil
		}
		if lockState != nil && accountLockBlocksCrossAccount(*lockState) {
			return responseKindContinue, responseStopAccountLocked, nil
		}
	}
	settleBodyTransportFailure()
	return responseKindContinue, responseStopSkipAccount, nil
}

// accountLockObservationPresent 报告本请求是否已观察到该账户的锁行。锁状态
// 读取失败时只有已观察到锁行的请求才 fail-closed（M4 复审收窄），未观察到
// 锁行的请求按既有跳过出口 fail-open。
func accountLockObservationPresent(observation **AccountLockObservation) bool {
	return observation != nil && *observation != nil
}

// handleUpstreamAttemptError mirrors the `catch (error) {...}` block of the
// attempt loop.
func (e *Engine) handleUpstreamAttemptError(ctx context.Context, c upstreamAttemptErrorContext) (errorKind, errorStop, error) {
	in := c.loop.in
	usageContext := c.loop.usageContext
	auditCapture := c.loop.auditCapture
	signal := c.loop.signal
	err := c.attemptFailure

	var wallErr *GatewayRequestWallBudgetExhaustedError
	if errorsAs(err, &wallErr) && !c.wallAfterDispatch {
		// BUG-0379 收口：墙钟预算耗尽 rethrow 出口把错误直接上抛出引擎，本函数
		// 生命周期中止家族（取消/首字截止）对已交接许可按 unknown 结算，同语义
		// 就地结算后再 rethrow。
		settleHandedOffKeyModelAttempt(ctx, c.keyModelAttempt, false, "wall_budget_exhausted_rethrow")
		return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: err}, nil
	}
	// 软观察曾选择继续时，独立的预提交硬墙钟仍走既有中性首字墙钟
	// 结算：完成审计、记录 gateway_policy、清除亲和并释放切号预留。
	// 出站前的准备超时由派发循环直接返回，不进入此分支。
	if c.wallAfterDispatch && (IsGatewayResponsePrecommitDeadlineError(err) || wallErr != nil) {
		deadline := gatewayrouting.NormalRouteAttemptFirstByteDeadline{}
		if c.normalRouteFirstByteDeadline != nil {
			deadline = *c.normalRouteFirstByteDeadline
		}
		deadline.LimitingFactor = gatewayrouting.FirstByteLimitingFactorWallPrecommit
		c.normalRouteFirstByteDeadline = &deadline
		err = &GatewayFirstByteTimeoutError{Message: err.Error(), TimeoutMs: deadline.EffectiveDeadlineMs, Source: FirstByteTimeoutSourceConfiguredDeadline}
	}
	configuredFirstByteDeadline := IsGatewayFirstByteTimeoutError(err) &&
		firstByteTimeoutSourceOf(err) == FirstByteTimeoutSourceConfiguredDeadline
	neutralFirstByteDeadline := configuredFirstByteDeadline &&
		c.normalRouteFirstByteDeadline != nil &&
		(c.normalRouteFirstByteDeadline.LimitingFactor == gatewayrouting.FirstByteLimitingFactorConfigured ||
			c.normalRouteFirstByteDeadline.LimitingFactor == gatewayrouting.FirstByteLimitingFactorWallPrecommit)
	configuredDeadlineCutover := neutralFirstByteDeadline &&
		c.normalRouteFirstByteDeadline.LimitingFactor == gatewayrouting.FirstByteLimitingFactorConfigured
	if !configuredDeadlineCutover && c.firstByteDeadlineCoordinator != nil {
		c.firstByteDeadlineCoordinator.Supersede()
	}
	localRequestFailure := isLocalRequestFailure(err)
	primaryStartedTransportFailure := IsPrimaryStartedGatewayTransportError(err)
	provenBodyTransportFailure := IsProvenUpstreamBodyTransportError(err)
	provenStartedTransportFailure := primaryStartedTransportFailure || provenBodyTransportFailure
	// Dial-phase failures never reached the upstream (gateway-side DNS /
	// egress outage): every candidate-exclusion branch below keeps its
	// behavior, but the account circuit is not fed — a local network outage
	// would otherwise record every account as a proven upstream transport
	// failure.
	dialPhaseTransportFailure := IsDialPhaseStartedTransportError(err)
	// T320：代理链路建立阶段失败（到代理主机的连接、代理 TLS/SOCKS5 握手、
	// CONNECT 隧道拒绝）是请求内已独立确认的代理链路事实（区别于普通上游
	// transport failure，后者不得扩大为代理级排除，见 AI 账户错误语义与
	// 状态变更边界 §4）。归因与可恢复性分两轴：三类都写代理记忆并跳过账户；
	// 只有连接级导出为可恢复失败，握手/隧道拒绝是请求内终态。
	proxyFailure := ProxyFailureOf(err)
	proxyAttributed := proxyFailure.Attributed()
	proxyRecoverable := proxyFailure.Recoverable()
	// 观察计时器触发后可以选择继续等待；只有实际策略截止才是中性结局。
	// PrimaryStarted 包装也可能包含拨号阶段错误，后者尚未到达上游。
	if signal.Err() != nil || neutralFirstByteDeadline || dialPhaseTransportFailure || localRequestFailure || !provenStartedTransportFailure {
		if c.keyModelAttempt != nil {
			_ = c.keyModelAttempt.ReportUnknown(ctx)
		}
	}
	// 代理链路失败不是账户/模型的 transport 证据：不能进入热质量终态，
	// 否则一次代理认证/证书问题会拉低所有同代理账户的热质量。
	confirmedTransportQuality := in.accountCircuitAttempt != nil && in.accountCircuitAttempt.IsConfirmation() &&
		!localRequestFailure && !proxyAttributed && provenStartedTransportFailure && !neutralFirstByteDeadline
	{
		terminal := HotQualityTerminal{OutcomeClass: HotQualityOutcomeUnknown, FailureScope: "none", Source: "request_lifecycle"}
		if confirmedTransportQuality {
			if signal.Err() != nil {
				terminal = HotQualityTerminal{OutcomeClass: HotQualityOutcomeClientCancellation, Source: "request_lifecycle"}
			} else {
				failure := circuitTransportFailure(err, lastMessageOf(*in.lastAttempt))
				if failure.kind == TransportFailureKindTimeout {
					terminal = HotQualityTerminal{OutcomeClass: HotQualityOutcomeTimeout, FailureScope: "protocol_model", Source: "gateway_transport"}
				} else {
					terminal = HotQualityTerminal{OutcomeClass: HotQualityOutcomeTransportFailure, FailureScope: "protocol_model", Source: "gateway_transport"}
				}
			}
		}
		c.hotQualityAttempt.RecordTerminal(ctx, terminal)
	}
	if signal.Err() != nil {
		_ = e.Affinity.ForgetAsync(ctx, in.args.SessionAffinityKey, c.account.ID)
	}
	var localErr *gatewaypreauth.GatewayLocalProtocolResponse
	var validationErr *gatewaypreauth.GatewayRequestValidationError
	var adapterErr UpstreamAdapterContractError
	if errorsAs(err, &localErr) || errorsAs(err, &validationErr) || errorsAs(err, &adapterErr) {
		auditCapture.CompleteAttempt(c.auditAttemptID, CompleteAttemptInput{
			Success: false, ErrorPhase: "request_validation", ErrorMessage: err.Error(),
		})
		return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: err}, nil
	}
	if neutralFirstByteDeadline && c.normalRouteFirstByteDeadline != nil {
		message := err.Error()
		auditCapture.CompleteAttempt(c.auditAttemptID, CompleteAttemptInput{
			Success: false, ErrorPhase: "upstream_request",
			ErrorCode: "normal_route_first_byte_timeout", ErrorMessage: message,
		})
		if e.Usage != nil {
			_ = e.Usage.RecordFailedUpstreamAttempt(ctx, in.args.Req, *usageContext, c.account, FailedAttemptRecord{
				UpstreamURL:                c.upstreamURL,
				StartedAt:                  c.attemptStartedAt,
				ErrorMessage:               message,
				FailureAttribution:         "gateway_policy",
				InterpretUpstreamSemantics: boolPtr(false),
			})
		}
		_ = e.Affinity.ForgetAsync(ctx, in.args.SessionAffinityKey, c.account.ID)
		if in.accountCircuitAttempt != nil {
			_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
		}
		if c.normalRouteFirstByteDeadline.LimitingFactor == gatewayrouting.FirstByteLimitingFactorWallPrecommit {
			if c.firstByteDeadlineCoordinator != nil {
				c.firstByteDeadlineCoordinator.Supersede()
			}
			if wallErr != nil {
				return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: wallErr}, nil
			}
			return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: &GatewayRequestWallBudgetExhaustedError{
				WallRemainingMs: in.coordination.GatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()),
				BudgetKind:      WallBudgetKindWall,
			}}, nil
		}
		var cutoverReservation *SpeedFirstCutoverReservationView
		if c.firstByteDeadlineCoordinator != nil {
			cutoverReservation = c.firstByteDeadlineCoordinator.TransferForCutover()
		}
		return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: &NormalRouteFirstByteCutoverError{
			AccountID:          c.account.ID,
			AccountName:        c.account.Name,
			Deadline:           *c.normalRouteFirstByteDeadline,
			Message:            message,
			CutoverReservation: cutoverReservation,
		}}, nil
	}
	if signal.Err() != nil && shouldRecordAbortedUpstreamAttempt(err) {
		if _, handleErr := e.FailureDispatcher.HandleUpstreamRequestError(ctx, UpstreamRequestErrorInput{
			Req:                         in.args.Req,
			RequestLane:                 in.requestLane,
			UsageContext:                *usageContext,
			AuditCapture:                auditCapture,
			AuditAttemptID:              c.auditAttemptID,
			Account:                     c.account,
			UpstreamURL:                 c.upstreamURL,
			AttemptStartedAt:            c.attemptStartedAt,
			AttemptIndex:                c.attemptIndex,
			AuditAttemptIndex:           *in.auditAttemptIndex,
			Settings:                    in.settings,
			SessionAffinityKey:          in.args.SessionAffinityKey,
			LastAttempt:                 *in.lastAttempt,
			Error:                       err,
			ClientIPAccountAvoidance:    in.args.ClientIPAccountAvoidanceTracker,
			AccountStateMutationEnabled: in.automaticAccountStateMutationAllowed,
			ProxyFailure:                proxyFailure,
		}); handleErr != nil {
			return errorKindHandled, errorStop{}, handleErr
		}
		return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: err}, nil
	}
	// 传输使用合并信号。只有续租明确失败且父请求仍有效，才将已出站
	// 的取消交还客户端重试。出站前失效由候选准备分支处理。
	if c.keyModelAttempt != nil && shouldRecordAbortedUpstreamAttempt(err) && signal.Err() == nil && ctx.Err() == nil {
		select {
		case <-c.keyModelAttempt.PermitLost():
			auditCapture.CompleteAttempt(c.auditAttemptID, CompleteAttemptInput{
				Success: false, ErrorPhase: "gateway_local_dispatch",
				ErrorCode: KeyModelPermitLostCode, ErrorMessage: ErrKeyModelPermitLost.Error(),
			})
			if in.accountCircuitAttempt != nil {
				_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
			}
			return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: ErrKeyModelPermitLost}, nil
		default:
		}
	}
	var totalTimeErr *gatewayupstream.NormalRouteTotalTimeTimeoutError
	if errorsAs(err, &totalTimeErr) {
		auditCapture.CompleteAttempt(c.auditAttemptID, CompleteAttemptInput{
			Success: false, ErrorPhase: "upstream_request",
			ErrorCode: totalTimeErr.Code(), ErrorMessage: err.Error(),
		})
		if in.accountCircuitAttempt != nil {
			_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
		}
		return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: err}, nil
	}
	if !provenStartedTransportFailure {
		// 诊断日志（T342，2026-12-12 生产巡检）：拨号阶段等「未证明上游请求已
		// 启动」的传输失败此前只写审计、错误原文不落日志，生产 503 簇（调度
		// 耗尽且 failureReason=upstream_transport_error）无法定性。只补 WARN：
		// 不改变分类、不切候选、不写账户状态；错误原文先脱敏（url.Error 会带
		// 完整 URL），URL 只记 host。
		upstreamHost := ""
		if parsed, parseErr := url.Parse(c.upstreamURL); parseErr == nil {
			upstreamHost = parsed.Host
		}
		slog.Warn("未证明上游请求已启动的传输失败",
			"event", "gateway_unproven_upstream_transport_failure",
			"traceId", usageContext.TraceID,
			"endpoint", usageContext.Endpoint,
			"accountId", c.account.ID,
			"upstreamHost", upstreamHost,
			"attemptIndex", c.attemptIndex,
			"elapsedMs", gatewayupstream.NowMs()-c.attemptStartedAt,
			"dialPhase", dialPhaseTransportFailure,
			"errorType", fmt.Sprintf("%T", err),
			"errorMessage", gatewayusage.SanitizeDiagnosticString(err.Error()),
		)
		auditCapture.CompleteAttempt(c.auditAttemptID, CompleteAttemptInput{
			Success: false, ErrorPhase: "gateway_local_dispatch",
			ErrorCode: "unproven_upstream_transport_failure", ErrorMessage: err.Error(),
		})
		auditCapture.AddGatewayMetadata("gateway_unproven_upstream_transport_failure", map[string]any{
			"accountId":   c.account.ID,
			"requestLane": in.requestLane,
			"endpoint":    usageContext.Endpoint,
		})
		// 原 unsafe URL 的账户临时不可用标记分支（engine.AccountState.
		// MarkTemporaryUnavailableWithCacheInvalidation）已删：生产组合根按
		// 设计不装配该端口（普通请求不写 precheck/运行态，Node 侧本就未
		// 接线），分支受 nil 守卫从未执行。
		if in.accountCircuitAttempt != nil {
			_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
		}
		return errorKindRethrow, errorStop{kind: errorStopNone, rethrown: err}, nil
	}
	requestErrorResult, handleErr := e.FailureDispatcher.HandleUpstreamRequestError(ctx, UpstreamRequestErrorInput{
		Req:                         in.args.Req,
		RequestLane:                 in.requestLane,
		UsageContext:                *usageContext,
		AuditCapture:                auditCapture,
		AuditAttemptID:              c.auditAttemptID,
		Account:                     c.account,
		UpstreamURL:                 c.upstreamURL,
		AttemptStartedAt:            c.attemptStartedAt,
		AttemptIndex:                c.attemptIndex,
		AuditAttemptIndex:           *in.auditAttemptIndex,
		Settings:                    in.settings,
		SessionAffinityKey:          in.args.SessionAffinityKey,
		LastAttempt:                 *in.lastAttempt,
		Error:                       err,
		ClientIPAccountAvoidance:    in.args.ClientIPAccountAvoidanceTracker,
		AccountStateMutationEnabled: in.automaticAccountStateMutationAllowed,
		ProxyFailure:                proxyFailure,
	})
	if handleErr != nil {
		// BUG-0379 收口：失败派发器内部错误出口不落下方 UpstreamNotComplete
		// 前置结算点。本分支已证实上游请求已启动未完成（provenStartedTransportFailure
		// 门），与下方跳过/换 Key 臂同语义就地结算，避免许可与续租悬挂。
		// 代理链路失败不是上游未完成的 Key-模型证据（T320 复审 P1-1），按
		// unknown 释放前台许可，不写 Key 模型失败状态、不派发健康检查。
		settleHandedOffKeyModelAttempt(ctx, c.keyModelAttempt, !proxyAttributed, "upstream_request_handle_error")
		return errorKindHandled, errorStop{}, handleErr
	}
	// 代理链路失败不是账户慢失败证据：不推进账户锁失败计数，避免一个坏
	// 代理把同代理账户逐个锁死。
	if in.accountLockTrafficEnabled && !proxyAttributed {
		_ = e.Locks.RecordFailureAsync(ctx, c.account.ID, "upstream_transport_failure", *in.activeAccountLockObservation)
		_ = e.Locks.SettleDeadlineAsync(ctx, c.account.ID, gatewayupstream.NowMs(), *in.activeAccountLockObservation)
	}
	if requestErrorResult.LastAttempt != nil {
		*in.lastAttempt = requestErrorResult.LastAttempt
	}
	// B1 记账（调度慢失败直切与墙钟收尾修复设计 §3；2026-12-15 裁决：只有真实
	// 传输失败进入跨请求累计）：上游归因传输失败在结算点记入来源避让
	// PendingFailures；downstream_closed 分支（上方中止臂）无上游失败不记。
	// 代理链路失败（连接 / TLS 握手 / CONNECT 隧道拒绝）归因代理链路而非
	// IP-账号传输关系（IP级账号回避与自动切号设计「不记录回避的场景」），
	// 不得写入来源避让待提交列表；普通上游 started transport failure 仍按 B1
	// 记账。完整 HTTP 响应失败在响应臂结算，不在本函数累计。
	if !proxyAttributed {
		rememberUpstreamAttemptFailure(in.args, c.account, c.upstreamURL, "upstream_request", *in.lastAttempt, err.Error())
	}
	// T363/F1：已到达上游后的共同传输失败写入 upstream 桶作用域（baseUrl /
	// provider），多账号短窗聚合后由排序同层后置；代理链路建立失败、拨号阶段
	// （未到达上游）、客户端取消、本地/策略失败与诊断流量不写共享桶。写入是
	// 运行态健康旁路，失败不影响本次请求的交付与结算。
	if e.ProxyHealth != nil && !proxyAttributed && !dialPhaseTransportFailure && signal.Err() == nil &&
		!gatewayusage.IsAccountDiagnosticTrafficSource(usageContext.TrafficSource) {
		e.recordUpstreamBucketFailure(ctx, c.account, usageContext.TraceID)
	}
	if requestErrorResult.Action == FailedResponseActionSkipAccount {
		if *in.lastAttempt != nil {
			failure := circuitTransportFailure(err, (*in.lastAttempt).Message)
			if failure.kind == TransportFailureKindTimeout {
				(*in.lastAttempt).TransportFailureKind = TransportFailureKindTimeout
			} else {
				(*in.lastAttempt).TransportFailureKind = TransportFailureKindConnection
			}
		}
		if in.accountCircuitAttempt != nil && signal.Err() == nil && !dialPhaseTransportFailure {
			failure := circuitTransportFailure(err, lastMessageOf(*in.lastAttempt))
			_, _ = in.accountCircuitAttempt.ReportTransportFailure(ctx, gatewaycircuit.TransportFailure{Kind: failure.kind, Reason: failure.reason})
		}
		// 代理链路失败不得进入同账户重试：代理链路未变化，重试只会
		// 重复打同一个坏代理并延迟代理记忆。直接落到下方代理导出/跳过臂。
		// 响应头到达后读取压缩头失败也属于正文中断，保留失败证据但不能原地重放。
		if !proxyAttributed && in.requestLane == "text" && primaryStartedTransportFailure && !provenBodyTransportFailure && !neutralFirstByteDeadline &&
			halfOpenLeaseUnclaimed(c.loop.halfOpenLease) {
			// 慢失败直切（调度慢失败直切与墙钟收尾修复设计 §2）：与响应失败
			// 预留点同门槛，慢传输失败直接轮换下一候选。
			if elapsedMs := gatewayupstream.NowMs() - c.attemptStartedAt; elapsedMs >= in.settings.SameAccountRetryFastFailMaxMs {
				auditCapture.AddGatewayMetadata("same_account_retry_skipped_slow_failure", map[string]any{
					"accountId":   c.account.ID,
					"elapsedMs":   elapsedMs,
					"thresholdMs": in.settings.SameAccountRetryFastFailMaxMs,
					"retryReason": "upstream_transport_failure",
				})
			} else {
				sameAccountRetryID, retryErr := in.reserveSameAccountRetry(c.dispatchAttemptIdentity, "upstream_transport_failure", c.account.ID)
				if retryErr != nil {
					// BUG-0379 收口：同账户重试预约失败出口早于下方
					// UpstreamNotComplete 前置结算点；与紧邻的 RetrySameAccount
					// 臂（同一次预约的姊妹出口）同按 unknown 结算。
					settleHandedOffKeyModelAttempt(ctx, c.keyModelAttempt, false, "same_account_retry_reserve_error")
					return errorKindHandled, errorStop{}, retryErr
				}
				if sameAccountRetryID != "" {
					if c.keyModelAttempt != nil {
						_ = c.keyModelAttempt.ReportUnknown(ctx)
					}
					*in.activeSameAccountRetryID = sameAccountRetryID
					return errorKindHandled, errorStop{kind: errorStopRetrySameAccount}, nil
				}
			}
		}
		if proxyAttributed {
			// T320/T323：代理链路失败登记请求级代理记忆，让本轮后续绑定
			// 同一代理的账户跳过重复尝试；只有连接级按可恢复失败导出（代理
			// 链路可能在请求墙钟内恢复，池账户可在重入时重新分配成员）。
			// 握手/认证与策略类隧道拒绝是代理级终态；代理到目标不可达只对
			// 同一目标 host 生效（CONNECT 502/504、SOCKS5 reply 3/4/5/6）。
			proxyCause := accountFailureProxyTerminal
			if proxyRecoverable {
				proxyCause = accountFailureProxyConnect
			}
			registerRecoverableAccountFailure(in.recoverableFailedAccountIDs, c.account.ID, proxyCause)
			proxyScope := ProxyFailureScopeOf(err)
			targetHost := ""
			if proxyScope == ProxyFailureScopeTarget {
				targetHost = proxyDispatchTargetHostFromRawURL(c.upstreamURL)
			}
			rememberProxyDispatchFailure(in.failedProxyDispatchKeys, c.account, ProxyDispatchFailure{
				Reason: ProxyFailureDispatchReason(proxyFailure, proxyScope),
				Kind:   proxyFailure,
				Scope:  proxyScope,
			}, targetHost)
		}
		in.failedAccountIDs[c.account.ID] = struct{}{}
		// B1（复审）：Key-model attempt 必须在本跳过/锁死终态统一结算一次。
		// 锁死门两个 return 此前跳过 ReportUpstreamNotComplete，传输失败锁死
		// 会泄漏前台许可与续租；结算幂等，故前置到锁死门之前覆盖所有出口。
		// T320 复审 P1-1：代理链路失败没有到达上游，不能按 upstream_not_complete
		// 写 Key-模型失败状态（会屏蔽该键-模型 5 秒并派发 request_failure 健康
		// 检查）；只按 unknown 释放前台许可，不产生任何失败事实。
		if c.keyModelAttempt != nil {
			if proxyAttributed {
				_ = c.keyModelAttempt.ReportUnknown(ctx)
			} else {
				_ = c.keyModelAttempt.ReportUpstreamNotComplete(ctx)
			}
		}
		if in.accountLockTrafficEnabled && e.Locks != nil {
			lockState, stateErr := e.Locks.FindStateAsync(ctx, c.account.ID)
			if stateErr != nil {
				// 锁死门 fail-closed 收窄（M4 复审）：只有本请求已观察到该账户的
				// 锁行时才按锁死有效处理；未观察到锁行按既有跳过出口 fail-open。
				auditCapture.AddGatewayMetadata("account_lock_state_read_failed", map[string]any{
					"accountId": c.account.ID,
					"reason":    "lock_state_read_failed",
					"error":     stateErr.Error(),
				})
				if accountLockObservationPresent(in.activeAccountLockObservation) {
					return errorKindHandled, errorStop{kind: errorStopAccountLocked}, nil
				}
				return errorKindHandled, errorStop{kind: errorStopSkipAccount}, nil
			}
			if lockState != nil && accountLockBlocksCrossAccount(*lockState) {
				return errorKindHandled, errorStop{kind: errorStopAccountLocked}, nil
			}
		}
		return errorKindHandled, errorStop{kind: errorStopSkipAccount}, nil
	}
	in.failedAccountIDs[c.account.ID] = struct{}{}
	if in.accountCircuitAttempt != nil && signal.Err() == nil && !dialPhaseTransportFailure {
		failure := circuitTransportFailure(err, lastMessageOf(*in.lastAttempt))
		_, _ = in.accountCircuitAttempt.ReportTransportFailure(ctx, gatewaycircuit.TransportFailure{Kind: failure.kind, Reason: failure.reason})
	}
	// BUG-0379 收口：错误臂尾部出口（派发器返回非 skip_account 的未知动作，
	// 当前生产派发器不可达的防御性出口）不留许可悬挂——已证实上游启动未完成，
	// 与跳过臂同语义就地结算；settle-once 幂等，观察臂已结算时退化为回读。
	// 代理链路失败同跳过臂：只按 unknown 释放，不写 Key-模型失败事实（T320）。
	settleHandedOffKeyModelAttempt(ctx, c.keyModelAttempt, !proxyAttributed, "transport_failure_tail")
	return errorKindHandled, errorStop{kind: errorStopSkipAccount}, nil
}

func errorsAs(err error, target any) bool {
	return errors.As(err, target)
}
