package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckactive"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// BusinessSchedulerSource is the owner of J3b schedule and recovery leases.
// These leases are business facts, so they cannot be mirrored through the J3b
// store or a generic task queue. Health retry remains in the dedicated J3b
// store because its retry fact is a run/outcome projection. Each Business
// claim writes a per-claim owner token (<instanceID>#claim-<random>) into the
// lease row and payload so a same-instance re-claim cannot be renewed,
// completed or released by the previous claim.
type BusinessSchedulerSource struct {
	Business *sql.DB
	Store    *Store
	OwnerID  string
	Lease    time.Duration

	mu         sync.Mutex
	tokens     map[string]schedulerLeaseToken
	modelFirst bool
}

type schedulerLeaseToken struct {
	owner      string
	expiresAt  time.Time
	recordedAt time.Time
}

// businessLeaseDefault 是 Claim 未配置 Lease 时的默认业务租约（6 分钟）。
// 所有计划/恢复行统一使用该租约，执行期按 lease/3 续租；租约不再按题量
// 放大，也不再推导 run 执行预算（执行预算由模型检测 §1.2 阶段预算决定）。
const businessLeaseDefault = 6 * time.Minute

// CheckContract verifies the Business tables and columns that make the
// schedule/recovery lease and completion transactions safe to mount.
func (s *BusinessSchedulerSource) CheckContract(ctx context.Context) error {
	if s == nil || s.Business == nil {
		return errors.New("J3b Business scheduler database is not initialized")
	}
	tx, err := s.Business.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("open J3b Business scheduler contract: %w", err)
	}
	defer tx.Rollback()
	contracts := []struct{ table, columns string }{
		{"accounts", "id,system_account_id,connection_driver_code,config_revision,dispatch_revision,authorization_instance_source_account_id,deleted_at,authorization_instance_authorization_id,status,health_check_supported_model_id,availability_schedule_json,schedulable,fallback_enabled,super_priority_enabled,last_error_code,last_error_message,updated_at"},
		// 2026-12-18 单档契约（设计 §5.2）：model_quality_schedules 与
		// account_quality_enforcements 的 profile 列已删除，契约清单同步。
		// 2026-12-22 两档间隔契约（设计 §6.1）：interval_minutes 退役为仅保留
		// 不读写的列，运行时改读四新列（两档间隔、次数阈值、连续计数）。
		{"model_quality_schedules", "id,revision,system_account_id,account_id,model,active_interval_minutes,idle_interval_minutes,penalty_failure_threshold,consecutive_failures,penalty_threshold,penalty_action,recovery_interval_minutes,custom_question_ids,enabled,next_run_at,lease_owner,lease_until,last_run_id,last_run_at,last_run_status,updated_at"},
		{"model_quality_targets", "id,system_account_id,account_id,model,protocol,enabled,revision,next_run_at,lease_owner,lease_until,enforced,enforcement_generation,enforcement_revision,enforcement_threshold,enforcement_question_ids,enforcement_interval,recovery_due_at,last_recovery_run_id,deleted_at"},
		{"model_quality_policies", "system_account_id,custom_question_ids"},
		{"account_quality_enforcements", "account_id,system_account_id,enforcement_id,generation,state,action,trigger_run_id,config_source,config_source_id,policy_revision,penalty_threshold,recovery_interval_minutes,recovery_model,account_config_revision,recovery_due_at,recovery_lease_owner,recovery_lease_until,last_recovery_run_id,cleared_at,updated_at"},
	}
	for _, contract := range contracts {
		if _, err := tx.ExecContext(ctx, "SELECT "+contract.columns+" FROM "+s.table(contract.table)+" LIMIT 0"); err != nil {
			return fmt.Errorf("verify J3b Business scheduler table %s: %w", contract.table, err)
		}
	}
	return tx.Commit()
}

func (s *BusinessSchedulerSource) Claim(ctx context.Context, kind SchedulerKind, now time.Time, limit int) ([]ScheduleTask, error) {
	if s == nil || s.Business == nil || s.Store == nil || strings.TrimSpace(s.OwnerID) == "" || limit < 1 {
		return nil, errors.New("J3b Business scheduler source is not initialized")
	}
	if kind == SchedulerHealthRetry {
		if err := s.Store.EnsureHealthRetryTasks(ctx, limit); err != nil {
			return nil, err
		}
		return (&SQLSchedulerSource{Store: s.Store, OwnerID: s.OwnerID, Lease: s.Lease}).Claim(ctx, kind, now, limit)
	}
	if kind != SchedulerScheduled && kind != SchedulerQualityRecovery {
		return nil, fmt.Errorf("unsupported J3b Business scheduler kind %q", kind)
	}
	lease := s.Lease
	if lease <= 0 {
		lease = businessLeaseDefault
	}
	tx, err := s.Business.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if kind == SchedulerScheduled {
		// Give both scopes turns when the scheduler is saturated. A single
		// worker alternates first choice on subsequent polls.
		s.mu.Lock()
		s.modelFirst = !s.modelFirst
		first := s.modelFirst
		s.mu.Unlock()
		left, right := s.claimSchedules, s.claimModelSchedules
		if first {
			left, right = right, left
		}
		tasks, err := left(ctx, tx, now, (limit+1)/2, lease)
		if err != nil {
			return nil, err
		}
		if len(tasks) < limit {
			extra, err := right(ctx, tx, now, limit-len(tasks), lease)
			if err != nil {
				return nil, err
			}
			tasks = append(tasks, extra...)
		}
		if len(tasks) < limit && len(tasks) >= (limit+1)/2 {
			// The first queue may have more work than its initial share.
			extra, err := left(ctx, tx, now, limit-len(tasks), lease)
			if err != nil {
				return nil, err
			}
			tasks = append(tasks, extra...)
		}
		return tasks, tx.Commit()
	}
	tasks, err := s.claimRecoveries(ctx, tx, now, limit, lease)
	if err != nil {
		return nil, err
	}
	return tasks, tx.Commit()
}

// EffectiveLease returns the Business lease duration Claim writes for every
// schedule/recovery row. The executor renews it during the run; it is not an
// execution budget and does not scale with question count.
func (s *BusinessSchedulerSource) EffectiveLease() time.Duration {
	if s == nil || s.Lease <= 0 {
		return businessLeaseDefault
	}
	return s.Lease
}

// newClaimOwner issues a per-claim lease owner token. The DB lease column and
// payload.OwnerID carry this token; renewal, completion and release all fence
// on it, so two claims by the same instance never share ownership.
func (s *BusinessSchedulerSource) newClaimOwner() string {
	return s.OwnerID + "#" + newID("claim")
}

// newRunNowOwner 与 newClaimOwner 同构：计划立即执行领取写 claim 级
// run-now 属主 token（<实例 OwnerID>#runnow-<随机段>），与定时领取的
// #claim- token 互不匹配——续租、完成围栏与属主释放按各自 token 独立生效，
// already_running 分类文案也以 #runnow- 中缀区分两类持有者。
func (s *BusinessSchedulerSource) newRunNowOwner() string {
	return s.OwnerID + "#" + newID("runnow")
}

func (s *BusinessSchedulerSource) Complete(ctx context.Context, task ScheduleTask) error {
	if task.Kind != SchedulerHealthRetry {
		return nil
	}
	return (&SQLSchedulerSource{Store: s.Store, OwnerID: s.OwnerID, Lease: s.Lease}).Complete(ctx, task)
}
func (s *BusinessSchedulerSource) Fail(ctx context.Context, task ScheduleTask, cause error) error {
	if task.Kind != SchedulerHealthRetry {
		return nil
	}
	return (&SQLSchedulerSource{Store: s.Store, OwnerID: s.OwnerID, Lease: s.Lease}).Fail(ctx, task, cause)
}

func (s *BusinessSchedulerSource) claimSchedules(ctx context.Context, tx *sql.Tx, now time.Time, limit int, lease time.Duration) ([]ScheduleTask, error) {
	q := s.bind
	rows, err := tx.QueryContext(ctx, q(`SELECT mqs.id,mqs.revision,mqs.system_account_id,mqs.account_id,mqs.model,mqs.active_interval_minutes,mqs.idle_interval_minutes,mqs.penalty_failure_threshold,mqs.consecutive_failures,mqs.penalty_threshold,mqs.penalty_action,mqs.recovery_interval_minutes,mqs.custom_question_ids,a.config_revision,a.dispatch_revision,COALESCE(a.connection_driver_code,'') FROM `+s.table("model_quality_schedules")+` mqs JOIN `+s.table("accounts")+` a ON a.id=mqs.account_id WHERE mqs.enabled=1 AND mqs.next_run_at::timestamptz<=?::timestamptz AND (mqs.lease_until IS NULL OR mqs.lease_until::timestamptz<=?::timestamptz) AND a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL AND a.status='active' AND a.background_probe_enabled=1 ORDER BY mqs.next_run_at::timestamptz,mqs.id LIMIT ? FOR UPDATE OF mqs SKIP LOCKED`), now.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, fmt.Errorf("claim J3b schedules: %w", err)
	}
	defer rows.Close()
	// pgx 的查询结果按流式读取:外层 rows 未读完时连接处于 busy,循环内再
	// 在同一事务上执行租约 UPDATE 会得到 driver: bad connection。先把到期
	// 行全部读入内存并关闭 rows,再统一领取租约。
	type claimedScheduleRow struct {
		id, systemID, accountID, model, action, provider string
		revision, activeInterval, idleInterval           int
		penaltyFailureThreshold, consecutiveFailures     int
		recoveryInterval, threshold                      int
		configRevision, dispatchRevision                 int
		customQuestionIds                                sql.NullString
	}
	scanned := make([]claimedScheduleRow, 0, limit)
	for rows.Next() {
		var row claimedScheduleRow
		if err := rows.Scan(&row.id, &row.revision, &row.systemID, &row.accountID, &row.model, &row.activeInterval, &row.idleInterval, &row.penaltyFailureThreshold, &row.consecutiveFailures, &row.threshold, &row.action, &row.recoveryInterval, &row.customQuestionIds, &row.configRevision, &row.dispatchRevision, &row.provider); err != nil {
			return nil, err
		}
		scanned = append(scanned, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var tasks []ScheduleTask
	for _, row := range scanned {
		claimOwner := s.newClaimOwner()
		res, err := tx.ExecContext(ctx, q(`UPDATE `+s.table("model_quality_schedules")+` SET lease_owner=?,lease_until=?,updated_at=? WHERE id=? AND revision=? AND enabled=1 AND (lease_until IS NULL OR lease_until::timestamptz<=?::timestamptz)`), claimOwner, now.Add(lease).UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano), row.id, row.revision, now.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		// claim 时冻结：题库 id、两档间隔/次数阈值/进入前连续计数与本行租约
		// 秒数取自 schedule 行并写入不可变 payload，运行中的配置变更不影响本
		// 次执行。档位与超时处罚开关随 2026-12-18 单档契约退役（设计 §5.2），
		// payload 不再携带；探针集版本由执行期恒写当前常量（存量 payload 冻
		// 结的旧值不读）。
		payload, err := json.Marshal(ScheduledPayload{SystemAccountID: row.systemID, ActorSystemAccountID: row.systemID, TargetType: "account", TargetID: row.accountID, Model: row.model, ProviderCode: row.provider, Threshold: row.threshold, PenaltyAction: row.action, ConfigRevision: strconv.Itoa(row.configRevision), DispatchRevision: int64(row.dispatchRevision), SourceConfigRevision: strconv.Itoa(row.configRevision), SourceDispatchRevision: int64(row.dispatchRevision), PolicyRevision: strconv.Itoa(row.revision), IdentityKey: row.systemID + ":" + row.accountID + ":" + row.model, ScheduleID: row.id, OwnerID: claimOwner, ScheduleRevision: row.revision, ActiveIntervalMinutes: row.activeInterval, IdleIntervalMinutes: row.idleInterval, PenaltyFailureThreshold: row.penaltyFailureThreshold, ConsecutiveFailuresBefore: row.consecutiveFailures, RecoveryIntervalMinutes: row.recoveryInterval, CustomQuestionIds: qualityCustomQuestionIds(row.customQuestionIds), LeaseSeconds: int64(lease / time.Second)})
		if err != nil {
			return nil, err
		}
		task := ScheduleTask{ID: "schedule:" + row.id + ":" + strconv.Itoa(row.revision), Kind: SchedulerScheduled, OwnerID: s.OwnerID, Payload: payload}
		s.recordLeaseToken(task, claimOwner, now.Add(lease), now)
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func (s *BusinessSchedulerSource) claimRecoveries(ctx context.Context, tx *sql.Tx, now time.Time, limit int, lease time.Duration) ([]ScheduleTask, error) {
	q := s.bind
	// v27 契约：无冻结 recovery_model 时回落账户健康检查支持项的
	// upstream_model 具体名（health_check_supported_model_id 复合外键 + exact
	// 模式；prefix 声明不是可探测目标），两者皆缺按空串处理（扫描侧跳过）。
	rows, err := tx.QueryContext(ctx, q(`SELECT aqe.account_id,aqe.system_account_id,aqe.enforcement_id,aqe.generation,COALESCE(NULLIF(aqe.recovery_model,''),hcsm.upstream_model,''),a.config_revision,a.dispatch_revision,COALESCE(sa.config_revision,a.config_revision),COALESCE(sa.dispatch_revision,a.dispatch_revision),aqe.policy_revision,COALESCE(aqe.config_source_id,''),aqe.penalty_threshold,aqe.recovery_interval_minutes,COALESCE(a.connection_driver_code,''),COALESCE(CASE WHEN aqe.config_source='schedule' THEN mqs.custom_question_ids END,mqp.custom_question_ids) FROM `+s.table("account_quality_enforcements")+` aqe JOIN `+s.table("accounts")+` a ON a.id=aqe.account_id LEFT JOIN `+s.table("account_supported_models")+` hcsm ON hcsm.account_id=a.id AND hcsm.id=a.health_check_supported_model_id AND hcsm.match_mode='exact' LEFT JOIN `+s.table("accounts")+` sa ON sa.id=a.authorization_instance_source_account_id LEFT JOIN `+s.table("model_quality_schedules")+` mqs ON aqe.config_source='schedule' AND mqs.id=aqe.config_source_id LEFT JOIN `+s.table("model_quality_policies")+` mqp ON mqp.system_account_id=aqe.system_account_id WHERE aqe.state='active' AND aqe.action='quality_isolate' AND aqe.recovery_due_at IS NOT NULL AND aqe.recovery_due_at::timestamptz<=?::timestamptz AND (aqe.recovery_lease_until IS NULL OR aqe.recovery_lease_until::timestamptz<=?::timestamptz) AND a.deleted_at IS NULL AND a.status='quality_isolated' AND a.background_probe_enabled=1 AND COALESCE(sa.background_probe_enabled,1)=1 ORDER BY aqe.recovery_due_at::timestamptz,aqe.account_id LIMIT ? FOR UPDATE OF aqe SKIP LOCKED`), now.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, fmt.Errorf("claim J3b recoveries: %w", err)
	}
	defer rows.Close()
	// 与 claimSchedules 同约束:pgx 流式结果未读完时同事务 Exec 必炸
	// (driver: bad connection),先读入内存并关闭 rows 再统一领取租约。
	type claimedRecoveryRow struct {
		accountID, systemID, enforcementID, model, scheduleID, provider                                                                 string
		generation, configRevision, dispatchRevision, sourceConfigRevision, sourceDispatchRevision, policyRevision, threshold, interval int
		customQuestionIds                                                                                                               sql.NullString
	}
	scanned := make([]claimedRecoveryRow, 0, limit)
	for rows.Next() {
		var row claimedRecoveryRow
		if err := rows.Scan(&row.accountID, &row.systemID, &row.enforcementID, &row.generation, &row.model, &row.configRevision, &row.dispatchRevision, &row.sourceConfigRevision, &row.sourceDispatchRevision, &row.policyRevision, &row.scheduleID, &row.threshold, &row.interval, &row.provider, &row.customQuestionIds); err != nil {
			return nil, err
		}
		if strings.TrimSpace(row.model) == "" {
			continue
		}
		scanned = append(scanned, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var tasks []ScheduleTask
	for _, row := range scanned {
		claimOwner := s.newClaimOwner()
		res, err := tx.ExecContext(ctx, q(`UPDATE `+s.table("account_quality_enforcements")+` SET recovery_lease_owner=?,recovery_lease_until=?,account_config_revision=?,updated_at=? WHERE account_id=? AND enforcement_id=? AND generation=? AND state='active' AND action='quality_isolate' AND (recovery_lease_until IS NULL OR recovery_lease_until::timestamptz<=?::timestamptz)`), claimOwner, now.Add(lease).UTC().Format(time.RFC3339Nano), row.configRevision, now.UTC().Format(time.RFC3339Nano), row.accountID, row.enforcementID, row.generation, now.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		// 恢复路径的题库配置与 scheduled 同语义：触发源是 schedule 时冻结该
		// schedule 行的配置，否则回落系统账户的 policy 行配置；NULL 一律归一
		// 为空（不执行题库家族）。租约秒数同步冻结进 payload（契约统一）。
		// 档位与探针集版本随 2026-12-18 单档契约退役（设计 §5.2）。
		payload, err := json.Marshal(ScheduledPayload{SystemAccountID: row.systemID, ActorSystemAccountID: row.systemID, TargetType: "account", TargetID: row.accountID, Model: row.model, ProviderCode: row.provider, Threshold: row.threshold, PenaltyAction: "quality_isolate", ConfigRevision: strconv.Itoa(row.configRevision), DispatchRevision: int64(row.dispatchRevision), SourceConfigRevision: strconv.Itoa(row.sourceConfigRevision), SourceDispatchRevision: int64(row.sourceDispatchRevision), PolicyRevision: strconv.Itoa(row.policyRevision), IdentityKey: row.systemID + ":" + row.accountID + ":" + row.model, ScheduleID: row.scheduleID, OwnerID: claimOwner, EnforcementID: row.enforcementID, Generation: row.generation, RecoveryIntervalMinutes: row.interval, CustomQuestionIds: qualityCustomQuestionIds(row.customQuestionIds), LeaseSeconds: int64(lease / time.Second)})
		if err != nil {
			return nil, err
		}
		task := ScheduleTask{ID: "recovery:" + row.accountID + ":" + row.enforcementID + ":" + strconv.Itoa(row.generation), Kind: SchedulerQualityRecovery, OwnerID: s.OwnerID, Payload: payload}
		s.recordLeaseToken(task, claimOwner, now.Add(lease), now)
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func scheduleLeaseKey(scheduleID, owner string) string {
	return "schedule:" + scheduleID + ":" + owner
}

func scheduleTaskLeaseKey(task ScheduleTask) string {
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return task.ID
	}
	if payload.EnforcementID != "" {
		return "recovery:" + payload.TargetID + ":" + payload.EnforcementID + ":" + strconv.Itoa(payload.Generation) + ":" + payload.OwnerID
	}
	if payload.ScheduleID != "" {
		return scheduleLeaseKey(payload.ScheduleID, payload.OwnerID)
	}
	return task.ID + ":" + payload.OwnerID
}

func (s *BusinessSchedulerSource) recordLeaseToken(task ScheduleTask, owner string, expiresAt, now time.Time) {
	if s == nil {
		return
	}
	key := scheduleTaskLeaseKey(task)
	now = now.UTC()
	s.mu.Lock()
	if s.tokens == nil {
		s.tokens = make(map[string]schedulerLeaseToken)
	}
	// Lazy eviction: a token that has not been claimed or renewed for two full
	// effective lease windows cannot belong to a live run. Pruning here keeps
	// the map bounded even when an early validation failure never reaches a
	// terminal Forget.
	staleAfter := 2 * s.EffectiveLease()
	for tokenKey, token := range s.tokens {
		if now.Sub(token.recordedAt) > staleAfter {
			delete(s.tokens, tokenKey)
		}
	}
	s.tokens[key] = schedulerLeaseToken{owner: owner, expiresAt: expiresAt.UTC(), recordedAt: now}
	s.mu.Unlock()
}

func (s *BusinessSchedulerSource) leaseTokenExpiry(task ScheduleTask) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	key := scheduleTaskLeaseKey(task)
	s.mu.Lock()
	defer s.mu.Unlock()
	token, ok := s.tokens[key]
	return token.expiresAt, ok
}

// ForgetLease removes the local token for a task after the durable settlement
// or owner-fenced release. It never touches the database.
func (s *BusinessSchedulerSource) ForgetLease(task ScheduleTask) {
	if s == nil {
		return
	}
	key := scheduleTaskLeaseKey(task)
	s.mu.Lock()
	delete(s.tokens, key)
	s.mu.Unlock()
}

// RenewLease extends one claimed row inside the current owner window. It
// deliberately does not check schedule revision: editing or pausing a schedule
// must not cancel an in-flight run within one renewal period. RowsAffected=0
// means the row was taken over or already expired (ErrLeaseLost); other errors
// are database failures and are returned unchanged.
func (s *BusinessSchedulerSource) RenewLease(ctx context.Context, task ScheduleTask, lease time.Duration, now time.Time) (time.Time, error) {
	if s == nil || s.Business == nil {
		return time.Time{}, errors.New("J3b Business scheduler lease renewal source is not initialized")
	}
	if lease <= 0 {
		return time.Time{}, errors.New("J3b scheduler lease renewal duration must be positive")
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return time.Time{}, fmt.Errorf("decode J3b lease renewal payload: %w", err)
	}
	owner := strings.TrimSpace(payload.OwnerID)
	if owner == "" {
		owner = strings.TrimSpace(s.OwnerID)
	}
	if owner == "" {
		return time.Time{}, errors.New("J3b lease renewal owner is unknown")
	}
	expiresAt := now.Add(lease).UTC()
	nowText := now.UTC().Format(time.RFC3339Nano)
	var res sql.Result
	var err error
	if payload.EnforcementID != "" {
		res, err = s.Business.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_quality_enforcements")+` SET recovery_lease_until=?,updated_at=? WHERE account_id=? AND enforcement_id=? AND generation=? AND recovery_lease_owner=? AND recovery_lease_until::timestamptz>?::timestamptz`), expiresAt.Format(time.RFC3339Nano), nowText, payload.TargetID, payload.EnforcementID, payload.Generation, owner, nowText)
	} else if payload.ScheduleID != "" {
		res, err = s.Business.ExecContext(ctx, s.bind(`UPDATE `+s.table(qualityScheduleTable(payload.ScheduleID))+` SET lease_until=?,updated_at=? WHERE id=? AND lease_owner=? AND lease_until::timestamptz>?::timestamptz`), expiresAt.Format(time.RFC3339Nano), nowText, payload.ScheduleID, owner, nowText)
	} else {
		return time.Time{}, errors.New("J3b lease renewal target is unknown")
	}
	if err != nil {
		return time.Time{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return time.Time{}, ErrLeaseLost
	}
	s.recordLeaseToken(task, owner, expiresAt, now)
	return expiresAt, nil
}

// ReleaseLease 实现 SchedulerLeaseReleaser（属主围栏释放，2026-12-07 第二次
// 裁决）：仅在本任务结算未落库（完成回写返回错误或任务 panic）后调用，
// 尽力清掉本次领取的本行业务租约，避免崩溃场景外的锁窗拖到自然到期。谓词
// 按 payload 中的 claim 级属主 token 围栏（<实例 OwnerID>#claim-<随机段>），
// 并带预期到期上界（lease_until/recovery_lease_until<=expectedLeaseUntil，
// 即 claim 时刻的本行租约到期时刻）作为附加防御；恢复行另带 generation
// 谓词——新代次已重领的行不会被本代次任务误清；scheduled 行不带 revision
// 漂移谓词——revision 漂移正是要释放的场景。同属主后续重新领取的新任务
// 持有不同 claim token，旧任务释放不会误清；异属主租约同样由 token 拦截。
// 不改 next_run_at / recovery_due_at：结算未落库意味着本轮结果作废，行按
// 既有周期由后续轮次重跑。
func (s *BusinessSchedulerSource) ReleaseLease(ctx context.Context, task ScheduleTask, expectedLeaseUntil time.Time) error {
	if s == nil || s.Business == nil {
		return errors.New("J3b Business scheduler lease release source is not initialized")
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return fmt.Errorf("decode J3b lease release payload: %w", err)
	}
	owner := strings.TrimSpace(payload.OwnerID)
	if owner == "" {
		return errors.New("J3b lease release owner is unknown")
	}
	bound := expectedLeaseUntil.UTC()
	if tokenExpiry, ok := s.leaseTokenExpiry(task); ok && tokenExpiry.After(bound) {
		bound = tokenExpiry
	}
	boundText := bound.Format(time.RFC3339Nano)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if payload.EnforcementID != "" {
		res, err := s.Business.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_quality_enforcements")+` SET recovery_lease_owner=NULL,recovery_lease_until=NULL,updated_at=? WHERE account_id=? AND enforcement_id=? AND generation=? AND recovery_lease_owner=? AND recovery_lease_until::timestamptz<=?::timestamptz`), now, payload.TargetID, payload.EnforcementID, payload.Generation, owner, boundText)
		if err != nil {
			return fmt.Errorf("release J3b recovery lease: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			slog.Info("J3b 恢复租约已按属主围栏释放", "accountId", payload.TargetID, "enforcementId", payload.EnforcementID, "generation", payload.Generation)
		}
		s.ForgetLease(task)
		return nil
	}
	if strings.TrimSpace(payload.ScheduleID) == "" {
		return errors.New("J3b lease release schedule is unknown")
	}
	res, err := s.Business.ExecContext(ctx, s.bind(`UPDATE `+s.table(qualityScheduleTable(payload.ScheduleID))+` SET lease_owner=NULL,lease_until=NULL,updated_at=? WHERE id=? AND lease_owner=? AND lease_until::timestamptz<=?::timestamptz`), now, payload.ScheduleID, owner, boundText)
	if err != nil {
		return fmt.Errorf("release J3b schedule lease: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		slog.Info("J3b 计划租约已按属主围栏释放", "scheduleId", payload.ScheduleID)
	}
	s.ForgetLease(task)
	return nil
}

func (s *BusinessSchedulerSource) CompleteScheduled(ctx context.Context, payload ScheduledPayload, result RunResult) error {
	return s.completeScheduledAt(ctx, payload, result, time.Now().UTC())
}

// completeScheduledAt 是 CompleteScheduled 的时钟注入入口：生产固定传
// time.Now().UTC()，PG 测试用固定时刻钉住整秒租约与带小数秒的完成时钟，
// 证明完成围栏按时间而非文本比较。完成谓词按 payload 的 claim 级属主 token
// 围栏：同属主旧任务完成不会覆盖新领取租约（返回 stale）。
//
// 连续计数与 next_run_at 在同一条 UPDATE 内落库（设计 §3.2/§7.1）：计数按
// 运行结果分类（increment/reset/unchanged），next_run_at 按选档规则推进——
// 待确认的不达标强制按活跃间隔，否则账户处于活跃期（last_used_at 晚于
// 当前时刻−活跃窗口，窗口取 10 分钟与活跃间隔的较大者）按活跃间隔，其余按
// 空闲间隔；账户行不存在或 last_used_at 为 NULL 时比较结果为 NULL 走 ELSE
// （空闲）；该列为文本、仅由真实网关流量按 RFC3339 写入，非法文本会使
// ::timestamptz 转换报错而不是落到 ELSE。三个候选时刻在 Go 侧按 RFC3339Nano
// 格式化后作参数传入。
func (s *BusinessSchedulerSource) completeScheduledAt(ctx context.Context, payload ScheduledPayload, result RunResult, now time.Time) error {
	if s == nil || s.Business == nil || strings.TrimSpace(payload.OwnerID) == "" || strings.TrimSpace(payload.ScheduleID) == "" || payload.ScheduleRevision < 1 || payload.ActiveIntervalMinutes < 1 || payload.IdleIntervalMinutes < 1 || payload.IdleIntervalMinutes < payload.ActiveIntervalMinutes || payload.PenaltyFailureThreshold < 1 || payload.PenaltyFailureThreshold > 5 || payload.ConsecutiveFailuresBefore < 0 {
		return errors.New("J3b schedule completion input is invalid")
	}
	if modelSchedule(payload.ScheduleID) {
		return s.completeTarget(ctx, payload, result, now)
	}
	status := result.Status
	if status != "completed" && status != "failed" && status != "canceled" {
		status = "failed"
	}
	now = now.UTC()
	settlement := scheduledFailureCountNext(result, payload.Threshold, payload.ConsecutiveFailuresBefore)
	nextActive := now.Add(time.Duration(payload.ActiveIntervalMinutes) * time.Minute).Format(time.RFC3339Nano)
	nextIdle := now.Add(time.Duration(payload.IdleIntervalMinutes) * time.Minute).Format(time.RFC3339Nano)
	// 活跃窗口随活跃间隔放大：窗口 = max(10 分钟, 活跃间隔)。
	activeSince := now.Add(-time.Duration(scheduleActiveWindowMinutes(payload.ActiveIntervalMinutes)) * time.Minute).UTC().Format(time.RFC3339Nano)
	nowText := now.Format(time.RFC3339Nano)
	res, err := s.Business.ExecContext(ctx, s.bind(`UPDATE `+s.table("model_quality_schedules")+` mqs SET last_run_id=?,last_run_at=?,last_run_status=?,consecutive_failures=?,next_run_at=CASE WHEN ?::text='`+scheduleCountIncrement+`' THEN ?::text WHEN (SELECT a.last_used_at::timestamptz FROM `+s.table("accounts")+` a WHERE a.id=mqs.account_id) > ?::timestamptz THEN ?::text ELSE ?::text END,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE mqs.id=? AND mqs.revision=? AND mqs.lease_owner=? AND mqs.lease_until::timestamptz>?::timestamptz`), nullable(result.RunID), nowText, status, settlement.next, settlement.class, nextActive, activeSince, nextActive, nextIdle, nowText, payload.ScheduleID, payload.ScheduleRevision, payload.OwnerID, nowText)
	if err != nil {
		return fmt.Errorf("complete J3b schedule: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("J3b schedule completion lease is stale")
	}
	s.ForgetLeaseKey(scheduleLeaseKey(payload.ScheduleID, payload.OwnerID))
	return nil
}

func (s *BusinessSchedulerSource) ForgetLeaseKey(key string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.tokens, key)
	s.mu.Unlock()
}

// TriggerKindScheduleNow 是"计划立即执行"运行在 model_check_runs 里的
// trigger_kind 值：运行仍归属该计划（schedule_id 指向计划行），由用户即时
// 受理触发。受理即领取计划行租约（<实例 OwnerID>#runnow-<随机段>，与定时
// 检查共用计划行租约并互斥，设计 §7.1），执行期续租，完成回写按 claim
// token + 未过期租约围栏并同语句清空租约。
const TriggerKindScheduleNow = "schedule_now"

// scheduleRunNowSnapshotColumns 是受理快照的列集：ScheduleForRunNow 的预读
// SELECT 与 AcquireScheduleForRunNow 的 RETURNING 共用同一列序，配
// scanScheduleRunNowRow 扫描。
const scheduleRunNowSnapshotColumns = `mqs.id,mqs.system_account_id,mqs.account_id,mqs.model,mqs.penalty_threshold,mqs.penalty_action,mqs.active_interval_minutes,mqs.idle_interval_minutes,mqs.penalty_failure_threshold,mqs.consecutive_failures,mqs.recovery_interval_minutes,mqs.revision,mqs.enabled,mqs.custom_question_ids,mqs.lease_until,mqs.lease_owner,COALESCE(a.connection_driver_code,''),a.config_revision,a.dispatch_revision`

// scanScheduleRunNowRow 按 scheduleRunNowSnapshotColumns 的列序扫描一行受理
// 快照（预读 SELECT 与领取 RETURNING 共用）。
func scanScheduleRunNowRow(scan func(dest ...any) error) (ScheduleRunNowSnapshot, error) {
	return scanScheduleSnapshot(scan, false)
}

func scanScheduleSnapshot(scan func(dest ...any) error, model bool, extra ...any) (ScheduleRunNowSnapshot, error) {
	var snap ScheduleRunNowSnapshot
	var enabled int
	var customQuestionIds sql.NullString
	var leaseUntil sql.NullString
	var leaseOwner sql.NullString
	var enforced int
	fields := []any{&snap.ScheduleID, &snap.SystemAccountID, &snap.AccountID, &snap.Model, &snap.Threshold, &snap.PenaltyAction, &snap.ActiveIntervalMinutes, &snap.IdleIntervalMinutes, &snap.PenaltyFailureThreshold, &snap.ConsecutiveFailuresBefore, &snap.RecoveryIntervalMinutes, &snap.Revision, &enabled, &customQuestionIds, &leaseUntil, &leaseOwner, &snap.ProviderCode, &snap.ConfigRevision, &snap.DispatchRevision}
	if model {
		fields = append(fields, &snap.QualityProtocol, &enforced, &snap.Generation, &snap.PolicyRevision)
	}
	if err := scan(append(fields, extra...)...); err != nil {
		return ScheduleRunNowSnapshot{}, err
	}
	snap.TargetRecovery = enforced == 1
	snap.Enabled = enabled == 1
	snap.CustomQuestionIds = qualityCustomQuestionIds(customQuestionIds)
	if leaseUntil.Valid {
		snap.LeaseUntil = leaseUntil.String
	}
	if leaseOwner.Valid {
		snap.LeaseOwner = leaseOwner.String
	}
	return snap, nil
}

// ScheduleRunNowSnapshot 是受理瞬间从计划行（连同账户行）冻结的现值快照：
// 执行期内的计划编辑不再影响本次运行，完成回写按快照 revision + claim
// token + 未过期租约围栏。档位与超时处罚开关随 2026-12-18 单档契约退役
// （设计 §5.2），快照不再携带；2026-12-22 两档间隔契约（设计 §7.1）：两档
// 间隔、次数阈值与进入前连续计数随受理冻结，完成回写按同一选档规则推进并
// 结算计数。租约字段（设计 §7.1 计划立即执行的租约互斥）：LeaseOwner 是
// 预读时行上现有租约持有者，只用于 already_running 分类文案；ClaimOwner 是
// 本次领取写入的 claim 级 run-now 属主 token（仅领取成功的快照非空），
// LeaseSeconds 是本次领取写入的租约秒数（EffectiveLease() 冻结），两者由
// execute 独占用于续租、完成围栏与释放。
type ScheduleRunNowSnapshot struct {
	QualityProtocol                        string
	shadowedByLegacy                       bool
	TargetRecovery                         bool
	Generation, PolicyRevision             int
	ScheduleID, SystemAccountID, AccountID string
	Model, PenaltyAction                   string
	Threshold                              int
	ActiveIntervalMinutes                  int
	IdleIntervalMinutes                    int
	PenaltyFailureThreshold                int
	ConsecutiveFailuresBefore              int
	RecoveryIntervalMinutes                int
	Revision                               int
	Enabled                                bool
	CustomQuestionIds                      []string
	LeaseUntil                             string
	LeaseOwner                             string
	ClaimOwner                             string
	LeaseSeconds                           int64
	ProviderCode                           string
	ConfigRevision, DispatchRevision       int
}

// ScheduleForRunNow 读取计划行现值（join 账户行取 revision/供应商，并读取
// 行上现有租约属主供 already_running 分类）。账户已删除或计划不属于该系统
// 账户时返回 found=false（受理侧映射为 not_found）。
func (s *BusinessSchedulerSource) ScheduleForRunNow(ctx context.Context, systemID, scheduleID string) (ScheduleRunNowSnapshot, bool, error) {
	if s == nil || s.Business == nil || strings.TrimSpace(systemID) == "" || strings.TrimSpace(scheduleID) == "" {
		return ScheduleRunNowSnapshot{}, false, errors.New("J3b run-now schedule lookup input is invalid")
	}
	cols, filter := scheduleRunNowSnapshotColumns, ""
	var shadowed bool
	var extra []any
	if modelSchedule(scheduleID) {
		cols, filter = targetSnapshotColumns+","+shadowedTargetSQL, " AND mqs.deleted_at IS NULL "
		extra = []any{&shadowed}
	}
	row := s.Business.QueryRowContext(ctx, s.bind(`SELECT `+cols+` FROM `+s.table(qualityScheduleTable(scheduleID))+` mqs JOIN `+s.table("accounts")+` a ON a.id=mqs.account_id AND a.deleted_at IS NULL `+filter+` WHERE mqs.id=? AND mqs.system_account_id=?`), scheduleID, systemID)
	snap, err := scanScheduleSnapshot(row.Scan, modelSchedule(scheduleID), extra...)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduleRunNowSnapshot{}, false, nil
	}
	if err != nil {
		return ScheduleRunNowSnapshot{}, false, fmt.Errorf("read J3b run-now schedule: %w", err)
	}
	snap.shadowedByLegacy = shadowed
	return snap, true, nil
}

// AcquireScheduleForRunNow 以单条原子 UPDATE … RETURNING 领取计划行租约并
// 取回受理快照（设计 §7.1「计划立即执行的租约互斥」受理步骤③）。领取谓词：
// id、system_account_id、调用方携带的预读快照 revision（始终取快照值）与
// 租约空闲（lease_until IS NULL 或已到期，::timestamptz 比较），账户行未删
// 除；写入 claim 级 run-now 属主 token、EffectiveLease() 租约与 updated_at，
// 时钟与文本格式同 claimSchedules（Go 时钟 UTC、RFC3339Nano）。行不存在或
// 任一谓词不满足（租约被他方持有、revision 漂移、账户已删除）返回
// found=false。领取即快照：RETURNING 取同一行版本，两档间隔、次数阈值、
// 进入前计数与 revision 不存在跨语句漂移。
func (s *BusinessSchedulerSource) AcquireScheduleForRunNow(ctx context.Context, systemID, scheduleID string, revision int, claimOwner string, now time.Time) (ScheduleRunNowSnapshot, bool, error) {
	if s == nil || s.Business == nil || strings.TrimSpace(systemID) == "" || strings.TrimSpace(scheduleID) == "" || revision < 1 || strings.TrimSpace(claimOwner) == "" || now.IsZero() {
		return ScheduleRunNowSnapshot{}, false, errors.New("J3b run-now schedule lease acquisition input is invalid")
	}
	now = now.UTC()
	nowText := now.Format(time.RFC3339Nano)
	lease := s.EffectiveLease()
	untilText := now.Add(lease).Format(time.RFC3339Nano)
	cols, filter := scheduleRunNowSnapshotColumns, ""
	if modelSchedule(scheduleID) {
		cols, filter = targetSnapshotColumns, " AND mqs.deleted_at IS NULL AND NOT "+shadowedTargetSQL+" "
	}
	row := s.Business.QueryRowContext(ctx, s.bind(`UPDATE `+s.table(qualityScheduleTable(scheduleID))+` mqs SET lease_owner=?,lease_until=?,updated_at=? FROM `+s.table("accounts")+` a WHERE mqs.account_id=a.id AND a.deleted_at IS NULL `+filter+` AND mqs.id=? AND mqs.system_account_id=? AND mqs.revision=? AND (mqs.lease_until IS NULL OR mqs.lease_until::timestamptz<=?::timestamptz) RETURNING `+cols), claimOwner, untilText, nowText, scheduleID, systemID, revision, nowText)
	snap, err := scanScheduleSnapshot(row.Scan, modelSchedule(scheduleID))
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduleRunNowSnapshot{}, false, nil
	}
	if err != nil {
		return ScheduleRunNowSnapshot{}, false, fmt.Errorf("acquire J3b run-now schedule lease: %w", err)
	}
	// 领取后的行上租约即本次 token；LeaseOwner/ClaimOwner/LeaseSeconds 供
	// acceptOnce 记录内存租约 token、execute 续租与完成围栏使用。
	snap.LeaseOwner = claimOwner
	snap.ClaimOwner = claimOwner
	snap.LeaseSeconds = int64(lease / time.Second)
	return snap, true, nil
}

// AccountRecoveryLeaseActive 报告该账户是否存在未到期的 active 恢复租约
// （恢复调度正在执行恢复探针）。run-now 受理必须与它互斥。
func (s *BusinessSchedulerSource) AccountRecoveryLeaseActive(ctx context.Context, accountID string, now time.Time) (bool, error) {
	if s == nil || s.Business == nil || strings.TrimSpace(accountID) == "" {
		return false, errors.New("J3b run-now recovery lease lookup input is invalid")
	}
	var one int
	err := s.Business.QueryRowContext(ctx, s.bind(`SELECT 1 FROM `+s.table("account_quality_enforcements")+` WHERE account_id=? AND state='active' AND recovery_lease_until IS NOT NULL AND recovery_lease_until::timestamptz>?::timestamptz LIMIT 1`), accountID, now.UTC().Format(time.RFC3339Nano)).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read J3b run-now recovery lease: %w", err)
	}
	return true, nil
}

// ErrRunNowCompletionFenced 表示 run-now 完成回写被围栏拒绝（0 行）：计划
// revision 漂移（执行期间计划被编辑）、行已不存在，或计划行租约不再属于
// 本次领取（过期 / 被他方接管）。回写跳过，不覆盖新状态；租约随后按属主
// 围栏尽力释放（异属主租约不会被误清）。
var ErrRunNowCompletionFenced = errors.New("J3b run-now completion revision or lease is stale")

// ScheduleRunNowSettlement 是 run-now 完成回写的连续计数结算输入（设计
// §3.2/§7.2.1）：class 为 scheduledFailureCountNext 的分类结果，next 为
// consecutive_failures 的新值（unchanged 时为受理快照冻结的进入前值）。
type ScheduleRunNowSettlement struct {
	targetData any
	Class      string
	Next       int
}

// CompleteRunNow 写回 run-now 的 last_run_* 终值并结算连续计数：已启用计划
// 推进 next_run_at（与定时完成回写同一条选档 CASE：待确认的不达标取活跃
// 间隔，否则账户活跃期取活跃间隔、其余取空闲间隔），已暂停计划不改
// next_run_at 但仍回写计数。回写在 revision CAS 之外同时按本次领取写入的
// claim 级属主 token 与未过期租约围栏（lease_until 比较时刻=completedAt，
// 与 completeScheduledAt 同一做法），并在同一条 UPDATE 内清空 lease_owner /
// lease_until——成功即完成"结算 + 清锁"；0 行（revision 漂移、行已不存在
// 或租约不再属于本次领取）返回 ErrRunNowCompletionFenced。
func (s *BusinessSchedulerSource) CompleteRunNow(ctx context.Context, scheduleID string, revision int, enabled bool, activeMinutes, idleMinutes int, settlement ScheduleRunNowSettlement, runID, status string, completedAt time.Time, claimOwner string) error {
	if s == nil || s.Business == nil || strings.TrimSpace(scheduleID) == "" || revision < 1 || activeMinutes < 1 || idleMinutes < 1 || idleMinutes < activeMinutes || completedAt.IsZero() || strings.TrimSpace(claimOwner) == "" {
		return errors.New("J3b run-now completion input is invalid")
	}
	if settlement.Class != scheduleCountIncrement && settlement.Class != scheduleCountReset && settlement.Class != scheduleCountUnchanged {
		return errors.New("J3b run-now completion count class is invalid")
	}
	if settlement.Next < 0 {
		return errors.New("J3b run-now completion count value is invalid")
	}
	if status != "completed" && status != "failed" && status != "canceled" {
		status = "failed"
	}
	now := completedAt.UTC()
	nowText := now.Format(time.RFC3339Nano)
	var query string
	var args []any
	if enabled {
		nextActive := now.Add(time.Duration(activeMinutes) * time.Minute).Format(time.RFC3339Nano)
		nextIdle := now.Add(time.Duration(idleMinutes) * time.Minute).Format(time.RFC3339Nano)
		activeSince := now.Add(-time.Duration(scheduleActiveWindowMinutes(activeMinutes)) * time.Minute).UTC().Format(time.RFC3339Nano)
		query = `UPDATE ` + s.table("model_quality_schedules") + ` mqs SET last_run_id=?,last_run_at=?,last_run_status=?,consecutive_failures=?,next_run_at=CASE WHEN ?::text='` + scheduleCountIncrement + `' THEN ?::text WHEN (SELECT a.last_used_at::timestamptz FROM ` + s.table("accounts") + ` a WHERE a.id=mqs.account_id) > ?::timestamptz THEN ?::text ELSE ?::text END,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE mqs.id=? AND mqs.revision=? AND mqs.lease_owner=? AND mqs.lease_until::timestamptz>?::timestamptz`
		args = []any{nullable(runID), nowText, status, settlement.Next, settlement.Class, nextActive, activeSince, nextActive, nextIdle, nowText, scheduleID, revision, claimOwner, nowText}
	} else {
		query = `UPDATE ` + s.table("model_quality_schedules") + ` mqs SET last_run_id=?,last_run_at=?,last_run_status=?,consecutive_failures=?,lease_owner=NULL,lease_until=NULL,updated_at=? WHERE mqs.id=? AND mqs.revision=? AND mqs.lease_owner=? AND mqs.lease_until::timestamptz>?::timestamptz`
		args = []any{nullable(runID), nowText, status, settlement.Next, nowText, scheduleID, revision, claimOwner, nowText}
	}
	res, err := s.Business.ExecContext(ctx, s.bind(query), args...)
	if err != nil {
		return fmt.Errorf("complete J3b run-now schedule: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrRunNowCompletionFenced
	}
	return nil
}

func (s *BusinessSchedulerSource) table(name string) string {
	return "juhe_business." + name
}
func (s *BusinessSchedulerSource) bind(text string) string {
	var b strings.Builder
	index := 0
	for _, r := range text {
		if r == '?' {
			index++
			fmt.Fprintf(&b, "$%d", index)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// probeSetForProfile 已随快速/深度双档退役（2026-12-18 单档契约，设计 §5.2）：
// 探针集版本恒取 modelcheckprotocol.ProbeSetVersion 单常量，执行期不再按档位
// 选择，也不再读取存量 payload 冻结的旧值。

var _ SchedulerSource = (*BusinessSchedulerSource)(nil)
var _ SchedulerLifecycle = (*BusinessSchedulerSource)(nil)

// ---------------------------------------------------------------------------
// 计划立即执行（run-now，D3/D4）
// ---------------------------------------------------------------------------

// run-now 受理结果状态机：单条接口把 not_found/stale_revision/already_running
// 分别映射为 404/409（版本过期）/409（冲突）；批量接口恒 200 逐条透出。
const (
	ScheduleRunNowStarted        = "started"
	ScheduleRunNowAlreadyRunning = "already_running"
	ScheduleRunNowNotFound       = "not_found"
	ScheduleRunNowStaleRevision  = "stale_revision"
	ScheduleRunNowInvalid        = "invalid"
)

// scheduleRunNowIdempotencyTTL 是 (scheduleId, requestId) 幂等记录的保留
// 窗口：窗口内同键重放返回上次受理结果。进程内实现，重启丢失可接受。
const scheduleRunNowIdempotencyTTL = 10 * time.Minute

// scheduleRunNowRequestIDMax 约束 requestId 长度，防止无限键注入进程内缓存。
const scheduleRunNowRequestIDMax = 128

// ScheduleRunNowOutcome 是一次受理的可观察结果（单条响应体 / 批量条目共用）。
type ScheduleRunNowOutcome struct {
	ScheduleID string
	Accepted   bool
	Status     string
	RunID      *string
	Message    string
	// Active 是 already_running 冲突时的在跑摘要（单条 409 载荷用），可为 nil。
	Active *modelcheckactive.Summary
}

// ScheduleRunNowService 受理"计划立即执行"并异步执行（D3 + 设计 §7.1
// 「计划立即执行的租约互斥」）：
// 受理 = 幂等回放 -> 计划现值快照 -> revision 校验 -> 租约/恢复租约/进程内
// 互斥检查 -> 原子领取计划行租约（与定时检查共用、互斥；领取即快照）->
// 占住 modelcheckactive 的 target 槽（与手动检测互斥；不占 actor 槽，批量
// 自锁）。
// 执行 = context.Background()+预算内 goroutine：持有租约续租、构建、运行、
// 完成回写（revision + claim token + 未过期租约围栏、同语句清空租约、暂停
// 计划不改 next_run_at）、达标恢复该计划造成的处罚（D4）。
type ScheduleRunNowService struct {
	Source  *BusinessSchedulerSource
	Runtime SchedulerRunner
	// Build 把受理快照解析为完整 RunRequest（Resolve 语义 + revision 栅栏），
	// 由组合根注入（与调度 Build 同源）。
	Build func(context.Context, ScheduleRunNowSnapshot) (RunRequest, error)
	// Restore 是 D4 恢复端口；nil 表示该部署不启用立即复测恢复。
	Restore SchedulePenaltyRestorer
	// Store 提供 CreateFailedRun（构建失败可查记录）与 MergeRunQualityDecision
	// （恢复结果回写）；nil 时相应增强关闭，核心受理/执行不受影响。
	Store  *Store
	Active *modelcheckactive.Registry
	Now    func() time.Time
	// RunIDWait 是单条受理等待 OnStarted 回调拿 runId 的窗口；0 用默认 3s。
	RunIDWait time.Duration

	idempotency sync.Map // scheduleID + "\x1f" + requestID -> scheduleRunNowIdempotencyEntry
	mu          sync.Mutex
	inflight    map[string]string // scheduleID -> accountID
}

type scheduleRunNowIdempotencyEntry struct {
	outcome   ScheduleRunNowOutcome
	expiresAt time.Time
}

// SchedulePenaltyRestorer 是 D4 恢复端口；*BusinessRecoveryApplier 实现它。
type SchedulePenaltyRestorer interface {
	RestoreSchedulePenalties(context.Context, SchedulePenaltyRestoreInput) (SchedulePenaltyRestoreOutcome, error)
}

func (s *ScheduleRunNowService) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *ScheduleRunNowService) initialized() bool {
	return s != nil && s.Source != nil && s.Runtime != nil && s.Build != nil && s.Active != nil
}

func scheduleRunNowTargetKey(accountID string) string {
	return "model-check-target:account:" + strings.TrimSpace(accountID)
}

// RunNow 受理单条立即执行：等待至多 RunIDWait 拿 runId（拿不到返回 null）。
func (s *ScheduleRunNowService) RunNow(ctx context.Context, systemID, scheduleID string, revision *int, requestID string) (ScheduleRunNowOutcome, error) {
	if !s.initialized() {
		return ScheduleRunNowOutcome{}, errors.New("J3b run-now service is not initialized")
	}
	runID := make(chan string, 1)
	outcome, err := s.accept(ctx, systemID, scheduleID, revision, requestID, runID)
	if err != nil || !outcome.Accepted {
		return outcome, err
	}
	wait := s.RunIDWait
	if wait <= 0 {
		wait = 3 * time.Second
	}
	select {
	case id := <-runID:
		outcome.RunID = &id
	case <-time.After(wait):
	}
	s.rememberRequest(scheduleRunNowIdempotencyKey(outcome.ScheduleID, requestID), outcome, s.now(), true)
	return outcome, nil
}

// RunNowBatch 受理批量立即执行：逐条独立受理互不影响，共享一个短暂的
// runId 收集窗口后统一返回（未取得的条目 runId=null，合法）。
func (s *ScheduleRunNowService) RunNowBatch(ctx context.Context, systemID string, items []ScheduleRunNowBatchCommand) ([]ScheduleRunNowOutcome, error) {
	if !s.initialized() {
		return nil, errors.New("J3b run-now service is not initialized")
	}
	results := make([]ScheduleRunNowOutcome, 0, len(items))
	channels := make([]chan string, 0, len(items))
	index := make([]int, 0, len(items))
	for _, item := range items {
		runID := make(chan string, 1)
		outcome, err := s.accept(ctx, systemID, item.ScheduleID, item.Revision, item.RequestID, runID)
		if err != nil {
			return nil, err
		}
		results = append(results, outcome)
		if outcome.Accepted {
			channels = append(channels, runID)
			index = append(index, len(results)-1)
		}
	}
	if len(channels) > 0 {
		deadline := time.After(time.Second)
	collect:
		for {
			for i, ch := range channels {
				if ch == nil {
					continue
				}
				select {
				case id := <-ch:
					results[index[i]].RunID = &id
					channels[i] = nil
				default:
				}
			}
			pending := false
			for _, ch := range channels {
				if ch != nil {
					pending = true
					break
				}
			}
			if !pending {
				break collect
			}
			select {
			case <-deadline:
				break collect
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	now := s.now()
	for i, item := range items {
		s.rememberRequest(scheduleRunNowIdempotencyKey(results[i].ScheduleID, item.RequestID), results[i], now, true)
	}
	return results, nil
}

// ScheduleRunNowBatchCommand 是批量受理的单条输入。
type ScheduleRunNowBatchCommand struct {
	ScheduleID string
	Revision   *int
	RequestID  string
}

func scheduleRunNowIdempotencyKey(scheduleID, requestID string) string {
	return strings.TrimSpace(scheduleID) + "\x1f" + strings.TrimSpace(requestID)
}

// rememberRequest 写幂等缓存；update=true 时允许覆盖同键（accept 已记录
// 最终结果，RunNow/RunNowBatch 拿到 runId 后再覆盖为带 runId 的终值）。
func (s *ScheduleRunNowService) rememberRequest(key string, outcome ScheduleRunNowOutcome, now time.Time, update bool) {
	if key == "" || strings.HasSuffix(key, "\x1f") {
		return
	}
	if !update {
		if _, loaded := s.idempotency.LoadOrStore(key, &scheduleRunNowIdempotencyEntry{outcome: outcome, expiresAt: now.Add(scheduleRunNowIdempotencyTTL)}); loaded {
			return
		}
	} else {
		s.idempotency.Store(key, &scheduleRunNowIdempotencyEntry{outcome: outcome, expiresAt: now.Add(scheduleRunNowIdempotencyTTL)})
	}
	s.pruneIdempotency(now)
}

func (s *ScheduleRunNowService) recallRequest(key string, now time.Time) (ScheduleRunNowOutcome, bool) {
	if key == "" || strings.HasSuffix(key, "\x1f") {
		return ScheduleRunNowOutcome{}, false
	}
	value, ok := s.idempotency.Load(key)
	if !ok {
		return ScheduleRunNowOutcome{}, false
	}
	entry, ok := value.(*scheduleRunNowIdempotencyEntry)
	if !ok || now.After(entry.expiresAt) {
		s.idempotency.Delete(key)
		return ScheduleRunNowOutcome{}, false
	}
	return entry.outcome, true
}

func (s *ScheduleRunNowService) pruneIdempotency(now time.Time) {
	s.idempotency.Range(func(key, value any) bool {
		if entry, ok := value.(*scheduleRunNowIdempotencyEntry); ok && now.After(entry.expiresAt) {
			s.idempotency.Delete(key)
		}
		return true
	})
}

// accept 执行单条受理流程并落幂等缓存：runID 是缓冲 1 的 OnStarted 通道
// （受理失败时不消耗）。幂等缓存只记录**最终结果**（受理或拒绝都记录，
// 重放返回相同结果）；同键并发重放的去重由 inflight 表承担（同计划在途
// -> already_running）。返回的 outcome 已包含 HTTP 映射所需的全部信息。
func (s *ScheduleRunNowService) accept(ctx context.Context, systemID, scheduleID string, revision *int, requestID string, runID chan string) (ScheduleRunNowOutcome, error) {
	outcome, err := s.acceptOnce(ctx, systemID, scheduleID, revision, requestID, runID)
	if err == nil && strings.TrimSpace(requestID) != "" {
		s.rememberRequest(scheduleRunNowIdempotencyKey(outcome.ScheduleID, strings.TrimSpace(requestID)), outcome, s.now(), true)
	}
	return outcome, err
}

// acceptOnce 是受理的判定主体（不含幂等落缓存），按设计 §7.1 固定顺序：
// ① 预读快照早期分类（领取之前不持有租约）→ ② 恢复租约 / 进程内 Active
// 槽 / 在途登记检查 → ③ 单条原子 UPDATE 领取计划行租约（独立短超时上下文，
// 不随 HTTP 请求取消）→ ④ Active 槽 TryStart。任何拒绝路径直接返回终态
// outcome；领取之后只有三种归宿（0 行重新分类 / 语句出错尽力释放 / 成功后
// 由 execute 独占结算与释放），清理义务穷尽。
func (s *ScheduleRunNowService) acceptOnce(ctx context.Context, systemID, scheduleID string, revision *int, requestID string, runID chan string) (ScheduleRunNowOutcome, error) {
	const overlapMessage = "当前检查协议与账户级计划重合，请使用原账户级计划"
	scheduleID = strings.TrimSpace(scheduleID)
	requestID = strings.TrimSpace(requestID)
	now := s.now()
	if scheduleID == "" {
		return ScheduleRunNowOutcome{ScheduleID: scheduleID, Status: ScheduleRunNowInvalid, Message: "scheduleId 不能为空"}, nil
	}
	if len(requestID) > scheduleRunNowRequestIDMax {
		return ScheduleRunNowOutcome{ScheduleID: scheduleID, Status: ScheduleRunNowInvalid, Message: "requestId 过长"}, nil
	}
	if revision != nil && *revision < 1 {
		return ScheduleRunNowOutcome{ScheduleID: scheduleID, Status: ScheduleRunNowInvalid, Message: "revision 无效"}, nil
	}
	outcome := ScheduleRunNowOutcome{ScheduleID: scheduleID}
	if requestID != "" {
		if cached, ok := s.recallRequest(scheduleRunNowIdempotencyKey(scheduleID, requestID), now); ok {
			cached.ScheduleID = scheduleID
			return cached, nil
		}
	}
	// ① 预读快照早期分类：不存在 / revision 漂移 / 租约在期（文案按行上
	// 租约属主区分 run-now 与定时检查）。
	snapshot, found, err := s.Source.ScheduleForRunNow(ctx, strings.TrimSpace(systemID), scheduleID)
	if err != nil {
		return outcome, err
	}
	if !found {
		outcome.Status, outcome.Message = ScheduleRunNowNotFound, "定时检查配置不存在"
		return outcome, nil
	}
	if revision != nil && *revision != snapshot.Revision {
		outcome.Status, outcome.Message = ScheduleRunNowStaleRevision, "定时检查配置已变化，请刷新后重试"
		return outcome, nil
	}
	if snapshot.shadowedByLegacy {
		outcome.Status, outcome.Message = ScheduleRunNowInvalid, overlapMessage
		return outcome, nil
	}
	if until, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(snapshot.LeaseUntil)); parseErr == nil && until.After(now) {
		outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, runNowLeaseBusyMessage(snapshot.LeaseOwner)
		return outcome, nil
	}
	// ② 账户恢复租约 → Active 槽 → 在途登记（任一拒绝直接 already_running）。
	activeLease, err := s.Source.AccountRecoveryLeaseActive(ctx, snapshot.AccountID, now)
	if err != nil {
		return outcome, err
	}
	if activeLease {
		outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, "该账户正在执行恢复检测"
		return outcome, nil
	}
	slotID := snapshot.AccountID
	if modelSchedule(snapshot.ScheduleID) {
		slotID = snapshot.ScheduleID
	}
	targetKey := scheduleRunNowTargetKey(slotID)
	if summary, running := s.Active.Get(targetKey); running {
		outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, "该账户正在执行模型检测"
		outcome.Active = &summary
		return outcome, nil
	}
	if conflict := s.markInflight(snapshot.ScheduleID, slotID); conflict != "" {
		outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, "该计划立即执行正在运行中"
		if summary, running := s.Active.Get(targetKey); running {
			outcome.Active = &summary
		}
		return outcome, nil
	}
	// ③ 原子领取：独立短超时上下文，不随 HTTP 请求取消；claim token 预先生
	// 成，领取语句出错时按本次 token 尽力释放。领取成功立即记录内存租约
	// token（续租 / 属主释放的到期上界依赖它）。
	claimOwner := s.Source.newRunNowOwner()
	claimTask, _ := runNowLeaseTask(scheduleID, snapshot.Revision, claimOwner, int64(s.Source.EffectiveLease()/time.Second))
	claimCtx, claimCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	acquired, claimed, acquireErr := s.Source.AcquireScheduleForRunNow(claimCtx, strings.TrimSpace(systemID), scheduleID, snapshot.Revision, claimOwner, now)
	claimCancel()
	if acquireErr != nil {
		// 归宿三：领取语句自身出错——按本次 token 尽力释放（属主围栏，
		// 失败只记日志），清除在途登记后返回错误。
		runNowReleaseLeaseBestEffort(s.Source, claimTask, now, scheduleID)
		s.clearInflight(scheduleID)
		return outcome, acquireErr
	}
	if !claimed {
		// 归宿一：领取 0 行（租约被抢占 / revision 漂移 / 行被删 / 账户已删）
		// ——清除在途登记后回读现值按 ① 重新分类。
		s.clearInflight(scheduleID)
		current, found, readErr := s.Source.ScheduleForRunNow(ctx, strings.TrimSpace(systemID), scheduleID)
		if readErr != nil {
			return outcome, readErr
		}
		if !found {
			outcome.Status, outcome.Message = ScheduleRunNowNotFound, "定时检查配置不存在"
			return outcome, nil
		}
		if revision != nil && *revision != current.Revision {
			outcome.Status, outcome.Message = ScheduleRunNowStaleRevision, "定时检查配置已变化，请刷新后重试"
			return outcome, nil
		}
		if current.shadowedByLegacy {
			outcome.Status, outcome.Message = ScheduleRunNowInvalid, overlapMessage
			return outcome, nil
		}
		if until, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(current.LeaseUntil)); parseErr == nil && until.After(s.now()) {
			outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, runNowLeaseBusyMessage(current.LeaseOwner)
			return outcome, nil
		}
		// 租约恰在两条语句之间被释放：三类都不成立，按冲突提示刷新重试。
		outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, "该计划的检查状态已变化，请刷新后重试"
		return outcome, nil
	}
	lease := time.Duration(acquired.LeaseSeconds) * time.Second
	task, _ := runNowLeaseTask(acquired.ScheduleID, acquired.Revision, acquired.ClaimOwner, acquired.LeaseSeconds)
	s.Source.recordLeaseToken(task, acquired.ClaimOwner, now.Add(lease), now)
	// ④ 领取成功后只剩 Active 槽 TryStart 一步：失败则按属主围栏释放租约、
	// 清除在途登记后返回 already_running；成功即受理，由 execute 独占负责
	// 结算与释放。
	summary := modelcheckactive.Summary{TargetID: acquired.AccountID, Model: acquired.Model, Profile: "standard", StartedAt: now}
	handle, slotAcquired, current := s.Active.TryStart(ctx, targetKey, summary)
	if !slotAcquired {
		runNowReleaseLeaseBestEffort(s.Source, task, now, scheduleID)
		s.clearInflight(acquired.ScheduleID)
		outcome.Status, outcome.Message = ScheduleRunNowAlreadyRunning, "该账户正在执行模型检测"
		outcome.Active = &current
		return outcome, nil
	}
	outcome.Accepted = true
	outcome.Status = ScheduleRunNowStarted
	release := func() {
		handle.Finish()
		s.clearInflight(acquired.ScheduleID)
	}
	go s.execute(acquired, runID, release)
	return outcome, nil
}

// runNowLeaseBusyMessage 按计划行租约属主区分 already_running 文案：run-now
// 的 claim token 含 #runnow- 中缀，定时检查的 claim token 含 #claim- 中缀；
// 属主为空（夹具直插的在期租约等）按定时检查文案处理。
func runNowLeaseBusyMessage(leaseOwner string) string {
	if strings.Contains(leaseOwner, "#runnow-") {
		return "该计划立即执行正在运行中"
	}
	return "该计划的定时检查正在执行"
}

// runNowLeaseTask 为 run-now 合成续租 / 属主释放 / 完成围栏使用的计划行租约
// 任务：Kind 沿用 SchedulerScheduled（与定时任务共用 RenewLease /
// ReleaseLease 的 scheduled 臂），payload 只冻结围栏所需字段——RenewLease /
// ReleaseLease / scheduleTaskLeaseKey 只依赖 payload 的 ScheduleID 与
// OwnerID（claim 级 token）。task.ID 仅作日志 / 汇报标识，不参与围栏。
func runNowLeaseTask(scheduleID string, revision int, claimOwner string, leaseSeconds int64) (ScheduleTask, ScheduledPayload) {
	payload := ScheduledPayload{ScheduleID: scheduleID, OwnerID: claimOwner, ScheduleRevision: revision, LeaseSeconds: leaseSeconds}
	// payload 仅含字符串与整数字段，json.Marshal 不可能失败。
	encoded, _ := json.Marshal(payload)
	return ScheduleTask{ID: "run-now:" + scheduleID + ":" + strconv.Itoa(revision), Kind: SchedulerScheduled, OwnerID: claimOwner, Payload: encoded}, payload
}

// runNowReleaseLeaseBestEffort 是 run-now 侧的属主围栏尽力释放：与
// releaseLeaseBestEffort 同语义（独立后台超时上下文、payload 冻结租约作
// 到期上界、失败只记日志不上抛），失败日志额外携带 scheduleId 便于按计划
// 定位残留租约；属主围栏保证不会误清他人（含定时检查）的租约。
func runNowReleaseLeaseBestEffort(s *BusinessSchedulerSource, task ScheduleTask, executionStartedAt time.Time, scheduleID string) {
	if s == nil {
		return
	}
	var payload ScheduledPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil || payload.LeaseSeconds <= 0 {
		// 与 releaseLeaseBestEffort 的上界推导一致：payload 未冻结租约时由
		// 内存 lease token（claim/renew 最新到期值）提供上界。
		releaseLeaseBestEffort(s, task, executionStartedAt)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), schedulerLeaseReleaseTimeout)
	defer cancel()
	if err := s.ReleaseLease(ctx, task, executionStartedAt.Add(time.Duration(payload.LeaseSeconds)*time.Second)); err != nil {
		slog.Error("J3b run-now 属主围栏租约释放失败（等待租约自然到期）", "scheduleId", scheduleID, "err", err.Error())
	}
}

// markInflight 记录 schedule->account 在途映射；同计划或同账户已有在途时
// 返回冲突键（不记录）。
func (s *ScheduleRunNowService) markInflight(scheduleID, accountID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight == nil {
		s.inflight = map[string]string{}
	}
	if _, exists := s.inflight[scheduleID]; exists {
		return scheduleID
	}
	for key, account := range s.inflight {
		if account == accountID {
			return key
		}
	}
	s.inflight[scheduleID] = accountID
	return ""
}

func (s *ScheduleRunNowService) clearInflight(scheduleID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, scheduleID)
}

// execute 在独立 goroutine 中执行一次 run-now（持有租约，设计 §7.1「执行」）：
// 续租循环在 Build 之前启动（复用定时检查的续租循环与失败语义），构建（失败
// 落可查 failed run）-> 运行 -> 完成回写（revision + claim token + 未过期租约
// 围栏，同语句清空租约；暂停计划不改 next_run_at）-> 达标恢复（D4）-> 释放槽。
// 每次终态写之前先停止并等待续租退出，再结算；panic defer 同样先停续租。
// 生命周期不绑定 HTTP 请求，也不设 run 总预算：Build 与 Restore 各 30 秒，
// Runtime.Run 只受模型检测 §1.2 阶段预算约束；租约丢失 / 续租失败按定时检查
// 同口径取消 run（ErrLeaseLost / LeaseRenewalError 作为取消原因）。
func (s *ScheduleRunNowService) execute(snapshot ScheduleRunNowSnapshot, runID chan string, release func()) {
	runCtx, cancelRun := context.WithCancelCause(context.Background())
	defer cancelRun(nil)
	task, _ := runNowLeaseTask(snapshot.ScheduleID, snapshot.Revision, snapshot.ClaimOwner, snapshot.LeaseSeconds)
	// 执行开始时刻是属主围栏释放的到期上界锚点：领取先于执行，开始+冻结
	// 租约必然不早于行上真实 lease_until；续租推进后由内存 lease token
	// 抬高上界（ReleaseLease 内部取较大值）。
	executeStartedAt := time.Now().UTC()
	lease := time.Duration(snapshot.LeaseSeconds) * time.Second
	if lease <= 0 {
		lease = s.Source.EffectiveLease()
	}
	renewal := startSchedulerLeaseRenewal(runCtx, cancelRun, s.Source, task, lease)
	settled := false
	finalRunID, finalStatus := "", string(RunFailed)
	// panic / 构建失败路径按 unchanged 结算（设计 §3.2）：计数保持受理时
	// 冻结的进入前值，不因执行中断误清零或误累加。
	settlement := ScheduleRunNowSettlement{Class: scheduleCountUnchanged, Next: snapshot.ConsecutiveFailuresBefore}
	settle := func() {
		if settled {
			return
		}
		settled = true
		// 终态写之前先停止并等待续租退出（幂等）：避免释放/清锁后仍有续租
		// 把到期值推后。
		renewal.stopAndWait()
		s.settleRunNow(snapshot, task, executeStartedAt, finalRunID, finalStatus, settlement, runCtx)
		release()
	}
	defer func() { settle() }()
	// 兜底 panic 路径：safego 恢复后 settle 仍会执行，这里的 stopAndWait
	// 保证续租在任何结算之前已经退出（幂等）。
	defer renewal.stopAndWait()
	defer safego.Handle("modelcheckowner.ScheduleRunNowService.execute", func(recovered any) {
		slog.Error("J3b run-now 执行异常终止", "scheduleId", snapshot.ScheduleID, "panic", fmt.Sprint(recovered))
	})
	buildCtx, buildCancel := context.WithTimeout(runCtx, 30*time.Second)
	request, buildErr := s.Build(buildCtx, snapshot)
	buildCancel()
	if buildErr != nil {
		if s.Store != nil {
			recordCtx, recordCancel := context.WithTimeout(context.Background(), 10*time.Second)
			finishedAt := s.now()
			record := snapshot.failureRunRecord(newID("run"), buildErr)
			if err := s.Store.CreateFailedRun(recordCtx, record, "model_check_build_failed", buildErr.Error(), finishedAt); err != nil {
				slog.Error("J3b run-now 构建失败记录写入失败", "scheduleId", snapshot.ScheduleID, "err", err.Error())
			} else {
				finalRunID = record.ID
			}
			recordCancel()
		}
		finalStatus = string(RunFailed)
		slog.Warn("J3b run-now 构建失败", "scheduleId", snapshot.ScheduleID, "err", buildErr.Error())
		return
	}
	// 计划行现值覆盖（与调度 executor.Execute 同语义）：受理快照是本次
	// 执行的唯一事实来源，Build 只补目标解析结果（endpoint/revision 等）。
	// 档位与超时处罚开关随单档契约退役，不再回填请求。
	request.TriggerKind = TriggerKindScheduleNow
	request.ScheduleID = snapshot.ScheduleID
	request.ScheduleRevision = snapshot.Revision
	request.ScheduleLeaseOwner = snapshot.ClaimOwner
	request.QualityProtocol = snapshot.QualityProtocol
	request.TargetRecovery = snapshot.TargetRecovery
	request.SystemAccountID = snapshot.SystemAccountID
	request.ActorSystemAccountID = snapshot.SystemAccountID
	request.TargetType = "account"
	request.TargetID = snapshot.AccountID
	request.Model = snapshot.Model
	request.ProviderCode = snapshot.ProviderCode
	request.Threshold = snapshot.Threshold
	request.PenaltyAction = snapshot.PenaltyAction
	request.RecoveryIntervalMinutes = snapshot.RecoveryIntervalMinutes
	request.PolicyRevision = strconv.Itoa(snapshot.Revision)
	request.IdentityKey = snapshot.SystemAccountID + ":" + snapshot.AccountID + ":" + snapshot.Model
	if modelSchedule(snapshot.ScheduleID) {
		p := snapshot.targetPayload()
		request.IdentityKey = p.IdentityKey
		request.PolicyRevision = p.PolicyRevision
	}
	request.CustomQuestionIds = snapshot.CustomQuestionIds
	// 连续不达标确认输入随受理快照冻结传递（两档间隔契约，设计 §3.2）。
	request.PenaltyFailureThreshold = snapshot.PenaltyFailureThreshold
	request.ConsecutiveFailuresBefore = snapshot.ConsecutiveFailuresBefore
	request.OnStarted = func(id string) {
		select {
		case runID <- id:
		default:
		}
	}
	result, runErr := s.Runtime.Run(runCtx, request)
	finalStatus = string(RunFailed)
	if runErr == nil && (result.Status == string(RunCompleted) || result.Status == string(RunCanceled)) {
		finalStatus = result.Status
	}
	finalRunID = result.RunID
	// 运行结束后把分类结果交给结算：计数随完成回写落库（unchanged 时保持
	// 受理快照冻结的进入前值）。
	countClass := scheduledFailureCountNext(result, snapshot.Threshold, snapshot.ConsecutiveFailuresBefore)
	settlement = ScheduleRunNowSettlement{Class: countClass.class, Next: countClass.next, targetData: result.Data}
	finishedAt := s.now()
	// D4：仅 schedule_now 且完成的 run 走立即复测恢复；quick/full 的达标
	// 门槛复用调度恢复的同一判定。
	if !modelSchedule(snapshot.ScheduleID) && runErr == nil && result.Status == string(RunCompleted) && s.Restore != nil && runResultRecoveryEligible(result, snapshot.Threshold) {
		restoreCtx, restoreCancel := context.WithTimeout(runCtx, 30*time.Second)
		restore, restoreErr := s.Restore.RestoreSchedulePenalties(restoreCtx, SchedulePenaltyRestoreInput{AccountID: snapshot.AccountID, SystemAccountID: snapshot.SystemAccountID, ScheduleID: snapshot.ScheduleID, RunID: result.RunID, OccurredAt: finishedAt})
		restoreCancel()
		if restoreErr != nil {
			slog.Error("J3b run-now 处罚恢复执行失败", "scheduleId", snapshot.ScheduleID, "err", restoreErr.Error())
		}
		s.mergeRestoreDecision(result.RunID, restore, restoreErr)
	}
}

// settleRunNow 完成回写（持有租约侧的结算，设计 §7.1「执行」）：已启用计划
// 按选档规则推进 next_run_at（待确认的不达标取活跃间隔，否则按账户活跃期
// 选档），暂停计划保持 next_run_at 不变但仍回写连续计数；回写在 revision
// CAS 之外按 claim token + 未过期租约围栏，同语句清空 lease_owner /
// lease_until，成功后删除本地租约 token。回写 0 行（ErrRunNowCompletionFenced）
// 时按取消原因分三类记日志——租约丢失（ErrLeaseLost）、续租失败且围栏失效
// （LeaseRenewalError）、其余（计划在执行期间被修改或删除）——并随后按属主
// 围栏尽力释放租约（不会误清他人租约）；其他数据库错误同样尽力释放。写回
// 使用独立超时上下文，不受 run ctx 取消影响。
func (s *ScheduleRunNowService) settleRunNow(snapshot ScheduleRunNowSnapshot, task ScheduleTask, executeStartedAt time.Time, runID, status string, settlement ScheduleRunNowSettlement, runCtx context.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var err error
	if modelSchedule(snapshot.ScheduleID) {
		err = s.Source.completeTarget(ctx, snapshot.targetPayload(), RunResult{Status: status, RunID: runID, Data: settlement.targetData}, s.now())
	} else {
		err = s.Source.CompleteRunNow(ctx, snapshot.ScheduleID, snapshot.Revision, snapshot.Enabled, snapshot.ActiveIntervalMinutes, snapshot.IdleIntervalMinutes, settlement, runID, status, s.now(), snapshot.ClaimOwner)
	}
	if err != nil {
		if errors.Is(err, ErrRunNowCompletionFenced) {
			cause := context.Cause(runCtx)
			var renewalErr *LeaseRenewalError
			switch {
			case errors.Is(cause, ErrLeaseLost):
				slog.Warn("J3b run-now 完成回写跳过：租约已失效", "scheduleId", snapshot.ScheduleID)
			case errors.As(cause, &renewalErr):
				slog.Warn("J3b run-now 完成回写跳过：续租失败且围栏失效", "scheduleId", snapshot.ScheduleID)
			default:
				slog.Warn("J3b run-now 完成回写跳过：计划在执行期间被修改或删除", "scheduleId", snapshot.ScheduleID)
			}
			runNowReleaseLeaseBestEffort(s.Source, task, executeStartedAt, snapshot.ScheduleID)
			return
		}
		slog.Error("J3b run-now 完成回写失败", "scheduleId", snapshot.ScheduleID, "err", err.Error())
		runNowReleaseLeaseBestEffort(s.Source, task, executeStartedAt, snapshot.ScheduleID)
		return
	}
	s.Source.ForgetLease(task)
}

// mergeRestoreDecision 把 D4 恢复结果回写 run 的 quality_decision：补
// message 与恢复 reason code（schedule_now_restore_applied /
// schedule_now_restore_skipped_cas_mismatch / schedule_now_restore_failed）。
// 独立 restoreReasonCodes 键追加，不覆盖 finalize 已写的 trust reasonCodes。
func (s *ScheduleRunNowService) mergeRestoreDecision(runID string, outcome SchedulePenaltyRestoreOutcome, err error) {
	if s.Store == nil || strings.TrimSpace(runID) == "" {
		return
	}
	code, message := "", ""
	switch {
	case err != nil:
		code, message = "schedule_now_restore_failed", "立即复测恢复执行失败: "+err.Error()
	case outcome.Restored > 0:
		code, message = "schedule_now_restore_applied", "立即复测达标，已恢复该计划造成的处罚"
	case outcome.Skipped > 0:
		code, message = "schedule_now_restore_skipped_cas_mismatch", "立即复测达标，但处罚恢复被版本校验跳过"
	default:
		return
	}
	patch := map[string]any{
		"restoreReasonCodes": []string{code},
		"scheduleNowRestore": map[string]any{"code": code, "restored": outcome.Restored, "skipped": outcome.Skipped},
	}
	if message != "" {
		patch["message"] = message
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Store.MergeRunQualityDecision(ctx, runID, patch); err != nil {
		slog.Error("J3b run-now 恢复结果回写失败", "runId", runID, "err", err.Error())
	}
}

// failureRunRecord 把受理快照与构建失败原因冻结成 failed run 记录（D6 同
// 语义：last_run_id 必须指向可查详情）。run 行 profile 恒写当前单档值，
// probe_set_version 恒写当前常量（设计 §5.2，与存量 payload 冻结值解耦）。
func (snapshot ScheduleRunNowSnapshot) failureRunRecord(runID string, cause error) RunRecord {
	summary := map[string]any{"targetType": "account", "targetId": snapshot.AccountID, "model": snapshot.Model, "configRevision": strconv.Itoa(snapshot.ConfigRevision), "policyRevision": strconv.Itoa(snapshot.Revision), "scheduleId": snapshot.ScheduleID}
	policy := map[string]any{"revision": strconv.Itoa(snapshot.Revision), "threshold": snapshot.Threshold, "action": snapshot.PenaltyAction, "recoveryIntervalMinutes": snapshot.RecoveryIntervalMinutes, "penaltyFailureThreshold": snapshot.PenaltyFailureThreshold, "consecutiveFailuresBefore": snapshot.ConsecutiveFailuresBefore}
	requestSummary, _ := json.Marshal(summary)
	policySnapshot, _ := json.Marshal(policy)
	provider := snapshot.ProviderCode
	if strings.TrimSpace(provider) == "" {
		provider = "unknown"
	}
	return RunRecord{ID: runID, SystemAccountID: snapshot.SystemAccountID, ActorSystemAccountID: snapshot.SystemAccountID, ProviderCode: provider, TargetType: "account", TargetID: snapshot.AccountID, AccountID: snapshot.AccountID, Model: snapshot.Model, Profile: "standard", TriggerKind: TriggerKindScheduleNow, ScheduleID: snapshot.ScheduleID, ProbeSetVersion: modelcheckprotocol.ProbeSetVersion, RequestSummary: requestSummary, PolicySnapshot: policySnapshot, StartedAt: time.Now().UTC()}
}

var _ SchedulePenaltyRestorer = (*BusinessRecoveryApplier)(nil)
