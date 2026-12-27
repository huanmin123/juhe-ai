package contracts

import (
	"slices"
	"strings"
	"testing"
)

// TestW9ABusinessSchemaContract freezes structural invariants of the
// Business schema contract (PG-only，2026-10-25 D8 收口去 sqlite 化；不变量
// 语义与原 TestW9ABusinessSQLiteSchemaContract 逐条一致): every table is
// populated, key and index references stay inside declared columns/tables
// and foreign keys point at existing tables.
func TestW9ABusinessSchemaContract(t *testing.T) {
	if BusinessSchemaVersion == "" {
		t.Fatal("BusinessSchemaVersion must not be empty")
	}
	if len(BusinessSchema) == 0 {
		t.Fatal("BusinessSchema must not be empty")
	}
	for table, spec := range BusinessSchema {
		if len(spec.Columns) == 0 {
			t.Fatalf("table %s has no columns", table)
		}
		seen := map[string]bool{}
		for _, col := range spec.Columns {
			if col == "" || seen[col] {
				t.Fatalf("table %s has empty or duplicate column %q", table, col)
			}
			seen[col] = true
		}
		for _, pk := range spec.PrimaryKey {
			if !seen[pk] {
				t.Fatalf("table %s primary key column %q not declared", table, pk)
			}
		}
		for _, unique := range spec.UniqueConstraints {
			for _, col := range unique {
				if !seen[col] {
					t.Fatalf("table %s unique constraint references undeclared column %q", table, col)
				}
			}
		}
		indexNames := map[string]bool{}
		for _, idx := range spec.Indexes {
			if idx == "" {
				t.Fatalf("table %s has empty index name", table)
			}
			indexNames[idx] = true
		}
		for _, def := range spec.IndexDefinitions {
			if !indexNames[def.Name] {
				t.Fatalf("table %s index definition %q not listed in Indexes", table, def.Name)
			}
			if len(def.Columns) == 0 {
				t.Fatalf("table %s index definition %q has no columns", table, def.Name)
			}
		}
		for _, fk := range spec.ForeignKeys {
			if len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
				t.Fatalf("table %s has incomplete foreign key %+v", table, fk)
			}
			if _, ok := BusinessSchema[fk.RefTable]; !ok {
				t.Fatalf("table %s foreign key references unknown table %q", table, fk.RefTable)
			}
			for _, col := range fk.Columns {
				if !seen[col] {
					t.Fatalf("table %s foreign key references undeclared column %q", table, col)
				}
			}
		}
	}
}

// TestW9ABusinessSchemaFrozenEntries freezes the contract version and a
// set of load-bearing table entries that Gateway owners depend on.
func TestW9ABusinessSchemaFrozenEntries(t *testing.T) {
	if BusinessSchemaVersion != "business-postgres-gateway-v41" {
		t.Fatalf("schema version drifted: %q", BusinessSchemaVersion)
	}
	for _, table := range []string{
		"system_accounts", "system_sessions", "accounts", "groups",
		"vendors", "models", "account_connections", "account_endpoint_modes",
		"account_entry_mappings", "account_supported_models", "announcements",
		"account_circuit_incidents", "account_circuit_outbox",
		"proxy_profiles", "proxy_pools", "proxy_pool_members", "account_proxy_leases",
		"account_families", "account_model_health_hourly", "model_quality_targets", "account_model_health_states", "account_test_tasks",
	} {
		if _, ok := BusinessSchema[table]; !ok {
			t.Fatalf("required table %s missing from contract", table)
		}
	}
	health := BusinessSchema["account_model_health_states"]
	if !slices.Equal(health.PrimaryKey, []string{"account_id", "client_model", "client_endpoint_family", "final_upstream_model", "upstream_endpoint_mode"}) {
		t.Fatalf("model health path key drifted: %v", health.PrimaryKey)
	}
	for name, columns := range map[string][]string{
		"model_quality_targets":       {"protocol", "model", "enabled", "revision", "enforced", "enforcement_generation", "recovery_due_at", "deleted_at"},
		"account_model_health_hourly": {"client_model", "stat_hour", "check_status", "last_success_at"},
		"account_model_health_states": {"config_revision", "status", "last_outcome", "last_checked_at", "last_success_at", "last_failure_at", "retry_eligible_at", "reason_code", "reason", "updated_at"},
		"account_test_tasks":          {"purpose", "config_revision", "health_writeback"},
	} {
		for _, column := range columns {
			if !slices.Contains(BusinessSchema[name].Columns, column) {
				t.Fatalf("missing column %s.%s", name, column)
			}
		}
	}
	for _, retired := range []string{
		"providers", "provider_protocol_profiles", "provider_model_catalog",
		"account_model_mappings",
	} {
		if _, ok := BusinessSchema[retired]; ok {
			t.Fatalf("retired table %s must not stay in contract", retired)
		}
	}
	systemAccounts := BusinessSchema["system_accounts"]
	// v23 起 username/display_name 唯一性由 lower(...) 唯一索引表达，不再是表级
	// UniqueConstraints 条目；v26 起 username 唯一索引按 deleted_at IS NULL
	// 收窄为部分索引，允许逻辑删除后复用用户名。冻结索引定义，避免大小写与
	// 逻辑删除语义漂移。
	usernameUnique := false
	for _, definition := range systemAccounts.IndexDefinitions {
		if definition.Name == "idx_system_accounts_username_active_unique_lower" && definition.Unique &&
			len(definition.Columns) == 1 && definition.Columns[0] == "lower(username)" &&
			definition.Predicate == "deleted_at IS NULL" {
			usernameUnique = true
		}
	}
	if !usernameUnique {
		t.Fatalf("system_accounts username unique index drifted: %+v", systemAccounts.IndexDefinitions)
	}
	incidents := BusinessSchema["account_circuit_incidents"]
	if len(incidents.IndexDefinitions) != 1 || !incidents.IndexDefinitions[0].Unique {
		t.Fatalf("account_circuit_incidents index definition drifted: %+v", incidents.IndexDefinitions)
	}
	if incidents.IndexDefinitions[0].Predicate == "" {
		t.Fatal("account_circuit_incidents partial index must keep its predicate")
	}

	// v16 冻结：vendor/model 目标形态（provider 面退役、连接/入口关系表、
	// 复合主键与部分唯一索引）。
	accounts := BusinessSchema["accounts"]
	// v28 冻结（revision 38，设计 §9.11）：protocol_code / protocol_version 两
	// 列退役（协议身份由连接 registry surface 派生），type 更名 account_type。
	// v29 冻结（revision 39）：账户类型维度与 OAuth 派生列整体退役。
	// v30 冻结（revision 40）：账户协议面锁定加法列 protocol_face（revision 40 过渡期可空，revision 41 起 NOT NULL 九值）。
	// v32 冻结（revision 45）：vendor_code 列退役（连接身份唯一载体为
	// connection_driver_code），vendor_code→vendors 外键随列删除。
	for _, retired := range []string{
		"provider_code", "provider_protocol_profile_id", "client_compatibility", "health_check_model",
		"protocol_code", "protocol_version", "type",
		"account_type", "oauth_type", "oauth_access_token_expires_at", "oauth_refresh_token_present",
		"vendor_code",
	} {
		for _, column := range accounts.Columns {
			if column == retired {
				t.Fatalf("accounts retired column %s must not stay in contract", retired)
			}
		}
	}
	for _, required := range []string{"connection_driver_code", "protocol_face", "family_id", "health_check_connection_id", "health_check_supported_model_id"} {
		if !containsString(accounts.Columns, required) {
			t.Fatalf("accounts column %s missing from contract", required)
		}
	}
	hasFamilyFK := false
	for _, fk := range accounts.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "family_id" && fk.RefTable == "account_families" &&
			strings.Join(fk.RefColumns, ",") == "id" && fk.OnDelete == "RESTRICT" {
			hasFamilyFK = true
		}
	}
	if !hasFamilyFK {
		t.Fatalf("accounts.family_id RESTRICT foreign key drifted: %+v", accounts.ForeignKeys)
	}
	families := BusinessSchema["account_families"]
	for _, required := range []string{
		"shared_config", "base_url", "group_id", "account_expires_at", "provider_code",
		"protocol_family", "connection_preset_code", "capability_domain", "family_tier",
		"super_priority_enabled", "fallback_enabled", "lock_enabled", "deleted_at",
	} {
		if !containsString(families.Columns, required) {
			t.Fatalf("account_families column %s missing from contract", required)
		}
	}
	hasFamilyGroupFK := false
	for _, fk := range families.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "group_id" && fk.RefTable == "groups" &&
			strings.Join(fk.RefColumns, ",") == "id" && fk.OnDelete == "SET NULL" {
			hasFamilyGroupFK = true
		}
	}
	if !hasFamilyGroupFK {
		t.Fatalf("account_families.group_id SET NULL foreign key drifted: %+v", families.ForeignKeys)
	}
	// 两枚 family 索引必须带结构化定义：accounts.family_id 是普通部分索引，
	// 校验器可完整核对列/唯一性/谓词；父名唯一索引含 lower(name) 表达式，
	// 校验器至少核对非表达式列集（T117d 口径）。只登记名字会让索引被改成
	// 普通全表索引也不 fail-closed。
	hasAccountsFamilyIndex := false
	for _, def := range accounts.IndexDefinitions {
		if def.Name == "idx_accounts_family_id" && !def.Unique &&
			strings.Join(def.Columns, ",") == "family_id" && def.Predicate == "family_id IS NOT NULL" {
			hasAccountsFamilyIndex = true
		}
	}
	if !hasAccountsFamilyIndex {
		t.Fatalf("accounts idx_accounts_family_id partial index definition drifted: %+v", accounts.IndexDefinitions)
	}
	hasFamilyNameUnique := false
	for _, def := range families.IndexDefinitions {
		if def.Name == "idx_account_families_owner_name_unique_lower" && def.Unique &&
			strings.Join(def.Columns, ",") == "system_account_id,lower(name)" &&
			def.Predicate == "deleted_at IS NULL" {
			hasFamilyNameUnique = true
		}
	}
	if !hasFamilyNameUnique {
		t.Fatalf("account_families owner-name unique index definition drifted: %+v", families.IndexDefinitions)
	}
	compositeHealthModelFK := false
	for _, fk := range accounts.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "id,health_check_supported_model_id" &&
			fk.RefTable == "account_supported_models" && strings.Join(fk.RefColumns, ",") == "account_id,id" {
			compositeHealthModelFK = true
		}
	}
	if !compositeHealthModelFK {
		t.Fatalf("accounts composite health-check supported model foreign key drifted: %+v", accounts.ForeignKeys)
	}
	compositeHealthCheckFK := false
	for _, fk := range accounts.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "id,health_check_connection_id" &&
			fk.RefTable == "account_connections" && strings.Join(fk.RefColumns, ",") == "account_id,id" {
			compositeHealthCheckFK = true
		}
	}
	if !compositeHealthCheckFK {
		t.Fatalf("accounts composite health-check connection foreign key drifted: %+v", accounts.ForeignKeys)
	}
	// v23 冻结：代理池目标形态（accounts.proxy_pool_id 二选一、代理池三表）；
	// v37 冻结（revision 52）：proxy_profiles 池健康投影三列与到期索引退役，
	// 池成员可分配门统一消费代理检测 test_status。这些对象是 Gateway 请求解析
	// 的启动依赖。
	if !containsString(accounts.Columns, "proxy_pool_id") {
		t.Fatal("accounts column proxy_pool_id missing from contract")
	}
	hasProxyPoolFK := false
	for _, fk := range accounts.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "proxy_pool_id" && fk.RefTable == "proxy_pools" &&
			strings.Join(fk.RefColumns, ",") == "id" && fk.OnDelete == "RESTRICT" {
			hasProxyPoolFK = true
		}
	}
	if !hasProxyPoolFK {
		t.Fatalf("accounts proxy_pool_id foreign key drifted: %+v", accounts.ForeignKeys)
	}
	proxyProfiles := BusinessSchema["proxy_profiles"]
	for _, retired := range []string{"pool_health_status", "pool_health_failure_streak", "pool_health_checked_at"} {
		if containsString(proxyProfiles.Columns, retired) {
			t.Fatalf("proxy_profiles retired column %s must not stay in contract", retired)
		}
	}
	if !containsString(proxyProfiles.Columns, "test_status") {
		t.Fatal("proxy_profiles column test_status missing from contract")
	}
	for _, retiredIndex := range proxyProfiles.Indexes {
		if retiredIndex == "idx_proxy_profiles_pool_health_due" {
			t.Fatal("proxy_profiles retired index idx_proxy_profiles_pool_health_due must not stay in contract")
		}
	}
	// v38 冻结（revision 53）：定时检查两档间隔与连续不达标处罚——
	// model_quality_schedules 读写面切换为四新列；interval_minutes 本发布
	// 批次在库保留（revision 53 回填的取值来源）但移出本清单（新二进制不读
	// 不写，下一发布批次由破坏相删除，D-060）。
	schedules := BusinessSchema["model_quality_schedules"]
	for _, column := range []string{
		"active_interval_minutes", "idle_interval_minutes",
		"penalty_failure_threshold", "consecutive_failures",
	} {
		if !containsString(schedules.Columns, column) {
			t.Fatalf("model_quality_schedules column %s missing from contract", column)
		}
	}
	if containsString(schedules.Columns, "interval_minutes") {
		t.Fatal("model_quality_schedules retired column interval_minutes must not stay in contract")
	}
	proxyPools := BusinessSchema["proxy_pools"]
	if len(proxyPools.IndexDefinitions) != 1 || !proxyPools.IndexDefinitions[0].Unique ||
		proxyPools.IndexDefinitions[0].Name != "idx_proxy_pools_name_unique" {
		t.Fatalf("proxy_pools name unique index drifted: %+v", proxyPools.IndexDefinitions)
	}
	leases := BusinessSchema["account_proxy_leases"]
	hasLeaseMemberFK := false
	for _, fk := range leases.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "pool_id,proxy_profile_id" &&
			fk.RefTable == "proxy_pool_members" && strings.Join(fk.RefColumns, ",") == "pool_id,proxy_profile_id" &&
			fk.OnDelete == "RESTRICT" {
			hasLeaseMemberFK = true
		}
	}
	if !hasLeaseMemberFK {
		t.Fatalf("account_proxy_leases composite member foreign key drifted: %+v", leases.ForeignKeys)
	}
	groups := BusinessSchema["groups"]
	for _, column := range groups.Columns {
		if column == "provider_code" {
			t.Fatal("groups retired column provider_code must not stay in contract")
		}
	}
	// groups 的唯一性由 PG 目标 DDL 的两条唯一索引承载（表内无 UNIQUE 约束；
	// CheckBusinessPostgresSchema 只读 pg_constraint，纯唯一索引不产生约束行），
	// 契约必须与该方言对齐：无 UniqueConstraints，两条唯一索引都在
	// IndexDefinitions。
	if len(groups.UniqueConstraints) != 0 {
		t.Fatalf("groups uniqueness must ride the unique indexes (PG 方言对齐), got %+v", groups.UniqueConstraints)
	}
	hasOwnerNameUnique := false
	hasOwnerDefaultUnique := false
	for _, def := range groups.IndexDefinitions {
		switch def.Name {
		case "idx_groups_owner_name_unique_lower":
			hasOwnerNameUnique = def.Unique && strings.Join(def.Columns, ",") == "system_account_id,lower(name)" && def.Predicate == ""
		case "idx_groups_owner_default_unique":
			hasOwnerDefaultUnique = def.Unique && strings.Join(def.Columns, ",") == "system_account_id" && def.Predicate != ""
		}
	}
	if !hasOwnerNameUnique {
		t.Fatalf("groups idx_groups_owner_name_unique_lower (system_account_id, lower(name)) unique index drifted: %+v", groups.IndexDefinitions)
	}
	if !hasOwnerDefaultUnique {
		t.Fatalf("groups default partial unique index drifted: %+v", groups.IndexDefinitions)
	}
	// v27 冻结：支持项改 identity + match_mode、映射目标改支持项 ID、检查模型
	// 改复合引用，个人目录/供应商默认列退役。
	supportedModels := BusinessSchema["account_supported_models"]
	if strings.Join(supportedModels.PrimaryKey, ",") != "account_id,id" {
		t.Fatalf("account_supported_models composite primary key drifted: %+v", supportedModels.PrimaryKey)
	}
	for _, retired := range []string{"model_id"} {
		if containsString(supportedModels.Columns, retired) {
			t.Fatalf("account_supported_models retired column %s must not stay in contract", retired)
		}
	}
	for _, required := range []string{"id", "upstream_model", "match_mode", "catalog_model_id"} {
		if !containsString(supportedModels.Columns, required) {
			t.Fatalf("account_supported_models column %s missing from contract", required)
		}
	}
	if len(supportedModels.UniqueConstraints) != 1 ||
		strings.Join(supportedModels.UniqueConstraints[0], ",") != "account_id,upstream_model" {
		t.Fatalf("account_supported_models natural key drifted: %+v", supportedModels.UniqueConstraints)
	}
	if !containsString(supportedModels.Indexes, "idx_account_supported_models_upstream_account") {
		t.Fatalf("account_supported_models upstream reverse-lookup index missing: %+v", supportedModels.Indexes)
	}
	catalogModelFK := false
	for _, fk := range supportedModels.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "catalog_model_id" &&
			fk.RefTable == "models" && strings.Join(fk.RefColumns, ",") == "id" && fk.OnDelete == "SET NULL" {
			catalogModelFK = true
		}
	}
	if !catalogModelFK {
		t.Fatalf("account_supported_models catalog_model_id ON DELETE SET NULL foreign key drifted: %+v", supportedModels.ForeignKeys)
	}
	mappings := BusinessSchema["account_entry_mappings"]
	for _, retired := range []string{"target_model_id"} {
		if containsString(mappings.Columns, retired) {
			t.Fatalf("account_entry_mappings retired column %s must not stay in contract", retired)
		}
	}
	for _, required := range []string{"source_match_mode", "target_supported_model_id"} {
		if !containsString(mappings.Columns, required) {
			t.Fatalf("account_entry_mappings column %s missing from contract", required)
		}
	}
	compositeTargetSupportFK := false
	for _, fk := range mappings.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "account_id,target_supported_model_id" &&
			fk.RefTable == "account_supported_models" && strings.Join(fk.RefColumns, ",") == "account_id,id" {
			compositeTargetSupportFK = true
		}
	}
	if !compositeTargetSupportFK {
		t.Fatalf("account_entry_mappings target support foreign key drifted: %+v", mappings.ForeignKeys)
	}
	models := BusinessSchema["models"]
	// 48→51：v19 能力声明三列（supported_tools_by_protocol_json /
	// input_modalities_json / output_modalities_json，T82 根治批）。
	// 51→52：v25 媒体统一计费 media_pricing_json。
	// 52→51：v27 personal 目录退役，system_account_id 删除。
	if len(models.Columns) != 51 {
		t.Fatalf("models column count drifted: %d", len(models.Columns))
	}
	if containsString(models.Columns, "system_account_id") {
		t.Fatal("models retired column system_account_id must not stay in contract")
	}
	for _, fk := range models.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "system_account_id" {
			t.Fatalf("models retired system_account_id foreign key must not stay in contract: %+v", fk)
		}
	}
	vendors := BusinessSchema["vendors"]
	if containsString(vendors.Columns, "default_supported_models_json") {
		t.Fatal("vendors retired column default_supported_models_json must not stay in contract")
	}
	vendorFK := false
	for _, fk := range models.ForeignKeys {
		if strings.Join(fk.Columns, ",") == "vendor_code" && fk.RefTable == "vendors" && strings.Join(fk.RefColumns, ",") == "code" {
			vendorFK = true
		}
	}
	if !vendorFK {
		t.Fatalf("models vendor_code foreign key drifted: %+v", models.ForeignKeys)
	}
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// TestW9AJ3AProxyLatencySchemaContract verifies structural coherence of the
// J3A proxy latency Postgres contract.
func TestW9AJ3AProxyLatencySchemaContract(t *testing.T) {
	tableSet := map[string]bool{}
	for _, table := range J3AProxyLatencyTables {
		if table == "" || tableSet[table] {
			t.Fatalf("J3A table empty or duplicated: %q", table)
		}
		tableSet[table] = true
	}
	for name, def := range J3AProxyLatencyIndexes {
		if name == "" || def == "" {
			t.Fatalf("J3A index has empty name or definition: %q -> %q", name, def)
		}
	}
	for table, columns := range J3AProxyLatencyColumns {
		if !tableSet[table] {
			t.Fatalf("J3A columns reference unknown table %q", table)
		}
		if len(columns) == 0 {
			t.Fatalf("J3A table %s has no column specs", table)
		}
		for col, spec := range columns {
			if col == "" || spec.DataType == "" || spec.UdtName == "" {
				t.Fatalf("J3A table %s column %q has empty spec: %+v", table, col, spec)
			}
		}
	}
	for table, constraints := range J3AProxyLatencyConstraints {
		if !tableSet[table] {
			t.Fatalf("J3A constraints reference unknown table %q", table)
		}
		if len(constraints) == 0 {
			t.Fatalf("J3A table %s has empty constraint list", table)
		}
		for _, c := range constraints {
			if !strings.HasPrefix(c, "primary key (") && !strings.HasPrefix(c, "unique (") {
				t.Fatalf("J3A table %s unexpected constraint %q", table, c)
			}
		}
	}
	for _, table := range J3AProxyLatencyTables {
		if _, ok := J3AProxyLatencyColumns[table]; !ok {
			t.Fatalf("J3A table %s missing column specs", table)
		}
		if _, ok := J3AProxyLatencyConstraints[table]; !ok {
			t.Fatalf("J3A table %s missing constraints", table)
		}
	}
}

// TestW9AJ3BModelCheckSchemaContract verifies structural coherence of the J3B
// model check Postgres contract.
func TestW9AJ3BModelCheckSchemaContract(t *testing.T) {
	tableSet := map[string]bool{}
	for _, table := range J3BModelCheckTables {
		if table == "" || tableSet[table] {
			t.Fatalf("J3B table empty or duplicated: %q", table)
		}
		tableSet[table] = true
	}
	for name, def := range J3BModelCheckIndexes {
		if !strings.HasPrefix(def, "on juhe_j3b.") || !strings.Contains(def, " using btree (") {
			t.Fatalf("J3B index %s has unexpected definition %q", name, def)
		}
	}
	for table, columns := range J3BModelCheckColumns {
		if !tableSet[table] {
			t.Fatalf("J3B columns reference unknown table %q", table)
		}
		if len(columns) == 0 {
			t.Fatalf("J3B table %s has no column specs", table)
		}
		for col, spec := range columns {
			if col == "" || spec.DataType == "" || spec.UdtName == "" {
				t.Fatalf("J3B table %s column %q has empty spec: %+v", table, col, spec)
			}
		}
	}
	for table, constraints := range J3BModelCheckConstraints {
		if !tableSet[table] {
			t.Fatalf("J3B constraints reference unknown table %q", table)
		}
		if len(constraints) == 0 {
			t.Fatalf("J3B table %s has empty constraint list", table)
		}
		for _, c := range constraints {
			if !strings.HasPrefix(c, "primary key (") && !strings.HasPrefix(c, "unique (") {
				t.Fatalf("J3B table %s unexpected constraint %q", table, c)
			}
		}
	}
	for _, table := range J3BModelCheckTables {
		if _, ok := J3BModelCheckColumns[table]; !ok {
			t.Fatalf("J3B table %s missing column specs", table)
		}
		if _, ok := J3BModelCheckConstraints[table]; !ok {
			t.Fatalf("J3B table %s missing constraints", table)
		}
	}
}

func TestAccountRedactionSchemaContract(t *testing.T) {
	accounts := BusinessSchema["accounts"]
	if !slices.Contains(accounts.Columns, "deleted_data_cleared_at") {
		t.Fatal("accounts redaction marker missing")
	}
	for _, def := range accounts.IndexDefinitions {
		if def.Name == "idx_accounts_deleted_redaction_pending" && !def.Unique &&
			strings.Join(def.Columns, ",") == "deleted_at,updated_at,id" &&
			def.Predicate == "deleted_at IS NOT NULL AND deleted_data_cleared_at IS NULL" &&
			slices.Contains(accounts.Indexes, def.Name) {
			return
		}
	}
	t.Fatalf("accounts redaction index drifted: %+v", accounts.IndexDefinitions)
}
