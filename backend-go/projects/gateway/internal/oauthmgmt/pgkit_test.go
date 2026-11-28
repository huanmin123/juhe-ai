package oauthmgmt

// pgkit_test.go 是 oauthmgmt 测试迁真实 PG 的共享基建
// （PLAN-20261024T051925945Z SQLite 与内存模式彻底退役，aipublic/oauthmgmt
// 测试迁移切片，T65）：pgtestkit 每测试独立库 + 生产 store（juhe_business
// schema 限定 + $n 占位符，与生产 PG 装配同一方言；accounts/apikeys store
// 同为 PG 单态）。
//
// 分组处置（D9）：
//   - 组A（被测对象有 PG 臂且断言可逐字节保持）：HTTP/store 级测试走本文件
//     newOAuthMgmtPGDatabase 夹具，测试体断言逐字节保持；夹具 seed 与测试体
//     直连 db 的手写 SQL 经 fixtureBind 对齐生产 PG 臂（$n；裸表名由连接级
//     search_path=juhe_business 解析，生产 store 的 PG 臂本就 s.table 全限定）。
//     schema 列集与原共享夹具 testSchema 同一子集，类型逐表对齐 maintenance
//     生产 DDL（pg_schema_business_tables.go）；FK 按 accounts/apikeys 夹具
//     先例放宽（store 删除级联为显式 DELETE，seed 行不满足生产外键链）；
//     行为性约束逐字保留（idx_accounts_owner_name_unique 重名 409 映射依赖
//     约束名、models 的 scope/status CHECK、account_endpoint_modes 27 值词表、
//     account_lock_states / account_health_jobs_input_outbox /
//     account_circuit_outbox 的生产 CHECK）。原 sqlite 夹具的
//     accounts.client_compatibility / provider_protocol_profile_id 迁移壳列
//     随生产 accounts 退役不建（对应 seed 已同步收敛）。
//   - closed/不可达 DB 臂走 newUnreachablePGDatabase（accounts 包
//     w13a_patch_arms_test.go 先例：pgx Open 恒成功、首查连接拒绝）。
//
// 连接串由 pgtestkit 自 .local dev env 解析，内容不进入任何文件、日志或断言。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// oauthMgmtPGFixtureSchema 是 oauthmgmt 面测试的 PG schema。列集与原共享夹具
// testSchema 同一子集，类型照抄 maintenance 生产 DDL；FK 放宽与约束保留理由
// 见文件头注释。
const oauthMgmtPGFixtureSchema = `
	CREATE SCHEMA IF NOT EXISTS juhe_business;
	CREATE TABLE IF NOT EXISTS juhe_business.system_accounts (
      id text PRIMARY KEY,
      username text NOT NULL UNIQUE,
      display_name text NOT NULL,
      description text,
      role text NOT NULL DEFAULT 'user',
      status text NOT NULL DEFAULT 'active',
      password_hash text NOT NULL,
      must_change_password integer NOT NULL DEFAULT 0,
      image_generation_enabled integer NOT NULL DEFAULT 0,
      ai_account_limit integer CHECK (ai_account_limit BETWEEN 0 AND 1000000),
      expedited_account_limit integer CHECK (expedited_account_limit BETWEEN 0 AND 100),
      request_limits_json text,
      last_login_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.system_sessions (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      token_hash text NOT NULL UNIQUE,
      expires_at text NOT NULL,
      created_at text NOT NULL,
      last_seen_at text NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.vendors (
      id text PRIMARY KEY,
      code text NOT NULL UNIQUE,
      name text NOT NULL,
      description text,
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.proxy_profiles (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      description text,
      type text NOT NULL,
      host text NOT NULL,
      port integer NOT NULL,
      username text,
      password_encrypted text,
      enabled boolean NOT NULL DEFAULT true,
      test_status text NOT NULL DEFAULT 'unknown',
      latency_ms integer,
      outbound_ip text,
      outbound_region text,
      last_test_message text,
      last_tested_at timestamptz,
      pool_health_status text,
      pool_health_failure_streak integer NOT NULL DEFAULT 0,
      pool_health_checked_at timestamptz,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL
    );
	CREATE SEQUENCE IF NOT EXISTS juhe_business.account_proxy_lease_generation_seq;
	CREATE TABLE IF NOT EXISTS juhe_business.proxy_pools (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      description text,
      strategy text NOT NULL,
      enabled boolean NOT NULL DEFAULT true,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.proxy_pool_members (
      pool_id text NOT NULL,
      proxy_profile_id text NOT NULL,
      priority integer NOT NULL,
      weight integer NOT NULL DEFAULT 1,
      enabled boolean NOT NULL DEFAULT true,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL,
      PRIMARY KEY (pool_id, proxy_profile_id),
      UNIQUE (pool_id, priority)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_proxy_leases (
      account_id text PRIMARY KEY,
      pool_id text NOT NULL,
      proxy_profile_id text NOT NULL,
      generation bigint NOT NULL DEFAULT nextval('juhe_business.account_proxy_lease_generation_seq'),
      assignment_reason text NOT NULL,
      assigned_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.groups (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      description text,
      enabled integer NOT NULL DEFAULT 1,
      is_default integer NOT NULL DEFAULT 0,
      group_type text NOT NULL DEFAULT 'personal',
      group_kind text NOT NULL DEFAULT 'standard' CHECK (group_kind IN ('standard','super')),
      scheduling_policy_json text,
      created_at text NOT NULL,
      updated_at text NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.accounts (
      id text PRIMARY KEY,
      config_revision integer NOT NULL DEFAULT 1,
      dispatch_revision bigint NOT NULL DEFAULT 1 CHECK (dispatch_revision >= 1),
      circuit_projection_revision bigint NOT NULL DEFAULT 0 CHECK (circuit_projection_revision >= 0),
      system_account_id text NOT NULL,
      vendor_code text,
      connection_driver_code text,
      oauth_type text,
      protocol_code text NOT NULL,
      protocol_version text NOT NULL,
      name text NOT NULL,
      type text NOT NULL,
      status text NOT NULL DEFAULT 'pending_test',
      credentials_encrypted text NOT NULL,
      credential_fingerprint text,
      credential_mask text NOT NULL DEFAULT '',
      oauth_access_token_expires_at text,
      oauth_refresh_token_present integer NOT NULL DEFAULT 0,
      proxy_profile_id text,
      proxy_pool_id text,
      concurrency_limit integer NOT NULL DEFAULT 5000,
      rpm_limit integer NOT NULL DEFAULT 0,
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
      health_check_supported_model_id text,
      health_check_endpoint_mode text NOT NULL DEFAULT 'chat_json',
      health_check_failure_count integer NOT NULL DEFAULT 0,
      health_check_failure_started_at text,
      cooldown_retest_failure_count integer NOT NULL DEFAULT 0,
      cooldown_retest_observation_started_at text,
      cooldown_retest_generation text,
      cooldown_retest_last_at text,
      cooldown_retest_last_status_code integer,
      background_probe_enabled integer NOT NULL DEFAULT 1 CHECK (background_probe_enabled IN (0, 1)),
      temporary_unavailable_continuous_probe_enabled integer NOT NULL DEFAULT 1 CHECK (temporary_unavailable_continuous_probe_enabled IN (0, 1)),
      expedited_recovery_enabled integer NOT NULL DEFAULT 0 CHECK (expedited_recovery_enabled IN (0, 1)),
      capability_domain text NOT NULL DEFAULT 'chat' CHECK (capability_domain IN ('chat','video','audio','image','embedding','rerank')),
      health_check_connection_id text,
      last_health_check_at text,
      last_health_success_at text,
      last_health_check_status_code integer,
      last_health_check_error_code text,
      last_health_check_error_message text,
      last_health_check_trace_id text,
      stream_failure_count integer NOT NULL DEFAULT 0,
      stream_failure_window_started_at text,
      next_health_check_at text,
      balance_query_enabled integer NOT NULL DEFAULT 0,
      balance_query_next_refresh_at text,
      balance_query_config_json text NOT NULL DEFAULT '{}',
      authorization_instance_source_account_id text,
      authorization_instance_authorization_id text,
      authorization_instance_owner_system_account_id text,
      deleted_at text,
      deleted_by text,
      created_at text NOT NULL,
      updated_at text NOT NULL
    );
	CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_owner_name_unique
      ON juhe_business.accounts (system_account_id, name) WHERE deleted_at IS NULL;
	-- v27 检查模型 NULL 关系守卫（pg_schema_business_tables.go 原文，与 accounts
	-- 包夹具同款；夹具不建 accounts 复合外键，种子只需保证终态非 NULL）。
	CREATE OR REPLACE FUNCTION juhe_business.account_health_check_supported_model_guard()
	RETURNS trigger
	LANGUAGE plpgsql
	AS $$
	DECLARE
	  current_row RECORD;
	BEGIN
	  SELECT authorization_instance_authorization_id,
	         health_check_supported_model_id,
	         deleted_at
	    INTO current_row
	    FROM juhe_business.accounts
	   WHERE id = NEW.id;
	  IF NOT FOUND THEN
	    RETURN NEW;
	  END IF;
	  IF current_row.authorization_instance_authorization_id IS NOT NULL
	     AND current_row.health_check_supported_model_id IS NOT NULL THEN
	    RAISE EXCEPTION 'authorization instance account % must not carry health_check_supported_model_id', NEW.id
	      USING ERRCODE = '23514';
	  END IF;
	  IF current_row.authorization_instance_authorization_id IS NULL
	     AND current_row.deleted_at IS NULL
	     AND current_row.health_check_supported_model_id IS NULL THEN
	    RAISE EXCEPTION 'resource account % must set health_check_supported_model_id', NEW.id
	      USING ERRCODE = '23514';
	  END IF;
	  RETURN NEW;
	END;
	$$;
	DO $$
	BEGIN
	  IF NOT EXISTS (
	    SELECT 1
	    FROM pg_trigger t
	    JOIN pg_class c ON c.oid = t.tgrelid
	    JOIN pg_namespace n ON n.oid = c.relnamespace
	    WHERE n.nspname = 'juhe_business'
	      AND c.relname = 'accounts'
	      AND t.tgname = 'accounts_health_check_supported_model_guard'
	  ) THEN
	    EXECUTE 'CREATE CONSTRAINT TRIGGER accounts_health_check_supported_model_guard
	      AFTER INSERT OR UPDATE ON juhe_business.accounts
	      DEFERRABLE INITIALLY DEFERRED
	      FOR EACH ROW
	      EXECUTE FUNCTION juhe_business.account_health_check_supported_model_guard()';
	  END IF;
	END
	$$;
	CREATE TABLE IF NOT EXISTS juhe_business.group_accounts (
      system_account_id text NOT NULL,
      group_id text NOT NULL,
      account_id text NOT NULL,
      account_authorization_id text,
      local_priority integer NOT NULL DEFAULT 0,
      local_super_priority_enabled integer NOT NULL DEFAULT 0,
      local_fallback_enabled integer NOT NULL DEFAULT 0,
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      PRIMARY KEY (group_id, account_id)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.models (
      id text PRIMARY KEY,
      vendor_code text,
      public_model text NOT NULL,
      upstream_model text NOT NULL,
      scope text NOT NULL,
      system_account_id text,
      status text NOT NULL DEFAULT 'active',
      catalog_visible boolean NOT NULL DEFAULT true,
      catalog_order integer,
      release_date text,
      shutdown_date text,
      supported_endpoint_modes_json text NOT NULL DEFAULT '[]',
      supported_service_tiers_json text NOT NULL DEFAULT '[]',
      supported_reasoning_efforts_json text NOT NULL DEFAULT '[]',
      default_reasoning_effort text,
      codex_supported_reasoning_levels_json text NOT NULL DEFAULT '[]',
      codex_default_reasoning_level text,
      codex_multi_agent_version text,
      context_window_tokens integer,
      max_input_tokens integer,
      max_output_tokens integer,
      max_tokens integer,
      supports_prompt_caching boolean NOT NULL DEFAULT false,
      source text,
      pricing_notes text,
      capability_notes text,
      notes text,
      created_by text,
      updated_by text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      input_usd_per_1m double precision,
      output_usd_per_1m double precision,
      cached_input_usd_per_1m double precision,
      cache_write_usd_per_1m double precision,
      cache_write_1h_usd_per_1m double precision,
      cache_storage_usd_per_1m_per_hour double precision,
      service_tier_prices_json text NOT NULL DEFAULT '{}',
      long_context_input_token_threshold integer,
      long_context_input_token_threshold_inclusive boolean NOT NULL DEFAULT false,
      long_context_input_cost_multiplier double precision,
      long_context_output_cost_multiplier double precision,
      image_input_usd_per_1m double precision,
      image_output_usd_per_1m double precision,
      audio_input_usd_per_1m double precision,
      audio_output_usd_per_1m double precision,
      output_usd_per_image double precision,
      currency text NOT NULL DEFAULT 'USD',
      CHECK (status IN ('draft', 'active', 'disabled')),
      CHECK (scope IN ('builtin', 'global', 'personal')),
      CHECK (
        (scope = 'personal' AND system_account_id IS NOT NULL)
        OR (scope IN ('builtin', 'global') AND system_account_id IS NULL)
      )
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_supported_models (
      account_id text NOT NULL,
      id text NOT NULL,
      upstream_model text NOT NULL,
      match_mode text NOT NULL DEFAULT 'exact',
      catalog_model_id text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      CONSTRAINT account_supported_models_pkey PRIMARY KEY (account_id, id),
      CONSTRAINT account_supported_models_account_upstream_key UNIQUE (account_id, upstream_model),
      CONSTRAINT account_supported_models_match_mode_check CHECK (match_mode IN ('exact', 'prefix')),
      CONSTRAINT account_supported_models_upstream_model_nonempty_check CHECK (length(btrim(upstream_model)) > 0)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_connections (
      id text PRIMARY KEY,
      account_id text NOT NULL,
      connection_preset_code text NOT NULL,
      protocol_surface_code text,
      base_url text NOT NULL,
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      UNIQUE (account_id, connection_preset_code),
      UNIQUE (account_id, id)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_endpoint_modes (
      connection_id text NOT NULL,
      endpoint_mode text NOT NULL,
      PRIMARY KEY (connection_id, endpoint_mode),
      CHECK (endpoint_mode IN ('images_json', 'chat_json', 'chat_sse', 'responses_json', 'responses_sse', 'messages_json', 'messages_sse', 'message_token_counting', 'generate_content_json', 'generate_content_sse', 'interactions_json', 'interactions_sse', 'count_tokens', 'embed_content', 'embeddings_json', 'rerank_json', 'audio_speech', 'audio_transcription_json', 'video_create', 'video_get', 'video_content', 'video_cancel', 'audio_job_create', 'audio_job_get', 'audio_job_content', 'audio_job_cancel', 'realtime_session'))
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_entry_mappings (
      id text PRIMARY KEY,
      account_id text NOT NULL,
      source_model text NOT NULL,
      source_match_mode text NOT NULL DEFAULT 'exact',
      source_endpoint_family text NOT NULL,
      target_connection_id text NOT NULL,
      target_supported_model_id text NOT NULL,
      target_endpoint_family text NOT NULL,
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      CONSTRAINT account_entry_mappings_source_natural_key UNIQUE (account_id, source_model, source_endpoint_family),
      CONSTRAINT account_entry_mappings_source_match_mode_check CHECK (source_match_mode IN ('exact', 'prefix')),
      CONSTRAINT account_entry_mappings_enabled_check CHECK (enabled IN (0, 1))
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_tags (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      created_at text NOT NULL,
      updated_at text NOT NULL
    );
	CREATE UNIQUE INDEX IF NOT EXISTS idx_account_tags_owner_name_unique
      ON juhe_business.account_tags (system_account_id, name);
	CREATE TABLE IF NOT EXISTS juhe_business.account_tag_bindings (
      account_id text NOT NULL,
      tag_id text NOT NULL,
      system_account_id text NOT NULL,
      created_at text NOT NULL,
      PRIMARY KEY (account_id, tag_id)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_lock_states (
      account_id text PRIMARY KEY,
      enabled integer NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
      lock_state text NOT NULL DEFAULT 'UNLOCKED' CHECK (lock_state IN ('UNLOCKED', 'LOCKED_IDLE', 'ENGAGED', 'DEAD_CONFIRMED')),
      lock_death_timeout_seconds integer NOT NULL DEFAULT 300 CHECK (lock_death_timeout_seconds BETWEEN 30 AND 3600),
      lock_retry_interval_seconds integer NOT NULL DEFAULT 5 CHECK (lock_retry_interval_seconds BETWEEN 5 AND 30),
      incident_id text,
      generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
      incident_started_at text,
      deadline_at text,
      original_status text,
      provenance text,
      next_retry_at_ms bigint,
      lease_id text,
      lease_until_ms bigint,
      updated_at text NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_circuit_outbox (
      event_id text PRIMARY KEY,
      projection_key text NOT NULL,
      dedupe_key text NOT NULL,
      event_type text NOT NULL CHECK (event_type IN ('dispatch_revision_changed', 'incident_changed')),
      account_id text NOT NULL,
      account_runtime_key text NOT NULL,
      circuit_scope_key text,
      incident_id text,
      transition_id text NOT NULL,
      dispatch_revision bigint NOT NULL CHECK (dispatch_revision >= 1),
      generation bigint,
      ledger_revision bigint,
      status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'dispatched')),
      available_at_ms bigint NOT NULL,
      claim_token text,
      claimed_by text,
      claim_until_ms bigint,
      attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
      last_error_class text,
      acknowledged_at_ms bigint,
      created_at_ms bigint NOT NULL,
      updated_at_ms bigint NOT NULL,
      UNIQUE (projection_key, dedupe_key)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_health_jobs_input_versions (
      account_id text PRIMARY KEY,
      current_version integer NOT NULL CHECK (current_version >= 1),
      reserved_at text NOT NULL
    );
	CREATE TABLE IF NOT EXISTS juhe_business.account_health_jobs_input_outbox (
      event_id text PRIMARY KEY,
      account_id text NOT NULL,
      input_version integer NOT NULL CHECK (input_version >= 1),
      event_kind text NOT NULL CHECK (event_kind IN ('snapshot', 'tombstone')),
      reason text NOT NULL,
      config_revision integer NOT NULL CHECK (config_revision >= 1),
      dispatch_revision bigint NOT NULL CHECK (dispatch_revision >= 1),
      status text NOT NULL CHECK (status IN ('pending', 'leased', 'published', 'failed', 'superseded')),
      claim_token text,
      claimed_until text,
      attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
      available_at text NOT NULL,
      last_error text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      UNIQUE (account_id, input_version)
    );
	CREATE TABLE IF NOT EXISTS juhe_business.group_account_stats_dirty (
      group_id text PRIMARY KEY,
      reason text,
      updated_at text NOT NULL
    );
`

// newOAuthMgmtPGDatabase 创建 pgtestkit 隔离 PG 测试库、注入 oauthmgmt 夹具
// schema，并返回带 juhe_business search_path 的连接池（夹具/测试手写 SQL 的
// 裸表名由 search_path 解析；生产 store 的 PG 臂本就全限定名）。pgtestkit
// 自带连接池先行关闭，测试结束统一由 pgtestkit 删库。
func newOAuthMgmtPGDatabase(t *testing.T) *sql.DB {
	t.Helper()
	testDB := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, oauthMgmtPGFixtureSchema)
		return err
	})
	_ = testDB.DB.Close()
	pool, err := sql.Open("pgx", testDB.DSN+"&search_path=juhe_business")
	if err != nil {
		t.Fatalf("pgtestkit: 打开夹具连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// newUnreachablePGDatabase 返回一个已打开但底层不可达的 pgx 连接池（accounts
// 包 w13a_patch_arms_test.go 先例）：Open 恒成功，首次使用即连接拒绝，锁定
// closed/存储不可达臂的错误语义。
func newUnreachablePGDatabase(t *testing.T) *sql.DB {
	t.Helper()
	pool, err := sql.Open("pgx", "host=127.0.0.1 port=1 sslmode=disable connect_timeout=1")
	if err != nil {
		t.Fatalf("pgtestkit: 打开不可达连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// fixtureBind 把夹具/测试手写 SQL 的 ? 占位符按序改写为 $n（与生产 Store.bind
// 同一惯例；夹具 SQL 的字符串字面量不含 ?，计数不受字面量干扰）。
func fixtureBind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + itoa(index))
			index++
			continue
		}
		out.WriteByte(query[i])
	}
	return out.String()
}

// seedGuardSupportItem 为直插资源账户补 v27 检查模型锚点：落一行 exact 支持
// 项（id 约定 supmdl-seed-<accountID>，与各 INSERT 内联 FK 值一致），满足
// 延迟守卫触发器「资源账户终态非 NULL」。授权实例行保持 NULL，不走本助手。
func seedGuardSupportItem(t *testing.T, env *testEnv, accountID string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := env.db.Exec(fixtureBind(`INSERT INTO account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES (?, 'supmdl-seed-'||?, 'gpt-4o-mini', 'exact', ?, ?) ON CONFLICT DO NOTHING`),
		accountID, accountID, now, now); err != nil {
		t.Fatalf("seed support item %s: %v", accountID, err)
	}
}
