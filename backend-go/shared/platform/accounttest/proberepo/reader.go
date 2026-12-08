package proberepo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
)

// EffectiveAvailabilityLimitations 说明 effectiveAvailability 派生的已知边界
// （迁移报告同步披露，不构成静默降级）：
//  1. gateway 运行态分支（runtime_precheck_pending / runtime_local_suppressed /
//     runtime_half_open / runtime_precheck_failed）依赖网关进程内的运行态缓存，
//     jobs 进程不可读。这些分支只影响“是否跳过探针”，不影响状态写入正确性
//     （写入路径全部带 dispatch_revision / status / updated_at CAS 围栏），
//     表现为 jobs 可能对 Node 会跳过的账户多发起一次无害探针。
//  2. 授权实例的授权额度跳过分支已随授权额度退役（revision 31）整体移除，
//     不再是迁移缺口。
//  3. 模型目录（provider model catalog）的 imageOnly 协议分支未迁移；
//     health_check_endpoint_mode 显式配置为 images_json 时仍走 Images 探针。

// AccountForTestView 是 find_account_for_test 的完整投影（含凭据）。
type AccountForTestView struct {
	accountquality.AccountForTest
	// ProviderCode 投影自 accounts.connection_driver_code（供应商解耦 §8：旧
	// provider_code 身份列退役；revision 45 起 vendor_code 列已删，连接驱动
	// 身份唯一载体为 connection_driver_code）。account_type/oauth_type 列已随
	// revision 39
	// DROP（PLAN-20261130T030430596Z）：账户只剩 API Key 一种形态。
	ProviderCode              string
	ProviderProtocolProfileID string
	ClientCompatibility       string
	ProtocolVersion           string
	HealthCheckModel          string
	HealthCheckEndpointMode   string
	SupportedModels           []string
	Credentials               map[string]any
	APIKeyRuntime             map[string]string // fingerprint -> status
	// EffectiveAvailabilityStatus 为不可用时的 status 值（诊断用）。
	EffectiveAvailabilityStatus string
	HasEffectiveStatus          bool
	// AvailabilityLimited 为 true 表示第 1/2 类不可用分支未参与派生。
	AvailabilityLimited bool
	// BackgroundProbeEnabled 是后台自动探测总开关（accounts.background_probe_enabled）；
	// W1 起授权实例行跟随来源账户同步，读本行列即为生效值。nil 表示列异常
	// 缺失（理论不可达，NOT NULL DEFAULT 1），消费端按开启处理。
	BackgroundProbeEnabled *bool
	// AvailabilityScheduleGate 是时间计划闸门（accounts.availability_schedule_gate）：
	// nil / 1 = 当前在计划窗口内或未配置，0 = 时段外。恢复探针必须尊重该闸门，
	// 不得在时段外向上游发真实诊断（DR-30）。
	AvailabilityScheduleGate *int
	// CapabilityDomain 是账户能力域投影（accounts.capability_domain，授权实例
	// 按来源账户 COALESCE）。五域退役修订（AI 账户上游接口能力设计 §5）：探针
	// 读侧把它带进 accountprobe.View，五域账户连接测试按域默认形态集圈定输入。
	CapabilityDomain string
}

// accountRowSQL 是账户主查询（owner + authorized instance 双路径合一）。
// 供应商解耦读侧契约：身份列 connection_driver_code 替代 provider_code/
// client_compatibility（revision 45 起 vendor_code 列已删）；
// 授权实例行不承载资源事实（设计 §2.1），connection_driver_code/credentials_encrypted
// 均按来源账户 CASE 投影（实例行的凭据只是 "{}" 占位，解密会失败）。
// revision 39 起 account_type/oauth_type 列已 DROP，不再出现在读侧
// （PLAN-20261130T030430596Z）。
// 健康检查模型读 v27 契约支持项（自定义模型设计 §5.4 / 检查模型设计 §2）：
// health_check_model 文本列已随 revision 37 退役，改经
// health_check_supported_model_id 复合引用（(account_id,id) →
// account_supported_models）读 upstream_model 具体名；授权实例自身引用为
// NULL，运行时读来源账户的有效值。JOIN 缺失（引用悬空）时投影 NULL →
// 扫描侧空串，由上层按检查模型缺失 fail-closed，不回退其他模型名。
// revision 38（设计 §9.11）：accounts.protocol_code / protocol_version 列已
// 退役，改由 accountidentity 派生片段投影——资源账户按自身连接 surface 派生，
// 授权实例按实例读口径投影到来源账户连接（无连接行兜底 openai 族，与写侧
// deriveConnectionProtocolContext 媒体兜底一致）。
var accountRowSQL = `
    SELECT a.id, a.system_account_id, a.name,
      a.status, a.schedulable,
      CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.connection_driver_code ELSE COALESCE(src.connection_driver_code, a.connection_driver_code) END,
      CASE WHEN a.authorization_instance_authorization_id IS NULL THEN ` + accountidentity.ProtocolCodeSQL("a.id") + ` ELSE ` + accountidentity.ProtocolCodeSQL("src.id") + ` END,
      CASE WHEN a.authorization_instance_authorization_id IS NULL THEN ` + accountidentity.ProtocolVersionSQL("a.id") + ` ELSE ` + accountidentity.ProtocolVersionSQL("src.id") + ` END,
      COALESCE(a_check.upstream_model, src_check.upstream_model),
      CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.health_check_endpoint_mode ELSE COALESCE(src.health_check_endpoint_mode, a.health_check_endpoint_mode) END,
      a.account_expires_at, a.cooldown_until,
      a.last_error_code, a.last_error_message,
      CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.credentials_encrypted ELSE src.credentials_encrypted END,
      a.authorization_instance_authorization_id, a.authorization_instance_source_account_id,
      a.authorization_instance_owner_system_account_id,
      src.status AS source_status, src.schedulable AS source_schedulable,
      src.account_expires_at AS source_account_expires_at, src.cooldown_until AS source_cooldown_until,
      src.last_error_code AS source_last_error_code, src.last_error_message AS source_last_error_message,
      auth.status AS authorization_status, auth.expires_at AS authorization_expires_at,
      auth.resource_owner_system_account_id AS authorization_resource_owner_system_account_id,
      (SELECT ga.group_id
        FROM %s ga
        WHERE ga.account_id = a.id AND ga.system_account_id = a.system_account_id AND ga.enabled = 1
        ORDER BY ga.updated_at DESC, ga.group_id ASC, ga.account_id ASC
        LIMIT 1) AS bound_group_id,
      a.background_probe_enabled,
      a.availability_schedule_gate,
      CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.capability_domain ELSE COALESCE(src.capability_domain, a.capability_domain) END
    FROM %s a
    LEFT JOIN %s src ON src.id = a.authorization_instance_source_account_id AND src.deleted_at IS NULL
    LEFT JOIN %s auth ON auth.id = a.authorization_instance_authorization_id
    LEFT JOIN %s a_check ON a_check.account_id = a.id AND a_check.id = a.health_check_supported_model_id
    LEFT JOIN %s src_check ON src_check.account_id = src.id AND src_check.id = src.health_check_supported_model_id

`

// FindAccountForTest 实现 accountquality.AccountReader（Node find_account_for_test
// 的被消费字段投影；internal 全域访问语义）。
func (s *Store) FindAccountForTest(ctx context.Context, accountID string) (*accountquality.AccountForTest, error) {
	view, err := s.LoadAccountForTest(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if view == nil {
		return nil, nil
	}
	summary := view.AccountForTest
	return &summary, nil
}

// LoadAccountForTest 返回完整视图（含凭据与可用性派生输入）。
func (s *Store) LoadAccountForTest(ctx context.Context, accountID string) (*AccountForTestView, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, nil
	}
	query := fmt.Sprintf(accountRowSQL+`
    WHERE a.id = ? AND a.deleted_at IS NULL
    LIMIT 1
  `, s.table("group_accounts"), s.table("accounts"), s.table("accounts"), s.table("resource_authorizations"),
		s.table("account_supported_models"), s.table("account_supported_models"))
	var (
		view                                 AccountForTestView
		id, systemID, name                   sql.NullString
		status                               sql.NullString
		schedulable                          any
		vendorCode                           sql.NullString
		protocolCode, protocolVersion        sql.NullString
		healthModel, healthMode              sql.NullString
		expiresAt, cooldownUntil             sql.NullString
		lastErrorCode, lastErrorMessage      sql.NullString
		credentials                          sql.NullString
		authzID, sourceID, authzOwner        sql.NullString
		sourceStatus                         sql.NullString
		sourceSchedulable                    any
		sourceExpiresAt, sourceCooldownUntil sql.NullString
		sourceErrorCode, sourceErrorMessage  sql.NullString
		authorizationStatus, authzExpiresAt  sql.NullString
		authzResourceOwner                   sql.NullString
		boundGroupID                         sql.NullString
		backgroundProbeEnabled               any
		availabilityScheduleGate             sql.NullInt64
		capabilityDomain                     sql.NullString
	)
	row := s.db.QueryRowContext(ctx, s.bind(query), accountID)
	if err := row.Scan(&id, &systemID, &name, &status, &schedulable,
		&vendorCode, &protocolCode, &protocolVersion,
		&healthModel, &healthMode, &expiresAt, &cooldownUntil,
		&lastErrorCode, &lastErrorMessage, &credentials,
		&authzID, &sourceID, &authzOwner,
		&sourceStatus, &sourceSchedulable,
		&sourceExpiresAt, &sourceCooldownUntil, &sourceErrorCode, &sourceErrorMessage,
		&authorizationStatus, &authzExpiresAt, &authzResourceOwner,
		&boundGroupID, &backgroundProbeEnabled, &availabilityScheduleGate, &capabilityDomain); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	// 资源事实归属（设计 §2.1）：授权实例行自身只保留调度/运行态与占位凭据，
	// 凭据、支持模型与 Key 运行态都按来源账户读取。accountRowSQL 已把实例的
	// credentials_encrypted 投影为来源封装，此处解密失败仍按候选缺失处理。
	resourceAccountID := resolveResourceAccountID(id.String, authzID.String, sourceID.String)
	credentialsMap, err := s.DecryptCredentials(credentials.String)
	if err != nil {
		// Node openAIAccountSecretFromRow：解密失败按候选缺失处理。
		return nil, nil
	}
	supportedModels, err := s.loadSupportedModels(ctx, resourceAccountID)
	if err != nil {
		return nil, err
	}
	apiKeyRuntime, err := s.loadAPIKeyRuntimeStatuses(ctx, resourceAccountID)
	if err != nil {
		return nil, err
	}
	nowMS := s.nowMS()
	available, statusValue, hasStatus, limited, deriveErr := s.deriveEffectiveAvailability(deriveInput{
		accessType:             ternary(authzID.String != "", "authorized", "owner"),
		boundGroupID:           boundGroupID.String,
		status:                 status.String,
		schedulable:            truthy(schedulable),
		expiresAt:              expiresAt.String,
		cooldownUntil:          cooldownUntil.String,
		lastErrorCode:          lastErrorCode.String,
		lastErrorMessage:       lastErrorMessage.String,
		authorizationStatus:    authorizationStatus.String,
		authorizationExpiresAt: authzExpiresAt.String,
		sourceID:               sourceID.String,
		sourceStatus:           sourceStatus.String,
		sourceSchedulable:      sourceSchedulable == nil || truthy(sourceSchedulable),
		sourceExpiresAt:        sourceExpiresAt.String,
		sourceCooldownUntil:    sourceCooldownUntil.String,
		sourceErrorCode:        sourceErrorCode.String,
		sourceErrorMessage:     sourceErrorMessage.String,
		credentials:            credentialsMap,
		apiKeyRuntime:          apiKeyRuntime,
		nowMS:                  nowMS,
	})
	if deriveErr != nil {
		// BUG-0180：账户行时间戳脏数据按错误上抛（原 panic 会使长运行
		// probe worker 进入崩溃循环），由调用方按候选缺失/读取失败处理。
		return nil, deriveErr
	}
	// 手动模式开关位随账户行一次带出（W1 起授权实例行跟随来源同步，读本行
	// 列即为生效值）；列驱动保证非 NULL，nil 防御只为扫描形状异常时不误伤。
	var backgroundProbeEnabledPtr *bool
	if backgroundProbeEnabled != nil {
		enabled := truthy(backgroundProbeEnabled)
		backgroundProbeEnabledPtr = &enabled
	}
	// 闸门列可空：NULL 表示未配置/无计划（按开放处理）；显式 0 才是时段外。
	var availabilityScheduleGatePtr *int
	if availabilityScheduleGate.Valid {
		gate := int(availabilityScheduleGate.Int64)
		availabilityScheduleGatePtr = &gate
	}
	view.AccountForTest = accountquality.AccountForTest{
		ID:                     id.String,
		Name:                   name.String,
		Status:                 status.String,
		Schedulable:            truthy(schedulable),
		BoundGroupID:           boundGroupID.String,
		OwnerSystemAccountID:   systemID.String,
		SystemAccountID:        systemID.String,
		ProtocolCode:           protocolCode.String,
		AccountExpiresAt:       expiresAt.String,
		EffectiveAvailable:     available,
		HasEffectiveAvail:      true,
		BackgroundProbeEnabled: backgroundProbeEnabledPtr,
	}
	view.AvailabilityScheduleGate = availabilityScheduleGatePtr
	view.ProviderCode = vendorCode.String
	view.ProtocolVersion = protocolVersion.String
	view.HealthCheckModel = healthModel.String
	view.HealthCheckEndpointMode = healthMode.String
	view.SupportedModels = supportedModels
	view.Credentials = credentialsMap
	view.APIKeyRuntime = apiKeyRuntime
	view.EffectiveAvailabilityStatus = statusValue
	view.HasEffectiveStatus = hasStatus
	view.AvailabilityLimited = limited
	view.BackgroundProbeEnabled = backgroundProbeEnabledPtr
	view.CapabilityDomain = capabilityDomain.String
	return &view, nil
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed == 1
	case int:
		return typed == 1
	}
	return false
}

// resolveResourceAccountID 是设计 §2.1 的资源事实归属解析：
// resource_account_id = COALESCE(authorization_instance_source_account_id, id)。
func resolveResourceAccountID(accountID, authorizationID, sourceID string) string {
	if strings.TrimSpace(authorizationID) != "" && strings.TrimSpace(sourceID) != "" {
		return sourceID
	}
	return accountID
}

func ternary(condition bool, whenTrue, whenFalse string) string {
	if condition {
		return whenTrue
	}
	return whenFalse
}

// loadSupportedModels 读取账户支持模型的探针侧名字空间。目标 schema
// account_supported_models 直存 (upstream_model, match_mode)：探针把
// health_check_supported_model_id 指向的 exact 支持项发往上游，成员校验只
// 取 exact 项；prefix 项是通配模式，不是可探测的具体模型名。
func (s *Store) loadSupportedModels(ctx context.Context, accountID string) ([]string, error) {
	query := fmt.Sprintf(`SELECT upstream_model FROM %s
    WHERE account_id = ? AND match_mode = 'exact'
    ORDER BY created_at ASC, upstream_model ASC`,
		s.table("account_supported_models"))
	rows, err := s.db.QueryContext(ctx, s.bind(query), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var models []string
	seen := map[string]bool{}
	for rows.Next() {
		var model sql.NullString
		if err := rows.Scan(&model); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(model.String)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		models = append(models, text)
	}
	return models, rows.Err()
}

// loadModelMappings 读取账户（授权实例取来源账户）启用的模型映射，并把目标
// 支持项反解为具体/通配上游名与匹配模式。目标名与模式直接取
// account_supported_models.upstream_model / match_mode；探针的映射解析与网关
// 运行时 accountmodel.Resolve 同源（自定义模型与模型映射设计 §6.4）。
func (s *Store) loadModelMappings(ctx context.Context, accountID string) ([]accountprobe.ModelMapping, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, nil
	}
	query := fmt.Sprintf(`SELECT m.source_model, m.source_match_mode, m.source_endpoint_family,
	    sm.upstream_model, sm.match_mode, m.target_endpoint_family
    FROM %s m
    INNER JOIN %s sm
      ON sm.account_id = m.account_id AND sm.id = m.target_supported_model_id
    WHERE m.account_id = ? AND m.enabled = 1
    ORDER BY m.source_endpoint_family ASC, m.source_model ASC`,
		s.table("account_entry_mappings"), s.table("account_supported_models"))
	rows, err := s.db.QueryContext(ctx, s.bind(query), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mappings := []accountprobe.ModelMapping{}
	for rows.Next() {
		var mapping accountprobe.ModelMapping
		if err := rows.Scan(&mapping.SourceModel, &mapping.SourceMatchMode, &mapping.SourceEndpointFamily,
			&mapping.UpstreamModel, &mapping.TargetMatchMode, &mapping.UpstreamEndpointFamily); err != nil {
			return nil, err
		}
		mapping.SourceModel = strings.TrimSpace(mapping.SourceModel)
		mapping.SourceMatchMode = strings.TrimSpace(mapping.SourceMatchMode)
		mapping.SourceEndpointFamily = strings.TrimSpace(mapping.SourceEndpointFamily)
		mapping.TargetMatchMode = strings.TrimSpace(mapping.TargetMatchMode)
		mapping.UpstreamModel = strings.TrimSpace(mapping.UpstreamModel)
		mapping.UpstreamEndpointFamily = strings.TrimSpace(mapping.UpstreamEndpointFamily)
		if mapping.SourceModel == "" || mapping.SourceEndpointFamily == "" ||
			mapping.UpstreamModel == "" || mapping.UpstreamEndpointFamily == "" {
			continue
		}
		mappings = append(mappings, mapping)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(mappings) == 0 {
		return nil, nil
	}
	return mappings, nil
}

func (s *Store) loadAPIKeyRuntimeStatuses(ctx context.Context, accountID string) (map[string]string, error) {
	query := fmt.Sprintf(`SELECT key_fingerprint, status FROM %s WHERE account_id = ?`, s.table("account_api_key_runtime_states"))
	rows, err := s.db.QueryContext(ctx, s.bind(query), accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var fingerprint, status sql.NullString
		if err := rows.Scan(&fingerprint, &status); err != nil {
			return nil, err
		}
		if fingerprint.String == "" {
			continue
		}
		states[fingerprint.String] = status.String
	}
	return states, rows.Err()
}

// deriveInput 是 effectiveAvailability 派生的输入集合。
type deriveInput struct {
	accessType             string
	boundGroupID           string
	status                 string
	schedulable            bool
	expiresAt              string
	cooldownUntil          string
	lastErrorCode          string
	lastErrorMessage       string
	authorizationStatus    string
	authorizationExpiresAt string
	sourceID               string
	sourceStatus           string
	sourceSchedulable      bool
	sourceExpiresAt        string
	sourceCooldownUntil    string
	sourceErrorCode        string
	sourceErrorMessage     string
	credentials            map[string]any
	apiKeyRuntime          map[string]string
	nowMS                  int64
}

// deriveEffectiveAvailability 移植 accountEffectiveAvailability 的 DB 分支，
// 返回 (available, blockedStatus, hasStatus, limited, err)。脏时间戳返回
// error 而非 panic（BUG-0180：长运行 worker 对脏行不得崩溃循环）。
func (s *Store) deriveEffectiveAvailability(input deriveInput) (avail bool, statusValue string, hasStatus bool, limited bool, resultErr error) {
	if input.accessType == "authorized" {
		// authorizedBindingAvailability
		if input.boundGroupID == "" {
			return false, "binding_missing", true, limited, nil
		}
		// authorizationAvailability（authorizationRuntimeBlockingStatus）
		if input.authorizationStatus != "" && input.authorizationStatus != "active" {
			return false, "authorization_unavailable", true, limited, nil
		}
		if input.authorizationExpiresAt != "" {
			expired, err := isPastInstant(input.authorizationExpiresAt, input.nowMS)
			if err != nil {
				return false, "authorization_unavailable", true, limited, nil
			}
			if expired {
				return false, "authorization_expired", true, limited, nil
			}
		}
		// 授权额度跳过分支已随授权额度退役移除（revision 31）。
		limited = true
		// sourceAccountAvailability
		if input.sourceID == "" || input.sourceStatus == "" {
			return false, "source_deleted", true, limited, nil
		}
		if input.sourceErrorCode == "account_expired" {
			return false, "source_expired", true, limited, nil
		}
		if input.sourceExpiresAt != "" {
			expired, err := isPastInstant(input.sourceExpiresAt, input.nowMS)
			if err == nil && expired {
				return false, "source_expired", true, limited, nil
			}
		}
		switch input.sourceStatus {
		case "disabled":
			return false, "source_disabled", true, limited, nil
		case "pending_test":
			return false, "source_pending_test", true, limited, nil
		case "error":
			return false, "source_error", true, limited, nil
		case "rate_limited":
			return false, "source_rate_limited", true, limited, nil
		case "temporary_unavailable":
			return false, "source_temporary_unavailable", true, limited, nil
		case "quality_isolated":
			return false, "source_quality_isolated", true, limited, nil
		}
		if input.sourceCooldownUntil != "" {
			future, err := isFutureInstant(input.sourceCooldownUntil, input.nowMS)
			if err == nil && future {
				return false, "source_cooldown", true, limited, nil
			}
		}
		if !input.sourceSchedulable {
			return false, "source_unschedulable", true, limited, nil
		}
	}
	// instanceAccountAvailability
	if input.lastErrorCode == "account_expired" {
		return false, "instance_expired", true, limited, nil
	}
	if input.expiresAt != "" {
		expired, err := isPastInstant(input.expiresAt, input.nowMS)
		if err != nil {
			return false, "", false, false, fmt.Errorf("解析 account_expires_at 失败: %w", err)
		}
		if expired {
			return false, "instance_expired", true, limited, nil
		}
	}
	switch input.status {
	case "disabled":
		return false, "instance_disabled", true, limited, nil
	case "pending_test":
		return false, "instance_pending_test", true, limited, nil
	case "error":
		return false, "instance_error", true, limited, nil
	case "rate_limited":
		return false, "instance_rate_limited", true, limited, nil
	case "temporary_unavailable":
		return false, "instance_temporary_unavailable", true, limited, nil
	case "quality_isolated":
		return false, "instance_quality_isolated", true, limited, nil
	}
	if input.cooldownUntil != "" {
		future, err := isFutureInstant(input.cooldownUntil, input.nowMS)
		if err != nil {
			return false, "", false, false, fmt.Errorf("解析 cooldown_until 失败: %w", err)
		}
		if future {
			return false, "instance_cooldown", true, limited, nil
		}
	}
	if !input.schedulable {
		return false, "instance_unschedulable", true, limited, nil
	}
	// apiKeyPoolAvailability：全部 Key 不可用（runtime 状态缺省视为 active）。
	if s.allKeysUnavailable(input.credentials, input.apiKeyRuntime) {
		return false, "api_key_pool_unavailable", true, limited, nil
	}
	// runtimeAvailability 分支（gateway 进程内运行态）未迁移。
	limited = limited || input.accessType == "authorized"
	return true, "", false, limited, nil
}

func (s *Store) allKeysUnavailable(credentials map[string]any, runtime map[string]string) bool {
	if credentials == nil {
		return false
	}
	entries := s.AccountAPIKeyEntries(credentials)
	if len(entries) < 2 {
		return false
	}
	for _, entry := range entries {
		status, ok := runtime[entry.Fingerprint]
		if !ok || status == "active" || status == "" {
			return false
		}
	}
	return true
}

func isPastInstant(value string, nowMS int64) (bool, error) {
	timestamp, err := instantMS(value)
	if err != nil {
		return false, err
	}
	return timestamp <= nowMS, nil
}

func isFutureInstant(value string, nowMS int64) (bool, error) {
	timestamp, err := instantMS(value)
	if err != nil {
		return false, err
	}
	return timestamp > nowMS, nil
}

func instantMS(value string) (int64, error) {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return 0, fmt.Errorf("时间戳必须是带 Z 或数值 offset 的 RFC3339 时间：%s", value)
	}
	return parsed.UnixMilli(), nil
}

// ---- find_openai_account_for_group ----

// CandidateAccount 是 find_openai_account_for_group 的窄投影（含凭据）。
type CandidateAccount struct {
	accountquality.OpenAIAccountCandidate
	AccountOwnerSystemAccountID string
	CredentialSourceAccountID   string
	// ProviderCode 投影自资源账户 connection_driver_code（供应商解耦 §8；
	// revision 45 起 vendor_code 列已删）；
	// ProviderProtocolProfileID 由资源账户健康检查连接的 connection_preset_code
	// 经 exactkeyprobe.ConnectionPresetProfileID 派生（下游 profile_* 形状不变）；
	// ClientCompatibility 随目标 schema 删除恒为空（codex_responses 兼容画像
	// 形态按设计退役）。account_type/oauth_type 列已随 revision 39 DROP
	// （PLAN-20261130T030430596Z），账户只剩 API Key 一种形态。
	ProviderCode              string
	ProviderProtocolProfileID string
	ClientCompatibility       string
	ProtocolCode              string
	ProtocolVersion           string
	ProxyURL                  string
	// BaseURL 取自资源账户健康检查连接行 base_url（探针上游地址；凭据 JSON
	// 不再承载 base_url，设计 §2.1）。
	BaseURL              string
	ConnectionPresetCode string
	ConnectionModes      []string
	Credentials          map[string]any
	APIKeys              []string
	// SelectedAPIKey 为默认凭据（无 Key 池条目时使用；API Key 取首把 Key）。
	SelectedAPIKey string
	APIKeyEntries  []KeyEntry
	// ModelMappings 是账户（授权实例取来源账户）启用中的模型映射；探针按本次
	// 人工测试选择的 model/mode 应用一跳上游路由。
	ModelMappings []accountprobe.ModelMapping
	// AvailabilityScheduleGate 是账户时间计划闸门（nil/1 开放，0 时段外）；
	// 恢复探针据此跳过时段外上游诊断（DR-30）。
	AvailabilityScheduleGate *int
}

// FindAccountForGroup 实现 accountquality.AccountReader（ignoreAvailability=true
// 路径：分组访问 + 绑定 + 账户行 + 来源账户 + 凭据解密）。
func (s *Store) FindAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*accountquality.OpenAIAccountCandidate, error) {
	candidate, err := s.LoadAccountForGroup(ctx, groupID, accountID, systemAccountID)
	if err != nil {
		return nil, err
	}
	if candidate == nil {
		return nil, nil
	}
	summary := candidate.OpenAIAccountCandidate
	return &summary, nil
}

// LoadAccountForGroup 返回完整候选。
func (s *Store) LoadAccountForGroup(ctx context.Context, groupID, accountID, systemAccountID string) (*CandidateAccount, error) {
	groupOwner, ok, err := s.resolveGroupAccess(ctx, groupID, systemAccountID)
	if err != nil || !ok {
		return nil, err
	}
	bindingQuery := fmt.Sprintf(`
    SELECT 1 FROM %s
    WHERE group_id = ? AND system_account_id = ? AND account_id = ? AND enabled = 1
    LIMIT 1
  `, s.table("group_accounts"))
	var one int
	if err := s.db.QueryRowContext(ctx, s.bind(bindingQuery), groupID, groupOwner, accountID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	query := fmt.Sprintf(`
    SELECT a.id, a.system_account_id, a.name, a.status, a.connection_driver_code,
	  `+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("a"))+` AS protocol_code,
	  `+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("a"))+` AS protocol_version,
	      a.config_revision, a.dispatch_revision, a.credentials_encrypted, a.proxy_profile_id,
      a.availability_schedule_gate,
      a.authorization_instance_authorization_id, a.authorization_instance_source_account_id,
      a.authorization_instance_owner_system_account_id,
	  src.id AS resource_account_id, src.connection_driver_code AS resource_vendor_code,
	  `+accountidentity.ProtocolCodeSQL("src.id")+` AS resource_protocol_code,
	  `+accountidentity.ProtocolVersionSQL("src.id")+` AS resource_protocol_version,
      src.status AS resource_status,
	      src.credentials_encrypted AS resource_credentials_encrypted, src.proxy_profile_id AS resource_proxy_profile_id,
	      COALESCE(a.proxy_pool_id, ''), COALESCE(src.proxy_pool_id, ''),
	      pool.enabled, lease.proxy_profile_id,
	      lease_profile.enabled, COALESCE(lease_profile.pool_health_status, 'unknown'),
	      lease_member.enabled, lease_profile.pool_health_failure_streak
    FROM %s a
    LEFT JOIN %s src ON src.id = a.authorization_instance_source_account_id AND src.deleted_at IS NULL
    LEFT JOIN %s pool ON pool.id = CASE
        WHEN COALESCE(src.proxy_pool_id, '') <> '' THEN src.proxy_pool_id
        WHEN a.authorization_instance_source_account_id IS NOT NULL THEN NULL
        ELSE a.proxy_pool_id
      END
    LEFT JOIN %s lease ON lease.account_id = COALESCE(a.authorization_instance_source_account_id, a.id)
      AND lease.pool_id = pool.id
    LEFT JOIN %s lease_member ON lease_member.pool_id = lease.pool_id
      AND lease_member.proxy_profile_id = lease.proxy_profile_id
    LEFT JOIN %s lease_profile ON lease_profile.id = lease.proxy_profile_id
    WHERE a.id = ? AND a.deleted_at IS NULL
    LIMIT 1
  `, s.table("accounts"), s.table("accounts"), s.table("proxy_pools"), s.table("account_proxy_leases"), s.table("proxy_pool_members"), s.table("proxy_profiles"))
	var (
		id, systemID, name, status                sql.NullString
		vendor, protocolCode, protocolVersion     sql.NullString
		credentials                               sql.NullString
		proxyProfileID                            sql.NullString
		availabilityScheduleGate                  sql.NullInt64
		authzID, sourceID, authzOwner             sql.NullString
		resourceAccountID, resourceVendor         sql.NullString
		resourceProtocol, resourceProtocolVersion sql.NullString
		resourceStatus                            sql.NullString
		resourceCredentials                       sql.NullString
		resourceProxyProfileID                    sql.NullString
		proxyPoolID, resourceProxyPoolID          sql.NullString
		leaseProxyProfileID                       sql.NullString
		leaseProxyHealth                          sql.NullString
		proxyPoolEnabled, leaseProxyEnabled       sql.NullBool
		leaseMemberEnabled                        sql.NullBool
		leaseProxyStreak                          sql.NullInt64
		configRevision, dispatchRevision          sql.NullInt64
	)
	row := s.db.QueryRowContext(ctx, s.bind(query), accountID)
	if err := row.Scan(&id, &systemID, &name, &status, &vendor,
		&protocolCode, &protocolVersion,
		&configRevision, &dispatchRevision, &credentials, &proxyProfileID, &availabilityScheduleGate,
		&authzID, &sourceID, &authzOwner,
		&resourceAccountID, &resourceVendor,
		&resourceProtocol, &resourceProtocolVersion,
		&resourceStatus,
		&resourceCredentials, &resourceProxyProfileID,
		&proxyPoolID, &resourceProxyPoolID, &proxyPoolEnabled, &leaseProxyProfileID,
		&leaseProxyEnabled, &leaseProxyHealth, &leaseMemberEnabled, &leaseProxyStreak); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	_ = configRevision
	// resolveOpenAIAccountAccess 窄投影。
	accessOwner := systemAccountID
	accountAccessType := ""
	switch {
	case authzID.String != "":
		if systemID.String != systemAccountID {
			return nil, nil
		}
		authorizationOwner, ok, err := s.activeAuthorizationOwnerByID(ctx, authzID.String, systemAccountID)
		if err != nil || !ok {
			return nil, err
		}
		accessOwner = authorizationOwner
		accountAccessType = "account_authorized"
	case systemID.String == systemAccountID:
		accountAccessType = "owner"
	default:
		return nil, nil
	}
	resourceCredentialsText := resourceCredentials.String
	if resourceCredentialsText == "" {
		resourceCredentialsText = credentials.String
	}
	resourceVendorValue := resourceVendor.String
	if resourceVendorValue == "" {
		resourceVendorValue = vendor.String
	}
	resourceProtocolValue := resourceProtocol.String
	if resourceProtocolValue == "" {
		resourceProtocolValue = protocolCode.String
	}
	resourceProtocolVersionValue := resourceProtocolVersion.String
	if resourceProtocolVersionValue == "" {
		resourceProtocolVersionValue = protocolVersion.String
	}
	credentialsMap, err := s.DecryptCredentials(resourceCredentialsText)
	if err != nil {
		return nil, nil
	}
	// 有效代理目标（代理池设计 §5.2/§7.5）：source pool > source profile >
	// 实例自身 direct profile；实例自身 pool 不参与。池绑定只使用已固化租约
	// 成员；池停用/租约缺失/成员不可分配时该探针明确失败，不直连。
	effectivePoolID := proxyPoolID.String
	if resourceAccountID.String != "" {
		effectivePoolID = resourceProxyPoolID.String
	}
	if strings.TrimSpace(effectivePoolID) != "" {
		configuredProfile := proxyProfileID.String
		if resourceAccountID.String != "" {
			configuredProfile = resourceProxyProfileID.String
		}
		if strings.TrimSpace(configuredProfile) != "" {
			return nil, fmt.Errorf("账户 %s 代理与代理池同时绑定（数据损坏），探针不直连", id.String)
		}
	}
	resolvedProxyProfileID := ""
	if strings.TrimSpace(effectivePoolID) != "" {
		if !proxyPoolEnabled.Valid || !proxyPoolEnabled.Bool {
			return nil, fmt.Errorf("账户 %s 代理池不存在或已停用，探针不直连", id.String)
		}
		if !leaseProxyProfileID.Valid || strings.TrimSpace(leaseProxyProfileID.String) == "" {
			return nil, fmt.Errorf("账户 %s 代理池租约不可用，探针不直连", id.String)
		}
		if !leaseProxyEnabled.Valid || !leaseProxyEnabled.Bool ||
			!leaseMemberEnabled.Valid || !leaseMemberEnabled.Bool ||
			!leaseProxyStreak.Valid || leaseProxyStreak.Int64 >= 3 ||
			strings.EqualFold(strings.TrimSpace(leaseProxyHealth.String), "dead") {
			return nil, fmt.Errorf("账户 %s 代理池成员不可分配，探针不直连", id.String)
		}
		resolvedProxyProfileID = strings.TrimSpace(leaseProxyProfileID.String)
	} else if resourceAccountID.String != "" && strings.TrimSpace(resourceProxyProfileID.String) != "" {
		resolvedProxyProfileID = strings.TrimSpace(resourceProxyProfileID.String)
	} else {
		resolvedProxyProfileID = strings.TrimSpace(proxyProfileID.String)
	}
	proxyURL, err := s.loadProxyURL(ctx, resolvedProxyProfileID)
	if err != nil {
		return nil, err
	}
	// 探针连接面：资源账户的健康检查连接优先，否则 enabled 连接按 id 升序
	// 首个（多连接账户的确定性取法；注释契约与 jobs direct input reader 一致）。
	connection, err := s.loadProbeConnection(ctx, resolveResourceAccountID(id.String, authzID.String, sourceID.String))
	if err != nil {
		return nil, err
	}
	connectionPreset := ""
	connectionBaseURL := ""
	var connectionModes []string
	if connection != nil {
		connectionPreset = connection.presetCode
		connectionBaseURL = connection.baseURL
		modes, err := s.loadConnectionModes(ctx, connection.id)
		if err != nil {
			return nil, err
		}
		connectionModes = modes
	}
	profileID, _ := exactkeyprobe.ConnectionPresetProfileID(connectionPreset)
	entries := s.AccountAPIKeyEntries(credentialsMap)
	selectedKey := ""
	if len(entries) > 0 {
		selectedKey = entries[0].Key
	}
	if selectedKey == "" {
		return nil, nil
	}
	apiKeys := make([]string, 0, len(entries))
	for _, entry := range entries {
		apiKeys = append(apiKeys, entry.Key)
	}
	var availabilityScheduleGatePtr *int
	if availabilityScheduleGate.Valid {
		gate := int(availabilityScheduleGate.Int64)
		availabilityScheduleGatePtr = &gate
	}
	candidate := &CandidateAccount{
		OpenAIAccountCandidate: accountquality.OpenAIAccountCandidate{
			ID:                  id.String,
			Name:                name.String,
			Status:              status.String,
			DispatchRevision:    dispatchRevision.Int64,
			HasDispatchRevision: dispatchRevision.Valid,
			QuotaRecoveryPolicy: mapField(credentialsMap, "quota_recovery_policy"),
		},
		AccountOwnerSystemAccountID: accessOwner,
		CredentialSourceAccountID:   resourceAccountID.String,
		ProviderCode:                resourceVendorValue,
		ProviderProtocolProfileID:   profileID,
		ProtocolCode:                resourceProtocolValue,
		ProtocolVersion:             resourceProtocolVersionValue,
		ProxyURL:                    proxyURL,
		BaseURL:                     connectionBaseURL,
		ConnectionPresetCode:        connectionPreset,
		ConnectionModes:             connectionModes,
		Credentials:                 credentialsMap,
		APIKeys:                     apiKeys,
		SelectedAPIKey:              selectedKey,
		APIKeyEntries:               entries,
		AvailabilityScheduleGate:    availabilityScheduleGatePtr,
	}
	// 账户模型映射按事实账户装载（授权实例取来源账户，源被软删/缺失时回落实例
	// 行），与网关选项上下文的 COALESCE(source_accounts.id, accounts.id) 同口径。
	mappingAccountID := strings.TrimSpace(resourceAccountID.String)
	if mappingAccountID == "" {
		mappingAccountID = id.String
	}
	mappings, err := s.loadModelMappings(ctx, mappingAccountID)
	if err != nil {
		return nil, err
	}
	candidate.ModelMappings = mappings
	_ = accountAccessType
	_ = resourceStatus
	_ = configRevision
	return candidate, nil
}

// probeConnection 是资源账户探针连接面的窄投影。
type probeConnection struct {
	id         string
	presetCode string
	baseURL    string
}

// loadProbeConnection 解析资源账户的探针连接：health_check_connection_id 指向
// 的连接优先，否则 enabled 连接按 id 升序首个（多连接账户的确定性取法；与
// jobs direct input reader 同一契约）。无 enabled 连接返回 (nil, nil)——探针
// 视图的 BaseURL/preset 为空，请求构造层 fail closed。
func (s *Store) loadProbeConnection(ctx context.Context, accountID string) (*probeConnection, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, nil
	}
	var healthCheckConnectionID sql.NullString
	if err := s.db.QueryRowContext(ctx, s.bind(
		`SELECT health_check_connection_id FROM `+s.table("accounts")+` WHERE id = ?`), accountID).Scan(&healthCheckConnectionID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取账户健康检查连接失败: %w", err)
	}
	query := fmt.Sprintf(`SELECT id, connection_preset_code, base_url FROM %s
    WHERE account_id = ? AND enabled = 1
    ORDER BY (id = ?) DESC, id ASC
    LIMIT 1`, s.table("account_connections"))
	var conn probeConnection
	if err := s.db.QueryRowContext(ctx, s.bind(query), accountID, healthCheckConnectionID.String).Scan(&conn.id, &conn.presetCode, &conn.baseURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取探针连接失败: %w", err)
	}
	return &conn, nil
}

// loadConnectionModes 读取连接声明的 endpoint modes（account_endpoint_modes，
// 设计 §2.1：连接面能力正规化存储，凭据 JSON 不再承载 supported_endpoint_modes）。
func (s *Store) loadConnectionModes(ctx context.Context, connectionID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(
		`SELECT endpoint_mode FROM `+s.table("account_endpoint_modes")+` WHERE connection_id = ? ORDER BY endpoint_mode ASC`), connectionID)
	if err != nil {
		return nil, fmt.Errorf("读取连接 endpoint modes 失败: %w", err)
	}
	defer rows.Close()
	var modes []string
	for rows.Next() {
		var mode sql.NullString
		if err := rows.Scan(&mode); err != nil {
			return nil, err
		}
		if text := strings.TrimSpace(mode.String); text != "" {
			modes = append(modes, text)
		}
	}
	return modes, rows.Err()
}

func mapField(credentials map[string]any, key string) map[string]any {
	if credentials == nil {
		return nil
	}
	if value, ok := credentials[key].(map[string]any); ok {
		return value
	}
	return nil
}

// resolveGroupAccess 等价 resolveGroupUsageAccessMetadata（owner + authorized
// 两分支）。供应商解耦后 groups 不再绑定 provider（路由拓扑归路由策略），
// 分组访问门禁只校验归属 + enabled；账户与分组的成员关系由调用方
// group_accounts 绑定查询承担。
func (s *Store) resolveGroupAccess(ctx context.Context, groupID, systemAccountID string) (string, bool, error) {
	query := fmt.Sprintf(`
    SELECT system_account_id, enabled
    FROM %s WHERE id = ? LIMIT 1
  `, s.table("groups"))
	var owner sql.NullString
	var enabled any
	if err := s.db.QueryRowContext(ctx, s.bind(query), groupID).Scan(&owner, &enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	if owner.String == "" || !truthy(enabled) {
		return "", false, nil
	}
	if owner.String == systemAccountID {
		return owner.String, true, nil
	}
	// 授权分组：active group authorization + 本地设置未被停用。
	authOwner, ok, err := s.activeGroupAuthorizationOwner(ctx, groupID, systemAccountID)
	if err != nil || !ok {
		return "", false, err
	}
	var localEnabled any
	localQuery := fmt.Sprintf(`
    SELECT enabled FROM %s
    WHERE authorization_id = ? AND system_account_id = ? AND group_id = ?
    LIMIT 1
  `, s.table("group_authorization_settings"))
	row := s.db.QueryRowContext(ctx, s.bind(localQuery), authOwner.authorizationID, systemAccountID, groupID)
	if err := row.Scan(&localEnabled); err == nil && !truthy(localEnabled) {
		return "", false, nil
	}
	return owner.String, true, nil
}

type authorizationRef struct {
	authorizationID string
	ownerID         string
}

func (s *Store) activeGroupAuthorizationOwner(ctx context.Context, groupID, granteeSystemAccountID string) (*authorizationRef, bool, error) {
	// expires_at 为 text 列（存量 RFC3339 文本），比较两侧显式 ::timestamptz：
	// 文本参数直接字典序比较对格式差异不稳健，time.Time 参数会被 pgx 编码成
	// Go time.String() 形态致比较恒真、过期授权放行（W27③ 越权面，2026-10-25 修复）。
	query := fmt.Sprintf(`
    SELECT id, resource_owner_system_account_id FROM %s
    WHERE resource_type = 'group' AND resource_id = ? AND grantee_system_account_id = ?
      AND status = 'active' AND (expires_at IS NULL OR expires_at::timestamptz > ?::timestamptz)
    LIMIT 1
  `, s.table("resource_authorizations"))
	var id, resourceOwner sql.NullString
	if err := s.db.QueryRowContext(ctx, s.bind(query), groupID, granteeSystemAccountID, s.timeParam(s.now())).Scan(&id, &resourceOwner); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &authorizationRef{authorizationID: id.String, ownerID: resourceOwner.String}, true, nil
}

func (s *Store) activeAuthorizationOwnerByID(ctx context.Context, authorizationID, granteeSystemAccountID string) (string, bool, error) {
	// 同 activeGroupAuthorizationOwner：expires_at text 列比较两侧 ::timestamptz
	// （W27③ 越权面修复）。
	query := fmt.Sprintf(`
    SELECT resource_owner_system_account_id FROM %s
    WHERE id = ? AND grantee_system_account_id = ? AND status = 'active' AND (expires_at IS NULL OR expires_at::timestamptz > ?::timestamptz)
    LIMIT 1
  `, s.table("resource_authorizations"))
	var owner sql.NullString
	if err := s.db.QueryRowContext(ctx, s.bind(query), authorizationID, granteeSystemAccountID, s.timeParam(s.now())).Scan(&owner); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return owner.String, true, nil
}

// HasAPIKeyEntry 实现 accountquality.AccountReader：keyFingerprint+apiKey 是否
// 仍在当前凭据池（等价 accountApiKeyEntries(...).find(...)）。
func (s *Store) HasAPIKeyEntry(ctx context.Context, candidate *accountquality.OpenAIAccountCandidate, fingerprint, apiKey string) (bool, error) {
	if candidate == nil {
		return false, nil
	}
	full, err := s.LoadAccountForGroupFull(ctx, candidate.ID)
	if err != nil {
		return false, err
	}
	if full == nil {
		return false, nil
	}
	for _, entry := range full.APIKeyEntries {
		if entry.Fingerprint == fingerprint && entry.Key == apiKey {
			return true, nil
		}
	}
	return false, nil
}

// LoadAccountForGroupFull 按账户 ID 重载候选凭据（HasAPIKeyEntry 使用）。
func (s *Store) LoadAccountForGroupFull(ctx context.Context, accountID string) (*CandidateAccount, error) {
	query := fmt.Sprintf(`
    SELECT a.id, a.name, a.status, a.connection_driver_code,
      `+accountidentity.ProtocolCodeSQL("a.id")+` AS protocol_code,
      `+accountidentity.ProtocolVersionSQL("a.id")+` AS protocol_version,
      a.config_revision, a.dispatch_revision, a.credentials_encrypted, a.system_account_id
    FROM %s a
    WHERE a.id = ? AND a.deleted_at IS NULL
    LIMIT 1
  `, s.table("accounts"))
	var (
		id, name, status                      sql.NullString
		vendor, protocolCode, protocolVersion sql.NullString
		credentials, systemID                 sql.NullString
		configRevision, dispatchRevision      sql.NullInt64
	)
	if err := s.db.QueryRowContext(ctx, s.bind(query), accountID).Scan(&id, &name, &status,
		&vendor, &protocolCode, &protocolVersion,
		&configRevision, &dispatchRevision, &credentials, &systemID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	credentialsMap, err := s.DecryptCredentials(credentials.String)
	if err != nil {
		return nil, nil
	}
	entries := s.AccountAPIKeyEntries(credentialsMap)
	selectedKey := ""
	if len(entries) > 0 {
		selectedKey = entries[0].Key
	}
	return &CandidateAccount{
		OpenAIAccountCandidate: accountquality.OpenAIAccountCandidate{
			ID:                  id.String,
			Name:                name.String,
			Status:              status.String,
			DispatchRevision:    dispatchRevision.Int64,
			HasDispatchRevision: dispatchRevision.Valid,
			QuotaRecoveryPolicy: mapField(credentialsMap, "quota_recovery_policy"),
		},
		AccountOwnerSystemAccountID: systemID.String,
		ProviderCode:                vendor.String,
		ProtocolVersion:             protocolVersion.String,
		Credentials:                 credentialsMap,
		APIKeyEntries:               entries,
		SelectedAPIKey:              selectedKey,
	}, nil
}

// LoadProbeView 实现 accountprobe.CandidateSource：为一次探针组装完整视图。
func (s *Store) LoadProbeView(ctx context.Context, req accountquality.ProbeRequest) (*accountprobe.View, error) {
	account, err := s.LoadAccountForTest(ctx, req.AccountID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, nil
	}
	systemAccountID := req.SystemAccountID
	if systemAccountID == "" {
		systemAccountID = account.OwnerSystemAccountID
	}
	if systemAccountID == "" {
		systemAccountID = account.SystemAccountID
	}
	candidate, err := s.LoadAccountForGroup(ctx, req.GroupID, req.AccountID, systemAccountID)
	if err != nil {
		return nil, err
	}
	if candidate == nil {
		return nil, nil
	}
	view := &accountprobe.View{
		AccountID:                 account.ID,
		AccountName:               account.Name,
		Status:                    candidate.Status,
		ProviderCode:              candidate.ProviderCode,
		ProtocolCode:              candidate.ProtocolCode,
		ProtocolVersion:           candidate.ProtocolVersion,
		ProviderProtocolProfileID: candidate.ProviderProtocolProfileID,
		ClientCompatibility:       candidate.ClientCompatibility,
		HealthCheckModel:          account.HealthCheckModel,
		HealthCheckEndpointMode:   account.HealthCheckEndpointMode,
		ConnectionPresetCode:      candidate.ConnectionPresetCode,
		// CapabilityDomain 随账户行带出（五域退役：五域连接测试按域默认形态集）。
		CapabilityDomain:       account.CapabilityDomain,
		SupportedModels:        account.SupportedModels,
		ModelMappings:          candidate.ModelMappings,
		BaseURL:                candidate.BaseURL,
		Credentials:            candidate.Credentials,
		SelectedAPIKey:         candidate.SelectedAPIKey,
		QuotaRecoveryPolicy:    candidate.QuotaRecoveryPolicy,
		NormalizeEndpointModes: NormalizedEndpointModes(candidate.ProtocolCode, candidate.ConnectionModes),
		ProxyURL:               candidate.ProxyURL,
	}
	entries := make([]accountprobe.KeyEntry, 0, len(candidate.APIKeyEntries))
	for _, entry := range candidate.APIKeyEntries {
		entries = append(entries, accountprobe.KeyEntry{Key: entry.Key, Fingerprint: entry.Fingerprint, Index: entry.Index})
	}
	view.APIKeyEntries = entries
	if req.FixedAPIKey != "" {
		view.FixedKey = &accountprobe.KeyEntry{Key: req.FixedAPIKey, Fingerprint: req.FixedKeyFingerprint, Index: req.FixedKeyIndex}
		view.SelectedAPIKey = req.FixedAPIKey
	}
	return view, nil
}

// AssembleProbeView 由账户完整视图与分组候选组装探针视图（LoadProbeView 的
// 纯函数投影；manualtest 保存账户路径复用同一组装，避免第二套形状）。
func AssembleProbeView(account *AccountForTestView, candidate *CandidateAccount) *accountprobe.View {
	if account == nil || candidate == nil {
		return nil
	}
	return &accountprobe.View{
		AccountID:                 account.ID,
		AccountName:               account.Name,
		Status:                    candidate.Status,
		ProviderCode:              candidate.ProviderCode,
		ProtocolCode:              candidate.ProtocolCode,
		ProtocolVersion:           candidate.ProtocolVersion,
		ProviderProtocolProfileID: candidate.ProviderProtocolProfileID,
		ClientCompatibility:       candidate.ClientCompatibility,
		HealthCheckModel:          account.HealthCheckModel,
		HealthCheckEndpointMode:   account.HealthCheckEndpointMode,
		ConnectionPresetCode:      candidate.ConnectionPresetCode,
		// CapabilityDomain 随账户行带出（五域退役：五域连接测试按域默认形态集）。
		CapabilityDomain:       account.CapabilityDomain,
		SupportedModels:        account.SupportedModels,
		ModelMappings:          candidate.ModelMappings,
		BaseURL:                candidate.BaseURL,
		Credentials:            candidate.Credentials,
		SelectedAPIKey:         candidate.SelectedAPIKey,
		QuotaRecoveryPolicy:    candidate.QuotaRecoveryPolicy,
		NormalizeEndpointModes: NormalizedEndpointModes(candidate.ProtocolCode, candidate.ConnectionModes),
		ProxyURL:               candidate.ProxyURL,
		APIKeyEntries:          candidateKeyEntries(candidate),
	}
}

// candidateKeyEntries 投影候选凭据池为探针 Key 明细。
func candidateKeyEntries(candidate *CandidateAccount) []accountprobe.KeyEntry {
	entries := make([]accountprobe.KeyEntry, 0, len(candidate.APIKeyEntries))
	for _, entry := range candidate.APIKeyEntries {
		entries = append(entries, accountprobe.KeyEntry{Key: entry.Key, Fingerprint: entry.Fingerprint, Index: entry.Index})
	}
	return entries
}

// LoadProxyURL 把代理档案解析为出站 URL（socks5 升级 socks5h、启停/host/port
// 校验与 oauthmgmt 同一范式）；供手动测试执行链注入 ProxyResolver。
func (s *Store) LoadProxyURL(ctx context.Context, profileID string) (string, error) {
	return s.loadProxyURL(ctx, profileID)
}

func (s *Store) loadProxyURL(ctx context.Context, profileID string) (string, error) {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return "", nil
	}
	query := fmt.Sprintf(`SELECT type, host, port, username, password_encrypted, enabled FROM %s WHERE id = ? LIMIT 1`, s.table("proxy_profiles"))
	var proxyType, host, username, passwordEnvelope sql.NullString
	var port sql.NullInt64
	// proxy_profiles.enabled 在 PostgreSQL 为 boolean、SQLite 为 integer，
	// 扫描目标必须用 NullBool 才能同时兼容两种驱动。
	var enabled sql.NullBool
	if err := s.db.QueryRowContext(ctx, s.bind(query), profileID).Scan(&proxyType, &host, &port, &username, &passwordEnvelope, &enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("代理 profile %s 不存在", profileID)
		}
		return "", err
	}
	if !enabled.Bool || strings.TrimSpace(host.String) == "" || port.Int64 < 1 || port.Int64 > 65535 {
		return "", fmt.Errorf("代理 profile %s 不可用", profileID)
	}
	scheme := strings.ToLower(strings.TrimSpace(proxyType.String))
	if scheme == "socks5" {
		scheme = "socks5h"
	}
	if scheme != "http" && scheme != "https" && scheme != "socks5h" {
		return "", fmt.Errorf("代理 profile %s 协议不受支持", profileID)
	}
	proxyURL := &url.URL{Scheme: scheme, Host: net.JoinHostPort(host.String, strconv.FormatInt(port.Int64, 10))}
	if strings.TrimSpace(username.String) != "" {
		password, err := s.DecryptCredentials(passwordEnvelope.String)
		if err != nil {
			return "", fmt.Errorf("代理 profile %s 密码不可用", profileID)
		}
		secret, ok := password["password"].(string)
		if !ok {
			return "", fmt.Errorf("代理 profile %s 密码缺失", profileID)
		}
		proxyURL.User = url.UserPassword(username.String, secret)
	}
	return proxyURL.String(), nil
}

// LoadAccountMetadataByIds 实现 accountquality.BusinessLookup
// （loadQualityAccountMetadataByIds 的移植：id -> system_account_id/provider_code，
// 仅返回存在且未删除的账户）。
func (s *Store) LoadAccountMetadataByIds(ctx context.Context, ids []string) (map[string]accountquality.AccountMetadata, error) {
	output := map[string]accountquality.AccountMetadata{}
	if len(ids) == 0 {
		return output, nil
	}
	unique := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	for start := 0; start < len(unique); start += 500 {
		end := start + 500
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for index, id := range chunk {
			placeholders[index] = "?"
			args[index] = id
		}
		query := "SELECT id, system_account_id, COALESCE(connection_driver_code, '') FROM " + s.table("accounts") +
			" WHERE id IN (" + strings.Join(placeholders, ", ") + ") AND deleted_at IS NULL"
		rows, err := s.db.QueryContext(ctx, s.bind(query), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, systemID, vendorCode sql.NullString
			if err := rows.Scan(&id, &systemID, &vendorCode); err != nil {
				rows.Close()
				return nil, err
			}
			output[id.String] = accountquality.AccountMetadata{
				SystemAccountID: systemID.String,
				ProviderCode:    vendorCode.String,
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return output, nil
}

func textCredential(credentials map[string]any, key string) string {
	if credentials == nil {
		return ""
	}
	if value, ok := credentials[key].(string); ok {
		return value
	}
	return ""
}

// NormalizedEndpointModes 等价 normalizeGatewayEndpointModesForRuntime 的窄投影：
// 连接声明的 endpoint modes（account_endpoint_modes，设计 §2.1）有效值过滤，
// 空/无效回落协议默认（默认分支按探针视图的协议；protocolCode 传候选凭据
// 来源账户的协议）。旧 credentials.supported_endpoint_modes 输入随凭据契约删除，
// OAuth 账户类型分支随类型维度退场（PLAN-20261130T030430596Z）。
func NormalizedEndpointModes(protocolCode string, connectionModes []string) map[accountprobe.EndpointMode]bool {
	modes := map[accountprobe.EndpointMode]bool{}
	addDefaults := func() {
		switch {
		case strings.EqualFold(strings.TrimSpace(protocolCode), "anthropic"):
			modes[accountprobe.ModeMessagesJSON] = true
			modes[accountprobe.ModeMessagesSSE] = true
		case strings.EqualFold(strings.TrimSpace(protocolCode), "gemini"):
			modes[accountprobe.ModeGenerateContentJSON] = true
			modes[accountprobe.ModeGenerateContentSSE] = true
			modes[accountprobe.ModeInteractionsJSON] = true
			modes[accountprobe.ModeInteractionsSSE] = true
		default:
			modes[accountprobe.ModeChatJSON] = true
			modes[accountprobe.ModeChatSSE] = true
			modes[accountprobe.ModeResponsesJSON] = true
			modes[accountprobe.ModeResponsesSSE] = true
		}
	}
	for _, text := range connectionModes {
		switch accountprobe.EndpointMode(text) {
		case accountprobe.ModeChatJSON, accountprobe.ModeChatSSE,
			accountprobe.ModeResponsesJSON, accountprobe.ModeResponsesSSE,
			accountprobe.ModeMessagesJSON, accountprobe.ModeMessagesSSE,
			accountprobe.ModeMessageTokenCounting,
			accountprobe.ModeGenerateContentJSON, accountprobe.ModeGenerateContentSSE,
			accountprobe.ModeInteractionsJSON, accountprobe.ModeInteractionsSSE,
			accountprobe.ModeCountTokens, accountprobe.ModeEmbedContent,
			accountprobe.ModeEmbeddingsJSON, accountprobe.ModeRerankJSON,
			accountprobe.ModeImagesJSON,
			// 媒体域/非对话形态连接测试（2026-11-01 起扩展，2026-11-21 覆盖
			// 全部非对话能力）：探针视图必须保留连接声明的形态，否则连接
			// 测试解析不到请求形态。模型测试仍由 test-options 按目录能力
			// 裁剪，不受本白名单影响。
			accountprobe.ModeVideoCreate, accountprobe.ModeVideoGet,
			accountprobe.ModeVideoContent, accountprobe.ModeVideoCancel,
			accountprobe.ModeAudioSpeech, accountprobe.ModeAudioTranscriptionJSON,
			accountprobe.ModeAudioJobCreate, accountprobe.ModeAudioJobGet,
			accountprobe.ModeAudioJobContent, accountprobe.ModeAudioJobCancel,
			accountprobe.ModeRealtimeSession:
			modes[accountprobe.EndpointMode(text)] = true
		}
	}
	if len(modes) == 0 {
		addDefaults()
	}
	return modes
}
