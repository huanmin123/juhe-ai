package accounts

// 父子账户主列表读面（AI账户父子账户与多Key容器设计 §6.1/§10.1）：主列表
// 返回父容器行（rowType=family）+ 普通独立账户，子账户默认排除；成员页通过
// ListOptions.FamilyID 只读一个族的子账户。父行聚合在本文件内按成员行实时
// 计算，不把父容器塞进 accounts/group_accounts，也不做候选调度。

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// familyListRow 是父容器列表投影 + 成员聚合。
type familyListRow struct {
	id                   string
	name                 string
	baseURL              string
	groupID              sql.NullString
	groupName            sql.NullString
	accountExpiresAt     sql.NullString
	providerCode         string
	protocolFamily       string
	connectionPresetCode sql.NullString
	capabilityDomain     string
	sharedConfig         string
	familyTier           int
	superPriorityEnabled bool
	fallbackEnabled      bool
	lockEnabled          bool
	configRevision       int64
	createdAt            string
	updatedAt            string
	systemAccountID      string
	ownerName            sql.NullString
	// 代理名称投影（T358）：父行绑定存 canonical shared_config（JSON），名称/
	// 类型/启用态经 proxy_pools / proxy_profiles 按 JSON 绑定 ID JOIN 回显
	// （与子行同列同名）；绑定指向已删除池/档案时整组 NULL，投影缺席。
	familyPoolName       sql.NullString
	familyPoolEnabled    sql.NullBool
	familyProfileName    sql.NullString
	familyProfileType    sql.NullString
	familyProfileEnabled sql.NullBool

	memberCount      int
	activeCount      int
	scheduleCount    int
	pendingCount     int
	disabledCount    int
	errorCount       int
	temporaryCount   int
	rateLimitedCount int
	isolatedCount    int
	availableCount   int
	concurrencyLimit int
	rpmLimit         int
	rpmZeroCount     int
	lastUsedAt       sql.NullString
	memberIDs        []string
	aggregateStatus  string
}

// listMergeCandidate 是账号行/父行混排的候选；只保存指针，最终页才构造 ListItem。
type listMergeCandidate struct {
	account *listRow
	family  *familyListRow
}

func (s *Store) listPageWithFamilies(ctx context.Context, access AccessScope, options ListOptions, normalized NormalizedListOptions) (*ListPageResult, error) {
	ctx = ensureCtx(ctx)
	scoped := access.ManageableID()
	now := isoMillis(s.now())
	authorized := s.authorizedReadableIDs(ctx, access)

	// 账号候选：沿用现有 SQL 过滤/排序，但先多取到当前页末尾再与父行归并；
	// 最终页才做重投影/hydrate，避免为混排把整页窗口全量水合。
	candidateLimit := normalized.Page*normalized.PageSize + 1
	if candidateLimit > defaultListWindowRowsTotal+1 {
		candidateLimit = defaultListWindowRowsTotal + 1
	}
	cte, joins := s.listJoins()
	accountArgs := []any{}
	accountWhere := s.listFilters(normalized, scoped, now, authorized, &accountArgs)
	accountOrder := s.listOrderClause(normalized)
	accountArgs = append(accountArgs, candidateLimit)
	rows, err := s.db.QueryContext(ctx, s.bind(cte+`SELECT `+strings.Join(listItemColumns("accounts"), ", ")+`
		FROM `+s.table("accounts")+` accounts`+joins+accountWhere+accountOrder+`
		LIMIT ?`), accountArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accountRows := []listRow{}
	for rows.Next() {
		row, scanErr := scanListRow(rows.Scan)
		if scanErr != nil {
			return nil, scanErr
		}
		accountRows = append(accountRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	familyRows, err := s.listFamilyCandidates(ctx, normalized, scoped, now)
	if err != nil {
		return nil, err
	}
	// 父行在 Go 内按同一排序键排序；账号行已按 SQL 顺序排好，二者归并。
	sort.SliceStable(familyRows, func(i, j int) bool {
		return compareCandidates(listMergeCandidate{family: &familyRows[i]},
			listMergeCandidate{family: &familyRows[j]}, normalized.Sorts) < 0
	})
	merged := make([]listMergeCandidate, 0, len(accountRows)+len(familyRows))
	accountIndex, familyIndex := 0, 0
	for accountIndex < len(accountRows) && familyIndex < len(familyRows) {
		accountCandidate := listMergeCandidate{account: &accountRows[accountIndex]}
		familyCandidate := listMergeCandidate{family: &familyRows[familyIndex]}
		if compareCandidates(accountCandidate, familyCandidate, normalized.Sorts) <= 0 {
			merged = append(merged, accountCandidate)
			accountIndex++
		} else {
			merged = append(merged, familyCandidate)
			familyIndex++
		}
	}
	for ; accountIndex < len(accountRows); accountIndex++ {
		merged = append(merged, listMergeCandidate{account: &accountRows[accountIndex]})
	}
	for ; familyIndex < len(familyRows); familyIndex++ {
		merged = append(merged, listMergeCandidate{family: &familyRows[familyIndex]})
	}

	start := (normalized.Page - 1) * normalized.PageSize
	if start > len(merged) {
		start = len(merged)
	}
	end := start + normalized.PageSize
	hasMore := end < len(merged)
	if end > len(merged) {
		end = len(merged)
	}
	pageCandidates := merged[start:end]

	accountItems := []ListItem{}
	accountRecords := []listRow{}
	familyItems := []ListItem{}
	itemsByID := map[string]ListItem{}
	for _, candidate := range pageCandidates {
		if candidate.account != nil {
			item, itemErr := s.newListItem(*candidate.account, access, authorized[candidate.account.id])
			if itemErr != nil {
				return nil, itemErr
			}
			accountItems = append(accountItems, item)
			accountRecords = append(accountRecords, *candidate.account)
			itemsByID[item.ID] = item
			continue
		}
		item := buildFamilyListItem(candidate.family)
		// availabilityPresentation 与账户行同形合成（复审 minor #3）：父行
		// effectiveAvailability 已按聚合状态映射到 instance_* 词汇，presentation
		// 才能给出前端状态卡片所需的中文标签与动作；父行没有自身健康列，
		// 探针/边界输入传零值 listRow。
		presentation := buildAvailabilityPresentation(item, listRow{}, s.now())
		item.AvailabilityPresentation = &presentation
		familyItems = append(familyItems, item)
		itemsByID[item.ID] = item
	}

	if len(accountItems) > 0 {
		ids := make([]string, 0, len(accountItems))
		for index := range accountItems {
			ids = append(ids, accountItems[index].ID)
		}
		if err := s.hydrateExpeditedOverLimit(ctx, accountItems); err != nil {
			return nil, err
		}
		if err := s.hydrateTags(ctx, accountItems, ids); err != nil {
			return nil, err
		}
		if err := s.hydrateProtocols(ctx, accountItems); err != nil {
			return nil, err
		}
		if err := s.hydrateLockStates(ctx, accountItems, ids); err != nil {
			return nil, err
		}
		s.hydrateBalanceSnapshots(ctx, accountItems)
		if err := s.hydrateListUsage(ctx, accountItems, accountRecords); err != nil {
			return nil, err
		}
		if err := s.hydrateAuthorizationStats(ctx, access, accountItems, accountRecords); err != nil {
			return nil, err
		}
		s.hydrateCurrentConcurrency(ctx, accountItems)
		s.hydrateRuntimeOverlay(ctx, accountItems)
		s.hydrateAvailabilityPresentation(accountItems, accountRecords)
		for index := range accountItems {
			itemsByID[accountItems[index].ID] = accountItems[index]
		}
	}
	// 父行聚合运行态（复审 M3）：用量、当前并发与 RPM 当前值按族内子账户
	// 求和回填；父行本身没有运行态事实，只在展示层聚合。
	if len(familyItems) > 0 {
		if err := s.hydrateFamilyListAggregates(ctx, familyItems, familyRows); err != nil {
			return nil, err
		}
		for index := range familyItems {
			itemsByID[familyItems[index].ID] = familyItems[index]
		}
	}

	items := make([]ListItem, 0, len(pageCandidates))
	for _, candidate := range pageCandidates {
		id := ""
		if candidate.account != nil {
			id = candidate.account.id
		} else {
			id = candidate.family.id
		}
		if item, ok := itemsByID[id]; ok {
			items = append(items, item)
		}
	}
	total := start + len(items)
	if hasMore {
		total++
	}
	return &ListPageResult{
		Items: items, Total: total, HasMore: hasMore,
		Page: normalized.Page, PageSize: normalized.PageSize,
		GeneratedAt: isoMillis(s.now()),
	}, nil
}

// listFamilyCandidates 读取父容器 + 成员聚合。父行不做授权、不做运行态
// overlay；状态/可调度筛选在 Go 内按聚合结果判定。modelPrefix/tagIds 在
// 父层无法直接下推（标签存 canonical JSON），一期禁用父行命中，避免筛出
// 与成员实际不一致的行。
func (s *Store) listFamilyCandidates(ctx context.Context, options NormalizedListOptions, scoped, now string) ([]familyListRow, error) {
	if options.ModelPrefix != "" || len(options.TagIDs) > 0 {
		return nil, nil
	}
	clauses := []string{"f.deleted_at IS NULL"}
	args := []any{now, now}
	if scoped != "" {
		clauses = append(clauses, "f.system_account_id = ?")
		args = append(args, scoped)
	}
	if len(options.IDs) > 0 {
		clauses = append(clauses, "f.id IN ("+accountscore.Placeholders(len(options.IDs))+")")
		args = append(args, accountscore.AnySlice(options.IDs)...)
	}
	if keyword := strings.TrimSpace(options.Keyword); keyword != "" {
		clauses = append(clauses, `f.name COLLATE "C" ILIKE ? ESCAPE '\'`)
		args = append(args, accountNameLikeContainsPattern(keyword))
	}
	if exactName := strings.TrimSpace(options.ExactName); exactName != "" {
		clauses = append(clauses, "f.name = ?")
		args = append(args, exactName)
	}
	if options.GroupID != "" {
		clauses = append(clauses, "f.group_id = ?")
		args = append(args, options.GroupID)
	}
	if options.Domain != "" {
		clauses = append(clauses, "f.capability_domain = ?")
		args = append(args, options.Domain)
	}
	if options.ProviderProtocolProfileID != "" && options.ProviderProtocolProfileID != "all" {
		if preset, ok := contracts.PresetForProfileID(options.ProviderProtocolProfileID); ok {
			clauses = append(clauses, "f.connection_preset_code = ?")
			args = append(args, preset)
		} else {
			clauses = append(clauses, "1 = 0")
		}
	}
	where := " WHERE " + strings.Join(clauses, " AND ")
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT f.id, f.name, f.base_url, f.group_id, groups.name,
			f.account_expires_at, f.provider_code, f.protocol_family, f.connection_preset_code,
			f.capability_domain, f.shared_config, f.family_tier, f.super_priority_enabled,
			f.fallback_enabled, f.lock_enabled, f.config_revision, f.created_at, f.updated_at,
			f.system_account_id, COALESCE(system_accounts_ref.display_name, system_accounts_ref.username, f.system_account_id),
			family_pools.name AS family_pool_name, family_pools.enabled AS family_pool_enabled,
			family_profiles.name AS family_profile_name, family_profiles.type AS family_profile_type,
			family_profiles.enabled AS family_profile_enabled,
			COUNT(members.id),
			COALESCE(SUM(CASE WHEN members.status = 'active'
				AND COALESCE(members.availability_schedule_gate, 1) <> 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'active'
				AND members.availability_schedule_gate = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'pending_test' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'disabled' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'error' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'temporary_unavailable' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'rate_limited' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'quality_isolated' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN members.status = 'active' AND members.schedulable = 1
				AND COALESCE(members.availability_schedule_gate, 1) <> 0
				AND (members.account_expires_at IS NULL OR members.account_expires_at > ?)
				AND (members.cooldown_until IS NULL OR members.cooldown_until <= ?)
				AND (members.last_error_code IS NULL OR members.last_error_code <> 'account_expired')
				THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(members.concurrency_limit), 0),
			COALESCE(SUM(members.rpm_limit), 0),
			COALESCE(SUM(CASE WHEN members.rpm_limit = 0 THEN 1 ELSE 0 END), 0),
			MAX(members.last_used_at),
			COALESCE(array_to_string(array_agg(members.id ORDER BY members.created_at, LENGTH(members.name), members.name)
				FILTER (WHERE members.id IS NOT NULL), ','), '')
		FROM `+s.table("account_families")+` f
		LEFT JOIN `+s.table("accounts")+` members ON members.family_id = f.id AND members.deleted_at IS NULL
		LEFT JOIN `+s.table("groups")+` groups ON groups.id = f.group_id
		LEFT JOIN `+s.table("system_accounts")+` system_accounts_ref ON system_accounts_ref.id = f.system_account_id
		-- 代理名称投影（T358）：绑定 ID 在 canonical shared_config JSON 里，按
		-- PK JOIN 恒至多一行，不放大分页探针；池/档案已删除时整组 NULL。
		LEFT JOIN `+s.table("proxy_pools")+` family_pools
			ON family_pools.id = (f.shared_config::jsonb->>'proxyPoolId')
		LEFT JOIN `+s.table("proxy_profiles")+` family_profiles
			ON family_profiles.id = (f.shared_config::jsonb->>'proxyProfileId')`+where+`
		GROUP BY f.id, f.name, f.base_url, f.group_id, groups.name, f.account_expires_at,
			f.provider_code, f.protocol_family, f.connection_preset_code, f.capability_domain,
			f.shared_config, f.family_tier, f.super_priority_enabled, f.fallback_enabled,
			f.lock_enabled, f.config_revision, f.created_at, f.updated_at, f.system_account_id,
			system_accounts_ref.display_name, system_accounts_ref.username,
			family_pools.id, family_profiles.id`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []familyListRow{}
	for rows.Next() {
		var row familyListRow
		var memberIDText string
		if err := rows.Scan(&row.id, &row.name, &row.baseURL, &row.groupID, &row.groupName,
			&row.accountExpiresAt, &row.providerCode, &row.protocolFamily, &row.connectionPresetCode,
			&row.capabilityDomain, &row.sharedConfig, &row.familyTier, &row.superPriorityEnabled,
			&row.fallbackEnabled, &row.lockEnabled, &row.configRevision, &row.createdAt, &row.updatedAt,
			&row.systemAccountID, &row.ownerName,
			&row.familyPoolName, &row.familyPoolEnabled,
			&row.familyProfileName, &row.familyProfileType, &row.familyProfileEnabled,
			&row.memberCount, &row.activeCount, &row.scheduleCount,
			&row.pendingCount, &row.disabledCount, &row.errorCount, &row.temporaryCount, &row.rateLimitedCount,
			&row.isolatedCount, &row.availableCount,
			&row.concurrencyLimit, &row.rpmLimit, &row.rpmZeroCount, &row.lastUsedAt,
			&memberIDText); err != nil {
			return nil, err
		}
		row.memberIDs = splitFamilyMemberIDs(memberIDText)
		row.aggregateStatus = familyAggregateStatus(&row)
		if !familyMatchesStatus(&row, options.Status, options.Schedulable) {
			continue
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// familyAggregateStatus 取族内最优状态（父子账户设计 §6.1 与前端夹具规则，
// 2026-12-13 复审 M1 裁决）：active > pending_test > temporary_unavailable
// （含 rate_limited / quality_isolated）> error > disabled。质量隔离与限流
// 归入临时不可用桶，不再静默丢失。
func familyAggregateStatus(row *familyListRow) string {
	if row.activeCount > 0 {
		return "active"
	}
	if row.scheduleCount > 0 {
		return "schedule_out_of_window"
	}
	if row.pendingCount > 0 {
		return "pending_test"
	}
	if row.temporaryCount+row.rateLimitedCount+row.isolatedCount > 0 {
		return "temporary_unavailable"
	}
	if row.errorCount > 0 {
		return "error"
	}
	return "disabled"
}

// familyStatusCounts 把族内状态归并成前端桶：限流与质量隔离并入
// temporaryUnavailable；时间计划外单独成桶，不静默并入 active（设计 §6.1）。
func familyStatusCounts(row *familyListRow) *AccountFamilyStatusCounts {
	return &AccountFamilyStatusCounts{
		Active:               row.activeCount,
		ScheduleOutOfWindow:  row.scheduleCount,
		PendingTest:          row.pendingCount,
		Disabled:             row.disabledCount,
		Error:                row.errorCount,
		TemporaryUnavailable: row.temporaryCount + row.rateLimitedCount + row.isolatedCount,
	}
}

func familyMatchesStatus(row *familyListRow, status, schedulable string) bool {
	// 与账户行的多状态筛选同口径：status 支持逗号分隔的多值，父行按聚合
	// 状态命中任一选中值（复审 M1：原实现拿原始串做全等比较，多选恒空）。
	if statuses := accountStatusFilterValues(status); len(statuses) > 0 {
		matched := false
		for _, value := range statuses {
			if value == row.aggregateStatus {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	switch schedulable {
	case "enabled":
		return row.availableCount > 0
	case "disabled":
		return row.availableCount == 0
	case "cooling":
		return row.temporaryCount > 0
	default:
		return true
	}
}

// buildFamilyListItem 把父容器聚合投影成与账户列表同构的行；父行没有自己的
// Key/余额/健康事实，运行态字段保持零值。
func buildFamilyListItem(row *familyListRow) ListItem {
	shared := accountscore.FamilySharedConfig{}
	if strings.TrimSpace(row.sharedConfig) != "" {
		_ = json.Unmarshal([]byte(row.sharedConfig), &shared)
	}
	testProtocol := shared.TestProtocol
	if testProtocol == "" {
		testProtocol = row.capabilityDomain
	}
	protocols := append([]string{}, shared.Protocols...)
	if len(protocols) == 0 && testProtocol != "" {
		protocols = []string{testProtocol}
	}
	tags := make([]TagSummary, 0, len(shared.Tags))
	for _, tag := range shared.Tags {
		// 父行没有独立标签实体，共享标签以名称回显；ID 加前缀避免与账户
		// 标签实体 ID（acctag_*）混用（复审 minor #2）。
		tags = append(tags, TagSummary{ID: "family_tag_" + tag, Name: tag})
	}
	memberCount := row.memberCount
	availableCount := row.availableCount
	statusCounts := familyStatusCounts(row)
	familyTier := row.familyTier
	lockEnabled := row.lockEnabled
	backgroundProbeEnabled := true
	if shared.BackgroundProbeEnabled != nil {
		backgroundProbeEnabled = *shared.BackgroundProbeEnabled
	}
	rpmLimit := row.rpmLimit
	if row.rpmZeroCount > 0 {
		rpmLimit = 0
	}
	systemAccountID := row.systemAccountID
	ownerName := sqlNullStringPtr(row.ownerName)
	groupID := sqlNullStringPtr(row.groupID)
	groupName := sqlNullStringPtr(row.groupName)
	expiresAt := sqlNullStringPtr(row.accountExpiresAt)
	lastUsedAt := sqlNullStringPtr(row.lastUsedAt)
	// 父行连接身份以 registry preset 反查档案 ID，与账户行同形（复审 minor #1；
	// 未知 preset 保留原值，前端按连接身份徽章降级）。
	profileID := row.connectionPresetCode.String
	if derived, ok := contracts.PresetProfileID(row.connectionPresetCode.String); ok {
		profileID = derived
	}
	item := ListItem{
		ID: row.id, RowType: "family", ConfigRevision: row.configRevision,
		SystemAccountID: &systemAccountID, OwnerSystemAccountID: row.systemAccountID,
		OwnerSystemAccountName: ownerName,
		DriverCode:             row.providerCode, ProviderProtocolProfileID: profileID,
		ProtocolFamily: row.protocolFamily, ProtocolFace: testProtocol, TestProtocol: testProtocol,
		Protocols: protocols, CapabilityDomain: row.capabilityDomain,
		Name: row.name, Status: row.aggregateStatus,
		ConcurrencyLimit: row.concurrencyLimit, RPMLimit: rpmLimit,
		SuperPriorityEnabled: row.superPriorityEnabled, FallbackEnabled: row.fallbackEnabled,
		Tags: tags, HealthCheckModel: shared.HealthCheckModel,
		Schedulable: availableCount > 0, AccountExpiresAt: expiresAt, LastUsedAt: lastUsedAt,
		BoundGroupID: groupID, BoundGroupName: groupName,
		MemberCount: &memberCount, AvailableCount: &availableCount, StatusCounts: statusCounts,
		FamilyTier: &familyTier, FamilyLockEnabled: &lockEnabled,
		Permissions: ownerPermissions(), AccessType: "owner",
		BackgroundProbeEnabled: backgroundProbeEnabled,
		EffectiveAvailability:  familyEffectiveAvailability(row),
	}
	// 共享代理与时间计划投影（复审 M3）：父行没有自己的代理列，按 canonical
	// shared_config 的绑定展示；名称/类型/启用态与子行同名同形（T358），由
	// listFamilyCandidates 的 proxy_pools / proxy_profiles JOIN 按 JSON 绑定
	// ID 取得，绑定指向已删除池/档案时整组 NULL、名称字段缺席（ID 保留）。
	// 时间计划直接复用共享配置形状。
	if shared.ProxyPoolID != "" {
		targetType := "pool"
		poolID := shared.ProxyPoolID
		item.ProxyTargetType = &targetType
		item.ProxyPoolID = &poolID
		if row.familyPoolName.Valid && row.familyPoolName.String != "" {
			item.ProxyPoolName = &row.familyPoolName.String
			enabled := row.familyPoolEnabled.Bool && row.familyPoolEnabled.Valid
			item.ProxyPoolEnabled = &enabled
		}
	} else if shared.ProxyProfileID != "" {
		targetType := "profile"
		profileID := shared.ProxyProfileID
		item.ProxyTargetType = &targetType
		item.ProxyProfileID = &profileID
		if row.familyProfileName.Valid && row.familyProfileName.String != "" {
			item.ProxyProfileName = &row.familyProfileName.String
			if proxyType := normalizedProxyType(row.familyProfileType); proxyType != nil {
				item.ProxyProfileType = proxyType
			}
			enabled := row.familyProfileEnabled.Bool && row.familyProfileEnabled.Valid
			item.ProxyProfileEnabled = &enabled
		}
	}
	if shared.AvailabilitySchedule != nil {
		if encoded, err := json.Marshal(shared.AvailabilitySchedule); err == nil {
			var schedule AvailabilitySchedule
			if json.Unmarshal(encoded, &schedule) == nil {
				item.AvailabilitySchedule = &schedule
			}
		}
	}
	return item
}

// familyEffectiveAvailability 把父行聚合状态翻译为与账户行同词汇的可用性
// 投影（复审 minor #3）：前端按 instance_* 状态渲染状态卡片，直接输出
// aggregateStatus 原始码会让标签显示英文、availabilityPresentation 也失去
// 可映射分支。只要有可调度子账户即视为可调度；整族不可调度时再按聚合状态
// 选择阻断原因。
func familyEffectiveAvailability(row *familyListRow) EffectiveAvailability {
	if row.availableCount > 0 {
		return EffectiveAvailability{Available: true, Status: "available", Label: "可调度", Color: "green"}
	}
	switch row.aggregateStatus {
	case "disabled":
		return blockedAvailability("instance_disabled", "账户停用", "default", "account",
			"父账户下全部子账户已停用，当前不可调度", nil)
	case "schedule_out_of_window":
		return blockedAvailability("schedule_out_of_window", "非时间段", "blue", "schedule",
			"父账户下全部正常子账户当前处于时间计划外，恢复时段后自动参与调度", nil)
	case "pending_test":
		return blockedAvailability("instance_pending_test", "账户待检查", "blue", "account",
			"父账户下全部子账户正在等待后台健康检查，检查通过前不会参与调度", nil)
	case "error":
		return blockedAvailability("instance_error", "账户异常", "red", "account",
			"父账户下全部子账户处于异常状态，当前不可调度", nil)
	case "temporary_unavailable":
		return blockedAvailability("instance_temporary_unavailable", "账户临时不可调用", "gold", "account",
			"父账户下全部子账户临时不可调用，恢复前不会参与调度", nil)
	}
	return blockedAvailability("instance_unschedulable", "账户停调", "orange", "account",
		"父账户当前没有可调度子账户", nil)
}

func splitFamilyMemberIDs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if id := strings.TrimSpace(part); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func sqlNullStringPtr(value sql.NullString) *string {
	if !value.Valid || value.String == "" {
		return nil
	}
	text := value.String
	return &text
}

func sqlNullBoolPtr(value sql.NullBool) *bool {
	if !value.Valid {
		return nil
	}
	enabled := value.Bool
	return &enabled
}

func familyStatusRank(status string) int {
	switch status {
	case "active", "schedule_out_of_window":
		return 1
	case "temporary_unavailable":
		return 2
	case "rate_limited":
		return 3
	case "pending_test":
		return 4
	case "quality_isolated":
		return 5
	case "error":
		return 6
	case "disabled":
		return 7
	default:
		return 8
	}
}

func accountSortStatus(row *listRow) string {
	if row == nil {
		return ""
	}
	if row.lastErrorCode.Valid && row.lastErrorCode.String == "account_expired" {
		return "disabled"
	}
	if row.accountExpiresAt.Valid && row.accountExpiresAt.String != "" {
		// 排序只做近似比较；过期判定由 SQL 过滤/状态投影承担。
		if row.status != "active" {
			return row.status
		}
	}
	if row.status != "active" {
		return row.status
	}
	if row.cooldownUntil.Valid && row.cooldownUntil.String != "" {
		return "temporary_unavailable"
	}
	if row.availabilityScheduleGate.Valid && row.availabilityScheduleGate.Int64 == 0 {
		return "schedule_out_of_window"
	}
	if row.schedulable != 1 {
		return "disabled"
	}
	return row.status
}

func compareCandidates(left, right listMergeCandidate, sorts []ListSort) int {
	for _, sort := range sorts {
		leftValue, rightValue := candidateSortValue(left, sort.Field), candidateSortValue(right, sort.Field)
		if sort.Field == "lastUsedAt" && leftValue.present != rightValue.present {
			// 最近使用时间为空的行恒排最后，与既有 SQL 的
			// CASE WHEN ... IS NULL THEN 1 ELSE 0 END 口径一致，不随方向翻转。
			if !leftValue.present {
				return 1
			}
			return -1
		}
		comparison := compareSortValue(leftValue, rightValue, sort.Field)
		if comparison == 0 {
			continue
		}
		if sort.Order == "desc" {
			return -comparison
		}
		return comparison
	}
	leftID, rightID := candidateID(left), candidateID(right)
	switch {
	case leftID < rightID:
		return -1
	case leftID > rightID:
		return 1
	default:
		return 0
	}
}

type sortValue struct {
	number  int64
	text    string
	present bool
}

func candidateID(candidate listMergeCandidate) string {
	if candidate.account != nil {
		return candidate.account.id
	}
	return candidate.family.id
}

func candidateSortValue(candidate listMergeCandidate, field string) sortValue {
	if candidate.account != nil {
		row := candidate.account
		switch field {
		case "priority":
			return sortValue{number: int64(row.priority), present: true}
		case "superPriority":
			return sortValue{number: int64(row.superPriorityEnabled), present: true}
		case "fallback":
			return sortValue{number: int64(row.fallbackEnabled), present: true}
		case "name":
			return sortValue{text: row.name, present: true}
		case "systemAccount":
			if row.systemAccountName.Valid {
				return sortValue{text: row.systemAccountName.String, present: true}
			}
			return sortValue{text: row.systemAccountID, present: true}
		case "concurrency":
			return sortValue{number: int64(row.concurrencyLimit), present: true}
		case "status":
			return sortValue{number: int64(familyStatusRank(accountSortStatus(row))), present: true}
		case "accountExpiresAt":
			return sortValue{text: row.accountExpiresAt.String, present: row.accountExpiresAt.Valid}
		case "lastUsedAt":
			return sortValue{text: row.lastUsedAt.String, present: row.lastUsedAt.Valid}
		default:
			return sortValue{number: int64(row.priority), present: true}
		}
	}
	row := candidate.family
	switch field {
	case "priority":
		return sortValue{number: int64(row.familyTier), present: true}
	case "superPriority":
		return sortValue{number: boolSortValue(row.superPriorityEnabled), present: true}
	case "fallback":
		return sortValue{number: boolSortValue(row.fallbackEnabled), present: true}
	case "name":
		return sortValue{text: row.name, present: true}
	case "systemAccount":
		if row.ownerName.Valid {
			return sortValue{text: row.ownerName.String, present: true}
		}
		return sortValue{text: row.systemAccountID, present: true}
	case "concurrency":
		return sortValue{number: int64(row.concurrencyLimit), present: true}
	case "status":
		return sortValue{number: int64(familyStatusRank(row.aggregateStatus)), present: true}
	case "accountExpiresAt":
		return sortValue{text: row.accountExpiresAt.String, present: row.accountExpiresAt.Valid}
	case "lastUsedAt":
		return sortValue{text: row.lastUsedAt.String, present: row.lastUsedAt.Valid}
	default:
		return sortValue{number: int64(row.familyTier), present: true}
	}
}

func boolSortValue(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func compareSortValue(left, right sortValue, field string) int {
	if field == "lastUsedAt" {
		if !left.present && !right.present {
			return 0
		}
		if !left.present {
			return 1
		}
		if !right.present {
			return -1
		}
	}
	if left.number != right.number {
		if left.number < right.number {
			return -1
		}
		return 1
	}
	if left.text < right.text {
		return -1
	}
	if left.text > right.text {
		return 1
	}
	return 0
}

// hydrateFamilyListAggregates 把父行的用量、当前并发与 RPM 当前值按成员求和
// （复审 M3：父行不是账户，运行态只在展示层聚合）。成员均为直连子账户，统计
// scope 按 account 口径；任一读失败与账户行同语义（用量失败整页失败，并发/
// RPM 降级为 0）。
func (s *Store) hydrateFamilyListAggregates(ctx context.Context, items []ListItem, rows []familyListRow) error {
	memberFamily := map[string]string{}
	memberItems := []ListItem{}
	scopes := []UsageScope{}
	accountingByFamily := map[string]gatewayusage.CacheAccounting{}
	for _, row := range rows {
		// 父容器与成员共享厂商/协议档案，缓存率分母按父行协议族归一
		// （T364：anthropic → input+read+write）；成员源 scope 不单独查询
		// 协议列，避免为聚合多打一轮成员读面。
		accountingByFamily[row.id] = gatewayusage.CacheAccountingForProtocolCode(row.protocolFamily)
		for _, memberID := range row.memberIDs {
			memberFamily[memberID] = row.id
			memberItems = append(memberItems, ListItem{ID: memberID})
			scopes = append(scopes, accountUsageScope(memberID, row.systemAccountID, ""))
		}
	}
	if len(memberItems) == 0 {
		return nil
	}
	s.hydrateCurrentConcurrency(ctx, memberItems)
	concurrencyByFamily := map[string]int{}
	rpmByFamily := map[string]int{}
	for index := range memberItems {
		familyID := memberFamily[memberItems[index].ID]
		concurrencyByFamily[familyID] += memberItems[index].CurrentConcurrency
		rpmByFamily[familyID] += memberItems[index].RPMCurrent
	}
	todayByFamily := map[string]TodayUsageSummary{}
	totalByFamily := map[string]UsageSummary{}
	if s.usage != nil {
		todayKey := s.usageStatsTodayKey(ctx)
		todays, err := s.usage.AccountListUsageSummaries(ctx, scopes, todayKey)
		if err != nil {
			return err
		}
		totals, err := s.usage.AccountListUsageSummaries(ctx, scopes, "")
		if err != nil {
			return err
		}
		for memberID, familyID := range memberFamily {
			if summary, ok := todays[memberID]; ok {
				aggregate := todayByFamily[familyID]
				aggregate.RequestCount += summary.RequestCount
				aggregate.TotalTokens += summary.TotalTokens
				aggregate.TotalCost += summary.TotalCost
				aggregate.InputTokens += summary.InputTokens
				aggregate.CacheReadTokens += summary.CacheReadTokens
				aggregate.CacheWriteTokens += summary.CacheWriteTokens
				todayByFamily[familyID] = aggregate
			}
			if summary, ok := totals[memberID]; ok {
				aggregate := totalByFamily[familyID]
				aggregate.RequestCount += summary.RequestCount
				aggregate.TotalTokens += summary.TotalTokens
				aggregate.TotalCost += summary.TotalCost
				totalByFamily[familyID] = aggregate
			}
		}
	}
	for index := range items {
		familyID := items[index].ID
		today := todayByFamily[familyID]
		today.CacheReadRate = cacheReadRate(accountingByFamily[familyID], today.InputTokens, today.CacheReadTokens, today.CacheWriteTokens)
		items[index].TodayUsage = today
		items[index].Usage = totalByFamily[familyID]
		items[index].CurrentConcurrency = concurrencyByFamily[familyID]
		items[index].RPMCurrent = rpmByFamily[familyID]
	}
	return nil
}
