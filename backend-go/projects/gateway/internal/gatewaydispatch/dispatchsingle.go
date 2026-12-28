package gatewaydispatch

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// dispatchSingleAccount owns the per-candidate dispatch loop of
// fetchFirstAvailableUpstream (dispatch/upstream-dispatch.ts, the
// `for (const originalAccount of dispatchAccounts)` body including the
// API-key rotation do/while and the URL/attempt loops).

// dispatchSingleAccountInput bundles the mutable engine state.
type dispatchSingleAccountInput struct {
	foregroundBusy                       *ForegroundBusyWindow
	foregroundSuppression                *foregroundSuppressionRound
	foregroundRecheck                    bool
	familyLocked                         bool
	args                                 *FetchFirstAvailableUpstreamArgs
	coordination                         *RequestCoordinationContext
	originalAccount                      AccountCandidate
	usageContext                         *gatewaypreauth.GatewayFailureUsageContext
	auditCapture                         AuditCapture
	settings                             gatewayruntimecache.GatewaySettings
	timeoutProfile                       gatewayrouting.GatewayTimeoutProfile
	signal                               context.Context
	requestLane                          string
	semanticRetryID                      string
	bypassLocalSuppression               bool
	automaticAccountStateMutationAllowed bool
	accountLockTrafficEnabled            bool
	timeoutsDisabled                     bool
	// requestLocalExhaustedAccountIDs 是请求级本地耗尽账户集合（T302，AI 账户
	// 每分钟请求上限设计 §5.2）：只登记「同一请求内已无后续可发送尝试」的
	// 本地跳过出口（空上游 URL、Key 池不可用、attempt 去重拒绝、代理失败/
	// 不可用、准备失败最终失败等）；容量拒绝与可恢复屏蔽账户绝不登记。
	// 整池候选循环在占槽前跳过集合内账户；nil = 未装配（不登记）。
	requestLocalExhaustedAccountIDs map[string]struct{}
	// proxyExhaustedAccountIDs 记录本次整池派发中因代理失败/不可用进入本地
	// 耗尽集合的账户；引擎在可恢复等待后撤销连接级代理记忆（握手/隧道/配置
	// 终态保留）时，必须同步撤销这些登记（T302 复审 P2-1）。
	proxyExhaustedAccountIDs     map[string]struct{}
	activeSameAccountRetryID     *string
	activeAccountLockRetryLease  **AccountLockRetryLease
	activeAccountLockObservation **AccountLockObservation
	primaryDispatchTier          string
	observedEscapedTiers         map[string]struct{}
	failedProxyDispatchKeys      map[string]ProxyDispatchFailure
	failedAccountIDs             map[string]struct{}
	recoverableFailedAccountIDs  map[string]struct{}
	capacityLimitFailures        *[]AccountCapacityLimitFailure
	lastAttempt                  **UpstreamAttempt
	// semanticCommitFailure 在"上游响应已开始、正文传输失败"（proven body
	// transport failure）时置位：此时请求语义已提交，不允许换目标重放。
	semanticCommitFailure        *bool
	auditAttemptIndex            *int
	concurrencyRetryWaitBudgetMs *int64
	// capacityWaitTotalMs 累计本请求在所有候选账户上的并发容量等待，
	// 用于和单次短等指标区分，避免多次重试被误判为零等待。
	capacityWaitTotalMs   *int64
	candidateTotalAccumMs *int64
	// sessionAffinityOwnerWaitBudgetMs 是账户亲和 owner 的请求级剩余等待
	// 额度（独立于通用并发预算）；owner 短等与整池重试共用同一递减值。
	sessionAffinityOwnerWaitBudgetMs *int64
	keyModelFailureBudget            *gatewayaccounteffects.GatewayKeyModelFailureBudget
	accountCircuitAttempt            *gatewaycircuit.Attempt
	reserveSameAccountRetry          func(identity gatewayrouting.GatewayDispatchAttemptIdentity, reason, accountID string) (string, error)
	createAccountLockLeaseRelease    func(scheduleNextRetry bool) func(bool) bool
}

// dispatchResultKind carries the loop control outcomes. M-2（BUG-0174）: the
// former dispatchResultSkipRestOfCycle is retired — a single-account terminal
// skip never abandons the remaining candidates (Node upstream-dispatch.ts:619
// for-of has no skip-rest-of-cycle; a skip only ends the account's own
// API-key rotation do/while).
type dispatchResultKind int

const (
	dispatchResultContinue dispatchResultKind = iota
	dispatchResultSelected
	// dispatchResultLocked 表示当前候选处于锁死窗口且已真实失败：本请求必须
	// 停在锁死账号上，不得继续尝试其他候选或后备分组（设计 §3.4）。
	dispatchResultLocked
	// dispatchResultRequestAttemptLimit 表示请求级真实上游 attempt 安全上限
	// 到达（C308-1）：整个请求的终态，候选循环不再继续任何候选/段/整池，
	// 由链面渲染固定 503 gateway_request_attempt_limit_exhausted 契约。
	dispatchResultRequestAttemptLimit
)

// wrapConcurrencySlotRPMRefund 给占槽成功的槽位装配「未出站退还」释放语义
// （T303②/T301，AI 账户每分钟请求上限设计 §4.1/§4.2）：占槽时预记的 RPM 只属于
// 本槽的首次真实出站——已出站（MarkFirstDispatch 置位后）释放走原 Release
// （不回退 RPM）；未出站即释放走 ReleaseUnused（驱动在同一临界区/EVAL 内释放
// 并同窗口退还 1 次）。释放/退还由 sync.Once 收敛为至多一次：重复 Release、
// 显式释放后置 no-op、并发释放都不得重复退还。ReleaseUnused == nil 的槽
// （未接退还语义的测试装配）保持原样不包装。普通占槽与 speed-first 预留槽
// 统一走本包装（T301 起预留不再例外）。
func wrapConcurrencySlotRPMRefund(slot *ConcurrencySlot) {
	if slot == nil || slot.ReleaseUnused == nil {
		return
	}
	releaseUnused := slot.ReleaseUnused
	releaseUnusedRetryRPM := slot.ReleaseUnusedRetryRPM
	originalRelease := slot.Release
	var dispatched atomic.Bool
	var releaseOnce sync.Once
	slot.ReleaseUnusedRetryRPM = func(resetAtMs int64) {
		releaseOnce.Do(func() {
			if releaseUnusedRetryRPM != nil {
				releaseUnusedRetryRPM(resetAtMs)
			} else if originalRelease != nil {
				originalRelease()
			}
		})
	}
	slot.MarkFirstDispatch = func() { dispatched.Store(true) }
	slot.Release = func() {
		releaseOnce.Do(func() {
			if dispatched.Load() {
				if originalRelease != nil {
					originalRelease()
				}
				return
			}
			releaseUnused()
		})
	}
}

// dispatchSingleAccount executes the candidate loop body for one account.
func (e *Engine) dispatchSingleAccount(ctx context.Context, in dispatchSingleAccountInput) (dispatchResultKind, *UpstreamDispatchResult, error) {
	candidateStartedAt := time.Now()
	capacityBeforeMs := int64(0)
	if in.capacityWaitTotalMs != nil {
		capacityBeforeMs = *in.capacityWaitTotalMs
	}
	defer func() {
		totalMs := time.Since(candidateStartedAt).Milliseconds()
		capacityMs := int64(0)
		if in.capacityWaitTotalMs != nil {
			capacityMs = maxInt64(*in.capacityWaitTotalMs-capacityBeforeMs, 0)
		}
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_total", totalMs)
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_capacity_wait", capacityMs)
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_non_capacity", maxInt64(totalMs-capacityMs, 0))
		if in.candidateTotalAccumMs != nil {
			*in.candidateTotalAccumMs += totalMs
		}
	}()
	// BUG-0379 复审 C1：activeAccountLockObservation 是请求级共享变量，跨候选
	// 复用；进入新候选前必须清零，否则前一候选（已观察到锁行）的观察会让本
	// 候选的派发前读失败被误判为「本账户已观察到锁行」而错误终止（M4 口径
	// 要求按账户判定）。同一次候选处理内的多尝试（同账户重试）仍共享本轮观察。
	if in.activeAccountLockObservation != nil {
		*in.activeAccountLockObservation = nil
	}
	originalAccount := in.originalAccount
	usageContext := in.usageContext
	auditCapture := in.auditCapture
	signal := in.signal

	// 请求级真实出站预算在候选入口即已满（T302 复审 N-3）：并发/亲和 owner
	// 短等、抑制复查与代理解析都发生在尝试循环头的预算检查之前；不在此截断，
	// 预算已满的请求仍会先等最多 1.2s/2s 才返回。预算终态直接交整池出口按
	// C308-1 渲染，不占槽、不等待。
	if tracker := in.coordination.RequestAttemptTracker; tracker != nil && tracker.RealOutboundAttempts() >= e.Config.RequestRealAttemptLimit {
		lastUpstreamURL := ""
		if *in.lastAttempt != nil {
			lastUpstreamURL = (*in.lastAttempt).UpstreamURL
		}
		*in.lastAttempt = e.recordRequestRealAttemptLimitExhausted(originalAccount, tracker.RealOutboundAttempts(), "candidate_entry", lastUpstreamURL, auditCapture)
		return dispatchResultRequestAttemptLimit, nil, nil
	}

	// Local suppression re-check (Node filterGatewayAccountRuntimeSuppressions
	// with acquireHalfOpenLease).
	var halfOpenLease HalfOpenLease
	var localSuppression SuppressionFilterResult
	if in.bypassLocalSuppression {
		localSuppression = localSuppressionBypassResult([]AccountCandidate{originalAccount})
	} else {
		filter, err := e.Suppression.FilterAsync(ctx, []AccountCandidate{originalAccount}, SuppressionFilterOptions{
			AcquireHalfOpenLease:         true,
			AcquirePrecheckHalfOpenLease: in.args.AllowPrecheckHalfOpen,
			PrecheckHalfOpenGroupKey:     usageContext.SystemAccountID + ":" + usageContext.GroupID,
		})
		if err != nil {
			return dispatchResultContinue, nil, err
		}
		localSuppression = filter
		if len(localSuppression.AcquiredHalfOpenLeases) > 0 {
			halfOpenLease = localSuppression.AcquiredHalfOpenLeases[0]
		}
	}
	if localSuppression.AllSuppressed {
		if in.foregroundBusy != nil {
			in.foregroundSuppression.observe(originalAccount.ID, localSuppression.NextRetryAfterMs)
		}
		*in.lastAttempt = locallySuppressedAttempt(originalAccount, localSuppression.NextRetryAfterMs)
		return dispatchResultContinue, nil, nil
	}

	// Request-time pool target gate (proxy design §10.1/§7.4): the hydrated
	// candidate is reusable only when marked assignable. Otherwise resolve the
	// current lease before the proxy-unavailable and failed-proxy skip checks; a
	// missing or unassignable member lease is repaired inside this request.
	if e.ProxyTargets != nil {
		resolvedAccount, resolveErr := e.ProxyTargets.ResolveAccountProxyTarget(ctx, originalAccount)
		if resolveErr != nil {
			_ = releaseHalfOpenLease(ctx, halfOpenLease)
			return dispatchResultContinue, nil, resolveErr
		}
		originalAccount = resolvedAccount
	}

	// Failed proxy skip.
	//
	// T328：目标级记忆写侧用实际拨号 URL 的 host，读侧必须用驱动规划的同一
	// 出站 host；volcengine speech/ASR 等 builder 会改写服务域，用 BaseURL
	// 会漏掉同目标去重。规划调用只在目标级记忆已存在时发生。
	var proxyTargetHosts []string
	if key := accountProxyDispatchKey(originalAccount); hasTargetScopedProxyFailure(in.failedProxyDispatchKeys, key) {
		if hosts, ok := e.proxyDispatchTargetHostsFor(ctx, in.args.Req, originalAccount); ok {
			proxyTargetHosts = hosts
		}
	}
	skippedProxyAttempt, skippedProxyFailure := e.SkipAccountForFailedProxyDispatch(
		in.failedProxyDispatchKeys, originalAccount, proxyTargetHosts)
	if skippedProxyAttempt != nil {
		_ = releaseHalfOpenLease(ctx, halfOpenLease)
		*in.lastAttempt = skippedProxyAttempt
		in.failedAccountIDs[originalAccount.ID] = struct{}{}
		// 连接级代理记忆是请求内可恢复失败：本轮跳过发生在真实拨号之前，
		// 没有产生新的代理事实。若只登记本地耗尽而不导出可恢复，多分组场景
		// 下后备分组里被同一代理记忆跳过的账户会把整池重扫/链面强制重入
		// 判成终态，连接级的重拨机会丢失（T324 复审 P2）。可恢复判定读取
		// 类型化 Kind，不再比较展示文案（T332）。
		if skippedProxyFailure.Recoverable() {
			registerRecoverableAccountFailure(in.recoverableFailedAccountIDs, originalAccount.ID, accountFailureProxyConnect)
		}
		registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, originalAccount.ID)
		registerProxyExhaustedAccount(in.proxyExhaustedAccountIDs, originalAccount.ID)
		return dispatchResultContinue, nil, nil
	}

	// Unavailable proxy profile.
	unavailableProxyAuditAttemptIndex := *in.auditAttemptIndex + 1
	unavailableProxyAttempt, proxyErr := e.HandleUnavailableProxyProfile(
		ctx, in.args.Req, *usageContext, originalAccount, in.settings,
		in.failedProxyDispatchKeys,
		auditCapture, unavailableProxyAuditAttemptIndex,
	)
	if proxyErr != nil {
		_ = releaseHalfOpenLease(ctx, halfOpenLease)
		return dispatchResultContinue, nil, proxyErr
	}
	if unavailableProxyAttempt != nil {
		*in.auditAttemptIndex = unavailableProxyAuditAttemptIndex
		_ = releaseHalfOpenLease(ctx, halfOpenLease)
		*in.lastAttempt = unavailableProxyAttempt
		in.failedAccountIDs[originalAccount.ID] = struct{}{}
		registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, originalAccount.ID)
		registerProxyExhaustedAccount(in.proxyExhaustedAccountIDs, originalAccount.ID)
		return dispatchResultContinue, nil, nil
	}

	// Concurrency acquire with short retry.
	gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_pre_capacity", time.Since(candidateStartedAt).Milliseconds())
	capacityPhaseStartedAt := time.Now()
	concurrencyAccountID := gatewaySessionConcurrencyID(originalAccount)
	// rpmAttemptCovered 表示当前并发槽的 RPM 计数尚未被一次真实出站消费：
	// TryAcquire/预留槽已计 1 次，首个到达出站点的尝试直接清零，后续同槽尝试
	// 在出站前逐次 ConsumeRPM（T161）。
	rpmAttemptCovered := false
	reservedSlot := e.takeReservedSlot(in.args.PreAcquiredConcurrency, originalAccount)
	var concurrencySlot ConcurrencySlot
	var concurrencyAcquireWaitedMs int64
	if reservedSlot != nil {
		concurrencySlot = *reservedSlot
		// 预留槽无短等，请求级预算不变（Node :768-771 reservedSlot 的
		// remainingWaitBudgetMs 原样携带 concurrencyRetryWaitBudgetMs）。
	} else {
		requestWaitBudgetMs := *in.concurrencyRetryWaitBudgetMs
		if in.foregroundRecheck {
			requestWaitBudgetMs = 0
		}
		ownerWaitBudgetMs := int64(0)
		ownerFixedPollMs := int64(0)
		if in.args.SessionAffinityOwnerAccountID != "" && originalAccount.ID == in.args.SessionAffinityOwnerAccountID {
			ownerWaitBudgetMs = sessionAffinityOwnerWaitBudgetMs(e.Config.SessionAffinityOwnerWaitBudgetMs, in.args.SessionAffinityWaitPlanned, in.args.SessionAffinityWaitRemainingMs)
			if in.sessionAffinityOwnerWaitBudgetMs != nil {
				ownerWaitBudgetMs = *in.sessionAffinityOwnerWaitBudgetMs
			}
			requestWaitBudgetMs = ownerWaitBudgetMs
			if ownerWaitBudgetMs > 0 {
				ownerFixedPollMs = e.Config.SessionAffinityWaitPollIntervalMs
			}
		}
		acquired, waitedMs, remainingWaitBudgetMs, acquireErr := e.acquireAccountConcurrencyWithShortRetry(
			ctx, signal, concurrencyAccountID, originalAccount.ConcurrencyLimit, originalAccount.RPMLimit,
			requestWaitBudgetMs, gatewayprotoLane(in.requestLane), in.args.GroupSchedulingPolicy,
			in.coordination.ServerRetryBudget, ownerFixedPollMs,
		)
		if acquireErr != nil {
			_ = releaseHalfOpenLease(ctx, halfOpenLease)
			return dispatchResultContinue, nil, acquireErr
		}
		concurrencySlot = acquired
		concurrencyAcquireWaitedMs = waitedMs
		if in.capacityWaitTotalMs != nil && waitedMs > 0 {
			*in.capacityWaitTotalMs += waitedMs
		}
		// BUG-0247 项 2：请求级并发等待预算按本次获取实际短等递减
		//（Node upstream-dispatch.ts:793 concurrencyRetryWaitBudgetMs =
		// concurrencyAcquire.remainingWaitBudgetMs；预算在外环容量等待后由
		// upstreamdispatch.go 三处重置点刷新）。
		if ownerWaitBudgetMs > 0 {
			// owner 用独立小预算，但消耗的是请求级总预算：返回“总预算 - 实际
			// 等待”，让后续账户仍可使用剩余额度。等待时长单独记指标 + 审计。
			outcome := "capacity_rejected"
			if concurrencySlot.Acquired {
				outcome = "acquired"
			}
			in.args.AuditCapture.AddGatewayMetadata("session_affinity_affinity_wait", map[string]any{
				"accountId": originalAccount.ID,
				"waitedMs":  waitedMs,
				"outcome":   outcome,
			})
			gatewayusage.RecordGatewaySessionAffinityAffinityWaitMetric(waitedMs)
			if in.sessionAffinityOwnerWaitBudgetMs != nil {
				consumeSessionAffinityOwnerWaitBudget(in.sessionAffinityOwnerWaitBudgetMs, waitedMs)
			}
			*in.concurrencyRetryWaitBudgetMs = remainingAfterAffinityOwnerWait(*in.concurrencyRetryWaitBudgetMs, waitedMs, in.coordination.ServerRetryBudget)
		} else if !in.foregroundRecheck {
			*in.concurrencyRetryWaitBudgetMs = remainingWaitBudgetMs
		}
	}
	if !concurrencySlot.Acquired {
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_capacity_phase", time.Since(capacityPhaseStartedAt).Milliseconds())
		_ = releaseHalfOpenLease(ctx, halfOpenLease)
		attempt, failure := accountCapacityLimitRejection(originalAccount, concurrencySlot, concurrencyAcquireWaitedMs)
		*in.lastAttempt = attempt
		*in.capacityLimitFailures = append(*in.capacityLimitFailures, failure)
		return dispatchResultContinue, nil, nil
	}
	capacityFinishedAt := time.Now()
	gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_capacity_phase", capacityFinishedAt.Sub(capacityPhaseStartedAt).Milliseconds())
	// 预留槽与成功占位都已计入首次出站的 RPM；首个出站点消费该标记。
	rpmAttemptCovered = true
	if concurrencySlot.MarkFirstOutput == nil {
		concurrencySlot.MarkFirstOutput = func() {}
	}
	if concurrencySlot.Release == nil {
		concurrencySlot.Release = func() {}
	}
	// T303②/T301：普通占槽与 speed-first 预留槽统一按「真实出站」判定 RPM
	// 归属——busy 重取、整池重扫、预留已 take 但发送前放弃（预算/容量/锁等
	// 出口）都走 ReleaseUnused 同窗口退还预记；真实出站后 MarkFirstDispatch
	// 置位，释放只退并发。
	wrapConcurrencySlotRPMRefund(&concurrencySlot)

	keepConcurrencySlot := false
	releaseTransientState := func() {
		if !keepConcurrencySlot {
			concurrencySlot.Release()
			_ = releaseHalfOpenLease(ctx, halfOpenLease)
		}
	}

	// 单 key 账户候选内单轮次（账户多 key 退役，2026-12-10）：无账户内 Key
	// 轮换 do/while、无 keyModel busy/blocked 换 key 臂——账户唯一 key 失败
	// 直接进入既有账户级失败流水线（错误策略 → 冷却/熔断/请求内切账户/切
	// 分组）。64 次请求级真实 attempt 预算、墙钟与跨账户物理凭据去重保持不变。
	skipAccount := false
	// lockedStop 标记本轮候选处理因锁死门终止：退出后必须让整请求停在锁死
	// 账号上（dispatchResultLocked），而不是继续下一候选。
	lockedStop := false
	// attemptLimitStop 标记本轮候选处理因请求级真实上游 attempt 安全上限到达
	// 而终止（C308-1）：整个请求的终态，退出后直接返回
	// dispatchResultRequestAttemptLimit，不再继续候选/段/整池。
	attemptLimitStop := false
	var accountScopedResult *UpstreamDispatchResult

candidatePass:
	for {
		account := originalAccount
		effectiveServiceTier := usageContext.EffectiveServiceTier
		if effectiveServiceTier == "" {
			effectiveServiceTier = usageContext.RequestedServiceTier
		}
		if effectiveServiceTier == "" {
			effectiveServiceTier = "default"
		}

		// Account preparation.
		preparedAccount, prepErr := e.PrepareUpstreamAccount(ctx, account)
		if prepErr != nil {
			releaseTransientState()
			return dispatchResultContinue, nil, prepErr
		}
		account = preparedAccount
		upstreamUrls, urlErr := e.Driver.BuildGatewayUpstreamURLsForAccount(ctx, account, in.args.Req)
		if urlErr != nil {
			releaseTransientState()
			return dispatchResultContinue, nil, urlErr
		}
		if len(upstreamUrls) == 0 {
			// 上游 URL 构造为空是静默跳过候选的独立原因（沿用账户级跳过
			// marker 的审计 metadata 写法），无痕迹会导致该账户看起来凭空消失。
			auditCapture.AddGatewayMetadata("account_upstream_urls_empty_dispatch_skip", map[string]any{
				"accountId":   account.ID,
				"accountName": account.Name,
				"reason":      "upstream_urls_empty",
			})
			registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, account.ID)
			skipAccount = true
			break candidatePass
		}

		requestParts, partsErr := e.BuildPreparedUpstreamRequestParts(ctx, in.args.Req, account, *usageContext, in.args.RequestClientCompatibility)
		if partsErr != nil {
			err := partsErr
			var localErr *gatewaypreauth.GatewayLocalProtocolResponse
			var adapterErr UpstreamAdapterContractError
			var validationErr *gatewaypreauth.GatewayRequestValidationError
			switch {
			case signal.Err() != nil,
				errors.As(err, &localErr),
				errors.As(err, &adapterErr) && !adapterErr.IsAccountScoped(),
				errors.As(err, &validationErr) && !validationErr.AccountScoped:
				releaseTransientState()
				return dispatchResultContinue, nil, err
			default:
				*in.auditAttemptIndex++
				requestErrorResult, handleErr := e.FailureDispatcher.HandleUpstreamRequestError(ctx, UpstreamRequestErrorInput{
					Req:                         in.args.Req,
					RequestLane:                 in.requestLane,
					UsageContext:                *usageContext,
					AuditCapture:                auditCapture,
					AuditAttemptID:              "",
					Account:                     account,
					UpstreamURL:                 "account:preparation",
					AttemptStartedAt:            gatewayupstream.NowMs(),
					AttemptIndex:                0,
					AuditAttemptIndex:           *in.auditAttemptIndex,
					Settings:                    in.settings,
					SessionAffinityKey:          in.args.SessionAffinityKey,
					LastAttempt:                 *in.lastAttempt,
					Error:                       err,
					ClientIPAccountAvoidance:    in.args.ClientIPAccountAvoidanceTracker,
					AccountStateMutationEnabled: in.automaticAccountStateMutationAllowed,
				})
				if handleErr != nil {
					releaseTransientState()
					return dispatchResultContinue, nil, handleErr
				}
				if requestErrorResult.LastAttempt != nil {
					*in.lastAttempt = requestErrorResult.LastAttempt
				}
				in.failedAccountIDs[account.ID] = struct{}{}
				// 准备失败最终失败（单 key 账户无换 Key 臂）：账户在本请求内已无
				// 后续可发送尝试，登记请求级本地耗尽集合（T302）。
				registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, account.ID)
				skipAccount = true
			}
			if skipAccount {
				break candidatePass
			}
		}

		headers := requestParts.Headers
		body := requestParts.Body
		if in.coordination.RequestBodyOverride != nil && in.coordination.RequestBodyOverride.AccountID == account.ID {
			body = in.coordination.RequestBodyOverride.Body
		}
		effectiveServiceTier = requestParts.EffectiveServiceTier
		usageContext.EffectiveServiceTier = effectiveServiceTier
		usageContext.EffectiveReasoningEffort = requestParts.EffectiveReasoningEffort

		// T93-1 / T93-4：在选定账户、拿到 vendor 与上游映射模型、最终上游
		// 请求体已定稿之后、真正发上游请求之前做请求级在途额度预占
		// （API Key + 授权/团队 scope，一次请求一次）。拒绝是整请求终态，
		// 不换账户重试。
		if reserveErr := e.reserveUpstreamInflightQuota(ctx, in.args.Req, *usageContext, account, body, effectiveServiceTier); reserveErr != nil {
			releaseTransientState()
			return dispatchResultContinue, nil, reserveErr
		}

		gatewayusage.RecordGatewayStageDurationMetric("dispatch_candidate_post_capacity", time.Since(capacityFinishedAt).Milliseconds())
		gatewayusage.RecordGatewayStageDurationMetric("dispatch_pre_upstream", time.Since(candidateStartedAt).Milliseconds())
		upstreamAttemptStartedAt := time.Now()
		kind, stop, loopErr := e.runUpstreamAttemptLoop(ctx, upstreamAttemptLoopContext{
			in:                       &in,
			account:                  account,
			concurrencyAccountID:     concurrencyAccountID,
			rpmAttemptCovered:        &rpmAttemptCovered,
			headers:                  headers,
			body:                     body,
			upstreamUrls:             upstreamUrls,
			effectiveServiceTier:     effectiveServiceTier,
			effectiveReasoningEffort: requestParts.EffectiveReasoningEffort,
			concurrencySlot:          &concurrencySlot,
			halfOpenLease:            halfOpenLease,
			keepConcurrencySlotRef:   &keepConcurrencySlot,
			resultRef:                &accountScopedResult,
			usageContext:             usageContext,
			auditCapture:             auditCapture,
			signal:                   signal,
		})
		gatewayusage.RecordGatewayStageDurationMetric("upstream_attempt_loop", time.Since(upstreamAttemptStartedAt).Milliseconds())
		if loopErr != nil {
			releaseTransientState()
			return dispatchResultContinue, nil, loopErr
		}
		switch kind {
		case attemptLoopSelected:
			releaseTransientState()
			return dispatchResultSelected, accountScopedResult, nil
		}
		switch stop {
		case attemptStopAccount:
			// 尝试内锁死门已判定的账户级跳过：直接继续下一候选，不重复过最终
			// 锁死门（与既有出口语义逐字节一致）。
		case attemptStopCandidateSkip:
			// 候选内预备期跳过（keyModel 准入不可用）：候选内跳过出口绕过了
			// 尝试内锁死门，经最终锁死门复核（原 Key 池不可用出口同型）。
			skipAccount = true
		case attemptStopLocked:
			lockedStop = true
		case attemptStopRequestAttemptLimit:
			attemptLimitStop = true
		}
		// 单 key 账户候选内单轮次：无轮换重入。
		break candidatePass
	}

	releaseTransientState()
	// 请求级真实上游 attempt 安全上限到达（C308-1）：整个请求的终态，先于
	// lockedStop 判定返回——不再尝试其他候选/段/整池，不写锁死门，由链面
	// 渲染固定 503 gateway_request_attempt_limit_exhausted 契约。
	if attemptLimitStop {
		return dispatchResultRequestAttemptLimit, nil, nil
	}
	// 最终锁死门（M3 复审）：准备期 skip（无上游 URL、准备失败、keyModel 准入
	// 不可选）等候选内跳过出口（skipAccount）绕过尝试内的锁死门，锁死窗口内
	// 同样不得切换到其他候选。已经过尝试内锁死门判定的出口（attemptStopAccount，
	// 含显式策略失败）不重复判定：显式策略已由失败派发器把账户置为不可调度，
	// 锁行可能仍处于阻断态，不得在此反向钉住请求。未锁账户行为不变。
	if !lockedStop && skipAccount && in.accountLockTrafficEnabled && e.Locks != nil {
		lockState, stateErr := e.Locks.FindStateAsync(ctx, originalAccount.ID)
		switch {
		case stateErr != nil:
			// 读取失败与 M4 同规则：仅当本请求已观察到该账户锁行时才 fail-closed。
			if accountLockObservationPresent(in.activeAccountLockObservation) {
				return dispatchResultLocked, nil, nil
			}
		case lockState != nil && accountLockBlocksCrossAccount(*lockState):
			return dispatchResultLocked, nil, nil
		}
	}
	// BUG-0247 项 3：此处不存在 accountScopedResult 非 nil 的到达路径——
	// *c.loop.resultRef（=&accountScopedResult）仅在 attemptoutcomes.go 两个
	// 构造点（response.OK 与 ReturnResponse 分支）写入，且每次写入后立即
	// 返回 responseKindSelected；runUpstreamAttemptLoop 将其映射为
	// attemptLoopSelected 后，上面的 switch 已提前 return dispatchResultSelected。
	// 因此候选轮次正常退出（break）时 resultRef 必然未被写入，
	// 旧的 nil 检查分支不可达，已删。
	// M-2（BUG-0174）: a single-account terminal skip continues the cycle with
	// the next candidate (Node upstream-dispatch.ts:619 for-of). skipAccount
	// is true exactly when this account's candidate pass ended through one of
	// the per-account terminals. Whole-cycle termination is only ever returned
	// as an error above.
	//
	// 终端路径归类（账户多 key 退役后的单轮次形态，历史对照归档
	// upstream-dispatch.ts）：
	// 单账户跳过（skipAccount / attemptStopAccount，同周期继续其余候选）：
	//   - 归档 :894  无上游 URL（break）
	//   - 归档 :967  Key 池不可用——随多 key 退役删除（账户唯一 key 直用）
	//   - 归档 :1087-1089 准备失败 skip_account（failedAccountIds + break）
	//   - 归档 :1275-1276 attempt 去重拒绝（attemptStopAccount）
	//   - 归档 :1543-1547 响应失败 skip（账户锁跨账户阻断或默认；attemptStopAccount）
	//   - 归档 :1816-1823 传输失败 skip_account（attemptStopAccount）
	//   - 归档 :1839-1840 其余传输失败终局（attemptStopAccount）
	//   - keyModel 准入 busy/blocked/state_unavailable（attemptStopCandidateSkip，
	//     经最终锁死门复核）
	// 整组终止（Node throw → Go 以 error 返回 loopErr，FetchFirstAvailableUpstream
	// 直接向上传播）：
	//   - 归档 :620 请求中止 throwIfRequestAborted
	//   - 归档 :782-791 并发获取错误
	//   - 归档 :1050-1057 准备 rethrow：中止 / local protocol /
	//     非账户级 adapter / 非账户级 validation
	//   - 归档 :1099 墙钟预算断言错误
	//   - 归档 :1549-1551 GatewayRequestWallBudgetExhaustedError
	//   - 归档 :1653-1665 非账户级 local/validation/adapter
	//   - 归档 :1666-1703 first-byte deadline：wall_precommit → 墙钟耗尽；否则
	//     NormalRouteFirstByteCutoverError
	//   - 归档 :1704-1725 中止后记录 + rethrow
	//   - 归档 :1726-1758 未证实的传输失败 rethrow
	// 继续 Key 轮换（归档 do/while 臂）——随多 key 退役全部删除：
	//   - 归档 :1092-1095 准备失败可换 Key
	//   - 归档 :1228 / :1251 key-model busy/blocked/state_unavailable
	//   - 归档 :1521-1522 响应失败换 Key
	//   - 归档 :1836-1837 传输失败换 Key
	if lockedStop {
		// 锁死门终止：不进入同周期其余候选（设计 §3.4 第 3 条）。并发槽与
		// 半开租约已由上方 releaseTransientState 释放。
		return dispatchResultLocked, nil, nil
	}
	return dispatchResultContinue, nil, nil
}

// M-3（BUG-0174）busy 前台有界等待窗常量（归档 upstream-dispatch.ts:305-306
// 本地常量的 Go 镜像）：生产默认与 v1.2 契约一致（poll 25ms）；等待窗
// 2026-12-13 经 T347 由 1_200ms 上调至 10_000ms——gateway 重启后客户端重放
// 突发远大于前台槽位（当时 KeyModelForegroundLimit=2，2026-12-14 T347 续上调为
// 4），1.2s 窗追不上槽位周转，
// 落选请求全部 503 形成持续到积压排空的自持风暴；10s 窗让等待者跨过槽位
// 周转周期被准入，以排队消化突发（仍受请求墙钟预算扣最终响应预留收口，
// 非无界队列）。普通非流式文本可让位首发按请求共享，其余在候选内消费。
// 注入点从 EngineConfig 字段收口
// 为本包级变量（测试直接赋值缩短等待，与原 EngineConfig 字段注入形态等价；
// Deliberately not env-backed，运维无理由移动生产的 busy 等待节奏）。
var (
	keyModelForegroundQueueWaitMs int64 = 10_000
	keyModelForegroundQueuePollMs int64 = 25
)

// attemptLoopKind carries the loop outcome.
type attemptLoopKind int

const (
	attemptLoopExhausted attemptLoopKind = iota
	attemptLoopSelected
)

// runUpstreamAttemptLoop mirrors the `for (const upstreamUrl of upstreamUrls)
// for (let attemptIndex...)` double loop including success, failed-response
// and error handling.
func (e *Engine) runUpstreamAttemptLoop(ctx context.Context, c upstreamAttemptLoopContext) (attemptLoopKind, attemptStop, error) {
	in := c.in
	usageContext := c.usageContext
	auditCapture := c.auditCapture
	signal := c.signal

	// BUG-0379（T303）：pendingKeyModelAttempt 持有「当前迭代已取得、尚未交接」
	// 的 Key 模型前台许可。许可取得 → PerformUpstreamRequestAttempt 之间的全部
	// 出口（尝试注册错误、锁行观察读失败、RPM 消费失败/拒绝等）由本 defer 统一
	// 按 unknown 幂等结算（settle-once：释放许可并停止续租）；既有显式结算点
	// 保留，结算失败只记 warn 不改变请求结果，ctx 用 WithoutCancel（结算 IO 不
	// 随请求取消失效）。许可交接给出站执行/响应处理时清空持有引用：已选中路径
	// 的许可随结果转出链面 post-verdict 结算，出站后的出口归响应/错误处理链负责。
	var pendingKeyModelAttempt *gatewayaccounteffects.GatewayKeyModelAttempt

	// M-3（BUG-0174）busy 前台有界等待窗起点（归档 :629/:980-984）：函数级
	// 持有，busy 首次记录、非 busy 准入清零（归档 :1044），窗口跨 attempt
	// 循环在本候选内累计消费。
	keyModelForegroundWaitStartedAtMs := int64(0)
	defer func() {
		if pendingKeyModelAttempt == nil {
			return
		}
		if err := pendingKeyModelAttempt.ReportUnknown(context.WithoutCancel(ctx)); err != nil {
			slog.Warn("未派发出口的 Key 模型前台许可兜底结算失败",
				"event", "gateway_dispatch_undispatched_key_model_permit_settle_failed",
				"error", err.Error())
		}
	}()

	// requestAttemptBudgetExhausted 构造请求级真实出站预算截断终态（C308-1）。
	// 计数只在真实发送前递增；本闭包只读计数，用于在去重/Key 模型准入等前置
	// 门前识别「预算已满」并优先返回可区分的截断 marker，而不是被后续本地
	// 跳过出口覆盖成池穷尽/去重终态。
	requestAttemptBudgetExhausted := func(account AccountCandidate) (attemptLoopKind, attemptStop, error) {
		attempts := in.coordination.RequestAttemptTracker.RealOutboundAttempts()
		lastUpstreamURL := ""
		if *in.lastAttempt != nil {
			lastUpstreamURL = (*in.lastAttempt).UpstreamURL
		}
		*in.lastAttempt = e.recordRequestRealAttemptLimitExhausted(account, attempts, "attempt_loop", lastUpstreamURL, auditCapture)
		return attemptLoopExhausted, attemptStopRequestAttemptLimit, nil
	}

	for _, upstreamURL := range c.upstreamUrls {
		attemptIndex := 0
		for {
			if err := throwIfRequestAborted(signal); err != nil {
				return attemptLoopExhausted, attemptStopNone, err
			}
			if in.coordination.RequestAttemptTracker.RealOutboundAttempts() >= e.Config.RequestRealAttemptLimit {
				return requestAttemptBudgetExhausted(c.account)
			}
			reserveMs := int64(0)
			minimumMeaningfulAttemptMs := int64(0)
			if in.coordination.Scope == CoordinationScopeGatewayRequest {
				reserveMs = gatewayrouting.DefaultGatewayFinalResponseReserveMs
				// C1 启动门槛（调度慢失败直切与墙钟收尾修复设计 §4）：剩余预算
				// 扣渲染保留后小于一次有意义尝试的最小窗口时不启动新尝试。
				minimumMeaningfulAttemptMs = in.settings.GatewayAttemptStartMinWindowMs
			}
			if err := e.assertGatewayRequestWallBudgetAvailableForAttempt(in.coordination.GatewayRequestWallBudget, in.coordination.RequestAttemptTracker, auditCapture, reserveMs, minimumMeaningfulAttemptMs); err != nil {
				return attemptLoopExhausted, attemptStopNone, err
			}
			accountRuntimeKey, keyErr := gatewayAccountRuntimeKey(c.account)
			if keyErr != nil {
				return attemptLoopExhausted, attemptStopNone, keyErr
			}
			protocolModelKey, keyErr := gatewayrouting.GatewayAttemptProtocolModelKey(accountRuntimeKey, c.account.ProtocolCode, c.account.ProtocolVersion, requestModelOrEmpty(in.args.Req))
			if keyErr != nil {
				return attemptLoopExhausted, attemptStopNone, keyErr
			}
			// 多 key 退役后无账户内 Key 指纹维度：identity 恒不带 KeyFingerprint
			//（与原非池隔离账户形态一致），账户唯一 key 的物理凭据身份由
			// PhysicalCredentialKey 承载（跨账户物理凭据去重保留）。
			dispatchAttemptIdentity := gatewayrouting.GatewayDispatchAttemptIdentity{
				AccountRuntimeKey:     accountRuntimeKey,
				PhysicalCredentialKey: accountPhysicalCredentialKey(c.account),
				ProtocolModelKey:      protocolModelKey,
			}
			attemptTier := gatewayAccountDispatchPriorityTier(c.account, in.args.ModelPriority)
			if in.primaryDispatchTier != "" && attemptTier != in.primaryDispatchTier {
				if _, seen := in.observedEscapedTiers[attemptTier]; !seen {
					in.observedEscapedTiers[attemptTier] = struct{}{}
				}
			}
			attemptStartedAt := gatewayupstream.NowMs()

			var normalRouteFirstByteDeadline *gatewayrouting.NormalRouteAttemptFirstByteDeadline
			var firstByteDeadlineCoordinator *NormalRouteFirstByteAttemptCoordinator
			var firstByteDeadline attemptFirstByteDecision
			totalTimeDeadlineTriggered := &atomic.Bool{}
			var onFirstByteDeadline FirstByteDeadlineHandler
			attemptTimeoutProfile := in.timeoutProfile
			var normalRouteTotalTimeDeadlineMs *int64
			var onTotalTimeDeadline gatewayupstream.TotalTimeDeadlineHandler

			resolveFirstByteDeadline := func(startedAt int64) (gatewayrouting.NormalRouteAttemptFirstByteDeadline, error) {
				return gatewayrouting.ResolveNormalRouteAttemptFirstByteDeadline(gatewayrouting.NormalRouteAttemptFirstByteDeadlineInput{
					Config:                          *in.coordination.NormalRouteFirstByteConfig,
					GatewayRequestWallBudget:        in.coordination.GatewayRequestWallBudget,
					AttemptStartedAtMs:              startedAt,
					LaneFirstByteTimeoutMs:          in.timeoutProfile.FirstByteTimeoutMs,
					UncommittedAttemptMaxLifetimeMs: in.timeoutProfile.UncommittedAttemptMaxLifetimeMs,
				})
			}
			makeFirstByteHandler := func(deadline *gatewayrouting.NormalRouteAttemptFirstByteDeadline, coordinator *NormalRouteFirstByteAttemptCoordinator) FirstByteDeadlineHandler {
				return firstByteDeadline.handler(func(input FirstByteDeadlineDecisionInput) FirstByteDeadlineAction {
					if in.coordination.OnNormalRouteFirstByteDeadline != nil {
						return in.coordination.OnNormalRouteFirstByteDeadline(input, c.account, *deadline, coordinator)
					}
					return FirstByteDeadlineActionAbort
				})
			}

			// Key-model admission.
			keyModelAttemptID := "keymodel:" + usageContext.TraceID + ":" + int64ToString(int64(attemptIndex)) + ":" + int64ToString(int64(*in.auditAttemptIndex+1)) + ":" + uuid4String()
			var keyModelAttempt *gatewayaccounteffects.GatewayKeyModelAttempt
			{
				var preparation gatewayaccounteffects.GatewayKeyModelAttemptPreparation
				if in.args.BypassKeyModelAdmission || e.KeyModel == nil || e.KeyModelStore == nil {
					preparation = gatewayaccounteffects.GatewayKeyModelAttemptPreparation{Status: gatewayaccounteffects.AttemptPreparationDisabled}
				} else if route := ResolveGatewayKeyModelAttemptCapability(in.args.Req, c.account); route == nil {
					// key-model-capability.ts:31-32: a route without model /
					// endpoint family / dispatch revision stays disabled instead
					// of admitting the zero capability.
					preparation = gatewayaccounteffects.GatewayKeyModelAttemptPreparation{Status: gatewayaccounteffects.AttemptPreparationDisabled}
				} else {
					prepared, prepErr := e.KeyModel.Prepare(ctx, e.KeyModelStore, gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput{
						Route:         *route,
						RequestID:     usageContext.TraceID,
						AttemptID:     keyModelAttemptID,
						FailureBudget: in.keyModelFailureBudget,
						// PLAN-20261008T113056000Z 登记补缺：不传 RecoveryTarget
						// 时 memory store 的 recoveryTargets 恒空，恢复 runner
						// Sweep 时 GetRecoveryTarget 返回 nil 直接跳过（空转）。
						RecoveryTarget:        gatewayKeyModelRecoveryTarget(route, usageContext),
						ModelHealthObserver:   in.coordination.ModelDemand,
						ObserveBusinessHealth: usageContext.TrafficSource == "gateway",
					})
					if prepErr != nil {
						// 单 key 账户无换 key 重入（原 release 并发槽 + 重取 +
						// attemptLoopRetryKey 臂随轮换循环退役）：准入状态不可读
						// 按候选预备期跳过出口处理，并发槽由候选出口
						// releaseTransientState 统一释放。
						*in.lastAttempt = keyModelUnavailableAttempt(c.account, "state_unavailable")
						return attemptLoopExhausted, attemptStopCandidateSkip, nil
					}
					preparation = prepared
					if demand := in.coordination.ModelDemand; demand != nil && !route.BackgroundProbeDisabled &&
						(prepared.Status == gatewayaccounteffects.AttemptPreparationBlocked || prepared.Status == gatewayaccounteffects.AttemptPreparationBusy) {
						demand.ObserveAdmission(ctx, *route, prepared.Status, in.foregroundBusy != nil)
					}
					if prepared.Status == gatewayaccounteffects.AttemptPreparationBusy && e.deferForegroundBusy(ctx, &c, *route, prepared) {
						// 与其他预备期退出共用 RPM 冲正、槽位释放、最终锁门和电路结算。
						*in.lastAttempt = keyModelUnavailableAttempt(c.account, string(prepared.Status))
						return attemptLoopExhausted, attemptStopCandidateSkip, nil
					}
				}
				if preparation.Status == gatewayaccounteffects.AttemptPreparationBusy ||
					preparation.Status == gatewayaccounteffects.AttemptPreparationBlocked {
					// M-3（BUG-0174）busy 前台有界等待窗（v1.2 契约，不随多 key
					// 退役回退；归档 :980-1044）：busy 是容量而非健康。多 key 退役
					// 收口后候选=账户×模型维度、无换 key 重入臂，等待窗在本候选
					// 内原地分段轮询消费：窗内且 wall budget 扣最终响应预留充足
					// 时按 poll 步长等待，每段结束重查准入一次；获得许可继续前台
					// 路径，窗口耗尽仍 busy/blocked 走下方候选预备期跳过。
					if preparation.Status == gatewayaccounteffects.AttemptPreparationBusy {
						if keyModelForegroundWaitStartedAtMs == 0 {
							keyModelForegroundWaitStartedAtMs = gatewayupstream.NowMs()
						}
						for {
							nowMs := gatewayupstream.NowMs()
							waitRemainingMs := keyModelForegroundQueueWaitMs -
								(nowMs - keyModelForegroundWaitStartedAtMs)
							requestRemainingMs := in.coordination.GatewayRequestWallBudget.RemainingMs(nowMs) -
								gatewayrouting.DefaultGatewayFinalResponseReserveMs
							// 等待时长对齐归档 :1219-1226：min(poll, 窗口余量,
							// wall 余量-最终响应预留)，非恒 poll。
							waitMs := minInt64(
								keyModelForegroundQueuePollMs,
								minInt64(
									maxInt64(0, waitRemainingMs),
									maxInt64(0, requestRemainingMs),
								),
							)
							if waitMs <= 0 {
								break
							}
							if err := waitForDelayMs(signal, waitMs); err != nil {
								return attemptLoopExhausted, attemptStopNone, &UpstreamRequestAbortedError{Message: "请求已取消"}
							}
							route := ResolveGatewayKeyModelAttemptCapability(in.args.Req, c.account)
							if route == nil {
								break
							}
							// 等待段结束重查准入（归档轮换重入的候选内原地等价物；
							// attemptID 与首次准入同构、每次生成新值）。
							rePrepared, rePrepErr := e.KeyModel.Prepare(ctx, e.KeyModelStore, gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput{
								Route:                 *route,
								RequestID:             usageContext.TraceID,
								AttemptID:             "keymodel:" + usageContext.TraceID + ":" + int64ToString(int64(attemptIndex)) + ":" + int64ToString(int64(*in.auditAttemptIndex+1)) + ":" + uuid4String(),
								FailureBudget:         in.keyModelFailureBudget,
								RecoveryTarget:        gatewayKeyModelRecoveryTarget(route, usageContext),
								ModelHealthObserver:   in.coordination.ModelDemand,
								ObserveBusinessHealth: usageContext.TrafficSource == "gateway",
							})
							if rePrepErr != nil {
								// 准入状态不可读：与首次 Prepare 同出口（候选预备期跳过）。
								*in.lastAttempt = keyModelUnavailableAttempt(c.account, "state_unavailable")
								return attemptLoopExhausted, attemptStopCandidateSkip, nil
							}
							preparation = rePrepared
							if rePrepared.Status != gatewayaccounteffects.AttemptPreparationBusy {
								break
							}
						}
					}
					if preparation.Status == gatewayaccounteffects.AttemptPreparationAdmitted {
						keyModelAttempt = preparation.Attempt
						// BUG-0379：同步登记到函数级持有引用，未交接出口由 defer 兜底结算。
						pendingKeyModelAttempt = preparation.Attempt
						// 归档 :1044：非 busy 准入关闭本候选的前台等待窗。
						keyModelForegroundWaitStartedAtMs = 0
					} else {
						// 单 key 账户无换 key 臂（blocked 或 busy 等待窗耗尽仍 busy）：
						// 该账户×模型 capability 当前不可承接，按候选预备期跳过出口
						// 交账户级失败流水线（经最终锁死门复核）。
						*in.lastAttempt = keyModelUnavailableAttempt(c.account, string(preparation.Status))
						auditCapture.AddGatewayMetadata("key_model_foreground_dispatch_skip", map[string]any{
							"accountId":      c.account.ID,
							"capabilityHash": preparation.CapabilityHash,
							"outcome":        string(preparation.Status),
							"wakeSequence":   preparation.WakeSequence,
						})
						return attemptLoopExhausted, attemptStopCandidateSkip, nil
					}
				}
				if preparation.Status == gatewayaccounteffects.AttemptPreparationAdmitted {
					keyModelAttempt = preparation.Attempt
					// BUG-0379：同步登记到函数级持有引用，未交接出口由 defer 兜底结算。
					pendingKeyModelAttempt = preparation.Attempt
				}
				if keyModelAttempt != nil && in.accountCircuitAttempt != nil {
					_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
					in.accountCircuitAttempt = nil
				}
			}

			// 准入排队可能耗尽启动窗口，先于传输 governor 重查。
			if err := e.assertGatewayRequestWallBudgetAvailableForAttempt(in.coordination.GatewayRequestWallBudget, in.coordination.RequestAttemptTracker, auditCapture, reserveMs, minimumMeaningfulAttemptMs); err != nil {
				return attemptLoopExhausted, attemptStopNone, err
			}
			var preparationDeadlineAtMs *int64
			if in.coordination.GatewayRequestWallBudget != nil && !in.coordination.GatewayRequestWallBudget.Unbounded {
				deadline := in.coordination.GatewayRequestWallBudget.DeadlineAtMs - reserveMs - minimumMeaningfulAttemptMs
				preparationDeadlineAtMs = &deadline
			}

			// D-133（BUG-0175）PermitLost 消费（key-model-attempt.ts
			// transportSignal = AbortSignal.any([parent, renewalAbort])）：前台
			// 租约续约失败时中止在途上游请求，而不是放任无租约传输继续。
			attemptSignal := signal
			if keyModelAttempt != nil {
				attemptSignal = MergePermitLostSignal(signal, keyModelAttempt.PermitLost())
			}

			// Attempt registration.
			attemptRegistration, regErr := in.coordination.RequestAttemptTracker.TryRecordDispatchAttempt(gatewayrouting.GatewayDispatchAttemptRecordInput{
				GatewayDispatchAttemptIdentity: dispatchAttemptIdentity,
				MatchingConfirmation:           in.accountCircuitAttempt != nil && in.accountCircuitAttempt.IsConfirmation(),
				// 单 key 账户无轮换重入：同一 identity 每请求至多注册一次。
				AllowKeyRotation:   false,
				SemanticRetryID:    in.semanticRetryID,
				SameAccountRetryID: *in.activeSameAccountRetryID,
			})
			if regErr != nil {
				return attemptLoopExhausted, attemptStopNone, regErr
			}
			if !attemptRegistration.Allowed {
				if keyModelAttempt != nil {
					_ = keyModelAttempt.ReportUnknown(ctx)
				}
				*in.lastAttempt = requestDeduplicatedAttempt(c.account, attemptRegistration.Reason)
				in.failedAccountIDs[c.account.ID] = struct{}{}
				registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, c.account.ID)
				auditCapture.AddGatewayMetadata("gateway_request_attempt_deduplicated", map[string]any{
					"accountId":             c.account.ID,
					"accountRuntimeKey":     accountRuntimeKey,
					"physicalCredentialKey": accountPhysicalCredentialKey(c.account),
					"reason":                attemptRegistration.Reason,
					"coordinationScope":     in.coordination.Scope,
				})
				return attemptLoopExhausted, attemptStopAccount, nil
			}
			*in.activeSameAccountRetryID = ""

			// Account lock observation.
			if in.accountLockTrafficEnabled {
				lockState, stateErr := e.Locks.FindStateAsync(ctx, c.account.ID)
				if stateErr != nil {
					// BUG-0379：派发前锁行观察读取失败与 M4 同规则收窄（设计
					// §10.6 派发前锁行口径），不再把单次读失败升级为整请求失败：
					// 只有本请求已观察到该账户锁行时才按锁死有效处理（fail-closed，
					// 停在当前候选）；未观察到锁行时按未观察到锁行继续派发
					// （fail-open，不产生锁观察），原始错误写入审计 metadata 与
					// warn 日志。读失败分支不写观察，不改变下游对观察指针的既有
					// nil 安全消费（lockState == nil 分支同样写 nil）。
					auditCapture.AddGatewayMetadata("account_lock_state_read_failed", map[string]any{
						"accountId": c.account.ID,
						"reason":    "lock_state_read_failed",
						"error":     stateErr.Error(),
					})
					slog.Warn("派发前账户锁行观察读取失败，按未观察到锁行继续派发",
						"event", "gateway_dispatch_account_lock_state_read_failed",
						"accountId", c.account.ID,
						"error", stateErr.Error())
					if accountLockObservationPresent(in.activeAccountLockObservation) {
						return attemptLoopExhausted, attemptStopLocked, nil
					}
				} else if lockState != nil {
					observation := &AccountLockObservation{
						Generation: lockState.Generation,
						IncidentID: lockState.IncidentID,
					}
					if *in.activeAccountLockRetryLease != nil && (*in.activeAccountLockRetryLease).AccountID == c.account.ID {
						leaseID := (*in.activeAccountLockRetryLease).LeaseID
						observation.LeaseID = &leaseID
					}
					*in.activeAccountLockObservation = observation
				} else {
					*in.activeAccountLockObservation = nil
				}
			}

			var auditAttemptID string
			hotQualityAttempt := &hotQualityAttemptHandle{factory: e.HotQualityAttemptFactory, input: HotQualityLifecycleInput{
				AttemptID:       "hotq:" + usageContext.TraceID + ":" + int64ToString(int64(attemptIndex)) + ":" + int64ToString(int64(*in.auditAttemptIndex+1)) + ":" + uuid4String(),
				AccountID:       c.account.ID,
				RequestLane:     in.requestLane,
				Model:           requestModelOrEmpty(in.args.Req),
				ProtocolProfile: hotQualityProtocolProfileOf(c.account),
				// BUG-0241 留档收口：授权绑定上下文与读侧投影
				// （chainHotQualityAccountViewOf）同源，授权账户 runtimeKey
				// 落 id:authorized:... 形态而非裸 ID。
				AccountAccessType:      c.account.AccountAccessType,
				BindingSystemAccountID: derefStringPtr(c.account.BindingSystemAccountID),
				BoundGroupID:           derefStringPtr(c.account.BoundGroupID),
				AccountAuthorizationID: derefStringPtr(c.account.AccountAuthorizationID),
			}}

			markFirstOutput := func() {
				if keyModelAttempt != nil {
					keyModelAttempt.MarkPrecommit()
				}
				c.concurrencySlot.MarkFirstOutput()
				// BUG-0241 留档收口：流式即时首字通道（Node
				// routes.ts:1502-1517 markFirstOutputWithTiming 在首个语义
				// 输出事件时 markFirstByte(Date.now()-attemptStartedAt)）；
				// lifecycle 内只记首个有效值，重复调用幂等。
				elapsedMs := float64(gatewayupstream.NowMs() - attemptStartedAt)
				hotQualityAttempt.MarkFirstByte(&elapsedMs)
			}

			// 每次尝试一个模型归因 slot：观察钩子在 fetch 后、转换前挂到原始
			// 上游流（Node upstream-attempts.ts:180-198），成功结果经 loop
			// 状态带回调用方（chain 响应面绑定响应快照）。
			upstreamResponseModelSlot := &UpstreamResponseModelSlot{}
			preflightBlocked := false
			preflightLimit := false
			preflightStop := attemptStopNone
			var retryRPMResetAtMs *int64
			dispatched := false
			beforeSend := func(prepCtx context.Context, options *gatewayupstream.UpstreamRequestOptions, preparationElapsedMs int64) error {
				if !in.timeoutsDisabled && gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) && in.coordination.NormalRouteFirstByteConfig != nil && IsEffectiveOpenAIStreamRequest(in.args.Req, headerAccountOf(c.account)) && !in.coordination.GatewayRequestWallBudget.Unbounded {
					deadline := in.coordination.GatewayRequestWallBudget.DeadlineAtMs - gatewayrouting.DefaultGatewayFinalResponseReserveMs
					options.ResponsePrecommitDeadlineAtMs = &deadline
				}
				// Grok fallback remains one logical attempt; preserve its original
				// accounting and absolute deadlines while reacquiring transport.
				if dispatched {
					// 兼容回退仍是一项逻辑尝试：仅扣除第二次本地准备，
					// 保留前次真实上游耗时及请求自身的绝对墙钟。
					attemptStartedAt += preparationElapsedMs
					if err := e.assertGatewayRequestWallBudgetAvailableForAttempt(in.coordination.GatewayRequestWallBudget, in.coordination.RequestAttemptTracker, auditCapture, reserveMs, minimumMeaningfulAttemptMs); err != nil {
						return err
					}
					profile := attemptTimeoutProfile
					now := gatewayupstream.NowMs()
					var wallHeaderRemainingMs *int64
					if normalRouteFirstByteDeadline == nil && !in.timeoutsDisabled && gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) && !in.coordination.GatewayRequestWallBudget.Unbounded {
						remaining, err := in.coordination.GatewayRequestWallBudget.PrecommitRemainingMs(gatewayrouting.PrecommitBudgetInput{NowMs: &now, FinalResponseReserveMs: ptrInt64(gatewayrouting.DefaultGatewayFinalResponseReserveMs)})
						if err != nil {
							return err
						}
						originalTimeout := requestTimeoutMsOf(AttemptInput{Req: in.args.Req, Account: c.account, TimeoutProfile: in.timeoutProfile})
						if originalTimeout != nil && remaining <= *originalTimeout {
							deadline := in.coordination.GatewayRequestWallBudget.DeadlineAtMs - gatewayrouting.DefaultGatewayFinalResponseReserveMs
							options.ResponsePrecommitDeadlineAtMs = &deadline
							wallHeaderRemainingMs = &remaining
						}
						profile.FirstResponseTimeoutMs = minInt64(profile.FirstResponseTimeoutMs, remaining)
						profile.NonStreamFirstResponseTimeoutMs = minInt64(profile.NonStreamFirstResponseTimeoutMs, remaining)
					}
					options.TimeoutMs = socketTimeoutMsOf(AttemptInput{Req: in.args.Req, Account: c.account, TimeoutProfile: profile})
					options.RequestTimeoutMs = requestTimeoutMsOf(AttemptInput{Req: in.args.Req, Account: c.account, TimeoutProfile: profile})
					if wallHeaderRemainingMs != nil {
						// The absolute wall timer owns the header deadline. Keep TimeoutMs
						// unchanged for the response body watchdog.
						options.RequestTimeoutMs = nil
						options.DisableHeaderSocketTimeout = options.TimeoutMs != nil && *options.TimeoutMs >= *wallHeaderRemainingMs
					}
					if normalRouteFirstByteDeadline != nil {
						deadline, err := resolveFirstByteDeadline(attemptStartedAt)
						if err != nil {
							return err
						}
						normalRouteFirstByteDeadline = &deadline
						onFirstByteDeadline = makeFirstByteHandler(normalRouteFirstByteDeadline, firstByteDeadlineCoordinator)
						if !firstByteDeadline.triggered.Load() {
							remaining := maxInt64(1, deadline.DeadlineAtMs-now)
							options.FirstByteDeadlineMs = &remaining
							options.FirstByteDeadlineReport = &gatewayupstream.DeadlineReport{ElapsedOffsetMs: maxInt64(0, now-attemptStartedAt), TimeoutMs: deadline.EffectiveDeadlineMs}
							options.OnFirstByteDeadline = onFirstByteDeadline
						}
					}
					if normalRouteTotalTimeDeadlineMs != nil && !totalTimeDeadlineTriggered.Load() {
						remaining := maxInt64(1, attemptStartedAt+*normalRouteTotalTimeDeadlineMs-now)
						options.TotalTimeDeadlineMs = &remaining
						options.TotalTimeDeadlineReport = &gatewayupstream.DeadlineReport{ElapsedOffsetMs: maxInt64(0, now-attemptStartedAt), TimeoutMs: *normalRouteTotalTimeDeadlineMs}
						options.OnTotalTimeDeadline = onTotalTimeDeadline
					}
					return nil
				}
				if err := e.assertGatewayRequestWallBudgetAvailableForAttempt(in.coordination.GatewayRequestWallBudget, in.coordination.RequestAttemptTracker, auditCapture, reserveMs, minimumMeaningfulAttemptMs); err != nil {
					preflightBlocked = true
					return err
				}
				// T161：TryAcquire 已为当前并发槽的首次出站计 1 次 RPM；同一槽内
				// 后续真实上游尝试（同账户重试、Key 轮换、OAuth 刷新、多 URL 轮询）
				// 在出站前逐次消费。消费失败时释放并发槽并按本地容量失败跳候选。
				if c.rpmAttemptCovered != nil && *c.rpmAttemptCovered {
					*c.rpmAttemptCovered = false
				} else if rpmLimit := c.concurrencySlot.RPMLimit; rpmLimit > 0 || c.account.RPMLimit > 0 {
					if rpmLimit <= 0 {
						rpmLimit = c.account.RPMLimit
					}
					allowed, current, resetAtMs, consumeErr := e.consumeAccountRPM(prepCtx, c.concurrencyAccountID, rpmLimit)
					if consumeErr != nil {
						preflightBlocked = true
						return consumeErr
					}
					if !allowed {
						if c.concurrencySlot.Release != nil {
							c.concurrencySlot.Release()
						}
						c.concurrencySlot.Release = func() {}
						rpmSlot := ConcurrencySlot{
							Lane:         string(gatewayprotoLane(in.requestLane)),
							RPMCurrent:   current,
							RPMLimit:     rpmLimit,
							RPMResetAtMs: resetAtMs,
						}
						attempt, failure := accountCapacityLimitRejection(c.account, rpmSlot, 0)
						*in.lastAttempt = attempt
						*in.capacityLimitFailures = append(*in.capacityLimitFailures, failure)
						preflightBlocked = true
						preflightStop = attemptStopAccount
						return errors.New("account RPM capacity rejected")
					}
					retryRPMResetAtMs = &resetAtMs
				}

				// Pricing and payload preparation can block; do not create the audit
				// attempt until the subsequent cancellation and wall checks pass.
				commitAudit := prepareAttemptAudit(prepCtx, auditCapture, StartAttemptInput{
					Account: c.account, AttemptIndex: *in.auditAttemptIndex + 1,
					UpstreamURL: upstreamURL, Method: in.args.Req.MethodUpper(),
					Headers: headerToStringMap(c.headers), Body: c.body,
					RequestForModelAccounting: in.args.Req,
				})
				// RPM may itself wait on storage: recheck cancellation and C1 after it.
				if err := throwIfRequestAborted(attemptSignal); err != nil {
					preflightBlocked = true
					return err
				}
				if err := e.assertGatewayRequestWallBudgetAvailableForAttempt(in.coordination.GatewayRequestWallBudget, in.coordination.RequestAttemptTracker, auditCapture, reserveMs, minimumMeaningfulAttemptMs); err != nil {
					preflightBlocked = true
					return err
				}
				if in.coordination.OnUpstreamAttemptStarted != nil {
					in.coordination.OnUpstreamAttemptStarted(c.account, upstreamURL)
				}
				if err := throwIfRequestAborted(attemptSignal); err != nil {
					preflightBlocked = true
					return err
				}
				if err := e.assertGatewayRequestWallBudgetAvailableForAttempt(in.coordination.GatewayRequestWallBudget, in.coordination.RequestAttemptTracker, auditCapture, reserveMs, minimumMeaningfulAttemptMs); err != nil {
					preflightBlocked = true
					return err
				}
				attemptStartedAt = gatewayupstream.NowMs()
				// Normal-route first-byte deadline. Non-stream requests are
				// exempt: the upstream only answers after the full generation,
				// so a first-byte deadline would cut legitimate long outputs.
				normalRouteFirstByteDeadline = nil
				firstByteDeadlineCoordinator = nil
				if !in.timeoutsDisabled &&
					gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) &&
					in.coordination.NormalRouteFirstByteConfig != nil &&
					IsEffectiveOpenAIStreamRequest(in.args.Req, headerAccountOf(c.account)) {
					deadline, err := resolveFirstByteDeadline(attemptStartedAt)
					if err != nil {
						preflightBlocked = true
						return err
					}
					normalRouteFirstByteDeadline = &deadline
					firstByteDeadlineCoordinator = NewNormalRouteFirstByteAttemptCoordinator()
				}
				onFirstByteDeadline = nil
				if normalRouteFirstByteDeadline != nil {
					onFirstByteDeadline = makeFirstByteHandler(normalRouteFirstByteDeadline, firstByteDeadlineCoordinator)
				}

				// C2 尝试截止裁剪（调度慢失败直切与墙钟收尾修复设计 §4）：成本优先
				// 默认路径此前只受单尝试首字超时约束，晚启动尝试可越过墙钟预算；
				// 未装配速度优先截止时按墙钟预提交线（deadline − 最终响应保留）裁剪
				// 首字超时（limiting-factor 同型，参照 speed_first
				// ResolveNormalRouteAttemptFirstByteDeadline），到点走既有超时失败
				// 结算。Unbounded（压缩）与 image lane 豁免不变（lane 门同 speed_first）。
				attemptTimeoutProfile = in.timeoutProfile
				if normalRouteFirstByteDeadline == nil && !in.timeoutsDisabled &&
					gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) &&
					!in.coordination.GatewayRequestWallBudget.Unbounded {
					wallPrecommitRemainingMs, wallErr := in.coordination.GatewayRequestWallBudget.PrecommitRemainingMs(gatewayrouting.PrecommitBudgetInput{
						NowMs:                  &attemptStartedAt,
						FinalResponseReserveMs: ptrInt64(gatewayrouting.DefaultGatewayFinalResponseReserveMs),
					})
					if wallErr != nil {
						preflightBlocked = true
						return wallErr
					}
					if wallPrecommitRemainingMs < attemptTimeoutProfile.FirstResponseTimeoutMs {
						attemptTimeoutProfile.FirstResponseTimeoutMs = wallPrecommitRemainingMs
					}
					if wallPrecommitRemainingMs < attemptTimeoutProfile.NonStreamFirstResponseTimeoutMs {
						attemptTimeoutProfile.NonStreamFirstResponseTimeoutMs = wallPrecommitRemainingMs
					}
				}

				// Normal-route total-time deadline（设计 6.3）：与首字 timer 并存
				// 互不替代的 attempt 级软观察 timer。档位是链面预算好的参数
				// （TotalTimeLane：超时豁免或大输入判 extended，设计 5.2），压缩
				// 请求在首字豁免门之外照常装配（total_time 维度生效）。适用门与
				// 首字同 lane 判定（副作用 lane 不装）；阈值选档的纯函数与 chain
				// 层完成观测共用（ResolveNormalRouteTotalTimeDeadline），保证同一
				// attempt 样本只用一把尺。
				normalRouteTotalTimeDeadlineMs = nil
				onTotalTimeDeadline = nil
				if in.coordination.NormalRouteSpeedFirstConfig != nil &&
					gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) {
					totalTimeDeadline, ok := ResolveNormalRouteTotalTimeDeadline(NormalRouteTotalTimeDeadlineInput{
						Config:             in.coordination.NormalRouteSpeedFirstConfig,
						Lane:               in.coordination.TotalTimeLane,
						AttemptStartedAtMs: attemptStartedAt,
					})
					if ok {
						thresholdMs := totalTimeDeadline.ThresholdMs
						normalRouteTotalTimeDeadlineMs = &thresholdMs
						onTotalTimeDeadline = func(deadlineInput gatewayupstream.TotalTimeDeadlineDecisionInput) FirstByteDeadlineAction {
							if !totalTimeDeadlineTriggered.CompareAndSwap(false, true) {
								return FirstByteDeadlineActionContinue
							}
							if in.coordination.OnNormalRouteTotalTimeDeadline != nil {
								return in.coordination.OnNormalRouteTotalTimeDeadline(deadlineInput, c.account, thresholdMs)
							}
							// 决策面缺席（观测未接线）= 软观察继续，不中止请求。
							return FirstByteDeadlineActionContinue
						}
					}
				}

				// C308-1（账户内 API Key 故障隔离设计「64 次真实上游 attempt 安全上限」）：
				// 请求级真实出站预算只在真实发送前 check-and-increment。本出口位于
				// Key 模型准入、去重、锁行观察、RPM 消费之后，审计 attempt 与
				// MarkFirstDispatch 之前：上述任一未出站出口（含 RPM 消费拒绝）都已在
				// 更早处返回/跳过，额度只计真实出站。循环头的只读预检保证到达本处时
				// 计数必然未达上限，因此此处拒绝分支是并发/逻辑异常的防御出口；达到
				// 上限立即安全截断——这是请求级终态（attemptStopRequestAttemptLimit），
				// 不再轮换候选/段/整池，不写任何 Key/账户/共享运行态。
				if allowed, _ := in.coordination.RequestAttemptTracker.TryRecordRealOutboundAttempt(e.Config.RequestRealAttemptLimit); !allowed {
					preflightBlocked = true
					preflightLimit = true
					return errors.New("real outbound attempt limit reached")
				}

				*in.auditAttemptIndex++
				auditAttemptID = commitAudit()

				// T303②：本尝试已通过 RPM 判定并到达真实出站点，槽位预记的 RPM
				// 视为已消费；此后释放走原 Release，不再退还。去重拒绝、注册错误、
				// 锁行读失败等未出站出口都在本标记之前返回；ConsumeRPM 拒绝只会在
				// 本槽已有首次真实出站后到达，届时预记早已消费，不存在可退项。
				if c.concurrencySlot.MarkFirstDispatch != nil {
					c.concurrencySlot.MarkFirstDispatch()
				}
				options.TimeoutMs = socketTimeoutMsOf(AttemptInput{Req: in.args.Req, Account: c.account, TimeoutProfile: attemptTimeoutProfile})
				options.RequestTimeoutMs = requestTimeoutMsOf(AttemptInput{Req: in.args.Req, Account: c.account, TimeoutProfile: attemptTimeoutProfile})
				options.FirstByteDeadlineMs = deadlineMsPtr(normalRouteFirstByteDeadline)
				options.OnFirstByteDeadline = onFirstByteDeadline
				options.TotalTimeDeadlineMs = normalRouteTotalTimeDeadlineMs
				options.OnTotalTimeDeadline = onTotalTimeDeadline
				dispatched = true
				if req := in.args.Req; req != nil && req.Observer != nil {
					req.Observer.OutboundStarted()
				}
				return nil
			}
			response, attemptErr := e.PerformUpstreamRequestAttempt(ctx, AttemptInput{
				Req:               in.args.Req,
				Account:           c.account,
				UpstreamURL:       upstreamURL,
				AttemptIndex:      attemptIndex,
				AuditAttemptIndex: *in.auditAttemptIndex,
				Headers:           c.headers,
				Body:              c.body,
				TimeoutProfile:    attemptTimeoutProfile,
				AttemptStartedAt:  attemptStartedAt,
				BeforeSend:        beforeSend,
				OnPreparationAborted: func(elapsedMs int64) {
					if dispatched {
						attemptStartedAt += elapsedMs
					}
				},
				PreparationDeadlineAtMs:    preparationDeadlineAtMs,
				FirstByteDeadlineMs:        deadlineMsPtr(normalRouteFirstByteDeadline),
				OnFirstByteDeadline:        onFirstByteDeadline,
				TotalTimeDeadlineMs:        normalRouteTotalTimeDeadlineMs,
				OnTotalTimeDeadline:        onTotalTimeDeadline,
				Signal:                     attemptSignal,
				RequestClientCompatibility: in.args.RequestClientCompatibility,
				UpstreamResponseModelSlot:  upstreamResponseModelSlot,
			})

			if dispatched && attemptErr != nil {
				if req := in.args.Req; req != nil && req.Observer != nil {
					req.Observer.OutboundFinished()
				}
			}
			if !dispatched && attemptSignal.Err() != nil {
				preflightBlocked = true
				// 只有前台许可丢失时跳过当前候选；父请求取消仍按原取消语义上抛。
				if keyModelAttempt != nil && signal.Err() == nil && ctx.Err() == nil {
					*in.lastAttempt = keyModelUnavailableAttempt(c.account, "state_unavailable")
					preflightStop = attemptStopCandidateSkip
				}
			}
			if !dispatched && IsGatewayResponsePrecommitDeadlineError(attemptErr) {
				attemptErr = &GatewayRequestWallBudgetExhaustedError{WallRemainingMs: in.coordination.GatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs()), MinimumMeaningfulAttemptMs: minimumMeaningfulAttemptMs}
				preflightBlocked = true
			}

			if preflightBlocked {
				if signal.Err() != nil {
					_ = e.Affinity.ForgetAsync(ctx, in.args.SessionAffinityKey, c.account.ID)
				}
				if retryRPMResetAtMs != nil && c.concurrencySlot.ReleaseUnusedRetryRPM != nil {
					c.concurrencySlot.ReleaseUnusedRetryRPM(*retryRPMResetAtMs)
				}
				if preflightLimit {
					return requestAttemptBudgetExhausted(c.account)
				}
				if preflightStop != attemptStopNone {
					return attemptLoopExhausted, preflightStop, nil
				}
				return attemptLoopExhausted, attemptStopNone, attemptErr
			}
			// Error/response handlers own the permit after the transport call.
			pendingKeyModelAttempt = nil

			if attemptErr == nil {
				kind, stop, err := e.handleUpstreamAttemptResponse(ctx, upstreamAttemptResponseContext{
					// Pointer: the compatibility-recovery branch rewrites
					// loop.body for the semantic retry attempt (Node
					// `body = failedResponseResult.recovery.body; continue`).
					loop:                         &c,
					account:                      c.account,
					response:                     response,
					upstreamURL:                  upstreamURL,
					attemptIndex:                 &attemptIndex,
					attemptStartedAt:             attemptStartedAt,
					auditAttemptID:               auditAttemptID,
					hotQualityAttempt:            hotQualityAttempt,
					keyModelAttempt:              keyModelAttempt,
					normalRouteFirstByteDeadline: normalRouteFirstByteDeadline,
					firstByteDeadlineCoordinator: firstByteDeadlineCoordinator,
					onFirstByteDeadline:          onFirstByteDeadline,
					markFirstOutput:              markFirstOutput,
					dispatchAttemptIdentity:      dispatchAttemptIdentity,
					upstreamResponseModelSlot:    upstreamResponseModelSlot,
				})
				if err != nil {
					return attemptLoopExhausted, attemptStopNone, err
				}
				if kind == responseKindSelected {
					return attemptLoopSelected, attemptStopNone, nil
				}
				switch stop {
				case responseStopRetrySameAccount:
					attemptIndex++
					continue
				case responseStopSkipAccount:
					return attemptLoopExhausted, attemptStopAccount, nil
				case responseStopAccountLocked:
					return attemptLoopExhausted, attemptStopLocked, nil
				}
				attemptIndex++
				continue
			}

			var dispatchedWallError *GatewayRequestWallBudgetExhaustedError
			wallAfterDispatch := dispatched && (IsGatewayResponsePrecommitDeadlineError(attemptErr) || errors.As(attemptErr, &dispatchedWallError))
			// Error path (Node catch in the attempt loop).
			// 语义提交点：上游响应头已收到、正文读取失败（StartedBodyTransportError
			// / Incomplete / NonStreamBodyPipeError）→ 标记不可安全重放，终态
			// UpstreamAttemptError 据此置 TerminalUpstreamFailure（设计 §4.2）。
			if in.semanticCommitFailure != nil && IsProvenUpstreamBodyTransportError(attemptErr) {
				*in.semanticCommitFailure = true
				if *in.lastAttempt != nil {
					(*in.lastAttempt).SemanticCommitted = true
				}
			}
			kind, stop, err := e.handleUpstreamAttemptError(ctx, upstreamAttemptErrorContext{
				loop:                         c,
				account:                      c.account,
				attemptFailure:               attemptErr,
				wallAfterDispatch:            wallAfterDispatch,
				upstreamURL:                  upstreamURL,
				attemptIndex:                 attemptIndex,
				attemptStartedAt:             attemptStartedAt,
				auditAttemptID:               auditAttemptID,
				hotQualityAttempt:            hotQualityAttempt,
				keyModelAttempt:              keyModelAttempt,
				normalRouteFirstByteDeadline: normalRouteFirstByteDeadline,
				firstByteDeadlineCoordinator: firstByteDeadlineCoordinator,
				onFirstByteDeadline:          onFirstByteDeadline,
				dispatchAttemptIdentity:      dispatchAttemptIdentity,
			})
			if err != nil {
				return attemptLoopExhausted, attemptStopNone, err
			}
			if kind == errorKindRethrow {
				return attemptLoopExhausted, attemptStopNone, stop.rethrown
			}
			switch stop.kind {
			case errorStopSkipAccount:
				return attemptLoopExhausted, attemptStopAccount, nil
			case errorStopAccountLocked:
				return attemptLoopExhausted, attemptStopLocked, nil
			case errorStopRetrySameAccount:
				attemptIndex++
				continue
			case errorStopURLBreak:
				break
			}
		}
	}
	return attemptLoopExhausted, attemptStopNone, nil
}

// upstreamAttemptLoopContext carries the loop state.
type upstreamAttemptLoopContext struct {
	in                       *dispatchSingleAccountInput
	account                  AccountCandidate
	concurrencyAccountID     string
	rpmAttemptCovered        *bool
	headers                  http.Header
	body                     []byte
	upstreamUrls             []string
	effectiveServiceTier     string
	effectiveReasoningEffort string
	concurrencySlot          *ConcurrencySlot
	halfOpenLease            HalfOpenLease
	keepConcurrencySlotRef   *bool
	resultRef                **UpstreamDispatchResult
	usageContext             *gatewaypreauth.GatewayFailureUsageContext
	auditCapture             AuditCapture
	signal                   context.Context
}

// responseKind / stop tags for handleUpstreamAttemptResponse.
type responseKind int

const (
	responseKindContinue responseKind = iota
	responseKindSelected
)

type responseStopKind int

const (
	responseStopNone responseStopKind = iota
	responseStopRetrySameAccount
	responseStopSkipAccount
	responseStopSemanticRetry
	// responseStopAccountLocked 是锁死门否决跨账号切换的终态停止（设计
	// §3.4）：请求停在当前锁死账号上，由链面渲染 handoff / 503。
	responseStopAccountLocked
)

// NormalRouteTotalTimeDeadlineDefaultMs / NormalRouteCompactionTotalTimeDeadlineDefaultMs
// 是总时间档位阈值的缺省回落（设计 6.2：normal 档默认 120s、extended 档默
// 认 300s），preauth 运行态两字段为 nil（存量策略缺省提交）时生效；取值与
// chain 侧 chainSpeedFirstRuntimeConfigOf 的内联默认一致。
const (
	NormalRouteTotalTimeDeadlineDefaultMs           = 120_000
	NormalRouteCompactionTotalTimeDeadlineDefaultMs = 300_000
)

// NormalRouteTotalTimeDeadlineInput 汇总总时间档位解析输入（设计 6.3：选档
// 在 attempt 装配时解析一次，完成补记沿用该档，不因 usage 精确值换档）。
type NormalRouteTotalTimeDeadlineInput struct {
	// Config 是 preauth 运行态速度优先配置；nil = 不装配总时间 timer。
	Config *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig
	// Lane 是链面预算好的总时间档位（调度内核通用化设计 5.2：超时豁免布
	// 尔 + 估算输入 token 与 SpeedFirstLargeInputTokenThreshold 的比较在链
	// 面完成后传入，内核不做请求形状扫描、不感知"压缩"概念）。
	Lane               TotalTimeLane
	AttemptStartedAtMs int64
}

// NormalRouteTotalTimeDeadline 携带该 attempt 选定的总时间档位。
type NormalRouteTotalTimeDeadline struct {
	// ThresholdMs 是选定档位阈值（相对 attempt 起点的时长）。
	ThresholdMs int64
	// Lane 是该 attempt 选定的档位（入参原样回带：normal / extended）。
	Lane TotalTimeLane
	// DeadlineAtMs 是绝对截止（attemptStartedAtMs + ThresholdMs）。
	DeadlineAtMs int64
}

// ResolveNormalRouteTotalTimeDeadline 镜像设计 6.3 的总时间选档：extended
// 档（链面判定：超时豁免或大输入）取 preauth 压缩档阈值，normal 档取普通
// 档阈值；配置字段 nil 回落内联默认。返回 false = 不装配（配置缺席或阈值
// 非正）。该函数同时被 dispatch 层 timer 装配与 chain 层完成观测消费：同一
// 样本只用一把尺。
func ResolveNormalRouteTotalTimeDeadline(input NormalRouteTotalTimeDeadlineInput) (NormalRouteTotalTimeDeadline, bool) {
	if input.Config == nil {
		return NormalRouteTotalTimeDeadline{}, false
	}
	var configuredMs int64 = NormalRouteTotalTimeDeadlineDefaultMs
	if input.Lane == TotalTimeLaneExtended {
		configuredMs = NormalRouteCompactionTotalTimeDeadlineDefaultMs
		if input.Config.CompactionTotalTimeDeadlineMs != nil && *input.Config.CompactionTotalTimeDeadlineMs > 0 {
			configuredMs = *input.Config.CompactionTotalTimeDeadlineMs
		}
	} else if input.Config.TotalTimeDeadlineMs != nil && *input.Config.TotalTimeDeadlineMs > 0 {
		configuredMs = *input.Config.TotalTimeDeadlineMs
	}
	if configuredMs <= 0 {
		return NormalRouteTotalTimeDeadline{}, false
	}
	return NormalRouteTotalTimeDeadline{
		ThresholdMs:  configuredMs,
		Lane:         input.Lane,
		DeadlineAtMs: input.AttemptStartedAtMs + configuredMs,
	}, true
}

// upstreamAttemptResponseContext carries the response handling inputs.
type upstreamAttemptResponseContext struct {
	// loop is a pointer: the compatibility-recovery branch rewrites
	// loop.body in place for the retry attempt (Node mutates its local
	// `body` before `continue`).
	loop                         *upstreamAttemptLoopContext
	account                      AccountCandidate
	response                     *GatewayUpstreamResponse
	upstreamURL                  string
	attemptIndex                 *int
	attemptStartedAt             int64
	auditAttemptID               string
	hotQualityAttempt            *hotQualityAttemptHandle
	keyModelAttempt              *gatewayaccounteffects.GatewayKeyModelAttempt
	normalRouteFirstByteDeadline *gatewayrouting.NormalRouteAttemptFirstByteDeadline
	firstByteDeadlineCoordinator *NormalRouteFirstByteAttemptCoordinator
	onFirstByteDeadline          FirstByteDeadlineHandler
	markFirstOutput              func()
	dispatchAttemptIdentity      gatewayrouting.GatewayDispatchAttemptIdentity
	// upstreamResponseModelSlot 携带本尝试的原始上游模型归因，写入成功结果
	//（UpstreamDispatchResult.UpstreamResponseModelSlot）。
	upstreamResponseModelSlot *UpstreamResponseModelSlot
}

// errorKind / stop tags for handleUpstreamAttemptError.
type errorKind int

const (
	errorKindHandled errorKind = iota
	errorKindRethrow
)

type errorStopKind int

const (
	errorStopNone errorStopKind = iota
	errorStopSkipAccount
	errorStopRetrySameAccount
	errorStopURLBreak
	// errorStopAccountLocked 是传输失败侧的锁死门终态：与
	// responseStopAccountLocked 同义，终止跨账号切换。
	errorStopAccountLocked
)

type errorStop struct {
	kind     errorStopKind
	rethrown error
}

// upstreamAttemptErrorContext carries the error handling inputs.
type upstreamAttemptErrorContext struct {
	loop                         upstreamAttemptLoopContext
	account                      AccountCandidate
	attemptFailure               error
	wallAfterDispatch            bool
	upstreamURL                  string
	attemptIndex                 int
	attemptStartedAt             int64
	auditAttemptID               string
	hotQualityAttempt            *hotQualityAttemptHandle
	keyModelAttempt              *gatewayaccounteffects.GatewayKeyModelAttempt
	normalRouteFirstByteDeadline *gatewayrouting.NormalRouteAttemptFirstByteDeadline
	firstByteDeadlineCoordinator *NormalRouteFirstByteAttemptCoordinator
	onFirstByteDeadline          FirstByteDeadlineHandler
	dispatchAttemptIdentity      gatewayrouting.GatewayDispatchAttemptIdentity
}
