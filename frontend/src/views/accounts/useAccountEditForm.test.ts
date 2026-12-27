import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { computed, createApp, defineComponent, h, nextTick, ref, watch, type Ref } from 'vue'

import {
  MINIMAX_OPENAI_V1_PROFILE_ID,
  OPENAI_CHAT_COMPLETIONS_FAMILY,
  OPENAI_TTS_FAMILY,
  OPENAI_VIDEO_GENERATION_FAMILY,
  VOLCENGINE_OPENAI_V1_PROFILE_ID
} from '@/shared/providerProtocol'
import { api } from '@/api/client'
import { proxyPoolLabelForId } from '@/shared/proxyLabelCache'
import type { AccountAdvancedDetail, AccountCloneContext, AccountEditBasicDetail, AccountListItem, ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import { applyMediaCreateDefaults } from './accountMediaCreateDefaults'
import { testGenericProvider, testProviderDefinitions } from './__testkit__/providerFixtures'
import {
  applyProviderDefinitionDefaultsAfterLoad,
  useAccountEditForm,
  type ProviderDefaultState,
  type UseAccountEditFormOptions
} from './useAccountEditForm'

// ---- 夹具：基座外媒体供应商（投影装配结果之外的受控 detail 定义） ----

function mediaProfile(input: { id: string; presetCode?: string; providerCode: string; baseUrl: string; families: Array<{ code: string; name: string }>; protocolFamily?: ProviderProtocolProfileDefinition['protocolFamily'] }): ProviderProtocolProfileDefinition {
  return {
    id: input.id,
    presetCode: input.presetCode ?? '',
    providerCode: input.providerCode,
    name: `${input.providerCode} OpenAI v1`,
    enabled: true,
    protocolCode: 'openai',
    protocolVersion: 'v1',
    baseUrl: input.baseUrl,
    defaultHealthCheckModel: '',
    protocolFamily: input.protocolFamily ?? 'openai',
    capabilities: [],
    endpointFamilies: input.families
  }
}

function mediaProviderDefinition(input: Parameters<typeof mediaProfile>[0]): ProviderDefinition {
  const profile = mediaProfile(input)
  return {
    id: `provider-${input.providerCode}`,
    code: input.providerCode,
    name: `${input.providerCode} 名称`,
    enabled: true,
    defaultProtocolProfileId: profile.id,
    protocolCode: profile.protocolCode,
    protocolVersion: profile.protocolVersion,
    baseUrl: profile.baseUrl,
    defaultHealthCheckModel: '',
    defaultSupportedModels: [],
    capabilities: [],
    protocolProfiles: [profile]
  }
}

const volcengineDefinition = mediaProviderDefinition({
  id: VOLCENGINE_OPENAI_V1_PROFILE_ID,
  providerCode: 'volcengine',
  baseUrl: 'https://ark.cn-beijing.volces.com/api/v3',
  families: [
    { code: OPENAI_CHAT_COMPLETIONS_FAMILY, name: 'Chat Completions' },
    { code: OPENAI_VIDEO_GENERATION_FAMILY, name: 'Video Generation' },
    { code: OPENAI_TTS_FAMILY, name: 'TTS' }
  ]
})

const minimaxDefinition = mediaProviderDefinition({
  id: MINIMAX_OPENAI_V1_PROFILE_ID,
  providerCode: 'minimax',
  protocolFamily: 'media',
  baseUrl: 'https://api.minimaxi.chat/v1',
  families: [
    { code: OPENAI_VIDEO_GENERATION_FAMILY, name: 'Video Generation' },
    { code: OPENAI_TTS_FAMILY, name: 'TTS' }
  ]
})

// ---- 受控 detail 加载器：模拟 ensureProviderDefinition 的「全局代次顶掉在途
// 请求 → 被顶掉的请求以 undefined 结束」语义（B3 第二入口）。 ----

function racingDefinitionLoader(definitions: ProviderDefinition[]) {
  const byCode = new Map(definitions.map((definition) => [definition.code, definition]))
  const settleFns = new Map<string, (definition: ProviderDefinition) => void>()
  let providerDefinitionsRef: Ref<ProviderDefinition[]> | undefined
  let requestSeq = 0
  return {
    // 绑定表单实际读取的完整定义缓存（useAccountListData.providerDefinitions 的替身）。
    bind(providerDefinitions: Ref<ProviderDefinition[]>): void {
      providerDefinitionsRef = providerDefinitions
    },
    ensure: (code: string): Promise<ProviderDefinition | undefined> => {
      const requestId = ++requestSeq
      return new Promise((resolve) => {
        settleFns.set(code, (definition) => {
          // 全局代次被后续请求顶掉：本请求不落缓存、以 undefined 结束。
          if (requestId !== requestSeq) {
            resolve(undefined)
            return
          }
          if (providerDefinitionsRef) {
            providerDefinitionsRef.value = [
              ...providerDefinitionsRef.value.filter((provider) => provider.code !== code),
              definition
            ]
          }
          resolve(definition)
        })
      })
    },
    settle: (code: string) => {
      const definition = byCode.get(code)
      if (!definition) throw new Error(`夹具缺少供应商定义：${code}`)
      settleFns.get(code)?.(definition)
    }
  }
}

// ---- 挂载 harness：useAccountEditForm + 模拟媒体表单的域默认 watch
//（统一向导新建态同一触发源，复用提取后的同一纯函数）。 ----

type EditFormContext = ReturnType<typeof useAccountEditForm>

function mountMediaEditForm(
  buildEnsure: (providerDefinitions: Ref<ProviderDefinition[]>) => UseAccountEditFormOptions['ensureProviderDefinition'],
  capabilityDomain: Ref<'chat' | 'video' | 'audio' | 'image'> = ref('chat'),
  overrides: Partial<UseAccountEditFormOptions> = {}
) {
  const providers = ref<ProviderDefinition[]>([...testProviderDefinitions(), testGenericProvider()])
  const providerDefinitions = ref<ProviderDefinition[]>([])
  const accounts = ref([])
  const groups = ref([])
  const systemAccounts = ref([])
  let context: EditFormContext | undefined
  const app = createApp(defineComponent({
    setup() {
      context = useAccountEditForm({
        accountScopeParams: computed(() => undefined),
        accounts,
        capabilityDomain: computed(() => capabilityDomain.value),
        connectorCatalogError: ref(undefined),
        connectorCatalogLoading: ref(false),
        ensureConnectorCatalog: async () => {},
        extractApiErrorMessage: (_error, fallback) => fallback,
        groupIdForAccount: () => undefined,
        groups,
        isManagementView: computed(() => false),
        ensureProviderDefinition: buildEnsure(providerDefinitions),
        loadGroupOptions: async () => {},
        loadData: async () => {},
        refreshAccountMutationRows: async () => {},
        providerDefinitions,
        providers,
        systemAccounts,
        ...overrides
      })
      // 模拟统一向导新建态域默认 watch（编辑态不重放；用例不触发
      // 域外类型回退分支，故省略 select-type-choice 回退）。
      // 五域退役后检查形态按域默认派生依赖 form.capabilityDomain 同步
      //（真实同步在 AccountEditModal 的域 watch），此处与域默认落位同一
      // 触发源补齐，避免 resetForm 重置后被内部 watch 按 chat 分支归位。
      watch(
        [context.modalOpen, context.editingId, () => context!.form.providerCode, () => context!.form.providerProtocolProfileId, () => context!.form.protocolFamily],
        () => {
          if (!context!.modalOpen.value || context!.editingId.value) return
          if (!context!.form.protocolFamily) return
          context!.form.capabilityDomain = capabilityDomain.value
          if (capabilityDomain.value !== 'chat') {
            // 五域协议由能力域唯一决定（AccountEditModal D3 watch 的测试镜像）。
            context!.form.protocolFace = capabilityDomain.value
            context!.form.protocols = [capabilityDomain.value]
            context!.form.testProtocol = capabilityDomain.value
          }
          applyMediaCreateDefaults(context!.form, {
            capabilityDomain: capabilityDomain.value,
            providerCode: context!.form.providerCode,
            profile: context!.selectedProtocolProfile.value
          })
        }
      )
      return () => h('div')
    }
  }))
  const container = document.createElement('div')
  document.body.appendChild(container)
  app.mount(container)
  return {
    ctx: context as EditFormContext,
    unmount: () => {
      app.unmount()
      container.remove()
    }
  }
}

async function flushTicks(times = 3): Promise<void> {
  for (let index = 0; index < times; index += 1) {
    await nextTick()
  }
}

// ---- 五域协议投影夹具（2026-12-02 五域协议选择）：按任务登记表给档案补
// domainProtocols，测试只覆盖界面派生与切换联动，不另建生产清单。 ----
type TestDomain = 'video' | 'audio' | 'image' | 'embedding' | 'rerank'
type TestDomainProtocols = Partial<Record<TestDomain, { code: string; label: string }>>

const GENERIC_COMPATIBLE = '通用中转（OpenAI 兼容）'
const DOMAIN_PROTOCOLS_BY_PRESET: Record<string, TestDomainProtocols> = {
  generic_openai_v1: {
    video: { code: 'openai_videos', label: GENERIC_COMPATIBLE },
    audio: { code: 'openai_audio', label: GENERIC_COMPATIBLE },
    image: { code: 'openai_images', label: GENERIC_COMPATIBLE },
    embedding: { code: 'openai_embeddings', label: GENERIC_COMPATIBLE },
    rerank: { code: 'openai_rerank', label: GENERIC_COMPATIBLE }
  },
  gpt_openai_v1: {
    video: { code: 'openai_videos', label: GENERIC_COMPATIBLE },
    audio: { code: 'openai_audio', label: GENERIC_COMPATIBLE },
    image: { code: 'openai_images', label: GENERIC_COMPATIBLE },
    embedding: { code: 'openai_embeddings', label: GENERIC_COMPATIBLE }
  },
  xai_openai_v1: {
    video: { code: 'xai_grok_imagine', label: 'xAI · Grok Imagine' },
    image: { code: 'openai_images', label: GENERIC_COMPATIBLE }
  },
  volcengine_ark: {
    video: { code: 'volcengine_seedance', label: '火山方舟 · Seedance' },
    image: { code: 'openai_images', label: GENERIC_COMPATIBLE }
  },
  volcengine_openspeech: {
    audio: { code: 'volcengine_speech', label: '火山引擎 · 豆包语音' }
  },
  qwen_dashscope: {
    video: { code: 'qwen_wanx', label: '通义百炼 · 万相' },
    audio: { code: 'qwen_audio', label: '通义百炼 · 语音' },
    embedding: { code: 'openai_embeddings', label: GENERIC_COMPATIBLE },
    rerank: { code: 'qwen_text_rerank', label: '通义百炼 · Text Rerank' }
  },
  gemini_native_v1beta: {
    video: { code: 'gemini_veo', label: 'Gemini · Veo' },
    audio: { code: 'gemini_audio', label: 'Gemini · 语音' }
  },
  glm_general_openai_v1: {
    video: { code: 'glm_cogvideox', label: '智谱 GLM · CogVideoX' },
    audio: { code: 'glm_audio', label: '智谱 GLM · 语音' }
  },
  minimax_media: {
    video: { code: 'minimax_hailuo', label: 'MiniMax · 海螺' },
    audio: { code: 'minimax_speech', label: 'MiniMax · 语音合成' }
  }
}

function withDomainProtocols(providers: ProviderDefinition[]): ProviderDefinition[] {
  return providers.map((provider) => ({
    ...provider,
    protocolProfiles: provider.protocolProfiles.map((profile) => {
      const domainProtocols = DOMAIN_PROTOCOLS_BY_PRESET[profile.presetCode || profile.id]
      return domainProtocols ? { ...profile, domainProtocols } : profile
    })
  }))
}

function domainProviders(): Ref<ProviderDefinition[]> {
  return ref(withDomainProtocols([...testProviderDefinitions(), testGenericProvider()]))
}

beforeEach(() => {
  // 打开表单会自动加载供应商目录和映射候选，两个入口共用此 API。
  const catalog = vi.spyOn(api.providers, 'modelOptions').mockResolvedValue([])
  return () => catalog.mockRestore()
})

afterEach(() => {
  document.body.innerHTML = ''
})

describe('useAccountEditForm.selectProvider（B3：媒体供应商默认值落位）', () => {
  it('基座外媒体供应商首次选择（volcengine）：detail 返回后 type/baseUrl/域默认检查形态落位', async () => {
    const loader = racingDefinitionLoader([volcengineDefinition])
    const { ctx, unmount } = mountMediaEditForm((providerDefinitions) => {
      loader.bind(providerDefinitions)
      return loader.ensure
    }, ref('video'), { providers: ref<ProviderDefinition[]>([]) })
    try {
      await ctx.openCreate()
      ctx.selectProvider('volcengine')
      await flushTicks()
      loader.settle('volcengine')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('volcengine')
      expect(ctx.form.protocolFamily).toBe('openai')
      expect(ctx.form.providerProtocolProfileId).toBe(VOLCENGINE_OPENAI_V1_PROFILE_ID)
      expect(ctx.form.baseUrl).toBe('https://ark.cn-beijing.volces.com/api/v3')
      // 五域退役：媒体表单不持有声明集，检查形态按域默认落值。
      expect(ctx.form.supportedEndpointModes).toEqual([])
      expect(ctx.form.healthCheckEndpointMode).toBe('video_create')
      expect(ctx.form.status).toBe('pending_test')
      // 凭据段可见性条件（AccountApiKeySection v-if form.type === 'api_key'）。
      expect(ctx.isApiKeyForm.value).toBe(true)
    } finally {
      unmount()
    }
  })

  it('detail 在途的用户输入按字段保留，未触碰字段仍回填（字段级 pristine）', async () => {
    const loader = racingDefinitionLoader([volcengineDefinition])
    const { ctx, unmount } = mountMediaEditForm((providerDefinitions) => {
      loader.bind(providerDefinitions)
      return loader.ensure
    }, ref('video'), { providers: ref<ProviderDefinition[]>([]) })
    try {
      await ctx.openCreate()
      ctx.selectProvider('volcengine')
      await flushTicks()
      ctx.form.baseUrl = 'https://user.example/v1'
      loader.settle('volcengine')
      await flushTicks()
      expect(ctx.form.baseUrl).toBe('https://user.example/v1')
      expect(ctx.form.protocolFamily).toBe('openai')
      expect(ctx.form.providerProtocolProfileId).toBe(VOLCENGINE_OPENAI_V1_PROFILE_ID)
      expect(ctx.form.healthCheckEndpointMode).toBe('video_create')
      expect(ctx.isApiKeyForm.value).toBe(true)
    } finally {
      unmount()
    }
  })

  it('快速二次切换：被顶掉的 volcengine 静默让位，后选 minimax 默认值正确落位', async () => {
    const loader = racingDefinitionLoader([volcengineDefinition, minimaxDefinition])
    const { ctx, unmount } = mountMediaEditForm((providerDefinitions) => {
      loader.bind(providerDefinitions)
      return loader.ensure
    }, ref('video'), { providers: ref<ProviderDefinition[]>([]) })
    try {
      await ctx.openCreate()
      ctx.selectProvider('volcengine')
      await flushTicks()
      ctx.selectProvider('minimax')
      await flushTicks()
      // volcengine 的在途请求此时已被 minimax 请求顶掉：落 undefined，不得污染表单。
      loader.settle('volcengine')
      await flushTicks()
      loader.settle('minimax')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('minimax')
      expect(ctx.form.protocolFamily).toBe('media')
      expect(ctx.form.providerProtocolProfileId).toBe(MINIMAX_OPENAI_V1_PROFILE_ID)
      expect(ctx.form.baseUrl).toBe('https://api.minimaxi.chat/v1')
      expect(ctx.form.supportedEndpointModes).toEqual([])
      expect(ctx.form.healthCheckEndpointMode).toBe('video_create')
      expect(ctx.form.status).toBe('pending_test')
      expect(ctx.isApiKeyForm.value).toBe(true)
    } finally {
      unmount()
    }
  })
})

describe('applyProviderDefinitionDefaultsAfterLoad（B3③：definition 缺失不静默）', () => {
  const initialDefaults: ProviderDefaultState = {
    providerProtocolProfileId: '',
    connectionPresetCode: '',
    protocolFamily: 'openai',
    protocolFace: '',
    baseUrl: '',
    clientCompatibility: 'openai_standard',
    supportedEndpointModes: ['chat_json'],
    healthCheckEndpointMode: 'chat_json'
  }

  it('isCurrent 成立且首拍为空：重试一次后按权威默认值回填', async () => {
    let calls = 0
    const form: ProviderDefaultState = { ...initialDefaults, supportedEndpointModes: ['chat_json'] }
    await applyProviderDefinitionDefaultsAfterLoad({
      ensureDefinition: async () => {
        calls += 1
        return calls === 1 ? undefined : volcengineDefinition
      },
      form,
      initialDefaults,
      isCurrent: () => true,
      resolvedDefaults: () => ({
        providerProtocolProfileId: VOLCENGINE_OPENAI_V1_PROFILE_ID,
        connectionPresetCode: 'volcengine_ark',
        protocolFamily: 'openai',
        protocolFace: 'chat_completions',
        baseUrl: volcengineDefinition.baseUrl,
        clientCompatibility: 'openai_standard',
        supportedEndpointModes: [],
        healthCheckEndpointMode: 'chat_json'
      })
    })
    expect(calls).toBe(2)
    expect(form.protocolFamily).toBe('openai')
    expect(form.providerProtocolProfileId).toBe(VOLCENGINE_OPENAI_V1_PROFILE_ID)
    expect(form.baseUrl).toBe(volcengineDefinition.baseUrl)
  })

  it('definition 补全出档案时回填默认首面，不覆盖用户已选面', async () => {
    const resolvedDefaults = (): ProviderDefaultState => ({
      ...initialDefaults,
      protocolFace: 'chat_completions',
      supportedEndpointModes: ['chat_json']
    })
    const form: ProviderDefaultState = { ...initialDefaults, supportedEndpointModes: [] }
    await applyProviderDefinitionDefaultsAfterLoad({
      ensureDefinition: async () => volcengineDefinition,
      form,
      initialDefaults,
      isCurrent: () => true,
      resolvedDefaults
    })
    expect(form.protocolFace).toBe('chat_completions')

    const touchedForm: ProviderDefaultState = { ...initialDefaults, protocolFace: 'responses', supportedEndpointModes: [] }
    await applyProviderDefinitionDefaultsAfterLoad({
      ensureDefinition: async () => volcengineDefinition,
      form: touchedForm,
      initialDefaults,
      isCurrent: () => true,
      resolvedDefaults
    })
    expect(touchedForm.protocolFace).toBe('responses')
  })

  it('重试后仍为空且 isCurrent 成立：上抛错误而非静默返回', async () => {
    const form: ProviderDefaultState = { ...initialDefaults, supportedEndpointModes: [] }
    await expect(applyProviderDefinitionDefaultsAfterLoad({
      ensureDefinition: async () => undefined,
      form,
      initialDefaults,
      isCurrent: () => true,
      resolvedDefaults: () => initialDefaults
    })).rejects.toThrow('供应商定义加载失败')
  })

  it('isCurrent 不成立（用户已切走）：静默放弃且不改写表单', async () => {
    let calls = 0
    const form: ProviderDefaultState = { ...initialDefaults, supportedEndpointModes: [] }
    await applyProviderDefinitionDefaultsAfterLoad({
      ensureDefinition: async () => {
        calls += 1
        return undefined
      },
      form,
      initialDefaults,
      isCurrent: () => false,
      resolvedDefaults: () => ({
        ...initialDefaults,
        providerProtocolProfileId: 'should-not-apply',
        protocolFamily: 'openai'
      })
    })
    expect(calls).toBe(1)
    expect(form.protocolFamily).toBe('openai')
    expect(form.providerProtocolProfileId).toBe('')
  })
})

describe('useAccountEditForm.openCreate（2026-12-02 账户去供应商化）', () => {
  it('所有能力域都直接打开通用中转（generic）表单，不再按域挑供应商', async () => {
    for (const domain of ['chat', 'video', 'audio', 'image'] as const) {
      const { ctx, unmount } = mountMediaEditForm(() => async () => undefined, ref(domain))
      try {
        await ctx.openCreate()
        expect(ctx.modalOpen.value).toBe(true)
        expect(ctx.form.providerCode).toBe('generic')
        expect(ctx.form.protocolFamily).toBe('openai')
        expect(ctx.form.providerProtocolProfileId).toBe('generic_openai_v1')
        if (domain === 'chat') {
          expect(ctx.form.protocols).toEqual(['chat_completions'])
          expect(ctx.form.testProtocol).toBe('chat_completions')
        } else {
          expect(ctx.form.protocolFace).toBe(domain)
          expect(ctx.form.protocols).toEqual([domain])
          expect(ctx.form.testProtocol).toBe(domain)
        }
      } finally {
        unmount()
      }
    }
  })
})

// ---- 创建表单：协议面选择（同档案只写面，跨档案走 selectProtocol 重置链） ----

describe('useAccountEditForm.selectProtocolChoice（协议面选择）', () => {
  it('同档案换面只写测试协议，不重置 Base URL', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      const baseUrl = ctx.form.baseUrl
      ctx.selectProtocolChoice({ profileId: 'generic_openai_v1', face: 'responses' })
      expect(ctx.form.providerProtocolProfileId).toBe('generic_openai_v1')
      expect(ctx.form.protocolFace).toBe('responses')
      expect(ctx.form.testProtocol).toBe('responses')
      expect(ctx.form.protocols).toEqual(['responses'])
      expect(ctx.form.baseUrl).toBe(baseUrl)
    } finally {
      unmount()
    }
  })

  it('跨档案换面：走 selectProtocol 重置链（重置 Base URL）后写入目标面，保留支持模型', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      ctx.selectProvider('moonshot')
      await flushTicks()
      ctx.form.supportedModels = [{ model: 'kimi-k2', matchMode: 'exact' }]
      ctx.selectProtocolChoice({ profileId: 'moonshot_anthropic_v1', face: 'messages' })
      expect(ctx.form.providerProtocolProfileId).toBe('moonshot_anthropic_v1')
      expect(ctx.form.protocolFamily).toBe('anthropic')
      expect(ctx.form.protocolFace).toBe('messages')
      expect(ctx.form.baseUrl).toBe('https://api.moonshot.cn/anthropic/v1')
      expect(ctx.form.supportedModels).toEqual([{ model: 'kimi-k2', matchMode: 'exact' }])
    } finally {
      unmount()
    }
  })

  it('切换供应商重置为新供应商默认档案的首个声明面', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      ctx.selectProvider('moonshot')
      await flushTicks()
      ctx.selectProtocolChoice({ profileId: 'moonshot_openai_v1', face: 'responses' })
      expect(ctx.form.protocolFace).toBe('responses')
      ctx.selectProvider('gpt')
      await flushTicks()
      expect(ctx.form.providerProtocolProfileId).toBe('gpt_openai_v1')
      expect(ctx.form.protocolFace).toBe('chat_completions')
    } finally {
      unmount()
    }
  })

  it('创建表单打开即选中通用中转默认协议（Chat Completions）', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      expect(ctx.form.providerCode).toBe('generic')
      expect(ctx.form.protocolFace).toBe('chat_completions')
      // 单面档案同样有确定协议值，不落空。
      ctx.selectProvider('xai')
      await flushTicks()
      expect(ctx.form.protocolFace).toBe('chat_completions')
      ctx.selectProvider('anthropic')
      await flushTicks()
      expect(ctx.form.protocolFace).toBe('messages')
    } finally {
      unmount()
    }
  })

  it('五域表单：协议选择把 protocolFace 归位为域名，不写入选项的空面', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      // 域由弹窗按路由注入（D3）；generic_openai_v1 承接五域，选项 face 为空。
      ctx.form.capabilityDomain = 'image'
      ctx.selectProtocolChoice({ profileId: 'generic_openai_v1', face: '' })
      expect(ctx.form.protocolFace).toBe('image')
      // 真实弹窗的 D3 watch 会清空五域声明模式集（AccountEditModal）；本用例只覆盖
      // composable 的协议归位，不固化未被 watch 清理的中间态。
    } finally {
      unmount()
    }
  })
})

describe('useAccountEditForm 五域协议选择（2026-12-02）', () => {
  function mountDomainForm(domain: 'video' | 'audio' | 'image') {
    return mountMediaEditForm(
      () => async (code) => testProviderDefinitions().find((provider) => provider.code === code),
      ref(domain),
      { providers: domainProviders() }
    )
  }

  it('新建态候选来自投影：通用中转项默认选中；图片/向量唯一候选锁定', async () => {
    const video = mountDomainForm('video')
    try {
      await video.ctx.openCreate()
      await flushTicks()
      expect(video.ctx.form.providerCode).toBe('generic')
      expect(video.ctx.currentDomainProtocolCode.value).toBe('openai_videos')
      expect(video.ctx.domainProtocolOptions.value.map((option) => option.value)).toEqual([
        'openai_videos',
        'xai_grok_imagine',
        'gemini_veo',
        'glm_cogvideox',
        'minimax_hailuo',
        'volcengine_seedance',
        'qwen_wanx'
      ])
      expect(video.ctx.domainProtocolOptions.value[0]).toMatchObject({
        label: GENERIC_COMPATIBLE,
        providerCode: 'generic',
        providerProtocolProfileId: 'generic_openai_v1'
      })
      expect(video.ctx.domainProtocolLocked.value).toBe(false)
    } finally {
      video.unmount()
    }
    const image = mountDomainForm('image')
    try {
      await image.ctx.openCreate()
      await flushTicks()
      expect(image.ctx.domainProtocolOptions.value).toEqual([
        expect.objectContaining({ value: 'openai_images', providerCode: 'generic' })
      ])
      expect(image.ctx.domainProtocolLocked.value).toBe(true)
    } finally {
      image.unmount()
    }
  })

  it('generic → volcengine_ark：身份字段与 baseUrl 预填，API Key/分组/支持模型保留', async () => {
    const { ctx, unmount } = mountDomainForm('video')
    try {
      await ctx.openCreate()
      await flushTicks()
      ctx.form.apiKey = 'sk-first'
      ctx.form.groupId = 'group-1'
      ctx.form.group = { id: 'group-1', name: '视频分组' }
      ctx.form.notes = '保留说明'
      ctx.form.supportedModels = [{ model: 'doubao-seedance-2-0', matchMode: 'exact' }]
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('volcengine')
      expect(ctx.form.protocolFamily).toBe('openai')
      expect(ctx.form.providerProtocolProfileId).toBe('volcengine_ark')
      expect(ctx.form.connectionPresetCode).toBe('volcengine_ark')
      expect(ctx.currentDomainProtocolCode.value).toBe('volcengine_seedance')
      expect(ctx.form.baseUrl).toBe('https://ark.cn-beijing.volces.com/api/v3')
      // 多 key 退役（设计 §4）：表单只保留唯一 apiKey，协议切换不得丢失。
      expect(ctx.form.apiKey).toBe('sk-first')
      expect(ctx.form.groupId).toBe('group-1')
      expect(ctx.form.group?.name).toBe('视频分组')
      expect(ctx.form.notes).toBe('保留说明')
      expect(ctx.form.supportedModels).toEqual([{ model: 'doubao-seedance-2-0', matchMode: 'exact' }])
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
    } finally {
      unmount()
    }
  })

  it('切换到厂商原生协议：能力域保持 video，模型目录按 video modes 与目标厂商加载', async () => {
    const modelOptionsSpy = vi.mocked(api.providers.modelOptions)
    const { ctx, unmount } = mountDomainForm('video')
    try {
      await ctx.openCreate()
      await flushTicks()
      expect(ctx.form.capabilityDomain).toBe('video')
      ctx.form.baseUrl = 'https://relay.example'
      // 只审计切换协议之后的目录请求：打开表单的初始装载允许先按默认域取数。
      const catalogCallCountBeforeSwitch = modelOptionsSpy.mock.calls.length
      ctx.selectDomainProtocol('volcengine_seedance')
      // 同步断言：defaultForm 以 chat 初始化后必须立即写回域与域名协议面，
      // 不能等待 harness 的域 watch 兜底（真实弹窗 D3 同样不应被瞬时 chat 态影响）。
      expect(ctx.form.capabilityDomain).toBe('video')
      expect(ctx.form.protocolFace).toBe('video')
      expect(ctx.form.protocols).toEqual(['video'])
      expect(ctx.form.testProtocol).toBe('video')
      await flushTicks()
      expect(ctx.form.capabilityDomain).toBe('video')
      expect(ctx.form.providerCode).toBe('volcengine')
      expect(ctx.form.providerProtocolProfileId).toBe('volcengine_ark')
      const domainCatalogCalls = modelOptionsSpy.mock.calls
        .slice(catalogCallCountBeforeSwitch)
        .map(([params]) => params)
        .filter((params) => Boolean(params?.modes?.length))
      expect(domainCatalogCalls.length).toBeGreaterThan(0)
      expect(domainCatalogCalls[domainCatalogCalls.length - 1]).toMatchObject({
        providerCode: 'volcengine',
        modes: ['video']
      })
      expect(domainCatalogCalls.every((params) => params?.modes?.join(',') !== 'chat,responses')).toBe(true)
    } finally {
      unmount()
    }
  })

  it('名称跟随 Base URL：手填名保留；空名自动生成；换厂商保后缀；切回通用中转清空', async () => {
    const { ctx, unmount } = mountDomainForm('video')
    try {
      await ctx.openCreate()
      await flushTicks()
      // 用户手填名：任何协议切换都不覆盖。
      ctx.form.name = '我的视频账户'
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      expect(ctx.form.name).toBe('我的视频账户')
      ctx.selectDomainProtocol('qwen_wanx')
      await flushTicks()
      expect(ctx.form.name).toBe('我的视频账户')
      // 空名 → 切到有默认 Base URL 的厂商协议时自动生成「域名-6 位随机」。
      ctx.selectDomainProtocol('openai_videos')
      await flushTicks()
      expect(ctx.form.baseUrl).toBe('')
      ctx.form.name = ''
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      const generatedName = ctx.form.name
      expect(generatedName).toMatch(/^ark\.cn-beijing\.volces\.com-[a-z0-9]{6}$/)
      const suffix = generatedName.slice('ark.cn-beijing.volces.com-'.length)
      // 自动默认名 → 换厂商只换域名、保留后缀。
      ctx.selectDomainProtocol('qwen_wanx')
      await flushTicks()
      expect(ctx.form.name).toBe(`dashscope.aliyuncs.com-${suffix}`)
      // 切回无默认地址的通用中转：清空旧厂商默认名，避免残留。
      ctx.selectDomainProtocol('openai_videos')
      await flushTicks()
      expect(ctx.form.name).toBe('')
    } finally {
      unmount()
    }
  })

  it('显式选择的状态在协议切换后保留', async () => {
    const { ctx, unmount } = mountDomainForm('video')
    try {
      await ctx.openCreate()
      await flushTicks()
      ctx.form.status = 'disabled'
      ctx.form.statusSelectionExplicit = true
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      expect(ctx.form.status).toBe('disabled')
      expect(ctx.form.statusSelectionExplicit).toBe(true)
    } finally {
      unmount()
    }
  })

  it('标题按域协议全名显示：通用中转不带协议段，厂商原生用协议全名', async () => {
    const video = mountDomainForm('video')
    try {
      await video.ctx.openCreate()
      await flushTicks()
      expect(video.ctx.modalTitle.value).toBe('添加 通用中转 账户')
      video.ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      expect(video.ctx.modalTitle.value).toBe('添加 火山方舟 · Seedance 账户')
    } finally {
      video.unmount()
    }
    const audio = mountDomainForm('audio')
    try {
      await audio.ctx.openCreate()
      await flushTicks()
      audio.ctx.selectDomainProtocol('volcengine_speech')
      await flushTicks()
      expect(audio.ctx.modalTitle.value).toBe('添加 火山引擎 · 豆包语音 账户')
    } finally {
      audio.unmount()
    }
  })

  it('baseUrlKeptByProtocolSwitch 在 resetForm / openEdit / openClone 后归 false', async () => {
    const detail: AccountEditBasicDetail = {
      ...createdAccountDetail,
      driverCode: 'volcengine',
      providerProtocolProfileId: 'volcengine_ark',
      connectionPresetCode: 'volcengine_ark',
      protocolFamily: 'openai',
      baseUrl: 'https://ark.cn-beijing.volces.com/api/v3'
    }
    const detailSpy = vi.spyOn(api.myAccounts, 'editBasicDetail').mockResolvedValue(detail)
    const cloneSource: AccountCloneContext = {
      id: 'account-clone-base-url-hint',
      configRevision: 2,
      driverCode: 'volcengine',
      providerProtocolProfileId: 'volcengine_ark',
      protocolCode: 'openai',
      protocolVersion: 'v1',
      protocolFamily: 'openai',
      connectionPresetCode: 'volcengine_ark',
      name: '克隆来源账户',
      status: 'active',
      credentialOptions: { base_url: 'https://ark.cn-beijing.volces.com/api/v3' },
      concurrencyLimit: 1,
      rpmLimit: 0,
      priority: 0,
      superPriorityEnabled: false,
      fallbackEnabled: false,
      clientCompatibility: 'openai_standard',
      supportedModels: [{ model: 'doubao-seedance', matchMode: 'exact' }],
      tags: [],
      healthCheckModel: 'doubao-seedance',
      healthCheckEndpointMode: 'video_create',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false
    }
    const cloneSpy = vi.spyOn(api.myAccounts, 'cloneContext').mockResolvedValue(cloneSource)
    const { ctx, unmount } = mountDomainForm('video')
    // 厂商原生间手填 URL 切换才产生保留提示；先落到厂商协议再手改地址。
    const armKeptBaseUrlHint = async () => {
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      ctx.form.baseUrl = 'https://custom-relay.example/v3'
      ctx.selectDomainProtocol('qwen_wanx')
      await flushTicks()
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(true)
    }
    try {
      await ctx.openCreate()
      await flushTicks()
      await armKeptBaseUrlHint()
      await ctx.openCreate()
      await flushTicks()
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
      await armKeptBaseUrlHint()
      await ctx.openEdit(accountListRow({ id: detail.id, driverCode: 'volcengine' }))
      await flushTicks()
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
      await ctx.openCreate()
      await flushTicks()
      await armKeptBaseUrlHint()
      await ctx.openClone(accountListRow({ id: cloneSource.id, driverCode: 'volcengine' }))
      await flushTicks()
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
    } finally {
      unmount()
      detailSpy.mockRestore()
      cloneSpy.mockRestore()
    }
  })

  it('手填 URL 三规则：通用↔厂商重置；厂商↔厂商保留并提示；未手填随新档案预填', async () => {
    const { ctx, unmount } = mountDomainForm('video')
    try {
      await ctx.openCreate()
      await flushTicks()
      // 通用中转手填 → 厂商原生：重置为新档案默认。
      ctx.form.baseUrl = 'https://relay.example'
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      expect(ctx.form.baseUrl).toBe('https://ark.cn-beijing.volces.com/api/v3')
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
      // 厂商原生手填 → 厂商原生：保留并提示；用户改动后提示消失。
      ctx.form.baseUrl = 'https://custom-relay.example/v3'
      ctx.selectDomainProtocol('qwen_wanx')
      await flushTicks()
      expect(ctx.form.baseUrl).toBe('https://custom-relay.example/v3')
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(true)
      ctx.form.baseUrl = 'https://edited.example/v3'
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
      ctx.form.baseUrl = 'https://custom-relay.example/v3'
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(true)
      // 未手填（等于当前域缺省）→ 随新档案预填并清空提示；qwen 视频域缺省
      // 按 domainDefaultBaseUrls 为 api/v1 根，不是 chat 首域的 compatible-mode 根。
      ctx.form.baseUrl = 'https://dashscope.aliyuncs.com/api/v1'
      ctx.selectDomainProtocol('volcengine_seedance')
      await flushTicks()
      expect(ctx.form.baseUrl).toBe('https://ark.cn-beijing.volces.com/api/v3')
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
      ctx.selectDomainProtocol('qwen_wanx')
      await flushTicks()
      expect(ctx.form.baseUrl).toBe('https://dashscope.aliyuncs.com/api/v1')
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
      // 厂商原生手填 → 通用中转：重置为通用中转站点根（空）。
      ctx.form.baseUrl = 'https://custom-relay.example/v3'
      ctx.selectDomainProtocol('openai_videos')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('generic')
      expect(ctx.form.baseUrl).toBe('')
      expect(ctx.baseUrlKeptByProtocolSwitch.value).toBe(false)
    } finally {
      unmount()
    }
  })

  it('语音应用 Token 仅在火山引擎音频协议保留，切走清空', async () => {
    const { ctx, unmount } = mountDomainForm('audio')
    try {
      await ctx.openCreate()
      await flushTicks()
      ctx.form.speechToken = 'speech-token'
      ctx.form.speechAppId = 'speech-app'
      ctx.selectDomainProtocol('volcengine_speech')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('volcengine')
      expect(ctx.form.speechToken).toBe('speech-token')
      expect(ctx.form.speechAppId).toBe('speech-app')
      ctx.selectDomainProtocol('qwen_audio')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('qwen')
      expect(ctx.form.speechToken).toBe('')
      expect(ctx.form.speechAppId).toBe('')
    } finally {
      unmount()
    }
  })

  it('编辑态协议锁定：下拉禁用且 selectDomainProtocol 不改写表单', async () => {
    const detail: AccountEditBasicDetail = {
      ...createdAccountDetail,
      driverCode: 'volcengine',
      providerProtocolProfileId: 'volcengine_ark',
      connectionPresetCode: 'volcengine_ark',
      protocolFamily: 'openai',
      baseUrl: 'https://ark.cn-beijing.volces.com/api/v3'
    }
    const detailSpy = vi.spyOn(api.myAccounts, 'editBasicDetail').mockResolvedValue(detail)
    const { ctx, unmount } = mountDomainForm('video')
    try {
      await ctx.openEdit(accountListRow({ id: detail.id, driverCode: 'volcengine' }))
      await flushTicks()
      // 编辑态域由弹窗 D3 watch 注入（harness 只模拟新建态重放），这里手动镜像。
      ctx.form.capabilityDomain = 'video'
      expect(ctx.domainProtocolLocked.value).toBe(true)
      expect(ctx.currentDomainProtocolCode.value).toBe('volcengine_seedance')
      ctx.selectDomainProtocol('qwen_wanx')
      await flushTicks()
      expect(ctx.form.providerCode).toBe('volcengine')
      expect(ctx.form.providerProtocolProfileId).toBe('volcengine_ark')
      expect(ctx.form.baseUrl).toBe('https://ark.cn-beijing.volces.com/api/v3')
    } finally {
      unmount()
      detailSpy.mockRestore()
    }
  })
})

describe('useAccountEditForm.openEdit（协议面回填与不可变）', () => {
  it('编辑回填 detail.protocolFace；编辑态协议面选择被忽略', async () => {
    const detail = { ...createdAccountDetail, protocolFace: 'responses' }
    const detailSpy = vi.spyOn(api.myAccounts, 'editBasicDetail').mockResolvedValue(detail)
    const { ctx, unmount } = mountMediaEditForm(() => async () => undefined)
    try {
      await ctx.openEdit(accountListRow({ id: detail.id }))
      await flushTicks()
      expect(ctx.form.protocolFace).toBe('responses')
      ctx.selectProtocolChoice({ profileId: 'gpt_openai_v1', face: 'chat_completions' })
      expect(ctx.form.protocolFace).toBe('responses')
    } finally {
      unmount()
      detailSpy.mockRestore()
    }
  })
})

describe('useAccountEditForm.openClone（协议面继承）', () => {
  it('clone-context 未回传协议面时用列表行的 protocolFace 回填来源面', async () => {
    const cloneSource: AccountCloneContext = {
      id: 'account-clone-face',
      configRevision: 2,
      driverCode: 'gpt',
      providerProtocolProfileId: 'profile_gpt_openai_v1',
      protocolCode: 'openai',
      protocolVersion: 'v1',
      protocolFamily: 'openai',
      connectionPresetCode: 'gpt_openai_v1',
      name: '克隆来源账户',
      status: 'active',
      credentialOptions: { base_url: 'https://api.openai.com/v1' },
      concurrencyLimit: 1,
      rpmLimit: 0,
      priority: 0,
      superPriorityEnabled: false,
      fallbackEnabled: false,
      clientCompatibility: 'openai_standard',
      supportedModels: [{ model: 'gpt-5.2', matchMode: 'exact' }],
      tags: [],
      healthCheckModel: 'gpt-5.2',
      healthCheckEndpointMode: 'chat_json',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false
    }
    const cloneSpy = vi.spyOn(api.myAccounts, 'cloneContext').mockResolvedValue(cloneSource)
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openClone(accountListRow({
        id: cloneSource.id,
        protocolFace: 'responses',
        providerProtocolProfileId: 'profile_gpt_openai_v1'
      }))
      await flushTicks()
      expect(cloneSpy).toHaveBeenCalledWith(cloneSource.id)
      expect(ctx.form.protocolFace).toBe('responses')
    } finally {
      unmount()
      cloneSpy.mockRestore()
    }
  })
})

// ---- 列表编辑：冷会话打开编辑弹窗时的代理标签回填 ----

const createdAccountDetail: AccountEditBasicDetail = {
  id: 'account-created-new',
  configRevision: 3,
  ownerSystemAccountId: '',
  driverCode: 'gpt',
  providerProtocolProfileId: 'gpt_openai_v1',
  connectionPresetCode: 'gpt_openai_v1',
  protocolCode: 'openai',
  protocolVersion: 'v1',
  protocolFamily: 'openai',
  baseUrl: 'https://api.openai.com/v1',
  name: '后端派生的 API Key 账户',
  credentials: { api_key: 'sk-created' },
  status: 'pending_test',
  concurrencyLimit: 20,
  rpmLimit: 0,
  priority: 0,
  superPriorityEnabled: false,
  fallbackEnabled: false,
  clientCompatibility: 'openai_standard',
  supportedModels: [
    { model: 'gpt-5.5', matchMode: 'exact' },
    { model: 'gpt-5.4', matchMode: 'exact' }
  ],
  tags: [],
  healthCheckModel: 'gpt-5.4',
  healthCheckEndpointMode: 'chat_json',
  boundGroupId: 'group-created',
  boundGroupName: '默认分组'
}

function accountListRow(overrides: Partial<AccountListItem> = {}): AccountListItem {
  return {
    id: 'account-open-edit-proxy',
    driverCode: 'gpt',
    name: '代理回填账户',
    protocolFamily: 'openai',
    credentials: {},
    status: 'active',
    concurrencyLimit: 1,
    rpmLimit: 0,
    currentConcurrency: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    schedulable: true,
    ...overrides
  } as AccountListItem
}

describe('useAccountEditForm.openEdit（代理池标签回填）', () => {
  it('冷缓存打开编辑：用列表行的代理池展示字段回填标签，不依赖下拉候选加载', async () => {
    const detailSpy = vi.spyOn(api.myAccounts, 'editBasicDetail').mockResolvedValue(createdAccountDetail)
    const { ctx, unmount } = mountMediaEditForm(() => async () => undefined)
    try {
      await ctx.openEdit(accountListRow({
        id: createdAccountDetail.id,
        proxyTargetType: 'pool',
        proxyPoolId: 'pool-cold-open-edit',
        proxyPoolName: '出海代理池',
        proxyPoolEnabled: true
      }))
      await flushTicks()
      expect(detailSpy).toHaveBeenCalledWith(createdAccountDetail.id)
      expect(ctx.editingId.value).toBe(createdAccountDetail.id)
      // 代理池候选尚未加载（未展开下拉）时，编辑框也必须拿到池名而不是裸池 ID。
      expect(proxyPoolLabelForId('pool-cold-open-edit')).toBe('出海代理池')
    } finally {
      unmount()
      detailSpy.mockRestore()
    }
  })
})

describe('useAccountEditForm.openClone（代理池标签回填）', () => {
  it('冷缓存打开克隆：复制 proxyPoolId 并用列表行池名回填标签，不依赖下拉候选加载', async () => {
    const cloneSource: AccountCloneContext = {
      id: 'account-clone-proxy',
      configRevision: 2,
      driverCode: 'gpt',
      providerProtocolProfileId: 'profile_gpt_openai_v1',
      protocolCode: 'openai',
      protocolVersion: 'v1',
      protocolFamily: 'openai',
      connectionPresetCode: 'gpt_openai_v1',
      name: '克隆来源账户',
      status: 'active',
      // clone-context 只回传代理池配置绑定与池名（代理池设计 §8.4/§9.4）。
      proxyPoolId: 'pool-cold-open-clone',
      proxyPoolName: '克隆来源池',
      credentialOptions: { base_url: 'https://api.openai.com/v1' },
      concurrencyLimit: 1,
      rpmLimit: 0,
      priority: 0,
      superPriorityEnabled: false,
      fallbackEnabled: false,
      clientCompatibility: 'openai_standard',
      supportedModels: [{ model: 'gpt-5.2', matchMode: 'exact' }],
      tags: [],
      healthCheckModel: 'gpt-5.2',
      healthCheckEndpointMode: 'chat_json',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false
    }
    const cloneSpy = vi.spyOn(api.myAccounts, 'cloneContext').mockResolvedValue(cloneSource)
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openClone(accountListRow({
        id: cloneSource.id,
        proxyTargetType: 'pool',
        proxyPoolId: 'pool-cold-open-clone',
        proxyPoolName: '克隆来源池',
        proxyPoolEnabled: true
      }))
      await flushTicks()
      expect(cloneSpy).toHaveBeenCalledWith(cloneSource.id)
      expect(ctx.form.proxyPoolId).toBe('pool-cold-open-clone')
      // 代理池候选尚未加载（未展开下拉）时，克隆框也必须拿到池名而不是裸池 ID。
      expect(proxyPoolLabelForId('pool-cold-open-clone')).toBe('克隆来源池')
    } finally {
      unmount()
      cloneSpy.mockRestore()
    }
  })
})

// ---- T286：授权账户详情的协议字段透传自列表行 ----

describe('useAccountEditForm.openEdit（授权账户协议回填）', () => {
  it('授权只读弹窗用列表行的 protocolFace/protocols/testProtocol 回填表单', async () => {
    const authorizedAccountDetail: AccountAdvancedDetail = {
      id: 'account-authorized-protocols',
      configRevision: 1,
      accessType: 'authorized',
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false,
      expeditedRecoveryEnabled: false,
      expeditedOverLimit: false
    }
    const advancedSpy = vi.spyOn(api.myAccounts, 'advancedDetail').mockResolvedValue(authorizedAccountDetail)
    const { ctx, unmount } = mountMediaEditForm(() => async () => undefined)
    try {
      await ctx.openEdit(accountListRow({
        id: authorizedAccountDetail.id,
        accessType: 'authorized',
        protocolFace: 'messages',
        protocols: ['chat_completions', 'messages'],
        testProtocol: 'messages',
        healthCheckModel: 'gpt-4o-mini',
        healthCheckEndpointMode: 'chat_json'
      }))
      await flushTicks()
      expect(advancedSpy).toHaveBeenCalledWith(authorizedAccountDetail.id)
      // 列表行即接收方视图的来源投影集合；测试协议/协议面是实例自身值。
      expect(ctx.form.protocols).toEqual(['chat_completions', 'messages'])
      expect(ctx.form.testProtocol).toBe('messages')
      expect(ctx.form.protocolFace).toBe('messages')
    } finally {
      unmount()
      advancedSpy.mockRestore()
    }
  })
})

describe('useAccountEditForm.loadAdvancedAccountDetail（未展开高级配置时保留未保存协议切换）', () => {
  it('编辑态切换协议后在高级详情未加载时调用 loadAdvancedAccountDetail，新协议字段不被旧详情覆盖', async () => {
    const genericBasicDetail: AccountEditBasicDetail = {
      ...createdAccountDetail,
      id: 'account-generic-edit-protocol-switch',
      driverCode: 'generic',
      providerProtocolProfileId: 'generic_openai_v1',
      connectionPresetCode: 'generic_openai_v1',
      protocolCode: 'openai',
      protocolVersion: 'v1',
      protocolFamily: 'openai',
      protocolFace: 'chat_completions',
      protocols: ['chat_completions'],
      testProtocol: 'chat_completions',
      baseUrl: 'https://relay.example.com',
      credentials: { api_key: 'sk-generic-edit' },
      healthCheckEndpointMode: 'chat_sse'
    }
    const genericAdvancedDetail: AccountAdvancedDetail = {
      id: genericBasicDetail.id,
      configRevision: genericBasicDetail.configRevision,
      accessType: 'owner',
      credentials: { api_key: 'sk-generic-edit' },
      modelMappings: [],
      temporaryUnavailableContinuousProbeEnabled: true,
      backgroundProbeEnabled: true,
      balanceQueryEnabled: false,
      expeditedRecoveryEnabled: false,
      expeditedOverLimit: false
    }
    const basicSpy = vi.spyOn(api.myAccounts, 'editBasicDetail').mockResolvedValue(genericBasicDetail)
    const advancedSpy = vi.spyOn(api.myAccounts, 'advancedDetail').mockResolvedValue(genericAdvancedDetail)
    const { ctx, unmount } = mountMediaEditForm(() => async () => undefined)
    try {
      await ctx.openEdit(accountListRow({
        id: genericBasicDetail.id,
        driverCode: 'generic',
        protocolFamily: 'openai',
        protocolFace: 'chat_completions',
        protocols: ['chat_completions'],
        testProtocol: 'chat_completions'
      }))
      await flushTicks()
      expect(ctx.accountAdvancedDetailLoaded.value).toBe(false)
      expect(ctx.form.protocolFamily).toBe('openai')
      expect(ctx.form.testProtocol).toBe('chat_completions')

      // 用户在基础页签跨族新增 Messages 并切为测试协议，未展开高级配置直接点「测试」触发 loadAdvancedAccountDetail。
      ctx.updateAccountProtocols(['chat_completions', 'messages'])
      ctx.updateAccountTestProtocol('messages')
      await flushTicks()
      expect(ctx.form.protocols).toEqual(['chat_completions', 'messages'])
      expect(ctx.form.testProtocol).toBe('messages')
      expect(ctx.form.protocolFace).toBe('messages')
      expect(ctx.form.protocolFamily).toBe('anthropic')
      expect(ctx.form.providerProtocolProfileId).toBe('generic_anthropic_v1')
      expect(ctx.form.connectionPresetCode).toBe('generic_anthropic_v1')
      expect(ctx.form.healthCheckEndpointMode).toBe('messages_sse')

      const loaded = await ctx.loadAdvancedAccountDetail()
      await flushTicks()
      expect(loaded).toBe(true)
      expect(advancedSpy).toHaveBeenCalledWith(genericBasicDetail.id)
      expect(ctx.accountAdvancedDetailLoaded.value).toBe(true)
      expect(ctx.form.protocols).toEqual(['chat_completions', 'messages'])
      expect(ctx.form.testProtocol).toBe('messages')
      expect(ctx.form.protocolFace).toBe('messages')
      expect(ctx.form.protocolFamily).toBe('anthropic')
      expect(ctx.form.providerProtocolProfileId).toBe('generic_anthropic_v1')
      expect(ctx.form.connectionPresetCode).toBe('generic_anthropic_v1')
      expect(ctx.form.supportedEndpointModes).toContain('messages_sse')
      expect(ctx.form.healthCheckEndpointMode).toBe('messages_sse')
    } finally {
      unmount()
      basicSpy.mockRestore()
      advancedSpy.mockRestore()
    }
  })
})
