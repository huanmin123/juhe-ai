// PostgreSQL juhe_business 索引语句清单（pg_schema.go
// postgresSchemaStatements 索引阶段的 business 组切片，执行顺序即本清单顺序）。
// 本文件源自 Node 存储层 dump，但已随 Go 侧批次就地维护：既有批次会原位改写
// 或追加语句（每条语句的来源与裁决写在其条目注释内，如供应商与上游协议面
// 重构批的 idx_models_identity_unique 等），不再与 Node dump 逐字节一致；
// 修改时保持执行顺序与 golden 计数（pg_schema_test.go）同步，完整出处与
// 执行模型见 pg_schema.go 头注。

package schema

// postgresSchemaBusinessIndexes holds the juhe_business CREATE INDEX
// statements of the index phase in execution order.
var postgresSchemaBusinessIndexes = []PGStatement{
	// T117d（2026-11-08 用户裁决「根治」）：accounts / api_keys / groups 三表的
	// owner+name 唯一从精确大小写改为 lower(name)（与大小写不敏感搜索一致，
	// 消除「同名不同大小写并存」歧义）；生产已 CONCURRENTLY 切换并清退旧精确
	// 唯一索引（vsllm 组重名已改名为 vsllm-legacy-0809）。写面冲突翻译按索引名
	// 子串 Contains 匹配，_lower 名包含旧名子串故全部既有翻译点自动兼容。
	{
		// models 身份唯一索引：个人目录退役后收敛为
		// (COALESCE(vendor_code,''), scope, upstream_model) 三元组；vendor 空值
		// 归一空串，binary/case-sensitive 比较由列的默认 collation 承载
		// （模型名比较契约 §3）。旧库同名的四元组索引由迁移步骤 37 先 DROP 再
		// 以本定义重建。
		SchemaName: "juhe_business",
		Source:     "models-identity-unique-index",
		SQL: `CREATE UNIQUE INDEX IF NOT EXISTS idx_models_identity_unique
      ON models ((COALESCE(vendor_code, '')), scope, upstream_model)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_lock_states_deadline ON account_lock_states(lock_state, deadline_at)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_health_jobs_input_outbox_pending
      ON account_health_jobs_input_outbox(status, available_at, created_at, event_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_health_jobs_input_outbox_account
      ON account_health_jobs_input_outbox(account_id, input_version DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_sessions_expires_at ON system_sessions(expires_at)`,
	},
	{
		// 会话管理/账户删除路径（T117b，2026-11-08 裁决）：按归属人删会话与
		// 管理会话列表按 system_account_id 命中，附 last_seen_at 倒序展示。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_sessions_account_last_seen ON system_sessions(system_account_id, last_seen_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_system_accounts_username_unique_lower ON system_accounts(lower(username))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_system_accounts_display_name_unique_lower ON system_accounts(lower(display_name))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_response_inspection_policies_enabled_priority ON response_inspection_policies(enabled, priority, updated_at DESC, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_external_integration_sources_updated ON external_integration_sources(updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_external_integration_sources_status_updated ON external_integration_sources(status, updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_external_integration_sources_name_lookup ON external_integration_sources(lower(name), id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_external_integration_source_tokens_source ON external_integration_source_tokens(source_ref_id, status, expires_at)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_accounts_updated_lookup ON system_accounts(updated_at, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_accounts_username_lookup ON system_accounts(lower(username), id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_accounts_display_name_lookup ON system_accounts(lower(display_name), id)`,
	},
	// T117c（2026-11-08 生产回收批）：idx_accounts_credential_fingerprint /
	// owner_name_lookup / type_c_trgm_lookup / system_account_last_used /
	// owner_list_order 五枚 0 扫描无查询引用索引已从本清单与生产同时删除
	//（审计报告-2026-11-04 §6；扫描计数与 EXPLAIN 证据见待办 T117 条目），
	// 新库不再创建。
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_owner_name_unique_lower ON accounts(system_account_id, lower(name)) WHERE deleted_at IS NULL`,
	},
	{
		// 到期待清敏账户按删除时间顺序批处理（revision 48）。
		SchemaName: "juhe_business",
		Source:     "account-redaction-pg-index",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_deleted_redaction_pending
      ON accounts(deleted_at ASC, updated_at ASC, id ASC)
      WHERE deleted_at IS NOT NULL AND deleted_data_cleared_at IS NULL`,
	},
	{
		// 子账户按父容器反查（成员列表/父行聚合，revision 47）。部分索引只覆盖
		// family_id 非空的子账户行，独立账户不占索引项。
		SchemaName: "juhe_business",
		Source:     "account-family-pg-index",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_family_id ON accounts(family_id) WHERE family_id IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_owner_all_name_lookup
      ON accounts(system_account_id, name, id)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_name_lookup ON accounts(name, id) WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_system_account_name_lookup ON accounts(system_account_id, name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_priority
      ON account_list_availability_projections(
        viewer_system_account_id,
        priority_sort_key ASC,
        created_at_sort_key ASC,
        account_id ASC
      )`,
	},
	{
		// 账户/授权删除的 FK 级联校验路径（T117b，2026-11-08 裁决）：PK 前导
		// 是 viewer_system_account_id，按 account_id 删账户时需单列前导索引，
		// 避免级联校验全表扫描。
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_account ON account_list_availability_projections(account_id)`,
	},
	{
		// 支持项按上游原名反查（映射目标/目录停用守卫）；旧库在步骤 37 交换
		// 前没有 upstream_model 列，用 DO 块条件建索引，避免加法相在旧表上
		// 直接引用不存在的列。旧 (model_id, account_id) 索引随旧表 DROP 消失。
		SchemaName: "juhe_business",
		Source:     "account-supported-models-upstream-index",
		SQL: `DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema = 'juhe_business'
      AND table_name = 'account_supported_models'
      AND column_name = 'upstream_model'
  ) THEN
    EXECUTE 'CREATE INDEX IF NOT EXISTS idx_account_supported_models_upstream_account
      ON juhe_business.account_supported_models(upstream_model, account_id)';
  END IF;
END
$$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_name
      ON account_list_availability_projections(
        viewer_system_account_id,
        name_sort_key ASC,
        created_at_sort_key ASC,
        account_id ASC
      )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_schedulable_priority
      ON account_list_availability_projections(
        viewer_system_account_id,
        schedulable_bucket,
        priority_sort_key ASC,
        created_at_sort_key ASC,
        account_id ASC
      )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_due
      ON account_list_availability_projections(next_transition_at ASC, viewer_system_account_id, account_id)
      WHERE next_transition_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_tags_lookup
      ON account_list_availability_projection_tags(viewer_system_account_id, tag_id, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_index_priority
      ON account_list_availability_projection_index(
        viewer_system_account_id,
        priority_sort_key ASC,
        created_at_sort_key ASC,
        account_id ASC
      )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_index_name
      ON account_list_availability_projection_index(
        viewer_system_account_id,
        name_sort_key ASC,
        created_at_sort_key ASC,
        account_id ASC
      )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_index_schedulable_priority
      ON account_list_availability_projection_index(
        viewer_system_account_id,
        schedulable_bucket,
        priority_sort_key ASC,
        created_at_sort_key ASC,
        account_id ASC
      )`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_viewer_health_refresh
      ON account_list_availability_projection_viewer_health(is_current, updated_at ASC, viewer_system_account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_dirty_claim
      ON account_list_availability_dirty(available_at_ms ASC, created_at_ms ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_dirty_viewer
      ON account_list_availability_dirty(viewer_system_account_id, available_at_ms ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_viewer_projected
      ON account_list_availability_projections(viewer_system_account_id, projected_at ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_viewer_transition
      ON account_list_availability_projections(viewer_system_account_id, next_transition_at ASC, account_id ASC)
      WHERE next_transition_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_list_availability_runtime_overlay_due
      ON account_list_availability_runtime_overlays(next_reconcile_at ASC, account_id ASC)
      WHERE next_reconcile_at IS NOT NULL`,
	},
	{
		// revision 38 起账户类型列固定为 account_type（旧 type 列由 revision 38
		// 步骤 RENAME 收敛）。列守卫 DO 块让加法相在 rev37 旧形状库（列仍叫
		// type）上跳过建索引；旧库同名索引在 RENAME 后由 PG 自动改写列引用，
		// revision 38 步骤内按本 Source 单源补建兜底（upstream-base-url 同法）。
		// revision 39 起账户类型维度退役：本索引目标形状不存在，仅作为
		// revision 38 bootstrap 形状保留（rev38 步骤按 Source 依赖），由
		// revision 39 步骤 DROP 且不重建（account_type 缺席后本块自然跳过）。
		SchemaName: "juhe_business",
		Source:     "accounts-account-type-lookup-index",
		SQL: `DO $do$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns
             WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
               AND column_name = 'account_type') THEN
    CREATE INDEX IF NOT EXISTS idx_accounts_type_lookup ON accounts(account_type, id);
  END IF;
END
$do$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-system-account-type-lookup-index",
		SQL: `DO $do$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns
             WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
               AND column_name = 'account_type') THEN
    CREATE INDEX IF NOT EXISTS idx_accounts_system_account_type_lookup ON accounts(system_account_id, account_type, id);
  END IF;
END
$do$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_system_account ON accounts(system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_proxy_profile ON accounts(proxy_profile_id, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_proxy_pool ON accounts(proxy_pool_id, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_health_monitor_order
      ON accounts((last_used_at IS NULL) ASC, last_used_at DESC, name ASC, id ASC)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_owner_health_monitor_order
      ON accounts(system_account_id, (last_used_at IS NULL) ASC, last_used_at DESC, name ASC, id ASC)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_system_account_concurrency ON accounts(system_account_id, concurrency_limit)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_expiry_sweep
      ON accounts(account_expires_at ASC, updated_at ASC, id ASC)
      WHERE account_expires_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_owner_expiry_sweep
      ON accounts(system_account_id, account_expires_at ASC, updated_at ASC, id ASC)
      WHERE account_expires_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_availability_schedule_next_check
      ON accounts(availability_schedule_next_check_at ASC, id ASC)
      WHERE availability_schedule_json IS NOT NULL AND deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_super_priority ON accounts(super_priority_enabled, status, priority)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_dispatch_priority ON accounts(fallback_enabled, super_priority_enabled, status, priority)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_health_check_due
      ON accounts(status, next_health_check_at, updated_at, id)
      WHERE deleted_at IS NULL`,
	},
	{
		// revision 39 起账户类型维度退役：四条健康检查/冷却重测/余额探测部分
		// 索引不再带 account_type 谓词（全账户恒为 API Key）。列守卫改用
		// health_check_supported_model_id（revision 37 起才存在），使 rev26..36
		// 旧形状库加法相跳过、rev37+ 库按目标形状创建；revision 39 步骤先
		// DROP INDEX 再以本 Source 单源重建，保证存量库同形。
		SchemaName: "juhe_business",
		Source:     "accounts-health-check-candidate-order-index",
		SQL: `DO $do$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns
             WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
               AND column_name = 'health_check_supported_model_id') THEN
    CREATE INDEX IF NOT EXISTS idx_accounts_health_check_candidate_order
      ON accounts(
        (CASE WHEN status = 'pending_test' THEN 0 ELSE 1 END) ASC,
        (CASE WHEN status = 'pending_test' THEN updated_at END) DESC,
        (next_health_check_at IS NOT NULL) ASC,
        next_health_check_at ASC,
        last_health_check_at ASC,
        created_at ASC,
        id ASC
      )
      WHERE deleted_at IS NULL
        AND status IN ('active', 'pending_test')
        AND (status = 'pending_test' OR schedulable = 1);
  END IF;
END
$do$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_model_quality_schedules_due
      ON model_quality_schedules(enabled, next_run_at, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_model_quality_schedules_scope
      ON model_quality_schedules(system_account_id, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_quality_enforcements_recovery
      ON account_quality_enforcements(state, action, recovery_due_at, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_quality_enforcements_scope
      ON account_quality_enforcements(system_account_id, updated_at DESC, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-cooldown-retest-candidate-order-index",
		SQL: `DO $do$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns
             WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
               AND column_name = 'health_check_supported_model_id') THEN
    CREATE INDEX IF NOT EXISTS idx_accounts_cooldown_retest_candidate_order
      ON accounts(cooldown_until ASC, priority ASC, created_at ASC, id ASC, health_check_endpoint_mode)
      WHERE deleted_at IS NULL
        AND cooldown_until IS NOT NULL
        AND schedulable = 1
        AND status IN ('temporary_unavailable', 'rate_limited');
  END IF;
END
$do$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-cooldown-retest-legacy-repair-order-index",
		SQL: `DO $do$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns
             WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
               AND column_name = 'health_check_supported_model_id') THEN
    CREATE INDEX IF NOT EXISTS idx_accounts_cooldown_retest_legacy_repair_order
      ON accounts(cooldown_until ASC, priority ASC, created_at ASC, id ASC)
      WHERE deleted_at IS NULL
        AND cooldown_until IS NOT NULL
        AND status IN ('temporary_unavailable', 'rate_limited');
  END IF;
END
$do$`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_deleted_cleanup
      ON accounts(deleted_at ASC, updated_at ASC, id ASC)
      WHERE deleted_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_health_projection_receipts_account
      ON account_health_projection_receipts(account_id, applied_at DESC, outcome_id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_health_projection_cursors_updated
      ON account_health_projection_cursors(updated_at ASC, consumer_key ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_health_jobs_input_versions_reserved
      ON account_health_jobs_input_versions(reserved_at ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_balance_query_due
      ON accounts(balance_query_next_refresh_at ASC, id ASC)
      WHERE balance_query_enabled = 1
        AND deleted_at IS NULL
        AND authorization_instance_authorization_id IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-balance-auto-detect-due-index",
		SQL: `DO $do$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns
             WHERE table_schema = 'juhe_business' AND table_name = 'accounts'
               AND column_name = 'health_check_supported_model_id') THEN
    CREATE INDEX IF NOT EXISTS idx_accounts_balance_auto_detect_due
      ON accounts(balance_query_next_refresh_at ASC, id ASC)
      WHERE status = 'active'
        AND schedulable = 1
        AND balance_query_enabled = 0
        AND balance_query_config_json = '{}'
        AND deleted_at IS NULL
        AND authorization_instance_authorization_id IS NULL;
  END IF;
END
$do$`,
	},
	// 账户内多 Key 运行态五枚索引（idx_account_api_key_runtime_unique / status /
	// probe / probe_claim / owner）2026-12-10 随 account_api_key_runtime_states
	// 表退役（AI账户多key退役与批量多账户创建设计 §7.3，revision 46）：fresh
	// DDL 不再创建，存量索引随破坏相 DROP TABLE 一并消失，无需独立 DROP INDEX。
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_account_tags_owner_name_unique ON account_tags(system_account_id, name)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_tags_owner_name_lookup ON account_tags(system_account_id, name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_tag_bindings_owner_tag ON account_tag_bindings(system_account_id, tag_id, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_tag_bindings_tag_owner ON account_tag_bindings(tag_id, system_account_id, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_tag_bindings_tag ON account_tag_bindings(tag_id, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_tasks_request_updated ON account_test_tasks(request_system_account_id, updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_tasks_status_queued ON account_test_tasks(status, queued_at ASC, id ASC)`,
	},
	{
		// 按账户清理手动测试残留的凭据草稿（revision 48）。
		SchemaName: "juhe_business",
		Source:     "account-redaction-test-task-pg-index",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_tasks_account_id ON account_test_tasks(account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_tasks_finished_cleanup ON account_test_tasks(finished_at ASC, id ASC) WHERE finished_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_sessions_request_updated ON account_test_sessions(request_system_account_id, updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_sessions_status_heartbeat ON account_test_sessions(status, last_heartbeat_at ASC, id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_session_tasks_task ON account_test_session_tasks(task_id, session_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_test_session_tasks_session ON account_test_session_tasks(session_id, task_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_groups_system_account ON groups(system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_groups_updated ON groups(updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_groups_system_account_updated ON groups(system_account_id, updated_at DESC, id DESC)`,
	},
	{
		// groups 目标唯一索引（设计 §8，本批切片）：owner 内 binary
		// (system_account_id, name) 唯一取代 (system_account_id, provider_code,
		// name)；(system_account_id) WHERE is_default = 1 部分唯一索引固定
		// 「每 owner 至多一个默认组」。四个 provider 维度 groups 索引随
		// provider_code 列退役一并删除。
		SchemaName: "juhe_business",
		Source:     "groups-target-unique-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_owner_name_unique_lower ON groups(system_account_id, lower(name))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "groups-target-unique-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_owner_default_unique ON groups(system_account_id) WHERE is_default = 1`,
	},
	{
		// 父容器名在 owner 内未删除族中唯一（AI账户父子账户与多Key容器设计
		// §4.1，revision 47）：lower(name) 与普通账户名同口径大小写不敏感；
		// 父创建/改名还必须与同 owner 的未删除账户名互斥，应用层事务校验。
		SchemaName: "juhe_business",
		Source:     "account-families-owner-name-unique-index",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_account_families_owner_name_unique_lower ON account_families(system_account_id, lower(name)) WHERE deleted_at IS NULL`,
	},
	{
		// super_group_members 成员侧引用索引：分组级停用/删除/改类型前的
		// 引用检查与迁移器复用键查询都按 member_group_id 命中（超级分组设计
		// §3.2）；super_group_id 侧由表内两枚 UNIQUE 约束的自动索引覆盖。
		SchemaName: "juhe_business",
		Source:     "super-group-members",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_super_group_members_member_group ON super_group_members(member_group_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_groups_name_lookup ON groups(name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_groups_system_account_name_lookup ON groups(system_account_id, name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_teams_status ON system_teams(status, updated_at)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_system_teams_name_unique ON system_teams(name)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_teams_name_lookup ON system_teams(name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_teams_list_order ON system_teams(status, updated_at DESC, name ASC, id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_team_members_team_joined ON system_team_members(team_id, joined_at ASC, id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_team_members_account ON system_team_members(system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_system_team_members_team_account_unique ON system_team_members(team_id, system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorizations_resource ON resource_authorizations(resource_type, resource_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorizations_owner ON resource_authorizations(resource_owner_system_account_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorizations_grantee ON resource_authorizations(grantee_system_account_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorizations_expires_at ON resource_authorizations(expires_at, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_resource_authorizations_user_unique ON resource_authorizations(resource_type, resource_id, grantee_system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_sources_authorization ON resource_authorization_sources(authorization_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_sources_team ON resource_authorization_sources(source_team_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_accounts_account_authorization ON group_accounts(account_authorization_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_accounts_owner_group_enabled ON group_accounts(system_account_id, group_id, enabled, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_accounts_group_enabled ON group_accounts(group_id, enabled, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_group_accounts_dispatch_candidate_window
      ON group_accounts(group_id, system_account_id, enabled, local_fallback_enabled ASC, local_super_priority_enabled DESC, local_priority ASC, created_at ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_accounts_account_scope_enabled ON group_accounts(account_id, system_account_id, enabled)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_accounts_scope_enabled_updated ON group_accounts(system_account_id, account_id, enabled, updated_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_group_authorization_settings_scope_group
      ON group_authorization_settings(system_account_id, group_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_account_stats_dirty_updated ON group_account_stats_dirty(updated_at)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_route_strategy ON api_keys(route_strategy_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_default_updated ON api_keys(is_default DESC, updated_at DESC, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_system_account_default_updated ON api_keys(system_account_id, is_default DESC, updated_at DESC, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_api_keys_quota_snapshot
      ON api_keys(status, updated_at DESC, id)
      WHERE quota_limits_json IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_api_keys_availability_schedule_next_check
      ON api_keys(availability_schedule_next_check_at ASC, id ASC)
      WHERE availability_schedule_json IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_api_keys_owner_name_unique_lower ON api_keys(system_account_id, lower(name))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_api_keys_route_default_unique ON api_keys(route_strategy_id) WHERE is_default = 1`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE UNIQUE INDEX IF NOT EXISTS idx_api_keys_chat_purpose_unique
      ON api_keys(system_account_id)
      WHERE purpose = 'chat'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_name_lookup ON api_keys(name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_system_account_name_lookup ON api_keys(system_account_id, name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_request_quota_hourly_scope_bindings_window
      ON request_quota_hourly_window_scope_bindings(window_hours, system_account_id, scope_type, scope_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_request_quota_hourly_scope_bindings_source
      ON request_quota_hourly_window_scope_bindings(source_type, source_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_route_strategies_owner_mode ON route_strategies(system_account_id, mode, status, updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_route_strategies_owner_name_unique ON route_strategies(system_account_id, name)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_route_strategies_name_lookup ON route_strategies(name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_route_strategies_system_account_name_lookup ON route_strategies(system_account_id, name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_route_strategy_groups_strategy_priority ON route_strategy_groups(route_strategy_id, status, priority ASC, created_at ASC, id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_route_strategy_groups_unique ON route_strategy_groups(route_strategy_id, group_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_route_strategy_groups_group_strategy ON route_strategy_groups(group_id, route_strategy_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_route_strategy_groups_owner_group ON route_strategy_groups(system_account_id, group_id, route_strategy_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_api_key_schedule_status_events_api_key
      ON api_key_schedule_status_events(api_key_id, executed_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_openai_compatible_files_owner_created
      ON openai_compatible_files(system_account_id, api_key_id, created_at DESC, id DESC)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_openai_compatible_files_purpose_created
      ON openai_compatible_files(system_account_id, api_key_id, purpose, created_at DESC, id DESC)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_openai_compatible_files_container_created
      ON openai_compatible_files(system_account_id, api_key_id, container_id, created_at DESC, id DESC)
      WHERE deleted_at IS NULL AND container_id IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_openai_compatible_vector_stores_owner_created
      ON openai_compatible_vector_stores(system_account_id, api_key_id, created_at DESC, id DESC)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_openai_compatible_vector_store_files_owner_created
      ON openai_compatible_vector_store_files(system_account_id, api_key_id, vector_store_id, created_at DESC, file_id DESC)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_openai_compatible_vector_store_chunks_search
      ON openai_compatible_vector_store_chunks(system_account_id, api_key_id, vector_store_id, file_id, chunk_index)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_schedule_status_events_account
      ON account_schedule_status_events(account_id, executed_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_owner ON resource_authorization_grants(resource_owner_system_account_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_resource ON resource_authorization_grants(resource_type, resource_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_grantee_user ON resource_authorization_grants(grantee_system_account_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_grantee_team ON resource_authorization_grants(grantee_team_id, status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_created ON resource_authorization_grants(created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_owner_created ON resource_authorization_grants(resource_owner_system_account_id, status, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_resource_created ON resource_authorization_grants(resource_type, resource_id, status, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_grantee_user_created ON resource_authorization_grants(grantee_system_account_id, status, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_grantee_team_created ON resource_authorization_grants(grantee_team_id, status, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_resource_authorization_grants_expiry_sweep
      ON resource_authorization_grants(expires_at ASC, updated_at ASC, id ASC)
      WHERE status IN ('active', 'paused') AND expires_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_resource_authorization_grants_active_user_unique ON resource_authorization_grants(resource_type, resource_id, grantee_system_account_id) WHERE status = 'active' AND grantee_type = 'system_account'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_resource_authorization_grants_active_team_unique ON resource_authorization_grants(resource_type, resource_id, grantee_team_id) WHERE status = 'active' AND grantee_type = 'team'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_resource_authorization_sources_active_manual_unique ON resource_authorization_sources(authorization_id, source_type) WHERE status = 'active' AND source_type = 'manual'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_resource_authorization_sources_active_team_unique ON resource_authorization_sources(authorization_id, source_type, source_team_id) WHERE status = 'active' AND source_type = 'team'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_profiles_system_account ON proxy_profiles(system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_profiles_updated ON proxy_profiles(updated_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_profiles_enabled_name_lookup ON proxy_profiles(enabled, name, updated_at DESC, id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_proxy_profiles_latency_refresh_due
      ON proxy_profiles(enabled, (last_tested_at IS NOT NULL), last_tested_at ASC, updated_at DESC, id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_profiles_pool_health_due ON proxy_profiles(pool_health_checked_at NULLS FIRST, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_proxy_pools_name_unique ON proxy_pools(name)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_pools_updated ON proxy_pools(updated_at DESC, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_pool_members_profile ON proxy_pool_members(proxy_profile_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_proxy_leases_pool_member ON account_proxy_leases(pool_id, proxy_profile_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_proxy_profiles_name_unique ON proxy_profiles(name)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_proxy_profiles_name_lookup ON proxy_profiles(name, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_announcements_public ON announcements(status, published_at DESC, created_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_announcements_admin ON announcements(updated_at DESC, created_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_announcements_admin_page ON announcements(updated_at DESC, created_at DESC, id DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_announcement_reads_account ON announcement_reads(system_account_id, read_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_response_inspection_policies_enabled_priority ON response_inspection_policies(enabled, priority, updated_at DESC, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_response_inspection_policies_protocol_priority ON response_inspection_policies(protocol_code, priority, updated_at DESC, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_response_inspection_policies_scope_priority ON response_inspection_policies(protocol_code, scope_type, provider_code, priority, updated_at DESC, id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_external_integration_sources_status ON external_integration_sources(status, name)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_external_integration_sources_name_unique_lower ON external_integration_sources(lower(name))`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_authorization_instance_authorization ON accounts(authorization_instance_authorization_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_authorization_instance_active_unique
      ON accounts(authorization_instance_authorization_id)
      WHERE authorization_instance_authorization_id IS NOT NULL AND deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_authorization_instance_source ON accounts(authorization_instance_source_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_authorization_instance_source_owner_lookup
      ON accounts(authorization_instance_source_account_id, system_account_id, id)
      WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_accounts_deleted_cleanup
      ON accounts(deleted_at ASC, updated_at ASC, id ASC)
      WHERE deleted_at IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_circuit_incidents_account ON account_circuit_incidents(account_id, updated_at_ms, circuit_scope_key)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_circuit_incidents_runtime_state ON account_circuit_incidents(account_runtime_key, state, updated_at_ms, circuit_scope_key)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_circuit_incidents_projection_gap
      ON account_circuit_incidents(updated_at_ms, circuit_scope_key)
      WHERE projected_ledger_revision < ledger_revision`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_circuit_incidents_closed_cleanup
      ON account_circuit_incidents(retained_until_ms, updated_at_ms, circuit_scope_key)
      WHERE state = 'CLOSED'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_circuit_outbox_account ON account_circuit_outbox(account_id, dispatch_revision, created_at_ms, event_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_circuit_outbox_scope ON account_circuit_outbox(circuit_scope_key, ledger_revision, created_at_ms, event_id)
      WHERE circuit_scope_key IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_circuit_outbox_claim
      ON account_circuit_outbox(status, available_at_ms, claim_until_ms, created_at_ms, event_id)
      WHERE status IN ('pending', 'processing')`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_circuit_outbox_ack_cleanup
      ON account_circuit_outbox(acknowledged_at_ms, event_id)
      WHERE status = 'dispatched'`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_group_accounts_dispatch_priority ON group_accounts(group_id, enabled, local_fallback_enabled, local_super_priority_enabled, local_priority, created_at, account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "business",
		SQL: `CREATE INDEX IF NOT EXISTS idx_group_accounts_dispatch_candidate_window
      ON group_accounts(group_id, system_account_id, enabled, local_fallback_enabled ASC, local_super_priority_enabled DESC, local_priority ASC, created_at ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-pg-trigram-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_name_c_trgm_lookup ON accounts USING gin ((name COLLATE "C") juhe_business.gin_trgm_ops) WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "groups-pg-trigram-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_groups_name_c_trgm_lookup ON groups USING gin ((name COLLATE "C") juhe_business.gin_trgm_ops)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-list-projection-pg-trigram-index",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_name_trgm ON account_list_availability_projections USING gin (name_sort_key juhe_business.gin_trgm_ops)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-list-projection-index-pg-trigram-index",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_index_name_trgm ON account_list_availability_projection_index USING gin (name_sort_key juhe_business.gin_trgm_ops)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-list-projection-pg-name-order-index",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_account_list_availability_projection_name_order ON account_list_availability_projections(viewer_system_account_id, ((payload_json::jsonb ->> 'name') COLLATE "C") ASC, created_at_sort_key ASC, account_id ASC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "account-circuit-key-model-capability-index",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_account_circuit_incidents_key_model_capability ON account_circuit_incidents(scope_kind, capability_hash) WHERE scope_kind = 'key_model' AND capability_hash IS NOT NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "api-keys-pg-prefix-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_name_c_lookup ON api_keys((name COLLATE "C"), id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "api-keys-pg-prefix-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_system_account_name_c_lookup ON api_keys(system_account_id, (name COLLATE "C"), id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-pg-prefix-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_name_c_lookup ON accounts((name COLLATE "C"), id) WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-pg-prefix-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_owner_name_c_lookup ON accounts(system_account_id, (name COLLATE "C"), id) WHERE deleted_at IS NULL AND authorization_instance_authorization_id IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "accounts-pg-prefix-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_accounts_owner_all_name_c_lookup ON accounts(system_account_id, (name COLLATE "C"), id) WHERE deleted_at IS NULL`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "system-teams-pg-prefix-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_system_teams_name_c_lookup ON system_teams((name COLLATE "C"), id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_model_check_question_bank_status ON model_check_question_bank(status)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_model_check_question_bank_created_by ON model_check_question_bank(created_by)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-check-question-bank-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_model_check_question_bank_title_norm ON model_check_question_bank(title_norm)`,
	},
	{
		// 提交门禁测试记录索引：按创建者查近期测试（门禁 24 小时窗口过滤
		// 前置收窄）与按题目内容哈希定位同内容历史测试。
		SchemaName: "juhe_business",
		Source:     "model-check-question-tests-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_model_check_question_tests_created_by ON model_check_question_tests(created_by, created_at)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "model-check-question-tests-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_model_check_question_tests_draft_hash ON model_check_question_tests(draft_hash)`,
	},
	{
		// media_jobs 查询索引（媒体设计 §8.2）：API Key 列表/鉴权过滤、
		// 账户亲和定位、状态扫描（清理 job TTL 置 expired）。
		SchemaName: "juhe_business",
		Source:     "media-jobs-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_media_jobs_api_key_created ON media_jobs(api_key_id, created_at DESC)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "media-jobs-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_media_jobs_account ON media_jobs(account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "media-jobs-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_media_jobs_status ON media_jobs(status)`,
	},
	{
		// 用户任务中心主读路径（2026-11-06 复审 N1）：owner_system_account_id
		// 归属过滤 + created_at 倒序分页。2026-10-24 归属列改列后该路径成为
		// 用户面主查询，旧索引只有 api_key_id，用户面会退化为全表扫描。
		// T117b（2026-11-08 裁决）：补 id DESC 后缀使分页排序确定化，
		// 同 created_at 行不再依赖堆序。
		SchemaName: "juhe_business",
		Source:     "media-jobs-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_media_jobs_owner_created ON media_jobs(owner_system_account_id, created_at DESC, id DESC)`,
	},
	{
		// retention 扫描（2026-11-06 复审 N1/N4）：按 status + created_at
		// 定位超期终态/非终态行，避免清理任务逐行全表扫描。
		SchemaName: "juhe_business",
		Source:     "media-jobs-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_media_jobs_status_created ON media_jobs(status, created_at)`,
	},
	{
		// 调度偏好索引（调度偏好独立实体 PLAN-20261012T033000000Z）：自定义行
		// owner 内名称唯一（精确 + lower 归一，route_strategies
		// owner_name_unique 先例，均挂 WHERE built_in=0 条件——内置行 name
		// 权威且不参与查重）；UNIQUE(id) WHERE built_in=1 固定内置身份唯一；
		// owner 列支撑管理面按 owner 收窄列表；api_keys 绑定列查询索引。
		// 与已退役的 SQLite 形态同构（该 DDL 文件随 SQLite 存储退役删除，见 git 历史）。
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduling_preferences_owner_name_unique ON scheduling_preferences(system_account_id, name) WHERE built_in = 0`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduling_preferences_owner_name_unique_lower ON scheduling_preferences(system_account_id, lower(name)) WHERE built_in = 0`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduling_preferences_builtin_id_unique ON scheduling_preferences(id) WHERE built_in = 1`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_scheduling_preferences_owner ON scheduling_preferences(system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "scheduling-preferences-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_scheduling_preference ON api_keys(scheduling_preference_id)`,
	},
	{
		// 安全策略索引（API Key 安全策略与出站内容脱敏设计 §4.1，批A 存储）：
		// 与调度偏好索引组同构——自定义行 owner 内名称唯一（精确 + lower 归一，
		// 均挂 WHERE built_in=0 条件——内置行 name 权威且不参与查重）；UNIQUE(id)
		// WHERE built_in=1 固定内置身份唯一；owner 列支撑管理面按 owner 收窄列
		// 表；api_keys 绑定列查询索引。
		SchemaName: "juhe_business",
		Source:     "security-policies-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_security_policies_owner_name_unique ON security_policies(system_account_id, name) WHERE built_in = 0`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "security-policies-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_security_policies_owner_name_unique_lower ON security_policies(system_account_id, lower(name)) WHERE built_in = 0`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "security-policies-indexes",
		SQL:        `CREATE UNIQUE INDEX IF NOT EXISTS idx_security_policies_builtin_id_unique ON security_policies(id) WHERE built_in = 1`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "security-policies-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_security_policies_owner ON security_policies(system_account_id)`,
	},
	{
		SchemaName: "juhe_business",
		Source:     "security-policies-indexes",
		SQL:        `CREATE INDEX IF NOT EXISTS idx_api_keys_security_policy ON api_keys(security_policy_id)`,
	},
	{
		// 运行时交接表索引入册（T248）：与 gateway chainProbeRequestOutboxIndex /
		// jobs healthProbeOutboxIndex 同文；fresh 缺席会让存量运行时库与 fresh
		// 的形状摘要永久漂移。revision 37 为存量库幂等补齐。
		SchemaName: "juhe_business",
		Source:     "account-runtime-outbox-probe-index",
		SQL: `CREATE INDEX IF NOT EXISTS idx_account_health_probe_request_outbox_pending
      ON account_health_probe_request_outbox(status, available_at, created_at, request_id)`,
	},
	// 媒体工作室退场（2026-10-14 契约修订）：本清单从不为新建库创建任何
	// studio 索引（studio 表已从建表清单移除；idx_api_keys_studio_purpose_
	// unique 也不在创建清单）。存量库遗留的 idx_api_keys_studio_purpose_
	// unique 由显式维护命令 juhe-ai-maintenance --apply-studio-retirement
	// 删除，ensure 不再携带任何破坏性 studio 退场语句。
}
