// 只输出固定诊断字段。/health 含自由文本错误、任务快照与租约信息，不得回显。
import { readFileSync } from 'node:fs'

const components = {
  gateway: ['auditLogReady', 'operationLogReady', 'j3bReady', 'sessionRetentionReady', 'accountCircuitRuntimeReady'],
  jobs: ['leader', 'runtimeLogOwnerHeld', 'accountHealthReady', 'accountBalanceReady', 'proxyLatencyReady', 'workerReady']
}

function check(input, role, version, commit, revision) {
  // 同一轮 SSH 依次输出 docker inspect 状态、JSON 正文和 curl 的 HTTP 状态。
  const first = input.indexOf('\n')
  const last = input.lastIndexOf('\n')
  const container = input.slice(0, first)
  const http = input.slice(last + 1)
  if (first < 0 || last <= first || !['healthy', 'starting', 'unhealthy', 'no-healthcheck'].includes(container) ||
      !/^\d{3}$/.test(http)) return 'FAIL 探测结果格式无效'
  const status = `container=${container} HTTP=${http}`
  if (http !== '200' && http !== '503') return `WAIT ${status}`

  let data
  try {
    data = JSON.parse(input.slice(first + 1, last))
  } catch {
    return `FAIL ${status} JSON 无效`
  }
  if (!Object.hasOwn(components, role) || !data || typeof data !== 'object' || Array.isArray(data)) {
    return 'FAIL 健康载荷或目标无效'
  }
  const expected = { version, commit, schemaRevision: Number(revision) }
  const mismatch = Object.keys(expected).filter(key => data[key] !== expected[key])
  if (mismatch.length) return `FAIL 构建身份不符或缺失 ${mismatch.join(',')}`
  if (typeof data.ready !== 'boolean') return 'FAIL ready 缺失或类型错误'
  if (role === 'jobs' && typeof data.degraded !== 'boolean') return 'FAIL degraded 缺失或类型错误'
  if (!data.ready || http !== '200' || container !== 'healthy') {
    // gateway 的可选 owner 未启用时也可能是 false，组件仅供诊断，以聚合 ready 为准。
    const pending = components[role].filter(key => data[key] === false).map(key => key + '=false')
    return [`WAIT ${status} ready=${data.ready}`, ...pending].join(' ')
  }
  if (data.degraded === true) {
    const recovery = Array.isArray(data.degradedReasons) && data.degradedReasons.some(
      reason => typeof reason === 'string' && reason.startsWith('account-circuit-recovery disabled:')
    )
    return 'READY [WARN] degraded=true' + (recovery ? ' account-circuit-recovery disabled' : '')
  }
  return 'READY'
}

if (process.argv[2] === '--revision') {
  // 与本地构建同一源码，声明形式发生改变时要求同步核对，不能从待验收实例反推期望值。
  const source = readFileSync(new URL('../../backend-go/shared/contracts/project.go', import.meta.url), 'utf8')
  const revision = /^const SchemaRevision int64 = (\d+)\r?$/m.exec(source)?.[1]
  if (!revision || !Number.isSafeInteger(Number(revision))) process.exit(1)
  console.log(revision)
} else {
  console.log(check(readFileSync(0, 'utf8'), ...process.argv.slice(2)))
}
