import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { ConnectorCredentialField, ConnectorOption } from '@/api/domains/connectorOptions'
import { resetConnectorOptionsCache } from './accountConnectorCredentialFields'
import { useConnectorCredentialFields } from './useConnectorCredentialFields'

const { list } = vi.hoisted(() => ({ list: vi.fn() }))

vi.mock('@/api/client', () => ({
  api: {
    connectorOptions: {
      list: (...args: unknown[]) => list(...args)
    }
  }
}))

const tierField: ConnectorCredentialField = {
  key: 'tier_id',
  label: '额度层级',
  inputType: 'select',
  required: false,
  sensitive: false,
  options: [{ value: 'gcp_standard', label: 'GCP Standard' }],
  defaultValue: 'gcp_standard'
}

const connectorOption = (overrides: Partial<ConnectorOption> = {}): ConnectorOption => ({
  connectorId: 'gemini.google_oauth.code_assist.gemini_native_v1beta',
  displayName: 'Gemini · code_assist',
  domains: ['chat'],
  vendorCode: 'gemini',
  driverCode: 'gemini',
  accountType: 'google_oauth',
  oauthType: 'code_assist',
  protocolProfileId: 'gemini_native_v1beta',
  providerProtocolProfileId: 'profile_gemini_native_v1beta',

  defaultProtocolProfile: false,
  protocolSurfaceCode: 'gemini_native',
  credentialFields: [tierField],
  defaultBaseUrl: 'https://generativelanguage.googleapis.com/v1beta',
  oauth: { authorizationUrl: 'https://example.com/auth', refreshUrl: 'https://example.com/token', oauthType: 'code_assist' },
  defaultSupportedModels: [],
  endpointModeCombos: [],
  ...overrides
})

function useFields(identityKey = 'gemini\ngoogle_oauth\ncode_assist\nprofile_gemini_native_v1beta') {
  return useConnectorCredentialFields({
    domain: () => 'chat',
    enabled: () => true,
    identityKey: () => identityKey,
    identity: () => ({
      vendorCode: 'gemini',
      accountType: 'google_oauth',
      oauthType: 'code_assist',
      profileId: 'profile_gemini_native_v1beta'
    })
  })
}

describe('useConnectorCredentialFields', () => {
  beforeEach(() => {
    resetConnectorOptionsCache()
    list.mockReset()
  })

  it('加载成功后返回连接器凭据字段', async () => {
    list.mockResolvedValue([connectorOption()])
    const { fields, loaded, loading, error } = useFields()
    await vi.waitFor(() => expect(loading.value).toBe(false))
    expect(fields.value).toEqual([tierField])
    expect(loaded.value).toBe(true)
    expect(error.value).toBeUndefined()
  })

  it('加载失败保留原始错误并允许重试', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const failure = new Error('connector options unavailable')
    list.mockRejectedValueOnce(failure)
    const { fields, loaded, loading, error, retry } = useFields()
    await vi.waitFor(() => expect(error.value).toBe(failure))
    expect(loading.value).toBe(false)
    expect(loaded.value).toBe(false)
    expect(fields.value).toEqual([])

    list.mockResolvedValueOnce([connectorOption()])
    await retry()
    expect(error.value).toBeUndefined()
    expect(loaded.value).toBe(true)
    expect(fields.value).toEqual([tierField])
    consoleError.mockRestore()
  })

  it('身份未命中时 loaded=false 且不报错', async () => {
    list.mockResolvedValue([connectorOption()])
    const state = useConnectorCredentialFields({
      domain: () => 'chat',
      enabled: () => true,
      identityKey: () => 'gpt oauth',
      identity: () => ({ vendorCode: 'gpt', accountType: 'oauth' })
    })
    await vi.waitFor(() => expect(state.loading.value).toBe(false))
    expect(state.loaded.value).toBe(false)
    expect(state.fields.value).toEqual([])
    expect(state.error.value).toBeUndefined()
  })
})
