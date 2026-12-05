// Package statsprefix 维护账户维度任意日期范围读取所需的滚动累计前缀。
//
// 设计边界：
//   - usage_scope_daily_prefix 每个 scope 在保留窗口内每天一行，值是从窗口
//     最早日之前的隐含基线开始的累计量，不是 lifetime 总量。
//   - 任意范围 [s,e] 的可加指标为 P(e)-P(s-1)；调用方必须先做 31 天钳制，
//     并保证 P(s-1) 落在保留窗口内。
//   - last_used_at 存截至该日的累计 MAX（UTC RFC3339 串，字典序即时间序）；
//     范围读面用“P(e).last_used_at 非空且 P(e) > P(s-1)”判断范围内是否发生
//     过使用，不能做减法，也不能拿本地日历日字符串与 UTC 时间串比较。
//   - 写入只覆盖账户用量与授权范围读面实际消费的 scope；不要无界扩展到
//     model/endpoint 等高基数维度。
package statsprefix

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/sqldialect"
)

const (
	// TableName 是累计前缀表名（juhe_stats schema 内）。
	TableName = "usage_scope_daily_prefix"
	// DirtyTableName 是前缀脏范围表名。
	DirtyTableName = "usage_scope_daily_prefix_dirty"
	// RetentionDays 覆盖 31 天范围 + start-1 + 跨日任务边界余量。
	RetentionDays = 35
	// WindowDays 是保留窗口的日历跨度（35 天含首尾）。
	WindowDays = RetentionDays - 1
)

// ScopeTypes 是前缀唯一允许的 scope 白名单。新增范围读面必须同步这里、
// 脏标记、保留和测试，避免高基数维度无界写入。
var ScopeTypes = []string{
	"system_account",
	"account",
	"caller_account",
	"account_authorization",
	"account_authorization_team",
	"group_authorization",
	"group_authorization_team",
}

// IsScopeType 判断 scope 是否属于前缀白名单。
func IsScopeType(scopeType string) bool {
	for _, allowed := range ScopeTypes {
		if scopeType == allowed {
			return true
		}
	}
	return false
}

// Metrics 是前缀承载的可加指标 + 最近使用时间。
// 所有计数/成本统一用 float64，与 statreads/authz 现有聚合行扫描类型一致。
type Metrics struct {
	RequestCount       float64
	InputTokens        float64
	OutputTokens       float64
	CacheReadTokens    float64
	CacheReadCostUSD   float64
	CacheWriteTokens   float64
	CacheWrite1hTokens float64
	CacheWriteCostUSD  float64
	ThinkingTokens     float64
	InputImageTokens   float64
	OutputImageTokens  float64
	InputAudioTokens   float64
	OutputAudioTokens  float64
	TTSInputChars      float64
	AudioInputSeconds  float64
	OutputVideoSeconds float64
	TotalCostUSD       float64
	LastUsedAt         sql.NullString
}

// Scope 是前缀行所属的三元键。
type Scope struct {
	SystemAccountID string
	ScopeType       string
	ScopeID         string
}

// Row 是单日前缀行。
type Row struct {
	StatDate string
	Metrics  Metrics
}

// DirtyScope 是待刷新脏范围。
type DirtyScope struct {
	Scope
	MinChangedDate string
	Generation     int64
	FirstDirtyAt   string
}

// DB 是 *sql.DB / *sql.Tx 的公共查询执行面。
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store 提供前缀全量补、增量刷新、carry-forward、完整性与回填能力。
type Store struct {
	DB          DB
	PrefixTable string
	DirtyTable  string
	DailyTable  string
	Bind        func(string) string
}

// NewStore 使用 juhe_stats 下的默认表名构造 Store。
func NewStore(db DB) *Store {
	return &Store{
		DB:          db,
		PrefixTable: "juhe_stats." + TableName,
		DirtyTable:  "juhe_stats." + DirtyTableName,
		DailyTable:  "juhe_stats.usage_stats_daily",
		Bind:        sqldialect.BindSQL,
	}
}

func (s *Store) bind(query string) string {
	if s.Bind == nil {
		return sqldialect.BindSQL(query)
	}
	return s.Bind(query)
}

var metricColumns = []string{
	"request_count",
	"input_tokens",
	"output_tokens",
	"cache_read_tokens",
	"cache_read_cost_usd",
	"cache_write_tokens",
	"cache_write_1h_tokens",
	"cache_write_cost_usd",
	"thinking_tokens",
	"input_image_tokens",
	"output_image_tokens",
	"input_audio_tokens",
	"output_audio_tokens",
	"tts_input_chars",
	"audio_input_seconds",
	"output_video_seconds",
	"total_cost_usd",
	"last_used_at",
}

func (m Metrics) values() []any {
	return []any{
		m.RequestCount,
		m.InputTokens,
		m.OutputTokens,
		m.CacheReadTokens,
		m.CacheReadCostUSD,
		m.CacheWriteTokens,
		m.CacheWrite1hTokens,
		m.CacheWriteCostUSD,
		m.ThinkingTokens,
		m.InputImageTokens,
		m.OutputImageTokens,
		m.InputAudioTokens,
		m.OutputAudioTokens,
		m.TTSInputChars,
		m.AudioInputSeconds,
		m.OutputVideoSeconds,
		m.TotalCostUSD,
		m.LastUsedAt,
	}
}

// Add 返回 a+b 的可加指标；LastUsedAt 取较晚的非空值。
func Add(a, b Metrics) Metrics {
	out := Metrics{
		RequestCount:       a.RequestCount + b.RequestCount,
		InputTokens:        a.InputTokens + b.InputTokens,
		OutputTokens:       a.OutputTokens + b.OutputTokens,
		CacheReadTokens:    a.CacheReadTokens + b.CacheReadTokens,
		CacheReadCostUSD:   a.CacheReadCostUSD + b.CacheReadCostUSD,
		CacheWriteTokens:   a.CacheWriteTokens + b.CacheWriteTokens,
		CacheWrite1hTokens: a.CacheWrite1hTokens + b.CacheWrite1hTokens,
		CacheWriteCostUSD:  a.CacheWriteCostUSD + b.CacheWriteCostUSD,
		ThinkingTokens:     a.ThinkingTokens + b.ThinkingTokens,
		InputImageTokens:   a.InputImageTokens + b.InputImageTokens,
		OutputImageTokens:  a.OutputImageTokens + b.OutputImageTokens,
		InputAudioTokens:   a.InputAudioTokens + b.InputAudioTokens,
		OutputAudioTokens:  a.OutputAudioTokens + b.OutputAudioTokens,
		TTSInputChars:      a.TTSInputChars + b.TTSInputChars,
		AudioInputSeconds:  a.AudioInputSeconds + b.AudioInputSeconds,
		OutputVideoSeconds: a.OutputVideoSeconds + b.OutputVideoSeconds,
		TotalCostUSD:       a.TotalCostUSD + b.TotalCostUSD,
	}
	out.LastUsedAt = maxLastUsed(a.LastUsedAt, b.LastUsedAt)
	return out
}

func maxLastUsed(a, b sql.NullString) sql.NullString {
	if !a.Valid {
		return b
	}
	if !b.Valid {
		return a
	}
	if b.String > a.String {
		return b
	}
	return a
}

// WindowStart 返回保留窗口最早日（today-34）。
func WindowStart(today string) (string, error) {
	t, err := time.Parse("2006-01-02", today)
	if err != nil {
		return "", fmt.Errorf("statsprefix: invalid today %q: %w", today, err)
	}
	return t.AddDate(0, 0, -WindowDays).Format("2006-01-02"), nil
}

// PreviousDate 返回 date 的前一天。
func PreviousDate(date string) (string, error) {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return "", fmt.Errorf("statsprefix: invalid date %q: %w", date, err)
	}
	return t.AddDate(0, 0, -1).Format("2006-01-02"), nil
}

// DateKeys 返回 [start, end] 的逐日键（含首尾）。
func DateKeys(start, end string) ([]string, error) {
	startTime, err := time.Parse("2006-01-02", start)
	if err != nil {
		return nil, fmt.Errorf("statsprefix: invalid start %q: %w", start, err)
	}
	endTime, err := time.Parse("2006-01-02", end)
	if err != nil {
		return nil, fmt.Errorf("statsprefix: invalid end %q: %w", end, err)
	}
	if endTime.Before(startTime) {
		return nil, fmt.Errorf("statsprefix: end %s before start %s", end, start)
	}
	out := make([]string, 0, int(endTime.Sub(startTime).Hours()/24)+1)
	for d := startTime; !d.After(endTime); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out, nil
}

type dailyRow struct {
	StatDate string
	Metrics  Metrics
}

func (s *Store) loadDaily(ctx context.Context, scope Scope, start, end string) (map[string]Metrics, error) {
	query := s.bind(`
		SELECT stat_date, request_count, input_tokens, output_tokens,
			cache_read_tokens, cache_read_cost_usd, cache_write_tokens, cache_write_1h_tokens,
			cache_write_cost_usd, thinking_tokens, input_image_tokens, output_image_tokens,
			input_audio_tokens, output_audio_tokens, tts_input_chars, audio_input_seconds,
			output_video_seconds, total_cost_usd, last_used_at
		FROM ` + s.DailyTable + `
		WHERE system_account_id = ? AND scope_type = ? AND scope_id = ?
			AND stat_date >= ? AND stat_date <= ?`)
	rows, err := s.DB.QueryContext(ctx, query, scope.SystemAccountID, scope.ScopeType, scope.ScopeID, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Metrics{}
	for rows.Next() {
		var statDate string
		var m Metrics
		if err := rows.Scan(&statDate, &m.RequestCount, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheReadCostUSD, &m.CacheWriteTokens, &m.CacheWrite1hTokens,
			&m.CacheWriteCostUSD, &m.ThinkingTokens, &m.InputImageTokens, &m.OutputImageTokens,
			&m.InputAudioTokens, &m.OutputAudioTokens, &m.TTSInputChars, &m.AudioInputSeconds,
			&m.OutputVideoSeconds, &m.TotalCostUSD, &m.LastUsedAt); err != nil {
			return nil, err
		}
		out[statDate] = m
	}
	return out, rows.Err()
}

func (s *Store) loadPrefixRow(ctx context.Context, scope Scope, statDate string) (Metrics, bool, error) {
	query := s.bind(`
		SELECT request_count, input_tokens, output_tokens,
			cache_read_tokens, cache_read_cost_usd, cache_write_tokens, cache_write_1h_tokens,
			cache_write_cost_usd, thinking_tokens, input_image_tokens, output_image_tokens,
			input_audio_tokens, output_audio_tokens, tts_input_chars, audio_input_seconds,
			output_video_seconds, total_cost_usd, last_used_at
		FROM ` + s.PrefixTable + `
		WHERE system_account_id = ? AND scope_type = ? AND scope_id = ? AND stat_date = ?`)
	var m Metrics
	err := s.DB.QueryRowContext(ctx, query, scope.SystemAccountID, scope.ScopeType, scope.ScopeID, statDate).
		Scan(&m.RequestCount, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheReadCostUSD, &m.CacheWriteTokens, &m.CacheWrite1hTokens,
			&m.CacheWriteCostUSD, &m.ThinkingTokens, &m.InputImageTokens, &m.OutputImageTokens,
			&m.InputAudioTokens, &m.OutputAudioTokens, &m.TTSInputChars, &m.AudioInputSeconds,
			&m.OutputVideoSeconds, &m.TotalCostUSD, &m.LastUsedAt)
	if err == sql.ErrNoRows {
		return Metrics{}, false, nil
	}
	if err != nil {
		return Metrics{}, false, err
	}
	return m, true, nil
}

// FullRebuildScope 从保留窗口最早日全量重算一个 scope，写入 35 行（含前导零行）。
func (s *Store) FullRebuildScope(ctx context.Context, scope Scope, today, updatedAt string) (int, error) {
	windowStart, err := WindowStart(today)
	if err != nil {
		return 0, err
	}
	dates, err := DateKeys(windowStart, today)
	if err != nil {
		return 0, err
	}
	daily, err := s.loadDaily(ctx, scope, windowStart, today)
	if err != nil {
		return 0, err
	}
	rows := make([]Row, 0, len(dates))
	var cumulative Metrics
	for _, date := range dates {
		cumulative = Add(cumulative, daily[date])
		rows = append(rows, Row{StatDate: date, Metrics: cumulative})
	}
	if err := s.upsertRows(ctx, scope, rows, updatedAt); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// RefreshScopeResult 是单 scope 增量刷新结果；FullRebuild=true 表示因缺锚点、
// 早于窗口或停机跨日退回了整 scope 的 35 行重算。
type RefreshScopeResult struct {
	Rows        int
	FullRebuild bool
}

// RefreshScope 从脏范围锚点重算到今日；缺锚点/早于窗口时退回全量。
func (s *Store) RefreshScope(ctx context.Context, scope Scope, minChangedDate, today, updatedAt string) (RefreshScopeResult, error) {
	windowStart, err := WindowStart(today)
	if err != nil {
		return RefreshScopeResult{}, err
	}
	if minChangedDate < windowStart || minChangedDate > today {
		rows, err := s.FullRebuildScope(ctx, scope, today, updatedAt)
		return RefreshScopeResult{Rows: rows, FullRebuild: true}, err
	}
	anchorDate, err := PreviousDate(minChangedDate)
	if err != nil {
		return RefreshScopeResult{}, err
	}
	anchor, ok, err := s.loadPrefixRow(ctx, scope, anchorDate)
	if err != nil {
		return RefreshScopeResult{}, err
	}
	if !ok {
		rows, err := s.FullRebuildScope(ctx, scope, today, updatedAt)
		return RefreshScopeResult{Rows: rows, FullRebuild: true}, err
	}
	dates, err := DateKeys(minChangedDate, today)
	if err != nil {
		return RefreshScopeResult{}, err
	}
	daily, err := s.loadDaily(ctx, scope, minChangedDate, today)
	if err != nil {
		return RefreshScopeResult{}, err
	}
	rows := make([]Row, 0, len(dates))
	cumulative := anchor
	for _, date := range dates {
		cumulative = Add(cumulative, daily[date])
		rows = append(rows, Row{StatDate: date, Metrics: cumulative})
	}
	if err := s.upsertRows(ctx, scope, rows, updatedAt); err != nil {
		return RefreshScopeResult{}, err
	}
	return RefreshScopeResult{Rows: len(rows)}, nil
}

func (s *Store) upsertRows(ctx context.Context, scope Scope, rows []Row, updatedAt string) error {
	const batchSize = 100
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		batch := rows[start:end]
		values := make([]string, 0, len(batch))
		args := make([]any, 0, len(batch)*(4+len(metricColumns)))
		for _, row := range batch {
			values = append(values, "(?, ?, ?, ?, "+placeholders(len(metricColumns))+", ?)")
			args = append(args, scope.SystemAccountID, scope.ScopeType, scope.ScopeID, row.StatDate)
			args = append(args, row.Metrics.values()...)
			args = append(args, updatedAt)
		}
		updates := make([]string, 0, len(metricColumns)+1)
		for _, col := range metricColumns {
			updates = append(updates, col+" = excluded."+col)
		}
		updates = append(updates, "updated_at = excluded.updated_at")
		query := s.bind(`INSERT INTO ` + s.PrefixTable + ` (
			system_account_id, scope_type, scope_id, stat_date, ` + strings.Join(metricColumns, ", ") + `, updated_at
		) VALUES ` + strings.Join(values, ", ") + `
		ON CONFLICT(system_account_id, scope_type, scope_id, stat_date) DO UPDATE SET ` + strings.Join(updates, ", "))
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// RollForward 把所有 scope 的昨日行复制到今日（今日行已存在则跳过）。
func (s *Store) RollForward(ctx context.Context, today, updatedAt string) (int64, error) {
	yesterday, err := PreviousDate(today)
	if err != nil {
		return 0, err
	}
	cols := append([]string{"system_account_id", "scope_type", "scope_id", "stat_date"}, metricColumns...)
	selectCols := append([]string{"p.system_account_id", "p.scope_type", "p.scope_id", "?"}, prefixCols("p")...)
	query := s.bind(`INSERT INTO ` + s.PrefixTable + ` (` + strings.Join(cols, ", ") + `, updated_at)
		SELECT ` + strings.Join(selectCols, ", ") + `, ?
		FROM ` + s.PrefixTable + ` p
		WHERE p.stat_date = ?
			AND NOT EXISTS (
				SELECT 1 FROM ` + s.PrefixTable + ` t
				WHERE t.system_account_id = p.system_account_id
					AND t.scope_type = p.scope_type
					AND t.scope_id = p.scope_id
					AND t.stat_date = ?
			)`)
	result, err := s.DB.ExecContext(ctx, query, today, updatedAt, yesterday, today)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func prefixCols(alias string) []string {
	out := make([]string, len(metricColumns))
	for i, col := range metricColumns {
		out[i] = alias + "." + col
	}
	return out
}

// ClaimDirty 在当前事务内用 SKIP LOCKED 领取一批脏 scope。只领取
// min_changed_date <= today 的行：上游时间戳跨日超前（设备时钟偏移）时，
// 未来日期的日桶必须等该日成为统计今日后再并入前缀；提前全量重建会丢掉
// 这条脏标记，导致未来日期到达后 prefix 永远缺该日增量。
func (s *Store) ClaimDirty(ctx context.Context, today string, limit int) ([]DirtyScope, error) {
	if limit <= 0 {
		limit = 500
	}
	query := s.bind(`SELECT system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at
		FROM ` + s.DirtyTable + `
		WHERE min_changed_date <= ?
		ORDER BY min_changed_date, system_account_id, scope_type, scope_id
		LIMIT ? FOR UPDATE SKIP LOCKED`)
	rows, err := s.DB.QueryContext(ctx, query, today, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirtyScope{}
	for rows.Next() {
		var dirty DirtyScope
		if err := rows.Scan(&dirty.SystemAccountID, &dirty.ScopeType, &dirty.ScopeID,
			&dirty.MinChangedDate, &dirty.Generation, &dirty.FirstDirtyAt); err != nil {
			return nil, err
		}
		out = append(out, dirty)
	}
	return out, rows.Err()
}

// NextDailyDateAfter 返回 scope 在 after 之后最早有日桶的日期。脏范围刷新
// 到今日后若仍有未来日期日桶，说明该 scope 同时含正常流量与跨日超前流量；
// 必须把脏标记推迟到该日期，不能在消费最小日期后直接删除，否则未来日期的
// 增量会永久缺失。
func (s *Store) NextDailyDateAfter(ctx context.Context, scope Scope, after string) (string, bool, error) {
	var next sql.NullString
	err := s.DB.QueryRowContext(ctx, s.bind(`SELECT MIN(stat_date) FROM `+s.DailyTable+`
		WHERE system_account_id = ? AND scope_type = ? AND scope_id = ? AND stat_date > ?`),
		scope.SystemAccountID, scope.ScopeType, scope.ScopeID, after).Scan(&next)
	if err != nil {
		return "", false, err
	}
	if !next.Valid {
		return "", false, nil
	}
	return next.String, true, nil
}

// DeleteDirty 按 generation CAS 删除已刷新的脏行；新写入递增 generation 时
// 删除不命中，脏行留给下一轮。
func (s *Store) DeleteDirty(ctx context.Context, dirty []DirtyScope) error {
	for _, item := range dirty {
		if _, err := s.DB.ExecContext(ctx, s.bind(`DELETE FROM `+s.DirtyTable+`
			WHERE system_account_id = ? AND scope_type = ? AND scope_id = ? AND generation = ?`),
			item.SystemAccountID, item.ScopeType, item.ScopeID, item.Generation); err != nil {
			return err
		}
	}
	return nil
}

// DeferDirty 把已刷新的脏行推迟到 nextDate，generation 递增使随后到达的
// 新写入仍会重新打脏。返回是否命中 generation CAS；未命中说明行已被并发
// 删除或改写，调用方必须显式处理，不能当作成功（否则未来日桶会失去触发）。
func (s *Store) DeferDirty(ctx context.Context, dirty DirtyScope, nextDate, updatedAt string) (bool, error) {
	result, err := s.DB.ExecContext(ctx, s.bind(`UPDATE `+s.DirtyTable+`
		SET min_changed_date = ?, generation = generation + 1, updated_at = ?
		WHERE system_account_id = ? AND scope_type = ? AND scope_id = ? AND generation = ?`),
		nextDate, updatedAt, dirty.SystemAccountID, dirty.ScopeType, dirty.ScopeID, dirty.Generation)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

// CountDirty 返回脏表当前行数（含未来日期待推迟行）。
func (s *Store) CountDirty(ctx context.Context) (int64, error) {
	var count int64
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+s.DirtyTable).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// CountDirtyDue 返回 min_changed_date <= today 的到期脏行数；积压告警只看
// 这部分，未来日期行是等待日期到达的正常推迟状态。
func (s *Store) CountDirtyDue(ctx context.Context, today string) (int64, error) {
	var count int64
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM `+s.DirtyTable+` WHERE min_changed_date <= ?`), today).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// CountDirtyDeferred 返回 min_changed_date > today 的推迟行数。
func (s *Store) CountDirtyDeferred(ctx context.Context, today string) (int64, error) {
	var count int64
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM `+s.DirtyTable+` WHERE min_changed_date > ?`), today).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// OldestDueDirtyDate 返回 min_changed_date <= today 的最早日期；空集返回空串。
func (s *Store) OldestDueDirtyDate(ctx context.Context, today string) (string, error) {
	var oldest sql.NullString
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT MIN(min_changed_date) FROM `+s.DirtyTable+` WHERE min_changed_date <= ?`), today).Scan(&oldest); err != nil {
		return "", err
	}
	if !oldest.Valid {
		return "", nil
	}
	return oldest.String, nil
}

// IncompleteScope 是保留窗口内行数不足或日期落后的 scope。
type IncompleteScope struct {
	Scope
}

// ListIncompleteScopes 返回保留窗口内行数不足 35、最大日期落后昨日，或
// 活跃日桶存在但前缀完全缺行的 scope。第三类是启动完整性检查的关键：
// 只看前缀表会漏掉“从未生成过前缀”的存量 scope，导致它们被读面永久排除。
func (s *Store) ListIncompleteScopes(ctx context.Context, today string, limit int) ([]IncompleteScope, error) {
	windowStart, err := WindowStart(today)
	if err != nil {
		return nil, err
	}
	yesterday, err := PreviousDate(today)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 500
	}
	query := s.bind(`SELECT system_account_id, scope_type, scope_id FROM (` + s.incompleteScopesQuery() + `) incomplete
	ORDER BY system_account_id, scope_type, scope_id
	LIMIT ?`)
	args := append(incompleteScopesArgs(windowStart, today, yesterday), limit)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IncompleteScope{}
	for rows.Next() {
		var scope IncompleteScope
		if err := rows.Scan(&scope.SystemAccountID, &scope.ScopeType, &scope.ScopeID); err != nil {
			return nil, err
		}
		out = append(out, scope)
	}
	return out, rows.Err()
}

// incompleteScopesQuery 返回缺行/缺锚点 scope 的并集：
//  1. 前缀表内行数不足 35 或最大日期落后昨日；
//  2. 活跃日桶存在但前缀完全没有今日行的 scope（从未生成过前缀）。
//
// 第二类只排除「今日及以前仍有待刷新脏标记」的 scope：统计聚合与日桶写入
// 在同一事务内打脏，新 scope 由随后的脏范围刷新全量补齐；把“待刷新”误报为
// “缺行”会让在线流量下的启动校验产生瞬时缺口告警。未来日期脏行不覆盖今日
// 缺行，否则今日前缀缺失会被未来标记长期掩盖。查询不排序、不 LIMIT；参数
// 顺序见 incompleteScopesArgs。
func (s *Store) incompleteScopesQuery() string {
	return `SELECT p.system_account_id, p.scope_type, p.scope_id
		FROM ` + s.PrefixTable + ` p
		WHERE p.stat_date >= ? AND p.stat_date <= ?
		GROUP BY p.system_account_id, p.scope_type, p.scope_id
		HAVING COUNT(*) < ? OR MAX(p.stat_date) < ?
		UNION
		SELECT d.system_account_id, d.scope_type, d.scope_id
		FROM (
			SELECT DISTINCT system_account_id, scope_type, scope_id
			FROM ` + s.DailyTable + `
			WHERE stat_date >= ? AND stat_date <= ?
				AND scope_type IN (` + placeholders(len(ScopeTypes)) + `)
		) d
		LEFT JOIN (
			SELECT DISTINCT system_account_id, scope_type, scope_id
			FROM ` + s.PrefixTable + `
			WHERE stat_date = ?
		) existing
			ON existing.system_account_id = d.system_account_id
			AND existing.scope_type = d.scope_type
			AND existing.scope_id = d.scope_id
		WHERE existing.system_account_id IS NULL
			AND NOT EXISTS (
				SELECT 1 FROM ` + s.DirtyTable + ` dirty
				WHERE dirty.system_account_id = d.system_account_id
					AND dirty.scope_type = d.scope_type
					AND dirty.scope_id = d.scope_id
					AND dirty.min_changed_date <= ?
			)`
}

// incompleteScopesArgs 与 incompleteScopesQuery 的占位符顺序严格对应。
func incompleteScopesArgs(windowStart, today, yesterday string) []any {
	args := []any{windowStart, today, RetentionDays, yesterday, windowStart, today}
	for _, scopeType := range ScopeTypes {
		args = append(args, scopeType)
	}
	return append(args, today, today)
}

// Prune 删除早于保留窗口的行。
func (s *Store) Prune(ctx context.Context, today string) (int64, error) {
	windowStart, err := WindowStart(today)
	if err != nil {
		return 0, err
	}
	result, err := s.DB.ExecContext(ctx, s.bind(`DELETE FROM `+s.PrefixTable+` WHERE stat_date < ?`), windowStart)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// BackfillResult 是 maintenance 回填的统计。
type BackfillResult struct {
	Scopes int
	Rows   int
}

// Backfill 在停写窗口内清空并全量重建前缀。调用方必须保证没有并发统计写入。
func (s *Store) Backfill(ctx context.Context, today, updatedAt string) (BackfillResult, error) {
	windowStart, err := WindowStart(today)
	if err != nil {
		return BackfillResult{}, err
	}
	var result BackfillResult
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM `+s.PrefixTable); err != nil {
		return result, err
	}
	// 只清空本窗口内的脏行：晚于统计今日的脏标记来自上游时间戳超前，
	// 其日桶尚不在重建窗口内，必须保留到该日成为今日后再刷新。同一 scope
	// 若同时有今日脏标记与未来日桶，最小日期会落在今日，不能按最小日期
	// 直接删除；用未来日桶存在性判定，保留整行交给刷新任务推迟。
	if _, err := s.DB.ExecContext(ctx, s.bind(`DELETE FROM `+s.DirtyTable+` dirty
		WHERE dirty.min_changed_date <= ?
			AND NOT EXISTS (
				SELECT 1 FROM `+s.DailyTable+` future
				WHERE future.system_account_id = dirty.system_account_id
					AND future.scope_type = dirty.scope_type
					AND future.scope_id = dirty.scope_id
					AND future.stat_date > ?
			)`), today, today); err != nil {
		return result, err
	}
	placeholdersSQL := placeholders(len(ScopeTypes))
	args := make([]any, 0, len(ScopeTypes)+2)
	args = append(args, windowStart, today)
	for _, scopeType := range ScopeTypes {
		args = append(args, scopeType)
	}
	query := s.bind(`SELECT DISTINCT system_account_id, scope_type, scope_id
		FROM ` + s.DailyTable + `
		WHERE stat_date >= ? AND stat_date <= ?
			AND scope_type IN (` + placeholdersSQL + `)
		ORDER BY system_account_id, scope_type, scope_id`)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return result, err
	}
	scopes := []Scope{}
	for rows.Next() {
		var scope Scope
		if err := rows.Scan(&scope.SystemAccountID, &scope.ScopeType, &scope.ScopeID); err != nil {
			rows.Close()
			return result, err
		}
		scopes = append(scopes, scope)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	for _, scope := range scopes {
		written, err := s.FullRebuildScope(ctx, scope, today, updatedAt)
		if err != nil {
			return result, err
		}
		result.Scopes++
		result.Rows += written
	}
	return result, nil
}

// Verification 是前缀完整性检查结果。
type Verification struct {
	ActiveScopes   int
	PrefixScopes   int
	PrefixRows     int
	MissingAnchors int
	// DriftScopes 是窗口内 P(d)-P(d-1) 与日桶增量不一致的 scope 数。
	DriftScopes int
}

// Verify 校验活跃 scope 都有前缀、每个 scope 在窗口内有 35 行，并抽样核对
// 关键可加指标的日增量；它用于 maintenance 回填与 jobs 启动完整性检查。
func (s *Store) Verify(ctx context.Context, today string) (Verification, error) {
	windowStart, err := WindowStart(today)
	if err != nil {
		return Verification{}, err
	}
	yesterday, err := PreviousDate(today)
	if err != nil {
		return Verification{}, err
	}
	var out Verification
	placeholdersSQL := placeholders(len(ScopeTypes))
	args := []any{windowStart, today}
	for _, scopeType := range ScopeTypes {
		args = append(args, scopeType)
	}
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM (
		SELECT DISTINCT system_account_id, scope_type, scope_id
		FROM `+s.DailyTable+`
		WHERE stat_date >= ? AND stat_date <= ? AND scope_type IN (`+placeholdersSQL+`)
	) active`), args...).Scan(&out.ActiveScopes); err != nil {
		return out, err
	}
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT COUNT(DISTINCT system_account_id || chr(31) || scope_type || chr(31) || scope_id), COUNT(*)
		FROM `+s.PrefixTable+` WHERE stat_date >= ? AND stat_date <= ?`), windowStart, today).
		Scan(&out.PrefixScopes, &out.PrefixRows); err != nil {
		return out, err
	}
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT COUNT(*) FROM (`+s.incompleteScopesQuery()+`) incomplete`),
		incompleteScopesArgs(windowStart, today, yesterday)...).Scan(&out.MissingAnchors); err != nil {
		return out, err
	}
	// P(d)-P(d-1) 与日桶关键可加指标逐日对拍；计数类必须完全相等，成本用
	// 1e-9 容差吸收 double 累加误差。只统计 drift scope 数，不在这里修复；
	// 差异由调用方告警并按脏范围重算。
	if err := s.DB.QueryRowContext(ctx, s.bind(`SELECT COUNT(DISTINCT
		prefix_row.system_account_id || chr(31) || prefix_row.scope_type || chr(31) || prefix_row.scope_id)
		FROM `+s.PrefixTable+` prefix_row
		INNER JOIN `+s.PrefixTable+` prev
			ON prev.system_account_id = prefix_row.system_account_id
			AND prev.scope_type = prefix_row.scope_type
			AND prev.scope_id = prefix_row.scope_id
			AND prev.stat_date = to_char(prefix_row.stat_date::date - 1, 'YYYY-MM-DD')
		INNER JOIN `+s.DailyTable+` daily
			ON daily.system_account_id = prefix_row.system_account_id
			AND daily.scope_type = prefix_row.scope_type
			AND daily.scope_id = prefix_row.scope_id
			AND daily.stat_date = prefix_row.stat_date
		WHERE prefix_row.stat_date > ? AND prefix_row.stat_date <= ?
			AND (
				prefix_row.request_count - prev.request_count <> daily.request_count
				OR prefix_row.input_tokens - prev.input_tokens <> daily.input_tokens
				OR prefix_row.output_tokens - prev.output_tokens <> daily.output_tokens
				OR abs((prefix_row.total_cost_usd - prev.total_cost_usd) - daily.total_cost_usd) > 1e-9
			)`), windowStart, today).Scan(&out.DriftScopes); err != nil {
		return out, err
	}
	return out, nil
}

// SortedScopeTypes 返回稳定排序的白名单副本，供 SQL IN 与测试使用。
func SortedScopeTypes() []string {
	out := append([]string(nil), ScopeTypes...)
	sort.Strings(out)
	return out
}
