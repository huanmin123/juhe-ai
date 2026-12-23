package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Store is a J3b-owned connection. It never creates or mutates schema; schema
// migration and data backfill belong to the offline maintenance command.
type Store struct {
	db             *sql.DB
	schema         string
	HealthStatHour HealthStatHourFunc
}

func (s *Store) schedulerTaskTable() string {
	return s.schema + ".model_check_scheduler_tasks"
}

var requiredTables = []string{
	"model_check_input_versions", "model_check_inputs", "model_check_execution_claims", "model_check_outcomes",
	"model_check_runs", "model_check_items", "model_check_observations",
	"account_quality_health_hourly",
	"model_check_scheduler_tasks",
	"model_account_trust_results", "model_trust_latest_dirty_accounts", "model_trust_observation_receipts", "model_trust_aggregation_state",
}

// requiredColumns is intentionally a small, stable contract rather than a
// copy of every historical column. These columns are the identity, fence,
// replay and health-ordering fields that make a J3b store safe to open. A
// migration that omits any of them must fail closed before a writer starts.
var requiredColumns = map[string][]string{
	"model_check_input_versions": {
		"identity_key", "next_version", "updated_at",
	},
	"model_check_inputs": {
		"input_id", "identity_key", "input_version", "input_digest", "target_id",
		"config_revision", "policy_revision", "trigger", "issued_at", "expires_at", "payload",
	},
	"model_check_execution_claims": {
		"input_id", "claim_token", "outcome_id", "owner_id", "fence_token", "claim_until", "updated_at",
	},
	"model_check_outcomes": {
		"outcome_id", "input_id", "input_digest", "fence_token", "observed_at", "stored_at", "payload", "payload_digest", "committed",
	},
	"model_check_runs": {
		"id", "system_account_id", "actor_system_account_id", "provider_code", "target_type", "target_id", "target_name", "target_owner_system_account_id", "account_id", "group_id", "api_key_id",
		// profile 保留（设计 §5.2）：仅供后端历史判别（健康重试信任回放跳过
		// 历史 quick、详情信任报告合并），新运行写 'standard'。
		"model", "profile", "trigger_kind", "schedule_id", "status", "level", "score", "max_score", "message", "request_summary_json", "result_summary_json",
		"policy_snapshot_json", "quality_decision_json", "probe_set_version", "started_at", "trace_id", "quality_health_sync_status", "created_at", "updated_at", "finished_at", "duration_ms", "error_code", "error_message",
	},
	"model_check_items": {
		// Runtime.GetRun reads the complete durable item projection. Keep the
		// detail columns in the readiness contract so an older projection cannot
		// open successfully and fail only when a detail request arrives.
		"id", "run_id", "item_key", "item_type", "status", "score", "max_score", "duration_ms", "trace_id", "evidence_summary_json", "error_code", "error_message", "created_at", "updated_at",
	},
	"model_check_observations": {
		"id", "run_id", "system_account_id", "account_id", "provider_code", "requested_model",
		"mapped_upstream_model", "probe_family", "observation_status", "identity_status", "mapping_status",
		"protocol_status", "evidence_coverage", "created_at", "aggregation_completed_at",
	},
	"account_quality_health_hourly": {
		// profile 列已随 revision 49 删除（设计 §5.2）；健康事实不再携带档位。
		"account_id", "system_account_id", "provider_code", "stat_hour", "observed_at", "model_check_run_id",
		"model", "score", "threshold", "level", "error_code", "error_message", "updated_at",
	},
	"model_check_scheduler_tasks": {
		"id", "kind", "due_at", "claim_owner", "claim_until", "fence_token", "state", "last_error", "completed_at", "payload", "updated_at",
	},
	"model_account_trust_results": {
		"system_account_id", "account_id", "requested_model", "identity_status", "mapping_status", "protocol_status", "evidence_status", "evidence_coverage", "observation_count", "reason_codes_json", "last_observed_id", "last_observed_at", "updated_at",
	},
	"model_trust_latest_dirty_accounts": {
		"system_account_id", "account_id", "requested_model", "dirty_reason", "updated_at",
	},
	"model_trust_observation_receipts": {
		"observation_id", "observation_created_at", "processed_at",
	},
	"model_trust_aggregation_state": {
		"scope_key", "cursor_created_at", "cursor_id", "last_success_at", "last_error_message", "lag_seconds", "updated_at",
	},
}

func OpenStore(cfg Config) (*Store, error) {
	if !cfg.Enabled {
		return nil, errors.New("J3b owner config is disabled")
	}
	if !cfg.BusinessHandoffConfirmed || !cfg.SchemaReady || !cfg.HealthBoundaryReady || !cfg.RuntimeReady {
		return nil, errors.New("J3b owner readiness gates are incomplete")
	}
	// sql.Open 仅在驱动名未注册时返回错误；"pgx" 由包内 init 注册，该错误臂不可达。
	db, _ := sql.Open("pgx", cfg.PostgresURL)
	return &Store{db: db, schema: "juhe_j3b"}, nil
}

func (s *Store) CheckSchema(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("J3b store is not open")
	}
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping J3b store: %w", err)
	}
	for _, table := range requiredTables {
		var found string
		err := s.db.QueryRowContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema=$1 AND table_name=$2`, s.schema, table).Scan(&found)
		if err != nil {
			return fmt.Errorf("J3b schema missing table %q: %w", table, err)
		}
		if strings.TrimSpace(found) != table {
			return fmt.Errorf("J3b schema returned unexpected table %q", found)
		}
		if err := s.checkColumns(ctx, table, requiredColumns[table]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) checkColumns(ctx context.Context, table string, required []string) error {
	if len(required) == 0 {
		return nil
	}
	found := make(map[string]struct{}, len(required))
	rows, err := s.db.QueryContext(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema=$1 AND table_name=$2`, s.schema, table)
	if err != nil {
		return fmt.Errorf("read J3b schema columns %q: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan J3b schema columns %q: %w", table, err)
		}
		found[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate J3b schema columns %q: %w", table, err)
	}
	missing := make([]string, 0)
	for _, column := range required {
		if _, ok := found[column]; !ok {
			missing = append(missing, column)
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("J3b schema missing columns %q: %s", table, strings.Join(missing, ", "))
	}
	return nil
}

// ApplyHealthFact performs the Node-compatible latest-wins projection. It is
// intentionally the only health writer exposed by this package; J3c has no
// write access to the J3b store.
func (s *Store) ApplyHealthFact(ctx context.Context, fact HealthFact) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("J3b store is not open")
	}
	if strings.TrimSpace(fact.AccountID) == "" || strings.TrimSpace(fact.SystemAccountID) == "" || strings.TrimSpace(fact.ProviderCode) == "" || strings.TrimSpace(fact.Model) == "" || strings.TrimSpace(fact.Level) == "" || strings.TrimSpace(fact.StatHour) == "" || strings.TrimSpace(fact.RunID) == "" || fact.ObservedAt.IsZero() || fact.Threshold < 40 || fact.Threshold > 100 || fact.Score < 0 || fact.Score > 100 {
		return false, errors.New("health fact identity is incomplete")
	}
	if !validHealthStatHour(fact.StatHour) {
		return false, errors.New("health fact stat hour is invalid")
	}
	if fact.ErrorMessage != "" && len([]rune(fact.ErrorMessage)) > 1000 {
		fact.ErrorMessage = string([]rune(fact.ErrorMessage)[:1000])
	}
	observed := fact.ObservedAt.UTC().Format(time.RFC3339Nano)
	table := s.healthTable()
	query := fmt.Sprintf(`INSERT INTO %s AS target (account_id,system_account_id,provider_code,stat_hour,observed_at,model_check_run_id,model,score,threshold,level,error_code,error_message,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id,stat_hour) DO UPDATE SET system_account_id=excluded.system_account_id,provider_code=excluded.provider_code,observed_at=excluded.observed_at,model_check_run_id=excluded.model_check_run_id,model=excluded.model,score=excluded.score,threshold=excluded.threshold,level=excluded.level,error_code=excluded.error_code,error_message=excluded.error_message,updated_at=excluded.updated_at WHERE excluded.observed_at > target.observed_at OR (excluded.observed_at = target.observed_at AND excluded.model_check_run_id > target.model_check_run_id)`, table)
	result, err := s.db.ExecContext(ctx, s.bind(query), fact.AccountID, fact.SystemAccountID, fact.ProviderCode, fact.StatHour, observed, fact.RunID, fact.Model, fact.Score, fact.Threshold, fact.Level, nullable(fact.ErrorCode), nullable(fact.ErrorMessage), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, fmt.Errorf("upsert J3b health fact: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read J3b health upsert result: %w", err)
	}
	return changed > 0, nil
}

// validHealthStatHour accepts both the Gateway's canonical UTC RFC3339 hour
// and the legacy Business stats bucket key (YYYY-MM-DDTHH). The latter has no
// timezone by design and must remain readable during the owner handoff.
func validHealthStatHour(value string) bool {
	value = strings.TrimSpace(value)
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed.Equal(parsed.UTC().Truncate(time.Hour))
	}
	_, err := time.Parse("2006-01-02T15", value)
	return err == nil
}

// ReadHealthFact is the read-only boundary exposed to J3c consumers. It
// accepts an explicit account and hour scope so callers cannot accidentally
// turn a broad stats scan into an implicit J3b dependency.
func (s *Store) ReadHealthFact(ctx context.Context, accountID, statHour string) (HealthFact, bool, error) {
	if s == nil || s.db == nil {
		return HealthFact{}, false, errors.New("J3b store is not open")
	}
	accountID = strings.TrimSpace(accountID)
	statHour = strings.TrimSpace(statHour)
	if accountID == "" || statHour == "" {
		return HealthFact{}, false, errors.New("health read scope is incomplete")
	}
	query := fmt.Sprintf(`SELECT account_id,system_account_id,stat_hour,model_check_run_id,provider_code,model,observed_at,score,threshold,level,error_code,error_message FROM %s WHERE account_id=? AND stat_hour=?`, s.healthTable())
	var fact HealthFact
	var observed string
	var errorCode, errorMessage sql.NullString
	err := s.db.QueryRowContext(ctx, s.bind(query), accountID, statHour).Scan(
		&fact.AccountID, &fact.SystemAccountID, &fact.StatHour, &fact.RunID, &fact.ProviderCode,
		&fact.Model, &observed, &fact.Score, &fact.Threshold, &fact.Level,
		&errorCode, &errorMessage,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return HealthFact{}, false, nil
	}
	if err != nil {
		return HealthFact{}, false, fmt.Errorf("read J3b health fact: %w", err)
	}
	fact.ObservedAt, err = time.Parse(time.RFC3339Nano, observed)
	if err != nil {
		return HealthFact{}, false, fmt.Errorf("parse J3b health observed_at: %w", err)
	}
	fact.ErrorCode, fact.ErrorMessage = errorCode.String, errorMessage.String
	return fact, true, nil
}

// MergeRunQualityDecision 用健康投影产生的结果字段（result/beforeStatus/
// afterStatus/recoveryDueAt/enforcementId/generation/healthSyncResult/
// healthStatHour/message）增补终态 run 的 quality_decision_json：读取现有
// JSON、合并 patch 键、写回。旧历史不回填不伪造；run 不存在时静默跳过并
// 记录告警（终态 run 可能已被清理，投影结果无处落地不构成错误）。
func (s *Store) MergeRunQualityDecision(ctx context.Context, runID string, patch map[string]any) error {
	if s == nil || s.db == nil {
		return errors.New("J3b store is not open")
	}
	if strings.TrimSpace(runID) == "" || len(patch) == 0 {
		return errors.New("J3b quality decision merge input is invalid")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin J3b quality decision merge: %w", err)
	}
	defer tx.Rollback()
	var existing []byte
	if err := tx.QueryRowContext(ctx, s.bind(`SELECT quality_decision_json FROM `+s.table("model_check_runs")+` WHERE id=?`), runID).Scan(&existing); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			slog.Warn("J3b quality decision merge skipped: run not found", "runId", runID)
			return nil
		}
		return fmt.Errorf("read J3b quality decision for merge: %w", err)
	}
	merged := map[string]any{}
	if len(existing) > 0 {
		if err := json.Unmarshal(existing, &merged); err != nil || merged == nil {
			return fmt.Errorf("parse J3b quality decision for merge: %w", err)
		}
	}
	for key, value := range patch {
		merged[key] = value
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return fmt.Errorf("encode J3b quality decision merge: %w", err)
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("model_check_runs")+` SET quality_decision_json=?,updated_at=? WHERE id=?`), string(normalizeJSON(encoded)), time.Now().UTC().Format(time.RFC3339Nano), runID); err != nil {
		return fmt.Errorf("merge J3b quality decision: %w", err)
	}
	return tx.Commit()
}

// RunScoresByIDs 批量读取 run 的 score（D5 lastRunScore 数据源）。ids 上限
// 200（分页最大 100+1 的两倍冗余）；不存在的 id 不出现在结果里。key 存在但
// 值为 nil 表示 run 存在但无质量分（非 completed 或 max_score<=0，API 派生
// scoreAvailable=false）；completed 且 max_score>0 时返回指向 score 的指针。
func (s *Store) RunScoresByIDs(ctx context.Context, ids []string) (map[string]*int, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("J3b store is not open")
	}
	cleaned := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) == 0 {
		return map[string]*int{}, nil
	}
	if len(cleaned) > 200 {
		return nil, errors.New("J3b run score lookup input is too large")
	}
	placeholders := make([]string, len(cleaned))
	args := make([]any, len(cleaned))
	for i, id := range cleaned {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id,status,score,max_score FROM `+s.table("model_check_runs")+` WHERE id IN (`+strings.Join(placeholders, ",")+`)`), args...)
	if err != nil {
		return nil, fmt.Errorf("read J3b run scores: %w", err)
	}
	defer rows.Close()
	scores := make(map[string]*int, len(cleaned))
	for rows.Next() {
		var id, status string
		var score, maxScore int
		if err := rows.Scan(&id, &status, &score, &maxScore); err != nil {
			return nil, fmt.Errorf("scan J3b run score: %w", err)
		}
		if status == string(RunCompleted) && maxScore > 0 {
			value := score
			scores[id] = &value
		} else {
			scores[id] = nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate J3b run scores: %w", err)
	}
	return scores, nil
}

// MarkHealthSync records the health publication outcome without changing the
// terminal run status. It is fenced by the run ID and is idempotent for the
// same state.
func (s *Store) MarkHealthSync(ctx context.Context, runID, state string) error {
	if s == nil || s.db == nil || strings.TrimSpace(runID) == "" {
		return errors.New("J3b health sync identity is incomplete")
	}
	if state != "applied" && state != "failed" {
		return errors.New("J3b health sync state is invalid")
	}
	result, err := s.db.ExecContext(ctx, s.bind(`UPDATE `+s.table("model_check_runs")+` SET quality_health_sync_status=?,updated_at=? WHERE id=?`), state, time.Now().UTC().Format(time.RFC3339Nano), runID)
	if err != nil {
		return fmt.Errorf("mark J3b health sync %s: %w", state, err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return errors.New("J3b run not found for health sync")
	}
	return nil
}

// markHealthSyncRecovery marks the health publication retryable with a fresh
// background timeout. The callers reach this after ProjectTrust or the stat
// hour formatter failed, both of which run inside the finalize budget; reusing
// an exhausted finalize context would leave quality_health_sync_status NULL and
// silently drop the health sample from the retry scan.
func (s *Store) markHealthSyncRecovery(runID, state string) error {
	ctx, cancel := recoveryWriteContext()
	defer cancel()
	return s.MarkHealthSync(ctx, runID, state)
}

// HealthSyncRetry 是健康重试扫描读回的运行事实。Profile 保留（设计 §5.2）：
// 它来自保留列 model_check_runs.profile（store.go 扫描 SQL），是运行时代码
// 仅存的历史档位判别输入之一（health.go ensureTrustProjection 对历史 quick
// 跳过信任回放，AC-16），不得当作死字段清理。已退役决策键
// timeoutCoreUnavailableException 不再读回（超时一律不处罚，unavailable 一律
// 不处罚）；历史 run 的该键原样保留在 quality_decision_json 中不读。
type HealthSyncRetry struct {
	RunID, AccountID, SystemAccountID, ProviderCode, Model, Profile, Level, StatHour, ScheduleID string
	PolicyRevision, AccountConfigRevision, PenaltyAction                                         string
	Score, Threshold, RecoveryIntervalMinutes                                                    int
	ObservedAt                                                                                   time.Time
	EvidenceFormed, TrustFormed                                                                  bool
	HardQualityFailure                                                                           bool
	ScoreAvailable                                                                               bool
	// ModelCheckUnverified 从 quality_decision_json 读回；true 表示首发已按
	// 未验证口径抑制健康事实写入，重试扫描必须跳过（缺失按 false 兼容旧行）。
	ModelCheckUnverified bool
	EnforcementAllowed   bool
}

// healthRetryRotateWarnAt 记录 rotateSkipped 最近一次失败告警的 UnixNano 时刻，
// 用于把持续 DB 故障下的告警限频到 30 秒一次（best-effort 语义不变）。
var healthRetryRotateWarnAt atomic.Int64

// ListHealthSyncRetries re-discovers Node-equivalent failed health
// publications from durable completed run facts. Invalid rows intentionally
// remain in their durable failed state, but are skipped so one malformed row
// cannot prevent a later valid retry from being scheduled.
//
// The SQL LIMIT is a scan window, not the result cap: the query reads at most
// 4*limit rows (bounded to 10000) in stable updated_at,id order and the loop
// below still stops after limit valid rows. Rows truncated by the window keep
// their failed state and are re-discovered on the next scan; rows whose retry
// fails again rotate to the end of the order because MarkHealthSync bumps
// updated_at. The window bounds what used to be an unbounded full scan on
// every scheduler cycle while still tolerating invalid rows ahead of valid
// ones (the multiplier keeps the existing malformed-row contract intact).
//
// S-H6 窗口防饿死，两项配合：
//  1. SQL 排除已达 HealthRetryMaxAttempts 的死信 run——死信任务
//     （health:<runID>，payload attempts>=MaxAttempts）永不再认领，其 run 行的
//     updated_at 永久冻结在最后一次失败写点；不排除的话它们会按 updated_at ASC
//     永久占满窗口头部，新健康失败永不进入重试。
//  2. 被 Go 侧解析/校验跳过的行（截断 JSON、越界快照、无质量失败等）就地把
//     updated_at 推进到扫描时刻（rotateSkipped），同一饿死形态在扫描层轮转
//     出窗口头部；行保持 'failed'，仍在后续扫描的窗口尾部被再次发现。窗口
//     截断的活行不经过该写点，「下次扫描再发现」语义对其保持不变。
func (s *Store) ListHealthSyncRetries(ctx context.Context, limit int) ([]HealthSyncRetry, error) {
	if s == nil || s.db == nil || limit <= 0 || limit > 10000 {
		return nil, errors.New("J3b health retry scan input is invalid")
	}
	window := limit * 4
	if window > 10000 {
		window = 10000
	}
	// 死信排除的 attempts 读取必须对坏 payload 免疫：字符串/小数/缺失/
	// 非对象的 payload 都曾让 `(payload->>'attempts')::int` 在整条扫描上抛错，
	// 把一次坏行升级成健康重试链全体停摆。jsonb_typeof 守卫只对 JSON number
	// 取值（小数为 number，按 numeric 比较，不触发整型强转失败），其余形状
	// 经 COALESCE 归为 false（不视为死信，保持可重试）。
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id,account_id,system_account_id,provider_code,model,profile,level,score,max_score,schedule_id,policy_snapshot_json,quality_decision_json,request_summary_json,finished_at FROM `+s.table("model_check_runs")+` WHERE status='completed' AND quality_health_sync_status='failed' AND account_id IS NOT NULL AND finished_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM `+s.schedulerTaskTable()+` dead WHERE dead.id='health:'||model_check_runs.id AND COALESCE((CASE WHEN jsonb_typeof(dead.payload::jsonb->'attempts')='number' THEN (dead.payload::jsonb->>'attempts')::numeric END)>=?,false)) ORDER BY updated_at ASC,id ASC LIMIT ?`), HealthRetryMaxAttempts, window)
	if err != nil {
		return nil, fmt.Errorf("list J3b health sync retries: %w", err)
	}
	defer rows.Close()
	// S-H6 轮转写点：跳过行的 updated_at 推进为扫描时刻，使其退出 ASC 窗口
	// 头部。best-effort：轮转失败不阻塞本次扫描（行仍在，下轮继续轮转），但
	// 失败必须留痕——静默吞掉会让窗口头部永久滞留同一批坏行而无从排障。
	// 告警限频（30 秒一次）：扫描周期通常为分钟级，避免持续 DB 故障时刷屏。
	rotateSkipped := func(runID string) {
		if _, err := s.db.ExecContext(ctx, s.bind(`UPDATE `+s.table("model_check_runs")+` SET updated_at=? WHERE id=?`), time.Now().UTC().Format(time.RFC3339Nano), runID); err != nil {
			now := time.Now().UnixNano()
			if last := healthRetryRotateWarnAt.Load(); now-last >= int64(30*time.Second) {
				healthRetryRotateWarnAt.Store(now)
				slog.Warn("J3b health retry skipped-row rotation failed", "runId", runID, "err", err)
			}
		}
	}
	result := make([]HealthSyncRetry, 0)
	for rows.Next() {
		var retry HealthSyncRetry
		var policy, decision, requestSummary, finished string
		var maxScore int
		var schedule sql.NullString
		if err := rows.Scan(&retry.RunID, &retry.AccountID, &retry.SystemAccountID, &retry.ProviderCode, &retry.Model, &retry.Profile, &retry.Level, &retry.Score, &maxScore, &schedule, &policy, &decision, &requestSummary, &finished); err != nil {
			return nil, fmt.Errorf("scan J3b health sync retry: %w", err)
		}
		if retry.AccountID == "" || retry.SystemAccountID == "" || retry.ProviderCode == "" || retry.Model == "" || retry.Profile == "" {
			rotateSkipped(retry.RunID)
			continue
		}
		var policyFields map[string]any
		if err := json.Unmarshal([]byte(policy), &policyFields); err != nil {
			rotateSkipped(retry.RunID)
			continue
		}
		threshold, ok := policyFields["threshold"].(float64)
		if !ok || threshold < 40 || threshold > 100 {
			rotateSkipped(retry.RunID)
			continue
		}
		var decisionFields struct {
			EvidenceFormed       bool  `json:"evidenceFormed"`
			TrustFormed          bool  `json:"trustFormed"`
			HardQualityFailure   bool  `json:"hardQualityFailure"`
			ScoreAvailable       *bool `json:"scoreAvailable"`
			ModelCheckUnverified bool  `json:"modelCheckUnverified"`
			EnforcementAllowed   *bool `json:"enforcementAllowed"`
			// ConfirmationPending 是待确认的不达标标记（两档间隔契约，设计
			// §5.1/§7.3）：true 的运行首发未写健康事实，重试扫描必须跳过。
			ConfirmationPending *bool `json:"confirmationPending"`
		}
		if err := json.Unmarshal([]byte(decision), &decisionFields); err != nil {
			rotateSkipped(retry.RunID)
			continue
		}
		retry.HardQualityFailure = decisionFields.HardQualityFailure
		retry.ModelCheckUnverified = decisionFields.ModelCheckUnverified
		retry.ScoreAvailable = maxScore > 0
		if decisionFields.ScoreAvailable != nil {
			retry.ScoreAvailable = *decisionFields.ScoreAvailable
		}
		retry.Threshold = int(threshold)
		// All profiles use the same quality-failed formula; auxiliary evidence
		// formed/trusted no longer gates health or enforcement. 已退役决策键
		// timeoutCoreUnavailableException 不读回；历史 run 的 unavailable 恒
		// 不处罚（qualityFailureGate 对 unavailable 恒 false）。
		qualityFailure := qualityFailureGate(retry.Level, retry.HardQualityFailure, retry.ScoreAvailable, retry.Score, retry.Threshold)
		retry.EvidenceFormed, retry.TrustFormed = decisionFields.EvidenceFormed, decisionFields.TrustFormed
		var policySnapshot struct {
			Revision                  string `json:"revision"`
			Action                    string `json:"action"`
			RecoveryIntervalMinutes   int    `json:"recoveryIntervalMinutes"`
			ManualEnforcementEligible *bool  `json:"manualEnforcementEligible"`
		}
		if err := json.Unmarshal([]byte(policy), &policySnapshot); err != nil || strings.TrimSpace(policySnapshot.Revision) == "" {
			rotateSkipped(retry.RunID)
			continue
		}
		retry.PolicyRevision = policySnapshot.Revision
		retry.PenaltyAction = policySnapshot.Action
		if retry.PenaltyAction == "" || policySnapshot.RecoveryIntervalMinutes < 10 || policySnapshot.RecoveryIntervalMinutes > 10080 {
			rotateSkipped(retry.RunID)
			continue
		}
		retry.RecoveryIntervalMinutes = policySnapshot.RecoveryIntervalMinutes
		// The finished decision records the exact gate that applied to this
		// run. For pre-field runs, a policy snapshot is the only available
		// evidence. Missing both must fail closed for enforcement while keeping
		// the health fact retryable.
		if decisionFields.EnforcementAllowed != nil {
			retry.EnforcementAllowed = *decisionFields.EnforcementAllowed
		} else if policySnapshot.ManualEnforcementEligible != nil && retry.Level != "unavailable" {
			retry.EnforcementAllowed = *policySnapshot.ManualEnforcementEligible
		}
		if schedule.Valid {
			retry.ScheduleID = schedule.String
		}
		var requestSnapshot struct {
			ConfigRevision string `json:"configRevision"`
		}
		if err := json.Unmarshal([]byte(requestSummary), &requestSnapshot); err != nil || strings.TrimSpace(requestSnapshot.ConfigRevision) == "" {
			rotateSkipped(retry.RunID)
			continue
		}
		retry.AccountConfigRevision = requestSnapshot.ConfigRevision
		retry.ObservedAt, err = time.Parse(time.RFC3339Nano, finished)
		if err != nil {
			rotateSkipped(retry.RunID)
			continue
		}
		retry.StatHour, err = s.formatHealthStatHour(retry.ObservedAt)
		if err != nil {
			rotateSkipped(retry.RunID)
			continue
		}
		// 首发在 modelCheckUnverified=true 时已抑制健康事实写入，重试扫描必须
		// 同口径跳过，避免通过 ProjectTrust 失败重试绕过抑制。缺失该键的旧行
		// 按 false 处理（兼容既有待重试记录）。两档间隔契约（设计 §7.3）：
		// confirmationPending=true 的待确认不达标同分支跳过——这是防止待确认
		// 运行经 ProjectTrust 失败重试绕过连续确认的唯一防线（Project 内部的
		// 失败重算不认连续次数）。
		if retry.ModelCheckUnverified || (decisionFields.ConfirmationPending != nil && *decisionFields.ConfirmationPending) {
			rotateSkipped(retry.RunID)
			continue
		}
		if retry.Level != "unavailable" && !qualityFailure {
			rotateSkipped(retry.RunID)
			continue
		}
		result = append(result, retry)
		if len(result) == limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate J3b health sync retries: %w", err)
	}
	return result, nil
}

func (s *Store) healthTable() string {
	return s.schema + ".account_quality_health_hourly"
}

func (s *Store) bind(query string) string {
	var b strings.Builder
	index := 0
	for _, char := range query {
		if char == '?' {
			index++
			fmt.Fprintf(&b, "$%d", index)
		} else {
			b.WriteRune(char)
		}
	}
	return b.String()
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
