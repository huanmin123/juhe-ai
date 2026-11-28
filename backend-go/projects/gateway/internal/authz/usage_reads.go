// Authorization usage reads (BUG-0165 slice) ported from
// storage/authorization-usage.repository.ts: the team/user details and
// summary endpoints aggregate the authorization_team_usage_summary_daily /
// authorization_user_usage_summary_daily daily rows in the stats database
// (juhe_stats on PostgreSQL, the dedicated stats SQLite file otherwise) over
// the requested stat_date range, keyed by (system_account_id, stat_date,
// [grantee_]team/resource filters). Any date range within the 31-day clamp
// resolves directly from the daily rows — no pre-materialized range window is
// consulted on this path.
package authz

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// usageStatsMaxRangeDays mirrors ACCOUNT_USAGE_STATS_MAX_RANGE_DAYS
// (usage-stats-helpers.ts:11) and FIXED_RANGE_WINDOW_DAYS (:4 of
// usage-stats-window-helpers.ts) — both 31.
const usageStatsMaxRangeDays = 31

// UsageStatsRange mirrors AccountUsageStatsRange.
type UsageStatsRange struct {
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
	Days      int    `json:"days"`
	MaxDays   int    `json:"maxDays"`
}

// UsageRowSummary mirrors AuthorizationUsageRowSummary
// (authorization-usage.repository.ts authorizationUsageRowSummary).
type UsageRowSummary struct {
	RequestCount float64 `json:"requestCount"`
	TotalTokens  float64 `json:"totalTokens"`
	TotalCost    float64 `json:"totalCost"`
}

// UsageAggregateSummary mirrors AuthorizationUsageAggregateSummary
// (authorizationUsageAggregateSummary :688-698)；成功/失败与首 Token/总耗时
// 均值字段对齐用量分析 4 卡口径。
type UsageAggregateSummary struct {
	RequestCount        float64 `json:"requestCount"`
	SuccessCount        float64 `json:"successCount"`
	ErrorCount          float64 `json:"errorCount"`
	InputTokens         float64 `json:"inputTokens"`
	OutputTokens        float64 `json:"outputTokens"`
	CacheReadTokens     float64 `json:"cacheReadTokens"`
	CacheWriteTokens    float64 `json:"cacheWriteTokens"`
	TotalTokens         float64 `json:"totalTokens"`
	TotalCost           float64 `json:"totalCost"`
	AverageFirstTokenMs float64 `json:"averageFirstTokenMs"`
	AverageDurationMs   float64 `json:"averageDurationMs"`
	LastUsedAt          *string `json:"lastUsedAt,omitempty"`
}

// TeamUsageRow mirrors AuthorizationTeamUsageRow (:1920-1931 domain/types.ts):
// always-present string fields keep the Node `?? ”` shape, optional owner and
// timestamp fields stay absent.
type TeamUsageRow struct {
	ID                            string          `json:"id"`
	TeamID                        string          `json:"teamId"`
	TeamName                      string          `json:"teamName"`
	ResourceType                  string          `json:"resourceType"`
	ResourceID                    string          `json:"resourceId"`
	ResourceName                  string          `json:"resourceName"`
	AccountOwnerSystemAccountID   string          `json:"accountOwnerSystemAccountId,omitempty"`
	AccountOwnerSystemAccountName string          `json:"accountOwnerSystemAccountName,omitempty"`
	Usage                         UsageRowSummary `json:"usage"`
	LastUsedAt                    string          `json:"lastUsedAt,omitempty"`
}

// TeamUsageRowsResult mirrors AuthorizationTeamUsageRowsResult.
type TeamUsageRowsResult struct {
	Range    UsageStatsRange `json:"range"`
	Rows     []TeamUsageRow  `json:"rows"`
	Total    int             `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"pageSize"`
	HasMore  bool            `json:"hasMore"`
}

// TeamUsageSummaryResult mirrors AuthorizationTeamUsageSummary.
type TeamUsageSummaryResult struct {
	Range   UsageStatsRange       `json:"range"`
	Summary UsageAggregateSummary `json:"summary"`
}

// UserUsageRow mirrors AuthorizationUserUsageRow (:1947-1958): no resourceId /
// teamId fields; teamNames is always an array (possibly empty).
type UserUsageRow struct {
	ID                            string          `json:"id"`
	UserName                      string          `json:"userName"`
	Username                      string          `json:"username,omitempty"`
	TeamNames                     []string        `json:"teamNames"`
	AuthorizationSource           string          `json:"authorizationSource,omitempty"`
	ResourceType                  string          `json:"resourceType"`
	ResourceName                  string          `json:"resourceName"`
	AccountOwnerSystemAccountName string          `json:"accountOwnerSystemAccountName,omitempty"`
	Usage                         UsageRowSummary `json:"usage"`
	LastUsedAt                    string          `json:"lastUsedAt,omitempty"`
}

// UserUsageRowsResult mirrors AuthorizationUserUsageRowsResult.
type UserUsageRowsResult struct {
	Range    UsageStatsRange `json:"range"`
	Rows     []UserUsageRow  `json:"rows"`
	Total    int             `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"pageSize"`
	HasMore  bool            `json:"hasMore"`
}

// UserUsageSummaryResult mirrors AuthorizationUserUsageSummary.
type UserUsageSummaryResult struct {
	Range   UsageStatsRange       `json:"range"`
	Summary UsageAggregateSummary `json:"summary"`
}

// UsageFilters mirrors AuthorizationUsageFilters; resourceID is only applied
// when resourceType is set (Node `filters.resourceId && filters.resourceType`).
type UsageFilters struct {
	ResourceType string
	ResourceID   string
	TeamID       string
	GranteeID    string
}

// usageWindowRow is the shared numeric projection of both window tables.
type usageWindowRow struct {
	AggregateKey       string
	TeamFilterID       string
	GranteeFilterID    string
	ResourceFilterType string
	ResourceFilterID   string
	RequestCount       float64
	InputTokens        float64
	OutputTokens       float64
	CacheReadTokens    float64
	CacheReadCostUsd   float64
	CacheWriteTokens   float64
	CacheWrite1hTokens float64
	CacheWriteCostUsd  float64
	ThinkingTokens     float64
	InputImageTokens   float64
	OutputImageTokens  float64
	TotalCostUsd       float64
	// 成功/失败与首 Token/总耗时聚合（用量分析 4 卡口径），由日表
	// success_count/error_count/first_token_ms_*/duration_ms_* 列 SUM 而来。
	SuccessCount      float64
	ErrorCount        float64
	FirstTokenMsSum   float64
	FirstTokenMsCount float64
	DurationMsSum     float64
	DurationMsCount   float64
	LastUsedAt        sql.NullString
}

// statsQueryDB resolves the stats database handle: PostgreSQL shares the
// business pool (juhe_stats qualification), SQLite uses the injected stats
// file handle and falls back to the business handle in the single-file test
// fixtures.
func (s *Store) statsQueryDB() *sql.DB {
	if s.stats != nil {
		return s.stats
	}
	return s.db
}

// usageScopeKey mirrors authorizationReportFilterKey
// (authorization-usage.repository.ts:465-478): an administrator without a
// filter reads the 'global' aggregate rows, everyone else is pinned to the
// manageable owner; a non-admin without an identity yields no key (empty
// result, never another owner's data).
func usageScopeKey(access accessInfo) (string, bool) {
	if access.IsAdmin {
		if access.FilterID != "" {
			return access.FilterID, true
		}
		return "global", true
	}
	if access.ViewerID != "" {
		return access.ViewerID, true
	}
	return "", false
}

// usageResourceFilter mirrors authorizationReportFilterKey's resourceFilterId
// rule: the resource id only applies when the type is present.
func (f UsageFilters) resourceFilterID() string {
	if f.ResourceID != "" && f.ResourceType != "" {
		return f.ResourceID
	}
	return ""
}

// usageDetailResourcePredicate mirrors authorizationDetailResourcePredicate
// (:480-497).
func usageDetailResourcePredicate(filterType, filterID string) (string, []string) {
	switch {
	case filterType == "" || filterType == "all":
		return "report.resource_filter_type IN ('account', 'group') AND report.resource_filter_id <> ''", nil
	case filterID == "":
		return "report.resource_filter_type = ? AND report.resource_filter_id <> ''", []string{filterType}
	default:
		return "report.resource_filter_type = ? AND report.resource_filter_id = ?", []string{filterType, filterID}
	}
}

// usageDailyAggregateColumns is the range-aggregate select list over the
// authorization daily summary tables: request/token/cost families SUM and
// last_used_at MAX, projected in the exact column order of the former window
// row (usageWindowRowColumns) so the scan shape stays identical.
const usageDailyAggregateColumns = `COALESCE(SUM(report.request_count), 0), COALESCE(SUM(report.input_tokens), 0),
	COALESCE(SUM(report.output_tokens), 0), COALESCE(SUM(report.cache_read_tokens), 0), COALESCE(SUM(report.cache_read_cost_usd), 0),
	COALESCE(SUM(report.cache_write_tokens), 0), COALESCE(SUM(report.cache_write_1h_tokens), 0), COALESCE(SUM(report.cache_write_cost_usd), 0),
	COALESCE(SUM(report.thinking_tokens), 0), COALESCE(SUM(report.input_image_tokens), 0), COALESCE(SUM(report.output_image_tokens), 0),
	COALESCE(SUM(report.total_cost_usd), 0),
	COALESCE(SUM(report.success_count), 0), COALESCE(SUM(report.error_count), 0),
	COALESCE(SUM(report.first_token_ms_sum), 0), COALESCE(SUM(report.first_token_ms_count), 0),
	COALESCE(SUM(report.duration_ms_sum), 0), COALESCE(SUM(report.duration_ms_count), 0),
	MAX(report.last_used_at)`

// usageDailyNonEmptyHaving mirrors the window writer's HAVING (all-zero groups
// never surface): retention deductions can zero out daily rows, and the former
// window path never listed such groups.
const usageDailyNonEmptyHaving = `HAVING COALESCE(SUM(report.request_count), 0) > 0
		OR COALESCE(SUM(report.input_tokens), 0) > 0
		OR COALESCE(SUM(report.output_tokens), 0) > 0
		OR COALESCE(SUM(report.cache_read_tokens), 0) > 0
		OR COALESCE(SUM(report.cache_read_cost_usd), 0) > 0
		OR COALESCE(SUM(report.cache_write_tokens), 0) > 0
		OR COALESCE(SUM(report.cache_write_1h_tokens), 0) > 0
		OR COALESCE(SUM(report.cache_write_cost_usd), 0) > 0
		OR COALESCE(SUM(report.thinking_tokens), 0) > 0
		OR COALESCE(SUM(report.input_image_tokens), 0) > 0
		OR COALESCE(SUM(report.output_image_tokens), 0) > 0
		OR COALESCE(SUM(report.total_cost_usd), 0) > 0`

func scanUsageWindowRow(scanner interface{ Scan(...any) error }) (usageWindowRow, error) {
	var row usageWindowRow
	err := scanner.Scan(&row.RequestCount, &row.InputTokens, &row.OutputTokens,
		&row.CacheReadTokens, &row.CacheReadCostUsd, &row.CacheWriteTokens, &row.CacheWrite1hTokens,
		&row.CacheWriteCostUsd, &row.ThinkingTokens, &row.InputImageTokens, &row.OutputImageTokens,
		&row.TotalCostUsd, &row.SuccessCount, &row.ErrorCount,
		&row.FirstTokenMsSum, &row.FirstTokenMsCount, &row.DurationMsSum, &row.DurationMsCount,
		&row.LastUsedAt)
	return row, err
}

// summaryAggregate mirrors usageSummaryFromAggregate for the aggregate
// summary projection (:683-698).
func summaryAggregate(row *usageWindowRow) UsageAggregateSummary {
	if row == nil {
		return UsageAggregateSummary{}
	}
	lastUsedAt := (*string)(nil)
	if row.LastUsedAt.Valid && row.LastUsedAt.String != "" {
		value := row.LastUsedAt.String
		lastUsedAt = &value
	}
	return UsageAggregateSummary{
		RequestCount:        row.RequestCount,
		SuccessCount:        row.SuccessCount,
		ErrorCount:          row.ErrorCount,
		InputTokens:         row.InputTokens,
		OutputTokens:        row.OutputTokens,
		CacheReadTokens:     row.CacheReadTokens,
		CacheWriteTokens:    row.CacheWriteTokens,
		TotalTokens:         row.InputTokens + row.OutputTokens,
		TotalCost:           row.TotalCostUsd,
		AverageFirstTokenMs: averageMs(row.FirstTokenMsSum, row.FirstTokenMsCount),
		AverageDurationMs:   averageMs(row.DurationMsSum, row.DurationMsCount),
		LastUsedAt:          lastUsedAt,
	}
}

// averageMs derives a millisecond mean from the daily sum/count columns;
// zero-count windows report 0（前端展示为 -）。
func averageMs(sum, count float64) float64 {
	if count <= 0 {
		return 0
	}
	return sum / count
}

// rowSummary mirrors authorizationUsageRowSummary (:683-686).
func rowSummary(row usageWindowRow) UsageRowSummary {
	return UsageRowSummary{
		RequestCount: row.RequestCount,
		TotalTokens:  row.InputTokens + row.OutputTokens,
		TotalCost:    row.TotalCostUsd,
	}
}

// teamUsageRows mirrors getAuthorizationTeamUsageRows (:93-164 SQLite and the
// PG variant :181-267): rows aggregate the authorization daily summary rows
// over the requested stat_date range, grouped by the window display key
// (team_filter_id, resource_filter_type, resource_filter_id).
func (s *Store) teamUsageRows(ctx context.Context, filters UsageFilters, access accessInfo, rng UsageStatsRange, page, pageSize int) (*TeamUsageRowsResult, error) {
	key, ok := usageScopeKey(access)
	if !ok {
		return emptyTeamRows(rng, page, pageSize), nil
	}
	filterType := filters.ResourceType
	if filterType == "" {
		filterType = "all"
	}
	resourcePredicate, predicateArgs := usageDetailResourcePredicate(filterType, filters.resourceFilterID())
	query := `SELECT report.team_filter_id, report.resource_filter_type, report.resource_filter_id,
		` + usageDailyAggregateColumns + `
		FROM ` + s.statsTable("authorization_team_usage_summary_daily") + ` report
		WHERE report.system_account_id = ?
			AND report.stat_date BETWEEN ? AND ?
			AND report.team_filter_id <> ''
			AND (? = '' OR report.team_filter_id = ?)
			AND ` + resourcePredicate + `
		GROUP BY report.team_filter_id, report.resource_filter_type, report.resource_filter_id
		` + usageDailyNonEmptyHaving + `
		ORDER BY SUM(report.total_cost_usd) DESC, SUM(report.request_count) DESC, MAX(report.last_used_at) DESC,
			report.team_filter_id ASC, report.resource_filter_type ASC, report.resource_filter_id ASC
		LIMIT ? OFFSET ?`
	args := []any{key, rng.StartDate, rng.EndDate, filters.TeamID, filters.TeamID}
	args = append(args, toStrings(predicateArgs)...)
	args = append(args, pageSize+1, (page-1)*pageSize)
	rows, err := s.statsQueryDB().QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windowRows []usageWindowRow
	for rows.Next() {
		var aggregate usageWindowRow
		var teamID, resourceType, resourceID string
		if err := rows.Scan(&teamID, &resourceType, &resourceID,
			&aggregate.RequestCount, &aggregate.InputTokens, &aggregate.OutputTokens,
			&aggregate.CacheReadTokens, &aggregate.CacheReadCostUsd, &aggregate.CacheWriteTokens, &aggregate.CacheWrite1hTokens,
			&aggregate.CacheWriteCostUsd, &aggregate.ThinkingTokens, &aggregate.InputImageTokens, &aggregate.OutputImageTokens,
			&aggregate.TotalCostUsd, &aggregate.SuccessCount, &aggregate.ErrorCount,
			&aggregate.FirstTokenMsSum, &aggregate.FirstTokenMsCount, &aggregate.DurationMsSum, &aggregate.DurationMsCount,
			&aggregate.LastUsedAt); err != nil {
			return nil, err
		}
		aggregate.TeamFilterID = teamID
		aggregate.ResourceFilterType = resourceType
		aggregate.ResourceFilterID = resourceID
		windowRows = append(windowRows, aggregate)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(windowRows) > pageSize
	if hasMore {
		windowRows = windowRows[:pageSize]
	}
	teams, err := s.loadTeamNameMap(ctx, windowRowTeamIDs(windowRows))
	if err != nil {
		return nil, err
	}
	resources, err := s.loadResourceInfoMap(ctx, windowRows)
	if err != nil {
		return nil, err
	}
	owners, err := s.loadOwnerNameMap(ctx, resources)
	if err != nil {
		return nil, err
	}
	items := make([]TeamUsageRow, 0, len(windowRows))
	for _, row := range windowRows {
		resource := resources[resourceKey(row.ResourceFilterType, row.ResourceFilterID)]
		item := TeamUsageRow{
			ID:           strings.Join(nonEmpty([]string{row.TeamFilterID, row.ResourceFilterType, row.ResourceFilterID}), ":"),
			TeamID:       row.TeamFilterID,
			TeamName:     teams[row.TeamFilterID],
			ResourceType: row.ResourceFilterType,
			ResourceID:   row.ResourceFilterID,
			ResourceName: resource.name,
			Usage:        rowSummary(row),
		}
		if resource.ownerID != "" {
			item.AccountOwnerSystemAccountID = resource.ownerID
			item.AccountOwnerSystemAccountName = owners[resource.ownerID]
		}
		if row.LastUsedAt.Valid && row.LastUsedAt.String != "" {
			item.LastUsedAt = row.LastUsedAt.String
		}
		items = append(items, item)
	}
	return &TeamUsageRowsResult{
		Range: rng, Rows: items,
		Total: pagedTotalUpperBound(page, pageSize, len(items), hasMore),
		Page:  page, PageSize: pageSize, HasMore: hasMore,
	}, nil
}

// teamUsageSummary mirrors getAuthorizationTeamUsageSummary +
// loadAuthorizationTeamUsageSummary (:166-179, :499-532): the aggregate folds
// the daily rows over the requested range; an empty range folds to zero
// values.
func (s *Store) teamUsageSummary(ctx context.Context, filters UsageFilters, access accessInfo, rng UsageStatsRange) (*TeamUsageSummaryResult, error) {
	key, ok := usageScopeKey(access)
	if !ok {
		return &TeamUsageSummaryResult{Range: rng, Summary: UsageAggregateSummary{}}, nil
	}
	filterType := filters.ResourceType
	if filterType == "" {
		filterType = "all"
	}
	query := `SELECT ` + usageDailyAggregateColumns + `
		FROM ` + s.statsTable("authorization_team_usage_summary_daily") + ` report
		WHERE report.system_account_id = ?
			AND report.stat_date BETWEEN ? AND ?
			AND report.team_filter_id = ?
			AND report.resource_filter_type = ?
			AND report.resource_filter_id = ?`
	row := s.statsQueryDB().QueryRowContext(ctx, s.bind(query), key,
		rng.StartDate, rng.EndDate, filters.TeamID, filterType, filters.resourceFilterID())
	aggregate, err := scanUsageWindowRow(row)
	if err != nil {
		return nil, err
	}
	return &TeamUsageSummaryResult{Range: rng, Summary: summaryAggregate(&aggregate)}, nil
}

// userUsageRows mirrors getAuthorizationUserUsageRows (:269-345 SQLite, PG
// :362-454): the team filter matches unconditionally (empty string means the
// no-team aggregate rows); rows aggregate the daily summary rows over the
// requested range, grouped by the window display key (grantee, resource
// filters).
func (s *Store) userUsageRows(ctx context.Context, filters UsageFilters, access accessInfo, rng UsageStatsRange, page, pageSize int) (*UserUsageRowsResult, error) {
	key, ok := usageScopeKey(access)
	if !ok {
		return emptyUserRows(rng, page, pageSize), nil
	}
	filterType := filters.ResourceType
	if filterType == "" {
		filterType = "all"
	}
	resourcePredicate, predicateArgs := usageDetailResourcePredicate(filterType, filters.resourceFilterID())
	query := `SELECT report.team_filter_id, report.grantee_filter_system_account_id,
		report.resource_filter_type, report.resource_filter_id,
		` + usageDailyAggregateColumns + `
		FROM ` + s.statsTable("authorization_user_usage_summary_daily") + ` report
		WHERE report.system_account_id = ?
			AND report.stat_date BETWEEN ? AND ?
			AND report.team_filter_id = ?
			AND report.grantee_filter_system_account_id <> ''
			AND (? = '' OR report.grantee_filter_system_account_id = ?)
			AND ` + resourcePredicate + `
		GROUP BY report.team_filter_id, report.grantee_filter_system_account_id, report.resource_filter_type, report.resource_filter_id
		` + usageDailyNonEmptyHaving + `
		ORDER BY SUM(report.total_cost_usd) DESC, SUM(report.request_count) DESC, MAX(report.last_used_at) DESC,
			report.grantee_filter_system_account_id ASC, report.resource_filter_type ASC, report.resource_filter_id ASC
		LIMIT ? OFFSET ?`
	args := []any{key, rng.StartDate, rng.EndDate, filters.TeamID,
		filters.GranteeID, filters.GranteeID}
	args = append(args, toStrings(predicateArgs)...)
	args = append(args, pageSize+1, (page-1)*pageSize)
	rows, err := s.statsQueryDB().QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windowRows []usageWindowRow
	for rows.Next() {
		var aggregate usageWindowRow
		var teamID, granteeID, resourceType, resourceID string
		if err := rows.Scan(&teamID, &granteeID, &resourceType, &resourceID,
			&aggregate.RequestCount, &aggregate.InputTokens, &aggregate.OutputTokens,
			&aggregate.CacheReadTokens, &aggregate.CacheReadCostUsd, &aggregate.CacheWriteTokens, &aggregate.CacheWrite1hTokens,
			&aggregate.CacheWriteCostUsd, &aggregate.ThinkingTokens, &aggregate.InputImageTokens, &aggregate.OutputImageTokens,
			&aggregate.TotalCostUsd, &aggregate.SuccessCount, &aggregate.ErrorCount,
			&aggregate.FirstTokenMsSum, &aggregate.FirstTokenMsCount, &aggregate.DurationMsSum, &aggregate.DurationMsCount,
			&aggregate.LastUsedAt); err != nil {
			return nil, err
		}
		aggregate.TeamFilterID = teamID
		aggregate.GranteeFilterID = granteeID
		aggregate.ResourceFilterType = resourceType
		aggregate.ResourceFilterID = resourceID
		windowRows = append(windowRows, aggregate)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := len(windowRows) > pageSize
	if hasMore {
		windowRows = windowRows[:pageSize]
	}
	accounts, err := s.loadPrincipalMap(ctx, windowRowGranteeIDs(windowRows))
	if err != nil {
		return nil, err
	}
	resources, err := s.loadResourceInfoMap(ctx, windowRows)
	if err != nil {
		return nil, err
	}
	owners, err := s.loadOwnerNameMap(ctx, resources)
	if err != nil {
		return nil, err
	}
	// 直连行（team_filter_id=''）的所属团队与授权来源按授权行当前
	// effective_source 反查：直连日表键不含团队与来源维度，团队来源授权的
	// 消耗在无筛选视图也应有团队名，来源标记区分「团队授权成员使用」与
	// 「直接授权给个人」；反查出的团队 id 并入名称表收集（windowRowTeamIDs
	// 只收集窗口行自带键）。
	sourceTeams, err := s.loadGranteeSourceMap(ctx, windowRows)
	if err != nil {
		return nil, err
	}
	teamIDs := windowRowTeamIDs(windowRows)
	for _, source := range sourceTeams {
		teamIDs = append(teamIDs, source.teamID)
	}
	teams, err := s.loadTeamNameMap(ctx, teamIDs)
	if err != nil {
		return nil, err
	}
	items := make([]UserUsageRow, 0, len(windowRows))
	for _, row := range windowRows {
		account := accounts[row.GranteeFilterID]
		resource := resources[resourceKey(row.ResourceFilterType, row.ResourceFilterID)]
		source := sourceTeams[row.GranteeFilterID+":"+row.ResourceFilterType+":"+row.ResourceFilterID]
		teamKey := row.TeamFilterID
		if teamKey == "" && source.sourceType == "team" {
			teamKey = source.teamID
		}
		item := UserUsageRow{
			ID:           strings.Join(nonEmpty([]string{row.GranteeFilterID, row.ResourceFilterType, row.ResourceFilterID}), ":"),
			UserName:     account.displayName,
			ResourceType: row.ResourceFilterType,
			ResourceName: resource.name,
			TeamNames:    userUsageTeamNames(teamKey, teams),
			AuthorizationSource: source.sourceType,
			Usage:        rowSummary(row),
		}
		if account.username != "" {
			item.Username = account.username
		}
		if resource.ownerID != "" {
			item.AccountOwnerSystemAccountName = owners[resource.ownerID]
		}
		if row.LastUsedAt.Valid && row.LastUsedAt.String != "" {
			item.LastUsedAt = row.LastUsedAt.String
		}
		items = append(items, item)
	}
	return &UserUsageRowsResult{
		Range: rng, Rows: items,
		Total: pagedTotalUpperBound(page, pageSize, len(items), hasMore),
		Page:  page, PageSize: pageSize, HasMore: hasMore,
	}, nil
}

// userUsageSummary mirrors getAuthorizationUserUsageSummary +
// loadAuthorizationUserUsageSummary (:347-360, :569-604): the aggregate folds
// the daily rows over the requested range; an empty range folds to zero
// values.
func (s *Store) userUsageSummary(ctx context.Context, filters UsageFilters, access accessInfo, rng UsageStatsRange) (*UserUsageSummaryResult, error) {
	key, ok := usageScopeKey(access)
	if !ok {
		return &UserUsageSummaryResult{Range: rng, Summary: UsageAggregateSummary{}}, nil
	}
	filterType := filters.ResourceType
	if filterType == "" {
		filterType = "all"
	}
	query := `SELECT ` + usageDailyAggregateColumns + `
		FROM ` + s.statsTable("authorization_user_usage_summary_daily") + ` report
		WHERE report.system_account_id = ?
			AND report.stat_date BETWEEN ? AND ?
			AND report.team_filter_id = ?
			AND report.grantee_filter_system_account_id = ?
			AND report.resource_filter_type = ?
			AND report.resource_filter_id = ?`
	row := s.statsQueryDB().QueryRowContext(ctx, s.bind(query), key,
		rng.StartDate, rng.EndDate, filters.TeamID, filters.GranteeID, filterType, filters.resourceFilterID())
	aggregate, err := scanUsageWindowRow(row)
	if err != nil {
		return nil, err
	}
	return &UserUsageSummaryResult{Range: rng, Summary: summaryAggregate(&aggregate)}, nil
}

func emptyTeamRows(rng UsageStatsRange, page, pageSize int) *TeamUsageRowsResult {
	return &TeamUsageRowsResult{Range: rng, Rows: []TeamUsageRow{},
		Page: page, PageSize: pageSize}
}

func emptyUserRows(rng UsageStatsRange, page, pageSize int) *UserUsageRowsResult {
	return &UserUsageRowsResult{Range: rng, Rows: []UserUsageRow{},
		Page: page, PageSize: pageSize}
}

func windowRowTeamIDs(rows []usageWindowRow) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.TeamFilterID != "" {
			ids = append(ids, row.TeamFilterID)
		}
	}
	return ids
}

func windowRowGranteeIDs(rows []usageWindowRow) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.GranteeFilterID != "" {
			ids = append(ids, row.GranteeFilterID)
		}
	}
	return ids
}

func userUsageTeamNames(teamID string, teams map[string]string) []string {
	if teamID == "" {
		return []string{}
	}
	if name := teams[teamID]; name != "" {
		return []string{name}
	}
	return []string{}
}

func nonEmpty(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

func toStrings(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

// normalizeUsagePageOptions mirrors normalizeAuthorizationUsagePageOptions
// (:456-463): pageSize defaults to 20 with a 200 cap, and the page is clamped
// into the 1001-row window bound.
func normalizeUsagePageOptions(page, pageSize int) (int, int) {
	if pageSize < 1 {
		pageSize = UsageDefaultPageSize
	}
	if pageSize > UsageMaxPageSize {
		pageSize = UsageMaxPageSize
	}
	maxPage := (UsageMaxListWindowRows - 1) / pageSize
	if maxPage < 1 {
		maxPage = 1
	}
	if page < 1 {
		page = 1
	}
	if page > maxPage {
		page = maxPage
	}
	return page, pageSize
}

// pagedTotalUpperBound mirrors query-utils.ts pagedTotalUpperBound.
func pagedTotalUpperBound(page, pageSize, itemCount int, hasMore bool) int {
	return (page-1)*pageSize + itemCount + boolToInt(hasMore)
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// usageStatsTimezone resolves the usageStatsTimezone system setting through
// the injected source, defaulting to the system_settings read of the business
// handle (Node usageStatsTimezoneAsync).
func (s *Store) usageStatsTimezone(ctx context.Context) (string, error) {
	if s.timezone != nil {
		return s.timezone(ctx)
	}
	return readSystemSettingsTimezone(ctx, s.db)
}

// defaultUsageStatsRange mirrors fixedUsageStatsDefaultRange
// (usage-stats-window-helpers.ts:90-99): the trailing 31-day fixed window.
func defaultUsageStatsRange(timezone string, now time.Time) UsageStatsRange {
	todayKey := dateKeyAt(now, timezone)
	return UsageStatsRange{
		StartDate: addCalendarDays(todayKey, -(usageStatsMaxRangeDays - 1)),
		EndDate:   todayKey,
		Days:      usageStatsMaxRangeDays,
		MaxDays:   usageStatsMaxRangeDays,
	}
}

// normalizeUsageStatsRange mirrors normalizeAccountUsageStatsRange
// (usage-stats-helpers.ts:182-214): clamp both ends to today and the trailing
// 31-day window, then collapse an inverted range.
func normalizeUsageStatsRange(startDate, endDate, timezone string, now time.Time) UsageStatsRange {
	todayKey := dateKeyAt(now, timezone)
	earliest := addCalendarDays(todayKey, -(usageStatsMaxRangeDays - 1))
	end := todayKey
	if endDate != "" {
		end = clampCalendarDate(endDate, todayKey, earliest)
	}
	start := todayKey
	if startDate != "" {
		start = clampCalendarDate(startDate, todayKey, earliest)
	}
	if start > end {
		start = end
	}
	if earliestStart := addCalendarDays(end, -(usageStatsMaxRangeDays - 1)); start < earliestStart {
		start = earliestStart
	}
	return UsageStatsRange{
		StartDate: start,
		EndDate:   end,
		Days:      calendarDaysBetweenInclusive(start, end),
		MaxDays:   usageStatsMaxRangeDays,
	}
}

func clampCalendarDate(value, todayKey, earliest string) string {
	if value > todayKey {
		return todayKey
	}
	if value < earliest {
		return earliest
	}
	return value
}

// dateKeyAt mirrors dateKey(date, timezone) (usage-stats-helpers.ts:140-143).
func dateKeyAt(now time.Time, timezone string) string {
	location, err := time.LoadLocation(timezone)
	if err != nil || location == nil {
		return now.UTC().Format("2006-01-02")
	}
	return now.In(location).Format("2006-01-02")
}

// addCalendarDays advances a YYYY-MM-DD key by calendar days without
// consulting the host timezone (nextCalendarDateKey semantics).
func addCalendarDays(value string, days int) string {
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return value
	}
	return parsed.AddDate(0, 0, days).Format("2006-01-02")
}

func calendarDaysBetweenInclusive(start, end string) int {
	startTime, startErr := time.Parse("2006-01-02", start)
	endTime, endErr := time.Parse("2006-01-02", end)
	if startErr != nil || endErr != nil {
		return 1
	}
	days := int(endTime.Sub(startTime).Hours()/24) + 1
	if days < 1 {
		return 1
	}
	return days
}
