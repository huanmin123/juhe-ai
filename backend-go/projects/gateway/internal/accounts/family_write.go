package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// 父子账户写内核（AI账户父子账户与多Key容器设计 §4/§5/§10.4）：父容器与
// 全部子账户在同一事务内落库，任一成员失败整族回滚；父容器不进入
// group_accounts，也不是调度候选。P2b 导入导出先使用本内核，P3 的
// `POST /accounts/batch relationMode=family` 复用同一入口。

// CreateFamily 在单个事务内创建父容器与全部子账户，并在提交后执行与普通
// 创建相同的缓存失效/初始探针副作用。成员创建复用 createInTx，因此供应商、
// 分组、支持项、代理租约、健康检查三件套与配额校验语义与普通账户一致。
func (s *Store) CreateFamily(ctx context.Context, input accountscore.FamilyCreateInput, access AccessScope) (*accountscore.FamilyCreateResult, error) {
	ctx = ensureCtx(ctx)
	var result *accountscore.FamilyCreateResult
	var memberResults []*CreateResult
	_, err := retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		now := s.now()
		nowISO := isoMillis(now)
		createdFamily, createdMembers, createErr := s.createFamilyInTx(ctx, tx, input, access, now, nowISO)
		if createErr != nil {
			return struct{}{}, createErr
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return struct{}{}, commitErr
		}
		result = createdFamily
		memberResults = createdMembers
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	// 提交后副作用与 Store.Create 一致：每个子账户执行 lookup/group/gateway
	// 失效，并按创建内核的初始检查判定投递 activation 探针。
	for _, member := range memberResults {
		s.finishCreateSideEffects(ctx, member)
		if member.InitialHealthCheckRequired {
			if effects := s.runtimeResetEffectsOrNil(); effects != nil {
				effects.DispatchAccountHealthCheck(member.ID, "activation")
			}
		}
	}
	return result, nil
}

// CreateBatchFamily 承接 POST /accounts/batch 的 relationMode=family：把同一份
// 创建载荷按 Key 编号展开成子账户，父容器与成员复用 CreateFamily 的同事务
// 创建语义（任一成员失败整族回滚）。
func (s *Store) CreateBatchFamily(ctx context.Context, input CreateInput, apiKeys []string, access AccessScope) (*BatchCreateResult, error) {
	if err := assertBatchCreateAPIKeys(apiKeys); err != nil {
		return nil, err
	}
	sharedConfig, err := familySharedConfigFromCreateInput(input)
	if err != nil {
		return nil, err
	}
	names := batchCreateNumberedNames(strings.TrimSpace(input.Name), len(apiKeys))
	members := make([]CreateInput, 0, len(apiKeys))
	for index, apiKey := range apiKeys {
		member := input
		member.Name = names[index]
		credentials := Credentials{}
		for key, value := range input.Credentials {
			credentials[key] = value
		}
		credentials["api_key"] = apiKey
		member.Credentials = credentials
		member.FamilyID = nil
		members = append(members, member)
	}
	groupID := ""
	if input.GroupID != nil {
		groupID = strings.TrimSpace(*input.GroupID)
	}
	created, err := s.CreateFamily(ctx, accountscore.FamilyCreateInput{
		Name:             strings.TrimSpace(input.Name),
		BaseURL:          strings.TrimSpace(input.BaseURL),
		GroupID:          groupID,
		AccountExpiresAt: input.AccountExpiresAt,
		ProviderCode:     input.ProviderCode,
		ProtocolFamily:   input.ProtocolFamily,
		CapabilityDomain: input.CapabilityDomain,
		SharedConfig:     sharedConfig,
		Members:          members,
	}, access)
	if err != nil {
		return nil, err
	}
	result := &BatchCreateResult{
		OwnerSystemAccountID: created.OwnerSystemAccountID,
		Family: &BatchCreatedFamily{
			ID: created.FamilyID, Name: strings.TrimSpace(input.Name),
			ConfigRevision: created.ConfigRevision, MemberCount: len(created.Members),
		},
		Accounts: make([]BatchCreatedAccount, 0, len(created.Members)),
	}
	for index := range created.Members {
		member := created.Members[index]
		result.Accounts = append(result.Accounts, BatchCreatedAccount{
			ID: member.ID, Name: names[index], Status: member.Status, ConfigRevision: member.ConfigRevision,
		})
	}
	return result, nil
}

// familySharedConfigFromCreateInput 把批量创建载荷里归父的共享字段收敛成
// canonical shared_config；连接身份、Base URL、分组、到期、Key/名称/状态
// 不进共享 JSON。
func familySharedConfigFromCreateInput(input CreateInput) (string, error) {
	domain := strings.TrimSpace(input.CapabilityDomain)
	if domain == "" {
		domain = accountscore.CapabilityDomainChat
	}
	config := accountscore.FamilySharedConfig{
		SupportedModels:      append([]accountscore.SupportedModelInput{}, input.SupportedModelItems...),
		Tags:                 append([]string{}, input.Tags...),
		AvailabilitySchedule: input.AvailabilitySchedule,
		ModelMappings:        append([]accountscore.ModelMapping{}, input.ModelMappings...),
		TemporaryUnavailableContinuousProbeEnabled: input.TemporaryUnavailableContinuousProbeEnabled,
		BackgroundProbeEnabled:                     input.BackgroundProbeEnabled,
	}
	if domain == accountscore.CapabilityDomainChat {
		config.Protocols = append([]string{}, input.Protocols...)
		if input.TestProtocol != nil {
			config.TestProtocol = strings.TrimSpace(*input.TestProtocol)
		}
		if input.ProtocolFace != nil && config.TestProtocol == "" {
			config.TestProtocol = strings.TrimSpace(*input.ProtocolFace)
		}
		if len(config.Protocols) == 0 && config.TestProtocol != "" {
			// 批量创建载荷可能只显式给 protocolFace（testProtocol 来源），
			// canonical shared 至少保留该协议，父详情/父编辑才能回显。
			config.Protocols = []string{config.TestProtocol}
		}
	} else if len(input.Protocols) > 0 || (input.TestProtocol != nil && strings.TrimSpace(*input.TestProtocol) != "") {
		// 五域协议由父表能力域唯一决定，canonical 必须保持为空（设计 §7.1/§7.2）。
		return "", &ValidationError{Message: "非对话域父账户共享配置不支持支持协议/检查协议"}
	}
	if input.HealthCheckModel != nil {
		config.HealthCheckModel = strings.TrimSpace(*input.HealthCheckModel)
	}
	if input.ProxyPoolID != nil {
		config.ProxyPoolID = strings.TrimSpace(*input.ProxyPoolID)
	}
	if value, ok := input.Credentials["service_tier_override"].(string); ok {
		config.ServiceTierOverride = value
	}
	if value, ok := input.Credentials["reasoning_effort_override"].(string); ok {
		config.ReasoningEffortOverride = value
	}
	config.ErrorPolicyRules = anyValueSlice(input.Credentials["error_handling_rules"])
	config.ErrorHandlingRuleOverrides = anyValueSlice(input.Credentials["error_handling_rule_overrides"])
	config.ResponseInspectionRules = anyValueSlice(input.Credentials["response_inspection_rules"])
	data, err := json.Marshal(config)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func anyValueSlice(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []map[string]any:
		out := make([]any, 0, len(typed))
		for index := range typed {
			out = append(out, typed[index])
		}
		return out
	default:
		return nil
	}
}

func (s *Store) createFamilyInTx(ctx context.Context, tx *sql.Tx, input accountscore.FamilyCreateInput, access AccessScope, now time.Time, nowISO string,
) (*accountscore.FamilyCreateResult, []*CreateResult, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, nil, &ValidationError{Message: "父账户名称不能为空"}
	}
	baseURL := strings.TrimSpace(input.BaseURL)
	if baseURL == "" {
		return nil, nil, &ValidationError{Message: "父账户 Base URL 不能为空"}
	}
	groupID := strings.TrimSpace(input.GroupID)
	if groupID == "" {
		return nil, nil, &ValidationError{Message: "父账户必须选择分组"}
	}
	// 父表到期与子账户同口径归一为 RFC3339（复审 minor #6）：父行存原始提交
	// 串会让详情回显与子账户不一致。
	if input.AccountExpiresAt != nil && strings.TrimSpace(*input.AccountExpiresAt) != "" {
		canonical, valid := canonicalRFC3339(*input.AccountExpiresAt)
		if !valid {
			return nil, nil, &ValidationError{Message: "账户套餐到期时间必须是有效时间字符串"}
		}
		input.AccountExpiresAt = &canonical
	} else {
		input.AccountExpiresAt = nil
	}
	if len(input.Members) == 0 {
		return nil, nil, &ValidationError{Message: "父子账户至少需要 1 个子账户"}
	}
	if len(input.Members) > AccountBatchCreateLimit {
		return nil, nil, &ValidationError{Message: "父子账户最多创建 20 个子账户"}
	}
	if input.FamilyTier < 0 {
		return nil, nil, &ValidationError{Message: "族档位必须大于等于 0"}
	}
	if input.SuperPriorityEnabled && input.FallbackEnabled {
		return nil, nil, &ValidationError{Message: "整族超级优先与整族降级备用不能同时开启"}
	}
	sharedConfig, err := normalizeFamilySharedConfig(input.SharedConfig)
	if err != nil {
		return nil, nil, err
	}
	// 同族重复 Key 拒绝（设计 §5.2）：导入计划已做批量校验，内核再兜一层，
	// 防止 P3 批量创建或程序化调用绕过计划层写入重复凭据。
	seenKeys := map[string]bool{}
	for index := range input.Members {
		key, _ := input.Members[index].Credentials["api_key"].(string)
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if seenKeys[key] {
			return nil, nil, &ValidationError{Message: "同一族内 API Key 不能重复"}
		}
		seenKeys[key] = true
	}

	owner, err := access.OwnerID()
	if err != nil {
		return nil, nil, err
	}
	group, err := s.groupOwnerReference(ctx, tx, groupID)
	if err != nil {
		return nil, nil, err
	}
	if group == nil {
		return nil, nil, &ValidationError{Message: "父账户分组无效"}
	}
	if access.CanAccessAll() {
		owner = group.systemAccountID
	}
	if group.systemAccountID != owner {
		return nil, nil, &ValidationError{Message: "父账户分组无效"}
	}

	// 父名不得与同 owner 未删除账户名 / 族名冲突（设计 §4.1 第 1 条）。
	var existing string
	err = tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("accounts")+`
		WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) = lower(?)
		LIMIT 1`), owner, name).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return nil, nil, err
	}
	if err == nil {
		return nil, nil, &accountscore.ConflictError{Message: "同一用户下账户名称已存在：" + name}
	}
	err = tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("account_families")+`
		WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) = lower(?)
		LIMIT 1`), owner, name).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return nil, nil, err
	}
	if err == nil {
		return nil, nil, &accountscore.ConflictError{Message: "同一用户下族名称已存在：" + name}
	}

	// 子账户编号名预检：批内不得重名，且不得与同 owner 未删除账户名冲突。
	// 逐成员 INSERT 也会命中冲突并回滚，但先在父行插入前报出与批量创建一致
	// 的名称错误，避免把“族名/成员名”混淆成外键或事务错误。
	memberNames := make([]string, 0, len(input.Members))
	seenMemberNames := map[string]bool{}
	for index := range input.Members {
		memberName := strings.TrimSpace(input.Members[index].Name)
		if memberName == "" {
			continue
		}
		key := strings.ToLower(memberName)
		if seenMemberNames[key] {
			return nil, nil, &ValidationError{Message: "同一族内子账户名称不能重复：" + memberName}
		}
		seenMemberNames[key] = true
		memberNames = append(memberNames, memberName)
	}
	for _, memberName := range memberNames {
		err = tx.QueryRowContext(ctx, s.bind(`SELECT id FROM `+s.table("accounts")+`
			WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) = lower(?)
			LIMIT 1`), owner, memberName).Scan(&existing)
		if err != nil && err != sql.ErrNoRows {
			return nil, nil, err
		}
		if err == nil {
			return nil, nil, &accountscore.ConflictError{Message: "同一用户下账户名称已存在：" + memberName}
		}
	}

	// 父连接身份以首个成员的创建载荷解析；所有成员必须与父层共享同一连接
	// 身份，避免同一族内出现静默分叉。
	first := input.Members[0]
	providerCode := strings.TrimSpace(input.ProviderCode)
	if providerCode == "" {
		providerCode = strings.TrimSpace(first.ProviderCode)
	}
	protocolFamily := strings.TrimSpace(input.ProtocolFamily)
	if protocolFamily == "" {
		protocolFamily = strings.TrimSpace(first.ProtocolFamily)
	}
	domain := strings.TrimSpace(input.CapabilityDomain)
	if domain == "" {
		domain = strings.TrimSpace(first.CapabilityDomain)
	}
	if domain == "" {
		domain = accountscore.CapabilityDomainChat
	}
	if providerCode == "" || protocolFamily == "" {
		return nil, nil, &ValidationError{Message: "父账户连接身份不完整"}
	}
	preset := strings.TrimSpace(input.ConnectionPresetCode)
	if preset == "" {
		face := ""
		if first.ProtocolFace != nil {
			face = *first.ProtocolFace
		}
		test := ""
		if first.TestProtocol != nil {
			test = *first.TestProtocol
		}
		connPlan, err := resolveCreateConnections(domain, providerCode, protocolFamily,
			first.Protocols, face, test, baseURL)
		if err != nil {
			return nil, nil, err
		}
		preset = connPlan.healthConnection.preset
	}

	familyID := s.newI("afam")
	if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO `+s.table("account_families")+`
		(id, system_account_id, name, base_url, group_id, account_expires_at,
		 provider_code, protocol_family, connection_preset_code, capability_domain, shared_config,
		 family_tier, super_priority_enabled, fallback_enabled, lock_enabled,
		 config_revision, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`),
		familyID, owner, name, baseURL, groupID, input.AccountExpiresAt,
		providerCode, protocolFamily, preset, domain, sharedConfig,
		input.FamilyTier, input.SuperPriorityEnabled, input.FallbackEnabled, input.LockEnabled,
		nowISO, nowISO); err != nil {
		if strings.Contains(err.Error(), "idx_account_families_owner_name_unique_lower") {
			return nil, nil, &accountscore.ConflictError{Message: "同一用户下族名称已存在：" + name}
		}
		return nil, nil, err
	}

	result := &accountscore.FamilyCreateResult{FamilyID: familyID, OwnerSystemAccountID: owner, ConfigRevision: 1}
	memberResults := make([]*CreateResult, 0, len(input.Members))
	for index := range input.Members {
		member := input.Members[index]
		if err := assertFamilyMemberSharesBaseline(&member, input, baseURL, groupID, providerCode, protocolFamily, domain, familyID); err != nil {
			return nil, nil, err
		}
		created, err := s.createInTx(ctx, tx, member, access, now, nowISO)
		if err != nil {
			return nil, nil, err
		}
		memberResults = append(memberResults, created)
		result.Members = append(result.Members, accountscore.FamilyMemberCreateResult{
			ID: created.ID, Status: created.Status, ConfigRevision: created.ConfigRevision,
		})
	}
	return result, memberResults, nil
}

// assertFamilyMemberSharesBaseline 把父层基线强制到成员载荷上：成员不允许
// 在族内独立选择连接身份、Base URL、分组或到期。导入计划已按父层合并；
// P3 批量创建同样走本函数，避免调用方漏填或分叉。
func assertFamilyMemberSharesBaseline(member *accountscore.CreateInput, family accountscore.FamilyCreateInput,
	baseURL, groupID, providerCode, protocolFamily, domain, familyID string,
) error {
	if strings.TrimSpace(member.Name) == "" {
		return &ValidationError{Message: "子账户名称不能为空"}
	}
	if value := strings.TrimSpace(member.ProviderCode); value != "" && value != providerCode {
		return &ValidationError{Message: "子账户连接身份必须与父账户一致"}
	}
	member.ProviderCode = providerCode
	if value := strings.TrimSpace(member.ProtocolFamily); value != "" && value != protocolFamily {
		return &ValidationError{Message: "子账户连接身份必须与父账户一致"}
	}
	member.ProtocolFamily = protocolFamily
	if value := strings.TrimSpace(member.CapabilityDomain); value != "" && value != domain {
		return &ValidationError{Message: "子账户能力域必须与父账户一致"}
	}
	member.CapabilityDomain = domain
	if value := strings.TrimSpace(member.BaseURL); value != "" && value != baseURL {
		return &ValidationError{Message: "子账户 Base URL 必须与父账户一致"}
	}
	member.BaseURL = baseURL
	if member.GroupID != nil {
		if value := strings.TrimSpace(*member.GroupID); value != "" && value != groupID {
			return &ValidationError{Message: "子账户分组必须与父账户一致"}
		}
	}
	member.GroupID = &groupID
	member.AccountExpiresAt = family.AccountExpiresAt
	member.FamilyID = &familyID
	return nil
}

// familySharedConfigKeys 是父表 canonical shared_config 的白名单（设计
// §4.1/§7.1）。连接身份（providerCode/protocolFamily/connectionPresetCode/
// capabilityDomain）、Base URL/分组/到期、api_key/name/status 都是父表顶层
// 列或子账户专属字段，出现即拒绝，避免整包写入把事实源写分叉。
var familySharedConfigKeys = map[string]bool{
	"protocols": true, "testProtocol": true, "supportedModels": true, "healthCheckModel": true,
	"proxyPoolId": true,
	"tags":        true, "availabilitySchedule": true,
	"temporaryUnavailableContinuousProbeEnabled": true, "backgroundProbeEnabled": true,
	"modelMappings": true, "serviceTierOverride": true, "reasoningEffortOverride": true,
	"errorPolicyRules": true, "errorHandlingRuleOverrides": true, "responseInspectionRules": true,
}

// normalizeFamilySharedConfig 校验并归一化父层 canonical shared_config：
// 只接受白名单键，字段类型经 FamilySharedConfig 复核，输出稳定 JSON。
// 空串等价于空对象；JSON null/数组/标量一律 400。
func normalizeFamilySharedConfig(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "{}", nil
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil || record == nil {
		return "", &ValidationError{Message: "父账户共享配置必须是 JSON 对象"}
	}
	// 账户仅支持绑定代理池：家庭 shared_config 的旧直接代理键 proxyProfileId
	// （含 null/任意值）必须在未知字段通用报错前显式拒绝并返回定制文案。
	if _, exists := record["proxyProfileId"]; exists {
		return "", &ValidationError{Message: accountProxyProfileRetiredMessage}
	}
	unknown := []string{}
	for key := range record {
		if !familySharedConfigKeys[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		accountscore.SortStrings(unknown)
		return "", &ValidationError{Message: "父账户共享配置包含未知字段：" + strings.Join(unknown, "、")}
	}
	var config accountscore.FamilySharedConfig
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return "", &ValidationError{Message: "父账户共享配置字段类型无效"}
	}
	data, err := json.Marshal(config)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
