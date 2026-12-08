import { message } from '@/lib/antd'
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch, type ComputedRef } from 'vue'

import { api, type AccountDraftTestAccountPayload } from '@/api/client'
import { useProviderModelSelectOptions } from '@/composables/useProviderModelSelectOptions'
import { getCachedUserReferenceData } from '@/composables/useUserReferenceData'
import { rememberGroupLabel, type GroupSelection } from '@/shared/groupLabelCache'
import type { PrincipalSelection } from '@/shared/principalLabelCache'
import { GENERIC_VENDOR_CODE, isVolcengineProviderCode, normalizeProviderToken } from '@/shared/providerProtocol'
import type {
  AccountApiKeyRuntimeDetail,
  AccountApiKeyRuntimeResponse,
  AccountAdvancedDetail,
  AccountEditBasicDetail,
  AccountListItem,
  AccountMutationResult,
  AccountProtocolFamily,
  AccountSupportedModelInput,
  AccountSummary,
  GroupOptionSummary,
  ProviderDefinition,
  SystemAccountPrincipalSummary
} from '@/types/domain'
import {
  groupOptionsWithSelected,
  resolveAccountDefaultGroupSelection,
  targetSystemAccountLabel as buildTargetSystemAccountLabel
} from './accountDerivedState'
import {
  loadAccountErrorPolicyRules
} from './accountErrorPolicyPayload'
import {
  systemInheritedErrorPolicyRulesPreview,
  type AccountErrorPolicyInheritedRule,
  type AccountErrorPolicyRuleForm
} from './accountErrorPolicyTypes'
import {
  loadAccountResponseInspectionRules
} from './accountResponseInspectionPolicyPayload'
import { loadAccountQuotaRecoveryPolicy } from './accountQuotaRecoveryPolicyTypes'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import { accountHealthCheckEndpointModeOptions, defaultAccountHealthCheckEndpointMode, isAccountHealthCheckEndpointMode } from './accountHealthCheckEndpointMode'
import {
  createSavedAccountApiKeyRuntimeSnapshot,
  visibleSavedAccountApiKeyRuntimeDetails,
  type SavedAccountApiKeyRuntimeSnapshot
} from './accountApiKeyRuntimeDisplay'
import {
  accountEditModalTitle,
  accountEditProviderName,
  accountProtocolChoicesForProvider,
  type AccountProtocolChoice
} from './accountEditFormDisplay'
import { defaultAccountForm } from './accountFormDefaults'
import { profileDefaultBaseUrlForDomain } from './accountConnectorProviderDefinitions'
import {
  accountChatProtocolFaceOptions,
  accountDomainProtocolCode,
  accountDomainProtocolOptions,
  accountProtocolFaceModes,
  accountProtocolFamilyForFace,
  accountProtocolSelectionModes,
  accountTestProtocolHealthCheckMode,
  normalizeAccountProtocolFaces
} from './accountProtocolFaces'
import { isAuthorizationInstanceAccount, isAuthorizedAccount } from './accountFormatters'
import type { AccountFormModel } from './accountFormTypes'
import {
  exactSupportedModelNames,
  normalizeSupportedModelInputs,
  supportModelInputFromText
} from './accountSupportedModels'
import { accountNameFromBaseUrl, followBaseUrlAccountName } from './accountNameSuggestion'
import { rememberAccountProxyLabel } from './accountProxyDisplay'
import { accountOperationScopeParams, type AccountScopeParams } from './accountOperationScope'
import { normalizedAccountApiKeys } from './accountCredentials'
import { buildAccountDraftTestPayload } from './accountDraftTestPayload'
import {
  draftApiKeyTestRuntimeDetailsForPayload,
  type DraftApiKeyTestSnapshot
} from './accountDraftApiKeyTestRuntime'
import {
  AccountEditFormLoadError,
  buildAccountBasicEditFormLoad,
  buildAccountCloneFormLoad,
  buildAccountEditFormLoad
} from './accountEditFormLoaders'
import {
  buildAccountBasicEditSnapshot,
  type AccountBasicEditSnapshot
} from './accountEditPatch'
import { buildAccountSavePayload, type AccountSavePayload } from './accountSavePayload'
import { useAccountProviderModelOptions } from './useAccountProviderModelOptions'
import { providerModelsForProtocolProfile } from './accountEditFormPayload'
import { DOMAIN_MODEL_MODES, capabilityDomainIsMedia, defaultHealthCheckEndpointModeForCapabilityDomain, mediaDomainModelProtocolTokens, type AccountCapabilityDomain } from './accountCapabilityDomains'
import { useAccountEditTagOptions } from './useAccountEditTagOptions'
import { useAccountEditSaveFlow } from './useAccountEditSaveFlow'
import type { AccountGroupOptionsLoadOptions, AccountGroupOptionsScope } from './useAccountGroupOptions'

type ReadonlyValue<T> = {
  readonly value: T
}

/**
 * 五域协议切换后的名称（纯函数）：
 * - `followBaseUrlAccountName` 给出建议名时采用（空名生成「域名-6 位随机」；
 *   自动默认名换域名保后缀；用户手填名返回空串不覆盖）；
 * - 新 Base URL 为空且当前名是旧 Base URL 的自动默认名（`域名-6 位随机`）时
 *   清空，避免切回通用中转后残留旧厂商默认名；
 * - 其余情况完整保留当前名称。
 */
export function nextAccountNameAfterProtocolSwitch(input: {
  currentName: string
  previousBaseUrl: string
  nextBaseUrl: string
}): string {
  const followedName = followBaseUrlAccountName(input.currentName, input.nextBaseUrl)
  if (followedName) return followedName
  if (input.nextBaseUrl.trim()) return input.currentName
  const previousHost = accountNameFromBaseUrl(input.previousBaseUrl)
  const trimmedName = input.currentName.trim()
  const previousSuffix = previousHost && trimmedName.startsWith(`${previousHost}-`)
    ? trimmedName.slice(previousHost.length + 1)
    : ''
  if (previousHost && /^[a-z0-9]{6}$/.test(previousSuffix)) return ''
  return input.currentName
}

export interface UseAccountEditFormOptions {
  accountScopeParams: ComputedRef<{ systemAccountId: string } | undefined>
  accounts: ReadonlyValue<AccountListItem[]>
  /** 当前路由能力域（v8-D 媒体域新建默认供应商收敛依据；六域路由共用本组合式）。 */
  capabilityDomain: ComputedRef<AccountCapabilityDomain>
  /** connector-options 投影装载态（P5c2）：未就绪/失败时不打开创建/编辑表单。 */
  connectorCatalogLoading: ReadonlyValue<boolean>
  connectorCatalogError: ReadonlyValue<unknown>
  /** 打开表单前确保投影已装配（按需加载，不改变列表首屏零预取语义）。 */
  ensureConnectorCatalog: () => Promise<void>
  extractApiErrorMessage: (error: unknown, fallback: string) => string
  groupIdForAccount: (accountId: string) => string | undefined
  groups: ReadonlyValue<GroupOptionSummary[]>
  isManagementView: ComputedRef<boolean>
  ensureProviderDefinition: (providerCode: string, systemAccountId?: string, force?: boolean) => Promise<ProviderDefinition | undefined>
  loadGroupOptions: (keyword?: string, force?: boolean, scopeOverride?: Partial<AccountGroupOptionsScope>, loadOptions?: AccountGroupOptionsLoadOptions) => Promise<void>
  loadData: () => Promise<void>
  refreshAccountMutationRows: (mutation: AccountMutationResult) => Promise<void>
  focusCreatedAccount?: (account: AccountSummary) => void
  /** 创建被「未选系统账户」guard 拦截时触发（页面可借此打开筛选抽屉引导选择）。 */
  onCreateGuardSystemAccount?: () => void
  providerDefinitions: ReadonlyValue<ProviderDefinition[]>
  providers: ReadonlyValue<ProviderDefinition[]>
  draftApiKeyTestSnapshot?: { value: DraftApiKeyTestSnapshot | undefined }
  systemAccountSelection?: ReadonlyValue<PrincipalSelection | undefined>
  systemAccounts: ReadonlyValue<SystemAccountPrincipalSummary[]>
}

export function useAccountEditForm(options: UseAccountEditFormOptions) {
  const modalOpen = ref(false)
  const accountEditDetailLoading = ref(false)
  const accountAdvancedDetailLoading = ref(false)
  const accountAdvancedDetailLoaded = ref(false)
  const editingId = ref<string>()
  const editingAccountDetail = ref<AccountEditBasicDetail>()
  const editingAccountAdvancedDetail = ref<AccountAdvancedDetail>()
  const savedApiKeyRuntimeSnapshot = ref<SavedAccountApiKeyRuntimeSnapshot>()
  const accountApiKeyRuntimeLoading = ref(false)
  const editingBasicBaseline = ref<AccountBasicEditSnapshot>()
  const editingAdvancedBaseline = ref<AccountSavePayload>()
  const cloningSourceId = ref<string>()
  const creatingAccountScopeParams = ref<AccountScopeParams>()
  const editingScheduleFingerprint = ref<string>()
  const cloningScheduleFingerprint = ref<string>()
  const form = reactive<AccountFormModel>(defaultForm())
  const accountErrorPolicyRules = ref<AccountErrorPolicyRuleForm[]>(loadAccountErrorPolicyRules())
  const inheritedErrorPolicyRules = ref<AccountErrorPolicyInheritedRule[]>(systemInheritedErrorPolicyRulesPreview())
  const accountResponseInspectionRules = ref<AccountResponseInspectionRuleForm[]>(loadAccountResponseInspectionRules())
  let formOpenRequestToken = 0

  // google_oauth 凭据字段投影已随 OAuth 账户退场删除（2026-11-30）。
  const createScopeParams = computed<AccountScopeParams>(() => creatingAccountScopeParams.value ?? options.accountScopeParams.value)
  const allProviderModelScopeParams = computed<AccountScopeParams>(() => editingId.value ? editingAccountScopeParams() : createScopeParams.value)
  const {
    loadProviderModelOptions,
    providerModelOptions: loadedProviderModelOptions,
    providerModelsLoading,
    providerModelOptionsSettled,
    providerModelOptionsTruncated,
    resetProviderModelOptions
  } = useAccountProviderModelOptions({
    // 通用中转账户的模型候选来自全供应商目录（providerCode 缺省）。
    currentProviderCode: () => accountModelCatalogProviderCode(),
    extractApiErrorMessage: options.extractApiErrorMessage,
    isManagementView: options.isManagementView,
    modelScopeParams: allProviderModelScopeParams
  })
  // 映射客户端模型候选池（2026-11-07 跨协议退役契约）：source 可跨供应商，
  // 池不传 providerCode（全供应商目录），也不传 protocol（目录全量行，前端按
  // 映射行协议 token 过滤）；只作为左侧输入建议，目录缺失或加载失败不阻止保存。
  const {
    loading: mappingPoolModelsLoading,
    loadModelOptions: loadMappingPoolModelOptions,
    modelOptionsTruncated: mappingPoolModelOptionsTruncated,
    resetModelOptions: resetMappingPoolModelOptions,
    selectOptions: mappingSourceModelOptions
  } = useProviderModelSelectOptions({
    scopeParams: allProviderModelScopeParams,
    onLoadError: (error) => {
      message.error(options.extractApiErrorMessage(error, '加载客户端模型目录失败'))
    }
  })
  const mappingSourceModelOptionsTruncated = mappingPoolModelOptionsTruncated
  const strategyModelsLoading = computed(() => providerModelsLoading.value || mappingPoolModelsLoading.value)
  const {
    accountTagOptions,
    accountTagOptionsLoading,
    deleteAccountTag,
    deletingAccountTagId,
    loadAccountTagOptions,
    resetAccountTagOptions
  } = useAccountEditTagOptions({
    accountTagOperationScopeParams,
    extractApiErrorMessage: options.extractApiErrorMessage,
    form,
    isManagementView: options.isManagementView
  })
  const targetSystemAccountLabel = computed(() => {
    if (!options.isManagementView.value) return undefined
    const systemAccountId = createScopeParams.value?.systemAccountId
    return buildTargetSystemAccountLabel(options.systemAccounts.value, systemAccountId, options.systemAccountSelection?.value)
  })

  const groupOptions = computed(() => groupOptionsWithSelected(options.groups.value, [form.groupId]))
  const availableProviders = computed(mergedProviderDefinitions)
  const selectedProvider = computed(() => availableProviders.value.find((provider) => provider.code === form.providerCode))
  const selectedProtocolProfile = computed(() => selectedProvider.value
    ? selectedProvider.value.protocolProfiles.find((profile) => profile.presetCode === form.connectionPresetCode)
      ?? selectedProvider.value.protocolProfiles.find((profile) => profile.id === form.providerProtocolProfileId)
      ?? selectedProvider.value.protocolProfiles.find((profile) => profile.id === selectedProvider.value?.defaultProtocolProfileId)
      ?? selectedProvider.value.protocolProfiles[0]
    : undefined)
  // 支持协议候选（2026-12-02 账户去供应商化）：通用中转账户取全部 generic
  // 档案声明面并集（四项）；十家厂商账户限当前档案声明面（计划 §7）。
  const accountProtocolFaceOptions = computed(() => {
    if (form.capabilityDomain !== 'chat') return []
    const provider = selectedProvider.value
    if (!provider) return []
    return accountChatProtocolFaceOptions({
      profiles: provider.protocolProfiles,
      currentProfileId: form.providerCode === 'generic'
        ? undefined
        : (selectedProtocolProfile.value?.id ?? form.providerProtocolProfileId)
    })
  })
  // 五域协议候选（2026-12-02 五域协议选择）：候选只来自 connector-options 投影的
  // domainProtocols；跨供应商归组取代表档案（generic 优先），chat 域为空。
  const domainProtocolOptions = computed(() => (
    accountDomainProtocolOptions(availableProviders.value, form.capabilityDomain)
  ))
  const currentDomainProtocolCode = computed(() => (
    accountDomainProtocolCode(selectedProtocolProfile.value, form.capabilityDomain)
  ))
  // 五域标题按厂商原生协议全名显示（如「火山引擎 · 豆包语音」）；通用中转不带协议段。
  const currentDomainProtocolLabel = computed(() => (
    domainProtocolOptions.value.find((item) => item.value === currentDomainProtocolCode.value)?.label
  ))
  // connector-options 投影装载态透传到五域协议下拉：区分「加载中」与「暂无可选」。
  const domainProtocolLoading = computed(() => options.connectorCatalogLoading.value)
  // 编辑态账户身份不可变；只有一个候选时同样锁定（下拉禁用但仍显示选中项）。
  const domainProtocolLocked = computed(() => (
    Boolean(editingId.value) || domainProtocolOptions.value.length <= 1
  ))
  // 厂商原生协议之间的手填 Base URL 在切换后保留，仅在地址未被再次改动时提示。
  const keptBaseUrlHint = ref<string>()
  const baseUrlKeptByProtocolSwitch = computed(() => (
    Boolean(keptBaseUrlHint.value) && form.baseUrl === keptBaseUrlHint.value
  ))
  // v8-C：目录 mode 服务端已按账户能力域过滤。对话域再叠协议层过滤
  // （providerModelsForProtocolProfile，gpt images 分支已随对话域纯粹化删除）；
  // 媒体域旁路聊天档案协议过滤——媒体行的协议 token（video/audio_speech/images）
  // 与对话档案 endpointFamilies 不相交，经其过滤会把域内模型清空，媒体域的协议
  // 正确性由统一向导的域 token 过滤承担。
  const providerModelOptions = computed(() => {
    // 通用中转账户支持多协议，模型候选 = 域目录全集（不再按测试协议档案过滤）：
    // 计划 §7「支持模型 / 模型映射候选来自全供应商目录按域过滤」。
    if (form.capabilityDomain === 'chat' && form.providerCode === 'generic') {
      return loadedProviderModelOptions.value
    }
    if (!capabilityDomainIsMedia(form.capabilityDomain)) {
      return providerModelsForProtocolProfile(
        loadedProviderModelOptions.value,
        selectedProtocolProfile.value,
        form.capabilityDomain
      )
    }
    // 媒体域：服务端已按目录 mode 过滤；这里保留退役媒体表单的协议 token 二次
    // 保险，custom 手加模型行未声明协议的仍属域外候选。
    const tokens = new Set(mediaDomainModelProtocolTokens(form.capabilityDomain))
    if (!tokens.size) return loadedProviderModelOptions.value
    return loadedProviderModelOptions.value.filter((option) =>
      option.supportedApiProtocols?.some((protocol) => tokens.has(protocol)))
  })
  // 协议族单选（OAuth 账户退场与协议单选改造）：选项由 connector options 按
  // 当前供应商 + 能力域过滤；编辑态只读展示。
  const protocolChoices = computed(() => accountProtocolChoicesForProvider(selectedProvider.value, form.capabilityDomain))
  const selectedProtocolChoice = computed(() => protocolChoices.value.find((choice) =>
    choice.value === form.connectionPresetCode
    && choice.protocolFamily === form.protocolFamily)
    ?? protocolChoices.value.find((choice) =>
      choice.providerProtocolProfileId === form.providerProtocolProfileId
      && choice.protocolFamily === form.protocolFamily)
    ?? protocolChoices.value.find((choice) => choice.protocolFamily === form.protocolFamily))
  const hasAccountIdentity = computed(() => Boolean(form.providerCode && form.providerProtocolProfileId && form.protocolFamily))
  // 账户唯一形态是 API Key；保留该 computed 供表单分支与测试状态使用。
  const isApiKeyForm = computed(() => hasAccountIdentity.value)
  const editingAuthorizedAccount = computed(() => {
    const account = options.accounts.value.find((item) => item.id === editingId.value)
    // T229：管理视图实例行（accessType 非 'authorized'，按实例标记识别）与
    // 授权接收方视图行同样只读，标题/表单禁用态/保存门禁共用本判定。
    return Boolean(
      editingId.value
      && account
      && (isAuthorizedAccount(account) || isAuthorizationInstanceAccount(account))
    )
  })
  const {
    lastValidationFailure,
    saveAccount,
    saving
  } = useAccountEditSaveFlow({
    accountAdvancedDetailLoaded,
    accountErrorPolicyRules,
    accountResponseInspectionRules,
    accounts: options.accounts,
    createScopeParams,
    cloningSourceId,
    editingAccountDetail,
    editingAccountAdvancedDetail,
    editingAccountScopeParams,
    editingAdvancedBaseline,
    editingBasicBaseline,
    editingId,
    extractApiErrorMessage: options.extractApiErrorMessage,
    form,
    isManagementView: options.isManagementView,
    loadData: options.loadData,
    refreshAccountMutationRows: options.refreshAccountMutationRows,
    providerModelOptions,
    modalOpen,
    providers: availableProviders
  })
  const editingSystemAccountLabel = computed(() => {
    if (!options.isManagementView.value) return ''
    const listAccount = options.accounts.value.find((item) => item.id === editingId.value)
    const account = listAccount ?? editingAccountDetail.value
    const accountLabel = listAccount?.systemAccountName?.trim()
    if (accountLabel) return accountLabel
    const systemAccountId = account?.systemAccountId
    if (!systemAccountId) return ''
    return buildTargetSystemAccountLabel(options.systemAccounts.value, systemAccountId)
  })
  const modalTitle = computed(() => accountEditModalTitle({
    cloningSourceId: cloningSourceId.value,
    domainProtocolLabel: form.capabilityDomain !== 'chat'
      && normalizeProviderToken(form.providerCode) !== GENERIC_VENDOR_CODE
      ? currentDomainProtocolLabel.value
      : undefined,
    editingAuthorizedAccount: editingAuthorizedAccount.value,
    editingId: editingId.value,
    editingSystemAccountLabel: editingSystemAccountLabel.value,
    providerCode: form.providerCode,
    providers: availableProviders.value,
    targetSystemAccountLabel: targetSystemAccountLabel.value
  }))
  const modalConfirmLoading = computed(() => saving.value)
  const modalOkButtonProps = computed(() => ({
    type: 'primary' as const,
    disabled: accountEditDetailLoading.value
      || accountAdvancedDetailLoading.value
      || saving.value
      || !hasAccountIdentity.value
  }))
  const selectedProtocolTitle = computed(() => hasAccountIdentity.value ? selectedProtocolChoice.value?.label ?? '' : '')
  const apiKeyTestDetails = computed<AccountApiKeyRuntimeDetail[] | undefined>(() => {
    if (!modalOpen.value || accountEditDetailLoading.value || !isApiKeyForm.value || editingAuthorizedAccount.value) return undefined
    return draftApiKeyTestRuntimeDetailsForPayload(options.draftApiKeyTestSnapshot?.value, currentDraftTestPayload())
  })
  const accountApiKeyRuntimeDetails = computed<AccountApiKeyRuntimeDetail[] | undefined>(() => (
    visibleSavedAccountApiKeyRuntimeDetails(savedApiKeyRuntimeSnapshot.value, form.apiKeys)
  ))

  // 域参数由调用方显式传入（初始化 :172 的空表单先于 form 就绪，读不到域）：
  // 表单预填与 pristine 判定必须按当前能力域取档案缺省 Base URL。
  function defaultForm(
    providerCode = '',
    protocolFamily: AccountProtocolFamily | '' = '',
    providerProtocolProfileId = '',
    capabilityDomain?: AccountCapabilityDomain
  ): AccountFormModel {
    return defaultAccountForm(providerCode, protocolFamily, mergedProviderDefinitions(), providerProtocolProfileId, capabilityDomain)
  }

  function mergedProviderDefinitions(): ProviderDefinition[] {
    return mergeAccountProviderDefinitions(
      options.providers.value,
      options.providerDefinitions.value
    )
  }

  /**
   * connector-options 投影就绪判定（P5c2）：投影装载中或失败时不打开创建/编辑
   * 表单——空档案表单既不可保存也无法给出权威默认值。列表行仍可见，页面顶部
   * 错误横幅提供重试入口。
   */
  function connectorCatalogReady(): boolean {
    return !options.connectorCatalogLoading.value && !options.connectorCatalogError.value
  }

  async function ensureConnectorCatalogReady(): Promise<void> {
    try {
      await options.ensureConnectorCatalog()
    } catch (error) {
      // 错误态由 useAccountListData 统一置位；这里只保留原始错误日志。
      console.error(error)
    }
  }

  function warnConnectorCatalogNotReady(): void {
    message.warning('连接器目录未就绪，请稍后重试')
  }

  function resetForm(providerCode = '', protocolFamily: AccountProtocolFamily | '' = '') {
    accountEditDetailLoading.value = false
    accountAdvancedDetailLoading.value = false
    accountAdvancedDetailLoaded.value = false
    cloningSourceId.value = undefined
    editingScheduleFingerprint.value = undefined
    cloningScheduleFingerprint.value = undefined
    savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = false
    editingBasicBaseline.value = undefined
    editingAdvancedBaseline.value = undefined
    editingAccountAdvancedDetail.value = undefined
    keptBaseUrlHint.value = undefined
    clearDraftApiKeyTestSnapshot()
    Object.assign(form, defaultForm(providerCode, protocolFamily, undefined, form.capabilityDomain))
    resetDeferredAccountOptionState()
    ensureDefaultGroupSelected(form.providerCode)
    accountErrorPolicyRules.value = loadAccountErrorPolicyRules()
    inheritedErrorPolicyRules.value = systemInheritedErrorPolicyRulesPreview()
    accountResponseInspectionRules.value = loadAccountResponseInspectionRules()
    form.quotaRecoveryPolicy = loadAccountQuotaRecoveryPolicy(undefined)
  }

  function providerName(providerCode?: string) {
    return accountEditProviderName(providerCode, availableProviders.value)
  }

  function ensureDefaultGroupSelected(providerCode = form.providerCode) {
    if (!providerCode) {
      form.groupId = undefined
      form.group = undefined
      return
    }
    setFormGroup(resolveAccountDefaultGroupSelection({
      groups: options.groups.value,
      providerCode,
      selectedGroupId: form.groupId,
      cachedDefaultGroup: cachedDefaultGroupSelection()
    }))
  }

  async function openCreate() {
    await ensureConnectorCatalogReady()
    if (!connectorCatalogReady()) {
      warnConnectorCatalogNotReady()
      return
    }
    const requestToken = nextFormOpenRequestToken()
    if (options.isManagementView.value && !options.accountScopeParams.value?.systemAccountId) {
      message.warning('请先选择目标系统账户，再创建 AI 账户')
      options.onCreateGuardSystemAccount?.()
      return
    }
    editingId.value = undefined
    editingAccountDetail.value = undefined
    editingAccountAdvancedDetail.value = undefined
    editingScheduleFingerprint.value = undefined
    cloningScheduleFingerprint.value = undefined
    creatingAccountScopeParams.value = undefined
    if (!isCurrentFormOpenRequest(requestToken)) return
    // 2026-12-02 账户去供应商化：创建不再经过供应商卡片墙，直接落通用中转
    // （generic）表单；协议档案按能力域由 connector-options 投影解析。
    resetForm('generic', '')
    applyCachedDefaultGroup()
    accountAdvancedDetailLoaded.value = true
    accountAdvancedDetailLoading.value = false
    modalOpen.value = true
  }

  watch(
    () => options.groups.value,
    () => {
      if (modalOpen.value && !editingId.value && form.providerCode) {
        ensureDefaultGroupSelected()
      }
    }
  )

  watch(
    [
      () => [...form.supportedEndpointModes],
      () => form.providerCode,
      () => form.providerProtocolProfileId,
      // 测试协议独立于支持协议集合：切换测试协议后即使 mode 并集不变（同族内
      // 仍有并集重叠）也要复核检查形态。
      () => form.testProtocol,
      () => form.capabilityDomain
    ],
    () => {
      // 五域退役（AI账户上游接口能力设计 §5）：非对话域声明集已不存在，
      // 「检查请求形态」按域默认常量派生展示；存量合法记录值（27 值白名单内，
      // 如旧 qwen 音频的 audio_job_create）在编辑态原样保留，不强制归位。
      // 新建/克隆态必须归位本域常量：defaultAccountForm 以 provider 语义初始
      // （xAI→chat_sse 等），chat_sse 在白名单内仍「合法」，切域后残留进载荷
      // 会被后端按账户形态集拒绝（图像域 xAI 生图账户实测 400「请求形态
      // chat_sse 未启用」）。
      if (capabilityDomainIsMedia(form.capabilityDomain)
        || form.capabilityDomain === 'embedding'
        || form.capabilityDomain === 'rerank') {
        const domainDefault = defaultHealthCheckEndpointModeForCapabilityDomain({
          capabilityDomain: form.capabilityDomain
        })
        if (!editingId.value || !isAccountHealthCheckEndpointMode(form.healthCheckEndpointMode)) {
          form.healthCheckEndpointMode = domainDefault
        }
        return
      }
      const available = accountHealthCheckEndpointModeOptions(form.supportedEndpointModes)
      if (available.some((option) => option.value === form.healthCheckEndpointMode)) return
      // 测试协议默认形态（与后端 chatTestProtocolHealthCheckMode 同源）：Gemini
      // GenerateContent 取 generate_content_json，其余取面 SSE。可用时优先于
      // 供应商语义默认，保证检查形态落在测试协议能力集内。
      const testProtocolDefault = accountTestProtocolHealthCheckMode(form.testProtocol)
      if (testProtocolDefault && available.some((option) => option.value === testProtocolDefault)) {
        form.healthCheckEndpointMode = testProtocolDefault
        return
      }
      form.healthCheckEndpointMode = defaultAccountHealthCheckEndpointMode(
        form.providerCode,
        form.providerProtocolProfileId,
        form.supportedEndpointModes
      )
    },
    { immediate: true }
  )

  watch(
    [
      () => [...form.supportedModels],
      () => form.providerCode,
      () => form.providerProtocolProfileId
    ],
    () => {
      // 检查模型只能用 exact 支持项：prefix 项切换后自动改选首个精确锚点。
      const supportedModels = exactSupportedModelNames(form.supportedModels)
      const current = form.healthCheckModel.trim()
      if (!supportedModels.includes(current)) form.healthCheckModel = supportedModels[0] ?? ''
    },
    { immediate: true }
  )

  function handleModalCancel() {
    nextFormOpenRequestToken()
    accountEditDetailLoading.value = false
    accountAdvancedDetailLoading.value = false
    accountAdvancedDetailLoaded.value = false
    modalOpen.value = false
    clearDraftApiKeyTestSnapshot()
    savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = false
    editingBasicBaseline.value = undefined
    editingAdvancedBaseline.value = undefined
    editingAccountAdvancedDetail.value = undefined
    resetDeferredAccountOptionState()
    keptBaseUrlHint.value = undefined
  }

  function selectProvider(providerCode: string) {
    if (editingId.value || form.providerCode === providerCode) return
    const requestToken = formOpenRequestToken
    const systemAccountId = createScopeParams.value?.systemAccountId
    resetForm(providerCode, '')
    applyCachedDefaultGroup(providerCode)
    // 域默认 watch（如媒体表单）与 resetForm 落在同一 flush 周期内：快照必须等
    // flush 落定后再拍，否则 watch 改写过的字段会让回填等值判定误判为「用户已
    // 改动」而整体跳过（B3）。快照与加载都在 microtask 内完成，对外仍是同步入口。
    void nextTick().then(async () => {
      if (!isCurrentFormOpenRequest(requestToken) || !modalOpen.value || form.providerCode !== providerCode) return
      const initialDefaults = providerDefaultState(form)
      await applyProviderDefinitionDefaultsAfterLoad({
        ensureDefinition: () => options.ensureProviderDefinition(providerCode, systemAccountId),
        form,
        initialDefaults,
        isCurrent: () => isCurrentFormOpenRequest(requestToken) && modalOpen.value && form.providerCode === providerCode,
        resolvedDefaults: () => defaultForm(providerCode, '', undefined, form.capabilityDomain)
      })
    }).catch((error) => {
      if (!isCurrentFormOpenRequest(requestToken) || !modalOpen.value || form.providerCode !== providerCode) return
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '加载供应商定义失败'))
    })
  }

  function selectProtocol(choiceValue: string) {
    if (editingId.value) return
    const choice = protocolChoices.value.find((item) => item.value === choiceValue)
    if (!choice) return
    if (form.protocolFamily === choice.protocolFamily && form.providerProtocolProfileId === choice.providerProtocolProfileId) return
    const providerCode = choice.providerCode || form.providerCode
    applyProtocolChoice(choice, {
      keepCredentials: false,
      keepEditedBaseUrl: false,
      keepGroup: form.providerCode === providerCode,
      notifyBaseUrlChange: false,
      preserveOrFollowName: false
    })
  }

  interface ApplyProtocolChoiceOptions {
    /** 保留凭据（API Key / Key 策略与权重 / 语音应用 Token 按目标协议加固）。 */
    keepCredentials: boolean
    /** Base URL 未手填时随新档案预填；手填时按通用/厂商身份规则保留或重置。 */
    keepEditedBaseUrl: boolean
    /** 保留当前分组绑定（领域切换恒保留；chat 域仅在供应商不变时保留）。 */
    keepGroup: boolean
    /** 切换后 Base URL 发生一次性变化时给出视口内反馈（仅五域协议切换）。 */
    notifyBaseUrlChange: boolean
    /** 名称按 Base URL 跟随/清理旧厂商默认名（仅五域协议切换；chat 保持原重置语义）。 */
    preserveOrFollowName: boolean
  }

  /**
   * 协议切换的共享主体（2026-12-02 五域协议选择）：selectProtocol（chat 域）与
   * selectDomainProtocol（五域）共用同一重置链，差异只由 options 表达。
   * chat 域行为逐字段保持原 selectProtocol 语义。
   */
  function applyProtocolChoice(choice: AccountProtocolChoice, choiceOptions: ApplyProtocolChoiceOptions): void {
    cloningSourceId.value = undefined
    const providerCode = choice.providerCode || form.providerCode
    const providerProtocolProfileId = choice.providerProtocolProfileId
    // defaultForm 恒以 chat 域初始化；五域切换必须在同一 Object.assign 内写回域与
    // 域名协议面，否则模型目录/检查形态会按 chat 域瞬时重算。
    const currentDomain = form.capabilityDomain
    // 五域表单预填按能力域取档案缺省（domainDefaultBaseUrls），chat 首域值仅作回落。
    const defaults = defaultForm(providerCode, choice.protocolFamily, providerProtocolProfileId, currentDomain)
    // Base URL 三态：未手填（空或等于当前域的档案缺省）随新档案预填；通用中转 ↔
    // 厂商原生一律重置；厂商原生 ↔ 厂商原生保留手填值并给出确认提示。
    const currentProfileDefaultBaseUrl = (profileDefaultBaseUrlForDomain(selectedProtocolProfile.value, currentDomain) ?? '').trim()
    const currentBaseUrl = form.baseUrl
    const currentBaseUrlPristine = !currentBaseUrl.trim()
      || currentBaseUrl.trim() === currentProfileDefaultBaseUrl
    let nextBaseUrl = defaults.baseUrl
    let nextKeptBaseUrlHint: string | undefined
    if (choiceOptions.keepEditedBaseUrl && !currentBaseUrlPristine) {
      const currentIsGeneric = normalizeProviderToken(form.providerCode) === GENERIC_VENDOR_CODE
      const targetIsGeneric = normalizeProviderToken(providerCode) === GENERIC_VENDOR_CODE
      if (currentIsGeneric === targetIsGeneric) {
        nextBaseUrl = currentBaseUrl
        if (!currentIsGeneric) nextKeptBaseUrlHint = currentBaseUrl
      }
    }
    keptBaseUrlHint.value = nextKeptBaseUrlHint
    if (choiceOptions.notifyBaseUrlChange) {
      if (nextKeptBaseUrlHint) {
        message.info('已保留你填写的 Base URL，请确认与所选协议匹配')
      } else if (nextBaseUrl.trim() !== currentBaseUrl.trim()) {
        if (nextBaseUrl.trim()) {
          message.info('已按所选协议更新 Base URL')
        } else {
          message.info('已清空 Base URL，请填写通用中转站点根地址')
        }
      }
    }
    // 名称跟随（仅五域）：手填名不覆盖；空名生成「域名-6 位随机」；自动默认名
    // 换域名保后缀；切回无默认地址的通用中转时清空旧厂商默认名。chat 域不写
    // name，保持 defaultForm 重置的原语义。
    const nextName = choiceOptions.preserveOrFollowName
      ? nextAccountNameAfterProtocolSwitch({
          currentName: form.name,
          previousBaseUrl: currentBaseUrl,
          nextBaseUrl
        })
      : undefined
    // 语音应用 Access Token 仅目标协议仍需要（火山引擎 + 音频域）时保留。
    const keepSpeechCredentials = choiceOptions.keepCredentials
      && form.capabilityDomain === 'audio'
      && isVolcengineProviderCode(providerCode)
    Object.assign(form, {
      ...defaults,
      ...(currentDomain !== 'chat'
        ? {
            capabilityDomain: currentDomain,
            protocolFace: currentDomain,
            protocols: [currentDomain],
            testProtocol: currentDomain
          }
        : { capabilityDomain: currentDomain }),
      ...(choiceOptions.keepCredentials
        ? {
            apiKey: form.apiKey,
            apiKeys: [...form.apiKeys],
            apiKeyStrategy: form.apiKeyStrategy,
            apiKeyWeights: [...form.apiKeyWeights],
            speechAppId: keepSpeechCredentials ? form.speechAppId : '',
            speechToken: keepSpeechCredentials ? form.speechToken : ''
          }
        : {}),
      name: nextName ?? defaults.name,
      groupId: choiceOptions.keepGroup ? form.groupId : undefined,
      group: choiceOptions.keepGroup ? form.group : undefined,
      proxyProfileId: form.proxyProfileId,
      proxyPoolId: form.proxyPoolId,
      notes: form.notes,
      supportedModels: form.supportedModels.length ? form.supportedModels : defaults.supportedModels,
      serviceTierOverride: form.serviceTierOverride,
      reasoningEffortOverride: form.reasoningEffortOverride,
      modelMappings: form.modelMappings,
      tags: form.tags,
      concurrencyLimit: form.concurrencyLimit,
      rpmLimit: form.rpmLimit,
      priority: form.priority,
      privilege: form.privilege,
      status: form.status,
      statusSelectionExplicit: form.statusSelectionExplicit,
      accountExpiresAt: form.accountExpiresAt,
      availabilitySchedule: form.availabilitySchedule,
      baseUrl: nextBaseUrl
    })
    applyCachedDefaultGroup(providerCode)
  }

  /**
   * 五域协议选择（2026-12-02）：候选只来自 connector-options 投影，选中项的代表
   * 档案决定 providerCode / protocolFamily / 连接 preset；编辑态账户协议锁定。
   */
  function selectDomainProtocol(code: string) {
    if (editingId.value) return
    const normalized = code.trim()
    if (!normalized) return
    const option = domainProtocolOptions.value.find((item) => item.value === normalized)
    if (!option || !option.enabled) return
    if (form.providerCode === option.providerCode
      && form.providerProtocolProfileId === option.providerProtocolProfileId) return
    applyProtocolChoice({
      value: option.value,
      label: option.label,
      providerCode: option.providerCode,
      providerProtocolProfileId: option.providerProtocolProfileId,
      protocolFamily: option.protocolFamily
    }, {
      keepCredentials: true,
      keepEditedBaseUrl: true,
      keepGroup: true,
      notifyBaseUrlChange: true,
      preserveOrFollowName: true
    })
  }

  /**
   * 协议选择（2026-12-01 协议单选：一个账户恰好一个协议）：
   * - 跨档案：走既有 selectProtocol 重置链（保留模型选择、重置 Base URL），
   *   重置后写入本次选项的协议；
   * - 写入协议后表单 mode 集同步收窄为该协议的能力集（与后端
   *   ProtocolFaceModes 同源）：映射预校验、检查形态候选与草稿测试都只按
   *   该集合运行，和保存后的实际派发形态一致（检查形态不在集合内由既有
   *   watcher 归位到协议内默认形态）。
   */
  function selectProtocolChoice(choice: { profileId: string; face: string }) {
    if (editingId.value) return
    const profileId = choice.profileId.trim()
    if (!profileId) return
    const currentProfileId = selectedProtocolProfile.value?.id ?? form.providerProtocolProfileId
    if (currentProfileId !== profileId) {
      selectProtocol(profileId)
      const resolvedProfileId = selectedProtocolProfile.value?.id ?? form.providerProtocolProfileId
      if (resolvedProfileId !== profileId) return
    }
    // 选项 face 只对 chat 域有意义；五域协议 = 域名（与账户行 protocol_face 同源）。
    // 域内直接写域名；跨档案时 selectProtocol 已把 capabilityDomain 重置为 chat，
    // 此处先写 choice.face（可能为空），随后由弹窗 D3 watch 按域恢复域名并清声明模式集。
    form.protocolFace = form.capabilityDomain === 'chat' ? choice.face : form.capabilityDomain
    if (form.capabilityDomain !== 'chat') return
    // 旧「协议单选」入口（媒体域档案回退仍走本链）：chat 域写单元素支持协议
    // 集合，由统一收敛点回填 modes 与测试协议。
    if (choice.face) {
      form.protocols = [choice.face]
      form.testProtocol = choice.face
    }
    syncChatProtocolSelection()
    form.supportedEndpointModes = accountProtocolFaceModes({
      profile: selectedProtocolProfile.value,
      face: form.testProtocol,
      capabilityDomain: form.capabilityDomain
    })
  }

  // ---- 支持协议 / 测试协议（2026-12-02 去供应商化多协议） ----

  function protocolSelectionContentEqual(left: readonly string[], right: readonly string[]): boolean {
    return left.length === right.length && left.every((value, index) => value === right[index])
  }

  /** generic 账户按协议族解析连接档案（每族一个 preset）；厂商账户不切换档案。 */
  function genericProfileForFamily(family?: string) {
    const provider = selectedProvider.value
    if (!provider || form.providerCode !== 'generic' || !family) return undefined
    return provider.protocolProfiles.find((profile) => profile.presetCode.startsWith('generic_') && profile.protocolFamily === family)
      ?? provider.protocolProfiles.find((profile) => profile.protocolFamily === family)
  }

  /**
   * chat 域协议派生字段收敛（支持协议 → mode 集 / 测试协议 → 协议身份）：
   * - 支持协议去重归一；至少保留一项（空集回退首个候选）；
   * - 测试协议必须 ∈ 支持协议，否则归位首个支持协议；
   * - protocolFace 是测试协议的只读镜像；协议族/连接档案（generic）跟随
   *   测试协议所属族，保证健康检查、草稿测试与检查模型上下文一致；
   * - supportedEndpointModes = 所选协议能力集并集（与后端每连接
   *   ProtocolFaceModes 并集同源）。
   * 只在内容变化时写回，避免与监听器互相触发。
   */
  function syncChatProtocolSelection(): void {
    if (form.capabilityDomain !== 'chat' || !form.providerCode) return
    let protocols = normalizeAccountProtocolFaces(form.protocols)
    if (!protocols.length) {
      const fallback = accountProtocolFaceOptions.value[0]?.value
      if (!fallback) return
      protocols = [fallback]
    }
    if (!protocolSelectionContentEqual(protocols, form.protocols)) form.protocols = protocols
    let testProtocol = form.testProtocol.trim().toLowerCase()
    if (!protocols.includes(testProtocol)) testProtocol = protocols[0] ?? ''
    if (testProtocol !== form.testProtocol) form.testProtocol = testProtocol
    if (form.protocolFace !== testProtocol) form.protocolFace = testProtocol
    if (!testProtocol) return
    const family = accountProtocolFamilyForFace(testProtocol)
    if (family && form.protocolFamily !== family) form.protocolFamily = family
    const genericProfile = genericProfileForFamily(family)
    if (genericProfile) {
      if (form.providerProtocolProfileId !== genericProfile.id) form.providerProtocolProfileId = genericProfile.id
      if (form.connectionPresetCode !== genericProfile.presetCode) form.connectionPresetCode = genericProfile.presetCode
    }
    const modes = accountProtocolSelectionModes(protocols)
    if (!protocolSelectionContentEqual(modes, form.supportedEndpointModes)) {
      form.supportedEndpointModes = modes
    }
  }

  /** 测试协议默认检查形态（后端 PATCH 协议编辑同口径，Gemini 取非流式 JSON）。 */
  function applyTestProtocolHealthCheckMode(): void {
    if (form.capabilityDomain !== 'chat') return
    const preferred = accountTestProtocolHealthCheckMode(form.testProtocol)
    if (!preferred || !form.supportedEndpointModes.includes(preferred)) return
    form.healthCheckEndpointMode = preferred
  }

  /** 支持协议多选（至少 1 项；移除测试协议时测试协议归位首个支持协议）。 */
  function updateAccountProtocols(next: string[]): void {
    if (form.capabilityDomain !== 'chat') return
    const normalized = normalizeAccountProtocolFaces(next)
    if (!normalized.length) return
    const previousTestProtocol = form.testProtocol
    if (!protocolSelectionContentEqual(normalized, normalizeAccountProtocolFaces(form.protocols))) {
      form.protocols = normalized
    }
    syncChatProtocolSelection()
    if (form.testProtocol !== previousTestProtocol) applyTestProtocolHealthCheckMode()
  }

  /** 测试协议单选（必须 ∈ 已选支持协议）。 */
  function updateAccountTestProtocol(face: string): void {
    if (form.capabilityDomain !== 'chat') return
    const normalized = face.trim().toLowerCase()
    if (!normalized || !normalizeAccountProtocolFaces(form.protocols).includes(normalized)) return
    if (form.testProtocol !== normalized) form.testProtocol = normalized
    syncChatProtocolSelection()
    applyTestProtocolHealthCheckMode()
  }

  // 协议装载 / 域切换 / 测试协议变化的统一收敛点（用户编辑走上方显式入口）。
  watch(
    [
      () => modalOpen.value,
      () => form.capabilityDomain,
      () => form.providerCode,
      () => form.protocols.join('\n'),
      () => form.testProtocol
    ],
    () => {
      if (!modalOpen.value) return
      syncChatProtocolSelection()
    }
  )

  function applyCachedDefaultGroup(providerCode = form.providerCode): void {
    if (!providerCode || form.groupId) return
    const defaultGroup = cachedDefaultGroupSelection()
    if (defaultGroup) {
      setFormGroup(defaultGroup)
      return
    }
    ensureDefaultGroupSelected(providerCode)
  }

  // 用户引用数据默认分组是 owner 级单一资源（T260 收敛：无 per-provider 维度），
  // 只按当前 self/admin 视图与创建账户 owner 作用域读内存缓存。
  function cachedDefaultGroupSelection(): GroupSelection | undefined {
    const referenceParams = {
      viewScope: options.isManagementView.value ? 'admin' : 'self',
      systemAccountId: createScopeParams.value?.systemAccountId
    } as const
    const referenceData = getCachedUserReferenceData(referenceParams)
    const defaultGroup = referenceData?.defaultGroup
    if (!defaultGroup) return undefined
    rememberGroupLabel(defaultGroup.id, defaultGroup.name)
    return { id: defaultGroup.id, name: defaultGroup.name }
  }

  async function openEdit(account: AccountListItem) {
    // 代理候选是懒加载的：冷会话直接打开编辑时下拉无候选，先用列表行回填标签缓存，
    // 避免把裸 proxy id 当成最终展示（前端通用组件规范 §3.5）。
    rememberAccountProxyLabel(account)
    await openEditAtPath(account.id, accountOperationScopeParams(account, options.accountScopeParams.value), account)
  }

  /**
   * openEdit 的状态装配主体（列表编辑与「创建成功转编辑」共用）：清创建/克隆残留、
   * 置 editingId 与加载态，拉取 edit-basic 基础详情并回填表单。modalOpen 的开合由
   * 调用方语义决定：openEdit 从关闭态打开，转编辑路径保持已开的弹窗不重置；
   * basic 详情加载失败时沿用 openEdit 既有行为复位并关闭弹窗。
   * listAccount 仅列表编辑路径传入：授权账户走只读授权分支；转编辑场景新账户
   * 尚无列表行且必为 owner 账户，传 undefined 直接走普通编辑分支。
   */
  async function openEditAtPath(
    accountId: string,
    scopeParams: AccountScopeParams,
    listAccount: AccountListItem | undefined
  ): Promise<void> {
    await ensureConnectorCatalogReady()
    if (!connectorCatalogReady()) {
      warnConnectorCatalogNotReady()
      return
    }
    const requestToken = nextFormOpenRequestToken()
    const editScopeParams = scopeParams
    editingId.value = accountId
    editingAccountDetail.value = undefined
    editingAccountAdvancedDetail.value = undefined
    accountAdvancedDetailLoaded.value = false
    accountAdvancedDetailLoading.value = false
    editingScheduleFingerprint.value = undefined
    cloningSourceId.value = undefined
    cloningScheduleFingerprint.value = undefined
    creatingAccountScopeParams.value = undefined
    accountEditDetailLoading.value = false
    clearDraftApiKeyTestSnapshot()
    savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = false
    editingBasicBaseline.value = undefined
    editingAdvancedBaseline.value = undefined
    resetDeferredAccountOptionState()
    keptBaseUrlHint.value = undefined

    // T229：授权只读链路两类行共用——授权接收方视图行（accessType='authorized'）
    // 与管理视图实例行（按实例标记识别，后端 advanced 面对两类行都投影
    // accessType='authorized' 且不下发凭据）。
    if (listAccount && (isAuthorizedAccount(listAccount) || isAuthorizationInstanceAccount(listAccount))) {
      accountEditDetailLoading.value = true
      modalOpen.value = true
      const advancedDetail = await loadAccountDetailForForm(accountId, editScopeParams, '加载账户详情失败')
      if (!isCurrentFormOpenRequest(requestToken)) return
      if (!advancedDetail || advancedDetail.accessType !== 'authorized') {
        accountEditDetailLoading.value = false
        modalOpen.value = false
        editingId.value = undefined
        editingAccountDetail.value = undefined
        editingAccountAdvancedDetail.value = undefined
        return
      }
      const sourceAccount = authorizedAccountBasicDetail(listAccount, advancedDetail)
      if (!applyLoadedAccountDetailToEditForm(
        sourceAccount,
        advancedDetail,
        editScopeParams,
        '账户数据结构异常，请清理后再编辑'
      )) {
        accountEditDetailLoading.value = false
        modalOpen.value = false
        editingId.value = undefined
        editingAccountDetail.value = undefined
        editingAccountAdvancedDetail.value = undefined
        return
      }
      accountAdvancedDetailLoaded.value = true
      accountEditDetailLoading.value = false
      modalOpen.value = true
      void loadAccountApiKeyRuntimeDetails()
      return
    }

    accountEditDetailLoading.value = true
    modalOpen.value = true
    const basicDetailRequest = loadAccountDetailForForm(accountId, editScopeParams, '加载账户基础配置失败', 'edit-basic')
    const sourceAccount = await basicDetailRequest
    if (!isCurrentFormOpenRequest(requestToken)) return
    if (!sourceAccount) {
      accountEditDetailLoading.value = false
      modalOpen.value = false
      editingId.value = undefined
      editingAccountDetail.value = undefined
      editingAccountAdvancedDetail.value = undefined
      return
    }
    if (!applyLoadedAccountDetailToEditForm(
      sourceAccount,
      undefined,
      editScopeParams,
      '账户基础配置结构异常，请清理后再编辑'
    )) {
      accountEditDetailLoading.value = false
      modalOpen.value = false
      editingId.value = undefined
      editingAccountDetail.value = undefined
      editingAccountAdvancedDetail.value = undefined
      return
    }
    accountAdvancedDetailLoaded.value = false
    accountEditDetailLoading.value = false
    void loadAccountApiKeyRuntimeDetails()
  }

  async function ensureAccountEditDetailLoaded(): Promise<boolean> {
    if (!editingId.value) return true
    const requestToken = formOpenRequestToken
    while (accountEditDetailLoading.value && isCurrentFormOpenRequest(requestToken)) {
      await sleep(50)
    }
    return isCurrentFormOpenRequest(requestToken) && Boolean(editingAccountDetail.value)
  }

  async function loadAdvancedAccountDetail(): Promise<boolean> {
    if (!editingId.value) return true
    if (editingAuthorizedAccount.value) return accountAdvancedDetailLoaded.value
    if (accountAdvancedDetailLoaded.value) return true
    if (accountAdvancedDetailLoading.value) {
      const requestToken = formOpenRequestToken
      while (accountAdvancedDetailLoading.value && isCurrentFormOpenRequest(requestToken)) {
        await sleep(50)
      }
      return isCurrentFormOpenRequest(requestToken) && accountAdvancedDetailLoaded.value
    }
    const requestToken = formOpenRequestToken
    const scopeParams = editingAccountScopeParams()
    accountAdvancedDetailLoading.value = true
    const advancedDetail = await loadAccountDetailForForm(editingId.value, scopeParams, '加载账户高级配置失败')
    if (!isCurrentFormOpenRequest(requestToken)) return false
    const sourceAccount = editingAccountDetail.value
    if (!advancedDetail || !sourceAccount || advancedDetail.accessType !== 'owner') {
      accountAdvancedDetailLoading.value = false
      return false
    }
    if (applyLoadedAccountDetailToEditForm(
      sourceAccount,
      advancedDetail,
      scopeParams,
      '账户高级配置结构异常，请清理后再编辑',
      true
    )) {
      accountAdvancedDetailLoaded.value = true
    }
    accountAdvancedDetailLoading.value = false
    return accountAdvancedDetailLoaded.value
  }

  /** 目录查询 providerCode：通用中转账户取全供应商目录（不传 providerCode）。 */
  function accountModelCatalogProviderCode(providerCode = form.providerCode): string {
    return providerCode === 'generic' ? '' : providerCode
  }

  async function loadCurrentProviderModelOptions(keyword = ''): Promise<void> {
    await loadProviderModelOptions(accountModelCatalogProviderCode(), {
      keyword,
      // v8-C：模型候选按账户能力域过滤目录 mode（对话账户选不出非对话模型）。
      modes: [...DOMAIN_MODEL_MODES[form.capabilityDomain]],
      selectedIds: [
        ...exactSupportedModelNames(form.supportedModels),
        ...form.modelMappings.map((mapping) => mapping.sourceModel)
      ]
    })
  }

  // 「上游请求覆盖」按供应商级声明能力显示，判定依赖 providerModelOptions 这份
  // 当前供应商模型目录；只在点开模型下拉时加载，编辑既有账户会在详情回填改写
  // providerCode 后永远拿到空目录（scope watch 已清空、无人重新加载），整块隐藏。
  // 因此弹窗内供应商确定/切换后自动加载该供应商目录。映射 source 候选池（跨供应商）
  // 不依赖供应商选择，打开弹窗/装载编辑详情时主动加载（跨协议退役契约）。
  watch(
    [
      () => modalOpen.value,
      () => form.providerCode,
      () => allProviderModelScopeParams.value?.systemAccountId,
      () => editingAccountDetail.value,
      // 能力域变化（含五域协议切换保留域）也要按目标域 modes 重新拉目录。
      () => form.capabilityDomain
    ],
    ([open, providerCode]) => {
      if (!open) return
      // 编辑态详情回填前 providerCode 是上一个表单的残留值：跳过这次错误请求，
      // 等详情回填后由 providerCode/editingAccountDetail 变化触发一次正确加载。
      if (editingId.value && !editingAccountDetail.value) return
      if (providerCode) void loadCurrentProviderModelOptions()
      void loadMappingSourceModelOptions()
    }
  )

  async function loadMappingSourceModelOptions(keyword = ''): Promise<void> {
    const selectedIds = form.modelMappings
      .map((mapping) => mapping.sourceModel.trim())
      .filter(Boolean)
    await loadMappingPoolModelOptions({
      ...(keyword.trim() ? { keyword: keyword.trim() } : {}),
      selectedIds
    })
  }

  function applyLoadedAccountDetailToEditForm(
    sourceAccount: AccountEditBasicDetail,
    advancedDetail: AccountAdvancedDetail | undefined,
    _editScopeParams: AccountScopeParams | undefined,
    errorMessage: string,
    preserveBasicFields = false
  ): boolean {
    const preserveTypedApiKeys = normalizedAccountApiKeys(form).length > 0
    const preservedBasic = preserveBasicFields
      ? {
          name: form.name,
          groupId: form.groupId,
          group: form.group,
          concurrencyLimit: form.concurrencyLimit,
          rpmLimit: form.rpmLimit,
          priority: form.priority,
          privilege: form.privilege,
          status: form.status,
          statusSelectionExplicit: form.statusSelectionExplicit,
          tags: [...form.tags],
          notes: form.notes,
          baseUrl: form.baseUrl,
          protocols: [...form.protocols],
          testProtocol: form.testProtocol,
          protocolFace: form.protocolFace,
          protocolFamily: form.protocolFamily,
          providerProtocolProfileId: form.providerProtocolProfileId,
          connectionPresetCode: form.connectionPresetCode,
          supportedEndpointModes: [...form.supportedEndpointModes],
          supportedModels: [...form.supportedModels],
          healthCheckModel: form.healthCheckModel,
          healthCheckEndpointMode: form.healthCheckEndpointMode,
          ...(preserveTypedApiKeys
            ? {
                apiKey: form.apiKey,
                apiKeys: [...form.apiKeys],
                apiKeyStrategy: form.apiKeyStrategy,
                apiKeyWeights: [...form.apiKeyWeights]
              }
            : {})
        }
      : undefined
    const defaults = defaultForm(sourceAccount.driverCode, sourceAccount.protocolFamily ?? '', sourceAccount.providerProtocolProfileId, options.capabilityDomain.value)
    const selectedGroup = sourceAccount.boundGroupId
      ? groupSelectionForId(sourceAccount.boundGroupId, sourceAccount.boundGroupName)
      : undefined
    const fallbackGroupId = options.groupIdForAccount(sourceAccount.id)
    const commonLoadInput = {
      credentials: {
        ...sourceAccount.credentials,
        ...(advancedDetail?.credentials ?? {})
      },
      defaults,
      fallbackGroupId,
      selectedGroup,
      allowMissingBaseUrl: advancedDetail?.accessType === 'authorized',
      // 五域退役：装载按路由域裁剪声明集（非对话域恒空集）。
      capabilityDomain: options.capabilityDomain.value
    }
    let formPatch: AccountFormModel
    let advancedLoad: ReturnType<typeof buildAccountEditFormLoad> | undefined
    try {
      if (!advancedDetail) {
        formPatch = buildAccountBasicEditFormLoad({
          ...commonLoadInput,
          account: sourceAccount
        }).patch
      } else {
        advancedLoad = buildAccountEditFormLoad({
          ...commonLoadInput,
          account: sourceAccount,
          advanced: advancedDetail
        })
        formPatch = advancedLoad.patch
      }
    } catch (error) {
      reportAccountFormLoadError(error, errorMessage)
      return false
    }
    const basicBaseline = advancedDetail
      ? undefined
      : buildAccountBasicEditSnapshot(formPatch, sourceAccount.credentials)
    const advancedBaseline = advancedLoad
      ? buildAccountSavePayload({
          accounts: options.accounts.value,
          accountDetail: sourceAccount,
          editingId: sourceAccount.id,
          form: advancedLoad.patch,
          errorPolicyRules: advancedLoad.errorPolicyRules,
          responseInspectionRules: advancedLoad.responseInspectionRules,
          providers: availableProviders.value
        })
      : undefined
    editingId.value = sourceAccount.id
    editingAccountDetail.value = sourceAccount
    editingAccountAdvancedDetail.value = advancedDetail
    cloningSourceId.value = undefined
    creatingAccountScopeParams.value = undefined
    Object.assign(form, formPatch)
    if (preservedBasic) {
      Object.assign(form, preservedBasic)
    }
    if (basicBaseline) editingBasicBaseline.value = basicBaseline
    editingAdvancedBaseline.value = advancedDetail?.accessType === 'owner' ? advancedBaseline : undefined
    editingScheduleFingerprint.value = advancedLoad?.scheduleFingerprint
    cloningScheduleFingerprint.value = undefined
    accountErrorPolicyRules.value = advancedLoad?.errorPolicyRules ?? loadAccountErrorPolicyRules()
    inheritedErrorPolicyRules.value = advancedLoad?.inheritedErrorPolicyRules ?? []
    accountResponseInspectionRules.value = advancedLoad?.responseInspectionRules ?? loadAccountResponseInspectionRules()
    form.quotaRecoveryPolicy = advancedLoad?.patch.quotaRecoveryPolicy ?? loadAccountQuotaRecoveryPolicy(undefined)
    return true
  }

  async function openClone(account: AccountListItem) {
    await ensureConnectorCatalogReady()
    if (!connectorCatalogReady()) {
      warnConnectorCatalogNotReady()
      return
    }
    const requestToken = nextFormOpenRequestToken()
    savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = false
    editingBasicBaseline.value = undefined
    editingAdvancedBaseline.value = undefined
    editingAccountAdvancedDetail.value = undefined
    resetDeferredAccountOptionState()
    keptBaseUrlHint.value = undefined
    const cloneScopeParams = accountOperationScopeParams(account, options.accountScopeParams.value)
    if (options.isManagementView.value && !cloneScopeParams?.systemAccountId) {
      message.warning('无法确定克隆目标系统账户，请先筛选目标系统账户后再克隆')
      return
    }
    let sourceAccount
    try {
      sourceAccount = options.isManagementView.value
        ? await api.accounts.cloneContext(account.id, cloneScopeParams)
        : await api.myAccounts.cloneContext(account.id)
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '加载克隆账户配置失败'))
      return
    }
    if (!isCurrentFormOpenRequest(requestToken)) return
    // 协议面是账户不可变事实：clone-context 未必回传，列表行携带的 protocolFace
    // 作为来源面回填的后备来源；目标档案未声明该面时由 loader 落空。
    sourceAccount.protocolFace = sourceAccount.protocolFace ?? account.protocolFace
    accountEditDetailLoading.value = false
    editingId.value = undefined
    editingAccountDetail.value = undefined
    editingAccountAdvancedDetail.value = undefined
    editingScheduleFingerprint.value = undefined
    cloningSourceId.value = sourceAccount.id
    creatingAccountScopeParams.value = cloneScopeParams
    const defaults = defaultForm(sourceAccount.driverCode, sourceAccount.protocolFamily ?? '', sourceAccount.providerProtocolProfileId, options.capabilityDomain.value)
    const sourceGroupId = sourceAccount.boundGroupId
      ?? options.groupIdForAccount(account.id)
      ?? account.boundGroupId
    const selectedGroup = groupSelectionForId(
      sourceGroupId,
      sourceAccount.boundGroupName ?? account.boundGroupName
    )
    let formLoad: ReturnType<typeof buildAccountCloneFormLoad>
    try {
      formLoad = buildAccountCloneFormLoad({
        account: sourceAccount,
        defaults,
        selectedGroup,
        // 五域退役：克隆不透传来源声明集（非对话域恒空集）。
        capabilityDomain: options.capabilityDomain.value,
        providers: availableProviders.value
      })
    } catch (error) {
      reportAccountFormLoadError(error, '克隆来源账户数据结构异常，请清理后再克隆')
      return
    }
    Object.assign(form, formLoad.patch)
    cloningScheduleFingerprint.value = formLoad.scheduleFingerprint
    accountErrorPolicyRules.value = formLoad.errorPolicyRules
    inheritedErrorPolicyRules.value = formLoad.inheritedErrorPolicyRules
    accountResponseInspectionRules.value = formLoad.responseInspectionRules
    form.quotaRecoveryPolicy = formLoad.patch.quotaRecoveryPolicy ?? loadAccountQuotaRecoveryPolicy(undefined)
    modalOpen.value = true
  }

  async function loadAccountDetailForForm(
    accountId: string,
    scopeParams: AccountScopeParams | undefined,
    fallbackMessage: string,
    level: 'edit-basic'
  ): Promise<AccountEditBasicDetail | undefined>
  async function loadAccountDetailForForm(
    accountId: string,
    scopeParams: AccountScopeParams | undefined,
    fallbackMessage: string,
    level?: 'advanced'
  ): Promise<AccountAdvancedDetail | undefined>
  async function loadAccountDetailForForm(
    accountId: string,
    scopeParams: AccountScopeParams | undefined,
    fallbackMessage: string,
    level: AccountDetailLevel = 'advanced'
  ): Promise<AccountEditBasicDetail | AccountAdvancedDetail | undefined> {
    try {
      if (options.isManagementView.value) {
        return level === 'edit-basic'
          ? await api.accounts.editBasicDetail(accountId, scopeParams)
          : await api.accounts.advancedDetail(accountId, scopeParams)
      }
      return level === 'edit-basic'
        ? await api.myAccounts.editBasicDetail(accountId)
        : await api.myAccounts.advancedDetail(accountId)
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, fallbackMessage))
      return undefined
    }
  }

  async function fetchAccountApiKeyRuntimeForEdit(
    accountId: string,
    scopeParams: AccountScopeParams | undefined
  ): Promise<AccountApiKeyRuntimeResponse | undefined> {
    return options.isManagementView.value
      ? await api.accounts.apiKeyRuntime(accountId, scopeParams)
      : await api.myAccounts.apiKeyRuntime(accountId)
  }

  async function loadAccountApiKeyRuntimeDetails(force = false): Promise<void> {
    const account = editingAccountDetail.value
    const apiKeys = normalizedAccountApiKeys(form)
    if (!account || apiKeys.length < 2 || accountApiKeyRuntimeLoading.value) return
    if (!force && visibleSavedAccountApiKeyRuntimeDetails(savedApiKeyRuntimeSnapshot.value, apiKeys)) return
    const configRevision = account.configRevision
    if (typeof configRevision !== 'number' || !Number.isInteger(configRevision) || configRevision < 1) {
      message.error('账户配置版本缺失或无效，请关闭弹窗并刷新列表后重试')
      return
    }
    const requestToken = formOpenRequestToken
    const failureMessage = force ? '刷新多 Key 运行状态失败，请稍后重试' : '加载多 Key 运行状态失败，请稍后重试'
    if (force) savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = true
    try {
      const response = await fetchAccountApiKeyRuntimeForEdit(account.id, editingAccountScopeParams())
      if (!response) {
        if (isCurrentFormOpenRequest(requestToken)) message.error(failureMessage)
        return
      }
      if (!isCurrentFormOpenRequest(requestToken) || editingAccountDetail.value?.id !== account.id) return
      savedApiKeyRuntimeSnapshot.value = createSavedAccountApiKeyRuntimeSnapshot({
        accountId: account.id,
        configRevision,
        apiKeys,
        response
      })
    } catch (error) {
      console.error(error)
      if (isCurrentFormOpenRequest(requestToken)) message.error(failureMessage)
    } finally {
      if (isCurrentFormOpenRequest(requestToken)) accountApiKeyRuntimeLoading.value = false
    }
  }

  function handleAccountTagOptionsDropdown(open: boolean): void {
    if (open) void loadAccountTagOptions(accountTagOperationScopeParams())
  }

  function nextFormOpenRequestToken(): number {
    formOpenRequestToken += 1
    return formOpenRequestToken
  }

  function isCurrentFormOpenRequest(requestToken: number): boolean {
    return requestToken === formOpenRequestToken
  }

  function resetDeferredAccountOptionState(): void {
    resetProviderModelOptions()
    resetMappingPoolModelOptions()
    resetAccountTagOptions()
  }

  onBeforeUnmount(() => {
    nextFormOpenRequestToken()
    resetDeferredAccountOptionState()
  })

  return {
    accountAdvancedDetailLoaded,
    accountAdvancedDetailLoading,
    accountEditDetailLoading,
    accountErrorPolicyRules,
    inheritedErrorPolicyRules,
    accountResponseInspectionRules,
    accountApiKeyRuntimeDetails,
    accountApiKeyRuntimeLoading,
    apiKeyTestDetails,
    accountProtocolFaceOptions,
    accountTagOptions,
    accountTagOptionsLoading,
    baseUrlKeptByProtocolSwitch,
    protocolChoices,
    availableProviders,
    cloningSourceId,
    createScopeParams,
    allProviderModelScopeParams,
    currentDomainProtocolCode,
    domainProtocolLoading,
    domainProtocolLocked,
    domainProtocolOptions,
    lastValidationFailure,
    editingId,
    editingAccountDetail,
    editingAccountAdvancedDetail,
    editingAuthorizedAccount,
    ensureDefaultGroupSelected,
    form,
    deleteAccountTag,
    deletingAccountTagId,
    groupOptions,
    handleModalCancel,
    hasAccountIdentity,
    isApiKeyForm,
    mappingSourceModelOptions,
    modalConfirmLoading,
    modalOkButtonProps,
    modalOpen,
    modalTitle,
    openClone,
    openCreate,
    openEdit,
    ensureAccountEditDetailLoaded,
    loadAdvancedAccountDetail,
    loadAccountApiKeyRuntimeDetails,
    loadCurrentProviderModelOptions,
    loadMappingSourceModelOptions,
    handleAccountTagOptionsDropdown,
    mappingSourceModelOptionsTruncated,
    providerName,
    providerModelOptions,
    providerModelsLoading,
    providerModelOptionsSettled,
    providerModelOptionsTruncated,
    currentDraftTestPayload,
    saveAccount,
    selectDomainProtocol,
    selectProtocolChoice,
    updateAccountProtocols,
    updateAccountTestProtocol,
    selectedProtocolChoice,
    selectedProtocolTitle,
    selectedProtocolProfile,
    selectedProvider,
    selectProvider,
    strategyModelsLoading,
    targetSystemAccountLabel
  }

  function groupSelectionForId(id: string | undefined, name: string | undefined): GroupSelection | undefined {
    const normalizedId = id?.trim()
    if (!normalizedId) return undefined
    const optionGroup = options.groups.value.find((group) => group.id === normalizedId)
    const normalizedName = optionGroup?.name?.trim() || name?.trim()
    if (!normalizedName) return form.group?.id === normalizedId ? form.group : undefined
    rememberGroupLabel(normalizedId, normalizedName)
    return { id: normalizedId, name: normalizedName }
  }

  function reportAccountFormLoadError(error: unknown, fallbackMessage: string): void {
    if (error instanceof AccountEditFormLoadError) {
      if (error.log) {
        console.error(error.cause ?? error)
      }
      message.error(error.fallbackMessage
        ? options.extractApiErrorMessage(error.cause ?? error, error.fallbackMessage)
        : error.message
      )
      return
    }
    console.error(error)
    message.error(options.extractApiErrorMessage(error, fallbackMessage))
  }

  function setFormGroup(group: GroupSelection | undefined): void {
    form.groupId = group?.id
    form.group = group
  }

  function editingAccountScopeParams(): AccountScopeParams {
    if (!editingId.value) return options.accountScopeParams.value
    const listAccount = options.accounts.value.find((item) => item.id === editingId.value)
    if (listAccount) return accountOperationScopeParams(listAccount, options.accountScopeParams.value)
    const detail = editingAccountDetail.value
    const systemAccountId = detail?.systemAccountId
      ?? detail?.ownerSystemAccountId
      ?? options.accountScopeParams.value?.systemAccountId
    return systemAccountId ? { systemAccountId } : undefined
  }

  function accountTagOperationScopeParams(): AccountScopeParams {
    return editingId.value ? editingAccountScopeParams() : createScopeParams.value
  }

  function clearDraftApiKeyTestSnapshot(): void {
    if (options.draftApiKeyTestSnapshot) {
      options.draftApiKeyTestSnapshot.value = undefined
    }
  }

  function currentDraftTestPayload(): AccountDraftTestAccountPayload | undefined {
    try {
      return buildAccountDraftTestPayload({
        accounts: options.accounts.value,
        accountDetail: editingAccountDetail.value,
        editingId: editingId.value,
        form,
        errorPolicyRules: accountErrorPolicyRules.value,
        responseInspectionRules: accountResponseInspectionRules.value,
        mappingSourceModelOptions: mappingSourceModelOptions.value,
        mappingUpstreamModelOptions: providerModelOptions.value,
        providers: availableProviders.value
      })
    } catch {
      return undefined
    }
  }
}

/**
 * 供应商定义合并（2026-11-27 P5c2）：`fallback` 是 connector-options 投影装配
 * 结果，是连接器清单、协议档案与能力域的唯一来源；`loaded` 是
 * `/providers/:code` 的供应商级元数据。因此投影存在时：
 *
 * - `protocolProfiles` / `defaultProtocolProfileId` / `capabilities` /
 *   `capabilities` / `protocolCode` / `protocolVersion` 始终取 fallback，
 *   loaded 的旧档案不得反超投影；
 * - loaded 只覆盖 provider 级元数据（name/enabled/baseUrl/
 *   defaultHealthCheckModel/defaultSupportedModels/peakWindows 等），缺失时
 *   保留 fallback 值；
 * - fallback 无档案而 loaded 有档案时（仅测试或投影未装配场景）退回 loaded。
 */
export function mergeProviderDefinition(
  fallback: ProviderDefinition | undefined,
  loaded: ProviderDefinition | undefined
): ProviderDefinition | undefined {
  if (!fallback) return loaded
  if (!loaded) return fallback
  if (!fallback.protocolProfiles.length && loaded.protocolProfiles.length) {
    return { ...fallback, ...loaded }
  }
  return {
    ...fallback,
    ...loaded,
    protocolProfiles: fallback.protocolProfiles,
    defaultProtocolProfileId: fallback.defaultProtocolProfileId,
    protocolCode: fallback.protocolCode,
    protocolVersion: fallback.protocolVersion,
    capabilities: fallback.capabilities,
    baseUrl: loaded.baseUrl || fallback.baseUrl,
    defaultHealthCheckModel: loaded.defaultHealthCheckModel || fallback.defaultHealthCheckModel,
    defaultSupportedModels: loaded.defaultSupportedModels.length
      ? loaded.defaultSupportedModels
      : fallback.defaultSupportedModels,
    peakWindows: loaded.peakWindows ?? fallback.peakWindows
  }
}

export function mergeAccountProviderDefinitions(
  providerOptions: ProviderDefinition[],
  loadedDefinitions: ProviderDefinition[]
): ProviderDefinition[] {
  const loadedByCode = new Map<string, ProviderDefinition>(
    loadedDefinitions.map((provider) => [provider.code, provider])
  )
  const merged: ProviderDefinition[] = []
  const seen = new Set<string>()
  for (const provider of providerOptions) {
    seen.add(provider.code)
    merged.push(mergeProviderDefinition(provider, loadedByCode.get(provider.code)) ?? provider)
  }
  // 懒加载得到的完整定义可能覆盖基座之外的供应商码：追加时同样只以服务端
  // 元数据为准（无投影可合并）。投影里有连接器但基座缺该 vendor 时不新增供应
  // 商——供应商名单由 `/providers/*` 决定（投影装配阶段已按此忽略连接器）。
  for (const provider of loadedDefinitions) {
    if (!provider.code || seen.has(provider.code)) continue
    seen.add(provider.code)
    merged.push(provider)
  }
  return merged
}

export type ProviderDefaultState = Pick<
  AccountFormModel,
  | 'protocolFamily'
  | 'protocolFace'
  | 'providerProtocolProfileId'
  | 'connectionPresetCode'
  | 'baseUrl'
  | 'clientCompatibility'
  | 'supportedEndpointModes'
  | 'healthCheckEndpointMode'
>

interface ApplyProviderDefinitionDefaultsInput {
  ensureDefinition: () => Promise<ProviderDefinition | undefined>
  form: ProviderDefaultState
  initialDefaults: ProviderDefaultState
  isCurrent: () => boolean
  resolvedDefaults: () => ProviderDefaultState
}

export async function applyProviderDefinitionDefaultsAfterLoad(
  input: ApplyProviderDefinitionDefaultsInput
): Promise<void> {
  let definition = await input.ensureDefinition()
  // isCurrent 成立但 definition 缺失：ensureProviderDefinition 的全局请求代次被
  // 并发切换顶掉时以 undefined 结束在途请求而非抛错。静默放弃会让首次选择停留
  // 在空表单（B3 第二入口）——重试一次，仍失败则上抛由调用方提示用户。
  if (!definition && input.isCurrent()) {
    definition = await input.ensureDefinition()
    if (!definition && input.isCurrent()) {
      throw new Error('供应商定义加载失败，请重试')
    }
  }
  if (!definition || !input.isCurrent()) return
  const resolved = providerDefaultState(input.resolvedDefaults())
  // 字段级 pristine 判定（B3 根修）：逐字段与快照比较，只回填未被触碰的字段，
  // 替代旧的全量等值闸——同 flush 周期内域默认 watch 会改写个别字段，全量等值
  // 必然失败并静默跳过回填，权威默认值整体不落。
  const pristine = providerPristineFields(input.form, input.initialDefaults)
  if (pristine.has('protocolFamily')) {
    input.form.protocolFamily = resolved.protocolFamily
  }
  // 基座 provider 无档案、异步 definition 补全出档案时，默认首面必须随档案一起
  // 回填；空值不回填，避免把五域 D3 已落的域名面清空（媒体档案无面声明）。
  if (pristine.has('protocolFace') && resolved.protocolFace) {
    input.form.protocolFace = resolved.protocolFace
  }
  if (pristine.has('providerProtocolProfileId')) {
    input.form.providerProtocolProfileId = resolved.providerProtocolProfileId
    input.form.connectionPresetCode = resolved.connectionPresetCode
  }
  if (pristine.has('baseUrl')) input.form.baseUrl = resolved.baseUrl
  if (pristine.has('clientCompatibility')) input.form.clientCompatibility = resolved.clientCompatibility
  // 同 supportedEndpointModes：媒体供应商解析出的默认集为空时，健康检查形态
  // 已由域默认 watch 落位（video_create / audio_speech 等），不得用空默认集
  // 推导出的 chat 形态覆盖。
  if (pristine.has('healthCheckEndpointMode') && resolved.supportedEndpointModes.length > 0) {
    input.form.healthCheckEndpointMode = resolved.healthCheckEndpointMode
  }
  // 媒体供应商的协议档案默认集为空（媒体 modes 全部 opt-in，由域默认 watch
  // 按账户能力域落位）；此时空数组不是权威默认值，回填会清掉 watch 已选的
  // 视频/音频组。仅在解析出非空默认集时覆盖。
  if (pristine.has('supportedEndpointModes') && resolved.supportedEndpointModes.length > 0) {
    input.form.supportedEndpointModes = [...resolved.supportedEndpointModes]
  }
}

function providerDefaultState(form: ProviderDefaultState): ProviderDefaultState {
  return {
    protocolFamily: form.protocolFamily,
    protocolFace: form.protocolFace,
    providerProtocolProfileId: form.providerProtocolProfileId,
    connectionPresetCode: form.connectionPresetCode,
    baseUrl: form.baseUrl,
    clientCompatibility: form.clientCompatibility,
    supportedEndpointModes: [...form.supportedEndpointModes],
    healthCheckEndpointMode: form.healthCheckEndpointMode
  }
}

function providerPristineFields(
  form: ProviderDefaultState,
  initialDefaults: ProviderDefaultState
): Set<keyof ProviderDefaultState> {
  const pristine = new Set<keyof ProviderDefaultState>()
  if (form.protocolFamily === initialDefaults.protocolFamily) pristine.add('protocolFamily')
  if (form.protocolFace === initialDefaults.protocolFace) pristine.add('protocolFace')
  if (form.providerProtocolProfileId === initialDefaults.providerProtocolProfileId) pristine.add('providerProtocolProfileId')
  if (form.connectionPresetCode === initialDefaults.connectionPresetCode) pristine.add('connectionPresetCode')
  if (form.baseUrl === initialDefaults.baseUrl) pristine.add('baseUrl')
  if (form.clientCompatibility === initialDefaults.clientCompatibility) pristine.add('clientCompatibility')
  if (form.healthCheckEndpointMode === initialDefaults.healthCheckEndpointMode) pristine.add('healthCheckEndpointMode')
  if (form.supportedEndpointModes.length === initialDefaults.supportedEndpointModes.length
    && form.supportedEndpointModes.every((mode, index) => mode === initialDefaults.supportedEndpointModes[index])) {
    pristine.add('supportedEndpointModes')
  }
  return pristine
}

function authorizedAccountBasicDetail(
  account: AccountListItem,
  advanced: AccountAdvancedDetail
): AccountEditBasicDetail {
  // 授权实例不复制来源账户支持项：只在基础编辑读面按检查模型 + 映射目标派生
  // 展示集合；映射目标可能来自 prefix 支持项（名字带末尾星号），按文本推导
  // 模式，不把通配名误装成 exact。
  // 协议字段来自列表行：接收方视图行即来源账户启用连接并集，测试协议/协议面
  // 为实例自身值（advanced 详情不下发协议，缺省会回落表单默认值）。
  const supportedModels = normalizeSupportedModelInputs([
    ...(account.healthCheckModel.trim()
      ? [{ model: account.healthCheckModel.trim(), matchMode: 'exact' as const }]
      : []),
    ...advanced.modelMappings
      .map((mapping) => supportModelInputFromText(mapping.targetSupportedModel))
      .filter((item): item is AccountSupportedModelInput => Boolean(item))
  ])
  return {
    id: account.id,
    configRevision: advanced.configRevision,
    systemAccountId: account.systemAccountId,
    ownerSystemAccountId: account.ownerSystemAccountId ?? account.systemAccountId ?? '',
    driverCode: account.driverCode,
    providerProtocolProfileId: account.providerProtocolProfileId ?? '',
    protocolCode: account.protocolCode ?? '',
    protocolVersion: account.protocolVersion ?? '',
    protocolFamily: account.protocolFamily,
    protocolFace: account.protocolFace,
    protocols: account.protocols,
    testProtocol: account.testProtocol,
    name: account.name,
    notes: account.notes,
    credentials: {},
    status: account.status,
    concurrencyLimit: account.concurrencyLimit,
    rpmLimit: account.rpmLimit,
    priority: account.priority,
    superPriorityEnabled: account.superPriorityEnabled,
    fallbackEnabled: account.fallbackEnabled,
    clientCompatibility: account.clientCompatibility,
    supportedModels,
    tags: [...(account.tags ?? [])],
    healthCheckModel: account.healthCheckModel,
    healthCheckEndpointMode: account.healthCheckEndpointMode,
    boundGroupId: account.boundGroupId,
    boundGroupName: account.boundGroupName
  }
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, ms))
}
type AccountDetailLevel = 'edit-basic' | 'advanced'
