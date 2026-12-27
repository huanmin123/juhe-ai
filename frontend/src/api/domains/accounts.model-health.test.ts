import type { InternalAxiosRequestConfig } from 'axios'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { http } from '../http'
import { accountsApi, myAccountsApi } from './accounts'

interface CapturedRequest {
  method: string
  url: string
  params?: unknown
  data?: unknown
  timeout?: unknown
  signal?: unknown
}

const originalAdapter = http.defaults.adapter
let requests: CapturedRequest[] = []

beforeEach(() => {
  requests = []
  http.defaults.adapter = async (config: InternalAxiosRequestConfig) => {
    requests.push({
      method: String(config.method ?? '').toUpperCase(),
      url: String(config.url ?? ''),
      params: config.params,
      data: config.data,
      timeout: config.timeout,
      signal: config.signal
    })
    return { data: { data: { id: 'task-1', accountId: 'a-1', status: 'queued' } }, status: 202, statusText: 'Accepted', headers: {}, config }
  }
})

afterEach(() => {
  http.defaults.adapter = originalAdapter
})

function lastRequest(): CapturedRequest {
  return requests[requests.length - 1]
}

function payloadOf(request: CapturedRequest): Record<string, unknown> {
  return JSON.parse(String(request.data)) as Record<string, unknown>
}

describe('model health API', () => {
  it('management view reads summary/detail with query params', async () => {
    await accountsApi.modelHealth('a-1', {
      systemAccountId: 'sa-1',
      status: 'abnormal',
      keyword: 'gpt',
      page: 1,
      pageSize: 200
    })
    expect(lastRequest().method).toBe('GET')
    expect(lastRequest().url).toBe('/accounts/a-1/model-health')
    expect(lastRequest().params).toEqual({
      systemAccountId: 'sa-1',
      status: 'abnormal',
      keyword: 'gpt',
      page: 1,
      pageSize: 200
    })
  })

  it('verification posts the exact health target and disables timeout', async () => {
    const controller = new AbortController()
    await accountsApi.verifyModelHealth('a-1', {
      model: 'gpt-4o',
      protocol: 'chat_completions',
      mode: 'chat_json',
      expectedConfigRevision: 7
    }, { systemAccountId: 'sa-1' }, { signal: controller.signal })
    expect(lastRequest().method).toBe('POST')
    expect(lastRequest().url).toBe('/accounts/a-1/model-health/verify')
    expect(lastRequest().timeout).toBe(0)
    expect(lastRequest().signal).toBe(controller.signal)
    expect(lastRequest().params).toEqual({ systemAccountId: 'sa-1' })
    expect(payloadOf(lastRequest())).toEqual({
      model: 'gpt-4o',
      protocol: 'chat_completions',
      mode: 'chat_json',
      expectedConfigRevision: 7
    })
  })

  it('self view uses my-accounts paths', async () => {
    await myAccountsApi.modelHealth('a-1')
    expect(lastRequest().url).toBe('/my-accounts/a-1/model-health')
    await myAccountsApi.verifyModelHealth('a-1', {
      model: 'gpt-4o',
      protocol: 'chat_completions',
      mode: 'chat_json'
    })
    expect(lastRequest().url).toBe('/my-accounts/a-1/model-health/verify')
    expect(lastRequest().timeout).toBe(0)
  })
})
