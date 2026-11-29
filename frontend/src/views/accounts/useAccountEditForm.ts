import { message } from '@/lib/antd'
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch, type ComputedRef } from 'vue'

import { api, type AccountDraftTestAccountPayload } from '@/api/client'
import { useProviderModelSelectOptions } from '@/composables/useProviderModelSelectOptions'
import { getCachedUserReferenceData } from '@/composables/useUserReferenceData'
import { rememberGroupLabel, type GroupSelection } from '@/shared/groupLabelCache'
import type { PrincipalSelection } from '@/shared/principalLabelCache'
import type {
  AccountApiKeyRuntimeDetail,
  AccountApiKeyRuntimeResponse,
  AccountAdvancedDetail,
  AccountEditBasicDetail,
  AccountListItem,
  AccountMutationResult,
  AccountSupportedModelInput,
  AccountSummary,
  AccountType,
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
  accountEditAccountTypeTitle,
  accountEditModalTitle,
  accountEditProviderName,
  accountTypeChoiceValue,
  accountTypeChoicesForProvider
} from './accountEditFormDisplay'
import { defaultAccountForm } from './accountFormDefaults'
import { isAuthorizationInstanceAccount, isAuthorizedAccount } from './accountFormatters'
import type { AccountFormModel } from './accountFormTypes'
import {
  exactSupportedModelNames,
  normalizeSupportedModelInputs,
  supportModelInputFromText
} from './accountSupportedModels'
import { accountProviderProtocolKind, canCreateOAuthAccount, supportsOAuthAccountType } from './accountProviderCapabilities'
import { rememberAccountProxyLabel } from './accountProxyDisplay'
import { authUrl } from './accountOAuthPayload'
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
import { useConnectorCredentialFields } from './useConnectorCredentialFields'
import { providerModelsForProtocolProfile } from './accountEditFormPayload'
import { DOMAIN_MODEL_MODES, capabilityDomainIsMedia, defaultHealthCheckEndpointModeForCapabilityDomain, mediaDomainModelProtocolTokens, preferredMediaDomainProviderCode, type AccountCapabilityDomain } from './accountCapabilityDomains'
import { cachedMediaDomainModelAvailability } from './mediaDomainModelAvailability'
import { useAccountEditTagOptions } from './useAccountEditTagOptions'
import { useAccountEditSaveFlow } from './useAccountEditSaveFlow'
import type { AccountGroupOptionsLoadOptions, AccountGroupOptionsScope } from './useAccountGroupOptions'

type ReadonlyValue<T> = {
  readonly value: T
}

export interface UseAccountEditFormOptions {
  accountScopeParams: ComputedRef<{ systemAccountId: string } | undefined>
  accounts: ReadonlyValue<AccountListItem[]>
  /** 当前路由能力域（v8-D 媒体域新建默认供应商收敛依据；四域路由共用本组合式）。 */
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

  // google_oauth 凭据字段形状投影（connector-options）：必填/条件必填/枚举只读
  // registry。表单渲染与保存门共用同一状态——投影加载中/失败/未命中时既无法
  // 确定必填规则（如 Code Assist 的 project_id、AI Studio 的 client 对），
  // 保存会用错误规则落库，因此必须阻止提交（T258）。
  const {
    fields: connectorCredentialFields,
    loaded: connectorCredentialFieldsLoaded,
    loading: connectorCredentialFieldsLoading,
    error: connectorCredentialFieldsError,
    retry: retryConnectorCredentialFields
  } = useConnectorCredentialFields({
    domain: () => form.capabilityDomain,
    enabled: () => form.type === 'google_oauth',
    identityKey: () => [
      form.providerCode,
      form.type,
      form.oauthType,
      form.connectionPresetCode
    ].join('\n'),
    identity: () => ({
      vendorCode: form.providerCode,
      accountType: form.type,
      oauthType: form.oauthType,
      preset: form.connectionPresetCode
    })
  })
  const googleOAuthCredentialProjectionBlocked = computed(() => (
    form.type === 'google_oauth'
    && (
      connectorCredentialFieldsLoading.value
      || !connectorCredentialFieldsLoaded.value
    )
  ))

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
    currentProviderCode: () => form.providerCode,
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
    ? selectedProvider.value.protocolProfiles.find((profile) => profile.id === form.providerProtocolProfileId)
      ?? selectedProvider.value.protocolProfiles.find((profile) => profile.id === selectedProvider.value?.defaultProtocolProfileId)
      ?? selectedProvider.value.protocolProfiles[0]
    : undefined)
  // v8-C：目录 mode 服务端已按账户能力域过滤。对话域再叠协议层过滤
  // （providerModelsForProtocolProfile，gpt images 分支已随对话域纯粹化删除）；
  // 媒体域旁路聊天档案协议过滤——媒体行的协议 token（video/audio_speech/images）
  // 与对话档案 endpointFamilies 不相交，经其过滤会把域内模型清空，媒体域的协议
  // 正确性由统一向导的域 token 过滤承担。
  const providerModelOptions = computed(() => {
    if (!capabilityDomainIsMedia(form.capabilityDomain)) {
      return providerModelsForProtocolProfile(
        loadedProviderModelOptions.value,
        selectedProtocolProfile.value,
        form.type,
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
  const accountTypeChoices = computed(() => accountTypeChoicesForProvider(selectedProvider.value, availableProviders.value))
  const selectedAccountTypeChoice = computed(() => accountTypeChoices.value.find((choice) => choice.type === form.type && choice.providerProtocolProfileId === form.providerProtocolProfileId))
  const hasAccountType = computed(() => Boolean(form.providerCode && form.providerProtocolProfileId && form.type))
  const isApiKeyForm = computed(() => hasAccountType.value && form.type === 'api_key')
  const isOAuthForm = computed(() => hasAccountType.value && form.type === 'oauth')
  const isTokenCredentialForm = computed(() => hasAccountType.value && ['oauth', 'google_oauth'].includes(form.type))
  const isSupportedOAuthForm = computed(() => form.type === 'oauth' && supportsOAuthAccountType({
    provider: selectedProvider.value,
    profile: selectedProtocolProfile.value
  }))
  const isOpenAIOAuthForm = computed(() => form.type === 'oauth' && canCreateOAuthAccount({
    provider: selectedProvider.value,
    profile: selectedProtocolProfile.value
  }))
  const isAnthropicOAuthForm = computed(() => isSupportedOAuthForm.value
    && !isOpenAIOAuthForm.value
    && accountProviderProtocolKind(selectedProtocolProfile.value) === 'anthropic_v1')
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
    authLoading,
    authResult,
    generateOAuthUrl,
    lastValidationFailure,
    saveAccount,
    saving
  } = useAccountEditSaveFlow({
    accountAdvancedDetailLoaded,
    accountErrorPolicyRules,
    accountResponseInspectionRules,
    accounts: options.accounts,
    connectorCredentialFieldsError,
    connectorCredentialFieldsLoaded,
    connectorCredentialFieldsLoading,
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
    providers: availableProviders,
    reopenCreatedAccountForEdit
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
    editingAuthorizedAccount: editingAuthorizedAccount.value,
    editingId: editingId.value,
    editingSystemAccountLabel: editingSystemAccountLabel.value,
    providerCode: form.providerCode,
    providerProtocolProfileId: form.providerProtocolProfileId,
    providers: availableProviders.value,
    targetSystemAccountLabel: targetSystemAccountLabel.value,
    type: form.type,
    typeTitle: selectedAccountTypeChoice.value?.label
  }))
  const modalConfirmLoading = computed(() => saving.value)
  const modalOkButtonProps = computed(() => ({
    type: 'primary' as const,
    // google_oauth 的凭据必填规则只来自 connector-options 投影：投影加载中/失败/
    // 未命中时按钮禁用，保存链再做一次同样判定（按钮禁用不能覆盖键盘提交）。
    disabled: accountEditDetailLoading.value
      || accountAdvancedDetailLoading.value
      || saving.value
      || !hasAccountType.value
      || (!editingId.value && isOAuthForm.value && !isSupportedOAuthForm.value)
      || googleOAuthCredentialProjectionBlocked.value
  }))
  const selectedAccountTypeTitle = computed(() => hasAccountType.value ? selectedAccountTypeChoice.value?.label ?? accountTypeTitle(form.providerCode, form.type) : '')
  const apiKeyTestDetails = computed<AccountApiKeyRuntimeDetail[] | undefined>(() => {
    if (!modalOpen.value || accountEditDetailLoading.value || !isApiKeyForm.value || editingAuthorizedAccount.value) return undefined
    return draftApiKeyTestRuntimeDetailsForPayload(options.draftApiKeyTestSnapshot?.value, currentDraftTestPayload())
  })
  const accountApiKeyRuntimeDetails = computed<AccountApiKeyRuntimeDetail[] | undefined>(() => (
    visibleSavedAccountApiKeyRuntimeDetails(savedApiKeyRuntimeSnapshot.value, form.apiKeys)
  ))

  function defaultForm(providerCode = '', type: AccountType = '', providerProtocolProfileId = ''): AccountFormModel {
    return defaultAccountForm(providerCode, type, mergedProviderDefinitions(), providerProtocolProfileId)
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

  function resetForm(providerCode = '', type: AccountType = '') {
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
    clearDraftApiKeyTestSnapshot()
    Object.assign(form, defaultForm(providerCode, type))
    resetDeferredAccountOptionState()
    ensureDefaultGroupSelected(form.providerCode)
    accountErrorPolicyRules.value = loadAccountErrorPolicyRules()
    inheritedErrorPolicyRules.value = systemInheritedErrorPolicyRulesPreview()
    accountResponseInspectionRules.value = loadAccountResponseInspectionRules()
    form.quotaRecoveryPolicy = loadAccountQuotaRecoveryPolicy(undefined)
    authResult.value = undefined
  }

  function accountTypeTitle(providerCode: string, type: AccountType) {
    return accountEditAccountTypeTitle(providerCode, type, availableProviders.value)
  }

  function providerName(providerCode?: string) {
    const listName = options.accounts.value.find((account) => account.providerCode === providerCode)?.providerName
    if (listName) return listName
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
    resetForm(mediaDomainDefaultProviderCode(), '')
    applyCachedDefaultGroup()
    accountAdvancedDetailLoaded.value = true
    accountAdvancedDetailLoading.value = false
    modalOpen.value = true
  }

  // v8-D 媒体域新建默认供应商收敛：预取就绪且既有默认供应商在当前域无在售
  // 目录模型时，返回域内首个「启用且有货」供应商（候选序同列表页供应商清单），
  // 由 resetForm 一次性落值。预取未就绪或交集为空时返回空串——表单回退既有
  // 全局默认（GPT 优先），不做打开后异步改选，避免默认值跳变与用户已输入被
  // 重置；对话域行为零变化。
  function mediaDomainDefaultProviderCode(): string {
    const capabilityDomain = options.capabilityDomain.value
    if (!capabilityDomainIsMedia(capabilityDomain)) return ''
    const availability = cachedMediaDomainModelAvailability({
      capabilityDomain,
      isManagementView: options.isManagementView.value,
      systemAccountId: createScopeParams.value?.systemAccountId
    })
    if (!availability) return ''
    return preferredMediaDomainProviderCode({
      capabilityDomain,
      providers: mergedProviderDefinitions(),
      providerCodesWithDomainModels: availability
    }) ?? ''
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
      () => form.providerProtocolProfileId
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
    authResult.value = undefined
    clearDraftApiKeyTestSnapshot()
    savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = false
    editingBasicBaseline.value = undefined
    editingAdvancedBaseline.value = undefined
    editingAccountAdvancedDetail.value = undefined
    resetDeferredAccountOptionState()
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
        resolvedDefaults: () => defaultForm(providerCode, '')
      })
    }).catch((error) => {
      if (!isCurrentFormOpenRequest(requestToken) || !modalOpen.value || form.providerCode !== providerCode) return
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '加载供应商账户类型失败'))
    })
  }

  function selectAccountType(type: AccountType) {
    const choice = accountTypeChoices.value.find((item) => item.value === accountTypeChoiceValue(form.providerProtocolProfileId, type))
      ?? accountTypeChoices.value.find((item) => item.type === type)
    if (!choice) return
    selectAccountTypeChoice(choice.value)
  }

  function selectAccountTypeChoice(choiceValue: string) {
    if (editingId.value) return
    const choice = accountTypeChoices.value.find((item) => item.value === choiceValue)
    if (!choice) return
    if (form.type === choice.type && form.providerProtocolProfileId === choice.providerProtocolProfileId) return
    cloningSourceId.value = undefined
    const providerCode = choice.providerCode || form.providerCode
    const providerProtocolProfileId = choice.providerProtocolProfileId
    const keepCurrentGroup = form.providerCode === providerCode
    const defaults = defaultForm(providerCode, choice.type, providerProtocolProfileId)
    Object.assign(form, {
      ...defaults,
      groupId: keepCurrentGroup ? form.groupId : undefined,
      group: keepCurrentGroup ? form.group : undefined,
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
      accountExpiresAt: form.accountExpiresAt,
      availabilitySchedule: form.availabilitySchedule
    })
    applyCachedDefaultGroup(providerCode)
    authResult.value = undefined
  }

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
    authResult.value = undefined
    clearDraftApiKeyTestSnapshot()
    savedApiKeyRuntimeSnapshot.value = undefined
    accountApiKeyRuntimeLoading.value = false
    editingBasicBaseline.value = undefined
    editingAdvancedBaseline.value = undefined
    resetDeferredAccountOptionState()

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

  // 方案 B（创建成功转编辑）：托管 OAuth 单账户创建成功后弹窗不关，直接转入该账户
  // 编辑态（后端 CreateOAuthAccount 已派生支持模型、检查模型与连接）。创建场景没有
  // 列表行，编辑 scope 用创建时的 createScopeParams 桥接——新账户就建在该
  // systemAccount 下；openEditAtPath 会清掉 creatingAccountScopeParams，必须先取快照。
  async function reopenCreatedAccountForEdit(accountId: string): Promise<void> {
    await openEditAtPath(accountId, createScopeParams.value, undefined)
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

  async function loadCurrentProviderModelOptions(keyword = ''): Promise<void> {
    await loadProviderModelOptions(form.providerCode, {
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
      () => editingAccountDetail.value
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
    const preserveTypedApiKeys = form.type === 'api_key' && normalizedAccountApiKeys(form).length > 0
    const preserveTypedOAuthTokens = (form.type === 'oauth' || form.type === 'google_oauth')
      && Boolean(form.accessToken.trim() || form.refreshToken.trim() || form.ssoTokens.trim())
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
            : {}),
          ...(preserveTypedOAuthTokens
            ? {
                accessToken: form.accessToken,
                refreshToken: form.refreshToken,
                ssoTokens: form.ssoTokens,
                googleClientId: form.googleClientId,
                googleClientSecret: form.googleClientSecret,
                googleQuotaProjectId: form.googleQuotaProjectId,
                oauthType: form.oauthType,
                tierId: form.tierId,
                projectId: form.projectId
              }
            : {})
        }
      : undefined
    const defaults = defaultForm(sourceAccount.providerCode, sourceAccount.type, sourceAccount.providerProtocolProfileId)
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
          responseInspectionRules: advancedLoad.responseInspectionRules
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
    authResult.value = undefined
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
    accountEditDetailLoading.value = false
    editingId.value = undefined
    editingAccountDetail.value = undefined
    editingAccountAdvancedDetail.value = undefined
    editingScheduleFingerprint.value = undefined
    cloningSourceId.value = sourceAccount.id
    creatingAccountScopeParams.value = cloneScopeParams
    const defaults = defaultForm(sourceAccount.providerCode, sourceAccount.type, sourceAccount.providerProtocolProfileId)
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
        capabilityDomain: options.capabilityDomain.value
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
    authResult.value = undefined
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
    if (!account || form.type !== 'api_key' || apiKeys.length < 2 || accountApiKeyRuntimeLoading.value) return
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

  function openAuthUrl() {
    const url = authUrl(authResult.value?.authUrl)
    if (!url) return
    window.open(url, '_blank', 'noopener,noreferrer')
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
    accountTagOptions,
    accountTagOptionsLoading,
    accountTypeChoices,
    authLoading,
    authResult,
    availableProviders,
    cloningSourceId,
    connectorCredentialFields,
    connectorCredentialFieldsError,
    connectorCredentialFieldsLoaded,
    connectorCredentialFieldsLoading,
    createScopeParams,
    allProviderModelScopeParams,
    lastValidationFailure,
    editingId,
    editingAccountDetail,
    editingAccountAdvancedDetail,
    editingAuthorizedAccount,
    ensureDefaultGroupSelected,
    form,
    generateOAuthUrl,
    deleteAccountTag,
    deletingAccountTagId,
    groupOptions,
    handleModalCancel,
    hasAccountType,
    isApiKeyForm,
    isAnthropicOAuthForm,
    isOAuthForm,
    isOpenAIOAuthForm,
    isSupportedOAuthForm,
    isTokenCredentialForm,
    mappingSourceModelOptions,
    modalConfirmLoading,
    modalOkButtonProps,
    modalOpen,
    modalTitle,
    openAuthUrl,
    openClone,
    openCreate,
    openEdit,
    reopenCreatedAccountForEdit,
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
    retryConnectorCredentialFields,
    currentDraftTestPayload,
    saveAccount,
    selectAccountType,
    selectAccountTypeChoice,
    selectedAccountTypeTitle,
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
 * - `protocolProfiles` / `defaultProtocolProfileId` / `accountTypes` /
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
    accountTypes: fallback.accountTypes,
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
  | 'providerProtocolProfileId'
  | 'connectionPresetCode'
  | 'type'
  | 'baseUrl'
  | 'clientCompatibility'
  | 'supportedEndpointModes'
  | 'healthCheckEndpointMode'
  | 'oauthMode'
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
  if (input.form.type === '' || pristine.has('type')) {
    // type==='' 是重置占位而非用户选择，恒可回填。
    input.form.type = resolved.type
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
  if (pristine.has('oauthMode')) input.form.oauthMode = resolved.oauthMode
  // 媒体供应商的协议档案默认集为空（媒体 modes 全部 opt-in，由域默认 watch
  // 按账户能力域落位）；此时空数组不是权威默认值，回填会清掉 watch 已选的
  // 视频/音频组。仅在解析出非空默认集时覆盖。
  if (pristine.has('supportedEndpointModes') && resolved.supportedEndpointModes.length > 0) {
    input.form.supportedEndpointModes = [...resolved.supportedEndpointModes]
  }
}

function providerDefaultState(form: ProviderDefaultState): ProviderDefaultState {
  return {
    providerProtocolProfileId: form.providerProtocolProfileId,
    connectionPresetCode: form.connectionPresetCode,
    type: form.type,
    baseUrl: form.baseUrl,
    clientCompatibility: form.clientCompatibility,
    supportedEndpointModes: [...form.supportedEndpointModes],
    healthCheckEndpointMode: form.healthCheckEndpointMode,
    oauthMode: form.oauthMode
  }
}

function providerPristineFields(
  form: ProviderDefaultState,
  initialDefaults: ProviderDefaultState
): Set<keyof ProviderDefaultState> {
  const pristine = new Set<keyof ProviderDefaultState>()
  if (form.providerProtocolProfileId === initialDefaults.providerProtocolProfileId) pristine.add('providerProtocolProfileId')
  if (form.connectionPresetCode === initialDefaults.connectionPresetCode) pristine.add('connectionPresetCode')
  if (form.type === initialDefaults.type) pristine.add('type')
  if (form.baseUrl === initialDefaults.baseUrl) pristine.add('baseUrl')
  if (form.clientCompatibility === initialDefaults.clientCompatibility) pristine.add('clientCompatibility')
  if (form.healthCheckEndpointMode === initialDefaults.healthCheckEndpointMode) pristine.add('healthCheckEndpointMode')
  if (form.oauthMode === initialDefaults.oauthMode) pristine.add('oauthMode')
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
    providerCode: account.providerCode,
    providerProtocolProfileId: account.providerProtocolProfileId ?? '',
    protocolCode: account.protocolCode ?? '',
    protocolVersion: account.protocolVersion ?? '',
    name: account.name,
    notes: account.notes,
    type: account.type,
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
