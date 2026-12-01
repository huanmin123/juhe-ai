package circuitstore

// 投影 LoadItems 的 stats 库与业务库辅助读面：对照归档 Node
//   - storage/account-management-list-usage.repository.ts（today/authorization total）
//   - storage/request-quota-checker.ts + storage/request-quota-limits.ts（quota 成本与超限）
//   - storage/account-balance.repository.ts loadAccountBalanceSnapshotRecordsByAccountIdsAsync /
//     accountBalanceSnapshotMatchesConfiguration + accountBalanceSnapshotForList
//   - storage/account-api-key-runtime-state.repository.ts loadAccountApiKeyRuntimeSummariesByAccountIdsAsync
//   - storage/account-circuit-control-plane.repository.ts listAccountCircuitIncidentsByRuntimeKeysInClient
//   - modules/gateway/runtime/account-circuit-control-plane-bridge.ts publicAccountCircuitSummariesFromIncidents

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/accountops"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountidentity"
)

// ---- 通用 helpers ----

// numberValue 对齐 Node numberValue（数值容错 + 默认 0）。
func numberValue(value any, fallback ...int) float64 {
	defaultValue := 0
	if len(fallback) > 0 {
		defaultValue = fallback[0]
	}
	switch typed := value.(type) {
	case nil:
		return float64(defaultValue)
	case int64:
		return float64(typed)
	case int:
		return float64(typed)
	case float64:
		return typed
	case float32:
		return float64(typed)
	case []byte:
		return numberValue(string(typed), fallback...)
	case string:
		parsed, ok := finiteNumber(strings.TrimSpace(typed))
		if !ok {
			return float64(defaultValue)
		}
		return parsed
	}
	return float64(defaultValue)
}

// nullInt64Number 先解包 sql.NullInt64 再数值化：Valid=true 透传真实行值，
// NULL（Valid=false）落 fallback。numberValue 的 any switch 不识别 NullInt64
// 结构体，直接传入会把非 NULL 行值静默回退为默认（BUG-0294/A4 根因）。
func nullInt64Number(value sql.NullInt64, fallback int) float64 {
	if !value.Valid {
		return float64(fallback)
	}
	return float64(value.Int64)
}

func finiteNumber(text string) (float64, bool) {
	if text == "" {
		return 0, false
	}
	var parsed float64
	if _, err := fmt.Sscanf(text, "%g", &parsed); err != nil {
		return 0, false
	}
	return parsed, true
}

// booleanValue 对齐 Node booleanValue：原生 bool（PostgreSQL boolean 列经
// driver 返回，如 proxy_profiles.enabled）直接取值；其余走 numberValue 数值化
// 后判 ==1（SQLite INTEGER 0/1 与字符串形态）。
func booleanValue(value any) bool {
	if typed, ok := value.(bool); ok {
		return typed
	}
	return numberValue(value) == 1
}

func coalesceAny(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func convertScanError(err error) error { return err }

// timeParamText 返回与方言匹配的时间绑定（PG timestamptz 用 time.Time，
// SQLite 用 RFC3339Nano 文本）。
func timeParamText(t time.Time) any {
	return t
}

func sha256HexShort(input string, length int) string {
	digest := sha256.Sum256([]byte(input))
	return hex.EncodeToString(digest[:])[:length]
}

// ---- usage 汇总（account-management-list-usage.repository.ts）----

type usageValue struct {
	RequestCount float64
	TotalTokens  float64
	TotalCost    float64
	LastUsedAt   string
}

type usageScope struct {
	rowKey          string
	systemAccountID string
	scopeType       string
	scopeID         string
}

// loadUsageSummaries 对齐 hydrateAccountManagementStatusSeedsDirect 的
// todayUsage + authorizationTotal 双查询。
func (l *ProjectionItemLoader) loadUsageSummaries(ctx context.Context, rows []managementRow, now time.Time, timezone *time.Location) (map[string]usageValue, map[string]usageValue, error) {
	todayScopes := make([]usageScope, 0, len(rows))
	authorizedScopes := make([]usageScope, 0, len(rows))
	for i := range rows {
		row := rows[i]
		if isAuthorizedRow(row) {
			scope := usageScope{rowKey: row.id, systemAccountID: row.systemAccountID, scopeType: "account_authorization", scopeID: row.authorizationID.String}
			todayScopes = append(todayScopes, scope)
			authorizedScopes = append(authorizedScopes, scope)
			continue
		}
		todayScopes = append(todayScopes, usageScope{rowKey: row.id, systemAccountID: row.systemAccountID, scopeType: "account", scopeID: row.id})
	}
	today, err := l.loadUsage(ctx, todayScopes, usageStatDate(now, timezone))
	if err != nil {
		return nil, nil, err
	}
	totals, err := l.loadUsage(ctx, authorizedScopes, "")
	if err != nil {
		return nil, nil, err
	}
	return today, totals, nil
}

func (l *ProjectionItemLoader) statsTable(name string) string {
	return "juhe_stats." + name
}

// loadUsage 对齐 loadAccountManagementListUsageAsync（VALUES joined 查询，
// statDate 空串读 usage_stats_totals）。成本列读 success_cost_usd：与配额
// 执法口径一致（失败尝试成本只留在 total_cost_usd 供账号成本观测）。
func (l *ProjectionItemLoader) loadUsage(ctx context.Context, scopes []usageScope, statDate string) (map[string]usageValue, error) {
	output := map[string]usageValue{}
	unique := make([]usageScope, 0, len(scopes))
	seen := map[string]struct{}{}
	for _, scope := range scopes {
		if scope.rowKey == "" || scope.systemAccountID == "" || scope.scopeID == "" {
			continue
		}
		key := scope.rowKey + "\x00" + scope.systemAccountID + "\x00" + scope.scopeType + "\x00" + scope.scopeID
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, scope)
	}
	if len(unique) == 0 {
		return output, nil
	}
	table := l.statsTable("usage_stats_daily")
	if statDate == "" {
		table = l.statsTable("usage_stats_totals")
	}
	requestedRows := make([]string, len(unique))
	args := make([]any, 0, len(unique)*4+1)
	for index, scope := range unique {
		requestedRows[index] = "(?, ?, ?, ?)"
		args = append(args, scope.rowKey, scope.systemAccountID, scope.scopeType, scope.scopeID)
	}
	query := `
    WITH requested(row_key, system_account_id, scope_type, scope_id) AS (
      VALUES ` + strings.Join(requestedRows, ", ") + `
    )
    SELECT
      requested.row_key,
      COALESCE(usage_rows.request_count, 0) AS request_count,
      COALESCE(usage_rows.input_tokens, 0) + COALESCE(usage_rows.output_tokens, 0) AS total_tokens,
      COALESCE(usage_rows.success_cost_usd, 0) AS total_cost,
      usage_rows.last_used_at
    FROM requested
    LEFT JOIN ` + table + ` usage_rows
      ON usage_rows.system_account_id = requested.system_account_id
      AND usage_rows.scope_type = requested.scope_type
      AND usage_rows.scope_id = requested.scope_id`
	if statDate != "" {
		query += ` AND usage_rows.stat_date = ?`
		args = append(args, statDate)
	}
	rows, err := l.statsDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			rowKey   string
			requests any
			tokens   any
			cost     any
			lastUsed sql.NullString
		)
		if err := rows.Scan(&rowKey, &requests, &tokens, &cost, &lastUsed); err != nil {
			return nil, err
		}
		value := usageValue{
			RequestCount: numberValue(requests),
			TotalTokens:  numberValue(tokens),
			TotalCost:    numberValue(cost),
		}
		if lastUsed.Valid {
			value.LastUsedAt = lastUsed.String
		}
		output[rowKey] = value
	}
	return output, rows.Err()
}

// usageStatDate/WeekKey/MonthKey 对齐 usage-stats-helpers（jobs 侧独立实现，
// 与 statsagg/timekeys.go 同算法）。
func usageStatDate(now time.Time, timezone *time.Location) string {
	zoned := now.In(timezone)
	return fmt.Sprintf("%04d-%02d-%02d", zoned.Year(), int(zoned.Month()), zoned.Day())
}

func usageWeekKey(now time.Time, timezone *time.Location) string {
	zoned := now.In(timezone)
	weekday := time.Date(zoned.Year(), zoned.Month(), zoned.Day(), 12, 0, 0, 0, time.UTC).Weekday()
	daysSinceMonday := (int(weekday) + 6) % 7
	weekStart := time.Date(zoned.Year(), zoned.Month(), zoned.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -daysSinceMonday)
	return fmt.Sprintf("%04d-%02d-%02d", weekStart.Year(), int(weekStart.Month()), weekStart.Day())
}

func usageMonthKey(now time.Time, timezone *time.Location) string {
	zoned := now.In(timezone)
	return fmt.Sprintf("%04d-%02d", zoned.Year(), int(zoned.Month()))
}

// ---- balance snapshot（account-balance.repository.ts）----

type balanceSnapshotRecord struct {
	snapshot         map[string]any
	snapshotRevision float64
	nextRefreshAfter string
	updatedAt        string
}

// millisISOLayout 是毫秒精度 RFC3339 UTC 文本（"2006-01-02T15:04:05.000Z"
// 形态，Go 对 UTC 输出 "Z"），与 Node 侧写入的 nextRefreshAt 文本同构。
const millisISOLayout = "2006-01-02T15:04:05.000Z07:00"

// timestamptzMillisText 把 timestamptz 读值归一为 RFC3339 毫秒 UTC 文本，
// NULL/零值输出空串。直接把 timestamptz 扫入 string 时 pgx 按会话时区渲染
// （实测 "2026-10-24T12:00:00.123456+08:00" 形态，随连接 TZ 漂移；服务器端
// ::text 则是空格形态，两者都不是稳定契约）。归一后与
// accounts.balance_query_next_refresh_at（text 列，Node 侧 RFC3339 毫秒
// 文本）同构，下游 balanceSnapshotMatchesConfiguration 的 rfc3339Millis
// 毫秒比较不再依赖驱动渲染形态与 session 时区（W24②）。
func timestamptzMillisText(value sql.NullTime) string {
	if !value.Valid || value.Time.IsZero() {
		return ""
	}
	return value.Time.UTC().Format(millisISOLayout)
}

// loadBalanceSnapshotRecords 对齐 loadAccountBalanceSnapshotRecordsByAccountIdsAsync
// （juhe_stats.account_usage_snapshots kind='relay_balance'）。
func (l *ProjectionItemLoader) loadBalanceSnapshotRecords(ctx context.Context, accountIDs []string) (map[string]*balanceSnapshotRecord, error) {
	output := map[string]*balanceSnapshotRecord{}
	if len(accountIDs) == 0 {
		return output, nil
	}
	query := `
      SELECT account_id, snapshot_json, next_refresh_after, updated_at
      FROM ` + l.statsTable("account_usage_snapshots") + `
      WHERE kind = 'relay_balance' AND account_id IN (` + placeholdersFor(len(accountIDs)) + `)`
	args := make([]any, 0, len(accountIDs))
	for _, id := range accountIDs {
		args = append(args, id)
	}
	rows, err := l.statsDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var accountID string
		var snapshotJSON string
		var nextRefreshAfter sql.NullTime
		var updatedAt sql.NullTime
		if err := rows.Scan(&accountID, &snapshotJSON, &nextRefreshAfter, &updatedAt); err != nil {
			return nil, err
		}
		var snapshot map[string]any
		if err := json.Unmarshal([]byte(snapshotJSON), &snapshot); err != nil {
			return nil, fmt.Errorf("余额快照 snapshot_json 解析失败: %w", err)
		}
		record := &balanceSnapshotRecord{
			snapshot:         snapshot,
			nextRefreshAfter: timestamptzMillisText(nextRefreshAfter),
			updatedAt:        timestamptzMillisText(updatedAt),
		}
		if revision, ok := snapshot["configRevision"].(float64); ok {
			record.snapshotRevision = revision
		}
		output[accountID] = record
	}
	return output, rows.Err()
}

// balanceSnapshotMatchesConfiguration 对齐 accountBalanceSnapshotMatchesConfiguration
// （configRevision 相等 + nextRefreshAt/nextRefreshAfter 毫秒相等）。
func balanceSnapshotMatchesConfiguration(nextRefreshAt string, configRevision float64, record *balanceSnapshotRecord) bool {
	if record == nil {
		return false
	}
	if record.snapshotRevision != 0 && record.snapshotRevision != configRevision {
		return false
	}
	if nextRefreshAt == "" || record.nextRefreshAfter == "" {
		return nextRefreshAt == "" && record.nextRefreshAfter == ""
	}
	configured, okConfigured := rfc3339Millis(nextRefreshAt)
	persisted, okPersisted := rfc3339Millis(record.nextRefreshAfter)
	return okConfigured && okPersisted && configured == persisted
}

// balanceForListPayload 对齐 accountBalanceSnapshotForList（去 keyBalances）。
func balanceForListPayload(snapshot map[string]any) map[string]any {
	payload := make(map[string]any, len(snapshot))
	for key, value := range snapshot {
		if key == "keyBalances" {
			continue
		}
		payload[key] = value
	}
	return payload
}

// ---- apiKeyRuntime 汇总（account-api-key-runtime-state.repository.ts）----

type apiKeyRuntimeSummary struct {
	Total                int
	Active               int
	TemporaryUnavailable int
	RateLimited          int
	Error                int
	Disabled             int
	Unavailable          int
	AllUnavailable       bool
	NextProbeAt          string
	LastFailureAt        string
	LastErrorCode        string
	LastErrorMessage     string
	LastTraceID          string
}

// publicPayload 对齐 publicAccountApiKeyRuntimeSummary。
func (s *apiKeyRuntimeSummary) publicPayload() map[string]any {
	payload := map[string]any{
		"total":                s.Total,
		"active":               s.Active,
		"temporaryUnavailable": s.TemporaryUnavailable,
		"rateLimited":          s.RateLimited,
		"error":                s.Error,
		"disabled":             s.Disabled,
		"unavailable":          s.Unavailable,
		"allUnavailable":       s.AllUnavailable,
	}
	if s.NextProbeAt != "" {
		payload["nextProbeAt"] = s.NextProbeAt
	}
	if s.LastFailureAt != "" {
		payload["lastFailureAt"] = s.LastFailureAt
		payload["lastErrorCode"] = s.LastErrorCode
		payload["lastErrorMessage"] = s.LastErrorMessage
		payload["lastTraceId"] = s.LastTraceID
	}
	return payload
}

// loadAPIKeyRuntimeSummaries 对齐 loadAccountApiKeyRuntimeSummariesByAccountIdsAsync：
// 解密凭据 → key 池隔离（api_key 类型 + 支持供应商 + key>1）→ 按 fingerprint
// 对齐运行态 → 公共汇总。
func (l *ProjectionItemLoader) loadAPIKeyRuntimeSummaries(ctx context.Context, accountIDs []string) (map[string]*apiKeyRuntimeSummary, error) {
	output := map[string]*apiKeyRuntimeSummary{}
	ids, err := normalizedIDList(accountIDs)
	if err != nil || len(ids) == 0 {
		return output, err
	}
	for _, accountID := range ids {
		var (
			credentialsEncrypted string
			providerCode         string
			protocolCode         string
			protocolVersion      string
		)
		// revision 38（设计 §9.11）：protocol 两列退役，由连接 registry surface
		// 派生（实例投影到来源账户连接）；revision 39 起 account_type 列已 DROP
		// （账户只剩 API Key 一种形态，PLAN-20261130T030430596Z）。
		err := l.db.QueryRowContext(ctx, `
        SELECT a.credentials_encrypted, COALESCE(src.vendor_code, a.vendor_code, ''),
          `+accountidentity.ProtocolCodeSQL(accountidentity.EffectiveAccountIDSQL("a"))+` AS protocol_code,
          `+accountidentity.ProtocolVersionSQL(accountidentity.EffectiveAccountIDSQL("a"))+` AS protocol_version
        FROM `+l.table("accounts")+` a
        LEFT JOIN `+l.table("accounts")+` src ON src.id = a.authorization_instance_source_account_id AND src.deleted_at IS NULL
        WHERE a.id = ? AND a.deleted_at IS NULL`, accountID).Scan(
			&credentialsEncrypted, &providerCode, &protocolCode, &protocolVersion)
		if err != nil {
			if err == sql.ErrNoRows {
				continue
			}
			return nil, err
		}
		credentials, err := l.credentials.DecryptCredentials(credentialsEncrypted)
		if err != nil {
			// Node decryptJson 失败 continue（该账户无汇总）。
			continue
		}
		if !apiKeyPoolIsolationEnabled(l.credentials, providerCode, protocolCode, protocolVersion, credentials) {
			continue
		}
		entries := l.credentials.AccountAPIKeyEntries(credentials)
		if len(entries) < 2 {
			continue
		}
		fingerprints := make([]string, 0, len(entries))
		for _, entry := range entries {
			fingerprints = append(fingerprints, entry.Fingerprint)
		}
		states, err := l.loadAPIKeyRuntimeStates(ctx, fingerprints)
		if err != nil {
			return nil, err
		}
		summary := &apiKeyRuntimeSummary{Total: len(entries)}
		var latestFailure *apiKeyRuntimeStateRow
		for _, entry := range entries {
			state, found := states[entry.Fingerprint]
			if !found || state.status == "active" {
				summary.Active++
				continue
			}
			summary.Unavailable++
			switch state.status {
			case "temporary_unavailable":
				summary.TemporaryUnavailable++
			case "rate_limited":
				summary.RateLimited++
			case "error":
				summary.Error++
			case "disabled":
				summary.Disabled++
			}
			if state.nextProbeAt != "" && apiKeyRuntimeProbeCandidateStatus(state.status) &&
				(summary.NextProbeAt == "" || state.nextProbeAt < summary.NextProbeAt) {
				summary.NextProbeAt = state.nextProbeAt
			}
			if state.lastFailureAt != "" && (latestFailure == nil ||
				state.lastFailureAt > latestFailure.lastFailureAt ||
				(state.lastFailureAt == latestFailure.lastFailureAt && entry.Index < latestFailure.index)) {
				copied := state
				copied.index = entry.Index
				latestFailure = &copied
			}
		}
		summary.AllUnavailable = summary.Unavailable == summary.Total
		if latestFailure != nil {
			summary.LastFailureAt = latestFailure.lastFailureAt
			summary.LastErrorCode = latestFailure.lastErrorCode
			summary.LastErrorMessage = latestFailure.lastErrorMessage
			summary.LastTraceID = latestFailure.lastTraceID
		}
		output[accountID] = summary
	}
	return output, nil
}

type apiKeyRuntimeStateRow struct {
	status           string
	nextProbeAt      string
	lastFailureAt    string
	lastErrorCode    string
	lastErrorMessage string
	lastTraceID      string
	index            int
}

func (l *ProjectionItemLoader) loadAPIKeyRuntimeStates(ctx context.Context, fingerprints []string) (map[string]apiKeyRuntimeStateRow, error) {
	states := map[string]apiKeyRuntimeStateRow{}
	if len(fingerprints) == 0 {
		return states, nil
	}
	query := `
      SELECT key_fingerprint, status, next_probe_at, last_failure_at, last_error_code, last_error_message, last_trace_id
      FROM ` + l.table("account_api_key_runtime_states") + `
      WHERE key_fingerprint IN (` + placeholdersFor(len(fingerprints)) + `)`
	args := make([]any, 0, len(fingerprints))
	for _, fingerprint := range fingerprints {
		args = append(args, fingerprint)
	}
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			fingerprint      string
			status           sql.NullString
			nextProbe        sql.NullString
			lastFailure      sql.NullString
			lastErrorCode    sql.NullString
			lastErrorMessage sql.NullString
			lastTraceID      sql.NullString
		)
		if err := rows.Scan(&fingerprint, &status, &nextProbe, &lastFailure, &lastErrorCode, &lastErrorMessage, &lastTraceID); err != nil {
			return nil, err
		}
		states[fingerprint] = apiKeyRuntimeStateRow{
			status:           status.String,
			nextProbeAt:      nextProbe.String,
			lastFailureAt:    lastFailure.String,
			lastErrorCode:    lastErrorCode.String,
			lastErrorMessage: lastErrorMessage.String,
			lastTraceID:      lastTraceID.String,
		}
	}
	return states, rows.Err()
}

// apiKeyRuntimeProbeCandidateStatus 对齐 isAccountApiKeyRuntimeProbeCandidateStatus。
func apiKeyRuntimeProbeCandidateStatus(status string) bool {
	switch status {
	case "temporary_unavailable", "rate_limited", "error":
		return true
	}
	return false
}

// apiKeyPoolIsolationEnabled 对齐 isAccountApiKeyPoolIsolationEnabled（含
// provider 支持面：gpt/xai/deepseek/glm/gemini/anthropic/moonshot 或 anthropic
// v1 协议）。账户只剩 API Key 一种形态，accountType 谓词随类型维度退场
// （PLAN-20261130T030430596Z）。
func apiKeyPoolIsolationEnabled(codec CredentialCodec, providerCode, protocolCode, protocolVersion string, credentials map[string]any) bool {
	if len(codec.AccountAPIKeyEntries(credentials)) <= 1 {
		return false
	}
	normalizedProvider := normalizeProviderToken(providerCode)
	// 通用中转账户（vendor=generic）不自动启用厂商专属 Key 池能力（计划 §6.4）。
	if normalizedProvider == "generic" {
		return false
	}
	switch normalizedProvider {
	case "gpt", "xai", "deepseek", "glm", "gemini", "anthropic", "moonshot":
		return true
	}
	if normalizeProviderToken(protocolCode) == "anthropic" && normalizeProviderToken(protocolVersion) == "v1" {
		return true
	}
	return false
}

func normalizeProviderToken(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// ---- circuit incidents → 公共摘要（control-plane repository + bridge reducer）----

type publicCircuitSummary struct {
	Status      string
	Reason      string
	Since       string
	NextCheckAt string
}

type circuitIncidentRecord struct {
	accountRuntimeKey  string
	state              string
	lastFailureClass   string
	updatedAtMS        int64
	nextTransitionAtMS *int64
}

// loadCircuitSummaries 对齐 loadProjectedAccountListItems 的 loadCircuitSummaries：
// listAccountCircuitIncidentsByRuntimeKeysInClient + publicAccountCircuitSummariesFromIncidents。
func (l *ProjectionItemLoader) loadCircuitSummaries(ctx context.Context, runtimeKeys []string, now time.Time) (map[string]publicCircuitSummary, error) {
	output := map[string]publicCircuitSummary{}
	keys, err := normalizedIDList(runtimeKeys)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return output, nil
	}
	if len(keys) > 100 {
		return nil, fmt.Errorf("账户 circuit 摘要单次最多查询 100 个运行态键")
	}
	incidents, err := l.listCircuitIncidents(ctx, keys, now)
	if err != nil {
		return nil, err
	}
	grouped := map[string][]circuitIncidentRecord{}
	for _, incident := range incidents {
		grouped[incident.accountRuntimeKey] = append(grouped[incident.accountRuntimeKey], incident)
	}
	for _, key := range keys {
		output[key] = publicCircuitSummaryOf(grouped[key])
	}
	return output, nil
}

func (l *ProjectionItemLoader) listCircuitIncidents(ctx context.Context, keys []string, now time.Time) ([]circuitIncidentRecord, error) {
	query := `
    SELECT circuit_incident.account_runtime_key, circuit_incident.state,
      circuit_incident.last_failure_class, circuit_incident.updated_at_ms,
      circuit_incident.next_transition_at_ms
    FROM ` + l.table("account_circuit_incidents") + ` circuit_incident
    WHERE circuit_incident.account_runtime_key IN (` + placeholdersFor(len(keys)) + `)
      AND circuit_incident.state <> 'CLOSED'
      AND circuit_incident.dispatch_revision = (
        SELECT current_account.dispatch_revision
        FROM ` + l.table("accounts") + ` current_account
        WHERE current_account.id = circuit_incident.account_id
          AND current_account.deleted_at IS NULL
      )
    ORDER BY circuit_incident.account_runtime_key ASC, circuit_incident.updated_at_ms ASC, circuit_incident.circuit_scope_key ASC`
	args := make([]any, 0, len(keys))
	for _, key := range keys {
		args = append(args, key)
	}
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	incidents := []circuitIncidentRecord{}
	for rows.Next() {
		var (
			record           circuitIncidentRecord
			lastFailureClass sql.NullString
			nextTransitionAt sql.NullInt64
		)
		if err := rows.Scan(&record.accountRuntimeKey, &record.state, &lastFailureClass, &record.updatedAtMS, &nextTransitionAt); err != nil {
			return nil, err
		}
		record.lastFailureClass = lastFailureClass.String
		if nextTransitionAt.Valid {
			value := nextTransitionAt.Int64
			record.nextTransitionAtMS = &value
		}
		incidents = append(incidents, record)
	}
	return incidents, rows.Err()
}

// publicCircuitSummaryOf 对齐 publicAccountCircuitSummary：按 state 优先级
// （OPEN/PERSISTING/SHADOWED_BY_PERSISTENT > HALF_OPEN/SUSPECT > RECOVERING
// > 其他）取最高、同优先级取 updatedAt 最早的一条，nextCheckAt 取全部
// incidents 最早 next_transition_at_ms。
func publicCircuitSummaryOf(incidents []circuitIncidentRecord) publicCircuitSummary {
	if len(incidents) == 0 {
		return publicCircuitSummary{Status: "normal"}
	}
	incidentPriority := func(state string) int {
		switch state {
		case "OPEN", "PERSISTING", "SHADOWED_BY_PERSISTENT":
			return 3
		case "HALF_OPEN", "SUSPECT":
			return 2
		case "RECOVERING":
			return 1
		}
		return 0
	}
	selected := incidents[0]
	for _, incident := range incidents[1:] {
		left, right := incidentPriority(incident.state), incidentPriority(selected.state)
		if left > right || (left == right && incident.updatedAtMS < selected.updatedAtMS) {
			selected = incident
		}
	}
	status := "verifying"
	switch selected.state {
	case "OPEN", "PERSISTING", "SHADOWED_BY_PERSISTENT":
		status = "avoided"
	case "RECOVERING":
		status = "recovering"
	}
	summary := publicCircuitSummary{
		Status: status,
		Reason: selected.lastFailureClass,
		Since:  millisToISO(selected.updatedAtMS),
	}
	var nextCheckMS *int64
	for _, incident := range incidents {
		if incident.nextTransitionAtMS == nil {
			continue
		}
		if nextCheckMS == nil || *incident.nextTransitionAtMS < *nextCheckMS {
			copied := *incident.nextTransitionAtMS
			nextCheckMS = &copied
		}
	}
	if nextCheckMS != nil {
		summary.NextCheckAt = millisToISO(*nextCheckMS)
	}
	return summary
}

func millisToISO(value int64) string {
	if value <= 0 {
		return ""
	}
	return time.UnixMilli(value).UTC().Format(millisISOLayout)
}

var _ = accountops.ParseScheduleJSON
