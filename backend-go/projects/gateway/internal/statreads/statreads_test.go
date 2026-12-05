package statreads

// 契约测试：pgtestkit 独立 PG 测试库上直接驱动 handler（注入
// authsys.AuthContext），覆盖权限门（my-stats 403 / usage-records 未过滤
// 400）、日期参数 400、usage-overview 各段读数、account-usage 分页聚合、
// ai-performance 序列与 usage-window。夹具走生产形态
// （juhe_stats/juhe_business schema 限定、juhe_usage 分区母表空形态）；列集与
// 类型同 maintenance 生产 DDL，约束/默认值按夹具放宽（读面 seed 需要表达
// NULL/缺省形态，读查询不依赖约束）。原 SQLite-only 读面组B测试已随 sqlite
// 生产臂退役（2026-10-24 存储形态收口）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// pgTestSchema 是 PG 夹具的 minimal schema：schema 限定与表名同生产 PG 臂
// （statsTable/businessTable 助手 + juhe_usage.usage_records 母表），列集与
// 类型取自 maintenance 生产 DDL（pg_schema_stats.go / pg_schema_business_tables.go /
// pg_schema_usage.go，含 M1/M2 计量补列）。约束、默认值与生成列按读面夹具
// 放宽（seed 需要表达 NULL 形态，读查询不依赖约束）；juhe_usage.usage_records
// 保留生产 PARTITION BY RANGE (created_at) 母表形态、不建分区（读面空母表
// 查询合法返回空集）。providers 不在生产 PG schema（vendors 是 provider 名
// 唯一来源），不建。
const pgTestSchema = `
	CREATE SCHEMA IF NOT EXISTS juhe_stats;
	CREATE SCHEMA IF NOT EXISTS juhe_business;
	CREATE SCHEMA IF NOT EXISTS juhe_usage;
	CREATE TABLE juhe_stats.usage_stats_daily (
		system_account_id TEXT, scope_type TEXT, scope_id TEXT, stat_date TEXT,
		request_count BIGINT DEFAULT 0, success_count BIGINT DEFAULT 0, error_count BIGINT DEFAULT 0,
		input_tokens BIGINT DEFAULT 0, output_tokens BIGINT DEFAULT 0, cache_read_tokens BIGINT DEFAULT 0,
		cache_read_cost_usd DOUBLE PRECISION DEFAULT 0, cache_write_tokens BIGINT DEFAULT 0,
		cache_write_1h_tokens BIGINT DEFAULT 0, cache_write_cost_usd DOUBLE PRECISION DEFAULT 0,
		thinking_tokens BIGINT DEFAULT 0, input_image_tokens BIGINT DEFAULT 0,
		output_image_tokens BIGINT DEFAULT 0,
		input_audio_tokens BIGINT DEFAULT 0, output_audio_tokens BIGINT DEFAULT 0,
		tts_input_chars BIGINT DEFAULT 0, audio_input_seconds DOUBLE PRECISION DEFAULT 0,
		output_video_seconds DOUBLE PRECISION DEFAULT 0,
		total_cost_usd DOUBLE PRECISION DEFAULT 0,
		duration_ms_sum BIGINT DEFAULT 0, duration_ms_count BIGINT DEFAULT 0, duration_ms_max BIGINT,
		first_token_ms_sum BIGINT DEFAULT 0, first_token_ms_count BIGINT DEFAULT 0, first_token_ms_max BIGINT,
		last_used_at TEXT, last_error_at TEXT, updated_at TEXT);
	CREATE VIEW juhe_stats.usage_scope_daily_prefix AS
		WITH scopes AS (
			SELECT DISTINCT system_account_id, scope_type, scope_id
			FROM juhe_stats.usage_stats_daily
		), calendar AS (
			SELECT scopes.system_account_id, scopes.scope_type, scopes.scope_id,
				to_char(day, 'YYYY-MM-DD') AS stat_date
			FROM scopes
			CROSS JOIN generate_series('2020-01-01'::date, '2030-12-31'::date, interval '1 day') day
		)
		SELECT calendar.system_account_id, calendar.scope_type, calendar.scope_id, calendar.stat_date,
			COALESCE(SUM(daily.request_count) OVER w, 0) AS request_count,
			COALESCE(SUM(daily.input_tokens) OVER w, 0) AS input_tokens,
			COALESCE(SUM(daily.output_tokens) OVER w, 0) AS output_tokens,
			COALESCE(SUM(daily.cache_read_tokens) OVER w, 0) AS cache_read_tokens,
			COALESCE(SUM(daily.cache_read_cost_usd) OVER w, 0) AS cache_read_cost_usd,
			COALESCE(SUM(daily.cache_write_tokens) OVER w, 0) AS cache_write_tokens,
			COALESCE(SUM(daily.cache_write_1h_tokens) OVER w, 0) AS cache_write_1h_tokens,
			COALESCE(SUM(daily.cache_write_cost_usd) OVER w, 0) AS cache_write_cost_usd,
			COALESCE(SUM(daily.thinking_tokens) OVER w, 0) AS thinking_tokens,
			COALESCE(SUM(daily.input_image_tokens) OVER w, 0) AS input_image_tokens,
			COALESCE(SUM(daily.output_image_tokens) OVER w, 0) AS output_image_tokens,
			COALESCE(SUM(daily.input_audio_tokens) OVER w, 0) AS input_audio_tokens,
			COALESCE(SUM(daily.output_audio_tokens) OVER w, 0) AS output_audio_tokens,
			COALESCE(SUM(daily.tts_input_chars) OVER w, 0) AS tts_input_chars,
			COALESCE(SUM(daily.audio_input_seconds) OVER w, 0) AS audio_input_seconds,
			COALESCE(SUM(daily.output_video_seconds) OVER w, 0) AS output_video_seconds,
			COALESCE(SUM(daily.total_cost_usd) OVER w, 0) AS total_cost_usd,
			MAX(daily.last_used_at) OVER w AS last_used_at,
			MAX(daily.updated_at) OVER w AS updated_at
		FROM calendar
		LEFT JOIN juhe_stats.usage_stats_daily daily
			ON daily.system_account_id = calendar.system_account_id
			AND daily.scope_type = calendar.scope_type
			AND daily.scope_id = calendar.scope_id
			AND daily.stat_date = calendar.stat_date
		WINDOW w AS (PARTITION BY calendar.system_account_id, calendar.scope_type, calendar.scope_id ORDER BY calendar.stat_date ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW);
	CREATE TABLE juhe_stats.usage_stats_hourly (
		system_account_id TEXT, scope_type TEXT, scope_id TEXT, stat_hour TEXT,
		request_count BIGINT DEFAULT 0, success_count BIGINT DEFAULT 0, error_count BIGINT DEFAULT 0,
		input_tokens BIGINT DEFAULT 0, output_tokens BIGINT DEFAULT 0, cache_read_tokens BIGINT DEFAULT 0,
		cache_read_cost_usd DOUBLE PRECISION DEFAULT 0, cache_write_tokens BIGINT DEFAULT 0,
		cache_write_1h_tokens BIGINT DEFAULT 0, cache_write_cost_usd DOUBLE PRECISION DEFAULT 0,
		thinking_tokens BIGINT DEFAULT 0, input_image_tokens BIGINT DEFAULT 0,
		output_image_tokens BIGINT DEFAULT 0,
		input_audio_tokens BIGINT DEFAULT 0, output_audio_tokens BIGINT DEFAULT 0,
		tts_input_chars BIGINT DEFAULT 0, audio_input_seconds DOUBLE PRECISION DEFAULT 0,
		output_video_seconds DOUBLE PRECISION DEFAULT 0,
		total_cost_usd DOUBLE PRECISION DEFAULT 0,
		duration_ms_sum BIGINT DEFAULT 0, duration_ms_count BIGINT DEFAULT 0, duration_ms_max BIGINT,
		first_token_ms_sum BIGINT DEFAULT 0, first_token_ms_count BIGINT DEFAULT 0, first_token_ms_max BIGINT,
		last_used_at TEXT, last_error_at TEXT, updated_at TEXT);
	CREATE TABLE juhe_stats.usage_model_daily (
		system_account_id TEXT, stat_date TEXT, provider_code TEXT, model TEXT,
		request_count BIGINT DEFAULT 0, success_count BIGINT DEFAULT 0, error_count BIGINT DEFAULT 0,
		input_tokens BIGINT DEFAULT 0, output_tokens BIGINT DEFAULT 0, cache_read_tokens BIGINT DEFAULT 0,
		cache_read_cost_usd DOUBLE PRECISION DEFAULT 0, cache_write_tokens BIGINT DEFAULT 0,
		cache_write_1h_tokens BIGINT DEFAULT 0, cache_write_cost_usd DOUBLE PRECISION DEFAULT 0,
		thinking_tokens BIGINT DEFAULT 0, input_image_tokens BIGINT DEFAULT 0,
		output_image_tokens BIGINT DEFAULT 0,
		input_audio_tokens BIGINT DEFAULT 0, output_audio_tokens BIGINT DEFAULT 0,
		tts_input_chars BIGINT DEFAULT 0, audio_input_seconds DOUBLE PRECISION DEFAULT 0,
		output_video_seconds DOUBLE PRECISION DEFAULT 0,
		total_cost_usd DOUBLE PRECISION DEFAULT 0, updated_at TEXT);
	CREATE TABLE juhe_stats.usage_error_daily (
		system_account_id TEXT, stat_date TEXT, error_group TEXT, provider_code TEXT, error_code TEXT,
		status_code INTEGER DEFAULT 0, error_message TEXT, request_count BIGINT DEFAULT 0,
		error_count BIGINT DEFAULT 0, updated_at TEXT);
	CREATE TABLE juhe_stats.usage_scope_range_windows (
		system_account_id TEXT, scope_type TEXT, scope_id TEXT, start_date TEXT, end_date TEXT,
		request_count BIGINT DEFAULT 0, success_count BIGINT DEFAULT 0, error_count BIGINT DEFAULT 0,
		input_tokens BIGINT DEFAULT 0, output_tokens BIGINT DEFAULT 0, cache_read_tokens BIGINT DEFAULT 0,
		cache_read_cost_usd DOUBLE PRECISION DEFAULT 0, cache_write_tokens BIGINT DEFAULT 0,
		cache_write_1h_tokens BIGINT DEFAULT 0, cache_write_cost_usd DOUBLE PRECISION DEFAULT 0,
		thinking_tokens BIGINT DEFAULT 0, input_image_tokens BIGINT DEFAULT 0,
		output_image_tokens BIGINT DEFAULT 0,
		total_cost_usd DOUBLE PRECISION DEFAULT 0,
		duration_ms_sum BIGINT DEFAULT 0, duration_ms_count BIGINT DEFAULT 0, duration_ms_max BIGINT,
		first_token_ms_sum BIGINT DEFAULT 0, first_token_ms_count BIGINT DEFAULT 0, first_token_ms_max BIGINT,
		last_used_at TEXT, last_error_at TEXT, updated_at TEXT);
	CREATE TABLE juhe_stats.usage_overview_summary_windows (
		system_account_id TEXT, window_key TEXT, start_date TEXT, end_date TEXT,
		request_count BIGINT DEFAULT 0, success_count BIGINT DEFAULT 0, error_count BIGINT DEFAULT 0,
		input_tokens BIGINT DEFAULT 0, output_tokens BIGINT DEFAULT 0, cache_read_tokens BIGINT DEFAULT 0,
		total_cost_usd DOUBLE PRECISION DEFAULT 0, duration_ms_sum BIGINT DEFAULT 0,
		duration_ms_count BIGINT DEFAULT 0, first_token_ms_sum BIGINT DEFAULT 0,
		first_token_ms_count BIGINT DEFAULT 0, last_used_at TEXT);
	CREATE TABLE juhe_stats.usage_overview_trend_windows (
		system_account_id TEXT, window_key TEXT, start_date TEXT, end_date TEXT, bucket_key TEXT,
		request_count BIGINT DEFAULT 0, error_count BIGINT DEFAULT 0, duration_ms_sum BIGINT DEFAULT 0,
		duration_ms_count BIGINT DEFAULT 0);
	CREATE TABLE juhe_stats.usage_model_rank_windows (
		system_account_id TEXT, window_key TEXT, start_date TEXT, end_date TEXT,
		rank INTEGER, provider_code TEXT, model TEXT, request_count BIGINT DEFAULT 0,
		input_tokens BIGINT DEFAULT 0, output_tokens BIGINT DEFAULT 0,
		total_cost_usd DOUBLE PRECISION DEFAULT 0);
	CREATE TABLE juhe_stats.usage_error_rank_windows (
		system_account_id TEXT, window_key TEXT, start_date TEXT, end_date TEXT,
		rank INTEGER, provider_code TEXT, error_code TEXT, status_code INTEGER, error_message TEXT,
		error_count BIGINT DEFAULT 0);
	CREATE TABLE juhe_stats.usage_rank_snapshots (
		system_account_id TEXT, scope_type TEXT, window_key TEXT, metric TEXT,
		snapshot_at TEXT, rank INTEGER, scope_id TEXT, metric_value DOUBLE PRECISION DEFAULT 0);
	CREATE TABLE juhe_stats.ai_performance_summary_windows (
		system_account_id TEXT, window_key TEXT, start_date TEXT, end_date TEXT,
		request_count BIGINT DEFAULT 0, first_token_ms_sum BIGINT DEFAULT 0,
		first_token_ms_count BIGINT DEFAULT 0, first_token_ms_max BIGINT, duration_ms_sum BIGINT DEFAULT 0,
		duration_ms_count BIGINT DEFAULT 0, duration_ms_max BIGINT);
	CREATE TABLE juhe_stats.account_health_hourly (
		account_id TEXT, system_account_id TEXT, provider_code TEXT, stat_hour TEXT,
		status TEXT, last_observed_at TEXT, last_record_id TEXT, status_code INTEGER,
		error_code TEXT, error_message TEXT, updated_at TEXT);
	CREATE TABLE juhe_business.system_settings (
		system_account_id TEXT, key TEXT, value_json TEXT, updated_at TEXT);
	CREATE TABLE juhe_business.accounts (
		id TEXT PRIMARY KEY, name TEXT, system_account_id TEXT, vendor_code TEXT,
		-- revision 38：旧 type 列更名 account_type（协议列已退役）。
		account_type TEXT, status TEXT, deleted_at TEXT, proxy_profile_id TEXT,
		capability_domain TEXT DEFAULT 'chat',
		authorization_instance_source_account_id TEXT, authorization_instance_authorization_id TEXT,
		authorization_instance_owner_system_account_id TEXT, last_used_at TEXT,
		last_health_check_at TEXT, last_health_success_at TEXT, next_health_check_at TEXT,
		background_probe_enabled INTEGER NOT NULL DEFAULT 1);
	CREATE TABLE juhe_business.system_accounts (id TEXT PRIMARY KEY, username TEXT, display_name TEXT);
	CREATE TABLE juhe_business.vendors (code TEXT PRIMARY KEY, name TEXT);
	CREATE TABLE juhe_business.api_keys (id TEXT PRIMARY KEY, name TEXT, system_account_id TEXT);
	CREATE TABLE juhe_business."groups" (id TEXT PRIMARY KEY, name TEXT, system_account_id TEXT);
	CREATE TABLE juhe_business.group_accounts (
		account_id TEXT, group_id TEXT, system_account_id TEXT, enabled INTEGER DEFAULT 1);
	CREATE TABLE juhe_business.resource_authorizations (
		id TEXT PRIMARY KEY, resource_type TEXT, resource_id TEXT,
		resource_owner_system_account_id TEXT, grantee_system_account_id TEXT,
		status TEXT, expires_at TEXT, created_at TEXT, updated_at TEXT);
	CREATE TABLE juhe_usage.usage_records (
		id TEXT, system_account_id TEXT, trace_id TEXT, traffic_source TEXT,
		client_ip TEXT, api_key_id TEXT, group_id TEXT, route_group_id TEXT,
		compaction_expected INTEGER DEFAULT 0, security_policy_applied INTEGER DEFAULT 0,
		pii_hits_json TEXT, account_id TEXT, provider_code TEXT, endpoint TEXT,
		model TEXT, upstream_model TEXT, upstream_response_model TEXT,
		-- 以下四列对齐生产读面（usageRecordListSelectColumns）/ fresh DDL。
		pricing_model TEXT, pricing_status TEXT, pricing_status_reason TEXT, model_match_mode TEXT,
		billed_service_tier TEXT,
		effective_reasoning_effort TEXT, model_mapping_applied INTEGER DEFAULT 0,
		stream INTEGER DEFAULT 0, status_code INTEGER, success INTEGER DEFAULT 0,
		failure_attribution TEXT, error_code TEXT, error_message TEXT,
		first_token_ms INTEGER, duration_ms INTEGER,
		input_tokens BIGINT, output_tokens BIGINT, cache_read_tokens BIGINT,
		input_audio_tokens INTEGER, output_audio_tokens INTEGER,
		tts_input_chars BIGINT DEFAULT 0, audio_input_seconds DOUBLE PRECISION DEFAULT 0,
		output_video_seconds DOUBLE PRECISION DEFAULT 0,
		cost_usd DOUBLE PRECISION, created_at TEXT NOT NULL)
		PARTITION BY RANGE (created_at);
`

const testSchema = `
	CREATE TABLE system_settings (system_account_id TEXT NOT NULL, key TEXT NOT NULL, value_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (system_account_id, key));
	CREATE TABLE usage_stats_daily (
		system_account_id TEXT NOT NULL, scope_type TEXT NOT NULL, scope_id TEXT NOT NULL, stat_date TEXT NOT NULL,
		request_count REAL NOT NULL DEFAULT 0, success_count REAL NOT NULL DEFAULT 0, error_count REAL NOT NULL DEFAULT 0,
		input_tokens REAL NOT NULL DEFAULT 0, output_tokens REAL NOT NULL DEFAULT 0, cache_read_tokens REAL NOT NULL DEFAULT 0,
		cache_read_cost_usd REAL NOT NULL DEFAULT 0, cache_write_tokens REAL NOT NULL DEFAULT 0,
		cache_write_1h_tokens REAL NOT NULL DEFAULT 0, cache_write_cost_usd REAL NOT NULL DEFAULT 0,
		thinking_tokens REAL NOT NULL DEFAULT 0, input_image_tokens REAL NOT NULL DEFAULT 0,
		output_image_tokens REAL NOT NULL DEFAULT 0,
		input_audio_tokens REAL NOT NULL DEFAULT 0, output_audio_tokens REAL NOT NULL DEFAULT 0,
		tts_input_chars REAL NOT NULL DEFAULT 0, audio_input_seconds REAL NOT NULL DEFAULT 0,
		output_video_seconds REAL NOT NULL DEFAULT 0,
		total_cost_usd REAL NOT NULL DEFAULT 0,
		duration_ms_sum REAL NOT NULL DEFAULT 0, duration_ms_count REAL NOT NULL DEFAULT 0,
		first_token_ms_sum REAL NOT NULL DEFAULT 0, first_token_ms_count REAL NOT NULL DEFAULT 0,
		last_used_at TEXT, PRIMARY KEY (system_account_id, scope_type, scope_id, stat_date));
	CREATE VIEW usage_scope_daily_prefix AS
		WITH RECURSIVE scopes AS (
			SELECT DISTINCT system_account_id, scope_type, scope_id FROM usage_stats_daily
		), calendar(system_account_id, scope_type, scope_id, stat_date) AS (
			SELECT system_account_id, scope_type, scope_id, '2020-01-01' FROM scopes
			UNION ALL
			SELECT system_account_id, scope_type, scope_id, date(stat_date, '+1 day')
			FROM calendar WHERE stat_date < '2030-12-31'
		)
		SELECT calendar.system_account_id, calendar.scope_type, calendar.scope_id, calendar.stat_date,
			COALESCE(SUM(daily.request_count) OVER w, 0) AS request_count,
			COALESCE(SUM(daily.input_tokens) OVER w, 0) AS input_tokens,
			COALESCE(SUM(daily.output_tokens) OVER w, 0) AS output_tokens,
			COALESCE(SUM(daily.cache_read_tokens) OVER w, 0) AS cache_read_tokens,
			COALESCE(SUM(daily.cache_read_cost_usd) OVER w, 0) AS cache_read_cost_usd,
			COALESCE(SUM(daily.cache_write_tokens) OVER w, 0) AS cache_write_tokens,
			COALESCE(SUM(daily.cache_write_1h_tokens) OVER w, 0) AS cache_write_1h_tokens,
			COALESCE(SUM(daily.cache_write_cost_usd) OVER w, 0) AS cache_write_cost_usd,
			COALESCE(SUM(daily.thinking_tokens) OVER w, 0) AS thinking_tokens,
			COALESCE(SUM(daily.input_image_tokens) OVER w, 0) AS input_image_tokens,
			COALESCE(SUM(daily.output_image_tokens) OVER w, 0) AS output_image_tokens,
			COALESCE(SUM(daily.input_audio_tokens) OVER w, 0) AS input_audio_tokens,
			COALESCE(SUM(daily.output_audio_tokens) OVER w, 0) AS output_audio_tokens,
			COALESCE(SUM(daily.tts_input_chars) OVER w, 0) AS tts_input_chars,
			COALESCE(SUM(daily.audio_input_seconds) OVER w, 0) AS audio_input_seconds,
			COALESCE(SUM(daily.output_video_seconds) OVER w, 0) AS output_video_seconds,
			COALESCE(SUM(daily.total_cost_usd) OVER w, 0) AS total_cost_usd,
			MAX(daily.last_used_at) OVER w AS last_used_at
		FROM calendar
		LEFT JOIN usage_stats_daily daily
			ON daily.system_account_id = calendar.system_account_id
			AND daily.scope_type = calendar.scope_type
			AND daily.scope_id = calendar.scope_id
			AND daily.stat_date = calendar.stat_date
		WINDOW w AS (PARTITION BY calendar.system_account_id, calendar.scope_type, calendar.scope_id ORDER BY calendar.stat_date ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW);
	CREATE TABLE usage_overview_trend_windows (
		system_account_id TEXT NOT NULL, window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL,
		bucket_key TEXT NOT NULL, request_count REAL NOT NULL DEFAULT 0, error_count REAL NOT NULL DEFAULT 0,
		duration_ms_sum REAL NOT NULL DEFAULT 0, duration_ms_count REAL NOT NULL DEFAULT 0,
		PRIMARY KEY (system_account_id, window_key, start_date, end_date, bucket_key));
	CREATE TABLE usage_overview_summary_windows (
		system_account_id TEXT NOT NULL, window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL,
		request_count REAL NOT NULL DEFAULT 0, success_count REAL NOT NULL DEFAULT 0, error_count REAL NOT NULL DEFAULT 0,
		input_tokens REAL NOT NULL DEFAULT 0, output_tokens REAL NOT NULL DEFAULT 0, cache_read_tokens REAL NOT NULL DEFAULT 0,
		total_cost_usd REAL NOT NULL DEFAULT 0, duration_ms_sum REAL NOT NULL DEFAULT 0, duration_ms_count REAL NOT NULL DEFAULT 0,
		first_token_ms_sum REAL NOT NULL DEFAULT 0, first_token_ms_count REAL NOT NULL DEFAULT 0,
		PRIMARY KEY (system_account_id, window_key, start_date, end_date));
	CREATE TABLE usage_model_rank_windows (
		system_account_id TEXT NOT NULL, window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL,
		rank INTEGER NOT NULL, provider_code TEXT NOT NULL, model TEXT NOT NULL, request_count REAL NOT NULL DEFAULT 0,
		input_tokens REAL NOT NULL DEFAULT 0, output_tokens REAL NOT NULL DEFAULT 0, total_cost_usd REAL NOT NULL DEFAULT 0,
		PRIMARY KEY (system_account_id, window_key, start_date, end_date, rank));
	CREATE TABLE usage_error_rank_windows (
		system_account_id TEXT NOT NULL, window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL,
		rank INTEGER NOT NULL, provider_code TEXT NOT NULL, error_code TEXT, status_code INTEGER, error_message TEXT,
		error_count REAL NOT NULL DEFAULT 0, PRIMARY KEY (system_account_id, window_key, start_date, end_date, rank));
	CREATE TABLE usage_stats_hourly (
		system_account_id TEXT NOT NULL, scope_type TEXT NOT NULL, scope_id TEXT NOT NULL, stat_hour TEXT NOT NULL,
		request_count REAL NOT NULL DEFAULT 0, duration_ms_sum REAL NOT NULL DEFAULT 0, duration_ms_count REAL NOT NULL DEFAULT 0,
		duration_ms_max REAL, first_token_ms_sum REAL NOT NULL DEFAULT 0, first_token_ms_count REAL NOT NULL DEFAULT 0,
		first_token_ms_max REAL, PRIMARY KEY (system_account_id, scope_type, scope_id, stat_hour));
	CREATE TABLE usage_rank_snapshots (
		system_account_id TEXT NOT NULL, scope_type TEXT NOT NULL, window_key TEXT NOT NULL, metric TEXT NOT NULL,
		snapshot_at TEXT NOT NULL, rank INTEGER NOT NULL, scope_id TEXT NOT NULL, metric_value REAL NOT NULL DEFAULT 0,
		PRIMARY KEY (system_account_id, scope_type, window_key, metric, snapshot_at, rank));
	CREATE TABLE ai_performance_summary_windows (
		system_account_id TEXT NOT NULL, window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL,
		request_count REAL NOT NULL DEFAULT 0, first_token_ms_sum REAL NOT NULL DEFAULT 0,
		first_token_ms_count REAL NOT NULL DEFAULT 0, first_token_ms_max REAL, duration_ms_sum REAL NOT NULL DEFAULT 0,
		duration_ms_count REAL NOT NULL DEFAULT 0, duration_ms_max REAL,
		PRIMARY KEY (system_account_id, window_key, start_date, end_date));
	CREATE TABLE account_health_hourly (
		account_id TEXT NOT NULL, stat_hour TEXT NOT NULL, status TEXT NOT NULL, last_observed_at TEXT,
		status_code INTEGER, error_code TEXT, error_message TEXT, PRIMARY KEY (account_id, stat_hour));
	CREATE TABLE usage_scope_range_windows (
		system_account_id TEXT NOT NULL, scope_type TEXT NOT NULL, scope_id TEXT NOT NULL,
		start_date TEXT NOT NULL, end_date TEXT NOT NULL, request_count REAL NOT NULL DEFAULT 0,
		input_tokens REAL NOT NULL DEFAULT 0, output_tokens REAL NOT NULL DEFAULT 0,
		cache_read_tokens REAL NOT NULL DEFAULT 0, cache_read_cost_usd REAL NOT NULL DEFAULT 0,
		cache_write_tokens REAL NOT NULL DEFAULT 0, cache_write_1h_tokens REAL NOT NULL DEFAULT 0,
		cache_write_cost_usd REAL NOT NULL DEFAULT 0, thinking_tokens REAL NOT NULL DEFAULT 0,
		input_image_tokens REAL NOT NULL DEFAULT 0, output_image_tokens REAL NOT NULL DEFAULT 0,
		total_cost_usd REAL NOT NULL DEFAULT 0, last_used_at TEXT,
		PRIMARY KEY (system_account_id, scope_type, scope_id, start_date, end_date));
	CREATE TABLE system_metrics_trend_windows (
		window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL, bucket_key TEXT NOT NULL,
		sample_count REAL NOT NULL DEFAULT 0, cpu_percent_sum REAL NOT NULL DEFAULT 0, memory_used_percent_sum REAL NOT NULL DEFAULT 0,
		network_rx_bytes_per_sec_sum REAL NOT NULL DEFAULT 0, network_rx_bytes_per_sec_count REAL NOT NULL DEFAULT 0,
		network_tx_bytes_per_sec_sum REAL NOT NULL DEFAULT 0, network_tx_bytes_per_sec_count REAL NOT NULL DEFAULT 0,
		PRIMARY KEY (window_key, start_date, end_date, bucket_key));
	CREATE TABLE process_event_loop_samples (
		id TEXT PRIMARY KEY, process_role TEXT NOT NULL, process_pid INTEGER, sampled_at TEXT NOT NULL,
		event_loop_lag_ms REAL, process_rss_bytes REAL, process_heap_used_bytes REAL, process_heap_total_bytes REAL);
	CREATE TABLE process_event_loop_trend_windows (
		window_key TEXT NOT NULL, start_date TEXT NOT NULL, end_date TEXT NOT NULL, bucket_key TEXT NOT NULL,
		process_role TEXT NOT NULL, sample_count REAL NOT NULL DEFAULT 0, event_loop_lag_ms_sum REAL NOT NULL DEFAULT 0,
		event_loop_lag_ms_count REAL NOT NULL DEFAULT 0, event_loop_lag_ms_max REAL,
		process_rss_bytes_sum REAL NOT NULL DEFAULT 0, process_rss_bytes_max REAL,
		process_heap_used_bytes_sum REAL NOT NULL DEFAULT 0, process_heap_used_bytes_max REAL,
		process_heap_total_bytes_sum REAL NOT NULL DEFAULT 0, process_heap_total_bytes_max REAL,
		PRIMARY KEY (window_key, start_date, end_date, bucket_key, process_role));
	CREATE TABLE resource_authorizations (
		id TEXT PRIMARY KEY, resource_type TEXT NOT NULL, resource_id TEXT NOT NULL,
		resource_owner_system_account_id TEXT NOT NULL, grantee_system_account_id TEXT NOT NULL,
		status TEXT NOT NULL, expires_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
	CREATE TABLE accounts (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, system_account_id TEXT NOT NULL, vendor_code TEXT,
		type TEXT NOT NULL, status TEXT NOT NULL, deleted_at TEXT, proxy_profile_id TEXT,
		authorization_instance_source_account_id TEXT, authorization_instance_authorization_id TEXT,
		authorization_instance_owner_system_account_id TEXT, last_used_at TEXT,
		last_health_check_at TEXT, last_health_success_at TEXT, next_health_check_at TEXT,
		background_probe_enabled INTEGER NOT NULL DEFAULT 1);
	CREATE TABLE system_accounts (id TEXT PRIMARY KEY, username TEXT NOT NULL, display_name TEXT);
	CREATE TABLE vendors (code TEXT PRIMARY KEY, name TEXT NOT NULL);
	CREATE TABLE api_keys (id TEXT PRIMARY KEY, name TEXT NOT NULL, system_account_id TEXT NOT NULL);
	CREATE TABLE groups (id TEXT PRIMARY KEY, name TEXT NOT NULL, system_account_id TEXT NOT NULL);
`

type testFixture struct {
	deps *Deps
	db   *sql.DB
	now  time.Time
}

// newFixture 是测试夹具入口：pgtestkit 每测试独立库 + pgTestSchema（生产
// schema 形态），时区源走 juhe_business 限定表（与生产组合根一致）。连接串
// 由 pgtestkit 自 .local dev env 解析，内容不进入任何文件、日志或断言。
func newFixture(t *testing.T) *testFixture {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, pgTestSchema)
		return err
	})
	if _, err := db.Exec(`INSERT INTO juhe_business.system_settings (system_account_id, key, value_json, updated_at) VALUES ('sys_admin', 'usageStatsTimezone', '"UTC"', '2026-01-01T00:00:00.000Z')`); err != nil {
		t.Fatalf("seed timezone: %v", err)
	}
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	fixture := &testFixture{db: db, now: now}
	fixture.deps = &Deps{
		Business: db,
		Stats:    db,
		Now:      func() time.Time { return fixture.now },
		Timezone: NewSystemSettingsTimezoneSource(db),
	}
	return fixture
}

// newSQLiteFixture 是组B测试（usage 分片文件读面、PRAGMA 只读句柄、NULL rank
// 快照形态等 SQLite-only 臂/形态）的夹具入口：原 :memory: SQLite 形态原样
// 保留（无 schema 限定表、PGDialect=false、无前缀时区源），随生产 sqlite 臂
// 删除批次同批退役，不得再新增消费方。

// invoke runs a wrapped handler with an injected auth context (the authsys
// session wrappers are exercised by their own package tests).
func invoke(t *testing.T, handler http.HandlerFunc, method, target string, auth *authsys.AuthContext) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, nil)
	if auth != nil {
		request = request.WithContext(authsys.WithAuthContext(request.Context(), auth))
	}
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder
}

func adminAuth(role string) *authsys.AuthContext {
	if role == "" {
		role = "admin"
	}
	return &authsys.AuthContext{SystemAccountID: "sys-admin-1", Username: "admin", DisplayName: "Admin", Role: role, SessionID: "s1"}
}

func userAuth() *authsys.AuthContext {
	return &authsys.AuthContext{SystemAccountID: "sys-user-1", Username: "user", DisplayName: "User", Role: "user", SessionID: "s2"}
}

func decodeBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return payload
}

func dataMap(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	data, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("payload has no data object: %#v", payload)
	}
	return data
}

func TestUsageOverviewSummaryReadsTodayDailyBucket(t *testing.T) {
	fixture := newFixture(t)
	_, err := fixture.db.Exec(`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date,
		request_count, success_count, error_count, input_tokens, output_tokens, total_cost_usd,
		duration_ms_sum, duration_ms_count, first_token_ms_sum, first_token_ms_count)
		VALUES ('global', 'system_account', 'global', '2026-09-04', 10, 8, 2, 100, 50, 1.25, 4000, 10, 900, 9)`)
	if err != nil {
		t.Fatalf("seed daily: %v", err)
	}
	handler := fixture.deps.overviewSectionHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/usage-overview/summary?startDate=2026-09-04&endDate=2026-09-04", adminAuth("super_admin"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("summary not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	data := dataMap(t, decodeBody(t, recorder))
	summary := data["summary"].(map[string]any)
	if summary["requestCount"] != float64(10) || summary["errorCount"] != float64(2) {
		t.Fatalf("summary counters wrong: %#v", summary)
	}
	if summary["errorRate"] != 0.2 || summary["totalTokens"] != float64(150) {
		t.Fatalf("summary ratios wrong: %#v", summary)
	}
	if summary["averageDurationMs"] != float64(400) || summary["averageFirstTokenMs"] != float64(100) {
		t.Fatalf("summary averages wrong: %#v", summary)
	}
	rangeData, ok := data["range"].(map[string]any)
	if !ok || rangeData["maxDays"] != float64(31) {
		t.Fatalf("summary range wrong: %#v", data["range"])
	}
}

func TestUsageOverviewSummaryHistoricalReadsSummaryWindow(t *testing.T) {
	fixture := newFixture(t)
	yesterday := "2026-09-01"
	_, err := fixture.db.Exec(`INSERT INTO juhe_stats.usage_overview_summary_windows (system_account_id, window_key, start_date, end_date,
		request_count, success_count, error_count, input_tokens, output_tokens, cache_read_tokens, total_cost_usd,
		duration_ms_sum, duration_ms_count, first_token_ms_sum, first_token_ms_count)
		VALUES ('global', '2026-09-01:2026-09-01', '2026-09-01', '2026-09-01', 4, 4, 0, 10, 5, 1, 0.5, 80, 4, 20, 2)`)
	if err != nil {
		t.Fatalf("seed window: %v", err)
	}
	handler := fixture.deps.overviewSectionHandler(false)
	target := "/__aisys__/api/stats/usage-overview/summary?startDate=" + yesterday + "&endDate=" + yesterday
	recorder := invoke(t, handler, http.MethodGet, target, adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("historical summary not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	summary := dataMap(t, decodeBody(t, recorder))["summary"].(map[string]any)
	if summary["requestCount"] != float64(4) || summary["averageDurationMs"] != float64(20) {
		t.Fatalf("historical summary wrong: %#v", summary)
	}
}

func TestUsageOverviewDateContract(t *testing.T) {
	fixture := newFixture(t)
	handler := fixture.deps.overviewSectionHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/usage-overview/summary?startDate=20260901", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid date not 400: %d", recorder.Code)
	}
	if got := decodeBody(t, recorder)["message"]; got != "开始日期格式应为 YYYY-MM-DD" {
		t.Fatalf("invalid date message wrong: %#v", got)
	}
	recorder = invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/usage-overview/unknown", adminAuth(""))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unknown section not 404: %d", recorder.Code)
	}
}

func TestUsageOverviewDailyTrendFillsRange(t *testing.T) {
	fixture := newFixture(t)
	_, err := fixture.db.Exec(`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date,
		input_tokens, output_tokens, total_cost_usd) VALUES ('global', 'system_account', 'global', '2026-09-02', 7, 3, 2.5)`)
	if err != nil {
		t.Fatalf("seed daily: %v", err)
	}
	handler := fixture.deps.overviewSectionHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/usage-overview/daily-trend?startDate=2026-08-30&endDate=2026-09-03", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("daily trend not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	trend, ok := dataMap(t, decodeBody(t, recorder))["dailyTrend"].([]any)
	if !ok || len(trend) != 5 {
		t.Fatalf("daily trend length wrong: %#v", dataMap(t, decodeBody(t, recorder))["dailyTrend"])
	}
	first := trend[0].(map[string]any)
	seeded := trend[3].(map[string]any)
	if seeded["statDate"] != "2026-09-02" || first["totalTokens"] != float64(0) || seeded["totalTokens"] != float64(10) || seeded["totalCost"] != 2.5 {
		t.Fatalf("daily trend values wrong: %#v / %#v", first, seeded)
	}
}

func TestUsageOverviewHourlyAndErrorsWindows(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_stats.usage_overview_trend_windows (system_account_id, window_key, start_date, end_date, bucket_key, request_count, error_count, duration_ms_sum, duration_ms_count)
			VALUES ('global', '2026-09-04:2026-09-04', '2026-09-04', '2026-09-04', '2026-09-04T00', 6, 1, 3000, 6)`,
		`INSERT INTO juhe_stats.usage_error_rank_windows (system_account_id, window_key, start_date, end_date, rank, provider_code, error_code, status_code, error_message, error_count)
			VALUES ('global', '2026-09-04:2026-09-04', '2026-09-04', '2026-09-04', 1, 'openai', 'rate_limit_exceeded', 429, 'slow down', 3)`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.overviewSectionHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/usage-overview/hourly-trend?startDate=2026-09-04&endDate=2026-09-04", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("hourly trend not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	hourly := dataMap(t, decodeBody(t, recorder))["hourlyTrend"].([]any)
	if len(hourly) != 1 {
		t.Fatalf("hourly trend rows wrong: %#v", hourly)
	}
	point := hourly[0].(map[string]any)
	if point["statHour"] != "2026-09-04T00" || point["requestCount"] != float64(6) || point["averageDurationMs"] != float64(500) {
		t.Fatalf("hourly point wrong: %#v", point)
	}
	recorder = invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/usage-overview/errors?startDate=2026-09-04&endDate=2026-09-04", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("errors not 200: %d", recorder.Code)
	}
	errorsList := dataMap(t, decodeBody(t, recorder))["errors"].([]any)
	if len(errorsList) != 1 {
		t.Fatalf("errors rows wrong: %#v", errorsList)
	}
	errorPoint := errorsList[0].(map[string]any)
	if errorPoint["errorCode"] != "rate_limit_exceeded" || errorPoint["statusCode"] != float64(429) || errorPoint["errorCount"] != float64(3) {
		t.Fatalf("error point wrong: %#v", errorPoint)
	}
}

func TestUsageWindowContract(t *testing.T) {
	fixture := newFixture(t)
	recorder := invoke(t, fixture.deps.usageWindowHandler, http.MethodGet, "/__aisys__/api/stats/usage-window", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("usage-window not 200: %d", recorder.Code)
	}
	payload := dataMap(t, decodeBody(t, recorder))
	if payload["timezone"] != "UTC" || payload["endDate"] != "2026-09-04" || payload["days"] != float64(31) || payload["maxDays"] != float64(31) {
		t.Fatalf("usage-window payload wrong: %#v", payload)
	}
	if payload["startDate"] != "2026-08-05" {
		t.Fatalf("usage-window start wrong: %#v", payload)
	}
}

func TestMyStatsPinsScopeAndBlocksAdminRoutes(t *testing.T) {
	fixture := newFixture(t)
	handler := fixture.deps.overviewSectionHandler(true)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/my-stats/usage-overview/summary?systemAccountId=sys-admin-1", adminAuth("super_admin"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("my summary not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	// forceSelfAccessScope downgrades the role to "user"（路由内部
	// requireAdmin 的面已随 /system-metrics/* 家族删除，降级语义仍由
	// selfScopeSession 保持）。
	gate := fixture.deps.selfScopeSession()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := authsys.AuthContextFrom(r); auth == nil || auth.Role == "admin" || auth.Role == "super_admin" {
			t.Errorf("selfScopeSession 必须把角色降级为 user，实际 %#v", auth)
		}
		w.WriteHeader(http.StatusOK)
	}))
	recorder = invoke(t, gate.ServeHTTP, http.MethodGet, "/__aisys__/api/my-stats/usage-overview/summary", adminAuth("super_admin"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("downgraded self request not 200: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestUsageRecordsRejectsUnscopedAdminFilters(t *testing.T) {
	fixture := newFixture(t)
	handler := fixture.deps.usageRecordsListHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/usage-records?model=gpt-5", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("unscoped admin filter not 400: %d", recorder.Code)
	}
	if got := decodeBody(t, recorder)["message"]; got != "请先选择系统账户后筛选" {
		t.Fatalf("guard message wrong: %#v", got)
	}
	// my-usage-records pins the caller so the same filter is accepted.
	selfHandler := fixture.deps.usageRecordsListHandler(true)
	recorder = invoke(t, selfHandler, http.MethodGet, "/__aisys__/api/my-usage-records?model=gpt-5", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self usage-records not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	payload := dataMap(t, decodeBody(t, recorder))
	if payload["page"] != float64(1) || payload["pageSize"] != float64(50) || payload["total"] != float64(0) {
		t.Fatalf("usage-records page contract wrong: %#v", payload)
	}
	items, ok := payload["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("usage-records items wrong: %#v", payload["items"])
	}
}

// TestUsageRecordsInvalidDatesRejectBadRequest pins C1-C3: format- or
// calendar-invalid dates answer 400 with the usage-overview wording instead of
// silently dropping the time filter (which used to scan the whole history).
func TestUsageRecordsInvalidDatesRejectBadRequest(t *testing.T) {
	deps := &Deps{
		Now:      func() time.Time { return time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC) },
		Timezone: func(context.Context) (string, error) { return "UTC", nil },
	}
	handler := deps.usageRecordsListHandler(false)
	cases := []struct {
		query   string
		message string
	}{
		{"startDate=2026-2-3", "开始日期格式应为 YYYY-MM-DD"},
		{"startDate=20260901", "开始日期格式应为 YYYY-MM-DD"},
		{"startDate=2026-02-31", "开始日期格式应为 YYYY-MM-DD"},
		{"startDate=2026-13-01", "开始日期格式应为 YYYY-MM-DD"},
		{"endDate=2026-2-3", "结束日期格式应为 YYYY-MM-DD"},
		{"endDate=20260901", "结束日期格式应为 YYYY-MM-DD"},
		{"endDate=2026-02-31", "结束日期格式应为 YYYY-MM-DD"},
		{"endDate=2026-13-01", "结束日期格式应为 YYYY-MM-DD"},
	}
	for _, tc := range cases {
		recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/my-usage-records?"+tc.query, userAuth())
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d：%s", tc.query, recorder.Code, recorder.Body.String())
		}
		if got := decodeBody(t, recorder)["message"]; got != tc.message {
			t.Fatalf("%s 错误文案错误: %#v", tc.query, got)
		}
	}
}

// TestUsageRecordDateRangeKeepsValidContract pins that the strict validation
// above did not change legal-date behavior: same-day defaults, swapped bounds,
// single-sided backfill, today default and timezone-aware half-open intervals.
func TestUsageRecordDateRangeKeepsValidContract(t *testing.T) {
	deps := &Deps{
		Now:      func() time.Time { return time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC) },
		Timezone: func(context.Context) (string, error) { return "UTC", nil },
	}
	cases := []struct {
		values     url.Values
		start, end string
	}{
		{url.Values{"startDate": {"2026-09-04"}, "endDate": {"2026-09-04"}}, "2026-09-04T00:00:00.000Z", "2026-09-05T00:00:00.000Z"},
		{url.Values{"startDate": {"2026-09-04"}, "endDate": {"2026-09-01"}}, "2026-09-01T00:00:00.000Z", "2026-09-05T00:00:00.000Z"},
		{url.Values{"endDate": {"2026-09-02"}}, "2026-09-02T00:00:00.000Z", "2026-09-03T00:00:00.000Z"},
		{url.Values{"startDate": {"2026-09-02"}}, "2026-09-02T00:00:00.000Z", "2026-09-03T00:00:00.000Z"},
		{url.Values{}, "2026-09-04T00:00:00.000Z", "2026-09-05T00:00:00.000Z"},
	}
	for _, tc := range cases {
		start, end, err := deps.usageRecordDateRange(context.Background(), tc.values)
		if err != nil {
			t.Fatalf("%v 合法日期不应报错: %v", tc.values, err)
		}
		if start != tc.start || end != tc.end {
			t.Fatalf("%v 区间错误: %s..%s，期望 %s..%s", tc.values, start, end, tc.start, tc.end)
		}
	}
	// 时区契约：日边界按统计时区解释，区间仍是 [start-of-day, next-day)。
	shanghai := &Deps{
		Now:      func() time.Time { return time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC) },
		Timezone: func(context.Context) (string, error) { return "Asia/Shanghai", nil },
	}
	start, end, err := shanghai.usageRecordDateRange(context.Background(), url.Values{"startDate": {"2026-09-04"}, "endDate": {"2026-09-04"}})
	if err != nil || start != "2026-09-03T16:00:00.000Z" || end != "2026-09-04T16:00:00.000Z" {
		t.Fatalf("时区日边界错误: %s..%s err=%v", start, end, err)
	}
}

// TestUsageOverviewInvalidCalendarRejectsBadRequest pins C1-C5 for the
// usage-overview / ai-performance date contract: a regex-valid but
// calendar-invalid bound is a 400 instead of a silent fallback to today.
func TestUsageOverviewInvalidCalendarRejectsBadRequest(t *testing.T) {
	deps := &Deps{
		Now:      func() time.Time { return time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC) },
		Timezone: func(context.Context) (string, error) { return "UTC", nil },
	}
	overview := deps.overviewSectionHandler(false)
	cases := []struct {
		query   string
		message string
	}{
		{"startDate=2026-2-3", "开始日期格式应为 YYYY-MM-DD"},
		{"startDate=20260901", "开始日期格式应为 YYYY-MM-DD"},
		{"startDate=2026-02-31", "开始日期格式应为 YYYY-MM-DD"},
		{"startDate=2026-13-01", "开始日期格式应为 YYYY-MM-DD"},
		{"endDate=2026-02-31", "结束日期格式应为 YYYY-MM-DD"},
		{"endDate=2026-13-01", "结束日期格式应为 YYYY-MM-DD"},
	}
	for _, tc := range cases {
		recorder := invoke(t, overview, http.MethodGet, "/__aisys__/api/stats/usage-overview/summary?"+tc.query, adminAuth(""))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("usage-overview %s 应 400，实际 %d：%s", tc.query, recorder.Code, recorder.Body.String())
		}
		if got := decodeBody(t, recorder)["message"]; got != tc.message {
			t.Fatalf("usage-overview %s 错误文案错误: %#v", tc.query, got)
		}
	}
	// ai-performance 与 overview 共用同一 schema，非法日历日期同样 400。
	recorder := invoke(t, deps.aiPerformanceBaseHandler(false), http.MethodGet, "/__aisys__/api/stats/ai-performance?startDate=2026-02-31", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("ai-performance 非法日历应 400，实际 %d", recorder.Code)
	}
}

func TestAccountUsagePageAggregatesAndPaginates(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		// Owner account scope rows (global admin view): acct-b ranks first.
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd, last_used_at)
			VALUES ('global', 'account', 'acct-b', '2026-09-04', 30, 300, 200, 3.5, '2026-09-04T11:00:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd)
			VALUES ('global', 'account', 'acct-a', '2026-09-04', 10, 100, 50, 1)`,
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, vendor_code, account_type, status) VALUES ('acct-b', '账户B', 'sys-owner-2', 'openai', 'api_key', 'active')`,
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, vendor_code, account_type, status) VALUES ('acct-a', '账户A', 'sys-owner-1', 'openai', 'api_key', 'active')`,
		`INSERT INTO juhe_business.system_accounts (id, username, display_name) VALUES ('sys-owner-1', 'owner1', 'Owner One')`,
		`INSERT INTO juhe_business.system_accounts (id, username, display_name) VALUES ('sys-owner-2', 'owner2', 'Owner Two')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.accountUsageHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/account-usage?pageSize=1", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("account-usage not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	payload := dataMap(t, decodeBody(t, recorder))
	if payload["total"] != float64(2) || payload["hasMore"] != true || payload["pageSize"] != float64(1) {
		t.Fatalf("account-usage paging wrong: %#v", payload)
	}
	rows, ok := payload["rows"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("account-usage rows wrong: %#v", payload["rows"])
	}
	top := rows[0].(map[string]any)
	if top["id"] != "acct-b" || top["ownerSystemAccountId"] != "sys-owner-2" || top["systemAccountName"] != "Owner Two" {
		t.Fatalf("account-usage top row wrong: %#v", top)
	}
	rangeUsage := top["rangeUsage"].(map[string]any)
	if rangeUsage["requestCount"] != float64(30) || rangeUsage["totalCost"] != 3.5 || rangeUsage["totalTokens"] != float64(500) {
		t.Fatalf("range usage wrong: %#v", rangeUsage)
	}
}

// TestAccountUsagePageLastUsedUsesAnchorNotCalendarString 钉住统计时区边界：
// 东八区统计日 2026-09-04 的首条记录 UTC 时间仍是 09-03。范围末前缀有值、
// 范围前锚点无值时必须返回该时间；若按“UTC 字符串 > 本地日历日字符串”比较，
// 09-03T16:30 < 09-04 会被误判为范围外。
func TestAccountUsagePageLastUsedUsesAnchorNotCalendarString(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd, last_used_at)
			VALUES ('global', 'account', 'acct-tz', '2026-09-04', 1, 10, 5, 0.1, '2026-09-03T16:30:00.000Z')`,
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, vendor_code, account_type, status) VALUES ('acct-tz', '时区账户', 'sys-owner-1', 'openai', 'api_key', 'active')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.accountUsageHandler(false)
	recorder := invoke(t, handler, http.MethodGet,
		"/__aisys__/api/stats/account-usage?startDate=2026-09-04&endDate=2026-09-04&pageSize=10", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("account-usage not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	rows := dataMap(t, decodeBody(t, recorder))["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("account-usage rows wrong: %#v", rows)
	}
	rangeUsage := rows[0].(map[string]any)["rangeUsage"].(map[string]any)
	if rangeUsage["requestCount"] != float64(1) || rangeUsage["lastUsedAt"] != "2026-09-03T16:30:00.000Z" {
		t.Fatalf("范围 lastUsedAt 错误: %#v", rangeUsage)
	}
}

func TestAccountUsageSummaryScopedCaller(t *testing.T) {
	fixture := newFixture(t)
	if _, err := fixture.db.Exec(`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd)
		VALUES ('sys-user-1', 'system_account', 'sys-user-1', '2026-09-04', 5, 10, 5, 0.5)`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	handler := fixture.deps.accountUsageSummaryHandler(true)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/my-stats/account-usage/summary", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("my summary not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	summary := dataMap(t, decodeBody(t, recorder))["summary"].(map[string]any)
	if summary["requestCount"] != float64(5) || summary["totalCost"] != 0.5 {
		t.Fatalf("scoped summary wrong: %#v", summary)
	}
}

func TestAiHealthListReadsHourlyStrip(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, vendor_code, account_type, status, last_used_at, last_health_check_at, last_health_success_at, next_health_check_at) VALUES ('acct-a', '账户A', 'sys-user-1', 'openai', 'api_key', 'active', '2026-09-04T10:00:00.000Z', '2026-09-04T09:00:00.000Z', '2026-09-04T09:00:00.000Z', '2026-09-04T10:00:00.000Z')`,
		`INSERT INTO juhe_stats.account_health_hourly (account_id, stat_hour, status, last_observed_at)
			VALUES ('acct-a', '2026-09-04T10', 'success', '2026-09-04T10:30:00.000Z')`,
		`INSERT INTO juhe_stats.account_health_hourly (account_id, stat_hour, status, last_observed_at)
			VALUES ('acct-a', '2026-09-04T09', 'failure', '2026-09-04T09:30:00.000Z')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.aiHealthListHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-health?hours=24&page=1&pageSize=10", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("ai-health not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	payload := dataMap(t, decodeBody(t, recorder))
	items := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("ai-health items wrong: %#v", items)
	}
	account := items[0].(map[string]any)
	if account["id"] != "acct-a" || account["latestStatus"] != "success" || account["successHours"] != float64(1) || account["failureHours"] != float64(1) {
		t.Fatalf("ai-health account wrong: %#v", account)
	}
	if account["healthRate"] != float64(50) {
		t.Fatalf("ai-health rate wrong: %#v", account["healthRate"])
	}
	// 表头三字段恒取 accounts 业务投影字段（条带唯一读源后无 J1 latest 源；
	// 条带 last_observed_at 10:30 不遮盖业务投影 09:00）。
	if account["lastHealthCheckAt"] != "2026-09-04T09:00:00.000Z" || account["lastHealthSuccessAt"] != "2026-09-04T09:00:00.000Z" || account["nextHealthCheckAt"] != "2026-09-04T10:00:00.000Z" {
		t.Fatalf("ai-health header fields wrong: %#v / %#v / %#v", account["lastHealthCheckAt"], account["lastHealthSuccessAt"], account["nextHealthCheckAt"])
	}
	// 行内能力域标签数据源：缺省列为 chat（生产列 NOT NULL DEFAULT 'chat'）。
	if account["capabilityDomain"] != "chat" {
		t.Fatalf("ai-health capabilityDomain wrong: %#v", account["capabilityDomain"])
	}
	hours := account["hours"].([]any)
	if len(hours) != 24 {
		t.Fatalf("ai-health hour strip wrong: %d", len(hours))
	}
}

func TestAiHealthHourDetailContract(t *testing.T) {
	fixture := newFixture(t)
	handler := fixture.deps.aiHealthHourDetailHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-health/hour-detail?accountId=acct-a&statHour=2026-09-04T25", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid statHour not 400: %d", recorder.Code)
	}
	recorder = invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-health/hour-detail?accountId=ghost&statHour=2026-09-04T10", adminAuth(""))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("invisible account not 404: %d", recorder.Code)
	}
}

func TestAiPerformanceSeriesReadsHourly(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, duration_ms_sum, duration_ms_count, duration_ms_max, first_token_ms_sum, first_token_ms_count, first_token_ms_max)
			VALUES ('global', 'account', 'acct-a', '2026-09-04T10', 4, 400, 4, 150, 800, 4, 300)`,
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, vendor_code, account_type, status) VALUES ('acct-a', '账户A', 'sys-owner-1', 'openai', 'api_key', 'active')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.aiPerformanceSeriesHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-performance/series?startDate=2026-09-04&endDate=2026-09-04&accountIds=acct-a", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("series not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	payload := dataMap(t, decodeBody(t, recorder))
	series := payload["hourlySeries"].([]any)
	if len(series) != 1 {
		t.Fatalf("series wrong: %#v", series)
	}
	points := series[0].(map[string]any)["points"].([]any)
	if len(points) != 24 {
		t.Fatalf("series points wrong: %d", len(points))
	}
	point := points[10].(map[string]any)
	if point["statHour"] != "2026-09-04T10" || point["requestCount"] != float64(4) || point["maxDurationMs"] != float64(150) || point["averageFirstTokenMs"] != float64(200) {
		t.Fatalf("series point wrong: %#v", point)
	}
	// CSV rejection keeps the repeated-parameter contract.
	recorder = invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-performance/series?accountIds=acct-a,acct-b", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("csv accountIds not 400: %d", recorder.Code)
	}
	if got := decodeBody(t, recorder)["message"]; got != "accountIds 不接受 CSV，必须使用重复参数" {
		t.Fatalf("csv message wrong: %#v", got)
	}
}

func TestTimezoneMissingFailsClosed(t *testing.T) {
	// 空库（无 juhe_business.system_settings）：PG 臂时区源按缺行失败闭合。
	db := pgtestkit.New(t)
	deps := &Deps{Business: db, Stats: db, Now: func() time.Time { return time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC) }, Timezone: NewSystemSettingsTimezoneSource(db)}
	recorder := invoke(t, deps.usageWindowHandler, http.MethodGet, "/__aisys__/api/stats/usage-window", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("missing timezone not 500: %d", recorder.Code)
	}
}

var _ = errors.New
var _ = fmt.Sprintf
var _ = context.Background
var _ = url.Values{}

// TestAccountUsageRowAuthorizationProjectionAndNFKCKeyword locks in the
// BUG-0175 W4-C fixes on the account-usage page read:
//   - D-31: every row renders the authorization aggregate projection keys
//     (authorizationUsageAvailable=false, authorizationCount=0,
//     authorizationTeamCount=0) exactly like the Node windows path
//     (account-usage.repository.ts:364-366) instead of omitting them.
//   - D-82: the keyword is NFKC-normalized before the substring matching
//     (Node normalizeAccountUsageKeyword), so a full-width keyword matches
//     the canonical account name.
func TestAccountUsageRowAuthorizationProjectionAndNFKCKeyword(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd)
			VALUES ('global', 'account', 'acct-nfkc', '2026-09-04', 7, 70, 35, 0.7)`,
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, vendor_code, account_type, status) VALUES ('acct-nfkc', 'GPT账户', 'sys-owner-1', 'openai', 'api_key', 'active')`,
		`INSERT INTO juhe_business.system_accounts (id, username, display_name) VALUES ('sys-owner-1', 'owner1', 'Owner One')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	// 关键字 EXISTS 子查询 join 的 group_accounts 已随 pgTestSchema 就位
	// （juhe_business.group_accounts，生产 business schema 形态）。
	handler := fixture.deps.accountUsageHandler(false)

	// The full-width keyword ＧＰＴ NFKC-normalizes to GPT and matches.
	recorder := invoke(t, handler, http.MethodGet,
		"/__aisys__/api/stats/account-usage?keyword=%EF%BC%A7%EF%BC%B0%EF%BC%B4", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("account-usage keyword not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	payload := dataMap(t, decodeBody(t, recorder))
	rows, ok := payload["rows"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("NFKC keyword must match the account: %#v", payload["rows"])
	}
	top := rows[0].(map[string]any)
	if top["id"] != "acct-nfkc" {
		t.Fatalf("unexpected row: %#v", top)
	}
	if available, ok := top["authorizationUsageAvailable"]; !ok || available != false {
		t.Fatalf("authorizationUsageAvailable key missing or wrong: %#v", top)
	}
	if count, ok := top["authorizationCount"]; !ok || count != float64(0) {
		t.Fatalf("authorizationCount key missing or wrong: %#v", top)
	}
	if teamCount, ok := top["authorizationTeamCount"]; !ok || teamCount != float64(0) {
		t.Fatalf("authorizationTeamCount key missing or wrong: %#v", top)
	}

	// The raw (non-NFKC) form never matched before the fix; a keyword with no
	// candidate still renders an empty page instead of failing.
	recorder = invoke(t, handler, http.MethodGet,
		"/__aisys__/api/stats/account-usage?keyword=does-not-exist", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("account-usage empty keyword not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	payload = dataMap(t, decodeBody(t, recorder))
	if rows, ok = payload["rows"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("unknown keyword must return empty rows: %#v", payload["rows"])
	}
}
