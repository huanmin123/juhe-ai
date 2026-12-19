package accounts

// 父子账户成员读/写端点（AI账户父子账户与多Key容器设计 §6.2/§10.1）：
// GET /account-families/{id}/members 复用主列表行投影并补 Key 掩码；
// POST /account-families/{id}/members 只接收子账户专属字段，父层共享配置
// 从 canonical shared_config 继承，父 configRevision 同事务推进。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// FamilyNotFoundError 表示父容器不存在或不在当前访问范围；路由映射 404。
type FamilyNotFoundError struct{}

func (e *FamilyNotFoundError) Error() string { return "父账户不存在" }

// FamilyMemberAddInput 是成员新增端点的子账户专属入参；共享配置由父层继承。
type FamilyMemberAddInput struct {
	APIKey               string
	Priority             *int
	ConcurrencyLimit     *int
	RPMLimit             *int
	SuperPriorityEnabled *bool
	FallbackEnabled      *bool
	Notes                *string
}

// ListFamilyMembers 返回父容器下全部子账户（最多 20，不分页），行形状与主
// 列表一致，额外带 familyId 与 apiKeyPreview。
func (s *Store) ListFamilyMembers(ctx context.Context, access AccessScope, familyID string) ([]ListItem, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, &FamilyNotFoundError{}
	}
	if _, err := s.familyOwnerForAccess(ctx, s.db, familyID, access); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id FROM `+s.table("accounts")+`
		WHERE family_id = ? AND deleted_at IS NULL
		ORDER BY created_at ASC, LENGTH(name) ASC, name ASC
		LIMIT 20`), familyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []ListItem{}, nil
	}
	page, err := s.ListPage(ctx, access, ListOptions{
		IDs: ids, FamilyID: familyID, Page: 1, PageSize: len(ids),
	})
	if err != nil {
		return nil, err
	}
	byID := map[string]ListItem{}
	for index := range page.Items {
		byID[page.Items[index].ID] = page.Items[index]
	}
	ordered := make([]ListItem, 0, len(ids))
	for _, id := range ids {
		item, ok := byID[id]
		if !ok {
			// 首查命中的成员行在列表深读缺席说明数据在两读之间变化或归属
			// 分裂；静默跳过会让父行计数与成员页不一致（复审 M2），改为显式
			// 失败让调用方刷新重试。
			return nil, errors.New("子账户列表读取不完整，请刷新重试")
		}
		family := familyID
		item.FamilyID = &family
		ordered = append(ordered, item)
	}
	if err := s.hydrateFamilyMemberPreviews(ctx, ordered); err != nil {
		return nil, err
	}
	return ordered, nil
}

// AddFamilyMember 在父容器事务内创建 1 个子账户并推进父 configRevision。
func (s *Store) AddFamilyMember(ctx context.Context, access AccessScope, familyID string, input FamilyMemberAddInput) (*CreateResult, int64, error) {
	ctx = ensureCtx(ctx)
	familyID = strings.TrimSpace(familyID)
	if familyID == "" {
		return nil, 0, &FamilyNotFoundError{}
	}
	if strings.TrimSpace(input.APIKey) == "" {
		return nil, 0, &ValidationError{Message: "API Key 不能为空"}
	}
	var result *CreateResult
	var nextRevision int64
	_, err := retryAccountWriteTx(func() (struct{}, error) {
		tx, beginErr := s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return struct{}{}, beginErr
		}
		defer tx.Rollback()
		now := s.now()
		nowISO := isoMillis(now)

		parent, owner, loadErr := s.loadFamilyForMemberWrite(ctx, tx, familyID, access)
		if loadErr != nil {
			return struct{}{}, loadErr
		}
		// 父容器必须绑定分组（设计 §4.2.3）：未分组父行不能回落到调用者的
		// 默认分组，否则父子分组不一致或归属跨 owner（复审 M2）。
		if !parent.groupID.Valid || strings.TrimSpace(parent.groupID.String) == "" {
			return struct{}{}, &ValidationError{Message: "父账户未分组，请先编辑父账户重新选择分组"}
		}
		var memberCount int
		if err := tx.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM `+s.table("accounts")+`
			WHERE family_id = ? AND deleted_at IS NULL`), familyID).Scan(&memberCount); err != nil {
			return struct{}{}, err
		}
		if memberCount >= AccountBatchCreateLimit {
			return struct{}{}, &ValidationError{Message: "一个父账户最多包含 20 个子账户"}
		}
		fingerprint := accountCredentialFingerprint(strings.TrimSpace(input.APIKey))
		if err := s.checkFamilyMemberKey(ctx, tx, familyID, "", fingerprint); err != nil {
			return struct{}{}, err
		}
		childName, nameErr := s.nextFamilyMemberName(ctx, tx, owner, parent.name, memberCount+1)
		if nameErr != nil {
			return struct{}{}, nameErr
		}
		child, buildErr := familyMemberCreateInput(parent, childName, input)
		if buildErr != nil {
			return struct{}{}, buildErr
		}
		created, createErr := s.createInTx(ctx, tx, child, access, now, nowISO)
		if createErr != nil {
			return struct{}{}, createErr
		}
		// owner 一致性断言：管理员代操作时必须与父容器同 owner，否则父子
		// 归属分裂且成员页会静默跳过（复审 M2）。
		if created.OwnerSystemAccountID != owner {
			return struct{}{}, &ValidationError{Message: "子账户归属与父账户不一致"}
		}
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("account_families")+`
			SET config_revision = config_revision + 1, updated_at = ?
			WHERE id = ?`), nowISO, familyID); err != nil {
			return struct{}{}, err
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return struct{}{}, commitErr
		}
		result = created
		nextRevision = parent.configRevision + 1
		return struct{}{}, nil
	})
	if err != nil {
		return nil, 0, err
	}
	s.finishCreateSideEffects(ctx, result)
	if result.InitialHealthCheckRequired {
		if effects := s.runtimeResetEffectsOrNil(); effects != nil {
			effects.DispatchAccountHealthCheck(result.ID, "activation")
		}
	}
	return result, nextRevision, nil
}

// checkFamilyMemberKey 在持有父行锁的事务中执行。新增成员时 excludeID 为空。
func (s *Store) checkFamilyMemberKey(ctx context.Context, tx *sql.Tx, familyID, excludeID, fingerprint string) error {
	var duplicate bool
	if err := tx.QueryRowContext(ctx, s.bind(`SELECT EXISTS (SELECT 1 FROM `+s.table("accounts")+`
		WHERE family_id = ? AND deleted_at IS NULL AND credential_fingerprint = ? AND id <> ?)`),
		familyID, fingerprint, excludeID).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return &ValidationError{Message: "同一族内 API Key 不能重复"}
	}
	return nil
}

type familyWriteParent struct {
	id             string
	name           string
	baseURL        string
	groupID        sql.NullString
	accountExpires sql.NullString
	providerCode   string
	protocolFamily string
	domain         string
	sharedConfig   string
	configRevision int64
}

func (s *Store) loadFamilyForMemberWrite(ctx context.Context, tx *sql.Tx, familyID string, access AccessScope) (*familyWriteParent, string, error) {
	owner, err := s.familyOwnerForAccess(ctx, tx, familyID, access)
	if err != nil {
		return nil, "", err
	}
	parent := &familyWriteParent{}
	err = tx.QueryRowContext(ctx, s.bind(`SELECT id, name, base_url, group_id, account_expires_at,
			provider_code, protocol_family, capability_domain, shared_config, config_revision
		FROM `+s.table("account_families")+`
		WHERE id = ? AND deleted_at IS NULL
		FOR UPDATE`), familyID).Scan(&parent.id, &parent.name, &parent.baseURL, &parent.groupID,
		&parent.accountExpires, &parent.providerCode, &parent.protocolFamily, &parent.domain,
		&parent.sharedConfig, &parent.configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", &FamilyNotFoundError{}
	}
	if err != nil {
		return nil, "", err
	}
	return parent, owner, nil
}

func (s *Store) familyOwnerForAccess(ctx context.Context, q accountscore.Queryer, familyID string, access AccessScope) (string, error) {
	var owner string
	err := q.QueryRowContext(ctx, s.bind(`SELECT system_account_id FROM `+s.table("account_families")+`
		WHERE id = ? AND deleted_at IS NULL`), familyID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &FamilyNotFoundError{}
	}
	if err != nil {
		return "", err
	}
	if scoped := access.ManageableID(); scoped != "" && scoped != owner {
		return "", &FamilyNotFoundError{}
	}
	return owner, nil
}

func (s *Store) nextFamilyMemberName(ctx context.Context, tx *sql.Tx, owner, parentName string, start int) (string, error) {
	for index := start; index <= AccountBatchCreateLimit+100; index++ {
		candidate := accountscore.BatchNumberedNames(parentName, index)[index-1]
		var existing string
		err := tx.QueryRowContext(ctx, s.bind(`SELECT id FROM (
				SELECT id FROM `+s.table("accounts")+`
				WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) = lower(?)
				UNION ALL
				SELECT id FROM `+s.table("account_families")+`
				WHERE system_account_id = ? AND deleted_at IS NULL AND lower(name) = lower(?)
			) existing_names LIMIT 1`), owner, candidate, owner, candidate).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if err == nil {
			continue
		}
		return candidate, nil
	}
	return "", &ValidationError{Message: "无法为子账户生成唯一名称"}
}

func familyMemberCreateInput(parent *familyWriteParent, name string, input FamilyMemberAddInput) (CreateInput, error) {
	shared := accountscore.FamilySharedConfig{}
	if strings.TrimSpace(parent.sharedConfig) != "" {
		if err := json.Unmarshal([]byte(parent.sharedConfig), &shared); err != nil {
			return CreateInput{}, &ValidationError{Message: "父账户共享配置损坏，无法新增子账户"}
		}
	}
	credentials := Credentials{"api_key": strings.TrimSpace(input.APIKey)}
	if shared.ServiceTierOverride != "" {
		credentials["service_tier_override"] = shared.ServiceTierOverride
	}
	if shared.ReasoningEffortOverride != "" {
		credentials["reasoning_effort_override"] = shared.ReasoningEffortOverride
	}
	if len(shared.ErrorPolicyRules) > 0 {
		credentials["error_handling_rules"] = shared.ErrorPolicyRules
	}
	if len(shared.ErrorHandlingRuleOverrides) > 0 {
		credentials["error_handling_rule_overrides"] = shared.ErrorHandlingRuleOverrides
	}
	if len(shared.ResponseInspectionRules) > 0 {
		credentials["response_inspection_rules"] = shared.ResponseInspectionRules
	}
	child := CreateInput{
		ProviderCode:         parent.providerCode,
		Name:                 name,
		ProtocolFamily:       parent.protocolFamily,
		BaseURL:              parent.baseURL,
		Credentials:          credentials,
		SupportedModelItems:  append([]accountscore.SupportedModelInput{}, shared.SupportedModels...),
		ModelMappings:        append([]accountscore.ModelMapping{}, shared.ModelMappings...),
		Tags:                 append([]string{}, shared.Tags...),
		Protocols:            append([]string{}, shared.Protocols...),
		AvailabilitySchedule: shared.AvailabilitySchedule,
		CapabilityDomain:     parent.domain,
		FamilyID:             &parent.id,
	}
	if shared.TestProtocol != "" {
		value := shared.TestProtocol
		child.TestProtocol = &value
		child.ProtocolFace = &value
	}
	if shared.HealthCheckModel != "" {
		value := shared.HealthCheckModel
		child.HealthCheckModel = &value
	}
	if shared.ProxyPoolID != "" {
		value := shared.ProxyPoolID
		child.ProxyPoolID = &value
	}
	if parent.groupID.Valid && parent.groupID.String != "" {
		value := parent.groupID.String
		child.GroupID = &value
	}
	if parent.accountExpires.Valid && parent.accountExpires.String != "" {
		value := parent.accountExpires.String
		child.AccountExpiresAt = &value
	}
	child.TemporaryUnavailableContinuousProbeEnabled = shared.TemporaryUnavailableContinuousProbeEnabled
	child.BackgroundProbeEnabled = shared.BackgroundProbeEnabled
	child.Priority = input.Priority
	child.ConcurrencyLimit = input.ConcurrencyLimit
	child.RPMLimit = input.RPMLimit
	child.SuperPriorityEnabled = input.SuperPriorityEnabled
	child.FallbackEnabled = input.FallbackEnabled
	child.Notes = input.Notes
	if shared.BackgroundProbeEnabled != nil && !*shared.BackgroundProbeEnabled {
		child.Status = accountscore.CreationStatus{Status: "active", SkipInitialHealthCheck: true, Schedulable: true}
	} else {
		child.Status = accountscore.AccountCreationStatusInput("pending_test")
		child.PreservePendingTest = true
	}
	return child, nil
}

func (s *Store) hydrateFamilyMemberPreviews(ctx context.Context, items []ListItem) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	for index := range items {
		ids = append(ids, items[index].ID)
	}
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id, credentials_encrypted FROM `+s.table("accounts")+`
		WHERE id IN (`+accountscore.Placeholders(len(ids))+`)`), accountscore.AnySlice(ids)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	previews := map[string]string{}
	for rows.Next() {
		var id, sealed string
		if err := rows.Scan(&id, &sealed); err != nil {
			return err
		}
		var credentials Credentials
		if err := DecryptJSON(s.secret, sealed, &credentials); err != nil {
			continue
		}
		if apiKey, ok := credentials["api_key"].(string); ok {
			previews[id] = accountKeyPreview(apiKey)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index := range items {
		items[index].APIKeyPreview = previews[items[index].ID]
	}
	return nil
}

func accountKeyPreview(apiKey string) string {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return ""
	}
	runes := []rune(key)
	if len(runes) <= 16 {
		if len(runes) <= 8 {
			return string(runes)
		}
		return string(runes[:4]) + "..." + string(runes[len(runes)-4:])
	}
	return string(runes[:8]) + "..." + string(runes[len(runes)-8:])
}
