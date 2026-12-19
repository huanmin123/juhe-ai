// 生成基线来自 maintenance pg_schema_business_tables.go (2026-10-25)；代理池列/
// 三表/序列于 2026-11-07 手工同步（revision 18）；支持项/映射/账户健康检查
// 列于 2026-11-26 手工同步（revision 37 / v27：支持项自持 upstream_model +
// match_mode，映射 target_supported_model_id 复合外键，accounts 健康检查改
// health_check_supported_model_id，旧 model_id/target_model_id/
// health_check_model 列拆除）。重新生成夹具时必须保留代理池与 v27 同步。
package modelcheckowner

// businessSourceContractDDL 返回 11 张业务表 + 代理池三表/序列的夹具 DDL：列名
// 与列型逐列对齐生产 PG DDL（约束裁剪；仅保留「NOT NULL 且无 DEFAULT」的
// 强制列，其余放宽为可空以兼容既有种子），顺序与历史索引一致。代理池列
// 随代理池设计（revision 18）补入，供 LoadBindings/LoadProfiles/ResolveBatch
// 的池分支在真实 PG 夹具上执行。
func businessSourceContractDDL() []string {
	return []string{
		// revision 38（设计 §9.11）：accounts 旧 protocol_code/protocol_version 列
		// 退役（协议身份由 account_connections.surface 派生）、旧 type 列更名
		// account_type；列序随 maintenance pg_schema_business_tables.go 现行形状。
		`CREATE TABLE accounts (id TEXT,config_revision INTEGER,dispatch_revision BIGINT,circuit_projection_revision BIGINT,system_account_id TEXT,connection_driver_code TEXT,oauth_type TEXT,name TEXT,account_type TEXT,status TEXT,credentials_encrypted TEXT,credential_fingerprint TEXT,credential_mask TEXT,oauth_access_token_expires_at TEXT,oauth_refresh_token_present INTEGER,proxy_pool_id TEXT,concurrency_limit INTEGER,priority INTEGER,super_priority_enabled INTEGER,fallback_enabled INTEGER,schedulable INTEGER,availability_schedule_json TEXT,availability_schedule_next_check_at TEXT,availability_schedule_gate INTEGER,notes TEXT,account_expires_at TEXT,last_used_at TEXT,cooldown_until TEXT,last_error_code TEXT,last_error_message TEXT,last_error_trace_id TEXT,cooldown_retest_failure_count INTEGER,cooldown_retest_observation_started_at TEXT,cooldown_retest_generation TEXT,cooldown_retest_last_at TEXT,cooldown_retest_last_status_code INTEGER,background_probe_enabled INTEGER,temporary_unavailable_continuous_probe_enabled INTEGER,expedited_recovery_enabled INTEGER,capability_domain TEXT,health_check_connection_id TEXT,health_check_supported_model_id TEXT,health_check_endpoint_mode TEXT,last_health_check_at TEXT,next_health_check_at TEXT,last_health_success_at TEXT,health_check_failure_count INTEGER,health_check_failure_started_at TEXT,last_health_check_status_code INTEGER,last_health_check_error_code TEXT,last_health_check_error_message TEXT,last_health_check_trace_id TEXT,stream_failure_count INTEGER,stream_failure_window_started_at TEXT,balance_query_enabled INTEGER,balance_query_config_json TEXT,balance_query_next_refresh_at TEXT,authorization_instance_source_account_id TEXT,authorization_instance_authorization_id TEXT,authorization_instance_owner_system_account_id TEXT,deleted_at TEXT,deleted_by TEXT,created_at TEXT,updated_at TEXT)`,
		`CREATE TABLE vendors (id TEXT,code TEXT,name TEXT,description TEXT,enabled INTEGER,default_supported_models_json TEXT,created_at TEXT,updated_at TEXT)`,
		`CREATE TABLE models (id TEXT,vendor_code TEXT,public_model TEXT,upstream_model TEXT,scope TEXT,status TEXT,catalog_visible BOOLEAN,catalog_order INTEGER,release_date TEXT,shutdown_date TEXT,supported_endpoint_modes_json TEXT,supported_service_tiers_json TEXT,supported_reasoning_efforts_json TEXT,default_reasoning_effort TEXT,codex_supported_reasoning_levels_json TEXT,codex_default_reasoning_level TEXT,codex_multi_agent_version TEXT,context_window_tokens INTEGER,max_input_tokens INTEGER,max_output_tokens INTEGER,max_tokens INTEGER,supports_prompt_caching BOOLEAN,source TEXT,pricing_notes TEXT,capability_notes TEXT,notes TEXT,created_by TEXT,updated_by TEXT,created_at TEXT,updated_at TEXT,input_usd_per_1m DOUBLE PRECISION,output_usd_per_1m DOUBLE PRECISION,cached_input_usd_per_1m DOUBLE PRECISION,cache_write_usd_per_1m DOUBLE PRECISION,cache_write_1h_usd_per_1m DOUBLE PRECISION,cache_storage_usd_per_1m_per_hour DOUBLE PRECISION,service_tier_prices_json TEXT,long_context_input_token_threshold INTEGER,long_context_input_token_threshold_inclusive BOOLEAN,long_context_input_cost_multiplier DOUBLE PRECISION,long_context_output_cost_multiplier DOUBLE PRECISION,image_input_usd_per_1m DOUBLE PRECISION,image_output_usd_per_1m DOUBLE PRECISION,audio_input_usd_per_1m DOUBLE PRECISION,audio_output_usd_per_1m DOUBLE PRECISION,output_usd_per_image DOUBLE PRECISION,currency TEXT)`,
		`CREATE TABLE account_connections (id TEXT,account_id TEXT,connection_preset_code TEXT,protocol_surface_code TEXT,base_url TEXT,enabled INTEGER,created_at TEXT,updated_at TEXT)`,
		`CREATE TABLE account_entry_mappings (id TEXT,account_id TEXT,source_model TEXT,source_match_mode TEXT,source_endpoint_family TEXT,target_connection_id TEXT,target_supported_model_id TEXT,target_endpoint_family TEXT,enabled INTEGER,created_at TEXT,updated_at TEXT)`,
		`CREATE TABLE proxy_profiles (id TEXT,system_account_id TEXT,name TEXT,description TEXT,type TEXT,host TEXT,port INTEGER,username TEXT,password_encrypted TEXT,enabled BOOLEAN,test_status TEXT,latency_ms INTEGER,outbound_ip TEXT,outbound_region TEXT,last_test_message TEXT,last_tested_at TIMESTAMPTZ,created_at TIMESTAMPTZ,updated_at TIMESTAMPTZ)`,
		`CREATE TABLE group_accounts (system_account_id TEXT,group_id TEXT,account_id TEXT,account_authorization_id TEXT,local_priority INTEGER,local_super_priority_enabled INTEGER,local_fallback_enabled INTEGER,enabled INTEGER,created_at TEXT,updated_at TEXT)`,
		`CREATE TABLE groups (id TEXT,system_account_id TEXT,name TEXT,description TEXT,enabled INTEGER,is_default INTEGER,group_type TEXT,group_kind TEXT,scheduling_policy_json TEXT,created_at TEXT,updated_at TEXT)`,
		`CREATE TABLE resource_authorizations (id TEXT,resource_type TEXT,resource_id TEXT,resource_owner_system_account_id TEXT,grantee_system_account_id TEXT,scope TEXT,status TEXT,effective_source_type TEXT,effective_source_team_id TEXT,activated_at TEXT,last_source_changed_at TEXT,remark TEXT,expires_at TEXT,limits_json TEXT,created_by TEXT,created_at TEXT,revoked_by TEXT,revoked_at TEXT,revoked_reason TEXT,updated_at TEXT)`,
		`CREATE TABLE model_quality_policies (system_account_id TEXT,revision INTEGER,manual_enforcement_enabled INTEGER,penalty_threshold INTEGER,penalty_action TEXT,recovery_interval_minutes INTEGER,created_at TEXT,updated_at TEXT,custom_question_ids TEXT)`,
		`CREATE TABLE account_supported_models (account_id TEXT,id TEXT,upstream_model TEXT,match_mode TEXT,catalog_model_id TEXT,created_at TEXT,updated_at TEXT)`,
		// 代理池三表/序列追加在末尾，保持既有测试按索引引用前 11 条 DDL 的契约。
		`CREATE TABLE proxy_pools (id TEXT,system_account_id TEXT,name TEXT,description TEXT,strategy TEXT,enabled BOOLEAN,created_at TIMESTAMPTZ,updated_at TIMESTAMPTZ)`,
		`CREATE TABLE proxy_pool_members (pool_id TEXT,proxy_profile_id TEXT,priority INTEGER,weight INTEGER,enabled BOOLEAN,created_at TIMESTAMPTZ,updated_at TIMESTAMPTZ)`,
		`CREATE SEQUENCE IF NOT EXISTS account_proxy_lease_generation_seq`,
		`CREATE TABLE account_proxy_leases (account_id TEXT,pool_id TEXT,proxy_profile_id TEXT,generation BIGINT NOT NULL DEFAULT nextval('account_proxy_lease_generation_seq'),assignment_reason TEXT,assigned_at TIMESTAMPTZ,updated_at TIMESTAMPTZ)`,
	}
}
