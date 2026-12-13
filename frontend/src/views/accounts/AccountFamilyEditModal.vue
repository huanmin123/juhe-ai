<template>
  <a-modal
    :open="open"
    :width="860"
    :confirm-loading="saving"
    :ok-button-props="{ disabled: saveDisabled }"
    :focus-trigger-after-close="false"
    transition-name=""
    mask-transition-name=""
    ok-text="保存父账户"
    cancel-text="取消"
    @ok="submit"
    @cancel="$emit('close')"
  >
    <!-- 标题栏与账户编辑同形：静态标题 + 行内名称 + 协议徽章；父行状态是聚合结果，不提供状态切换。 -->
    <template #title>
      <div class="modal-title-bar">
        <span class="modal-title-static">{{ batchMode ? `批量编辑父账户（${batchCount} 个）` : '编辑父账户' }}</span>
        <a-input
          v-if="!batchMode"
          v-model:value="form.name"
          class="modal-title-name"
          :maxlength="128"
          placeholder="账户名称"
        />
        <span class="modal-title-chip">{{ protocolBadgeText }}</span>
      </div>
    </template>
    <a-form layout="vertical" class="family-edit-form">
      <div class="form-scroll">
        <div class="bench-section-label">
          <span class="bench-section-name">常用配置</span>
          <span class="bench-section-hint">保存后同步到全部子账户</span>
          <span class="bench-section-line" />
        </div>

        <section id="acct-sec-credential" class="form-part">
          <a-form-item v-if="!batchMode" label="Base URL" required>
            <a-input v-model:value="form.baseUrl" placeholder="https://api.example.com/v1" />
          </a-form-item>

          <template v-if="hasMembers">
            <a-form-item required>
              <template #label>
                <div class="supported-models-label" @click.prevent>
                  <span>支持模型</span>
                  <a-tooltip title="声明这个 Base URL 实际支持的上游模型，可输入精确模型名或末尾单星前缀通配（如 gpt-4*）；必须至少保留一个精确模型作为检查模型锚点。">
                    <QuestionCircleOutlined class="supported-models-help" />
                  </a-tooltip>
                </div>
              </template>
              <AccountSupportedModelsSelect
                v-model="sharedForm.supportedModels"
                :options="modelOptions"
                :loading="modelsLoading"
                :models-truncated="modelsTruncated"
                placeholder="选择或输入上游模型，支持末尾 * 前缀通配（如 gpt-4*）"
                @dropdown-visible-change="handleModelsOpen"
                @search="handleModelsSearch"
              />
              <div
                v-if="modelsSettled && !modelsLoading && modelOptions.length === 0"
                class="family-field-empty-hint"
              >
                当前暂无可用目录模型，可直接输入上游模型名，支持末尾 * 前缀通配（如 gpt-4*）
              </div>
            </a-form-item>
            <!-- 协议字段按能力域分支（设计 §7.1/§13.4）：chat 域保持现状；五域协议
                 由父表连接身份唯一决定，不渲染协议选择（避免“暂无可用协议”假下拉），
                 检查模型独占一行。 -->
            <AccountProtocolField
              v-if="isChatDomain"
              :form="sharedForm"
              :face-options="faceOptions"
              @update-protocols="updateProtocols"
            />
            <div v-if="isChatDomain" class="health-check-config-grid">
              <AccountHealthCheckModelField
                :form="sharedForm"
                :model-options="modelOptions"
                :models-loading="modelsLoading"
              />
              <AccountCheckProtocolField
                :form="sharedForm"
                :face-options="faceOptions"
                @update-test-protocol="updateTestProtocol"
              />
            </div>
            <AccountHealthCheckModelField
              v-else
              :form="sharedForm"
              :model-options="modelOptions"
              :models-loading="modelsLoading"
            />
            <AccountProxyField
              :authorized-editing="false"
              :form="sharedForm"
              :proxy-options="proxyOptions"
              :proxy-pools="proxyPools"
              :proxy-options-loading="proxyOptionsLoading"
              @proxy-options-dropdown="handleProxyOptionsDropdown"
              @proxy-options-search="handleProxyOptionsSearch"
            />
          </template>

          <a-form-item v-if="!batchMode" label="加入分组" required>
            <a-select
              v-model:value="form.groupId"
              :options="groupOptions"
              placeholder="选择分组"
              show-search
              option-filter-prop="label"
              @dropdown="emit('group-options-dropdown', $event)"
            />
          </a-form-item>
          <a-form-item v-if="hasMembers" label="账户标签">
            <AccountTagSelect
              v-model:value="sharedForm.tags"
              :deleting-tag-id="deletingTagId"
              :loading="tagOptionsLoading"
              :options="tagOptions"
              @delete="deleteAccountTag"
              @dropdown-visible-change="handleTagOptionsDropdown"
            />
          </a-form-item>
        </section>

        <div class="bench-section-label">
          <span class="bench-section-name">高级配置</span>
          <span class="bench-section-hint">折叠头部直接显示当前值摘要</span>
          <span class="bench-section-line" />
        </div>
        <div class="bench-cards">
          <AccountAdvancedCard
            :open="activeKeys.includes('dispatch')"
            name="调度参数"
            :summary="dispatchCardSummary"
            :count="dispatchCardCount"
            :icon="SlidersOutlined"
            @toggle="toggleCard('dispatch')"
          >
            <div class="bench-dispatch-grid">
              <a-form-item label="优先级" tooltip="分组内账号排序使用小值优先；0 会排在 1 前面。父账户这里是族档位，只影响整族排序。">
                <a-input-number v-model:value="form.familyTier" :min="0" :precision="0" style="width: 100%" />
              </a-form-item>
              <a-form-item label="特权" tooltip="族级特权作用于整族：整族超级优先让整族优先于普通族与独立账户；整族降级备用让整族只在其他账户都不可用后尝试。子账户自己的特权只在族内同级排序。">
                <a-select v-model:value="form.familyPrivilege" style="width: 100%">
                  <a-select-option value="normal">无</a-select-option>
                  <a-select-option value="super_priority">整族超级优先</a-select-option>
                  <a-select-option value="fallback">整族降级备用</a-select-option>
                </a-select>
              </a-form-item>
              <a-form-item v-if="batchMode" label="族级锁死" tooltip="开启后请求只在该族子账户之间切换；族内无可用子账户时失败闭合，不跨族。">
                <a-switch v-model:checked="form.lockEnabled" />
              </a-form-item>
            </div>
          </AccountAdvancedCard>

          <AccountAdvancedCard
            v-if="hasMembers"
            :open="activeKeys.includes('strategy')"
            name="策略与模型"
            :summary="strategyCardSummary"
            :count="strategyCardCount"
            :icon="SwapOutlined"
            @toggle="toggleCard('strategy')"
          >
            <div class="advanced-section-stack">
              <AccountGptRequestOverridesSection
                v-if="!isMediaDomain"
                :form="sharedForm"
                :model-options="modelOptions"
                :models-loading="modelsLoading"
                :protocol-code="selectedProtocolProfile?.protocolCode"
              />
              <AccountStrategySection
                :form="sharedForm"
                :is-management-view="isManagementView"
                :mapping-source-model-options="mappingSourceModelOptions"
                :mapping-upstream-model-options="mappingUpstreamModelOptions"
                :selected-protocol-profile="selectedProtocolProfile"
                :authorized-editing="false"
                @mapping-source-model-options-open="handleMappingSourceModelOptionsOpen"
                @mapping-source-model-options-search="handleMappingSourceModelOptionsSearch"
              />
            </div>
          </AccountAdvancedCard>

          <AccountAdvancedCard
            v-if="hasMembers"
            :open="activeKeys.includes('probe')"
            name="稳定性与锁死"
            :summary="probeCardSummary"
            :count="probeCardCount"
            :icon="HeartOutlined"
            @toggle="toggleCard('probe')"
          >
            <AccountFamilyProbeSection
              v-model:background-probe-enabled="sharedForm.backgroundProbeEnabled"
              v-model:continuous-probe-enabled="sharedForm.temporaryUnavailableContinuousProbeEnabled"
              :show-continuous-probe="!isMediaDomain"
            />
          </AccountAdvancedCard>

          <AccountAdvancedCard
            v-if="!batchMode"
            :open="activeKeys.includes('balance')"
            name="余额与到期"
            :summary="balanceCardSummary"
            :count="balanceCardCount"
            :icon="WalletOutlined"
            @toggle="toggleCard('balance')"
          >
            <section class="form-section">
              <a-form-item label="账户到期时间" tooltip="不填表示不按到期时间限制；填写后，超过这个时间账号将不再参与调度。">
                <a-date-picker
                  v-model:value="form.accountExpiresAt"
                  show-time
                  allow-clear
                  style="width: 100%"
                  placeholder="长期有效"
                />
              </a-form-item>
            </section>
          </AccountAdvancedCard>

          <AccountAdvancedCard
            v-if="hasMembers"
            :open="activeKeys.includes('schedule')"
            name="时间计划"
            :summary="scheduleCardSummary"
            :count="scheduleCardCount"
            :icon="ScheduleOutlined"
            @toggle="toggleCard('schedule')"
          >
            <AccountAvailabilityScheduleSection :form="sharedForm" />
          </AccountAdvancedCard>

          <AccountAdvancedCard
            v-if="hasMembers"
            :open="activeKeys.includes('policy')"
            name="错误与响应规则"
            :summary="policyCardSummary"
            :count="policyCardCount"
            :icon="FlagOutlined"
            tone="warn"
            @toggle="toggleCard('policy')"
          >
            <div class="advanced-section-stack">
              <AccountErrorPolicyCard
                v-model:rules="errorPolicyRules"
                v-model:error-handling-rule-overrides="sharedForm.errorHandlingRuleOverrides"
                :inherited-error-policy-rules="inheritedErrorPolicyRules"
              />
              <AccountResponseInspectionPolicyCard v-model:rules="responseInspectionRules" />
            </div>
          </AccountAdvancedCard>
        </div>
        <div v-if="!hasMembers" class="family-edit-empty">暂无子账户，共享配置不可编辑</div>
      </div>
    </a-form>
  </a-modal>
</template>

<script setup lang="ts">
import dayjs, { type Dayjs } from 'dayjs'
import {
  FlagOutlined,
  HeartOutlined,
  QuestionCircleOutlined,
  ScheduleOutlined,
  SlidersOutlined,
  SwapOutlined,
  WalletOutlined
} from '@ant-design/icons-vue'
import { Modal } from 'ant-design-vue'
import { computed, h, reactive, ref, watch } from 'vue'

import { message } from '@/lib/antd'
import { formatDateTime } from '@/shared/formatters'
import type {
  AccountFamilyBatchUpdatePayload,
  AccountFamilyDetail,
  AccountFamilyUpdatePayload,
  ProviderDefinition
} from '@/types/domain'
import AccountAvailabilityScheduleSection from './AccountAvailabilityScheduleSection.vue'
import AccountAdvancedCard from './AccountAdvancedCard.vue'
import AccountCheckProtocolField from './AccountCheckProtocolField.vue'
import AccountErrorPolicyCard from './AccountErrorPolicyCard.vue'
import AccountFamilyProbeSection from './AccountFamilyProbeSection.vue'
import AccountGptRequestOverridesSection from './AccountGptRequestOverridesSection.vue'
import AccountHealthCheckModelField from './AccountHealthCheckModelField.vue'
import AccountProtocolField from './AccountProtocolField.vue'
import AccountProxyField from './AccountProxyField.vue'
import AccountResponseInspectionPolicyCard from './AccountResponseInspectionPolicyCard.vue'
import AccountStrategySection from './AccountStrategySection.vue'
import AccountSupportedModelsSelect from './AccountSupportedModelsSelect.vue'
import AccountTagSelect from './AccountTagSelect.vue'
import { validateOpenAICompatibleBaseUrl } from './accountBaseUrlValidation'
import {
  accountFamilySaveConfirmations,
  accountFamilySharedConfigChangedFields,
  accountFamilySharedConfigEquals,
  buildAccountFamilySharedConfig
} from './accountFamilySharedConfig'
import { accountFamilyBatchFamilyFieldUpdates } from './accountFamilyBatchPayload'
import { capabilityDomainIsMedia } from './accountCapabilityDomains'
import { accountIdentityProtocolText } from './accountProtocolFaces'
import { normalizeSupportedModelInputs } from './accountSupportedModels'
import type { SelectOption } from './accountDerivedState'
import { useAccountFamilyEdit } from './useAccountFamilyEdit'

type FamilyPrivilege = 'normal' | 'super_priority' | 'fallback'
type FamilyCardKey = 'dispatch' | 'strategy' | 'probe' | 'balance' | 'schedule' | 'policy'

interface FamilyEditForm {
  name: string
  baseUrl: string
  groupId?: string
  accountExpiresAt: Dayjs | null
  familyTier: number | null
  familyPrivilege: FamilyPrivilege
  lockEnabled: boolean
}

const props = defineProps<{
  open: boolean
  family?: AccountFamilyDetail
  groupOptions: SelectOption[]
  /** connector-options 投影装配后的供应商清单：按父层连接身份解析协议候选与模型目录。 */
  providers: ProviderDefinition[]
  isManagementView: boolean
  systemAccountId?: string
  /** 批量模式：>0 时标题显示父账户数，隐藏名称/Base URL/分组/到期，保存走族级批量端点。 */
  batchCount?: number
  /** 保存进行中：父页面异步提交，弹窗按钮保持 loading 并禁止重复提交。 */
  saving?: boolean
}>()

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'save', payload: AccountFamilyUpdatePayload, groupName?: string): void
  (event: 'batch-save', updates: AccountFamilyBatchUpdatePayload['updates']): void
  (event: 'group-options-dropdown', open: boolean): void
}>()

const batchMode = computed(() => (props.batchCount ?? 0) > 0)
const batchCount = computed(() => props.batchCount ?? 0)
const family = computed(() => props.family)
const {
  capabilityDomain,
  deleteAccountTag,
  deletingTagId,
  errorPolicyRules,
  faceOptions,
  handleMappingSourceModelOptionsOpen,
  handleMappingSourceModelOptionsSearch,
  handleModelsOpen,
  handleModelsSearch,
  handleProxyOptionsDropdown,
  handleProxyOptionsSearch,
  handleTagOptionsDropdown,
  inheritedErrorPolicyRules,
  mappingSourceModelOptions,
  modelOptions,
  modelsLoading,
  modelsSettled,
  modelsTruncated,
  proxyOptions,
  proxyOptionsLoading,
  proxyPools,
  responseInspectionRules,
  selectedProtocolProfile,
  sharedForm,
  tagOptions,
  tagOptionsLoading,
  updateProtocols,
  updateTestProtocol
} = useAccountFamilyEdit({
  family,
  isManagementView: computed(() => props.isManagementView),
  open: computed(() => props.open),
  providers: computed(() => props.providers),
  scopeParams: computed(() => (props.systemAccountId ? { systemAccountId: props.systemAccountId } : undefined))
})

const form = reactive<FamilyEditForm>({
  name: '',
  baseUrl: '',
  groupId: undefined,
  accountExpiresAt: null,
  familyTier: 0,
  familyPrivilege: 'normal',
  lockEnabled: false
})

// 共享配置默认全部收起：卡头摘要已显示当前值，与账户编辑「高级配置」一致。
const activeKeys = ref<FamilyCardKey[]>([])

function toggleCard(key: FamilyCardKey): void {
  const index = activeKeys.value.indexOf(key)
  if (index >= 0) activeKeys.value.splice(index, 1)
  else activeKeys.value.push(key)
}

const memberCount = computed(() => family.value?.memberCount ?? 0)
const hasMembers = computed(() => memberCount.value > 0)
// 后端对无成员父账户的 PATCH 一律 400（空父容器不是正常状态）；普通模式
// 与后端对齐禁用保存，批量模式不受单个父行成员数影响。
const saveDisabled = computed(() => Boolean(props.saving) || (!batchMode.value && !hasMembers.value))
// chat 域渲染协议选择；五域协议由父表连接身份唯一决定，不渲染。
const isChatDomain = computed(() => capabilityDomain.value === 'chat')
// 媒体域不展示持续恢复探活与上游请求覆盖（与普通账户编辑同口径，设计 §0）。
const isMediaDomain = computed(() => capabilityDomainIsMedia(capabilityDomain.value))

// 标题栏协议徽章：父层按父表连接身份解析，与账户编辑同形。
const protocolBadgeText = computed(() => accountIdentityProtocolText({
  protocolFace: sharedForm.protocolFace,
  capabilityDomain: sharedForm.capabilityDomain
}))

const dispatchCardSummary = computed(() =>
  `优先级 ${form.familyTier ?? 0} · ${familyPrivilegeText()}`)
const dispatchCardCount = computed(() => [
  form.familyTier !== 0,
  form.familyPrivilege !== 'normal'
].filter(Boolean).length)

// 映射右侧 = 父层最终支持项（含手填未保存项）：只作候选，资格由保存校验兜底。
const mappingUpstreamModelOptions = computed<SelectOption[]>(() => (
  normalizeSupportedModelInputs(sharedForm.supportedModels).map((item) => ({
    label: item.model,
    value: item.model
  }))
))

const strategyCardSummary = computed(() => {
  const parts = [`别名 ${sharedForm.modelMappings.length} 条`]
  if (sharedForm.serviceTierOverride || sharedForm.reasoningEffortOverride) parts.push('请求覆盖')
  return parts.join(' · ')
})
const strategyCardCount = computed(() => (
  sharedForm.modelMappings.length
  + (sharedForm.serviceTierOverride || sharedForm.reasoningEffortOverride ? 1 : 0)
))

function familyPrivilegeText(): string {
  if (form.familyPrivilege === 'super_priority') return '整族超级优先'
  if (form.familyPrivilege === 'fallback') return '整族降级备用'
  return '非特权'
}

const manualProbeMode = computed(() => sharedForm.backgroundProbeEnabled === false)
const probeCardSummary = computed(() => {
  // 媒体域不展示持续恢复探活，摘要不引用该字段（与普通账户编辑的字段可见性对齐）。
  if (isMediaDomain.value) return manualProbeMode.value ? '手动模式' : '自动探测开启'
  const probe = sharedForm.temporaryUnavailableContinuousProbeEnabled ? '开' : '关'
  return manualProbeMode.value ? `手动模式 · 探活${probe}` : `探活${probe}`
})
const probeCardCount = computed(() => [
  manualProbeMode.value,
  !isMediaDomain.value && sharedForm.temporaryUnavailableContinuousProbeEnabled === false
].filter(Boolean).length)

const balanceCardSummary = computed(() => {
  const expiresAt = form.accountExpiresAt
  // 到期用 toISOString 命中 serverDateTimePattern；空格分隔的本地格式会被 parseStrictServerDateTime 拒绝。
  return expiresAt ? `到期 ${formatDateTime(expiresAt.toDate().toISOString())}` : '未设置到期'
})
const balanceCardCount = computed(() => (form.accountExpiresAt ? 1 : 0))

const scheduleCardSummary = computed(() => (
  sharedForm.availabilitySchedule.enabled
    ? `已启用 ${sharedForm.availabilitySchedule.windows.length} 个时段 · 时段外仅暂停调度`
    : '未启用'
))
const scheduleCardCount = computed(() => (sharedForm.availabilitySchedule.enabled ? 1 : 0))

const policyCardSummary = computed(() =>
  `错误 ${errorPolicyRules.value.length} 条 · 响应 ${responseInspectionRules.value.length} 条`)
const policyCardCount = computed(() => errorPolicyRules.value.length + responseInspectionRules.value.length)

// 只在打开或换到另一个族时回填基线：编辑期间详情对象被同值重建不得覆盖用户输入。
watch(
  [() => props.open, () => props.family?.id],
  ([open]) => {
    if (!open) return
    const next = family.value
    if (!next) return
    form.name = next.name
    form.baseUrl = next.baseUrl
    form.groupId = next.groupId
    form.accountExpiresAt = next.accountExpiresAt ? dayjs(next.accountExpiresAt) : null
    form.familyTier = next.familyTier
    form.familyPrivilege = next.superPriorityEnabled
      ? 'super_priority'
      : next.fallbackEnabled ? 'fallback' : 'normal'
    form.lockEnabled = next.lockEnabled
    activeKeys.value = []
  },
  { immediate: true }
)

function submit(): void {
  const current = family.value
  if (!current) return
  const familyTier = form.familyTier
  if (familyTier === null || !Number.isInteger(familyTier) || familyTier < 0) {
    message.warning('优先级必须是大于等于 0 的整数')
    return
  }
  if (batchMode.value) {
    // 批量模式：共享配置与选中第一个父账户比较，只提交实际变化的字段；服务端
    // 按字段 merge 到每个父账户自己的 canonical，未改字段保留各族现值。
    let shared: AccountFamilyBatchUpdatePayload['updates']['shared']
    if (hasMembers.value) {
      const built = buildAccountFamilySharedConfig(sharedForm, {
        errorPolicyRules: errorPolicyRules.value,
        responseInspectionRules: responseInspectionRules.value
      }, { providerProfile: selectedProtocolProfile.value })
      if ('error' in built) {
        message.warning(built.error)
        activeKeys.value = ['strategy', 'schedule', 'policy']
        return
      }
      if (!accountFamilySharedConfigEquals(current.shared, built.value)) {
        // 只提交实际变化的字段：键序/可选键缺省按与整包比较相同的归一化口径判断，
        // 避免“只改族档位”却把第一个父账户的规则整包推给其他父账户。
        const changedFields = accountFamilySharedConfigChangedFields(current.shared, built.value)
        if (changedFields.length) {
          shared = Object.fromEntries(
            changedFields.map((key) => [key, built.value[key]])
          ) as AccountFamilyBatchUpdatePayload['updates']['shared']
        }
      }
    }
    const updates: AccountFamilyBatchUpdatePayload['updates'] = {
      // 复审 B1：弹窗以第一个父账户回填基线，只提交相对基线实际变化的族级
      // 字段，不能把第一个父账户的档位/特权/锁死静默覆盖到其他父账户。
      ...accountFamilyBatchFamilyFieldUpdates({
        familyTier: current.familyTier,
        superPriorityEnabled: Boolean(current.superPriorityEnabled),
        fallbackEnabled: Boolean(current.fallbackEnabled),
        lockEnabled: Boolean(current.lockEnabled)
      }, {
        familyTier,
        superPriorityEnabled: form.familyPrivilege === 'super_priority',
        fallbackEnabled: form.familyPrivilege === 'fallback',
        lockEnabled: form.lockEnabled
      }),
      ...(shared ? { shared } : {})
    }
    if (Object.keys(updates).length === 0) {
      message.info('没有需要保存的变更')
      return
    }
    Modal.confirm({
      title: `批量编辑 ${batchCount.value} 个父账户？`,
      content: '族级字段和实际变化的共享配置会按父账户分别提交；单个父账户失败或版本冲突会进入跳过汇总，不影响其他父账户。',
      okText: '继续保存',
      cancelText: '取消',
      onOk: () => emit('batch-save', updates)
    })
    return
  }
  if (!form.name.trim()) {
    message.warning('请填写账户名称')
    return
  }
  if (!form.groupId) {
    message.warning('请选择加入分组')
    return
  }
  const baseUrlValidation = validateOpenAICompatibleBaseUrl(form.baseUrl)
  if (baseUrlValidation) {
    message.warning(baseUrlValidation)
    return
  }
  let shared: AccountFamilyUpdatePayload['shared']
  if (hasMembers.value) {
    const built = buildAccountFamilySharedConfig(sharedForm, {
      errorPolicyRules: errorPolicyRules.value,
      responseInspectionRules: responseInspectionRules.value
    }, { providerProfile: selectedProtocolProfile.value })
    if ('error' in built) {
      message.warning(built.error)
      // 校验失败的字段在折叠卡里：展开可能出错的卡片，让用户看到问题所在。
      activeKeys.value = ['strategy', 'schedule', 'policy']
      return
    }
    // 共享配置没有变化时不带 shared，避免无意义地重写全部子账户。
    if (!accountFamilySharedConfigEquals(current.shared, built.value)) shared = built.value
  }
  const payload: AccountFamilyUpdatePayload = {
    expectedConfigRevision: current.configRevision,
    name: form.name.trim(),
    baseUrl: form.baseUrl.trim(),
    groupId: form.groupId,
    accountExpiresAt: form.accountExpiresAt ? form.accountExpiresAt.toISOString() : null,
    familyTier,
    superPriorityEnabled: form.familyPrivilege === 'super_priority',
    fallbackEnabled: form.familyPrivilege === 'fallback',
    ...(shared ? { shared } : {})
  }
  const groupName = props.groupOptions.find((option) => option.value === form.groupId)?.label
  const confirmations = accountFamilySaveConfirmations(current, payload)
  if (!confirmations.length) {
    emit('save', payload, groupName)
    return
  }
  Modal.confirm({
    title: confirmations.length === 1 ? confirmations[0].title : '保存父账户？',
    content: confirmations.length === 1
      ? confirmations[0].content
      : h('div', confirmations.map((item) => h('p', { key: item.title }, [
        h('strong', item.title),
        h('br'),
        item.content
      ]))),
    okText: '继续保存',
    cancelText: '取消',
    onOk: () => emit('save', payload, groupName)
  })
}
</script>

<style scoped>
.family-edit-form,
.family-edit-form :deep(.ant-form-item),
.family-edit-form :deep(.ant-form-item-control),
.family-edit-form :deep(.ant-form-item-control-input),
.family-edit-form :deep(.ant-form-item-control-input-content) {
  min-width: 0;
  max-width: 100%;
}

/* 桌面端内容区滚动、标题与保存按钮固定；口径同账户编辑弹窗。 */
.form-scroll {
  min-width: 0;
  max-height: calc(100vh - 340px);
  overflow-y: auto;
  padding-right: 4px;
}

/* ---- 标题栏：静态标题 + 行内名称 + 协议徽章（与账户编辑同形） ---- */
.modal-title-bar {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  margin-right: 24px;
}

.modal-title-static {
  flex: 0 0 auto;
  font-size: 15px;
  font-weight: 700;
  color: var(--juhe-muted);
}

.modal-title-name {
  flex: 1 1 180px;
  min-width: 140px;
  max-width: 340px;
}

.modal-title-name :deep(.ant-input) {
  border-color: transparent;
  background: transparent;
  font-size: 16px;
  font-weight: 600;
  padding: 2px 8px;
}

.modal-title-name :deep(.ant-input:hover) {
  border-color: var(--juhe-border-strong);
}

.modal-title-name :deep(.ant-input:focus) {
  border-color: var(--juhe-accent-mid);
  background: var(--juhe-surface);
}

.modal-title-chip {
  display: inline-flex;
  align-items: center;
  flex: 0 0 auto;
  max-width: 260px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  padding: 3px 10px;
  border-radius: 999px;
  background: var(--juhe-primary-grad);
  color: var(--juhe-fg-invert);
  font-size: 12px;
  font-weight: 600;
}

/* ---- 常用配置：与账户编辑同一套字段与顺序 ---- */
.health-check-config-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}

.supported-models-label {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.supported-models-help {
  color: rgba(0, 0, 0, 0.45);
  cursor: help;
}

.form-section {
  min-width: 0;
  padding: 0;
  border-bottom: 0;
  background: transparent;
}

/* 小节标签与折叠卡容器（样式同账户编辑弹窗的「高级配置」）。 */
.bench-section-label {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 20px 2px 10px;
  color: var(--juhe-muted);
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.06em;
}

.bench-section-label:first-child {
  margin-top: 0;
}

.bench-section-hint {
  color: var(--juhe-faint);
  font-size: 11px;
  font-weight: 400;
  letter-spacing: 0;
}

.bench-section-line {
  flex: 1 1 0;
  height: 1px;
  background: var(--juhe-border);
}

.bench-cards {
  display: grid;
  gap: 10px;
  min-width: 0;
}

.bench-dispatch-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
  min-width: 0;
}

.advanced-section-stack {
  display: grid;
  gap: 12px;
  min-width: 0;
}

.advanced-section-stack :deep(.error-policy-collapse),
.advanced-section-stack :deep(.response-policy-collapse) {
  overflow: hidden;
  padding: 0;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface);
}

.family-field-empty-hint {
  margin-top: 6px;
  color: var(--juhe-faint);
  font-size: 12px;
  line-height: 1.5;
}

.family-edit-empty {
  margin: 20px 2px 4px;
  color: var(--juhe-muted);
  font-size: 12px;
}

@media (max-width: 640px) {
  .form-scroll {
    max-height: none;
    overflow: visible;
  }

  .health-check-config-grid,
  .bench-dispatch-grid {
    grid-template-columns: minmax(0, 1fr);
  }

  .modal-title-bar {
    flex-wrap: wrap;
    row-gap: 8px;
  }
}
</style>
