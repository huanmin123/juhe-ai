package keymodelrecovery

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

const recoveryBatchLimit int64 = 128

// Store is intentionally limited to key_model Redis mutations. In particular,
// it contains no account-health cursor or account-status operation.
type Store interface {
	ServerNow(context.Context) (time.Time, error)
	ListDue(context.Context, time.Time, int64) ([]State, error)
	Acquire(context.Context, State, string, bool, bool) (State, MutationStatus, error)
	Renew(context.Context, State, string) (bool, error)
	Commit(context.Context, State, State, string) (MutationStatus, error)
}

type InputLoader interface {
	LoadAccount(context.Context, string) ([]exactkeyprobe.Input, error)
}

type ProbeExecutor func(context.Context, State, exactkeyprobe.Input) Outcome

// Runner owns only model-recovery probe leases. It schedules independently of
// J1: probe results are committed to the key_model state and never projected
// into accounts.status.
type Runner struct {
	chat   *chatRecovery
	store  Store
	loader InputLoader
	probe  ProbeExecutor
	logger *slog.Logger

	// 手动模式在扫描时按来源去重并批量查询开关。
	// 查询失败跳过候选，确认禁用后按快照及租约保护清理历史屏蔽。
	backgroundProbeDisabledBatch func(context.Context, []string) (map[string]bool, error)
	cycleMu                      sync.Mutex
	dueAfter                     dueCursor
	// 下一轮最多重读 32 项，先核对未选中的恢复项，再核对已选但尚未确认领租的恢复项。
	waitingRecovery []string
	// 重核队列溢出时，只有从头到尾重新扫完一遍且未再溢出才允许借用保留槽。
	reserveRecovery bool
	overflowInPass  bool

	// scanDelay 计算扫描循环每轮等待时长，默认 schedulejitter.Delay（1s 扫描按
	// <1min 档位窗口 = ±interval/2 = ±0.5s 抖动，不扩窗）；抽成字段供单测注入
	// 桩，断言间隔来源每轮重新求值（客户端版本自动跟版设计 §9 抖动缺口修复）。
	scanDelay func(time.Duration) time.Duration

	mu                sync.Mutex
	running           map[string]Running
	lastClosedCleanup time.Time

	// settledApplied / settledUnknown 是 probe 结算累计计数（runCandidate 在
	// Commit Applied / outcome Unknown 时递增），RunCycle 汇总时读取并清零。
	// probe 结算异步滞后于轮次，计数反映自上轮汇总以来的完成量。
	settledApplied atomic.Int64
	settledUnknown atomic.Int64

	// inputLoadWarnMu/inputLoadWarnedAt 支撑 LoadAccount 失败告警按账户 30s
	// 节流（镜像 gatewayruntimecache 节流模式）：扫描周期 1s + Unknown 退避
	// 10s + 每轮候选上限 128，业务库故障 + 候选堆积时不节流理论上可达约
	// 13 条/s（日志治理终审建议）。
	inputLoadWarnMu   sync.Mutex
	inputLoadWarnedAt map[string]time.Time

	// dialGuard 是恢复探针出站的 SSRF 守卫（与 gateway/accounthealth 同源的
	// 部署级 URLSecurityConfig）；dialGuardErr 记录环境配置构建失败，Run 与
	// RunCycle 启动即返回，绝不以未加固探针继续恢复。
	dialGuard    *upstreamhttp.DialGuard
	dialGuardErr error
}

func NewRunner(store Store, loader InputLoader, logger *slog.Logger) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	if setter, ok := store.(interface{ SetLogger(*slog.Logger) }); ok {
		setter.SetLogger(logger)
	}
	runner := &Runner{store: store, loader: loader, logger: logger, probe: defaultProbe, scanDelay: schedulejitter.Delay, running: map[string]Running{}, inputLoadWarnedAt: map[string]time.Time{}}
	// 恢复探针出站守卫：keymodelrecovery 没有独立的配置加载入口（组合根直接
	// NewRunner），故在此按进程环境构建一次，与 J1 accounthealth 共用
	// URLSecurityConfigFromEnv 语义（默认放行私网/本机；显式 false/0 恢复限制）。
	runner.dialGuard, runner.dialGuardErr = probeDialGuardFromEnv()
	if runner.dialGuard != nil {
		guard := runner.dialGuard
		runner.probe = func(ctx context.Context, state State, input exactkeyprobe.Input) Outcome {
			return probeWithDialGuard(ctx, state, input, guard)
		}
	}
	return runner
}

// BackgroundProbeSQLBatchSwitch 在单次查询中读取本窗口内不同来源的开关。
func BackgroundProbeSQLBatchSwitch(db *sql.DB) func(context.Context, []string) (map[string]bool, error) {
	return func(ctx context.Context, ids []string) (map[string]bool, error) {
		result := make(map[string]bool, len(ids))
		if db == nil || len(ids) == 0 {
			return result, nil
		}
		args := make([]any, len(ids))
		placeholders := make([]string, len(ids))
		for i, id := range ids {
			args[i] = id
			placeholders[i] = fmt.Sprintf("$%d", i+1)
		}
		rows, err := db.QueryContext(ctx, `SELECT id, background_probe_enabled FROM juhe_business.accounts WHERE deleted_at IS NULL AND id IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var enabled sql.NullInt64
			if err := rows.Scan(&id, &enabled); err != nil {
				return nil, err
			}
			result[id] = enabled.Int64 == 0
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return result, nil
	}
}

func (r *Runner) SetBackgroundProbeDisabledBatch(fn func(context.Context, []string) (map[string]bool, error)) {
	r.backgroundProbeDisabledBatch = fn
}

func (r *Runner) Run(ctx context.Context) error {
	if r == nil || r.store == nil || r.loader == nil {
		return fmt.Errorf("model-recovery runner 未初始化")
	}
	if r.dialGuardErr != nil {
		return fmt.Errorf("加载 model-recovery 探针 URL 安全配置失败: %w", r.dialGuardErr)
	}
	// 每轮重随机扫描间隔（对齐 accountbalance.Service.Run 范式）：裸 ticker 的
	// 相位锁定在进程起跑时刻，重启后多实例同相位扫描、due 候选同相位打上游；
	// Timer 每轮 Reset 抖动后的延迟可逐轮解耦相位。等待仍从上一轮到期时刻起算
	// （Ticker 语义），慢轮次不会往后累积漂移，只表现为立即进入下一轮。
	timer := time.NewTimer(r.scanDelay(ScanInterval))
	defer timer.Stop()
	for {
		if err := r.RunCycle(ctx); err != nil && ctx.Err() == nil {
			r.logger.Warn("model-recovery scan failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			timer.Reset(r.scanDelay(ScanInterval))
		}
	}
}

// RunCycle exists for deterministic tests and is bounded: it creates at most
// 32 local workers, while Redis acquire enforces the shared global/source caps.
func (r *Runner) RunCycle(ctx context.Context) error {
	if r.dialGuardErr != nil {
		return fmt.Errorf("加载 model-recovery 探针 URL 安全配置失败: %w", r.dialGuardErr)
	}
	r.cycleMu.Lock()
	defer r.cycleMu.Unlock()
	started := time.Now()
	now, err := r.store.ServerNow(ctx)
	if err != nil {
		return fmt.Errorf("读取 model-recovery Redis 时间: %w", err)
	}
	r.mu.Lock()
	cleanupDue := r.lastClosedCleanup.IsZero() || now.Sub(r.lastClosedCleanup) >= 5*time.Minute
	if cleanupDue {
		r.lastClosedCleanup = now
	}
	r.mu.Unlock()
	if cleanupDue {
		if cleaner, ok := r.store.(interface {
			CleanClosed(context.Context, int64) (int64, error)
		}); ok {
			if _, err := cleaner.CleanClosed(ctx, 1000); err != nil {
				return fmt.Errorf("清理 model-recovery CLOSED state: %w", err)
			}
		}
	}
	var due []State
	var rechecked []State
	scanLimit := recoveryBatchLimit
	if checker, ok := r.store.(interface {
		recheckRecovery(context.Context, []string, time.Time) ([]State, error)
	}); ok && len(r.waitingRecovery) > 0 {
		scanLimit -= int64(len(r.waitingRecovery))
		rechecked, err = checker.recheckRecovery(ctx, r.waitingRecovery, now)
		if err != nil {
			r.logger.Warn("model-recovery continuation recheck failed", "error", err)
			rechecked = nil
			r.overflowInPass = true
		}
	}
	if paged, ok := r.store.(interface {
		listDuePage(context.Context, time.Time, int64, dueCursor) ([]State, dueCursor, error)
	}); ok {
		after := r.dueAfter
		due, r.dueAfter, err = paged.listDuePage(ctx, now, scanLimit, after)
		if err == nil && after.hash != "" && r.dueAfter == after && len(due) == 0 {
			// 上一页恰好读满，但游标之后已无到期项，直接回到队首。
			r.finishRecoveryPass()
			due, r.dueAfter, err = paged.listDuePage(ctx, now, scanLimit, dueCursor{})
		}
		if err != nil {
			r.overflowInPass = true
			return fmt.Errorf("读取 model-recovery due state: %w", err)
		}
	} else {
		due, err = r.store.ListDue(ctx, now, recoveryBatchLimit)
		if err != nil {
			return fmt.Errorf("读取 model-recovery due state: %w", err)
		}
	}
	// 同一候选可能同时出现在重核队列和本页，只允许参与选择一次。
	if len(rechecked) > 0 {
		merged := make([]State, 0, len(rechecked)+len(due))
		seen := make(map[string]bool, len(rechecked)+len(due))
		for _, state := range append(rechecked, due...) {
			if !seen[state.CapabilityHash] {
				merged = append(merged, state)
				seen[state.CapabilityHash] = true
			}
		}
		due = merged
	}
	if r.backgroundProbeDisabledBatch != nil {
		sources := make([]string, 0, len(due))
		seen := make(map[string]bool)
		for _, state := range due {
			if !seen[state.CredentialSourceAccountID] {
				seen[state.CredentialSourceAccountID] = true
				sources = append(sources, state.CredentialSourceAccountID)
			}
		}
		disabled := make(map[string]bool, len(sources))
		failed := make(map[string]bool)
		values, switchErr := r.backgroundProbeDisabledBatch(ctx, sources)
		if switchErr != nil {
			r.logger.Warn("model-recovery background probe switch read failed", "error", switchErr)
			r.overflowInPass = true
			for _, source := range sources {
				failed[source] = true
			}
		} else {
			disabled = values
		}

		enabled := make([]State, 0, len(due))
		toClean := make([]State, 0)
		for _, state := range due {
			source := state.CredentialSourceAccountID
			if failed[source] {
				continue
			}
			if disabled[source] {
				toClean = append(toClean, state)
				continue
			}
			enabled = append(enabled, state)
		}
		if cleaner, ok := r.store.(interface {
			cleanDisabled(context.Context, []State) (int64, error)
		}); ok {
			if _, cleanErr := cleaner.cleanDisabled(ctx, toClean); cleanErr != nil {
				r.logger.Warn("model-recovery disabled state cleanup failed", "error", cleanErr)
			}
		}
		due = enabled
	}
	reserveAll := r.reserveRecovery || r.overflowInPass
	continuationWaiting := reserveAll
	continuationSources := map[string]bool{}
	for _, item := range due {
		if item.Phase == Recovering {
			continuationWaiting = true
			continuationSources[item.CredentialSourceAccountID] = true
		}
	}
	r.mu.Lock()
	selected := selectDueWithReserve(asDue(due), runningSlice(r.running), now, reserveAll)
	// 下一轮核对仍在等待的恢复项，避免把本地选中当作共享租约已领取。
	r.waitingRecovery = r.waitingRecovery[:0]
	if _, ok := r.store.(interface {
		recheckRecovery(context.Context, []string, time.Time) ([]State, error)
	}); ok {
		r.rememberWaitingRecovery(due, selected, now)
	}
	if r.dueAfter.hash == "" {
		r.finishRecoveryPass()
	}
	for _, candidate := range selected {
		leaseID := newLeaseID()
		r.running[leaseID] = Running{SourceID: candidate.State.CredentialSourceAccountID, Continuation: candidate.State.Phase == Recovering}
		go r.runCandidate(ctx, candidate.State, leaseID, continuationWaiting, reserveAll || continuationSources[candidate.State.CredentialSourceAccountID])
	}
	r.mu.Unlock()
	applied := r.settledApplied.Swap(0)
	unknown := r.settledUnknown.Swap(0)
	fields := []any{
		"event", "model_recovery_cycle_summary",
		"due", len(due),
		"selected", len(selected),
		"applied", applied,
		"unknown", unknown,
		"durationMs", time.Since(started).Milliseconds(),
	}
	if len(due)+len(selected)+int(applied)+int(unknown) > 0 {
		r.logger.Info("model-recovery cycle completed", fields...)
		return nil
	}
	r.logger.Debug("model-recovery cycle idle", fields...)
	return nil
}

func (r *Runner) finishRecoveryPass() {
	r.reserveRecovery = r.overflowInPass
	r.overflowInPass = false
}

// 每个来源先取一个恢复项，再用同来源的其余项按顺序补足重核额度。
// 溢出时只保留标志，不让进程内队列随 Redis 积压增长。
func (r *Runner) rememberWaitingRecovery(due []State, selected []Due, now time.Time) {
	chosen := make(map[string]bool, len(selected))
	for _, item := range selected {
		chosen[item.State.CapabilityHash] = true
	}
	sources := make(map[string]bool)
	var rest []string
	for _, state := range due {
		if state.Phase != Recovering || !recoveryDue(state, now) || chosen[state.CapabilityHash] {
			continue
		}
		if len(r.waitingRecovery) == RecoveryGlobalLimit {
			r.overflowInPass = true
			return
		}
		if sources[state.CredentialSourceAccountID] {
			rest = append(rest, state.CapabilityHash)
			continue
		}
		sources[state.CredentialSourceAccountID] = true
		r.waitingRecovery = append(r.waitingRecovery, state.CapabilityHash)
	}
	// 领取是异步的。未拿到共享槽的候选仍需参加下一轮；已成功的由重读过滤。
	for _, item := range selected {
		if item.State.Phase == Recovering {
			rest = append(rest, item.State.CapabilityHash)
		}
	}
	if remaining := RecoveryGlobalLimit - len(r.waitingRecovery); len(rest) > remaining {
		r.overflowInPass = true
		rest = rest[:remaining]
	}
	r.waitingRecovery = append(r.waitingRecovery, rest...)
}

func (r *Runner) runCandidate(parent context.Context, candidate State, leaseID string, continuationWaiting bool, sourceContinuationWaiting bool) {
	defer safego.Recover("keymodelrecovery.runner.runCandidate")
	defer func() {
		r.mu.Lock()
		delete(r.running, leaseID)
		r.mu.Unlock()
	}()
	state, status, err := r.store.Acquire(parent, candidate, leaseID, continuationWaiting, sourceContinuationWaiting)
	if err != nil || status != Applied {
		if err != nil {
			r.logger.Warn("model-recovery acquire failed", "capabilityHash", candidate.CapabilityHash, "error", err)
		}
		return
	}
	probeCtx, cancelProbe := context.WithTimeout(parent, ProbeTimeout)
	defer cancelProbe()
	lostLease := make(chan struct{}, 1)
	doneRenew := make(chan struct{})
	safego.Go("keymodelrecovery.runner.renewLease", func() { r.renewLease(probeCtx, state, leaseID, cancelProbe, lostLease, doneRenew) })
	var outcome Outcome
	if r.chat != nil && IsChatRecovery(state.UpstreamEndpointMode) {
		var probeErr error
		outcome, _, probeErr = r.runPath(probeCtx, state, leaseID, pathRequest{})
		if probeErr != nil {
			r.logger.Warn("model-recovery path failed", "capabilityHash", state.CapabilityHash, "error", probeErr)
		}
	} else {
		outcome = r.executeProbe(probeCtx, state)
	}
	close(doneRenew)
	select {
	case <-lostLease:
		return // A lost owner has no CAS write authority.
	default:
	}
	settleCtx, settleCancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer settleCancel()
	observedAt, err := r.store.ServerNow(settleCtx)
	if err != nil {
		r.logger.Warn("model-recovery settlement time failed", "capabilityHash", state.CapabilityHash, "error", err)
		return
	}
	next, settlement := Settle(state, RecoveryResult{Generation: state.Generation, DispatchRevision: state.DispatchRevision, LeaseID: leaseID, Outcome: outcome, ObservedAt: observedAt})
	if settlement != Applied {
		r.logger.Debug("model-recovery settlement not applied",
			"event", "model_recovery_settlement_not_applied",
			"runId", leaseID,
			"accountId", state.CredentialSourceAccountID,
			"outcome", outcome,
			"status", string(settlement))
		return
	}
	if outcome == Unknown {
		r.settledUnknown.Add(1)
	}
	if status, err := r.store.Commit(settleCtx, state, next, leaseID); err != nil || status != Applied {
		if err != nil {
			r.logger.Warn("model-recovery commit failed", "capabilityHash", state.CapabilityHash, "error", err)
		} else {
			r.logger.Debug("model-recovery commit not applied",
				"event", "model_recovery_commit_not_applied",
				"runId", leaseID,
				"accountId", state.CredentialSourceAccountID,
				"outcome", outcome,
				"status", string(status))
		}
		return
	}
	r.settledApplied.Add(1)
}

func (r *Runner) renewLease(ctx context.Context, state State, leaseID string, cancel context.CancelFunc, lostLease chan<- struct{}, done <-chan struct{}) {
	ticker := time.NewTicker(ProbeLeaseRenew)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			ok, err := r.store.Renew(ctx, state, leaseID)
			if err != nil || !ok {
				select {
				case lostLease <- struct{}{}:
				default:
				}
				cancel()
				return
			}
		}
	}
}

// warnInputLoadFailed 按账户 30s 节流输出业务库输入加载失败告警（日志治理
// 终审建议：候选堆积 + 业务库故障时逐次 Warn 可达约 13 条/s）。零值构造
// （map 为 nil）时首条计入后正常节流。
func (r *Runner) warnInputLoadFailed(accountID string, err error) {
	const warnInterval = 30 * time.Second
	now := time.Now()
	r.inputLoadWarnMu.Lock()
	if r.inputLoadWarnedAt == nil {
		r.inputLoadWarnedAt = map[string]time.Time{}
	}
	if last, ok := r.inputLoadWarnedAt[accountID]; ok && now.Sub(last) < warnInterval {
		r.inputLoadWarnMu.Unlock()
		return
	}
	r.inputLoadWarnedAt[accountID] = now
	r.inputLoadWarnMu.Unlock()
	r.logger.Warn("model-recovery input load failed",
		"event", "model_recovery_input_load_failed",
		"credentialSourceAccountId", accountID,
		"error", err.Error())
}

func (r *Runner) executeProbe(ctx context.Context, state State) Outcome {
	inputs, err := r.loader.LoadAccount(ctx, state.CredentialSourceAccountID)
	if err != nil {
		r.warnInputLoadFailed(state.CredentialSourceAccountID, err)
		return Unknown
	}
	for _, input := range inputs {
		if input.AccountID != state.CredentialSourceAccountID || input.DispatchRevision != state.DispatchRevision {
			continue
		}
		outcome := r.probe(ctx, state, input)
		r.logger.Debug("model-recovery probe outcome",
			"event", "model_recovery_probe_outcome",
			"accountId", state.CredentialSourceAccountID,
			"outcome", outcome)
		return outcome
	}
	return Unknown
}

func defaultProbe(ctx context.Context, state State, input exactkeyprobe.Input) Outcome {
	return probeWithDialGuard(ctx, state, input, nil)
}

// probeWithDialGuard 用给定守卫执行一次精确 Key+模型恢复探针；nil 守卫保持
// 既有测试/嵌入式调用语义（无 DialGuard）。生产装配经 NewRunner 注入按
// URLSecurityConfigFromEnv 构建的守卫，域名在拨号期解析并校验；strict 模式
// 下只有解析结果全部命中保留段才拒绝（混合解析放行），直连/本地解析 SOCKS5
// 只拨校验通过的地址。
//
// 缺陷修复：此前 ProbeOptions 缺少 Secret，decryptToken 对空 secret 直接
// 报"凭据 envelope 缺失"，恢复探针永远只能得到 unknown。凭据 envelope 由
// account-health 输入读取器以 JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET
// 加密（见 accounthealth/config.go），这里读取同一契约变量。
func probeWithDialGuard(ctx context.Context, state State, input exactkeyprobe.Input, guard *upstreamhttp.DialGuard) Outcome {
	result := exactkeyprobe.ProbeExactKeyModel(ctx, input, state.FinalUpstreamModel, state.UpstreamEndpointMode, exactkeyprobe.ProbeOptions{Secret: os.Getenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET"), Timeout: ProbeTimeout, MaxResponseBytes: 256 * 1024, DialGuard: guard})
	if result.Outcome == exactkeyprobe.OutcomeSuccess {
		return CompleteSuccess
	}
	if result.Outcome == exactkeyprobe.OutcomeTaskFailed {
		return Unknown
	}
	return UpstreamNotComplete
}

// probeDialGuardFromEnv 按进程环境构建恢复探针出站守卫（与 J1 accounthealth、
// gateway 共用 URLSecurityConfigFromEnv 语义）。非法 env 返回错误，由
// NewRunner 存入 dialGuardErr 并在 Run/RunCycle 启动时 fail-fast 暴露。
func probeDialGuardFromEnv() (*upstreamhttp.DialGuard, error) {
	securityConfig, err := upstreamhttp.URLSecurityConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	return upstreamhttp.NewDialGuard(securityConfig, nil, nil), nil
}

func asDue(states []State) []Due {
	items := make([]Due, 0, len(states))
	for _, state := range states {
		items = append(items, Due{State: state, SourceID: state.CredentialSourceAccountID})
	}
	return items
}

func runningSlice(items map[string]Running) []Running {
	result := make([]Running, 0, len(items))
	for _, item := range items {
		result = append(result, item)
	}
	return result
}

func newLeaseID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err == nil {
		return fmt.Sprintf("mcr-%x", bytes[:])
	}
	return fmt.Sprintf("mcr-%d", time.Now().UnixNano())
}
