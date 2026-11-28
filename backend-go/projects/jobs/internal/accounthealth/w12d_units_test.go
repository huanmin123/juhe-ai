package accounthealth

import (
	"os"
	"strings"
	"testing"
	"time"
)

// w12d_units_test.go 补齐 w12d 波次的配置加载矩阵、凭据 envelope 解码臂、
// 显式探针 executor 早退臂与 PG direct input 的候选装配错误臂。全部为纯
// 单元路径，不触网；签名 request 文件输入臂已随 A02 退役删除。

// TestW12dLoadConfigNilGetenv 覆盖 getenv 注入为 nil 的分支：nil 等价
// os.Getenv，在完整 env 下正常通过（恒开终态，无 disabled 默认路径）。
func TestW12dLoadConfigNilGetenv(t *testing.T) {
	t.Setenv("JUHE_AI_POSTGRES_URL", "postgres://w12d.invalid/jobs")
	t.Setenv("JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL", "postgres://w12d.invalid/business")
	t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", "w12d-secret")
	config, err := LoadConfig(nil)
	if err != nil || config.Store.Mode != StorePostgres {
		t.Fatalf("nil getenv must behave like os.Getenv: %+v %v", config, err)
	}
}

// TestW12dLoadConfigFullPostgresMatrix 覆盖 postgres store + postgres direct
// input 的完整 happy path 与各显式 env 解析。
func TestW12dLoadConfigFullPostgresMatrix(t *testing.T) {
	set := func(t *testing.T, values map[string]string) {
		t.Helper()
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER", "go")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_INSTANCE_ID", "w12d-instance")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_STORE", "postgres")
		t.Setenv("JUHE_AI_POSTGRES_URL", "postgres://w12d/w12d")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", "w12d-secret")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE", "postgres")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL", "postgres://w12d/business")
		for name, value := range values {
			t.Setenv(name, value)
		}
	}
	base := map[string]string{}
	set(t, base)
	config, err := LoadConfig(os.Getenv)
	if err != nil {
		t.Fatalf("happy path: %v", err)
	}
	if config.Store.Mode != StorePostgres || config.InputSource != "postgres" {
		t.Fatalf("config=%+v", config)
	}
	if config.Store.PostgresMaxOpenConns != defaultPostgresPoolSize || config.DirectInputPostgresMaxIdleConns != defaultPostgresMaxIdleConns {
		t.Fatalf("pool defaults: %+v", config)
	}
	if config.InputTTL != defaultInputTTL || config.ScanInterval != defaultScanInterval || config.OwnerLease != defaultOwnerLease || config.ProbeTimeout != defaultProbeTimeout {
		t.Fatalf("duration defaults: %+v", config)
	}
	if config.MaxResponseBytes != defaultMaxResponseBytes || config.MaxConcurrency != defaultPostgresConcurrency {
		t.Fatalf("concurrency defaults: %+v", config)
	}
	if config.IOConcurrency != config.MaxConcurrency || config.DBConcurrency != defaultDBConcurrency || config.DBQueueSize != defaultDBQueueSize {
		t.Fatalf("worker defaults: %+v", config)
	}
	// 显式 env 值覆盖默认值并覆盖全部解析分支。
	set(t, map[string]string{
		"JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_MAX_IDLE_CONNS": "2",
		"JUHE_AI_ACCOUNT_HEALTH_INPUT_TTL_MS":                  "7200000",
		"JUHE_AI_ACCOUNT_HEALTH_SCAN_INTERVAL":                 "10s",
		"JUHE_AI_ACCOUNT_HEALTH_OWNER_LEASE":                   "60s",
		"JUHE_AI_ACCOUNT_HEALTH_PROBE_TIMEOUT":                 "5s",
		"JUHE_AI_ACCOUNT_HEALTH_MAX_RESPONSE_BYTES":            "4096",
		"JUHE_AI_ACCOUNT_HEALTH_MAX_CONCURRENCY":               "16",
		"JUHE_AI_ACCOUNT_HEALTH_DB_QUEUE_SIZE":                 "64",
		"JUHE_AI_ACCOUNT_HEALTH_DIRECT_INPUT_LIMIT":            "32",
	})
	config, err = LoadConfig(os.Getenv)
	if err != nil {
		t.Fatalf("explicit env: %v", err)
	}
	// 清理批次 C4（2026-09-30）：连接池/IO/DB 并发 env 已收编常量。
	if config.Store.PostgresMaxOpenConns != defaultPostgresPoolSize || config.Store.PostgresMaxIdleConns != defaultPostgresMaxIdleConns || config.DirectInputPostgresMaxOpenConns != defaultPostgresPoolSize || config.DirectInputPostgresMaxIdleConns != defaultPostgresMaxIdleConns {
		t.Fatalf("explicit pool: %+v", config)
	}
	if config.InputTTL != 2*time.Hour || config.ScanInterval != 10*time.Second || config.OwnerLease != time.Minute || config.ProbeTimeout != 5*time.Second {
		t.Fatalf("explicit durations: %+v", config)
	}
	if config.MaxResponseBytes != 4096 || config.MaxConcurrency != 16 || config.IOConcurrency != config.MaxConcurrency || config.DBConcurrency != defaultDBConcurrency || config.DBQueueSize != 64 || config.DirectInputLimit != 32 {
		t.Fatalf("explicit workers: %+v", config)
	}
}

// TestW12dLoadConfigErrorMatrix 覆盖配置校验的拒绝分支。
func TestW12dLoadConfigErrorMatrix(t *testing.T) {
	base := func(t *testing.T) {
		t.Helper()
		t.Setenv("JUHE_AI_SECRET", "")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER", "go")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_INSTANCE_ID", "w12d-instance")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_STORE", "postgres")
		t.Setenv("JUHE_AI_POSTGRES_URL", "postgres://w12d/w12d")
		// D12：InputSource 恒 postgres 直读（INPUT_POSTGRES_URL 必填）。
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL", "postgres://w12d/business")
		t.Setenv("JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET", "w12d-secret")
	}
	cases := []struct {
		name string
		env  map[string]string
		frag string
	}{
		{"owner not go", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER": "node"}, "JOBS_OWNER"},
		{"missing input pg url", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL": ""}, "INPUT_POSTGRES_URL"},
		// 「sqlite missing path」「missing input dir」「missing signing key」三个
		// 失败臂已删除；其中目录/签名键随 A02 文件输入通道退役，配置项不再
		// 读取，也不再属于装载失败条件。
		{"postgres missing url", map[string]string{"JUHE_AI_POSTGRES_URL": ""}, "POSTGRES_URL"},
		{"missing input pg url", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE": "postgres", "JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL": ""}, "INPUT_POSTGRES_URL"},
		{"production missing credential secret", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET": "", "NODE_ENV": "production"}, "CREDENTIAL_SECRET"},
		{"input ttl below min", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_INPUT_TTL_MS": "1"}, "必须在"},
		{"input ttl above max", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_INPUT_TTL_MS": "999999999999"}, "必须在"},
		{"scan interval invalid", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_SCAN_INTERVAL": "1s"}, "duration"},
		{"owner lease invalid", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_OWNER_LEASE": "1s"}, "duration"},
		{"lease below timeout", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_OWNER_LEASE": "15s", "JUHE_AI_ACCOUNT_HEALTH_PROBE_TIMEOUT": "60s"}, "必须大于"},
		{"max response invalid", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_MAX_RESPONSE_BYTES": "0"}, "必须在"},
		{"concurrency below min", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_MAX_CONCURRENCY": "0"}, "必须在"},
		{"db queue invalid", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_DB_QUEUE_SIZE": "99999"}, "必须在"},
		{"direct input limit invalid", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_DIRECT_INPUT_LIMIT": "99999"}, "必须在"},
		{"direct input limit zero", map[string]string{"JUHE_AI_ACCOUNT_HEALTH_DIRECT_INPUT_LIMIT": "0"}, "必须在"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base(t)
			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			if _, err := LoadConfig(os.Getenv); err == nil || !strings.Contains(err.Error(), tc.frag) {
				t.Fatalf("err=%v want frag=%q", err, tc.frag)
			}
		})
	}
}
