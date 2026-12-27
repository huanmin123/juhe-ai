// 在仓库根目录运行 node frontend/scripts/dev-chat-accounts-mock.mjs。
// 仅供本机对话账户表单和列表测试预览，重启即重置。只填虚构的 Key，所有 API 都在本进程终止。
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const host = '127.0.0.1'
const port = 5174
const prefix = '/__aisys__/api'
const user = { id: 'mock-user', username: 'mock', displayName: '本地 Mock', role: 'user', mustChangePassword: false }
const groups = ['默认分组', '研发测试'].map((name, i) => ({
  id: 'group-' + i, name, isDefault: !i, enabled: true, groupType: 'personal', groupKind: 'standard',
  accessType: 'owner', permissions: { canUse: true, canManageAccounts: true }
}))
const pools = [{ id: 'pool-1', kind: 'pool', name: '测试代理池', enabled: true, memberCount: 2, assignableMemberCount: 2 }]
const models = ['gpt-4.1', 'gpt-4.1-mini', 'gpt-5', 'claude-sonnet-4-5', 'gemini-2.5-pro', 'deepseek-chat']
const catalog = models.map((name, i) => ({
  id: name, name, mode: 'chat', providerCode: ['gpt', 'gpt', 'gpt', 'anthropic', 'gemini', 'deepseek'][i],
  supportedApiProtocols: i === 3 ? ['messages'] : i === 4 ? ['generate_content'] : ['chat_completions', 'responses'],
  supportedServiceTiers: [], supportedReasoningEfforts: []
}))
const mockTestCatalog = catalog.map(({ id, name, supportedApiProtocols }) => ({ value: id, label: name, supportedApiProtocols }))

// 复用开发页和测试夹具，禁用原 Vite 配置中的全部后端代理。
process.env.VITE_JUHE_AI_API_BASE_URL = prefix
const server = await createServer({
  root: fileURLToPath(new URL('..', import.meta.url)),
  mode: 'chat-accounts-mock',
  cacheDir: 'node_modules/.vite-chat-mock',
  server: { host, port, strictPort: true, cors: false },
  plugins: [{
    name: 'local-chat-accounts-mock',
    config(config) { delete config.server.proxy },
    configureServer(vite) {
      vite.middlewares.use((req, res, next) => {
        const url = new URL(req.url, 'http://localhost')
        if (!url.pathname.startsWith(prefix) && !url.pathname.startsWith('/v1')) return next()
        const path = url.pathname.slice(prefix.length)
        res.setHeader('Content-Type', 'application/json; charset=utf-8')
        res.setHeader('Cache-Control', 'no-store')
        handle(req, path, url.searchParams).then(data => {
          if (data === undefined) {
            console.warn('[Mock] 未模拟', req.method, path)
            res.writeHead(404).end(JSON.stringify({ message: '本地 Mock 仅支持对话账户、账户健康监控和列表测试' }))
          } else {
            res.end(JSON.stringify({ data }))
          }
        }).catch(() => res.writeHead(400).end(JSON.stringify({ message: '无法处理本地 Mock 请求' })))
      })
    }
  }]
})
const fixtures = await server.ssrLoadModule('/src/views/accounts/__testkit__/providerFixtures.ts')
const { accountProtocolSelectionModes, accountTestProtocolHealthCheckMode, accountProtocolFamilyForFace } =
  await server.ssrLoadModule('/src/views/accounts/accountProtocolFaces.ts')
const vendors = [fixtures.testGenericProvider(), ...fixtures.testProviderDefinitions()]
const connectors = vendors.flatMap(v => v.protocolProfiles.filter(p => p.capabilityDomains.includes('chat')).map(p => ({
  connectorId: v.code + '.' + p.id, vendorCode: v.code, driverCode: v.code, displayName: v.name,
  protocolProfileId: p.id, defaultProtocolProfile: p.id === v.defaultProtocolProfileId,
  protocolFamily: p.protocolFamily, protocolSurfaceCode: p.protocolCode + '_' + p.protocolVersion,
  domains: ['chat'], protocolFaces: p.protocolFaces, endpointModeCombos: p.chatEndpointModes,
  defaultBaseUrl: p.baseUrl, defaultSupportedModels: [], credentialFields: []
})))

const accounts = new Map()
// 只保留预览需要的配置，不存储录入的凭据或凭据补丁。
const editable = [
  'name', 'notes', 'baseUrl', 'groupId', 'protocols', 'testProtocol', 'status', 'supportedModels',
  'concurrencyLimit', 'rpmLimit', 'priority', 'superPriorityEnabled', 'fallbackEnabled', 'tags',
  'proxyPoolId', 'accountExpiresAt', 'availabilitySchedule', 'modelMappings', 'backgroundProbeEnabled',
  'temporaryUnavailableContinuousProbeEnabled'
]
function save(input, previous) {
  const id = previous?.id ?? 'demo-' + (accounts.size + 1)
  const row = {
    name: '模拟账户 ' + (accounts.size + 1), capabilityDomain: 'chat', driverCode: 'generic',
    baseUrl: 'https://api.example.invalid/v1', groupId: groups[0].id, protocolFamily: 'openai',
    protocols: ['chat_completions', 'responses'], status: 'active', clientCompatibility: 'openai_standard',
    supportedModels: [], tags: [], modelMappings: [], concurrencyLimit: 10, currentConcurrency: 0,
    rpmLimit: 0, priority: 1, superPriorityEnabled: false, fallbackEnabled: false, backgroundProbeEnabled: true,
    temporaryUnavailableContinuousProbeEnabled: false, balanceQueryEnabled: false,
    todayUsage: { requestCount: 0, totalTokens: 0, totalCost: 0 },
    systemAccountId: user.id, ownerSystemAccountId: user.id, accessType: 'owner',
    permissions: { canUse: true, canEdit: true, canViewCredentials: true },
    ...previous, id, configRevision: (previous?.configRevision ?? 0) + 1
  }
  for (const key of editable) if (Object.hasOwn(input, key)) row[key] = input[key]
  const face = row.protocols.includes(row.testProtocol) ? row.testProtocol : row.protocols[0]
  const profile = vendors[0].protocolProfiles.find(p => p.protocolFamily === accountProtocolFamilyForFace(face))
  const group = groups.find(g => g.id === row.groupId)
  Object.assign(row, {
    protocolFamily: profile.protocolFamily, providerProtocolProfileId: profile.id, protocolCode: profile.protocolCode,
    protocolVersion: profile.protocolVersion, protocolFace: face, testProtocol: face,
    healthCheckModel: input.healthCheckModel || row.supportedModels[0]?.model || '',
    healthCheckEndpointMode: accountTestProtocolHealthCheckMode(face),
    boundGroupId: group?.id, boundGroupName: group?.name, groupBindStatus: group ? 'bound' : undefined,
    proxyPoolName: pools.find(p => p.id === row.proxyPoolId)?.name, schedulable: row.status === 'active',
    tags: row.tags.map(t => typeof t === 'string' ? { id: t, name: t } : t)
  })
  accounts.set(id, row)
  return row
}
const exact = model => ({ model, matchMode: 'exact' })
const multi = save({ name: '通用中转 · 多协议', protocols: ['chat_completions', 'responses', 'messages'], supportedModels: models.slice(0, 4).map(exact) })
const hundred = save({ name: '批量模型 · 100 个', protocols: ['chat_completions', 'responses', 'messages'], supportedModels: [...models, ...Array.from({ length: 94 }, (_, i) => 'demo-model-' + (i + 1))].map(exact) })
save({ name: '备用线路', status: 'disabled', groupId: groups[1].id, protocols: ['responses'], supportedModels: [exact(models[2])] })

// 只填有记录的路径。摘要和明细共用一次采样，独立于账户启停及人工测试结果。
function modelHealthSummary(row) {
  const now = Date.now()
  const ago = minutes => new Date(now - minutes * 60_000).toISOString()
  const byModel = new Map(row.supportedModels.filter(item => item.matchMode === 'exact')
    .map(({ model }) => [model, { model, status: 'unverified', paths: [] }]))

  function record(model, usedAt, path) {
    const item = byModel.get(model)
    if (!item || !row.protocols.includes(path.protocol)) return
    item.paths.push(path)
    if (!item.lastUsedAt || usedAt > item.lastUsedAt) item.lastUsedAt = usedAt
    if (!item.lastSuccessAt || path.lastSuccessAt > item.lastSuccessAt) item.lastSuccessAt = path.lastSuccessAt
  }

  if (row.id === multi.id || row.id === hundred.id) {
    function success(model, protocol, mode, minutes, checkedMinutes) {
      record(model, ago(minutes), {
        protocol, mode, status: 'normal', lastSuccessAt: ago(minutes), lastCheckedAt: ago(checkedMinutes)
      })
    }
    success('gpt-4.1', 'chat_completions', 'chat_sse', 0, 15)
    success('gpt-4.1-mini', 'chat_completions', 'chat_json', 60, 75)
    success('gpt-5', 'responses', 'responses_sse', 5, 20)
    success('claude-sonnet-4-5', 'messages', 'messages_sse', 10, 5)
  }
  if (row.id === hundred.id) {
    record('claude-sonnet-4-5', ago(2), {
      protocol: 'responses', mode: 'responses_json', status: 'isolated',
      lastSuccessAt: ago(1440), lastCheckedAt: ago(2),
      reason: 'HTTP 503 · 上游服务暂时不可用', recovery: '等待恢复验证', retryEligibleAt: ago(1)
    })
  }

  const modes = accountProtocolSelectionModes(row.protocols)
  const summary = { normal: 0, abnormal: 0, unverified: 0, models: [...byModel.values()] }
  for (const item of summary.models) {
    const isolated = new Set(item.paths.filter(path => path.status === 'isolated').map(path => path.mode))
    if (isolated.size) {
      if (item.paths.some(path => path.status === 'normal')) item.status = 'partial'
      else item.status = modes.length && modes.every(mode => isolated.has(mode)) ? 'isolated' : 'abnormal'
      summary.abnormal++
    } else if (item.paths.length) {
      item.status = 'normal'
      summary.normal++
    } else {
      summary.unverified++
    }
  }
  return summary
}

// 监控页沿用账户级小时健康口径。它不把逐模型摘要拆成小时条带，也不触发新的探测。
function aiHealthMonitorRow(row, requestedHours) {
  const hours = Math.max(1, Math.min(31 * 24, Number(requestedHours) || 7 * 24))
  const now = Date.now()
  const points = []
  for (let offset = hours - 1; offset >= 0; offset--) {
    const statHour = new Date(now - offset * 60 * 60_000)
    statHour.setUTCMinutes(0, 0, 0)
    let status = row.status === 'active' ? 'success' : 'unknown'
    if (row.status === 'active' && row.id === hundred.id && offset === 1) status = 'failure'
    else if (row.status === 'active' && offset > 0 && (offset + row.id.length) % 13 === 0) status = 'unknown'
    points.push({ statHour: statHour.toISOString(), status })
  }

  const successHours = points.filter(point => point.status === 'success').length
  const failureHours = points.filter(point => point.status === 'failure').length
  const unknownHours = points.length - successHours - failureHours
  const latestStatus = points.at(-1)?.status ?? 'unknown'
  const lastHealthCheckAt = row.status === 'active' ? new Date(now - 15 * 60_000).toISOString() : undefined
  const lastHealthSuccessAt = row.status === 'active' ? new Date(now - 20 * 60_000).toISOString() : undefined
  const nextHealthCheckAt = row.status === 'active' ? new Date(now + 45 * 60_000).toISOString() : undefined

  return {
    id: row.id,
    name: row.name,
    providerCode: row.providerCode ?? row.driverCode,
    status: row.status,
    capabilityDomain: row.capabilityDomain ?? 'chat',
    backgroundProbeEnabled: row.backgroundProbeEnabled !== false,
    lastHealthCheckAt,
    lastHealthSuccessAt,
    nextHealthCheckAt,
    latestStatus,
    successHours,
    failureHours,
    unknownHours,
    healthRate: successHours + failureHours ? successHours / (successHours + failureHours) * 100 : undefined,
    hours: points
  }
}

function aiHealthHourDetail(row, statHour, requestedHours) {
  const account = aiHealthMonitorRow(row, requestedHours)
  const point = account.hours.find(item => item.statHour === statHour)
  if (!point) return { statHour, status: 'unknown' }
  if (point.status === 'success') {
    return { ...point, source: 'health_check', lastObservedAt: point.statHour, statusCode: 200 }
  }
  if (point.status === 'failure') {
    return {
      ...point,
      source: 'health_check',
      lastObservedAt: point.statHour,
      statusCode: 503,
      errorCode: 'mock_upstream_unavailable',
      errorMessage: '本地 Mock 模拟上游暂时不可用'
    }
  }
  return point
}

async function readPayload(req) {
  let body = ''
  req.setEncoding('utf8')
  for await (const chunk of req) body += chunk
  return JSON.parse(body)
}

// 表单使用草稿，列表按 ID 读取已保存账户。仅模拟本次选择，不修改账户或访问上游。
const sessions = new Set()
async function testChat({ account: draft, model, testEndpointMode, testSessionId }, accountId) {
  const account = draft ?? accounts.get(accountId)
  if (!account) return undefined
  const face = draft ? draft.testProtocol
    : account.protocols.find(protocol => accountProtocolSelectionModes([protocol]).includes(testEndpointMode))
  const known = catalog.find(item => item.id === model)
  const matches = account.protocols.includes(face)
    && (!draft || (draft.protocolFace === face && draft.protocolFamily === accountProtocolFamilyForFace(face)))
    && accountProtocolSelectionModes([face]).includes(testEndpointMode)
  const selectable = draft || known || account.supportedModels.some(item => item.matchMode === 'exact' && item.model === model)
  const success = Boolean(selectable && matches && (!known || known.supportedApiProtocols.includes(face)))
  const message = success ? '模拟测试通过' : '模拟上游返回错误：' + model + ' 不支持 ' + face + ' 协议'
  const target = { accountId, accountName: account.name, providerCode: account.providerCode ?? account.driverCode, model, testEndpointMode }
  const createdAt = new Date().toISOString()
  const task = { ...target, id: 'task-' + testSessionId, sessionId: testSessionId, createdAt, queuedAt: createdAt }
  await new Promise(resolve => setTimeout(resolve, 850))
  if (!sessions.has(testSessionId)) return { ...task, status: 'canceled', message: '已停止模拟测试' }
  const result = { ...target, success, message, statusCode: success ? 200 : 400, durationMs: 850 }
  return { ...task, status: success ? 'success' : 'failed', result }
}

async function handle(req, path, params) {
  if (req.method === 'GET') {
    switch (path) {
      case '/auth/captcha': return { required: false }
      case '/auth/me': return user
      case '/auth/menu-visibility': return { customized: false, hidden: [], updatedAt: null }
      case '/settings/public': return { appName: '聚合 AI', appIcon: '' }
      case '/my-ui-bootstrap/options': return { systemAccountId: user.id, defaultGroup: groups[0] }
      case '/announcements/public': return []
      case '/accounts/connector-options': return params.get('domain') === 'chat' ? connectors : []
      case '/providers':
      case '/providers/definitions':
      case '/providers/options': return vendors
      case '/providers/models/options': return catalog.filter(m => m.name.includes(params.get('keyword') || ''))
      case '/my-groups/options': return groups
      case '/proxies/options': return pools
      case '/my-accounts/tags': return [...accounts.values()].flatMap(a => a.tags)
      case '/my-accounts': {
        const items = [...accounts.values()].reverse().filter(row =>
          row.name.includes(params.get('keyword') || '') && (!params.has('groupId') || params.get('groupId') === row.groupId))
          .map(row => ({ ...row, mockTestCatalog, mockModelHealth: modelHealthSummary(row) }))
        return { items, total: items.length, hasMore: false, page: 1, pageSize: 20, generatedAt: new Date().toISOString() }
      }
      case '/stats/ai-health':
      case '/my-stats/ai-health': {
        const keyword = params.get('keyword') || ''
        const domain = params.get('domain')
        const hours = params.get('hours')
        const page = Math.max(1, Number(params.get('page')) || 1)
        const pageSize = Math.max(1, Number(params.get('pageSize')) || 10)
        const filtered = [...accounts.values()]
          .filter(row => row.name.includes(keyword) && (!domain || (row.capabilityDomain ?? 'chat') === domain))
          .map(row => aiHealthMonitorRow(row, hours))
        const start = (page - 1) * pageSize
        const items = filtered.slice(start, start + pageSize)
        return { items, hasMore: start + items.length < filtered.length, page, pageSize }
      }
      case '/stats/ai-health/hour-detail':
      case '/my-stats/ai-health/hour-detail': {
        const row = accounts.get(params.get('accountId'))
        if (!row) return undefined
        return aiHealthHourDetail(row, params.get('statHour') || '', 31 * 24)
      }
    }
    const detail = path.match(/^\/my-accounts\/([^/]+)\/(edit-basic|advanced)$/)
    if (detail && accounts.has(detail[1])) {
      const row = accounts.get(detail[1])
      return { ...row, credentials: { api_key: 'mock-only', supported_endpoint_modes: accountProtocolSelectionModes(row.protocols) } }
    }
    return vendors.find(v => path === '/providers/' + v.code)
  }
  if (req.method === 'POST' && path === '/my-accounts/model-catalog/refresh') return { addedModels: models }
  if (req.method === 'POST' && path === '/my-accounts/test-draft-options') {
    const { account, keyword = '' } = await readPayload(req)
    const ids = new Set([...account.supportedModels.filter(m => m.matchMode === 'exact').map(m => m.model), ...models])
    const testEndpointModes = accountProtocolSelectionModes(account.protocols)
    return [...ids].filter(id => id.toLowerCase().includes(keyword.toLowerCase())).map(id => ({ id, name: id, testEndpointModes }))
  }
  if (req.method === 'POST' && path === '/my-accounts/test-sessions') {
    const id = crypto.randomUUID()
    sessions.add(id)
    return { id, status: 'active' }
  }
  const end = path.match(/^\/my-accounts\/test-sessions\/([^/]+)\/(complete|cancel)$/)
  if (req.method === 'POST' && end) {
    sessions.delete(end[1])
    return { id: end[1], status: end[2] === 'cancel' ? 'canceled' : 'completed' }
  }
  // 提交等待期间可能已取消会话。客户端拿到任务 ID 后还会补发一次停止。
  const stop = path.match(/^\/my-accounts\/test-tasks\/task-([^/]+)\/cancel$/)
  if (req.method === 'POST' && stop) {
    sessions.delete(stop[1])
    return { id: 'task-' + stop[1], sessionId: stop[1], status: 'canceled', message: '已停止模拟测试' }
  }
  const test = path.match(/^\/my-accounts\/(?:test-draft|([^/]+)\/test)$/)
  if (req.method === 'POST' && test) {
    return testChat(await readPayload(req), test[1] ?? 'draft')
  }
  const update = req.method === 'PATCH' && path.match(/^\/my-accounts\/([^/]+)$/)
  if ((req.method === 'POST' && path === '/my-accounts') || (update && accounts.has(update[1]))) {
    const payload = await readPayload(req)
    const row = save(payload, update ? accounts.get(update[1]) : undefined)
    return { id: row.id, status: row.status, configRevision: row.configRevision, changedFields: Object.keys(payload) }
  }
}

await server.listen()
console.log(`[Mock] http://${host}:${port}/__aisys__/my-accounts/chat （仅本地内存）`)
