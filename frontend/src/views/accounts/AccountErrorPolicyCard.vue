<template>
  <section class="error-policy-shell">
    <a-collapse v-model:activeKey="policyActiveKeys" class="error-policy-collapse" expand-icon-position="end">
      <a-collapse-panel key="policy">
        <template #header>
          <div class="policy-summary">
            <div class="policy-title-row">
              <h4 class="policy-title-text">
                <span>错误处理策略</span>
                <a-tooltip title="按上游错误状态码、错误码、类型或关键词识别账号异常，并自动执行临时避让、限流或标记异常等处理。">
                  <QuestionCircleOutlined class="help-icon" />
                </a-tooltip>
              </h4>
              <a-space :size="6" wrap>
                <a-tag color="blue">{{ enabledRuleCount }}/{{ displayRules.length }} 启用</a-tag>
                <a-tag v-if="readonly" color="default">只读</a-tag>
              </a-space>
            </div>
          </div>
        </template>

        <div class="policy-content">
          <a-space class="error-policy-actions" :size="6" wrap>
            <a-button size="small" :icon="h(QuestionCircleOutlined)" @click="guideOpen = true">配置指南</a-button>
            <a-dropdown v-if="!readonly">
              <a-button size="small">添加预设</a-button>
              <template #overlay>
                <a-menu @click="handlePresetClick">
                  <a-menu-item v-for="preset in accountErrorPolicyPresets" :key="preset.key">{{ preset.label }}</a-menu-item>
                </a-menu>
              </template>
            </a-dropdown>
            <a-button v-if="!readonly" size="small" @click="addBlankRule">自定义规则</a-button>
            <a-button size="small" @click="expandAllRules">展开全部</a-button>
            <a-button size="small" @click="collapseAllRules">收起全部</a-button>
            <a-button v-if="!readonly" size="small" @click="normalizePriorities">重排优先级</a-button>
            <a-popconfirm v-if="!readonly" title="清空后账号只走通用失败处理，确定继续吗？" ok-text="清空" cancel-text="取消" @confirm="clearRules">
              <a-button size="small" :disabled="displayRules.length === 0">清空规则</a-button>
            </a-popconfirm>
          </a-space>

          <a-empty v-if="displayRules.length === 0" class="compact-empty" :description="contextGuide.emptyDescription">
            <a-space v-if="!readonly">
              <a-button type="primary" @click="addBlankRule">添加专属规则</a-button>
            </a-space>
          </a-empty>

          <a-collapse v-else v-model:activeKey="activeRuleKeys" class="rule-collapse" ghost>
            <a-collapse-panel v-for="item in displayRules" :key="item.key" class="rule-panel" :class="{ disabled: item.rule.enabled === false }">
              <template #header>
                <div class="rule-summary">
                  <div class="rule-summary-main">
                    <a-switch
                      :checked="item.rule.enabled"
                      size="small"
                      checked-children="启"
                      un-checked-children="停"
                      :disabled="readonly"
                      @click.stop
                      @update:checked="updateDisplayRuleEnabled(item, $event)"
                    />
                    <a-tag class="priority-tag" color="blue">P{{ item.rule.priority ?? '-' }}</a-tag>
                    <a-tag v-if="item.inherited" color="cyan">继承</a-tag>
                    <a-tag :color="actionColor(item.rule.action)">{{ actionLabel(item.rule.action) }}</a-tag>
                    <strong>{{ item.rule.name || '未命名规则' }}</strong>
                  </div>
                  <span class="rule-condition-summary">{{ ruleConditionSummary(item.rule) }}</span>
                </div>
              </template>

              <template v-if="!readonly" #extra>
                <a-space class="rule-actions" wrap @click.stop>
                  <a-button size="small" :disabled="item.inherited ? rules.length === 0 : item.localIndex === 0" @click="materializeAndMove(item, -1)">上移</a-button>
                  <a-button size="small" :disabled="item.inherited ? rules.length === 0 : item.localIndex === rules.length - 1" @click="materializeAndMove(item, 1)">下移</a-button>
                  <a-button size="small" danger @click="removeDisplayRule(item)">删除</a-button>
                </a-space>
              </template>

              <div class="rule-editor">
                <div class="form-grid error-rule-grid compact">
                  <a-form-item label="规则名称">
                    <a-input :value="item.rule.name" :disabled="readonly" placeholder="例如 429 临时限流" @update:value="updateDisplayRuleField(item, 'name', $event)" />
                  </a-form-item>
                  <a-form-item label="优先级" tooltip="小值先匹配。多条规则都能命中时，优先执行优先级更靠前的规则。">
                    <a-input-number :value="item.rule.priority" :disabled="readonly" :min="1" :max="9999" style="width: 100%" @update:value="updateDisplayRuleField(item, 'priority', $event)" />
                  </a-form-item>
                  <a-form-item label="处理动作" tooltip="命中规则后对账号做什么处理，例如短期避让、进入限流冷却或标记为异常。">
                    <a-select :value="item.rule.action" :disabled="readonly" :options="actionOptions" @update:value="updateDisplayRuleField(item, 'action', $event)" />
                  </a-form-item>
                </div>

                <div class="form-grid error-rule-grid matcher-grid">
                  <a-form-item label="状态码" tooltip="匹配上游 HTTP 状态码，例如 429、502、503。多个值用逗号、分号或换行分隔。">
                    <a-input :value="item.rule.status_codes" :disabled="readonly" placeholder="429, 502, 503" @update:value="updateDisplayRuleField(item, 'status_codes', $event)" />
                  </a-form-item>
                  <a-form-item label="错误码" tooltip="匹配响应体 error.code，例如 insufficient_quota。不同供应商字段可能不同，可先从审计日志或运行日志确认。">
                    <a-input :value="item.rule.error_codes" :disabled="readonly" placeholder="insufficient_quota" @update:value="updateDisplayRuleField(item, 'error_codes', $event)" />
                  </a-form-item>
                  <a-form-item label="错误类型" tooltip="匹配响应体 error.type，例如 rate_limit_exceeded。适合供应商把错误原因放在 type 字段的场景。">
                    <a-input :value="item.rule.error_types" :disabled="readonly" placeholder="rate_limit_exceeded" @update:value="updateDisplayRuleField(item, 'error_types', $event)" />
                  </a-form-item>
                  <a-form-item label="关键词" tooltip="匹配错误消息文本中的关键词。多个关键词用英文或中文逗号分隔；任一关键词命中即可。">
                    <a-textarea :value="item.rule.keywords" :disabled="readonly" :rows="1" auto-size placeholder="多个关键词仅用英文或中文逗号分隔" @update:value="updateDisplayRuleField(item, 'keywords', $event)" />
                  </a-form-item>
                </div>

                <div v-if="item.rule.action === 'rate_limited'" class="form-grid error-rule-grid compact">
                  <a-form-item label="恢复策略" tooltip="账号进入限流后什么时候自动恢复候选。按时长、每天固定时间或每周固定时间恢复。">
                    <a-select :value="item.rule.reset_strategy" :disabled="readonly" :options="accountErrorRecoveryStrategyOptions" @update:value="updateDisplayRuleField(item, 'reset_strategy', $event)" />
                  </a-form-item>
                  <a-form-item v-if="item.rule.reset_strategy === 'duration'" label="恢复小时数">
                    <a-input-number :value="item.rule.duration_hours" :disabled="readonly" :min="1" :max="720" style="width: 100%" @update:value="updateDisplayRuleField(item, 'duration_hours', $event)" />
                  </a-form-item>
                  <a-form-item v-if="item.rule.reset_strategy === 'daily'" label="每天恢复时间">
                    <a-select :value="item.rule.daily_reset_hour" :disabled="readonly" :options="accountErrorHourOptions" @update:value="updateDisplayRuleField(item, 'daily_reset_hour', $event)" />
                  </a-form-item>
                  <a-form-item v-if="item.rule.reset_strategy === 'weekly'" label="每周恢复日">
                    <a-select :value="item.rule.weekly_reset_day" :disabled="readonly" :options="accountErrorWeekdayOptions" @update:value="updateDisplayRuleField(item, 'weekly_reset_day', $event)" />
                  </a-form-item>
                  <a-form-item v-if="item.rule.reset_strategy === 'weekly'" label="每周恢复时间">
                    <a-select :value="item.rule.weekly_reset_hour" :disabled="readonly" :options="accountErrorHourOptions" @update:value="updateDisplayRuleField(item, 'weekly_reset_hour', $event)" />
                  </a-form-item>
                </div>

                <a-form-item label="说明">
                  <a-textarea :value="item.rule.description" :disabled="readonly" :rows="1" auto-size placeholder="可写为什么要这样处理" @update:value="updateDisplayRuleField(item, 'description', $event)" />
                </a-form-item>
              </div>
            </a-collapse-panel>
          </a-collapse>
        </div>
      </a-collapse-panel>
    </a-collapse>

    <a-modal v-model:open="guideOpen" title="错误处理策略配置指南" width="860px" :footer="null">
      <div class="policy-guide">
        <section class="guide-section">
          <h4>去哪里查错误</h4>
          <a-table
            :columns="guideSourceColumns"
            :data-source="accountErrorPolicyGuideSources"
            :pagination="false"
            row-key="key"
            size="small"
          />
        </section>

        <section class="guide-section">
          <h4>字段怎么填</h4>
          <a-table
            :columns="guideFieldColumns"
            :data-source="accountErrorPolicyGuideFields"
            :pagination="false"
            row-key="key"
            size="small"
          />
          <p class="guide-note">状态码、错误码和错误类型可用逗号、分号或换行分隔；关键词只能用英文逗号或中文逗号分隔。同一个字段里的多个值是“任一命中”，不同字段之间是“同时命中”。</p>
        </section>

        <section class="guide-section">
          <h4>常见响应结构</h4>
          <pre class="guide-code">{
  "error": {
    "message": "可读错误说明",
    "type": "错误类型，填到错误类型",
    "code": "错误码，填到错误码"
  }
}</pre>
        </section>
      </div>
    </a-modal>
  </section>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { computed, h, ref, watch } from 'vue'

import {
  accountErrorPolicyPresets,
  cloneAccountErrorPolicyRule,
  createBlankAccountErrorRule,
  getNextAccountErrorRulePriority,
  normalizeAccountErrorPolicyPriorities
} from './accountErrorPolicyRules'
import {
  accountErrorHourOptions,
  accountErrorRecoveryStrategyOptions,
  accountErrorWeekdayOptions,
  type AccountErrorPolicyInheritedRule,
  type AccountErrorPolicyRuleForm
} from './accountErrorPolicyTypes'
import {
  accountErrorActionColor as actionColor,
  accountErrorActionLabel as actionLabel,
  accountErrorActionSelectOptions,
  accountErrorRuleConditionSummary as ruleConditionSummary,
  accountErrorRuleKey as ruleKey
} from './accountErrorPolicyDisplay'
import {
  accountErrorPolicyGuideFields,
  accountErrorPolicyGuideSources,
  resolveAccountErrorPolicyContextGuide
} from './accountErrorPolicyGuide'
import type { AccountErrorPolicyRuleOverrideForm } from './accountErrorPolicyTypes'

const rules = defineModel<AccountErrorPolicyRuleForm[]>('rules', { required: true })
const errorHandlingRuleOverrides = defineModel<AccountErrorPolicyRuleOverrideForm[]>('errorHandlingRuleOverrides', { default: () => [] })
type DisplayRule = {
  key: string
  inherited: boolean
  localIndex: number
  rule: AccountErrorPolicyRuleForm | AccountErrorPolicyInheritedRule
}

const props = withDefaults(defineProps<{
  baseUrl?: string
  providerCode?: string
  readonly?: boolean
  inheritedErrorPolicyRules?: AccountErrorPolicyInheritedRule[]
  /** 为 true 时策略面板与全部规则行保持展开：整卡 inert 的只读展示下折叠头不可点，规则的值须直接可见。 */
  keepExpanded?: boolean
}>(), {
  baseUrl: '',
  providerCode: '',
  readonly: false,
  keepExpanded: false,
  inheritedErrorPolicyRules: () => []
})

const policyActiveKeys = ref<string[]>([])
const activeRuleKeys = ref<string[]>([])
const guideOpen = ref(false)
const actionOptions = accountErrorActionSelectOptions

watch(() => props.keepExpanded, (keepExpanded) => {
  policyActiveKeys.value = keepExpanded ? ['policy'] : []
  if (!keepExpanded) activeRuleKeys.value = []
}, { immediate: true })
const displayRules = computed<DisplayRule[]>(() => [
  ...props.inheritedErrorPolicyRules.filter((rule) => !isOverridden(rule.id)).map((rule) => ({
    key: `inherited:${rule.id}`,
    inherited: true,
    localIndex: -1,
    rule
  })),
  ...rules.value.map((rule, localIndex) => ({
    key: replacementRuleKey(localIndex) ?? ruleKey(localIndex),
    inherited: false,
    localIndex,
    rule
  }))
])
// 规则随账户详情异步到达：保持展开时按当前规则列表展开全部规则行；非保持展开形态
// 不介入规则行的开合（保持用户自己的展开/收起）。
watch(
  () => (props.keepExpanded ? displayRules.value.map((item) => item.key) : undefined),
  (keys) => {
    if (keys) activeRuleKeys.value = keys
  },
  { immediate: true }
)
const enabledRuleCount = computed(() => displayRules.value.filter((item) => item.rule.enabled !== false).length)
const contextGuide = computed(() => resolveAccountErrorPolicyContextGuide({
  baseUrl: props.baseUrl,
  providerCode: props.providerCode
}))

const guideSourceColumns = [
  { title: '来源', key: 'name', dataIndex: 'name', width: 120 },
  { title: '查看位置', key: 'where', dataIndex: 'where' },
  { title: '说明', key: 'note', dataIndex: 'note' }
]

const guideFieldColumns = [
  { title: '字段', key: 'field', dataIndex: 'field', width: 100 },
  { title: '取值来源', key: 'source', dataIndex: 'source' },
  { title: '例子', key: 'example', dataIndex: 'example', width: 180 },
  { title: '说明', key: 'note', dataIndex: 'note' }
]

function openPolicy() {
  policyActiveKeys.value = ['policy']
}

function addBlankRule() {
  if (props.readonly) return
  openPolicy()
  rules.value.push(createBlankAccountErrorRule(getNextAccountErrorRulePriority(rules.value)))
  activeRuleKeys.value = [ruleKey(rules.value.length - 1)]
}

function handlePresetClick(event: { key: string | number }) {
  if (props.readonly) return
  const preset = accountErrorPolicyPresets.find((item) => item.key === String(event.key))
  if (!preset) return
  openPolicy()
  rules.value.push(cloneAccountErrorPolicyRule({
    ...preset.rule,
    priority: getNextAccountErrorRulePriority(rules.value)
  }))
  activeRuleKeys.value = [ruleKey(rules.value.length - 1)]
}

function clearRules() {
  if (props.readonly) return
  rules.value = []
  errorHandlingRuleOverrides.value = props.inheritedErrorPolicyRules
    .map((rule) => ({ system_rule_id: rule.id as 'system.upstream_insufficient_quota', action: 'delete' }))
  activeRuleKeys.value = []
}

function removeRule(index: number) {
  if (props.readonly) return
  const override = errorHandlingRuleOverrides.value.find((item) => item.action === 'replace' && item.rule_index === index)
  rules.value.splice(index, 1)
  if (override) {
    errorHandlingRuleOverrides.value = [{ system_rule_id: override.system_rule_id, action: 'delete' }]
  } else {
    errorHandlingRuleOverrides.value = errorHandlingRuleOverrides.value.map((item) => item.action === 'replace' && item.rule_index !== undefined && item.rule_index > index
      ? { ...item, rule_index: item.rule_index - 1 }
      : item)
  }
  activeRuleKeys.value = []
}

function isOverridden(systemRuleId: string): boolean {
  return errorHandlingRuleOverrides.value.some((item) => item.system_rule_id === systemRuleId)
}

function replacementRuleKey(index: number): string | undefined {
  const override = errorHandlingRuleOverrides.value.find((item) => item.action === 'replace' && item.rule_index === index)
  return override ? `inherited:${override.system_rule_id}` : undefined
}

function materializeInheritedRule(item: Pick<DisplayRule, 'inherited' | 'localIndex' | 'rule'>): number | undefined {
  if (props.readonly) return undefined
  if (!item.inherited) return item.localIndex
  if (!('id' in item.rule)) return undefined
  const clone = cloneAccountErrorPolicyRule(item.rule)
  rules.value.push(clone)
  const index = rules.value.length - 1
  errorHandlingRuleOverrides.value = [{ system_rule_id: item.rule.id as 'system.upstream_insufficient_quota', action: 'replace', rule_index: index }]
  activeRuleKeys.value = [`inherited:${item.rule.id}`]
  return index
}

function materializeAndMove(item: Pick<DisplayRule, 'inherited' | 'localIndex' | 'rule'>, offset: number): void {
  const index = materializeInheritedRule(item)
  if (index !== undefined) moveRule(index, offset)
}

function updateDisplayRuleEnabled(item: Pick<DisplayRule, 'inherited' | 'localIndex' | 'rule'>, enabled: boolean): void {
  const index = materializeInheritedRule(item)
  if (index === undefined) return
  rules.value[index].enabled = enabled
}

function updateDisplayRuleField<K extends keyof AccountErrorPolicyRuleForm>(
  item: Pick<DisplayRule, 'inherited' | 'localIndex' | 'rule'>,
  field: K,
  value: AccountErrorPolicyRuleForm[K]
): void {
  const index = materializeInheritedRule(item)
  if (index === undefined) return
  rules.value[index][field] = value
}

function removeDisplayRule(item: Pick<DisplayRule, 'inherited' | 'localIndex' | 'rule'>): void {
  if (item.inherited) {
    if (!('id' in item.rule)) return
    errorHandlingRuleOverrides.value = [{ system_rule_id: item.rule.id as 'system.upstream_insufficient_quota', action: 'delete' }]
    activeRuleKeys.value = []
    return
  }
  removeRule(item.localIndex)
}

function moveRule(index: number, offset: number) {
  if (props.readonly) return
  const nextIndex = index + offset
  if (nextIndex < 0 || nextIndex >= rules.value.length) return
  const [rule] = rules.value.splice(index, 1)
  rules.value.splice(nextIndex, 0, rule)
  errorHandlingRuleOverrides.value = errorHandlingRuleOverrides.value.map((item) => {
    if (item.action !== 'replace' || item.rule_index === undefined) return item
    if (item.rule_index === index) return { ...item, rule_index: nextIndex }
    if (index < nextIndex && item.rule_index > index && item.rule_index <= nextIndex) return { ...item, rule_index: item.rule_index - 1 }
    if (index > nextIndex && item.rule_index >= nextIndex && item.rule_index < index) return { ...item, rule_index: item.rule_index + 1 }
    return item
  })
  activeRuleKeys.value = [replacementRuleKey(nextIndex) ?? ruleKey(nextIndex)]
}

function normalizePriorities() {
  if (props.readonly) return
  rules.value = normalizeAccountErrorPolicyPriorities(rules.value)
}

function expandAllRules() {
  activeRuleKeys.value = displayRules.value.map((item) => item.key)
}

function collapseAllRules() {
  activeRuleKeys.value = []
}

</script>

<style scoped>
.error-policy-shell {
  border: 1px solid var(--juhe-border-strong);
  border-radius: 16px;
  background: linear-gradient(180deg, var(--juhe-surface-soft) 0%, var(--juhe-surface) 100%);
}

.error-policy-collapse {
  border: 0;
  background: transparent;
}

.error-policy-collapse :deep(.ant-collapse-item) {
  border-bottom: 0;
}

.error-policy-collapse :deep(.ant-collapse-header) {
  align-items: center !important;
  padding: 12px 16px !important;
}

.error-policy-collapse :deep(.ant-collapse-content) {
  border-top: 1px solid var(--juhe-border);
  background: transparent;
}

.error-policy-collapse :deep(.ant-collapse-content-box) {
  padding: 12px 16px 16px !important;
}

.policy-summary {
  display: flex;
  width: 100%;
  min-width: 0;
  flex-direction: column;
  align-items: stretch;
  gap: 8px;
}

.policy-title-row {
  display: flex;
  min-width: 0;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.policy-title-row h4 {
  margin: 0;
  color: var(--juhe-fg);
  font-size: 16px;
}

.policy-title-text {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.help-icon {
  color: var(--juhe-faint);
  cursor: help;
  font-size: 14px;
}

.help-icon:hover {
  color: var(--juhe-accent);
}

.error-policy-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-start;
  gap: 6px;
}

.rule-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 6px;
}

.policy-content {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.rule-collapse {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.rule-collapse :deep(.ant-collapse-item) {
  overflow: hidden;
  border: 1px solid var(--juhe-border);
  border-radius: 12px !important;
  background: var(--juhe-surface);
}

.rule-collapse :deep(.ant-collapse-header) {
  align-items: flex-start !important;
  min-height: 42px;
  padding: 7px 10px !important;
}

.rule-collapse :deep(.ant-collapse-header-text) {
  min-width: 0;
}

.rule-collapse :deep(.ant-collapse-extra) {
  flex: 0 0 auto;
  margin-inline-start: 12px;
}

.rule-collapse :deep(.ant-collapse-content-box) {
  padding: 10px 12px 12px !important;
  border-top: 1px solid var(--juhe-border);
}

.rule-panel.disabled {
  opacity: 0.72;
}

.rule-summary {
  display: flex;
  width: 100%;
  min-width: 0;
  flex-direction: column;
  align-items: stretch;
  gap: 4px;
}

.rule-summary-main {
  display: flex;
  min-width: 0;
  align-items: center;
  gap: 8px;
}

.rule-summary-main strong {
  overflow: hidden;
  max-width: 180px;
  color: var(--juhe-fg);
  font-size: 13px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rule-condition-summary {
  display: block;
  min-width: 0;
  max-width: 100%;
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 18px;
  overflow-wrap: anywhere;
  word-break: break-word;
  white-space: normal;
}

.priority-tag {
  margin-inline-end: 0;
}

.rule-editor {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 12px;
}

.error-rule-grid.compact {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.matcher-grid {
  grid-template-columns: repeat(4, minmax(0, 1fr));
}

.rule-editor :deep(.ant-form-item) {
  margin-bottom: 10px;
}

.rule-editor :deep(.ant-form-item-label) {
  padding-bottom: 2px;
}

.compact-empty {
  padding: 12px 0;
}

.policy-guide {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.policy-guide :deep(.ant-table-wrapper) {
  overflow-x: auto;
}

.guide-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.guide-section h4 {
  margin: 0;
  color: var(--juhe-fg);
  font-size: 14px;
}

.guide-note {
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 20px;
}

.guide-code {
  overflow-x: auto;
  margin: 0;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface-soft);
  padding: 12px;
  color: var(--juhe-fg-soft);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12px;
  line-height: 20px;
}

@media (max-width: 992px) {
  .error-policy-actions,
  .rule-actions {
    justify-content: flex-start;
  }

  .form-grid,
  .error-rule-grid.compact,
  .matcher-grid {
    grid-template-columns: 1fr;
  }

}
</style>
