package statreads

import (
	"net/http"
	"strings"
)

// The account rollup may show disabled authorization instances. Model reads
// additionally expose source facts, so require a live grant and source.
const aiHealthModelVisible = `accounts.capability_domain = 'chat' AND (
    (accounts.authorization_instance_authorization_id IS NULL AND accounts.authorization_instance_source_account_id IS NULL)
    OR (source_accounts.id IS NOT NULL AND authorizations.status = 'active'
        AND authorizations.grantee_system_account_id = accounts.system_account_id
        AND (authorizations.expires_at IS NULL OR authorizations.expires_at > ?))
)`

func (d *Deps) aiHealthModelOptions(r *http.Request, scope AccessScope, keyword, domain string) (any, error) {
	const limit = 50
	result := struct {
		Items   []string `json:"items"`
		HasMore bool     `json:"hasMore"`
	}{Items: []string{}}
	if domain != "" && domain != "chat" {
		return result, nil
	}
	clauses := []string{"accounts.deleted_at IS NULL", aiHealthModelVisible, "supported.match_mode = 'exact'"}
	params := []any{rfc3339Millis(d.Now())}
	if scopedID := scope.scopedID(); scopedID != "" {
		clauses = append(clauses, "accounts.system_account_id = ?")
		params = append(params, scopedID)
	}
	if keyword != "" {
		clauses = append(clauses, `supported.upstream_model COLLATE "C" ILIKE ? ESCAPE '\'`)
		params = append(params, "%"+postgresSubstringLikePattern(keyword)+"%")
	}
	rows, err := d.queryBusiness(r, `
		SELECT DISTINCT supported.upstream_model
		FROM `+d.businessTable("accounts")+` accounts
		LEFT JOIN `+d.businessTable("accounts")+` source_accounts
			ON source_accounts.id = accounts.authorization_instance_source_account_id
			AND source_accounts.deleted_at IS NULL
		LEFT JOIN `+d.businessTable("resource_authorizations")+` authorizations
			ON authorizations.id = accounts.authorization_instance_authorization_id
		JOIN `+d.businessTable("account_supported_models")+` supported
			ON supported.account_id = COALESCE(source_accounts.id, accounts.id)
		WHERE `+strings.Join(clauses, " AND ")+`
		ORDER BY supported.upstream_model LIMIT ?`, append(params, limit+1)...)
	if err != nil {
		return nil, err
	}
	page, more := takePageRows(rows, limit)
	result.HasMore = more
	for _, row := range page {
		result.Items = append(result.Items, row.text("upstream_model"))
	}
	return result, nil
}

func (d *Deps) aiHealthModelList(r *http.Request, options aiHealthOptions, page []aiHealthAccount, hasMore bool, hours []string) (any, error) {
	if len(page) == 0 {
		return mapAiHealthList(page, hasMore, options, nil, nil, hours), nil
	}
	ids := make([]string, 0, len(page))
	for _, item := range page {
		ids = append(ids, item.SourceID)
	}
	// Only current-revision availability participates. A disabled quality
	// schedule may still have a standing penalty, independent of availability.
	states, err := d.queryBusiness(r, `
		SELECT src.id,
			CASE WHEN bool_or(h.status = 'normal') AND bool_or(h.status = 'isolated') THEN 'partial'
				WHEN bool_or(h.status = 'normal') THEN 'normal'
				WHEN bool_or(h.status = 'isolated') THEN 'isolated'
				ELSE 'unverified' END AS availability,
			EXISTS (SELECT 1 FROM `+d.businessTable("model_quality_targets")+` q
				WHERE q.account_id = src.id AND q.model = ? AND q.enforced = 1) AS quality_isolated
		FROM `+d.businessTable("accounts")+` src
		LEFT JOIN `+d.businessTable("account_model_health_states")+` h
			ON h.account_id = src.id AND h.client_model = ? AND h.config_revision = src.config_revision
		WHERE src.id IN (`+placeholders(len(ids))+`) GROUP BY src.id`,
		flatParams(options.Model, options.Model, ids)...)
	if err != nil {
		return nil, err
	}
	bySource := make(map[string]Row, len(states))
	for _, state := range states {
		bySource[state.text("id")] = state
	}
	start, end := hourBucketSpan(hours)
	rows, err := d.aiHealthModelHours(r, ids, options.Model, start, end, false)
	if err != nil {
		return nil, err
	}
	checks, successes := map[string]string{}, map[string]string{}
	for _, row := range rows {
		id := row.text("account_id")
		if stamp := row.text("last_checked_at"); stamp > checks[id] {
			checks[id] = stamp
		}
		if stamp := row.text("last_success_at"); stamp > successes[id] {
			successes[id] = stamp
		}
	}
	for i := range page {
		account := &page[i]
		state := bySource[account.SourceID]
		account.AvailabilityStatus = state.text("availability")
		quality := state.boolLike("quality_isolated")
		account.QualityIsolated = &quality
		account.LastHealthCheckAt, account.LastHealthSuccessAt, account.NextHealthCheckAt = nil, nil, nil
		if at := checks[account.SourceID]; at != "" {
			account.LastHealthCheckAt = &at
		}
		if at := successes[account.SourceID]; at != "" {
			account.LastHealthSuccessAt = &at
		}
	}
	return mapAiHealthList(page, hasMore, options, rows, nil, hours), nil
}

// Both reads rank the same precise paths. A valid check always wins over
// business success, including later successful requests on a different path.
func (d *Deps) aiHealthModelHours(r *http.Request, ids []string, model, start, end string, detail bool) ([]Row, error) {
	extra := ""
	if detail {
		extra = ", reason_code AS error_code, reason AS error_message"
	}
	return d.queryBusiness(r, `
		SELECT DISTINCT ON (account_id, stat_hour) account_id, stat_hour,
			COALESCE(check_status, 'success') AS status,
			CASE WHEN check_status IS NULL THEN 'usage_success' ELSE 'health_check' END AS source,
			COALESCE(last_checked_at, last_success_at) AS last_observed_at,
			last_checked_at, max(last_success_at) OVER (PARTITION BY account_id, stat_hour) AS last_success_at
			`+extra+`
		FROM `+d.businessTable("account_model_health_hourly")+`
		WHERE account_id IN (`+placeholders(len(ids))+`) AND client_model = ? AND stat_hour BETWEEN ? AND ?
		ORDER BY account_id, stat_hour, last_checked_at DESC NULLS LAST,
			check_status, last_observed_at DESC, client_endpoint_family, final_upstream_model, upstream_endpoint_mode`,
		flatParams(ids, model, start, end)...)
}

func (d *Deps) aiHealthModelDetail(r *http.Request, scope AccessScope, id, model, hour string) (any, bool, error) {
	page, _, err := d.loadAiHealthAccountPage(r, scope, aiHealthOptions{AccountID: id, Model: model, Page: 1, PageSize: 1})
	if err != nil || len(page) == 0 {
		return nil, false, err
	}
	rows, err := d.aiHealthModelHours(r, []string{page[0].SourceID}, model, hour, hour, true)
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return mapAiHealthHourDetail(hour, nil), true, nil
	}
	detail := mapAiHealthHourDetail(hour, &rows[0])
	detail.Source = rows[0].text("source")
	return detail, true, nil
}
