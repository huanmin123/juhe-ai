package statreads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Row is a generic result row: the driver-decoded column map. Column values
// keep the driver's natural types; the accessors normalize them like Node's
// Number()/String() coercions do (SQLite returns int64/float64/string, pgx
// may return numeric as string and timestamps as time.Time).
type Row map[string]any

func (r Row) value(key string) any { return r[key] }

func (r Row) text(key string) string { return toText(r[key]) }

func (r Row) nullText(key string) *string {
	if r[key] == nil {
		return nil
	}
	value := toText(r[key])
	return &value
}

func (r Row) number(key string) float64 { return numberOrZero(r[key]) }

func (r Row) nullNumber(key string) *int64 {
	if r[key] == nil {
		return nil
	}
	number, ok := toFloat(r[key])
	if !ok {
		return nil
	}
	rounded := int64(mathRound(number))
	return &rounded
}

func (r Row) nullFloat(key string) *float64 {
	if r[key] == nil {
		return nil
	}
	number, ok := toFloat(r[key])
	if !ok {
		return nil
	}
	return &number
}

func (r Row) boolLike(key string) bool {
	switch typed := r[key].(type) {
	case bool:
		return typed
	case int64:
		return typed == 1
	case float64:
		return typed != 0
	case string:
		return typed == "1" || strings.EqualFold(typed, "true")
	default:
		return false
	}
}

func toText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	case time.Time:
		// Node keeps RFC3339 strings; normalize driver timestamps to the
		// millisecond UTC form of toISOString().
		return typed.UTC().Format("2006-01-02T15:04:05.000Z")
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// slowStatQueryThreshold 是统计读面慢查询日志阈值：超过时记录端点白名单标签
// 与耗时，不记录 SQL 文本或绑定参数。HTTP 层仍有 juhe_ai_http_request_duration_seconds
// 覆盖管理面整体延迟；本日志用于定位具体统计读链。
const slowStatQueryThreshold = 200 * time.Millisecond

// queryStats runs a read against the stats database.
func (d *Deps) queryStats(r *http.Request, query string, args ...any) ([]Row, error) {
	startedAt := time.Now()
	rows, err := queryRowsContext(r.Context(), d.Stats, d.bind(query), args...)
	if elapsed := time.Since(startedAt); elapsed >= slowStatQueryThreshold {
		attributes := []any{
			"event", "statreads_slow_query",
			"endpoint", statReadEndpointLabel(r.URL.Path),
			"durationMs", elapsed.Milliseconds(),
			"failed", err != nil,
		}
		if err != nil {
			// 只记录有界错误类，不记录原始错误文本：驱动错误可能带出
			// 绑定参数或行值，慢日志不得成为数据泄露面。
			attributes = append(attributes, "errorClass", statReadErrorClass(err))
		}
		slog.Warn("统计读面慢查询", attributes...)
	}
	return rows, err
}

// statReadSQLState 由 pgx/pgconn 错误实现；用接口而不是直接依赖驱动类型，
// 保持 statreads 对数据库驱动的最小耦合。
type statReadSQLState interface{ SQLState() string }

// statReadErrorClass 把驱动错误收敛为有界标签：优先 SQLSTATE，其次错误类型。
func statReadErrorClass(err error) string {
	var state statReadSQLState
	if errors.As(err, &state) {
		if code := strings.TrimSpace(state.SQLState()); code != "" {
			return "sqlstate:" + code
		}
	}
	return fmt.Sprintf("type:%T", err)
}

// statReadEndpointLabel 把统计读面路径收敛到有界标签，避免把任意路径或 ID
// 写入日志/指标维度。未知路径统一归入 other。
func statReadEndpointLabel(path string) string {
	trimmed := strings.TrimPrefix(path, "/__aisys__/api")
	if index := strings.IndexByte(trimmed, '?'); index >= 0 {
		trimmed = trimmed[:index]
	}
	segments := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(segments) >= 2 && (segments[0] == "stats" || segments[0] == "my-stats") {
		switch segments[1] {
		case "account-usage":
			if len(segments) >= 3 {
				switch segments[2] {
				case "summary", "trend", "options":
					return "stats/account-usage/" + segments[2]
				}
			}
			return "stats/account-usage"
		case "usage-overview":
			if len(segments) >= 3 {
				switch segments[2] {
				case "summary", "daily-trend", "hourly-trend", "model-distribution", "errors":
					return "stats/usage-overview/" + segments[2]
				}
			}
			return "stats/usage-overview"
		case "ai-performance":
			if len(segments) >= 3 && segments[2] == "series" {
				return "stats/ai-performance/series"
			}
			return "stats/ai-performance"
		case "ai-health":
			if len(segments) >= 3 && segments[2] == "hour-detail" {
				return "stats/ai-health/hour-detail"
			}
			return "stats/ai-health"
		}
		return "stats/other"
	}
	if len(segments) >= 1 && (segments[0] == "usage-records" || segments[0] == "my-usage-records") {
		return "usage-records"
	}
	return "other"
}

// queryBusiness runs a read against the business database.
func (d *Deps) queryBusiness(r *http.Request, query string, args ...any) ([]Row, error) {
	return queryRowsContext(r.Context(), d.Business, d.bind(query), args...)
}

// bind rewrites `?` placeholders to `$n` for PostgreSQL. statreads ports the
// Node SQL with `?` placeholders while pgx does not bind them natively
// (ISSUE-005 同类：未绑定占位符直达 pgx 触发 500)。2026-09-25 E2E 发现
// usage-records / usage-overview 在生产 PG 500 后收敛到本包统一出口绑定。
func (d *Deps) bind(query string) string {
	if strings.Contains(query, "instr(") {
		// SQLite 专有 instr(X, Y) → PG strpos(X, Y)（语义等价）。
		query = strings.ReplaceAll(query, "instr(", "strpos(")
	}
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + strconv.Itoa(index))
			index++
		} else {
			out.WriteByte(query[i])
		}
	}
	return out.String()
}

// queryStatsCtx / queryBusinessCtx accept an explicit context (background
// callers such as preload helpers).
func (d *Deps) queryStatsCtx(ctx context.Context, query string, args ...any) ([]Row, error) {
	return queryRowsContext(ctx, d.Stats, d.bind(query), args...)
}

func (d *Deps) queryBusinessCtx(ctx context.Context, query string, args ...any) ([]Row, error) {
	return queryRowsContext(ctx, d.Business, d.bind(query), args...)
}

func queryRowsContext(ctx context.Context, db DB, query string, args ...any) ([]Row, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	collected := []Row{}
	scan := make([]any, len(columns))
	for rows.Next() {
		values := make([]any, len(columns))
		for index := range values {
			values[index] = new(any)
		}
		for index := range values {
			scan[index] = values[index]
		}
		if err := rows.Scan(scan...); err != nil {
			return nil, err
		}
		row := Row{}
		for index, column := range columns {
			row[column] = deref(values[index])
		}
		collected = append(collected, row)
	}
	return collected, rows.Err()
}

func deref(value any) any {
	if typed, ok := value.(*any); ok {
		return *typed
	}
	return value
}

// firstRow returns (row, true) when the query yields at least one row.
func firstRow(rows []Row, err error) (Row, bool, error) {
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	return rows[0], true, nil
}

var errInvalidValueJSON = errors.New("value_json 解析失败")

func parseJSON(raw string, target any) error {
	if err := json.Unmarshal([]byte(raw), target); err != nil {
		return fmt.Errorf("%w：%s", errInvalidValueJSON, err.Error())
	}
	return nil
}

func atoiDefault(text string, fallback int) int {
	parsed, err := strconv.Atoi(text)
	if err != nil {
		return fallback
	}
	return parsed
}
