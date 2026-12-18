package directproxymigration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// legacyDirectProxyColumn 是 revision 50 迁移的账户直连代理绑定列名。
// 该列在 revision 51 删除；本包（directproxymigration/**）静态扫描豁免，
// 其余位置一律通过导出元数据/目标引用。
const legacyDirectProxyColumn = "proxy_profile_id"

// Report 是 revision 50 Preflight/Apply 的结构化报告。
// 阻断项：DualKeyFamilies / InvalidProfileKeyFamilies /
// DanglingProfileFamilies / DanglingProfileAccounts /
// AuthorizationInstanceDirectAccounts / ResidualLeaseAccounts。
// 仅报告不阻断项：DanglingPoolFamilies / PoolNameConflicts /
// CrossSystemAccounts / JSONOnlyReferencedProfiles / SharedMemberMismatches。
type Report struct {
	DirectAccounts              int
	SoftDeletedDirectAccounts   int
	FamiliesWithDirectKey       int
	SoftDeletedFamiliesWithKey  int
	FamiliesWithEmptyDirectKey  int
	ReferencedProfileIDs        []string
	JSONOnlyReferencedProfiles  []string
	PreferredNamedPoolCount     int
	DualKeyFamilies             []string
	InvalidProfileKeyFamilies   []string
	DanglingProfileFamilies     []string
	DanglingProfileAccounts     []string
	AuthorizationInstanceDirect []string
	ResidualLeaseAccounts       []string
	DanglingPoolFamilies        []string
	PoolNameConflicts           []string
	CrossSystemAccounts         []string
	SharedMemberMismatches      []string

	PoolsCreated                 int
	MembersCreated               int
	AccountsMigrated             int
	SoftDeletedAccountsMigrated  int
	LeasesUpserted               int
	FamiliesRewritten            int
	SoftDeletedFamiliesRewritten int
}

// HasBlockers 报告 Preflight 是否存在必须人工处理的阻断项。
func (r Report) HasBlockers() bool {
	return len(r.DualKeyFamilies) > 0 ||
		len(r.InvalidProfileKeyFamilies) > 0 ||
		len(r.DanglingProfileFamilies) > 0 ||
		len(r.DanglingProfileAccounts) > 0 ||
		len(r.AuthorizationInstanceDirect) > 0 ||
		len(r.ResidualLeaseAccounts) > 0
}

// BlockerSummary 汇总阻断项（用于 Preflight 错误与日志）。
func (r Report) BlockerSummary() string {
	parts := []string{}
	if len(r.DualKeyFamilies) > 0 {
		parts = append(parts, fmt.Sprintf("家庭 shared_config 双键（proxyProfileId+proxyPoolId 均非空）：%s", strings.Join(r.DualKeyFamilies, ", ")))
	}
	if len(r.InvalidProfileKeyFamilies) > 0 {
		parts = append(parts, fmt.Sprintf("家庭 shared_config 旧键类型非法：%s", strings.Join(r.InvalidProfileKeyFamilies, ", ")))
	}
	if len(r.DanglingProfileFamilies) > 0 {
		parts = append(parts, fmt.Sprintf("家庭 shared_config 引用不存在代理：%s", strings.Join(r.DanglingProfileFamilies, ", ")))
	}
	if len(r.DanglingProfileAccounts) > 0 {
		parts = append(parts, fmt.Sprintf("账户直连引用不存在代理：%s", strings.Join(r.DanglingProfileAccounts, ", ")))
	}
	if len(r.AuthorizationInstanceDirect) > 0 {
		parts = append(parts, fmt.Sprintf("授权实例自身直连代理：%s", strings.Join(r.AuthorizationInstanceDirect, ", ")))
	}
	if len(r.ResidualLeaseAccounts) > 0 {
		parts = append(parts, fmt.Sprintf("残留租约（账户无池绑定）：%s", strings.Join(r.ResidualLeaseAccounts, ", ")))
	}
	return strings.Join(parts, "；")
}

// FormatReport 生成供操作者人工复核的单行报告摘要（阻断项 + 报告项）。
func (r Report) FormatReport() string {
	var b strings.Builder
	fmt.Fprintf(&b, "revision 50 迁移报告：直连账户 %d（软删 %d）；含旧键家庭 %d（软删 %d，空值键 %d）；引用代理 %d（仅 JSON 引用 %d）；池名冲突 %d；跨系统引用 %d；shared/成员不一致 %d；dangling 池引用 %d",
		r.DirectAccounts, r.SoftDeletedDirectAccounts,
		r.FamiliesWithDirectKey, r.SoftDeletedFamiliesWithKey, r.FamiliesWithEmptyDirectKey,
		len(r.ReferencedProfileIDs), len(r.JSONOnlyReferencedProfiles),
		len(r.PoolNameConflicts), len(r.CrossSystemAccounts), len(r.SharedMemberMismatches), len(r.DanglingPoolFamilies))
	if r.HasBlockers() {
		b.WriteString("；阻断项：" + r.BlockerSummary())
	} else {
		b.WriteString("；无阻断项")
	}
	if len(r.PoolNameConflicts) > 0 {
		b.WriteString("；池名冲突清单：" + strings.Join(r.PoolNameConflicts, ", "))
	}
	if len(r.CrossSystemAccounts) > 0 {
		b.WriteString("；跨系统引用清单：" + strings.Join(r.CrossSystemAccounts, ", "))
	}
	if len(r.DanglingPoolFamilies) > 0 {
		b.WriteString("；dangling 池引用清单：" + strings.Join(r.DanglingPoolFamilies, ", "))
	}
	if len(r.SharedMemberMismatches) > 0 {
		b.WriteString("；shared/成员绑定不一致清单：" + strings.Join(r.SharedMemberMismatches, ", "))
	}
	return b.String()
}

// Detail 把 Apply 报告转换为升级账本 detail 字段（JSON 友好）。
func (r Report) Detail() map[string]any {
	return map[string]any{
		"directAccounts":               r.DirectAccounts,
		"softDeletedDirectAccounts":    r.SoftDeletedDirectAccounts,
		"referencedProfiles":           len(r.ReferencedProfileIDs),
		"jsonOnlyProfiles":             len(r.JSONOnlyReferencedProfiles),
		"poolsCreated":                 r.PoolsCreated,
		"membersCreated":               r.MembersCreated,
		"accountsMigrated":             r.AccountsMigrated,
		"softDeletedAccountsMigrated":  r.SoftDeletedAccountsMigrated,
		"leasesUpserted":               r.LeasesUpserted,
		"familiesRewritten":            r.FamiliesRewritten,
		"softDeletedFamiliesRewritten": r.SoftDeletedFamiliesRewritten,
		"poolNameConflicts":            len(r.PoolNameConflicts),
		"crossSystemAccounts":          len(r.CrossSystemAccounts),
		"sharedMemberMismatches":       len(r.SharedMemberMismatches),
	}
}

type profileRow struct {
	ID              string
	SystemAccountID string
	Name            string
}

type accountRow struct {
	ID                 string
	SystemAccountID    string
	ProfileID          sql.NullString
	ProxyPoolID        sql.NullString
	FamilyID           sql.NullString
	DeletedAt          sql.NullString
	AuthorizationSrcID sql.NullString
}

type familyRow struct {
	ID              string
	SystemAccountID string
	SharedConfig    string
	DeletedAt       sql.NullString
	Info            familySharedInfo
}

// loadDirectAccounts 读取全部直连代理绑定账户（含软删）。
func loadDirectAccounts(ctx context.Context, q queryer, lock bool) ([]accountRow, error) {
	tablePresent, err := relationPresent(ctx, q, accountsTbl)
	if err != nil || !tablePresent {
		return nil, err
	}
	columnPresent, err := tableColumnPresent(ctx, q, schemaName, accountsTbl, legacyDirectProxyColumn)
	if err != nil || !columnPresent {
		return nil, err
	}
	query := `SELECT id, system_account_id, proxy_profile_id, proxy_pool_id, family_id, deleted_at,
		authorization_instance_source_account_id
		FROM juhe_business.accounts
		WHERE proxy_profile_id IS NOT NULL
		ORDER BY id`
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("读取直连代理账户失败: %w", err)
	}
	defer rows.Close()
	out := []accountRow{}
	for rows.Next() {
		var row accountRow
		if err := rows.Scan(&row.ID, &row.SystemAccountID, &row.ProfileID, &row.ProxyPoolID,
			&row.FamilyID, &row.DeletedAt, &row.AuthorizationSrcID); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// loadFamiliesWithLegacyKey 读取含旧直连代理键（含空值键）的 account_families
// 行（含软删）。SQL 使用 shared_config::jsonb 并先做 jsonb_typeof='object'
// 守卫；表不存在视为空集。
func loadFamiliesWithLegacyKey(ctx context.Context, q queryer, lock bool) ([]familyRow, error) {
	present, err := relationPresent(ctx, q, "account_families")
	if err != nil || !present {
		return nil, err
	}
	query := `SELECT id, system_account_id, shared_config, deleted_at
		FROM juhe_business.account_families
		WHERE jsonb_typeof(shared_config::jsonb) = 'object'
		  AND jsonb_exists(shared_config::jsonb, $1)
		ORDER BY id`
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := q.QueryContext(ctx, query, familySharedProxyProfileKey)
	if err != nil {
		return nil, fmt.Errorf("读取含旧代理键的家庭 shared_config 失败: %w", err)
	}
	defer rows.Close()
	out := []familyRow{}
	for rows.Next() {
		var row familyRow
		if err := rows.Scan(&row.ID, &row.SystemAccountID, &row.SharedConfig, &row.DeletedAt); err != nil {
			return nil, err
		}
		info, inspectErr := inspectFamilySharedConfig(row.SharedConfig)
		if inspectErr != nil {
			return nil, fmt.Errorf("家庭 %s shared_config 解析失败: %w", row.ID, inspectErr)
		}
		row.Info = info
		out = append(out, row)
	}
	return out, rows.Err()
}

// loadAllPools 读取全部代理池（可加锁；按 id 升序，满足锁序第一层）。
func loadAllPools(ctx context.Context, q queryer, lock bool) (map[string]profileRow, map[string]string, error) {
	// 返回值：id -> {name}, name -> name 集合。保持简单签名拆成两个 map。
	poolsByName := map[string]string{}
	pools := map[string]profileRow{}
	present, err := relationPresent(ctx, q, "proxy_pools")
	if err != nil || !present {
		return pools, poolsByName, err
	}
	query := `SELECT id, name FROM juhe_business.proxy_pools ORDER BY id`
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, nil, fmt.Errorf("读取代理池失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, nil, err
		}
		pools[id] = profileRow{ID: id, Name: name}
		poolsByName[name] = name
	}
	return pools, poolsByName, rows.Err()
}

// loadProfiles 按 id 集合读取代理档案（可加锁；锁序第二层，按 id 升序）。
func loadProfiles(ctx context.Context, q queryer, ids []string, lock bool) (map[string]profileRow, error) {
	out := map[string]profileRow{}
	if len(ids) == 0 {
		return out, nil
	}
	present, err := relationPresent(ctx, q, "proxy_profiles")
	if err != nil || !present {
		return out, err
	}
	query := `SELECT id, system_account_id, name
		FROM juhe_business.proxy_profiles
		WHERE id = ANY($1::text[])
		ORDER BY id`
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := q.QueryContext(ctx, query, append([]string(nil), ids...))
	if err != nil {
		return nil, fmt.Errorf("读取代理档案失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row profileRow
		if err := rows.Scan(&row.ID, &row.SystemAccountID, &row.Name); err != nil {
			return nil, err
		}
		out[row.ID] = row
	}
	return out, rows.Err()
}

// loadMemberAccountIDs 读取指定家庭下的全部成员账户 ID（含软删）。
func loadMemberAccountIDs(ctx context.Context, q queryer, familyIDs []string) ([]string, error) {
	if len(familyIDs) == 0 {
		return nil, nil
	}
	present, err := relationPresent(ctx, q, accountsTbl)
	if err != nil || !present {
		return nil, err
	}
	familyColumn, err := tableColumnPresent(ctx, q, schemaName, accountsTbl, "family_id")
	if err != nil || !familyColumn {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id FROM juhe_business.accounts
		WHERE family_id = ANY($1::text[])
		ORDER BY id`, append([]string(nil), familyIDs...))
	if err != nil {
		return nil, fmt.Errorf("读取家庭成员账户失败: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// loadMigrationAccounts 在账户锁层读取直连账户与家庭成员账户（可加锁，
// 单一查询按 id 升序加锁）。列缺失时按空/仅有池列处理，兼容半收敛库。
func loadMigrationAccounts(ctx context.Context, q queryer, memberIDs []string, lock bool) ([]accountRow, error) {
	tablePresent, err := relationPresent(ctx, q, accountsTbl)
	if err != nil || !tablePresent {
		return nil, err
	}
	columnPresent, err := tableColumnPresent(ctx, q, schemaName, accountsTbl, legacyDirectProxyColumn)
	if err != nil {
		return nil, err
	}
	var query string
	if columnPresent {
		query = `SELECT id, system_account_id, proxy_profile_id, proxy_pool_id, family_id, deleted_at,
			authorization_instance_source_account_id
			FROM juhe_business.accounts
			WHERE proxy_profile_id IS NOT NULL OR id = ANY($1::text[])
			ORDER BY id`
	} else {
		query = `SELECT id, system_account_id, NULL::text AS proxy_profile_id, proxy_pool_id, family_id, deleted_at,
			authorization_instance_source_account_id
			FROM juhe_business.accounts
			WHERE id = ANY($1::text[])
			ORDER BY id`
	}
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := q.QueryContext(ctx, query, append([]string(nil), memberIDs...))
	if err != nil {
		return nil, fmt.Errorf("读取迁移账户行失败: %w", err)
	}
	defer rows.Close()
	out := []accountRow{}
	for rows.Next() {
		var row accountRow
		if err := rows.Scan(&row.ID, &row.SystemAccountID, &row.ProfileID, &row.ProxyPoolID,
			&row.FamilyID, &row.DeletedAt, &row.AuthorizationSrcID); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// loadResidualLeaseAccounts 探测已有租约但账户行 proxy_pool_id IS NULL 的
// 历史残留（阻断项）。表/列缺失视为空。
func loadResidualLeaseAccounts(ctx context.Context, q queryer) ([]string, error) {
	accountsPresent, err := relationPresent(ctx, q, accountsTbl)
	if err != nil || !accountsPresent {
		return nil, err
	}
	poolColumn, err := tableColumnPresent(ctx, q, schemaName, accountsTbl, "proxy_pool_id")
	if err != nil || !poolColumn {
		return nil, err
	}
	leasesPresent, err := relationPresent(ctx, q, "account_proxy_leases")
	if err != nil || !leasesPresent {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT l.account_id
		FROM juhe_business.account_proxy_leases l
		INNER JOIN juhe_business.accounts a ON a.id = l.account_id
		WHERE a.proxy_pool_id IS NULL
		ORDER BY l.account_id`)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("探测残留租约失败: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// lockLeases 锁定全部租约行（锁序最后一层 member/lease）。
func lockLeaseRows(ctx context.Context, tx *sql.Tx) ([]string, error) {
	present, err := relationPresent(ctx, tx, "account_proxy_leases")
	if err != nil || !present {
		return nil, err
	}
	return lockIDs(ctx, tx, `SELECT account_id FROM juhe_business.account_proxy_leases ORDER BY account_id FOR UPDATE`)
}

// lockMemberRows 锁定引用到的代理成员行（锁序 member/lease 层）。
func lockMemberRows(ctx context.Context, tx *sql.Tx, profileIDs []string) error {
	if len(profileIDs) == 0 {
		return nil
	}
	present, err := relationPresent(ctx, tx, "proxy_pool_members")
	if err != nil || !present {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT pool_id, proxy_profile_id
		FROM juhe_business.proxy_pool_members
		WHERE proxy_profile_id = ANY($1::text[])
		ORDER BY pool_id, proxy_profile_id
		FOR UPDATE`, append([]string(nil), profileIDs...))
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return nil
		}
		return fmt.Errorf("锁定代理池成员失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var poolID, profileID string
		if err := rows.Scan(&poolID, &profileID); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Analyze 只读分析 revision 50 迁移面，输出阻断项与报告项。
func Rev50Analyze(ctx context.Context, q queryer) (Report, error) {
	report := Report{}
	accountsPresent, err := relationPresent(ctx, q, accountsTbl)
	if err != nil {
		return report, err
	}
	columnPresent := false
	if accountsPresent {
		columnPresent, err = tableColumnPresent(ctx, q, schemaName, accountsTbl, legacyDirectProxyColumn)
		if err != nil {
			return report, err
		}
	}
	direct := []accountRow{}
	if columnPresent {
		direct, err = loadDirectAccounts(ctx, q, false)
		if err != nil {
			return report, err
		}
	}
	families, err := loadFamiliesWithLegacyKey(ctx, q, false)
	if err != nil {
		return report, err
	}
	referenced := map[string]bool{}
	directProfileIDs := map[string]bool{}
	for _, row := range direct {
		report.DirectAccounts++
		if deletedAtPresent(row.DeletedAt) {
			report.SoftDeletedDirectAccounts++
		}
		profileID := row.ProfileID.String
		directProfileIDs[profileID] = true
		referenced[profileID] = true
	}
	for _, row := range families {
		report.FamiliesWithDirectKey++
		if deletedAtPresent(row.DeletedAt) {
			report.SoftDeletedFamiliesWithKey++
		}
		info := row.Info
		if info.ProfileInvalid {
			report.InvalidProfileKeyFamilies = append(report.InvalidProfileKeyFamilies, row.ID)
		}
		if info.ProfileEmpty {
			report.FamiliesWithEmptyDirectKey++
		}
		if info.ProfileID != "" {
			referenced[info.ProfileID] = true
		}
		if info.ProfileID != "" && info.PoolID != "" {
			report.DualKeyFamilies = append(report.DualKeyFamilies, row.ID)
		}
	}
	profileIDs := make([]string, 0, len(referenced))
	for id := range referenced {
		profileIDs = append(profileIDs, id)
	}
	sort.Strings(profileIDs)
	report.ReferencedProfileIDs = profileIDs
	profiles, err := loadProfiles(ctx, q, profileIDs, false)
	if err != nil {
		return report, err
	}
	// 账户直连引用校验（含软删）。
	for _, row := range direct {
		profileID := row.ProfileID.String
		profile, exists := profiles[profileID]
		if !exists {
			report.DanglingProfileAccounts = append(report.DanglingProfileAccounts, row.ID)
		} else if profile.SystemAccountID != row.SystemAccountID {
			report.CrossSystemAccounts = append(report.CrossSystemAccounts,
				fmt.Sprintf("%s（账户系统 %s ≠ 代理系统 %s，代理 %s）", row.ID, row.SystemAccountID, profile.SystemAccountID, profileID))
		}
		if trimmedNullString(row.AuthorizationSrcID) != "" {
			report.AuthorizationInstanceDirect = append(report.AuthorizationInstanceDirect, row.ID)
		}
	}
	// 池存在性与池名冲突模拟。
	pools, poolNames, err := loadAllPools(ctx, q, false)
	if err != nil {
		return report, err
	}
	for _, row := range families {
		info := row.Info
		if info.ProfileID != "" {
			if _, exists := profiles[info.ProfileID]; !exists {
				report.DanglingProfileFamilies = append(report.DanglingProfileFamilies,
					fmt.Sprintf("%s→%s", row.ID, info.ProfileID))
			}
		}
		if info.PoolInvalid {
			report.DanglingPoolFamilies = append(report.DanglingPoolFamilies,
				fmt.Sprintf("%s→<非字符串>", row.ID))
		} else if info.PoolID != "" {
			if _, exists := pools[info.PoolID]; !exists {
				report.DanglingPoolFamilies = append(report.DanglingPoolFamilies,
					fmt.Sprintf("%s→%s", row.ID, info.PoolID))
			}
		}
	}
	// 仅 JSON 引用的代理（不出现于账户直连列）报告项。
	jsonOnly := []string{}
	for id := range referenced {
		if !directProfileIDs[id] {
			if _, exists := profiles[id]; exists {
				jsonOnly = append(jsonOnly, id)
			}
		}
	}
	sort.Strings(jsonOnly)
	report.JSONOnlyReferencedProfiles = jsonOnly
	// 池名冲突模拟（按代理 ID 稳定序；与 Apply 同候选规则）。
	usedNames := map[string]bool{}
	for name := range poolNames {
		usedNames[name] = true
	}
	for _, id := range profileIDs {
		profile, exists := profiles[id]
		if !exists {
			continue
		}
		candidate, attempt, chooseErr := choosePoolName(profile.Name, usedNames, MaxPoolNameRunes, MaxPoolNameAttempts)
		if chooseErr != nil {
			report.PoolNameConflicts = append(report.PoolNameConflicts, fmt.Sprintf("%s（%s）→ 候选池名耗尽", id, profile.Name))
			continue
		}
		if attempt > 1 {
			report.PoolNameConflicts = append(report.PoolNameConflicts,
				fmt.Sprintf("%s（%s）→ %s（第 %d 次候选）", id, profile.Name, candidate, attempt))
		} else {
			report.PreferredNamedPoolCount++
		}
		usedNames[candidate] = true
	}
	residual, err := loadResidualLeaseAccounts(ctx, q)
	if err != nil {
		return report, err
	}
	report.ResidualLeaseAccounts = residual
	return report, nil
}

// Preflight 只读复算 revision 50 迁移前置条件：阻断项返回错误（fail-closed，
// 不修改任何数据/账本），报告项随报告返回供人工复核。
func Rev50Preflight(ctx context.Context, db *sql.DB) (Report, error) {
	report, err := Rev50Analyze(ctx, db)
	if err != nil {
		return report, err
	}
	if report.HasBlockers() {
		return report, fmt.Errorf("revision 50 Preflight 阻断（需人工处理后再迁移）：%s", report.BlockerSummary())
	}
	return report, nil
}

// Satisfied 双态达成判据：accounts 表不存在 → 未满足；表存在且直连列不存在
// → 满足；列存在 → 直连引用（含软删）计数=0 且含软删家庭 JSON 不存在旧键
// （含空值键）。
func Rev50Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	tablePresent, err := relationPresent(ctx, db, accountsTbl)
	if err != nil {
		return false, err
	}
	if !tablePresent {
		return false, nil
	}
	columnPresent, err := tableColumnPresent(ctx, db, schemaName, accountsTbl, legacyDirectProxyColumn)
	if err != nil {
		return false, err
	}
	if !columnPresent {
		return true, nil
	}
	var directCount int64
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.accounts WHERE proxy_profile_id IS NOT NULL`).Scan(&directCount); err != nil {
		return false, fmt.Errorf("统计直连代理账户失败: %w", err)
	}
	if directCount > 0 {
		return false, nil
	}
	familyKeyCount, err := countFamiliesWithLegacyKey(ctx, db)
	if err != nil {
		return false, err
	}
	return familyKeyCount == 0, nil
}

// countFamiliesWithLegacyKey 统计含旧键（含空值键）的家庭行数（含软删；
// jsonb_typeof='object' 守卫）。
func countFamiliesWithLegacyKey(ctx context.Context, q queryer) (int64, error) {
	present, err := relationPresent(ctx, q, "account_families")
	if err != nil || !present {
		return 0, err
	}
	var count int64
	if err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM juhe_business.account_families
		 WHERE jsonb_typeof(shared_config::jsonb) = 'object'
		   AND jsonb_exists(shared_config::jsonb, $1)`, familySharedProxyProfileKey).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计含旧代理键的家庭失败: %w", err)
	}
	return count, nil
}

// Verify 校验终态不变式（不依赖迁移映射载体）：accounts 表存在；若直连列
// 仍存在则含软删引用计数=0；含软删家庭 JSON 不存在旧键（含空值键）。
func Rev50Verify(ctx context.Context, db *sql.DB) error {
	problems := []string{}
	tablePresent, err := relationPresent(ctx, db, accountsTbl)
	if err != nil {
		return err
	}
	if !tablePresent {
		return errors.New("revision 50 终态核验失败：accounts 表不存在")
	}
	columnPresent, err := tableColumnPresent(ctx, db, schemaName, accountsTbl, legacyDirectProxyColumn)
	if err != nil {
		return err
	}
	if columnPresent {
		var directCount int64
		if err := db.QueryRowContext(ctx,
			`SELECT count(*) FROM juhe_business.accounts WHERE proxy_profile_id IS NOT NULL`).Scan(&directCount); err != nil {
			return fmt.Errorf("统计直连代理账户失败: %w", err)
		}
		if directCount > 0 {
			problems = append(problems, fmt.Sprintf("仍有 %d 个账户（含软删）直连代理绑定未迁移", directCount))
		}
	}
	familyKeyCount, err := countFamiliesWithLegacyKey(ctx, db)
	if err != nil {
		return err
	}
	if familyKeyCount > 0 {
		problems = append(problems, fmt.Sprintf("仍有 %d 个家庭 shared_config 含旧直连代理键（含空值键）", familyKeyCount))
	}
	if len(problems) > 0 {
		return fmt.Errorf("revision 50 终态核验未通过：%s", strings.Join(problems, "；"))
	}
	return nil
}

// Apply 在单事务内完成 revision 50 全部数据迁移：按 D1 分层锁序
// pool(id asc) → profile → account → family → member/lease，创建单成员池、
// 调整账户池绑定、upsert 粘性租约、改写家庭 shared_config；任何失败整体
// 回滚。列已不存在时仅处理家庭旧键（幂等重跑安全）。
func Rev50Apply(ctx context.Context, db *sql.DB) (Report, error) {
	report := Report{}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO juhe_business, public`); err != nil {
		return report, fmt.Errorf("设置 search_path 失败: %w", err)
	}

	accountsPresent, err := relationPresent(ctx, tx, accountsTbl)
	if err != nil {
		return report, err
	}
	if !accountsPresent {
		return report, errors.New("revision 50 Apply 需要 accounts 表（bootstrap/ensure 后再执行）")
	}
	columnPresent, err := tableColumnPresent(ctx, tx, schemaName, accountsTbl, legacyDirectProxyColumn)
	if err != nil {
		return report, err
	}

	// 早期只读收集：候选直连账户、含旧键家庭、候选 profile 集合与家庭成员。
	earlyDirect := []accountRow{}
	if columnPresent {
		earlyDirect, err = loadDirectAccounts(ctx, tx, false)
		if err != nil {
			return report, err
		}
	}
	earlyFamilies, err := loadFamiliesWithLegacyKey(ctx, tx, false)
	if err != nil {
		return report, err
	}
	familyIDs := make([]string, 0, len(earlyFamilies))
	referenced := map[string]bool{}
	for _, row := range earlyDirect {
		referenced[row.ProfileID.String] = true
	}
	for _, row := range earlyFamilies {
		familyIDs = append(familyIDs, row.ID)
		if row.Info.ProfileInvalid {
			return report, fmt.Errorf("revision 50 Apply 阻断：家庭 %s shared_config 旧键类型非法", row.ID)
		}
		if row.Info.ProfileID != "" {
			referenced[row.Info.ProfileID] = true
		}
	}
	earlyMemberIDs, err := loadMemberAccountIDs(ctx, tx, familyIDs)
	if err != nil {
		return report, err
	}
	profileIDs := make([]string, 0, len(referenced))
	for id := range referenced {
		profileIDs = append(profileIDs, id)
	}
	sort.Strings(profileIDs)

	// 锁序第一层：pool（id 升序）。
	pools, poolNames, err := loadAllPools(ctx, tx, true)
	if err != nil {
		return report, err
	}
	// 锁序第二层：profile（按 id 升序）。
	profiles, err := loadProfiles(ctx, tx, profileIDs, true)
	if err != nil {
		return report, err
	}
	// 锁序第三层：account（直连账户 ∪ 家庭成员账户，单查询 id 升序）。
	accounts, err := loadMigrationAccounts(ctx, tx, earlyMemberIDs, true)
	if err != nil {
		return report, err
	}
	// 锁序 account 之后：family。
	families, err := loadFamiliesWithLegacyKey(ctx, tx, true)
	if err != nil {
		return report, err
	}
	// 锁序 member/lease 层。
	if err := lockMemberRows(ctx, tx, profileIDs); err != nil {
		return report, err
	}
	if _, err := lockLeaseRows(ctx, tx); err != nil {
		return report, err
	}

	// 校验最终引用集合没有出现未提前加锁的新 profile（并发写检测）。
	finalReferenced := map[string]bool{}
	for _, row := range accounts {
		if row.ProfileID.Valid {
			finalReferenced[row.ProfileID.String] = true
		}
	}
	for _, row := range families {
		if row.Info.ProfileInvalid {
			return report, fmt.Errorf("revision 50 Apply 阻断：家庭 %s shared_config 旧键类型非法", row.ID)
		}
		if row.Info.ProfileID != "" {
			finalReferenced[row.Info.ProfileID] = true
		}
	}
	for id := range finalReferenced {
		if _, exists := profiles[id]; !exists {
			return report, fmt.Errorf("revision 50 Apply 阻断：引用代理 %s 不存在或未被锁定（禁止静默继续）", id)
		}
	}

	// 阻断项 fail-closed 复算（Apply 不依赖 Preflight 外部调用）。
	blockers := []string{}
	for _, row := range families {
		if row.Info.ProfileID != "" && row.Info.PoolID != "" {
			blockers = append(blockers, fmt.Sprintf("家庭 %s shared_config 双键（proxyProfileId+proxyPoolId 均非空）", row.ID))
		}
	}
	directRows := []accountRow{}
	for _, row := range accounts {
		if !row.ProfileID.Valid {
			continue
		}
		directRows = append(directRows, row)
		if trimmedNullString(row.AuthorizationSrcID) != "" {
			blockers = append(blockers, fmt.Sprintf("授权实例账户 %s 自身仍直连代理", row.ID))
		}
	}
	residual, err := loadResidualLeaseAccounts(ctx, tx)
	if err != nil {
		return report, err
	}
	for _, id := range residual {
		blockers = append(blockers, fmt.Sprintf("账户 %s 存在租约但 proxy_pool_id 为空（残留租约）", id))
	}
	if len(blockers) > 0 {
		return report, fmt.Errorf("revision 50 Apply 阻断（事务回滚）：%s", strings.Join(blockers, "；"))
	}

	// 以加锁后的最终引用集生成池（不迁移加锁前已失效的候选）。
	finalProfileIDs := make([]string, 0, len(finalReferenced))
	for id := range finalReferenced {
		finalProfileIDs = append(finalProfileIDs, id)
	}
	sort.Strings(finalProfileIDs)
	profileIDs = finalProfileIDs

	// 池名分配 + 创建单成员池与成员行（按 profile id 升序稳定）。
	if len(profileIDs) > 0 {
		poolTablePresent, err := relationPresent(ctx, tx, "proxy_pools")
		if err != nil {
			return report, err
		}
		if !poolTablePresent {
			return report, errors.New("revision 50 Apply 需要 proxy_pools 表")
		}
		profileTablePresent, err := relationPresent(ctx, tx, "proxy_profiles")
		if err != nil {
			return report, err
		}
		if !profileTablePresent {
			return report, errors.New("revision 50 Apply 需要 proxy_profiles 表")
		}
	}
	usedNames := map[string]bool{}
	for name := range poolNames {
		usedNames[name] = true
	}
	usedIDs := map[string]bool{}
	for id := range pools {
		usedIDs[id] = true
	}
	profilePool := map[string]string{}
	now := time.Now()
	for _, profileID := range profileIDs {
		profile := profiles[profileID]
		poolName, _, chooseErr := choosePoolName(profile.Name, usedNames, MaxPoolNameRunes, MaxPoolNameAttempts)
		if chooseErr != nil {
			return report, fmt.Errorf("revision 50 为代理 %s（%s）分配池名失败（事务回滚，需人工处理）：%w",
				profileID, profile.Name, chooseErr)
		}
		usedNames[poolName] = true
		poolID := allocatePoolID(now, usedIDs)
		if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.proxy_pools
			(id, system_account_id, name, description, strategy, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, true, now(), now())`,
			poolID, profile.SystemAccountID, poolName, migrationPoolDescription, poolStrategyRoundRobin); err != nil {
			return report, fmt.Errorf("创建迁移单成员池（代理 %s）失败: %w", profileID, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.proxy_pool_members
			(pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, $4, true, now(), now())`,
			poolID, profileID, poolMemberPriority, poolMemberWeight); err != nil {
			return report, fmt.Errorf("创建迁移池成员（代理 %s）失败: %w", profileID, err)
		}
		profilePool[profileID] = poolID
		report.PoolsCreated++
		report.MembersCreated++
	}

	// 更新直连账户并 upsert 粘性租约（含软删行）。
	if columnPresent {
		for _, row := range directRows {
			profileID := row.ProfileID.String
			poolID, exists := profilePool[profileID]
			if !exists {
				return report, fmt.Errorf("revision 50 内部错误：账户 %s 引用代理 %s 未生成池", row.ID, profileID)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.accounts
				SET proxy_pool_id = $1, proxy_profile_id = NULL
				WHERE id = $2`, poolID, row.ID); err != nil {
				return report, fmt.Errorf("迁移账户 %s 池绑定失败: %w", row.ID, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.account_proxy_leases
				(account_id, pool_id, proxy_profile_id, generation, assignment_reason, assigned_at, updated_at)
				VALUES ($1, $2, $3, nextval('juhe_business.account_proxy_lease_generation_seq'), $4, now(), now())
				ON CONFLICT (account_id) DO UPDATE SET
					pool_id = EXCLUDED.pool_id,
					proxy_profile_id = EXCLUDED.proxy_profile_id,
					generation = nextval('juhe_business.account_proxy_lease_generation_seq'),
					assignment_reason = EXCLUDED.assignment_reason,
					assigned_at = now(),
					updated_at = now()`,
				row.ID, poolID, profileID, leaseReasonInitial); err != nil {
				return report, fmt.Errorf("迁移账户 %s 粘性租约失败: %w", row.ID, err)
			}
			report.AccountsMigrated++
			report.LeasesUpserted++
			if deletedAtPresent(row.DeletedAt) {
				report.SoftDeletedAccountsMigrated++
			}
		}
	}

	// 改写家庭 shared_config（含软删；canonical 键序重序列化）。
	for _, row := range families {
		if row.Info.ProfileInvalid {
			return report, fmt.Errorf("家庭 %s shared_config 旧键类型非法", row.ID)
		}
		if row.Info.ProfileID != "" && row.Info.PoolID != "" {
			return report, fmt.Errorf("家庭 %s shared_config 双键（事务回滚）", row.ID)
		}
		mappedPool := ""
		hasMapping := row.Info.ProfileID != ""
		if hasMapping {
			var exists bool
			mappedPool, exists = profilePool[row.Info.ProfileID]
			if !exists {
				return report, fmt.Errorf("家庭 %s 引用的代理 %s 未生成池（事务回滚）", row.ID, row.Info.ProfileID)
			}
		}
		newShared, err := rewriteFamilySharedConfig(row.SharedConfig, mappedPool, hasMapping)
		if err != nil {
			return report, fmt.Errorf("家庭 %s shared_config 改写失败: %w", row.ID, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.account_families
			SET shared_config = $1 WHERE id = $2`, newShared, row.ID); err != nil {
			return report, fmt.Errorf("家庭 %s shared_config 更新失败: %w", row.ID, err)
		}
		report.FamiliesRewritten++
		if deletedAtPresent(row.DeletedAt) {
			report.SoftDeletedFamiliesRewritten++
		}
	}

	// 报告项：shared 与成员账户实际绑定不一致（以各账户行为准，报告不阻断）。
	report.SharedMemberMismatches = computeSharedMemberMismatches(families, accounts, profilePool)
	// 报告项：跨系统账户引用他人 profile（池 system_account_id 取 profile 的）。
	for _, row := range directRows {
		profile, exists := profiles[row.ProfileID.String]
		if exists && profile.SystemAccountID != row.SystemAccountID {
			report.CrossSystemAccounts = append(report.CrossSystemAccounts,
				fmt.Sprintf("%s（账户系统 %s ≠ 代理系统 %s，代理 %s）",
					row.ID, row.SystemAccountID, profile.SystemAccountID, row.ProfileID.String))
		}
	}
	for _, row := range directRows {
		report.DirectAccounts++
		if deletedAtPresent(row.DeletedAt) {
			report.SoftDeletedDirectAccounts++
		}
	}
	report.FamiliesWithDirectKey = len(families)
	for _, row := range families {
		if deletedAtPresent(row.DeletedAt) {
			report.SoftDeletedFamiliesWithKey++
		}
		if row.Info.ProfileEmpty {
			report.FamiliesWithEmptyDirectKey++
		}
	}
	report.ReferencedProfileIDs = profileIDs
	directProfileSet := map[string]bool{}
	for _, row := range directRows {
		directProfileSet[row.ProfileID.String] = true
	}
	jsonOnly := []string{}
	for _, id := range profileIDs {
		if !directProfileSet[id] {
			jsonOnly = append(jsonOnly, id)
		}
	}
	sort.Strings(jsonOnly)
	report.JSONOnlyReferencedProfiles = jsonOnly
	// 报告项：泳道池 dangling 引用（不改写，仅报告）。
	danglingPools := []string{}
	for _, row := range families {
		if row.Info.PoolInvalid {
			danglingPools = append(danglingPools, fmt.Sprintf("%s→<非字符串>", row.ID))
		} else if row.Info.PoolID != "" {
			if _, exists := pools[row.Info.PoolID]; !exists {
				danglingPools = append(danglingPools, fmt.Sprintf("%s→%s", row.ID, row.Info.PoolID))
			}
		}
	}
	report.DanglingPoolFamilies = danglingPools
	report.PreferredNamedPoolCount = len(profileIDs)
	report.PoolNameConflicts = nil
	report.DanglingProfileFamilies = nil

	if err := tx.Commit(); err != nil {
		return Report{}, err
	}
	return report, nil
}

// computeSharedMemberMismatches 比较家庭 shared_config 映射池与家庭各成员账户
// 迁移后实际绑定池；不一致时报告（不改写任何成员账户，以各账户行为准）。
func computeSharedMemberMismatches(families []familyRow, accounts []accountRow, profilePool map[string]string) []string {
	membersByFamily := map[string][]accountRow{}
	for _, row := range accounts {
		if row.FamilyID.Valid && strings.TrimSpace(row.FamilyID.String) != "" {
			membersByFamily[row.FamilyID.String] = append(membersByFamily[row.FamilyID.String], row)
		}
	}
	out := []string{}
	for _, family := range families {
		if family.Info.ProfileID == "" {
			continue
		}
		targetPool := profilePool[family.Info.ProfileID]
		for _, member := range membersByFamily[family.ID] {
			actualPool := ""
			if member.ProfileID.Valid {
				actualPool = profilePool[member.ProfileID.String]
			} else if member.ProxyPoolID.Valid && strings.TrimSpace(member.ProxyPoolID.String) != "" {
				actualPool = strings.TrimSpace(member.ProxyPoolID.String)
			}
			if actualPool != targetPool {
				actualLabel := actualPool
				if actualLabel == "" {
					actualLabel = "<无绑定>"
				}
				out = append(out, fmt.Sprintf("family:%s member:%s sharedPool:%s memberPool:%s",
					family.ID, member.ID, targetPool, actualLabel))
			}
		}
	}
	return out
}
