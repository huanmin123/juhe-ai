package accounts

// 父账户编辑上下文与 fan-out 写面（AI账户父子账户与多Key容器设计 §7）：
// GET /account-families/{id} 返回父字段 + canonical shared；PATCH 在同一
// 事务内先锁父行、按 ID 升序锁全部子账户，再逐子账户复用 patchBody 的字段
// 校验与写入段，父表与全部子账户一起提交。提交后统一执行子账户的缓存失效、
// 运行态清理与探针投递。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// FamilyDetailShared 是父编辑回显的共享配置：canonical shared_config 加上
// 只读连接身份（顶层列，不属于 shared_config 本体）与代理绑定名称投影
// （T358：与账户行 proxyProfile*/proxyPool* 同名同形；canonical 本体只保留
// 绑定 ID，名称/类型/启用态是展示快照，不进 PATCH）。
type FamilyDetailShared struct {
	accountscore.FamilySharedConfig
	ProviderCode         string  `json:"providerCode"`
	ProtocolFamily       string  `json:"protocolFamily"`
	ConnectionPresetCode *string `json:"connectionPresetCode,omitempty"`
	CapabilityDomain     string  `json:"capabilityDomain"`

	ProxyProfileName    *string `json:"proxyProfileName,omitempty"`
	ProxyProfileType    *string `json:"proxyProfileType,omitempty"`
	ProxyProfileEnabled *bool   `json:"proxyProfileEnabled,omitempty"`
	ProxyPoolName       *string `json:"proxyPoolName,omitempty"`
}

// FamilyDetail 对应前端 AccountFamilyDetail（§7.1）。
type FamilyDetail struct {
	ID                   string             `json:"id"`
	Name                 string             `json:"name"`
	BaseURL              string             `json:"baseUrl"`
	GroupID              *string            `json:"groupId,omitempty"`
	GroupName            *string            `json:"groupName,omitempty"`
	AccountExpiresAt     *string            `json:"accountExpiresAt,omitempty"`
	ProviderCode         string             `json:"providerCode"`
	ProtocolFamily       string             `json:"protocolFamily"`
	ConnectionPresetCode *string            `json:"connectionPresetCode,omitempty"`
	CapabilityDomain     string             `json:"capabilityDomain"`
	FamilyTier           int                `json:"familyTier"`
	SuperPriorityEnabled bool               `json:"superPriorityEnabled"`
	FallbackEnabled      bool               `json:"fallbackEnabled"`
	LockEnabled          bool               `json:"lockEnabled"`
	ConfigRevision       int64              `json:"configRevision"`
	MemberCount          int                `json:"memberCount"`
	Shared               FamilyDetailShared `json:"shared"`
	// OwnerSystemAccountID 只供操作日志归属，不进入 API 响应。
	OwnerSystemAccountID string `json:"-"`
}

// FamilyPatchInput 是 PATCH /account-families/{id} 的已解析入参。SharedRaw
// 为 nil 表示请求未带 shared；非 nil 时按 canonical 白名单整包覆盖。
type FamilyPatchInput struct {
	ExpectedConfigRevision  int64
	Name                    *string
	BaseURL                 *string
	GroupID                 *string
	AccountExpiresAt        *string
	AccountExpiresAtPresent bool
	FamilyTier              *int
	SuperPriorityEnabled    *bool
	FallbackEnabled         *bool
	LockEnabled             *bool
	SharedRaw               *string
}

// FamilyPatchResult 是父编辑的提交结果（用于操作日志与响应）。
type FamilyPatchResult struct {
	Detail            *FamilyDetail
	ChangedFields     []string
	ChangedMemberIDs  []string
	HealthCheckIDs    []string
	HealthCheckReason string
}

type familyPatchParent struct {
	id                   string
	systemAccountID      string
	name                 string
	baseURL              string
	groupID              sql.NullString
	groupName            sql.NullString
	accountExpires       sql.NullString
	providerCode         string
	protocolFamily       string
	connectionPresetCode sql.NullString
	capabilityDomain     string
	sharedConfig         string
	familyTier           int
	superPriority        bool
	fallback             bool
	lockEnabled          bool
	configRevision       int64
	// 代理名称投影（T358）：绑定 ID 在 canonical shared_config JSON 里，名称/
	// 类型/启用态由 loadFamilyDetailRow 的 proxy_pools / proxy_profiles JOIN
	// 按 JSON 绑定 ID 取得（与子行同列）；绑定已删除时整组 NULL。
	familyPoolName       sql.NullString
	familyProfileName    sql.NullString
	familyProfileType    sql.NullString
	familyProfileEnabled sql.NullBool
}

type familyPatchMember struct {
	id             string
	configRevision int64
}

// GetFamilyDetail 返回父编辑上下文；父不存在或越权返回 FamilyNotFoundError。
func (s *Store) GetFamilyDetail(ctx context.Context, access AccessScope, familyID string) (*FamilyDetail, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, &FamilyNotFoundError{}
	}
	owner, err := s.familyOwnerForAccess(ctx, s.db, familyID, access)
	if err != nil {
		return nil, err
	}
	row, memberCount, err := s.loadFamilyDetailRow(ctx, s.db, familyID)
	if err != nil {
		return nil, err
	}
	detail := buildFamilyDetail(row, memberCount)
	detail.OwnerSystemAccountID = owner
	return detail, nil
}

func (s *Store) loadFamilyDetailRow(ctx context.Context, q accountscore.Queryer, familyID string) (*familyPatchParent, int, error) {
	row := &familyPatchParent{}
	var memberCount int
	err := q.QueryRowContext(ctx, s.bind(`SELECT f.id, f.name, f.base_url, f.group_id, groups.name,
			f.account_expires_at, f.provider_code, f.protocol_family, f.connection_preset_code,
			f.capability_domain, f.shared_config, f.family_tier, f.super_priority_enabled,
			f.fallback_enabled, f.lock_enabled, f.config_revision,
			family_pools.name AS family_pool_name,
			family_profiles.name AS family_profile_name, family_profiles.type AS family_profile_type,
			family_profiles.enabled AS family_profile_enabled,
			(SELECT COUNT(*) FROM `+s.table("accounts")+`
				WHERE family_id = f.id AND deleted_at IS NULL)
		FROM `+s.table("account_families")+` f
		LEFT JOIN `+s.table("groups")+` groups ON groups.id = f.group_id
		-- 代理名称投影（T358）：按 PK JOIN 恒至多一行；池/档案已删除时整组 NULL。
		LEFT JOIN `+s.table("proxy_pools")+` family_pools
			ON family_pools.id = (f.shared_config::jsonb->>'proxyPoolId')
		LEFT JOIN `+s.table("proxy_profiles")+` family_profiles
			ON family_profiles.id = (f.shared_config::jsonb->>'proxyProfileId')
		WHERE f.id = ? AND f.deleted_at IS NULL`), familyID).
		Scan(&row.id, &row.name, &row.baseURL, &row.groupID, &row.groupName,
			&row.accountExpires, &row.providerCode, &row.protocolFamily, &row.connectionPresetCode,
			&row.capabilityDomain, &row.sharedConfig, &row.familyTier, &row.superPriority,
			&row.fallback, &row.lockEnabled, &row.configRevision,
			&row.familyPoolName, &row.familyProfileName, &row.familyProfileType, &row.familyProfileEnabled,
			&memberCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, &FamilyNotFoundError{}
	}
	if err != nil {
		return nil, 0, err
	}
	return row, memberCount, nil
}

func buildFamilyDetail(row *familyPatchParent, memberCount int) *FamilyDetail {
	shared := accountscore.FamilySharedConfig{}
	if strings.TrimSpace(row.sharedConfig) != "" {
		_ = json.Unmarshal([]byte(row.sharedConfig), &shared)
	}
	detail := &FamilyDetail{
		ID: row.id, Name: row.name, BaseURL: row.baseURL,
		GroupID: sqlNullStringPtr(row.groupID), GroupName: sqlNullStringPtr(row.groupName),
		AccountExpiresAt: sqlNullStringPtr(row.accountExpires),
		ProviderCode:     row.providerCode, ProtocolFamily: row.protocolFamily,
		ConnectionPresetCode: sqlNullStringPtr(row.connectionPresetCode),
		CapabilityDomain:     row.capabilityDomain, FamilyTier: row.familyTier,
		SuperPriorityEnabled: row.superPriority, FallbackEnabled: row.fallback,
		LockEnabled: row.lockEnabled, ConfigRevision: row.configRevision,
		MemberCount: memberCount,
		Shared: FamilyDetailShared{
			FamilySharedConfig: shared, ProviderCode: row.providerCode,
			ProtocolFamily:       row.protocolFamily,
			ConnectionPresetCode: sqlNullStringPtr(row.connectionPresetCode),
			CapabilityDomain:     row.capabilityDomain,
			// 代理名称投影（T358）：与账户行同名字段；绑定指向已删除池/档案时
			// JOIN 落空整组缺席（ID 保留在 canonical 本体）。
			ProxyProfileName:    sqlNullStringPtr(row.familyProfileName),
			ProxyProfileType:    normalizedProxyType(row.familyProfileType),
			ProxyProfileEnabled: sqlNullBoolPtr(row.familyProfileEnabled),
			ProxyPoolName:       sqlNullStringPtr(row.familyPoolName),
		},
	}
	return detail
}

// PatchFamily 执行父编辑：父表 CAS + 父层字段更新 + 子账户 fan-out 同一事务。
func (s *Store) PatchFamily(ctx context.Context, access AccessScope, familyID string, input FamilyPatchInput) (*FamilyPatchResult, error) {
	ctx = ensureCtx(ctx)
	var run *familyPatchRun
	_, err := retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		patched, patchErr := s.patchFamilyInTx(ctx, tx, access, familyID, input)
		if patchErr != nil {
			return struct{}{}, patchErr
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return struct{}{}, commitErr
		}
		run = patched
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	for index := range run.childResults {
		s.finishPatchPostCommit(ctx, run.childResults[index])
		if run.childResults[index].HealthCheckRequired {
			if effects := s.runtimeResetEffectsOrNil(); effects != nil {
				effects.DispatchAccountHealthCheck(run.childResults[index].ID, run.childResults[index].HealthCheckReason)
			}
		}
	}
	// 族级字段（familyTier / 族级特权 / 锁死）不 fan-out 子账户修订号，
	// 候选窗口的族级排序与锁死边界需显式失效一次。
	if len(run.ChangedFields) > 0 {
		s.invalidateFamilyRuntime(accountFamilyRuntimeInvalidationReason, familyID)
	}
	detail, detailErr := s.GetFamilyDetail(ctx, access, familyID)
	if detailErr != nil {
		return nil, detailErr
	}
	run.Detail = detail
	return &run.FamilyPatchResult, nil
}

// familyPatchRun 保存事务内结果，提交后消费子账户副作用。
type familyPatchRun struct {
	FamilyPatchResult
	childResults []*PatchResult
}

func (s *Store) patchFamilyInTx(ctx context.Context, tx *sql.Tx, access AccessScope, familyID string, input FamilyPatchInput) (*familyPatchRun, error) {
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, &FamilyNotFoundError{}
	}
	parent, err := s.loadFamilyPatchParent(ctx, tx, familyID, access)
	if err != nil {
		return nil, err
	}
	if parent.configRevision != input.ExpectedConfigRevision {
		return nil, &RevisionConflictError{Message: RevisionConflictMessage}
	}
	members, err := s.lockFamilyMembersForPatch(ctx, tx, familyID)
	if err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return nil, &ValidationError{Message: "父账户没有子账户，无法编辑"}
	}

	run := &familyPatchRun{FamilyPatchResult: FamilyPatchResult{HealthCheckReason: "configuration"}}
	changed := run.ChangedFields

	nextName := parent.name
	if input.Name != nil {
		nextName = strings.TrimSpace(*input.Name)
		if nextName == "" {
			return nil, &ValidationError{Message: "父账户名称不能为空"}
		}
		if nextName != parent.name {
			conflict, conflictErr := s.familyNameConflicts(ctx, tx, parent, familyID, nextName)
			if conflictErr != nil {
				return nil, conflictErr
			}
			if conflict != "" {
				return nil, &ValidationError{Message: "父账户名称与" + conflict + "冲突：" + nextName, Code: "account_batch_name_conflict"}
			}
			changed = append(changed, "name")
		}
	}
	nextBaseURL := parent.baseURL
	if input.BaseURL != nil {
		nextBaseURL = strings.TrimSpace(*input.BaseURL)
		if nextBaseURL == "" {
			return nil, &ValidationError{Message: "父账户 Base URL 不能为空"}
		}
		if nextBaseURL != parent.baseURL {
			changed = append(changed, "baseUrl")
		}
	}
	nextGroup := parent.groupID
	if input.GroupID != nil {
		groupID := strings.TrimSpace(*input.GroupID)
		if groupID == "" {
			return nil, &ValidationError{Message: "父账户必须选择分组"}
		}
		group, groupErr := s.groupOwnerReference(ctx, tx, groupID)
		if groupErr != nil {
			return nil, groupErr
		}
		if group == nil || group.systemAccountID != parent.systemAccountID {
			return nil, &ValidationError{Message: "账户分组无效"}
		}
		nextGroup = sql.NullString{String: groupID, Valid: true}
		if !sameNullString(nextGroup, parent.groupID) {
			changed = append(changed, "groupId")
		}
	}
	nextExpires := parent.accountExpires
	if input.AccountExpiresAtPresent {
		nextExpires = sql.NullString{}
		if input.AccountExpiresAt != nil && strings.TrimSpace(*input.AccountExpiresAt) != "" {
			canonical, valid := canonicalRFC3339(*input.AccountExpiresAt)
			if !valid {
				return nil, &ValidationError{Message: "账户到期时间格式无效"}
			}
			nextExpires = sql.NullString{String: canonical, Valid: true}
		}
		if !sameNullString(nextExpires, parent.accountExpires) {
			changed = append(changed, "accountExpiresAt")
		}
	}
	nextTier := parent.familyTier
	if input.FamilyTier != nil {
		if *input.FamilyTier < 0 {
			return nil, &ValidationError{Message: "族档位必须大于等于 0"}
		}
		nextTier = *input.FamilyTier
		if nextTier != parent.familyTier {
			changed = append(changed, "familyTier")
		}
	}
	nextSuper, nextFallback := parent.superPriority, parent.fallback
	if input.SuperPriorityEnabled != nil {
		nextSuper = *input.SuperPriorityEnabled
		if nextSuper != parent.superPriority {
			changed = append(changed, "superPriorityEnabled")
		}
	}
	if input.FallbackEnabled != nil {
		nextFallback = *input.FallbackEnabled
		if nextFallback != parent.fallback {
			changed = append(changed, "fallbackEnabled")
		}
	}
	if nextSuper && nextFallback {
		return nil, &ValidationError{Message: "整族超级优先与整族降级备用不能同时开启"}
	}
	nextLock := parent.lockEnabled
	if input.LockEnabled != nil {
		nextLock = *input.LockEnabled
		if nextLock != parent.lockEnabled {
			changed = append(changed, "lockEnabled")
		}
	}

	nextSharedRaw := parent.sharedConfig
	var nextShared *accountscore.FamilySharedConfig
	if input.SharedRaw != nil {
		canonical, normalizeErr := normalizeFamilySharedConfig(*input.SharedRaw)
		if normalizeErr != nil {
			return nil, normalizeErr
		}
		config := accountscore.FamilySharedConfig{}
		if unmarshalErr := json.Unmarshal([]byte(canonical), &config); unmarshalErr != nil {
			return nil, &ValidationError{Message: "父账户共享配置字段类型无效"}
		}
		// 协议字段按能力域分支（设计 §7.2）：chat 域 shared 里的 protocols/
		// testProtocol 是 canonical 事实；五域协议由父表 capabilityDomain +
		// connection_preset_code 唯一决定，shared 中保持为空，出现非空值是
		// 无效输入而不是可忽略的冗余（空数组/空串允许）。
		if parent.capabilityDomain == accountscore.CapabilityDomainChat {
			if len(config.Protocols) == 0 {
				return nil, &ValidationError{Message: "请选择至少一个支持协议"}
			}
			if strings.TrimSpace(config.TestProtocol) == "" {
				return nil, &ValidationError{Message: "请选择检查协议"}
			}
			if !containsString(config.Protocols, config.TestProtocol) {
				return nil, &ValidationError{Message: "检查协议必须属于支持协议"}
			}
		} else if len(config.Protocols) > 0 || strings.TrimSpace(config.TestProtocol) != "" {
			return nil, &ValidationError{Message: "非对话域父账户共享配置不支持支持协议/检查协议"}
		}
		if strings.TrimSpace(config.HealthCheckModel) == "" {
			return nil, &ValidationError{Message: "请选择检查模型"}
		}
		if config.ProxyProfileID != "" && config.ProxyPoolID != "" {
			return nil, &ValidationError{Message: "代理与代理池不能同时选择：请只保留一个绑定目标"}
		}
		if canonical != parent.sharedConfig {
			changed = append(changed, "shared")
			nextShared = &config
			nextSharedRaw = canonical
		}
	}

	if len(changed) == 0 {
		detail, memberCount, detailErr := s.loadFamilyDetailRow(ctx, tx, familyID)
		if detailErr != nil {
			return nil, detailErr
		}
		run.Detail = buildFamilyDetail(detail, memberCount)
		return run, nil
	}
	nowISO := isoMillis(s.now())
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+` SET
			name = ?, base_url = ?, group_id = ?, account_expires_at = ?, shared_config = ?,
			family_tier = ?, super_priority_enabled = ?, fallback_enabled = ?, lock_enabled = ?,
			config_revision = config_revision + 1, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL AND config_revision = ?`),
		nextName, nextBaseURL, nullableString(nextGroup), nullableString(nextExpires), nextSharedRaw,
		nextTier, nextSuper, nextFallback, nextLock, nowISO, familyID, parent.configRevision); err != nil {
		return nil, err
	}

	childTouched := containsString(changed, "baseUrl") || containsString(changed, "groupId") ||
		containsString(changed, "accountExpiresAt") || nextShared != nil
	if childTouched {
		baseChanged := containsString(changed, "baseUrl")
		groupChanged := containsString(changed, "groupId")
		expiresChanged := containsString(changed, "accountExpiresAt")
		for _, member := range members {
			childInput := familyMemberPatchInput(member.configRevision, nextBaseURL, nextGroup, nextExpires,
				nextShared, baseChanged, groupChanged, expiresChanged, parent.capabilityDomain)
			childResult, patchErr := s.patchBody(ctx, tx, member.id, childInput, access, false, true)
			if patchErr != nil {
				return nil, patchErr
			}
			if childResult == nil {
				return nil, &ValidationError{Message: "子账户不存在或已删除"}
			}
			if len(childResult.ChangedFields) > 0 {
				run.ChangedMemberIDs = append(run.ChangedMemberIDs, member.id)
				run.childResults = append(run.childResults, childResult)
				if childResult.HealthCheckRequired {
					run.HealthCheckIDs = append(run.HealthCheckIDs, member.id)
				}
			}
		}
	}
	if input.SharedRaw == nil {
		run.HealthCheckReason = ""
	}
	run.ChangedFields = changed
	return run, nil
}

func (s *Store) loadFamilyPatchParent(ctx context.Context, tx *sql.Tx, familyID string, access AccessScope) (*familyPatchParent, error) {
	if _, err := s.familyOwnerForAccess(ctx, tx, familyID, access); err != nil {
		return nil, err
	}
	row := &familyPatchParent{}
	err := tx.QueryRowContext(ctx, s.bind(`SELECT f.id, f.system_account_id, f.name, f.base_url, f.group_id, f.account_expires_at,
			f.provider_code, f.protocol_family, f.connection_preset_code, f.capability_domain, f.shared_config,
			f.family_tier, f.super_priority_enabled, f.fallback_enabled, f.lock_enabled, f.config_revision, groups.name
		FROM `+s.table("account_families")+` f
		LEFT JOIN `+s.table("groups")+` groups ON groups.id = f.group_id
		WHERE f.id = ? AND f.deleted_at IS NULL
		FOR UPDATE OF f`), familyID).
		Scan(&row.id, &row.systemAccountID, &row.name, &row.baseURL, &row.groupID, &row.accountExpires,
			&row.providerCode, &row.protocolFamily, &row.connectionPresetCode, &row.capabilityDomain,
			&row.sharedConfig, &row.familyTier, &row.superPriority, &row.fallback, &row.lockEnabled,
			&row.configRevision, &row.groupName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &FamilyNotFoundError{}
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

func (s *Store) lockFamilyMembersForPatch(ctx context.Context, tx *sql.Tx, familyID string) ([]familyPatchMember, error) {
	rows, err := tx.QueryContext(ctx, s.bind(`SELECT id, config_revision FROM `+s.table("accounts")+`
		WHERE family_id = ? AND deleted_at IS NULL
		ORDER BY id ASC
		FOR UPDATE`), familyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []familyPatchMember{}
	for rows.Next() {
		var member familyPatchMember
		if err := rows.Scan(&member.id, &member.configRevision); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

func (s *Store) familyNameConflicts(ctx context.Context, q accountscore.Queryer, parent *familyPatchParent, familyID, name string) (string, error) {
	var found string
	err := q.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("account_families")+`
		WHERE system_account_id = ? AND deleted_at IS NULL AND id <> ? AND lower(name) = lower(?)
		LIMIT 1`), parent.systemAccountID, familyID, name).Scan(&found)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		return "其他父账户名称", nil
	}
	err = q.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("accounts")+`
		WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) = lower(?)
		LIMIT 1`), parent.systemAccountID, name).Scan(&found)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		return "AI 账户名称", nil
	}
	return "", nil
}

// familyMemberPatchInput 把父层 shared fan-out 成子账户 patch 入参。capabilityDomain
// 是父表能力域：只有 chat 域提交协议字段（五域子账户 patch 会拒绝协议编辑，
// 协议由能力域唯一决定，不得随 shared fan-out）。
func familyMemberPatchInput(revision int64, baseURL string, group sql.NullString, expires sql.NullString,
	shared *accountscore.FamilySharedConfig, baseChanged, groupChanged, expiresChanged bool, capabilityDomain string,
) PatchInput {
	input := PatchInput{ExpectedConfigRevision: revision}
	if baseChanged {
		value := baseURL
		input.BaseURL = &value
	}
	if groupChanged {
		value := nullableString(group)
		input.GroupIDPresent = true
		input.GroupID = value
	}
	if expiresChanged {
		input.AccountExpiresAtPresent = true
		input.AccountExpiresAt = nullableString(expires)
	}
	if shared == nil {
		return input
	}
	if capabilityDomain == accountscore.CapabilityDomainChat {
		input.ProtocolsPresent = true
		input.Protocols = append([]string{}, shared.Protocols...)
		testProtocol := shared.TestProtocol
		input.TestProtocol = &testProtocol
	}
	input.SupportedModelsPresent = true
	input.SupportedModelItems = append([]accountscore.SupportedModelInput{}, shared.SupportedModels...)
	healthModel := shared.HealthCheckModel
	input.HealthCheckModel = &healthModel
	input.ProxyProfileIDPresent = true
	input.ProxyProfileID = nullableTrimmed(shared.ProxyProfileID)
	input.ProxyPoolIDPresent = true
	input.ProxyPoolID = nullableTrimmed(shared.ProxyPoolID)
	input.TagsPresent = true
	input.Tags = append([]string{}, shared.Tags...)
	input.AvailabilitySchedulePresent = true
	input.AvailabilitySchedule = shared.AvailabilitySchedule
	tempProbe := true
	if shared.TemporaryUnavailableContinuousProbeEnabled != nil {
		tempProbe = *shared.TemporaryUnavailableContinuousProbeEnabled
	}
	input.TemporaryUnavailableContinuousProbeEnabled = &tempProbe
	backgroundProbe := true
	if shared.BackgroundProbeEnabled != nil {
		backgroundProbe = *shared.BackgroundProbeEnabled
	}
	input.BackgroundProbeEnabled = &backgroundProbe
	input.ModelMappingsPresent = true
	input.ModelMappings = append([]ModelMapping{}, shared.ModelMappings...)
	input.CredentialsPresent = true
	input.CredentialsPatch = true
	input.Credentials = Credentials{
		"service_tier_override":         nullableStringValue(shared.ServiceTierOverride),
		"reasoning_effort_override":     nullableStringValue(shared.ReasoningEffortOverride),
		"error_handling_rules":          nullableAnySlice(shared.ErrorPolicyRules),
		"error_handling_rule_overrides": nullableAnySlice(shared.ErrorHandlingRuleOverrides),
		"response_inspection_rules":     nullableAnySlice(shared.ResponseInspectionRules),
	}
	return input
}

func nullableString(value sql.NullString) *string {
	if !value.Valid || value.String == "" {
		return nil
	}
	text := value.String
	return &text
}

func nullableTrimmed(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

func nullableStringValue(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func nullableAnySlice(value []any) any {
	if len(value) == 0 {
		return nil
	}
	return value
}

func sameNullString(left, right sql.NullString) bool {
	if left.Valid != right.Valid {
		return false
	}
	return !left.Valid || left.String == right.String
}
