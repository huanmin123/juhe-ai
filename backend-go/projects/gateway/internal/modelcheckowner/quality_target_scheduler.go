package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

var ErrQualityCapacity = errors.New("质量检测等待可用账户容量")

// Read the frozen enforcement policy even if the owner has since edited or
// paused the plan. revision protects the current lease, policy_revision is
// the revision which originally triggered this enforcement.
const targetSnapshotColumns = `mqs.id,mqs.system_account_id,mqs.account_id,mqs.model,
 CASE WHEN mqs.enforced=1 THEN mqs.enforcement_threshold ELSE mqs.penalty_threshold END,
 mqs.penalty_action,mqs.active_interval_minutes,mqs.idle_interval_minutes,mqs.penalty_failure_threshold,
 mqs.consecutive_failures,CASE WHEN mqs.enforced=1 THEN mqs.enforcement_interval ELSE mqs.recovery_interval_minutes END,
 mqs.revision,mqs.enabled,CASE WHEN mqs.enforced=1 THEN mqs.enforcement_question_ids ELSE mqs.custom_question_ids END,
 mqs.lease_until,mqs.lease_owner,COALESCE(a.connection_driver_code,''),a.config_revision,a.dispatch_revision,
 mqs.protocol,mqs.enforced,mqs.enforcement_generation,COALESCE(mqs.enforcement_revision,mqs.revision)`

func (snap ScheduleRunNowSnapshot) targetPayload() ScheduledPayload {
	revision := strconv.Itoa(snap.ConfigRevision)
	return ScheduledPayload{
		SystemAccountID: snap.SystemAccountID, ActorSystemAccountID: snap.SystemAccountID,
		TargetType: "account", TargetID: snap.AccountID, Model: snap.Model, QualityProtocol: snap.QualityProtocol,
		ProviderCode: snap.ProviderCode, Threshold: snap.Threshold, PenaltyAction: snap.PenaltyAction,
		ConfigRevision: revision, SourceConfigRevision: revision, DispatchRevision: int64(snap.DispatchRevision), SourceDispatchRevision: int64(snap.DispatchRevision),
		PolicyRevision: strconv.Itoa(snap.PolicyRevision), IdentityKey: snap.SystemAccountID + ":" + snap.AccountID + ":" + snap.Model + ":" + snap.QualityProtocol,
		ScheduleID: snap.ScheduleID, OwnerID: snap.ClaimOwner, ScheduleRevision: snap.Revision,
		ActiveIntervalMinutes: snap.ActiveIntervalMinutes, IdleIntervalMinutes: snap.IdleIntervalMinutes,
		PenaltyFailureThreshold: snap.PenaltyFailureThreshold, ConsecutiveFailuresBefore: snap.ConsecutiveFailuresBefore,
		RecoveryIntervalMinutes: snap.RecoveryIntervalMinutes, CustomQuestionIds: snap.CustomQuestionIds, LeaseSeconds: snap.LeaseSeconds,
		TargetRecovery: snap.TargetRecovery, Generation: snap.Generation,
	}
}

func (s *BusinessSchedulerSource) claimModelSchedules(ctx context.Context, tx *sql.Tx, now time.Time, limit int, lease time.Duration) ([]ScheduleTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	rows, err := tx.QueryContext(ctx, `SELECT `+targetSnapshotColumns+`
 FROM juhe_business.model_quality_targets mqs JOIN juhe_business.accounts a ON a.id=mqs.account_id
 WHERE a.deleted_at IS NULL AND a.status='active' AND a.authorization_instance_authorization_id IS NULL
 AND a.background_probe_enabled=1 AND NOT `+shadowedTargetSQL+`
 AND (mqs.lease_until IS NULL OR mqs.lease_until::timestamptz<=$1::timestamptz)
 AND ((mqs.enforced=1 AND mqs.recovery_due_at::timestamptz<=$1::timestamptz)
 OR (mqs.enforced=0 AND mqs.enabled=1 AND mqs.deleted_at IS NULL AND mqs.next_run_at::timestamptz<=$1::timestamptz))
 ORDER BY COALESCE(mqs.recovery_due_at,mqs.next_run_at)::timestamptz,mqs.id LIMIT $2 FOR UPDATE OF mqs SKIP LOCKED`, stamp, limit)
	if err != nil {
		return nil, fmt.Errorf("claim J3b target schedules: %w", err)
	}
	defer rows.Close()
	var snapshots []ScheduleRunNowSnapshot
	for rows.Next() {
		snap, err := scanScheduleSnapshot(rows.Scan, true)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, snap)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	tasks := make([]ScheduleTask, 0, len(snapshots))
	for _, snap := range snapshots {
		snap.ClaimOwner = s.newClaimOwner()
		snap.LeaseSeconds = int64(lease / time.Second)
		_, err = tx.ExecContext(ctx, `UPDATE juhe_business.model_quality_targets SET lease_owner=$1,lease_until=$2,updated_at=$3 WHERE id=$4`,
			snap.ClaimOwner, now.UTC().Add(lease).Format(time.RFC3339Nano), stamp, snap.ScheduleID)
		if err != nil {
			return nil, err
		}
		payload, err := json.Marshal(snap.targetPayload())
		if err != nil {
			return nil, err
		}
		task := ScheduleTask{ID: "schedule:" + snap.ScheduleID + ":" + strconv.Itoa(snap.Revision), Kind: SchedulerScheduled, OwnerID: s.OwnerID, Payload: payload}
		s.recordLeaseToken(task, snap.ClaimOwner, now.Add(lease), now)
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func (s *BusinessSchedulerSource) completeTarget(ctx context.Context, p ScheduledPayload, result RunResult, now time.Time) error {
	if !modelSchedule(p.ScheduleID) || p.QualityProtocol == "" || p.PenaltyAction != targetQualityAction {
		return errors.New("缺少模型计划结算目标")
	}
	now = now.UTC()
	stamp := now.Format(time.RFC3339Nano)
	if data, ok := result.Data.(map[string]any); ok && data["capacityDeferred"] == true {
		// Let the next minute retry without overwriting the last verdict or
		// spending a confirmation/recovery attempt.
		res, err := s.Business.ExecContext(ctx, `UPDATE juhe_business.model_quality_targets SET
 next_run_at=CASE WHEN enforced=0 AND enabled=1 THEN $1 ELSE next_run_at END,
 recovery_due_at=CASE WHEN enforced=1 THEN $1 ELSE recovery_due_at END,
 lease_owner=NULL,lease_until=NULL WHERE id=$2 AND revision=$3 AND lease_owner=$4 AND lease_until::timestamptz>$5::timestamptz`,
			now.Add(time.Minute).Format(time.RFC3339Nano), p.ScheduleID, p.ScheduleRevision, p.OwnerID, stamp)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrRunNowCompletionFenced
		}
		s.ForgetLeaseKey(scheduleLeaseKey(p.ScheduleID, p.OwnerID))
		return nil
	}
	settlement := scheduledFailureCountNext(result, p.Threshold, p.ConsecutiveFailuresBefore)
	next := now.Add(time.Duration(p.ActiveIntervalMinutes) * time.Minute).Format(time.RFC3339Nano)
	var err error
	if settlement.class != scheduleCountIncrement {
		next, err = modelTierNextRunAt(ctx, s.Business, p.TargetID, p.Model, p.ActiveIntervalMinutes, p.IdleIntervalMinutes, now)
		if err != nil {
			return err
		}
	}
	tx, err := s.Business.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock the physical account first, in the same order as management writes.
	var config, dispatch int64
	err = tx.QueryRowContext(ctx, `SELECT config_revision,dispatch_revision FROM juhe_business.accounts
 WHERE id=$1 AND deleted_at IS NULL AND authorization_instance_authorization_id IS NULL FOR SHARE`, p.TargetID).Scan(&config, &dispatch)
	if err != nil {
		return err
	}
	if strconv.FormatInt(config, 10) != p.ConfigRevision || dispatch != p.DispatchRevision {
		return ErrRunNowCompletionFenced
	}
	valid := result.Status == string(RunCompleted) && result.RunID != ""
	data, _ := result.Data.(map[string]any)
	triggered, _ := data["triggered"].(bool)
	isolate := valid && !p.TargetRecovery && triggered
	restore := valid && p.TargetRecovery && runResultRecoveryEligible(result, p.Threshold)
	due := now.Add(time.Duration(p.RecoveryIntervalMinutes) * time.Minute).Format(time.RFC3339Nano)
	const fence = ` WHERE id=$1 AND system_account_id=$2 AND account_id=$3 AND model=$4 AND protocol=$5 AND revision=$6
 AND lease_owner=$7 AND lease_until::timestamptz>$8::timestamptz AND enforcement_generation=$9 AND enforced=$10
 AND COALESCE(enforcement_revision,revision)=$11`
	policy, err := strconv.Atoi(p.PolicyRevision)
	if err != nil {
		return err
	}
	args := []any{p.ScheduleID, p.SystemAccountID, p.TargetID, p.Model, p.QualityProtocol, p.ScheduleRevision, p.OwnerID, stamp, p.Generation, boolIntQuality(p.TargetRecovery), policy}
	const common = `UPDATE juhe_business.model_quality_targets SET lease_owner=NULL,lease_until=NULL,
 updated_at=$8,last_run_id=$12,last_run_status=$13,last_run_at=$8,
 next_run_at=CASE WHEN enabled=1 THEN $14 ELSE next_run_at END,consecutive_failures=$15`
	query := common
	args = append(args, nullable(result.RunID), result.Status, next, settlement.next)
	switch {
	case isolate:
		query += `,enforced=1,enforcement_generation=enforcement_generation+1,enforcement_revision=revision,
 enforcement_threshold=penalty_threshold,enforcement_question_ids=custom_question_ids,
 enforcement_interval=recovery_interval_minutes,recovery_due_at=$16,last_recovery_run_id=NULL`
		args = append(args, due)
	case restore:
		query += `,enforced=0,enforcement_revision=NULL,enforcement_threshold=NULL,enforcement_question_ids=NULL,
 enforcement_interval=NULL,recovery_due_at=NULL,last_recovery_run_id=$12`
	case p.TargetRecovery:
		query += `,recovery_due_at=$16,last_recovery_run_id=$12`
		args = append(args, due)
	}
	res, err := tx.ExecContext(ctx, query+fence, args...)
	if err != nil {
		return fmt.Errorf("settle J3b quality target: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrRunNowCompletionFenced
	}
	if restore {
		if _, err = tx.ExecContext(ctx, `DELETE FROM juhe_business.model_quality_targets WHERE id=$1 AND deleted_at IS NOT NULL AND enforced=0`, p.ScheduleID); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.ForgetLeaseKey(scheduleLeaseKey(p.ScheduleID, p.OwnerID))
	// The business transaction is authoritative. Do not send target outcomes
	// to the account-wide retry path even if the diagnostic projection fails.
	if (isolate || restore) && s.Store != nil && s.Store.db != nil {
		patch := map[string]any{"scope": "model", "protocol": p.QualityProtocol, "generation": p.Generation}
		if isolate {
			patch["result"] = "applied"
			patch["generation"] = p.Generation + 1
			patch["recoveryDueAt"] = due
			patch["message"] = "已隔离当前模型和协议，其他模型不受影响"
		} else {
			patch["result"] = "restored"
			patch["message"] = "同一模型和协议质量复检达标，已解除隔离"
		}
		if err = s.Store.MergeRunQualityDecision(ctx, result.RunID, patch); err != nil {
			return fmt.Errorf("模型质量处置已提交，写入本次检测判定失败: %w", err)
		}
	}
	return nil
}
