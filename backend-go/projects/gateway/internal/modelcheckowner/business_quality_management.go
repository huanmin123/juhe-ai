package modelcheckowner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckquestionbank"
)

// QualityPolicyView/Patch 与 QualitySchedule* 契约（2026-12-18 单档检测，
// 设计 §5.1）：profile 与 timeoutPenaltyEnabled 随快速/深度双档与超时处罚
// 开关退役删除；严格解码下携带已删字段即 400「请求体无效」。2026-12-22
// 两档间隔契约（设计 §2.3，D-052）：intervalMinutes 删除，改为活跃/空闲两
// 档间隔与连续不达标处罚次数三项必填配置，计划行另暴露只读
// consecutiveFailures（当前连续有效不达标计数）。
type QualityPolicyView struct {
	SystemAccountID          string `json:"systemAccountId"`
	Revision                 int    `json:"revision"`
	ManualEnforcementEnabled bool   `json:"manualEnforcementEnabled"`
	PenaltyThreshold         int    `json:"penaltyThreshold"`
	PenaltyAction            string `json:"penaltyAction"`
	RecoveryIntervalMinutes  int    `json:"recoveryIntervalMinutes"`
	// CustomQuestionIds 是配置的题库题目 id（≤3，写入时校验 approved）。
	// 读取侧 NULL/空串/非法 JSON 一律归一为空数组；空数组 = 不启用题库环节。
	CustomQuestionIds []string `json:"customQuestionIds"`
}
type QualityPolicyPatch struct {
	ExpectedRevision         int     `json:"expectedRevision"`
	ManualEnforcementEnabled *bool   `json:"manualEnforcementEnabled,omitempty"`
	PenaltyThreshold         *int    `json:"penaltyThreshold,omitempty"`
	PenaltyAction            *string `json:"penaltyAction,omitempty"`
	RecoveryIntervalMinutes  *int    `json:"recoveryIntervalMinutes,omitempty"`
	// CustomQuestionIds 保持前端 diff patch 语义：nil = 不修改；显式数组 =
	// 整体替换（空数组 = 清空）。
	CustomQuestionIds *[]string `json:"customQuestionIds,omitempty"`
}
type QualityScheduleInput struct {
	Scope     string `json:"scope"`
	Protocol  string `json:"protocol"`
	AccountID string `json:"accountId"`
	Model     string `json:"model"`
	// 两档间隔与连续不达标处罚次数均为必填（缺省按 0 被校验拒绝，默认值
	// 10/60/2 只是前端表单默认）；边界与联合校验见 validateSchedule。
	ActiveIntervalMinutes   int      `json:"activeIntervalMinutes"`
	IdleIntervalMinutes     int      `json:"idleIntervalMinutes"`
	PenaltyFailureThreshold int      `json:"penaltyFailureThreshold"`
	PenaltyThreshold        int      `json:"penaltyThreshold"`
	PenaltyAction           string   `json:"penaltyAction"`
	RecoveryIntervalMinutes int      `json:"recoveryIntervalMinutes"`
	Enabled                 *bool    `json:"enabled,omitempty"`
	CustomQuestionIds       []string `json:"customQuestionIds,omitempty"`
}
type QualitySchedulePatch struct {
	ExpectedRevision        int     `json:"expectedRevision"`
	Model                   *string `json:"model,omitempty"`
	ActiveIntervalMinutes   *int    `json:"activeIntervalMinutes,omitempty"`
	IdleIntervalMinutes     *int    `json:"idleIntervalMinutes,omitempty"`
	PenaltyFailureThreshold *int    `json:"penaltyFailureThreshold,omitempty"`
	PenaltyThreshold        *int    `json:"penaltyThreshold,omitempty"`
	PenaltyAction           *string `json:"penaltyAction,omitempty"`
	RecoveryIntervalMinutes *int    `json:"recoveryIntervalMinutes,omitempty"`
	Enabled                 *bool   `json:"enabled,omitempty"`
	// CustomQuestionIds 与 policy patch 同语义：nil = 不修改；显式数组 =
	// 整体替换（空数组 = 清空）。
	CustomQuestionIds *[]string `json:"customQuestionIds,omitempty"`
}
type QualityScheduleView struct {
	Scope           string `json:"scope"`
	Protocol        string `json:"protocol"`
	Enforced        bool   `json:"enforced"`
	ID              string `json:"id"`
	SystemAccountID string `json:"systemAccountId"`
	AccountID       string `json:"accountId"`
	AccountName     string `json:"accountName,omitempty"`
	ProviderCode    string `json:"providerCode,omitempty"`
	Model           string `json:"model"`
	// 两档间隔与次数阈值为计划配置；ConsecutiveFailures 是运行态只读字段
	// （当前连续有效不达标计数，待确认时大于 0，始终返回）。
	ActiveIntervalMinutes   int    `json:"activeIntervalMinutes"`
	IdleIntervalMinutes     int    `json:"idleIntervalMinutes"`
	PenaltyFailureThreshold int    `json:"penaltyFailureThreshold"`
	ConsecutiveFailures     int    `json:"consecutiveFailures"`
	PenaltyThreshold        int    `json:"penaltyThreshold"`
	PenaltyAction           string `json:"penaltyAction"`
	RecoveryIntervalMinutes int    `json:"recoveryIntervalMinutes"`
	Enabled                 bool   `json:"enabled"`
	// ExecutionState 是计划的可观察执行态（D5，优先级：paused > running >
	// blocked_account > queued > enabled）。
	ExecutionState string `json:"executionState"`
	// AccountStatus 是 blocked_account 判定用的账户状态快照（string|null）。
	AccountStatus *string `json:"accountStatus,omitempty"`
	// LastRunScore 取 last_run_id 对应 run 的 score（number|null；runs 表在
	// J3b 库，与业务库不同源，经 QualityRunScoreReader 端口查询）。
	LastRunScore                    *int     `json:"lastRunScore,omitempty"`
	Revision                        int      `json:"revision"`
	CustomQuestionIds               []string `json:"customQuestionIds"`
	NextRunAt                       string   `json:"nextRunAt"`
	LastRunID                       *string  `json:"lastRunId,omitempty"`
	LastRunAt                       *string  `json:"lastRunAt,omitempty"`
	LastRunStatus                   *string  `json:"lastRunStatus,omitempty"`
	CurrentEnforcementAction        string   `json:"currentEnforcementAction,omitempty"`
	CurrentEnforcementRecoveryDueAt string   `json:"currentEnforcementRecoveryDueAt,omitempty"`
	CreatedAt                       string   `json:"createdAt"`
	UpdatedAt                       string   `json:"updatedAt"`
}
type QualityScheduleList struct {
	Items    []QualityScheduleView `json:"items"`
	Total    int                   `json:"total"`
	HasMore  bool                  `json:"hasMore"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"pageSize"`
}

type QualityManagement interface {
	Policy(context.Context, string) (QualityPolicyView, error)
	PatchPolicy(context.Context, string, QualityPolicyPatch) (QualityPolicyView, error)
	ListSchedules(context.Context, string, int, int) (QualityScheduleList, error)
	CreateSchedule(context.Context, string, QualityScheduleInput) (QualityScheduleView, error)
	PatchSchedule(context.Context, string, string, QualitySchedulePatch) (QualityScheduleView, error)
	DeleteSchedule(context.Context, string, string) (bool, error)
}

// QualityQuestionBankVerifier 是质量配置写入侧对题库的最小验证端口：
// 校验 customQuestionIds 引用的题目必须存在且已通过审核。装配根把全局
// 共享的 modelcheckquestionbank.Store 注入进来；*Store 天然满足该接口。
type QualityQuestionBankVerifier interface {
	ListByIDs(ctx context.Context, ids []string, status string) ([]modelcheckquestionbank.Question, error)
}

var _ QualityQuestionBankVerifier = (*modelcheckquestionbank.Store)(nil)

type BusinessQualityManager struct {
	db *sql.DB
	// questionBank 是可选端口：nil 且配置了非空 customQuestionIds 时按
	// fail-closed 拒绝写入，绝不跳过 approved 存在性校验。
	questionBank QualityQuestionBankVerifier
	// runScores 是可选端口（D5）：model_check_runs 在 J3b 库（与业务库不同
	// 源），lastRunScore 经该端口按 run id 批量查询；nil 时 lastRunScore 恒
	// 为 null，列表其余字段不受影响。
	runScores QualityRunScoreReader
	// credentialSecret 是计划写入侧凭据模式校验的解密密钥（计划 L39：计划
	// 创建/修改与发起运行执行同一准入，含凭据 supported_endpoint_modes）。
	// 未装配时计划写入按 fail-closed 拒绝，绝不跳过凭据模式校验。
	credentialSecret string
}

// QualityRunScoreReader 按 run id 批量读取 score（D5）；*Store 以
// RunScoresByIDs 满足该端口。无分运行（题库唯一质量分契约：未配置题库/
// 题库不可用/全部未判定/失败取消占位）键存在但指针为 nil，视图 lastRunScore
// 保持 null；缺失键表示无该 run。
type QualityRunScoreReader interface {
	RunScoresByIDs(ctx context.Context, ids []string) (map[string]*int, error)
}

// SetRunScoreReader 注入 lastRunScore 查询端口（照组合根 Set* 可选端口惯例）。
func (m *BusinessQualityManager) SetRunScoreReader(reader QualityRunScoreReader) {
	if m != nil {
		m.runScores = reader
	}
}

// SetQuestionBankVerifier 注入题库验证端口（照组合根 Set* 可选端口惯例）。
func (m *BusinessQualityManager) SetQuestionBankVerifier(verifier QualityQuestionBankVerifier) {
	if m != nil {
		m.questionBank = verifier
	}
}

// SetCredentialSecret 注入计划写入侧凭据解密密钥（组合根与业务源同一密钥）。
func (m *BusinessQualityManager) SetCredentialSecret(secret string) {
	if m != nil {
		m.credentialSecret = secret
	}
}

func NewBusinessQualityManager(db *sql.DB) (*BusinessQualityManager, error) {
	if db == nil {
		return nil, errors.New("J3b Business quality database is required")
	}
	return &BusinessQualityManager{db: db}, nil
}

func (m *BusinessQualityManager) Policy(ctx context.Context, systemID string) (QualityPolicyView, error) {
	if strings.TrimSpace(systemID) == "" {
		return QualityPolicyView{}, errors.New("J3b quality policy system account is required")
	}
	var out QualityPolicyView
	var enabled int
	var customQuestionIds sql.NullString
	err := m.db.QueryRowContext(ctx, m.bind(`SELECT system_account_id,revision,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,custom_question_ids FROM `+m.table("model_quality_policies")+` WHERE system_account_id=?`), systemID).Scan(&out.SystemAccountID, &out.Revision, &enabled, &out.PenaltyThreshold, &out.PenaltyAction, &out.RecoveryIntervalMinutes, &customQuestionIds)
	if errors.Is(err, sql.ErrNoRows) {
		return QualityPolicyView{SystemAccountID: systemID, Revision: 0, ManualEnforcementEnabled: true, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10, CustomQuestionIds: []string{}}, nil
	}
	if err != nil {
		return out, err
	}
	out.ManualEnforcementEnabled = enabled == 1
	out.CustomQuestionIds = qualityCustomQuestionIds(customQuestionIds)
	return out, nil
}
func (m *BusinessQualityManager) PatchPolicy(ctx context.Context, systemID string, patch QualityPolicyPatch) (QualityPolicyView, error) {
	if err := validatePolicyPatch(patch); err != nil {
		return QualityPolicyView{}, err
	}
	// 题库 id 的存在性校验必须在开启事务之前执行：验证端口读取同一业务库
	// 连接池，SQLite 单连接形态下事务内再读会永久等待（组合根对业务库
	// SetMaxOpenConns(1)）。仅校验显式提交的数组（nil = 不修改，沿用已
	// 校验过的存量值）；清空（空数组）无需校验。
	if patch.CustomQuestionIds != nil {
		if err := m.verifyQualityQuestionIds(ctx, *patch.CustomQuestionIds); err != nil {
			return QualityPolicyView{}, err
		}
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return QualityPolicyView{}, err
	}
	defer tx.Rollback()
	current, err := m.policyTx(ctx, tx, systemID)
	if err != nil {
		return QualityPolicyView{}, err
	}
	if current.Revision != patch.ExpectedRevision {
		return QualityPolicyView{}, errors.New("模型质量检测配置已被其他操作修改，请刷新后重试")
	}
	next := current
	if patch.ManualEnforcementEnabled != nil {
		next.ManualEnforcementEnabled = *patch.ManualEnforcementEnabled
	}
	if patch.PenaltyThreshold != nil {
		next.PenaltyThreshold = *patch.PenaltyThreshold
	}
	if patch.PenaltyAction != nil {
		next.PenaltyAction = *patch.PenaltyAction
	}
	if patch.RecoveryIntervalMinutes != nil {
		next.RecoveryIntervalMinutes = *patch.RecoveryIntervalMinutes
	}
	if patch.CustomQuestionIds != nil {
		next.CustomQuestionIds = normalizeQualityQuestionIds(*patch.CustomQuestionIds)
	}
	if sameQualityPolicy(next, current) {
		return current, tx.Commit()
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if current.Revision == 0 {
		_, err = tx.ExecContext(ctx, m.bind(`INSERT INTO `+m.table("model_quality_policies")+` (system_account_id,revision,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,custom_question_ids,created_at,updated_at) VALUES (?,1,?,?,?,?,?,?,?)`), systemID, boolIntQuality(next.ManualEnforcementEnabled), next.PenaltyThreshold, next.PenaltyAction, next.RecoveryIntervalMinutes, qualityQuestionIdsJSONValue(next.CustomQuestionIds), now, now)
		next.Revision = 1
	} else {
		res, e := tx.ExecContext(ctx, m.bind(`UPDATE `+m.table("model_quality_policies")+` SET manual_enforcement_enabled=?,penalty_threshold=?,penalty_action=?,recovery_interval_minutes=?,custom_question_ids=?,revision=revision+1,updated_at=? WHERE system_account_id=? AND revision=?`), boolIntQuality(next.ManualEnforcementEnabled), next.PenaltyThreshold, next.PenaltyAction, next.RecoveryIntervalMinutes, qualityQuestionIdsJSONValue(next.CustomQuestionIds), now, systemID, current.Revision)
		err = e
		if err == nil {
			n, _ := res.RowsAffected()
			if n != 1 {
				err = errors.New("模型质量检测配置已被其他操作修改，请刷新后重试")
			}
			next.Revision++
		}
	}
	if err != nil {
		return QualityPolicyView{}, err
	}
	return next, tx.Commit()
}

// sameQualityPolicy 是 PatchPolicy 的"无变化"判定。QualityPolicyView 含
// []string 后不可再用 ==，字段级比较同时保持原有语义与新增题库 id 语义。
func sameQualityPolicy(a, b QualityPolicyView) bool {
	return a.SystemAccountID == b.SystemAccountID && a.Revision == b.Revision && a.ManualEnforcementEnabled == b.ManualEnforcementEnabled && a.PenaltyThreshold == b.PenaltyThreshold && a.PenaltyAction == b.PenaltyAction && a.RecoveryIntervalMinutes == b.RecoveryIntervalMinutes && sameQualityQuestionIds(a.CustomQuestionIds, b.CustomQuestionIds)
}

// verifyQualityQuestionIds 校验非空 customQuestionIds 配置：每个 id 必须存在
// 且 status='approved'（校验收敛在 validateQualityValues 同层；形状检查在
// validate* 校验器，存在性检查需要端口故留在 manager 方法内）。
func (m *BusinessQualityManager) verifyQualityQuestionIds(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if m == nil || m.questionBank == nil {
		return errors.New("题库校验服务未装配，无法保存题库题目配置")
	}
	questions, err := m.questionBank.ListByIDs(ctx, ids, modelcheckquestionbank.StatusApproved)
	if err != nil {
		return errors.New("题库题目不可用或未通过审核: " + strings.Join(ids, ", "))
	}
	found := make(map[string]bool, len(questions))
	for _, question := range questions {
		found[question.ID] = true
	}
	// Store.ListByIDs 在查询前会 trim 入参，这里的比对必须用同一归一化，
	// 否则带空白的 id 会被误判为不存在。
	for _, id := range ids {
		if !found[strings.TrimSpace(id)] {
			return errors.New("题库题目不可用或未通过审核: " + strings.TrimSpace(id))
		}
	}
	return nil
}
func (m *BusinessQualityManager) ListSchedules(ctx context.Context, systemID string, page, size int) (QualityScheduleList, error) {
	return m.listSchedules(ctx, systemID, page, size, "", false)
}

func (m *BusinessQualityManager) ListTargetSchedules(ctx context.Context, systemID string, page, size int, accountID string) (QualityScheduleList, error) {
	return m.listSchedules(ctx, systemID, page, size, accountID, true)
}

func (m *BusinessQualityManager) listSchedules(ctx context.Context, systemID string, page, size int, accountID string, includeTargets bool) (QualityScheduleList, error) {
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 50
	}
	query := accountSchedulesSQL
	if includeTargets {
		query += " UNION ALL " + modelSchedulesSQL
	}
	query = " FROM (" + query + ") plans WHERE system_account_id=?"
	args := []any{systemID}
	if accountID != "" {
		query += " AND account_id=?"
		args = append(args, accountID)
	}
	var total int
	if err := m.db.QueryRowContext(ctx, m.bind("SELECT COUNT(*)"+query), args...).Scan(&total); err != nil {
		return QualityScheduleList{}, err
	}
	rows, err := m.db.QueryContext(ctx, m.bind("SELECT *"+query+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?"), append(args, size+1, (page-1)*size)...)
	if err != nil {
		return QualityScheduleList{}, err
	}
	defer rows.Close()
	now := time.Now().UTC()
	items := make([]QualityScheduleView, 0, size)
	for rows.Next() {
		v, err := scanQualitySchedule(rows, now)
		if err != nil {
			return QualityScheduleList{}, err
		}
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		return QualityScheduleList{}, err
	}
	more := len(items) > size
	if more {
		items = items[:size]
	}
	if err := m.enrichRunScores(ctx, items); err != nil {
		return QualityScheduleList{}, err
	}
	return QualityScheduleList{Items: items, Total: total, HasMore: more, Page: page, PageSize: size}, nil
}
func (m *BusinessQualityManager) CreateSchedule(ctx context.Context, systemID string, input QualityScheduleInput) (QualityScheduleView, error) {
	if err := validateSchedule(input); err != nil {
		return QualityScheduleView{}, err
	}
	if err := m.verifyQualityQuestionIds(ctx, input.CustomQuestionIds); err != nil {
		return QualityScheduleView{}, err
	}
	if input.Scope == qualityModelScope {
		return m.createModelSchedule(ctx, systemID, input)
	}
	if err := m.checkScheduleAccount(ctx, systemID, input.AccountID, input.Model); err != nil {
		return QualityScheduleView{}, err
	}
	now := time.Now().UTC()
	enabled := input.Enabled == nil || *input.Enabled
	id := newID("mqs")
	// 首次排期按选档规则（设计 §7.1）：账户活跃窗口内有过真实网关流量取
	// 活跃间隔，否则取空闲间隔；consecutive_failures 创建即 0。
	nextRunAt, err := m.scheduleTierNextRunAt(ctx, input.AccountID, input.ActiveIntervalMinutes, input.IdleIntervalMinutes, now)
	if err != nil {
		return QualityScheduleView{}, err
	}
	res, err := m.writeSchedule(ctx, systemID, input.AccountID, input.Model, "", "", `INSERT INTO `+m.table("model_quality_schedules")+` (id,system_account_id,account_id,model,active_interval_minutes,idle_interval_minutes,penalty_failure_threshold,consecutive_failures,penalty_threshold,penalty_action,recovery_interval_minutes,enabled,revision,custom_question_ids,next_run_at,created_at,updated_at) VALUES (?,?,?,?,?,?,?,0,?,?,?,?,1,?,?,?,?) ON CONFLICT(system_account_id,account_id) DO NOTHING`, id, systemID, input.AccountID, input.Model, input.ActiveIntervalMinutes, input.IdleIntervalMinutes, input.PenaltyFailureThreshold, input.PenaltyThreshold, input.PenaltyAction, input.RecoveryIntervalMinutes, boolIntQuality(enabled), qualityQuestionIdsJSONValue(input.CustomQuestionIds), nextRunAt, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		return QualityScheduleView{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return QualityScheduleView{}, errors.New("该账户已存在定时检查配置，请使用字段级更新")
	}
	return m.scheduleByID(ctx, systemID, id)
}
func (m *BusinessQualityManager) PatchSchedule(ctx context.Context, systemID, id string, patch QualitySchedulePatch) (QualityScheduleView, error) {
	if err := validateSchedulePatch(patch); err != nil {
		return QualityScheduleView{}, err
	}
	current, err := m.scheduleByID(ctx, systemID, id)
	if err != nil {
		return QualityScheduleView{}, err
	}
	if current.Revision != patch.ExpectedRevision {
		return QualityScheduleView{}, errors.New("定时检查配置已变化，请刷新后重试")
	}
	// 与 PatchPolicy 同款：显式提交的题库数组在写库前做 approved 存在性
	// 校验（此方法不持有事务，读池安全）。
	if patch.CustomQuestionIds != nil {
		if err := m.verifyQualityQuestionIds(ctx, *patch.CustomQuestionIds); err != nil {
			return QualityScheduleView{}, err
		}
	}
	next := current
	if patch.Model != nil {
		next.Model = *patch.Model
	}
	if patch.ActiveIntervalMinutes != nil {
		next.ActiveIntervalMinutes = *patch.ActiveIntervalMinutes
	}
	if patch.IdleIntervalMinutes != nil {
		next.IdleIntervalMinutes = *patch.IdleIntervalMinutes
	}
	if patch.PenaltyFailureThreshold != nil {
		next.PenaltyFailureThreshold = *patch.PenaltyFailureThreshold
	}
	if patch.PenaltyThreshold != nil {
		next.PenaltyThreshold = *patch.PenaltyThreshold
	}
	if patch.PenaltyAction != nil {
		next.PenaltyAction = *patch.PenaltyAction
	}
	if patch.RecoveryIntervalMinutes != nil {
		next.RecoveryIntervalMinutes = *patch.RecoveryIntervalMinutes
	}
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	if patch.CustomQuestionIds != nil {
		next.CustomQuestionIds = normalizeQualityQuestionIds(*patch.CustomQuestionIds)
	}
	// 联合校验放在合并当前值之后（设计 §8）：PATCH 只提交一档间隔时与计划
	// 当前保存的另一档联合校验「空闲不小于活跃」；未提交间隔字段的 PATCH
	// 不重复校验（存量行由迁移与创建校验保证）。
	if patch.ActiveIntervalMinutes != nil || patch.IdleIntervalMinutes != nil {
		if next.IdleIntervalMinutes < next.ActiveIntervalMinutes {
			return QualityScheduleView{}, errors.New("空闲检查间隔不能小于活跃检查间隔")
		}
	}
	if next.Model == current.Model && next.ActiveIntervalMinutes == current.ActiveIntervalMinutes && next.IdleIntervalMinutes == current.IdleIntervalMinutes && next.PenaltyFailureThreshold == current.PenaltyFailureThreshold && next.PenaltyThreshold == current.PenaltyThreshold && next.PenaltyAction == current.PenaltyAction && next.RecoveryIntervalMinutes == current.RecoveryIntervalMinutes && next.Enabled == current.Enabled && sameQualityQuestionIds(next.CustomQuestionIds, current.CustomQuestionIds) {
		return current, nil
	}
	// 仅停用/启用豁免（设计 §4.1/S18）：diff 只在 enabled 字段上变化时不执行
	// 账户准入校验——双形态准入后，缺少派生流式或非流式形态的被拒账户的存量计划必须仍
	// 可停用/启用，否则停用只能删除（D5 引入的陷阱）。创建与其它字段修改仍
	// 校验；删除路径本就无校验。
	enabledOnlyChange := next.Model == current.Model && next.ActiveIntervalMinutes == current.ActiveIntervalMinutes && next.IdleIntervalMinutes == current.IdleIntervalMinutes && next.PenaltyFailureThreshold == current.PenaltyFailureThreshold && next.PenaltyThreshold == current.PenaltyThreshold && next.PenaltyAction == current.PenaltyAction && next.RecoveryIntervalMinutes == current.RecoveryIntervalMinutes && sameQualityQuestionIds(next.CustomQuestionIds, current.CustomQuestionIds) && next.Enabled != current.Enabled
	protocol := ""
	if current.Scope == qualityModelScope {
		protocol = current.Protocol
		if next.Model != current.Model || next.PenaltyAction != targetQualityAction {
			return QualityScheduleView{}, errors.New("模型计划不能修改目标或切换到账户级处罚")
		}
	}
	if !enabledOnlyChange {
		if protocol != "" {
			err = m.checkTarget(ctx, systemID, next.AccountID, next.Model, protocol)
		} else {
			err = m.checkScheduleAccount(ctx, systemID, next.AccountID, next.Model)
		}
		if err != nil {
			return QualityScheduleView{}, err
		}
	}
	// 任何实际写入的 PATCH（含仅启停、只改间隔）都把连续不达标计数清零；
	// 同值 PATCH 在上方零写入返回，不清零、revision 不前进（设计 §3.2）。
	now := time.Now().UTC()
	var nextRunAt string
	if protocol != "" {
		nextRunAt, err = modelTierNextRunAt(ctx, m.db, next.AccountID, next.Model, next.ActiveIntervalMinutes, next.IdleIntervalMinutes, now)
	} else {
		nextRunAt, err = m.scheduleTierNextRunAt(ctx, next.AccountID, next.ActiveIntervalMinutes, next.IdleIntervalMinutes, now)
	}
	if err != nil {
		return QualityScheduleView{}, err
	}
	res, err := m.writeSchedule(ctx, systemID, next.AccountID, next.Model, protocol, current.Model, `UPDATE `+m.table(qualityScheduleTable(id))+` SET model=?,active_interval_minutes=?,idle_interval_minutes=?,penalty_failure_threshold=?,consecutive_failures=0,penalty_threshold=?,penalty_action=?,recovery_interval_minutes=?,enabled=?,custom_question_ids=?,next_run_at=?,revision=revision+1,updated_at=? WHERE id=? AND system_account_id=? AND revision=?`, next.Model, next.ActiveIntervalMinutes, next.IdleIntervalMinutes, next.PenaltyFailureThreshold, next.PenaltyThreshold, next.PenaltyAction, next.RecoveryIntervalMinutes, boolIntQuality(next.Enabled), qualityQuestionIdsJSONValue(next.CustomQuestionIds), nextRunAt, now.Format(time.RFC3339Nano), id, systemID, current.Revision)
	if err != nil {
		return QualityScheduleView{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return QualityScheduleView{}, errors.New("定时检查配置已变化，请刷新后重试")
	}
	return m.scheduleByID(ctx, systemID, id)
}
func (m *BusinessQualityManager) DeleteSchedule(ctx context.Context, systemID, id string) (bool, error) {
	if modelSchedule(id) {
		return m.deleteModelSchedule(ctx, systemID, id)
	}
	res, err := m.db.ExecContext(ctx, m.bind(`DELETE FROM `+m.table("model_quality_schedules")+` WHERE id=? AND system_account_id=?`), id, systemID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}
func (m *BusinessQualityManager) policyTx(ctx context.Context, tx *sql.Tx, systemID string) (QualityPolicyView, error) {
	var out QualityPolicyView
	var enabled int
	var customQuestionIds sql.NullString
	err := tx.QueryRowContext(ctx, m.bind(`SELECT system_account_id,revision,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,custom_question_ids FROM `+m.table("model_quality_policies")+` WHERE system_account_id=?`), systemID).Scan(&out.SystemAccountID, &out.Revision, &enabled, &out.PenaltyThreshold, &out.PenaltyAction, &out.RecoveryIntervalMinutes, &customQuestionIds)
	if errors.Is(err, sql.ErrNoRows) {
		return QualityPolicyView{SystemAccountID: systemID, ManualEnforcementEnabled: true, PenaltyThreshold: 70, PenaltyAction: "fallback", RecoveryIntervalMinutes: 10, CustomQuestionIds: []string{}}, nil
	}
	if err != nil {
		return out, err
	}
	out.ManualEnforcementEnabled = enabled == 1
	out.CustomQuestionIds = qualityCustomQuestionIds(customQuestionIds)
	return out, nil
}
func (m *BusinessQualityManager) scheduleByID(ctx context.Context, systemID, id string) (QualityScheduleView, error) {
	query := accountSchedulesSQL
	if modelSchedule(id) {
		query = modelSchedulesSQL
	}
	row := m.db.QueryRowContext(ctx, m.bind(query+" WHERE mqs.id=? AND mqs.system_account_id=?"), id, systemID)
	v, err := scanQualitySchedule(row, time.Now().UTC())
	if errors.Is(err, sql.ErrNoRows) {
		return QualityScheduleView{}, errors.New("定时检查配置不存在")
	}
	if err != nil {
		return v, err
	}
	items := []QualityScheduleView{v}
	if err := m.enrichRunScores(ctx, items); err != nil {
		return QualityScheduleView{}, err
	}
	return items[0], nil
}

// enrichRunScores 批量填充 lastRunScore。items 元素按索引写回（切片共享）。
func (m *BusinessQualityManager) enrichRunScores(ctx context.Context, items []QualityScheduleView) error {
	if m == nil || m.runScores == nil || len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	for i := range items {
		if items[i].LastRunID != nil && strings.TrimSpace(*items[i].LastRunID) != "" {
			ids = append(ids, *items[i].LastRunID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	scores, err := m.runScores.RunScoresByIDs(ctx, ids)
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].LastRunID == nil {
			continue
		}
		// 无分运行键存在但指针为 nil：lastRunScore 保持 null（前端显示
		// "未计分/—"，不把占位 0 当分数）。
		if score, ok := scores[strings.TrimSpace(*items[i].LastRunID)]; ok && score != nil {
			value := *score
			items[i].LastRunScore = &value
		}
	}
	return nil
}
func (m *BusinessQualityManager) checkScheduleAccount(ctx context.Context, systemID, accountID, model string) error {
	// 设计 §8 去供应商化：探针身份取 (连接驱动, 健康检查连接 preset)——
	// revision 45 起 vendor_code 列已删，连接身份唯一载体为
	// connection_driver_code（CHECK 曾强制两者恒等，vendor 变量名保留）。
	// 通用化双形态准入（与发起运行/题库测试同一套，2026-12-19 修订 §4.1）：
	// 账户健康检查形态属 8 个标准文本模式（条件①）+ 派生流式与非流式 JSON
	// 形态均被 preset/连接组合允许（条件②）+ 凭据 supported_endpoint_modes
	// 同时声明两种形态（条件③）+ 模型为 exact 支持项且映射可解析；缺健康
	// 检查连接行的账户无执行面，同样按不支持拒绝。
	var driverCode, preset, endpointMode, encrypted string
	err := m.db.QueryRowContext(ctx, m.bind(`SELECT COALESCE(a.connection_driver_code,''),hc.connection_preset_code,COALESCE(a.health_check_endpoint_mode,''),a.credentials_encrypted FROM `+m.table("accounts")+` a JOIN `+m.table("account_connections")+` hc ON hc.account_id=a.id AND hc.id=a.health_check_connection_id WHERE a.id=? AND a.system_account_id=? AND a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL`), accountID, systemID).Scan(&driverCode, &preset, &endpointMode, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("账户不存在、不是当前系统账户的自有账户或无权配置定时检查")
	}
	if err != nil {
		return err
	}
	protocol, _, streamingMode, ok := businessCheckStreamingProtocolForDriver(driverCode, preset, endpointMode)
	if !ok {
		return errors.New("当前账户健康检查请求形态不支持定时检查模型：账户健康检查形态必须属于 8 个标准文本模式（responses/chat/messages/generate_content），且模型检测要求辅助探针以流式（SSE）形态、题库两跳以非流式（JSON）形态执行，派生的流式与非流式形态必须由账户健康检查连接 preset 与连接驱动允许")
	}
	if strings.TrimSpace(m.credentialSecret) == "" {
		return errors.New("模型检测凭据校验未装配，无法保存定时检查配置")
	}
	material, err := decryptAccountCredentialMaterial(m.credentialSecret, encrypted)
	if err != nil {
		return err
	}
	if err := validateCredentialEndpointMode(streamingMode, protocol, material); err != nil {
		return err
	}
	upstreamMapping, err := resolveConfiguredUpstreamModelMapping(ctx, m.db, accountID, protocol, model)
	if err != nil {
		return err
	}
	if upstreamMapping.UpstreamModel == "" {
		return errors.New("定时检查目标模型不可用：必须是账户精确（exact）支持项且能按当前请求形态解析出上游模型；prefix 通配项不能作为检测目标")
	}
	return nil
}
func (m *BusinessQualityManager) table(name string) string {
	return "juhe_business." + name
}
func (m *BusinessQualityManager) bind(s string) string {
	var b strings.Builder
	i := 0
	for _, r := range s {
		if r == '?' {
			i++
			fmt.Fprintf(&b, "$%d", i)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// scheduleExecutionState 按 D5 契约推导计划执行态，优先级固定：
// !enabled -> paused；lease_until>now -> running（计划行租约在期，由定时
// 检查或计划立即执行的领取持有，设计 §7.1 租约互斥）；
// 账户非 active -> blocked_account（已删账户被 JOIN 过滤，不会走到这里）；
// next_run_at<=now -> queued；否则 enabled。时间串解析失败按"不满足该条件"
// 处理（next_run_at 异常时保守归 enabled，不阻塞列表）。
func scheduleExecutionState(enabled bool, leaseUntil, accountStatus, nextRunAt string, now time.Time) string {
	if !enabled {
		return "paused"
	}
	if until, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(leaseUntil)); err == nil && until.After(now) {
		return "running"
	}
	if strings.TrimSpace(accountStatus) != "active" {
		return "blocked_account"
	}
	if next, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(nextRunAt)); err == nil && !next.After(now) {
		return "queued"
	}
	return "enabled"
}

func scanQualitySchedule(row interface{ Scan(...any) error }, now time.Time) (QualityScheduleView, error) {
	var v QualityScheduleView
	var enabled int
	var accountName, providerCode, lastID, lastAt, lastStatus, leaseUntil, enforcementAction, enforcementRecoveryDueAt, customQuestionIds, accountStatus sql.NullString
	err := row.Scan(&v.ID, &v.SystemAccountID, &v.AccountID, &accountName, &providerCode, &v.Model, &v.ActiveIntervalMinutes, &v.IdleIntervalMinutes, &v.PenaltyFailureThreshold, &v.ConsecutiveFailures, &v.PenaltyThreshold, &v.PenaltyAction, &v.RecoveryIntervalMinutes, &enabled, &v.Revision, &customQuestionIds, &v.NextRunAt, &lastID, &lastAt, &lastStatus, &leaseUntil, &enforcementAction, &enforcementRecoveryDueAt, &accountStatus, &v.CreatedAt, &v.UpdatedAt, &v.Scope, &v.Protocol)
	if err != nil {
		return v, err
	}
	v.Enabled = enabled == 1
	v.CustomQuestionIds = qualityCustomQuestionIds(customQuestionIds)
	if accountName.Valid {
		v.AccountName = accountName.String
	}
	if providerCode.Valid {
		v.ProviderCode = providerCode.String
	}
	if accountStatus.Valid {
		status := accountStatus.String
		v.AccountStatus = &status
	}
	if lastID.Valid {
		v.LastRunID = &lastID.String
	}
	if lastAt.Valid {
		v.LastRunAt = &lastAt.String
	}
	if lastStatus.Valid {
		v.LastRunStatus = &lastStatus.String
	}
	if enforcementAction.Valid {
		v.Enforced = true
		v.CurrentEnforcementAction = enforcementAction.String
	}
	if enforcementRecoveryDueAt.Valid {
		v.CurrentEnforcementRecoveryDueAt = enforcementRecoveryDueAt.String
	}
	v.ExecutionState = scheduleExecutionState(v.Enabled, leaseUntil.String, accountStatus.String, v.NextRunAt, now)
	return v, nil
}
func validatePolicyPatch(p QualityPolicyPatch) error {
	if p.ExpectedRevision < 0 {
		return errors.New("模型质量检测配置 revision 无效")
	}
	if p.ManualEnforcementEnabled == nil && p.PenaltyThreshold == nil && p.PenaltyAction == nil && p.RecoveryIntervalMinutes == nil && p.CustomQuestionIds == nil {
		return errors.New("模型质量检测配置没有变化")
	}
	if err := validateQualityCustomQuestionIds(valueOrSlice(p.CustomQuestionIds)); err != nil {
		return err
	}
	return validateQualityValues(intOr(p.PenaltyThreshold, 70), valueOr(p.PenaltyAction, "fallback"), intOr(p.RecoveryIntervalMinutes, 10))
}
func validateSchedule(i QualityScheduleInput) error {
	switch i.Scope {
	case qualityModelScope:
		if i.Protocol == "" || i.PenaltyAction != targetQualityAction {
			return errors.New("模型计划必须选择协议，且仅支持模型质量隔离")
		}
	case "", qualityAccountScope:
		if i.Protocol != "" {
			return errors.New("原账户级计划使用账户检查协议")
		}
	default:
		return errors.New("质量计划作用范围无效")
	}
	if strings.TrimSpace(i.AccountID) == "" || strings.TrimSpace(i.Model) == "" {
		return errors.New("定时检查账户和模型不能为空")
	}
	if i.ActiveIntervalMinutes < 5 || i.ActiveIntervalMinutes > 10080 {
		return errors.New("活跃检查间隔必须是 5 到 10080 的整数分钟")
	}
	if i.IdleIntervalMinutes < 5 || i.IdleIntervalMinutes > 10080 {
		return errors.New("空闲检查间隔必须是 5 到 10080 的整数分钟")
	}
	if i.IdleIntervalMinutes < i.ActiveIntervalMinutes {
		return errors.New("空闲检查间隔不能小于活跃检查间隔")
	}
	if i.PenaltyFailureThreshold < 1 || i.PenaltyFailureThreshold > 5 {
		return errors.New("连续不达标处罚次数必须是 1 到 5 的整数")
	}
	if err := validateQualityCustomQuestionIds(i.CustomQuestionIds); err != nil {
		return err
	}
	return validateQualityValues(i.PenaltyThreshold, i.PenaltyAction, i.RecoveryIntervalMinutes)
}
func validateSchedulePatch(p QualitySchedulePatch) error {
	if p.ExpectedRevision < 1 {
		return errors.New("定时检查配置 revision 无效")
	}
	if p.Model == nil && p.ActiveIntervalMinutes == nil && p.IdleIntervalMinutes == nil && p.PenaltyFailureThreshold == nil && p.PenaltyThreshold == nil && p.PenaltyAction == nil && p.RecoveryIntervalMinutes == nil && p.Enabled == nil && p.CustomQuestionIds == nil {
		return errors.New("定时检查配置没有变化")
	}
	if p.Model != nil && strings.TrimSpace(*p.Model) == "" {
		return errors.New("定时检查模型不能为空")
	}
	// 字段级差量校验只校验已提交字段的范围（两档间隔的 5 下限由创建 / PATCH
	// 校验、存储 CHECK 与升级回填共同保证，升级后存量计划两档均 >= 5）；
	//「空闲不小于活跃」是跨字段联合校验，放在 PatchSchedule 合并当前值之后
	//（存量计划仅改其他字段或仅启停不受影响，设计 §6.1）。
	if p.ActiveIntervalMinutes != nil && (*p.ActiveIntervalMinutes < 5 || *p.ActiveIntervalMinutes > 10080) {
		return errors.New("活跃检查间隔必须是 5 到 10080 的整数分钟")
	}
	if p.IdleIntervalMinutes != nil && (*p.IdleIntervalMinutes < 5 || *p.IdleIntervalMinutes > 10080) {
		return errors.New("空闲检查间隔必须是 5 到 10080 的整数分钟")
	}
	if p.PenaltyFailureThreshold != nil && (*p.PenaltyFailureThreshold < 1 || *p.PenaltyFailureThreshold > 5) {
		return errors.New("连续不达标处罚次数必须是 1 到 5 的整数")
	}
	if err := validateQualityCustomQuestionIds(valueOrSlice(p.CustomQuestionIds)); err != nil {
		return err
	}
	if p.PenaltyThreshold != nil || p.PenaltyAction != nil || p.RecoveryIntervalMinutes != nil {
		return validateQualityValues(intOr(p.PenaltyThreshold, 70), valueOr(p.PenaltyAction, "fallback"), intOr(p.RecoveryIntervalMinutes, 10))
	}
	return nil
}

// scheduleActiveWindowMinutes 是活跃期判定窗口（设计 §7.1）：取 10 分钟与
// 计划活跃间隔的较大者。
func scheduleActiveWindowMinutes(activeMinutes int) int {
	if activeMinutes > 10 {
		return activeMinutes
	}
	return 10
}

// scheduleTierNextRunAt 按选档规则计算计划的首次排期（设计 §7.1）：账户在
// 活跃窗口内有过真实网关流量（last_used_at 晚于 当前时刻−活跃窗口）取活跃
// 间隔，否则取空闲间隔。last_used_at 为 NULL 或不可解析按不活跃处理，账户
// 行不存在同口径（与完成回写 CASE 的 ELSE 臂一致）；该列只由真实网关流量
// 刷新，诊断流量不写。DB 读取失败向上返回错误，不静默降级。
func (m *BusinessQualityManager) scheduleTierNextRunAt(ctx context.Context, accountID string, activeMinutes, idleMinutes int, now time.Time) (string, error) {
	var lastUsed sql.NullString
	err := m.db.QueryRowContext(ctx, m.bind(`SELECT a.last_used_at FROM `+m.table("accounts")+` a WHERE a.id=?`), accountID).Scan(&lastUsed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	minutes := idleMinutes
	if lastUsed.Valid {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(lastUsed.String)); parseErr == nil && parsed.After(now.Add(-time.Duration(scheduleActiveWindowMinutes(activeMinutes))*time.Minute)) {
			minutes = activeMinutes
		}
	}
	return now.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339Nano), nil
}

// maxQualityCustomQuestionIds 是单份检测配置允许引用的题库题目上限
// （计划 §3：最多 3 题）。
const maxQualityCustomQuestionIds = 3

// validateQualityCustomQuestionIds 是配置写入侧的形状校验（存在性校验见
// verifyQualityQuestionIds）：去重后最多 3 个非空 id，重复提交按去重容忍。
func validateQualityCustomQuestionIds(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(ids))
	cleaned := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			return errors.New("题库题目 id 不能为空")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	if len(cleaned) > maxQualityCustomQuestionIds {
		return errors.New("题库题目最多选择 3 个")
	}
	return nil
}

// qualityCustomQuestionIds 把 custom_question_ids 列值归一为对外契约：
// NULL/空串/非法 JSON/JSON 非字符串数组一律返回空数组（= 不启用题库环节），
// 旧数据不因格式漂移而读取失败。
func qualityCustomQuestionIds(raw sql.NullString) []string {
	if !raw.Valid {
		return []string{}
	}
	text := strings.TrimSpace(raw.String)
	if text == "" {
		return []string{}
	}
	var ids []string
	if err := json.Unmarshal([]byte(text), &ids); err != nil {
		return []string{}
	}
	cleaned := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	return cleaned
}

// normalizeQualityQuestionIds 把提交的题库 id 归一为存储/回显形态：trim、
// 去空、去重；空入参返回空切片（= 清空/不启用）。形状上限由
// validateQualityCustomQuestionIds 在归一化后校验。
func normalizeQualityQuestionIds(ids []string) []string {
	cleaned := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	return cleaned
}

// qualityQuestionIdsJSONValue 把配置编码为列值：空配置写 NULL（与
// "不启用题库环节"同义），非空写 JSON 数组文本。
func qualityQuestionIdsJSONValue(ids []string) any {
	cleaned := normalizeQualityQuestionIds(ids)
	if len(cleaned) == 0 {
		return nil
	}
	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return nil
	}
	return string(encoded)
}

// sameQualityQuestionIds 是配置无变化判定的题库 id 比较：顺序无关、nil 与
// 空数组等价（都表示"不启用"）。
func sameQualityQuestionIds(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, id := range a {
		seen[id] = true
	}
	for _, id := range b {
		if !seen[id] {
			return false
		}
	}
	return true
}

func valueOrSlice(v *[]string) []string {
	if v == nil {
		return nil
	}
	return *v
}

// validateQualityValues 校验阈值/处罚方式/恢复周期。2026-12-18 单档契约
// （设计 §5.2）：profile 校验随 model_quality_policies/model_quality_schedules
// 的 profile 列删除一并移除。
func validateQualityValues(threshold int, action string, interval int) error {
	if threshold < 40 || threshold > 100 {
		return errors.New("处罚阈值必须是 40 到 100 的整数")
	}
	if action != "disable" && action != "fallback" && action != "quality_isolate" {
		return errors.New("处罚方式无效")
	}
	if interval < 10 || interval > 10080 {
		return errors.New("恢复周期必须是 10 到 10080 分钟")
	}
	return nil
}
func valueOr(v *string, def string) string {
	if v == nil {
		return def
	}
	return *v
}
func intOr(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}
func boolIntQuality(v bool) int {
	if v {
		return 1
	}
	return 0
}
