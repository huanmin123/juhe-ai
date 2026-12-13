package accountstransfer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// 父子账户嵌套导出（v5，AI账户父子账户与多Key容器设计 §10.4）：父行写入
// families[]，成员嵌套在 members[]；独立账户仍写 accounts[]。v5 shared 使用
// 导入侧可移植的 proxyRef / proxyPoolRef（父表 canonical 存本地 ID，导出时
// 再映射），连接身份 providerCode/protocolFamily/capabilityDomain 必带，
// connectionPresetCode 由导入侧按同一 registry 重新派生。

// ExportFamilyShared 是 v5 families[].shared 的 wire 形状。字段名与父编辑
// shared 一致；代理引用使用导出可移植 ref，不使用目标环境本地 ID。
type ExportFamilyShared struct {
	ProviderCode     string `json:"providerCode"`
	ProtocolFamily   string `json:"protocolFamily"`
	CapabilityDomain string `json:"capabilityDomain,omitempty"`

	Protocols        []string                           `json:"protocols,omitempty"`
	TestProtocol     *string                            `json:"testProtocol,omitempty"`
	SupportedModels  []accountscore.SupportedModelInput `json:"supportedModels,omitempty"`
	HealthCheckModel *string                            `json:"healthCheckModel,omitempty"`

	ProxyRef     *string `json:"proxyRef,omitempty"`
	ProxyPoolRef *string `json:"proxyPoolRef,omitempty"`

	Tags                                       []string                    `json:"tags,omitempty"`
	AvailabilitySchedule                       any                         `json:"availabilitySchedule,omitempty"`
	TemporaryUnavailableContinuousProbeEnabled *bool                       `json:"temporaryUnavailableContinuousProbeEnabled,omitempty"`
	BackgroundProbeEnabled                     *bool                       `json:"backgroundProbeEnabled,omitempty"`
	ModelMappings                              []accountscore.ModelMapping `json:"modelMappings,omitempty"`
	ServiceTierOverride                        *string                     `json:"serviceTierOverride,omitempty"`
	ReasoningEffortOverride                    *string                     `json:"reasoningEffortOverride,omitempty"`
	ErrorPolicyRules                           []any                       `json:"errorPolicyRules,omitempty"`
	ErrorHandlingRuleOverrides                 []any                       `json:"errorHandlingRuleOverrides,omitempty"`
	ResponseInspectionRules                    []any                       `json:"responseInspectionRules,omitempty"`
}

// ExportFamilyMember 是 v5 members[] 条目：只含子账户专属字段，连接、模型、
// 分组、代理、标签与规则由族级 shared 继承。
type ExportFamilyMember struct {
	Ref                  string                   `json:"ref"`
	Status               string                   `json:"status"`
	Credentials          accountscore.Credentials `json:"credentials"`
	Priority             *int                     `json:"priority,omitempty"`
	ConcurrencyLimit     *int                     `json:"concurrencyLimit,omitempty"`
	RPMLimit             *int                     `json:"rpmLimit,omitempty"`
	SuperPriorityEnabled *bool                    `json:"superPriorityEnabled,omitempty"`
	FallbackEnabled      *bool                    `json:"fallbackEnabled,omitempty"`
	Notes                *string                  `json:"notes,omitempty"`
}

// ExportFamily 是 v5 families[] 父容器条目。
type ExportFamily struct {
	Ref                  string               `json:"ref"`
	Name                 string               `json:"name"`
	BaseURL              string               `json:"baseUrl"`
	GroupID              *string              `json:"groupId,omitempty"`
	GroupName            *string              `json:"groupName,omitempty"`
	FamilyTier           *int                 `json:"familyTier,omitempty"`
	SuperPriorityEnabled *bool                `json:"superPriorityEnabled,omitempty"`
	FallbackEnabled      *bool                `json:"fallbackEnabled,omitempty"`
	LockEnabled          *bool                `json:"lockEnabled,omitempty"`
	AccountExpiresAt     *string              `json:"accountExpiresAt,omitempty"`
	Shared               ExportFamilyShared   `json:"shared"`
	Members              []ExportFamilyMember `json:"members"`
}

type ExportFamilyRow struct {
	id                   string
	name                 string
	baseURL              string
	groupID              sql.NullString
	groupName            sql.NullString
	accountExpiresAt     sql.NullString
	providerCode         string
	protocolFamily       string
	connectionPresetCode string
	capabilityDomain     string
	sharedConfig         string
	familyTier           int
	superPriorityEnabled bool
	fallbackEnabled      bool
	lockEnabled          bool
	memberIDs            []string
}

// loadExportFamilies 按请求顺序加载父容器与成员；不可见/已删除父容器跳过
// （计入 skippedFamilies），成员按 created_at、name 稳定排序。
func (s *Service) loadExportFamilies(ctx context.Context, ids []string, access accountscore.AccessScope) ([]ExportFamilyRow, map[string]*ExportAccountRow, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	scopeClause := ""
	args := accountscore.AnySlice(ids)
	if scoped := access.ManageableID(); scoped != "" {
		scopeClause = " AND account_families.system_account_id = ?"
		args = append(args, scoped)
	}
	rows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT account_families.id, account_families.name,
			account_families.base_url, account_families.group_id, groups.name,
			account_families.account_expires_at, account_families.provider_code,
			account_families.protocol_family, COALESCE(account_families.connection_preset_code, ''),
			account_families.capability_domain,
			account_families.shared_config, account_families.family_tier,
			account_families.super_priority_enabled, account_families.fallback_enabled,
			account_families.lock_enabled
		FROM `+s.store.Table("account_families")+` account_families
		LEFT JOIN `+s.store.Table("groups")+` groups ON groups.id = account_families.group_id
		WHERE account_families.id IN (`+accountscore.Placeholders(len(ids))+`)
			AND account_families.deleted_at IS NULL`+scopeClause), args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	byID := map[string]*ExportFamilyRow{}
	for rows.Next() {
		row := &ExportFamilyRow{}
		if err := rows.Scan(&row.id, &row.name, &row.baseURL, &row.groupID, &row.groupName,
			&row.accountExpiresAt, &row.providerCode, &row.protocolFamily, &row.connectionPresetCode,
			&row.capabilityDomain, &row.sharedConfig, &row.familyTier, &row.superPriorityEnabled, &row.fallbackEnabled,
			&row.lockEnabled); err != nil {
			return nil, nil, err
		}
		byID[row.id] = row
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	ordered := make([]ExportFamilyRow, 0, len(ids))
	liveIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if row := byID[id]; row != nil {
			ordered = append(ordered, *row)
			liveIDs = append(liveIDs, id)
		}
	}
	if len(ordered) == 0 {
		return nil, nil, nil
	}
	memberRows, err := s.store.DB().QueryContext(ctx, s.store.Bind(`SELECT id, family_id FROM `+s.store.Table("accounts")+`
		WHERE family_id IN (`+accountscore.Placeholders(len(liveIDs))+`)
			AND deleted_at IS NULL
		ORDER BY family_id, created_at, name`), accountscore.AnySlice(liveIDs)...)
	if err != nil {
		return nil, nil, err
	}
	defer memberRows.Close()
	memberIDsByFamily := map[string][]string{}
	allMemberIDs := []string{}
	for memberRows.Next() {
		var accountID, familyID string
		if err := memberRows.Scan(&accountID, &familyID); err != nil {
			return nil, nil, err
		}
		memberIDsByFamily[familyID] = append(memberIDsByFamily[familyID], accountID)
		allMemberIDs = append(allMemberIDs, accountID)
	}
	if err := memberRows.Err(); err != nil {
		return nil, nil, err
	}
	memberProjection := map[string]*ExportAccountRow{}
	if len(allMemberIDs) > 0 {
		projected, err := s.loadExportRows(ctx, allMemberIDs, access)
		if err != nil {
			return nil, nil, err
		}
		for index := range projected {
			memberProjection[projected[index].id] = &projected[index]
		}
	}
	out := make([]ExportFamilyRow, 0, len(ordered))
	for index := range ordered {
		ordered[index].memberIDs = memberIDsByFamily[ordered[index].id]
		// 空父容器是异常/过渡数据（P4 才保证删最后成员即删父）：导出时跳过，
		// 不用 members:[] 生成一个必然被导入侧拒绝的文件；skippedFamilies
		// 由调用方按请求数与文档数之差计数。
		if len(ordered[index].memberIDs) == 0 {
			continue
		}
		out = append(out, ordered[index])
	}
	return out, memberProjection, nil
}

// buildExportFamily 组装 v5 父容器条目；成员复用普通账户导出投影后裁剪为
// 成员专属字段。代理/池引用在顶层 proxies/proxyPools 段去重。
func (s *Service) buildExportFamily(ctx context.Context, row *ExportFamilyRow, projection map[string]*ExportAccountRow,
	proxyRefs map[string]string, poolRefs map[string]bool, proxies *[]ExportProxy, pools *[]ExportProxyPool,
) (ExportFamily, error) {
	family := ExportFamily{
		Ref: row.id, Name: row.name, BaseURL: row.baseURL,
		AccountExpiresAt: accountscore.NullPtrString(row.accountExpiresAt),
		Members:          []ExportFamilyMember{},
	}
	// groupId 是目标环境本地 ID，跨环境导入会失效；导出优先只写 groupName，
	// 仅当分组已被物理删除（无 name）时保留 groupId 供同环境恢复引用。
	family.GroupName = accountscore.NullPtrString(row.groupName)
	if family.GroupName == nil {
		family.GroupID = accountscore.NullPtrString(row.groupID)
	}
	if row.familyTier != 0 {
		tier := row.familyTier
		family.FamilyTier = &tier
	}
	if row.superPriorityEnabled {
		value := true
		family.SuperPriorityEnabled = &value
	}
	if row.fallbackEnabled {
		value := true
		family.FallbackEnabled = &value
	}
	if row.lockEnabled {
		value := true
		family.LockEnabled = &value
	}
	config := accountscore.FamilySharedConfig{}
	if strings.TrimSpace(row.sharedConfig) != "" {
		if err := json.Unmarshal([]byte(row.sharedConfig), &config); err != nil {
			return ExportFamily{}, fmt.Errorf("父容器共享配置损坏（%s）：%w", row.id, err)
		}
	}
	family.Shared = ExportFamilyShared{
		ProviderCode:         row.providerCode,
		ProtocolFamily:       row.protocolFamily,
		CapabilityDomain:     row.capabilityDomain,
		Protocols:            config.Protocols,
		TestProtocol:         StrPtrOrNil(config.TestProtocol),
		SupportedModels:      config.SupportedModels,
		HealthCheckModel:     StrPtrOrNil(config.HealthCheckModel),
		Tags:                 config.Tags,
		AvailabilitySchedule: config.AvailabilitySchedule,
		TemporaryUnavailableContinuousProbeEnabled: config.TemporaryUnavailableContinuousProbeEnabled,
		BackgroundProbeEnabled:                     config.BackgroundProbeEnabled,
		ModelMappings:                              config.ModelMappings,
		ServiceTierOverride:                        StrPtrOrNil(config.ServiceTierOverride),
		ReasoningEffortOverride:                    StrPtrOrNil(config.ReasoningEffortOverride),
		ErrorPolicyRules:                           config.ErrorPolicyRules,
		ErrorHandlingRuleOverrides:                 config.ErrorHandlingRuleOverrides,
		ResponseInspectionRules:                    config.ResponseInspectionRules,
	}
	if config.ProxyProfileID != "" {
		ref, err := s.exportProxyRef(ctx, config.ProxyProfileID, proxyRefs, proxies)
		if err != nil {
			return ExportFamily{}, err
		}
		family.Shared.ProxyRef = ref
	}
	if config.ProxyPoolID != "" {
		ref := "proxy-pool-" + config.ProxyPoolID
		if !poolRefs[config.ProxyPoolID] {
			pool, err := s.exportProxyPool(ctx, config.ProxyPoolID)
			if err != nil {
				return ExportFamily{}, err
			}
			if pool != nil {
				poolRefs[config.ProxyPoolID] = true
				*pools = append(*pools, *pool)
			}
		}
		if poolRefs[config.ProxyPoolID] {
			family.Shared.ProxyPoolRef = &ref
		}
	}
	for _, memberID := range row.memberIDs {
		projected := projection[memberID]
		if projected == nil {
			continue
		}
		member, err := s.buildExportAccount(ctx, projected, proxyRefs, poolRefs, proxies, pools)
		if err != nil {
			return ExportFamily{}, err
		}
		entry := ExportFamilyMember{
			Ref: member.Ref, Status: member.Status,
			Priority: member.Priority, ConcurrencyLimit: member.ConcurrencyLimit,
			RPMLimit: member.RPMLimit, SuperPriorityEnabled: member.SuperPriorityEnabled,
			FallbackEnabled: member.FallbackEnabled, Notes: member.Notes,
		}
		// 成员 wire 只带 api_key：base_url/规则/端点声明属于族级 shared，重复
		// 携带会在严格 v5 读取侧被拒，也让跨环境副本分叉。
		if apiKey, ok := member.Credentials["api_key"]; ok {
			entry.Credentials = accountscore.Credentials{"api_key": apiKey}
		}
		family.Members = append(family.Members, entry)
	}
	return family, nil
}
