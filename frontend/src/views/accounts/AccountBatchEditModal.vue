<template>
  <a-modal
    v-model:open="open"
    title="批量编辑 AI 账户"
    width="1040px"
    :footer="null"
    :focus-trigger-after-close="false"
    @cancel="close"
  >
    <div class="batch-edit-modal">
      <div class="batch-edit-summary">
        <div class="batch-edit-summary-main">
          <strong>已选择 {{ accounts.length }} 个账户</strong>
          <span>{{ accountNameSummary }}</span>
        </div>
        <span class="batch-edit-summary-hint">仅修改勾选项</span>
      </div>

      <a-alert
        v-if="contextErrorMessage"
        type="error"
        show-icon
        :message="contextErrorMessage"
      />

      <a-form layout="vertical">
        <a-tabs v-model:activeKey="activeTab">
          <a-tab-pane key="general" tab="通用配置">
            <div class="batch-edit-section">
              <AccountBatchEditField
                v-model:checked="form.enabled.tags"
                label="账户标签"
                description="直接覆盖全部目标账户的账户标签；留空表示清空账户标签。"
              >
                <template #default="{ disabled }">
                  <a-select
                    v-model:value="form.tags"
                    mode="tags"
                    allow-clear
                    :disabled="disabled"
                    :options="tagOptions"
                    placeholder="输入或选择标签"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-model:checked="form.enabled.proxyProfileId"
                label="代理"
                description="选择统一代理或代理池；留空表示全部改为不使用代理（直连）。"
              >
                <template #default="{ disabled }">
                  <ProxySelect
                    v-model:value="proxyTargetValue"
                    allow-clear
                    :disabled="disabled"
                    :loading="proxyOptionsLoading"
                    :options="proxyOptions"
                    :pools="proxyPools"
                    placeholder="不使用代理"
                    @dropdown-visible-change="$emit('proxyOptionsDropdown', $event)"
                    @search="$emit('proxyOptionsSearch', $event)"
                  />
                </template>
              </AccountBatchEditField>

              <!-- 2026-11-30 OAuth 账户退场：端点形态不再是账户配置项，批量编辑
                   不再提供「上游接口能力 / 检查请求形态」覆盖入口；形态由服务端
                   按供应商 + 能力域 + 协议族派生。 -->
              <div class="batch-edit-two-columns">
                <AccountBatchEditField
                  v-model:checked="form.enabled.concurrencyLimit"
                  label="并发上限"
                >
                  <template #default="{ disabled }">
                    <a-input-number
                      v-model:value="form.concurrencyLimit"
                      :disabled="disabled"
                      :min="1"
                      :max="9999"
                      :precision="0"
                    />
                  </template>
                </AccountBatchEditField>
                <AccountBatchEditField
                  v-model:checked="form.enabled.priority"
                  label="优先级"
                >
                  <template #default="{ disabled }">
                    <a-input-number
                      v-model:value="form.priority"
                      :disabled="disabled"
                      :min="0"
                      :max="2147483647"
                      :precision="0"
                    />
                  </template>
                </AccountBatchEditField>
                <AccountBatchEditField
                  v-model:checked="form.enabled.rpmLimit"
                  label="每分钟请求上限"
                  description="按真实派发计数，每分钟重置；0 表示不限制（最大 9999）。"
                >
                  <template #default="{ disabled }">
                    <a-input-number
                      v-model:value="form.rpmLimit"
                      :disabled="disabled"
                      :min="0"
                      :max="9999"
                      :precision="0"
                    />
                  </template>
                </AccountBatchEditField>
              </div>

              <div class="batch-edit-two-columns">
                <AccountBatchEditField
                  v-model:checked="form.enabled.superPriorityEnabled"
                  label="超级优先"
                  description="开启后优先进入调度候选。"
                >
                  <template #default="{ disabled }">
                    <a-switch v-model:checked="form.superPriorityEnabled" :disabled="disabled" />
                  </template>
                </AccountBatchEditField>
                <AccountBatchEditField
                  v-model:checked="form.enabled.fallbackEnabled"
                  label="降级备用"
                  description="开启后仅作为降级候选。"
                >
                  <template #default="{ disabled }">
                    <a-switch v-model:checked="form.fallbackEnabled" :disabled="disabled" />
                  </template>
                </AccountBatchEditField>
              </div>

              <AccountBatchEditField
                v-model:checked="form.enabled.accountExpiresAt"
                label="账户到期时间"
                description="留空表示清除套餐到期限制。"
              >
                <template #default="{ disabled }">
                  <a-date-picker
                    v-model:value="form.accountExpiresAt"
                    allow-clear
                    show-time
                    :disabled="disabled"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-model:checked="form.enabled.availabilitySchedule"
                label="时间计划"
                description="关闭计划开关并保存表示清除现有时间计划。"
              >
                <template #default="{ disabled }">
                  <TimeScheduleSection
                    :form="scheduleForm"
                    :readonly="disabled"
                    label="时间计划"
                    readonly-label="时间计划"
                    row-key-prefix="account_batch_schedule_window"
                  />
                </template>
              </AccountBatchEditField>

              <!-- 扩展批量字段（AI 账户批量编辑设计 §4.1）：探活开关 / 锁死配置 / 余额查询，
                   置于时间计划之后、说明之前，沿用同一勾选行交互。 -->
              <div class="batch-edit-two-columns">
                <AccountBatchEditField
                  v-model:checked="form.enabled.backgroundProbeEnabled"
                  :disabled="hasFamilyBaselineLocked"
                  label="后台自动探测"
                  :description="backgroundProbeDescription"
                >
                  <template #default="{ disabled }">
                    <a-switch v-model:checked="form.backgroundProbeEnabled" :disabled="disabled" />
                  </template>
                </AccountBatchEditField>
                <AccountBatchEditField
                  v-if="!capabilityDomainIsMedia(props.capabilityDomain)"
                  v-model:checked="form.enabled.temporaryUnavailableContinuousProbeEnabled"
                  :disabled="hasFamilyBaselineLocked || manualProbeMode"
                  label="持续恢复探活"
                  :description="continuousProbeDescription"
                >
                  <template #default="{ disabled }">
                    <a-switch
                      v-model:checked="form.temporaryUnavailableContinuousProbeEnabled"
                      :disabled="disabled || manualProbeMode"
                    />
                  </template>
                </AccountBatchEditField>
              </div>

              <AccountBatchEditField
                v-if="!capabilityDomainIsMedia(props.capabilityDomain)"
                v-model:checked="form.enabled.lockConfig"
                :disabled="manualProbeMode"
                label="账户锁死配置"
                :description="lockConfigDescription"
              >
                <template #default="{ disabled }">
                  <div class="batch-edit-lock-fields">
                    <span class="batch-edit-lock-field">
                      <span class="batch-edit-lock-field-name">死期（秒）</span>
                      <a-input-number
                        v-model:value="form.lockDeathTimeoutSeconds"
                        :disabled="disabled || manualProbeMode"
                        :min="30"
                        :max="3600"
                        :precision="0"
                      />
                    </span>
                    <span class="batch-edit-lock-field">
                      <span class="batch-edit-lock-field-name">重试间隔（秒）</span>
                      <a-input-number
                        v-model:value="form.lockRetryIntervalSeconds"
                        :disabled="disabled || manualProbeMode"
                        :min="5"
                        :max="30"
                        :precision="0"
                      />
                    </span>
                  </div>
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-model:checked="form.enabled.balanceQuery"
                label="余额查询"
                description="整组覆盖上游余额查询；关闭表示全部账户停用余额查询。"
              >
                <template #default="{ disabled }">
                  <AccountBalanceQuerySection
                    :form="balanceQueryForm"
                    :readonly="disabled"
                    :embedded="true"
                    :show-test-query="false"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-model:checked="form.enabled.notes"
                label="说明"
                description="留空表示清空说明。"
              >
                <template #default="{ disabled }">
                  <a-textarea
                    v-model:value="form.notes"
                    :disabled="disabled"
                    :rows="3"
                    placeholder="统一写入账户说明"
                  />
                </template>
              </AccountBatchEditField>
            </div>
          </a-tab-pane>

          <a-tab-pane key="rules" tab="策略规则">
            <div class="batch-edit-section">
              <AccountBatchEditField
                v-model:checked="form.enabled.errorHandlingRules"
                :disabled="hasFamilyBaselineLocked"
                label="错误处理策略"
                :description="errorPolicyDescription"
              >
                <template #default="{ disabled }">
                  <AccountErrorPolicyCard
                    v-model:rules="form.errorHandlingRules"
                    v-model:error-handling-rule-overrides="form.errorHandlingRuleOverrides"
                    :provider-code="homogeneousAccount?.driverCode"
                    :inherited-error-policy-rules="inheritedErrorPolicyRules"
                    :readonly="disabled"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-if="!connectionTestDomain"
                v-model:checked="form.enabled.responseInspectionRules"
                :disabled="hasFamilyBaselineLocked"
                label="响应检查策略"
                :description="responsePolicyDescription"
              >
                <template #default="{ disabled }">
                  <AccountResponseInspectionPolicyCard
                    v-model:rules="form.responseInspectionRules"
                    :readonly="disabled"
                  />
                </template>
              </AccountBatchEditField>
            </div>
          </a-tab-pane>

          <a-tab-pane key="models" tab="模型与协议">
            <a-alert
              v-if="!homogeneousModelConfiguration"
              type="warning"
              show-icon
              message="所选账户的供应商、协议或连接档案不一致，不能统一覆盖模型与协议配置。"
              class="model-config-alert"
            />

            <div class="batch-edit-section">
              <!-- 扩展批量字段（AI 账户批量编辑设计 §4.2）：支持协议 / 检查协议，
                   仅 chat 域开放，与既有模型字段共用同一 homogeneousModelConfiguration 禁用门。 -->
              <AccountBatchEditField
                v-if="isChatDomain"
                v-model:checked="form.enabled.protocols"
                :disabled="!homogeneousModelConfiguration || hasFamilyBaselineLocked"
                label="支持协议"
                :description="protocolsDescription"
              >
                <template #default="{ disabled }">
                  <a-select
                    v-model:value="form.protocols"
                    mode="multiple"
                    :disabled="disabled"
                    :options="protocolFaceOptions"
                    placeholder="选择支持协议（至少一项）"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-if="isChatDomain"
                v-model:checked="form.enabled.testProtocol"
                :disabled="!homogeneousModelConfiguration || hasFamilyBaselineLocked"
                label="检查协议"
                :description="testProtocolDescription"
              >
                <template #default="{ disabled }">
                  <a-select
                    v-model:value="form.testProtocol"
                    :disabled="disabled"
                    :options="testProtocolOptions"
                    placeholder="选择检查协议"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-model:checked="form.enabled.supportedModels"
                :disabled="!homogeneousModelConfiguration"
                label="支持模型"
                description="直接覆盖全部目标账户的支持模型，可输入精确名或末尾单星前缀通配（如 gpt-4*）；每账户仍须至少保留一个精确模型。"
              >
                <template #default="{ disabled }">
                  <AccountSupportedModelsSelect
                    v-model="form.supportedModels"
                    :disabled="disabled"
                    :loading="modelConfigurationLoading"
                    :options="modelOptions"
                    :models-truncated="modelOptionsTruncated"
                    placeholder="选择或输入账户实际支持的上游模型，支持末尾 * 通配"
                    @dropdown-visible-change="handleSupportedModelOptionsOpen"
                    @search="handleSupportedModelOptionsSearch"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-if="!connectionTestDomain"
                v-model:checked="form.enabled.healthCheckModel"
                :disabled="!homogeneousModelConfiguration"
                label="检查模型"
                description="后台激活、周期检查和恢复探测统一使用该模型；检查请求形态由服务端按协议派生。"
              >
                <template #default="{ disabled }">
                  <a-select
                    v-model:value="form.healthCheckModel"
                    show-search
                    option-filter-prop="label"
                    :disabled="disabled || modelContextLoading || !healthCheckModelOptions.length"
                    :loading="modelContextLoading"
                    :options="healthCheckModelOptions"
                    placeholder="选择检查模型"
                    @dropdown-visible-change="handleHealthCheckModelOptionsOpen"
                  />
                </template>
              </AccountBatchEditField>

              <AccountBatchEditField
                v-model:checked="form.enabled.modelMappings"
                :disabled="!homogeneousModelConfiguration"
                label="账号模型别名"
                description="直接覆盖全部账号模型别名；留空表示清空。"
              >
                <template #default="{ disabled }">
                  <div class="mapping-list">
                    <div
                      v-for="(mapping, index) in form.modelMappings"
                      :key="index"
                      class="mapping-item"
                    >
                      <div class="mapping-row">
                        <a-select
                          v-model:value="mapping.sourceEndpointFamily"
                          :disabled="disabled"
                          :options="mappingProtocolOptions"
                          placeholder="映射协议"
                          @change="handleMappingProtocolChange(mapping)"
                        />
                        <a-auto-complete
                          v-model:value="mapping.sourceModel"
                          :disabled="disabled || modelContextLoading"
                          :dropdown-match-select-width="false"
                          :dropdown-style="{ minWidth: '320px' }"
                          :filter-option="false"
                          :options="mappingSourceModelOptionsFor(mapping)"
                          placeholder="客户端模型（可输入，末尾 * 通配）"
                          @dropdown-visible-change="handleMappingModelOptionsOpen"
                          @search="handleMappingModelOptionsSearch"
                        />
                        <SwapRightOutlined class="mapping-arrow" />
                        <a-select
                          v-model:value="mapping.targetSupportedModel"
                          show-search
                          option-filter-prop="label"
                          :disabled="disabled || modelContextLoading"
                          :dropdown-match-select-width="false"
                          :dropdown-style="{ minWidth: '320px' }"
                          :options="mappingTargetOptions"
                          placeholder="账户支持项（精确或通配）"
                        />
                        <a-switch v-model:checked="mapping.enabled" :disabled="disabled" />
                        <a-tooltip title="删除别名">
                          <a-button
                            danger
                            type="text"
                            :disabled="disabled"
                            @click="removeMapping(index)"
                          >
                            <template #icon><DeleteOutlined /></template>
                          </a-button>
                        </a-tooltip>
                      </div>
                      <div v-if="accountModelMappingOutboundPreview(mapping)" class="mapping-preview">
                        <span>{{ accountModelMappingOutboundPreview(mapping) }}</span>
                      </div>
                    </div>
                    <a-button
                      block
                      type="dashed"
                      :disabled="disabled"
                      @click="addMapping"
                    >
                      <template #icon><PlusOutlined /></template>
                      新增别名
                    </a-button>
                  </div>
                </template>
              </AccountBatchEditField>

              <template v-if="requestOverridesSupported">
                <div class="batch-edit-two-columns">
                  <AccountBatchEditField
                    v-if="serviceTierOverrideFieldVisible"
                    v-model:checked="form.enabled.serviceTierOverride"
                    :disabled="hasFamilyBaselineLocked"
                    label="服务等级"
                    :description="serviceTierOverrideDescription"
                  >
                    <template #default="{ disabled }">
                      <a-select
                        v-model:value="form.serviceTierOverride"
                        :disabled="disabled"
                        :options="serviceTierOptions"
                      />
                    </template>
                  </AccountBatchEditField>
                  <AccountBatchEditField
                    v-if="reasoningEffortOverrideFieldVisible"
                    v-model:checked="form.enabled.reasoningEffortOverride"
                    :disabled="hasFamilyBaselineLocked"
                    label="思考级别"
                    :description="reasoningEffortOverrideDescription"
                  >
                    <template #default="{ disabled }">
                      <a-select
                        v-model:value="form.reasoningEffortOverride"
                        :disabled="disabled"
                        :options="reasoningEffortOptions"
                      />
                    </template>
                  </AccountBatchEditField>
                </div>
              </template>
            </div>
          </a-tab-pane>
        </a-tabs>
      </a-form>

      <div class="batch-edit-footer">
        <span>{{ footerSummary }}</span>
        <a-space>
          <a-button @click="close">取消</a-button>
          <a-popconfirm
            :title="confirmTitle"
            ok-text="确认覆盖"
            cancel-text="返回检查"
            :disabled="saveDisabled"
            @confirm="save"
          >
            <a-button type="primary" :disabled="saveDisabled" :loading="saving">
              保存批量配置
            </a-button>
          </a-popconfirm>
        </a-space>
      </div>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { DeleteOutlined, PlusOutlined, SwapRightOutlined } from '@ant-design/icons-vue'
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'

import { api } from '@/api/client'
import { useProviderModelSelectOptions } from '@/composables/useProviderModelSelectOptions'
import ProxySelect from '@/components/ProxySelect.vue'
import { joinProxyCompositeValue, splitProxyCompositeValue } from '@/shared/proxyLabelCache'
import { loadAccountProviderModelOptionsResource } from '@/views/accounts/useAccountProviderModelOptions'
import { message } from '@/lib/antd'
import { extractApiErrorMessage } from '@/shared/apiError'
import type {
  AccountBatchEditResult,
  AccountBatchEditContextField,
  AccountBatchEditContextItem,
  AccountListItem,
  AccountModelMapping,
  AccountSupportedModelInput,
  AccountTagSummary,
  ProviderDefinition,
  ProxyPoolOptionSummary
} from '@/types/domain'
import TimeScheduleSection from '@/views/shared/TimeScheduleSection.vue'
import AccountBalanceQuerySection from './AccountBalanceQuerySection.vue'
import AccountBatchEditField from './AccountBatchEditField.vue'
import AccountErrorPolicyCard from './AccountErrorPolicyCard.vue'
import AccountResponseInspectionPolicyCard from './AccountResponseInspectionPolicyCard.vue'
import AccountSupportedModelsSelect from './AccountSupportedModelsSelect.vue'
import {
  accountBatchEditContextFieldsForForm,
  buildAccountBatchEditRequest,
  createAccountBatchEditForm,
  enabledAccountBatchEditFieldLabels,
  intersectAccountSupportedEndpointModes,
  type AccountBatchEditForm
} from './accountBatchEditForm'
import { DOMAIN_MODEL_MODES, capabilityDomainIsMedia, type AccountCapabilityDomain } from './accountCapabilityDomains'
import {
  accountChatProtocolFaceOptions,
  normalizeAccountProtocolFaces
} from './accountProtocolFaces'
import {
  systemInheritedErrorPolicyRulesPreview,
  type AccountErrorPolicyInheritedRule
} from './accountErrorPolicyTypes'
import type { AccountBalanceQueryFormModel } from './accountBalanceQuery'
import { providerModelsForProtocolProfile, type AccountModelSelectOption } from './accountEditFormPayload'
import {
  accountModelMappingSourceModelOptions
} from './accountModelMappingModelOptions'
import {
  accountModelMappingOutboundPreview
} from './accountModelMappingInput'
import {
  exactSupportedModelNames,
  intersectSupportedModelInputs,
  normalizeSupportedModelInputs
} from './accountSupportedModels'
import {
  accountGptRequestOverrideCapabilities,
  availableAccountGptReasoningEffortOptions,
  availableAccountGptServiceTierOptions,
  isAccountRequestOverrideProviderSupported
} from './accountGptRequestOverrides'
import {
  accountModelMappingProtocolOptions,
  accountModelMappingTargetForSource,
  defaultAccountModelMappingProtocol,
  isAccountModelMappingProtocolOptionAllowed
} from './accountModelMappingProtocolMatrix'
import { accountOperationScopeParams } from './accountOperationScope'
import { canBatchEditAccount } from './accountRules'

interface SelectOption {
  label: string
  value: string
  disabled?: boolean
}

const open = defineModel<boolean>('open', { required: true })
const props = defineProps<{
  accounts: AccountListItem[]
  /** 当前能力域：媒体域与向量/重排域裁剪检查模型/检查形态、响应检查与请求覆盖（连接测试口径）。 */
  capabilityDomain?: AccountCapabilityDomain
  isManagementView: boolean
  providers: ProviderDefinition[]
  proxyOptions: SelectOption[]
  /** 代理池候选（代理池设计 §9.4）：批量下拉与单账户共用同一 kind-aware 组件与标签缓存。 */
  proxyPools?: ProxyPoolOptionSummary[]
  proxyOptionsLoading?: boolean
  scopeParams?: { systemAccountId: string }
  tags: AccountTagSummary[]
}>()
const emit = defineEmits<{
  (event: 'proxyOptionsDropdown', open: boolean): void
  (event: 'proxyOptionsSearch', value: string): void
  (event: 'saved', result: AccountBatchEditResult): void
}>()

const activeTab = ref('general')
const saving = ref(false)
const modelsLoading = ref(false)
const modelOptionsLoaded = ref(false)
const modelContextLoading = ref(false)
const contextError = ref('')
const modelContextError = ref('')
const accountDetails = ref<AccountBatchEditContextItem[]>([])
const currentProviderModelOptions = ref<AccountModelSelectOption[]>([])
const modelOptions = ref<AccountModelSelectOption[]>([])
// 支持模型下拉的目录截断提示：与账户编辑表单同口径（仅浏览取数参与判定）。
const modelOptionsTruncated = ref(false)
const form = reactive<AccountBatchEditForm>(createAccountBatchEditForm())
let loadToken = 0
let modelOptionsRequestId = 0
let modelContextPromise: Promise<void> | undefined
let modelOptionsSearchTimer: ReturnType<typeof setTimeout> | undefined
const loadedModelContextFields = reactive(new Set<AccountBatchEditContextField>())
const pendingModelContextFields = new Set<AccountBatchEditContextField>()

const tagOptions = computed(() => props.tags.map((tag) => ({ label: tag.name, value: tag.name })))
// kind-aware 复合值绑定（代理池设计 §9.2/§9.4 批量共用）：拆装为裸 proxyProfileId / proxyPoolId。
const proxyTargetValue = computed<string | undefined>({
  get: () => joinProxyCompositeValue(form.proxyProfileId, form.proxyPoolId),
  set: (value) => {
    const { profileId, poolId } = splitProxyCompositeValue(value)
    form.proxyProfileId = profileId
    form.proxyPoolId = poolId
  }
})
const accountNameSummary = computed(() => {
  const names = props.accounts.slice(0, 4).map((account) => account.name)
  return props.accounts.length > 4 ? `${names.join('、')} 等 ${props.accounts.length} 个账户` : names.join('、')
})
// 连接测试口径域（媒体域 + 向量/重排域，2026-11-21 拆分）：两类域恒走连接测试，
// 无「检查模型/检查形态、响应检查策略、请求覆盖」概念，批量编辑整体裁剪（§8.3）。
const connectionTestDomain = computed(() =>
  capabilityDomainIsMedia(props.capabilityDomain)
  || props.capabilityDomain === 'embedding'
  || props.capabilityDomain === 'rerank')
const homogeneousModelConfiguration = computed(() => {
  if (!accountDetails.value.length) return false
  // 单协议（2026-12-01）：协议是账户身份事实，映射与检查形态都按协议派生，
  // 协议不同的账户不能统一覆盖模型与协议配置。
  const signatures = new Set(accountDetails.value.map((account) => [
    account.driverCode,
    account.connectionPresetCode ?? '',
    account.providerProtocolProfileId ?? '',
    account.protocolFamily ?? '',
    account.protocolFace ?? ''
  ].join('\u0000')))
  return signatures.size === 1
})
const homogeneousAccount = computed(() => homogeneousModelConfiguration.value ? accountDetails.value[0] : undefined)
const selectedProvider = computed(() => props.providers.find((provider) => provider.code === homogeneousAccount.value?.driverCode))
const selectedProtocolProfile = computed(() => {
  const account = homogeneousAccount.value
  const provider = selectedProvider.value
  return provider?.protocolProfiles.find((profile) => profile.presetCode === account?.connectionPresetCode)
    ?? provider?.protocolProfiles.find((profile) => profile.id === account?.providerProtocolProfileId)
    ?? provider?.protocolProfiles.find((profile) => profile.enabled)
    ?? provider?.protocolProfiles[0]
})
const managementScopeParams = computed(() => {
  const selectedAccount = props.accounts[0]
  return props.isManagementView && selectedAccount
    ? accountOperationScopeParams(selectedAccount, props.scopeParams)
    : undefined
})
// 映射客户端模型候选池（跨协议退役契约）：source 可跨供应商，池不带 providerCode，
// 与单账户编辑共用同一 useProviderModelSelectOptions 候选源；就绪标志供保存校验
// 在「池未就绪/加载失败」时阻止保存。
const mappingSourcePoolScopeParams = computed(() => (
  props.isManagementView ? managementScopeParams.value : undefined
))
const {
  loadModelOptions: loadMappingSourcePoolOptions,
  resetModelOptions: resetMappingSourcePoolOptions,
  selectOptions: mappingSourcePoolSelectOptions
} = useProviderModelSelectOptions({
  scopeParams: mappingSourcePoolScopeParams,
  onLoadError: (error) => {
    message.error(extractApiErrorMessage(error, '加载客户端模型目录失败'))
  }
})
const sharedSupportedModels = computed(() => intersectAccountModels(accountDetails.value))
const effectiveBatchModels = computed<AccountSupportedModelInput[]>(() => (
  form.enabled.supportedModels ? normalizeSupportedModelInputs(form.supportedModels) : sharedSupportedModels.value
))
const healthCheckModelOptions = computed(() => (
  exactSupportedModelNames(effectiveBatchModels.value).map((model) => ({ label: model, value: model }))
))
const effectiveBatchEndpointModes = computed(() => (
  intersectAccountSupportedEndpointModes(accountDetails.value)
))
// 目标支持项候选（含未保存项）：不按目录协议过滤，资格由账户域/连接与映射矩阵决定。
const mappingTargetOptions = computed(() => effectiveBatchModels.value.map((item) => ({
  label: item.model,
  value: item.model
})))
// Gemini Interactions-only 守卫的接口能力输入：尚未按需加载时传 undefined
//（「未加载」不得当作「确认不支持」），加载后用全部账户交集。
const requestOverrideGuardModes = computed(() => (
  loadedModelContextFields.has('supportedEndpointModes')
    ? effectiveBatchEndpointModes.value
    : undefined
))
// 覆盖字段值域为协议族全集（accountRequestOverrideVocab，指向后端真源），
// 不再按已选模型求并集；模型目录只按供应商级「任一模型声明过能力」决定字段显示。
const gptCapabilities = computed(() => accountGptRequestOverrideCapabilities({
  providerCode: homogeneousAccount.value?.driverCode,
  protocolCode: homogeneousAccount.value?.protocolCode,
  modelOptions: modelOptions.value,
  supportedEndpointModes: requestOverrideGuardModes.value
}))
const modelConfigurationLoading = computed(() => modelContextLoading.value || modelsLoading.value)
const contextErrorMessage = computed(() => contextError.value || modelContextError.value)
// 批量编辑模型目录是懒加载：本会话尚未完成过一次加载时，供应商级声明能力未知，
// 字段按「可能存在」显示（与 v8-D「未加载 ≠ 确认为空」同语义）；加载完成后才按
// 目录声明结果决定显示。已勾选字段始终保留入口供用户取消。
const serviceTierOverrideFieldVisible = computed(() => Boolean(
  homogeneousAccount.value
  && gptCapabilities.value.serviceTiers.length
  && (modelConfigurationLoading.value
    || !modelOptionsLoaded.value
    || gptCapabilities.value.declaredServiceTiers
    || form.enabled.serviceTierOverride)
))
const reasoningEffortOverrideFieldVisible = computed(() => Boolean(
  homogeneousAccount.value
  && gptCapabilities.value.reasoningEfforts.length
  && (modelConfigurationLoading.value
    || !modelOptionsLoaded.value
    || gptCapabilities.value.declaredReasoningEfforts
    || form.enabled.reasoningEffortOverride)
))
const requestOverridesSupported = computed(() => Boolean(
  !connectionTestDomain.value
  && homogeneousAccount.value
  && isAccountRequestOverrideProviderSupported(homogeneousAccount.value.driverCode, requestOverrideGuardModes.value)
  && (serviceTierOverrideFieldVisible.value || reasoningEffortOverrideFieldVisible.value)
))
const serviceTierOptions = computed(() => availableAccountGptServiceTierOptions(gptCapabilities.value))
const reasoningEffortOptions = computed(() => availableAccountGptReasoningEffortOptions(gptCapabilities.value))
const scheduleForm = computed(() => ({ availabilitySchedule: form.availabilitySchedule }))
// ---- 扩展批量字段（AI 账户批量编辑设计 §4.1/§4.2/§5）----
// 协议覆盖仅 chat 域；媒体域隐藏持续恢复探活与锁死配置（单账户同款 v-if 口径）。
const isChatDomain = computed(() => (props.capabilityDomain ?? 'chat') === 'chat')
// 子账户父基线（父子账户家族）：任一目标为 family 成员行时，协议 / 检查协议 /
// 两个探活 / 错误处理策略（含覆盖）整项禁用；锁死配置与余额查询保持可编辑。
const hasFamilyBaselineLocked = computed(() => props.accounts.some((account) => account.familyId))
// 手动模式：本批覆盖后台自动探测为关闭，或未覆盖时任一目标现状为手动（列表行
// 自带开关）；持续恢复探活与锁死配置随之禁用，与单账户口径一致。
const manualProbeMode = computed(() => (
  form.enabled.backgroundProbeEnabled
    ? !form.backgroundProbeEnabled
    : props.accounts.some((account) => account.backgroundProbeEnabled === false)
))
const familyBaselineNote = '所选账户包含子账户：该字段由父账户维护，不能批量覆盖'
const manualProbeNote = '手动模式不适用'
function joinBatchFieldNotes(notes: string[]): string {
  return notes.filter(Boolean).join('；')
}
const backgroundProbeDescription = computed(() => joinBatchFieldNotes([
  '关闭后账户进入手动模式（不再自动探测），系统会归一化待检查/冷却/限流状态并解除锁死与质量隔离；开启后恢复后台自动探测。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const continuousProbeDescription = computed(() => joinBatchFieldNotes([
  '对临时不可用账户按恢复观察窗口持续探测。',
  ...(manualProbeMode.value ? [manualProbeNote] : []),
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const lockConfigDescription = computed(() => joinBatchFieldNotes([
  '直接覆盖锁死死期与重试间隔。',
  ...(manualProbeMode.value ? [manualProbeNote] : [])
]))
const errorPolicyDescription = computed(() => joinBatchFieldNotes([
  '直接覆盖账户专属错误规则；不添加到原规则。未编辑系统规则将清空账户既有覆盖。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const responsePolicyDescription = computed(() => joinBatchFieldNotes([
  '直接覆盖账户专属响应检查规则；留空表示清空。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const serviceTierOverrideDescription = computed(() => joinBatchFieldNotes([
  '不覆盖客户端设置表示清除账户覆盖。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const reasoningEffortOverrideDescription = computed(() => joinBatchFieldNotes([
  '不覆盖客户端设置表示清除账户覆盖。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const protocolsDescription = computed(() => joinBatchFieldNotes([
  '直接覆盖全部目标账户的支持协议；留空不允许（至少一项）。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
const testProtocolDescription = computed(() => joinBatchFieldNotes([
  '必须是支持协议之一；不勾选保持各账户原检查协议。',
  ...(hasFamilyBaselineLocked.value ? [familyBaselineNote] : [])
]))
// 支持协议候选（chat 域）：复用单账户同款 accountChatProtocolFaceOptions——
// generic 账户取全部启用档案声明面并集，厂商账户限当前档案声明面。
const protocolFaceOptions = computed(() => {
  if (!isChatDomain.value) return []
  const provider = selectedProvider.value
  if (!provider) return []
  return accountChatProtocolFaceOptions({
    profiles: provider.protocolProfiles,
    currentProfileId: homogeneousAccount.value?.driverCode === 'generic'
      ? undefined
      : (selectedProtocolProfile.value?.id ?? homogeneousAccount.value?.providerProtocolProfileId)
  })
})
// 检查协议候选：勾选支持协议时取本次支持协议，否则取所选账户现有支持协议交集
// （列表行自带 protocols）。
const accountProtocolsIntersection = computed(() => {
  const lists = props.accounts
    .map((account) => normalizeAccountProtocolFaces(account.protocols))
    .filter((list) => list.length)
  if (!lists.length) return []
  return lists[0].filter((face) => lists.every((list) => list.includes(face)))
})
const testProtocolOptions = computed(() => {
  const allowed = new Set(
    form.enabled.protocols ? normalizeAccountProtocolFaces(form.protocols) : accountProtocolsIntersection.value
  )
  return protocolFaceOptions.value.filter((option) => allowed.has(option.value))
})
// 系统错误规则覆盖编辑预览（新建/批量无高级详情时的只读继承预览；保存后以后端
// effectiveErrorHandlingRules 为准）。
const inheritedErrorPolicyRules = systemInheritedErrorPolicyRulesPreview() satisfies AccountErrorPolicyInheritedRule[]
// 余额查询嵌入表单桥（批量编辑不携带真实凭据）：apiKey 固定 'batch' 仅为满足
// 组件可见性门，字段读写全部代理到批量表单。
const balanceQueryForm: AccountBalanceQueryFormModel = {
  apiKey: 'batch',
  get balanceQueryEnabled() { return form.balanceQueryEnabled },
  set balanceQueryEnabled(value: boolean) { form.balanceQueryEnabled = value },
  get balanceQueryAdapter() { return form.balanceQueryAdapter },
  set balanceQueryAdapter(value: 'builtin' | 'custom') { form.balanceQueryAdapter = value },
  get balanceQueryIntervalMinutes() { return form.balanceQueryIntervalMinutes },
  set balanceQueryIntervalMinutes(value: number) { form.balanceQueryIntervalMinutes = value },
  get balanceQueryCustomPath() { return form.balanceQueryCustomPath },
  set balanceQueryCustomPath(value: string) { form.balanceQueryCustomPath = value },
  get balanceQueryRemainingPointer() { return form.balanceQueryRemainingPointer },
  set balanceQueryRemainingPointer(value: string) { form.balanceQueryRemainingPointer = value },
  get balanceQueryTotalPointer() { return form.balanceQueryTotalPointer },
  set balanceQueryTotalPointer(value: string) { form.balanceQueryTotalPointer = value },
  get balanceQueryUsedPointer() { return form.balanceQueryUsedPointer },
  set balanceQueryUsedPointer(value: string) { form.balanceQueryUsedPointer = value },
  get balanceQueryDivisor() { return form.balanceQueryDivisor },
  set balanceQueryDivisor(value: string) { form.balanceQueryDivisor = value }
}
const enabledLabels = computed(() => enabledAccountBatchEditFieldLabels(form))
const saveDisabled = computed(() => (
  saving.value
  || modelContextLoading.value
  || Boolean(contextErrorMessage.value)
  || props.accounts.length < 2
  || enabledLabels.value.length === 0
))
const footerSummary = computed(() => (
  enabledLabels.value.length
    ? `将覆盖 ${props.accounts.length} 个账户的 ${enabledLabels.value.length} 项配置`
    : '勾选需要覆盖的配置后才能保存'
))
const confirmTitle = computed(() => (
  `确认用当前值覆盖 ${props.accounts.length} 个账户的 ${enabledLabels.value.join('、')}？`
))

// 单协议下拉（10 个协议等价选项）：按同构账户的协议档案、能力域与 endpoint mode 交集过滤。
const mappingProtocolOptions = computed(() => (
  accountModelMappingProtocolOptions.filter((option) => (
    isAccountModelMappingProtocolOptionAllowed(option, mappingContext())
  )).map((option) => ({ label: option.label, value: option.value }))
))

watch(open, (next) => {
  if (next) {
    void loadContext()
    return
  }
  loadToken += 1
  modelOptionsRequestId += 1
  modelsLoading.value = false
  modelContextLoading.value = false
  clearModelOptionsSearchTimer()
}, { immediate: true })

async function loadContext(): Promise<void> {
  loadToken += 1
  clearModelOptionsSearchTimer()
  activeTab.value = 'general'
  Object.assign(form, createAccountBatchEditForm())
  accountDetails.value = props.accounts.map(accountBatchEditContextFromListItem)
  currentProviderModelOptions.value = []
  modelOptions.value = []
  modelOptionsTruncated.value = false
  modelOptionsLoaded.value = false
  modelOptionsRequestId += 1
  modelsLoading.value = false
  resetMappingSourcePoolOptions()
  loadedModelContextFields.clear()
  pendingModelContextFields.clear()
  modelContextPromise = undefined
  modelContextLoading.value = false
  contextError.value = ''
  modelContextError.value = ''
  if (props.accounts.length < 2 || props.accounts.length > 100) {
    contextError.value = '批量编辑一次只能选择 2 到 100 个账户'
    return
  }
  if (props.accounts.some((account) => !canBatchEditAccount(account))) {
    contextError.value = '所选账户包含授权实例或无编辑权限账户，请重新选择'
    return
  }
}

async function ensureModelContext(fields: readonly AccountBatchEditContextField[]): Promise<void> {
  for (const field of fields) {
    if (!loadedModelContextFields.has(field)) pendingModelContextFields.add(field)
  }
  while (pendingModelContextFields.size > 0) {
    if (modelContextPromise) {
      await modelContextPromise
      continue
    }
    const token = loadToken
    const requestedFields = [...pendingModelContextFields]
      .filter((field) => !loadedModelContextFields.has(field))
    pendingModelContextFields.clear()
    if (!requestedFields.length) return
    modelContextLoading.value = true
    modelContextError.value = ''
    const requestPromise = (async () => {
      try {
        const accountIds = props.accounts.map((account) => account.id)
        const details = props.isManagementView
          ? await api.accounts.batchEditContext(accountIds, requestedFields, managementScopeParams.value)
          : await api.myAccounts.batchEditContext(accountIds, requestedFields)
        if (token !== loadToken || !open.value) return
        if (details.length !== props.accounts.length) throw new Error('部分账户详情未能加载')
        const detailsById = new Map(details.map((detail) => [detail.id, detail]))
        const revisionChanged = loadedModelContextFields.size > 0 && accountDetails.value.some((account) => {
          const detail = detailsById.get(account.id)
          return detail && detail.configRevision !== account.configRevision
        })
        if (revisionChanged) {
          for (const field of loadedModelContextFields) pendingModelContextFields.add(field)
          loadedModelContextFields.clear()
          accountDetails.value = accountDetails.value.map(clearAccountModelContext)
        }
        accountDetails.value = accountDetails.value.map((account) => ({
          ...account,
          ...detailsById.get(account.id)
        }))
        for (const field of requestedFields) loadedModelContextFields.add(field)
      } catch (error) {
        if (token !== loadToken || !open.value) return
        console.error(error)
        modelContextError.value = extractApiErrorMessage(error, '获取批量编辑模型配置失败，请重试')
      } finally {
        if (token === loadToken) modelContextLoading.value = false
      }
    })()
    modelContextPromise = requestPromise
    try {
      await requestPromise
    } finally {
      if (modelContextPromise === requestPromise) modelContextPromise = undefined
    }
  }
}

async function loadModelOptions(token: number, keyword = ''): Promise<void> {
  const account = homogeneousAccount.value
  if (!account) return
  const requestId = ++modelOptionsRequestId
  modelsLoading.value = true
  try {
    const selectedAccount = props.accounts.find((item) => item.id === account.id) ?? props.accounts[0]
    const scope = props.isManagementView && selectedAccount
      ? accountOperationScopeParams(selectedAccount, props.scopeParams)
      : undefined
    const selectedIds = [
      ...exactSupportedModelNames(effectiveBatchModels.value),
      ...form.modelMappings.flatMap((mapping) => [mapping.sourceModel, mapping.targetSupportedModel])
    ]
    // 通用中转账户：模型候选取全供应商目录（driverCode 缺省），不按供应商/协议
    // 档案收窄（账户可跨协议族）。
    const genericAccount = account.driverCode === 'generic'
    const models = await loadAccountProviderModelOptionsResource({
      isManagementView: props.isManagementView,
      providerCode: genericAccount ? '' : account.driverCode,
      scopeParams: scope,
      // 批量编辑覆盖六域：模型候选按当前能力域过滤（向量/重排域取 embedding/
      // rerank，媒体域取 video/audio/image_generation，不得把对话模型混入）。
      modes: [...DOMAIN_MODEL_MODES[props.capabilityDomain ?? 'chat']],
      selectedIds,
      keyword
    })
    if (token !== loadToken || requestId !== modelOptionsRequestId || !open.value) return
    currentProviderModelOptions.value = models.data
    modelOptions.value = genericAccount
      ? models.data
      : providerModelsForProtocolProfile(models.data, selectedProtocolProfile.value, props.capabilityDomain)
    // 截断判定与账户编辑表单同口径（T25）：以服务端 hasMore 元数据为准——
    // 非搜索取数（浏览或纯 selectedIds 单批次补拉）都判定，编辑态恒带
    // selectedIds 的取数也能正确提示；带 keyword 的搜索与多批次补拉不改写。
    if (!keyword.trim() && models.hasMore !== undefined) {
      modelOptionsTruncated.value = models.hasMore
    }
    modelOptionsLoaded.value = true
  } finally {
    if (token === loadToken && requestId === modelOptionsRequestId) modelsLoading.value = false
  }
}

function handleSupportedModelOptionsOpen(nextOpen: boolean): void {
  if (nextOpen) void loadModelOptions(loadToken)
}

function handleSupportedModelOptionsSearch(value: string): void {
  scheduleModelOptionsSearch(value)
}

function handleHealthCheckModelOptionsOpen(nextOpen: boolean): void {
  if (nextOpen) void ensureModelContext(modelContextFieldsForEnabledForm())
}

function handleMappingModelOptionsOpen(nextOpen: boolean): void {
  if (!nextOpen) return
  const token = loadToken
  void (async () => {
    await ensureModelContext(modelContextFieldsForEnabledForm())
    if (token === loadToken && open.value && !contextErrorMessage.value) {
      await Promise.all([loadModelOptions(token), loadMappingSourcePool()])
    }
  })()
}

function handleMappingModelOptionsSearch(value: string): void {
  scheduleModelOptionsSearch(value, modelContextFieldsForEnabledForm())
}

function scheduleModelOptionsSearch(
  value: string,
  contextFields: readonly AccountBatchEditContextField[] = []
): void {
  clearModelOptionsSearchTimer()
  const token = loadToken
  modelOptionsSearchTimer = setTimeout(() => {
    modelOptionsSearchTimer = undefined
    void (async () => {
      await ensureModelContext(contextFields)
      if (token === loadToken && open.value && !contextErrorMessage.value) {
        await Promise.all([loadModelOptions(token, value.trim()), loadMappingSourcePool(value.trim())])
      }
    })()
  }, 250)
}

// 映射客户端模型候选池（跨供应商）：只作为左侧输入建议，目录加载失败不阻止保存；
// 下拉展开/搜索时按需加载，selectedIds 携带当前映射行已选的客户端模型。
async function loadMappingSourcePool(keyword = ''): Promise<void> {
  const selectedIds = form.enabled.modelMappings
    ? form.modelMappings
      .flatMap((mapping) => (mapping.sourceModel.trim() ? [mapping.sourceModel.trim()] : []))
    : []
  await loadMappingSourcePoolOptions({
    ...(keyword.trim() ? { keyword: keyword.trim() } : {}),
    selectedIds
  })
}

function clearModelOptionsSearchTimer(): void {
  if (!modelOptionsSearchTimer) return
  clearTimeout(modelOptionsSearchTimer)
  modelOptionsSearchTimer = undefined
}

watch(
  () => modelContextFieldsForEnabledForm(),
  (fields) => {
    if (fields.length) {
      void ensureModelContext(fields)
      return
    }
    modelContextError.value = ''
  }
)

watch(
  () => [form.enabled.serviceTierOverride, form.enabled.reasoningEffortOverride] as const,
  ([serviceTierEnabled, reasoningEffortEnabled], [previousServiceTierEnabled, previousReasoningEffortEnabled]) => {
    if ((serviceTierEnabled && !previousServiceTierEnabled) || (reasoningEffortEnabled && !previousReasoningEffortEnabled)) {
      const token = loadToken
      void (async () => {
        await ensureModelContext(modelContextFieldsForEnabledForm())
        if (token === loadToken && open.value && !contextErrorMessage.value) await loadModelOptions(token)
      })()
    }
  }
)

// 支持协议联动：勾选并修改支持协议后，已勾选的检查协议不在新集合内则清空
// （保存校验兜底报错；提示由 buildAccountBatchEditRequest 给出）。
watch(
  () => [form.enabled.protocols, form.protocols.join('\n')] as const,
  ([protocolsEnabled]) => {
    if (!protocolsEnabled) return
    const normalized = normalizeAccountProtocolFaces(form.protocols)
    if (form.testProtocol && !normalized.includes(form.testProtocol)) form.testProtocol = ''
  }
)

// 手动模式不适用锁死配置与持续恢复探活：勾选态自动取消并禁用整项，避免把禁用
// 控件中的默认值当作显式覆盖提交（设计 §5）。
watch(manualProbeMode, (manual) => {
  if (!manual) return
  form.enabled.lockConfig = false
  form.enabled.temporaryUnavailableContinuousProbeEnabled = false
})

async function save(): Promise<void> {
  if (saveDisabled.value) return
  const token = loadToken
  await ensureModelContext(modelContextFieldsForEnabledForm())
  if (token !== loadToken || !open.value || contextErrorMessage.value) return
  const result = buildAccountBatchEditRequest(accountDetails.value, form, {
    providerProfile: selectedProtocolProfile.value ?? selectedProvider.value,
    capabilityDomain: props.capabilityDomain,
    // 协议覆盖保存校验候选：与支持协议下拉同一份 accountChatProtocolFaceOptions 计算。
    protocolFaceCandidates: protocolFaceOptions.value.map((option) => option.value)
  })
  if (!result.payload) {
    message.warning(result.message ?? '批量编辑配置无效')
    return
  }
  saving.value = true
  try {
    const updated = props.isManagementView
      ? await api.accounts.batchUpdate(result.payload, managementScopeParams.value)
      : await api.myAccounts.batchUpdate(result.payload)
    message.success(`已批量更新 ${accountDetails.value.length} 个账户`)
    open.value = false
    emit('saved', updated)
  } catch (error) {
    console.error(error)
    message.error(extractApiErrorMessage(error, '批量编辑账户失败'))
  } finally {
    saving.value = false
  }
}

function close(): void {
  loadToken += 1
  modelOptionsRequestId += 1
  modelsLoading.value = false
  clearModelOptionsSearchTimer()
  open.value = false
}

onBeforeUnmount(() => {
  loadToken += 1
  modelOptionsRequestId += 1
  clearModelOptionsSearchTimer()
})

function addMapping(): void {
  const option = defaultAccountModelMappingProtocol(mappingContext())
  form.modelMappings.push({
    sourceModel: '',
    sourceMatchMode: 'exact',
    sourceEndpointFamily: option.source,
    targetSupportedModel: '',
    targetEndpointFamily: option.upstream,
    enabled: true
  })
}

function removeMapping(index: number): void {
  form.modelMappings.splice(index, 1)
}

// 修改协议时同时写入 source/target 两个持久化字段（批量没有协议 watcher）。
function handleMappingProtocolChange(mapping: AccountModelMapping): void {
  mapping.targetEndpointFamily = accountModelMappingTargetForSource(mapping.sourceEndpointFamily)
}

function mappingSourceModelOptionsFor(mapping: AccountModelMapping): AccountModelSelectOption[] {
  return accountModelMappingSourceModelOptions({
    sourceEndpointFamily: mapping.sourceEndpointFamily,
    options: mappingSourcePoolSelectOptions.value
  }) as AccountModelSelectOption[]
}

function mappingContext() {
  return {
    providerProfile: selectedProtocolProfile.value ?? homogeneousAccount.value,
    // 端点形态只读上下文：批量原生映射写入先于扩展协议写链，协议字段同批时
    // 仍按账户现有连接能力校验；协议整替换后由后端按最终形态复核（设计 §4.2）。
    supportedEndpointModes: intersectAccountSupportedEndpointModes(accountDetails.value),
    // 五域映射不做声明集目标族能力门（结构门保留，设计 §6.2）。
    capabilityDomain: props.capabilityDomain
  }
}

function intersectAccountModels(accounts: AccountBatchEditContextItem[]): AccountSupportedModelInput[] {
  if (!accounts.length) return []
  const [first, ...rest] = accounts.map((account) => normalizeSupportedModelInputs(account.supportedModels ?? []))
  return rest.reduce((current, models) => intersectSupportedModelInputs(current, models), first)
}

function modelContextFieldsForEnabledForm(): AccountBatchEditContextField[] {
  return accountBatchEditContextFieldsForForm(form, homogeneousAccount.value?.driverCode)
}

function accountBatchEditContextFromListItem(account: AccountListItem): AccountBatchEditContextItem {
  return {
    id: account.id,
    configRevision: Number(account.configRevision),
    driverCode: account.driverCode,
    providerProtocolProfileId: account.providerProtocolProfileId ?? '',
    protocolCode: account.protocolCode ?? '',
    protocolVersion: account.protocolVersion ?? '',
    protocolFamily: account.protocolFamily,
    protocolFace: account.protocolFace,
    // 列表行自带支持协议集合：检查协议未随支持协议覆盖时按各账户现有集合校验。
    protocols: account.protocols,
    // 手动模式判定：未覆盖后台自动探测时看目标现状。
    backgroundProbeEnabled: account.backgroundProbeEnabled
  }
}

function clearAccountModelContext(account: AccountBatchEditContextItem): AccountBatchEditContextItem {
  const {
    supportedModels: _supportedModels,
    modelMappings: _modelMappings,
    supportedEndpointModes: _supportedEndpointModes,
    ...identity
  } = account
  return identity
}

</script>

<style scoped>
.batch-edit-modal {
  display: flex;
  min-width: 0;
  flex-direction: column;
  gap: 16px;
}

.batch-edit-summary {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 20px;
  padding: 2px 0 12px;
  border-bottom: 1px solid var(--juhe-border);
}

.batch-edit-summary-main {
  display: flex;
  min-width: 0;
  flex-direction: column;
  gap: 3px;
}

.batch-edit-summary-main span,
.batch-edit-summary-hint {
  color: var(--juhe-muted);
  font-size: 12px;
}

.batch-edit-summary-main span {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.batch-edit-summary-hint {
  flex-shrink: 0;
}

.batch-edit-section {
  max-height: min(62vh, 660px);
  overflow-x: hidden;
  overflow-y: auto;
  padding-right: 8px;
}

.batch-edit-two-columns {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 24px;
}

.batch-edit-two-columns :deep(.batch-edit-field) {
  grid-template-columns: minmax(138px, 170px) minmax(0, 1fr);
}

.batch-edit-section :deep(.ant-select),
.batch-edit-section :deep(.ant-picker),
.batch-edit-section :deep(.ant-input-number) {
  width: 100%;
}

.model-config-alert {
  margin-bottom: 12px;
}

.endpoint-mode-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 16px;
}

.mapping-list {
  display: grid;
  gap: 8px;
}

.mapping-item {
  display: grid;
  gap: 4px;
  min-width: 0;
  padding: 8px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
}

.mapping-row {
  display: grid;
  grid-template-columns: 150px minmax(130px, 1fr) 18px minmax(130px, 1fr) 36px 32px;
  gap: 8px;
  align-items: center;
  min-width: 0;
}

.mapping-preview {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  color: var(--juhe-muted);
  font-size: 12px;
}

/* 账户锁死配置（批量）：死期 / 重试间隔 inline 两列，与 .batch-edit-two-columns 同思路。 */
.batch-edit-lock-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 24px;
}

.batch-edit-lock-field {
  display: grid;
  gap: 4px;
  min-width: 0;
}

.batch-edit-lock-field-name {
  color: var(--juhe-muted);
  font-size: 12px;
}


.mapping-arrow {
  color: var(--juhe-muted);
}

.batch-edit-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding-top: 14px;
  border-top: 1px solid var(--juhe-border);
  color: var(--juhe-muted);
  font-size: 13px;
}

@media (max-width: 900px) {
  .batch-edit-two-columns {
    grid-template-columns: 1fr;
  }

  .batch-edit-lock-fields {
    grid-template-columns: 1fr;
  }

  .mapping-row {
    grid-template-columns: minmax(120px, 1fr) minmax(120px, 1fr) 24px;
  }

  .mapping-arrow {
    display: none;
  }
}

@media (max-width: 640px) {
  .batch-edit-summary,
  .batch-edit-footer {
    flex-direction: column;
    align-items: stretch;
  }

  .endpoint-mode-grid {
    grid-template-columns: 1fr;
  }
}
</style>
