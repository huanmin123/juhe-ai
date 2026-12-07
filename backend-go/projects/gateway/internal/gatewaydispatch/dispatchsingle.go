package gatewaydispatch

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"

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
	pendingApiKeyFailures        *[]PendingAccountApiKeyFailure
	lastAttempt                  **UpstreamAttempt
	// semanticCommitFailure 在"上游响应已开始、正文传输失败"（proven body
	// transport failure）时置位：此时请求语义已提交，不允许换目标重放。
	semanticCommitFailure        *bool
	auditAttemptIndex            *int
	concurrencyRetryWaitBudgetMs *int64
	// sessionAffinityOwnerWaitBudgetMs 是账户亲和 owner 的请求级剩余等待
	// 额度（独立于通用并发预算）；key 轮换重取与整池重试共用同一递减值。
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
	originalRelease := slot.Release
	var dispatched atomic.Bool
	var releaseOnce sync.Once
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
	// BUG-0379 复审 C1：activeAccountLockObservation 是请求级共享变量，跨候选
	// 复用；进入新候选前必须清零，否则前一候选（已观察到锁行）的观察会让本
	// 候选的派发前读失败被误判为「本账户已观察到锁行」而错误终止（M4 口径
	// 要求按账户判定）。同一次候选处理内的多尝试（Key 轮换）仍共享本轮观察。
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
		*in.lastAttempt = locallySuppressedAttempt(originalAccount, localSuppression.NextRetryAfterMs)
		return dispatchResultContinue, nil, nil
	}

	// Request-time pool target gate (proxy design §10.1/§7.4): the cached
	// candidate's member URL is not the health authority. Resolve the current
	// lease against Redis/PG health before the proxy-unavailable and failed-proxy
	// skip checks; a dead/missing lease is repaired inside this request.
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
		} else {
			*in.concurrencyRetryWaitBudgetMs = remainingWaitBudgetMs
		}
	}
	if !concurrencySlot.Acquired {
		_ = releaseHalfOpenLease(ctx, halfOpenLease)
		attempt, failure := accountCapacityLimitRejection(originalAccount, concurrencySlot, concurrencyAcquireWaitedMs)
		*in.lastAttempt = attempt
		*in.capacityLimitFailures = append(*in.capacityLimitFailures, failure)
		return dispatchResultContinue, nil, nil
	}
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

	// API-key rotation loop (Node do { ... } while (retryAccountApiKey)).
	excludedApiKeyFingerprints := map[string]struct{}{}
	for _, fingerprint := range in.coordination.RequestAttemptTracker.Snapshot().AttemptedKeyFingerprints {
		excludedApiKeyFingerprints[fingerprint] = struct{}{}
	}
	pendingAccountApiKeyFailures := *in.pendingApiKeyFailures
	accountApiKeyAttemptCount := 0
	previousSelectedApiKeyFingerprint := ""
	reacquireConcurrencyForNextKey := false
	// keyModelForegroundWaitStartedAtMs mirrors keyModelForegroundWaitStartedAtMs
	// (upstream-dispatch.ts:850): the busy wait window starts on the first busy
	// rejection of this account and is cleared once an attempt is admitted or
	// disabled again. 0 means unset.
	keyModelForegroundWaitStartedAtMs := int64(0)
	retryAccountApiKey := false
	skipAccount := false
	// lockedStop 标记本轮轮换循环因锁死门终止：退出后必须让整请求停在锁死
	// 账号上（dispatchResultLocked），而不是继续下一候选。
	lockedStop := false
	// attemptLimitStop 标记本轮轮换循环因请求级真实上游 attempt 安全上限到达
	// 而终止（C308-1）：整个请求的终态，退出后直接返回
	// dispatchResultRequestAttemptLimit，不再继续候选/段/整池。
	attemptLimitStop := false
	var accountScopedResult *UpstreamDispatchResult

	// 会话黏性（账户内 Key 会话亲和，设计 §5）：每次 dispatchSingleAccount 调用
	// 至多读取一次，且仅在会话键非空、账户满足池隔离边界时读取；只作用于首轮
	// 普通 Key 选择，后续轮换由排除集与 ContinueAfterFingerprint 接管。读取失败
	// 端口内降级为空串（无黏性），不影响请求。
	stickyLookupDone := false
	resolvePreferredApiKeyFingerprint := func(account AccountCandidate) string {
		if stickyLookupDone {
			return ""
		}
		stickyLookupDone = true
		if in.args.SessionAffinityKey == "" || e.Affinity == nil {
			return ""
		}
		entries := accountApiKeyEntries(e.Config.Secret, accountApiKeySelectionCredentials(account))
		if !isAccountApiKeyPoolIsolationEnabled(account, entries) {
			return ""
		}
		return e.Affinity.StickyApiKeyFingerprintAsync(ctx, in.args.SessionAffinityKey, account.ID)
	}

rotationLoop:
	for {
		retryAccountApiKey = false
		skipAccount = false
		if reacquireConcurrencyForNextKey {
			requestWaitBudgetMs := *in.concurrencyRetryWaitBudgetMs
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
				releaseTransientState()
				return dispatchResultContinue, nil, acquireErr
			}
			// BUG-0247 项 2：Key 轮换重取同样按实际短等递减请求级预算
			//（Node upstream-dispatch.ts:866）。
			if ownerWaitBudgetMs > 0 {
				outcome := "capacity_rejected"
				if acquired.Acquired {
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
			} else {
				*in.concurrencyRetryWaitBudgetMs = remainingWaitBudgetMs
			}
			concurrencySlot = acquired
			reacquireConcurrencyForNextKey = false
			// P0-1（PLAN-20260918T142845703Z）: 生产并发实现未 Acquired 时
			// Release 为 nil（cmd/juhe-ai-gateway/chain_dispatch.go:247-248）；
			// 未获取出口 break 后循环出口仍会执行 releaseTransientState，故先
			// 填充 no-op 兜底（同上方 162-167 行首取路径）再判定，避免 nil
			// Release panic。
			if concurrencySlot.MarkFirstOutput == nil {
				concurrencySlot.MarkFirstOutput = func() {}
			}
			if concurrencySlot.Release == nil {
				concurrencySlot.Release = func() {}
			}
			if !concurrencySlot.Acquired {
				attempt, failure := accountCapacityLimitRejection(originalAccount, concurrencySlot, waitedMs)
				*in.lastAttempt = attempt
				*in.capacityLimitFailures = append(*in.capacityLimitFailures, failure)
				skipAccount = true
				break rotationLoop
			}
			// 新槽的首次出站由 TryAcquire 计数覆盖。
			rpmAttemptCovered = true
			// T303②：Key 轮换重取是普通占槽（无预留），同首取路径参与
			// 「未出站退还」；busy 轮询里未出站即重取的旧槽已由显式释放走
			// ReleaseUnused，此新槽未出站再释放时同样退还。
			wrapConcurrencySlotRPMRefund(&concurrencySlot)
		}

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
			// 上游 URL 构造为空是静默跳过候选的独立原因（对齐 :pool_unavailable
			// 的审计 metadata 写法），无痕迹会导致该账户看起来凭空消失。
			auditCapture.AddGatewayMetadata("account_upstream_urls_empty_dispatch_skip", map[string]any{
				"accountId":   account.ID,
				"accountName": account.Name,
				"reason":      "upstream_urls_empty",
			})
			registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, account.ID)
			skipAccount = true
			break rotationLoop
		}

		sameAccountRetrySelectionActive := *in.activeSameAccountRetryID != "" &&
			in.coordination.SameAccountRetry != nil &&
			*in.activeSameAccountRetryID == in.coordination.SameAccountRetry.RetryID
		accountForApiKeySelection := account
		if in.coordination.SameAccountRetry != nil && !sameAccountRetrySelectionActive && account.SelectedAPIKeyFingerprint != nil {
			stripped := account
			stripped.SelectedAPIKeyFingerprint = nil
			stripped.SelectedAPIKeyIndex = nil
			stripped.SelectedAPIKeyTransientGeneration = nil
			stripped.SelectedAPIKeyRecoveryStartedAt = nil
			accountForApiKeySelection = stripped
		}
		selectedAccount, selected, selectErr := e.SelectAccountApiKeyForDispatch(ctx, accountForApiKeySelection, SelectApiKeyOptions{
			ExcludeFingerprints:        excludedApiKeyFingerprints,
			ContinueAfterFingerprint:   previousSelectedApiKeyFingerprint,
			PreferredApiKeyFingerprint: resolvePreferredApiKeyFingerprint(account),
			AllowExcludedFingerprint: func() string {
				if sameAccountRetrySelectionActive && in.coordination.SameAccountRetry.Account.SelectedAPIKeyFingerprint != nil {
					return *in.coordination.SameAccountRetry.Account.SelectedAPIKeyFingerprint
				}
				return ""
			}(),
		})
		if selectErr != nil {
			releaseTransientState()
			return dispatchResultContinue, nil, selectErr
		}
		if !selected {
			*in.lastAttempt = accountApiKeyPoolUnavailableAttempt(account)
			in.failedAccountIDs[account.ID] = struct{}{}
			registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, account.ID)
			auditCapture.AddGatewayMetadata("account_api_key_pool_unavailable_dispatch_skip", map[string]any{
				"accountId":   account.ID,
				"accountName": account.Name,
			})
			skipAccount = true
			break rotationLoop
		}
		account = selectedAccount
		if account.SelectedAPIKeyFingerprint != nil {
			accountApiKeyAttemptCount++
			excludedApiKeyFingerprints[*account.SelectedAPIKeyFingerprint] = struct{}{}
			previousSelectedApiKeyFingerprint = *account.SelectedAPIKeyFingerprint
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
				retryAccountApiKey = requestErrorResult.KeyScopedFailure &&
					halfOpenLeaseUnclaimed(halfOpenLease) &&
					e.shouldRetryAnotherAccountApiKey(account, true, accountApiKeyAttemptCount, auditCapture)
				if retryAccountApiKey {
					continue rotationLoop
				}
				// 准备失败最终失败（不再换 Key）：账户在本请求内已无后续可发送
				// 尝试，登记请求级本地耗尽集合（T302）。
				registerRequestLocalExhaustedAccount(in.requestLocalExhaustedAccountIDs, account.ID)
				skipAccount = true
			}
			if skipAccount {
				break rotationLoop
			}
			continue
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

		kind, stop, loopErr := e.runUpstreamAttemptLoop(ctx, upstreamAttemptLoopContext{
			in:                                   &in,
			account:                              account,
			concurrencyAccountID:                 concurrencyAccountID,
			rpmAttemptCovered:                    &rpmAttemptCovered,
			headers:                              headers,
			body:                                 body,
			upstreamUrls:                         upstreamUrls,
			effectiveServiceTier:                 effectiveServiceTier,
			effectiveReasoningEffort:             requestParts.EffectiveReasoningEffort,
			excludedApiKeyFingerprints:           excludedApiKeyFingerprints,
			accountApiKeyAttemptCount:            &accountApiKeyAttemptCount,
			concurrencySlot:                      &concurrencySlot,
			halfOpenLease:                        halfOpenLease,
			keepConcurrencySlotRef:               &keepConcurrencySlot,
			pendingApiKeyFailuresRef:             &pendingAccountApiKeyFailures,
			retryAccountApiKeyRef:                &retryAccountApiKey,
			skipAccountRef:                       &skipAccount,
			resultRef:                            &accountScopedResult,
			reacquireConcurrencyRef:              &reacquireConcurrencyForNextKey,
			previousSelectedFingerprintRef:       &previousSelectedApiKeyFingerprint,
			keyModelForegroundWaitStartedAtMsRef: &keyModelForegroundWaitStartedAtMs,
			usageContext:                         usageContext,
			auditCapture:                         auditCapture,
			signal:                               signal,
		})
		if loopErr != nil {
			releaseTransientState()
			return dispatchResultContinue, nil, loopErr
		}
		switch kind {
		case attemptLoopSelected:
			releaseTransientState()
			return dispatchResultSelected, accountScopedResult, nil
		case attemptLoopRetryKey:
			continue rotationLoop
		}
		switch stop {
		case attemptStopAccount:
			break rotationLoop
		case attemptStopRotation:
			continue rotationLoop
		case attemptStopLocked:
			lockedStop = true
			break rotationLoop
		case attemptStopRequestAttemptLimit:
			attemptLimitStop = true
			break rotationLoop
		}
		// Node loops the do/while only on retryAccountApiKey.
		if !retryAccountApiKey {
			break rotationLoop
		}
	}

	releaseTransientState()
	*in.pendingApiKeyFailures = pendingAccountApiKeyFailures
	// 请求级真实上游 attempt 安全上限到达（C308-1）：整个请求的终态，先于
	// lockedStop 判定返回——不再尝试其他候选/段/整池，不写锁死门，由链面
	// 渲染固定 503 gateway_request_attempt_limit_exhausted 契约。
	if attemptLimitStop {
		return dispatchResultRequestAttemptLimit, nil, nil
	}
	// 最终锁死门（M3 复审）：Key 池不可用、Key 安全上限、准备期 skip 等
	// 候选内跳过出口（skipAccount）绕过尝试内的锁死门，锁死窗口内同样不得切换
	// 到其他候选。已经过尝试内锁死门判定的出口（attemptStopAccount，含显式策略
	// 失败）不重复判定：显式策略已由失败派发器把账户置为不可调度，锁行可能仍
	// 处于阻断态，不得在此反向钉住请求。未锁账户行为不变。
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
	// 因此轮换循环正常退出（break / 条件假）时 resultRef 必然未被写入，
	// 旧的 nil 检查分支不可达，已删。
	// M-2（BUG-0174）: a single-account terminal skip continues the cycle with
	// the next candidate (Node upstream-dispatch.ts:619 for-of). skipAccount
	// is true exactly when this account's rotation loop ended through one of
	// the per-account terminals; retryAccountApiKey is always false here (the
	// rotation loop continues itself on retry). Whole-cycle termination is
	// only ever returned as an error above.
	//
	// 终端路径归类（对照归档 upstream-dispatch.ts，单账户跳过 vs 整组终止）：
	// 单账户跳过（skipAccount，只结束本账户 Key 轮换 do/while，同周期继续
	// 其余候选）：
	//   - :894  无上游 URL（break）
	//   - :918  请求级 Key 尝试安全上限——已随 C308-1 退役（Go 侧多 Key 专用
	//     早退门删除；请求级预算由发送点 check-and-increment 唯一裁决，见
	//     dispatchResultRequestAttemptLimit）
	//   - :967  Key 池不可用（failedAccountIds + break）
	//   - :1087-1089 准备失败 skip_account（failedAccountIds + continue → 退出）
	//   - :1275-1276 attempt 去重拒绝（skipAccount + break）
	//   - :1543-1547 响应失败 skip（账户锁跨账户阻断或默认；skipAccount + break）
	//   - :1816-1823 传输失败 skip_account（skipAccount + break）
	//   - :1839-1840 其余传输失败终局（skipAccount + break）
	// 整组终止（Node throw → Go 以 error 返回 loopErr，FetchFirstAvailableUpstream
	// 直接向上传播）：
	//   - :620 请求中止 throwIfRequestAborted
	//   - :782-791 并发获取错误
	//   - :1050-1057 准备 rethrow：中止 / local protocol /
	//     非账户级 adapter / 非账户级 validation
	//   - :1099 墙钟预算断言错误
	//   - :1549-1551 GatewayRequestWallBudgetExhaustedError
	//   - :1653-1665 非账户级 local/validation/adapter
	//   - :1666-1703 first-byte deadline：wall_precommit → 墙钟耗尽；否则
	//     NormalRouteFirstByteCutoverError
	//   - :1704-1725 中止后记录 + rethrow
	//   - :1726-1758 未证实的传输失败 rethrow
	// 继续 Key 轮换（do/while 条件真，非跳过）：
	//   - :1092-1095 准备失败可换 Key（retryAccountApiKey=true）
	//   - :1228 / :1251 key-model busy/blocked/state_unavailable
	//   - :1521-1522 响应失败换 Key
	//   - :1836-1837 传输失败换 Key
	if lockedStop {
		// 锁死门终止：不进入同周期其余候选（设计 §3.4 第 3 条）。并发槽与
		// 半开租约已由上方 releaseTransientState 释放。
		return dispatchResultLocked, nil, nil
	}
	return dispatchResultContinue, nil, nil
}

// attemptLoopKind carries the loop outcome.
type attemptLoopKind int

const (
	attemptLoopExhausted attemptLoopKind = iota
	attemptLoopSelected
	attemptLoopRetryKey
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
			dispatchAttemptIdentity := gatewayrouting.GatewayDispatchAttemptIdentity{
				AccountRuntimeKey:     accountRuntimeKey,
				PhysicalCredentialKey: accountPhysicalCredentialKey(c.account),
				ProtocolModelKey:      protocolModelKey,
				KeyFingerprint:        derefStringPtr(c.account.SelectedAPIKeyFingerprint),
			}
			attemptTier := gatewayAccountDispatchPriorityTier(c.account, in.args.ModelPriority)
			if in.primaryDispatchTier != "" && attemptTier != in.primaryDispatchTier {
				if _, seen := in.observedEscapedTiers[attemptTier]; !seen {
					in.observedEscapedTiers[attemptTier] = struct{}{}
				}
			}
			attemptStartedAt := gatewayupstream.NowMs()

			// Normal-route first-byte deadline. Non-stream requests are
			// exempt: the upstream only answers after the full generation,
			// so a first-byte deadline would cut legitimate long outputs.
			var normalRouteFirstByteDeadline *gatewayrouting.NormalRouteAttemptFirstByteDeadline
			var firstByteDeadlineCoordinator *NormalRouteFirstByteAttemptCoordinator
			if !in.timeoutsDisabled &&
				gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) &&
				in.coordination.NormalRouteFirstByteConfig != nil &&
				IsEffectiveOpenAIStreamRequest(in.args.Req, headerAccountOf(c.account)) {
				deadline, err := gatewayrouting.ResolveNormalRouteAttemptFirstByteDeadline(gatewayrouting.NormalRouteAttemptFirstByteDeadlineInput{
					Config:                          *in.coordination.NormalRouteFirstByteConfig,
					GatewayRequestWallBudget:        in.coordination.GatewayRequestWallBudget,
					AttemptStartedAtMs:              attemptStartedAt,
					LaneFirstByteTimeoutMs:          in.timeoutProfile.FirstByteTimeoutMs,
					UncommittedAttemptMaxLifetimeMs: in.timeoutProfile.UncommittedAttemptMaxLifetimeMs,
				})
				if err != nil {
					return attemptLoopExhausted, attemptStopNone, err
				}
				normalRouteFirstByteDeadline = &deadline
				firstByteDeadlineCoordinator = NewNormalRouteFirstByteAttemptCoordinator()
			}
			firstByteDeadlineTriggered := &atomic.Bool{}
			var onFirstByteDeadline FirstByteDeadlineHandler
			if normalRouteFirstByteDeadline != nil {
				deadline := normalRouteFirstByteDeadline
				onFirstByteDeadline = func(deadlineInput FirstByteDeadlineDecisionInput) FirstByteDeadlineAction {
					firstByteDeadlineTriggered.Store(true)
					if in.coordination.OnNormalRouteFirstByteDeadline != nil {
						return in.coordination.OnNormalRouteFirstByteDeadline(deadlineInput, c.account, *deadline, firstByteDeadlineCoordinator)
					}
					return FirstByteDeadlineActionAbort
				}
			}

			// C2 尝试截止裁剪（调度慢失败直切与墙钟收尾修复设计 §4）：成本优先
			// 默认路径此前只受单尝试首字超时约束，晚启动尝试可越过墙钟预算；
			// 未装配速度优先截止时按墙钟预提交线（deadline − 最终响应保留）裁剪
			// 首字超时（limiting-factor 同型，参照 speed_first
			// ResolveNormalRouteAttemptFirstByteDeadline），到点走既有超时失败
			// 结算。Unbounded（压缩）与 image lane 豁免不变（lane 门同 speed_first）。
			attemptTimeoutProfile := in.timeoutProfile
			if normalRouteFirstByteDeadline == nil && !in.timeoutsDisabled &&
				gatewayrouting.NormalRouteFirstByteDeadlineAppliesToLane(gatewayprotoLane(in.requestLane)) &&
				!in.coordination.GatewayRequestWallBudget.Unbounded {
				wallPrecommitRemainingMs, wallErr := in.coordination.GatewayRequestWallBudget.PrecommitRemainingMs(gatewayrouting.PrecommitBudgetInput{
					NowMs:                  &attemptStartedAt,
					FinalResponseReserveMs: ptrInt64(gatewayrouting.DefaultGatewayFinalResponseReserveMs),
				})
				if wallErr != nil {
					return attemptLoopExhausted, attemptStopNone, wallErr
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
			var normalRouteTotalTimeDeadlineMs *int64
			var onTotalTimeDeadline gatewayupstream.TotalTimeDeadlineHandler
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
						if in.coordination.OnNormalRouteTotalTimeDeadline != nil {
							return in.coordination.OnNormalRouteTotalTimeDeadline(deadlineInput, c.account, thresholdMs)
						}
						// 决策面缺席（观测未接线）= 软观察继续，不中止请求。
						return FirstByteDeadlineActionContinue
					}
				}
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
					// endpoint family / key fingerprint / dispatch revision
					// stays disabled instead of admitting the zero capability.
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
						RecoveryTarget: gatewayKeyModelRecoveryTarget(route, usageContext),
					})
					if prepErr != nil {
						// upstream-dispatch.ts:1240-1242: release the slot and let
						// the rotation loop re-acquire it for the next key.
						c.concurrencySlot.Release()
						// P0-1（PLAN-20260918T142845703Z）: 生产 Release 非幂等
						//（cmd/juhe-ai-gateway/chain_dispatch.go:256 直接归还计数），
						// 显式释放后立即中和为 no-op：reacquire 失败出口
						//（acquireErr 分支）此刻仍持有旧槽引用，其
						// releaseTransientState 不得二次释放旧槽。
						c.concurrencySlot.Release = func() {}
						*c.reacquireConcurrencyRef = true
						*in.lastAttempt = keyModelUnavailableAttempt(c.account, "state_unavailable")
						*c.retryAccountApiKeyRef = true
						return attemptLoopRetryKey, attemptStopNone, nil
					}
					preparation = prepared
				}
				if preparation.Status == gatewayaccounteffects.AttemptPreparationBusy ||
					preparation.Status == gatewayaccounteffects.AttemptPreparationBlocked {
					if c.account.SelectedAPIKeyFingerprint != nil {
						// upstream-dispatch.ts:1168-1175: admission rejection
						// committed no upstream request, so it must not consume
						// the same-account key attempt budget.
						if *c.accountApiKeyAttemptCount > 0 {
							*c.accountApiKeyAttemptCount--
						}
						if preparation.Status == gatewayaccounteffects.AttemptPreparationBlocked {
							// The physical key is unavailable for this attempt;
							// mark it tried before rotating (upstream-dispatch.ts:1180-1181).
							c.excludedApiKeyFingerprints[*c.account.SelectedAPIKeyFingerprint] = struct{}{}
						} else {
							// M-3（BUG-0174）busy 等待窗（upstream-dispatch.ts:1183-1194）:
							// busy 是容量而非健康。在本账户 1200ms 前台窗内且 wall
							// budget 充足时保留该 Key（下一轮可再选它），超窗剔除。
							nowMs := gatewayupstream.NowMs()
							if *c.keyModelForegroundWaitStartedAtMsRef == 0 {
								*c.keyModelForegroundWaitStartedAtMsRef = nowMs
							}
							waitRemainingMs := e.Config.KeyModelForegroundQueueWaitMs -
								(nowMs - *c.keyModelForegroundWaitStartedAtMsRef)
							requestRemainingMs := in.coordination.GatewayRequestWallBudget.RemainingMs(nowMs) -
								gatewayrouting.DefaultGatewayFinalResponseReserveMs
							if waitRemainingMs > 0 && requestRemainingMs > 0 {
								delete(c.excludedApiKeyFingerprints, *c.account.SelectedAPIKeyFingerprint)
							} else {
								c.excludedApiKeyFingerprints[*c.account.SelectedAPIKeyFingerprint] = struct{}{}
							}
						}
						// upstream-dispatch.ts:1196: busy/blocked also advances
						// the continue-after cursor so the next selection starts
						// after this key.
						*c.previousSelectedFingerprintRef = *c.account.SelectedAPIKeyFingerprint
					}
					// upstream-dispatch.ts:1198-1199: release the slot and let
					// the rotation loop re-acquire it for the next key attempt.
					c.concurrencySlot.Release()
					// P0-1（PLAN-20260918T142845703Z）: 同上 prepErr 分支——
					// 显式释放后中和，防止 reacquire 失败出口二次释放旧槽。
					c.concurrencySlot.Release = func() {}
					*c.reacquireConcurrencyRef = true
					*in.lastAttempt = keyModelUnavailableAttempt(c.account, string(preparation.Status))
					auditCapture.AddGatewayMetadata("key_model_foreground_dispatch_skip", map[string]any{
						"accountId":      c.account.ID,
						"keyFingerprint": derefStringPtr(c.account.SelectedAPIKeyFingerprint),
						"capabilityHash": preparation.CapabilityHash,
						"outcome":        string(preparation.Status),
						"wakeSequence":   preparation.WakeSequence,
					})
					*c.retryAccountApiKeyRef = true
					if preparation.Status == gatewayaccounteffects.AttemptPreparationBusy {
						// M-3（BUG-0174）等待时长对齐 upstream-dispatch.ts:1219-1226:
						// min(poll, 窗口余量, wall 余量-最终响应预留)，非恒 poll。
						elapsedMs := int64(0)
						if startedAtMs := *c.keyModelForegroundWaitStartedAtMsRef; startedAtMs != 0 {
							elapsedMs = gatewayupstream.NowMs() - startedAtMs
						}
						waitMs := minInt64(
							e.Config.KeyModelForegroundQueuePollMs,
							minInt64(
								maxInt64(0, e.Config.KeyModelForegroundQueueWaitMs-elapsedMs),
								maxInt64(0, in.coordination.GatewayRequestWallBudget.RemainingMs(gatewayupstream.NowMs())-gatewayrouting.DefaultGatewayFinalResponseReserveMs),
							),
						)
						if waitMs > 0 {
							if err := waitForDelayMs(signal, waitMs); err != nil {
								return attemptLoopExhausted, attemptStopNone, &UpstreamRequestAbortedError{Message: "请求已取消"}
							}
						}
					}
					return attemptLoopRetryKey, attemptStopNone, nil
				}
				if preparation.Status == gatewayaccounteffects.AttemptPreparationAdmitted {
					keyModelAttempt = preparation.Attempt
					// BUG-0379：同步登记到函数级持有引用，未交接出口由 defer 兜底结算。
					pendingKeyModelAttempt = preparation.Attempt
				}
				// upstream-dispatch.ts:1231: a non-busy admission closes the
				// account's foreground wait window.
				*c.keyModelForegroundWaitStartedAtMsRef = 0
				if keyModelAttempt != nil && in.accountCircuitAttempt != nil {
					_, _ = in.accountCircuitAttempt.ReportUnknown(ctx)
					in.accountCircuitAttempt = nil
				}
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
				AllowKeyRotation:               *c.accountApiKeyAttemptCount > 1,
				SemanticRetryID:                in.semanticRetryID,
				SameAccountRetryID:             *in.activeSameAccountRetryID,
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
					"keyFingerprint":        derefStringPtr(c.account.SelectedAPIKeyFingerprint),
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

			// T161：TryAcquire 已为当前并发槽的首次出站计 1 次 RPM；同一槽内
			// 后续真实上游尝试（同账户重试、Key 轮换、OAuth 刷新、多 URL 轮询）
			// 在出站前逐次消费。消费失败时释放并发槽并按本地容量失败跳候选。
			if c.rpmAttemptCovered != nil && *c.rpmAttemptCovered {
				*c.rpmAttemptCovered = false
			} else if rpmLimit := c.concurrencySlot.RPMLimit; rpmLimit > 0 || c.account.RPMLimit > 0 {
				if rpmLimit <= 0 {
					rpmLimit = c.account.RPMLimit
				}
				allowed, current, resetAtMs, consumeErr := e.consumeAccountRPM(ctx, c.concurrencyAccountID, rpmLimit)
				if consumeErr != nil {
					if keyModelAttempt != nil {
						_ = keyModelAttempt.ReportUnknown(ctx)
					}
					return attemptLoopExhausted, attemptStopNone, consumeErr
				}
				if !allowed {
					if keyModelAttempt != nil {
						_ = keyModelAttempt.ReportUnknown(ctx)
					}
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
					return attemptLoopExhausted, attemptStopAccount, nil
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
				return requestAttemptBudgetExhausted(c.account)
			}

			*in.auditAttemptIndex++
			auditAttemptID := auditCapture.StartAttempt(StartAttemptInput{
				Account:                   c.account,
				AttemptIndex:              *in.auditAttemptIndex,
				UpstreamURL:               upstreamURL,
				Method:                    in.args.Req.MethodUpper(),
				Headers:                   headerToStringMap(c.headers),
				Body:                      c.body,
				RequestForModelAccounting: in.args.Req,
			})

			hotQualityAttempt := &hotQualityAttemptHandle{factory: e.HotQualityAttemptFactory, input: HotQualityLifecycleInput{
				AttemptID:       "hotq:" + usageContext.TraceID + ":" + int64ToString(int64(attemptIndex)) + ":" + int64ToString(int64(*in.auditAttemptIndex)) + ":" + uuid4String(),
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

			if in.coordination.OnUpstreamAttemptStarted != nil {
				in.coordination.OnUpstreamAttemptStarted(c.account, upstreamURL)
			}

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
			// T303②：本尝试已通过 RPM 判定并到达真实出站点，槽位预记的 RPM
			// 视为已消费；此后释放走原 Release，不再退还。去重拒绝、注册错误、
			// 锁行读失败等未出站出口都在本标记之前返回；ConsumeRPM 拒绝只会在
			// 本槽已有首次真实出站后到达，届时预记早已消费，不存在可退项。
			if c.concurrencySlot.MarkFirstDispatch != nil {
				c.concurrencySlot.MarkFirstDispatch()
			}
			// BUG-0379：许可自此交接给出站执行与响应/错误处理链（markFirstOutput
			// 的 MarkPrecommit 与失败/错误臂结算），兜底不再持有；此后许可随
			// handleUpstreamAttemptResponse / handleUpstreamAttemptError 的既有
			// 结算点或结果转出结算。
			pendingKeyModelAttempt = nil
			response, attemptErr := e.PerformUpstreamRequestAttempt(ctx, AttemptInput{
				Req:                        in.args.Req,
				Account:                    c.account,
				UpstreamURL:                upstreamURL,
				AttemptIndex:               attemptIndex,
				AuditAttemptIndex:          *in.auditAttemptIndex,
				Headers:                    c.headers,
				Body:                       c.body,
				TimeoutProfile:             attemptTimeoutProfile,
				AttemptStartedAt:           attemptStartedAt,
				FirstByteDeadlineMs:        deadlineMsPtr(normalRouteFirstByteDeadline),
				OnFirstByteDeadline:        onFirstByteDeadline,
				TotalTimeDeadlineMs:        normalRouteTotalTimeDeadlineMs,
				OnTotalTimeDeadline:        onTotalTimeDeadline,
				Signal:                     attemptSignal,
				RequestClientCompatibility: in.args.RequestClientCompatibility,
				UpstreamResponseModelSlot:  upstreamResponseModelSlot,
			})

			if attemptErr == nil {
				kind, stop, err := e.handleUpstreamAttemptResponse(ctx, upstreamAttemptResponseContext{
					// Pointer: the compatibility-recovery branch rewrites
					// loop.body for the semantic retry attempt (Node
					// `body = failedResponseResult.recovery.body; continue`).
					loop:                          &c,
					account:                       c.account,
					response:                      response,
					upstreamURL:                   upstreamURL,
					attemptIndex:                  &attemptIndex,
					attemptStartedAt:              attemptStartedAt,
					auditAttemptID:                auditAttemptID,
					hotQualityAttempt:             hotQualityAttempt,
					keyModelAttempt:               keyModelAttempt,
					normalRouteFirstByteDeadline:  normalRouteFirstByteDeadline,
					firstByteDeadlineCoordinator:  firstByteDeadlineCoordinator,
					firstByteDeadlineTriggeredRef: firstByteDeadlineTriggered,
					onFirstByteDeadline:           onFirstByteDeadline,
					markFirstOutput:               markFirstOutput,
					dispatchAttemptIdentity:       dispatchAttemptIdentity,
					upstreamResponseModelSlot:     upstreamResponseModelSlot,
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
				case responseStopRetryKey:
					return attemptLoopRetryKey, attemptStopNone, nil
				case responseStopSkipAccount:
					return attemptLoopExhausted, attemptStopAccount, nil
				case responseStopAccountLocked:
					return attemptLoopExhausted, attemptStopLocked, nil
				}
				attemptIndex++
				continue
			}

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
				loop:                          c,
				account:                       c.account,
				attemptFailure:                attemptErr,
				upstreamURL:                   upstreamURL,
				attemptIndex:                  attemptIndex,
				attemptStartedAt:              attemptStartedAt,
				auditAttemptID:                auditAttemptID,
				hotQualityAttempt:             hotQualityAttempt,
				keyModelAttempt:               keyModelAttempt,
				normalRouteFirstByteDeadline:  normalRouteFirstByteDeadline,
				firstByteDeadlineCoordinator:  firstByteDeadlineCoordinator,
				firstByteDeadlineTriggeredRef: firstByteDeadlineTriggered,
				onFirstByteDeadline:           onFirstByteDeadline,
				dispatchAttemptIdentity:       dispatchAttemptIdentity,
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
			case errorStopRetryKey:
				return attemptLoopRetryKey, attemptStopNone, nil
			case errorStopURLBreak:
				break
			}
		}
	}
	return attemptLoopExhausted, attemptStopNone, nil
}

// upstreamAttemptLoopContext carries the loop state.
type upstreamAttemptLoopContext struct {
	in                         *dispatchSingleAccountInput
	account                    AccountCandidate
	concurrencyAccountID       string
	rpmAttemptCovered          *bool
	headers                    http.Header
	body                       []byte
	upstreamUrls               []string
	effectiveServiceTier       string
	effectiveReasoningEffort   string
	excludedApiKeyFingerprints map[string]struct{}
	accountApiKeyAttemptCount  *int
	concurrencySlot            *ConcurrencySlot
	halfOpenLease              HalfOpenLease
	keepConcurrencySlotRef     *bool
	pendingApiKeyFailuresRef   *[]PendingAccountApiKeyFailure
	retryAccountApiKeyRef      *bool
	skipAccountRef             *bool
	resultRef                  **UpstreamDispatchResult
	// reacquireConcurrencyRef mirrors reacquireConcurrencyForNextKey
	// (upstream-dispatch.ts:849): set when the key-model admission path
	// released the slot so the outer rotation loop re-acquires it before the
	// next key attempt.
	reacquireConcurrencyRef *bool
	// previousSelectedFingerprintRef mirrors previousSelectedApiKeyFingerprint
	// (upstream-dispatch.ts:848); the key-model busy/blocked branch advances
	// the continue-after cursor too (upstream-dispatch.ts:1196).
	previousSelectedFingerprintRef *string
	// keyModelForegroundWaitStartedAtMsRef mirrors
	// keyModelForegroundWaitStartedAtMs (upstream-dispatch.ts:850); 0 = unset.
	keyModelForegroundWaitStartedAtMsRef *int64
	usageContext                         *gatewaypreauth.GatewayFailureUsageContext
	auditCapture                         AuditCapture
	signal                               context.Context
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
	responseStopRetryKey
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
	loop                          *upstreamAttemptLoopContext
	account                       AccountCandidate
	response                      *GatewayUpstreamResponse
	upstreamURL                   string
	attemptIndex                  *int
	attemptStartedAt              int64
	auditAttemptID                string
	hotQualityAttempt             *hotQualityAttemptHandle
	keyModelAttempt               *gatewayaccounteffects.GatewayKeyModelAttempt
	normalRouteFirstByteDeadline  *gatewayrouting.NormalRouteAttemptFirstByteDeadline
	firstByteDeadlineCoordinator  *NormalRouteFirstByteAttemptCoordinator
	firstByteDeadlineTriggeredRef *atomic.Bool
	onFirstByteDeadline           FirstByteDeadlineHandler
	markFirstOutput               func()
	dispatchAttemptIdentity       gatewayrouting.GatewayDispatchAttemptIdentity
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
	errorStopRetryKey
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
	loop                          upstreamAttemptLoopContext
	account                       AccountCandidate
	attemptFailure                error
	upstreamURL                   string
	attemptIndex                  int
	attemptStartedAt              int64
	auditAttemptID                string
	hotQualityAttempt             *hotQualityAttemptHandle
	keyModelAttempt               *gatewayaccounteffects.GatewayKeyModelAttempt
	normalRouteFirstByteDeadline  *gatewayrouting.NormalRouteAttemptFirstByteDeadline
	firstByteDeadlineCoordinator  *NormalRouteFirstByteAttemptCoordinator
	firstByteDeadlineTriggeredRef *atomic.Bool
	onFirstByteDeadline           FirstByteDeadlineHandler
	dispatchAttemptIdentity       gatewayrouting.GatewayDispatchAttemptIdentity
}
