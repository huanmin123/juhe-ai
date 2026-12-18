package main

// B3（SQLite 与内存模式彻底退役）共享 PG 探针夹具：proberepo 组合根夹具的
// PG 版（原 SQLite 文件夹具随 worker_probe_test.go/wg_circuit_resolve_test.go
// 的 sqlite 臂一并退役）。proberepo PG SQL 经 sqldialect 改写消费 `?`，
// schema 限定 juhe_business 由 DDL 承担。

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"
)

// proberepoStoreHandle 持有 fixture 的底层句柄（proberepo.Store 不导出 db）。
type proberepoStoreHandle struct {
	db *sql.DB
}

// seedProbeCoreTables 在独立 PG 测试库上建探针读取面的核心表（juhe_business
// schema；列集合与生产冻结 schema 同构，TEXT 时间列与生产一致）。
func seedProbeCoreTables(t *testing.T, _ string) {
	t.Helper()
	wgOpenPGDialectDB(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.Exec(probeCoreTablesPGDDL)
		return err
	})
}

// probeCoreTablesPGDDL 是探针读取面核心表的 fresh DDL（加法幂等）。
const probeCoreTablesPGDDL = `
CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE IF NOT EXISTS juhe_business.accounts (
  id TEXT PRIMARY KEY,
  system_account_id TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  -- revision 38：旧 type 列更名 account_type（协议列已退役）。
  account_type TEXT NOT NULL,
  status TEXT NOT NULL,
  schedulable INTEGER NOT NULL DEFAULT 1,
      availability_schedule_gate INTEGER,
  connection_driver_code TEXT NOT NULL DEFAULT 'generic_http',
  oauth_type TEXT,
  health_check_connection_id TEXT,
  health_check_supported_model_id TEXT,
  health_check_endpoint_mode TEXT NOT NULL DEFAULT '',
  capability_domain TEXT NOT NULL DEFAULT 'chat',
  account_expires_at TEXT,
  cooldown_until TEXT,
  last_error_code TEXT,
  last_error_message TEXT,
  credentials_encrypted TEXT NOT NULL DEFAULT '{}',
  proxy_pool_id TEXT,
  authorization_instance_authorization_id TEXT,
  authorization_instance_source_account_id TEXT,
  authorization_instance_owner_system_account_id TEXT,
  config_revision INTEGER NOT NULL DEFAULT 1,
  dispatch_revision INTEGER NOT NULL DEFAULT 1,
  last_health_success_at TEXT,
  last_used_at TEXT,
  cooldown_retest_failure_count INTEGER NOT NULL DEFAULT 0,
  cooldown_retest_observation_started_at TEXT,
  cooldown_retest_generation TEXT,
  cooldown_retest_last_at TEXT,
  cooldown_retest_last_status_code INTEGER,
  background_probe_enabled INTEGER NOT NULL DEFAULT 1 CHECK (background_probe_enabled IN (0, 1)),
  stream_failure_count INTEGER NOT NULL DEFAULT 0,
  stream_failure_window_started_at TEXT,
  deleted_at TEXT,
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS juhe_business.models (
  id TEXT PRIMARY KEY,
  vendor_code TEXT,
  public_model TEXT NOT NULL,
  upstream_model TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT 'global',
  status TEXT NOT NULL DEFAULT 'active',
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS juhe_business.account_supported_models (
  account_id TEXT NOT NULL,
  id TEXT NOT NULL,
  upstream_model TEXT NOT NULL,
  match_mode TEXT NOT NULL DEFAULT 'exact',
  catalog_model_id TEXT,
  created_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (account_id, id)
);
CREATE TABLE IF NOT EXISTS juhe_business.account_entry_mappings (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  source_model TEXT NOT NULL,
  source_match_mode TEXT NOT NULL DEFAULT 'exact',
  source_endpoint_family TEXT NOT NULL,
  target_connection_id TEXT NOT NULL,
  target_supported_model_id TEXT NOT NULL,
  target_endpoint_family TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS juhe_business.account_connections (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  connection_preset_code TEXT NOT NULL,
  protocol_surface_code TEXT,
  base_url TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS juhe_business.account_endpoint_modes (
  connection_id TEXT NOT NULL,
  endpoint_mode TEXT NOT NULL,
  PRIMARY KEY (connection_id, endpoint_mode)
);
CREATE TABLE IF NOT EXISTS juhe_business.groups (
  id TEXT PRIMARY KEY,
  system_account_id TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  group_type TEXT,
  scheduling_policy_json TEXT
);
CREATE TABLE IF NOT EXISTS juhe_business.group_accounts (
  group_id TEXT NOT NULL,
  system_account_id TEXT NOT NULL,
  account_id TEXT NOT NULL,
  account_authorization_id TEXT,
  local_priority INTEGER NOT NULL DEFAULT 0,
  local_super_priority_enabled INTEGER NOT NULL DEFAULT 0,
  local_fallback_enabled INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS juhe_business.resource_authorizations (
  id TEXT PRIMARY KEY,
  resource_type TEXT NOT NULL,
  resource_id TEXT NOT NULL,
  grantee_system_account_id TEXT NOT NULL,
  resource_owner_system_account_id TEXT NOT NULL,
  status TEXT NOT NULL,
  expires_at TEXT,
  effective_source_type TEXT,
  effective_source_team_id TEXT
);
CREATE TABLE IF NOT EXISTS juhe_business.proxy_profiles (
  id TEXT PRIMARY KEY,
  enabled INTEGER NOT NULL DEFAULT 1,
  type TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '',
  port INTEGER NOT NULL DEFAULT 0,
  username TEXT,
  password_encrypted TEXT,
  pool_health_status TEXT NOT NULL DEFAULT 'healthy',
  pool_health_failure_streak INTEGER NOT NULL DEFAULT 0,
  pool_health_checked_at TEXT
);
CREATE TABLE IF NOT EXISTS juhe_business.proxy_pools (
  id TEXT PRIMARY KEY,
  system_account_id TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT,
  strategy TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS juhe_business.proxy_pool_members (
  pool_id TEXT NOT NULL,
  proxy_profile_id TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  weight INTEGER NOT NULL DEFAULT 1,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (pool_id, proxy_profile_id)
);
CREATE TABLE IF NOT EXISTS juhe_business.account_proxy_leases (
  account_id TEXT PRIMARY KEY,
  pool_id TEXT NOT NULL,
  proxy_profile_id TEXT NOT NULL,
  generation INTEGER NOT NULL DEFAULT 1,
  assignment_reason TEXT NOT NULL DEFAULT 'initial',
  assigned_at TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT ''
);
`

// loadWorkerConfigOrFatal 是配置装载的测试断言包装。
func loadWorkerConfigOrFatal(t *testing.T, env map[string]string) workerConfig {
	t.Helper()
	config, err := loadWorkerConfig(getenvFrom(env))
	if err != nil {
		t.Fatalf("loadWorkerConfig: %v", err)
	}
	return config
}

// assemblyTestLogger 是静默测试 logger。
func assemblyTestLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
