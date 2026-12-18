package proxyprofiles

// Read half of the proxy family: paged admin list（含所属代理池投影）plus the
// option merge helpers shared with the pool-only /options store
// (pool_options.go；D3 profile arm 已退役).

import (
	"context"
	"database/sql"
	"strings"
)

// ListPage mirrors listProxiesPageAsync: pageSize 1..200 (default 20), page
// bounded by the 1001-row window, keyword prefix filter, updated_at DESC.
// D1: every list item carries pools: [{id,name,enabled}] aggregated by pool
// name; pageSize+1 and keyword only concern the profile name.
func (s *Store) ListPage(ctx context.Context, page, pageSize int, keyword string) (ListResult, error) {
	pageSize = clampInt(pageSize, 1, 200)
	maxPage := (1001 - 1) / pageSize
	if maxPage < 1 {
		maxPage = 1
	}
	if page < 1 {
		page = 1
	}
	if page > maxPage {
		page = maxPage
	}
	keyword = strings.TrimSpace(keyword)
	clauses := ""
	params := []any{}
	if keyword != "" {
		clauses = " WHERE " + s.keywordFilter()
		params = s.keywordFilterParams(keyword)
	}
	query := `
		SELECT ` + s.summarySelectColumns() + `
		FROM ` + s.table("proxy_profiles") + clauses + `
		ORDER BY updated_at DESC, id DESC
		LIMIT ? OFFSET ?`
	rows, err := s.db.QueryContext(ctx, s.bind(query), append(params, pageSize+1, (page-1)*pageSize)...)
	if err != nil {
		return ListResult{}, err
	}
	defer rows.Close()
	profiles := []ProfileSummary{}
	for rows.Next() {
		profile, scanErr := s.scanProfile(rows)
		if scanErr != nil {
			return ListResult{}, scanErr
		}
		profiles = append(profiles, profile)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, err
	}
	hasMore := false
	if len(profiles) > pageSize {
		profiles = profiles[:pageSize]
		hasMore = true
	}
	if len(profiles) > 0 {
		profileIDs := make([]string, len(profiles))
		for index := range profiles {
			profileIDs[index] = profiles[index].ID
		}
		poolsByProfile, poolErr := s.loadPoolSummaries(ctx, s.db, profileIDs)
		if poolErr != nil {
			return ListResult{}, poolErr
		}
		for index := range profiles {
			profiles[index].Pools = poolSummariesFor(poolsByProfile, profiles[index].ID)
		}
	}
	total := (page-1)*pageSize + len(profiles)
	if hasMore {
		total++
	}
	return ListResult{
		Items:    profiles,
		Total:    total,
		HasMore:  hasMore,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// rowsQuerier abstracts the query entry shared by *sql.DB and *sql.Tx for
// multi-row reads.
type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadPoolSummaries aggregates the profile's 所属代理池 rows ordered by pool
// name (D1). Disabled pools stay visible (existence is the bind gate), and the
// projection never leaks host/port/credentials.
func (s *Store) loadPoolSummaries(ctx context.Context, querier rowsQuerier, profileIDs []string) (map[string][]PoolSummary, error) {
	out := map[string][]PoolSummary{}
	if len(profileIDs) == 0 {
		return out, nil
	}
	query := `
		SELECT m.proxy_profile_id, p.id, p.name, p.enabled
		FROM ` + s.table("proxy_pool_members") + ` m
		JOIN ` + s.table("proxy_pools") + ` p ON p.id = m.pool_id
		WHERE m.proxy_profile_id IN (` + placeholders(len(profileIDs)) + `)
		ORDER BY p.name ASC, p.id ASC`
	rows, err := querier.QueryContext(ctx, s.bind(query), idsToAny(profileIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var profileID, poolID, poolName string
		var enabled any
		if err := rows.Scan(&profileID, &poolID, &poolName, &enabled); err != nil {
			return nil, err
		}
		out[profileID] = append(out[profileID], PoolSummary{ID: poolID, Name: poolName, Enabled: boolFromValue(enabled)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) loadProfilePools(ctx context.Context, querier rowsQuerier, profileID string) ([]PoolSummary, error) {
	poolsByProfile, err := s.loadPoolSummaries(ctx, querier, []string{profileID})
	if err != nil {
		return nil, err
	}
	return poolSummariesFor(poolsByProfile, profileID), nil
}

func poolSummariesFor(poolsByProfile map[string][]PoolSummary, profileID string) []PoolSummary {
	if pools, ok := poolsByProfile[profileID]; ok && pools != nil {
		return pools
	}
	return []PoolSummary{}
}

type optionRow struct {
	id        string
	name      string
	enabled   bool
	updatedAt string
	// Pool-kind extras (proxy_pools join counts); zero on profile rows.
	memberCount           int
	assignableMemberCount int
}

// rowScanner is the query-result surface the option scans consume.
type rowScanner interface {
	Next() bool
	Scan(dest ...any) error
	Close() error
	Err() error
}

// mergeOptionRows dedupes by id keeping the later (selected) row's payload
// and returns rows in the canonical option order: name ASC, updated_at DESC,
// id ASC.
func mergeOptionRows(windowRows, selectedRows []optionRow) []optionRow {
	byID := map[string]optionRow{}
	order := []string{}
	for _, row := range append(append([]optionRow{}, windowRows...), selectedRows...) {
		if _, ok := byID[row.id]; !ok {
			order = append(order, row.id)
		}
		byID[row.id] = row
	}
	merged := make([]optionRow, 0, len(order))
	for _, id := range order {
		merged = append(merged, byID[id])
	}
	sortMergedOptionRows(merged)
	return merged
}

// sortMergedOptionRows is the stable name ASC -> updated_at DESC -> id ASC
// insertion sort shared by the pool option merge.
func sortMergedOptionRows(rows []optionRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0; j-- {
			left, right := rows[j-1], rows[j]
			if left.name != right.name {
				if left.name > right.name {
					rows[j-1], rows[j] = rows[j], rows[j-1]
				}
				continue
			}
			if left.updatedAt != right.updatedAt {
				if left.updatedAt < right.updatedAt {
					rows[j-1], rows[j] = rows[j], rows[j-1]
				}
				continue
			}
			if left.id > right.id {
				rows[j-1], rows[j] = rows[j], rows[j-1]
			}
		}
	}
}

// optionSummaries projects merged pool rows onto the wire shape (§8.2 D3):
// kind:'pool' with id/name/kind/enabled/memberCount/assignableMemberCount.
func optionSummaries(rows []optionRow) []OptionSummary {
	options := make([]OptionSummary, 0, len(rows))
	for _, row := range rows {
		memberCount := row.memberCount
		assignable := row.assignableMemberCount
		options = append(options, OptionSummary{
			ID:                    row.id,
			Name:                  row.name,
			Kind:                  OptionKindPool,
			Enabled:               row.enabled,
			MemberCount:           &memberCount,
			AssignableMemberCount: &assignable,
		})
	}
	return options
}

func clampInt(value, minValue, maxValue int) int {
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

// keywordFilter renders the name prefix window per dialect (Node
// buildProxyKeywordFilter proxy.repository.ts:385-392 for SQLite and
// buildProxyKeywordFilterAsync proxy.repository.ts:394-401 for PG: the PG
// variant pins byte collation and adds starts_with because the C collation
// range scan alone misses locale-sorted rows).
func (s *Store) keywordFilter() string {
	return `(name COLLATE "C" >= ? AND name COLLATE "C" < ? AND starts_with(name, ?))`
}

// keywordFilterParams mirrors the clause shape above: the PG variant binds the
// keyword a third time for starts_with (proxy.repository.ts:399).
func (s *Store) keywordFilterParams(keyword string) []any {
	upper := textPrefixUpperBound(keyword)
	return []any{keyword, upper, keyword}
}

// summarySelectColumns mirrors proxySummarySelectColumns
// (proxy.repository.ts:433-453): on PG the timestamps are textified in SQL —
// updated_at keeps the database's microsecond text (US pattern, line 450) and
// last_tested_at mirrors the JS Date.toISOString() millisecond shape the
// driver path produced (normalizePostgresRows database-client.ts:460-476, MS
// pattern). Scanning stays string-typed on both dialects.
func (s *Store) summarySelectColumns() string {
	return `id, name, description, type, host, port, username, enabled, test_status,
			latency_ms, outbound_ip, outbound_region, last_test_message,
			to_char(last_tested_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS last_tested_at,
			to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS updated_at`
}

func textPrefixUpperBound(value string) string {
	chars := []rune(value)
	for index := len(chars) - 1; index >= 0; index-- {
		codePoint := chars[index]
		if codePoint >= 0x10ffff {
			continue
		}
		return string(chars[:index]) + string(codePoint+1)
	}
	return value + "\U0010ffff"
}

func placeholders(count int) string {
	if count < 1 {
		count = 1
	}
	pieces := make([]string, count)
	for index := range pieces {
		pieces[index] = "?"
	}
	return strings.Join(pieces, ",")
}

func idsToAny(ids []string) []any {
	values := make([]any, 0, len(ids))
	for _, id := range ids {
		values = append(values, id)
	}
	return values
}
