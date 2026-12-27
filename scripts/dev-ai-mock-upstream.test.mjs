import test from 'node:test'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { dirname, resolve } from 'node:path'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')

test('dev mock routes model scenarios, arithmetic probes and Responses', async (t) => {
  const { process: child, base } = await startMock()
  t.after(() => child.kill())
  await configure(base, {
    default: 'success',
    models: { broken: 'status_503', sequence: { sequence: ['status_500', 'success'] } }
  })

  const chat = await request(base, '/v1/chat/completions', {
    model: 'probe-model',
    messages: [{ role: 'user', content: '接口连通性自动测试：请计算 17+25，只回复数字' }],
    stream: false
  })
  assert.equal(chat.status, 200)
  assert.equal(chat.body.choices[0].message.content, '42')

  const broken = await request(base, '/v1/chat/completions', { model: 'broken', messages: [{ role: 'user', content: 'hi' }] })
  assert.equal(broken.status, 503)

  const response = await request(base, '/v1/responses', { model: 'probe-model', input: '请计算 7+8', stream: false })
  assert.equal(response.status, 200)
  assert.equal(response.body.output[0].content[0].text, '15')

  const stream = await fetch(`${base}/v1/chat/completions`, {
    method: 'POST', headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ model: 'probe-model', messages: [{ role: 'user', content: 'hi' }], stream: true })
  })
  assert.equal(stream.status, 200)
  assert.match(await stream.text(), /data: \[DONE\]/)
})

test('dev mock enforces a shared concurrency slot and records queue wait', async (t) => {
  const { process: child, base } = await startMock()
  t.after(() => child.kill())
  await configure(base, { maxConcurrency: 1, models: { slow: { mode: 'hold', holdMs: 80 }, fast: 'success' } })
  const start = Date.now()
  const results = await Promise.all(['slow', 'fast'].map(async (model) => {
    const response = await request(base, '/v1/chat/completions', { model, messages: [{ role: 'user', content: 'hi' }] })
    return { model, status: response.status, elapsed: Date.now() - start }
  }))
  assert.deepEqual(results.map((item) => item.status).sort((a, b) => a - b), [200, 504])
  assert.ok(results.find((item) => item.model === 'fast').elapsed >= 70)
  const state = await (await fetch(`${base}/__mock__/scenarios`)).json()
  assert.equal(state.active, 0)
  assert.equal(state.queued, 0)
  assert.ok(state.recentRequests.some((item) => item.model === 'fast' && item.queueWaitMs >= 60))
})

test('dev mock keeps slow first-byte responses in the requested JSON or SSE shape', async (t) => {
  const { process: child, base } = await startMock()
  t.after(() => child.kill())
  await configure(base, { models: { slow: { mode: 'slow_first_byte', firstByteDelayMs: 30 } } })

  const jsonResponse = await request(base, '/v1/chat/completions', {
    model: 'slow', messages: [{ role: 'user', content: 'hi' }], stream: false
  })
  assert.equal(jsonResponse.status, 200)
  assert.equal(jsonResponse.body.choices[0].message.content, 'MOCK-OK reply')

  const sseResponse = await fetch(`${base}/v1/chat/completions`, {
    method: 'POST', headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ model: 'slow', messages: [{ role: 'user', content: 'hi' }], stream: true })
  })
  assert.equal(sseResponse.status, 200)
  assert.match(await sseResponse.text(), /data: \[DONE\]/)
})

test('dev mock releases a timeout slot after the client cancels', async (t) => {
  const { process: child, base } = await startMock()
  t.after(() => child.kill())
  await configure(base, { maxConcurrency: 1, models: { cancel: { mode: 'timeout', holdMs: 500 } } })

  const controller = new AbortController()
  const pending = fetch(`${base}/v1/chat/completions`, {
    method: 'POST', headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ model: 'cancel', messages: [{ role: 'user', content: 'hi' }] }),
    signal: controller.signal
  })
  await delay(40)
  controller.abort()
  await assert.rejects(pending, (error) => error?.name === 'AbortError')
  await delay(50)

  const state = await (await fetch(`${base}/__mock__/scenarios`)).json()
  assert.equal(state.active, 0)
  assert.equal(state.queued, 0)
  assert.equal(state.recentRequests.at(-1).status, 'aborted')
})

async function startMock() {
  const port = 34000 + Math.floor(Math.random() * 1000)
  const child = spawn(process.execPath, ['scripts/dev-ai-mock-upstream.mjs'], {
    cwd: root,
    env: { ...process.env, JUHE_AI_DEV_MOCK_PORT: String(port) },
    stdio: ['ignore', 'pipe', 'pipe']
  })
  const base = `http://127.0.0.1:${port}`
  const deadline = Date.now() + 5000
  while (Date.now() < deadline) {
    try {
      const response = await fetch(`${base}/healthz`)
      if (response.ok) return { process: child, base }
    } catch {
      await delay(30)
    }
  }
  child.kill()
  throw new Error('dev AI mock did not become ready')
}

async function configure(base, body) {
  const response = await fetch(`${base}/__mock__/scenarios`, {
    method: 'PUT', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body)
  })
  assert.equal(response.status, 200)
}

async function request(base, path, body) {
  const response = await fetch(`${base}${path}`, {
    method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body)
  })
  return { status: response.status, body: await response.json() }
}
