import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest'
import { computed, createApp, reactive, ref } from 'vue'

import { api } from '@/api/client'
import { message } from '@/lib/antd'
import { defaultAccountForm } from './accountFormDefaults'
import { testProviderDefinitions } from './__testkit__/providerFixtures'
import {
  accountCreatedSuccessText,
  useAccountEditSaveFlow
} from './useAccountEditSaveFlow'

const providers = testProviderDefinitions()

vi.mock('@/lib/antd', () => ({
  message: { success: vi.fn(), warning: vi.fn(), error: vi.fn(), info: vi.fn() }
}))

describe('accountCreatedSuccessText', () => {
  it('账户启用时返回基础文案', () => {
    expect(accountCreatedSuccessText('账户', true)).toBe('账户已创建并启用')
  })

  it('等待后台检查时返回基础文案', () => {
    expect(accountCreatedSuccessText('账户', false)).toBe('账户已创建，等待后台检查')
  })
})

function mountedApiKeyCreateFlow() {
  const loadData = vi.fn(async () => {})
  const form = reactive(defaultAccountForm('gpt', 'openai', providers))
  form.name = 'API Key 创建账户'
  form.groupId = 'group-api-key-create'
  form.group = { id: form.groupId, name: 'API Key 创建分组' }
  form.baseUrl = 'https://api.openai.com/v1'
  form.apiKey = 'sk-create'
  form.supportedModels = [{ model: 'gpt-5.2', matchMode: 'exact' }]
  form.healthCheckModel = 'gpt-5.2'
  form.healthCheckEndpointMode = 'chat_sse'
  form.supportedEndpointModes = ['chat_json', 'chat_sse']
  const modalOpen = ref(true)
  const setupFlow = () => useAccountEditSaveFlow({
    accountAdvancedDetailLoaded: ref(false),
    accountErrorPolicyRules: ref([]),
    accountResponseInspectionRules: ref([]),
    accounts: ref([]),
    createScopeParams: computed(() => undefined),
    cloningSourceId: ref(undefined),
    editingAccountDetail: ref(undefined),
    editingAccountAdvancedDetail: ref(undefined),
    editingAdvancedBaseline: ref(undefined),
    editingBasicBaseline: ref(undefined),
    editingAccountScopeParams: () => undefined,
    editingId: ref(undefined),
    extractApiErrorMessage: (_error, fallback) => fallback,
    form,
    isManagementView: computed(() => false),
    loadData,
    refreshAccountMutationRows: vi.fn(async () => {}),
    providerModelOptions: ref([]),
    modalOpen,
    providers: ref(providers)
  })
  // useSubmitAction 在卸载时清理提交锁，必须在 setup 内创建。
  let ctx!: ReturnType<typeof useAccountEditSaveFlow>
  const app = createApp({
    setup() {
      ctx = setupFlow()
      return () => null
    }
  })
  app.mount(document.createElement('div'))
  onTestFinished(() => app.unmount())
  return { ctx, form, modalOpen, loadData }
}

describe('useAccountEditSaveFlow API Key 创建（多协议载荷）', () => {
  beforeEach(() => {
    vi.mocked(message.success).mockClear()
    vi.mocked(message.warning).mockClear()
  })

  it('创建载荷发送 protocolFamily + protocols/testProtocol + baseUrl，不发送 type/connections/端点形态', async () => {
    const createSpy = vi.spyOn(api.myAccounts, 'create')
      .mockResolvedValue({ id: 'acc-api-key', status: 'pending_test' })
    const flow = mountedApiKeyCreateFlow()
    try {
      await flow.ctx.saveAccount()
      expect(createSpy).toHaveBeenCalledTimes(1)
      const payload = createSpy.mock.calls[0]?.[0] as unknown as Record<string, unknown>
      expect(payload.providerCode).toBe('gpt')
      expect(payload.protocolFamily).toBe('openai')
      expect(payload.baseUrl).toBe('https://api.openai.com/v1')
      expect(payload).not.toHaveProperty('type')
      expect(payload).not.toHaveProperty('connections')
      expect(payload).not.toHaveProperty('healthCheckEndpointMode')
      expect(payload).not.toHaveProperty('healthCheckConnectionPresetCode')
      // 默认表单选中 gpt 档案首个声明面 Chat Completions 作为唯一支持协议/测试协议。
      expect(payload.protocols).toEqual(['chat_completions'])
      expect(payload.testProtocol).toBe('chat_completions')
      expect(payload).not.toHaveProperty('protocolFace')
      expect(flow.loadData).toHaveBeenCalledTimes(1)
      expect(flow.modalOpen.value).toBe(false)
      expect(vi.mocked(message.success)).toHaveBeenCalledWith('账户已创建，等待后台检查')
    } finally {
      createSpy.mockRestore()
    }
  })

  it('普通对话账户停用创建时提交 disabled，成功后不提示等待检查', async () => {
    const createSpy = vi.spyOn(api.myAccounts, 'create')
      .mockResolvedValue({ id: 'acc-disabled', status: 'disabled' })
    const flow = mountedApiKeyCreateFlow()
    flow.form.status = 'disabled'
    flow.form.statusSelectionExplicit = true
    try {
      await flow.ctx.saveAccount()
      expect(createSpy).toHaveBeenCalledWith(expect.objectContaining({ status: 'disabled' }))
      expect(message.success).toHaveBeenCalledWith('账户已创建，当前已停用')
    } finally {
      createSpy.mockRestore()
    }
  })

  it('支持协议多选与测试协议变更后创建载荷发送所选集合与测试协议', async () => {
    const createSpy = vi.spyOn(api.myAccounts, 'create')
      .mockResolvedValue({ id: 'acc-api-key-face', status: 'pending_test' })
    const flow = mountedApiKeyCreateFlow()
    flow.form.protocols = ['chat_completions', 'responses']
    flow.form.testProtocol = 'responses'
    flow.form.protocolFace = 'responses'
    try {
      await flow.ctx.saveAccount()
      expect(createSpy).toHaveBeenCalledTimes(1)
      const payload = createSpy.mock.calls[0]?.[0] as unknown as Record<string, unknown>
      expect(payload.protocols).toEqual(['chat_completions', 'responses'])
      expect(payload.testProtocol).toBe('responses')
    } finally {
      createSpy.mockRestore()
    }
  })

  it('缺少 API Key 时不提交创建并提示', async () => {
    const createSpy = vi.spyOn(api.myAccounts, 'create')
      .mockResolvedValue({ id: 'acc-blocked', status: 'pending_test' })
    const flow = mountedApiKeyCreateFlow()
    flow.form.apiKey = ''
    try {
      await flow.ctx.saveAccount()
      expect(createSpy).not.toHaveBeenCalled()
      expect(vi.mocked(message.warning)).toHaveBeenCalled()
      expect(flow.modalOpen.value).toBe(true)
    } finally {
      createSpy.mockRestore()
    }
  })
})
