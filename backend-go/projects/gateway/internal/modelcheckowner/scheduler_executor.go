package modelcheckowner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// ScheduledPayload is the immutable, credential-free scheduler input. The
// source that creates a task must persist all scope and policy references;
// the executor never reloads a mutable global policy by itself. OwnerID is a
// per-claim lease token (<instanceID>#claim-<random>), not a bare instance ID.
type ScheduledPayload struct {
	SystemAccountID         string `json:"systemAccountId"`
	ActorSystemAccountID    string `json:"actorSystemAccountId"`
	TargetType              string `json:"targetType"`
	TargetID                string `json:"targetId"`
	Model                   string `json:"model"`
	Profile                 string `json:"profile"`
	ProviderCode            string `json:"providerCode"`
	Threshold               int    `json:"threshold"`
	PenaltyAction           string `json:"penaltyAction"`
	ConfigRevision          string `json:"configRevision"`
	DispatchRevision        int64  `json:"dispatchRevision"`
	SourceConfigRevision    string `json:"sourceConfigRevision,omitempty"`
	SourceDispatchRevision  int64  `json:"sourceDispatchRevision,omitempty"`
	PolicyRevision          string `json:"policyRevision"`
	ProbeSetVersion         string `json:"probeSetVersion"`
	IdentityKey             string `json:"identityKey"`
	ScheduleID              string `json:"scheduleId"`
	OwnerID                 string `json:"ownerId,omitempty"`
	ScheduleRevision        int    `json:"scheduleRevision,omitempty"`
	IntervalMinutes         int    `json:"intervalMinutes,omitempty"`
	EnforcementID           string `json:"enforcementId,omitempty"`
	Generation              int    `json:"generation,omitempty"`
	RecoveryIntervalMinutes int    `json:"recoveryIntervalMinutes,omitempty"`
	// CustomQuestionIds 在 claim 时从 schedule（或恢复来源的 schedule/policy）
	// 行冻结进 payload，运行中题目被删/被驳回只影响后续运行；本份 payload
	// 的解析结果不受影响（不可变契约）。空 = 不执行题库家族。
	CustomQuestionIds []string `json:"customQuestionIds,omitempty"`
	// TimeoutPenaltyEnabled 是 claim 时从 schedule 行冻结的超时处罚开关：
	// 开启后检测环节超时按该环节失败计分/处罚；默认关闭（omitempty）维持
	// 现状。恢复 payload（quality_recovery）不携带本开关。
	TimeoutPenaltyEnabled bool `json:"timeoutPenaltyEnabled,omitempty"`
	// LeaseSeconds 是 claim 时冻结的本行业务租约秒数（统一租约口径，所有行
	// 同值；题库配置不再放大租约）。执行器按 lease/3 周期续租，每次续租使用
	// 初始租约长度推进 lease_until；属主围栏释放（SchedulerLeaseReleaser）
	// 取执行期记录的最大到期值作为上界。0 = 旧 payload 未冻结租约，回退
	// businessLeaseDefault。
	LeaseSeconds int64 `json:"leaseSeconds,omitempty"`
}

// SchedulerRunBuilder resolves a durable scheduled payload to a complete
// in-process Runtime request. It owns source/config/credential resolution and
// must fail closed when a referenced revision is unavailable.
type SchedulerRunBuilder func(context.Context, ScheduledPayload) (RunRequest, error)
type ScheduledCompletion func(context.Context, ScheduledPayload, RunResult) error

// RecoveryCompletion is the Business-owner generation/CAS boundary for a
// quality-isolated account. It is intentionally separate from Runtime.Run:
// a recovery probe is only complete after this callback clears or reschedules
// the matching enforcement lease.
type RecoveryCompletion func(context.Context, RecoveryPayload, bool) error

// FailedRunRecorder persists a queryable terminal failed run when a leased
// build fails before any probe executes (D6). *Store satisfies it with
// CreateFailedRun.
type FailedRunRecorder interface {
	CreateFailedRun(context.Context, RunRecord, string, string, time.Time) error
}

// buildFailureRunRecord freezes the payload's scope into a failed-run row.
// triggerKind keeps the leased kind (scheduled / quality_recovery) so run
// history stays attributable to the owning scheduler family.
func buildFailureRunRecord(runID string, kind SchedulerKind, payload ScheduledPayload, cause error, now time.Time) RunRecord {
	summary := map[string]any{"targetType": payload.TargetType, "targetId": payload.TargetID, "model": payload.Model, "profile": payload.Profile, "configRevision": payload.ConfigRevision, "sourceConfigRevision": payload.SourceConfigRevision, "policyRevision": payload.PolicyRevision, "probeSetVersion": payload.ProbeSetVersion}
	if payload.ScheduleID != "" {
		summary["scheduleId"] = payload.ScheduleID
	}
	policy := map[string]any{"revision": payload.PolicyRevision, "threshold": payload.Threshold, "action": payload.PenaltyAction, "recoveryIntervalMinutes": payload.RecoveryIntervalMinutes, "timeoutPenaltyEnabled": payload.TimeoutPenaltyEnabled}
	request, _ := json.Marshal(summary)
	policySnapshot, _ := json.Marshal(policy)
	accountID := ""
	if payload.TargetType == "account" {
		accountID = payload.TargetID
	}
	return RunRecord{ID: runID, SystemAccountID: payload.SystemAccountID, ActorSystemAccountID: payload.ActorSystemAccountID, ProviderCode: payload.ProviderCode, TargetType: payload.TargetType, TargetID: payload.TargetID, AccountID: accountID, Model: payload.Model, Profile: payload.Profile, TriggerKind: string(kind), ScheduleID: payload.ScheduleID, ProbeSetVersion: payload.ProbeSetVersion, RequestSummary: request, PolicySnapshot: policySnapshot, StartedAt: now}
}

// RecoveryPayload 的 OwnerID 是 claim 级属主 token（<实例 OwnerID>#claim-
// <随机段>），Complete 按它与 generation 围栏结算。
type RecoveryPayload struct {
	OwnerID, AccountID, EnforcementID, RunID string
	Generation, PolicyRevision               int
	RecoveryIntervalMinutes                  int
	CompletedAt                              time.Time
}

// SchedulerRunExecutor executes scheduled and recovery tasks in the Gateway
// process. It deliberately does not implement health_sync_retry, which has a
// separate formed/trusted retry executor.
type SchedulerRunner interface {
	Run(context.Context, RunRequest) (RunResult, error)
}

type SchedulerRunExecutor struct {
	Runtime   SchedulerRunner
	Build     SchedulerRunBuilder
	Recovery  RecoveryCompletion
	Scheduled ScheduledCompletion
	// FailedRuns optionally records a terminal failed run when Build fails
	// before any probe executes, so CompleteScheduled can point last_run_id at
	// a queryable detail (D6). nil keeps the legacy behavior (no run row).
	FailedRuns FailedRunRecorder
	// LeaseRelease 是可选的属主围栏释放端口（nil 保持旧行为）：本任务结算
	// 未落库——Scheduled/Recovery 完成回写返回错误（含 ctx 取消、stale、
	// DB 错误）或任务 panic（panic 臂在 scheduler.go 的批次围栏）——时尽力
	// 清掉本属主租约，避免锁窗拖到自然到期。释放失败只记日志不上抛。
	LeaseRelease SchedulerLeaseReleaser
	// LeaseRenew is the execution-time renewal port. When set, the executor
	// starts a lease/3 renewal loop before Build and stops+waits before every
	// terminal write. A lost lease cancels Runtime.Run with ErrLeaseLost; a
	// database renewal failure cancels it with LeaseRenewalError.
	LeaseRenew SchedulerLeaseRenewer
}

type schedulerLeaseRenewal struct {
	stop context.CancelFunc
	done chan struct{}
	once sync.Once
}

func startSchedulerLeaseRenewal(ctx context.Context, cancelCause context.CancelCauseFunc, renewer SchedulerLeaseRenewer, task ScheduleTask, lease time.Duration) *schedulerLeaseRenewal {
	if renewer == nil || lease <= 0 {
		return &schedulerLeaseRenewal{}
	}
	renewCtx, stop := context.WithCancel(ctx)
	renewal := &schedulerLeaseRenewal{stop: stop, done: make(chan struct{})}
	go func() {
		defer close(renewal.done)
		defer safego.Recover("modelcheckowner.scheduler.lease-renew")
		interval := lease / 3
		if interval <= 0 {
			interval = lease
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				callTimeout := lease / 6
				if callTimeout > 5*time.Second {
					callTimeout = 5 * time.Second
				}
				if callTimeout <= 0 || callTimeout >= interval {
					callTimeout = interval / 2
				}
				if callTimeout <= 0 {
					callTimeout = time.Millisecond
				}
				callCtx, callCancel := context.WithTimeout(renewCtx, callTimeout)
				_, err := renewer.RenewLease(callCtx, task, lease, time.Now().UTC())
				callCancel()
				if err == nil {
					continue
				}
				if errors.Is(err, ErrLeaseLost) {
					cancelCause(ErrLeaseLost)
				} else {
					cancelCause(&LeaseRenewalError{Err: err})
				}
				return
			}
		}
	}()
	return renewal
}

func (r *schedulerLeaseRenewal) stopAndWait() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		if r.stop != nil {
			r.stop()
		}
		if r.done != nil {
			<-r.done
		}
	})
}

func (e *SchedulerRunExecutor) Execute(ctx context.Context, task ScheduleTask) error {
	if e == nil || e.Runtime == nil || e.Build == nil {
		return errors.New("J3b scheduler run executor is not initialized")
	}
	if task.Kind != SchedulerScheduled && task.Kind != SchedulerQualityRecovery {
		return fmt.Errorf("J3b scheduler run executor received %s", task.Kind)
	}
	if task.Kind == SchedulerQualityRecovery && e.Recovery == nil {
		return errors.New("J3b quality recovery completion owner is not configured")
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return fmt.Errorf("decode J3b scheduler payload: %w", err)
	}
	if strings.TrimSpace(payload.SystemAccountID) == "" || strings.TrimSpace(payload.ActorSystemAccountID) == "" || strings.TrimSpace(payload.TargetType) == "" || strings.TrimSpace(payload.TargetID) == "" || strings.TrimSpace(payload.Model) == "" || strings.TrimSpace(payload.Profile) == "" || strings.TrimSpace(payload.ProviderCode) == "" || strings.TrimSpace(payload.ConfigRevision) == "" || payload.DispatchRevision < 1 || strings.TrimSpace(payload.SourceConfigRevision) == "" || payload.SourceDispatchRevision < 1 || strings.TrimSpace(payload.PolicyRevision) == "" || strings.TrimSpace(payload.ProbeSetVersion) == "" || strings.TrimSpace(payload.IdentityKey) == "" || (payload.PenaltyAction != "disable" && payload.PenaltyAction != "fallback" && payload.PenaltyAction != "quality_isolate") || payload.Threshold < 40 || payload.Threshold > 100 {
		return errors.New("J3b scheduler payload scope or policy snapshot is incomplete")
	}
	if task.Kind == SchedulerScheduled && (e.Scheduled == nil || strings.TrimSpace(payload.OwnerID) == "" || payload.ScheduleRevision < 1 || payload.IntervalMinutes < 1) {
		return errors.New("J3b scheduled task completion metadata is incomplete")
	}
	// 执行开始时刻是属主围栏释放的到期上界锚点：领取先于执行，故
	// 执行开始+冻结租约必然不早于行上真实 lease_until。
	executeStartedAt := time.Now().UTC()
	lease := time.Duration(payload.LeaseSeconds) * time.Second
	if lease <= 0 {
		lease = businessLeaseDefault
	}
	runCtx, cancelRun := context.WithCancelCause(ctx)
	defer cancelRun(nil)
	renewal := startSchedulerLeaseRenewal(runCtx, cancelRun, e.LeaseRenew, task, lease)
	// Panic unwinding must stop the renewal loop before the scheduler's panic
	// fence releases the lease; otherwise a still-running renewal can extend
	// the row after release and keep it unclaimable. stopAndWait is idempotent
	// with the explicit calls before each terminal write.
	defer renewal.stopAndWait()
	request, err := e.Build(runCtx, payload)
	if err != nil {
		renewal.stopAndWait()
		// D6：Build 失败先落一条可查的 failed run 记录，再走计划/恢复回写，
		// 让 last_run_id 指向失败详情而不是 NULL。恢复类保持既有语义：
		// 记录 run 后返回错误，恢复租约自然到期后重试。
		failedRunID := ""
		if e.FailedRuns != nil {
			failureAt := time.Now().UTC()
			record := buildFailureRunRecord(newID("run"), task.Kind, payload, err, failureAt)
			if createErr := e.FailedRuns.CreateFailedRun(ctx, record, "model_check_build_failed", err.Error(), failureAt); createErr != nil {
				if e.LeaseRenew != nil {
					e.LeaseRenew.ForgetLease(task)
				}
				return errors.Join(fmt.Errorf("build J3b scheduled request: %w", err), fmt.Errorf("record J3b build-failure run: %w", createErr))
			}
			failedRunID = record.ID
		}
		if task.Kind == SchedulerScheduled {
			completion := RunResult{Status: string(RunFailed)}
			if failedRunID != "" {
				completion.RunID = failedRunID
			}
			if completeErr := e.Scheduled(ctx, payload, completion); completeErr != nil {
				releaseLeaseBestEffort(e.LeaseRelease, task, executeStartedAt)
				if e.LeaseRenew != nil {
					e.LeaseRenew.ForgetLease(task)
				}
				return errors.Join(fmt.Errorf("build J3b scheduled request: %w", err), fmt.Errorf("complete J3b scheduled task: %w", completeErr))
			}
		}
		if e.LeaseRenew != nil {
			e.LeaseRenew.ForgetLease(task)
		}
		return fmt.Errorf("build J3b scheduled request: %w", err)
	}
	request.TriggerKind = string(task.Kind)
	request.ScheduleID = payload.ScheduleID
	request.SystemAccountID = payload.SystemAccountID
	request.ActorSystemAccountID = payload.ActorSystemAccountID
	request.TargetType = payload.TargetType
	request.TargetID = payload.TargetID
	request.Model = payload.Model
	request.Profile = payload.Profile
	request.ProviderCode = payload.ProviderCode
	request.Threshold = payload.Threshold
	request.PenaltyAction = payload.PenaltyAction
	request.RecoveryIntervalMinutes = payload.RecoveryIntervalMinutes
	request.ConfigRevision = payload.ConfigRevision
	request.DispatchRevision = payload.DispatchRevision
	request.SourceConfigRevision = payload.SourceConfigRevision
	request.SourceDispatchRevision = payload.SourceDispatchRevision
	request.PolicyRevision = payload.PolicyRevision
	request.ProbeSetVersion = payload.ProbeSetVersion
	request.IdentityKey = payload.IdentityKey
	// 题库配置随 payload 冻结传递（scheduled 与 quality_recovery 同源同语义）。
	request.CustomQuestionIds = payload.CustomQuestionIds
	// 超时处罚开关只由 scheduled payload 携带；恢复 payload 不携带（零值
	// false），与"恢复运行不改写处罚语义"的既有契约一致。
	request.TimeoutPenaltyEnabled = payload.TimeoutPenaltyEnabled
	// Runtime.Run has no whole-run deadline: the shared model-check phase
	// budgets own its lifetime, while the renewal loop keeps the Business lease
	// alive. Terminal writes below use the original scheduler ctx so a canceled
	// run context cannot block the completion/failure fence.
	result, runErr := e.Runtime.Run(runCtx, request)
	renewal.stopAndWait()
	if task.Kind == SchedulerScheduled {
		completion := result
		if runErr != nil {
			completion.Status = string(RunFailed)
		} else if completion.Status == "" {
			completion.Status = string(RunFailed)
		}
		if completeErr := e.Scheduled(ctx, payload, completion); completeErr != nil {
			releaseLeaseBestEffort(e.LeaseRelease, task, executeStartedAt)
			if e.LeaseRenew != nil {
				e.LeaseRenew.ForgetLease(task)
			}
			return fmt.Errorf("complete J3b scheduled task: %w", completeErr)
		}
		if e.LeaseRenew != nil {
			e.LeaseRenew.ForgetLease(task)
		}
		// The durable schedule completion records failed probe results and
		// advances the next due time. Do not stop the owner cycle merely because
		// an upstream probe failed; only the completion write is fatal.
		return nil
	}
	if task.Kind == SchedulerQualityRecovery {
		if e.LeaseRenew != nil {
			defer e.LeaseRenew.ForgetLease(task)
		}
		var generation, policyRevision, interval int
		if _, err := fmt.Sscanf(payload.PolicyRevision, "%d", &policyRevision); err != nil || policyRevision < 0 {
			return errors.New("J3b quality recovery policy revision is invalid")
		}
		// Recovery metadata is carried in the scheduler payload under the
		// existing immutable fields; generation/owner are required extensions.
		if strings.TrimSpace(payload.OwnerID) == "" || strings.TrimSpace(payload.EnforcementID) == "" || payload.Generation < 1 || payload.RecoveryIntervalMinutes < 10 {
			return errors.New("J3b quality recovery lease metadata is incomplete")
		}
		generation, interval = payload.Generation, payload.RecoveryIntervalMinutes
		// A successful HTTP/probe execution is not sufficient to clear a
		// quality-isolated account. Recovery must observe the same durable
		// evidence/trust gates used by health projection; missing metadata is
		// fail-closed so an older/partial runtime cannot accidentally recover.
		passed := runErr == nil && result.Status == string(RunCompleted) && runResultRecoveryEligible(result, payload.Threshold, payload.Profile)
		if recoveryErr := e.Recovery(ctx, RecoveryPayload{OwnerID: payload.OwnerID, AccountID: payload.TargetID, EnforcementID: payload.EnforcementID, RunID: result.RunID, Generation: generation, PolicyRevision: policyRevision, RecoveryIntervalMinutes: interval, CompletedAt: time.Now().UTC()}, passed); recoveryErr != nil {
			// run 未产生有效运行结果（RunID 为空）：构建/领取前的失败路径直接
			// 以空 RunResult+error 返回，ClaimInput 失败等路径 run 行已建并标
			// 失败但结果仍为空——恢复结算已尝试但被 Complete 的入参校验拒绝
			// （RunID 必填），该失败未消费租约行。此时不触发属主围栏释放：
			// 提前释放会让下一节拍立即重领同一行，形成每秒重试循环；等待租约
			// 自然到期重试（重试间隔=本行租约）。有 RunID 的结算失败（CAS
			// 拒绝、ctx 取消、DB 错误）仍按属主围栏尽力释放。
			if result.RunID != "" {
				releaseLeaseBestEffort(e.LeaseRelease, task, executeStartedAt)
			}
			return recoveryErr
		}
		return nil
	}
	if runErr != nil {
		return runErr
	}
	return nil
}

func runResultEvidenceFormed(result RunResult) bool {
	data, ok := result.Data.(map[string]any)
	if !ok {
		return false
	}
	evidence, evidenceOK := data["evidenceFormed"].(bool)
	trust, trustOK := data["trustFormed"].(bool)
	return evidenceOK && trustOK && evidence && trust
}

// runResultRecoveryEligible mirrors the Node recovery boundary: only a
// completed result whose score meets the frozen threshold and whose level is
// not unavailable may clear quality isolation. A successful transport alone
// must never release an enforcement lease. quick 检测证据族少于 full，与发布
// 口径对齐：不要求 formed/trusted，但 suspicious 与 hardFailure 同样不可
// 放行；full/空 profile 维持 formed+trusted 的 6 族通用证据门槛。
func runResultRecoveryEligible(result RunResult, threshold int, profile string) bool {
	if threshold < 40 || threshold > 100 {
		return false
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		return false
	}
	score, scoreOK := data["score"].(int)
	level, levelOK := data["level"].(string)
	if !scoreOK || !levelOK {
		return false
	}
	hardFailure, _ := data["hardFailure"].(bool)
	if profile != "quick" && !runResultEvidenceFormed(result) {
		return false
	}
	if score < threshold || level == "unavailable" || hardFailure {
		return false
	}
	return profile != "quick" || level != "suspicious"
}

var _ SchedulerExecutor = (*SchedulerRunExecutor)(nil)

// SchedulerExecutorMux keeps the three scheduler kinds in one owner without
// allowing one kind to impersonate another kind's payload contract.
type SchedulerExecutorMux struct {
	Runs   *SchedulerRunExecutor
	Health *HealthSyncRetryExecutor
}

func (m *SchedulerExecutorMux) Execute(ctx context.Context, task ScheduleTask) error {
	if m == nil {
		return errors.New("J3b scheduler executor mux is not initialized")
	}
	switch task.Kind {
	case SchedulerScheduled, SchedulerQualityRecovery:
		if m.Runs == nil {
			return errors.New("J3b scheduled executor is not initialized")
		}
		return m.Runs.Execute(ctx, task)
	case SchedulerHealthRetry:
		if m.Health == nil {
			return errors.New("J3b health retry executor is not initialized")
		}
		return m.Health.Execute(ctx, task)
	default:
		return fmt.Errorf("unsupported J3b scheduler kind %q", task.Kind)
	}
}

var _ SchedulerExecutor = (*SchedulerExecutorMux)(nil)
