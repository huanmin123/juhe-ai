import type { InternalAxiosRequestConfig } from 'axios'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { http } from '../http'
import { proxiesApi, proxyPoolsApi } from './proxies'

interface CapturedRequest {
  method: string
  url: string
  params?: unknown
  data?: unknown
  timeout?: unknown
  paramsSerializer?: unknown
}

const originalAdapter = http.defaults.adapter
let requests: CapturedRequest[] = []
let responseData: unknown = {}

/** 替换 axios adapter：捕获请求形状并返回可配置的 `{ data: { data } }` 响应。 */
function installCaptureAdapter(data: unknown = {}): void {
  responseData = data
  requests = []
  http.defaults.adapter = async (config: InternalAxiosRequestConfig) => {
    requests.push({
      method: String(config.method ?? '').toUpperCase(),
      url: String(config.url ?? ''),
      params: config.params,
      data: config.data,
      timeout: config.timeout,
      paramsSerializer: config.paramsSerializer
    })
    return { data: { data: responseData }, status: 200, statusText: 'OK', headers: {}, config }
  }
}

function requestShapes(): Array<[string, string]> {
  return requests.map((request) => [request.method, request.url])
}

beforeEach(() => installCaptureAdapter())
afterEach(() => {
  http.defaults.adapter = originalAdapter
})

describe('proxiesApi 请求形状', () => {
  it('各方法发出正确的 method 与 URL', async () => {
    await proxiesApi.list()
    await proxiesApi.options()
    await proxiesApi.create({ name: '代理' })
    await proxiesApi.update('p-1', { name: '改名' })
    await proxiesApi.test('p-1')
    await proxiesApi.delete('p-1')
    expect(requestShapes()).toEqual([
      ['GET', '/proxies'],
      ['GET', '/proxies/options'],
      ['POST', '/proxies'],
      ['PATCH', '/proxies/p-1'],
      ['POST', '/proxies/p-1/test'],
      ['DELETE', '/proxies/p-1']
    ])
  })

  it('options 仅发送 keyword/limit/selectedPoolIds 并使用裸重复键序列化', async () => {
    await proxiesApi.options({
      keyword: ' 池 ',
      limit: 5,
      selectedPoolIds: [' pool-b ', 'pool-a', 'pool-b', ''],
      // 已退役字段即使由过渡调用方传入也不得发出
      selectedIds: ['legacy'],
      kinds: ['profile', 'pool']
    } as Parameters<typeof proxiesApi.options>[0])
    expect(requests[0].params).toEqual({ keyword: '池', limit: 5, selectedPoolIds: ['pool-a', 'pool-b'] })
    expect(requests[0].paramsSerializer).toEqual({ indexes: null })
  })

  it('options 无有效参数时不发送 params', async () => {
    await proxiesApi.options({ keyword: '   ', selectedPoolIds: [' '] })
    expect(requests[0].params).toBeUndefined()
  })

  it('member-options 已退役（proxyPoolsApi 不再提供 memberOptions）', () => {
    expect('memberOptions' in proxyPoolsApi).toBe(false)
  })

  it('test 使用 120s 长超时', async () => {
    await proxiesApi.test('p-1')
    expect(requests[0].timeout).toBe(120000)
  })

  it('list 透传查询参数', async () => {
    await proxiesApi.list({ page: 1, keyword: 'k' })
    expect(requests[0].params).toEqual({ page: 1, keyword: 'k' })
  })
})
