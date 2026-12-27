import { api } from '@/api/client'
import { useSubmitAction } from '@/composables/useSubmitAction'
import { message } from '@/lib/antd'
import { Modal, Radio } from 'ant-design-vue'
import { defineComponent, h, ref, watch, type ComputedRef, type Ref } from 'vue'
import type {
  AccountAdvancedDetail,
  AccountBatchCreateResult,
  AccountCreateResult,
  AccountEditBasicDetail,
  AccountListItem,
  AccountMutationResult,
  ProviderDefinition
} from '@/types/domain'

import type { AccountErrorPolicyRuleForm } from './accountErrorPolicyTypes'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountResponseInspectionRuleForm } from './accountResponseInspectionPolicyTypes'
import type { AccountScopeParams } from './accountOperationScope'
import { exactSupportedModelNames, normalizeSupportedModelInputs, validateSupportedModelInputs } from './accountSupportedModels'
import {
  buildAccountSavePayload,
  validateAccountLockConfigForm,
  validateAccountSaveForm,
  type AccountSavePayload
} from './accountSavePayload'
import { validateOpenAICompatibleBaseUrl } from './accountBaseUrlValidation'
import { accountUsesConnectionTest, capabilityDomainIsMedia } from './accountCapabilityDomains'
import { batchAccountPreviewNames, describeAccountBatchCreateError, extractApiKeysFromText } from './apiKeyPaste'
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

export type AccountBatchCreateRelationMode = 'independent' | 'family'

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
  /**
   * 父子账户创建的数据层入口（设计 §15 P5）：多 Key 提交确认选“父子账户”时调用，
   * 由页面以 relationMode=family 的批量创建接口实现。
   */
  createAccountFamily?: (context: {
    payload: AccountSavePayload
    apiKeys: string[]
    form: AccountFormModel
  }) => Promise<void> | void
  /** 当前入口是否提供“父子账户”创建方式；不提供时多 Key 只确认“多账户”。 */
  canCreateAccountFamily?: () => boolean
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
    // 批量创建入口约束（多 key 退役设计 §5.1/§6，公开面 my-accounts 不提供批量创建）：
    // 识别到多把 Key 仅在管理面新建（非克隆）入口放行，其余入口要求只保留一把。
    const batchApiKeys = extractApiKeysFromText(options.form.apiKey)
    const batchCreate = !options.editingId.value
      && batchApiKeys.length >= 2
      && options.isManagementView.value
      && !options.cloningSourceId?.value
    if (!options.editingId.value && batchApiKeys.length >= 2 && !batchCreate) {
      reportValidationFailure('批量创建仅在管理面新建入口支持；请只保留一把 API Key')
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

    // 父子账户一期 P1（2026-12-12 用户裁决）：创建表单不常驻“账户关系”，
    // 多 Key 提交时在确认框里选择“多账户 / 父子账户”；单 Key 始终是普通新建。
    const familyCreateAvailable = batchCreate
      && Boolean(options.createAccountFamily)
      && Boolean(options.canCreateAccountFamily?.())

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
      } else if (batchCreate) {
        // 提交前确认（§5.1 告知条款 2026-12-10 修订）：表单内不常驻预览卡片，
        // 点「创建」时列出编号名，确认才提交、取消中止并保持弹窗。
        const previewNames = batchAccountPreviewNames(
          options.form.name.trim() || '账户',
          batchApiKeys.length
        )
        let relationMode: AccountBatchCreateRelationMode = 'independent'
        if (familyCreateAvailable) {
          // 提供父子账户时，确认框同时承担告知条款：选创建方式并查看编号名，
          // 取消则中止并保持弹窗。
          const chosen = await confirmBatchCreateMode(batchApiKeys.length, previewNames)
          if (!chosen) return
          relationMode = chosen
        } else {
          const confirmed = await confirmBatchCreate(batchApiKeys.length, previewNames)
          // 取消确认：正常返回（submitAction 自动复位 saving），弹窗保持供继续编辑。
          if (!confirmed) return
        }
        if (relationMode === 'family') {
          await options.createAccountFamily!({
            payload,
            apiKeys: batchApiKeys,
            form: options.form
          })
          message.success(`父子账户已创建：1 个父账户 + ${batchApiKeys.length} 个子账户`)
        } else {
          // 整批原子创建（设计 §6）：请求 = 创建载荷 + apiKeys；响应 = N 个账户摘要
          //（id/name）。任一账户失败整批回滚，前端弹窗保持打开供修改后重试。
          const created = await api.accounts.createBatch(
            { ...payload, apiKeys: batchApiKeys },
            options.createScopeParams.value
          )
          await saveCreatedAccountLockConfigs(created.accounts.map((item) => item.id))
          showBatchCreateResult(created.accounts)
        }
      } else {
        const created = await createApiKeyAccount(payload)
        await saveCreatedAccountLockConfig(created)
        const disabledChat = created?.status === 'disabled' && !options.cloningSourceId?.value
          && options.form.capabilityDomain === 'chat'
          && !accountUsesConnectionTest(options.form.capabilityDomain, options.form.supportedEndpointModes)
        message.success(disabledChat ? '账户已创建，当前已停用' : accountCreatedSuccessText('账户', created?.status === 'active'))
      }
      options.modalOpen.value = false
      await options.loadData()
    } catch (error) {
      console.error(error)
      if (batchCreate) {
        // 名称冲突（account_batch_name_conflict）与 Key 校验失败
        //（account_batch_key_invalid）按后端结构化错误逐条呈现（设计 §6）。
        const batchErrorText = describeAccountBatchCreateError(error)
        if (batchErrorText) {
          Modal.error({
            title: '批量创建失败',
            content: h('div', { style: 'white-space: pre-wrap' }, batchErrorText),
            okText: '知道了'
          })
          return
        }
      }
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

  /** 批量创建成功结果（多 key 退役设计 §5.1.4）：列出 N 个编号账户名。 */
  // 批量创建提交前确认（§5.1 告知条款 2026-12-10 修订）：Modal.confirm 结果经
  // Promise 桥接——onOk/onCancel 时才落定，取消返回 false 由调用方中止提交。
  function confirmBatchCreate(count: number, names: string[]): Promise<boolean> {
    return new Promise((resolve) => {
      Modal.confirm({
        title: `将创建 ${count} 个账户`,
        content: h(
          'div',
          { style: 'max-height: 280px; overflow-y: auto; white-space: pre-wrap' },
          names.join('\n')
        ),
        okText: '创 建',
        cancelText: '取 消',
        onOk: () => resolve(true),
        onCancel: () => resolve(false)
      })
    })
  }

  /**
   * 多 Key 创建确认（父子账户一期 §13.1，2026-12-12 用户裁决）：表单不选关系，
   * 点击创建时按 Key 数量在这里选择“多账户”或“父子账户”，确认后才创建。
   */
  function confirmBatchCreateMode(
    count: number,
    names: string[]
  ): Promise<AccountBatchCreateRelationMode | null> {
    return new Promise((resolve) => {
      const mode = ref<AccountBatchCreateRelationMode>('independent')
      const content = h(defineComponent({
        name: 'BatchCreateModeChoice',
        setup() {
          return () => h('div', [
            h('div', { style: 'margin-bottom: 12px; color: var(--juhe-muted);' },
              '请选择创建方式：',
            ),
            h(Radio.Group, {
              value: mode.value,
              'onUpdate:value': (value: AccountBatchCreateRelationMode) => {
                mode.value = value
              }
            }, () => [
              h(Radio, { value: 'independent' }, () => `多账户：创建 ${count} 个独立账户`),
              h(Radio, { value: 'family' }, () => `父子账户：1 个父账户 + ${count} 个子账户`)
            ]),
            h('div', {
              style: 'margin-top: 12px; padding: 10px 12px; border: 1px solid var(--juhe-border); border-radius: 8px; background: var(--juhe-surface-soft); color: var(--juhe-muted); font-size: 12px; line-height: 1.6;'
            }, mode.value === 'family'
              ? '父账户不持有 API Key；每把 Key 创建一个子账户，成员创建后固定。'
              : '每把 API Key 创建一个独立账户，沿用现有批量创建。'),
            h('div', {
              style: 'margin-top: 10px; max-height: 180px; overflow-y: auto; white-space: pre-wrap; font-size: 12px; color: var(--juhe-muted);'
            }, names.join('\n'))
          ])
        }
      }))
      Modal.confirm({
        title: `检测到 ${count} 个 API Key`,
        content,
        okText: '继续创建',
        cancelText: '取 消',
        onOk: () => resolve(mode.value),
        onCancel: () => resolve(null)
      })
    })
  }

  function showBatchCreateResult(items: AccountBatchCreateResult['accounts']): void {
    const lines = items.map((item, index) => `${index + 1}. ${item.name}`)
    Modal.success({
      title: `已批量创建 ${items.length} 个账户`,
      content: h(
        'div',
        { style: 'max-height: 280px; overflow-y: auto; white-space: pre-wrap' },
        lines.join('\n')
      ),
      okText: '知道了'
    })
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
  if (!form.apiKey.trim()) return '请填写 API Key'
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
