import { computed, ref, type ComputedRef } from 'vue'

import type {
  AccountSupportedEndpointMode,
  AccountListItem
} from '@/types/domain'
import type { AccountDraftTestPayload } from '@/api/client'
import type {
  AccountTestModelOption,
  AccountTestOptions
} from '@/api/domains/accounts'
import { api } from '@/api/client'
import { extractApiErrorMessage } from '@/shared/apiError'
import { accountTestEndpointModesForAccount } from './accountEndpointModes'
import { accountRestrictModesToProtocolFace } from './accountProtocolFaces'
import { testKindForAccount, type AccountTestKind } from './accountCapabilityDomains'
import { accountOperationScopeParams } from './accountOperationScope'
import type { AccountTestDraftMode } from './accountTestSessionClient'
import type { AccountTestEndpointMode, AccountTestForm } from './accountTestFlow'
import { chatTestMock, mockListChatTargets, type ChatDraftTargets } from './accountChatDraftTest'
import { isAbortError } from './accountTestTaskHelpers'

type UseAccountTestModelsInput = {
  accountScopeParams: ComputedRef<{ systemAccountId: string } | undefined>
  isManagementView: ComputedRef<boolean>
  testForm: AccountTestForm
}

interface DraftTestOptionsContext {
  account: AccountListItem
  chat?: ChatDraftTargets
  defaultOption: AccountTestModelOption
  mode: AccountTestDraftMode
  payload: AccountDraftTestPayload['account']
}

export function useAccountTestModels(input: UseAccountTestModelsInput) {
  const testModelOptions = ref<AccountTestModelOption[]>([])
  const testModelOptionsLoading = ref(false)
  const testModelsLoading = computed(() => testModelOptionsLoading.value)
  const testModelsReady = ref(false)
  const testModelsError = ref('')
  // T23：浏览取数（无 keyword）的截断标志，取服务端 hasMore 元数据；缺失视为
  // 无法判定、不改写。
  const testModelOptionsTruncated = ref(false)
  const testEndpointModes = ref<AccountSupportedEndpointMode[]>([])
  const testKind = ref<AccountTestKind>('model')
  let selectedAccount: AccountListItem | undefined
  let loadedOptionsAccountKey = ''
  let activeOptionsRequestKey = ''
  let defaultModel = ''
  let draftTestContext: DraftTestOptionsContext | undefined
  let optionsAbortController: AbortController | undefined
  let optionsRequestToken = 0

  function initializeSavedAccountTestOptions(
    account: AccountListItem,
    healthCheckModel = account.healthCheckModel,
    healthCheckEndpointMode = account.healthCheckEndpointMode
  ): ChatDraftTargets | undefined {
    resetTestModels()
    selectedAccount = account
    defaultModel = healthCheckModel.trim()
    // 首开零请求：列表已返回服务端按有效连接声明形态派生的 testKind，
    // 以此为准；旧后端缺省时才按保存的检查形态本地初判。请求形态下拉仍用
    // 本地推导的账户可测试形态集展示，模型下拉首次展开后再按模型能力收敛。
    const modes = accountTestEndpointModesForAccount(account)
    const storedKindModes = healthCheckEndpointMode ? [healthCheckEndpointMode] : []
    testKind.value = account.testKind === 'model' || account.testKind === 'connection'
      ? account.testKind
      : testKindForAccount(account.capabilityDomain, storedKindModes.length ? storedKindModes : modes)
    if (testKind.value === 'connection') {
      // 连接测试不选择模型/请求形态：初始化即就绪，等待用户点「开始测试」。
      testEndpointModes.value = []
      input.testForm.testEndpointMode = 'account_default'
      input.testForm.model = ''
      testModelOptions.value = []
      testModelsReady.value = true
      return
    }
    const chat = chatTestMock ? mockListChatTargets(account) : undefined
    if (chat) {
      testModelOptions.value = chat.choices
      if (chat.model) updateSelectableTestModel(chat.model)
      testModelsReady.value = Boolean(chat.model && chat.mode)
      return chat
    }
    testEndpointModes.value = modes
    let initialEndpointMode: AccountTestEndpointMode = 'account_default'
    if (modes.includes(healthCheckEndpointMode)) {
      initialEndpointMode = healthCheckEndpointMode
    } else if (testEndpointModes.value[0]) {
      initialEndpointMode = testEndpointModes.value[0]
    }
    input.testForm.testEndpointMode = initialEndpointMode
    testModelOptions.value = defaultModel
      ? [{
          label: defaultModel,
          testEndpointModes: [...testEndpointModes.value],
          value: defaultModel
        }]
      : []
    input.testForm.model = defaultModel
    testModelsReady.value = Boolean(defaultModel && initialEndpointMode !== 'account_default')
  }

  async function loadTestModelOptions(
    account = selectedAccount,
    keyword = ''
  ): Promise<AccountTestOptions | undefined> {
    if (!account) return undefined
    if (testKind.value === 'connection') return undefined
    if (!selectedAccount) selectedAccount = account
    if (selectedAccount.id !== account.id) return undefined
    const normalizedKeyword = keyword.trim()
    const selectedIds = selectedModelIds(account, input.testForm.model)
    return requestTestModelOptions({
      account,
      optionsKey: accountOptionsKey(account, normalizedKeyword, selectedIds),
      browse: normalizedKeyword === '',
      fetcher: (signal) => fetchSavedAccountTestOptions(account, normalizedKeyword, selectedIds, signal),
      applyResponseOptions: (response) => {
        testModelOptions.value = normalizeModelOptions(response)
      }
    })
  }

  const loadSavedAccountTestOptions = loadTestModelOptions

  function initializeDraftTestOptions(
    account: AccountListItem,
    draftPayload: AccountDraftTestPayload['account'],
    model: string,
    endpointModes: AccountSupportedEndpointMode[],
    mode: AccountTestDraftMode,
    chat?: ChatDraftTargets
  ): void {
    resetTestModels()
    selectedAccount = account
    const normalizedModel = model.trim()
    const modes = normalizeEndpointModes(endpointModes)
    testKind.value = testKindForAccount(account.capabilityDomain, modes)
    if (testKind.value === 'connection') {
      // 媒体域/输入型草稿：连接测试不使用模型与请求形态。
      input.testForm.model = ''
      input.testForm.testEndpointMode = 'account_default'
      testModelOptions.value = []
      testEndpointModes.value = []
      testModelsReady.value = true
      return
    }
    defaultModel = normalizedModel
    const defaultOption: AccountTestModelOption = {
      label: normalizedModel,
      testEndpointModes: modes,
      value: normalizedModel
    }
    draftTestContext = { account, chat, defaultOption, mode, payload: draftPayload }
    testModelOptions.value = chat?.choices ?? (normalizedModel ? [defaultOption] : [])
    testEndpointModes.value = modes
    input.testForm.model = normalizedModel
    input.testForm.testEndpointMode = chat?.mode ?? modes[0] ?? 'account_default'
    testModelsReady.value = Boolean(normalizedModel && modes.length)
  }

  async function loadDraftTestModelOptions(keyword = ''): Promise<AccountTestOptions | undefined> {
    const context = draftTestContext
    const account = context?.account
    if (!context || !account) return undefined
    if (testKind.value === 'connection') return undefined
    if (selectedAccount?.id !== account.id) return undefined
    const normalizedKeyword = keyword.trim()
    const selectedIds = draftSelectedModelIds(context.defaultOption.value, input.testForm.model)
    return requestTestModelOptions({
      account,
      optionsKey: draftOptionsKey(account, normalizedKeyword, selectedIds),
      browse: normalizedKeyword === '',
      fetcher: (signal) => fetchDraftTestOptions(context, normalizedKeyword, selectedIds, signal),
      applyResponseOptions: (response) => {
        const chat = context.chat
        if (chat) {
          // 目录分页及搜索不能挤掉草稿已选的模型，也不能用旧检查协议限制用户的选择。
          const choices = new Map(chat.choices.map(option => [option.value, option]))
          const selected = testModelOptions.value.find(item => item.value === input.testForm.model)
          if (selected) choices.set(selected.value, selected)
          for (const { value, label } of normalizeModelOptions(response)) {
            if (!choices.has(value)) choices.set(value, chat.option(value, label))
          }
          testModelOptions.value = [...choices.values()]
          return
        }
        testModelOptions.value = mergeDraftModelOptions(context.defaultOption, response, context.payload)
      }
    })
  }

  async function requestTestModelOptions(request: {
    account: AccountListItem
    optionsKey: string
    browse: boolean
    fetcher: (signal: AbortSignal) => Promise<AccountTestOptions>
    applyResponseOptions: (response: AccountTestOptions) => void
  }): Promise<AccountTestOptions | undefined> {
    if (loadedOptionsAccountKey === request.optionsKey) return undefined
    if (testModelOptionsLoading.value && activeOptionsRequestKey === request.optionsKey) return undefined
    optionsAbortController?.abort()
    const requestToken = nextOptionsRequestToken()
    const controller = new AbortController()
    optionsAbortController = controller
    activeOptionsRequestKey = request.optionsKey
    testModelOptionsLoading.value = true
    testModelsError.value = ''
    try {
      const response = await request.fetcher(controller.signal)
      if (!isCurrentOptionsRequest(requestToken, request.account.id)) return undefined
      loadedOptionsAccountKey = request.optionsKey
      if (response.testKind === 'connection') {
        // 服务端判定为连接测试（含 chat 域只声明输入型形态的账户）：不展示
        // 模型/请求形态，直接进入可执行状态。
        testKind.value = 'connection'
        testEndpointModes.value = []
        input.testForm.model = ''
        input.testForm.testEndpointMode = 'account_default'
        testModelOptions.value = []
        testModelsError.value = ''
        testModelsReady.value = true
        return response
      }
      if (response.testKind === 'model') testKind.value = 'model'
      request.applyResponseOptions(response)
      if (request.browse && typeof response.hasMore === 'boolean') {
        testModelOptionsTruncated.value = response.hasMore
      }
      if (!input.testForm.model) {
        input.testForm.model = defaultModel || testModelOptions.value[0]?.value || ''
      }
      const currentOption = testModelOptions.value.find((option) => option.value === input.testForm.model)
      const selectedOption = currentOption ?? testModelOptions.value[0]
      input.testForm.model = selectedOption?.value ?? ''
      applyTestEndpointModes(selectedOption?.testEndpointModes ?? [], Boolean(currentOption))
      testModelsReady.value = true
      return response
    } catch (error) {
      if (isAbortError(error)) return undefined
      if (isCurrentOptionsRequest(requestToken, request.account.id)) {
        testModelsError.value = extractApiErrorMessage(error, '测试模型列表加载失败，请重试')
      }
      throw error
    } finally {
      if (optionsAbortController === controller) {
        optionsAbortController = undefined
        activeOptionsRequestKey = ''
      }
      if (requestToken === optionsRequestToken) {
        testModelOptionsLoading.value = false
      }
    }
  }

  function fetchSavedAccountTestOptions(
    account: AccountListItem,
    keyword: string,
    selectedIds: string[],
    signal: AbortSignal
  ): Promise<AccountTestOptions> {
    const params = {
      keyword: keyword || undefined,
      limit: 50,
      selectedIds
    }
    return input.isManagementView.value
      ? api.accounts.testOptions(
        account.id,
        { ...accountOperationScopeParams(account, input.accountScopeParams.value), ...params },
        { signal }
      )
      : api.myAccounts.testOptions(account.id, params, { signal })
  }

  function fetchDraftTestOptions(
    context: DraftTestOptionsContext,
    keyword: string,
    selectedIds: string[],
    signal: AbortSignal
  ): Promise<AccountTestOptions> {
    const params = { keyword: keyword || undefined, limit: 50, selectedIds }
    const payload = { account: context.payload, ...params }
    return input.isManagementView.value
      ? api.accounts.testDraftOptions(
        payload,
        context.mode === 'create'
          ? input.accountScopeParams.value
          : accountOperationScopeParams(context.account, input.accountScopeParams.value),
        { signal }
      )
      : api.myAccounts.testDraftOptions(payload, { signal })
  }

  function restoreTestSelection(
    model: string,
    endpointMode: AccountTestEndpointMode,
    fallbackEndpointModes: AccountSupportedEndpointMode[] = []
  ): void {
    const normalizedModel = model.trim()
    if (normalizedModel) {
      input.testForm.model = normalizedModel
      if (!testModelOptions.value.some((option) => option.value === normalizedModel)) {
        testModelOptions.value.push({
          label: normalizedModel,
          testEndpointModes: normalizeEndpointModes(fallbackEndpointModes),
          value: normalizedModel
        })
      }
      testEndpointModes.value = normalizeEndpointModes(fallbackEndpointModes)
    }
    if (
      endpointMode !== 'account_default'
      && testEndpointModes.value.includes(endpointMode)
    ) {
      input.testForm.testEndpointMode = endpointMode
    }
  }

  function updateSelectableTestModel(model: string): void {
    const normalizedModel = model.trim()
    const option = testModelOptions.value.find((item) => item.value === normalizedModel)
    if (!selectedAccount || !option) return
    input.testForm.model = normalizedModel
    testModelsError.value = ''
    applyTestEndpointModes(option.testEndpointModes, false)
  }

  function resetTestModels(): void {
    optionsAbortController?.abort()
    optionsAbortController = undefined
    selectedAccount = undefined
    loadedOptionsAccountKey = ''
    activeOptionsRequestKey = ''
    defaultModel = ''
    draftTestContext = undefined
    nextOptionsRequestToken()
    testModelOptionsLoading.value = false
    testModelsReady.value = false
    testModelsError.value = ''
    testModelOptionsTruncated.value = false
    testModelOptions.value = []
    testEndpointModes.value = []
    testKind.value = 'model'
    input.testForm.model = ''
    input.testForm.testEndpointMode = 'account_default'
  }

  function nextOptionsRequestToken(): number {
    optionsRequestToken += 1
    return optionsRequestToken
  }

  function isCurrentOptionsRequest(requestToken: number, accountId: string): boolean {
    return requestToken === optionsRequestToken && selectedAccount?.id === accountId
  }

  function applyTestEndpointModes(
    endpointModes: AccountSupportedEndpointMode[],
    preserveCurrent: boolean
  ): void {
    const currentEndpointMode = input.testForm.testEndpointMode
    testEndpointModes.value = endpointModes
    input.testForm.testEndpointMode = preserveCurrent
      && currentEndpointMode !== 'account_default'
      && endpointModes.includes(currentEndpointMode)
      ? currentEndpointMode
      : endpointModes[0] ?? 'account_default'
  }

  return {
    initializeDraftTestOptions,
    initializeSavedAccountTestOptions,
    loadDraftTestModelOptions,
    loadSavedAccountTestOptions,
    loadTestModelOptions,
    resetTestModels,
    restoreTestSelection,
    testEndpointModes,
    testKind,
    testModelOptions,
    testModelOptionsTruncated,
    testModelsError,
    testModelsLoading,
    testModelsReady,
    updateSelectableTestModel,
  }
}

function normalizeModelOptions(options: AccountTestOptions): AccountTestModelOption[] {
  const values = new Set<string>()
  const output: AccountTestModelOption[] = []
  for (const option of options) {
    const value = option.id.trim()
    if (!value || values.has(value)) continue
    values.add(value)
    output.push({
      label: option.name.trim() || value,
      testEndpointModes: normalizeEndpointModes(option.testEndpointModes),
      value
    })
  }
  return output
}

function mergeDraftModelOptions(
  defaultOption: AccountTestModelOption,
  response: AccountTestOptions,
  draft?: Pick<AccountDraftTestPayload['account'], 'protocolFace' | 'capabilityDomain'>
): AccountTestModelOption[] {
  const remoteOptions = normalizeModelOptions(response)
  // 单协议（2026-12-01）：草稿带协议时，候选形态在本地初判与服务端返回合并后
  // 仍只保留所选协议的能力集，不越出该协议。
  const restrict = (modes: AccountSupportedEndpointMode[]) => (
    draft ? accountRestrictModesToProtocolFace(modes, draft) : modes
  )
  const remoteDefault = remoteOptions.find((option) => option.value === defaultOption.value)
  const mergedDefault = remoteDefault
    ? {
        ...defaultOption,
        testEndpointModes: restrict([
          ...new Set([...defaultOption.testEndpointModes, ...remoteDefault.testEndpointModes])
        ])
      }
    : defaultOption
  return [
    mergedDefault,
    ...remoteOptions
      .filter((option) => option.value !== defaultOption.value)
      .map((option) => ({ ...option, testEndpointModes: restrict(option.testEndpointModes) }))
  ]
}

function normalizeEndpointModes(modes: AccountSupportedEndpointMode[]): AccountSupportedEndpointMode[] {
  return [...new Set(modes)]
}

function accountOptionsKey(account: AccountListItem, keyword: string, selectedIds: string[]): string {
  return `${account.id}:${account.configRevision ?? 'uncached'}:${keyword}:${selectedIds.join(',')}`
}

function draftOptionsKey(account: AccountListItem, keyword: string, selectedIds: string[]): string {
  return `${account.id}:${keyword}:${selectedIds.join(',')}`
}

function selectedModelIds(account: AccountListItem, selectedModel: string): string[] {
  return [...new Set([account.healthCheckModel.trim(), selectedModel.trim()].filter(Boolean))]
}

function draftSelectedModelIds(defaultModelId: string, selectedModel: string): string[] {
  return [...new Set([defaultModelId.trim(), selectedModel.trim()].filter(Boolean))]
}
