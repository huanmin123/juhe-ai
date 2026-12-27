// Code generated from the Node PostgreSQL storage sources. The statements
// in this file are a verbatim extract of one schema group from
// pg_schema.go's postgresSchemaStatements literal (see the header of
// pg_schema.go for the full provenance and execution model). The
// statements are data: do not hand-edit them and keep them byte-identical
// to the Node dump order.

package schema

// postgresSchemaBusinessTables holds the juhe_business DDL statements of
// the table-dependency phase in execution order: CREATE TABLE blocks,
// then ALTER TABLE / extension / guarded DO blocks, then CREATE OR
// REPLACE FUNCTION and trigger statements that tables depend on.
var postgresSchemaBusinessTables = []PGStatement{
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS system_accounts (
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
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS system_sessions (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      token_hash text NOT NULL UNIQUE,
      expires_at text NOT NULL,
      created_at text NOT NULL,
      last_seen_at text NOT NULL,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS global_settings (
      key text PRIMARY KEY,
      value_json text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS request_quota_hourly_window_configs (
      window_hours integer PRIMARY KEY,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      CHECK (window_hours BETWEEN 1 AND 720)
    )`,
	},
	{
		// vendors（供应商与上游协议面重构设计 §9.1）：providers 更名收敛，
		// 删除 parent_code 自引用层级；承载设计 §1.1 的十家真实厂商与 revision 42
		// seed 的 generic 行，已退役 generic_http 不入库。存量 providers 表由
		// 后续迁移命令处理，ensure 不写 DROP（破坏性动作收敛纪律）。
		SchemaName: "juhe_business",
		Source:     "vendors-table",
		SQL: `CREATE TABLE IF NOT EXISTS vendors (
      id text PRIMARY KEY,
      code text NOT NULL UNIQUE,
      name text NOT NULL,
      description text,
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		// models（供应商与上游协议面重构设计 §3）：provider_model_catalog 与
		// custom_provider_models 合并为唯一物理表。非价格列 34 + 价格列 17
		//（含 2026-10-30 T82 能力声明三列 supported_tools_by_protocol_json /
		// input_modalities_json / output_modalities_json，超出设计 :187 原清单
		// 的加法式扩展），列集以设计 :187 清单 + T82 三列为准；旧 `model` 列
		// 不保留（迁移写 upstream_model + public_model），旧
		// `mode`/`supported_api_protocols_json` 由 supported_endpoint_modes_json
		// 取代。价格/倍率 13 列 nullable double precision，
		// long_context_input_token_threshold 单独 nullable integer；
		// 六个 capability JSON 列 array CHECK、supported_tools_by_protocol_json
		// 与 service_tier_prices_json object CHECK；scope 收敛为 builtin/global，
		// 个人目录（personal）退役，system_account_id 不再存在。身份唯一走下方
		// 表达式唯一索引（COALESCE 空串归一）。存量旧表由迁移步骤 37 处理，
		// ensure 不写 DROP。
		SchemaName: "juhe_business",
		Source:     "models-table",
		SQL: `CREATE TABLE IF NOT EXISTS models (
      id text PRIMARY KEY,
      vendor_code text,
      public_model text NOT NULL,
      upstream_model text NOT NULL,
      scope text NOT NULL,
      status text NOT NULL DEFAULT 'active',
      catalog_visible boolean NOT NULL DEFAULT true,
      catalog_order integer,
      release_date text,
      shutdown_date text,
      supported_endpoint_modes_json text NOT NULL DEFAULT '[]',
      supported_service_tiers_json text NOT NULL DEFAULT '[]',
      supported_reasoning_efforts_json text NOT NULL DEFAULT '[]',
      supported_tools_by_protocol_json text NOT NULL DEFAULT '{}',
      input_modalities_json text NOT NULL DEFAULT '[]',
      output_modalities_json text NOT NULL DEFAULT '[]',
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
      media_pricing_json text,
      FOREIGN KEY (vendor_code) REFERENCES vendors(code),
      CHECK (status IN ('draft', 'active', 'disabled')),
      CONSTRAINT models_scope_check CHECK (scope IN ('builtin', 'global')),
      CHECK (jsonb_typeof(supported_endpoint_modes_json::jsonb) = 'array'),
      CHECK (jsonb_typeof(supported_service_tiers_json::jsonb) = 'array'),
      CHECK (jsonb_typeof(supported_reasoning_efforts_json::jsonb) = 'array'),
      CHECK (jsonb_typeof(supported_tools_by_protocol_json::jsonb) = 'object'),
      CHECK (jsonb_typeof(input_modalities_json::jsonb) = 'array'),
      CHECK (jsonb_typeof(output_modalities_json::jsonb) = 'array'),
      CHECK (jsonb_typeof(codex_supported_reasoning_levels_json::jsonb) = 'array'),
      CHECK (jsonb_typeof(service_tier_prices_json::jsonb) = 'object'),
      CHECK (
        media_pricing_json IS NULL
        OR jsonb_typeof(media_pricing_json::jsonb) = 'object'
      )
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS proxy_profiles (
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
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "proxy-pool-table",
		SQL: `CREATE TABLE IF NOT EXISTS proxy_pools (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      description text,
      strategy text NOT NULL CHECK (strategy IN ('round_robin', 'weighted')),
      enabled boolean NOT NULL DEFAULT true,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "proxy-pool-member-table",
		SQL: `CREATE TABLE IF NOT EXISTS proxy_pool_members (
      pool_id text NOT NULL REFERENCES proxy_pools(id) ON DELETE RESTRICT,
      proxy_profile_id text NOT NULL REFERENCES proxy_profiles(id) ON DELETE RESTRICT,
      priority integer NOT NULL CHECK (priority >= 0),
      weight integer NOT NULL DEFAULT 1 CHECK (weight BETWEEN 1 AND 100),
      enabled boolean NOT NULL DEFAULT true,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL,
      PRIMARY KEY (pool_id, proxy_profile_id),
      UNIQUE (pool_id, priority)
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS proxy_latency_projection_receipts (
      outcome_id text PRIMARY KEY,
      proxy_id text NOT NULL,
      input_version integer NOT NULL CHECK (input_version >= 1),
      disposition text NOT NULL CHECK (disposition IN ('applied', 'stale', 'ignored', 'rejected')),
      reason text,
      applied_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS proxy_latency_projection_cursors (
      consumer_key text PRIMARY KEY,
      stored_at text,
      outcome_id text,
      updated_at text NOT NULL,
      CHECK ((stored_at IS NULL AND outcome_id IS NULL) OR (stored_at IS NOT NULL AND outcome_id IS NOT NULL))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS response_inspection_policies (
      id text PRIMARY KEY,
      name text NOT NULL,
      enabled integer NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
      priority integer NOT NULL DEFAULT 100 CHECK (priority BETWEEN 1 AND 9999),
      scope_type text NOT NULL DEFAULT 'protocol',
      protocol_code text NOT NULL,
      provider_code text,
      match_json text NOT NULL CHECK (jsonb_typeof(match_json::jsonb) = 'object'),
      action text NOT NULL,
      notes text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      CHECK (scope_type IN ('protocol', 'provider')),
      CHECK (action IN ('observe', 'drop_event', 'retry_no_avoidance', 'retry_next_account', 'avoid_account_ttl', 'avoid_upstream_bucket_ttl')),
      CHECK (
        (scope_type = 'protocol' AND provider_code IS NULL)
        OR (scope_type = 'provider' AND provider_code IS NOT NULL)
      )
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS external_integration_sources (
      id text PRIMARY KEY,
      name text NOT NULL,
      status text NOT NULL DEFAULT 'active',
      scopes_json text NOT NULL DEFAULT '[]',
      rate_limits_json text NOT NULL DEFAULT '[]',
      expires_at text,
      notes text,
      last_used_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS external_integration_source_tokens (
      id text PRIMARY KEY,
      source_ref_id text NOT NULL,
      name text NOT NULL,
      token_hash text NOT NULL UNIQUE,
      token_secret_encrypted text NOT NULL,
      token_prefix text NOT NULL,
      token_suffix text NOT NULL,
      status text NOT NULL DEFAULT 'active',
      scopes_json text NOT NULL DEFAULT '[]',
      expires_at text,
      last_used_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      revoked_at text,
      FOREIGN KEY (source_ref_id) REFERENCES external_integration_sources(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS model_quality_policies (
      system_account_id text PRIMARY KEY,
      revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
      manual_enforcement_enabled integer NOT NULL DEFAULT 1 CHECK (manual_enforcement_enabled IN (0, 1)),
      penalty_threshold integer NOT NULL DEFAULT 70 CHECK (penalty_threshold BETWEEN 40 AND 100),
      penalty_action text NOT NULL DEFAULT 'fallback' CHECK (penalty_action IN ('disable', 'fallback', 'quality_isolate')),
      recovery_interval_minutes integer NOT NULL DEFAULT 10 CHECK (recovery_interval_minutes BETWEEN 10 AND 10080),
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_health_jobs_input_versions (
      account_id text PRIMARY KEY,
      current_version integer NOT NULL CHECK (current_version >= 1),
      reserved_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_health_jobs_input_outbox (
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
      UNIQUE (account_id, input_version),
      CHECK ((status = 'leased' AND claim_token IS NOT NULL AND claimed_until IS NOT NULL) OR (status <> 'leased' AND claim_token IS NULL AND claimed_until IS NULL))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_health_projection_cursors (
      consumer_key text PRIMARY KEY,
      observed_at text,
      outcome_id text,
      updated_at text NOT NULL,
      CHECK ((observed_at IS NULL AND outcome_id IS NULL) OR (observed_at IS NOT NULL AND outcome_id IS NOT NULL))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_balance_projection_cursors (
      consumer_key text PRIMARY KEY,
      observed_at text,
      outcome_id text,
      updated_at text NOT NULL,
      CHECK ((observed_at IS NULL AND outcome_id IS NULL) OR (observed_at IS NOT NULL AND outcome_id IS NOT NULL))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_tags (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_projection_viewer_health (
      viewer_system_account_id text PRIMARY KEY,
      projection_count integer NOT NULL CHECK (projection_count >= 0),
      oldest_projected_at text,
      next_transition_at text,
      is_current integer NOT NULL CHECK (is_current IN (0, 1)),
      updated_at text NOT NULL,
      FOREIGN KEY (viewer_system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_projection_dependency_health (
      dependency_name text PRIMARY KEY CHECK (dependency_name = 'runtime_state'),
      state text NOT NULL CHECK (state IN ('healthy', 'unavailable', 'recovering')),
      generation bigint NOT NULL CHECK (generation >= 1),
      reason text,
      updated_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_test_tasks (
      id text PRIMARY KEY,
      account_id text NOT NULL,
      account_name text NOT NULL,
      protocol_code text NOT NULL,
      protocol_version text NOT NULL,
      request_system_account_id text NOT NULL,
      request_role text NOT NULL,
      request_system_account_filter_id text,
      purpose text NOT NULL DEFAULT 'diagnostic' CHECK (purpose IN ('diagnostic', 'health_verification')),
      config_revision bigint,
      diagnostics text NOT NULL DEFAULT 'full',
      model text,
      test_endpoint_mode text,
      draft_account_encrypted text,
      status text NOT NULL DEFAULT 'queued',
      status_message text,
      result_json text,
      error_message text,
      health_writeback text CHECK (health_writeback IN ('applied', 'skipped_unknown', 'skipped_stale', 'skipped_canceled')),
      cancel_requested boolean NOT NULL DEFAULT false,
      queued_at timestamptz NOT NULL,
      queued_deadline_at timestamptz,
      started_at timestamptz,
      finished_at timestamptz,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-model-health-states",
		SQL: `CREATE TABLE IF NOT EXISTS account_model_health_states (
      account_id text NOT NULL,
      client_model text NOT NULL,
      client_endpoint_family text NOT NULL,
      final_upstream_model text NOT NULL,
      upstream_endpoint_mode text NOT NULL,
      config_revision bigint NOT NULL,
      status text NOT NULL CHECK (status IN ('normal', 'isolated')),
      last_outcome text NOT NULL CHECK (last_outcome IN ('success', 'failure', 'unknown')),
      last_checked_at timestamptz,
      last_success_at timestamptz,
      last_failure_at timestamptz,
      retry_eligible_at timestamptz,
      reason_code text,
      reason text,
      updated_at timestamptz NOT NULL,
      PRIMARY KEY (account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_test_sessions (
      id text PRIMARY KEY,
      request_system_account_id text NOT NULL,
      request_role text NOT NULL,
      request_system_account_filter_id text,
      status text NOT NULL DEFAULT 'running',
      cancel_reason text,
      last_heartbeat_at timestamptz NOT NULL,
      cancel_requested_at timestamptz,
      finished_at timestamptz,
      created_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL,
      CHECK (status IN ('running', 'canceled', 'expired', 'completed'))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_test_session_tasks (
      session_id text NOT NULL,
      task_id text NOT NULL,
      created_at timestamptz NOT NULL,
      PRIMARY KEY (session_id, task_id),
      FOREIGN KEY (session_id) REFERENCES account_test_sessions(id) ON DELETE CASCADE,
      FOREIGN KEY (task_id) REFERENCES account_test_tasks(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS system_teams (
      id text PRIMARY KEY,
      name text NOT NULL,
      description text,
      status text NOT NULL DEFAULT 'active',
      created_by text NOT NULL,
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS system_team_members (
      id text PRIMARY KEY,
      team_id text NOT NULL,
      system_account_id text NOT NULL,
      member_role text NOT NULL DEFAULT 'member',
      joined_at text NOT NULL,
      created_by text NOT NULL,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (team_id) REFERENCES system_teams(id) ON DELETE CASCADE,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE RESTRICT
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS resource_authorizations (
      id text PRIMARY KEY,
      resource_type text NOT NULL,
      resource_id text NOT NULL,
      resource_owner_system_account_id text NOT NULL,
      grantee_system_account_id text NOT NULL,
      scope text NOT NULL DEFAULT 'use',
      status text NOT NULL DEFAULT 'active',
      effective_source_type text,
      effective_source_team_id text,
			activated_at text,
      last_source_changed_at text,
      grantee_paused_at text,
      remark text,
      expires_at text,
      created_by text NOT NULL,
      created_at text NOT NULL,
      revoked_by text,
      revoked_at text,
      revoked_reason text,
      updated_at text NOT NULL,
      FOREIGN KEY (grantee_system_account_id) REFERENCES system_accounts(id) ON DELETE RESTRICT
    )`,
	},
	{
		// account_connections / account_endpoint_modes（供应商与上游协议面重构
		// 设计 §2.1）：每行连接面承载自己的 connection_preset_code 与 base_url，
		// endpoint mode 二元组正规化存储。建表顺序契约：account_connections 必
		// 须先于 accounts 建（accounts 的复合外键 (account_id,
		// health_check_connection_id) 内联引用本表 (account_id, id)），反向
		// account_id → accounts 外键由文件尾的守卫 DO 块补挂（PG 外键目标必须
		// 已存在，双方互引只能单边内联）。enabled 语义、行数上限与 mode 词表
		// 校验属应用层 registry；endpoint_mode CHECK 固定 §2.2 的 27 值（2026-11-20
		// 协议补齐批追加 embeddings_json / rerank_json）。
		SchemaName: "juhe_business",
		Source:     "account-connections-tables",
		SQL: `CREATE TABLE IF NOT EXISTS account_connections (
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
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-connections-tables",
		SQL: `CREATE TABLE IF NOT EXISTS account_endpoint_modes (
      connection_id text NOT NULL,
      endpoint_mode text NOT NULL,
      PRIMARY KEY (connection_id, endpoint_mode),
      FOREIGN KEY (connection_id) REFERENCES account_connections(id) ON DELETE CASCADE,
      CHECK (endpoint_mode IN ('images_json', 'chat_json', 'chat_sse', 'responses_json', 'responses_sse', 'messages_json', 'messages_sse', 'message_token_counting', 'generate_content_json', 'generate_content_sse', 'interactions_json', 'interactions_sse', 'count_tokens', 'embed_content', 'embeddings_json', 'rerank_json', 'audio_speech', 'audio_transcription_json', 'video_create', 'video_get', 'video_content', 'video_cancel', 'audio_job_create', 'audio_job_get', 'audio_job_content', 'audio_job_cancel', 'realtime_session'))
    )`,
	},
	{
		// account_endpoint_modes.endpoint_mode CHECK 增补 2026-11-20 协议补齐批
		//（embeddings_json / rerank_json → 27 值）。建表内联约束在存量库上不会
		// 被 CREATE TABLE IF NOT EXISTS 更新，必须按约束定义文本定位并重建：
		// 旧约束（25 值，缺 rerank_json）先删除，再按具名约束补上含新值的
		// 词表。建表 DDL 已含 27 值的新库：内联约束的 PG 自动名与本具名约束
		// 同名，第二步 IF NOT EXISTS 直接命中跳过；重复执行无副作用。
		SchemaName: "juhe_business",
		Source:     "account-endpoint-mode-pg-check",
		SQL: `DO $$
DECLARE
  legacy_constraint text;
BEGIN
  IF to_regclass('juhe_business.account_endpoint_modes') IS NOT NULL THEN
    SELECT c.conname INTO legacy_constraint
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'account_endpoint_modes'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%endpoint_mode%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%rerank_json%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'endpoint_mode'
          AND a.attnum = ANY(c.conkey)
      );
    IF legacy_constraint IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.account_endpoint_modes DROP CONSTRAINT %I', legacy_constraint);
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'account_endpoint_modes'
        AND c.conname = 'account_endpoint_modes_endpoint_mode_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.account_endpoint_modes ADD CONSTRAINT account_endpoint_modes_endpoint_mode_check CHECK (endpoint_mode IN (''images_json'', ''chat_json'', ''chat_sse'', ''responses_json'', ''responses_sse'', ''messages_json'', ''messages_sse'', ''message_token_counting'', ''generate_content_json'', ''generate_content_sse'', ''interactions_json'', ''interactions_sse'', ''count_tokens'', ''embed_content'', ''embeddings_json'', ''rerank_json'', ''audio_speech'', ''audio_transcription_json'', ''video_create'', ''video_get'', ''video_content'', ''video_cancel'', ''audio_job_create'', ''audio_job_get'', ''audio_job_content'', ''audio_job_cancel'', ''realtime_session''))';
    END IF;
  END IF;
END
$$`,
	},
	{
		// accounts 目标形态（设计 §2.1/§9.11，revision 38 已完成最后一批收敛；
		// revision 39 再退役账户类型维度）：无 provider_code /
		// provider_protocol_profile_id / client_compatibility /
		// protocol_code / protocol_version。account_type / oauth_type /
		// oauth_access_token_expires_at / oauth_refresh_token_present 四列只作为
		// revision 38 bootstrap 形状保留（fresh DDL 必须先建列，revision 38 的
		// Satisfied/Verify 才成立），由 revision 39
		// account-type-dimension-retirement 同事务 DROP；目标形状的协议身份由
		// 连接 preset registry surface 派生（shared/platform/accountidentity）。
		// account_type 的 DEFAULT 'api_key' 只服务 bootstrap 窗口：mockdata 等
		// 新写入方已不再写该列，若没有默认值，未走 upgrade 的 fresh EnsurePostgres
		// 库会在 NOT NULL 上直接失败。
		// health_check_connection_id /
		// health_check_endpoint_mode / health_check_supported_model_id 三列
		// nullable（设计 §10 硬规则：不得 NOT NULL，创建事务先插 accounts（三字段
		// 暂 NULL）、再写 connection/mode/support 关系，最后同一条 UPDATE 补齐——NOT NULL +
		// 复合外键会让 fresh 库任何插入顺序都无法创建账户）；
		// health_check_endpoint_mode CHECK 固定 §2.2 的 27 值（不得沿用旧
		// 25 值）。
		// revision 41 协议单选终态（账户协议单选与协议全名，
		// PLAN-20261201T020000000Z）：一个账户恰好一个协议，
		// accounts.protocol_face text NOT NULL CHECK 九值——chat 行落 4 个协议面
		// （chat_completions / responses / messages / generate_content），五域行
		// 落域名（video / audio / image / embedding / rerank），全表无 NULL。
		// 列级内联 CHECK 的 PG 自动名 accounts_protocol_face_check 与
		// revision 41 步骤重建的具名约束、ensure-schema 守卫 ALTER 同文同名
		// （形状指纹对齐）。revision 40 的可空加法列只是本终态的过渡形状：
		// 存量库由 revision 41 单事务回填 face、清洗词表外 mode 并补齐测试协议
		// 面能力集、SET NOT NULL（2026-12-02 多协议支持后不再收窄 mode）。
		// revision 45 vendor_code 退役终态（账户列表模型系列筛选与 vendor_code
		// 退役设计 §4.2，2026-12-08 用户裁决）：vendor_code 列、CHECK
		// accounts_vendor_driver_consistency_check 与 vendor_code→vendors 外键
		// 全部删除，连接身份唯一载体为 connection_driver_code NOT NULL（历史
		// CHECK 强制两者恒等，删列零语义变化；vendor_code 的存量库 DROP 由
		// revision 45 accounts-vendor-code-drop 步骤执行，fresh 库直接得到
		// 本终态形状）。vendors 表仍是模型/目录域实体，只是不再被 accounts 引用。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS accounts (
      id text PRIMARY KEY,
      config_revision integer NOT NULL DEFAULT 1,
      dispatch_revision bigint NOT NULL DEFAULT 1 CHECK (dispatch_revision >= 1),
      circuit_projection_revision bigint NOT NULL DEFAULT 0 CHECK (circuit_projection_revision >= 0 AND circuit_projection_revision <= dispatch_revision),
      system_account_id text NOT NULL,
      connection_driver_code text NOT NULL,
      oauth_type text,
      name text NOT NULL,
      account_type text NOT NULL DEFAULT 'api_key',
      status text NOT NULL DEFAULT 'pending_test',
      credentials_encrypted text NOT NULL,
      credential_fingerprint text,
      credential_mask text NOT NULL DEFAULT '',
      oauth_access_token_expires_at text,
      oauth_refresh_token_present integer NOT NULL DEFAULT 0,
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
      cooldown_retest_failure_count integer NOT NULL DEFAULT 0,
      cooldown_retest_observation_started_at text,
      cooldown_retest_generation text,
      cooldown_retest_last_at text,
      cooldown_retest_last_status_code integer,
      background_probe_enabled integer NOT NULL DEFAULT 1 CHECK (background_probe_enabled IN (0, 1)),
      temporary_unavailable_continuous_probe_enabled integer NOT NULL DEFAULT 1 CHECK (temporary_unavailable_continuous_probe_enabled IN (0, 1)),
      expedited_recovery_enabled integer NOT NULL DEFAULT 0 CHECK (expedited_recovery_enabled IN (0, 1)),
      capability_domain text NOT NULL DEFAULT 'chat' CHECK (capability_domain IN ('chat','video','audio','image','embedding','rerank')),
      protocol_face text NOT NULL CHECK (protocol_face IN ('chat_completions','responses','messages','generate_content','video','audio','image','embedding','rerank')),
      family_id text,
      health_check_connection_id text,
      health_check_supported_model_id text,
      health_check_endpoint_mode text CHECK (health_check_endpoint_mode IN ('images_json', 'chat_json', 'chat_sse', 'responses_json', 'responses_sse', 'messages_json', 'messages_sse', 'message_token_counting', 'generate_content_json', 'generate_content_sse', 'interactions_json', 'interactions_sse', 'count_tokens', 'embed_content', 'embeddings_json', 'rerank_json', 'audio_speech', 'audio_transcription_json', 'video_create', 'video_get', 'video_content', 'video_cancel', 'audio_job_create', 'audio_job_get', 'audio_job_content', 'audio_job_cancel', 'realtime_session')),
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
      deleted_data_cleared_at text,
      deleted_by text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (proxy_pool_id) REFERENCES proxy_pools(id) ON DELETE RESTRICT,
      FOREIGN KEY (authorization_instance_source_account_id) REFERENCES accounts(id),
      FOREIGN KEY (authorization_instance_authorization_id) REFERENCES resource_authorizations(id),
      FOREIGN KEY (id, health_check_connection_id) REFERENCES account_connections(account_id, id)
    )`,
	},
	qualityTargetsStatement,
	ModelHealthHourlyStatement,
	{
		// 检查模型 NULL 关系用延迟约束触发器而不是 CHECK：创建事务先插
		// accounts（检查模型暂 NULL）、再插支持项、最后回填；同表 CHECK 会立即
		// 校验并卡死这个顺序，而 PostgreSQL CHECK 不能声明 deferrable。
		// 关键点：约束触发器的每个行事件携带的是事件当时的 NEW 镜像；INSERT
		// 后再 UPDATE 回填时，排队的 INSERT 事件仍是 NULL。因此函数必须按
		// NEW.id 回查事务提交前的最终行状态，而不是直接读 NEW 的列值。
		// 触发器只在列存在时创建，迁移步骤回填后再执行同一 DO 块。
		SchemaName: "juhe_business",
		Source:     "accounts-health-check-supported-model-guard",
		SQL: `CREATE OR REPLACE FUNCTION juhe_business.account_health_check_supported_model_guard()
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
$$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-health-check-supported-model-guard-trigger",
		SQL: `DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business'
      AND table_name = 'accounts'
      AND column_name = 'health_check_supported_model_id'
  ) AND NOT EXISTS (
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
$$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "proxy-pool-lease-generation-sequence",
		SQL:        `CREATE SEQUENCE IF NOT EXISTS juhe_business.account_proxy_lease_generation_seq`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-proxy-lease-table",
		SQL: `CREATE TABLE IF NOT EXISTS account_proxy_leases (
      account_id text PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
      pool_id text NOT NULL REFERENCES proxy_pools(id) ON DELETE RESTRICT,
      proxy_profile_id text NOT NULL REFERENCES proxy_profiles(id) ON DELETE RESTRICT,
      generation bigint NOT NULL DEFAULT nextval('juhe_business.account_proxy_lease_generation_seq'),
      assignment_reason text NOT NULL CHECK (assignment_reason IN ('initial', 'member_unavailable', 'member_removed', 'pool_reassigned')),
      assigned_at timestamptz NOT NULL,
      updated_at timestamptz NOT NULL,
      FOREIGN KEY (pool_id, proxy_profile_id) REFERENCES proxy_pool_members(pool_id, proxy_profile_id) ON DELETE RESTRICT
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_lock_states (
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
      updated_at text NOT NULL,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      CHECK ((lock_state = 'UNLOCKED' AND enabled = 0) OR (lock_state <> 'UNLOCKED' AND enabled = 1))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS model_quality_schedules (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      account_id text NOT NULL,
      model text NOT NULL,
	      interval_minutes integer NOT NULL DEFAULT 60 CHECK (interval_minutes BETWEEN 1 AND 10080),
	      active_interval_minutes integer CHECK (active_interval_minutes BETWEEN 5 AND 10080),
	      idle_interval_minutes integer CHECK (idle_interval_minutes BETWEEN 5 AND 10080),
	      penalty_failure_threshold integer CHECK (penalty_failure_threshold BETWEEN 1 AND 5),
	      consecutive_failures integer CHECK (consecutive_failures >= 0),
	      penalty_threshold integer NOT NULL DEFAULT 70 CHECK (penalty_threshold BETWEEN 40 AND 100),
	      penalty_action text NOT NULL DEFAULT 'fallback' CHECK (penalty_action IN ('disable', 'fallback', 'quality_isolate')),
	      recovery_interval_minutes integer NOT NULL DEFAULT 10 CHECK (recovery_interval_minutes BETWEEN 10 AND 10080),
	      enabled integer NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
	      revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
	      next_run_at text NOT NULL,
	      last_run_id text,
	      last_run_at text,
	      last_run_status text CHECK (last_run_status IS NULL OR last_run_status IN ('completed', 'failed', 'canceled')),
	      lease_owner text,
	      lease_until text,
	      created_at text NOT NULL,
	      updated_at text NOT NULL,
	      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE,
	      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
	      UNIQUE (system_account_id, account_id),
	      CONSTRAINT model_quality_schedules_interval_tiers_check CHECK (idle_interval_minutes >= active_interval_minutes)
	    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_quality_enforcements (
      account_id text PRIMARY KEY,
      system_account_id text NOT NULL,
      enforcement_id text NOT NULL UNIQUE,
      generation bigint NOT NULL DEFAULT 1 CHECK (generation >= 1),
      state text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'cleared')),
      action text NOT NULL CHECK (action IN ('disable', 'fallback', 'quality_isolate')),
      trigger_run_id text NOT NULL,
      config_source text NOT NULL DEFAULT 'manual' CHECK (config_source IN ('manual', 'schedule')),
      config_source_id text,
      policy_revision integer NOT NULL CHECK (policy_revision >= 0),
      penalty_threshold integer NOT NULL DEFAULT 70 CHECK (penalty_threshold BETWEEN 40 AND 100),
      recovery_interval_minutes integer NOT NULL DEFAULT 10 CHECK (recovery_interval_minutes BETWEEN 10 AND 10080),
      recovery_model text,
      account_config_revision integer NOT NULL CHECK (account_config_revision >= 1),
      before_status text NOT NULL,
      after_status text NOT NULL,
      fallback_was_enabled integer NOT NULL DEFAULT 0 CHECK (fallback_was_enabled IN (0, 1)),
      super_priority_was_enabled integer NOT NULL DEFAULT 0 CHECK (super_priority_was_enabled IN (0, 1)),
      started_at text NOT NULL,
      recovery_due_at text,
      recovery_lease_owner text,
      recovery_lease_until text,
      last_recovery_run_id text,
      cleared_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      CHECK (
        (config_source = 'manual' AND config_source_id IS NULL)
        OR
        (config_source = 'schedule' AND config_source_id IS NOT NULL AND length(trim(config_source_id)) > 0)
      ),
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_circuit_incidents (
      circuit_scope_key text PRIMARY KEY,
      account_id text NOT NULL,
      account_runtime_key text NOT NULL,
      scope_kind text NOT NULL CHECK (scope_kind IN ('account', 'key', 'protocol_model', 'key_model')),
      key_fingerprint text,
      protocol_code text,
      request_lane text,
      model_family text,
      client_model text,
      capability_hash text,
      credential_source_account_id text,
      client_endpoint_family text,
      final_upstream_model text,
      upstream_endpoint_mode text,
      incident_id text NOT NULL,
      parent_incident_id text,
      child_incident_ids_json text NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(child_incident_ids_json::jsonb) = 'array'),
      caused_by_terminal_outcome_id text,
      state text NOT NULL CHECK (state IN ('CLOSED', 'SUSPECT', 'OPEN', 'HALF_OPEN', 'RECOVERING', 'PERSISTING', 'SHADOWED_BY_PERSISTENT')),
      failure_scope text CHECK (failure_scope IN ('account', 'key', 'protocol_model', 'key_model')),
      generation bigint NOT NULL CHECK (generation >= 0),
      dispatch_revision bigint NOT NULL CHECK (dispatch_revision >= 1),
      ledger_revision bigint NOT NULL CHECK (ledger_revision >= 1),
      projected_ledger_revision bigint NOT NULL DEFAULT 0 CHECK (projected_ledger_revision >= 0 AND projected_ledger_revision <= ledger_revision),
      transition_id text NOT NULL,
      cooldown_observation_generation integer NOT NULL DEFAULT 0 CHECK (cooldown_observation_generation >= 0),
      open_until_ms bigint,
      next_transition_at_ms bigint,
      lease_id text,
      lease_purpose text CHECK (lease_purpose IN ('confirmation', 'half_open', 'recovery', 'cooldown_retest', 'background_probe')),
      lease_owner_run_id text,
      lease_until_ms bigint,
      attempt_started_at_ms bigint,
      attempt_hard_deadline_ms bigint,
      upstream_attempt_observed integer NOT NULL DEFAULT 0 CHECK (upstream_attempt_observed IN (0, 1)),
      backoff_level integer NOT NULL DEFAULT 0 CHECK (backoff_level >= 0),
      consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
      confirmation_failures_required integer NOT NULL DEFAULT 1 CHECK (confirmation_failures_required BETWEEN 1 AND 5),
      confirmation_failure_evidence_keys_json text NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(confirmation_failure_evidence_keys_json::jsonb) = 'array'),
      recovering_successes integer NOT NULL DEFAULT 0 CHECK (recovering_successes >= 0),
      last_failure_class text CHECK (last_failure_class IN ('connect_failed', 'timeout_before_complete', 'read_interrupted', 'incomplete_response', 'explicit_policy')),
      retained_until_ms bigint,
      created_at_ms bigint NOT NULL,
      updated_at_ms bigint NOT NULL,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      CHECK (length(circuit_scope_key) BETWEEN 1 AND 2048),
      CHECK (length(account_runtime_key) BETWEEN 1 AND 1024),
      CHECK (length(incident_id) BETWEEN 1 AND 256),
      CHECK (length(transition_id) BETWEEN 1 AND 256),
      CHECK (consecutive_failures <= confirmation_failures_required),
      CHECK (jsonb_array_length(confirmation_failure_evidence_keys_json::jsonb) <= confirmation_failures_required + 1),
      CHECK ((scope_kind = 'account' AND key_fingerprint IS NULL AND protocol_code IS NULL AND request_lane IS NULL AND model_family IS NULL AND client_model IS NULL AND capability_hash IS NULL AND credential_source_account_id IS NULL AND client_endpoint_family IS NULL AND final_upstream_model IS NULL AND upstream_endpoint_mode IS NULL)
        OR (scope_kind = 'key' AND key_fingerprint IS NOT NULL AND protocol_code IS NULL AND request_lane IS NULL AND model_family IS NULL AND client_model IS NULL AND capability_hash IS NULL AND credential_source_account_id IS NULL AND client_endpoint_family IS NULL AND final_upstream_model IS NULL AND upstream_endpoint_mode IS NULL)
        OR (scope_kind = 'protocol_model' AND key_fingerprint IS NULL AND protocol_code IS NOT NULL AND request_lane IS NOT NULL AND model_family IS NOT NULL AND client_model IS NULL AND capability_hash IS NULL AND credential_source_account_id IS NULL AND client_endpoint_family IS NULL AND final_upstream_model IS NULL AND upstream_endpoint_mode IS NULL)
        OR (scope_kind = 'key_model' AND key_fingerprint IS NOT NULL AND capability_hash IS NOT NULL AND client_model IS NOT NULL AND credential_source_account_id IS NOT NULL AND client_endpoint_family IS NOT NULL AND final_upstream_model IS NOT NULL AND upstream_endpoint_mode IS NOT NULL AND protocol_code IS NULL AND request_lane IS NULL AND model_family IS NULL)),
      CHECK ((state = 'CLOSED' AND retained_until_ms IS NOT NULL) OR (state <> 'CLOSED' AND retained_until_ms IS NULL))
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_circuit_outbox (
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
      status text NOT NULL DEFAULT 'pending' CONSTRAINT account_circuit_outbox_status_check CHECK (status IN ('pending', 'processing', 'dispatched', 'failed')),
      available_at_ms bigint NOT NULL,
      claim_token text,
      claimed_by text,
      claim_until_ms bigint,
      attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
      last_error_class text,
      acknowledged_at_ms bigint,
      created_at_ms bigint NOT NULL,
      updated_at_ms bigint NOT NULL,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      UNIQUE (projection_key, dedupe_key),
      CHECK (length(event_id) BETWEEN 1 AND 256),
      CHECK (length(projection_key) BETWEEN 1 AND 128),
      CHECK (length(dedupe_key) BETWEEN 1 AND 256),
      CHECK (length(account_runtime_key) BETWEEN 1 AND 1024),
      CHECK (length(transition_id) BETWEEN 1 AND 256),
      CHECK (last_error_class IS NULL OR length(last_error_class) BETWEEN 1 AND 64),
      CHECK ((event_type = 'dispatch_revision_changed' AND circuit_scope_key IS NULL AND incident_id IS NULL AND generation IS NULL AND ledger_revision IS NULL)
        OR (event_type = 'incident_changed' AND circuit_scope_key IS NOT NULL AND incident_id IS NOT NULL AND generation IS NOT NULL AND ledger_revision IS NOT NULL)),
      CONSTRAINT account_circuit_outbox_status_invariant CHECK ((status = 'pending' AND claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL AND acknowledged_at_ms IS NULL)
        OR (status = 'processing' AND claim_token IS NOT NULL AND claimed_by IS NOT NULL AND claim_until_ms IS NOT NULL AND acknowledged_at_ms IS NULL)
        OR (status = 'dispatched' AND claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL AND acknowledged_at_ms IS NOT NULL)
        OR (status = 'failed' AND claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL AND acknowledged_at_ms IS NOT NULL))
    )`,
	},
	{
		// account_circuit_outbox status 终态 failed 约束替换（T207 收口，revision
		// 24 纯 DDL 空号）：jobs circuitstore 与 gateway circuit_control_plane 的
		// ReleaseForReplay 在 attempt 达上限时把 processing 行置为终态 failed，
		// 旧三值词表与三臂不变式会拒绝该写入。CREATE TABLE IF NOT EXISTS 只对
		// 新库生效，存量表上的旧 CHECK 必须由 DO 块幂等替换——沿
		// accounts-health-check-endpoint-mode-pg-check 先例按「表 + conkey 列 +
		// 约束定义文本」定位旧约束（列级词表用单列 conkey + ARRAY 词表形态锚定，
		// 表级不变式用 claim_until_ms/acknowledged_at_ms 列组合锚定并排除无
		// failed 臂的新库约束），先删旧再按具名补新。建表 DDL 已含四值新库：
		// 列级内联约束的具名（account_circuit_outbox_status_check）与表级具名
		// 不变式（account_circuit_outbox_status_invariant）均已在位，两步 IF
		// NOT EXISTS 直接命中跳过，不产生重复约束；重复执行无副作用。
		SchemaName: "juhe_business",
		Source:     "account-circuit-outbox-status-failed-pg-check",
		SQL: `DO $$
DECLARE
  legacy_status_check text;
  legacy_status_invariant text;
BEGIN
  IF to_regclass('juhe_business.account_circuit_outbox') IS NOT NULL THEN
    SELECT c.conname INTO legacy_status_check
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'account_circuit_outbox'
      AND c.contype = 'c'
      AND array_length(c.conkey, 1) = 1
      AND pg_get_constraintdef(c.oid) LIKE '%status%'
      AND pg_get_constraintdef(c.oid) LIKE '%dispatched%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%failed%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'status'
          AND a.attnum = ANY(c.conkey)
      );
    IF legacy_status_check IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.account_circuit_outbox DROP CONSTRAINT %I', legacy_status_check);
    END IF;
    SELECT c.conname INTO legacy_status_invariant
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'account_circuit_outbox'
      AND c.contype = 'c'
      AND array_length(c.conkey, 1) > 1
      AND pg_get_constraintdef(c.oid) LIKE '%claim_until_ms%'
      AND pg_get_constraintdef(c.oid) LIKE '%acknowledged_at_ms%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%failed%';
    IF legacy_status_invariant IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.account_circuit_outbox DROP CONSTRAINT %I', legacy_status_invariant);
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'account_circuit_outbox'
        AND c.conname = 'account_circuit_outbox_status_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.account_circuit_outbox ADD CONSTRAINT account_circuit_outbox_status_check CHECK (status IN (''pending'', ''processing'', ''dispatched'', ''failed''))';
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'account_circuit_outbox'
        AND c.conname = 'account_circuit_outbox_status_invariant'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.account_circuit_outbox ADD CONSTRAINT account_circuit_outbox_status_invariant CHECK ((status = ''pending'' AND claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL AND acknowledged_at_ms IS NULL)
        OR (status = ''processing'' AND claim_token IS NOT NULL AND claimed_by IS NOT NULL AND claim_until_ms IS NOT NULL AND acknowledged_at_ms IS NULL)
        OR (status = ''dispatched'' AND claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL AND acknowledged_at_ms IS NOT NULL)
        OR (status = ''failed'' AND claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL AND acknowledged_at_ms IS NOT NULL))';
    END IF;
  END IF;
END
$$`,
	},
	// 账户内多 Key 运行态两表（account_api_key_runtime_states /
	// account_api_key_pool_probe_cursors）2026-12-10 随「AI 账户多 key 退役与
	// 批量多账户创建设计」§7.3 整体退役：账户内 key 池调度、状态、探针游标
	// 与专用恢复链全部退场（运行时读写方由 W2/W3/W4 批次删除），fresh DDL 不
	// 再建表；存量库两表由破坏相 DROP TABLE 承接（revision 46，DDL-only 空号，
	// 与 revision 44 usage-scope-range-retirement 同口径），运行态为可重建
	// 数据，不做定向备份之外的保留。
	{
		SchemaName: "juhe_business",
		Source:     "account-apikey-pool-retirement",
		SQL:        `DROP TABLE IF EXISTS juhe_business.account_api_key_runtime_states`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-apikey-pool-retirement",
		SQL:        `DROP TABLE IF EXISTS juhe_business.account_api_key_pool_probe_cursors`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_health_projection_receipts (
      outcome_id text PRIMARY KEY,
      account_id text NOT NULL,
      input_version integer NOT NULL CHECK (input_version >= 1),
      disposition text NOT NULL CHECK (disposition IN ('applied', 'stale', 'ignored', 'rejected')),
      reason text,
      applied_at text NOT NULL,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		// account_supported_models 目标形态（设计 §5.1）：支持项只保存上游原名
		// 与匹配模式；catalog_model_id 只是可选展示元数据，目录行删除时置空，
		// 不阻断目录删除。复合主键 (account_id, id) 供映射与检查模型建复合外键。
		// 迁移期旧表由步骤 37 建 _next 并交换；fresh 库直接是本形状。
		// 约束全部显式命名（PostgresActualShapeDigest 比较 K|表|约束名|定义）：
		// 迁移步骤 37 第 7 步在改名后的表上以同名建约束，显式名保证 fresh 与
		// 迁移产出同一形状，不依赖 PG 匿名约束的自动命名（63 字节截断不可预测）。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_supported_models (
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
      CONSTRAINT account_supported_models_upstream_model_nonempty_check CHECK (length(btrim(upstream_model)) > 0),
      CONSTRAINT account_supported_models_account_id_fkey FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      CONSTRAINT account_supported_models_catalog_model_id_fkey FOREIGN KEY (catalog_model_id) REFERENCES models(id) ON DELETE SET NULL
    )`,
	},
	{
		// accounts → 支持项的反向复合外键必须在支持表之后单独补：fresh 库
		// accounts 先于支持项创建，内联外键无法引用尚未存在的表；旧库在支持
		// 项交换完成前由列存在性检查跳过，迁移步骤 37 第 7 步再执行。
		SchemaName: "juhe_business",
		Source:     "accounts-health-check-supported-model-fk",
		SQL: `DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business'
      AND table_name = 'accounts'
      AND column_name = 'health_check_supported_model_id'
  ) AND NOT EXISTS (
    SELECT 1
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'juhe_business'
      AND t.relname = 'accounts'
      AND c.conname = 'accounts_health_check_supported_model_fk'
  ) THEN
    EXECUTE 'ALTER TABLE juhe_business.accounts
      ADD CONSTRAINT accounts_health_check_supported_model_fk
      FOREIGN KEY (id, health_check_supported_model_id)
      REFERENCES juhe_business.account_supported_models(account_id, id)';
  END IF;
END
$$`,
	},
	{
		// account_entry_mappings（设计 §5.1）：source 存客户端精确 wire model
		// 字符串（不入 models 外键），target 全部外键 ID 化；复合外键把 target
		// 锁进同一账户的连接与支持模型集合。family 词表与启用联动校验由应用层
		// 写事务负责。存量数据迁移由迁移命令处理，ensure 不写 DROP。
		// 约束显式命名，理由同 account_supported_models（digest 对齐迁移产物）。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_entry_mappings (
      id text NOT NULL,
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
      CONSTRAINT account_entry_mappings_pkey PRIMARY KEY (id),
      CONSTRAINT account_entry_mappings_source_natural_key UNIQUE (account_id, source_model, source_endpoint_family),
      CONSTRAINT account_entry_mappings_source_match_mode_check CHECK (source_match_mode IN ('exact', 'prefix')),
      CONSTRAINT account_entry_mappings_enabled_check CHECK (enabled IN (0, 1)),
      CONSTRAINT account_entry_mappings_account_id_fkey FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      CONSTRAINT account_entry_mappings_target_connection_fkey FOREIGN KEY (account_id, target_connection_id) REFERENCES account_connections(account_id, id),
      CONSTRAINT account_entry_mappings_target_support_fkey FOREIGN KEY (account_id, target_supported_model_id) REFERENCES account_supported_models(account_id, id)
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_tag_bindings (
      account_id text NOT NULL,
      tag_id text NOT NULL,
      system_account_id text NOT NULL,
      created_at text NOT NULL,
      PRIMARY KEY (account_id, tag_id),
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (tag_id) REFERENCES account_tags(id) ON DELETE CASCADE,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		// account_list_availability_projections：§9.11 已退役 profile 外键，
		// 读面（jobs loader CTE）改由 accounts 投影 vendor；provider_code /
		// provider_protocol_profile_id 两列随之在 B4① 存储迁移批拆除（列属
		// 投影快照载荷，upsert 停写后为死负载，见尾部幂等退役语句）。
		// revision 39 起账户类型维度退役：本表与 projection_index 的
		// account_type / access_type_sort_key 从 fresh DDL 删除，存量库由
		// revision 39 先 TRUNCATE（可重建缓存）再 DROP 列。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_projections (
      viewer_system_account_id text NOT NULL,
      account_id text NOT NULL,
      source_account_id text,
      authorization_id text,
      effective_status text NOT NULL,
      schedulable_bucket text NOT NULL CHECK (schedulable_bucket IN ('enabled', 'disabled', 'cooling')),
      bound_group_id text,
      name_sort_key text NOT NULL,
      priority_sort_key integer NOT NULL,
      super_priority_sort_key integer NOT NULL,
      fallback_sort_key integer NOT NULL,
      concurrency_sort_key integer NOT NULL,
      account_expires_at_sort_key text,
      last_used_at_sort_key text,
      created_at_sort_key text NOT NULL,
      payload_json text NOT NULL,
      source_generation integer NOT NULL CHECK (source_generation >= 1),
      next_transition_at text,
      projected_at text NOT NULL,
      PRIMARY KEY (viewer_system_account_id, account_id),
      FOREIGN KEY (viewer_system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (source_account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (authorization_id) REFERENCES resource_authorizations(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_projection_index (
      viewer_system_account_id text NOT NULL,
      account_id text NOT NULL,
      effective_status text NOT NULL,
      schedulable_bucket text NOT NULL CHECK (schedulable_bucket IN ('enabled', 'disabled', 'cooling')),
      bound_group_id text,
      name_sort_key text NOT NULL,
      priority_sort_key integer NOT NULL,
      super_priority_sort_key integer NOT NULL,
      fallback_sort_key integer NOT NULL,
      concurrency_sort_key integer NOT NULL,
      account_expires_at_sort_key text,
      last_used_at_sort_key text,
      created_at_sort_key text NOT NULL,
      PRIMARY KEY (viewer_system_account_id, account_id),
      FOREIGN KEY (viewer_system_account_id, account_id)
        REFERENCES account_list_availability_projections(viewer_system_account_id, account_id)
        ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_projection_tags (
      viewer_system_account_id text NOT NULL,
      account_id text NOT NULL,
      tag_id text NOT NULL,
      PRIMARY KEY (viewer_system_account_id, account_id, tag_id),
      FOREIGN KEY (viewer_system_account_id, account_id)
        REFERENCES account_list_availability_projections(viewer_system_account_id, account_id)
        ON DELETE CASCADE,
      FOREIGN KEY (tag_id) REFERENCES account_tags(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_runtime_overlays (
      account_id text PRIMARY KEY,
      current_concurrency integer NOT NULL CHECK (current_concurrency >= 0),
      observed_at text NOT NULL,
      next_reconcile_at text,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_list_availability_dirty (
      account_id text PRIMARY KEY,
      viewer_system_account_id text NOT NULL,
      generation bigint NOT NULL CHECK (generation >= 1),
      applied_generation integer NOT NULL DEFAULT 0 CHECK (applied_generation >= 0 AND applied_generation <= generation),
      reason text NOT NULL,
      available_at_ms bigint NOT NULL,
      claim_token text,
      claimed_by text,
      claim_until_ms bigint,
      attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
      created_at_ms bigint NOT NULL,
      updated_at_ms bigint NOT NULL,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (viewer_system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE,
      CHECK (
        (claim_token IS NULL AND claimed_by IS NULL AND claim_until_ms IS NULL)
        OR (claim_token IS NOT NULL AND claimed_by IS NOT NULL AND claim_until_ms IS NOT NULL)
      )
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS resource_authorization_sources (
      id text PRIMARY KEY,
      authorization_id text NOT NULL,
      source_type text NOT NULL,
      source_team_id text,
      status text NOT NULL DEFAULT 'active',
      activated_at text,
      ended_at text,
      ended_reason text,
      created_by text NOT NULL,
      created_at text NOT NULL,
      revoked_by text,
      revoked_at text,
      updated_at text NOT NULL,
      FOREIGN KEY (authorization_id) REFERENCES resource_authorizations(id) ON DELETE RESTRICT,
      FOREIGN KEY (source_team_id) REFERENCES system_teams(id) ON DELETE RESTRICT
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS resource_authorization_grants (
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
      updated_at text NOT NULL,
      CHECK (
        (grantee_type = 'system_account' AND grantee_system_account_id IS NOT NULL AND grantee_team_id IS NULL)
        OR
        (grantee_type = 'team' AND grantee_team_id IS NOT NULL AND grantee_system_account_id IS NULL)
      ),
      FOREIGN KEY (grantee_system_account_id) REFERENCES system_accounts(id) ON DELETE RESTRICT,
      FOREIGN KEY (grantee_team_id) REFERENCES system_teams(id) ON DELETE RESTRICT
    )`,
	},
	{
		// groups 目标形态（设计 §8，迁移窗口 shim 已按 A 路线一次性收敛撤除）：
		// 无 provider_code 列与 providers 外键；group_kind 区分普通分组与超级
		// 分组（超级分组设计 §3.1），缺省 standard，创建后不可经 PATCH 修改。
		// owner 内名称唯一与「每 owner 至多一个默认组」的唯一索引见索引清单
		// （idx_groups_owner_name_unique / idx_groups_owner_default_unique）。
		// 存量库删列由迁移命令处理，ensure 不写 DROP；group_kind 存量库由
		// 下方幂等 ALTER 补列。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS groups (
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
    )`,
	},
	{
		// account_families 是父子账户一期的父容器（AI账户父子账户与多Key容器
		// 设计 §4.1，revision 47）。父容器只承载共享配置与族级调度属性，不是
		// 调度实体：没有 Key/健康检查/余额/运行态列，也不进 group_accounts。
		// shared_config 是父层共享配置的 canonical JSON（只含 shared 对象）；
		// Base URL、分组、到期与连接身份保存为顶层列，父读面不再从子账户取值。
		// group_id 表单必选但数据库保留可空：分组物理删除时 SET NULL，父行
		// 转为未分组，父编辑保存时要求重新选组，与普通账户一致。
		// super/fallback 是族级调度特权，两者互斥；lock_enabled 是族级锁死
		// 切换边界，均不写子账户同名列。建表位置必须在 groups 之后：group_id
		// 外键引用 groups(id)，而 accounts 先于本表创建，accounts.family_id
		// 的外键由紧随其后的守卫 DO 块补挂。
		SchemaName: "juhe_business",
		Source:     "account-families-table",
		SQL: `CREATE TABLE IF NOT EXISTS account_families (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      base_url text NOT NULL,
      group_id text,
      account_expires_at text,
      provider_code text NOT NULL,
      protocol_family text NOT NULL,
      connection_preset_code text,
      capability_domain text NOT NULL DEFAULT 'chat' CHECK (capability_domain IN ('chat','video','audio','image','embedding','rerank')),
      shared_config text NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(shared_config::jsonb) = 'object'),
      family_tier integer NOT NULL DEFAULT 0 CHECK (family_tier >= 0),
      super_priority_enabled boolean NOT NULL DEFAULT false,
      fallback_enabled boolean NOT NULL DEFAULT false,
      lock_enabled boolean NOT NULL DEFAULT false,
      config_revision integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      deleted_at text,
      CONSTRAINT account_families_privilege_exclusive_check CHECK (NOT (super_priority_enabled AND fallback_enabled)),
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id),
      FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE SET NULL
    )`,
	},
	{
		// accounts.family_id 加法列（revision 47）：NULL = 普通独立账户，
		// 非 NULL = 子账户。CREATE TABLE accounts 已内联该列；存量库由本语句
		// 幂等补列，旧二进制忽略该列并继续调度子账户。
		SchemaName: "juhe_business",
		Source:     "account-family-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS family_id text`,
	},
	{
		// revision 48：存量库幂等补列；NULL 表示尚未完成到期清敏。
		SchemaName: "juhe_business",
		Source:     "account-redaction-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS deleted_data_cleared_at text`,
	},
	{
		// accounts.family_id 外键必须在 account_families 建表之后补挂：
		// accounts 先于父表创建，内联外键会引用尚不存在的表。ON DELETE
		// RESTRICT 禁止子账户仍在时物理删除父容器；父删除是应用层软删。
		SchemaName: "juhe_business",
		Source:     "account-families-account-fk",
		SQL: `DO $$
BEGIN
  IF to_regclass('juhe_business.accounts') IS NOT NULL
     AND to_regclass('juhe_business.account_families') IS NOT NULL
     AND NOT EXISTS (
       SELECT 1
       FROM pg_constraint AS constraint_row
       JOIN pg_class AS relation ON relation.oid = constraint_row.conrelid
       JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
       WHERE namespace.nspname = 'juhe_business'
         AND relation.relname = 'accounts'
         AND constraint_row.conname = 'accounts_family_id_fk'
     ) THEN
    EXECUTE 'ALTER TABLE juhe_business.accounts ADD CONSTRAINT accounts_family_id_fk FOREIGN KEY (family_id) REFERENCES juhe_business.account_families(id) ON DELETE RESTRICT';
  END IF;
END
$$`,
	},
	{
		// group_authorization_settings 目标形态（revision 31 授权治理简化）：
		// 分组授权开关（enabled）与快照字段（snapshot_revision/snapshot_mode）
		// 退役，revision 28 的 enabled DEFAULT 0 收敛语句一并撤销；存量 dev 库
		// 的 enabled 列由 revision 31 步骤 DROP。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS group_authorization_settings (
      authorization_id text PRIMARY KEY,
      system_account_id text NOT NULL,
      group_id text NOT NULL,
      group_type text NOT NULL DEFAULT 'personal',
      scheduling_policy_json text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (authorization_id) REFERENCES resource_authorizations(id) ON DELETE CASCADE,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS group_accounts (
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
      PRIMARY KEY (group_id, account_id),
      FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE CASCADE,
      FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (account_authorization_id) REFERENCES resource_authorizations(id)
    )`,
	},
	{
		// super_group_members 超级分组成员关系（超级分组设计 §3.2）：只保存
		// 成员普通分组、顺序与启停，不直接绑定账号。super/member 两侧
		// ON DELETE RESTRICT，删除或停用成员分组前必须由写入口先解除引用
		// （应用层返回 409 super_group_member_reference_conflict）。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS super_group_members (
      id text PRIMARY KEY,
      super_group_id text NOT NULL,
      member_group_id text NOT NULL,
      priority integer NOT NULL CHECK (priority >= 0),
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      CONSTRAINT super_group_members_unique_member UNIQUE (super_group_id, member_group_id),
      CONSTRAINT super_group_members_unique_priority UNIQUE (super_group_id, priority),
      FOREIGN KEY (super_group_id) REFERENCES groups(id) ON DELETE RESTRICT,
      FOREIGN KEY (member_group_id) REFERENCES groups(id) ON DELETE RESTRICT
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS group_account_stats_dirty (
      group_id text PRIMARY KEY,
      reason text,
      updated_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS route_strategies (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      name text NOT NULL,
      description text,
      mode text NOT NULL DEFAULT 'normal',
      status text NOT NULL DEFAULT 'active',
      is_default integer NOT NULL DEFAULT 0,
      config_json text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS route_strategy_groups (
      id text PRIMARY KEY,
      route_strategy_id text NOT NULL,
      system_account_id text NOT NULL,
      group_id text NOT NULL,
      priority integer NOT NULL DEFAULT 1,
      weight integer NOT NULL DEFAULT 1,
      status text NOT NULL DEFAULT 'active',
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (route_strategy_id) REFERENCES route_strategies(id) ON DELETE CASCADE,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE,
      FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE CASCADE
    )`,
	},
	{
		// scheduling_preferences 调度偏好独立实体（调度偏好独立实体
		// PLAN-20261012T033000000Z P1，接口契约「调度偏好」章；v2 用户裁决修订
		// 第 4 条）：与已退役 SQLite 版同构（该 DDL 随 SQLite 存储退役删除）
		// scheduling_preferences DDL）。system_account_id 内置行恒 NULL（全局
		// 只读例外）；不加 owner 外键——契约只要求 api_keys 侧引用声明，自定义
		// 行 owner 非空由写入口事务内校验。enabled 已随 v2 第 4 条退役（创建即
		// 启用，无停用态），存量库收列语句已随 2026-10-30 B08 撤除（生产只读
		// 预检确认目标旧列不存在，退役完成）。置于 api_keys 之前：下方
		// api_keys 存量库 ALTER 与新库语义均要求目标表先存在。
		// CREATE TABLE IF NOT EXISTS 幂等。
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-table",
		SQL: `CREATE TABLE IF NOT EXISTS scheduling_preferences (
      id text PRIMARY KEY,
      system_account_id text,
      name text NOT NULL,
      chat_mode text NOT NULL CHECK (chat_mode IN ('cost_first', 'speed_first')),
      chat_speed_first_config_json text,
      built_in integer NOT NULL DEFAULT 0 CHECK (built_in IN (0, 1)),
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS api_keys (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      route_strategy_id text NOT NULL,
      name text NOT NULL,
      description text,
      key_hash text NOT NULL UNIQUE,
      key_prefix text NOT NULL,
      key_suffix text NOT NULL,
      key_secret_encrypted text NOT NULL,
      status text NOT NULL DEFAULT 'active',
      is_default integer NOT NULL DEFAULT 0,
      -- purpose 词表固定三值 legacy 形状（2026-10-14 studio 退场契约修订）：
      -- 'studio' 仅为存量遗留词表值（写路径已在应用层拒绝新建 studio Key），
      -- 与已退役 SQLite 方言 DDL（见 git 历史）同构；一切存量 CHECK
      -- 迁移逻辑保持一致；存量 studio 行/列/表由显式维护命令
      -- juhe-ai-maintenance --apply-studio-retirement 清理，不在 ensure 内。
      purpose text NOT NULL DEFAULT 'general' CHECK (purpose IN ('general', 'chat', 'studio')),
      expires_at text,
      quota_limits_json text,
      availability_schedule_json text,
      availability_schedule_next_check_at text,
      availability_schedule_gate integer,
      -- 单 IP 并发限制（API Key 单 IP 并发限制设计 §2.1/§4.1，revision 25）：
      -- -1 = 不限制；1..1000000 = 每 (system_account_id, group_id, api_key_id,
      -- client_ip) 并发上限，超限固定 429。
      client_ip_concurrency_limit integer NOT NULL DEFAULT -1,
      last_used_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (route_strategy_id) REFERENCES route_strategies(id)
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS request_quota_hourly_window_scope_bindings (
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
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS api_key_schedule_status_events (
      event_key text PRIMARY KEY,
      api_key_id text NOT NULL,
      status text NOT NULL,
      executed_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS openai_compatible_files (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      api_key_id text NOT NULL,
      purpose text NOT NULL,
      container_id text,
      filename text NOT NULL,
      bytes bigint NOT NULL,
      media_type text,
      storage_key text NOT NULL UNIQUE,
      sha256 text NOT NULL,
      status text NOT NULL DEFAULT 'processed',
      created_at text NOT NULL,
      updated_at text NOT NULL,
      expires_at text,
      deleted_at text,
      FOREIGN KEY (api_key_id) REFERENCES api_keys(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS openai_compatible_vector_stores (
      id text PRIMARY KEY,
      system_account_id text NOT NULL,
      api_key_id text NOT NULL,
      name text,
      description text,
      metadata_json text NOT NULL DEFAULT '{}',
      bytes bigint NOT NULL DEFAULT 0,
      status text NOT NULL DEFAULT 'active',
      created_at text NOT NULL,
      updated_at text NOT NULL,
      expires_after_anchor text,
      expires_after_days integer,
      expires_at text,
      deleted_at text,
      FOREIGN KEY (api_key_id) REFERENCES api_keys(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS openai_compatible_vector_store_files (
      vector_store_id text NOT NULL,
      file_id text NOT NULL,
      system_account_id text NOT NULL,
      api_key_id text NOT NULL,
      attributes_json text NOT NULL DEFAULT '{}',
      chunking_strategy_json text NOT NULL DEFAULT '{}',
      status text NOT NULL DEFAULT 'in_progress',
      usage_bytes bigint NOT NULL DEFAULT 0,
      last_error_json text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      deleted_at text,
      PRIMARY KEY (vector_store_id, file_id),
      FOREIGN KEY (vector_store_id) REFERENCES openai_compatible_vector_stores(id) ON DELETE CASCADE,
      FOREIGN KEY (file_id) REFERENCES openai_compatible_files(id) ON DELETE CASCADE,
      FOREIGN KEY (api_key_id) REFERENCES api_keys(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS openai_compatible_vector_store_chunks (
      id text PRIMARY KEY,
      vector_store_id text NOT NULL,
      file_id text NOT NULL,
      system_account_id text NOT NULL,
      api_key_id text NOT NULL,
      chunk_index integer NOT NULL,
      content_text text NOT NULL,
      content_preview text NOT NULL,
      token_estimate integer NOT NULL DEFAULT 0,
      keyword_index_text text NOT NULL,
      created_at text NOT NULL,
      FOREIGN KEY (vector_store_id, file_id) REFERENCES openai_compatible_vector_store_files(vector_store_id, file_id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS account_schedule_status_events (
      event_key text PRIMARY KEY,
      account_id text NOT NULL,
      status text NOT NULL,
      executed_at text NOT NULL
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS system_settings (
      system_account_id text NOT NULL,
      key text NOT NULL,
      value_json text NOT NULL,
      updated_at text NOT NULL,
      PRIMARY KEY (system_account_id, key),
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS announcements (
      id text PRIMARY KEY,
      title text NOT NULL,
      content text NOT NULL,
      level text NOT NULL DEFAULT 'info',
      status text NOT NULL DEFAULT 'draft',
      created_by text NOT NULL,
      updated_by text,
      published_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL,
      FOREIGN KEY (created_by) REFERENCES system_accounts(id),
      FOREIGN KEY (updated_by) REFERENCES system_accounts(id)
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE TABLE IF NOT EXISTS announcement_reads (
      announcement_id text NOT NULL,
      system_account_id text NOT NULL,
      read_at text NOT NULL,
      PRIMARY KEY (announcement_id, system_account_id),
      FOREIGN KEY (announcement_id) REFERENCES announcements(id) ON DELETE CASCADE,
      FOREIGN KEY (system_account_id) REFERENCES system_accounts(id) ON DELETE CASCADE
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-lock-retry-timestamp-pg-column",
		SQL: `DO $$
BEGIN
  IF to_regclass('juhe_business.account_lock_states') IS NOT NULL THEN
    ALTER TABLE account_lock_states ALTER COLUMN next_retry_at_ms TYPE bigint;
  END IF;
END
$$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-test-task-queued-deadline-pg-column",
		SQL:        `ALTER TABLE account_test_tasks ADD COLUMN IF NOT EXISTS queued_deadline_at timestamptz`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-model-health-verification-task-pg-columns",
		SQL:        `ALTER TABLE account_test_tasks ADD COLUMN IF NOT EXISTS purpose text NOT NULL DEFAULT 'diagnostic' CHECK (purpose IN ('diagnostic', 'health_verification'))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-model-health-verification-task-pg-config-revision",
		SQL:        `ALTER TABLE account_test_tasks ADD COLUMN IF NOT EXISTS config_revision bigint`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-model-health-verification-task-pg-writeback",
		SQL:        `ALTER TABLE account_test_tasks ADD COLUMN IF NOT EXISTS health_writeback text CHECK (health_writeback IN ('applied', 'skipped_unknown', 'skipped_stale', 'skipped_canceled'))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "system-account-ai-account-limit-pg-column",
		SQL:        `ALTER TABLE system_accounts ADD COLUMN IF NOT EXISTS ai_account_limit integer CHECK (ai_account_limit BETWEEN 0 AND 1000000)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "system-account-expedited-account-limit-pg-column",
		SQL:        `ALTER TABLE system_accounts ADD COLUMN IF NOT EXISTS expedited_account_limit integer CHECK (expedited_account_limit BETWEEN 0 AND 100)`,
	},
	{
		// 特供列的存量库守卫（BUG-0305 发布事故）：CREATE TABLE 只救新库，存量
		// PG 库必须显式 ALTER——缺它时新二进制启动契约校验缺列 fail-closed 崩溃
		// 循环（gateway/jobs 2026-10-10 发布窗口实证，修复列即时恢复）。
		SchemaName: "juhe_business",
		Source:     "account-expedited-recovery-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS expedited_recovery_enabled integer NOT NULL DEFAULT 0 CHECK (expedited_recovery_enabled IN (0, 1))`,
	},
	{
		// AI 账户能力域拆分（PLAN-20261011T141004000Z §数据变化）：accounts
		// capability_domain 列的存量库加式迁移。与 expedited_recovery_enabled
		// 同为「CREATE TABLE 只救新库」的显式 ALTER；ADD COLUMN 携带 NOT NULL
		// DEFAULT 'chat'，存量行恒落 chat 满足列级 CHECK。列已存在时的六值
		// 形状校验（类型/NOT NULL/DEFAULT/CHECK）由 EnsurePostgres 末尾的
		// verifyPostgresBusinessCapabilityDomainShape 承载，不以 IF NOT EXISTS
		// 命中替代形状检查。
		SchemaName: "juhe_business",
		Source:     "account-capability-domain-pg-column",
		SQL:        `ALTER TABLE "juhe_business"."accounts" ADD COLUMN IF NOT EXISTS capability_domain text NOT NULL DEFAULT 'chat' CHECK (capability_domain IN ('chat','video','audio','image','embedding','rerank'))`,
	},
	{
		// accounts.capability_domain CHECK 四值→六值（向量/重排拆分设计 §6，
		// revision 29；照 account-endpoint-mode-pg-check 先例）：建表内联约束在
		// 存量库上不会被 CREATE TABLE IF NOT EXISTS 更新，必须按约束定义文本
		// 定位并重建——旧约束（定义不含 'embedding'）先删除，再按具名约束补上
		// 六值词表。建表 DDL 已含六值的新库：内联约束的 PG 自动名与本具名约束
		// 同名（accounts_capability_domain_check），第二步 IF NOT EXISTS 直接
		// 命中跳过；重复执行无副作用。词表扩值前须先完成 revision 29 数据步骤
		// 见 upgrade_steps（记录升级与重推导）；CHECK 只放宽取值域、不迁移数据，
		// 顺序无关（四值行仍满足六值 CHECK）。
		SchemaName: "juhe_business",
		Source:     "account-capability-domain-vector-rerank-pg-check",
		SQL: `DO $$
DECLARE
  legacy_constraint text;
BEGIN
  IF to_regclass('juhe_business.accounts') IS NOT NULL THEN
    SELECT c.conname INTO legacy_constraint
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'accounts'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%capability_domain%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%embedding%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'capability_domain'
          AND a.attnum = ANY(c.conkey)
      );
    IF legacy_constraint IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.accounts DROP CONSTRAINT %I', legacy_constraint);
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'accounts'
        AND c.conname = 'accounts_capability_domain_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.accounts ADD CONSTRAINT accounts_capability_domain_check CHECK (capability_domain IN (''chat'', ''video'', ''audio'', ''image'', ''embedding'', ''rerank''))';
    END IF;
  END IF;
END
$$`,
	},
	{
		// 协议单选终态的前置守卫（账户协议单选与协议全名，
		// PLAN-20261201T020000000Z）：accounts.protocol_face 列的存量库守卫，
		// 模式与 account-background-probe-pg-column 的 BUG-0305 守卫一致——
		// CREATE TABLE 只救新库，存量 PG 库缺列时新版 gateway/jobs 形状契约校验
		// fail-closed。本守卫只服务 pre-40 存量库抵达 upgrade：列保持可空（NOT
		// NULL 由 revision 41 单事务在 face 回填后施加），列级 CHECK 限定九值
		// 词表；PG 自动名 accounts_protocol_face_check 与 fresh 建表内联约束、
		// revision 41 步骤重建的具名约束同文同名（形状指纹对齐）。
		SchemaName: "juhe_business",
		Source:     "account-protocol-face-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS protocol_face text CHECK (protocol_face IN ('chat_completions','responses','messages','generate_content','video','audio','image','embedding','rerank'))`,
	},
	{
		// 账户级后台自动探测总开关（AI账户后台自动探测总开关设计 §2）：
		// accounts background_probe_enabled 列的存量库守卫，模式与
		// expedited_recovery_enabled 的 BUG-0305 守卫一致——CREATE TABLE 只救
		// 新库，缺它时存量 PG 库新二进制启动契约校验缺列 fail-closed。存量行
		// 默认 1（开启），行为零变化。
		SchemaName: "juhe_business",
		Source:     "account-background-probe-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS background_probe_enabled integer NOT NULL DEFAULT 1 CHECK (background_probe_enabled IN (0, 1))`,
	},
	{
		// 账户级每分钟请求上限（AI账户每分钟请求上限设计 §3/§7.1）：
		// accounts rpm_limit 列的存量库守卫，模式与 background_probe_enabled
		// 一致——CREATE TABLE 只救新库，缺它时存量 PG 库新二进制启动契约校验
		// 缺列 fail-closed。存量行默认 0（不限制），行为零变化；本列是纯 DDL
		// 增量，占用 SchemaRevision 14 空号、不入升级账本（账本设计 §6.4）。
		SchemaName: "juhe_business",
		Source:     "account-rpm-limit-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS rpm_limit integer NOT NULL DEFAULT 0`,
	},
	{
		// 代理池绑定列（代理池设计 §4.4）：CREATE TABLE 只救新库，存量库必须
		// 显式补列；列级 REFERENCES 同时补挂外键，ON DELETE RESTRICT 与契约
		// 一致。二元互斥 CHECK 已随直连代理绑定列退役；proxy_pool_id 外键由
		// 下方 DO 块幂等兜底补挂。
		SchemaName: "juhe_business",
		Source:     "account-proxy-pool-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS proxy_pool_id text REFERENCES proxy_pools(id) ON DELETE RESTRICT`,
	},
	{
		// 时间计划闸门（时间计划闸门与账户状态解耦设计 §3.1）：accounts
		// availability_schedule_gate 列的存量库守卫，模式同上。三态
		// NULL=无计划 / 1=时段内 / 0=时段外；存量行保持 NULL（等价「无计划」），
		// 行为零变化。纯 DDL 增量，占用 SchemaRevision 15 空号、不入升级账本
		// （账本设计 §6.4）。存量「计划造成的 disabled」不设数据步骤：同步任务
		// 只补闸门、不改写 status，需在发布窗口人工启用一次（T112）。
		SchemaName: "juhe_business",
		Source:     "account-availability-schedule-gate-pg-column",
		SQL:        `ALTER TABLE accounts ADD COLUMN IF NOT EXISTS availability_schedule_gate integer`,
	},
	{
		// 同上，api_keys 面（同一设计 §3.1）。
		SchemaName: "juhe_business",
		Source:     "api-key-availability-schedule-gate-pg-column",
		SQL:        `ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS availability_schedule_gate integer`,
	},
	{
		// 单 IP 并发限制迁至 API Key（API Key 单 IP 并发限制设计 §2.1/§4.1，
		// revision 25）：存量库守卫加列；新库由上方 api_keys 建表内联，不另计
		// 语句。-1 = 不限制；1..1000000 = 按
		// (system_account_id, group_id, api_key_id, client_ip) 计数，超限 429。
		SchemaName: "juhe_business",
		Source:     "api-key-client-ip-concurrency-limit-pg-column",
		SQL:        `ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS client_ip_concurrency_limit integer NOT NULL DEFAULT -1`,
	},
	{
		// 非对话媒体统一计费（《非对话媒体统一计费设计》§5.1，revision 26）：
		// 存量库守卫加列；新库由上方 models 建表内联，不另计语句。
		// NULL/空串 = 继续 legacy 维度；非空必须是 JSON 对象（严格语义由
		// shared/platform/mediapricing 在读写路径校验）。
		SchemaName: "juhe_business",
		Source:     "models-media-pricing-json-pg-column",
		SQL: `ALTER TABLE models ADD COLUMN IF NOT EXISTS media_pricing_json text
  CHECK (media_pricing_json IS NULL OR jsonb_typeof(media_pricing_json::jsonb) = 'object')`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-list-projection-pg-trigram-extension",
		SQL:        `CREATE EXTENSION IF NOT EXISTS pg_trgm`,
	},
	{
		// 形状自适应（机制与卸载分支见 pg_schema_dirty_triggers_shape.go；
		// 2026-11-29 用户裁决：放弃 rev26→38 途经的旧形状触发器兼容，以
		// fresh 形状为基准）——任何「列集超出当前库」形状的触发器函数装入
		// 旧形状库都是毒（语句级触发器 0 行 UPDATE 也执行，生产两次 42703
		// 实证）。DO 包装按 accounts 列形状五选一：
		//   - account_type 在位（fresh 库、revision 38 更名后到 rev39 之前）：
		//     走 rev46 原文（下方 verbatim 保留，ROW 比较无 vendor_code、无
		//     key 池运行态触发器——fresh bootstrap 建表已是 revision 46 终态，
		//     account_api_key_runtime_states 已随 rev46 退役）；
		//   - account_type 缺席、vendor_code 缺席且 key 池运行态表缺席
		//     （revision 46 删表后的目标形状，fresh 库 upgrade 路径同形状）：
		//     走 DirtyTriggersStatementRev46SQL（无 key 池触发器与函数，臂内
		//     附带卸载残留函数）；
		//   - account_type 缺席、vendor_code 缺席且 key 池运行态表在位
		//     （revision 45 存量形状，upgrade 停写窗内破坏相 DROP 之前的加法
		//     相途经形态）：走 DirtyTriggersStatementRev45SQL（ROW 比较不再
		//     引用 vendor_code，key 池触发器与表同在）；
		//   - account_type 缺席且 vendor_code 在位（revision 39-44 存量形状）：
		//     走 DirtyTriggersStatementRev39SQL（该时点冻结文本仍引用
		//     vendor_code，与列在位的库自洽）；
		//   - 直连代理绑定列缺席（revision 51 删列后的目标形状）：执行
		//     DirtyTriggersStatementRev51SQL（Rev46 文本去掉直连列引用）；
		//     该臂判定必须在 rev46 臂之前，否则 rev51 后仍会装回 rev46 文本；
		//   - 其余（rev37 及更早旧形状库加法相）：只执行触发器卸载 DROP 清单、
		//     不装任何旧形状函数；rev37 第 5 步（36→37 时点自洽）与 rev38 第
		//     5 步（fresh 单源）随后按各自时点重装，卸载期间 dirty 缺失由发布
		//     窗尾灌全量 dirty 行兜底。
		SchemaName: "juhe_business",
		Source:     "account-list-projection-pg-dirty-triggers",
		SQL: dirtyTriggersShapeGuardHead +
			`
CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_accounts(
  p_account_ids text[],
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_now_ms bigint;
  v_prev_lock_timeout text := current_setting('lock_timeout', true);
BEGIN
  IF COALESCE(array_length(p_account_ids, 1), 0) = 0 THEN
    RETURN;
  END IF;
  -- 问题-0192：本函数是全部触发器隐式 dirty 写入的公共汇聚点，与所有应用侧
  -- dirty 写事务（Go advisorylock.AccountListDirty = 7001001）共用 advisory 锁，
  -- 使触发器路径也纳入 dirty 写串行化，消除与批量写事务的锁序死锁（40P01）。
  -- pg_advisory_xact_lock 事务级可重入：已持锁事务经触发器再次取锁无阻塞。
  -- 问题-0313 后续（PLAN-20261017T030349000Z）：仅本次 advisory 等待有界，
  -- 与 Go 侧 advisorylock.ListDirtyLockWaitTimeout 同口径 2s；包裹+恢复使宿主
  -- 事务其余锁等待行为不变（零外溢）。55P03 中止宿主事务——「触发变更提交
  -- ⇔ dirty 行写入」同生共死，不做捕获跳过（捕获=静默漂移，禁止）。
  PERFORM set_config('lock_timeout', '2s', true);
  PERFORM pg_advisory_xact_lock(7001001);
  PERFORM set_config('lock_timeout', COALESCE(v_prev_lock_timeout, '0'), true);
  v_now_ms := FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint;
  WITH requested_accounts AS (
    SELECT DISTINCT requested.account_id
    FROM unnest(p_account_ids) AS requested(account_id)
    WHERE account_id IS NOT NULL AND btrim(account_id) <> ''
  ), affected_accounts AS (
    SELECT DISTINCT accounts.id
    FROM accounts
    INNER JOIN requested_accounts
      ON accounts.id = requested_accounts.account_id
        OR accounts.authorization_instance_source_account_id = requested_accounts.account_id
  )
  INSERT INTO account_list_availability_dirty (
    account_id, viewer_system_account_id, generation, applied_generation, reason,
    available_at_ms, claim_token, claimed_by, claim_until_ms, attempt_count,
    created_at_ms, updated_at_ms
  )
  SELECT accounts.id, accounts.system_account_id,
    COALESCE((
      SELECT MAX(projections.source_generation)
      FROM account_list_availability_projections projections
      WHERE projections.account_id = accounts.id
    ), 0) + 1,
    0, left(p_reason, 128), v_now_ms, NULL, NULL, NULL, 0, v_now_ms, v_now_ms
  FROM affected_accounts
  INNER JOIN accounts ON accounts.id = affected_accounts.id
  ON CONFLICT (account_id) DO UPDATE SET
    viewer_system_account_id = excluded.viewer_system_account_id,
    generation = account_list_availability_dirty.generation + 1,
    reason = excluded.reason,
    available_at_ms = LEAST(account_list_availability_dirty.available_at_ms, excluded.available_at_ms),
    claim_token = NULL,
    claimed_by = NULL,
    claim_until_ms = NULL,
    updated_at_ms = excluded.updated_at_ms;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_account_family(
  p_account_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[p_account_id], p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_authorization_family(
  p_authorization_id text,
  p_resource_type text,
  p_resource_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id
    FROM accounts
    WHERE accounts.authorization_instance_authorization_id = p_authorization_id
       OR (
         p_resource_type = 'account'
         AND (accounts.id = p_resource_id OR accounts.authorization_instance_source_account_id = p_resource_id)
       )
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_group(
  p_group_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT group_accounts.account_id
    FROM group_accounts
    WHERE group_accounts.group_id = p_group_id
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_tag(
  p_tag_id text,
  p_reason text
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT account_tag_bindings.account_id
    FROM account_tag_bindings
    WHERE account_tag_bindings.tag_id = p_tag_id
  ), p_reason);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_mark_dirty_quota_crossing(
  p_scope_type text,
  p_scope_id text,
  p_period text,
  p_old_cost double precision,
  p_new_cost double precision
) RETURNS void
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF p_scope_type NOT IN ('account_authorization', 'account_authorization_team') THEN
    RETURN;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id
    FROM accounts
    INNER JOIN resource_authorizations authorizations
      ON authorizations.id = accounts.authorization_instance_authorization_id
    LEFT JOIN resource_authorization_grants team_grants
      ON p_scope_type = 'account_authorization_team'
      AND team_grants.resource_type = authorizations.resource_type
      AND team_grants.resource_id = authorizations.resource_id
      AND team_grants.grantee_type = 'team'
      AND team_grants.grantee_team_id = authorizations.effective_source_team_id
      AND team_grants.status = 'active'
      AND (team_grants.expires_at IS NULL OR team_grants.expires_at > to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
    WHERE ((
          p_scope_type = 'account_authorization'
          AND authorizations.id = p_scope_id
        ) OR (
          p_scope_type = 'account_authorization_team'
          AND accounts.id || ':' || authorizations.effective_source_team_id = p_scope_id
        ))
      -- revision 31 授权治理简化：授权额度（resource_authorizations.limits_json /
      -- resource_authorization_grants.limits_json）全链退役，授权 scope 的额度
      -- 投影收敛为 NULL（enabled 恒 false），授权来源永不触发配额越限脏标记；
      -- 函数与 team_grants JOIN 保留（api_key 域共用 mark_dirty_accounts 管道）。
      AND COALESCE((NULL::jsonb -> p_period ->> 'enabled')::boolean, false)
      AND (
        COALESCE(p_old_cost, 0) >= COALESCE((NULL::jsonb -> p_period ->> 'limit')::double precision, 0)
      ) IS DISTINCT FROM (
        COALESCE(p_new_cost, 0) >= COALESCE((NULL::jsonb -> p_period ->> 'limit')::double precision, 0)
      )
  ), 'authorization_quota_' || p_period || '_crossed');
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_accounts_insert_dirty_statement_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_ids text[];
BEGIN
  SELECT array_agg(id) INTO v_account_ids FROM new_accounts;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(v_account_ids, 'account_fact_changed');
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_accounts_update_dirty_statement_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_ids text[];
BEGIN
  SELECT array_agg(new_accounts.id) INTO v_account_ids
  FROM new_accounts
  INNER JOIN old_accounts USING (id)
  WHERE ROW(
    new_accounts.config_revision,
    new_accounts.system_account_id,
    new_accounts.connection_driver_code,
    new_accounts.oauth_type,
    new_accounts.name,
    new_accounts.account_type,
    new_accounts.status,
    new_accounts.proxy_pool_id,
    new_accounts.concurrency_limit,
    new_accounts.rpm_limit,
    new_accounts.priority,
    new_accounts.super_priority_enabled,
    new_accounts.fallback_enabled,
    new_accounts.schedulable,
    new_accounts.availability_schedule_json,
    new_accounts.availability_schedule_next_check_at,
    new_accounts.notes,
    new_accounts.account_expires_at,
    new_accounts.cooldown_until,
    new_accounts.last_error_code,
    new_accounts.last_error_message,
    new_accounts.last_error_trace_id,
    new_accounts.cooldown_retest_failure_count,
    new_accounts.cooldown_retest_observation_started_at,
    new_accounts.cooldown_retest_last_at,
    new_accounts.cooldown_retest_last_status_code,
    new_accounts.temporary_unavailable_continuous_probe_enabled,
    new_accounts.expedited_recovery_enabled,
    new_accounts.health_check_connection_id,
    new_accounts.health_check_supported_model_id,
    new_accounts.health_check_endpoint_mode,
    new_accounts.last_health_check_at,
    new_accounts.next_health_check_at,
    new_accounts.last_health_success_at,
    new_accounts.health_check_failure_count,
    new_accounts.health_check_failure_started_at,
    new_accounts.last_health_check_status_code,
    new_accounts.last_health_check_error_code,
    new_accounts.last_health_check_error_message,
    new_accounts.last_health_check_trace_id,
    new_accounts.stream_failure_count,
    new_accounts.stream_failure_window_started_at,
    new_accounts.balance_query_enabled,
    new_accounts.balance_query_config_json,
    new_accounts.balance_query_next_refresh_at,
    new_accounts.authorization_instance_source_account_id,
    new_accounts.authorization_instance_authorization_id,
    new_accounts.authorization_instance_owner_system_account_id,
    new_accounts.deleted_at
  ) IS DISTINCT FROM ROW(
    old_accounts.config_revision,
    old_accounts.system_account_id,
    old_accounts.connection_driver_code,
    old_accounts.oauth_type,
    old_accounts.name,
    old_accounts.account_type,
    old_accounts.status,
    old_accounts.proxy_pool_id,
    old_accounts.concurrency_limit,
    old_accounts.rpm_limit,
    old_accounts.priority,
    old_accounts.super_priority_enabled,
    old_accounts.fallback_enabled,
    old_accounts.schedulable,
    old_accounts.availability_schedule_json,
    old_accounts.availability_schedule_next_check_at,
    old_accounts.notes,
    old_accounts.account_expires_at,
    old_accounts.cooldown_until,
    old_accounts.last_error_code,
    old_accounts.last_error_message,
    old_accounts.last_error_trace_id,
    old_accounts.cooldown_retest_failure_count,
    old_accounts.cooldown_retest_observation_started_at,
    old_accounts.cooldown_retest_last_at,
    old_accounts.cooldown_retest_last_status_code,
    old_accounts.temporary_unavailable_continuous_probe_enabled,
    old_accounts.expedited_recovery_enabled,
    old_accounts.health_check_connection_id,
    old_accounts.health_check_supported_model_id,
    old_accounts.health_check_endpoint_mode,
    old_accounts.last_health_check_at,
    old_accounts.next_health_check_at,
    old_accounts.last_health_success_at,
    old_accounts.health_check_failure_count,
    old_accounts.health_check_failure_started_at,
    old_accounts.last_health_check_status_code,
    old_accounts.last_health_check_error_code,
    old_accounts.last_health_check_error_message,
    old_accounts.last_health_check_trace_id,
    old_accounts.stream_failure_count,
    old_accounts.stream_failure_window_started_at,
    old_accounts.balance_query_enabled,
    old_accounts.balance_query_config_json,
    old_accounts.balance_query_next_refresh_at,
    old_accounts.authorization_instance_source_account_id,
    old_accounts.authorization_instance_authorization_id,
    old_accounts.authorization_instance_owner_system_account_id,
    old_accounts.deleted_at
  );
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(v_account_ids, 'account_fact_changed');
  RETURN NULL;
END;
$function$;

/**
 * Usage traffic updates last_used_at continuously. It is a displayed/sorted
 * telemetry value, not an availability decision, so update that projection
 * column in place instead of making the whole viewer unavailable for every
 * gateway request.
 */
CREATE OR REPLACE FUNCTION account_list_availability_accounts_last_used_projection_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  UPDATE account_list_availability_projections projections
  SET last_used_at_sort_key = NEW.last_used_at,
      payload_json = CASE
        WHEN NEW.last_used_at IS NULL THEN (projections.payload_json::jsonb - 'lastUsedAt')::text
        ELSE jsonb_set(
          projections.payload_json::jsonb,
          '{lastUsedAt}',
          to_jsonb(NEW.last_used_at),
          true
        )::text
      END
  WHERE projections.account_id = NEW.id;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorizations_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(
      NEW.id, NEW.resource_type, NEW.resource_id, 'authorization_fact_changed'
    );
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(
      OLD.id, OLD.resource_type, OLD.resource_id, 'authorization_fact_changed'
    );
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorization_sources_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(NEW.authorization_id, '', '', 'authorization_source_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_authorization_family(OLD.authorization_id, '', '', 'authorization_source_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_authorization_grants_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' AND NEW.grantee_type = 'team' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
      SELECT accounts.id
      FROM accounts
      INNER JOIN resource_authorizations authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      WHERE authorizations.resource_type = NEW.resource_type
        AND authorizations.resource_id = NEW.resource_id
        AND authorizations.effective_source_team_id = NEW.grantee_team_id
    ), 'authorization_team_grant_changed');
  END IF;
  IF TG_OP <> 'INSERT' AND OLD.grantee_type = 'team' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
      SELECT accounts.id
      FROM accounts
      INNER JOIN resource_authorizations authorizations
        ON authorizations.id = accounts.authorization_instance_authorization_id
      WHERE authorizations.resource_type = OLD.resource_type
        AND authorizations.resource_id = OLD.resource_id
        AND authorizations.effective_source_team_id = OLD.grantee_team_id
    ), 'authorization_team_grant_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_group_accounts_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[NEW.account_id], 'group_binding_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[OLD.account_id], 'group_binding_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_groups_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_group(COALESCE(NEW.id, OLD.id), 'group_fact_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_tag_bindings_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[NEW.account_id], 'tag_binding_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[OLD.account_id], 'tag_binding_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_tags_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'DELETE' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_tag(NEW.id, 'tag_fact_changed');
  END IF;
  IF TG_OP <> 'INSERT' THEN
    PERFORM juhe_business.account_list_availability_mark_dirty_tag(OLD.id, 'tag_fact_changed');
  END IF;
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_circuit_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  PERFORM juhe_business.account_list_availability_mark_dirty_account_family(COALESCE(NEW.account_id, OLD.account_id), 'circuit_changed');
  RETURN COALESCE(NEW, OLD);
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_system_account_health_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  INSERT INTO account_list_availability_projection_viewer_health (
    viewer_system_account_id, projection_count, oldest_projected_at,
    next_transition_at, is_current, updated_at
  ) VALUES (NEW.id, 0, NULL, NULL, 1, to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
  ON CONFLICT(viewer_system_account_id) DO NOTHING;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_projection_delete_health_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  INSERT INTO account_list_availability_projection_viewer_health (
    viewer_system_account_id, projection_count, oldest_projected_at,
    next_transition_at, is_current, updated_at
  ) VALUES (OLD.viewer_system_account_id, 0, NULL, NULL, 0, to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))
  ON CONFLICT(viewer_system_account_id) DO UPDATE SET
    is_current = 0,
    updated_at = excluded.updated_at;
  RETURN OLD;
END;
$function$;

DROP TRIGGER IF EXISTS account_list_availability_accounts_insert ON accounts;
CREATE TRIGGER account_list_availability_accounts_insert
AFTER INSERT ON accounts
REFERENCING NEW TABLE AS new_accounts
FOR EACH STATEMENT EXECUTE FUNCTION account_list_availability_accounts_insert_dirty_statement_trigger();
DROP TRIGGER IF EXISTS account_list_availability_accounts_update ON accounts;
CREATE TRIGGER account_list_availability_accounts_update
AFTER UPDATE ON accounts
REFERENCING OLD TABLE AS old_accounts NEW TABLE AS new_accounts
FOR EACH STATEMENT EXECUTE FUNCTION account_list_availability_accounts_update_dirty_statement_trigger();
DROP TRIGGER IF EXISTS account_list_availability_accounts_last_used ON accounts;
CREATE TRIGGER account_list_availability_accounts_last_used
AFTER UPDATE OF last_used_at ON accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_accounts_last_used_projection_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorizations ON resource_authorizations;
CREATE TRIGGER account_list_availability_authorizations
AFTER INSERT OR UPDATE OR DELETE ON resource_authorizations
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorizations_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorization_sources ON resource_authorization_sources;
CREATE TRIGGER account_list_availability_authorization_sources
AFTER INSERT OR UPDATE OR DELETE ON resource_authorization_sources
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorization_sources_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_authorization_grants ON resource_authorization_grants;
CREATE TRIGGER account_list_availability_authorization_grants
AFTER INSERT OR UPDATE OR DELETE ON resource_authorization_grants
FOR EACH ROW EXECUTE FUNCTION account_list_availability_authorization_grants_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_group_accounts ON group_accounts;
CREATE TRIGGER account_list_availability_group_accounts
AFTER INSERT OR UPDATE OR DELETE ON group_accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_group_accounts_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_groups ON groups;
CREATE TRIGGER account_list_availability_groups
AFTER UPDATE OR DELETE ON groups
FOR EACH ROW EXECUTE FUNCTION account_list_availability_groups_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_tag_bindings ON account_tag_bindings;
CREATE TRIGGER account_list_availability_tag_bindings
AFTER INSERT OR UPDATE OR DELETE ON account_tag_bindings
FOR EACH ROW EXECUTE FUNCTION account_list_availability_tag_bindings_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_tags ON account_tags;
CREATE TRIGGER account_list_availability_tags
AFTER UPDATE OR DELETE ON account_tags
FOR EACH ROW EXECUTE FUNCTION account_list_availability_tags_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_circuits ON account_circuit_incidents;
CREATE TRIGGER account_list_availability_circuits
AFTER INSERT OR UPDATE OR DELETE ON account_circuit_incidents
FOR EACH ROW EXECUTE FUNCTION account_list_availability_circuit_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_system_account_health ON system_accounts;
CREATE TRIGGER account_list_availability_system_account_health
AFTER INSERT ON system_accounts
FOR EACH ROW EXECUTE FUNCTION account_list_availability_system_account_health_trigger();
DROP TRIGGER IF EXISTS account_list_availability_projection_delete_health ON account_list_availability_projections;
CREATE TRIGGER account_list_availability_projection_delete_health
AFTER DELETE ON account_list_availability_projections
FOR EACH ROW EXECUTE FUNCTION account_list_availability_projection_delete_health_trigger();
-- PLAN-20261017T035500000Z：proxy_profiles 的 dirty 触发器扇出为结构性纯
-- churn（投影管线构建/写入/读链零 proxy 消费，取证见计划），移除定义并对
-- 存量库幂等清理；J3a 探测回写不再标脏。
DROP TRIGGER IF EXISTS account_list_availability_proxies ON proxy_profiles;
DROP FUNCTION IF EXISTS juhe_business.account_list_availability_proxy_dirty_trigger();
DROP FUNCTION IF EXISTS juhe_business.account_list_availability_mark_dirty_proxy(text, text);
` +
			DirtyTriggersShapeGuardRev51Head +
			DirtyTriggersStatementRev51SQL +
			dirtyTriggersShapeGuardRev46Head +
			DirtyTriggersStatementRev46SQL +
			dirtyTriggersShapeGuardRev45Head +
			DirtyTriggersStatementRev45SQL +
			dirtyTriggersShapeGuardRev39Head +
			DirtyTriggersStatementRev39SQL +
			dirtyTriggersShapeGuardMid +
			dirtyTriggersShapeGuardTail,
	},
	{
		// 代理池投影 dirty 扇出（代理池设计 §4.5；独立池健康探测退役后统一
		// 消费代理检测 test_status）：池/成员/租约/代理配置列变化按绑定账户
		// 标脏；test_status 只在进入/离开 failed 的布尔跃迁时标脏（J3a 任一
		// vendor 目标失败即整体 failed、跨池排除），不按
		// latency/last_tested_at 或 passed↔warning↔unknown 高频 churn。
		// 所有函数都汇聚到 account_list_availability_mark_dirty_accounts，
		// 共用 advisory 锁与有界等待。
		SchemaName: "juhe_business",
		Source:     "proxy-pool-dirty-triggers",
		SQL: `
CREATE OR REPLACE FUNCTION account_list_availability_proxy_pool_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_pool_id text;
BEGIN
  IF TG_OP = 'INSERT' THEN
    RETURN NULL;
  END IF;
  IF TG_OP = 'DELETE' THEN
    v_pool_id := OLD.id;
  ELSE
    v_pool_id := NEW.id;
  END IF;
  IF TG_OP = 'UPDATE'
     AND ROW(NEW.name, NEW.enabled, NEW.strategy) IS NOT DISTINCT FROM ROW(OLD.name, OLD.enabled, OLD.strategy) THEN
    RETURN NULL;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id FROM accounts WHERE accounts.proxy_pool_id = v_pool_id
  ), 'proxy_pool_changed');
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_proxy_pool_member_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_pool_ids text[] := ARRAY[]::text[];
BEGIN
  IF TG_OP IN ('INSERT', 'UPDATE') THEN
    v_pool_ids := array_append(v_pool_ids, NEW.pool_id);
  END IF;
  IF TG_OP IN ('UPDATE', 'DELETE') THEN
    v_pool_ids := array_append(v_pool_ids, OLD.pool_id);
  END IF;
  IF COALESCE(array_length(v_pool_ids, 1), 0) = 0 THEN
    RETURN NULL;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id FROM accounts WHERE accounts.proxy_pool_id = ANY(v_pool_ids)
  ), 'proxy_pool_member_changed');
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_account_proxy_lease_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
DECLARE
  v_account_id text;
BEGIN
  IF TG_OP = 'DELETE' THEN
    v_account_id := OLD.account_id;
  ELSE
    v_account_id := NEW.account_id;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY[v_account_id], 'account_proxy_lease_changed');
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION account_list_availability_proxy_profile_dirty_trigger()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = juhe_business, public
AS $function$
BEGIN
  IF TG_OP <> 'UPDATE' THEN
    RETURN NULL;
  END IF;
  IF ROW(NEW.name, NEW.type, NEW.enabled) IS NOT DISTINCT FROM ROW(OLD.name, OLD.type, OLD.enabled)
     AND ((OLD.test_status = 'failed') IS NOT DISTINCT FROM (NEW.test_status = 'failed')) THEN
    RETURN NULL;
  END IF;
  PERFORM juhe_business.account_list_availability_mark_dirty_accounts(ARRAY(
    SELECT accounts.id FROM accounts
    INNER JOIN proxy_pool_members ON proxy_pool_members.pool_id = accounts.proxy_pool_id
    WHERE proxy_pool_members.proxy_profile_id = NEW.id
  ), 'proxy_profile_changed');
  RETURN NULL;
END;
$function$;

DROP TRIGGER IF EXISTS account_list_availability_proxy_pools ON proxy_pools;
CREATE TRIGGER account_list_availability_proxy_pools
AFTER INSERT OR UPDATE OR DELETE ON proxy_pools
FOR EACH ROW EXECUTE FUNCTION account_list_availability_proxy_pool_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_proxy_pool_members ON proxy_pool_members;
CREATE TRIGGER account_list_availability_proxy_pool_members
AFTER INSERT OR UPDATE OR DELETE ON proxy_pool_members
FOR EACH ROW EXECUTE FUNCTION account_list_availability_proxy_pool_member_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_account_proxy_leases ON account_proxy_leases;
CREATE TRIGGER account_list_availability_account_proxy_leases
AFTER INSERT OR UPDATE OR DELETE ON account_proxy_leases
FOR EACH ROW EXECUTE FUNCTION account_list_availability_account_proxy_lease_dirty_trigger();
DROP TRIGGER IF EXISTS account_list_availability_proxy_profiles ON proxy_profiles;
CREATE TRIGGER account_list_availability_proxy_profiles
AFTER UPDATE OF name, type, enabled, test_status ON proxy_profiles
FOR EACH ROW EXECUTE FUNCTION account_list_availability_proxy_profile_dirty_trigger();
`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-table",
		SQL: `CREATE TABLE IF NOT EXISTS model_check_question_bank (
      id text PRIMARY KEY,
      title text NOT NULL,
      title_norm text NOT NULL,
      question_text text NOT NULL,
      reference_answer text NOT NULL,
      key_points_json text,
      status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
      reject_reason text,
      created_by text NOT NULL,
      created_scope text NOT NULL,
      is_builtin integer NOT NULL DEFAULT 0 CHECK (is_builtin IN (0, 1)),
      reviewed_by text,
      reviewed_at text,
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		// 系统内置题标记列（模型检测设计 §5.7 系统内置题）：历史库幂等补列，
		// 新库由上方 CREATE TABLE 直接声明。
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-builtin-pg-column",
		SQL:        `ALTER TABLE model_check_question_bank ADD COLUMN IF NOT EXISTS is_builtin integer NOT NULL DEFAULT 0`,
	},
	{
		// 提交门禁测试记录表（检测题库提交门禁设计）：每次 POST
		// /question-bank/test 的同步诊断结果落一行。verdict 与 alignment 的
		// CHECK 与 Go 侧常量一致；diagnosis_json 存裁判完整诊断 JSON；
		// http_status 可空（直连失败无 HTTP 状态）；draft_hash 供提交门禁
		// 比对题目内容哈希。CREATE TABLE IF NOT EXISTS 幂等。
		SchemaName: "juhe_business",
		Source:     "model-check-question-tests-table",
		SQL: `CREATE TABLE IF NOT EXISTS model_check_question_tests (
      id text PRIMARY KEY,
      created_by text NOT NULL,
      account_id text NOT NULL,
      account_name text NOT NULL DEFAULT '',
      model text NOT NULL,
      draft_hash text NOT NULL,
      verdict text NOT NULL CHECK (verdict IN ('pass', 'fail', 'invalid', 'request_failed')),
      alignment text NOT NULL DEFAULT '' CHECK (alignment IN ('', 'aligned', 'misaligned', 'unknown')),
      diagnosis_json text,
      http_status integer,
      latency_ms integer NOT NULL DEFAULT 0,
      created_at text NOT NULL
    )`,
	},
	{
		// 历史提交门禁透出列（last_test）：PG 的 model_check_question_bank
		// CREATE TABLE 未内联两列，新库与历史库统一由下方幂等 ALTER 补列
		//（仅已退役 SQLite 建表 DDL 内联声明，见 git 历史）。last_test_id 记录
		// 通过门禁的测试记录 id，last_test_json 存题目视图摘要 JSON；2026-11-30
		// 用户裁决后题目保存不再落测试元数据，两列退役为历史列：应用层不再
		// 读取、创建不再写入、更新时清空，列保留避免破坏性 schema 变更。
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-lasttest-pg-column",
		SQL:        `ALTER TABLE model_check_question_bank ADD COLUMN IF NOT EXISTS last_test_id text`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-lasttest-pg-column",
		SQL:        `ALTER TABLE model_check_question_bank ADD COLUMN IF NOT EXISTS last_test_json text`,
	},
	{
		// media_jobs 异步媒体任务表（媒体设计 §8.2，M2）：id 是对外 job id
		//（video_ 前缀，不用上游 id）；kind 覆盖视频与 M3 长音频两形态；
		// account_id 是账户亲和列（§7：任务面不进派发循环；provider_code /
		// provider_protocol_profile_id 供应商维度列已随 B4 存储迁移批拆除——
		// 列名是 provider 维度但语义已是 vendor，且对 gpt 账户持久化的是
		// legacy token "openai"；读面供应商原经 accounts.vendor_code 水合，
		// 该列已随 revision 45 退役，连接身份由 connection_driver_code 承载）；
		// artifact_json 只存定位指针与上游时效时间，零资源存储（§8.1）。引用
		// 列沿表族事实（api_keys.id / accounts.id 均为 text）与 usage_records
		// 记录表先例不加外键——账户删除后任务行仍需存在（任务不可达错误
		// 语义），避免记录表反向阻断账户物理清理。owner_system_account_id 是
		// 任务归属系统账户（会话 owner，AI 问答免 Key 直调计划 §3.3）：AI 问答
		// 会话不再创建专用 API Key，归属不能经 api_keys join 推导，读面直接按
		// 该列判定；api_key_id 保留为历史审计列（外部 /v1 任务面仍按它做
		// Key 级隔离）。CREATE TABLE IF NOT EXISTS 幂等。
		SchemaName: "juhe_business",
		Source:     "media-jobs-table",
		SQL: `CREATE TABLE IF NOT EXISTS media_jobs (
      id text PRIMARY KEY,
      kind text NOT NULL CHECK (kind IN ('video', 'audio_transcription', 'audio_speech')),
      api_key_id text NOT NULL,
      owner_system_account_id text NOT NULL DEFAULT '',
      account_id text NOT NULL,
      upstream_job_id text NOT NULL,
      status text NOT NULL CHECK (status IN ('queued', 'in_progress', 'completed', 'failed', 'cancelled', 'expired')),
      request_snapshot_json text NOT NULL DEFAULT '{}',
      artifact_json text NOT NULL DEFAULT '{}',
      error_json text NOT NULL DEFAULT '{}',
      usage_json text NOT NULL DEFAULT '{}',
      cost_usd double precision NOT NULL DEFAULT 0,
      params_applied_json text NOT NULL DEFAULT '[]',
      params_ignored_json text NOT NULL DEFAULT '[]',
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		// media_jobs 归属改列（AI 问答免 Key 直调计划 §3.3）：加法式补列后把
		// 存量行的归属从 api_keys.system_account_id 回填一次。api_key_id 为空的
		// 新行（内部通道创建）不参与回填，创建路径直接写 owner 列。幂等：
		// 已有非空 owner 的行不会被覆盖，重复执行零副作用。
		SchemaName: "juhe_business",
		Source:     "media-jobs-owner-system-account-column",
		SQL:        `ALTER TABLE juhe_business.media_jobs ADD COLUMN IF NOT EXISTS owner_system_account_id text NOT NULL DEFAULT ''`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "media-jobs-owner-system-account-column",
		SQL: `UPDATE juhe_business.media_jobs mj
      SET owner_system_account_id = ak.system_account_id
      FROM juhe_business.api_keys ak
      WHERE mj.api_key_id = ak.id
        AND mj.owner_system_account_id = ''`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-quality-custom-question-ids-pg-column",
		SQL:        `ALTER TABLE model_quality_policies ADD COLUMN IF NOT EXISTS custom_question_ids text`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-quality-custom-question-ids-pg-column",
		SQL:        `ALTER TABLE model_quality_schedules ADD COLUMN IF NOT EXISTS custom_question_ids text`,
	},
	{
		// 定时质量检查间隔下限从 10 分钟放开到 1 分钟（schedule_now 契约）。
		// 幂等迁移：仅当存量表上仍挂着旧的下限 10 匿名 CHECK 时替换。旧内联
		// 约束被 PG 规范化为 ((interval_minutes >= 10) AND (interval_minutes <=
		// 10080))，按表 + conkey 列 + 规范化文本定位（recovery_interval_minutes
		// 的 BETWEEN 10 约束不在范围内：列名不同且 conkey 不同）。建表 DDL 的
		// 新库不会命中旧文本，只会补上具名约束，语义一致、重复执行无副作用。
		SchemaName: "juhe_business",
		Source:     "model-quality-schedule-interval-pg-check",
		SQL: `DO $$
DECLARE
  legacy_constraint text;
BEGIN
  IF to_regclass('juhe_business.model_quality_schedules') IS NOT NULL THEN
    SELECT c.conname INTO legacy_constraint
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'model_quality_schedules'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%(interval_minutes >= 10)%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'interval_minutes'
          AND a.attnum = ANY(c.conkey)
      );
    IF legacy_constraint IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.model_quality_schedules DROP CONSTRAINT %I', legacy_constraint);
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'model_quality_schedules'
        AND c.conname = 'model_quality_schedules_interval_minutes_range_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.model_quality_schedules ADD CONSTRAINT model_quality_schedules_interval_minutes_range_check CHECK (interval_minutes BETWEEN 1 AND 10080)';
    END IF;
  END IF;
END
$$`,
	},
	{
		// 定时检查两档间隔与连续不达标处罚批（revision 53，模型质量定时检查与
		// 处罚恢复设计 §6.1）：四条可空无默认加列。两档间隔存储层 CHECK 取
		// 5..10080，与管理面校验下限对齐（存量原间隔不足 5 的行由 revision 53
		// 回填 GREATEST(interval_minutes, 5) 抬到 5）；旧列 interval_minutes
		// 本发布批次保留不读不写。
		SchemaName: "juhe_business",
		Source:     "model-quality-schedule-tiered-interval-pg-columns",
		SQL:        `ALTER TABLE model_quality_schedules ADD COLUMN IF NOT EXISTS active_interval_minutes integer`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-quality-schedule-tiered-interval-pg-columns",
		SQL:        `ALTER TABLE model_quality_schedules ADD COLUMN IF NOT EXISTS idle_interval_minutes integer`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-quality-schedule-tiered-interval-pg-columns",
		SQL:        `ALTER TABLE model_quality_schedules ADD COLUMN IF NOT EXISTS penalty_failure_threshold integer`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-quality-schedule-tiered-interval-pg-columns",
		SQL:        `ALTER TABLE model_quality_schedules ADD COLUMN IF NOT EXISTS consecutive_failures integer`,
	},
	{
		// 本批（revision 53）上方四条新列的五个具名 CHECK 幂等补挂（表级 idle >= active 须显式命名；
		// 列级四条的具名与 PG 内联 CHECK 自动名同文，保证 fresh 与迁移库
		// pg_constraint conname / pg_get_constraintdef 一致）。CHECK 对 NULL
		// 恒通过，先于 revision 53 步骤的回填执行不拦存量行。
		SchemaName: "juhe_business",
		Source:     "model-quality-schedule-tiered-interval-pg-checks",
		SQL: `DO $$
BEGIN
  IF to_regclass('juhe_business.model_quality_schedules') IS NOT NULL THEN
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'model_quality_schedules'
        AND c.conname = 'model_quality_schedules_active_interval_minutes_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.model_quality_schedules ADD CONSTRAINT model_quality_schedules_active_interval_minutes_check CHECK (active_interval_minutes BETWEEN 5 AND 10080)';
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'model_quality_schedules'
        AND c.conname = 'model_quality_schedules_idle_interval_minutes_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.model_quality_schedules ADD CONSTRAINT model_quality_schedules_idle_interval_minutes_check CHECK (idle_interval_minutes BETWEEN 5 AND 10080)';
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'model_quality_schedules'
        AND c.conname = 'model_quality_schedules_penalty_failure_threshold_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.model_quality_schedules ADD CONSTRAINT model_quality_schedules_penalty_failure_threshold_check CHECK (penalty_failure_threshold BETWEEN 1 AND 5)';
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'model_quality_schedules'
        AND c.conname = 'model_quality_schedules_consecutive_failures_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.model_quality_schedules ADD CONSTRAINT model_quality_schedules_consecutive_failures_check CHECK (consecutive_failures >= 0)';
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'model_quality_schedules'
        AND c.conname = 'model_quality_schedules_interval_tiers_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.model_quality_schedules ADD CONSTRAINT model_quality_schedules_interval_tiers_check CHECK (idle_interval_minutes >= active_interval_minutes)';
    END IF;
  END IF;
END
$$`,
	},
	{
		// accounts.health_check_endpoint_mode CHECK 增补 M1 同步音频探针形态
		// （音频设计 §11.1）：audio_speech、audio_transcription_json；M2 视频
		// 增补 video_create / video_get / video_content / video_cancel（媒体
		// 设计 §11.6）；M3f 长音频任务族增补 audio_job_create / audio_job_get /
		// audio_job_content / audio_job_cancel（媒体设计 §4.2，词表与前端
		// AccountSupportedEndpointMode 同步；四值非健康检查形态，仅随列
		// CHECK 词表一致性入库）；M5b realtime 增 realtime_session（GET
		// /v1/realtime WS 升级请求，Realtime 设计 §6，同随词表一致性入库，
		// 自动探针形态未定不设默认）；供应商与上游协议面重构批（设计 :114）
		// 增补 message_token_counting / count_tokens / embed_content → 25 值；
		// 2026-11-20 协议补齐批增补 embeddings_json / rerank_json → 固定
		// §2.2 的 27 值。幂等迁移沿 model-quality-schedule-
		// interval-pg-check 先例：按表 + conkey 列 + 约束定义文本定位——
		// 存量表上缺 27 值词表的旧 CHECK（含 M2 之前无 video_*、M2～M3e 有
		// video_* 无 audio_job_*、M3f 后有 audio_job_* 无 realtime_session、
		// realtime 后无 count_tokens 三新值、本批前无 embeddings/rerank 的
		// 五种状态；建表内联约束被 PG 自动命名为
		// accounts_health_check_endpoint_mode_check）先删除，再按名字补上含
		// 新值的具名约束。定位谓词必须用最新值 rerank_json：旧谓词
		// message_token_counting 对 25 值约束不再命中，会假成功跳过替换。
		// 建表 DDL 已含 27 值的新库：内联约束的 PG 自动名与具名约束同名，
		// 第二步 IF NOT EXISTS 直接命中跳过，不会产生重复约束；重复执行无
		// 副作用。
		SchemaName: "juhe_business",
		Source:     "accounts-health-check-endpoint-mode-pg-check",
		SQL: `DO $$
DECLARE
  legacy_constraint text;
BEGIN
  IF to_regclass('juhe_business.accounts') IS NOT NULL THEN
    SELECT c.conname INTO legacy_constraint
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'accounts'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%health_check_endpoint_mode%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%rerank_json%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'health_check_endpoint_mode'
          AND a.attnum = ANY(c.conkey)
      );
    IF legacy_constraint IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.accounts DROP CONSTRAINT %I', legacy_constraint);
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'accounts'
        AND c.conname = 'accounts_health_check_endpoint_mode_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.accounts ADD CONSTRAINT accounts_health_check_endpoint_mode_check CHECK (health_check_endpoint_mode IN (''images_json'', ''chat_json'', ''chat_sse'', ''responses_json'', ''responses_sse'', ''messages_json'', ''messages_sse'', ''message_token_counting'', ''generate_content_json'', ''generate_content_sse'', ''interactions_json'', ''interactions_sse'', ''count_tokens'', ''embed_content'', ''embeddings_json'', ''rerank_json'', ''audio_speech'', ''audio_transcription_json'', ''video_create'', ''video_get'', ''video_content'', ''video_cancel'', ''audio_job_create'', ''audio_job_get'', ''audio_job_content'', ''audio_job_cancel'', ''realtime_session''))';
    END IF;
  END IF;
END
$$`,
	},
	{
		// 账户代理池绑定外键兜底（代理池设计 §4.4）：二元互斥 CHECK 已随
		// 直连代理绑定列退役（revision 51），本 DO 块只保留 proxy_pool_id
		// 外键的幂等补挂分支，防止列已存在但外键缺失的半成品库通过启动门。
		SchemaName: "juhe_business",
		Source:     "accounts-proxy-target-single-check",
		SQL: `DO $$
BEGIN
  IF to_regclass('juhe_business.accounts') IS NOT NULL THEN
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'accounts'
        AND c.conname = 'accounts_proxy_pool_id_fkey'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.accounts ADD CONSTRAINT accounts_proxy_pool_id_fkey FOREIGN KEY (proxy_pool_id) REFERENCES juhe_business.proxy_pools(id) ON DELETE RESTRICT';
    END IF;
  END IF;
END
$$`,
	},
	{
		// groups.group_kind（超级分组设计 §3.1）：新库由建表 DDL 内联声明；
		// 存量库由幂等 ALTER 补列。DEFAULT 'standard' 与 DDL 同构，常量
		// CHECK 词表对存量行（取默认值）恒满足。
		SchemaName: "juhe_business",
		Source:     "super-group-groups-kind-column",
		SQL:        `ALTER TABLE groups ADD COLUMN IF NOT EXISTS group_kind text NOT NULL DEFAULT 'standard' CHECK (group_kind IN ('standard','super'))`,
	},
	{
		// api_keys.scheduling_preference_id 绑定列（调度偏好独立实体
		// PLAN-20261012T033000000Z P1）：新库与历史库统一由幂等 ALTER 补列
		//（model-check-question-bank-lasttest-pg-column 先例——PG CREATE TABLE
		// 未内联该列），存量行取 NULL 恒满足列级 REFERENCES 声明。外键无
		// ON DELETE 子句（NO ACTION）仅作 belt：删除被引用偏好在服务层返回
		// 409，存在性 / owner 校验以事务内校验为主。
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-api-keys-column",
		SQL:        `ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS scheduling_preference_id text REFERENCES scheduling_preferences(id)`,
	},
	{
		// security_policies 安全策略实体（API Key 安全策略与出站内容脱敏设计
		// §4.1，批A 存储）：与 scheduling_preferences 同构的 owner 归属实体——
		// system_account_id 内置行恒 NULL（全局只读例外）；不加 owner 外键（契约
		// 只要求 api_keys 侧引用声明，自定义行 owner 非空由写入口事务内校验）。
		// rules_json 统一存规范化 JSON（{"rules":[...]}，写入口校验后落库，空规
		// 则集 = 请求原样转发）。置于本位：下方 api_keys.security_policy_id
		// ALTER 与新库语义均要求目标表先存在。CREATE TABLE IF NOT EXISTS 幂等。
		SchemaName: "juhe_business",
		Source:     "security-policies-table",
		SQL: `CREATE TABLE IF NOT EXISTS security_policies (
      id text PRIMARY KEY,
      system_account_id text,
      name text NOT NULL,
      description text,
      rules_json text,
      built_in integer NOT NULL DEFAULT 0 CHECK (built_in IN (0, 1)),
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`,
	},
	{
		// security_policies.protection_count 防护次数累计列（API Key 安全策略
		// 与出站内容脱敏设计 §4.3.1 写后缓存）：gateway 终态 INCRBY 进 Redis、
		// 进程内刷写任务周期 GETDEL 合并入列；展示用途的运行态累计，不参与
		// CAS（刷写 UPDATE 显式 updated_at=updated_at）。新库与存量库统一由幂
		// 等 ALTER 补列（PG CREATE TABLE 未内联该列，model-check-question-bank
		// 先例），revision 21 纯 DDL 空号、不入升级账本（账本设计 §6.4）。
		SchemaName: "juhe_business",
		Source:     "security-policies-protection-count-column",
		SQL:        `ALTER TABLE security_policies ADD COLUMN IF NOT EXISTS protection_count bigint NOT NULL DEFAULT 0`,
	},
	{
		// api_keys.security_policy_id 绑定列（API Key 安全策略与出站内容脱敏设
		// 计 §4.1，批A 存储）：新库与历史库统一由幂等 ALTER 补列，模式同上方
		// scheduling_preference_id 先例（PG CREATE TABLE 未内联该列），存量行取
		// NULL 恒满足列级 REFERENCES 声明。外键无 ON DELETE 子句（NO ACTION）
		// 仅作 belt：删除被引用策略在服务层先同事务重置绑定回内置固定 ID 再删
		// 行，存在性 / owner 校验以事务内校验为主。
		SchemaName: "juhe_business",
		Source:     "security-policies-api-keys-column",
		SQL:        `ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS security_policy_id text REFERENCES security_policies(id)`,
	},
	{
		// api_keys.purpose CHECK 三值 legacy 词表收敛（2026-10-14 studio 退场
		// 契约修订，取代原「收窄回 ('general', 'chat')」的二值退场批）：词表
		// 统一 ('general', 'chat', 'studio')——'studio' 仅为存量遗留词表值，
		// 新建库由上方建表 DDL 内联声明。本 DO 块只做加法式修复：约束定义含
		// 'studio' 的 purpose CHECK（现网旧内联约束本就是三值）一律不动；发现
		// 二值 purpose CHECK（定义不含 'studio'，在途批次引入）先删除，仅当库
		// 内不存在任何 purpose CHECK 时补三值具名约束。幂等：三值库两步均无
		// 操作，二值库收敛一次后重跑无副作用。studio 行 / 列 / 表的清理不在
		// ensure 内（破坏性动作收敛到 --apply-studio-retirement 显式维护命令）。
		SchemaName: "juhe_business",
		Source:     "api-keys-purpose-studio-retirement-pg-check",
		SQL: `DO $$
DECLARE
  binary_constraint text;
  purpose_check_count bigint;
BEGIN
  IF to_regclass('juhe_business.api_keys') IS NOT NULL THEN
    SELECT c.conname INTO binary_constraint
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'api_keys'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%purpose%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%studio%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'purpose'
          AND a.attnum = ANY(c.conkey)
      );
    IF binary_constraint IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.api_keys DROP CONSTRAINT %I', binary_constraint);
    END IF;
    SELECT count(*) INTO purpose_check_count
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'api_keys'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%purpose%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'purpose'
          AND a.attnum = ANY(c.conkey)
      );
    IF purpose_check_count = 0 THEN
      EXECUTE 'ALTER TABLE juhe_business.api_keys ADD CONSTRAINT api_keys_purpose_check CHECK (purpose IN (''general'', ''chat'', ''studio''))';
    END IF;
  END IF;
END
$$`,
	},
	{
		// account_connections.account_id → accounts(id) 反向外键（供应商与上游
		// 协议面重构设计 §2.1）：account_connections 先于 accounts 建（accounts
		// 的 (account_id, health_check_connection_id) 复合外键内联引用其
		// (account_id, id) 唯一键），PG 外键目标必须已存在，故反向引用在本
		// DO 块按具名约束幂等补挂——与 api-keys-purpose DO 块同守卫模式，
		// 建表内联不可行时的标准到达路径，fresh 与存量库一致收敛。ON DELETE
		// CASCADE：资源账户删除级联删除全部连接（设计 §2.1）。
		SchemaName: "juhe_business",
		Source:     "account-connections-account-fk",
		SQL: `DO $$
BEGIN
  IF to_regclass('juhe_business.account_connections') IS NOT NULL
     AND to_regclass('juhe_business.accounts') IS NOT NULL
     AND NOT EXISTS (
      SELECT 1
      FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'account_connections'
        AND c.conname = 'fk_account_connections_account'
    ) THEN
    EXECUTE 'ALTER TABLE juhe_business.account_connections ADD CONSTRAINT fk_account_connections_account FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE';
  END IF;
END
$$`,
	},
	{
		// models 能力声明三列（T82 生产缺陷根治：personal custom 目录行的
		// 能力矩阵恒空，AI 对话主模型不注入任何内部工具）：新库由建表 DDL
		// 内联声明；存量库由本组三条幂等 ALTER 补列（media-stats-pg-columns
		// 单 Source 多语句先例）。DEFAULT 与建表 DDL 同构（object '{}' /
		// array '[]'），存量行取默认值恒满足 jsonb_typeof 列级 CHECK；
		// builtin seed / legacy import / mockdata 不落这三列，默认值即
		// 「未声明」语义。ADD COLUMN 携带 NOT NULL DEFAULT + CHECK，与
		// expedited_recovery_enabled / group_kind 全列先例一致。
		SchemaName: "juhe_business",
		Source:     "models-capability-declaration-pg-columns",
		SQL:        `ALTER TABLE models ADD COLUMN IF NOT EXISTS supported_tools_by_protocol_json text NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(supported_tools_by_protocol_json::jsonb) = 'object')`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "models-capability-declaration-pg-columns",
		SQL:        `ALTER TABLE models ADD COLUMN IF NOT EXISTS input_modalities_json text NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(input_modalities_json::jsonb) = 'array')`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "models-capability-declaration-pg-columns",
		SQL:        `ALTER TABLE models ADD COLUMN IF NOT EXISTS output_modalities_json text NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(output_modalities_json::jsonb) = 'array')`,
	},
	{
		// 演练场产物暂存（2026-11-09 用户裁决：由本地文件改为 PG bytea，
		// 多节点无需共享盘）。图片/语音字节与视频任务引用 JSON 同表，kind
		// 区分；24h 懒清理按 created_at 全表删除。
		SchemaName: "juhe_business",
		Source:     "playground-artifacts",
		SQL: `CREATE TABLE IF NOT EXISTS playground_artifacts (
      system_account_id text NOT NULL,
      id text NOT NULL,
      kind text NOT NULL,
      mime_type text NOT NULL DEFAULT '',
      data bytea NOT NULL,
      created_at bigint NOT NULL,
      PRIMARY KEY (system_account_id, id)
    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "playground-artifacts",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_playground_artifacts_created_at ON playground_artifacts (created_at)`,
	},
	{
		// 演练场图像工作台（2026-11-22 用户裁决：生图改异步任务 + 生成历史
		// 卡片；结果图/参考图保留 7 天到期删字节，任务记录长期保留）。
		// playground_artifacts 加 job_id 列关联图像产物与参考图（speech/video
		// 为空串）；任务记录独立成表，记录行永不删除。DEFAULT + jsonb_typeof
		// CHECK 与 models 能力声明三列同构。
		SchemaName: "juhe_business",
		Source:     "playground-artifacts",
		SQL:        `ALTER TABLE playground_artifacts ADD COLUMN IF NOT EXISTS job_id text NOT NULL DEFAULT ''`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "playground-image-jobs",
		SQL: `CREATE TABLE IF NOT EXISTS playground_image_jobs (
	      system_account_id text NOT NULL,
	      id text NOT NULL,
	      status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','completed','failed')),
	      account_id text NOT NULL,
	      model_id text NOT NULL,
	      prompt text NOT NULL,
	      params jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(params::jsonb) = 'object'),
	      result_artifact_ids jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(result_artifact_ids::jsonb) = 'array'),
	      reference_artifact_ids jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(reference_artifact_ids::jsonb) = 'array'),
	      input_tokens bigint NOT NULL DEFAULT 0,
	      output_tokens bigint NOT NULL DEFAULT 0,
	      total_tokens bigint NOT NULL DEFAULT 0,
	      cost_usd double precision,
	      error_message text NOT NULL DEFAULT '',
	      images_expired boolean NOT NULL DEFAULT false,
	      expires_at bigint NOT NULL DEFAULT 0,
	      created_at bigint NOT NULL,
	      updated_at bigint NOT NULL,
	      completed_at bigint NOT NULL DEFAULT 0,
	      PRIMARY KEY (system_account_id, id)
	    )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "playground-image-jobs",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_playground_image_jobs_account_created ON playground_image_jobs (system_account_id, created_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "playground-image-jobs",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_playground_image_jobs_expiry ON playground_image_jobs (expires_at) WHERE expires_at > 0`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_sets (
			system_account_id text NOT NULL, id text NOT NULL, name text NOT NULL,
			brief text NOT NULL DEFAULT '', script text NOT NULL DEFAULT '',
			created_at bigint NOT NULL, updated_at bigint NOT NULL,
			PRIMARY KEY(system_account_id,id)
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_assets (
			system_account_id text NOT NULL, id text NOT NULL, set_id text NOT NULL,
			category text NOT NULL CHECK(category IN ('image','audio','video')), label text NOT NULL,
			mime_type text NOT NULL, data bytea NOT NULL, byte_size bigint NOT NULL,
			checksum text NOT NULL, duration_ms bigint NOT NULL DEFAULT 0, created_at bigint NOT NULL,
			external_url text NOT NULL DEFAULT '',
			PRIMARY KEY(system_account_id,id),
			FOREIGN KEY(system_account_id,set_id) REFERENCES playground_video_sets(system_account_id,id) ON DELETE CASCADE
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_shots (
			system_account_id text NOT NULL, id text NOT NULL, set_id text NOT NULL,
			sort_index integer NOT NULL, draft_input jsonb NOT NULL,
			latest_generation_id text NOT NULL DEFAULT '', created_at bigint NOT NULL, updated_at bigint NOT NULL,
			PRIMARY KEY(system_account_id,id),
			FOREIGN KEY(system_account_id,set_id) REFERENCES playground_video_sets(system_account_id,id) ON DELETE CASCADE
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_generations (
			system_account_id text NOT NULL, id text NOT NULL, set_id text NOT NULL, shot_id text NOT NULL,
			attempt_no integer NOT NULL, request_id text NOT NULL, request_hash text NOT NULL,
			request_snapshot_json jsonb NOT NULL, status text NOT NULL,
			media_job_id text NOT NULL DEFAULT '', error_message text NOT NULL DEFAULT '',
			last_known_status text NOT NULL DEFAULT '', tracking_state text NOT NULL DEFAULT 'available',
			tracking_error text NOT NULL DEFAULT '',
			created_at bigint NOT NULL, updated_at bigint NOT NULL, completed_at bigint NOT NULL DEFAULT 0,
			PRIMARY KEY(system_account_id,id), UNIQUE(system_account_id,shot_id,attempt_no),
			FOREIGN KEY(system_account_id,shot_id) REFERENCES playground_video_shots(system_account_id,id) ON DELETE CASCADE,
			FOREIGN KEY(system_account_id,set_id) REFERENCES playground_video_sets(system_account_id,id) ON DELETE CASCADE
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_request_dedup (
			system_account_id text NOT NULL, request_id text NOT NULL, request_hash text NOT NULL,
			target_set_id text NOT NULL, target_shot_id text NOT NULL, generation_id text NOT NULL,
			deleted boolean NOT NULL DEFAULT false, created_at bigint NOT NULL,
			PRIMARY KEY(system_account_id,request_id)
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE INDEX IF NOT EXISTS idx_playground_video_sets_updated ON playground_video_sets(system_account_id,updated_at DESC,id DESC)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_tail_frames (
			system_account_id text NOT NULL, generation_id text NOT NULL,
			mime_type text NOT NULL, data bytea NOT NULL, expires_at bigint NOT NULL,
			PRIMARY KEY(system_account_id,generation_id),
			FOREIGN KEY(system_account_id,generation_id) REFERENCES playground_video_generations(system_account_id,id) ON DELETE CASCADE
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-generation-settings",
		SQL: `ALTER TABLE playground_video_sets ADD COLUMN IF NOT EXISTS generation_settings jsonb`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-storyboard",
		SQL: `ALTER TABLE playground_video_sets ADD COLUMN IF NOT EXISTS api_key_id text NOT NULL DEFAULT ''`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-storyboard",
		SQL: `ALTER TABLE playground_video_assets
			ADD COLUMN IF NOT EXISTS description text NOT NULL DEFAULT '',
			ADD COLUMN IF NOT EXISTS archived boolean NOT NULL DEFAULT false`,
	},
	{
		// 2026-11-28 参考视频统一为集内素材：video 类别只保存公网 URL，
		// 不下载字节。建表内联 CHECK 只含 image/audio，存量库不会因
		// CREATE TABLE IF NOT EXISTS 更新，需按约束定义定位并重建。
		SchemaName: "juhe_business",
		Source:     "playground-video-workbench-video-assets",
		SQL: `ALTER TABLE playground_video_assets
			ADD COLUMN IF NOT EXISTS external_url text NOT NULL DEFAULT ''`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "playground-video-workbench-video-assets",
		SQL: `DO $$
DECLARE
  legacy_constraint text;
BEGIN
  IF to_regclass('juhe_business.playground_video_assets') IS NOT NULL THEN
    SELECT c.conname INTO legacy_constraint
    FROM pg_constraint AS c
    JOIN pg_class AS relation ON relation.oid = c.conrelid
    JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = 'juhe_business'
      AND relation.relname = 'playground_video_assets'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%category%'
      AND pg_get_constraintdef(c.oid) NOT LIKE '%video%'
      AND EXISTS (
        SELECT 1 FROM pg_attribute AS a
        WHERE a.attrelid = c.conrelid
          AND a.attname = 'category'
          AND a.attnum = ANY(c.conkey)
      );
    IF legacy_constraint IS NOT NULL THEN
      EXECUTE format('ALTER TABLE juhe_business.playground_video_assets DROP CONSTRAINT %I', legacy_constraint);
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint AS c
      JOIN pg_class AS relation ON relation.oid = c.conrelid
      JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
      WHERE namespace.nspname = 'juhe_business'
        AND relation.relname = 'playground_video_assets'
        AND c.conname = 'playground_video_assets_category_check'
    ) THEN
      EXECUTE 'ALTER TABLE juhe_business.playground_video_assets ADD CONSTRAINT playground_video_assets_category_check CHECK (category IN (''image'', ''audio'', ''video''))';
    END IF;
  END IF;
END
$$`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-storyboard",
		SQL: `ALTER TABLE playground_video_shots
			ADD COLUMN IF NOT EXISTS title text NOT NULL DEFAULT '',
			ADD COLUMN IF NOT EXISTS script_excerpt text NOT NULL DEFAULT '',
			ADD COLUMN IF NOT EXISTS preferred_generation_id text NOT NULL DEFAULT ''`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-storyboard",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_storyboards (
			system_account_id text NOT NULL, set_id text NOT NULL, request_id text NOT NULL,
			request_hash text NOT NULL, status text NOT NULL, result_json jsonb NOT NULL DEFAULT '{}',
			error_message text NOT NULL DEFAULT '', created_at bigint NOT NULL, updated_at bigint NOT NULL,
			PRIMARY KEY(system_account_id,set_id,request_id),
			FOREIGN KEY(system_account_id,set_id) REFERENCES playground_video_sets(system_account_id,id) ON DELETE CASCADE
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-artifacts",
		SQL: `ALTER TABLE playground_video_generations
			ADD COLUMN IF NOT EXISTS input_tail_mime text NOT NULL DEFAULT '',
			ADD COLUMN IF NOT EXISTS input_tail_data bytea NOT NULL DEFAULT ''::bytea CHECK (octet_length(input_tail_data) <= 5242880)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-artifacts",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_artifacts (
			system_account_id text NOT NULL, generation_id text NOT NULL, set_id text NOT NULL, shot_id text NOT NULL,
			mime_type text NOT NULL, byte_size bigint NOT NULL CHECK (byte_size >= 0),
			checksum text NOT NULL, chunk_count integer NOT NULL CHECK (chunk_count >= 0), created_at bigint NOT NULL,
			input_tail_mime text NOT NULL DEFAULT '',
			input_tail_data bytea NOT NULL DEFAULT ''::bytea CHECK (octet_length(input_tail_data) <= 5242880),
			PRIMARY KEY(system_account_id,generation_id),
			FOREIGN KEY(system_account_id,generation_id) REFERENCES playground_video_generations(system_account_id,id) ON DELETE CASCADE
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-artifacts",
		SQL: `CREATE INDEX IF NOT EXISTS idx_playground_video_artifacts_set
			ON playground_video_artifacts(system_account_id,set_id)`,
	},
	{
		SchemaName: "juhe_business", Source: "playground-video-workbench-artifacts",
		SQL: `CREATE TABLE IF NOT EXISTS playground_video_artifact_chunks (
			system_account_id text NOT NULL, generation_id text NOT NULL, chunk_index integer NOT NULL CHECK (chunk_index >= 0),
			data bytea NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 1048576),
			PRIMARY KEY(system_account_id,generation_id,chunk_index),
			FOREIGN KEY(system_account_id,generation_id) REFERENCES playground_video_artifacts(system_account_id,generation_id) ON DELETE CASCADE
		)`,
	},
	// 运行时交接表入册（T248）：以下两表原只由 gateway/jobs 启动时
	// `CREATE TABLE IF NOT EXISTS` 懒建，fresh DDL 缺席导致
	// PostgresActualShapeDigest 在运行时库与 fresh 间永久漂移。建表语句与
	// gateway chainProbeRequestOutboxSchema / jobs healthProbeOutboxSchema、
	// jobs circuitstore.EnsureCursorSchema 保持一致；运行时懒建保留为
	// 防御性 no-op。revision 37 在同一停写事务内为存量库补齐。
	{
		SchemaName: "juhe_business", Source: "account-runtime-outbox-cursors",
		SQL: `CREATE TABLE IF NOT EXISTS account_circuit_reconcile_cursors (
			cursor_name text PRIMARY KEY,
			updated_at_ms bigint NOT NULL,
			circuit_scope_key text NOT NULL,
			saved_at_ms bigint NOT NULL
		)`,
	},
	{
		SchemaName: "juhe_business", Source: "account-runtime-outbox-probe",
		SQL: `CREATE TABLE IF NOT EXISTS account_health_probe_request_outbox (
			request_id text PRIMARY KEY,
			account_id text NOT NULL,
			reason text NOT NULL,
			trace_id text NOT NULL DEFAULT '',
			source_fence text NOT NULL DEFAULT '',
			deadline_at text NOT NULL,
			status text NOT NULL CHECK (status IN ('pending', 'consumed')),
			consumed_at text,
			available_at text NOT NULL,
			created_at text NOT NULL,
			updated_at text NOT NULL,
			CHECK ((status = 'consumed' AND consumed_at IS NOT NULL) OR (status = 'pending' AND consumed_at IS NULL))
		)`,
	},
}
