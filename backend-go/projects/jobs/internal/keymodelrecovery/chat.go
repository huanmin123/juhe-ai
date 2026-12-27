package keymodelrecovery

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountmodel"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/modelhealthhourly"
)

type RecoveryLoader interface {
	LoadRecoveryAccount(context.Context, string, string, string, string) ([]exactkeyprobe.Input, error)
}

type chatRecovery struct {
	db        *sql.DB
	store     *RedisStore
	loader    RecoveryLoader
	capacity  *ProbeCapacity
	secret    string
	namespace string
}

func (r *Runner) ConfigureChatRecovery(db *sql.DB, store *RedisStore, loader RecoveryLoader, secret, namespace string) {
	r.chat = &chatRecovery{db, store, loader, NewProbeCapacity(store, namespace), secret, namespace}
}

type pathRequest struct {
	authorized            func(context.Context, *sql.Tx) (bool, error)
	start                 demandStart
	revision              int64
	auxiliary, crossCheck bool
	waitUntil             time.Time
}

// 自动任务和人工验证锁同一账户，仅在领取和写回时开启短事务。
const pathIdentity = `account_id=$1 AND client_model=$2 AND client_endpoint_family=$3
 AND final_upstream_model=$4 AND upstream_endpoint_mode=$5`
const pathPredicate = pathIdentity + ` AND config_revision=$6`

func pathArgs(s State, revision int64) []any {
	return []any{s.CredentialSourceAccountID, s.ClientModel, s.ClientEndpointFamily, s.FinalUpstreamModel, s.UpstreamEndpointMode, revision}
}

const sourcePredicate = `id=$1 AND config_revision=$2 AND dispatch_revision=$3 AND deleted_at IS NULL
 AND authorization_instance_source_account_id IS NULL AND background_probe_enabled=1 AND status='active'
 AND schedulable=1 AND COALESCE(availability_schedule_gate,1)=1
 AND (account_expires_at IS NULL OR account_expires_at::timestamptz > now())
 AND (cooldown_until IS NULL OR cooldown_until::timestamptz <= now())`

func (c *chatRecovery) claim(ctx context.Context, s State, req pathRequest) (time.Time, Outcome, error) {
	var marker time.Time
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return marker, Deferred, err
	}
	defer tx.Rollback()
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT false FROM juhe_business.accounts WHERE `+sourcePredicate+` FOR UPDATE`, s.CredentialSourceAccountID, req.revision, s.DispatchRevision).Scan(&busy)
	if errors.Is(err, sql.ErrNoRows) {
		return marker, Obsolete, nil
	}
	if err != nil {
		return marker, Deferred, err
	}
	if req.authorized != nil {
		ok, err := req.authorized(ctx, tx)
		if err != nil || !ok {
			return marker, Deferred, err
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM juhe_business.account_test_tasks
 WHERE account_id=$1 AND model=$2 AND test_endpoint_mode=$3 AND config_revision=$4
 AND purpose='health_verification' AND status IN ('queued','running'))`, s.CredentialSourceAccountID, s.ClientModel, s.UpstreamEndpointMode, req.revision).Scan(&busy)
	if err != nil || busy {
		return marker, Deferred, err
	}
	args := pathArgs(s, req.revision)
	var status string
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT config_revision=$6,status,COALESCE(retry_eligible_at>clock_timestamp(),false)
 FROM juhe_business.account_model_health_states WHERE `+pathIdentity+` FOR UPDATE`, args...).Scan(&current, &status, &busy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return marker, Deferred, err
	}
	if !current {
		if req.crossCheck || (req.authorized != nil && !req.auxiliary) {
			return marker, Obsolete, nil
		}
		// 改备注会沿用原事实，换 Key、地址或移除支持才会留下旧版行。
		// 只有当前业务触发的首用辅助能用新配置验证这条未观察路径。
		if !req.auxiliary {
			if err == nil || (s.SourceConfigRevision != 0 && s.SourceConfigRevision != req.revision) {
				return marker, Obsolete, nil
			}
			ok, err := legacyPathSupported(ctx, tx, s)
			if err != nil {
				return marker, Unknown, err
			}
			if !ok {
				return marker, Obsolete, nil
			}
		}
		return marker, "", tx.Commit()
	}
	if busy {
		return marker, Deferred, nil
	}
	if req.auxiliary || (status == "normal") != req.crossCheck {
		return marker, Obsolete, nil
	}
	err = tx.QueryRowContext(ctx, `UPDATE juhe_business.account_model_health_states
 SET retry_eligible_at=clock_timestamp()+$7*interval '1 second' WHERE `+pathPredicate+` RETURNING retry_eligible_at`, append(args, ProbeLease.Seconds())...).Scan(&marker)
	if err != nil {
		return marker, Deferred, err
	}
	return marker, "", tx.Commit()
}

// 旧 Redis 任务可能早于首条 PG 事实。只在兼容路径用当前支持项和映射
// 重算最终模型，不能因为对应协议连接还在就向已移除的模型发请求。
func legacyPathSupported(ctx context.Context, tx *sql.Tx, s State) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.upstream_model,m.match_mode,
 COALESCE(e.source_model,''),COALESCE(e.source_match_mode,''),COALESCE(e.target_endpoint_family,'')
 FROM juhe_business.account_supported_models m
 LEFT JOIN juhe_business.account_entry_mappings e ON e.account_id=m.account_id AND e.target_supported_model_id=m.id
 AND e.enabled=1 AND e.source_endpoint_family=$2
 WHERE m.account_id=$1`, s.CredentialSourceAccountID, s.ClientEndpointFamily)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var exact, prefixes []string
	var mappings []accountmodel.Mapping
	seen := make(map[string]bool)
	for rows.Next() {
		m := accountmodel.Mapping{Enabled: true, SourceEndpointFamily: s.ClientEndpointFamily}
		if err := rows.Scan(&m.TargetModel, &m.TargetMatchMode, &m.SourceModel, &m.SourceMatchMode, &m.TargetEndpointFamily); err != nil {
			return false, err
		}
		if m.SourceModel != "" {
			mappings = append(mappings, m)
		}
		if seen[m.TargetModel] {
			continue
		}
		seen[m.TargetModel] = true
		switch m.TargetMatchMode {
		case accountmodel.MatchModeExact:
			exact = append(exact, m.TargetModel)
		case accountmodel.MatchModePrefix:
			prefixes = append(prefixes, m.TargetModel)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	resolved, ok := accountmodel.Resolve(s.ClientModel, s.ClientEndpointFamily, exact, prefixes, mappings)
	return ok && resolved.OutboundModel == s.FinalUpstreamModel, nil
}

func (r *Runner) runPath(ctx context.Context, s State, leaseID string, req pathRequest) (out Outcome, attempted bool, err error) {
	c := r.chat
	inputs, err := c.loader.LoadRecoveryAccount(ctx, s.CredentialSourceAccountID, s.ClientEndpointFamily, s.UpstreamEndpointMode, s.FinalUpstreamModel)
	if err != nil {
		return Unknown, false, err
	}
	if len(inputs) != 1 {
		// 删除、解绑或协议下线可能永久没有输入。沿用有界 unknown 收尾，
		// 不能像业务占满容量一样每轮重新排队，更不能因此解除 PG 隔离。
		return Unknown, false, nil
	}
	in := inputs[0]
	if in.AccountID != s.CredentialSourceAccountID || in.DispatchRevision != s.DispatchRevision || req.revision != 0 && req.revision != in.ConfigRevision {
		return Obsolete, false, nil
	}
	req.revision = in.ConfigRevision
	var limit, rpm int64
	err = c.db.QueryRowContext(ctx, `SELECT concurrency_limit,rpm_limit FROM juhe_business.accounts WHERE `+sourcePredicate, in.AccountID, in.ConfigRevision, in.DispatchRevision).Scan(&limit, &rpm)
	if errors.Is(err, sql.ErrNoRows) {
		return Obsolete, false, nil
	}
	if err != nil {
		return Deferred, false, err
	}
	slot, err := c.capacity.TryAcquireEmergency(ctx, in.AccountID, limit, rpm, req.waitUntil)
	if err != nil || slot == nil {
		return Deferred, false, err
	}
	var completed bool
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, slot.Finish(cleanup, attempted, completed))
	}()
	marker, stop, err := c.claim(ctx, s, req)
	if err != nil || stop != "" {
		if stop == "" {
			stop = Deferred
		}
		return stop, false, err
	}
	// 等待容量和账户锁期间可能已补足备用或撤销需求。最终检查失败
	// 不出站，不消耗预算，同时只清理本次领取的 PG 标记。
	if req.start != nil {
		if ok, startErr := req.start(ctx, marker); !ok || startErr != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return Deferred, false, errors.Join(startErr, c.clearMarker(cleanup, s, req.revision, marker))
		}
	}
	out, attempted, completed = autoProbe(ctx, s, in, r.dialGuard, c.secret)
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	current, err := c.store.LeaseCurrent(settle, s, leaseID)
	if err != nil || !current {
		return Deferred, attempted, err
	}
	out, err = c.project(settle, s, req, marker, out)
	return out, attempted, err
}

func (c *chatRecovery) clearMarker(ctx context.Context, s State, revision int64, marker time.Time) error {
	if marker.IsZero() {
		return nil
	}
	_, err := c.db.ExecContext(ctx, `UPDATE juhe_business.account_model_health_states SET retry_eligible_at=NULL WHERE `+pathPredicate+` AND retry_eligible_at=$7`, append(pathArgs(s, revision), marker)...)
	return err
}

func (c *chatRecovery) project(ctx context.Context, s State, req pathRequest, marker time.Time, out Outcome) (Outcome, error) {
	revision := req.revision
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return Deferred, err
	}
	defer tx.Rollback()
	var now time.Time
	err = tx.QueryRowContext(ctx, `SELECT clock_timestamp() FROM juhe_business.accounts WHERE `+sourcePredicate+` FOR SHARE`, s.CredentialSourceAccountID, revision, s.DispatchRevision).Scan(&now)
	if errors.Is(err, sql.ErrNoRows) {
		return Obsolete, nil
	}
	if err != nil {
		return Deferred, err
	}
	if req.authorized != nil {
		ok, err := req.authorized(ctx, tx)
		if err != nil {
			return Deferred, err
		}
		if !ok {
			out = Obsolete
		}
	}
	args := pathArgs(s, revision)
	if out != CompleteSuccess && out != UpstreamNotComplete {
		if !marker.IsZero() {
			_, err = tx.ExecContext(ctx, `UPDATE juhe_business.account_model_health_states SET retry_eligible_at=NULL WHERE `+pathPredicate+` AND retry_eligible_at=$7`, append(args, marker)...)
			if err != nil {
				return Deferred, err
			}
		}
		return out, tx.Commit()
	}
	status, result, hour, code, reason := "isolated", "failure", "unavailable", "recovery_not_complete", "验证未完整完成"
	var success, failure any = nil, now
	if out == CompleteSuccess {
		status, result, hour, code, reason = "normal", "success", "available", "", ""
		success, failure = now, nil
	}
	args = append(args, status, result, now, success, failure, code, reason)
	var affected sql.Result
	if marker.IsZero() {
		affected, err = tx.ExecContext(ctx, `INSERT INTO juhe_business.account_model_health_states AS h
  (account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,config_revision,
   status,last_outcome,last_checked_at,last_success_at,last_failure_at,reason_code,reason,updated_at)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),NULLIF($13,''),$9)
  ON CONFLICT (account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode)
  DO UPDATE SET config_revision=$6,status=$7,last_outcome=$8,last_checked_at=$9,last_success_at=$10,last_failure_at=$11,
   reason_code=EXCLUDED.reason_code,reason=EXCLUDED.reason,retry_eligible_at=NULL,updated_at=$9 WHERE $14::boolean AND h.config_revision<>$6`, append(args, req.auxiliary)...)
	} else {
		affected, err = tx.ExecContext(ctx, `UPDATE juhe_business.account_model_health_states SET
   status=$7,last_outcome=$8,last_checked_at=$9,last_success_at=COALESCE($10,last_success_at),
   last_failure_at=COALESCE($11,last_failure_at),reason_code=NULLIF($12,''),reason=NULLIF($13,''),
   retry_eligible_at=NULL,updated_at=$9 WHERE `+pathPredicate+` AND retry_eligible_at=$14 AND retry_eligible_at>clock_timestamp()`, append(args, marker)...)
	}
	if err != nil {
		return Deferred, err
	}
	n, err := affected.RowsAffected()
	if err != nil || n == 0 {
		return Deferred, err
	}
	err = modelhealthhourly.Record(ctx, tx, modelhealthhourly.Fact{AccountID: s.CredentialSourceAccountID, ClientModel: s.ClientModel, ClientEndpointFamily: s.ClientEndpointFamily, FinalUpstreamModel: s.FinalUpstreamModel, UpstreamEndpointMode: s.UpstreamEndpointMode, ObservedAt: now.UTC().Format(time.RFC3339Nano), Status: hour, ReasonCode: code, Reason: reason})
	if err != nil {
		return Deferred, err
	}
	if err = tx.Commit(); err != nil {
		return Deferred, err
	}
	return out, nil
}
