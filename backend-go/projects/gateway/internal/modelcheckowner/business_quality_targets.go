package modelcheckowner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

const (
	qualityModelScope   = "model"
	qualityAccountScope = "account"
	targetQualityAction = "quality_isolate"
)

func modelSchedule(id string) bool { return strings.HasPrefix(id, "mqt-") }
func qualityScheduleTable(id string) string {
	if modelSchedule(id) {
		return "model_quality_targets"
	}
	return "model_quality_schedules"
}

type qualityConnection struct {
	family, mode, preset, url string
	protocol                  modelcheckprotocol.Protocol
}

// Match both transport shapes on one enabled connection. The credential may
// further restrict the modes exposed by the connection preset.
func qualityConnections(ctx context.Context, db *sql.DB, accountID, systemID, secret string) ([]qualityConnection, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.connection_driver_code, a.credentials_encrypted,
 c.connection_preset_code,c.base_url,sm.endpoint_mode
 FROM juhe_business.accounts a JOIN juhe_business.account_connections c ON c.account_id=a.id AND c.enabled=1
 JOIN juhe_business.account_endpoint_modes sm ON sm.connection_id=c.id
 JOIN juhe_business.account_endpoint_modes jm ON jm.connection_id=c.id AND jm.endpoint_mode=replace(sm.endpoint_mode,'_sse','_json')
 WHERE a.id=$1 AND a.system_account_id=$2 AND a.deleted_at IS NULL
 AND a.authorization_instance_authorization_id IS NULL AND a.authorization_instance_source_account_id IS NULL
 AND sm.endpoint_mode IN ('chat_sse','responses_sse','messages_sse','generate_content_sse')
 ORDER BY sm.endpoint_mode,c.id`, accountID, systemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var choices []qualityConnection
	for rows.Next() {
		var candidate qualityConnection
		var driver, encrypted string
		if err = rows.Scan(&driver, &encrypted, &candidate.preset, &candidate.url, &candidate.mode); err != nil {
			return nil, err
		}
		protocol, _, mode, ok := businessCheckStreamingProtocolForDriver(driver, candidate.preset, candidate.mode)
		if !ok {
			continue
		}
		credential, err := decryptAccountCredentialMaterial(secret, encrypted)
		if err != nil {
			return nil, err
		}
		if validateCredentialEndpointMode(mode, protocol, credential) != nil {
			continue
		}
		candidate.protocol = protocol
		candidate.family = string(modelcheckprotocol.SourceEndpointFamilies(protocol)[0])
		choices = append(choices, candidate)
	}
	return choices, rows.Err()
}

func targetConnection(ctx context.Context, db *sql.DB, accountID, systemID, secret, family string) (qualityConnection, error) {
	choices, err := qualityConnections(ctx, db, accountID, systemID, secret)
	if err != nil {
		return qualityConnection{}, err
	}
	for _, choice := range choices {
		if choice.family == family {
			return choice, nil
		}
	}
	return qualityConnection{}, errors.New("仅允许对自有账户已启用流式和非流式请求的协议创建模型计划")
}

func (m *BusinessQualityManager) checkTarget(ctx context.Context, systemID, accountID, model, family string) error {
	conn, err := targetConnection(ctx, m.db, accountID, systemID, m.credentialSecret, family)
	if err != nil {
		return err
	}
	mapping, err := resolveConfiguredUpstreamModelMapping(ctx, m.db, accountID, conn.protocol, model)
	if err != nil {
		return err
	}
	if mapping.UpstreamModel == "" {
		return errors.New("质量计划仅支持当前协议可用的精确模型")
	}
	return nil
}

const legacyFamilySQL = `CASE a.health_check_endpoint_mode
 WHEN 'chat_json' THEN 'chat_completions' WHEN 'chat_sse' THEN 'chat_completions'
 WHEN 'responses_json' THEN 'responses' WHEN 'responses_sse' THEN 'responses'
 WHEN 'messages_json' THEN 'messages' WHEN 'messages_sse' THEN 'messages'
 WHEN 'generate_content_json' THEN 'generate_content' WHEN 'generate_content_sse' THEN 'generate_content'
 ELSE '' END`

// A legacy plan follows the current account protocol. An account edit can
// therefore create an overlap even if both inserts were serialized. Keep
// the legacy plan authoritative but never strand an existing enforcement.
const shadowedTargetSQL = `(mqs.enforced=0 AND mqs.protocol=` + legacyFamilySQL + `
 AND EXISTS (SELECT 1 FROM juhe_business.model_quality_schedules legacy
 WHERE legacy.account_id=mqs.account_id AND legacy.system_account_id=mqs.system_account_id AND legacy.model=mqs.model))`

const qualityScheduleColumns = `SELECT mqs.id,mqs.system_account_id,mqs.account_id,a.name,COALESCE(a.connection_driver_code,'') AS provider_code,
 mqs.model,mqs.active_interval_minutes,mqs.idle_interval_minutes,mqs.penalty_failure_threshold,mqs.consecutive_failures,
 mqs.penalty_threshold,mqs.penalty_action,mqs.recovery_interval_minutes,mqs.enabled,mqs.revision,mqs.custom_question_ids,
 mqs.next_run_at,mqs.last_run_id,mqs.last_run_at,mqs.last_run_status,mqs.lease_until,`

const accountSchedulesSQL = qualityScheduleColumns + `aqe.action,aqe.recovery_due_at,a.status,mqs.created_at,mqs.updated_at,'account' AS scope,` + legacyFamilySQL + ` AS protocol
 FROM juhe_business.model_quality_schedules mqs JOIN juhe_business.accounts a ON a.id=mqs.account_id AND a.deleted_at IS NULL
 LEFT JOIN juhe_business.account_quality_enforcements aqe ON aqe.account_id=mqs.account_id AND aqe.state='active'`

const modelSchedulesSQL = qualityScheduleColumns + `CASE WHEN mqs.enforced=1 THEN 'quality_isolate' END AS action,
 mqs.recovery_due_at,a.status,mqs.created_at,mqs.updated_at,'model' AS scope,mqs.protocol
 FROM juhe_business.model_quality_targets mqs
 JOIN juhe_business.accounts a ON a.id=mqs.account_id AND a.deleted_at IS NULL AND mqs.deleted_at IS NULL`

// Both APIs lock the same owning account before checking the other scope.
// The unique index separately fences two model-scoped inserts.
func (m *BusinessQualityManager) writeSchedule(ctx context.Context, systemID, accountID, model, protocol, previousModel, stmt string, args ...any) (sql.Result, error) {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var legacyFamily string
	err = tx.QueryRowContext(ctx, "SELECT "+legacyFamilySQL+` FROM juhe_business.accounts a WHERE id=$1 AND system_account_id=$2 AND deleted_at IS NULL FOR UPDATE`, accountID, systemID).Scan(&legacyFamily)
	if err != nil {
		return nil, err
	}
	var conflict bool
	// An unchanged target cannot introduce a new collision. In particular
	// both existing plans must remain editable after a protocol change.
	if previousModel != model && protocol == "" {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM juhe_business.model_quality_targets WHERE account_id=$1 AND model=$2 AND protocol=$3)`, accountID, model, legacyFamily).Scan(&conflict)
	} else if previousModel != model && protocol == legacyFamily {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM juhe_business.model_quality_schedules WHERE account_id=$1 AND model=$2)`, accountID, model).Scan(&conflict)
	}
	if err != nil {
		return nil, err
	}
	if conflict {
		return nil, errors.New("该模型与协议已有其他范围的质量计划，请编辑原计划")
	}
	res, err := tx.ExecContext(ctx, m.bind(stmt), args...)
	if err != nil {
		return nil, err
	}
	return res, tx.Commit()
}

func modelTierNextRunAt(ctx context.Context, db *sql.DB, accountID, model string, active, idle int, now time.Time) (string, error) {
	if active != idle {
		var used bool
		cutoff := now.UTC().Add(-time.Duration(scheduleActiveWindowMinutes(active)) * time.Minute)
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM juhe_usage.usage_records u
 WHERE u.traffic_source='gateway' AND u.model=$2 AND u.created_at>$3 AND u.created_at<=$4
 AND (u.account_id=$1 OR u.account_id IN (
   SELECT id FROM juhe_business.accounts WHERE authorization_instance_source_account_id=$1)))`,
			accountID, model, cutoff.Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano)).Scan(&used)
		if err != nil {
			return "", fmt.Errorf("读取质量目标真实业务使用时间: %w", err)
		}
		if used {
			idle = active
		}
	}
	return now.UTC().Add(time.Duration(idle) * time.Minute).Format(time.RFC3339Nano), nil
}

func (m *BusinessQualityManager) createModelSchedule(ctx context.Context, systemID string, input QualityScheduleInput) (QualityScheduleView, error) {
	if err := m.checkTarget(ctx, systemID, input.AccountID, input.Model, input.Protocol); err != nil {
		return QualityScheduleView{}, err
	}
	now := time.Now().UTC()
	next, err := modelTierNextRunAt(ctx, m.db, input.AccountID, input.Model, input.ActiveIntervalMinutes, input.IdleIntervalMinutes, now)
	if err != nil {
		return QualityScheduleView{}, err
	}
	id := newID("mqt")
	stamp := now.Format(time.RFC3339Nano)
	res, err := m.writeSchedule(ctx, systemID, input.AccountID, input.Model, input.Protocol, "", `INSERT INTO juhe_business.model_quality_targets
 (id,system_account_id,account_id,model,protocol,active_interval_minutes,idle_interval_minutes,penalty_failure_threshold,penalty_threshold,
 recovery_interval_minutes,enabled,custom_question_ids,next_run_at,created_at,updated_at)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id,model,protocol) DO NOTHING`,
		id, systemID, input.AccountID, input.Model, input.Protocol, input.ActiveIntervalMinutes, input.IdleIntervalMinutes,
		input.PenaltyFailureThreshold, input.PenaltyThreshold, input.RecoveryIntervalMinutes, boolIntQuality(input.Enabled == nil || *input.Enabled),
		qualityQuestionIdsJSONValue(input.CustomQuestionIds), next, stamp, stamp)
	if err != nil {
		return QualityScheduleView{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return QualityScheduleView{}, errors.New("该目标已有计划或仍在隔离复检中，请编辑原计划或等待复检")
	}
	return m.scheduleByID(ctx, systemID, id)
}

func (m *BusinessQualityManager) deleteModelSchedule(ctx context.Context, systemID, id string) (bool, error) {
	var changed bool
	err := m.db.QueryRowContext(ctx, `WITH removed AS (
 DELETE FROM juhe_business.model_quality_targets WHERE id=$1 AND system_account_id=$2 AND enforced=0 AND deleted_at IS NULL RETURNING id
 ), retired AS (
 UPDATE juhe_business.model_quality_targets SET enabled=0,deleted_at=$3,updated_at=$3,revision=revision+1
 WHERE id=$1 AND system_account_id=$2 AND enforced=1 AND deleted_at IS NULL RETURNING id)
 SELECT EXISTS (SELECT id FROM removed UNION ALL SELECT id FROM retired)`, id, systemID, time.Now().UTC().Format(time.RFC3339Nano)).Scan(&changed)
	return changed, err
}
