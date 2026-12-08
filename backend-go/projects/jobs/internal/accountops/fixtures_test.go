package accountops

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// newTestStore builds a PG-backed Store over a pgtestkit isolated database. The
// minimal business schema mirrors the production PG DDL in maintenance
// pg_schema_business_tables.go (juhe_business schema, column names/types/
// nullability/defaults aligned; CHECK/FK/UNIQUE not replicated). The OAuth and
// account_type columns are deliberately absent: revision 39 dropped them and
// the package must never reference them again.
func newTestStore(t *testing.T) (*Store, *sql.DB, func()) {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		if _, err := db.Exec(`CREATE SCHEMA IF NOT EXISTS juhe_business`); err != nil {
			return err
		}
		_, err := db.Exec(accountOpsFixtureSchema)
		return err
	})
	store, err := OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func() { _ = db.Close() }
	t.Cleanup(cleanup)
	return store, db, cleanup
}

// fixedClock / defaultNow keep the sweep and schedule tests deterministic.
type fixedClock struct{ current time.Time }

func (c *fixedClock) Now() time.Time { return c.current }

func defaultNow() time.Time { return time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC) }

const accountOpsFixtureSchema = `CREATE TABLE juhe_business.accounts (
	id text PRIMARY KEY,
	config_revision integer NOT NULL DEFAULT 1,
	dispatch_revision bigint NOT NULL DEFAULT 1,
	circuit_projection_revision bigint NOT NULL DEFAULT 0,
	system_account_id text NOT NULL,
	-- revision 45：vendor_code 列已删；夹具保持 driver 可空仅为 NULL 臂容错
	--（生产 NOT NULL，历史 vendor_code NULL 行随删列消失）。
	connection_driver_code text,
	name text NOT NULL,
	status text NOT NULL DEFAULT 'pending_test',
	credentials_encrypted text NOT NULL,
	credential_fingerprint text,
	credential_mask text NOT NULL DEFAULT '',
	proxy_profile_id text,
	proxy_pool_id text,
	concurrency_limit integer NOT NULL DEFAULT 5000,
	priority integer NOT NULL DEFAULT 0,
	super_priority_enabled integer NOT NULL DEFAULT 0,
	fallback_enabled integer NOT NULL DEFAULT 0,
	schedulable integer NOT NULL DEFAULT 1,
	availability_schedule_json text,
	availability_schedule_next_check_at text,
	availability_schedule_gate integer,
	notes text,
	account_expires_at text,
	last_used_at text,
	cooldown_until text,
	last_error_code text,
	last_error_message text,
	last_error_trace_id text,
	cooldown_retest_failure_count integer NOT NULL DEFAULT 0,
	cooldown_retest_observation_started_at text,
	cooldown_retest_generation text,
	cooldown_retest_last_at text,
	cooldown_retest_last_status_code integer,
	temporary_unavailable_continuous_probe_enabled integer NOT NULL DEFAULT 1,
	expedited_recovery_enabled integer NOT NULL DEFAULT 0,
	capability_domain text NOT NULL DEFAULT 'chat',
	health_check_connection_id text,
	health_check_supported_model_id text,
	health_check_endpoint_mode text,
	last_health_check_at text,
	next_health_check_at text,
	last_health_success_at text,
	health_check_failure_count integer NOT NULL DEFAULT 0,
	health_check_failure_started_at text,
	last_health_check_status_code integer,
	last_health_check_error_code text,
	last_health_check_error_message text,
	last_health_check_trace_id text,
	stream_failure_count integer NOT NULL DEFAULT 0,
	stream_failure_window_started_at text,
	balance_query_enabled integer NOT NULL DEFAULT 0,
	balance_query_config_json text NOT NULL DEFAULT '{}',
	balance_query_next_refresh_at text,
	authorization_instance_source_account_id text,
	authorization_instance_authorization_id text,
	authorization_instance_owner_system_account_id text,
	deleted_at text,
	deleted_by text,
	created_at text NOT NULL,
	updated_at text NOT NULL
);
CREATE TABLE juhe_business.account_connections (
	id text PRIMARY KEY,
	account_id text NOT NULL,
	connection_preset_code text NOT NULL DEFAULT '',
	protocol_surface_code text,
	base_url text NOT NULL DEFAULT '',
	enabled integer NOT NULL DEFAULT 1,
	created_at text NOT NULL DEFAULT '',
	updated_at text NOT NULL DEFAULT ''
);

CREATE TABLE juhe_business.api_keys (
	id text PRIMARY KEY,
	system_account_id text NOT NULL,
	route_strategy_id text NOT NULL,
	name text NOT NULL,
	description text,
	key_hash text NOT NULL,
	key_prefix text NOT NULL,
	key_suffix text NOT NULL,
	key_secret_encrypted text NOT NULL,
	status text NOT NULL DEFAULT 'active',
	is_default integer NOT NULL DEFAULT 0,
	purpose text NOT NULL DEFAULT 'general',
	expires_at text,
	quota_limits_json text,
	availability_schedule_json text,
	availability_schedule_next_check_at text,
	availability_schedule_gate integer,
	last_used_at text,
	created_at text NOT NULL,
	updated_at text NOT NULL
);

CREATE TABLE juhe_business.api_key_schedule_status_events (
	event_key text PRIMARY KEY,
	api_key_id text NOT NULL,
	status text NOT NULL,
	executed_at text NOT NULL
);

CREATE TABLE juhe_business.account_schedule_status_events (
	event_key text PRIMARY KEY,
	account_id text NOT NULL,
	status text NOT NULL,
	executed_at text NOT NULL
);

CREATE TABLE juhe_business.account_health_jobs_input_versions (
	account_id text PRIMARY KEY,
	current_version integer NOT NULL,
	reserved_at text NOT NULL
);

CREATE TABLE juhe_business.account_health_jobs_input_outbox (
	event_id text PRIMARY KEY,
	account_id text NOT NULL,
	input_version integer NOT NULL,
	event_kind text NOT NULL,
	reason text NOT NULL,
	config_revision integer NOT NULL,
	dispatch_revision bigint NOT NULL,
	status text NOT NULL,
	claim_token text,
	claimed_until text,
	attempt_count integer NOT NULL DEFAULT 0,
	available_at text NOT NULL,
	last_error text,
	created_at text NOT NULL,
	updated_at text NOT NULL
);

CREATE TABLE juhe_business.resource_authorization_grants (
	id text PRIMARY KEY,
	resource_type text NOT NULL,
	resource_id text NOT NULL,
	resource_owner_system_account_id text NOT NULL,
	grantee_type text NOT NULL,
	grantee_system_account_id text,
	grantee_team_id text,
	scope text NOT NULL DEFAULT 'use',
	status text NOT NULL DEFAULT 'active',
	remark text,
	expires_at text,
	created_by text NOT NULL,
	created_at text NOT NULL,
	revoked_by text,
	revoked_at text,
	expiry_cycle integer NOT NULL DEFAULT 0,
	ended_at text,
	ended_reason text,
	updated_at text NOT NULL
);

CREATE TABLE juhe_business.resource_authorization_sources (
	id text PRIMARY KEY,
	grant_id text,
	authorization_id text,
	status text NOT NULL DEFAULT 'pending',
	expiry_cycle integer NOT NULL DEFAULT 0,
	ended_at text,
	ended_reason text,
	updated_at text NOT NULL
);

CREATE SCHEMA IF NOT EXISTS juhe_stats;

-- B3-H11：排期开闸重建的小时额度窗口绑定与提交后打脏（列集对照 maintenance
-- pg_schema_business_tables.go / pg_schema_stats.go）。
CREATE TABLE juhe_business.request_quota_hourly_window_scope_bindings (
	system_account_id text NOT NULL,
	scope_type text NOT NULL,
	scope_id text NOT NULL,
	source_type text NOT NULL,
	source_id text NOT NULL,
	window_hours integer NOT NULL,
	created_at text NOT NULL,
	updated_at text NOT NULL,
	CHECK (window_hours BETWEEN 1 AND 720),
	CHECK (scope_type IN ('api_key', 'account_authorization', 'group_authorization', 'account_authorization_team', 'group_authorization_team')),
	CHECK (source_type IN ('api_key', 'resource_authorization_grant')),
	PRIMARY KEY (system_account_id, scope_type, scope_id),
	UNIQUE (source_type, source_id, system_account_id, scope_type, scope_id)
);

CREATE TABLE juhe_stats.usage_quota_hourly_window_dirty_scopes (
	system_account_id text NOT NULL,
	scope_type text NOT NULL,
	scope_id text NOT NULL DEFAULT '',
	generation bigint NOT NULL DEFAULT 1,
	first_dirty_at text NOT NULL,
	updated_at text NOT NULL,
	PRIMARY KEY (system_account_id, scope_type, scope_id)
);
`
