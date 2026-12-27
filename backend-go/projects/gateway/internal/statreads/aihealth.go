package statreads

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// AI-health read family (Node account-health-monitor.repository.ts): the
// hourly status strip per account is read from account_health_hourly (2026-12-03
// 起 J1 读时补洞整链退役，条带为主读源)；无健康检查行的小时按 D-143 读取
// usage_stats_hourly 成功用量记录回退，仍无成功信号则补 unknown；表头恒取
// accounts 业务投影字段。

var statHourPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3])$`)

const (
	aiHealthSourceHealthCheck  = "health_check"
	aiHealthSourceUsageSuccess = "usage_success"
)

// aiHealthAccountNameMaxLength 是 AI 健康列表名称关键字参与匹配的最大
// rune 数（与账户名称上限同口径）；超长关键字按空集处理而非报错。
const aiHealthAccountNameMaxLength = 128

func (d *Deps) aiHealthListHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		// Node aiHealthQuerySchema (stats.routes.ts:102-107): integer hours
		// 1..31*24, page >= 1, pageSize 10..50, keyword trim + max 200; any
		// violation answers 400 instead of clamping.
		hours, err := boundedQueryInt(values, "hours", 168, 1, 31*24)
		if err != "" {
			kernel.WriteBadRequest(w, "AI 健康监控参数不合法")
			return
		}
		page, err2 := boundedQueryInt(values, "page", 1, 1, 1<<31-1)
		if err2 != "" {
			kernel.WriteBadRequest(w, "AI 健康监控参数不合法")
			return
		}
		pageSize, err3 := boundedQueryInt(values, "pageSize", 20, 10, 50)
		if err3 != "" {
			kernel.WriteBadRequest(w, "AI 健康监控参数不合法")
			return
		}
		keyword, keywordTooLong := boundedKeyword(values, "keyword")
		if keywordTooLong {
			kernel.WriteBadRequest(w, "AI 健康监控参数不合法")
			return
		}
		// M3 域筛选（计划 §M3 配套适配）：可选 domain 六枚举；缺省/"all" =
		// 不过滤（默认行为零变化），非法值 400。
		capabilityDomain, domainOK := optionalCapabilityDomainFilter(values.Get(capabilityDomainFilterParam))
		if !domainOK {
			kernel.WriteBadRequest(w, "AI 健康监控参数不合法")
			return
		}
		scope, ok := d.requireReadScope(w, r, selfOnly)
		if !ok {
			return
		}
		if values.Get("modelOptions") == "1" {
			payload, readErr := d.aiHealthModelOptions(r, scope, keyword, capabilityDomain)
			d.writeSection(w, payload, readErr)
			return
		}
		payload, readErr := d.aiHealthList(r, scope, aiHealthOptions{
			Hours: hours, Page: page, PageSize: pageSize, Keyword: keyword,
			Domain: capabilityDomain, Model: strings.TrimSpace(values.Get("model")),
		})
		d.writeSection(w, payload, readErr)
	}
}

func (d *Deps) aiHealthHourDetailHandler(selfOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		accountID := strings.TrimSpace(values.Get("accountId"))
		statHour := strings.TrimSpace(values.Get("statHour"))
		if accountID == "" || accountIDTooLong(accountID) {
			kernel.WriteBadRequest(w, "AI 健康详情参数不合法")
			return
		}
		if !statHourPattern.MatchString(statHour) || !isValidCalendarStatHour(statHour) {
			kernel.WriteBadRequest(w, "AI 健康详情参数不合法")
			return
		}
		scope, ok := d.requireReadScope(w, r, selfOnly)
		if !ok {
			return
		}
		detail, found, err := d.aiHealthHourDetail(r, scope, accountID, statHour)
		if err != nil {
			d.writeReadError(w, err)
			return
		}
		if !found {
			kernel.WriteNotFound(w, "AI 账户不存在或不可访问")
			return
		}
		kernel.WriteOK(w, detail, "")
	}
}

func accountIDTooLong(id string) bool { return len(id) > 200 }

// isValidCalendarStatHour mirrors isValidCalendarStatHour.
func isValidCalendarStatHour(value string) bool {
	datePart := strings.SplitN(value, "T", 2)[0]
	_, _, _, ok := parseDateKeyParts(datePart)
	return ok
}

// boundedQueryInt mirrors the zod `z.coerce.number().int().min().max()`
// optional query schema: absent or empty keeps the fallback; a non-integer or
// out-of-range value is reported as a bad request instead of clamping
// (Node aiHealthQuerySchema, stats.routes.ts:102-107).
func boundedQueryInt(values urlValues, key string, fallback, minValue, maxValue int) (int, string) {
	raw := strings.TrimSpace(values.Get(key))
	if raw == "" {
		return fallback, ""
	}
	parsed, err := parseAlphaInt(raw)
	if err != nil {
		return fallback, "invalid"
	}
	if parsed < minValue || parsed > maxValue {
		return fallback, "range"
	}
	return parsed, ""
}

type urlValues interface{ Get(key string) string }

var errAlphaInt = errors.New("not an integer")

func parseAlphaInt(raw string) (int, error) {
	value := 0
	if raw == "" {
		return 0, errAlphaInt
	}
	for _, char := range raw {
		if char < '0' || char > '9' {
			return 0, errAlphaInt
		}
		value = value*10 + int(char-'0')
		if value > 1<<31-1 {
			return 0, errAlphaInt
		}
	}
	return value, nil
}

type aiHealthOptions struct {
	Model     string
	AccountID string
	Hours     int
	Page      int
	PageSize  int
	Keyword   string
	// Domain 是可选能力域筛选（M3）：空 = 不过滤；非空 = 仅该域账户。
	Domain string
}

func (d *Deps) aiHealthList(r *http.Request, scope AccessScope, options aiHealthOptions) (any, error) {
	location, err := d.timezoneLocation(r.Context())
	if err != nil {
		return nil, err
	}
	pageItems, hasMore, err := d.loadAiHealthAccountPage(r, scope, options)
	if err != nil {
		return nil, err
	}
	now := d.Now()
	hourBuckets := hourBucketsUntilNow(options.Hours, now, location)
	if options.Model != "" {
		return d.aiHealthModelList(r, options, pageItems, hasMore, hourBuckets)
	}
	accountIds := make([]string, 0, len(pageItems))
	for _, item := range pageItems {
		accountIds = append(accountIds, item.ID)
	}
	rows, err := d.loadAccountHealthRows(r, accountIds, hourBuckets)
	if err != nil {
		return nil, err
	}
	usageSuccessRows, err := d.loadAccountUsageSuccessHours(r, accountIds, hourBuckets)
	if err != nil {
		return nil, err
	}
	return mapAiHealthList(pageItems, hasMore, options, rows, usageSuccessRows, hourBuckets), nil
}

func (d *Deps) aiHealthHourDetail(r *http.Request, scope AccessScope, accountID, statHour string) (any, bool, error) {
	if model := strings.TrimSpace(r.URL.Query().Get("model")); model != "" {
		return d.aiHealthModelDetail(r, scope, accountID, model, statHour)
	}
	// 条带单行 PK 点查（statHour 为客户端字面量），不需要统计时区。
	visible, err := d.aiHealthAccountVisible(r, scope, accountID)
	if err != nil || !visible {
		return nil, false, err
	}
	rows, err := d.queryStats(r, `
		SELECT status, last_observed_at, status_code, error_code, error_message
		FROM `+d.statsTable("account_health_hourly")+`
		WHERE account_id = ? AND stat_hour = ?
		LIMIT 1
	`, accountID, statHour)
	if err != nil {
		return nil, false, err
	}
	if len(rows) > 0 {
		return mapAiHealthHourDetail(statHour, &rows[0]), true, nil
	}
	// 没有健康检查行时，回退到账户小时成功用量记录（global/account，
	// success_count > 0）。该聚合不区分 traffic_source，包含真实请求与
	// 探针/手动测试等成功用量；last_used_at 是该小时最近使用时间，不是
	// 最近成功时间，详情只作为时间字段返回，由前端按「最近使用时间」展示。
	usageRows, err := d.queryStats(r, `
		SELECT last_used_at
		FROM `+d.statsTable("usage_stats_hourly")+`
		WHERE system_account_id = ? AND scope_type = 'account'
			AND scope_id = ? AND stat_hour = ? AND success_count > 0
		LIMIT 1
	`, globalStatsSystemAccountID, accountID, statHour)
	if err != nil {
		return nil, false, err
	}
	if len(usageRows) > 0 {
		return aiHealthHourDetail{
			StatHour:       statHour,
			Status:         "success",
			Source:         aiHealthSourceUsageSuccess,
			LastObservedAt: usageRows[0].nullText("last_used_at"),
		}, true, nil
	}
	return mapAiHealthHourDetail(statHour, nil), true, nil
}

// loadAiHealthAccountPage mirrors loadAiHealthAccountPage (SQLite variant).
func (d *Deps) loadAiHealthAccountPage(r *http.Request, scope AccessScope, options aiHealthOptions) ([]aiHealthAccount, bool, error) {
	scopeID := scope.scopedID()
	includeSystemAccount := scope.canAccessAll()
	clauses := []string{"accounts.deleted_at IS NULL"}
	params := []any{}
	if options.AccountID != "" {
		clauses = append(clauses, "accounts.id = ?")
		params = append(params, options.AccountID)
	}
	if options.Model != "" {
		clauses = append(clauses, aiHealthModelVisible, `EXISTS (SELECT 1 FROM `+d.businessTable("account_supported_models")+` supported
			WHERE supported.account_id = COALESCE(source_accounts.id, accounts.id)
			AND supported.match_mode = 'exact' AND supported.upstream_model = ?)`)
		params = append(params, rfc3339Millis(d.Now()), options.Model)
	}
	if scopeID != "" {
		clauses = append(clauses, "accounts.system_account_id = ?")
		params = append(params, scopeID)
	}
	if options.Keyword != "" {
		// 作用域条件只在上面追加一次；这里只返回名称包含条件，避免重复绑定。
		filterSQL, filterParams := d.aiHealthAccountNameContainsFilter(options.Keyword)
		clauses = append(clauses, filterSQL)
		params = append(params, filterParams...)
	}
	// M3 域筛选：读自身行 capability_domain（授权实例域恒等于源域，写路径
	// 继承保证），与关键词条件叠加（AND 语义）。
	if options.Domain != "" {
		clauses = append(clauses, capabilityDomainClause("accounts"))
		params = append(params, options.Domain)
	}
	systemAccountExpr := "NULL"
	systemAccountJoin := ""
	if includeSystemAccount {
		systemAccountExpr = "COALESCE(system_accounts.display_name, system_accounts.username, accounts.system_account_id)"
		systemAccountJoin = " LEFT JOIN " + d.businessTable("system_accounts") + ` system_accounts
			ON system_accounts.id = accounts.system_account_id`
	}
	rows, err := d.queryBusiness(r, `
		SELECT
			accounts.id,
			COALESCE(source_accounts.id, accounts.id) AS health_source_id,
			`+systemAccountExpr+` AS system_account_name,
			COALESCE(source_accounts.connection_driver_code, accounts.connection_driver_code, '') AS provider_code,
			accounts.name,
			-- 能力域：行内类型标签与 domain 筛选同源（授权实例域恒等于源域）。
			accounts.capability_domain,
			CASE
				WHEN accounts.authorization_instance_authorization_id IS NOT NULL
					AND (
						authorizations.status <> 'active'
						OR (authorizations.expires_at IS NOT NULL AND authorizations.expires_at <= ?)
					)
				THEN 'disabled'
				WHEN source_accounts.status IN ('pending_test', 'disabled', 'error', 'rate_limited', 'temporary_unavailable', 'quality_isolated')
				THEN source_accounts.status
				ELSE accounts.status
			END AS status,
			accounts.last_health_check_at,
			accounts.last_health_success_at,
			accounts.next_health_check_at,
			-- 后台自动探测总开关（总开关设计 §9 健康监控「手动」标记）：实例行
			-- 跟随来源账户值，来源缺失保留自身行值，存量 NULL 兜底 1。
			COALESCE(source_accounts.background_probe_enabled, accounts.background_probe_enabled, 1) AS background_probe_enabled
		FROM `+d.businessTable("accounts")+` accounts
		LEFT JOIN `+d.businessTable("accounts")+` source_accounts
			ON source_accounts.id = accounts.authorization_instance_source_account_id
			AND source_accounts.deleted_at IS NULL
		LEFT JOIN `+d.businessTable("resource_authorizations")+` authorizations
			ON authorizations.id = accounts.authorization_instance_authorization_id
		`+systemAccountJoin+`
		WHERE `+strings.Join(clauses, " AND ")+`
			AND (
				accounts.authorization_instance_authorization_id IS NULL
				OR authorizations.status IN ('active', 'paused', 'expired')
			)
		ORDER BY
			(accounts.last_used_at IS NULL) ASC,
			accounts.last_used_at DESC,
			accounts.name ASC,
			accounts.id ASC
		LIMIT ? OFFSET ?
	`, flatParams([]any{rfc3339Millis(d.Now())}, params, options.PageSize+1, (options.Page-1)*options.PageSize)...)
	if err != nil {
		return nil, false, err
	}
	pageRows, hasMore := takePageRows(rows, options.PageSize)
	items := make([]aiHealthAccount, 0, len(pageRows))
	for _, row := range pageRows {
		items = append(items, aiHealthAccount{
			ID:                     row.text("id"),
			SourceID:               row.text("health_source_id"),
			SystemAccountName:      row.nullText("system_account_name"),
			ProviderCode:           row.text("provider_code"),
			Name:                   row.text("name"),
			CapabilityDomain:       row.text("capability_domain"),
			Status:                 row.text("status"),
			LastHealthCheckAt:      row.nullText("last_health_check_at"),
			LastHealthSuccessAt:    row.nullText("last_health_success_at"),
			NextHealthCheckAt:      row.nullText("next_health_check_at"),
			BackgroundProbeEnabled: row.text("background_probe_enabled") == "1",
		})
	}
	return items, hasMore, nil
}

func (d *Deps) aiHealthAccountVisible(r *http.Request, scope AccessScope, accountID string) (bool, error) {
	scopeID := scope.scopedID()
	clauses := []string{"accounts.deleted_at IS NULL", "accounts.id = ?"}
	params := []any{accountID}
	if scopeID != "" {
		clauses = append(clauses, "accounts.system_account_id = ?")
		params = append(params, scopeID)
	}
	rows, err := d.queryBusiness(r, `
		SELECT accounts.id
		FROM `+d.businessTable("accounts")+` accounts
		LEFT JOIN `+d.businessTable("resource_authorizations")+` authorizations
			ON authorizations.id = accounts.authorization_instance_authorization_id
		WHERE `+strings.Join(clauses, " AND ")+`
			AND (
				accounts.authorization_instance_authorization_id IS NULL
				OR authorizations.status IN ('active', 'paused', 'expired')
			)
		LIMIT 1
	`, params...)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

// loadAccountHealthRows mirrors loadAccountHealthRows.
func (d *Deps) loadAccountHealthRows(r *http.Request, accountIds []string, hourBuckets []string) ([]Row, error) {
	if len(accountIds) == 0 || len(hourBuckets) == 0 {
		return nil, nil
	}
	rows := []Row{}
	startHour, endHour := hourBucketSpan(hourBuckets)
	for _, chunk := range chunkStrings(accountIds, 900) {
		chunkRows, err := d.queryStats(r, `
			SELECT account_id, stat_hour, status, last_observed_at
			FROM `+d.statsTable("account_health_hourly")+`
			WHERE account_id IN (`+placeholders(len(chunk))+`) AND stat_hour >= ? AND stat_hour <= ?
			ORDER BY account_id ASC, stat_hour ASC
		`, flatParams(idsToAny(chunk), startHour, endHour)...)
		if err != nil {
			return nil, err
		}
		rows = append(rows, chunkRows...)
	}
	return rows, nil
}

// loadAccountUsageSuccessHours 读取当前页账户窗口内的成功用量小时（global /
// account，success_count > 0），仅用于补齐 account_health_hourly 缺失的小时。
// 该聚合不区分 traffic_source，成功用量记录包含真实请求及探针/手动测试等
// 成功流量；查询走 (system_account_id, scope_type, scope_id, stat_hour) 主键
// 前缀范围，不扫描使用记录明细。
func (d *Deps) loadAccountUsageSuccessHours(r *http.Request, accountIds []string, hourBuckets []string) ([]Row, error) {
	if len(accountIds) == 0 || len(hourBuckets) == 0 {
		return nil, nil
	}
	rows := []Row{}
	startHour, endHour := hourBucketSpan(hourBuckets)
	for _, chunk := range chunkStrings(accountIds, 900) {
		chunkRows, err := d.queryStats(r, `
			SELECT scope_id AS account_id, stat_hour
			FROM `+d.statsTable("usage_stats_hourly")+`
			WHERE system_account_id = ? AND scope_type = 'account'
				AND scope_id IN (`+placeholders(len(chunk))+`)
				AND stat_hour >= ? AND stat_hour <= ?
				AND success_count > 0
			ORDER BY scope_id ASC, stat_hour ASC
		`, flatParams(globalStatsSystemAccountID, idsToAny(chunk), startHour, endHour)...)
		if err != nil {
			return nil, err
		}
		rows = append(rows, chunkRows...)
	}
	return rows, nil
}

// aiHealthAccountNameContainsFilter 直读 accounts.name 做包含匹配（账户
// 名称搜索去索引化）：`C` collation 与 pg_trgm 索引同形，ILIKE 提供 ASCII
// 大小写不敏感语义，`%` / `_` / `\` 由 postgresSubstringLikePattern 转义为
// 字面字符。空关键字或超过 128 rune 的关键字保持恒假空集语义。作用域条件
// 由 loadAiHealthAccountPage 统一追加一次，本函数只返回名称条件。
func (d *Deps) aiHealthAccountNameContainsFilter(keyword string) (string, []any) {
	trimmed := strings.TrimSpace(keyword)
	if trimmed == "" || len([]rune(trimmed)) > aiHealthAccountNameMaxLength {
		return "0 = 1", nil
	}
	return `accounts.name COLLATE "C" ILIKE ? ESCAPE '\'`,
		[]any{"%" + postgresSubstringLikePattern(trimmed) + "%"}
}

func timestampValue(value string) int64 {
	if value == "" {
		return -1 << 62
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return -1 << 62
	}
	return parsed.UnixMilli()
}

func aiHealthHourKey(accountID, statHour string) string {
	return accountID + "\x00" + statHour
}

// mapAiHealthList mirrors mapAiHealthList + mapAiHealthAccount.
func mapAiHealthList(page []aiHealthAccount, hasMore bool, options aiHealthOptions, rows []Row, usageSuccessRows []Row, hourBuckets []string) aiHealthListResult {
	rowsByAccountHour := map[string]Row{}
	for _, row := range rows {
		key := aiHealthHourKey(row.text("account_id"), row.text("stat_hour"))
		existing, ok := rowsByAccountHour[key]
		if !ok || timestampValue(row.text("last_observed_at")) >= timestampValue(existing.text("last_observed_at")) {
			rowsByAccountHour[key] = row
		}
	}
	usageSuccessHours := map[string]bool{}
	for _, row := range usageSuccessRows {
		usageSuccessHours[aiHealthHourKey(row.text("account_id"), row.text("stat_hour"))] = true
	}
	items := make([]aiHealthAccountRow, 0, len(page))
	for _, account := range page {
		items = append(items, mapAiHealthAccount(account, hourBuckets, rowsByAccountHour, usageSuccessHours))
	}
	return aiHealthListResult{Items: items, HasMore: hasMore, Page: options.Page, PageSize: options.PageSize}
}

func mapAiHealthAccount(account aiHealthAccount, hourBuckets []string, rowsByAccountHour map[string]Row, usageSuccessHours map[string]bool) aiHealthAccountRow {
	successHours := 0
	failureHours := 0
	hours := make([]aiHealthHourPoint, 0, len(hourBuckets))
	id := account.ID
	if account.AvailabilityStatus != "" {
		id = account.SourceID
	}
	for _, statHour := range hourBuckets {
		key := aiHealthHourKey(id, statHour)
		if row, ok := rowsByAccountHour[key]; ok {
			// 已有健康检查行（最终行）优先，成功/失败均不被成功用量记录覆盖。
			if row.text("status") == "success" {
				successHours++
			} else {
				failureHours++
			}
			hours = append(hours, aiHealthHourPoint{StatHour: statHour, Status: row.text("status"), Source: row.text("source")})
			continue
		}
		if usageSuccessHours[key] {
			successHours++
			hours = append(hours, aiHealthHourPoint{StatHour: statHour, Status: "success"})
			continue
		}
		hours = append(hours, aiHealthHourPoint{StatHour: statHour, Status: "unknown"})
	}
	checkedHours := successHours + failureHours
	latestStatus := "unknown"
	for index := len(hours) - 1; index >= 0; index-- {
		if hours[index].Status != "unknown" {
			latestStatus = hours[index].Status
			break
		}
	}
	row := aiHealthAccountRow{
		ID:                     account.ID,
		AvailabilityStatus:     account.AvailabilityStatus,
		QualityIsolated:        account.QualityIsolated,
		Name:                   account.Name,
		ProviderCode:           account.ProviderCode,
		CapabilityDomain:       account.CapabilityDomain,
		Status:                 account.Status,
		SystemAccountName:      account.SystemAccountName,
		LatestStatus:           latestStatus,
		SuccessHours:           successHours,
		FailureHours:           failureHours,
		UnknownHours:           len(hours) - checkedHours,
		BackgroundProbeEnabled: account.BackgroundProbeEnabled,
		Hours:                  hours,
	}
	if row.UnknownHours < 0 {
		row.UnknownHours = 0
	}
	if checkedHours > 0 {
		rate := float64(int64((float64(successHours)/float64(checkedHours))*10000+0.5)) / 100
		row.HealthRate = &rate
	}
	// 表头三字段（最近检查 / 最近健康成功 / 下次检查）恒取 accounts 业务投影
	// 字段（jobs 探针终态投影与媒体账户 connectivityhealth 臂维护）；J1 读面
	// 退役后无 latest 源，保持非 nil 才赋值的空值语义。
	if account.LastHealthCheckAt != nil {
		row.LastHealthCheckAt = account.LastHealthCheckAt
	}
	if account.LastHealthSuccessAt != nil {
		row.LastHealthSuccessAt = account.LastHealthSuccessAt
	}
	if account.NextHealthCheckAt != nil {
		row.NextHealthCheckAt = account.NextHealthCheckAt
	}
	return row
}

func mapAiHealthHourDetail(statHour string, row *Row) aiHealthHourDetail {
	if row == nil {
		return aiHealthHourDetail{StatHour: statHour, Status: "unknown"}
	}
	detail := aiHealthHourDetail{
		StatHour:       statHour,
		Status:         row.text("status"),
		Source:         aiHealthSourceHealthCheck,
		LastObservedAt: row.nullText("last_observed_at"),
		StatusCode:     row.nullNumber("status_code"),
		ErrorCode:      row.nullText("error_code"),
		ErrorMessage:   row.nullText("error_message"),
	}
	return detail
}

type aiHealthListResult struct {
	Items    []aiHealthAccountRow `json:"items"`
	HasMore  bool                 `json:"hasMore"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"pageSize"`
}

type aiHealthAccount struct {
	SourceID               string  `json:"-"`
	AvailabilityStatus     string  `json:"-"`
	QualityIsolated        *bool   `json:"-"`
	ID                     string  `json:"id"`
	SystemAccountName      *string `json:"-"`
	ProviderCode           string  `json:"-"`
	Name                   string  `json:"-"`
	CapabilityDomain       string  `json:"-"`
	Status                 string  `json:"-"`
	LastHealthCheckAt      *string `json:"-"`
	LastHealthSuccessAt    *string `json:"-"`
	NextHealthCheckAt      *string `json:"-"`
	BackgroundProbeEnabled bool    `json:"-"`
}

type aiHealthAccountRow struct {
	AvailabilityStatus string `json:"availabilityStatus,omitempty"`
	QualityIsolated    *bool  `json:"qualityIsolated,omitempty"`
	ID                 string `json:"id"`
	Name               string `json:"name"`
	ProviderCode       string `json:"providerCode"`
	// CapabilityDomain 回显 accounts.capability_domain 六值（chat/embedding/
	// rerank/video/audio/image），供健康页行内能力域标签；与 domain 筛选同源。
	CapabilityDomain    string   `json:"capabilityDomain"`
	Status              string   `json:"status"`
	SystemAccountName   *string  `json:"systemAccountName,omitempty"`
	LastHealthCheckAt   *string  `json:"lastHealthCheckAt,omitempty"`
	LastHealthSuccessAt *string  `json:"lastHealthSuccessAt,omitempty"`
	NextHealthCheckAt   *string  `json:"nextHealthCheckAt,omitempty"`
	LatestStatus        string   `json:"latestStatus"`
	SuccessHours        int      `json:"successHours"`
	FailureHours        int      `json:"failureHours"`
	UnknownHours        int      `json:"unknownHours"`
	HealthRate          *float64 `json:"healthRate,omitempty"`
	// BackgroundProbeEnabled 回显后台自动探测总开关（总开关设计 §9）：健康页
	// 「手动」标记依据。恒输出。
	BackgroundProbeEnabled bool                `json:"backgroundProbeEnabled"`
	Hours                  []aiHealthHourPoint `json:"hours"`
}

type aiHealthHourPoint struct {
	Source   string `json:"source,omitempty"`
	StatHour string `json:"statHour"`
	Status   string `json:"status"`
}

type aiHealthHourDetail struct {
	StatHour       string  `json:"statHour"`
	Status         string  `json:"status"`
	Source         string  `json:"source,omitempty"`
	LastObservedAt *string `json:"lastObservedAt,omitempty"`
	StatusCode     *int64  `json:"statusCode,omitempty"`
	ErrorCode      *string `json:"errorCode,omitempty"`
	ErrorMessage   *string `json:"errorMessage,omitempty"`
}
