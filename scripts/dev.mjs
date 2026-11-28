import { spawn, spawnSync } from 'node:child_process'
import { existsSync, mkdirSync, readFileSync } from 'node:fs'
import { dirname, isAbsolute, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  resolveDevelopmentBackendTarget
} from './dev-config.mjs'
import { clearStaleGoDevListeners } from './dev-stale-listener-cleanup.mjs'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const frontendRoot = resolve(root, 'frontend')
const backendGoRoot = resolve(root, 'backend-go')
// Node backend（juhe-ai-backend）归档已移出仓库（git 历史可溯；X02，2026-09-04
// 全量归档）。dev 启动器为 go-only：Go gateway 直接提供管理面、公开面与
// /v1 网关路由；dev 专属数据/日志 fallback 统一落在 gitignored 的 .local/dev/ 下，
// 不再写回已删除的 backend/ 目录。
const devDataRoot = resolve(root, '.local', 'dev', 'data')
const devLogRoot = resolve(root, '.local', 'dev', 'logs')
const backendTarget = resolveBackendTarget()
const pnpmRunner = resolvePnpmRunner()

let frontend
let goGateway
let goJobs
let shuttingDown = false

let goProjectEnv

// gateway 子进程日志里的 owner 租约等待是面向运维的英文 JSON；dev 会话把它
// 翻译成"在等什么、等多久、要不要干预"，每个租约标签只提示一次。
const leaseWaitNoticeLeases = new Set()

// jobs 侧 F1/F2 租约重试的人话提示同样每个组件只提示一次；声明必须先于顶
// 层 try：startGoProject 的 output tap 在启动阶段就可能被调用。
const jobsLeaseRetryNoticeComponents = new Set()

// 去跨进程战役第四刀：即使残留在历史 .env 或父进程环境中，已删除的
// F3/F4 loopback input env 也不得进入 Go 子进程（gateway 进程内 producer
// 独占写入，监听器 3303/3304 已不存在）。声明必须先于顶层 try：下方
// resolveGoProjectEnv() 在初始化阶段就会读取本列表。
const removedInputServerEnvNames = [
  'JUHE_AI_AUDIT_LOG_INPUT_LISTEN_ADDRESS',
  'JUHE_AI_AUDIT_LOG_INPUT_SECRET',
  'JUHE_AI_AUDIT_LOG_INPUT_URL',
  'JUHE_AI_AUDIT_LOG_INPUT_MAX_BYTES',
  'JUHE_AI_AUDIT_LOG_INPUT_TIMEOUT',
  'JUHE_AI_OPERATION_LOG_INPUT_LISTEN_ADDRESS',
  'JUHE_AI_OPERATION_LOG_INPUT_SECRET',
  'JUHE_AI_OPERATION_LOG_INPUT_URL'
]

// 2026-10-14 监控改造：gometrics 采样链与 F2 表监控组件整体删除，
// JUHE_AI_GO_RUNTIME_METRICS_* 与 JUHE_AI_TABLE_MONITOR_* 两家族 env 全部
// 退役——按前缀拒转，残留值不得进入 Go 子进程。声明必须先于顶层 try。
const removedMonitoringEnvPrefixes = ['JUHE_AI_GO_RUNTIME_METRICS_', 'JUHE_AI_TABLE_MONITOR_']
// 2026-10-24/25 存储形态收口（PLAN-20261024T051925945Z）：SQLite + memory 本地
// 模式物理退役，运行模式四开关、SQLite 路径族与 store 选择族 env 全部退役——
// 即使残留在历史 .env 或父进程环境中也不得进入 Go 子进程。
const removedSqliteModeEnvNames = [
  'JUHE_AI_RUNTIME_MODE', 'JUHE_AI_DATABASE_DRIVER', 'JUHE_AI_CACHE_DRIVER', 'JUHE_AI_RUNTIME_STATE_DRIVER',
  'JUHE_AI_DATABASE_PATH', 'JUHE_AI_BUSINESS_DATABASE_PATH',
  'JUHE_AI_DATASET_DATABASE_PATH', 'JUHE_AI_RUNTIME_LOG_DATABASE_PATH', 'JUHE_AI_USAGE_CATALOG_DATABASE_PATH',
  'JUHE_AI_STATS_DATABASE_PATH', 'JUHE_AI_ACCOUNT_BALANCE_DATABASE_PATH', 'JUHE_AI_AUDIT_LOG_DATABASE_PATH',
  'JUHE_AI_OPERATION_LOG_DATABASE_PATH', 'JUHE_AI_ACCOUNT_HEALTH_DATABASE_PATH',
  'JUHE_AI_ACCOUNT_HEALTH_JOBS_OUTCOME_SQLITE_PATH', 'JUHE_AI_MAINTENANCE_J3B_SQLITE_PATH',
  'JUHE_AI_AUDIT_LOG_STORE', 'JUHE_AI_OPERATION_LOG_STORE', 'JUHE_AI_RUNTIME_LOG_STORE',
  'JUHE_AI_J3B_STORE', 'JUHE_AI_ACCOUNT_HEALTH_STORE', 'JUHE_AI_ACCOUNT_BALANCE_STORE',
  'JUHE_AI_ACCOUNT_HEALTH_INPUT_SOURCE'
]
const removedSqliteModeEnvPrefixes = ['JUHE_AI_USAGE_SHARD_', 'JUHE_AI_CODEX_CONTEXT_STATE_SHARD_']
// 2026-11 配置硬切：旧 Redis 多 URL、子系统 PG URL、无效读取项与重复默认值
// 全部退役——残留在历史 .env 或父进程环境中也不得进入 Go 子进程。
const removedUnifiedConfigEnvNames = [
  'JUHE_AI_REDIS_CACHE_URL', 'JUHE_AI_REDIS_STATE_URL',
  'JUHE_AI_J3B_CIRCUIT_REDIS_URL', 'JUHE_AI_J3B_CIRCUIT_REDIS_NAMESPACE',
  'JUHE_AI_BUSINESS_POSTGRES_URL', 'JUHE_AI_AUDIT_LOG_POSTGRES_URL',
  'JUHE_AI_OPERATION_LOG_POSTGRES_URL', 'JUHE_AI_J3B_POSTGRES_URL',
  'JUHE_AI_J3B_BUSINESS_POSTGRES_URL', 'JUHE_AI_ACCOUNT_HEALTH_POSTGRES_URL',
  'JUHE_AI_ACCOUNT_BALANCE_POSTGRES_URL', 'JUHE_AI_ACCOUNT_BALANCE_INPUT_POSTGRES_URL',
  'JUHE_AI_PROXY_LATENCY_POSTGRES_URL', 'JUHE_AI_PROXY_LATENCY_INPUT_POSTGRES_URL',
  'JUHE_AI_PROXY_LATENCY_RESULT_POSTGRES_URL', 'JUHE_AI_PROXY_LATENCY_MANAGEMENT_POSTGRES_URL',
  'JUHE_AI_ACCOUNT_HEALTH_JOBS_OUTCOME_POSTGRES_URL',
  'JUHE_AI_MAINTENANCE_J3A_POSTGRES_URL', 'JUHE_AI_MAINTENANCE_J3B_POSTGRES_URL',
  'JUHE_AI_MAINTENANCE_ACCOUNT_BALANCE_POSTGRES_URL', 'JUHE_AI_SCHEMA_SNAPSHOT_POSTGRES_URL',
  'JUHE_AI_BUSINESS_OWNER', 'JUHE_AI_PROCESS_ROLE', 'JUHE_AI_NODE_ENV',
  'JUHE_AI_J3B_OWNER', 'JUHE_AI_MODEL_CHECK_ENABLED',
  'JUHE_AI_ACCOUNT_BALANCE_STORE', 'JUHE_AI_PROXY_LATENCY_STORE',
  'JUHE_AI_COOKIE_SAME_SITE', 'JUHE_AI_AUDIT_LOG_SUCCESS_SAMPLE_RATE',
  'JUHE_AI_GATEWAY_TIMING_DETAIL_SAMPLE_PERMILLE', 'JUHE_AI_USAGE_SPOOL_DIR',
  // 2026-11-07 跨协议桥退役（JUHE_AI_CODEX_CONTEXT_ROOT）与 2026-11-09 F1
  // 运行日志索引下架（JUHE_AI_RUNTIME_LOG_POSTGRES_URL）：残留在历史
  // shared.env 或父进程环境中也不得进入 Go 子进程。
  'JUHE_AI_CODEX_CONTEXT_ROOT', 'JUHE_AI_RUNTIME_LOG_POSTGRES_URL'
]


process.on('SIGINT', () => shutdown(130))
process.on('SIGTERM', () => shutdown(143))
process.on('SIGHUP', () => shutdown(129))

try {
  goProjectEnv = resolveGoProjectEnv()
  clearStaleGoDevListeners(goProjectEnv)
  await warnIfGatewayStillRunning()
  goGateway = startGoProject('gateway')
  // jobs 的 runtime-log-indexer 会以只读方式附加业务库；冷启动时业务库由
  // gateway 零配置自举创建，必须等 gateway 健康后才能启动 jobs，否则 jobs
  // 会因业务库尚不存在而 fail-fast 拉停整个 dev 会话。
  await waitForGatewayHealth()
  goJobs = startGoProject('jobs')
  console.log('[dev] starting frontend...')
  frontend = startPnpm(['--filter', 'juhe-ai-frontend', 'dev'], 'frontend')
} catch (error) {
  console.error(`[dev] ${error instanceof Error ? error.message : String(error)}`)
  shutdown(1)
}

await new Promise(() => undefined)

function startPnpm(args, label) {
  const childEnv = {
    ...process.env,
    VITE_JUHE_AI_BACKEND_TARGET: backendTarget
  }
  const child = spawn(pnpmRunner.command, [...pnpmRunner.args, ...args], {
    cwd: root,
    env: childEnv,
    shell: pnpmRunner.shell,
    stdio: ['inherit', 'pipe', 'pipe']
  })

  pipeChildOutput(child.stdout, process.stdout)
  pipeChildOutput(child.stderr, process.stderr)

  monitorChild(child, label)

  return child
}

async function waitForGatewayHealth() {
  const healthAddress = goProjectEnv.JUHE_AI_GATEWAY_HEALTH_LISTEN_ADDRESS || '127.0.0.1:3306'
  const healthURL = `http://${healthAddress}/health`
  const timeoutMs = 180_000
  const deadline = Date.now() + timeoutMs
  console.log(`[dev] waiting for Go gateway health at ${healthURL} ...`)
  for (;;) {
    if (shuttingDown) throw new Error('shutting down while waiting for gateway health')
    if (Date.now() > deadline) throw new Error(`gateway health check timed out after ${Math.round(timeoutMs / 1000)}s: ${healthURL}`)
    try {
      const response = await fetch(healthURL)
      if (response.ok) return
    } catch {
      // 连接拒绝 = gateway 尚未监听（go run 编译中或启动中），属轮询预期路径。
    }
    await sleep(500)
  }
}

function sleep(ms) {
  return new Promise((resolveTimer) => setTimeout(resolveTimer, ms))
}

function startGoProject(project) {
  const command = project === 'gateway' ? 'juhe-ai-gateway' : 'juhe-ai-jobs'
  console.log(`[dev] starting Go ${project} project...`)
  const child = spawn('go', ['run', `./cmd/${command}`], {
    cwd: resolve(backendGoRoot, 'projects', project),
    env: goProjectEnv,
    detached: process.platform !== 'win32',
    shell: false,
    stdio: ['inherit', 'pipe', 'pipe']
  })
  const outputTap = project === 'gateway' ? noteGatewayLeaseWait : noteJobsLeaseRetry
  pipeChildOutput(child.stdout, process.stdout, outputTap)
  pipeChildOutput(child.stderr, process.stderr, outputTap)
  monitorChild(child, `Go ${project}`)
  return child
}

function noteGatewayLeaseWait(chunk) {
  const notice = leaseWaitNotice(chunk)
  if (!notice || leaseWaitNoticeLeases.has(notice.lease)) return
  leaseWaitNoticeLeases.add(notice.lease)
  console.log(`[dev] ${notice.note}`)
}

// leaseWaitNotice 识别 gateway 日志里的"owner 租约被他人持有，等待前任过期"
// Info 行（注意 fail-fast 的 error 行不含 "waiting for predecessor lease
// expiry"，不会误触发），返回带租约标签的用户提示；其余行返回 undefined。
function leaseWaitNotice(chunk) {
  const text = chunk.toString()
  if (!text.includes('waiting for predecessor lease expiry')) return undefined
  const lease = /"lease":"([^"]+)"/.exec(text)?.[1] ?? 'owner'
  return {
    lease,
    note: `上一会话的 gateway 进程是被强制停止的（如 taskkill、关闭终端窗口），它持有的 ${lease} owner 租约还没过期。` +
      '新 gateway 正在等租约过期后自动接管（等待预算 45s；dev 租约 TTL 默认 10s，通常 10 秒内），期间无需干预。'
  }
}

// jobsLeaseRetryNotice 识别 jobs 日志里 supervisor 对 F1 等任务的"租约被他人
// 持有"ERROR 重试行（"获取…失败"等真实 DB 错误行不含该短语，不会误触发），
// 返回带组件名的用户提示；其余行返回 undefined。（原 F2 table-monitor 已随
// 2026-10-14 监控改造删除，不会再出现在日志中；匹配逻辑保持组件名泛化。）
function jobsLeaseRetryNotice(chunk) {
  const text = chunk.toString()
  if (!text.includes('owner lease 已由另一个 Go 实例持有')) return undefined
  const component = /"component":"([^"]+)"/.exec(text)?.[1] ?? 'jobs sidecar'
  return {
    component,
    note: `${component} 的 owner 租约被上一会话的 jobs 进程残留持有（它是被强制停止的，如 taskkill、关闭终端窗口），` +
      '本会话正在等租约过期后自动接管（dev 租约 TTL 默认 10s，通常 10 秒内），期间的 ERROR 重试无需干预。'
  }
}

function noteJobsLeaseRetry(chunk) {
  const notice = jobsLeaseRetryNotice(chunk)
  if (!notice || jobsLeaseRetryNoticeComponents.has(notice.component)) return
  jobsLeaseRetryNoticeComponents.add(notice.component)
  console.log(`[dev] ${notice.note}`)
}

// warnIfGatewayStillRunning 在拉起 gateway 前探测健康端口：有响应说明上一
// dev 实例还活着（新 gateway 的租约等待不可能成功，45s 后会 fail-fast），
// 提前给出一句可操作的提示；连接拒绝是正常冷启动路径，保持安静。
async function warnIfGatewayStillRunning() {  const healthAddress = goProjectEnv.JUHE_AI_GATEWAY_HEALTH_LISTEN_ADDRESS || '127.0.0.1:3306'
  try {
    const response = await fetch(`http://${healthAddress}/health`, { signal: AbortSignal.timeout(2000) })
    console.log(`[dev] 注意：${healthAddress} 上已有 dev gateway 在运行（health HTTP ${response.status}）。`)
    console.log('[dev] 若这是上一次会话的旧实例，请先停止它；否则本次新 gateway 将等待 45s 后 fail-fast 退出。')
  } catch {
    // 连接拒绝/超时 = 没有可应答的旧实例，正常启动路径不打扰。
  }
}

function monitorChild(child, label) {
  child.on('error', (error) => {
    if (shuttingDown) return
    console.error(`[dev] failed to start ${label}: ${error.message}`)
    shutdown(1)
  })

  child.on('exit', (code, signal) => {
    if (shuttingDown) return
    const exitCode = typeof code === 'number' ? code : 1
    const reason = signal ? `signal ${signal}` : `exit code ${exitCode}`
    console.error(`[dev] ${label} stopped with ${reason}`)
    shutdown(exitCode)
  })
}

function pipeChildOutput(source, target, onOutput) {
  source?.on('data', (chunk) => {
    target.write(chunk)
    onOutput?.(chunk)
  })
}

function resolvePnpmRunner() {
  const corepackPnpmPath = resolve(dirname(process.execPath), 'node_modules', 'corepack', 'dist', 'pnpm.js')
  if (existsSync(corepackPnpmPath)) {
    return { command: process.execPath, args: [corepackPnpmPath], shell: false }
  }
  return { command: 'pnpm', args: [], shell: process.platform === 'win32' }
}

function resolveBackendTarget() {
  const frontendEnv = loadFrontendEnv()
  return resolveDevelopmentBackendTarget(process.env, frontendEnv, loadBackendEnv())
}

function resolveGoProjectEnv() {
  const childEnv = { ...loadBackendEnv(), ...process.env }
  // JUHE_AI_ENV_FILE 是启动器专用 overlay 指针（loadBackendEnv 消费），Go 子
  // 进程不读取；不剥离会被 gateway 的未登记变量告警当成疑似残留。
  delete childEnv.JUHE_AI_ENV_FILE
  // 2026-10-24/25 存储形态收口后为 PostgreSQL + Redis 唯一形态：dev 只钉住
  // 普通/日志文件根（JUHE_AI_DATA_DIR 派生 usage-record-spool /（codex-context
  // 已随 2026-11-07 跨协议桥退役停止派生，历史目录人工清理）/
  // audit-blob / chat-assets 等运行时目录），存储连接串（PG/Redis URL）从仓库
  // 根 .env / 父进程环境原样转发，缺失由 Go 侧 fail-fast。
  childEnv.JUHE_AI_DATA_DIR = firstConfiguredValue(childEnv.JUHE_AI_DATA_DIR, devDataRoot)
  childEnv.JUHE_AI_LOG_DIR = firstConfiguredValue(childEnv.JUHE_AI_LOG_DIR, devLogRoot)
  // spool 等文件目录由 Go 侧按数据根派生，但目录本身需要预先存在：
  // 启动器钉住了数据/日志根，就必须保证目录存在，冷启动才能自愈。
  mkdirSync(childEnv.JUHE_AI_DATA_DIR, { recursive: true })
  mkdirSync(childEnv.JUHE_AI_LOG_DIR, { recursive: true })
  // gateway 进程被强杀（taskkill /f、关终端窗口、Windows 8s 宽限兜底强杀）
  // 后 owner 租约要等 TTL 过期才能接管；注入有界等待让停止后的立即重启自动
  // 接管而不是 fail-fast。默认 45s；用户显式配置时不覆盖。
  childEnv.JUHE_AI_OWNER_LEASE_ACQUIRE_WAIT = firstConfiguredValue(childEnv.JUHE_AI_OWNER_LEASE_ACQUIRE_WAIT, '45s')
  // F3/F4 owner 租约 TTL 生产默认 30s：dev 重启后要等旧进程的残留租约过期
  // 才能接管，这段等待的长度就是 TTL。dev 把 TTL 收紧到 10s（满足“不少于
  // 5s”的配置下限），强杀后重启最长约 10s 即可接管；租约续租是低频单行
  // UPDATE，压力可忽略。用户显式配置时不覆盖。
  childEnv.JUHE_AI_AUDIT_LOG_OWNER_LEASE = firstConfiguredValue(childEnv.JUHE_AI_AUDIT_LOG_OWNER_LEASE, '10s')
  childEnv.JUHE_AI_OPERATION_LOG_OWNER_LEASE = firstConfiguredValue(childEnv.JUHE_AI_OPERATION_LOG_OWNER_LEASE, '10s')
  // F1 runtime-log 租约注入已随运行日志索引器收口退役（原 F2 table-monitor
  // 租约注入已于 2026-10-14 监控改造删除）；当前 Go 进程不再读取该变量。
  for (const name of removedInputServerEnvNames) delete childEnv[name]
  for (const name of removedSqliteModeEnvNames) delete childEnv[name]
  for (const name of removedUnifiedConfigEnvNames) delete childEnv[name]
  for (const prefix of removedMonitoringEnvPrefixes) {
    for (const name of Object.keys(childEnv)) {
      if (name.startsWith(prefix)) delete childEnv[name]
    }
  }
  for (const prefix of removedSqliteModeEnvPrefixes) {
    for (const name of Object.keys(childEnv)) {
      if (name.startsWith(prefix)) delete childEnv[name]
    }
  }
  return childEnv
}

function firstConfiguredValue(...values) {
  for (const value of values) {
    const trimmed = value?.trim()
    if (trimmed) return trimmed
  }
  return undefined
}

function loadFrontendEnv() {
  const mode = process.env.MODE || 'development'
  const envFiles = [
    '.env',
    '.env.local',
    `.env.${mode}`,
    `.env.${mode}.local`
  ]
  const env = {}

  for (const fileName of envFiles) {
    const filePath = resolve(frontendRoot, fileName)
    if (!existsSync(filePath)) continue
    Object.assign(env, parseEnvFile(readFileSync(filePath, 'utf8')))
  }

  return env
}

function loadBackendEnv() {
  // backend/.env 随 Node backend 归档移除；dev 环境变量现在从仓库根 .env
  // 读取（JUHE_AI_ENV_FILE overlay 相对仓库根解析）。
  const baseEnv = loadEnvFile(resolve(root, '.env'))
  const overlayValue = process.env.JUHE_AI_ENV_FILE?.trim() || baseEnv.JUHE_AI_ENV_FILE?.trim()
  if (!overlayValue) return baseEnv

  const overlayPath = isAbsolute(overlayValue) ? overlayValue : resolve(root, overlayValue)
  return { ...baseEnv, ...loadEnvFile(overlayPath) }
}

function loadEnvFile(filePath) {
  return existsSync(filePath) ? parseEnvFile(readFileSync(filePath, 'utf8')) : {}
}

function parseEnvFile(content) {
  const env = {}
  for (const rawLine of content.split(/\r?\n/)) {
    const line = rawLine.trim()
    if (!line || line.startsWith('#')) continue
    const match = /^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$/.exec(line)
    if (!match) continue
    env[match[1]] = parseEnvValue(match[2])
  }
  return env
}

function parseEnvValue(value) {
  const trimmed = value.trim()
  if (trimmed.length >= 2) {
    const quote = trimmed[0]
    if ((quote === '"' || quote === "'") && trimmed[trimmed.length - 1] === quote) {
      return trimmed.slice(1, -1)
    }
  }
  const commentIndex = trimmed.indexOf(' #')
  return commentIndex >= 0 ? trimmed.slice(0, commentIndex).trim() : trimmed
}

function shutdown(exitCode) {
  if (shuttingDown) return
  shuttingDown = true

  if (process.platform !== 'win32') {
    // POSIX：shutdown 只在 node 收到终止信号时触发，SIGTERM 进程组后立即
    // 退出，保持既有行为不变。
    stopChild(frontend)
    stopChild(goJobs, { processGroup: true })
    stopChild(goGateway, { processGroup: true })
    process.exit(exitCode)
    return
  }

  // Windows：shutdown 只在 node 自身收到 SIGINT/SIGTERM/SIGHUP 时触发，同一
  // 控制台的子进程（go run → gateway/jobs、pnpm → vite）大概率收到同一信号
  // 并正在优雅退出；gateway 只有走完自然退出的 defer 链才能释放 F3/F4 owner
  // 租约并 flush 队列，立即 taskkill /f 会打断它，导致停止后立即 pnpm dev
  // 因租约 TTL（30s）未过期而 fail-fast。因此先等子进程自然退出，8 秒宽限
  // 到点仍存活的才强杀兜底。
  const children = [frontend, goJobs, goGateway].filter(
    (child) => child && child.pid && child.exitCode === null
  )
  if (children.length === 0) {
    process.exit(exitCode)
    return
  }

  let pendingExits = children.length
  const forceKillTimer = setTimeout(() => {
    for (const child of children) {
      if (child.exitCode === null) stopChild(child)
    }
    process.exit(exitCode)
  }, 8_000)

  for (const child of children) {
    child.once('exit', () => {
      pendingExits -= 1
      if (pendingExits > 0) return
      clearTimeout(forceKillTimer)
      process.exit(exitCode)
    })
  }
}

function stopChild(child, options = {}) {
  if (!child || child.exitCode !== null || child.killed || !child.pid) return

  if (process.platform === 'win32') {
    spawnSync('taskkill', ['/pid', String(child.pid), '/t', '/f'], { stdio: 'ignore' })
    return
  }

  if (options.processGroup) {
    try {
      process.kill(-child.pid, 'SIGTERM')
      return
    } catch (error) {
      if (!(error instanceof Error) || !('code' in error) || error.code !== 'ESRCH') {
        console.error(`[dev] failed to stop ${child.pid} process group: ${error instanceof Error ? error.message : String(error)}`)
      }
    }
  }

  child.kill('SIGTERM')
}
