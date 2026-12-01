import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { computed, createApp, defineComponent, h, nextTick, ref, watch, type Ref } from 'vue'

// v8-D 收敛链路只依赖预取缓存的同步读取：mock 掉 IO 层，缓存命中场景由用例注入。
const { cachedAvailabilityMock } = vi.hoisted(() => ({
  cachedAvailabilityMock: vi.fn<(input: unknown) => ReadonlySet<string> | undefined>()
}))
vi.mock('./mediaDomainModelAvailability', () => ({
  cachedMediaDomainModelAvailability: (input: unknown) => cachedAvailabilityMock(input)
}))

import {
  MINIMAX_OPENAI_V1_PROFILE_ID,
  OPENAI_CHAT_COMPLETIONS_FAMILY,
  OPENAI_TTS_FAMILY,
  OPENAI_VIDEO_GENERATION_FAMILY,
  VOLCENGINE_OPENAI_V1_PROFILE_ID
} from '@/shared/providerProtocol'
import { api } from '@/api/client'
import { proxyLabelForId } from '@/shared/proxyLabelCache'
import type { AccountCloneContext, AccountEditBasicDetail, AccountListItem, ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import { applyMediaCreateDefaults } from './accountMediaCreateDefaults'
import { testProviderDefinitions } from './__testkit__/providerFixtures'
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
  const providers = ref<ProviderDefinition[]>(testProviderDefinitions())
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

beforeEach(() => {
  cachedAvailabilityMock.mockReset()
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

describe('useAccountEditForm.openCreate（v8-D：媒体域新建默认供应商同步收敛）', () => {
  it('视频域预取就绪且 GPT 无货：打开弹窗默认供应商直接落在首个有货供应商（glm）', async () => {
    cachedAvailabilityMock.mockReturnValue(new Set(['glm']))
    const { ctx, unmount } = mountMediaEditForm(() => async () => undefined, ref('video'))
    try {
      await ctx.openCreate()
      expect(cachedAvailabilityMock).toHaveBeenCalledWith(expect.objectContaining({
        capabilityDomain: 'video',
        isManagementView: false
      }))
      expect(ctx.form.providerCode).toBe('glm')
      expect(ctx.modalOpen.value).toBe(true)
    } finally {
      unmount()
    }
  })

  it('预取未就绪与全无货：回退既有全局默认（GPT 优先），对话域行为零变化', async () => {
    // 未就绪（undefined）。
    const pending = mountMediaEditForm(() => async () => undefined)
    try {
      await pending.ctx.openCreate()
      expect(pending.ctx.form.providerCode).toBe('gpt')
    } finally {
      pending.unmount()
    }
    // 交集为空（有货集合不含任何域内供应商）。
    cachedAvailabilityMock.mockReturnValue(new Set(['qwen']))
    const empty = mountMediaEditForm(() => async () => undefined)
    try {
      await empty.ctx.openCreate()
      expect(empty.ctx.form.providerCode).toBe('gpt')
    } finally {
      empty.unmount()
    }
    // chat 域不适用收敛（即使缓存命中）——对话域默认供应商行为零变化。
    cachedAvailabilityMock.mockReturnValue(new Set(['glm']))
    const chat = mountMediaEditForm(() => async () => undefined)
    try {
      await chat.ctx.openCreate()
      expect(chat.ctx.form.providerCode).toBe('gpt')
    } finally {
      chat.unmount()
    }
  })
})

// ---- 创建表单：协议面选择（同档案只写面，跨档案走 selectProtocol 重置链） ----

describe('useAccountEditForm.selectProtocolChoice（协议面选择）', () => {
  it('同档案换面只写 protocolFace，不重置 Base URL', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      const baseUrl = ctx.form.baseUrl
      ctx.selectProtocolChoice({ profileId: 'gpt_openai_v1', face: 'responses' })
      expect(ctx.form.providerProtocolProfileId).toBe('gpt_openai_v1')
      expect(ctx.form.protocolFace).toBe('responses')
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

  it('创建表单打开即选中默认档案首个声明面（一个账户恰好一个协议）', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      expect(ctx.form.providerCode).toBe('gpt')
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

  it('五域表单：协议选择把 protocolFace 归位为域名，不写入选项的空面（2026-12-01）', async () => {
    const { ctx, unmount } = mountMediaEditForm(() => async (code) => testProviderDefinitions().find((provider) => provider.code === code))
    try {
      await ctx.openCreate()
      // 域由弹窗按路由注入（D3）；gpt 图像与 chat 共用 gpt_openai_v1 档案，选项 face 为空。
      ctx.form.capabilityDomain = 'image'
      ctx.selectProtocolChoice({ profileId: 'gpt_openai_v1', face: '' })
      expect(ctx.form.protocolFace).toBe('image')
      // 真实弹窗的 D3 watch 会清空五域声明模式集（AccountEditModal）；本用例只覆盖
      // composable 的协议归位，不固化未被 watch 清理的中间态。
    } finally {
      unmount()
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
      providerCode: 'gpt',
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
  providerCode: 'gpt',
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
    providerCode: 'gpt',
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

describe('useAccountEditForm.openEdit（代理标签回填）', () => {
  it('冷缓存打开编辑：用列表行的代理展示字段回填标签，不依赖下拉候选加载', async () => {
    const detailSpy = vi.spyOn(api.myAccounts, 'editBasicDetail').mockResolvedValue(createdAccountDetail)
    const { ctx, unmount } = mountMediaEditForm(() => async () => undefined)
    try {
      await ctx.openEdit(accountListRow({
        id: createdAccountDetail.id,
        proxyProfileId: 'proxy-cold-open-edit',
        proxyProfileName: '出海代理',
        proxyProfileType: 'socks5h',
        proxyProfileEnabled: true
      }))
      await flushTicks()
      expect(detailSpy).toHaveBeenCalledWith(createdAccountDetail.id)
      expect(ctx.editingId.value).toBe(createdAccountDetail.id)
      // 代理候选尚未加载（未展开下拉）时，编辑框也必须拿到名称而不是裸 ID。
      expect(proxyLabelForId('proxy-cold-open-edit')).toBe('出海代理（socks5h）')
    } finally {
      unmount()
      detailSpy.mockRestore()
    }
  })
})
