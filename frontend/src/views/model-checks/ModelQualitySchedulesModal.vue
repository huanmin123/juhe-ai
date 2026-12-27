<template>
  <a-modal
    :open="open"
    width="960px"
    wrap-class-name="model-quality-schedule-modal-wrap"
    :footer="null"
    :closable="!saving"
    :mask-closable="!saving"
    :keyboard="!saving"
    @update:open="emit('update:open', $event)"
  >
    <template #title>
      <div class="schedule-modal-title">
        <span>定时检查</span>
        <small>自动验证账户模型质量，并按规则处理不达标结果</small>
      </div>
    </template>

    <div class="schedule-modal-content">
      <a-form ref="scheduleFormRef" :model="form" :disabled="saving" class="schedule-form" layout="vertical" @finish="save">
        <section ref="scheduleEditorRef" class="schedule-editor" :inert="saving || undefined">
          <header class="schedule-editor-head">
            <div>
              <h3>{{ form.expectedRevision ? '编辑检查计划' : '创建检查计划' }}</h3>
              <p v-if="accountLevel">账户级计划，处罚影响整个账户。暂停或删除计划不会解除已有处罚。</p>
              <p v-else>每个模型和协议组合单独建一条计划，检测配置和处理规则彼此独立。</p>
            </div>
            <a-tag :color="accountLevel ? 'orange' : 'blue'">{{ accountLevel ? '账户级' : '模型级' }}</a-tag>
          </header>

          <div class="schedule-form-section">
            <div class="schedule-section-label">检查对象</div>
            <div class="schedule-target-grid">
              <a-form-item label="检查账户" name="accountId" :rules="[{ required: true, message: '请选择检查账户' }]">
                <a-select
                  v-model:value="form.accountId"
                  :disabled="!!editing || saving"
                  show-search
                  allow-clear
                  :filter-option="false"
                  :loading="accountOptionsLoading"
                  :options="effectiveAccountOptions"
                  placeholder="输入账户名称搜索"
                  @change="handleAccountChange"
                  @dropdown-visible-change="emit('account-dropdown-visible-change', $event, form.accountId)"
                  @search="emit('account-search', $event, form.accountId)"
                />
              </a-form-item>
              <a-form-item label="检查协议" name="protocol" :rules="editing ? [] : [{ required: true, message: '请选择检查协议' }]">
                <a-select
                  v-model:value="form.protocol"
                  :disabled="!form.accountId || !!editing || saving"
                  :loading="accountOptionsLoading"
                  :options="protocolOptions"
                  :placeholder="form.accountId ? '请选择协议' : '请先选择检查账户'"
                  @dropdown-visible-change="emit('model-dropdown-visible-change', $event, form.accountId)"
                />
              </a-form-item>
              <a-form-item v-if="editing" label="检查模型" name="model" :rules="[{ required: true, message: '请选择检查模型' }]">
                <a-select
                  v-model:value="form.model"
                  :disabled="!accountLevel || saving"
                  :loading="accountOptionsLoading"
                  :options="selectedModelOptions"
                  placeholder="请选择模型"
                  @dropdown-visible-change="emit('model-dropdown-visible-change', $event, form.accountId)"
                />
              </a-form-item>
              <a-form-item v-else label="检查模型" name="models" :rules="[{ type: 'array', required: true, message: '请选择检查模型' }]">
                <a-select
                  v-model:value="form.models"
                  mode="multiple"
                  :max-tag-count="1"
                  allow-clear
                  :disabled="!form.accountId.trim()"
                  :loading="accountOptionsLoading"
                  :options="selectedModelOptions"
                  :placeholder="form.accountId ? '可选择多个模型' : '请先选择检查账户'"
                  @dropdown-visible-change="emit('model-dropdown-visible-change', $event, form.accountId)"
                />
              </a-form-item>
              <div v-if="!editing && targets.length" class="schedule-target-note">
                <span v-if="newTargets.length">
                  将创建 {{ newTargets.length }} 条计划，每个模型独立调用 {{ protocolLabel(form.protocol) }}，执行辅助检查和所选题库。
                  {{ frequencyPreview }}
                </span>
                <div v-for="item in existingTargets" :key="item.id">
                  {{ item.model }} 已有{{ item.scope === 'model' ? '模型级' : '账户级' }}计划，将跳过。
                  <a-button type="link" size="small" @click="edit(item)">编辑已有计划</a-button>
                </div>
              </div>
            </div>
          </div>

          <div class="schedule-form-section">
            <div class="schedule-section-label">运行规则</div>
            <div class="schedule-rule-grid">
              <a-form-item name="activeIntervalMinutes" :rules="activeIntervalRules">
                <template #label>
                  <span class="schedule-label-with-help">
                    活跃间隔
                    <a-tooltip :title="accountLevel ? '账户近期有真实网关流量时使用的检查间隔。' : '该模型近期有真实网关流量或不达标待确认时使用的检查间隔。'">
                      <QuestionCircleOutlined class="schedule-label-help-icon" aria-label="活跃间隔说明" />
                    </a-tooltip>
                  </span>
                </template>
                <a-input-number v-model:value="form.activeIntervalMinutes" :min="5" :max="10080" :precision="0" addon-after="分钟" />
              </a-form-item>
              <a-form-item name="idleIntervalMinutes" :rules="idleIntervalRules">
                <template #label>
                  <span class="schedule-label-with-help">
                    空闲间隔
                    <a-tooltip title="其余时间使用的检查间隔，不能小于活跃间隔。">
                      <QuestionCircleOutlined class="schedule-label-help-icon" aria-label="空闲间隔说明" />
                    </a-tooltip>
                  </span>
                </template>
                <a-input-number v-model:value="form.idleIntervalMinutes" :min="5" :max="10080" :precision="0" addon-after="分钟" />
              </a-form-item>
              <a-form-item name="penaltyFailureThreshold" :rules="penaltyFailureRules">
                <template #label>
                  <span class="schedule-label-with-help">
                    连续不达标处罚次数
                    <a-tooltip title="定时检查与计划立即执行的题库 / 辅助项阈值不达标须连续达到该次数才处罚；未声明模型冲突不受此约束。">
                      <QuestionCircleOutlined class="schedule-label-help-icon" aria-label="连续不达标处罚次数说明" />
                    </a-tooltip>
                  </span>
                </template>
                <a-input-number v-model:value="form.penaltyFailureThreshold" :min="1" :max="5" :precision="0" addon-after="次" />
              </a-form-item>
              <a-form-item class="schedule-state-field">
                <template #label>
                  <span class="schedule-label-with-help">
                    {{ form.enabled ? '启用计划' : '暂停计划' }}
                    <a-tooltip :title="form.enabled ? '保存后按间隔自动执行' : '保留配置但不自动执行'">
                      <QuestionCircleOutlined class="schedule-label-help-icon" aria-label="启用计划说明" />
                    </a-tooltip>
                  </span>
                </template>
                <a-switch v-model:checked="form.enabled" />
              </a-form-item>
              <a-form-item class="schedule-quiz-field" label="题库测试（选填）">
                <QuestionBankSelect v-model:value="form.customQuestionIds" :disabled="saving" :is-management-view="isManagementView" />
              </a-form-item>
            </div>
          </div>

          <div class="schedule-form-section">
            <div class="schedule-section-label">不达标处理</div>
            <div class="schedule-policy-grid">
              <a-form-item name="penaltyThreshold" :rules="thresholdRules">
                <template #label>
                  <span class="schedule-label-with-help">
                    触发阈值
                    <a-tooltip :title="`连续 ${form.penaltyFailureThreshold} 次综合质量分低于 ${form.penaltyThreshold} 分时，${penaltyActionHint(form.penaltyAction)}。3 题等权时默认 70 要求全对；未配置题库时无质量分、不按阈值处罚。`">
                      <QuestionCircleOutlined class="schedule-label-help-icon" aria-label="触发阈值说明" />
                    </a-tooltip>
                  </span>
                </template>
                <a-input-number v-model:value="form.penaltyThreshold" :min="40" :max="100" :precision="0" addon-after="分" />
              </a-form-item>
              <a-form-item label="处理方式" name="penaltyAction" :rules="[{ required: true, message: '请选择处理方式' }]">
                <a-select v-if="accountLevel" v-model:value="form.penaltyAction" :options="penaltyOptions" />
                <span v-else class="schedule-target-action">仅隔离该模型的所选协议</span>
              </a-form-item>
              <a-form-item
                v-if="form.penaltyAction === 'quality_isolate'"
                label="恢复检查间隔"
                name="recoveryIntervalMinutes"
                :rules="recoveryRules"
              >
                <a-input-number v-model:value="form.recoveryIntervalMinutes" :min="10" :max="10080" :precision="0" addon-after="分钟" />
              </a-form-item>
            </div>
          </div>

          <footer class="schedule-form-actions">
            <a-button v-if="form.expectedRevision" @click="resetForm">取消编辑</a-button>
            <a-button type="primary" html-type="submit" :loading="saving" :disabled="!editing && !!targets.length && !newTargets.length">
              {{ form.expectedRevision ? '保存修改' : '创建计划' }}
            </a-button>
          </footer>
          <div v-if="outcomes?.length && !editing" class="schedule-target-note" role="status">
            <div v-for="item in outcomes" :key="item.model">
              {{ item.model }} · {{ protocolLabel(item.protocol) }}
              <a-tag :color="item.error ? 'red' : 'green'">{{ item.error || '已创建' }}</a-tag>
            </div>
          </div>
        </section>
      </a-form>

      <section class="schedule-list-section">
        <header class="schedule-list-head">
          <div>
            <h3>已配置计划</h3>
            <p>共 {{ total }} 条。暂停或删除计划不会解除已有处罚。</p>
          </div>
          <div v-if="schedules.length" class="schedule-batch-toolbar">
            <span class="schedule-batch-count">已选 {{ selectedScheduleCount }} 项</span>
            <a-button size="small" :disabled="!selectedScheduleCount" @click="emitBatchRunNow">批量立即执行</a-button>
          </div>
        </header>

        <a-spin :spinning="loading">
          <a-empty
            v-if="!schedules.length"
            class="schedule-empty"
            :image="simpleEmptyImage"
            description="还没有定时检查计划"
          >
            <span class="schedule-empty-help">完成上方配置后，点击“创建计划”即可开始自动巡检。</span>
          </a-empty>
          <div v-else class="schedule-list">
            <div class="schedule-list-columns" aria-hidden="true">
              <span></span>
              <span>账户</span>
              <span>检查频率</span>
              <span>下次运行</span>
              <span>不达标处理</span>
              <span>上次结果</span>
              <span>操作</span>
            </div>
            <article v-for="item in schedules" :key="item.id" class="schedule-item" :class="{ 'schedule-item-disabled': !item.enabled }">
              <div class="schedule-item-select">
                <a-checkbox
                  :checked="isScheduleSelected(item.id)"
                  aria-label="选择这条定时检查计划"
                  @change="handleScheduleChecked(item.id, $event)"
                />
              </div>
              <div class="schedule-item-identity">
                <div class="schedule-item-title-row">
                  <h4>{{ item.accountName || item.accountId }}</h4>
                  <a-tag :color="executionStateColor(item.executionState)">{{ executionStateText(item.executionState) }}</a-tag>
                  <a-tag v-if="(item.scope === 'model' && item.enforced) || item.currentEnforcementAction === 'quality_isolate'" color="red">质量隔离中</a-tag>
                </div>
                <div class="schedule-item-subtitle">
                  <span v-if="item.providerCode">{{ providerDisplayName(item.providerCode) }}</span>
                  <span class="schedule-item-model" :title="item.model">{{ item.model }}</span>
                </div>
                <div class="schedule-item-subtitle">
                  <span>{{ item.scope === 'model' ? '模型级' : '账户级' }}</span>
                  <span>{{ protocolLabel(item.protocol) }}</span>
                </div>
              </div>
              <div class="schedule-metric">
                <span>检查频率</span>
                <strong>{{ scheduleIntervalText(item) }}</strong>
              </div>
              <div class="schedule-metric">
                <span>下次运行</span>
                <strong>{{ nextRunText(item) }}</strong>
              </div>
              <div class="schedule-metric">
                <span>不达标处理</span>
                <strong>{{ schedulePenaltySummaryText(item) }} · {{ penaltyActionText(item.penaltyAction) }}</strong>
                <small v-if="item.penaltyAction === 'quality_isolate'">每 {{ item.recoveryIntervalMinutes }} 分钟恢复检查</small>
              </div>
              <div class="schedule-metric">
                <span>上次结果</span>
                <strong>{{ lastRunText(item) }}</strong>
                <small v-if="item.consecutiveFailures > 0">{{ schedulePendingFailuresText(item) }}</small>
                <small v-if="item.lastRunAt">{{ formatDateTime(item.lastRunAt) }}</small>
              </div>
              <RowActions class="schedule-item-actions" :actions="scheduleActionsFor(item)" @action-click="handleScheduleAction($event, item)" />
            </article>
          </div>

          <a-pagination
            v-if="total > pageSize"
            class="schedule-pagination"
            :current="page"
            :page-size="pageSize"
            :total="total"
            show-less-items
            @change="emit('page-change', $event)"
          />
        </a-spin>
      </section>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { Empty } from 'ant-design-vue'
import type { FormInstance } from 'ant-design-vue'
import { computed, nextTick, reactive, ref, watch } from 'vue'

import RowActions from '@/components/RowActions.vue'
import type { RowActionItem } from '@/components/rowActions'
import { formatDateTime } from '@/shared/formatters'
import { providerDisplayName } from '@/shared/providerDisplay'
import { accountProtocolFaceLabel } from '@/views/accounts/accountProtocolFaces'
import type {
  ModelQualityPenaltyAction,
  ModelQualitySchedule,
  ModelQualityScheduleMutationInput,
  ModelQualityScheduleRunNowBatchItem
} from '@/types/domain'
import QuestionBankSelect from './QuestionBankSelect.vue'
import { scheduleCreationInputs, scheduleTargets, type ScheduleAccountOption, type ScheduleCreationOutcome } from './qualityScheduleTargets'
import {
  executionStateColor,
  executionStateText,
  scheduleIntervalRangeViolation,
  scheduleIntervalText,
  scheduleIntervalViolation,
  schedulePenaltyFailureRangeViolation,
  schedulePenaltySummaryText,
  schedulePendingFailuresText,
  statusText
} from './modelCheckFormatters'

interface SelectedScheduleAccountOption extends ScheduleAccountOption {
  capabilitiesKnown: boolean
}

const props = defineProps<{
  accountOptions: ScheduleAccountOption[]
  accountOptionsLoading: boolean
  isManagementView: boolean
  loading: boolean
  open: boolean
  outcomes?: ScheduleCreationOutcome[]
  page: number
  pageSize: number
  resetToken: number
  saving: boolean
  schedules: ModelQualitySchedule[]
  total: number
}>()
const emit = defineEmits<{
  (event: 'account-change', accountId: string): void
  (event: 'account-dropdown-visible-change', open: boolean, accountId: string): void
  (event: 'account-search', value: string, accountId: string): void
  (event: 'model-dropdown-visible-change', open: boolean, accountId: string): void
  (event: 'delete', id: string): void
  (event: 'page-change', page: number): void
  (event: 'run-now', item: ModelQualitySchedule): void
  (event: 'run-now-batch', items: ModelQualityScheduleRunNowBatchItem[]): void
  (event: 'save', value: ModelQualityScheduleMutationInput, existing: ModelQualitySchedule): void
  (event: 'create', inputs: ModelQualityScheduleMutationInput[]): void
  (event: 'update:open', value: boolean): void
}>()
const scheduleFormRef = ref<FormInstance>()
const editing = ref<ModelQualitySchedule>()
const accountLevel = computed(() => !!editing.value && editing.value.scope !== 'model')
const form = reactive<ModelQualityScheduleMutationInput & { models: string[] }>({
  accountId: '',
  model: '',
  models: [],
  activeIntervalMinutes: 10,
  idleIntervalMinutes: 60,
  penaltyFailureThreshold: 2,
  penaltyThreshold: 70,
  penaltyAction: 'quality_isolate',
  recoveryIntervalMinutes: 10,
  customQuestionIds: [],
  enabled: true
})
const scheduleEditorRef = ref<HTMLElement>()
const selectedScheduleAccountOption = ref<SelectedScheduleAccountOption>()
const selectedScheduleIds = ref<Set<string>>(new Set())
const selectedScheduleCount = computed(() => selectedScheduleIds.value.size)
const simpleEmptyImage = Empty.PRESENTED_IMAGE_SIMPLE
function scheduleActionsFor(item: ModelQualitySchedule): RowActionItem[] {
  const running = item.executionState === 'running'
  return [
    { key: 'run-now', label: running ? '执行中' : '立即执行', icon: 'test', tone: 'info', disabled: running },
    { key: 'edit', label: '编辑', icon: 'edit', tone: 'primary', disabled: props.saving },
    { key: 'delete', label: '删除', icon: 'delete', tone: 'danger', disabled: props.saving, confirmTitle: '确认删除这条定时检查计划？已有处罚不会解除。' }
  ]
}
const penaltyOptions: Array<{ label: string; value: ModelQualityPenaltyAction }> = [
  { label: '降级备用', value: 'fallback' },
  { label: '停用', value: 'disable' },
  { label: '质量隔离', value: 'quality_isolate' }
]
const intervalRangeRules = [{
  validator: (_rule: unknown, value: number) => {
    const violation = scheduleIntervalRangeViolation(value)
    return violation ? Promise.reject(new Error(violation)) : Promise.resolve()
  }
}]
// 活跃间隔：范围 + 联合校验（改活跃时若超过空闲立即提示「空闲间隔不能小于活跃间隔」）。
const activeIntervalRules = [...intervalRangeRules, {
  validator: (_rule: unknown, value: number) => {
    const violation = scheduleIntervalViolation(value, form.idleIntervalMinutes)
    return violation ? Promise.reject(new Error(violation)) : Promise.resolve()
  }
}]
// 空闲间隔：范围 + 联合校验（改空闲时若小于活跃立即提示）。
const idleIntervalRules = [...intervalRangeRules, {
  validator: (_rule: unknown, value: number) => {
    const violation = scheduleIntervalViolation(form.activeIntervalMinutes, value)
    return violation ? Promise.reject(new Error(violation)) : Promise.resolve()
  }
}]
const penaltyFailureRules = [{
  validator: (_rule: unknown, value: number) => {
    const violation = schedulePenaltyFailureRangeViolation(value)
    return violation ? Promise.reject(new Error(violation)) : Promise.resolve()
  }
}]
const thresholdRules = [{
  validator: (_rule: unknown, value: number) => Number.isInteger(value) && value >= 40 && value <= 100
    ? Promise.resolve()
    : Promise.reject(new Error('请输入 40 到 100 的整数'))
}]
const recoveryRules = [{
  validator: (_rule: unknown, value: number) => Number.isInteger(value) && value >= 10 && value <= 10080
    ? Promise.resolve()
    : Promise.reject(new Error('请输入 10 到 10080 的整数'))
}]
const effectiveAccountOptions = computed(() => {
  const optionsByValue = new Map<string, ScheduleAccountOption>()
  const selected = selectedScheduleAccountOption.value
  if (selected) optionsByValue.set(selected.value, selected)
  for (const option of props.accountOptions) optionsByValue.set(option.value, option)
  return [...optionsByValue.values()]
})
const activeAccount = computed(() => effectiveAccountOptions.value.find((item) => item.value === form.accountId))
function protocolLabel(protocol?: string) {
  return protocol ? accountProtocolFaceLabel({ code: protocol, label: protocol }) : '账户检查协议'
}
const protocolOptions = computed(() => {
  const protocols = editing.value && form.protocol ? [form.protocol] : activeAccount.value?.modelCheckProtocols ?? []
  return protocols.map((value) => ({ value, label: protocolLabel(value) }))
})
const targets = computed(() => editing.value ? [] : scheduleTargets(activeAccount.value, form.protocol ?? '', form.models))
const newTargets = computed(() => targets.value.filter((item) => !item.existing))
const existingTargets = computed(() => targets.value.flatMap((item) => item.existing ? [item.existing] : []))
const frequencyPreview = computed(() => {
  if (!form.enabled) return '计划暂停，暂不自动检查。'
  if (scheduleIntervalRangeViolation(form.activeIntervalMinutes) || scheduleIntervalRangeViolation(form.idleIntervalMinutes)) return ''
  const daily = (minutes: number) => Number((newTargets.value.length * 1440 / minutes).toFixed(2))
  return `预计每天共检查 ${daily(form.idleIntervalMinutes)} 次（均空闲）至 ${daily(form.activeIntervalMinutes)} 次（均活跃），不含恢复复检。`
})
const selectedModelOptions = computed(() => {
  const accountId = form.accountId?.trim()
  if (!accountId) return []
  // 搜索响应只有账户名称，不能把它当成定点能力响应覆盖编辑回显。
  const remoteAccount = props.accountOptions.find((item) => item.value === accountId && item.modelCheckProtocols !== undefined)
  const pinnedAccount = selectedScheduleAccountOption.value?.value === accountId
    ? selectedScheduleAccountOption.value
    : undefined
  const account = editing.value?.scope === 'model' ? pinnedAccount : remoteAccount ?? pinnedAccount
  if (!account) return []
  // 检查模型候选只来自该账户定点补拉的 modelCheckModels（无目录回退），
  // 与检测页发起下拉同源，避免经 API 建立的计划在 UI 编辑时被单向过滤静默丢弃。
  const options = (account.modelCheckModels ?? []).map((model) => ({ label: model, value: model }))
  const preserveUnresolvedEditModel = Boolean(pinnedAccount && !pinnedAccount.capabilitiesKnown && !remoteAccount)
  if (preserveUnresolvedEditModel && form.model && !options.some((item) => item.value === form.model)) {
    options.unshift({ label: form.model, value: form.model })
  }
  return options
})

watch(() => props.open, (open) => {
  if (!open) {
    resetForm()
    selectedScheduleIds.value = new Set()
  }
})
// 翻页清空已选：批量提交只携带当前页条目，保留跨页选中会让"已选 N 项"与实际提交不一致。
watch(() => props.page, () => {
  selectedScheduleIds.value = new Set()
})
watch(() => props.resetToken, () => {
  resetForm()
  selectedScheduleIds.value = new Set()
})
watch(protocolOptions, (options) => {
  if (!editing.value && options.length === 1) form.protocol = options[0].value
})
watch(targets, (items) => {
  if (items.length === 1 && items[0].existing) edit(items[0].existing)
})
// 两档联合校验的 validator 只挂在各自字段上，另一档变化不会触发本字段重校——
// 先把活跃调大触发红字、再把空闲调大后，活跃字段的旧提示要等提交才清除。
// 另一档变化时对已挂校验的字段重校一次，红字即时消失（合法值通过校验无副作用；
// 非法时 validateFields 以 reject 结束，提示已由表单状态展示，吞掉即可）。
watch(() => form.idleIntervalMinutes, () => { scheduleFormRef.value?.validateFields(['activeIntervalMinutes']).catch(() => {}) })
watch(() => form.activeIntervalMinutes, () => { scheduleFormRef.value?.validateFields(['idleIntervalMinutes']).catch(() => {}) })

function save() {
  if (!form.accountId || props.saving) return
  if (scheduleIntervalRangeViolation(form.activeIntervalMinutes) || scheduleIntervalRangeViolation(form.idleIntervalMinutes)) return
  if (scheduleIntervalViolation(form.activeIntervalMinutes, form.idleIntervalMinutes)) return
  if (schedulePenaltyFailureRangeViolation(form.penaltyFailureThreshold)) return
  if (!Number.isInteger(form.penaltyThreshold) || form.penaltyThreshold < 40 || form.penaltyThreshold > 100) return
  if (form.penaltyAction === 'quality_isolate' && (!Number.isInteger(form.recoveryIntervalMinutes) || form.recoveryIntervalMinutes < 10 || form.recoveryIntervalMinutes > 10080)) return
  const { models, ...input } = form
  input.customQuestionIds = [...(form.customQuestionIds ?? [])]
  if (editing.value) {
    // 原目标已下架时，仍允许原样提交启停差量。其余修改由服务端按最新能力校验。
    if (form.model !== editing.value.model && !selectedModelOptions.value.some((item) => item.value === form.model)) return
    emit('save', input, editing.value)
    return
  }
  if (!form.protocol || targets.value.length !== models.length || !newTargets.value.length) return
  emit('create', scheduleCreationInputs(input, targets.value))
}

function edit(item: ModelQualitySchedule) {
  editing.value = item
  form.models = []
  form.protocol = item.protocol
  selectedScheduleAccountOption.value = {
    label: item.accountName || item.accountId,
    value: item.accountId,
    modelCheckModels: [item.model],
    capabilitiesKnown: false
  }
  form.accountId = item.accountId
  form.model = item.model
  form.activeIntervalMinutes = item.activeIntervalMinutes
  form.idleIntervalMinutes = item.idleIntervalMinutes
  form.penaltyFailureThreshold = item.penaltyFailureThreshold
  form.penaltyThreshold = item.penaltyThreshold
  form.penaltyAction = item.penaltyAction
  form.recoveryIntervalMinutes = item.recoveryIntervalMinutes
  form.customQuestionIds = [...(item.customQuestionIds ?? [])]
  form.enabled = item.enabled
  form.expectedRevision = item.revision
  void nextTick(() => scheduleEditorRef.value?.scrollIntoView({ block: 'start' }))
}

function handleAccountChange(accountId?: string): void {
  form.accountId = accountId ?? ''
  form.protocol = undefined
  form.models = []
  emit('account-change', accountId ?? '')
  if (!accountId) {
    selectedScheduleAccountOption.value = undefined
    return
  }
  const account = props.accountOptions.find((option) => option.value === accountId)
  if (account) {
    selectedScheduleAccountOption.value = {
      ...account,
      modelCheckModels: [...account.modelCheckModels],
      capabilitiesKnown: true
    }
    return
  }
  if (selectedScheduleAccountOption.value?.value !== accountId) selectedScheduleAccountOption.value = undefined
}

function handleScheduleAction(action: string, item: ModelQualitySchedule) {
  if (action === 'run-now') emit('run-now', item)
  if (action === 'edit') edit(item)
  if (action === 'delete') emit('delete', item.id)
}

function isScheduleSelected(id: string): boolean {
  return selectedScheduleIds.value.has(id)
}

function handleScheduleChecked(id: string, event: { target: { checked: boolean } }): void {
  const next = new Set(selectedScheduleIds.value)
  if (event.target.checked) next.add(id)
  else next.delete(id)
  selectedScheduleIds.value = next
}

function emitBatchRunNow(): void {
  const items = props.schedules.filter((item) => selectedScheduleIds.value.has(item.id))
  if (!items.length) return
  selectedScheduleIds.value = new Set()
  emit('run-now-batch', items.map((item) => ({ scheduleId: item.id, revision: item.revision })))
}

function resetForm() {
  editing.value = undefined
  selectedScheduleAccountOption.value = undefined
  form.accountId = ''
  form.model = ''
  form.protocol = undefined
  form.models = []
  form.activeIntervalMinutes = 10
  form.idleIntervalMinutes = 60
  form.penaltyFailureThreshold = 2
  form.penaltyThreshold = 70
  form.penaltyAction = 'quality_isolate'
  form.recoveryIntervalMinutes = 10
  form.customQuestionIds = []
  form.enabled = true
  delete form.expectedRevision
  scheduleFormRef.value?.clearValidate()
}

function penaltyActionText(action: ModelQualityPenaltyAction): string {
  if (action === 'disable') return '停用账户'
  if (action === 'quality_isolate') return '质量隔离'
  return '降级为备用'
}

function penaltyActionHint(action: ModelQualityPenaltyAction): string {
  if (action === 'disable') return '系统将停用该账户'
  if (action === 'quality_isolate') return accountLevel.value ? '账户将进入质量隔离' : '仅隔离该模型的所选协议'
  return '账户将降级为备用'
}

function nextRunText(item: ModelQualitySchedule): string {
  if (item.executionState === 'paused') return '计划已暂停'
  if (item.executionState === 'blocked_account') return item.accountStatus ? `账户状态阻塞（${item.accountStatus}）` : '账户状态阻塞'
  return formatDateTime(item.nextRunAt)
}

// 最近分数：lastRunScore 仅在 run completed && maxScore>0 时为数字，null/缺失
// 表示无质量分，显示“未计分”而不是把占位 0 当分数。
function lastRunText(item: ModelQualitySchedule): string {
  const scoreMissing = item.lastRunScore === null || item.lastRunScore === undefined
  if (!item.lastRunStatus && scoreMissing) return '尚未运行'
  const statusLabel = item.lastRunStatus ? statusText(item.lastRunStatus) : '尚未运行'
  return `${statusLabel} · ${scoreMissing ? '未计分' : `${item.lastRunScore} 分`}`
}
</script>

<style scoped>
.schedule-modal-title {
  display: grid;
  gap: 3px;
}

.schedule-modal-title > span {
  color: var(--juhe-fg);
  font-size: 17px;
  font-weight: 600;
  line-height: 24px;
}

.schedule-modal-title small {
  color: var(--juhe-muted);
  font-size: 12px;
  font-weight: 400;
  line-height: 18px;
}

.schedule-modal-content {
  display: grid;
  gap: 0;
}

.schedule-editor {
  min-width: 0;
}

.schedule-editor-head,
.schedule-list-head,
.schedule-item-title-row,
.schedule-item-subtitle {
  display: flex;
  align-items: center;
}

.schedule-editor-head {
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  padding: 0 0 14px;
}

.schedule-editor h3,
.schedule-list-head h3,
.schedule-item h4 {
  margin: 0;
  color: var(--juhe-fg);
}

.schedule-editor h3,
.schedule-list-head h3 {
  font-size: 15px;
  font-weight: 600;
  line-height: 22px;
}

.schedule-editor-head p,
.schedule-list-head p {
  margin: 3px 0 0;
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 18px;
}

.schedule-form-section {
  display: grid;
  grid-template-columns: 112px minmax(0, 1fr);
  gap: 16px;
  padding: 16px 0 0;
  border-top: 1px solid var(--juhe-border);
}

.schedule-section-label {
  padding-top: 30px;
  color: var(--juhe-fg-soft);
  font-size: 13px;
  font-weight: 600;
  line-height: 20px;
}

.schedule-target-grid,
.schedule-rule-grid,
.schedule-policy-grid {
  display: grid;
  align-items: start;
  gap: 12px;
}

.schedule-target-grid {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.schedule-target-note {
  grid-column: 1 / -1;
  max-height: 120px;
  overflow: auto;
  overflow-wrap: anywhere;
  font-size: 13px;
  line-height: 1.7;
}

.schedule-target-note :deep(.ant-tag) {
  white-space: normal;
}

.schedule-target-action {
  line-height: 32px;
}

.schedule-rule-grid {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.schedule-policy-grid {
  grid-template-columns: minmax(150px, .75fr) minmax(220px, 1fr);
}

.schedule-form :deep(.ant-form-item) {
  min-width: 0;
  margin-bottom: 0;
}

.schedule-form :deep(.ant-form-item-control) {
  min-height: 60px;
}

.schedule-form :deep(.ant-select),
.schedule-form :deep(.ant-input-number-group-wrapper) {
  width: 100%;
}

.schedule-quiz-field {
  grid-column: 2 / -1;
}

.schedule-label-with-help {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.schedule-label-help-icon {
  color: var(--juhe-muted);
  cursor: help;
}

.schedule-form-actions {
  display: flex;
  grid-column: 1 / -1;
  justify-content: flex-end;
  gap: 8px;
  min-width: 0;
  margin-top: 4px;
  padding: 14px 0 0;
  border-top: 1px solid var(--juhe-border);
}

.schedule-list-section {
  min-width: 0;
  margin-top: 24px;
  padding-top: 20px;
  border-top: 1px solid var(--juhe-border);
}

.schedule-list-head {
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 12px;
}

.schedule-batch-toolbar {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 10px;
}

.schedule-batch-count {
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 18px;
}

.schedule-list {
  border-top: 1px solid var(--juhe-border);
}

.schedule-list-columns,
.schedule-item {
  display: grid;
  grid-template-columns: 32px minmax(190px, 1.25fr) minmax(90px, .65fr) minmax(150px, 1fr) minmax(170px, 1.15fr) minmax(100px, .75fr) 92px;
  gap: 14px;
}

.schedule-item-select {
  display: flex;
  align-items: center;
}

.schedule-list-columns {
  align-items: center;
  padding: 8px 0;
  border-bottom: 1px solid var(--juhe-border);
  color: var(--juhe-faint);
  font-size: 11px;
  line-height: 16px;
}

.schedule-list-columns span:last-child {
  text-align: right;
}

.schedule-item {
  position: relative;
  align-items: center;
  padding: 14px 0;
  border-bottom: 1px solid var(--juhe-border);
  transition: background-color .2s ease;
}

.schedule-item:hover {
  background: var(--juhe-surface-soft);
}

.schedule-item-disabled {
  opacity: .7;
}

.schedule-item-identity {
  min-width: 0;
}

.schedule-item-title-row,
.schedule-item-subtitle {
  flex-wrap: wrap;
  gap: 6px;
}

.schedule-item h4 {
  min-width: 0;
  overflow: hidden;
  font-size: 14px;
  font-weight: 600;
  line-height: 22px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.schedule-item-subtitle {
  margin-top: 5px;
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 20px;
}

.schedule-item-subtitle > span + span::before {
  margin-right: 6px;
  color: var(--juhe-faint);
  content: '·';
}

.schedule-item-model {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg-soft);
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.schedule-metric {
  display: grid;
  min-width: 0;
  align-content: start;
  gap: 3px;
}

.schedule-metric span,
.schedule-metric small {
  color: var(--juhe-faint);
  font-size: 11px;
  line-height: 16px;
}

.schedule-metric > span {
  display: none;
}

.schedule-metric strong {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg-soft);
  font-size: 12px;
  font-weight: 500;
  line-height: 18px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.schedule-empty {
  margin: 0;
  padding: 28px 16px 20px;
  border-top: 1px solid var(--juhe-border);
}

.schedule-empty :deep(.ant-empty-description) {
  margin-bottom: 2px;
  color: var(--juhe-fg-soft);
}

.schedule-empty-help {
  display: block;
  color: var(--juhe-faint);
  font-size: 12px;
  line-height: 18px;
}

.schedule-pagination {
  margin-top: 14px;
  text-align: right;
}

:global(.model-quality-schedule-modal-wrap .ant-modal) {
  top: 32px;
  max-width: calc(100vw - 48px);
  padding-bottom: 32px;
}

:global(.model-quality-schedule-modal-wrap .ant-modal-content) {
  overflow: hidden;
  padding: 0;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  box-shadow: var(--juhe-shadow-float);
}

:global(.model-quality-schedule-modal-wrap .ant-modal-header) {
  margin: 0;
  padding: 18px 22px 15px;
  border-bottom: 1px solid var(--juhe-border);
}

:global(.model-quality-schedule-modal-wrap .ant-modal-body) {
  max-height: calc(100dvh - 146px);
  overflow-y: auto;
  padding: 18px 22px 22px;
}

:global(.model-quality-schedule-modal-wrap .ant-modal-close) {
  top: 17px;
  inset-inline-end: 18px;
  color: var(--juhe-muted);
}

@media (max-width: 940px) {
  .schedule-form-section {
    grid-template-columns: 1fr;
    gap: 8px;
  }

  .schedule-section-label {
    padding-top: 0;
  }

  .schedule-rule-grid,
  .schedule-policy-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .schedule-state-field {
    grid-column: 1 / -1;
  }

  .schedule-quiz-field {
    grid-column: 1 / -1;
  }

  .schedule-list-head {
    align-items: flex-start;
    flex-direction: column;
  }

  .schedule-list-columns {
    display: none;
  }

  .schedule-item {
    grid-template-columns: auto minmax(0, 1fr);
    gap: 14px 20px;
    align-items: start;
  }

  .schedule-item-select {
    grid-column: 1;
    grid-row: 1;
    padding-top: 1px;
  }

  .schedule-item-identity {
    grid-column: 2;
    grid-row: 1;
    padding-right: 96px;
  }

  .schedule-item-actions {
    position: absolute;
    top: 14px;
    right: 0;
  }

  .schedule-metric > span {
    display: block;
  }
}

@media (max-width: 640px) {
  .schedule-modal-title small {
    max-width: calc(100vw - 100px);
  }

  .schedule-modal-content {
    gap: 20px;
  }

  .schedule-target-grid,
  .schedule-rule-grid,
  .schedule-policy-grid {
    grid-template-columns: 1fr;
  }

  .schedule-form :deep(.ant-form-item-control) {
    min-height: 0;
  }

  .schedule-state-field {
    grid-column: auto;
  }

  .schedule-quiz-field {
    grid-column: 1 / -1;
  }

  .schedule-form-actions :deep(.ant-btn) {
    flex: 1 1 0;
    min-height: 36px;
  }

  .schedule-item {
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: 12px;
    padding: 14px 0;
  }

  .schedule-item-select {
    grid-column: 1;
    grid-row: 1;
    align-self: center;
  }

  .schedule-item-identity {
    grid-column: 2;
    grid-row: 1;
    padding-right: 0;
  }

  .schedule-item-actions {
    position: static;
    grid-column: 3;
    grid-row: 1;
    align-self: start;
  }

  .schedule-item-actions :deep(.row-actions) {
    flex-direction: column;
    align-items: flex-end;
  }

  .schedule-metric {
    grid-column: 1 / -1;
  }

  .schedule-metric strong {
    white-space: normal;
  }

  :global(.model-quality-schedule-modal-wrap .ant-modal) {
    top: 12px;
    max-width: calc(100vw - 24px);
    padding-bottom: 12px;
  }

  :global(.model-quality-schedule-modal-wrap .ant-modal-header) {
    padding: 16px 18px 13px;
  }

  :global(.model-quality-schedule-modal-wrap .ant-modal-body) {
    max-height: calc(100dvh - 112px);
    padding: 14px 14px 18px;
  }
}
</style>
