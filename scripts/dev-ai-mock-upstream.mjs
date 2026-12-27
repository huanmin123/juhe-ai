import http from 'node:http'
import { URL } from 'node:url'

const host = process.env.JUHE_AI_DEV_MOCK_HOST || '127.0.0.1'
const port = Number.parseInt(process.env.JUHE_AI_DEV_MOCK_PORT || '3390', 10)
const maxRequestBytes = 1024 * 1024

const state = {
  defaultScenario: process.env.JUHE_AI_DEV_MOCK_SCENARIO || 'success',
  models: {},
  maxConcurrency: positiveInt(process.env.JUHE_AI_DEV_MOCK_MAX_CONCURRENCY, 4),
  active: 0,
  queued: [],
  requests: [],
  nextRequestId: 1,
  startedAt: new Date().toISOString()
}

const server = http.createServer(async (req, res) => {
  try {
    const url = new URL(req.url || '/', `http://${req.headers.host || `${host}:${port}`}`)
    if (url.pathname === '/healthz' && req.method === 'GET') return json(res, 200, publicState())
    if (url.pathname.startsWith('/__mock__/')) return controlRequest(req, res, url)
    if (url.pathname === '/v1/models' && req.method === 'GET') {
      return await withPermit(req, res, 'models', { scenario: 'success' }, () =>
        json(res, 200, {
          object: 'list',
          data: Object.keys(state.models).map((id) => ({ id, object: 'model', owned_by: 'dev-ai-mock' }))
        })
      )
    }
    if (req.method !== 'POST' || !['/v1/chat/completions', '/v1/responses'].includes(url.pathname)) {
      return json(res, 404, { error: { type: 'not_found', message: 'dev ai mock route not found' } })
    }
    const body = await readJson(req)
    const model = String(body?.model || 'unknown-model')
    const scenario = resolveScenario(model, req, url)
    return withPermit(req, res, model, scenario, () => handleCompletion(req, res, url.pathname, body, scenario))
  } catch (error) {
    if (!res.headersSent) json(res, 400, { error: { type: 'invalid_request_error', message: String(error?.message || error) } })
  }
})

server.on('clientError', (_error, socket) => socket.destroy())
server.listen({ host, port }, () => {
  process.stdout.write(`[dev-ai-mock] listening on http://${host}:${port}\n`)
})

for (const signal of ['SIGINT', 'SIGTERM']) {
  process.on(signal, () => server.close(() => process.exit(0)))
}

async function controlRequest(req, res, url) {
  if (req.method === 'GET' && url.pathname === '/__mock__/scenarios') return json(res, 200, publicState())
  if (req.method === 'POST' && url.pathname === '/__mock__/reset') {
    state.models = {}
    state.defaultScenario = 'success'
    state.maxConcurrency = 4
    state.requests = []
    return json(res, 200, publicState())
  }
  if (req.method === 'PUT' && url.pathname === '/__mock__/scenarios') {
    const body = await readJson(req)
    applyConfig(body)
    return json(res, 200, publicState())
  }
  return json(res, 404, { error: { type: 'not_found', message: 'dev ai mock control route not found' } })
}

function applyConfig(body) {
  if (!body || typeof body !== 'object' || Array.isArray(body)) throw new Error('scenario config must be an object')
  if (body.default !== undefined) state.defaultScenario = normalizeScenario(body.default)
  if (body.defaultScenario !== undefined) state.defaultScenario = normalizeScenario(body.defaultScenario)
  if (body.maxConcurrency !== undefined) state.maxConcurrency = positiveInt(body.maxConcurrency, state.maxConcurrency)
  if (body.models !== undefined) {
    if (!body.models || typeof body.models !== 'object' || Array.isArray(body.models)) throw new Error('models must be an object')
    for (const [model, scenario] of Object.entries(body.models)) state.models[String(model)] = normalizeScenario(scenario)
  }
}

function resolveScenario(model, req, url) {
  const header = req.headers['x-mock-scenario']
  if (typeof header === 'string' && header.trim()) return normalizeScenario(header)
  const query = url.searchParams.get('scenario')
  if (query) return normalizeScenario(query)
  const configured = state.models[model] ?? state.defaultScenario
  if (configured && typeof configured === 'object' && !Array.isArray(configured) && Array.isArray(configured.sequence) && configured.sequence.length) {
    return normalizeScenario(configured.sequence.shift())
  }
  return normalizeScenario(configured)
}

function normalizeScenario(value) {
  if (typeof value === 'string') return { mode: value }
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('scenario must be a string or object')
  const next = { ...value }
  next.mode = String(next.mode || 'success')
  if (Array.isArray(next.sequence)) next.sequence = next.sequence.map((item) => normalizeScenario(item))
  return next
}

function scenarioLabel(scenario) {
  return String(scenario?.mode || 'success')
}

async function withPermit(req, res, model, scenario, handler) {
  const started = Date.now()
  const entry = {
    id: state.nextRequestId++,
    model,
    scenario: scenarioLabel(scenario),
    queuedAt: new Date().toISOString(),
    status: 'queued'
  }
  state.requests.push(entry)
  trimRequests()

  const permit = await acquirePermit(req, entry)
  if (!permit) return
  const activeAt = Date.now()
  entry.status = 'active'
  entry.startedAt = new Date(activeAt).toISOString()
  entry.queueWaitMs = activeAt - started
  state.active += 1
  try {
    await handler()
    if (req.aborted || res.destroyed) {
      entry.status = 'aborted'
      entry.error = entry.error || 'client disconnected'
    } else {
      entry.status = 'completed'
    }
    entry.completedAt = new Date().toISOString()
  } catch (error) {
    entry.status = req.aborted ? 'aborted' : 'handler_error'
    entry.error = String(error?.message || error)
    if (!res.headersSent && !res.writableEnded) json(res, 502, { error: { type: 'mock_handler_error', message: entry.error } })
  } finally {
    state.active -= 1
    releaseNext()
  }
}

function acquirePermit(req, entry) {
  if (state.active < state.maxConcurrency) return Promise.resolve(true)
  return new Promise((resolve) => {
    const item = { entry, resolve }
    state.queued.push(item)
    const abort = () => {
      const index = state.queued.indexOf(item)
      if (index !== -1) state.queued.splice(index, 1)
      entry.status = 'aborted'
      entry.error = 'client disconnected while waiting for a permit'
      resolve(false)
    }
    req.once('aborted', abort)
    req.once('close', () => { if (!req.complete) abort() })
  })
}

function releaseNext() {
  if (state.active >= state.maxConcurrency) return
  const next = state.queued.shift()
  if (!next) return
  next.resolve(true)
}

async function handleCompletion(req, res, path, body, scenario) {
  const mode = scenarioLabel(scenario)
  if (mode === 'status_400' || mode === 'http_400') return json(res, 400, errorBody('invalid_request_error', 'mock bad request'))
  if (mode === 'status_401' || mode === 'http_401' || mode === 'unauthorized') return json(res, 401, errorBody('invalid_api_key', 'mock unauthorized'))
  if (mode === 'status_403' || mode === 'http_403') return json(res, 403, errorBody('insufficient_quota', 'mock forbidden'))
  if (mode === 'status_429' || mode === 'http_429' || mode === 'rate_limit') return json(res, 429, errorBody('rate_limit_error', 'mock rate limited'), { 'retry-after': '1' })
  if (mode === 'status_500' || mode === 'http_500' || mode === 'server_error') return json(res, 500, errorBody('server_error', 'mock upstream failure'))
  if (mode === 'status_503' || mode === 'http_503' || mode === 'service_unavailable') return json(res, 503, errorBody('service_unavailable', 'mock service unavailable'))
  if (mode === 'status_502' || mode === 'http_502') return json(res, 502, errorBody('bad_gateway', 'mock bad gateway'))
  if (mode === 'status_504' || mode === 'http_504') return json(res, 504, errorBody('gateway_timeout', 'mock upstream timeout'))
  if (mode === 'timeout' || mode === 'hold') {
    await waitUntilAbort(req, Number(scenario.delayMs ?? scenario.holdMs ?? 30000), res)
    if (!req.aborted) json(res, 504, errorBody('gateway_timeout', 'mock timeout elapsed'))
    return
  }

  const firstByteDelayMs = Number(scenario.firstByteDelayMs ?? (mode === 'slow_first_byte' ? 3000 : 0))
  const chunkDelayMs = Number(scenario.chunkDelayMs ?? (mode === 'stream_delay' ? 1000 : 0))
  const stream = Boolean(body?.stream) || mode === 'stream' || mode === 'stream_delay'
  const answer = challengeAnswer(body, path)
  if (firstByteDelayMs > 0) await waitUntilAbort(req, firstByteDelayMs, res)
  if (req.aborted) return

  if (path === '/v1/responses') {
    if (stream) return writeResponsesStream(req, res, body?.model, answer, chunkDelayMs)
    return json(res, 200, responsesJson(body?.model, answer))
  }
  if (!stream) return json(res, 200, chatJson(body?.model, answer))
  return writeChatStream(req, res, body?.model, answer, chunkDelayMs, mode === 'close_mid_stream')
}

async function writeChatStream(req, res, model, answer, delay, closeMidStream) {
  sseHeaders(res)
  if (!write(res, `data: ${JSON.stringify({ id: 'chatcmpl-mock', object: 'chat.completion.chunk', model, choices: [{ index: 0, delta: { role: 'assistant', content: answer }, finish_reason: null }] })}\n\n`)) return
  if (delay > 0 && !(await waitUntilAbort(req, delay, res))) return
  if (closeMidStream) return res.destroy()
  if (!write(res, `data: ${JSON.stringify({ id: 'chatcmpl-mock', object: 'chat.completion.chunk', model, choices: [{ index: 0, delta: {}, finish_reason: 'stop' }], usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 } })}\n\n`)) return
  write(res, 'data: [DONE]\n\n')
  res.end()
}

async function writeResponsesStream(req, res, model, answer, delay) {
  sseHeaders(res)
  if (!write(res, `event: response.output_text.delta\ndata: ${JSON.stringify({ type: 'response.output_text.delta', item_id: 'msg_mock', output_index: 0, content_index: 0, delta: answer })}\n\n`)) return
  if (delay > 0 && !(await waitUntilAbort(req, delay, res))) return
  if (!write(res, `event: response.completed\ndata: ${JSON.stringify(responsesJson(model, answer))}\n\n`)) return
  res.end()
}

function challengeAnswer(body, path) {
  const text = JSON.stringify(body?.messages ?? body?.input ?? body?.instructions ?? '')
  const match = text.match(/请计算\s*(\d+)\s*\+\s*(\d+)/)
  if (match) return String(Number(match[1]) + Number(match[2]))
  return path === '/v1/responses' ? 'MOCK-OK response' : 'MOCK-OK reply'
}

function chatJson(model, content) {
  return { id: 'chatcmpl-mock', object: 'chat.completion', created: Math.floor(Date.now() / 1000), model, choices: [{ index: 0, message: { role: 'assistant', content }, finish_reason: 'stop' }], usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 } }
}

function responsesJson(model, content) {
  return { id: 'resp-mock', object: 'response', status: 'completed', model, output: [{ type: 'message', role: 'assistant', content: [{ type: 'output_text', text: content }] }], usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 } }
}

function publicState() {
  return {
    service: 'dev-ai-mock-upstream',
    address: `http://${host}:${port}`,
    startedAt: state.startedAt,
    defaultScenario: state.defaultScenario,
    maxConcurrency: state.maxConcurrency,
    active: state.active,
    queued: state.queued.length,
    models: state.models,
    recentRequests: state.requests.slice(-50)
  }
}

async function readJson(req) {
  const chunks = []
  let size = 0
  for await (const chunk of req) {
    size += chunk.length
    if (size > maxRequestBytes) throw new Error('request body too large')
    chunks.push(chunk)
  }
  if (!chunks.length) return {}
  const text = Buffer.concat(chunks).toString('utf8')
  try { return JSON.parse(text) } catch { throw new Error('request body must be valid JSON') }
}

function waitUntilAbort(req, milliseconds, res) {
  return new Promise((resolve) => {
    if (req.aborted) return resolve(false)
    const timer = setTimeout(() => { cleanup(); resolve(true) }, Math.max(0, milliseconds))
    const abort = () => { clearTimeout(timer); cleanup(); resolve(false) }
    // IncomingMessage emits `close` after a fully-read request body as well.
    // That is not a client cancellation, so only treat it as abort when the
    // request is incomplete or explicitly marked aborted.
    const onClose = () => { if (req.aborted || !req.complete) abort() }
    const onResponseClose = () => { if (!res.writableEnded) abort() }
    const cleanup = () => {
      req.off('aborted', abort).off('close', onClose)
      res.off('close', onResponseClose)
    }
    req.once('aborted', abort)
    req.once('close', onClose)
    res.once('close', onResponseClose)
  })
}

function write(res, value) {
  if (res.destroyed || res.writableEnded) return false
  try { return res.write(value) } catch { return false }
}

function sseHeaders(res) {
  res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache', connection: 'keep-alive' })
}

function json(res, status, body, headers = {}) {
  if (res.destroyed || res.writableEnded) return
  const payload = JSON.stringify(body)
  res.writeHead(status, {
    'content-type': 'application/json',
    'content-length': Buffer.byteLength(payload),
    connection: 'close',
    ...headers
  })
  res.end(payload, 'utf8')
}

function errorBody(type, message) { return { error: { type, message } } }

function trimRequests() {
  if (state.requests.length > 200) state.requests.splice(0, state.requests.length - 200)
}

function positiveInt(value, fallback) {
  const parsed = Number.parseInt(String(value ?? ''), 10)
  return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback
}
