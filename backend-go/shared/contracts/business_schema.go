// Business schema 形状契约（PG-only）。历史名 business_sqlite_schema.go 于
// 2026-10-25 随 SQLite 存储形态彻底退役（PLAN-20261024T051925945Z D8）收口：
// 文件与类型去 sqlite 化重命名，map 内容按 PG 实际形状复核（对照 maintenance
// pg_schema_business_tables.go：契约列为最小依赖集，CREATE TABLE + 幂等 ALTER
// 后全部存在；PG 侧多出的列为前向兼容面，不进契约），CheckBusinessPostgresSchema
// （gateway modelcheckowner）继续以本 map 为唯一事实源，校验语义不变。
// （原文件尾 SQLite* 别名编译桥已随 CheckBusinessSQLiteSchema 退役一并删除，
// B8。）
package contracts

// BusinessTableSpec describes the minimum Business (juhe_business, PostgreSQL)
// shape required by a Gateway owner. Extra tables/columns remain forward
// compatible; missing required objects fail the schemaReady gate.
type BusinessTableSpec struct {
	Columns           []string                  `json:"columns"`
	PrimaryKey        []string                  `json:"primaryKey,omitempty"`
	UniqueConstraints [][]string                `json:"uniqueConstraints,omitempty"`
	Indexes           []string                  `json:"indexes,omitempty"`
	IndexDefinitions  []BusinessIndexDefinition `json:"indexDefinitions,omitempty"`
	ForeignKeys       []BusinessForeignKeySpec  `json:"foreignKeys,omitempty"`
}

// BusinessIndexDefinition describes structural requirements for an index. The
// legacy Indexes field remains name-only for contracts that do not need
// stronger evidence.
type BusinessIndexDefinition struct {
	Name      string   `json:"name"`
	Columns   []string `json:"columns"`
	Unique    bool     `json:"unique"`
	Predicate string   `json:"predicate,omitempty"`
}

// BusinessForeignKeySpec describes one required foreign-key relation. The
// contract is structural only; maintenance verifies it without issuing DDL
// and the runtime owner remains responsible for enabling enforcement.
type BusinessForeignKeySpec struct {
	Columns    []string `json:"columns"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	OnDelete   string   `json:"onDelete,omitempty"`
	OnUpdate   string   `json:"onUpdate,omitempty"`
}

// BusinessSchemaVersion changes whenever Gateway starts depending on a
// new table, column, index, or foreign key. This is a contract identifier,
// not a migration instruction; maintenance never creates missing objects at
// runtime.
//
// v16 (historical name business-sqlite-gateway-v16) tracks the maintenance vendor/model DDL
// target shape: retired provider-facing tables (providers,
// provider_protocol_profiles, provider_model_catalog, account_model_mappings)
// are removed together with the provider columns on groups/accounts;
// accounts gains vendor_code/connection_driver_code/oauth_type and the
// nullable health_check_connection_id with its composite foreign key;
// account_supported_models moves to the (account_id, model_id) composite
// primary key; groups carries uniqueness entirely through the unique indexes
// idx_groups_owner_name_unique and idx_groups_owner_default_unique (no
// table-level UNIQUE constraint: the PG target DDL has none and
// CheckBusinessPostgresSchema only reads pg_constraint, so a declared
// constraint would never verify); new tables vendors, models,
// account_connections, account_endpoint_modes and account_entry_mappings are
// declared (models.idx_models_identity_unique stays name-only because it is
// an expression index, which IndexDefinitions cannot describe).
// v17 (historical name business-sqlite-gateway-v17) adds the super-group target shape:
// groups.group_kind ('standard' | 'super', default 'standard') and the
// super_group_members relation table with its member-side reference index.
// Gateway runtime reads both, so an old database fails the schemaReady gate
// instead of silently degrading.
// v18 (business-postgres-gateway-v18) 是 2026-10-25 SQLite 退役收口版本：
// 契约事实源切换为 PG-only 业务形状（表/列/键/索引最小集与 v17 逐项一致，
// 经 maintenance DDL 复核），版本随事实源口径切换递增。
// v19 (business-postgres-gateway-v19) 是 2026-10-30 models 能力声明三列版本：
// models 增 supported_tools_by_protocol_json / input_modalities_json /
// output_modalities_json（personal custom 目录行显式能力声明，T82 根治），
// Gateway 运行时读取，旧库经 schemaReady 门 fail-fast。
// v20 (business-postgres-gateway-v20) 增加账户级后台自动探测总开关
// accounts.background_probe_enabled（AI账户后台自动探测总开关设计 §2）：
// 1 = 允许后台自动探测（默认），0 = 手动模式。Gateway 读写面（编辑链、
// 详情/列表投影、后续批次候选筛选与派发前守卫）依赖该列，旧库缺列时
// schemaReady 门 fail-closed。
// v21 (business-postgres-gateway-v21) 增加账户级每分钟请求上限
// accounts.rpm_limit（AI账户每分钟请求上限设计 §3/§7.1）：integer NOT NULL
// DEFAULT 0，0 = 不限制，正整数 = 单个自然分钟内最多成功派发的上游请求次数。
// Gateway 运行时读写该列（编辑链、列表/详情投影与派发容量判定），旧库缺列时
// schemaReady 门 fail-closed。
// v22 (business-postgres-gateway-v22) 增加时间计划闸门
// accounts.availability_schedule_gate 与 api_keys.availability_schedule_gate
// （时间计划闸门与账户状态解耦设计 §3）：integer 可空，NULL = 无计划恒开 /
// 1 = 时段内 / 0 = 时段外。本契约 map 只冻结 gateway 依赖的最小表集（含
// accounts，不含 api_keys），因此 api_keys 该列由升级链加法相补齐、缺列时报
// 查询错误，不在 schemaReady 门内。
// v23 (business-postgres-gateway-v23) 增加代理池目标形状：
// proxy_pools / proxy_pool_members / account_proxy_leases 三表，
// accounts.proxy_pool_id 与二选一 CHECK，proxy_profiles 的池健康投影三列
// 及到期索引（该三列与索引已随 v37/revision 52 独立池健康探测退役删除）。
// Gateway 请求解析依赖这些对象，旧库缺任一对象时
// schemaReady 门 fail-closed。
// v24 (business-postgres-gateway-v24) 增加 API Key 单 IP 并发限制
// （API Key 单 IP 并发限制设计 §2.1/§4.1）：
// api_keys.client_ip_concurrency_limit integer NOT NULL DEFAULT -1（-1 = 不限制，
// 1..1000000 = 生效；超限固定 429）。本契约 map 只冻结 gateway 依赖的最小
// 表集（不含 api_keys），因此该列由升级链 revision 25 加法相补齐，缺列时
// gateway 查询报错、不在 schemaReady 门内；版本号仍随运行时新依赖递增以便
// 检查器区分契约代次。
// v25 (business-postgres-gateway-v25) 增加非对话媒体统一计费
// （《非对话媒体统一计费设计》§5.1）：
// models.media_pricing_json text（NULL/空 = 继续 legacy 维度；非空为
// version/unit/baseUsd/baseTier/tierMultipliers 严格 JSON 对象）。
// v26 (business-postgres-gateway-v26) 对齐授权治理 revision 28：
// system_accounts 用户名单一性改为按 deleted_at IS NULL 的部分唯一索引
// idx_system_accounts_username_active_unique_lower，允许逻辑删除后复用
// 用户名；旧的全局 lower(username) 唯一索引不再存在。
// v27 (business-postgres-gateway-v27) 账户连接器/自由模型名改造：支持项改为
// (account_id, id, upstream_model, match_mode)，映射目标改 target_supported_model_id，
// 检查模型改 health_check_supported_model_id，models 删除 system_account_id、
// scope 收敛 builtin/global，vendors 删除 default_supported_models_json。
// v28 (business-postgres-gateway-v28) revision 38 目标 schema 最后一批收敛
// （供应商与上游协议面重构设计 §9.11）：accounts 删除 protocol_code /
// protocol_version 两列（协议身份由连接 preset registry surface 派生，
// shared/platform/accountidentity），accounts.type 更名 account_type。
// v29 (business-postgres-gateway-v29) revision 39 账户类型维度退场：accounts
// 删除 account_type / oauth_type / oauth_access_token_expires_at /
// oauth_refresh_token_present，账户唯一形态为 API Key + 协议族。
// v30 (business-postgres-gateway-v30) revision 40 账户协议面锁定（账户协议面
// 选择改造）：accounts 新增加法列 protocol_face text NULL——NULL = 不锁定
// （承接 preset 声明的全部面），非 NULL = 账户级 mode 收窄到该面
// （chat_completions / responses / messages / generate_content）。同批
// registry 词表收窄：xai_openai_v1 全词表仅去 responses 对（非 chat lane
// 不变，该收窄已于 2026-12-01 后补取证批撤销）、deepseek_openai_v1 收窄为
// chat 对。不删列、不迁数据，
// 旧二进制把 NULL 读作全部面，向前兼容。
// v31 (business-postgres-gateway-v31) revision 41 账户协议单选：一个账户
// 恰好一个协议——accounts.protocol_face 改 NOT NULL，CHECK 放宽为 4 个
// chat 协议面 + 5 个域名面；存量行单事务回填（chat 行按连接 preset 声明
// 取首面、授权实例继承来源、五域落域名），account_endpoint_modes 与凭据
// supported_endpoint_modes 影子收窄为该面完整能力集，检查形态越界时改落
// 该面 SSE 形态。Destructive + RequiredBeforeStartup（新二进制写链必填
// face，旧二进制写 NULL 会被 NOT NULL 拒绝，expand blocked）。
// v32 (business-postgres-gateway-v32) revision 45 账户供应商维度退场收口
// （账户列表模型系列筛选与 vendor_code 退役设计 §4.2）：accounts 删除
// vendor_code 列及其 CHECK accounts_vendor_driver_consistency_check 与
// vendor_code→vendors 外键，连接身份唯一载体为 connection_driver_code
// （历史 CHECK 强制两者恒等，删列零语义变化）；Gateway 运行时不再读该列，
// 旧库经升级链 revision 45 删列后旧二进制按本清单 fail-fast。
// v33 (business-postgres-gateway-v33) revision 47 父子账户容器
// （AI账户父子账户与多Key容器设计 §4.1/§4.2/§11.1）：新增 account_families
// 父容器表（canonical shared_config、Base URL/分组/到期/连接身份顶层列、
// family_tier、族级特权与 lock_enabled）与 accounts.family_id 加法列
// （部分索引 + ON DELETE RESTRICT 外键）。父容器不是调度实体，不进入
// accounts/group_accounts；存量账户 family_id 为 NULL，行为不变。
// v34 (revision 48) adds the deleted-account redaction completion marker and
// pending partial index for retained historical account rows.
// v35 (revision 49) 模型检测综合计分与单档检测（设计 §5.2）：质量策略 / 定时
// 计划 / 处罚快照三表去掉 profile（档位退役，执行集只剩 standard 单档），
// 策略与计划两表同时去掉 timeout_penalty_enabled（超时处罚开关退役）。
// model_check_runs.profile（juhe_j3b）保留作历史判别列，新运行写 'standard'。
// 旧库经升级链 revision 49 删列后旧二进制按本清单 fail-fast。
// v36 (revision 50/51) 代理池关系反转（关系反转设计 D7）：账户只允许绑定代理池
// 或空，直连代理绑定列经 revision 50 数据迁移（单成员池 + 账户改绑 + 家庭
// shared_config 重写）与 revision 51 删列（列、互斥 CHECK、外键、索引与
// dirty 触发器直连分支）后退役；旧二进制按本清单 fail-fast。
// v37 (revision 52) 独立池健康探测退役（计划-20261219T020000Z）：proxy_profiles
// 删除 pool_health_status / pool_health_failure_streak / pool_health_checked_at
// 三列与 idx_proxy_profiles_pool_health_due 到期索引，加入 test_status 列；
// 池成员可分配门统一消费代理检测 test_status（IS DISTINCT FROM 'failed' 可
// 分配），旧二进制按本清单 fail-fast。
// v38 (revision 53) 定时检查两档间隔与连续不达标处罚批（计划-
// 20261222T100413130Z，D-052）：model_quality_schedules 读写面切换为
// active_interval_minutes / idle_interval_minutes / penalty_failure_threshold /
// consecutive_failures 四列；interval_minutes 本发布批次在库保留但移出本清单
// （新二进制不读不写），下一发布批次由破坏相删除并为新列补 NOT NULL（D-060）。
// v39（revision 54）新增账户模型健康当前事实表与验证任务元数据列。
// v40（revision 55）新增模型级质量计划及隔离快照。
// v41（revision 56）新增账户模型健康小时证据。
const BusinessSchemaVersion = "business-postgres-gateway-v41"

var BusinessSchema = map[string]BusinessTableSpec{
	"model_quality_targets": {
		Columns: []string{
			"id", "system_account_id", "account_id", "model", "protocol",
			"active_interval_minutes", "idle_interval_minutes", "penalty_failure_threshold", "consecutive_failures", "penalty_threshold",
			"penalty_action", "recovery_interval_minutes", "enabled", "revision", "custom_question_ids",
			"next_run_at", "last_run_id", "last_run_at", "last_run_status", "lease_owner",
			"lease_until", "enforced", "enforcement_generation", "enforcement_revision", "enforcement_threshold",
			"enforcement_question_ids", "enforcement_interval", "recovery_due_at", "last_recovery_run_id", "created_at",
			"updated_at", "deleted_at",
		},
		PrimaryKey: []string{"id"},
	},
	"account_model_health_hourly": {
		Columns: []string{"account_id", "client_model", "client_endpoint_family", "final_upstream_model", "upstream_endpoint_mode",
			"stat_hour", "last_checked_at", "check_status", "last_success_at", "reason_code", "reason"},
		PrimaryKey: []string{"account_id", "client_model", "stat_hour", "client_endpoint_family", "final_upstream_model", "upstream_endpoint_mode"},
	},
	"account_model_health_states": {
		Columns: []string{
			"account_id", "client_model", "client_endpoint_family", "final_upstream_model", "upstream_endpoint_mode",
			"config_revision", "status", "last_outcome", "last_checked_at", "last_success_at", "last_failure_at",
			"retry_eligible_at", "reason_code", "reason", "updated_at",
		},
		PrimaryKey: []string{"account_id", "client_model", "client_endpoint_family", "final_upstream_model", "upstream_endpoint_mode"},
	},
	"account_test_tasks": {
		Columns:    []string{"id", "account_id", "purpose", "config_revision", "health_writeback"},
		PrimaryKey: []string{"id"},
	},
	"system_accounts":              {Columns: []string{"id", "username", "display_name", "status", "role", "must_change_password", "password_hash", "expedited_account_limit", "last_login_at", "deleted_at", "updated_at"}, Indexes: []string{"idx_system_accounts_username_active_unique_lower", "idx_system_accounts_display_name_unique_lower"}, IndexDefinitions: []BusinessIndexDefinition{{Name: "idx_system_accounts_username_active_unique_lower", Columns: []string{"lower(username)"}, Unique: true, Predicate: "deleted_at IS NULL"}, {Name: "idx_system_accounts_display_name_unique_lower", Columns: []string{"lower(display_name)"}, Unique: true}}},
	"system_sessions":              {Columns: []string{"id", "system_account_id", "token_hash", "expires_at", "created_at", "last_seen_at"}, UniqueConstraints: [][]string{{"token_hash"}}, Indexes: []string{"idx_system_sessions_expires_at"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"system_account_id"}, RefTable: "system_accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
	"system_settings":              {Columns: []string{"system_account_id", "key", "value_json", "updated_at"}, PrimaryKey: []string{"system_account_id", "key"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"system_account_id"}, RefTable: "system_accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
	"vendors":                      {Columns: []string{"id", "code", "name", "description", "enabled", "created_at", "updated_at"}, UniqueConstraints: [][]string{{"code"}}},
	"models":                       {Columns: []string{"id", "vendor_code", "public_model", "upstream_model", "scope", "status", "catalog_visible", "catalog_order", "release_date", "shutdown_date", "supported_endpoint_modes_json", "supported_service_tiers_json", "supported_reasoning_efforts_json", "supported_tools_by_protocol_json", "input_modalities_json", "output_modalities_json", "default_reasoning_effort", "codex_supported_reasoning_levels_json", "codex_default_reasoning_level", "codex_multi_agent_version", "context_window_tokens", "max_input_tokens", "max_output_tokens", "max_tokens", "supports_prompt_caching", "source", "pricing_notes", "capability_notes", "notes", "created_by", "updated_by", "created_at", "updated_at", "input_usd_per_1m", "output_usd_per_1m", "cached_input_usd_per_1m", "cache_write_usd_per_1m", "cache_write_1h_usd_per_1m", "cache_storage_usd_per_1m_per_hour", "service_tier_prices_json", "long_context_input_token_threshold", "long_context_input_token_threshold_inclusive", "long_context_input_cost_multiplier", "long_context_output_cost_multiplier", "image_input_usd_per_1m", "image_output_usd_per_1m", "audio_input_usd_per_1m", "audio_output_usd_per_1m", "output_usd_per_image", "currency", "media_pricing_json"}, Indexes: []string{"idx_models_identity_unique"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"vendor_code"}, RefTable: "vendors", RefColumns: []string{"code"}}}},
	"groups":                       {Columns: []string{"id", "system_account_id", "name", "description", "enabled", "is_default", "group_type", "group_kind", "scheduling_policy_json", "created_at", "updated_at"}, Indexes: []string{"idx_groups_owner_default_unique", "idx_groups_owner_name_unique_lower"}, IndexDefinitions: []BusinessIndexDefinition{{Name: "idx_groups_owner_default_unique", Columns: []string{"system_account_id"}, Unique: true, Predicate: "is_default = 1"}, {Name: "idx_groups_owner_name_unique_lower", Columns: []string{"system_account_id", "lower(name)"}, Unique: true}}},
	"super_group_members":          {Columns: []string{"id", "super_group_id", "member_group_id", "priority", "enabled", "created_at", "updated_at"}, UniqueConstraints: [][]string{{"super_group_id", "member_group_id"}, {"super_group_id", "priority"}}, Indexes: []string{"idx_super_group_members_member_group"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"super_group_id"}, RefTable: "groups", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}, {Columns: []string{"member_group_id"}, RefTable: "groups", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}}},
	"account_families":             {Columns: []string{"id", "system_account_id", "name", "base_url", "group_id", "account_expires_at", "provider_code", "protocol_family", "connection_preset_code", "capability_domain", "shared_config", "family_tier", "super_priority_enabled", "fallback_enabled", "lock_enabled", "config_revision", "created_at", "updated_at", "deleted_at"}, PrimaryKey: []string{"id"}, Indexes: []string{"idx_account_families_owner_name_unique_lower"}, IndexDefinitions: []BusinessIndexDefinition{{Name: "idx_account_families_owner_name_unique_lower", Columns: []string{"system_account_id", "lower(name)"}, Unique: true, Predicate: "deleted_at IS NULL"}}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"system_account_id"}, RefTable: "system_accounts", RefColumns: []string{"id"}}, {Columns: []string{"group_id"}, RefTable: "groups", RefColumns: []string{"id"}, OnDelete: "SET NULL"}}},
	"group_accounts":               {Columns: []string{"group_id", "account_id", "system_account_id", "account_authorization_id", "enabled"}, Indexes: []string{"idx_group_accounts_dispatch_priority"}},
	"account_connections":          {Columns: []string{"id", "account_id", "connection_preset_code", "protocol_surface_code", "base_url", "enabled", "created_at", "updated_at"}, UniqueConstraints: [][]string{{"account_id", "connection_preset_code"}, {"account_id", "id"}}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"account_id"}, RefTable: "accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
	"account_endpoint_modes":       {Columns: []string{"connection_id", "endpoint_mode"}, PrimaryKey: []string{"connection_id", "endpoint_mode"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"connection_id"}, RefTable: "account_connections", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
	"accounts":                     {Columns: []string{"id", "config_revision", "dispatch_revision", "circuit_projection_revision", "system_account_id", "connection_driver_code", "protocol_face", "family_id", "name", "status", "credentials_encrypted", "credential_fingerprint", "credential_mask", "proxy_pool_id", "concurrency_limit", "rpm_limit", "priority", "super_priority_enabled", "fallback_enabled", "schedulable", "availability_schedule_json", "availability_schedule_next_check_at", "availability_schedule_gate", "notes", "account_expires_at", "last_used_at", "cooldown_until", "last_error_code", "last_error_message", "last_error_trace_id", "cooldown_retest_failure_count", "cooldown_retest_observation_started_at", "cooldown_retest_generation", "cooldown_retest_last_at", "cooldown_retest_last_status_code", "background_probe_enabled", "temporary_unavailable_continuous_probe_enabled", "expedited_recovery_enabled", "health_check_connection_id", "health_check_supported_model_id", "health_check_endpoint_mode", "last_health_check_at", "next_health_check_at", "last_health_success_at", "health_check_failure_count", "health_check_failure_started_at", "last_health_check_status_code", "last_health_check_error_code", "last_health_check_error_message", "last_health_check_trace_id", "stream_failure_count", "stream_failure_window_started_at", "balance_query_enabled", "balance_query_config_json", "balance_query_next_refresh_at", "authorization_instance_source_account_id", "authorization_instance_authorization_id", "authorization_instance_owner_system_account_id", "deleted_at", "deleted_data_cleared_at", "deleted_by", "created_at", "updated_at"}, Indexes: []string{"idx_accounts_family_id", "idx_accounts_deleted_redaction_pending"}, IndexDefinitions: []BusinessIndexDefinition{{Name: "idx_accounts_family_id", Columns: []string{"family_id"}, Predicate: "family_id IS NOT NULL"}, {Name: "idx_accounts_deleted_redaction_pending", Columns: []string{"deleted_at", "updated_at", "id"}, Predicate: "deleted_at IS NOT NULL AND deleted_data_cleared_at IS NULL"}}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"proxy_pool_id"}, RefTable: "proxy_pools", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}, {Columns: []string{"id", "health_check_connection_id"}, RefTable: "account_connections", RefColumns: []string{"account_id", "id"}}, {Columns: []string{"id", "health_check_supported_model_id"}, RefTable: "account_supported_models", RefColumns: []string{"account_id", "id"}}, {Columns: []string{"family_id"}, RefTable: "account_families", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}}},
	"proxy_profiles":               {Columns: []string{"id", "enabled", "type", "host", "port", "username", "password_encrypted", "test_status"}, Indexes: []string{}},
	"proxy_pools":                  {Columns: []string{"id", "system_account_id", "name", "description", "strategy", "enabled", "created_at", "updated_at"}, PrimaryKey: []string{"id"}, Indexes: []string{"idx_proxy_pools_name_unique", "idx_proxy_pools_updated"}, IndexDefinitions: []BusinessIndexDefinition{{Name: "idx_proxy_pools_name_unique", Columns: []string{"name"}, Unique: true}}},
	"proxy_pool_members":           {Columns: []string{"pool_id", "proxy_profile_id", "priority", "weight", "enabled", "created_at", "updated_at"}, PrimaryKey: []string{"pool_id", "proxy_profile_id"}, UniqueConstraints: [][]string{{"pool_id", "priority"}}, Indexes: []string{"idx_proxy_pool_members_profile"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"pool_id"}, RefTable: "proxy_pools", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}, {Columns: []string{"proxy_profile_id"}, RefTable: "proxy_profiles", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}}},
	"account_proxy_leases":         {Columns: []string{"account_id", "pool_id", "proxy_profile_id", "generation", "assignment_reason", "assigned_at", "updated_at"}, PrimaryKey: []string{"account_id"}, Indexes: []string{"idx_account_proxy_leases_pool_member"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"account_id"}, RefTable: "accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}, {Columns: []string{"pool_id"}, RefTable: "proxy_pools", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}, {Columns: []string{"proxy_profile_id"}, RefTable: "proxy_profiles", RefColumns: []string{"id"}, OnDelete: "RESTRICT"}, {Columns: []string{"pool_id", "proxy_profile_id"}, RefTable: "proxy_pool_members", RefColumns: []string{"pool_id", "proxy_profile_id"}, OnDelete: "RESTRICT"}}},
	"resource_authorizations":      {Columns: []string{"id", "resource_type", "resource_id", "resource_owner_system_account_id", "grantee_system_account_id", "scope", "status", "expires_at"}},
	"account_supported_models":     {Columns: []string{"account_id", "id", "upstream_model", "match_mode", "catalog_model_id", "created_at", "updated_at"}, PrimaryKey: []string{"account_id", "id"}, UniqueConstraints: [][]string{{"account_id", "upstream_model"}}, Indexes: []string{"idx_account_supported_models_upstream_account"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"account_id"}, RefTable: "accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}, {Columns: []string{"catalog_model_id"}, RefTable: "models", RefColumns: []string{"id"}, OnDelete: "SET NULL"}}},
	"account_entry_mappings":       {Columns: []string{"id", "account_id", "source_model", "source_match_mode", "source_endpoint_family", "target_connection_id", "target_supported_model_id", "target_endpoint_family", "enabled", "created_at", "updated_at"}, UniqueConstraints: [][]string{{"account_id", "source_model", "source_endpoint_family"}}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"account_id"}, RefTable: "accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}, {Columns: []string{"account_id", "target_connection_id"}, RefTable: "account_connections", RefColumns: []string{"account_id", "id"}}, {Columns: []string{"account_id", "target_supported_model_id"}, RefTable: "account_supported_models", RefColumns: []string{"account_id", "id"}}}},
	"model_quality_policies":       {Columns: []string{"system_account_id", "revision", "manual_enforcement_enabled", "penalty_threshold", "penalty_action", "recovery_interval_minutes", "created_at", "updated_at", "custom_question_ids"}},
	"model_quality_schedules":      {Columns: []string{"id", "system_account_id", "account_id", "model", "active_interval_minutes", "idle_interval_minutes", "penalty_failure_threshold", "consecutive_failures", "penalty_threshold", "penalty_action", "recovery_interval_minutes", "enabled", "revision", "next_run_at", "last_run_id", "last_run_at", "last_run_status", "lease_owner", "lease_until", "created_at", "updated_at", "custom_question_ids"}, UniqueConstraints: [][]string{{"system_account_id", "account_id"}}, Indexes: []string{"idx_model_quality_schedules_due"}},
	"account_quality_enforcements": {Columns: []string{"account_id", "system_account_id", "enforcement_id", "generation", "state", "action", "trigger_run_id", "config_source", "config_source_id", "policy_revision", "penalty_threshold", "recovery_interval_minutes", "recovery_model", "account_config_revision", "before_status", "after_status", "fallback_was_enabled", "super_priority_was_enabled", "started_at", "recovery_due_at", "recovery_lease_owner", "recovery_lease_until", "last_recovery_run_id", "cleared_at", "created_at", "updated_at"}, PrimaryKey: []string{"account_id"}, Indexes: []string{"idx_account_quality_enforcements_recovery"}},
	"account_circuit_incidents":    {Columns: []string{"circuit_scope_key", "account_id", "account_runtime_key", "scope_kind", "key_fingerprint", "protocol_code", "request_lane", "model_family", "client_model", "capability_hash", "credential_source_account_id", "client_endpoint_family", "final_upstream_model", "upstream_endpoint_mode", "incident_id", "parent_incident_id", "child_incident_ids_json", "caused_by_terminal_outcome_id", "state", "failure_scope", "generation", "dispatch_revision", "ledger_revision", "projected_ledger_revision", "transition_id", "cooldown_observation_generation", "open_until_ms", "next_transition_at_ms", "lease_id", "lease_purpose", "lease_owner_run_id", "lease_until_ms", "attempt_started_at_ms", "attempt_hard_deadline_ms", "upstream_attempt_observed", "backoff_level", "consecutive_failures", "confirmation_failures_required", "confirmation_failure_evidence_keys_json", "recovering_successes", "last_failure_class", "retained_until_ms", "created_at_ms", "updated_at_ms"}, PrimaryKey: []string{"circuit_scope_key"}, Indexes: []string{"idx_account_circuit_incidents_key_model_capability"}, IndexDefinitions: []BusinessIndexDefinition{{Name: "idx_account_circuit_incidents_key_model_capability", Columns: []string{"scope_kind", "capability_hash"}, Unique: true, Predicate: "scope_kind = 'key_model' AND capability_hash IS NOT NULL"}}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"account_id"}, RefTable: "accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
	"account_circuit_outbox":       {Columns: []string{"event_id", "projection_key", "dedupe_key", "event_type", "account_id", "account_runtime_key", "circuit_scope_key", "incident_id", "transition_id", "dispatch_revision", "generation", "ledger_revision", "status", "available_at_ms", "claim_token", "claimed_by", "claim_until_ms", "attempt_count", "last_error_class", "acknowledged_at_ms", "created_at_ms", "updated_at_ms"}, ForeignKeys: []BusinessForeignKeySpec{{Columns: []string{"account_id"}, RefTable: "accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"}}},
	"announcements": {
		Columns: []string{"id", "title", "content", "level", "status", "created_by", "updated_by", "published_at", "created_at", "updated_at"},
		Indexes: []string{"idx_announcements_public", "idx_announcements_admin", "idx_announcements_admin_page"},
		ForeignKeys: []BusinessForeignKeySpec{
			{Columns: []string{"created_by"}, RefTable: "system_accounts", RefColumns: []string{"id"}},
			{Columns: []string{"updated_by"}, RefTable: "system_accounts", RefColumns: []string{"id"}},
		},
	},
	"announcement_reads": {
		Columns: []string{"announcement_id", "system_account_id", "read_at"},
		Indexes: []string{"idx_announcement_reads_account"},
		ForeignKeys: []BusinessForeignKeySpec{
			{Columns: []string{"announcement_id"}, RefTable: "announcements", RefColumns: []string{"id"}, OnDelete: "CASCADE"},
			{Columns: []string{"system_account_id"}, RefTable: "system_accounts", RefColumns: []string{"id"}, OnDelete: "CASCADE"},
		},
	},
}
