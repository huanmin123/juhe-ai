import { computed, reactive, ref, watch, type ComputedRef } from 'vue'

import { useProviderModelSelectOptions } from '@/composables/useProviderModelSelectOptions'
import { message } from '@/lib/antd'
import type { AccountFamilyDetail, ProviderDefinition } from '@/types/domain'
import { extractApiErrorMessage } from '@/shared/apiError'
import { DOMAIN_MODEL_MODES, type AccountCapabilityDomain } from './accountCapabilityDomains'
import type { AccountFormModel } from './accountFormTypes'
import { defaultAccountForm } from './accountFormDefaults'
import {
  providerModelsForProtocolProfile,
  type AccountModelSelectOption
} from './accountEditFormPayload'
import { applyAccountFamilySharedConfig } from './accountFamilySharedConfig'
import type { AccountScopeParams } from './accountOperationScope'
import {
  accountChatProtocolFaceOptions,
  accountProtocolSelectionModes,
  normalizeAccountProtocolFaces
} from './accountProtocolFaces'
import {
  systemInheritedErrorPolicyRulesPreview,
  type AccountErrorPolicyInheritedRule,
  type AccountErrorPolicyRuleForm
} from './accountErrorPolicyTypes'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import { buildProxyOptions } from './accountDerivedState'
import { exactSupportedModelNames } from './accountSupportedModels'
import { useAccountEditTagOptions } from './useAccountEditTagOptions'
import { useAccountProviderModelOptions } from './useAccountProviderModelOptions'
import { useAccountProxyOptions } from './useAccountProxyOptions'

interface UseAccountFamilyEditOptions {
  open: ComputedRef<boolean>
  family: ComputedRef<AccountFamilyDetail | undefined>
  /** connector-options 投影装配后的供应商清单（与账户编辑同一来源）。 */
  providers: ComputedRef<ProviderDefinition[]>
  isManagementView: ComputedRef<boolean>
  scopeParams: ComputedRef<AccountScopeParams>
}

/**
 * 父编辑的共享配置表单状态（设计 §13.4）。共享字段组件都绑定 `AccountFormModel`，
 * 这里用一份默认账户表单只承载父层共享字段，并按父层连接身份解析协议
 * 候选与模型目录；选项加载器各起一个实例，不与普通账户表单的选择互相回填。
 */
export function useAccountFamilyEdit(options: UseAccountFamilyEditOptions) {
  const sharedForm = reactive<AccountFormModel>(defaultAccountForm('', '', [], '', 'chat'))
  const errorPolicyRules = ref<AccountErrorPolicyRuleForm[]>([])
  const responseInspectionRules = ref<AccountResponseInspectionRuleForm[]>([])
  const inheritedErrorPolicyRules = ref<AccountErrorPolicyInheritedRule[]>(
    systemInheritedErrorPolicyRulesPreview()
  )

  const identity = computed(() => options.family.value?.shared)
  // 父层能力域（设计 §7.1）：canonical shared 的只读身份字段；undefined 按 chat
  // 理解（与列表读通道口径一致）。五域父编辑不渲染/不提交协议字段，模型目录按
  // 域过滤。
  const capabilityDomain = computed<AccountCapabilityDomain>(() => identity.value?.capabilityDomain ?? 'chat')
  const familyProvider = computed(() => options.providers.value.find(
    (provider) => provider.code === identity.value?.providerCode
  ))
  const selectedProtocolProfile = computed(() => {
    const provider = familyProvider.value
    if (!provider) return undefined
    return provider.protocolProfiles.find((profile) => profile.presetCode === identity.value?.connectionPresetCode)
      ?? provider.protocolProfiles.find((profile) => profile.protocolFamily === identity.value?.protocolFamily)
      ?? provider.protocolProfiles.find((profile) => profile.enabled)
      ?? provider.protocolProfiles[0]
  })
  const faceOptions = computed(() => accountChatProtocolFaceOptions({
    profiles: familyProvider.value?.protocolProfiles ?? [],
    // 通用中转取全部启用档案并集；厂商账户限父层连接档案的声明面。
    currentProfileId: identity.value?.providerCode === 'generic'
      ? undefined
      : selectedProtocolProfile.value?.id
  }))

  const {
    loadProviderModelOptions,
    providerModelOptions: loadedModelOptions,
    providerModelsLoading,
    providerModelOptionsSettled,
    providerModelOptionsTruncated
  } = useAccountProviderModelOptions({
    currentProviderCode: () => identity.value?.providerCode ?? '',
    extractApiErrorMessage,
    isManagementView: options.isManagementView,
    modelScopeParams: options.scopeParams
  })
  const modelOptions = computed<AccountModelSelectOption[]>(() => (
    identity.value?.providerCode === 'generic'
      ? loadedModelOptions.value
      : providerModelsForProtocolProfile(loadedModelOptions.value, selectedProtocolProfile.value, capabilityDomain.value)
  ))

  async function loadModels(keyword = ''): Promise<void> {
    const providerCode = identity.value?.providerCode
    if (!providerCode) return
    await loadProviderModelOptions(providerCode === 'generic' ? '' : providerCode, {
      keyword,
      modes: [...DOMAIN_MODEL_MODES[capabilityDomain.value]],
      selectedIds: exactSupportedModelNames(sharedForm.supportedModels)
    })
  }

  let modelSearchTimer: ReturnType<typeof setTimeout> | undefined

  function handleModelsOpen(open: boolean): void {
    if (!open) {
      clearTimeout(modelSearchTimer)
      return
    }
    if (!providerModelOptionsSettled.value) void loadModels()
  }

  function handleModelsSearch(value: string): void {
    clearTimeout(modelSearchTimer)
    modelSearchTimer = setTimeout(() => { void loadModels(value) }, 200)
  }

  // 账号模型别名的客户端模型候选：与普通账户编辑同一跨供应商目录，只作输入建议，
  // 目录缺失或加载失败不阻止保存。
  const {
    selectOptions: mappingSourceModelOptions,
    loadModelOptions: loadMappingSourceModelOptions
  } = useProviderModelSelectOptions({
    scopeParams: options.scopeParams,
    onLoadError: (error) => {
      message.error(extractApiErrorMessage(error, '加载客户端模型目录失败'))
    }
  })

  let mappingSourceSearchTimer: ReturnType<typeof setTimeout> | undefined

  function handleMappingSourceModelOptionsOpen(open: boolean): void {
    if (!open) return
    void loadMappingSourceModelOptions({
      selectedIds: sharedForm.modelMappings.map((item) => item.sourceModel)
    })
  }

  function handleMappingSourceModelOptionsSearch(value: string): void {
    clearTimeout(mappingSourceSearchTimer)
    mappingSourceSearchTimer = setTimeout(() => {
      void loadMappingSourceModelOptions({ keyword: value })
    }, 200)
  }

  const {
    proxies,
    pools: proxyPools,
    loading: proxyOptionsLoading,
    handleDropdown: handleProxyOptionsDropdown,
    handleSearch: handleProxyOptionsSearch
  } = useAccountProxyOptions({
    errorMessage: '加载代理选项失败',
    kinds: ['profile', 'pool'],
    scope: () => ({
      selectedIds: [sharedForm.proxyProfileId],
      selectedPoolIds: [sharedForm.proxyPoolId]
    })
  })
  const proxyOptions = computed(() => buildProxyOptions(proxies.value))

  const {
    accountTagOptions: tagOptions,
    accountTagOptionsLoading: tagOptionsLoading,
    deleteAccountTag,
    deletingAccountTagId: deletingTagId,
    loadAccountTagOptions
  } = useAccountEditTagOptions({
    accountTagOperationScopeParams: () => options.scopeParams.value,
    extractApiErrorMessage,
    form: sharedForm,
    isManagementView: options.isManagementView
  })

  function handleTagOptionsDropdown(open: boolean): void {
    if (open) void loadAccountTagOptions(options.scopeParams.value)
  }

  // 支持协议归一后至少保留一项；检查协议不在集合内时归位首项（与账户表单同规则）。
  function updateProtocols(next: string[]): void {
    const normalized = normalizeAccountProtocolFaces(next)
    if (!normalized.length) return
    sharedForm.protocols = normalized
    sharedForm.supportedEndpointModes = accountProtocolSelectionModes(normalized)
    if (!normalized.includes(sharedForm.testProtocol)) {
      sharedForm.testProtocol = normalized[0]
      sharedForm.protocolFace = normalized[0]
    }
  }

  function updateTestProtocol(face: string): void {
    const normalized = face.trim().toLowerCase()
    if (!normalized || !normalizeAccountProtocolFaces(sharedForm.protocols).includes(normalized)) return
    sharedForm.testProtocol = normalized
    sharedForm.protocolFace = normalized
  }

  // 只在打开、换到另一个族、连接身份或能力域变化时重建表单：编辑期间详情对象
  // 被同值重建（如列表刷新换了一个对象）不得清掉用户已填内容。能力域入依赖是
  // 为了防止打开新族时沿用上一个族的域默认值（同一族域不会变）。
  watch(
    [options.open, () => options.family.value?.id, () => identity.value?.providerCode, capabilityDomain],
    ([open]) => {
      const family = options.family.value
      if (!open || !family) return
      // 每次打开都从默认表单重建：非共享字段绝不残留上一个族的值，也不进 PATCH。
      // defaultAccountForm 返回值里 capabilityDomain 硬编码 'chat'（只影响 baseUrl
      // 预填），这里按父层能力域显式覆盖。
      Object.assign(sharedForm, defaultAccountForm('', '', [], '', capabilityDomain.value), {
        providerCode: family.shared.providerCode,
        protocolFamily: family.shared.protocolFamily,
        connectionPresetCode: family.shared.connectionPresetCode,
        capabilityDomain: capabilityDomain.value
      })
      const rules = applyAccountFamilySharedConfig(sharedForm, family.shared)
      errorPolicyRules.value = rules.errorPolicyRules
      responseInspectionRules.value = rules.responseInspectionRules
      void loadModels()
    },
    { immediate: true }
  )

  return {
    capabilityDomain,
    errorPolicyRules,
    faceOptions,
    inheritedErrorPolicyRules,
    mappingSourceModelOptions,
    modelOptions,
    modelsLoading: providerModelsLoading,
    modelsSettled: providerModelOptionsSettled,
    modelsTruncated: providerModelOptionsTruncated,
    proxyOptions,
    proxyOptionsLoading,
    proxyPools,
    responseInspectionRules,
    selectedProtocolProfile,
    sharedForm,
    tagOptions,
    tagOptionsLoading,
    deletingTagId,
    deleteAccountTag,
    handleMappingSourceModelOptionsOpen,
    handleMappingSourceModelOptionsSearch,
    handleModelsOpen,
    handleModelsSearch,
    handleProxyOptionsDropdown,
    handleProxyOptionsSearch,
    handleTagOptionsDropdown,
    updateProtocols,
    updateTestProtocol
  }
}
