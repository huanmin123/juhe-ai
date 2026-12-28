package modelcheckowner

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// BusinessEnforcementApplier is the narrow Business-owner mutation port used
// by J3b quality projection. It must be opened only after the complete
// Business writer handoff (or an equivalent PostgreSQL owner grant).
// The adapter performs account status and enforcement persistence in one
// transaction and never talks to Node or another process.
type BusinessEnforcementApplier struct {
	db *sql.DB
}

func NewBusinessEnforcementApplier(db *sql.DB) (*BusinessEnforcementApplier, error) {
	if db == nil {
		return nil, errors.New("J3b Business enforcement database is required")
	}
	return &BusinessEnforcementApplier{db: db}, nil
}

func (a *BusinessEnforcementApplier) Apply(ctx context.Context, input QualityEnforcement) (EnforcementOutcome, error) {
	if a == nil || a.db == nil {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement owner is not initialized")
	}
	// 硬失败（undeclared_mismatch 等显式质量门）独立于分数触发处罚：仅当
	// 分数达标且无硬失败时才判定为非法输入，避免"96 分+硬失败"被拒绝。
	// 超时处罚开关退役（设计 §4.6，AC-07）：unavailable 一律不处罚，
	// TimeoutCoreUnavailableException 处罚资格输入随之删除；普通无分/
	// unavailable 输入不豁免：无分不得当低分。
	scoreFailure := input.ScoreAvailable && input.Score < input.Threshold
	if strings.TrimSpace(input.AccountID) == "" || strings.TrimSpace(input.SystemAccountID) == "" || strings.TrimSpace(input.RunID) == "" || strings.TrimSpace(input.Action) == "" || input.Threshold < 40 || input.Threshold > 100 || (!scoreFailure && !input.HardQualityFailure) || input.RecoveryIntervalMinutes < 10 || input.RecoveryIntervalMinutes > 10080 {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement input is invalid")
	}
	if input.Action != "disable" && input.Action != "fallback" && input.Action != "quality_isolate" {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement action is invalid")
	}
	policyRevision, err := nonNegativeInt(input.PolicyRevision)
	if err != nil {
		return EnforcementOutcome{}, fmt.Errorf("J3b Business enforcement policy revision: %w", err)
	}
	accountRevision, err := positiveInt(input.AccountConfigRevision)
	if err != nil {
		return EnforcementOutcome{}, fmt.Errorf("J3b Business enforcement account revision: %w", err)
	}
	now := input.OccurredAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return EnforcementOutcome{}, fmt.Errorf("begin J3b Business enforcement: %w", err)
	}
	defer tx.Rollback()
	matched, err := a.configurationMatches(ctx, tx, input, policyRevision)
	if err != nil {
		return EnforcementOutcome{}, fmt.Errorf("read J3b Business enforcement configuration: %w", err)
	}
	if !matched {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement configuration is stale")
	}
	accountTable := a.table("accounts")
	var status string
	var currentRevision, fallbackEnabled, superPriority int
	var deletedAt sql.NullString
	query := `SELECT status,config_revision,fallback_enabled,super_priority_enabled,deleted_at FROM ` + accountTable + ` WHERE id=` + a.placeholder(1) + ` AND system_account_id=` + a.placeholder(2)
	if err := tx.QueryRowContext(ctx, query, input.AccountID, input.SystemAccountID).Scan(&status, &currentRevision, &fallbackEnabled, &superPriority, &deletedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return EnforcementOutcome{}, errors.New("J3b Business enforcement account not found")
		}
		return EnforcementOutcome{}, fmt.Errorf("read J3b Business enforcement account: %w", err)
	}
	if deletedAt.Valid {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement account revision is stale")
	}
	// Health publication is stored separately and may fail after this
	// transaction commits. A retry for the same run must therefore succeed
	// after the account revision has already advanced, while a different run
	// still remains fenced by the original revision.
	var priorID, priorState, priorRun string
	var priorGeneration int
	priorErr := tx.QueryRowContext(ctx, `SELECT enforcement_id,generation,state,trigger_run_id FROM `+a.table("account_quality_enforcements")+` WHERE account_id=`+a.placeholder(1), input.AccountID).Scan(&priorID, &priorGeneration, &priorState, &priorRun)
	if priorErr != nil && !errors.Is(priorErr, sql.ErrNoRows) {
		return EnforcementOutcome{}, fmt.Errorf("read J3b existing enforcement: %w", priorErr)
	}
	priorFound := priorErr == nil
	if priorFound && priorRun == input.RunID && priorState == "active" {
		// 同 run 重试幂等：处罚已生效，返回既有事实而非再开一代。
		outcome, readErr := a.readEffectiveOutcome(ctx, tx, input.AccountID)
		if readErr != nil {
			return EnforcementOutcome{}, readErr
		}
		outcome.AlreadyEffective = true
		return outcome, tx.Commit()
	}
	if currentRevision != accountRevision {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement account revision is stale")
	}
	if status != "active" && status != "temporary_unavailable" && status != "rate_limited" {
		// 账户已处于同 action 的有效处罚状态时，处罚目标已达成：返回
		// AlreadyEffective 而非报错，健康投影据此记录 already_effective；
		// 其他状态属于不同 action 的冲突，保持 fail-closed。
		if (status == "quality_isolated" && input.Action == "quality_isolate") || (status == "disabled" && input.Action == "disable") {
			outcome, readErr := a.readEffectiveOutcome(ctx, tx, input.AccountID)
			if readErr != nil {
				return EnforcementOutcome{}, readErr
			}
			outcome.AlreadyEffective = true
			return outcome, tx.Commit()
		}
		return EnforcementOutcome{}, errors.New("J3b Business enforcement account status is not enforceable")
	}
	newStatus, schedulable, nextFallback, nextPriority := status, 1, fallbackEnabled, superPriority
	if input.Action == "disable" {
		newStatus, schedulable = "disabled", 0
	} else if input.Action == "quality_isolate" {
		newStatus, schedulable = "quality_isolated", 0
	} else {
		nextFallback, nextPriority = 1, 0
	}
	message := input.Message
	if len(message) > 1000 {
		message = message[:1000]
	}
	update := `UPDATE ` + accountTable + ` SET status=` + a.placeholder(1) + `,schedulable=` + a.placeholder(2) + `,fallback_enabled=` + a.placeholder(3) + `,super_priority_enabled=` + a.placeholder(4) + `,last_error_code=` + a.placeholder(5) + `,last_error_message=` + a.placeholder(6) + `,config_revision=config_revision+1,updated_at=` + a.placeholder(7) + ` WHERE id=` + a.placeholder(8) + ` AND system_account_id=` + a.placeholder(9) + ` AND config_revision=` + a.placeholder(10)
	result, err := tx.ExecContext(ctx, update, newStatus, schedulable, nextFallback, nextPriority, "model_quality_failed", message, now.Format(time.RFC3339Nano), input.AccountID, input.SystemAccountID, accountRevision)
	if err != nil {
		return EnforcementOutcome{}, fmt.Errorf("update J3b Business enforcement account: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return EnforcementOutcome{}, errors.New("J3b Business enforcement account changed before commit")
	}
	// T62 深度排查（2026-10-24）：惩罚改写账户级调度标记（fallback=1、
	// super=0）时同步属主启用绑定行的 local_* 快照——与账户编辑 patch.go
	// BUG-0258 臂同契约。处罚只针对自有账户（调度器显式排除授权实例），此处
	// 绑定必为属主自有绑定；只写 accounts.* 会留下 local 分歧数据。
	if _, err := tx.ExecContext(ctx, `UPDATE `+a.table("group_accounts")+` SET
		local_fallback_enabled=`+a.placeholder(1)+`,local_super_priority_enabled=`+a.placeholder(2)+`,updated_at=`+a.placeholder(3)+`
		WHERE account_id=`+a.placeholder(4)+` AND system_account_id=`+a.placeholder(5)+` AND enabled=1`,
		nextFallback, nextPriority, now.Format(time.RFC3339Nano), input.AccountID, input.SystemAccountID); err != nil {
		return EnforcementOutcome{}, fmt.Errorf("sync J3b Business enforcement binding dispatch snapshot: %w", err)
	}
	// Keep the consumed confirmation count in the same transaction as the
	// account penalty. If scheduled completion later loses its lease fence, the
	// already-applied penalty cannot leave the old count behind.
	if input.ResetScheduleFailures && input.ScheduleID != "" && input.ScheduleLeaseOwner != "" {
		reset, resetErr := tx.ExecContext(ctx, `UPDATE `+a.table("model_quality_schedules")+` SET consecutive_failures=0,updated_at=`+a.placeholder(1)+` WHERE id=`+a.placeholder(2)+` AND revision=`+a.placeholder(3)+` AND lease_owner=`+a.placeholder(4), now.Format(time.RFC3339Nano), input.ScheduleID, input.ScheduleRevision, input.ScheduleLeaseOwner)
		if resetErr != nil {
			return EnforcementOutcome{}, fmt.Errorf("reset J3b schedule failure count: %w", resetErr)
		}
		if changed, _ := reset.RowsAffected(); changed != 1 {
			return EnforcementOutcome{}, errors.New("J3b schedule lease changed before failure-count reset")
		}
	}
	enforcementID := newEnforcementID()
	generation := 1
	if priorFound {
		generation = priorGeneration + 1
	}
	interval := input.RecoveryIntervalMinutes
	source, sourceID := "manual", any(nil)
	if strings.TrimSpace(input.ScheduleID) != "" {
		source, sourceID = "schedule", input.ScheduleID
	}
	recoveryDueAt := nullableTime(now.Add(time.Duration(interval)*time.Minute), input.Action == "quality_isolate")
	// recovery_model 冻结触发本次处罚的检测模型：恢复调度按它回放探针，
	// 缺失时才回落账户当前 health_check_supported_model_id 的支持项具体名
	// （可能已被改配，冻结优先）。
	// profile 列随 revision 49 删除（设计 §5.2）：处罚行不再持久化档位。
	enforcement := `INSERT INTO ` + a.table("account_quality_enforcements") + ` (account_id,system_account_id,enforcement_id,generation,state,action,trigger_run_id,config_source,config_source_id,policy_revision,penalty_threshold,recovery_interval_minutes,recovery_model,account_config_revision,before_status,after_status,fallback_was_enabled,super_priority_was_enabled,started_at,recovery_due_at,created_at,updated_at) VALUES (` + a.placeholders(22) + `) ON CONFLICT(account_id) DO UPDATE SET system_account_id=excluded.system_account_id,enforcement_id=excluded.enforcement_id,generation=account_quality_enforcements.generation+1,state='active',action=excluded.action,trigger_run_id=excluded.trigger_run_id,config_source=excluded.config_source,config_source_id=excluded.config_source_id,policy_revision=excluded.policy_revision,penalty_threshold=excluded.penalty_threshold,recovery_interval_minutes=excluded.recovery_interval_minutes,recovery_model=excluded.recovery_model,account_config_revision=excluded.account_config_revision,before_status=excluded.before_status,after_status=excluded.after_status,fallback_was_enabled=excluded.fallback_was_enabled,super_priority_was_enabled=excluded.super_priority_was_enabled,started_at=excluded.started_at,recovery_due_at=excluded.recovery_due_at,cleared_at=NULL,updated_at=excluded.updated_at`
	args := []any{input.AccountID, input.SystemAccountID, enforcementID, 1, "active", input.Action, input.RunID, source, sourceID, policyRevision, input.Threshold, interval, nullable(input.Model), accountRevision, status, newStatus, fallbackEnabled, superPriority, now.Format(time.RFC3339Nano), recoveryDueAt, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)}
	if _, err := tx.ExecContext(ctx, enforcement, args...); err != nil {
		return EnforcementOutcome{}, fmt.Errorf("persist J3b Business enforcement: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return EnforcementOutcome{}, fmt.Errorf("commit J3b Business enforcement: %w", err)
	}
	outcome := EnforcementOutcome{EnforcementID: enforcementID, Generation: generation, BeforeStatus: status, AfterStatus: newStatus, AlreadyEffective: false}
	if due, ok := recoveryDueAt.(string); ok {
		outcome.RecoveryDueAt = due
	}
	return outcome, nil
}

// readEffectiveOutcome 读取既有效处罚行的可观察事实，供 AlreadyEffective
// 分支返回（同 run 重试与同 action 已生效共用）。
func (a *BusinessEnforcementApplier) readEffectiveOutcome(ctx context.Context, tx *sql.Tx, accountID string) (EnforcementOutcome, error) {
	var enforcementID, beforeStatus, afterStatus string
	var generation int
	var recoveryDueAt sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT enforcement_id,generation,before_status,after_status,recovery_due_at FROM `+a.table("account_quality_enforcements")+` WHERE account_id=`+a.placeholder(1), accountID).Scan(&enforcementID, &generation, &beforeStatus, &afterStatus, &recoveryDueAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// 账户状态已处于处罚结果但无处罚行（例如人工改态）：返回零值
			// outcome，仅由 AlreadyEffective 表达语义。
			return EnforcementOutcome{}, nil
		}
		return EnforcementOutcome{}, fmt.Errorf("read J3b effective enforcement: %w", err)
	}
	outcome := EnforcementOutcome{EnforcementID: enforcementID, Generation: generation, BeforeStatus: beforeStatus, AfterStatus: afterStatus}
	if recoveryDueAt.Valid {
		outcome.RecoveryDueAt = recoveryDueAt.String
	}
	return outcome, nil
}

// configurationMatches 校验冻结策略快照与当前配置一致。profile 比较随
// revision 49 删除（设计 §5.2）；无策略行默认比较只保留 revision=0/阈值 70/
// fallback/恢复周期 10（设计 §4.1）。
func (a *BusinessEnforcementApplier) configurationMatches(ctx context.Context, tx *sql.Tx, input QualityEnforcement, policyRevision int) (bool, error) {
	if strings.TrimSpace(input.ScheduleID) != "" {
		// A scheduled fact without its claim fence is historical or stale. Never
		// fall back to an id-only match because a completed run can be replayed
		// after the scheduler has released or reassigned the lease.
		if input.ScheduleRevision < 1 || strings.TrimSpace(input.ScheduleLeaseOwner) == "" {
			return false, nil
		}
		var revision, threshold, recovery int
		var action, model string
		query := `SELECT revision,penalty_threshold,penalty_action,recovery_interval_minutes,model FROM ` + a.table("model_quality_schedules") + ` WHERE id=` + a.placeholder(1) + ` AND system_account_id=` + a.placeholder(2) + ` AND account_id=` + a.placeholder(3)
		args := []any{input.ScheduleID, input.SystemAccountID, input.AccountID}
		// Scheduled and run-now callers carry a claim token. Lock the row while
		// checking it so a re-claim cannot race this enforcement transaction.
		if strings.TrimSpace(input.ScheduleLeaseOwner) != "" {
			if input.ScheduleRevision < 1 {
				return false, errors.New("J3b Business enforcement schedule revision is invalid")
			}
			query += ` AND revision=` + a.placeholder(4) + ` AND lease_owner=` + a.placeholder(5) + ` AND lease_until::timestamptz>` + a.placeholder(6) + `::timestamptz FOR UPDATE`
			args = append(args, input.ScheduleRevision, input.ScheduleLeaseOwner, time.Now().UTC().Format(time.RFC3339Nano))
		}
		err := tx.QueryRowContext(ctx, query, args...).Scan(&revision, &threshold, &action, &recovery, &model)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return revision == policyRevision && threshold == input.Threshold && action == input.Action && recovery == input.RecoveryIntervalMinutes && (input.Model == "" || model == input.Model), nil
	}
	var revision, threshold, recovery int
	var action string
	err := tx.QueryRowContext(ctx, `SELECT revision,penalty_threshold,penalty_action,recovery_interval_minutes FROM `+a.table("model_quality_policies")+` WHERE system_account_id=`+a.placeholder(1), input.SystemAccountID).Scan(&revision, &threshold, &action, &recovery)
	if errors.Is(err, sql.ErrNoRows) {
		return policyRevision == 0 && input.Threshold == 70 && input.Action == "fallback" && input.RecoveryIntervalMinutes == 10, nil
	}
	if err != nil {
		return false, err
	}
	return revision == policyRevision && threshold == input.Threshold && action == input.Action && recovery == input.RecoveryIntervalMinutes, nil
}

func positiveInt(value string) (int, error) {
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || parsed < 1 {
		return 0, errors.New("revision must be a positive integer")
	}
	return parsed, nil
}

func nonNegativeInt(value string) (int, error) {
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || parsed < 0 {
		return 0, errors.New("revision must be a non-negative integer")
	}
	return parsed, nil
}

func nullableTime(value time.Time, enabled bool) any {
	if !enabled {
		return nil
	}
	return value.Format(time.RFC3339Nano)
}

func (a *BusinessEnforcementApplier) table(name string) string {
	return "juhe_business." + name
}

func (a *BusinessEnforcementApplier) placeholder(index int) string {
	return fmt.Sprintf("$%d", index)
}

func (a *BusinessEnforcementApplier) placeholders(count int) string {
	values := make([]string, count)
	for i := range values {
		values[i] = a.placeholder(i + 1)
	}
	return strings.Join(values, ",")
}

func newEnforcementID() string {
	var value [10]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "mqe-random-fallback"
	}
	return "mqe-" + fmt.Sprintf("%x", value[:])
}

var _ EnforcementApplier = (*BusinessEnforcementApplier)(nil)
