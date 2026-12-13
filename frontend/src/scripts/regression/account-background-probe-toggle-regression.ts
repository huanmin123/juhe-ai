import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

import type { AccountListItem } from '@/types/domain'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import { buildAccountSavePayload, buildAccountUpdatePayload, validateAccountSaveForm } from '../../views/accounts/accountSavePayload'
import {
  accountManualModeTag,
  accountManualModeTooltipText,
  accountStatusColor,
  accountStatusText,
  accountStatusTooltipLines
} from '../../views/accounts/accountFormatters'
import { testProviderDefinitions } from '../../views/accounts/__testkit__/providerFixtures'

const providers = testProviderDefinitions()

const modalSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountEditModal.vue', import.meta.url)), 'utf8')
const statusTagSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountStatusTag.vue', import.meta.url)), 'utf8')
const healthViewSource = readFileSync(fileURLToPath(new URL('../../views/ai-health/AiHealthView.vue', import.meta.url)), 'utf8')
const healthTypesSource = readFileSync(fileURLToPath(new URL('../../types/domain/usage-stats.ts', import.meta.url)), 'utf8')
const menuActionsSource = readFileSync(fileURLToPath(new URL('../../views/accounts/useAccountMenuActions.ts', import.meta.url)), 'utf8')
const balanceSectionSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountBalanceQuerySection.vue', import.meta.url)), 'utf8')
const payloadSource = readFileSync(fileURLToPath(new URL('../../views/accounts/accountSavePayload.ts', import.meta.url)), 'utf8')

// ---- 表单默认值与保存载荷（总开关设计 §2/§8）----

const form = defaultAccountForm('gpt', 'openai', providers)
assert.equal(form.backgroundProbeEnabled, true, '新账户后台自动探测必须默认开启')
assert.equal(form.status, 'pending_test', '开启后台探测的新账户保持默认待检查语义不变')

const savePayload = buildAccountSavePayload({
  accounts: [],
  form,
  errorPolicyRules: [],
  responseInspectionRules: []
})
assert.equal(savePayload.backgroundProbeEnabled, true, '创建 payload 必须携带后台自动探测开启值')
assert.equal('backgroundProbeEnabled' in buildAccountUpdatePayload(savePayload), true, '编辑 payload 构造必须透传后台自动探测（PATCH delta 再按基线差量裁剪）')

const manualForm = defaultAccountForm('gpt', 'openai', providers)
manualForm.name = '手动模式载荷回归'
manualForm.groupId = 'grp-test'
manualForm.apiKey = 'sk-test'
manualForm.baseUrl = 'https://api.openai.com/v1'
manualForm.supportedModels = [{ model: 'gpt-5.4-mini', matchMode: 'exact' }]
manualForm.healthCheckModel = 'gpt-5.4-mini'
manualForm.backgroundProbeEnabled = false
manualForm.status = 'active'
const manualSavePayload = buildAccountSavePayload({
  accounts: [],
  form: manualForm,
  errorPolicyRules: [],
  responseInspectionRules: []
})
assert.equal(manualSavePayload.backgroundProbeEnabled, false, '手动模式创建 payload 必须携带关闭值')
assert.equal(buildAccountUpdatePayload(manualSavePayload).backgroundProbeEnabled, false, '手动模式编辑 payload 必须保留关闭值')

// 2026-11-21 统一账户表单：后台自动探测总开关对非对话域统一适用（媒体域 +
// 向量/重排域），六能力域的创建/编辑载荷都必须携带该键。
for (const domain of ['audio', 'video', 'image', 'embedding', 'rerank'] as const) {
  const mediaForm = defaultAccountForm('qwen', 'openai', providers)
  mediaForm.capabilityDomain = domain
  mediaForm.name = '媒体域载荷回归'
  mediaForm.groupId = 'grp-test'
  mediaForm.apiKey = 'sk-media'
  mediaForm.baseUrl = 'https://dashscope.aliyuncs.com/compatible-mode/v1'
  mediaForm.supportedModels = [{ model: 'qwen-tts', matchMode: 'exact' }]
  mediaForm.healthCheckModel = 'qwen-tts'
  mediaForm.backgroundProbeEnabled = false
  const mediaPayload = buildAccountSavePayload({
    accounts: [],
    form: mediaForm,
    errorPolicyRules: [],
    responseInspectionRules: []
  })
  assert.equal(mediaPayload.backgroundProbeEnabled, false, `${domain} 域创建 payload 必须携带后台自动探测键`)
  assert.equal(buildAccountUpdatePayload(mediaPayload).backgroundProbeEnabled, false, `${domain} 域编辑 payload 必须保留后台自动探测键`)
}

// ---- 手动模式提交拦截（总开关设计 §4 二态状态门禁）----

const pendingManualForm = defaultAccountForm('gpt', 'openai', providers)
pendingManualForm.name = '手动模式待检查拦截回归'
pendingManualForm.groupId = 'grp-test'
pendingManualForm.apiKey = 'sk-test'
pendingManualForm.baseUrl = 'https://api.openai.com/v1'
pendingManualForm.supportedModels = [{ model: 'gpt-5.4-mini', matchMode: 'exact' }]
pendingManualForm.healthCheckModel = 'gpt-5.4-mini'
pendingManualForm.backgroundProbeEnabled = false
pendingManualForm.status = 'pending_test'
pendingManualForm.statusSelectionExplicit = true
assert.equal(
  validateAccountSaveForm({
    form: pendingManualForm,
    hasAuthSession: false,
    errorPolicyRules: [],
    responseInspectionRules: [],
    providers: providers
  }),
  '手动模式不适用待检查状态：请选择可调度或停用',
  '手动模式显式选择待检查必须在提交前被拦截'
)
// 非显式选择（异常账户装载映射）不拦截：PATCH 不携带 status，行为零变化。
pendingManualForm.statusSelectionExplicit = false
assert.equal(
  validateAccountSaveForm({
    form: pendingManualForm,
    hasAuthSession: false,
    errorPolicyRules: [],
    responseInspectionRules: [],
    providers: providers
  }),
  undefined,
  '手动模式下未显式选择状态的过程态账户必须允许保存其他字段'
)
pendingManualForm.status = 'active'
assert.equal(
  validateAccountSaveForm({
    form: pendingManualForm,
    hasAuthSession: false,
    errorPolicyRules: [],
    responseInspectionRules: [],
    providers: providers
  }),
  undefined,
  '手动模式可调度状态应放行'
)

// ---- 二态状态映射（总开关设计 §4/§9）----

assert.equal(accountStatusText(manualAccountFixture({ status: 'active' })), '正常', '手动模式正常账户必须显示「正常」')
assert.equal(accountStatusColor(manualAccountFixture({ status: 'active' })), 'green', '手动模式正常账户必须显示绿色')
assert.equal(accountStatusText(manualAccountFixture({ status: 'error' })), '异常', '手动模式异常账户必须显示「异常」')
assert.equal(accountStatusColor(manualAccountFixture({ status: 'error' })), 'red', '手动模式异常账户必须显示红色')
assert.equal(accountStatusText(manualAccountFixture({ status: 'disabled' })), '停用', '手动模式停用账户必须显示「停用」')
assert.equal(accountStatusColor(manualAccountFixture({ status: 'disabled' })), 'default', '手动模式停用账户必须显示灰色')
// 过程态抑制：手动模式不得展示待检查/临时不可调用/限流中/质量隔离等过程态标签。
for (const status of ['pending_test', 'temporary_unavailable', 'rate_limited', 'quality_isolated'] as const) {
  assert.notEqual(accountStatusText(manualAccountFixture({ status })), '待检查', `手动模式 ${status} 不得显示待检查过程态`)
}
// 正交状态（授权/到期/额度）保持现有展示（总开关设计 §9）。
assert.equal(
  accountStatusText(manualAccountFixture({ status: 'active', authorizationExpiresAt: '2020-01-01T00:00:00.000Z', authorizationStatus: 'expired', accessType: 'authorized' })),
  '授权到期',
  '手动模式授权到期必须保留现有展示'
)
assert.equal(
  // 2026-12-09 时钟域分离：到期判定只信服务器现算的 effectiveAvailability，不再由前端比较 accountExpiresAt。
  accountStatusText(manualAccountFixture({
    status: 'active',
    effectiveAvailability: { available: false, status: 'instance_expired', label: '账户到期', color: 'red' }
  })),
  '账户到期',
  '手动模式账户到期必须保留现有展示'
)
// 开关缺省（旧数据未返回）按开启处理，行为零变化。
assert.equal(accountStatusText(accountFixture({ status: 'temporary_unavailable' })), '临时不可调用', '缺省开关的临时不可调用账户保持现有文案')
assert.equal(accountStatusText(accountFixture({ status: 'active' })), '可调度', '缺省开关的正常账户保持「可调度」文案')
// 2026-11-21 统一账户表单：手动模式二态映射与「手动」标签对全部能力域生效。
for (const domain of ['audio', 'video', 'image', 'embedding', 'rerank'] as const) {
  const mediaAccount = accountFixture({ status: 'active', backgroundProbeEnabled: false, capabilityDomain: domain })
  assert.equal(accountStatusText(mediaAccount), '正常', `${domain} 域手动账户必须套用手动模式二态映射`)
  assert.equal(accountManualModeTag(mediaAccount)?.label, '手动', `${domain} 域手动账户必须显示「手动」标签`)
}

// ---- 状态 tooltip（总开关设计 §9）----

const manualTooltip = accountStatusTooltipLines(manualAccountFixture({
  status: 'active',
  availabilityPresentation: {
    status: 'available',
    label: '可调度',
    probe: {
      kind: 'health_check',
      lastObservation: { observationId: 'manual-tooltip', attemptedAt: '2026-10-30T01:00:00.000Z', result: 'success' },
      schedule: { state: 'scheduled', nextAttemptAt: '2099-10-30T02:00:00.000Z' }
    }
  }
}))
assertTrue(manualTooltip.some((line) => line.includes('主动探测：已关闭（仅真实流量，手动恢复）')), '手动模式 tooltip 必须显示主动探测关闭提示')
assertTrue(manualTooltip.some((line) => line.includes('（关闭前）')), '手动模式历史检查时间必须标注关闭前')
assertTrue(!manualTooltip.some((line) => line.includes('下次检查')), '手动模式 tooltip 不得输出下次检查')
const enabledTooltip = accountStatusTooltipLines(accountFixture({
  availabilityPresentation: {
    status: 'available',
    label: '可调度',
    probe: {
      kind: 'health_check',
      lastObservation: { observationId: 'enabled-tooltip', attemptedAt: '2026-10-30T01:00:00.000Z', result: 'success' },
      schedule: { state: 'scheduled', nextAttemptAt: '2099-10-30T02:00:00.000Z' }
    }
  }
}))
assertTrue(enabledTooltip.some((line) => line.includes('下次检查')), '开启探测的账户 tooltip 保持下次检查展示')
assertTrue(!enabledTooltip.some((line) => line.includes('（关闭前）')), '开启探测的账户不得标注关闭前')

// ---- 列表「手动」标签（总开关设计 §9）----

const manualTag = accountManualModeTag(manualAccountFixture({ status: 'active' }))
assert.equal(manualTag?.color, 'default', '手动标签必须使用灰色 default')
assert.equal(manualTag?.label, '手动', '手动标签文案必须为「手动」')
assert.equal(accountManualModeTag(accountFixture({ status: 'active' })), undefined, '开启探测的账户不得显示手动标签')
for (const domain of ['audio', 'video', 'image', 'embedding', 'rerank'] as const) {
  assert.equal(
    accountManualModeTag(accountFixture({ status: 'active', backgroundProbeEnabled: false, capabilityDomain: domain }))?.label,
    '手动',
    `${domain} 域手动账户必须显示手动标签`
  )
}
assertTrue(accountManualModeTooltipText(manualAccountFixture({ status: 'active' })).includes('异常需手动处理'), '手动标签 tooltip 必须说明异常需手动处理')

// ---- 表单模板断言（总开关设计 §4/§7，两段模板分支都要）----

const toggleBindings = modalSource.match(/v-model:checked="form\.backgroundProbeEnabled"/g) ?? []
assert.equal(toggleBindings.length, 2, '编辑态与创建态两段稳定性卡都必须渲染后台自动探测总开关')
assert.match(modalSource, /v-model:checked="form\.backgroundProbeEnabled"/, '总开关必须绑定 form.backgroundProbeEnabled')
assert.match(modalSource, /manualProbeMode/, '手动模式判定必须由表单总开关驱动')
assert.match(modalSource, /:disabled="authorizedEditing \|\| manualProbeMode"/, '持续恢复探活子开关必须在手动模式下置灰')
assert.match(modalSource, /仅在后台自动探测开启时生效/, '子开关置灰必须提示仅后台自动探测开启时生效')
assert.match(modalSource, /手动模式不适用锁死/, '手动模式必须显示锁死不适用提示')
assert.doesNotMatch(modalSource, /v-if="manualProbeMode" class="lock-config-fields"/, '手动模式不得渲染锁死配置字段')
assert.match(modalSource, /手动模式 · 探活/, '稳定性卡摘要必须以手动模式前缀展示')
assert.match(modalSource, /将清除待检查\/冷却\/限流状态；质量隔离转为异常；自动取消特供并释放名额；自动解除锁死/, '关闭总开关确认框必须列出归一化后果')
assert.match(modalSource, /重新开启后将安排一次即时健康检查/, '重新开启总开关必须提示即时健康检查')
assert.match(modalSource, /onCancel[\s\S]*backgroundProbeEnabled = true/, '取消确认必须回弹总开关')
assert.match(modalSource, /statusSegmentedOptions/, '编辑态标题状态选项必须按手动模式收敛')
assert.match(modalSource, /label: '正常', value: 'active'/, '手动模式状态选项必须提供正常')
assert.match(modalSource, /disabled: true/, '异常状态必须以只读禁用项回显')

// 2026-11-21 统一账户表单：所有能力域共用三步向导，总开关在媒体域同样渲染；
// 只有真正对话专属的持续恢复探活/锁死按域隐藏。
assert.doesNotMatch(modalSource, /<AccountMediaForm|AccountMediaForm\.vue/, '媒体域独立表单已退役')
assert.match(payloadSource, /backgroundProbeEnabled: input\.form\.backgroundProbeEnabled/, '统一保存载荷必须携带后台自动探测键')
assert.match(modalSource, /v-if="!isMediaDomain" class="form-section probe-toggle-row"/, '媒体域必须隐藏持续恢复探活（对话专属）')
assert.match(modalSource, /v-if="!isMediaDomain" class="form-section lock-config-row"/, '媒体域必须隐藏账户锁死（对话专属）')
// 余额查询卡片不纳入本开关（总开关设计 §12）。
assert.doesNotMatch(balanceSectionSource, /backgroundProbe/, '余额查询组件不得引用后台自动探测开关')
assert.match(payloadSource, /backgroundProbeEnabled: input\.form\.backgroundProbeEnabled/, '保存载荷对全部能力域统一携带总开关键')

// ---- 列表状态标签组件断言 ----

assert.match(statusTagSource, /accountManualModeTag/, '状态标签组件必须渲染手动标签')
assert.match(statusTagSource, /v-if="account\.expeditedRecoveryEnabled && !manualModeTag"/, '手动模式必须隐藏特供徽章')
// 2026-12-11 BUG-0387：Tooltip 只挂各自标签，禁止嵌套（外层包住整组会让多个标签提示同时弹出）。
assert.match(statusTagSource, /<a-tooltip v-if="tooltipLines\.length" placement="topLeft">[\s\S]*?<StatusTag class="status-tag" :color="accountStatusColor\(account\)"/, '状态详情 tooltip 必须只挂在主状态标签上')
let tooltipDepth = 0
let maxTooltipDepth = 0
for (const match of statusTagSource.matchAll(/<(\/?)a-tooltip\b/g)) {
  tooltipDepth += match[1] === '/' ? -1 : 1
  maxTooltipDepth = Math.max(maxTooltipDepth, tooltipDepth)
}
assert.equal(maxTooltipDepth, 1, '状态标签组件禁止嵌套 a-tooltip（嵌套会让相邻标签的提示同时弹出）')

// ---- 健康监控页断言（总开关设计 §9）----

assert.match(healthTypesSource, /backgroundProbeEnabled\?: boolean/, '健康监控行类型必须携带后台自动探测字段')
assert.match(healthViewSource, /probeDisabled\(account\)/, '健康页必须按后台自动探测字段判定手动模式')
assert.match(healthViewSource, /<a-tag v-if="probeDisabled\(account\)" color="default">手动<\/a-tag>/, '健康页账户卡片必须显示灰色手动标签')
assert.match(healthViewSource, /最近独立检查（关闭前）/, '健康页历史检查必须标注关闭前')
assert.match(healthViewSource, /'主动探测' : '下次独立检查'/, '健康页手动账户必须显示主动探测标签')
assert.match(healthViewSource, /'已关闭' : formatDateTime\(account\.nextHealthCheckAt\)/, '健康页手动账户必须显示主动探测已关闭')
assert.match(healthViewSource, /if \(status === 'active'\) return '正常'/, '健康页手动账户状态必须显示正常')

// ---- 列表操作断言（总开关设计 §7 功能可用性）----

assert.match(menuActionsSource, /手动模式不适用锁死/, '手动账户锁死操作必须提示不适用')
assert.match(menuActionsSource, /手动模式不适用特供恢复/, '手动账户特供操作必须提示不适用')
assert.match(menuActionsSource, /accountBackgroundProbeDisabled\(account\) \|\| isAuthorizedAccount\(account\) \|\| !isPendingHealthCheckFailed\(account\)/, '手动账户重新检查入口必须拦截')

console.log('后台自动探测总开关前端回归通过：默认值、保存载荷（全能力域统一携带）、手动模式提交拦截、二态状态映射、tooltip、手动标签、表单两段分支、媒体域复用统一向导、健康页展示、列表操作拦截')

// ---- fixtures 与断言助手 ----

function accountFixture(overrides: Partial<AccountListItem> = {}): AccountListItem {
  return {
    id: 'account_background_probe_regression',
    driverCode: 'gpt',
    name: '总开关回归账户',
    type: 'api_key',
    status: 'active',
    concurrencyLimit: 1,
    rpmLimit: 0,
    currentConcurrency: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    schedulable: true,
    todayUsage: { requestCount: 0, totalTokens: 0, totalCost: 0 },
    ...overrides
  }
}

function manualAccountFixture(overrides: Partial<AccountListItem> = {}): AccountListItem {
  return accountFixture({ backgroundProbeEnabled: false, ...overrides })
}

function assertTrue(value: boolean, message: string): void {
  if (!value) throw new Error(message)
}
