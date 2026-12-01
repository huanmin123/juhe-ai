import { api } from '@/api/client'
import { useSubmitAction } from '@/composables/useSubmitAction'
import { message } from '@/lib/antd'
import type {
  AccountAdvancedDetail,
  AccountCreateResult,
  AccountEditBasicDetail,
  AccountListItem,
  AccountMutationResult,
  ProviderDefinition
} from '@/types/domain'
import { ref, watch, type ComputedRef, type Ref } from 'vue'

import type { AccountErrorPolicyRuleForm } from './accountErrorPolicyTypes'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import type { AccountScopeParams } from './accountOperationScope'
import { exactSupportedModelNames, normalizeSupportedModelInputs, validateSupportedModelInputs } from './accountSupportedModels'
import {
  ACCOUNT_API_KEY_BATCH_CREATE_LIMIT,
  buildAccountSavePayload,
  validateAccountLockConfigForm,
  validateAccountSaveForm,
  type AccountSavePayload
} from './accountSavePayload'
import { validateOpenAICompatibleBaseUrl } from './accountBaseUrlValidation'
import { capabilityDomainIsMedia } from './accountCapabilityDomains'
import { normalizedAccountApiKeys } from './accountCredentials'
import {
  normalizeFormTagNames,
  type AccountModelSelectOption
} from './accountEditFormPayload'
import {
  buildAccountAdvancedUpdatePatch,
  buildAccountBasicEditSnapshot,
  buildAccountBasicUpdatePatch,
  type AccountBasicEditSnapshot
} from './accountEditPatch'

type ReadonlyValue<T> = {
  readonly value: T
}

interface UseAccountEditSaveFlowOptions {
  accountAdvancedDetailLoaded: ReadonlyValue<boolean>
  accountErrorPolicyRules: Ref<AccountErrorPolicyRuleForm[]>
  accountResponseInspectionRules: Ref<AccountResponseInspectionRuleForm[]>
  accounts: ReadonlyValue<AccountListItem[]>
  createScopeParams: ComputedRef<AccountScopeParams>
  cloningSourceId?: ReadonlyValue<string | undefined>
  editingAccountDetail: Ref<AccountEditBasicDetail | undefined>
  editingAccountAdvancedDetail: Ref<AccountAdvancedDetail | undefined>
  editingAdvancedBaseline: Ref<AccountSavePayload | undefined>
  editingBasicBaseline: ReadonlyValue<AccountBasicEditSnapshot | undefined>
  editingAccountScopeParams: () => AccountScopeParams
  editingId: Ref<string | undefined>
  extractApiErrorMessage: (error: unknown, fallback: string) => string
  form: AccountFormModel
  isManagementView: ComputedRef<boolean>
  loadData: () => Promise<void>
  refreshAccountMutationRows: (mutation: AccountMutationResult) => Promise<void>
  providerModelOptions: ReadonlyValue<AccountModelSelectOption[]>
  modalOpen: Ref<boolean>
  providers: ReadonlyValue<ProviderDefinition[]>
}

export function useAccountEditSaveFlow(options: UseAccountEditSaveFlowOptions) {
  const { submitAction, submittingRef } = useSubmitAction('accounts')
  const saving = submittingRef('accounts.save')
  const pendingCreatedLock = ref<{ accountIds: string[] }>()
  // 表单校验失败信号（at 为单调递增序号）：向导形态据此把用户带回出错步骤。
  const lastValidationFailure = ref<{ message: string; seq: number }>()
  let validationFailureSeq = 0

  function reportValidationFailure(validationMessage: string) {
    message.warning(validationMessage)
    validationFailureSeq += 1
    lastValidationFailure.value = { message: validationMessage, seq: validationFailureSeq }
  }

  watch(options.modalOpen, (open) => {
    if (!open) pendingCreatedLock.value = undefined
  })

  const saveAccount = submitAction('accounts.save', async () => {
    if (pendingCreatedLock.value) {
      await retryPendingCreatedLock()
      return
    }

    if (options.editingId.value && !options.accountAdvancedDetailLoaded.value) {
      // T97：媒体账户的代理 / 混合域映射 / 火山语音双值在高级折叠卡外仍可编
      // 辑，但基础保存快照不含这些键——降级保存会静默丢弃改动。拦死降级态
      // 强制重试高级加载，不留「提示已更新、实际未生效」的静默分叉。
      if (capabilityDomainIsMedia(options.form.capabilityDomain)) {
        message.error('媒体账户高级配置未加载完成，无法安全保存（代理 / 映射 / 语音凭据修改会丢失）；请关闭弹窗稍后重试')
        return
      }
      await saveBasicAccountEdit()
      return
    }

    // 目录只提供映射左侧建议，不参与保存门禁：候选未加载不阻断提交。
    const validationMessage = validateAccountSaveForm({
      editingId: options.editingId.value,
      form: options.form,
      hasAuthSession: false,
      errorPolicyRules: options.accountErrorPolicyRules.value,
      responseInspectionRules: options.accountResponseInspectionRules.value,
      providers: options.providers.value
    })
    if (validationMessage) {
      reportValidationFailure(validationMessage)
      return
    }
    const lockConfigValidationMessage = validateAccountLockConfigForm(options.form)
    if (lockConfigValidationMessage) {
      reportValidationFailure(lockConfigValidationMessage)
      return
    }

    const advancedDetail = options.editingId.value
      ? options.editingAccountAdvancedDetail.value
      : undefined
    if (options.editingId.value && !advancedDetail) {
      message.error('账户高级配置详情缺失，请关闭弹窗并刷新列表后重试')
      return
    }
    const configRevision = advancedDetail
      ? requiredAccountConfigRevision(advancedDetail)
      : undefined
    if (advancedDetail && configRevision === undefined) return

    const payload = buildAccountSavePayload({
      accounts: options.accounts.value,
      accountDetail: options.editingAccountDetail.value,
      editingId: options.editingId.value,
      form: options.form,
      errorPolicyRules: options.accountErrorPolicyRules.value,
      responseInspectionRules: options.accountResponseInspectionRules.value,
      providers: options.providers.value
    })
    // M2 克隆契约（D6）：克隆流显式携带来源账户 ID——服务端按 clone-context
    // 校验访问范围、归属与「目标域 = 源域」；未携带该字段的请求是普通新建。
    if (options.cloningSourceId?.value && !options.editingId.value) {
      payload.cloneSourceId = options.cloningSourceId.value
    }

    try {
      if (options.editingId.value) {
        if (configRevision === undefined) return
        const baseline = options.editingAdvancedBaseline.value
        if (!baseline) {
          message.error('账户高级配置基线缺失，请关闭弹窗后重试')
          return
        }
        const updatePayload = buildAccountAdvancedUpdatePatch(
          payload,
          baseline,
          configRevision,
          options.form.statusSelectionExplicit
        )
        const lockConfigChanged = accountLockConfigChanged(options.form, advancedDetail)
        if (!updatePayload && !lockConfigChanged) {
          finishUnchangedEdit()
          return
        }
        let lockConfigRevision = configRevision
        if (updatePayload) {
          const updated = options.isManagementView.value
            ? await api.accounts.update(options.editingId.value, updatePayload, options.editingAccountScopeParams())
            : await api.myAccounts.update(options.editingId.value, updatePayload)
          await refreshEditedAccountRows(updated)
          lockConfigRevision = updated.configRevision
          options.editingAdvancedBaseline.value = payload
          options.form.statusSelectionExplicit = false
          syncLoadedAccountRevision(updated.configRevision)
        }
        if (lockConfigChanged) {
          await updateAccountLockConfig(options.editingId.value, lockConfigRevision)
          syncLoadedAccountLockConfig(lockConfigRevision + 1)
        }
        message.success('账户已更新')
        options.modalOpen.value = false
        return
      } else {
        const created = await createApiKeyAccount(payload)
        await saveCreatedAccountLockConfig(created)
        message.success(accountCreatedSuccessText('账户', created?.status === 'active'))
      }
      options.modalOpen.value = false
      await options.loadData()
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '保存账户失败'))
    }
  })

  async function saveBasicAccountEdit(): Promise<void> {
    if (!options.editingId.value) return
    if (!options.form.name.trim()) {
      message.warning('请填写账户名称')
      return
    }
    if (!options.form.groupId) {
      message.warning('请选择加入分组')
      return
    }
    const concurrencyLimit = Number(options.form.concurrencyLimit)
    if (!Number.isFinite(concurrencyLimit) || concurrencyLimit < 1) {
      message.warning('并发上限必须是大于 0 的整数')
      return
    }
    if (concurrencyLimit > 9999) {
      message.warning('并发上限最大为 9999')
      return
    }
    const rpmLimit = Number(options.form.rpmLimit)
    if (!Number.isFinite(rpmLimit) || rpmLimit < 0) {
      message.warning('每分钟请求上限必须是大于等于 0 的整数')
      return
    }
    if (rpmLimit > 9999) {
      message.warning('每分钟请求上限最大为 9999')
      return
    }
    const priority = Number(options.form.priority)
    if (!Number.isFinite(priority) || priority < 0) {
      message.warning('优先级必须是大于等于 0 的整数')
      return
    }
    const credentialValidationMessage = validateBasicEditCredentialFields(options.form)
    if (credentialValidationMessage) {
      message.warning(credentialValidationMessage)
      return
    }
    const tagValidationMessage = validateBasicEditTags(options.form.tags)
    if (tagValidationMessage) {
      message.warning(tagValidationMessage)
      return
    }
    const supportedModels = normalizeSupportedModelInputs(options.form.supportedModels)
    const supportedModelValidation = validateSupportedModelInputs(supportedModels)
    if (supportedModelValidation) {
      message.warning(supportedModelValidation)
      return
    }
    const healthCheckModel = options.form.healthCheckModel.trim()
    if (!healthCheckModel) {
      message.warning('请选择检查模型')
      return
    }
    if (!exactSupportedModelNames(supportedModels).includes(healthCheckModel)) {
      message.warning('检查模型必须从账户精确支持模型中选择')
      return
    }
    const baseline = options.editingBasicBaseline.value
    if (!baseline) {
      message.error('账户基础配置基线缺失，请关闭弹窗后重试')
      return
    }
    const accountDetail = accountBasicDetail(options.editingAccountDetail.value)
    if (!accountDetail) {
      message.error('账户基础配置详情缺失，请关闭弹窗并刷新列表后重试')
      return
    }
    const configRevision = requiredAccountConfigRevision(accountDetail)
    if (configRevision === undefined) return
    const current = buildAccountBasicEditSnapshot(
      options.form,
      accountDetail.credentials
    )
    const payload = buildAccountBasicUpdatePatch(
      current,
      baseline,
      configRevision
    )
    if (!payload) {
      finishUnchangedEdit()
      return
    }
    try {
      const updated = options.isManagementView.value
        ? await api.accounts.update(options.editingId.value, payload, options.editingAccountScopeParams())
        : await api.myAccounts.update(options.editingId.value, payload)
      await refreshEditedAccountRows(updated)
      message.success('账户基础信息已更新')
      options.modalOpen.value = false
    } catch (error) {
      console.error(error)
      message.error(options.extractApiErrorMessage(error, '保存账户失败'))
    }
  }

  function accountLockConfigChanged(form: AccountFormModel, detail?: AccountAdvancedDetail): boolean {
    if (!detail) return false
    return form.lockDeathTimeoutSeconds !== (detail.lockDeathTimeoutSeconds ?? 300)
      || form.lockRetryIntervalSeconds !== (detail.lockRetryIntervalSeconds ?? 5)
  }

  async function updateAccountLockConfig(accountId: string, expectedConfigRevision: number): Promise<void> {
    const lockConfigValidationMessage = validateAccountLockConfigForm(options.form)
    if (lockConfigValidationMessage) throw new Error(lockConfigValidationMessage)
    const timeout = Math.trunc(Number(options.form.lockDeathTimeoutSeconds))
    const interval = Math.trunc(Number(options.form.lockRetryIntervalSeconds))
    if (!Number.isInteger(expectedConfigRevision) || Number(expectedConfigRevision) < 1) {
      throw new Error('账户配置版本缺失，请刷新列表后重试')
    }
    const payload = {
      expectedConfigRevision: Number(expectedConfigRevision),
      lockDeathTimeoutSeconds: timeout,
      lockRetryIntervalSeconds: interval
    }
    if (options.isManagementView.value) {
      await api.accounts.updateLockConfig(accountId, payload, options.editingAccountScopeParams())
    } else {
      await api.myAccounts.updateLockConfig(accountId, payload)
    }
  }

  async function saveCreatedAccountLockConfig(created: AccountCreateResult): Promise<void> {
    await saveCreatedAccountLockConfigs(created?.id ? [created.id] : [])
  }

  async function saveCreatedAccountLockConfigs(accountIds: readonly string[]): Promise<void> {
    const ids = [...new Set(accountIds.map((id) => id.trim()).filter(Boolean))]
    if (!ids.length || !accountLockConfigDiffersFromDefaults()) return
    pendingCreatedLock.value = { accountIds: ids }
    try {
      for (const [index, accountId] of ids.entries()) {
        const configRevision = await loadCreatedAccountConfigRevision(accountId)
        await updateAccountLockConfig(accountId, configRevision)
        pendingCreatedLock.value = { accountIds: ids.slice(index + 1) }
      }
      pendingCreatedLock.value = undefined
    } catch (error) {
      await refreshAfterPartialCreate()
      throw new Error(`账户已创建，但锁死配置保存失败：${options.extractApiErrorMessage(error, '请点击确定重试')}`)
    }
  }

  async function retryPendingCreatedLock(): Promise<void> {
    const pending = pendingCreatedLock.value
    if (!pending?.accountIds.length) return
    try {
      const ids = [...pending.accountIds]
      for (const [index, accountId] of ids.entries()) {
        const configRevision = await loadCreatedAccountConfigRevision(accountId)
        await updateAccountLockConfig(accountId, configRevision)
        pendingCreatedLock.value = { accountIds: ids.slice(index + 1) }
      }
      pendingCreatedLock.value = undefined
      message.success('账户锁死配置已保存')
      options.modalOpen.value = false
      await options.loadData()
    } catch (error) {
      console.error(error)
      message.error(`账户已创建，但锁死配置仍未保存：${options.extractApiErrorMessage(error, '请重试')}`)
    }
  }

  async function loadCreatedAccountConfigRevision(accountId: string): Promise<number> {
    const detail = options.isManagementView.value
      ? await api.accounts.editBasicDetail(accountId, options.createScopeParams.value)
      : await api.myAccounts.editBasicDetail(accountId)
    const configRevision = requiredAccountConfigRevision(detail)
    if (configRevision === undefined) throw new Error('账户配置版本缺失，请点击确定重试')
    return configRevision
  }

  async function refreshAfterPartialCreate(): Promise<void> {
    try {
      await options.loadData()
    } catch (error) {
      console.error(error)
    }
  }

  function accountLockConfigDiffersFromDefaults(): boolean {
    return options.form.lockDeathTimeoutSeconds !== 300 || options.form.lockRetryIntervalSeconds !== 5
  }

  function syncLoadedAccountRevision(configRevision: number): void {
    if (!Number.isInteger(configRevision) || configRevision < 1) return
    if (options.editingAccountDetail.value) {
      options.editingAccountDetail.value = { ...options.editingAccountDetail.value, configRevision }
    }
    if (options.editingAccountAdvancedDetail.value) {
      options.editingAccountAdvancedDetail.value = { ...options.editingAccountAdvancedDetail.value, configRevision }
    }
  }

  function syncLoadedAccountLockConfig(configRevision: number): void {
    syncLoadedAccountRevision(configRevision)
    if (options.editingAccountAdvancedDetail.value) {
      options.editingAccountAdvancedDetail.value = {
        ...options.editingAccountAdvancedDetail.value,
        lockDeathTimeoutSeconds: Math.trunc(Number(options.form.lockDeathTimeoutSeconds)),
        lockRetryIntervalSeconds: Math.trunc(Number(options.form.lockRetryIntervalSeconds))
      }
    }
  }

  function finishUnchangedEdit(): void {
    message.info('未检测到账户修改')
    options.modalOpen.value = false
  }

  async function refreshEditedAccountRows(mutation: AccountMutationResult): Promise<void> {
    try {
      await options.refreshAccountMutationRows(mutation)
    } catch (error) {
      console.error(error)
      try {
        await options.loadData()
        message.warning('账户已更新，列表局部刷新失败，已尝试重新加载当前页')
      } catch (reloadError) {
        console.error(reloadError)
        message.warning('账户已更新，但列表刷新失败，请手动刷新')
      }
    }
  }

  async function createApiKeyAccount(payload: AccountSavePayload): Promise<AccountCreateResult> {
    return options.isManagementView.value
      ? api.accounts.create(payload, options.createScopeParams.value)
      : api.myAccounts.create(payload)
  }

  return {
    lastValidationFailure,
    saveAccount,
    saving
  }
}

export function validateBasicEditCredentialFields(form: AccountFormModel): string | undefined {
  if (!form.baseUrl.trim()) return '请填写 Base URL'
  const baseUrlValidation = validateOpenAICompatibleBaseUrl(form.baseUrl)
  if (baseUrlValidation) return baseUrlValidation
  const apiKeyCount = normalizedAccountApiKeys(form).length
  if (apiKeyCount > ACCOUNT_API_KEY_BATCH_CREATE_LIMIT) return `单个账户最多配置 ${ACCOUNT_API_KEY_BATCH_CREATE_LIMIT} 个 API Key`
  return undefined
}

function validateBasicEditTags(value: string[]): string | undefined {
  const normalized = normalizeFormTagNames(value)
  if (normalized.length > 24) return '单个账户最多配置 24 个标签'
  if (normalized.some((item) => item.length > 40)) return '账户标签不能超过 40 个字符'
  return undefined
}

function accountBasicDetail(account: AccountEditBasicDetail | undefined): AccountEditBasicDetail | undefined {
  return account
}

function requiredAccountConfigRevision(account: { configRevision?: number }): number | undefined {
  const configRevision = account.configRevision
  if (typeof configRevision === 'number' && Number.isInteger(configRevision) && configRevision >= 1) {
    return configRevision
  }
  message.error('账户配置版本缺失或无效，请关闭弹窗并刷新列表后重试')
  return undefined
}

// 创建成功提示：加入分组为必选项（validateAccountSaveForm 创建/编辑一致强校验），不存在未分组分支。
export function accountCreatedSuccessText(label: string, active: boolean): string {
  return active ? `${label}已创建并启用` : `${label}已创建，等待后台检查`
}
