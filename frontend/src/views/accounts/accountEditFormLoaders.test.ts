import { describe, expect, it } from 'vitest'

import {
  GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID,
  GPT_OPENAI_V1_PROFILE_ID,
  MINIMAX_OPENAI_V1_PROFILE_ID,
  VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID
} from '@/shared/providerProtocol'
import type { AccountEditBasicDetail, AccountAdvancedDetail, AccountCloneContext } from '@/types/domain'
import { proxyPoolLabelForId } from '@/shared/proxyLabelCache'

import { testProviderDefinitions } from './__testkit__/providerFixtures'
import { buildAccountBasicEditFormLoad, buildAccountCloneFormLoad, buildAccountEditFormLoad } from './accountEditFormLoaders'
import { defaultAccountForm } from './accountFormDefaults'

const providers = testProviderDefinitions()

function editDetail(partial: Partial<AccountEditBasicDetail>): AccountEditBasicDetail {
  return {
    id: 'acc_t102',
    configRevision: 1,
    ownerSystemAccountId: 'sys-root',
    driverCode: 'minimax',
    providerProtocolProfileId: '',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    name: 'T102 派生用例',
    credentials: {},
    status: 'active',
    concurrencyLimit: 20,
    rpmLimit: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: '',
    supportedModels: [{ model: 'MiniMax-M3', matchMode: 'exact' }],
    tags: [],
    healthCheckModel: 'MiniMax-M3',
    healthCheckEndpointMode: 'video_create',
    ...partial
  } as AccountEditBasicDetail
}

function basicCredentials(baseUrl = 'https://api.minimax.chat/v1'): Record<string, unknown> {
  return { base_url: baseUrl }
}

describe('buildAccountBasicEditFormLoad 档案装载（registry 唯一映射）', () => {
  it('minimax 媒体账户：详情携带 registry 派生的档案与 preset → 原样装载', () => {
    const defaults = defaultAccountForm('minimax', 'media', providers)
    const { patch } = buildAccountBasicEditFormLoad({
      account: editDetail({
        driverCode: 'minimax',
        providerProtocolProfileId: MINIMAX_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'minimax_media'
      }),
      credentials: basicCredentials(),
      defaults
    })
    expect(patch.providerCode).toBe('minimax')
    expect(patch.providerProtocolProfileId).toBe(MINIMAX_OPENAI_V1_PROFILE_ID)
    expect(patch.connectionPresetCode).toBe('minimax_media')
  })

  it('volcengine OpenSpeech 音频账户：档案/preset 原样装载（保存链直用同一 preset）', () => {
    const defaults = defaultAccountForm('volcengine', 'media', providers)
    const { patch } = buildAccountBasicEditFormLoad({
      account: editDetail({
        driverCode: 'volcengine',
        providerProtocolProfileId: VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'volcengine_openspeech',
        healthCheckEndpointMode: 'audio_speech'
      }),
      credentials: { base_url: 'https://openspeech.bytedance.com', speech_appid: 'app-1', speech_token: 'token-1' },
      defaults
    })
    expect(patch.providerCode).toBe('volcengine')
    expect(patch.providerProtocolProfileId).toBe(VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID)
    expect(patch.connectionPresetCode).toBe('volcengine_openspeech')
    expect(patch.speechAppId).toBe('app-1')
    expect(patch.speechToken).toBe('token-1')
  })

  it('详情缺档案时不前端自造身份（不再有 preset 反查补偿），保持空值由保存校验拦下', () => {
    const defaults = defaultAccountForm('minimax', 'media', providers)
    const { patch } = buildAccountBasicEditFormLoad({
      account: editDetail({ driverCode: 'minimax', providerProtocolProfileId: '', connectionPresetCode: 'minimax_media' }),
      credentials: basicCredentials(),
      defaults
    })
    expect(patch.providerCode).toBe('minimax')
    expect(patch.providerProtocolProfileId).toBe('')
    expect(patch.connectionPresetCode).toBe('minimax_media')
  })

  it('已退役 generic_http 账户：编辑装载保持 fail-closed（providerCode 为空）', () => {
    const defaults = defaultAccountForm('', 'openai', providers)
    const { patch } = buildAccountBasicEditFormLoad({
      account: editDetail({
        driverCode: '',
        providerProtocolProfileId: 'profile_generic_openai_v1',
        connectionPresetCode: 'generic_openai_v1'
      }),
      credentials: { base_url: 'https://relay.example.com/v1', api_key: 'sk-relay' },
      defaults
    })
    expect(patch.providerCode).toBe('')
  })

  it('详情档案前端可识别时保持原值（已派生成功的探针表账户零回归）', () => {
    const defaults = defaultAccountForm('deepseek', 'openai', providers)
    const { patch } = buildAccountBasicEditFormLoad({
      account: editDetail({
        driverCode: 'deepseek',
        providerProtocolProfileId: 'profile_deepseek_anthropic_v1',
        connectionPresetCode: 'deepseek_anthropic_v1'
      }),
      credentials: { base_url: 'https://api.deepseek.com/anthropic/v1' },
      defaults
    })
    expect(patch.providerCode).toBe('deepseek')
    expect(patch.providerProtocolProfileId).toBe('profile_deepseek_anthropic_v1')
  })

  it('未知 preset 且无供应商身份：fail-closed，providerCode 保持空由保存校验拦下', () => {
    const defaults = defaultAccountForm('', 'openai', providers)
    const { patch } = buildAccountBasicEditFormLoad({
      account: editDetail({
        driverCode: '',
        providerProtocolProfileId: '',
        connectionPresetCode: 'future_preset_v9'
      }),
      credentials: { base_url: 'https://relay.example.com/v1' },
      defaults
    })
    expect(patch.providerCode).toBe('')
  })
})

describe('buildAccountCloneFormLoad 档案装载（registry 唯一映射）', () => {
  function cloneContext(partial: Partial<AccountCloneContext>): AccountCloneContext {
    return {
      id: 'acc_t102',
      configRevision: 1,
      driverCode: 'minimax',
      providerProtocolProfileId: '',
      protocolCode: 'openai',
      protocolVersion: 'v1',
      name: '克隆源',
      status: 'active',
      credentialOptions: { base_url: 'https://api.minimax.chat/v1' },
      concurrencyLimit: 20,
      rpmLimit: 0,
      priority: 0,
      superPriorityEnabled: false,
      fallbackEnabled: false,
      clientCompatibility: '',
      supportedModels: [{ model: 'MiniMax-M3', matchMode: 'exact' }],
      tags: [],
      healthCheckModel: 'MiniMax-M3',
      healthCheckEndpointMode: 'video_create',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false,
      ...partial
    } as AccountCloneContext
  }

  it('minimax 克隆源：详情携带档案与 preset → 原样装载', () => {
    const defaults = defaultAccountForm('minimax', 'media', providers)
    const { patch } = buildAccountCloneFormLoad({
      account: cloneContext({
        driverCode: 'minimax',
        providerProtocolProfileId: MINIMAX_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'minimax_media'
      }),
      defaults,
      providers
    })
    expect(patch.providerCode).toBe('minimax')
    expect(patch.providerProtocolProfileId).toBe(MINIMAX_OPENAI_V1_PROFILE_ID)
    expect(patch.connectionPresetCode).toBe('minimax_media')
  })

  it('generic 克隆源（无 preset 字段、vendor 空）：fail-closed 保持 providerCode 空', () => {
    const defaults = defaultAccountForm('', 'openai', providers)
    const { patch } = buildAccountCloneFormLoad({
      account: cloneContext({ driverCode: '', providerProtocolProfileId: 'profile_generic_openai_v1' }),
      defaults,
      providers
    })
    expect(patch.providerCode).toBe('')
  })

  it('OpenSpeech 克隆源：按详情档案原样装载（不再落 vendor 默认 Ark）', () => {
    const defaults = defaultAccountForm('volcengine', 'media', providers)
    const { patch } = buildAccountCloneFormLoad({
      account: cloneContext({
        driverCode: 'volcengine',
        providerProtocolProfileId: VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'volcengine_openspeech'
      }),
      defaults,
      providers
    })
    expect(patch.providerCode).toBe('volcengine')
    expect(patch.providerProtocolProfileId).toBe(VOLCENGINE_OPENSPEECH_OPENAI_V1_PROFILE_ID)
    expect(patch.connectionPresetCode).toBe('volcengine_openspeech')
  })

  it('详情档案缺失时不前端补偿：档案保持空、preset 原样装载', () => {
    const defaults = defaultAccountForm('minimax', 'media', providers)
    const { patch } = buildAccountCloneFormLoad({
      account: cloneContext({ driverCode: 'minimax', providerProtocolProfileId: '', connectionPresetCode: 'minimax_media' }),
      defaults,
      providers
    })
    expect(patch.providerProtocolProfileId).toBe('')
    expect(patch.connectionPresetCode).toBe('minimax_media')
  })

  it('克隆源协议：目标档案声明该面时继承，未声明时回落目标档案首个声明面', () => {
    const inherited = buildAccountCloneFormLoad({
      account: cloneContext({
        driverCode: 'gpt',
        providerProtocolProfileId: GPT_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'gpt_openai_v1',
        protocolFace: 'responses'
      }),
      defaults: defaultAccountForm('gpt', 'openai', providers),
      providers
    }).patch
    expect(inherited.protocolFace).toBe('responses')

    // 目标档案只声明 Chat：来源 Responses 不继承，回落目标档案首面（克隆
    // 载荷必须携带一个协议，不存在「全部面」）。xai 已于 2026-12-01 后补
    // 取证批声明 Responses，改用仍为 Chat-only 的 Gemini OpenAI Chat 档案。
    const narrowed = buildAccountCloneFormLoad({
      account: cloneContext({
        driverCode: 'gemini',
        providerProtocolProfileId: GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID,
        connectionPresetCode: 'gemini_openai_chat_v1beta',
        protocolFace: 'responses'
      }),
      defaults: defaultAccountForm('gemini', 'openai', providers, GEMINI_OPENAI_CHAT_V1BETA_PROFILE_ID),
      providers
    }).patch
    expect(narrowed.protocolFace).toBe('chat_completions')
  })
})

describe('代理池绑定装载池-only（代理池设计 D5）', () => {
  const retiredDirectProxyKey = ['proxy', 'Profile', 'Id'].join('')

  function advancedDetail(partial: Partial<AccountAdvancedDetail> = {}): AccountAdvancedDetail {
    return {
      id: 'acc_pool_load',
      configRevision: 2,
      accessType: 'owner',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false,
      expeditedRecoveryEnabled: false,
      expeditedOverLimit: false,
      ...partial
    }
  }

  it('编辑详情：回填配置的 proxyPoolId 并按池名回填池标签缓存，不回填有效成员或直连字段', () => {
    const defaults = defaultAccountForm('minimax', 'media', providers)
    const { patch } = buildAccountEditFormLoad({
      account: editDetail({
        driverCode: 'minimax',
        providerProtocolProfileId: MINIMAX_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'minimax_media'
      }),
      advanced: advancedDetail({
        proxyPoolId: 'pool-edit-load-1',
        proxyPoolName: '编辑回填池',
        proxyMemberProfileId: 'member-edit-1',
        proxyMemberProfileName: '有效成员一'
      }),
      credentials: basicCredentials(),
      defaults
    })
    expect(patch.proxyPoolId).toBe('pool-edit-load-1')
    expect(Object.keys(patch)).not.toContain(retiredDirectProxyKey)
    expect(proxyPoolLabelForId('pool-edit-load-1')).toBe('编辑回填池')
  })

  it('克隆上下文：复制配置的 proxyPoolId 并按池名回填池标签缓存，不复制有效成员', () => {
    const defaults = defaultAccountForm('minimax', 'media', providers)
    const account: AccountCloneContext = {
      id: 'acc_pool_clone',
      configRevision: 1,
      driverCode: 'minimax',
      providerProtocolProfileId: MINIMAX_OPENAI_V1_PROFILE_ID,
      protocolCode: 'openai',
      protocolVersion: 'v1',
      name: '池克隆源',
      status: 'active',
      credentialOptions: { base_url: 'https://api.minimax.chat/v1' },
      concurrencyLimit: 20,
      rpmLimit: 0,
      priority: 0,
      superPriorityEnabled: false,
      fallbackEnabled: false,
      clientCompatibility: 'openai_standard',
      supportedModels: [{ model: 'MiniMax-M3', matchMode: 'exact' }],
      tags: [],
      healthCheckModel: 'MiniMax-M3',
      healthCheckEndpointMode: 'video_create',
      connectionPresetCode: 'minimax_media',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false,
      proxyPoolId: 'pool-clone-load-1',
      proxyPoolName: '克隆来源池'
    }
    const { patch } = buildAccountCloneFormLoad({ account, defaults, providers })
    expect(patch.proxyPoolId).toBe('pool-clone-load-1')
    expect(Object.keys(patch)).not.toContain(retiredDirectProxyKey)
    expect(proxyPoolLabelForId('pool-clone-load-1')).toBe('克隆来源池')
  })
})
