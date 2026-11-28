import assert from 'node:assert/strict'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const repoRoot = resolve(fileURLToPath(new URL('../..', import.meta.url)))
// X02：backend/ 已归档，启动器回归的隔离沙盒改用系统临时目录。
const launcherPath = join(repoRoot, 'scripts', 'start-go-project.mjs')
const launcherSource = readFileSync(launcherPath, 'utf8')
const powershellSource = readFileSync(join(repoRoot, 'deploy', 'start.ps1'), 'utf8')
const shellSource = readFileSync(join(repoRoot, 'deploy', 'start.sh'), 'utf8')

for (const source of [powershellSource, shellSource]) {
  assert.match(source, /juhe-ai-gateway/u, 'release startup must run Go gateway')
  assert.match(source, /juhe-ai-jobs/u, 'release startup must run Go jobs')
  assert.doesNotMatch(source, /start-go-project\.mjs/u, 'release startup must not depend on the retired Node launcher')
  assert.doesNotMatch(source, /juhe-ai-go-sidecar/u, 'release startup must not retain the deleted monolithic binary')
}
assert.match(powershellSource, /Start-Process -FilePath \$binaryPath/u, 'Windows release startup must launch Go directly')
assert.match(shellSource, /nohup "\$binary"/u, 'Unix release startup must launch Go directly')
for (const source of [powershellSource, shellSource]) {
  assert.match(source, /JUHE_AI_ENV_FILE/u, 'release startup must honor the documented env overlay')
  assert.match(source, /\.env\.capacity/u, 'release startup must honor the documented capacity env file')
}

assert.match(launcherSource, /gateway\|jobs/u, 'launcher must accept only declared Go projects')
assertLauncherStartsWithoutProjectIdentity()
assertLauncherRejectsJ1WithoutGoOwner()
assertLauncherLeavesJ1IdentityToGoDefaults()
assertLauncherDropsRetiredJ2StoreAndForwardsPgUrl()
assertLauncherForwardsProjectScopedPaths()
assertLauncherForwardsGatewayOwnershipGates()
assertLauncherForwardsGatewayJobsOrigins()
assertLauncherForwardsGatewayRuntimeConfig()
assertLauncherForwardsJ2PathsAndOwner()
assertLauncherDropsRetiredMonitoringEnv()
assertReleaseScriptsCreateGoOnlyBackendRoot()

console.log('release Go project launcher regression passed')

// 2026-10-24/25 存储形态收口：PostgreSQL + Redis 唯一形态，运行模式四开关、
// SQLite 路径/分片族与 store 选择族 env 全部退役——launcher 对显式残留值必须
// 按拒转清单 drop，零注入启动仍成功。
function assertLauncherStartsWithoutProjectIdentity() {
  const result = runLauncher('jobs', {
    JUHE_AI_DATA_DIR: './zero-config-data',
    JUHE_AI_JOBS_STATS_ENABLED: 'false',
    JUHE_AI_JOBS_PROBE_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_CHAT_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_DATA_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_RECORD_MAINTENANCE_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_EXPIRED_ACCOUNT_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_API_KEY_RETRY_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_ACCOUNT_RETRY_ENABLED: 'false'
  })
  try {
    assert.equal(result.status, 0, `jobs launcher must start without owner identity env: ${result.output}`)
    assert.equal(result.childEnvironment.JUHE_AI_DATA_DIR, './zero-config-data',
      'JUHE_AI_DATA_DIR must be forwarded to the jobs child')
    assert.equal(result.childEnvironment.JUHE_AI_RUNTIME_LOG_INSTANCE_ID, undefined,
      'the launcher must not inject F1 instance identity (Go defaults to the hostname)')
    assert.equal(result.childEnvironment.JUHE_AI_TABLE_MONITOR_INSTANCE_ID, undefined,
      'the retired F2 table monitor env family must not be forwarded (2026-10-14 monitoring rework)')
    for (const name of [
      'JUHE_AI_JOBS_STATS_ENABLED', 'JUHE_AI_JOBS_OAUTH_ENABLED', 'JUHE_AI_JOBS_TASK_RUNS_ENABLED',
      'JUHE_AI_JOBS_USAGE_WRITER_ENABLED', 'JUHE_AI_JOBS_BALANCE_DETECT_ENABLED',
      'JUHE_AI_JOBS_RETENTION_ENABLED', 'JUHE_AI_JOBS_PROBE_ENABLED',
      'JUHE_AI_JOBS_RETENTION_CHAT_ENABLED', 'JUHE_AI_JOBS_RETENTION_DATA_ENABLED',
      'JUHE_AI_JOBS_RETENTION_RECORD_MAINTENANCE_ENABLED', 'JUHE_AI_JOBS_RETENTION_EXPIRED_ACCOUNT_ENABLED',
      'JUHE_AI_JOBS_RETENTION_API_KEY_RETRY_ENABLED', 'JUHE_AI_JOBS_RETENTION_ACCOUNT_RETRY_ENABLED'
    ]) {
      assert.equal(result.childEnvironment[name], undefined,
        `the removed job family switch ${name} must not be forwarded to the jobs child`)
    }
  } finally {
    result.cleanup()
  }
}

function assertLauncherRejectsJ1WithoutGoOwner() {
  const result = runLauncher('jobs', {
    // 2026-09-19 起 J1 无 ENABLED 开关、强制常开：INSTANCE_ID 等身份项缺省由
    // Go 派生，但显式非 go 的 owner 声明仍须拒绝。
    JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER: 'node'
  })
  try {
    assert.notEqual(result.status, 0, 'J1 Go process must reject a Node owner declaration')
    assert.match(result.output, /JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER=go/u)
  } finally {
    result.cleanup()
  }
}

// 2026-10-24/25 存储收口：J1 的 INSTANCE_ID 缺省主机名、CREDENTIAL_SECRET
// 缺省取 JUHE_AI_SECRET、输入源恒 PG 直读——launcher 不注入、不硬校验，缺省
// 启动必须成功；已退役的 J1 STORE/DATABASE_PATH/INPUT_SOURCE 即使显式注入也
// 必须被 drop。签名文件输入通道（输入目录/签名键/密钥 ID）已随 A02 退役，
// 其回归断言见 assertLauncherForwardsProjectScopedPaths。
function assertLauncherLeavesJ1IdentityToGoDefaults() {
  const result = runLauncher('jobs', {
    JUHE_AI_ACCOUNT_HEALTH_STORE: 'sqlite',
    JUHE_AI_ACCOUNT_HEALTH_DATABASE_PATH: './data/account-health.sqlite3',
    JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE: 'sqlite'
  })
  try {
    assert.equal(result.status, 0, `J1 must start without launcher-provided identity env: ${result.output}`)
    for (const name of [
      'JUHE_AI_ACCOUNT_HEALTH_INSTANCE_ID',
      'JUHE_AI_ACCOUNT_HEALTH_CREDENTIAL_SECRET',
      // 2026-10-24/25 存储收口：J1 store 选择族与 sqlite 路径族退役，注入值不得进入子进程。
      'JUHE_AI_ACCOUNT_HEALTH_STORE',
      'JUHE_AI_ACCOUNT_HEALTH_DATABASE_PATH',
      'JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE'
    ]) {
      assert.equal(result.childEnvironment[name], undefined,
        `the launcher must not forward ${name} (retired or Go-derived when unset)`)
    }
  } finally {
    result.cleanup()
  }
}

function assertLauncherForwardsProjectScopedPaths() {
  const jobs = runLauncher('jobs', {
    // 2026-09-19 零配置收口：J1 显式输入面配置原样透传；2026-10-25 起 J1 输入
    // 源恒 PG 直读，POSTGRES_URL 为存储面透传样例。2026-11-28 A02：签名文件
    // 输入通道退役，目录/签名键/密钥 ID 即使显式注入也必须被 drop。
    JUHE_AI_ACCOUNT_HEALTH_INPUT_DIRECTORY: './data/account-health-inputs',
    JUHE_AI_ACCOUNT_HEALTH_INPUT_SIGNING_KEY: Buffer.alloc(32, 17).toString('base64url'),
    JUHE_AI_ACCOUNT_HEALTH_INPUT_SIGNING_KEY_ID: 'retired-key-id',
    JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL: 'postgres://j1-direct-input',
    // J1/worker 强制常开后无 ENABLED 开关：以下历史开关残留必须被 launcher
    // 显式 drop，不得进入 jobs 子进程（开关移除回归注入）。
    JUHE_AI_ACCOUNT_HEALTH_ENABLED: 'true',
    JUHE_AI_JOBS_WORKER_ENABLED: 'false',
    JUHE_AI_JOBS_STATS_ENABLED: 'false',
    JUHE_AI_JOBS_OAUTH_ENABLED: 'false',
    JUHE_AI_JOBS_TASK_RUNS_ENABLED: 'false',
    JUHE_AI_JOBS_USAGE_WRITER_ENABLED: 'false',
    JUHE_AI_JOBS_BALANCE_DETECT_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_CHAT_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_DATA_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_RECORD_MAINTENANCE_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_EXPIRED_ACCOUNT_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_API_KEY_RETRY_ENABLED: 'false',
    JUHE_AI_JOBS_RETENTION_ACCOUNT_RETRY_ENABLED: 'false',
    JUHE_AI_JOBS_PROBE_ENABLED: 'false',
    JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER: 'go'
  }, [
    // 2026-10-24/25 存储收口回归注入：历史 .env 残留的模式开关与 SQLite 路径/
    // 分片/store 族必须被 launcher 拒转，不得进入 jobs 子进程。
    'JUHE_AI_DATABASE_DRIVER=sqlite',
    'JUHE_AI_RUNTIME_MODE=standalone',
    'JUHE_AI_RUNTIME_LOG_STORE=postgres',
    'JUHE_AI_RUNTIME_LOG_DATABASE_PATH=./data/runtime-log.sqlite3',
    'JUHE_AI_USAGE_SHARD_COUNT=16',
    'JUHE_AI_DATA_DIR=./data',
    // 2026-10-14 监控改造回归注入：历史 .env 残留的 F2 表监控 env 必须被
    // launcher 按前缀显式 drop，不得进入 jobs 子进程。
    'JUHE_AI_TABLE_MONITOR_DATABASE_PATH=./data/table-monitor.sqlite3'
  ].join('\n'))
  const gateway = runLauncher('gateway', {
    JUHE_AI_AUDIT_LOG_INSTANCE_ID: 'f3-owner',
    JUHE_AI_OPERATION_LOG_INSTANCE_ID: 'f4-owner'
  }, [
    'JUHE_AI_DATA_DIR=./data',
    // 仍在役的 F3/F4 路径类显式配置原样透传。
    'JUHE_AI_AUDIT_LOG_BLOB_DIRECTORY=./data/audit-payload-blobs',
    'JUHE_AI_AUDIT_LOG_HOT_SEARCH_DIRECTORY=./data/audit-hot-search',
    // 存储收口回归注入：sqlite 路径族与 store 选择族残留必须被拒转。
    'JUHE_AI_DATABASE_DRIVER=sqlite',
    'JUHE_AI_RUNTIME_LOG_DATABASE_PATH=./data/runtime-log.sqlite3',
    'JUHE_AI_AUDIT_LOG_STORE=sqlite',
    'JUHE_AI_AUDIT_LOG_DATABASE_PATH=./data/audit-log.sqlite3',
    'JUHE_AI_OPERATION_LOG_STORE=postgres',
    'JUHE_AI_OPERATION_LOG_DATABASE_PATH=./data/operation-log.sqlite3',
    // 2026-10-14 监控改造回归注入：历史 .env 残留的 F2 表监控 env 必须被
    // launcher 按前缀显式 drop，不得进入 gateway 子进程。
    'JUHE_AI_TABLE_MONITOR_DATABASE_PATH=./data/table-monitor.sqlite3'
  ].join('\n'))
  try {
    assert.equal(jobs.status, 0, `jobs launcher failed: ${jobs.output}`)
    // 2026-10-24/25 存储收口：模式开关、sqlite 路径族与 store 选择族拒转。
    for (const name of [
      'JUHE_AI_DATABASE_DRIVER', 'JUHE_AI_RUNTIME_MODE', 'JUHE_AI_RUNTIME_LOG_STORE',
      'JUHE_AI_RUNTIME_LOG_DATABASE_PATH', 'JUHE_AI_USAGE_SHARD_COUNT'
    ]) {
      assert.equal(jobs.childEnvironment[name], undefined,
        `the retired sqlite-mode env ${name} must not be forwarded to the jobs child`)
    }
    assert.equal(jobs.childEnvironment.JUHE_AI_TABLE_MONITOR_DATABASE_PATH, undefined,
      'the retired JUHE_AI_TABLE_MONITOR_DATABASE_PATH must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_HEALTH_INPUT_DIRECTORY, undefined,
      'the retired J1 signed-file input directory must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_HEALTH_INPUT_SIGNING_KEY, undefined,
      'the retired J1 signed-file input signing key must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_HEALTH_INPUT_SIGNING_KEY_ID, undefined,
      'the retired J1 signed-file input key ID must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL, 'postgres://j1-direct-input')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_HEALTH_JOBS_OWNER, 'go')
    assert.equal(jobs.childEnvironment.JUHE_AI_JOBS_HEALTH_LISTEN_ADDRESS, '127.0.0.1:3305')
    assert.equal(jobs.childEnvironment.JUHE_AI_DATA_DIR, './data', 'JUHE_AI_DATA_DIR must be forwarded to the jobs child')
    // 开关移除回归：历史 ENABLED/worker 总开关与 7 个任务族开关、6 个 retention
    // 子开关残留不得进入 jobs 子进程（任务族 2026-09-19 起强制常开）。
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_HEALTH_ENABLED, undefined,
      'the removed J1 ENABLED switch must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_JOBS_WORKER_ENABLED, undefined,
      'the removed worker master switch must not be forwarded to the jobs child')
    for (const name of [
      'JUHE_AI_JOBS_STATS_ENABLED', 'JUHE_AI_JOBS_OAUTH_ENABLED', 'JUHE_AI_JOBS_TASK_RUNS_ENABLED',
      'JUHE_AI_JOBS_USAGE_WRITER_ENABLED', 'JUHE_AI_JOBS_BALANCE_DETECT_ENABLED',
      'JUHE_AI_JOBS_RETENTION_ENABLED', 'JUHE_AI_JOBS_PROBE_ENABLED',
      'JUHE_AI_JOBS_RETENTION_CHAT_ENABLED', 'JUHE_AI_JOBS_RETENTION_DATA_ENABLED',
      'JUHE_AI_JOBS_RETENTION_RECORD_MAINTENANCE_ENABLED', 'JUHE_AI_JOBS_RETENTION_EXPIRED_ACCOUNT_ENABLED',
      'JUHE_AI_JOBS_RETENTION_API_KEY_RETRY_ENABLED', 'JUHE_AI_JOBS_RETENTION_ACCOUNT_RETRY_ENABLED'
    ]) {
      assert.equal(jobs.childEnvironment[name], undefined,
        `the removed job family switch ${name} must not be forwarded to the jobs child`)
    }
    assert.equal(gateway.status, 0, `gateway launcher failed: ${gateway.output}`)
    // 仍在役的 F3/F4 路径类配置原样透传。
    assert.equal(gateway.childEnvironment.JUHE_AI_AUDIT_LOG_BLOB_DIRECTORY, './data/audit-payload-blobs')
    assert.equal(gateway.childEnvironment.JUHE_AI_AUDIT_LOG_HOT_SEARCH_DIRECTORY, './data/audit-hot-search')
    // 存储收口：sqlite 路径族与 store 选择族拒转。
    for (const name of [
      'JUHE_AI_DATABASE_DRIVER', 'JUHE_AI_RUNTIME_LOG_DATABASE_PATH',
      'JUHE_AI_AUDIT_LOG_STORE', 'JUHE_AI_AUDIT_LOG_DATABASE_PATH',
      'JUHE_AI_OPERATION_LOG_STORE', 'JUHE_AI_OPERATION_LOG_DATABASE_PATH'
    ]) {
      assert.equal(gateway.childEnvironment[name], undefined,
        `the retired sqlite-mode env ${name} must not be forwarded to the gateway child`)
    }
    assert.equal(gateway.childEnvironment.JUHE_AI_TABLE_MONITOR_DATABASE_PATH, undefined,
      'the retired JUHE_AI_TABLE_MONITOR_DATABASE_PATH must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_GATEWAY_HEALTH_LISTEN_ADDRESS, '127.0.0.1:3306')
    // 去跨进程战役第四刀：loopback input listen 地址随 F3/F4 监听器删除，
    // launcher 不得再生成或转发该 env。
    assert.equal(gateway.childEnvironment.JUHE_AI_OPERATION_LOG_INPUT_LISTEN_ADDRESS, undefined,
      'the removed F4 input listen address must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_AUDIT_LOG_INPUT_LISTEN_ADDRESS, undefined,
      'the removed F3 input listen address must not be forwarded to the gateway child')
  } finally {
    jobs.cleanup()
    gateway.cleanup()
  }
}

function assertLauncherForwardsGatewayOwnershipGates() {
  const gateway = runLauncher('gateway', {
    JUHE_AI_AUDIT_LOG_INSTANCE_ID: 'f3-owner',
    JUHE_AI_OPERATION_LOG_INSTANCE_ID: 'f4-owner'
  }, [
    // 2026-09-30 Node→Go 切流门禁 env 家族与 2026-11 删除的
    // JUHE_AI_BUSINESS_POSTGRES_URL 均已退役：显式残留必须被 drop。
    'JUHE_AI_BUSINESS_POSTGRES_URL=postgres://business-owner',
    'JUHE_AI_BUSINESS_OWNER=gateway',
    'JUHE_AI_BUSINESS_HANDOFF_CONFIRMED=true',
    'JUHE_AI_BUSINESS_NODE_WRITER_STOPPED=true',
    'JUHE_AI_BUSINESS_SCHEMA_READY=true',
    'JUHE_AI_BUSINESS_OWNER_EPOCH=epoch-launcher-regression',
    'JUHE_AI_BUSINESS_CUTOVER_EVIDENCE_PATH=./data/cutover-evidence.json',
    'JUHE_AI_BUSINESS_DATABASE_PATH=./data/business.sqlite3',
    // 2026-09-21 起 SYSTEM_API/CHAIN 功能开关移除：显式残留值必须被剥离，
    // 不进入子进程（开关清零后子进程恒开，不存在可开关假象）。
    'JUHE_AI_GATEWAY_SYSTEM_API_ENABLED=true',
    'JUHE_AI_GATEWAY_CHAIN_ENABLED=true'
  ].join('\n'))
  try {
    assert.equal(gateway.status, 0, `gateway ownership-gate launcher failed: ${gateway.output}`)
    assert.equal(gateway.childEnvironment.JUHE_AI_BUSINESS_POSTGRES_URL, undefined,
      'the retired JUHE_AI_BUSINESS_POSTGRES_URL must not be forwarded to the gateway child')
    for (const name of [
      'JUHE_AI_BUSINESS_OWNER', 'JUHE_AI_BUSINESS_HANDOFF_CONFIRMED',
      'JUHE_AI_BUSINESS_NODE_WRITER_STOPPED', 'JUHE_AI_BUSINESS_SCHEMA_READY',
      'JUHE_AI_BUSINESS_OWNER_EPOCH', 'JUHE_AI_BUSINESS_CUTOVER_EVIDENCE_PATH',
      'JUHE_AI_BUSINESS_DATABASE_PATH'
    ]) {
      assert.equal(gateway.childEnvironment[name], undefined,
        `the retired cutover-gate env ${name} must not be forwarded to the gateway child`)
    }
    assert.equal(gateway.childEnvironment.JUHE_AI_GATEWAY_SYSTEM_API_ENABLED, undefined,
      '已移除的 SYSTEM_API 开关残留值必须被 launcher 剥离')
    assert.equal(gateway.childEnvironment.JUHE_AI_GATEWAY_CHAIN_ENABLED, undefined,
      '已移除的 CHAIN 开关残留值必须被 launcher 剥离')
  } finally {
    gateway.cleanup()
  }
}

function assertLauncherForwardsGatewayJobsOrigins() {
  const gateway = runLauncher('gateway', {
    JUHE_AI_AUDIT_LOG_INSTANCE_ID: 'f3-owner',
    JUHE_AI_OPERATION_LOG_INSTANCE_ID: 'f4-owner'
  }, [
    // 2026-10-24/25 存储收口回归注入：模式开关残留必须被拒转。
    'JUHE_AI_DATABASE_DRIVER=sqlite',
    // 2026-10-14 监控改造回归注入：历史 .env 残留的 gometrics env 必须被
    // launcher 按前缀显式 drop，不得进入 gateway 子进程。
    'JUHE_AI_GO_RUNTIME_METRICS_STORE=sqlite',
    'JUHE_AI_GO_RUNTIME_METRICS_DATABASE_PATH=./data/go-runtime-metrics.sqlite3',
    // 去跨进程战役第二刀：健康检查派发改走 DB outbox，launcher 不得再转发
    // 已删除的 JUHE_AI_JOBS_INTERNAL_URL（该 env 进入 gateway 子进程即为缺陷）。
    'JUHE_AI_JOBS_INTERNAL_URL=http://127.0.0.1:4306',
    // 去跨进程战役第三刀：gateway 进程内自采样并直查共享 trend 库，跨进程
    // metrics URL 已删除，launcher 不得再转发（该 env 进入 gateway 子进程
    // 即为缺陷）。
    'JUHE_AI_GO_RUNTIME_METRICS_URL=http://127.0.0.1:4305',
    // 去跨进程战役第四刀：F3/F4 loopback ingest 监听器（3303/3304）与 J2
    // 手动桥已删除，历史 input env 进入子进程即为缺陷。
    'JUHE_AI_AUDIT_LOG_INPUT_LISTEN_ADDRESS=127.0.0.1:3303',
    'JUHE_AI_AUDIT_LOG_INPUT_SECRET=release-audit-input-secret-with-32-bytes',
    'JUHE_AI_AUDIT_LOG_INPUT_URL=http://127.0.0.1:3303',
    'JUHE_AI_OPERATION_LOG_INPUT_LISTEN_ADDRESS=127.0.0.1:3304',
    'JUHE_AI_OPERATION_LOG_INPUT_SECRET=release-operation-input-secret-32-bytes',
    'JUHE_AI_OPERATION_LOG_INPUT_URL=http://127.0.0.1:3304'
  ].join('\n'))
  try {
    assert.equal(gateway.status, 0, `gateway jobs-origin launcher failed: ${gateway.output}`)
    // 2026-10-24/25 存储收口：模式开关退役，残留值拒转。
    assert.equal(gateway.childEnvironment.JUHE_AI_DATABASE_DRIVER, undefined,
      'the retired JUHE_AI_DATABASE_DRIVER must not be forwarded to the gateway child')
    // 2026-10-14 监控改造：gometrics 两家族整体退役，残留值按前缀 drop。
    assert.equal(gateway.childEnvironment.JUHE_AI_GO_RUNTIME_METRICS_STORE, undefined,
      'the retired JUHE_AI_GO_RUNTIME_METRICS_STORE must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_GO_RUNTIME_METRICS_DATABASE_PATH, undefined,
      'the retired JUHE_AI_GO_RUNTIME_METRICS_DATABASE_PATH must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_GO_RUNTIME_METRICS_URL, undefined,
      'the removed JUHE_AI_GO_RUNTIME_METRICS_URL must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_JOBS_INTERNAL_URL, undefined,
      'the removed JUHE_AI_JOBS_INTERNAL_URL must not be forwarded to the gateway child')
    for (const name of [
      'JUHE_AI_AUDIT_LOG_INPUT_LISTEN_ADDRESS', 'JUHE_AI_AUDIT_LOG_INPUT_SECRET', 'JUHE_AI_AUDIT_LOG_INPUT_URL',
      'JUHE_AI_OPERATION_LOG_INPUT_LISTEN_ADDRESS', 'JUHE_AI_OPERATION_LOG_INPUT_SECRET', 'JUHE_AI_OPERATION_LOG_INPUT_URL'
    ]) {
      assert.equal(gateway.childEnvironment[name], undefined,
        `the removed F3/F4 loopback input env ${name} must not be forwarded to the gateway child`)
    }
  } finally {
    gateway.cleanup()
  }
}

function assertLauncherForwardsGatewayRuntimeConfig() {
  const gateway = runLauncher('gateway', {
    JUHE_AI_AUDIT_LOG_INSTANCE_ID: 'f3-owner',
    JUHE_AI_OPERATION_LOG_INSTANCE_ID: 'f4-owner'
  }, [
    'JUHE_AI_HOST=127.0.0.1',
    'JUHE_AI_PORT=4300',
    'JUHE_AI_COOKIE_SECURE=true',
    'JUHE_AI_COOKIE_SAME_SITE=strict',
    // 2026-10-24/25 存储收口回归注入：运行态/缓存 driver 开关已退役，显式
    // 残留必须被拒转；Redis 连接串仍在役并原样透传。
    'JUHE_AI_DATABASE_DRIVER=sqlite',
    'JUHE_AI_CACHE_DRIVER=memory',
    'JUHE_AI_RUNTIME_STATE_DRIVER=redis',
    'JUHE_AI_REDIS_URL=redis://state.example.test:6379',
    'JUHE_AI_REDIS_MODE=cluster',
    'JUHE_AI_UNLISTED_FUTURE_GATEWAY_SETTING=kept'
  ].join('\n'))
  try {
    assert.equal(gateway.status, 0, `gateway runtime-config launcher failed: ${gateway.output}`)
    assert.equal(gateway.childEnvironment.JUHE_AI_HOST, '127.0.0.1')
    assert.equal(gateway.childEnvironment.JUHE_AI_PORT, '4300')
    assert.equal(gateway.childEnvironment.JUHE_AI_COOKIE_SECURE, 'true')
    assert.equal(gateway.childEnvironment.JUHE_AI_COOKIE_SAME_SITE, undefined,
      'the retired JUHE_AI_COOKIE_SAME_SITE must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_DATABASE_DRIVER, undefined,
      'the retired JUHE_AI_DATABASE_DRIVER must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_CACHE_DRIVER, undefined,
      'the retired JUHE_AI_CACHE_DRIVER must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_RUNTIME_STATE_DRIVER, undefined,
      'the retired JUHE_AI_RUNTIME_STATE_DRIVER must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_REDIS_URL, 'redis://state.example.test:6379')
    assert.equal(gateway.childEnvironment.JUHE_AI_REDIS_MODE, 'cluster')
    assert.equal(gateway.childEnvironment.JUHE_AI_REDIS_STATE_URL, undefined,
      'the retired JUHE_AI_REDIS_STATE_URL must not be forwarded to the gateway child')
    assert.equal(gateway.childEnvironment.JUHE_AI_UNLISTED_FUTURE_GATEWAY_SETTING, 'kept')
    // 2026-09-19 零配置语义：SYSTEM_API/CHAIN 开关缺省 true，由 Go 侧解析；
    // launcher 未配置时不得注入。
    assert.equal(gateway.childEnvironment.JUHE_AI_GATEWAY_SYSTEM_API_ENABLED, undefined,
      'the launcher must not inject the gateway system API switch (Go defaults it to true)')
    assert.equal(gateway.childEnvironment.JUHE_AI_GATEWAY_CHAIN_ENABLED, undefined,
      'the launcher must not inject the gateway chain switch (Go defaults it to true)')
  } finally {
    gateway.cleanup()
  }
}

function assertReleaseScriptsCreateGoOnlyBackendRoot() {
  assert.match(
    shellSource,
    /mkdir -p backend\r?\nif \[ ! -f backend\/\.env \]; then/u,
    'Unix go-only startup must create the omitted backend root before writing backend/.env'
  )
  assert.match(
    powershellSource,
    /New-Item -ItemType Directory -Force 'backend' \| Out-Null\r?\nif \(-not \(Test-Path -LiteralPath 'backend\/\.env'\)\)/u,
    'Windows go-only startup must create the omitted backend root before writing backend/.env'
  )
}

function assertLauncherForwardsJ2PathsAndOwner() {
  const jobs = runLauncher('jobs', {
    // 2026-09-19 零配置收口：J2 显式配置原样透传（2026-09-21 起 ENABLED 开关
    // 移除，家族由 PG 连接串激活；2026-10-25 起 STORE 选择族退役、恒 PG）。
    JUHE_AI_ACCOUNT_BALANCE_JOBS_OWNER: 'go',
    JUHE_AI_ACCOUNT_BALANCE_OWNER_ID: 'j2-owner',
    JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL: 'postgres://j2-store',
    JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL: 'postgres://j2-input',
    JUHE_AI_ACCOUNT_BALANCE_CREDENTIAL_SECRET: 'j2-credential-secret',
    // J2 手动触发端点仍在役：该密钥必须到达 jobs 子进程（2026-11 修复
    // launcher 误把在役密钥列入拒转清单的缺陷）。
    JUHE_AI_ACCOUNT_BALANCE_JOBS_HTTP_SECRET: 'j2-manual-bridge-secret-0123456789',
    JUHE_AI_ACCOUNT_BALANCE_RECOVERY_BATCH_SIZE: '3',
    JUHE_AI_ACCOUNT_BALANCE_CYCLE_BUDGET: '40s'
  }, [
    // 2026-10-24/25 存储收口回归注入：J2 store 选择族与 sqlite 路径族残留必须
    // 被拒转，不得进入 jobs 子进程。
    'JUHE_AI_ACCOUNT_BALANCE_STORE=sqlite',
    'JUHE_AI_ACCOUNT_BALANCE_DATABASE_PATH=./data/account-balance.sqlite3',
    'JUHE_AI_DATABASE_DRIVER=sqlite',
    'JUHE_AI_RUNTIME_LOG_DATABASE_PATH=./data/runtime-log.sqlite3',
    'JUHE_AI_TABLE_MONITOR_DATABASE_PATH=./data/table-monitor.sqlite3'
  ].join('\n'))
  try {
    assert.equal(jobs.status, 0, `J2 jobs launcher failed: ${jobs.output}`)
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_JOBS_OWNER, 'go')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_OWNER_ID, 'j2-owner')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL, undefined,
      'the retired J2 store URL must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL, undefined,
      'the retired J2 input URL must not be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_JOBS_HTTP_SECRET, 'j2-manual-bridge-secret-0123456789',
      'the in-service J2 manual bridge secret must be forwarded to the jobs child')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_RECOVERY_BATCH_SIZE, '3')
    assert.equal(jobs.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_CYCLE_BUDGET, '40s')
    for (const name of [
      'JUHE_AI_ACCOUNT_BALANCE_STORE', 'JUHE_AI_ACCOUNT_BALANCE_DATABASE_PATH',
      'JUHE_AI_DATABASE_DRIVER', 'JUHE_AI_RUNTIME_LOG_DATABASE_PATH',
      'JUHE_AI_TABLE_MONITOR_DATABASE_PATH'
    ]) {
      assert.equal(jobs.childEnvironment[name], undefined,
        `the retired env ${name} must not be forwarded to the jobs child`)
    }
  } finally {
    jobs.cleanup()
  }
}

function assertLauncherDropsRetiredMonitoringEnv() {
  // 2026-10-14 监控改造：gometrics 采样链与 F2 表监控组件整体删除，
  // JUHE_AI_GO_RUNTIME_METRICS_* / JUHE_AI_TABLE_MONITOR_* 两家族 env 全部
  // 退役——进程环境与 .env 残留值必须按前缀 drop，launcher 启动仍成功。
  const jobs = runLauncher('jobs', {
    JUHE_AI_GO_RUNTIME_METRICS_STORE: 'sqlite',
    JUHE_AI_GO_RUNTIME_METRICS_DATABASE_PATH: './data/go-runtime-metrics.sqlite3',
    JUHE_AI_GO_RUNTIME_METRICS_INTERVAL: '15s',
    JUHE_AI_GO_RUNTIME_METRICS_RETENTION_DAYS: '30',
    JUHE_AI_GO_RUNTIME_METRICS_SERVICE: 'juhe-ai'
    // 2026-09-27 起 JUHE_AI_GO_RUNTIME_METRICS_ROLE 删除：role 由进程身份固定
    // （gateway/gateway、jobs/jobs），launcher 不注入、不转发该 env。
  }, [
    // 2026-10-24/25 存储收口回归注入：模式开关与 store 选择族残留必须被拒转；
    // 2026-11-09 F1 下架后 JUHE_AI_RUNTIME_LOG_* 全族同样拒转。
    'JUHE_AI_DATABASE_DRIVER=postgres',
    'JUHE_AI_RUNTIME_LOG_STORE=postgres',
    'JUHE_AI_TABLE_MONITOR_STORE=postgres',
    'JUHE_AI_RUNTIME_LOG_POSTGRES_URL=postgres://runtime-log',
    'JUHE_AI_TABLE_MONITOR_POSTGRES_URL=postgres://table-monitor'
  ].join('\n'))
  try {
    assert.equal(jobs.status, 0, `retired monitoring env launcher failed: ${jobs.output}`)
    for (const name of [
      'JUHE_AI_GO_RUNTIME_METRICS_STORE',
      'JUHE_AI_GO_RUNTIME_METRICS_DATABASE_PATH',
      'JUHE_AI_GO_RUNTIME_METRICS_INTERVAL',
      'JUHE_AI_GO_RUNTIME_METRICS_RETENTION_DAYS',
      'JUHE_AI_GO_RUNTIME_METRICS_SERVICE',
      'JUHE_AI_GO_RUNTIME_METRICS_ROLE',
      'JUHE_AI_TABLE_MONITOR_STORE',
      'JUHE_AI_TABLE_MONITOR_POSTGRES_URL',
      'JUHE_AI_DATABASE_DRIVER',
      'JUHE_AI_RUNTIME_LOG_STORE',
      'JUHE_AI_RUNTIME_LOG_POSTGRES_URL',
      'JUHE_AI_TABLE_MONITOR_STORE'
    ]) {
      assert.equal(jobs.childEnvironment[name], undefined,
        `the retired monitoring env ${name} must not be forwarded to the jobs child`)
    }
  } finally {
    jobs.cleanup()
  }
}

function assertLauncherDropsRetiredJ2StoreAndForwardsPgUrl() {
  // 2026-09-21 起 launcher 层 J2 校验已移除；2026-10-24/25 存储收口后 J2 恒 PG
  //（STORE 选择族退役），launcher 对退役残留值只做拒转，不再透传。
  const result = runLauncher('jobs', {
    JUHE_AI_ACCOUNT_BALANCE_JOBS_OWNER: 'go',
    JUHE_AI_ACCOUNT_BALANCE_OWNER_ID: 'j2-owner',
    JUHE_AI_ACCOUNT_BALANCE_STORE: 'sqlite',
    JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL: 'postgres://j2-store',
    JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL: 'postgres://j2-input',
    JUHE_AI_ACCOUNT_BALANCE_CREDENTIAL_SECRET: 'j2-credential-secret'
  })
  try {
    assert.equal(result.status, 0, `launcher 必须放行 J2 配置由 Go 侧校验: ${result.output}`)
    assert.equal(result.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_STORE, undefined,
      'the retired JUHE_AI_ACCOUNT_BALANCE_STORE must not be forwarded to the jobs child')
    assert.equal(result.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL, undefined,
      'the retired JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL must not be forwarded to the jobs child')
    assert.equal(result.childEnvironment.JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL, undefined,
      'the retired JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL must not be forwarded to the jobs child')
  } finally {
    result.cleanup()
  }
}

function runLauncher(project, overrides, baseEnv = '') {
  const isolatedBackend = mkdtempSync(join(tmpdir(), `juhe-ai-release-go-${project}-launcher-regression-`))
  const logPath = join(isolatedBackend, `${project}.log`)
  const capturePath = join(isolatedBackend, 'child-environment.json')
  const testLauncherPath = join(isolatedBackend, 'start-go-project-testable.mjs')
  writeFileSync(join(isolatedBackend, 'package.json'), '{"private":true}\n')
  if (baseEnv) writeFileSync(join(isolatedBackend, '.env'), `${baseEnv}\n`)
  writeFileSync(testLauncherPath, instrumentLauncherForEnvironmentCapture(launcherSource))
  const env = { ...process.env, ...overrides, JUHE_AI_RELEASE_LAUNCHER_CAPTURE_PATH: capturePath }
  for (const key of Object.keys(env)) {
    if (key.startsWith('JUHE_AI_') && !Object.hasOwn(overrides, key) && key !== 'JUHE_AI_RELEASE_LAUNCHER_CAPTURE_PATH') delete env[key]
  }
  const result = spawnSync(process.execPath, [testLauncherPath, project, 'project-under-test', isolatedBackend, logPath], {
    cwd: repoRoot,
    encoding: 'utf8',
    env,
    timeout: 10000
  })
  return {
    status: result.status,
    output: `${result.stdout ?? ''}${result.stderr ?? ''}`,
    backendRoot: isolatedBackend,
    childEnvironment: result.status === 0 ? JSON.parse(readFileSync(capturePath, 'utf8')) : undefined,
    cleanup() { rmSync(isolatedBackend, { recursive: true, force: true }) }
  }
}

function instrumentLauncherForEnvironmentCapture(source) {
  const withWriteFile = source.replace(
    "import { closeSync, existsSync, openSync, readFileSync } from 'node:fs'",
    "import { closeSync, existsSync, openSync, readFileSync, writeFileSync } from 'node:fs'"
  )
  const instrumented = withWriteFile.replace(
    "import { spawn } from 'node:child_process'",
    "const spawn = (_binaryPath, _args, options) => { writeFileSync(process.env.JUHE_AI_RELEASE_LAUNCHER_CAPTURE_PATH, JSON.stringify(options.env)); return { pid: 1, unref() {} } }"
  )
  assert.notEqual(instrumented, source, 'launcher must import spawn directly for the capture harness')
  return instrumented
}
