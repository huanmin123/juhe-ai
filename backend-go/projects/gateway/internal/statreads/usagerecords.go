package statreads

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// Usage-records list family (Node usage-records.repository.ts
// listUsageRecordsAsync + usage-records.routes.ts). PostgreSQL reads
// juhe_usage.usage_records directly.

const (
	usageRecordDefaultPageSize    = 50
	usageRecordMaxPageSize        = 200
	usageRecordMaxListWindowRows  = 1001
	usageRecordKeywordMatchLimit  = 200
	usageRecordShardWindowMaxDays = 31
)

var usageRecordTrafficSourceSet = map[string]bool{
	"gateway": true, "manual_account_test": true, "account_health_check": true,
	"runtime_recovery_probe": true, "cooldown_retest": true,
}

// allSystemAccountUnsupportedFilterKeys mirror usage-records.routes.ts.
var allSystemAccountUnsupportedFilterKeys = []string{
	"accountKeyword", "result", "statusCode", "clientIp", "groupId", "model",
	"traceId", "trafficSource", "startDate", "endDate",
}

var dateOnlyPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (d *Deps) usageRecordsListHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// T93-8 / C1-C18：非管理员空作用域 fail-closed（不再省略
		// ur.system_account_id 条件退化成全租户读）。
		scope, ok := d.requireReadScope(w, r, selfOnly)
		if !ok {
			return
		}
		values := r.URL.Query()
		if scope.canAccessAll() && scope.scopedID() == "" && hasAllSystemAccountUnsupportedFilters(values) {
			kernel.WriteBadRequest(w, "请先选择系统账户后筛选")
			return
		}
		options, err := d.parseUsageRecordListOptions(r)
		if err != nil {
			var badRequest *statReadsBadRequest
			if errors.As(err, &badRequest) {
				kernel.WriteBadRequest(w, badRequest.message)
				return
			}
			d.writeReadError(w, err)
			return
		}
		payload, err := d.listUsageRecords(r, scope, options)
		d.writeSection(w, payload, err)
	}
}

// hasAllSystemAccountUnsupportedFilters mirrors
// hasAllSystemAccountUnsupportedFilters.
func hasAllSystemAccountUnsupportedFilters(values url.Values) bool {
	for _, key := range allSystemAccountUnsupportedFilterKeys {
		if optionalQueryText(values, key) != "" {
			return true
		}
	}
	sortBy := optionalQueryText(values, "sortBy")
	sortOrder := optionalQueryText(values, "sortOrder")
	return (sortBy != "" && sortBy != "createdAt") || (sortOrder != "" && sortOrder != "desc")
}

type usageRecordListOptions struct {
	Page           int
	PageSize       int
	SortOrder      string
	TraceID        string
	AccountKeyword string
	ClientIp       string
	Result         string
	StatusCode     int
	GroupID        string
	Model          string
	TrafficSource  string
	StartAt        string
	EndAt          string
}

func (d *Deps) parseUsageRecordListOptions(r *http.Request) (usageRecordListOptions, error) {
	values := r.URL.Query()
	options := usageRecordListOptions{}
	rawPage, hasPage := finiteNumberQueryValue(values, "page")
	if hasPage && rawPage == float64(int64(rawPage)) {
		options.Page = int(rawPage)
	}
	rawPageSize, hasPageSize := finiteNumberQueryValue(values, "pageSize")
	if hasPageSize && rawPageSize == float64(int64(rawPageSize)) {
		options.PageSize = int(rawPageSize)
	}
	rawStatusCode, hasStatusCode := finiteNumberQueryValue(values, "statusCode")
	if hasStatusCode && rawStatusCode == float64(int64(rawStatusCode)) && rawStatusCode >= 100 && rawStatusCode <= 599 {
		options.StatusCode = int(rawStatusCode)
	}
	options.TraceID = optionalQueryText(values, "traceId")
	options.AccountKeyword = optionalQueryText(values, "accountKeyword")
	options.ClientIp = optionalQueryText(values, "clientIp")
	if result := values.Get("result"); result == "success" || result == "failed" || result == "all" {
		options.Result = result
	}
	options.GroupID = optionalQueryText(values, "groupId")
	options.Model = optionalQueryText(values, "model")
	if trafficSource := values.Get("trafficSource"); usageRecordTrafficSourceSet[trafficSource] {
		options.TrafficSource = trafficSource
	}
	sortBy := optionalQueryText(values, "sortBy")
	sortOrder := values.Get("sortOrder")
	if sortBy == "createdAt" && sortOrder == "asc" {
		options.SortOrder = "asc"
	} else {
		options.SortOrder = "desc"
	}
	startAt, endAt, err := d.usageRecordDateRange(r.Context(), values)
	if err != nil {
		return usageRecordListOptions{}, err
	}
	options.StartAt, options.EndAt = startAt, endAt
	return options, nil
}

// statReadsBadRequest 标记查询参数校验失败：handler 必须回 400，而不是把
// 参数错误当成存储读失败回 500。
type statReadsBadRequest struct {
	message string
}

func (e *statReadsBadRequest) Error() string { return e.message }

func newStatReadsBadRequest(message string) error { return &statReadsBadRequest{message: message} }

// usageRecordDateRange mirrors dateRangeQueryValue: same-day defaults, swapped
// bounds, [start-of-day, start-of-next-day) instants in the usage timezone.
// 格式或日历非法的日期不再静默丢弃时间过滤（那会退化成全历史扫描）：直接
// 返回参数错误，由 handler 回 400。
func (d *Deps) usageRecordDateRange(ctx context.Context, values url.Values) (string, string, error) {
	location, err := d.timezoneLocation(ctx)
	if err != nil {
		return "", "", err
	}
	startDate, err := strictDateQueryValue(values.Get("startDate"), "开始日期")
	if err != nil {
		return "", "", err
	}
	endDate, err := strictDateQueryValue(values.Get("endDate"), "结束日期")
	if err != nil {
		return "", "", err
	}
	if startDate == "" && endDate == "" {
		todayKey := dateKeyIn(d.Now(), location)
		startAt := startOfZonedDateKeyIso(todayKey, location)
		endAt := startOfZonedDateKeyIso(nextCalendarDateKey(todayKey), location)
		return startAt, endAt, nil
	}
	if startDate == "" {
		startDate = endDate
	}
	if endDate == "" {
		endDate = startDate
	}
	rangeStart, rangeEnd := startDate, endDate
	if rangeStart > rangeEnd {
		rangeStart, rangeEnd = rangeEnd, rangeStart
	}
	return startOfZonedDateKeyIso(rangeStart, location), startOfZonedDateKeyIso(nextCalendarDateKey(rangeEnd), location), nil
}

// strictDateQueryValue 把原始参数分类为「缺省」（空串、无错误）或合法日期；
// 格式 / 日历非法时返回与 usage-overview 同文案的 400 参数错误。
func strictDateQueryValue(raw, label string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	value := dateQueryValue(raw)
	if value == "" {
		return "", newStatReadsBadRequest(label + "格式应为 YYYY-MM-DD")
	}
	return value, nil
}

// dateQueryValue mirrors dateQueryValue: strict YYYY-MM-DD + calendar validity.
func dateQueryValue(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" || !dateOnlyPattern.MatchString(text) {
		return ""
	}
	if _, _, _, ok := parseDateKeyParts(text); !ok {
		return ""
	}
	return text
}

// listUsageRecords mirrors listUsageRecordsAsync.
func (d *Deps) listUsageRecords(r *http.Request, scope AccessScope, options usageRecordListOptions) (any, error) {
	page, pageSize := normalizeUsageRecordListOptions(options.Page, options.PageSize)
	offset := (page - 1) * pageSize
	filters, err := d.usageRecordFilters(r, scope, options)
	if err != nil {
		return nil, err
	}
	rows, err := d.usageRecordRowsPG(r, filters, options.SortOrder, offset+pageSize+1)
	if err != nil {
		return nil, err
	}
	pageRows := rows
	hasMore := false
	if len(rows) > offset {
		pageRows = rows[offset:]
	} else {
		pageRows = nil
	}
	if len(pageRows) > pageSize {
		pageRows = pageRows[:pageSize]
		hasMore = true
	}
	items, err := d.hydrateUsageRecordItems(r, scope, pageRows)
	if err != nil {
		return nil, err
	}
	return usageRecordListResult{
		Items:    items,
		Total:    pagedTotalUpperBound(page, pageSize, len(items), hasMore),
		HasMore:  hasMore,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// normalizeUsageRecordListOptions mirrors normalizeUsageRecordListOptions:
// only createdAt sorts, desc unless explicitly asc.
func normalizeUsageRecordListOptions(rawPage, rawPageSize int) (int, int) {
	pageSize := usageRecordDefaultPageSize
	if rawPageSize > 0 {
		pageSize = clampInt(rawPageSize, 1, usageRecordMaxPageSize)
	}
	maxPage := (usageRecordMaxListWindowRows - 1) / pageSize
	if maxPage < 1 {
		maxPage = 1
	}
	page := 1
	if rawPage > 0 {
		page = clampInt(rawPage, 1, maxPage)
	}
	return page, pageSize
}

// usageRecordFilterSet carries the assembled WHERE clause.
type usageRecordFilterSet struct {
	clause string
	params []any
}

// usageRecordFilters mirrors buildUsageRecordFilters (SQLite binary prefix
// bounds; the accountKeyword path resolves matching account ids first).
func (d *Deps) usageRecordFilters(r *http.Request, scope AccessScope, options usageRecordListOptions) (usageRecordFilterSet, error) {
	filters := usageRecordFilterSet{}
	clauses := []string{}
	params := []any{}
	if scopedID := scope.scopedID(); scopedID != "" {
		clauses = append(clauses, "ur.system_account_id = ?")
		params = append(params, scopedID)
	} else if !scope.canAccessAll() {
		// T93-8 / C1-C18 第二道保险：SQL 组装层不允许「非管理员 + 空作用域」
		// 省略租户条件（handler 已 403，这里保证任何新调用方都读不到跨租户行）。
		clauses = append(clauses, "1 = 0")
	}
	pushPrefixFilter := func(column, text string) {
		if text == "" {
			return
		}
		clauses = append(clauses, column+" >= ? AND "+column+" < ?")
		params = append(params, text, textPrefixUpperBound(text))
	}
	pushPrefixFilter("ur.trace_id", options.TraceID)
	if options.AccountKeyword != "" {
		accountIds, err := d.usageRecordKeywordAccountIds(r, scope, options.AccountKeyword)
		if err != nil {
			return filters, err
		}
		matches := []string{}
		if len(accountIds) > 0 {
			matches = append(matches, "ur.account_id IN ("+placeholders(len(accountIds))+")")
			params = append(params, idsToAny(accountIds)...)
		}
		// 历史记录自身的租户与日期条件约束访问和分区；软删账户按 ID
		// 在同库业务表判断，既不枚举全库 ID，也不匹配原账户名。
		if strings.HasPrefix(accountUsageDeletedAccountPlaceholderName, strings.TrimSpace(options.AccountKeyword)) {
			matches = append(matches, "EXISTS (SELECT 1 FROM "+d.businessTable("accounts")+" deleted_account WHERE deleted_account.id = ur.account_id AND deleted_account.deleted_at IS NOT NULL)")
		}
		if len(matches) == 0 {
			clauses = append(clauses, "1 = 0")
		} else {
			clauses = append(clauses, "("+strings.Join(matches, " OR ")+")")
		}
	}
	switch options.Result {
	case "success":
		clauses = append(clauses, "ur.success = 1")
	case "failed":
		clauses = append(clauses, "ur.success = 0")
	}
	if options.StatusCode >= 100 && options.StatusCode <= 599 {
		clauses = append(clauses, "ur.status_code = ?")
		params = append(params, options.StatusCode)
	}
	pushPrefixFilter("ur.client_ip", options.ClientIp)
	if options.GroupID != "" {
		clauses = append(clauses, "ur.group_id = ?")
		params = append(params, options.GroupID)
	}
	if options.StartAt != "" {
		clauses = append(clauses, "ur.created_at >= ?")
		params = append(params, options.StartAt)
	}
	if options.EndAt != "" {
		clauses = append(clauses, "ur.created_at < ?")
		params = append(params, options.EndAt)
	}
	if options.Model != "" {
		clauses = append(clauses, "ur.model = ?")
		params = append(params, options.Model)
	}
	if options.TrafficSource != "" {
		clauses = append(clauses, "ur.traffic_source = ?")
		params = append(params, options.TrafficSource)
	}
	if len(clauses) > 0 {
		filters.clause = "WHERE " + strings.Join(clauses, " AND ")
	}
	filters.params = params
	return filters, nil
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

// usageRecordKeywordAccountIds mirrors accountIdsForKeyword (SQLite branch).
func (d *Deps) usageRecordKeywordAccountIds(r *http.Request, scope AccessScope, keyword string) ([]string, error) {
	normalized := strings.TrimSpace(keyword)
	upperBound := textPrefixUpperBound(normalized)
	ownerID := scope.scopedID()
	ids := []string{}
	appendIDs := func(rows []Row) {
		seen := map[string]bool{}
		for _, id := range ids {
			seen[id] = true
		}
		for _, row := range rows {
			id := row.text("id")
			if id == "" || seen[id] || len(ids) >= usageRecordKeywordMatchLimit {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	ownerClause := ""
	instanceOwnerClause := ""
	ownerParams := []any{}
	if ownerID != "" {
		ownerClause = " AND accounts.system_account_id = ?"
		// Node 原版（usage-record-list-query.ts accountOwnerFilterClause）：
		// instance 联查把 accounts 别名为 source_accounts/instance_accounts，
		// owner 条件必须锚定 instance_accounts，否则 SQL 报 unknown column。
		instanceOwnerClause = " AND instance_accounts.system_account_id = ?"
		ownerParams = append(ownerParams, ownerID)
	}
	rows, err := d.queryBusiness(r, `
		SELECT accounts.id
		FROM `+d.businessTable("accounts")+`
		WHERE accounts.deleted_at IS NULL
			AND accounts.name >= ? AND accounts.name < ?`+ownerClause+`
		ORDER BY accounts.name ASC, accounts.id ASC
		LIMIT ?
	`, flatParams([]any{normalized, upperBound}, ownerParams, usageRecordKeywordMatchLimit)...)
	if err != nil {
		return nil, err
	}
	appendIDs(rows)
	rows, err = d.queryBusiness(r, `
		SELECT instance_accounts.id
		FROM `+d.businessTable("accounts")+` source_accounts
		INNER JOIN `+d.businessTable("accounts")+` instance_accounts
			ON instance_accounts.authorization_instance_source_account_id = source_accounts.id
		WHERE source_accounts.deleted_at IS NULL
			AND instance_accounts.deleted_at IS NULL
			AND source_accounts.name >= ? AND source_accounts.name < ?`+instanceOwnerClause+`
		ORDER BY source_accounts.name ASC, instance_accounts.id ASC
		LIMIT ?
	`, flatParams([]any{normalized, upperBound}, ownerParams, usageRecordKeywordMatchLimit)...)
	if err != nil {
		return nil, err
	}
	appendIDs(rows)
	if ownerID != "" {
		rows, err = d.queryBusiness(r, `
			SELECT accounts.id
			FROM `+d.businessTable("accounts")+`
			INNER JOIN `+d.businessTable("resource_authorizations")+` ra
				ON ra.resource_type = 'account'
				AND ra.resource_id = accounts.id
				AND ra.grantee_system_account_id = ?
			WHERE accounts.deleted_at IS NULL
				AND accounts.name >= ? AND accounts.name < ?
			ORDER BY accounts.name ASC, accounts.id ASC
			LIMIT ?
		`, ownerID, normalized, upperBound, usageRecordKeywordMatchLimit)
		if err != nil {
			return nil, err
		}
		appendIDs(rows)
		rows, err = d.queryBusiness(r, `
			SELECT accounts.id
			FROM `+d.businessTable("accounts")+`
			INNER JOIN `+d.businessTable("group_accounts")+` ga
				ON ga.account_id = accounts.id
				AND ga.enabled = 1
			INNER JOIN `+d.businessTable("resource_authorizations")+` ra
				ON ra.resource_type = 'group'
				AND ra.resource_id = ga.group_id
				AND ra.grantee_system_account_id = ?
			WHERE accounts.deleted_at IS NULL
				AND accounts.name >= ? AND accounts.name < ?
			ORDER BY accounts.name ASC, accounts.id ASC
			LIMIT ?
		`, ownerID, normalized, upperBound, usageRecordKeywordMatchLimit)
		if err != nil {
			return nil, err
		}
		appendIDs(rows)
	}
	return ids, nil
}

// usageRecordListSelectColumns mirror usageRecordListSelectColumns.
const usageRecordListSelectColumns = `ur.id, ur.system_account_id, ur.trace_id, ur.traffic_source, ur.client_ip,
	ur.api_key_id, ur.group_id, ur.route_group_id, ur.compaction_expected, ur.security_policy_applied, ur.pii_hits_json,
	ur.account_id, ur.provider_code, ur.endpoint, ur.model, ur.upstream_model,
	ur.upstream_response_model, ur.pricing_model, ur.pricing_status, ur.pricing_status_reason,
	ur.model_match_mode, ur.billed_service_tier, ur.effective_reasoning_effort,
	ur.model_mapping_applied, ur.stream, ur.status_code, ur.success, ur.failure_attribution,
	ur.error_code, ur.error_message, ur.first_token_ms, ur.duration_ms, ur.input_tokens,
	ur.output_tokens, ur.cache_read_tokens, ur.input_audio_tokens, ur.output_audio_tokens,
	ur.tts_input_chars, ur.audio_input_seconds, ur.output_video_seconds, ur.cost_usd, ur.created_at`

// usageRecordRowsPG mirrors listPostgresUsageRecordRows.
func (d *Deps) usageRecordRowsPG(r *http.Request, filters usageRecordFilterSet, sortOrder string, limit int) ([]Row, error) {
	direction := "DESC"
	if sortOrder == "asc" {
		direction = "ASC"
	}
	return queryRowsContext(r.Context(), d.Stats, d.bind(`
		SELECT
			`+usageRecordListSelectColumns+`
		FROM juhe_usage.usage_records ur
		`+filters.clause+`
		ORDER BY ur.created_at `+direction+`, ur.id `+direction+`
		LIMIT ?
	`), append(append([]any{}, filters.params...), limit)...)
}

// hydrateUsageRecordItems mirrors hydrateUsageRecordNames +
// usageRecordListItemFromRow.
func (d *Deps) hydrateUsageRecordItems(r *http.Request, scope AccessScope, rows []Row) ([]usageRecordListItem, error) {
	apiKeyIDs := collectColumn(rows, "api_key_id")
	groupIDs := append(collectColumn(rows, "group_id"), collectColumn(rows, "route_group_id")...)
	accountIDs := collectColumn(rows, "account_id")
	systemAccountIDs := collectColumn(rows, "system_account_id")
	apiKeyNames, err := d.loadBusinessNameMap(r, "api_keys", apiKeyIDs)
	if err != nil {
		return nil, err
	}
	groupNames, err := d.loadBusinessNameMap(r, "groups", groupIDs)
	if err != nil {
		return nil, err
	}
	accountNames, err := d.loadBusinessNameMap(r, "accounts", accountIDs)
	if err != nil {
		return nil, err
	}
	var systemAccountNames map[string]*string
	if scope.canAccessAll() {
		systemAccountNames, err = d.loadSystemAccountNameMap(r, systemAccountIDs)
		if err != nil {
			return nil, err
		}
	}
	items := make([]usageRecordListItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, d.mapUsageRecordListItem(row, scope, apiKeyNames, groupNames, accountNames, systemAccountNames))
	}
	return items, nil
}

func collectColumn(rows []Row, column string) []string {
	ids := []string{}
	seen := map[string]bool{}
	for _, row := range rows {
		value := optionalText(row[column])
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		ids = append(ids, value)
	}
	return ids
}

func optionalText(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(toText(value))
}

// loadBusinessNameMap mirrors loadApiKeyNameMap/loadGroupNameMap/loadAccount
// NameMap: raw id -> name rows over the business database.
func (d *Deps) loadBusinessNameMap(r *http.Request, table string, ids []string) (map[string]string, error) {
	names := map[string]string{}
	if len(ids) == 0 {
		return names, nil
	}
	nameExpr := "name"
	if table == "accounts" {
		nameExpr = "CASE WHEN deleted_at IS NOT NULL THEN '账户已删除' ELSE name END"
	}
	for _, chunk := range chunkStrings(ids, 900) {
		rows, err := d.queryBusiness(r, `
			SELECT id, `+nameExpr+` AS name
			FROM `+d.businessTable(table)+`
			WHERE id IN (`+placeholders(len(chunk))+`)
		`, idsToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			names[row.text("id")] = row.text("name")
		}
	}
	return names, nil
}

// loadSystemAccountNameMap mirrors loadSystemAccountNameMapByIds: display_name
// wins over username.
func (d *Deps) loadSystemAccountNameMap(r *http.Request, ids []string) (map[string]*string, error) {
	names := map[string]*string{}
	if len(ids) == 0 {
		return names, nil
	}
	for _, chunk := range chunkStrings(ids, 900) {
		rows, err := d.queryBusiness(r, `
			SELECT id, username, display_name
			FROM `+d.businessTable("system_accounts")+`
			WHERE id IN (`+placeholders(len(chunk))+`)
		`, idsToAny(chunk)...)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			displayName := row.nullText("display_name")
			if displayName == nil {
				username := row.nullText("username")
				names[row.text("id")] = username
				continue
			}
			names[row.text("id")] = displayName
		}
	}
	return names, nil
}

// mapUsageRecordListItem mirrors usageRecordListItemFromRow.
func (d *Deps) mapUsageRecordListItem(row Row, scope AccessScope, apiKeyNames, groupNames, accountNames map[string]string, systemAccountNames map[string]*string) usageRecordListItem {
	upstreamModel := row.nullText("upstream_model")
	upstreamResponseModel := row.nullText("upstream_response_model")
	success := row.boolLike("success")
	item := usageRecordListItem{
		ID:            row.text("id"),
		TraceID:       row.text("trace_id"),
		TrafficSource: row.nullText("traffic_source"),
		ClientIp:      row.nullText("client_ip"),
		ApiKeyId:      row.nullText("api_key_id"),
		GroupId:       row.nullText("group_id"),
		RouteGroupId:  row.nullText("route_group_id"),
		// 压缩标记（用量记录压缩标记设计 §压缩请求识别）：boolLike 同时吃
		// PG 原生 bool 与 SQLite integer 0/1；缺失列按 false。
		CompactionExpected: row.boolLike("compaction_expected"),
		// 安全策略请求级事实（API Key 安全策略与出站内容脱敏设计 §8，批D）：
		// applied 走 boolLike（缺列/NULL 按 false）；pii_hits_json NULL/空/
		// 坏 JSON 静默 nil（omitempty 不透出），镜像既有容错模式。
		SecurityPolicyApplied:    row.boolLike("security_policy_applied"),
		PIIHits:                  piiHitsFromJSON(row["pii_hits_json"]),
		AccountId:                row.nullText("account_id"),
		ProviderCode:             row.nullText("provider_code"),
		Endpoint:                 row.nullText("endpoint"),
		Model:                    row.nullText("model"),
		UpstreamModel:            upstreamModel,
		UpstreamResponseModel:    upstreamResponseModel,
		UpstreamModelMismatch:    upstreamModelMismatch(upstreamModel, upstreamResponseModel),
		PricingModel:             row.nullText("pricing_model"),
		PricingStatus:            row.nullText("pricing_status"),
		PricingStatusReason:      row.nullText("pricing_status_reason"),
		ModelMatchMode:           row.nullText("model_match_mode"),
		BilledServiceTier:        row.nullText("billed_service_tier"),
		EffectiveReasoningEffort: row.nullText("effective_reasoning_effort"),
		ModelMappingApplied:      row.boolLike("model_mapping_applied"),
		Stream:                   row.boolLike("stream"),
		StatusCode:               row.nullNumber("status_code"),
		Success:                  success,
		FailureAttribution:       failureAttributionOrUndefined(row.nullText("failure_attribution")),
		FailureReason:            usageRecordListFailureReason(row),
		ErrorCode:                row.nullText("error_code"),
		ErrorMessage:             row.nullText("error_message"),
		FirstTokenMs:             row.nullNumber("first_token_ms"),
		DurationMs:               row.nullNumber("duration_ms"),
		InputTokens:              row.nullNumber("input_tokens"),
		OutputTokens:             row.nullNumber("output_tokens"),
		CacheReadTokens:          row.nullNumber("cache_read_tokens"),
		InputAudioTokens:         row.nullNumber("input_audio_tokens"),
		OutputAudioTokens:        row.nullNumber("output_audio_tokens"),
		TTSInputChars:            row.nullNumber("tts_input_chars"),
		AudioInputSeconds:        row.nullFloat("audio_input_seconds"),
		OutputVideoSeconds:       row.nullFloat("output_video_seconds"),
		CostUsd:                  row.nullFloat("cost_usd"),
		CreatedAt:                row.text("created_at"),
	}
	if apiKeyID := optionalText(row["api_key_id"]); apiKeyID != "" {
		if name := apiKeyNames[apiKeyID]; name != "" {
			value := name
			item.ApiKeyName = &value
		}
	}
	if groupID := optionalText(row["group_id"]); groupID != "" {
		if name := groupNames[groupID]; name != "" {
			value := name
			item.GroupName = &value
		}
	}
	if routeGroupID := optionalText(row["route_group_id"]); routeGroupID != "" {
		if name := groupNames[routeGroupID]; name != "" {
			value := name
			item.RouteGroupName = &value
		}
	}
	if accountID := optionalText(row["account_id"]); accountID != "" {
		if name := accountNames[accountID]; name != "" {
			value := name
			item.AccountName = &value
		}
	}
	if scope.canAccessAll() {
		if systemAccountID := optionalText(row["system_account_id"]); systemAccountID != "" {
			value := systemAccountID
			item.SystemAccountID = &value
			if name, ok := systemAccountNames[systemAccountID]; ok {
				item.SystemAccountName = name
			}
		}
	}
	return item
}

// piiHitsFromJSON 解析 pii_hits_json（jobs usagewriter 落列的紧凑 JSON：
// {"PHONE":2} 形态，按规则 label 计数）。NULL/非文本/空串/坏 JSON/空 object
// 一律静默 nil（omitempty 不透出），镜像既有读面容错模式。
func piiHitsFromJSON(value any) map[string]int {
	if value == nil {
		return nil
	}
	text, ok := value.(string)
	if !ok {
		return nil
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	var hits map[string]int
	if err := json.Unmarshal([]byte(trimmed), &hits); err != nil {
		return nil
	}
	if len(hits) == 0 {
		return nil
	}
	return hits
}

// upstreamModelMismatch mirrors hasUpstreamResponseModelMismatch.
func upstreamModelMismatch(upstreamModel, upstreamResponseModel *string) bool {
	sent := strings.TrimSpace(derefText(upstreamModel))
	response := strings.TrimSpace(derefText(upstreamResponseModel))
	return sent != "" && response != "" && sent != response
}

func derefText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// failureAttributionOrUndefined mirrors usageFailureAttribution (unknown
// values map to undefined).
func failureAttributionOrUndefined(value *string) *string {
	if value == nil {
		return nil
	}
	switch *value {
	case "account_upstream", "account_dependency", "proxy_link", "opaque_upstream", "gateway_capacity", "gateway_policy", "downstream_closed":
		return value
	default:
		return nil
	}
}

var usageFailureReasonByErrorCode = map[string]string{
	"request_timeout":                       "请求体上传未完成",
	"request_too_large":                     "请求体超过网关限制",
	"request_body_too_large":                "请求体超过网关限制",
	"gateway_body_in_flight_limit_exceeded": "网关正在处理过多请求体",
	"gateway_json_parser_busy":              "网关请求体解析繁忙",
	"gateway_json_parser_failed":            "网关请求体解析失败",
	"rate_limit_exceeded":                   "请求被限流",
	"user_request_limit_exceeded":           "请求超过用户限额",
	"no_available_upstream_account":         "没有可调度的上游账户",
	"account_concurrency_limit":             "上游账户并发已满",
	"account_rpm_limit":                     "上游账户每分钟请求数已满",
	"normal_route_first_byte_timeout":       "上游未在首段时限内响应",
	"upstream_retryable_error":              "上游暂时不可用",
	"unproven_upstream_transport_failure":   "上游传输失败，具体原因未确认",
	"upstream_protocol_failure":             "上游响应返回失败终态",
	"upstream_protocol_error":               "上游响应协议异常",
	"upstream_stream_empty_completion":      "上游空完成（全程零输出即结束）",
	"upstream_stream_abnormal_eof":          "上游流式响应异常中断",
	"invalid_api_key":                       "API Key 无效",
	"forbidden":                             "请求无权限",
	"invalid_json":                          "请求 JSON 无效",
	"model_not_routable_for_api_key":        "当前 API Key 无权使用该模型",
	"model_route_ambiguous":                 "模型路由不唯一",
	"model_route_unavailable":               "模型当前不可用",
	"model_target_group_not_bound":          "模型未绑定可用分组",
	"model_target_group_unavailable":        "模型目标分组不可用",
	"proxy_unavailable":                     "账户代理不可用",
	"server_overloaded":                     "网关当前负载过高",
}

// usageRecordListFailureReason mirrors usageRecordListFailureReason.
func usageRecordListFailureReason(row Row) *string {
	if row.boolLike("success") {
		return nil
	}
	errorCode := optionalText(row["error_code"])
	errorMessage := boundedUsageFailureMessage(optionalText(row["error_message"]))
	attribution := optionalText(row["failure_attribution"])
	if errorCode == "downstream_connection_closed" || attribution == "downstream_closed" {
		reason := "下游连接关闭"
		return &reason
	}
	facts := []string{}
	if errorCode != "" {
		facts = append(facts, errorCode)
	}
	if errorMessage != nil {
		facts = append(facts, *errorMessage)
	}
	if len(facts) > 0 {
		reason := strings.Join(facts, " | ")
		return &reason
	}
	if reason := usageFailureReasonByErrorCode[errorCode]; reason != "" {
		return &reason
	}
	switch attribution {
	case "proxy_link":
		reason := "代理链路不可用"
		return &reason
	case "account_dependency":
		reason := "账户依赖不可用"
		return &reason
	case "opaque_upstream":
		reason := "上游失败，未返回可解析的错误详情"
		return &reason
	case "account_upstream":
		reason := "上游请求失败"
		return &reason
	case "gateway_capacity":
		reason := "网关容量不足"
		return &reason
	case "gateway_policy":
		reason := "网关策略拒绝请求"
		return &reason
	default:
		reason := "请求未正常完成"
		return &reason
	}
}

func boundedUsageFailureMessage(value string) *string {
	if value == "" {
		return nil
	}
	const limit = 500
	if len([]rune(value)) > limit {
		trimmed := string([]rune(value)[:limit]) + " [已截断]"
		return &trimmed
	}
	return &value
}

type usageRecordListResult struct {
	Items    []usageRecordListItem `json:"items"`
	Total    int                   `json:"total"`
	HasMore  bool                  `json:"hasMore"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"pageSize"`
}

type usageRecordListItem struct {
	ID                 string  `json:"id"`
	SystemAccountID    *string `json:"systemAccountId,omitempty"`
	SystemAccountName  *string `json:"systemAccountName,omitempty"`
	TraceID            string  `json:"traceId"`
	TrafficSource      *string `json:"trafficSource,omitempty"`
	ClientIp           *string `json:"clientIp,omitempty"`
	ApiKeyId           *string `json:"apiKeyId,omitempty"`
	ApiKeyName         *string `json:"apiKeyName,omitempty"`
	GroupId            *string `json:"groupId,omitempty"`
	GroupName          *string `json:"groupName,omitempty"`
	RouteGroupId       *string `json:"routeGroupId,omitempty"`
	RouteGroupName     *string `json:"routeGroupName,omitempty"`
	CompactionExpected bool    `json:"compactionExpected"`
	// 安全策略请求级事实（API Key 安全策略与出站内容脱敏设计 §8，批D 列表
	// 透出）：omitempty 与前端 UsageRecordSummary 可选字段对齐。
	SecurityPolicyApplied    bool           `json:"securityPolicyApplied,omitempty"`
	PIIHits                  map[string]int `json:"piiHits,omitempty"`
	AccountId                *string        `json:"accountId,omitempty"`
	AccountName              *string        `json:"accountName,omitempty"`
	ProviderCode             *string        `json:"providerCode,omitempty"`
	Endpoint                 *string        `json:"endpoint,omitempty"`
	Model                    *string        `json:"model,omitempty"`
	UpstreamModel            *string        `json:"upstreamModel,omitempty"`
	UpstreamResponseModel    *string        `json:"upstreamResponseModel,omitempty"`
	UpstreamModelMismatch    bool           `json:"upstreamModelMismatch"`
	PricingModel             *string        `json:"pricingModel,omitempty"`
	PricingStatus            *string        `json:"pricingStatus,omitempty"`
	PricingStatusReason      *string        `json:"pricingStatusReason,omitempty"`
	ModelMatchMode           *string        `json:"modelMatchMode,omitempty"`
	BilledServiceTier        *string        `json:"billedServiceTier,omitempty"`
	EffectiveReasoningEffort *string        `json:"effectiveReasoningEffort,omitempty"`
	ModelMappingApplied      bool           `json:"modelMappingApplied"`
	Stream                   bool           `json:"stream"`
	StatusCode               *int64         `json:"statusCode,omitempty"`
	Success                  bool           `json:"success"`
	FailureAttribution       *string        `json:"failureAttribution,omitempty"`
	FailureReason            *string        `json:"failureReason,omitempty"`
	ErrorCode                *string        `json:"errorCode,omitempty"`
	ErrorMessage             *string        `json:"errorMessage,omitempty"`
	FirstTokenMs             *int64         `json:"firstTokenMs,omitempty"`
	DurationMs               *int64         `json:"durationMs,omitempty"`
	InputTokens              *int64         `json:"inputTokens,omitempty"`
	OutputTokens             *int64         `json:"outputTokens,omitempty"`
	CacheReadTokens          *int64         `json:"cacheReadTokens,omitempty"`
	InputAudioTokens         *int64         `json:"inputAudioTokens,omitempty"`
	OutputAudioTokens        *int64         `json:"outputAudioTokens,omitempty"`
	TTSInputChars            *int64         `json:"ttsInputChars,omitempty"`
	AudioInputSeconds        *float64       `json:"audioInputSeconds,omitempty"`
	OutputVideoSeconds       *float64       `json:"outputVideoSeconds,omitempty"`
	CostUsd                  *float64       `json:"costUsd,omitempty"`
	CreatedAt                string         `json:"createdAt"`
}

func errToString(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}
