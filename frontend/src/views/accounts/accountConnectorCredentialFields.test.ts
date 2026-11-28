import { describe, expect, it } from 'vitest'

import type { ConnectorCredentialField, ConnectorOption } from '@/api/domains/connectorOptions'
import {
  connectorCredentialDefaultValue,
  connectorCredentialField,
  connectorCredentialFieldRequired,
  connectorCredentialOptions,
  connectorOptionForIdentity
} from './accountConnectorCredentialFields'

const connectorOption = (overrides: Partial<ConnectorOption>): ConnectorOption => ({
  connectorId: 'gemini.google_oauth.code_assist.gemini_native_v1beta',
  displayName: 'Gemini · 原生 v1beta · Google OAuth · code_assist',
  domains: ['chat'],
  vendorCode: 'gemini',
  driverCode: 'gemini',
  accountType: 'google_oauth',
  oauthType: 'code_assist',
  protocolProfileId: 'gemini_native_v1beta',
  providerProtocolProfileId: 'profile_gemini_native_v1beta',

  defaultProtocolProfile: false,
  protocolSurfaceCode: 'gemini_native',
  credentialFields: [],
  defaultBaseUrl: 'https://generativelanguage.googleapis.com/v1beta',
  oauth: { authorizationUrl: 'https://accounts.google.com/o/oauth2/v2/auth', refreshUrl: 'https://oauth2.googleapis.com/token', oauthType: 'code_assist' },
  defaultSupportedModels: [],
  endpointModeCombos: [],
  ...overrides
})

const tierField: ConnectorCredentialField = {
  key: 'tier_id',
  label: '额度层级',
  inputType: 'select',
  required: false,
  sensitive: false,
  options: [
    { value: 'gcp_standard', label: 'GCP Standard' },
    { value: 'gcp_enterprise', label: 'GCP Enterprise' }
  ],
  defaultValue: 'gcp_standard'
}

const projectField: ConnectorCredentialField = {
  key: 'project_id',
  label: 'GCP Project ID',
  inputType: 'text',
  required: false,
  sensitive: false,
  requiredWhen: [{ field: 'oauthMode', values: ['access_token'] }]
}

const clientIDField: ConnectorCredentialField = {
  key: 'client_id',
  label: 'Client ID',
  inputType: 'text',
  required: false,
  sensitive: false,
  requiredWhen: [
    { field: 'oauthType', values: ['ai_studio'] },
    { field: 'oauthMode', values: ['manual', 'refresh_token'] }
  ]
}

describe('connectorOptionForIdentity', () => {
  it('按 vendor / accountType / oauthType 与 profile→preset 匹配', () => {
    const options = [
      connectorOption({}),
      connectorOption({
        connectorId: 'gemini.google_oauth.ai_studio.gemini_native_v1beta',
        oauthType: 'ai_studio'
      }),
      connectorOption({
        connectorId: 'gemini.google_oauth.code_assist.gemini_openai_chat_v1beta',
        protocolProfileId: 'gemini_openai_chat_v1beta'
      })
    ]
    const matched = connectorOptionForIdentity(options, {
      vendorCode: 'gemini',
      accountType: 'google_oauth',
      oauthType: 'ai_studio',
      preset: 'gemini_native_v1beta'
    })
    expect(matched?.connectorId).toBe('gemini.google_oauth.ai_studio.gemini_native_v1beta')
  })

  it('profile 为空时按三身份唯一匹配；不匹配返回 undefined', () => {
    const options = [connectorOption({})]
    expect(connectorOptionForIdentity(options, {
      vendorCode: 'gemini',
      accountType: 'google_oauth',
      oauthType: 'code_assist'
    })?.connectorId).toBe('gemini.google_oauth.code_assist.gemini_native_v1beta')
    expect(connectorOptionForIdentity(options, {
      vendorCode: 'gpt',
      accountType: 'oauth'
    })).toBeUndefined()
  })
})

describe('connector 凭据字段条件与枚举', () => {
  it('requiredWhen 多条件 AND、单条件 values OR', () => {
    expect(connectorCredentialFieldRequired(clientIDField, { oauthType: 'ai_studio', oauthMode: 'manual' })).toBe(true)
    expect(connectorCredentialFieldRequired(clientIDField, { oauthType: 'ai_studio', oauthMode: 'refresh_token' })).toBe(true)
    expect(connectorCredentialFieldRequired(clientIDField, { oauthType: 'ai_studio', oauthMode: 'access_token' })).toBe(false)
    expect(connectorCredentialFieldRequired(clientIDField, { oauthType: 'code_assist', oauthMode: 'manual' })).toBe(false)
    expect(connectorCredentialFieldRequired(projectField, { oauthMode: 'access_token' })).toBe(true)
    expect(connectorCredentialFieldRequired(projectField, { oauthMode: 'manual' })).toBe(false)
    expect(connectorCredentialFieldRequired(undefined, { oauthMode: 'access_token' })).toBe(false)
  })

  it('无条件必填优先于 requiredWhen', () => {
    const requiredField: ConnectorCredentialField = { ...tierField, required: true }
    expect(connectorCredentialFieldRequired(requiredField, {})).toBe(true)
  })

  it('options/defaultValue 与字段查找', () => {
    const fields = [projectField, tierField]
    expect(connectorCredentialField(fields, 'tier_id')).toBe(tierField)
    expect(connectorCredentialField(fields, 'missing')).toBeUndefined()
    expect(connectorCredentialOptions(tierField).map((option) => option.value)).toEqual(['gcp_standard', 'gcp_enterprise'])
    expect(connectorCredentialDefaultValue(tierField)).toBe('gcp_standard')
    expect(connectorCredentialDefaultValue({ ...tierField, defaultValue: '' })).toBe('gcp_standard')
    expect(connectorCredentialDefaultValue(undefined)).toBe('')
  })
})
