import { strict as assert } from 'node:assert'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import { api } from '../../api/client'
import {
  accountBatchEditContextFieldsForForm,
  accountBatchEditFieldLabels,
  buildAccountBatchEditRequest,
  createAccountBatchEditForm,
  intersectAccountSupportedEndpointModes
} from '../../views/accounts/accountBatchEditForm'
import { loadAccountProviderModelOptionsResource } from '../../views/accounts/useAccountProviderModelOptions'
import type { AccountBatchEditContextItem, AccountSupportedEndpointMode } from '../../types/domain'

const accounts = [
  accountFixture('account_batch_frontend_a', 3),
  accountFixture('account_batch_frontend_b', 7)
]
const currentDir = dirname(fileURLToPath(import.meta.url))
const frontendRoot = resolve(currentDir, '../../..')
const form = createAccountBatchEditForm()
form.enabled.tags = true
form.tags = ['生产', ' 生产 ', '回归']
form.enabled.proxyPoolId = true
form.proxyPoolId = null
form.enabled.supportedModels = true
form.supportedModels = [
  { model: 'gpt-5.5', matchMode: 'exact' },
  { model: 'gpt-5.4', matchMode: 'exact' },
  { model: 'gpt-5.5', matchMode: 'exact' },
  { model: 'gpt-5.*', matchMode: 'prefix' }
]
form.enabled.healthCheckModel = true
form.healthCheckModel = 'gpt-5.4'
form.enabled.serviceTierOverride = true
form.serviceTierOverride = ''

const result = buildAccountBatchEditRequest(accounts, form)
assert.ok(result.payload, result.message)
assert.deepEqual(result.payload?.targets, [
  { accountId: accounts[0].id, configRevision: 3 },
  { accountId: accounts[1].id, configRevision: 7 }
], '批量编辑必须携带每个账户的最新配置版本')
assert.deepEqual(result.payload?.updates.tags, { enabled: true, value: ['生产', '回归'] }, '标签应去重后直接覆盖')
assert.deepEqual(result.payload?.updates.proxyPoolId, { enabled: true, value: null }, '清空代理池必须和未勾选区分')
assert.deepEqual(
  result.payload?.updates.supportedModels,
  {
    enabled: true,
    value: [
      { model: 'gpt-5.5', matchMode: 'exact' },
      { model: 'gpt-5.4', matchMode: 'exact' },
      { model: 'gpt-5.*', matchMode: 'prefix' }
    ]
  },
  '支持项应按对象数组去重后直接覆盖（含通配模式）'
)
assert.deepEqual(result.payload?.updates.healthCheckModel, { enabled: true, value: 'gpt-5.4' }, '检查模型应单独提交')
assert.deepEqual(result.payload?.updates.serviceTierOverride, { enabled: true, value: '' }, '空 GPT 覆盖表示明确清除')
assert.equal(result.payload?.updates.priority, undefined, '未勾选字段不得进入请求')

// ---- rpmLimit 三态字段（RPM 设计 §6.4）：开关 + 数值，0 = 不限制 ----

assert.equal(accountBatchEditFieldLabels.rpmLimit, '每分钟请求上限', '批量字段摘要必须使用每分钟请求上限统一文案')
const rpmForm = createAccountBatchEditForm()
assert.equal(rpmForm.rpmLimit, 0, 'RPM 默认值必须为 0（不限制），不套用并发默认值')
assert.equal(rpmForm.enabled.rpmLimit, false, 'RPM 默认不勾选')
assert.equal(buildAccountBatchEditRequest(accounts, rpmForm).payload?.updates.rpmLimit, undefined, '未勾选 RPM 不得进入请求')
rpmForm.enabled.rpmLimit = true
rpmForm.rpmLimit = 60
assert.deepEqual(
  buildAccountBatchEditRequest(accounts, rpmForm).payload?.updates.rpmLimit,
  { enabled: true, value: 60 },
  '勾选 RPM 必须按覆盖值进入 updates'
)
const invalidRpmForm = createAccountBatchEditForm()
invalidRpmForm.enabled.rpmLimit = true
invalidRpmForm.rpmLimit = -1
assert.equal(
  buildAccountBatchEditRequest(accounts, invalidRpmForm).message,
  '每分钟请求上限必须是大于等于 0 的整数',
  'RPM 必须校验为非负整数'
)

const invalidHealthForm = createAccountBatchEditForm()
invalidHealthForm.enabled.supportedModels = true
invalidHealthForm.supportedModels = [{ model: 'gpt-5.5', matchMode: 'exact' }]
invalidHealthForm.enabled.healthCheckModel = true
invalidHealthForm.healthCheckModel = 'gpt-5.4'
assert.equal(
  buildAccountBatchEditRequest(accounts, invalidHealthForm).message,
  '检查模型必须属于本次覆盖的精确支持模型',
  '支持模型与检查模型必须按最终快照校验'
)

// ---- 扩展批量字段（AI 账户批量编辑设计 §4.1/§4.2/§6）：协议 / 探活 / 锁死 / 余额 / 覆盖 ----

const protocolCandidates = ['chat_completions', 'responses', 'messages', 'generate_content']
const protocolAccounts = [
  accountFixture('account_batch_protocol_a', 21, ['chat_json', 'chat_sse'], { protocolFace: 'chat_completions', protocols: ['chat_completions'] }),
  accountFixture('account_batch_protocol_b', 23, ['chat_json', 'chat_sse'], { protocolFace: 'chat_completions', protocols: ['chat_completions'] })
]

// 支持协议 + 检查协议：归一去重后整组覆盖；检查协议必须属于本次支持协议。
const protocolForm = createAccountBatchEditForm()
protocolForm.enabled.protocols = true
protocolForm.protocols = ['Chat_Completions', 'responses', 'responses']
protocolForm.enabled.testProtocol = true
protocolForm.testProtocol = 'Responses'
const protocolResult = buildAccountBatchEditRequest(protocolAccounts, protocolForm, {
  capabilityDomain: 'chat',
  protocolFaceCandidates: protocolCandidates
})
assert.ok(protocolResult.payload, protocolResult.message)
assert.deepEqual(
  protocolResult.payload?.updates.protocols,
  { enabled: true, value: ['chat_completions', 'responses'] },
  '支持协议必须归一去重后整组覆盖'
)
assert.deepEqual(
  protocolResult.payload?.updates.testProtocol,
  { enabled: true, value: 'responses' },
  '检查协议必须归一后提交'
)

// 支持协议非空，且每值必须来自当前供应商声明面候选。
const emptyProtocolsForm = createAccountBatchEditForm()
emptyProtocolsForm.enabled.protocols = true
assert.equal(
  buildAccountBatchEditRequest(protocolAccounts, emptyProtocolsForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates }).message,
  '请选择至少一个支持协议',
  '支持协议留空不允许保存'
)
const outOfCandidateForm = createAccountBatchEditForm()
outOfCandidateForm.enabled.protocols = true
outOfCandidateForm.protocols = ['chat_completions', 'nonexistent_face']
assert.match(
  buildAccountBatchEditRequest(protocolAccounts, outOfCandidateForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates }).message ?? '',
  /支持协议必须来自当前供应商声明面/,
  '协议值越出声明面候选时必须拒绝'
)
const testProtocolOutsideForm = createAccountBatchEditForm()
testProtocolOutsideForm.enabled.protocols = true
testProtocolOutsideForm.protocols = ['chat_completions']
testProtocolOutsideForm.enabled.testProtocol = true
testProtocolOutsideForm.testProtocol = 'responses'
assert.equal(
  buildAccountBatchEditRequest(protocolAccounts, testProtocolOutsideForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates }).message,
  '检查协议必须属于支持协议',
  '检查协议必须属于本次支持协议'
)

// 只改支持协议不改检查协议：任一账户现有协议面不在新集合内则整批拒绝；补勾检查协议后放行。
const staleFaceAccounts = [
  accountFixture('account_batch_stale_a', 31, ['messages_json', 'messages_sse'], { protocolFace: 'messages', protocols: ['messages'] }),
  accountFixture('account_batch_stale_b', 33, ['messages_json', 'messages_sse'], { protocolFace: 'messages', protocols: ['messages'] })
]
const staleFaceForm = createAccountBatchEditForm()
staleFaceForm.enabled.protocols = true
staleFaceForm.protocols = ['chat_completions']
assert.equal(
  buildAccountBatchEditRequest(staleFaceAccounts, staleFaceForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates }).message,
  '现有检查协议不属于新的支持协议：请同时勾选检查协议',
  '只覆盖支持协议时必须校验各账户现有检查协议'
)
staleFaceForm.enabled.testProtocol = true
staleFaceForm.testProtocol = 'chat_completions'
assert.ok(
  buildAccountBatchEditRequest(staleFaceAccounts, staleFaceForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates }).payload,
  '同时覆盖检查协议后放行协议整组覆盖'
)

// 只改检查协议不改支持协议：必须落在每个目标账户现有支持协议集合内，且支持协议键不出现。
const testProtocolOnlyAccounts = [
  accountFixture('account_batch_tp_a', 41, ['chat_json', 'chat_sse'], { protocolFace: 'chat_completions', protocols: ['chat_completions', 'responses'] }),
  accountFixture('account_batch_tp_b', 43, ['chat_json', 'chat_sse'], { protocolFace: 'chat_completions', protocols: ['chat_completions', 'responses'] })
]
const testProtocolOnlyForm = createAccountBatchEditForm()
testProtocolOnlyForm.enabled.testProtocol = true
testProtocolOnlyForm.testProtocol = 'responses'
const testProtocolOnlyResult = buildAccountBatchEditRequest(testProtocolOnlyAccounts, testProtocolOnlyForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates })
assert.ok(testProtocolOnlyResult.payload, testProtocolOnlyResult.message)
assert.equal(testProtocolOnlyResult.payload?.updates.protocols, undefined, '未勾选支持协议时不得提交 protocols')
assert.deepEqual(
  testProtocolOnlyResult.payload?.updates.testProtocol,
  { enabled: true, value: 'responses' },
  '只改检查协议时按归一值提交'
)
testProtocolOnlyForm.testProtocol = 'messages'
assert.equal(
  buildAccountBatchEditRequest(testProtocolOnlyAccounts, testProtocolOnlyForm, { capabilityDomain: 'chat', protocolFaceCandidates: protocolCandidates }).message,
  '检查协议必须属于支持协议',
  '只改检查协议时必须落在各账户现有支持协议集合内'
)

// 非 chat 域一律拦截协议字段（后端同文案 400）。
assert.equal(
  buildAccountBatchEditRequest(protocolAccounts, { ...protocolForm }, { capabilityDomain: 'embedding', protocolFaceCandidates: protocolCandidates }).message,
  '非对话域不支持协议编辑',
  '协议字段只在 chat 域允许'
)

// 探活开关 + 手动模式冲突。
const probeForm = createAccountBatchEditForm()
probeForm.enabled.backgroundProbeEnabled = true
probeForm.backgroundProbeEnabled = false
probeForm.enabled.temporaryUnavailableContinuousProbeEnabled = true
probeForm.temporaryUnavailableContinuousProbeEnabled = true
assert.equal(
  buildAccountBatchEditRequest(accounts, probeForm).message,
  '手动模式不适用持续恢复探活',
  '手动模式下开启持续恢复探活必须拒绝'
)
probeForm.temporaryUnavailableContinuousProbeEnabled = false
const probeResult = buildAccountBatchEditRequest(accounts, probeForm)
assert.ok(probeResult.payload, probeResult.message)
assert.deepEqual(probeResult.payload?.updates.backgroundProbeEnabled, { enabled: true, value: false }, '后台自动探测按布尔覆盖提交')
assert.deepEqual(
  probeResult.payload?.updates.temporaryUnavailableContinuousProbeEnabled,
  { enabled: true, value: false },
  '持续恢复探活按布尔覆盖提交'
)
const untouchedForm = createAccountBatchEditForm()
untouchedForm.enabled.notes = true
untouchedForm.notes = 'x'
const untouchedResult = buildAccountBatchEditRequest(accounts, untouchedForm)
assert.equal(untouchedResult.payload?.updates.backgroundProbeEnabled, undefined, '未勾选后台自动探测不得进入请求')
assert.equal(untouchedResult.payload?.updates.temporaryUnavailableContinuousProbeEnabled, undefined, '未勾选持续恢复探活不得进入请求')

// 锁死配置：同一勾选下两键同时提交 + 整数范围校验。
const lockForm = createAccountBatchEditForm()
lockForm.enabled.lockConfig = true
lockForm.lockDeathTimeoutSeconds = 600
lockForm.lockRetryIntervalSeconds = 10
const lockResult = buildAccountBatchEditRequest(accounts, lockForm)
assert.ok(lockResult.payload, lockResult.message)
assert.deepEqual(lockResult.payload?.updates.lockDeathTimeoutSeconds, { enabled: true, value: 600 }, '锁死死期随锁死勾选提交')
assert.deepEqual(lockResult.payload?.updates.lockRetryIntervalSeconds, { enabled: true, value: 10 }, '锁死重试间隔随锁死勾选提交')
const invalidLockForm = createAccountBatchEditForm()
invalidLockForm.enabled.lockConfig = true
invalidLockForm.lockDeathTimeoutSeconds = 10
assert.equal(
  buildAccountBatchEditRequest(accounts, invalidLockForm).message,
  '锁死死期必须是 30..3600 秒的整数',
  '锁死死期必须校验 30..3600 整数范围'
)
invalidLockForm.lockDeathTimeoutSeconds = 300
invalidLockForm.lockRetryIntervalSeconds = 1
assert.equal(
  buildAccountBatchEditRequest(accounts, invalidLockForm).message,
  '锁死重试间隔必须是 5..30 秒的整数',
  '锁死重试间隔必须校验 5..30 整数范围'
)

// 上游余额查询：enabled 与 config（config 仅启用时提交）。
const balanceForm = createAccountBatchEditForm()
balanceForm.enabled.balanceQuery = true
balanceForm.balanceQueryEnabled = true
balanceForm.balanceQueryAdapter = 'builtin'
balanceForm.balanceQueryIntervalMinutes = 5
const balanceResult = buildAccountBatchEditRequest(accounts, balanceForm)
assert.ok(balanceResult.payload, balanceResult.message)
assert.deepEqual(balanceResult.payload?.updates.balanceQueryEnabled, { enabled: true, value: true }, '启用余额查询按布尔覆盖提交')
assert.deepEqual(
  balanceResult.payload?.updates.balanceQueryConfig,
  { enabled: true, value: { adapter: 'builtin', intervalMinutes: 5 } },
  '余额配置必须复用单账户 buildAccountBalancePayload 形状'
)
const balanceOffForm = createAccountBatchEditForm()
balanceOffForm.enabled.balanceQuery = true
balanceOffForm.balanceQueryEnabled = false
const balanceOffResult = buildAccountBatchEditRequest(accounts, balanceOffForm)
assert.ok(balanceOffResult.payload, balanceOffResult.message)
assert.deepEqual(balanceOffResult.payload?.updates.balanceQueryEnabled, { enabled: true, value: false }, '关闭余额查询按布尔覆盖提交')
assert.equal(balanceOffResult.payload?.updates.balanceQueryConfig, undefined, '停用余额查询时不得提交配置')
const invalidBalanceForm = createAccountBatchEditForm()
invalidBalanceForm.enabled.balanceQuery = true
invalidBalanceForm.balanceQueryEnabled = true
invalidBalanceForm.balanceQueryIntervalMinutes = 0
assert.equal(
  buildAccountBatchEditRequest(accounts, invalidBalanceForm).message,
  '余额刷新周期必须是 1 到 10 分钟的整数',
  '余额刷新周期必须校验 1..10 整数范围'
)

// 错误处理规则覆盖随 errorHandlingRules 同批提交；未勾选不出现。
const overrideForm = createAccountBatchEditForm()
overrideForm.enabled.errorHandlingRules = true
overrideForm.errorHandlingRules = []
overrideForm.errorHandlingRuleOverrides = [{ system_rule_id: 'system.upstream_insufficient_quota', action: 'delete' }]
const overrideResult = buildAccountBatchEditRequest(accounts, overrideForm)
assert.ok(overrideResult.payload, overrideResult.message)
assert.deepEqual(
  overrideResult.payload?.updates.errorHandlingRuleOverrides,
  { enabled: true, value: [{ system_rule_id: 'system.upstream_insufficient_quota', action: 'delete' }] },
  '错误处理策略勾选时系统规则覆盖必须原样随同提交'
)
const overridesWithoutRulesForm = createAccountBatchEditForm()
overridesWithoutRulesForm.enabled.notes = true
overridesWithoutRulesForm.notes = 'x'
overridesWithoutRulesForm.errorHandlingRuleOverrides = [{ system_rule_id: 'system.upstream_insufficient_quota', action: 'delete' }]
assert.equal(
  buildAccountBatchEditRequest(accounts, overridesWithoutRulesForm).payload?.updates.errorHandlingRuleOverrides,
  undefined,
  '未勾选错误处理策略时覆盖不得进入请求'
)

// 同批覆盖支持协议时，映射校验仍按账户现有连接能力执行（新增协议的映射需下一批提交）。
const protocolMappingForm = createAccountBatchEditForm()
protocolMappingForm.enabled.protocols = true
protocolMappingForm.protocols = ['messages']
protocolMappingForm.enabled.modelMappings = true
protocolMappingForm.modelMappings = [{
  sourceModel: 'gpt-source',
  sourceMatchMode: 'exact',
  sourceEndpointFamily: 'messages',
  targetSupportedModel: 'gpt-5.5',
  targetEndpointFamily: 'messages',
  enabled: true
}]
assert.ok(
  buildAccountBatchEditRequest(accounts, protocolMappingForm, {
    providerProfile: { protocolCode: 'openai', protocolVersion: 'v1' },
    capabilityDomain: 'chat'
  }).message,
  '同批覆盖支持协议时，映射校验仍按账户现有连接能力执行（新增协议的映射需下一批提交）'
)
protocolMappingForm.protocols = ['chat_completions']
protocolMappingForm.modelMappings[0] = {
  ...protocolMappingForm.modelMappings[0]!,
  sourceEndpointFamily: 'chat_completions',
  targetEndpointFamily: 'chat_completions'
}
assert.ok(
  buildAccountBatchEditRequest(accounts, protocolMappingForm, {
    providerProfile: { protocolCode: 'openai', protocolVersion: 'v1' },
    capabilityDomain: 'chat'
  }).payload,
  '映射协议落在账户现有连接能力内时放行'
)

const differingEndpointModeAccounts = [
  accountFixture('account_batch_frontend_chat', 11, ['chat_sse']),
  accountFixture('account_batch_frontend_responses', 13, ['responses_json'])
]
assert.deepEqual(
  intersectAccountSupportedEndpointModes(differingEndpointModeAccounts),
  [],
  '所选同构账户的目标能力上下文必须取全部账户交集'
)
// 2026-11-07 跨协议退役：映射行只保留单协议（source=target），跨协议组合在结构门拒绝；
// 这组用例改用 Chat 同协议映射锁定「按全部所选账户能力交集校验目标族能力」语义。
const conflictingMappingForm = createAccountBatchEditForm()
conflictingMappingForm.enabled.modelMappings = true
conflictingMappingForm.modelMappings = [{
  sourceModel: 'gpt-source',
  sourceMatchMode: 'exact',
  sourceEndpointFamily: 'chat_completions',
  targetSupportedModel: 'gpt-5.5',
  targetEndpointFamily: 'chat_completions',
  enabled: true
}]
assert.match(
  buildAccountBatchEditRequest(differingEndpointModeAccounts, conflictingMappingForm).message ?? '',
  /Chat Completions.*上游接口能力/,
  '未覆盖接口能力时，批量映射必须按全部所选账户能力交集校验，不能只看首账户'
)

const disabledConflictingMappingForm = createAccountBatchEditForm()
disabledConflictingMappingForm.enabled.modelMappings = true
disabledConflictingMappingForm.modelMappings = conflictingMappingForm.modelMappings.map((mapping) => ({ ...mapping, enabled: false }))
assert.ok(
  buildAccountBatchEditRequest(differingEndpointModeAccounts, disabledConflictingMappingForm).payload,
  '停用映射应允许在目标族能力交集为空时原样提交'
)

const structurallyInvalidDisabledMappingForm = createAccountBatchEditForm()
structurallyInvalidDisabledMappingForm.enabled.modelMappings = true
structurallyInvalidDisabledMappingForm.modelMappings = [{
  sourceModel: 'gpt-source',
  sourceMatchMode: 'exact',
  sourceEndpointFamily: 'chat_completions',
  targetSupportedModel: 'gpt-5.5',
  targetEndpointFamily: 'responses',
  enabled: false
}]
assert.match(
  buildAccountBatchEditRequest(differingEndpointModeAccounts, structurallyInvalidDisabledMappingForm).message ?? '',
  /模型映射客户端协议与上游协议必须一致/,
  '停用映射只豁免目标能力冲突，不能豁免协议结构冲突（跨协议退役后一律拒绝）'
)

// ---- 批量映射：目录仅建议，目标引用账户支持项（P5 根治理）----

// 客户端模型可输入目录外名字：目录缺该模型不再阻止保存（目录不是门禁）。
const outOfCatalogSourceForm = createAccountBatchEditForm()
outOfCatalogSourceForm.enabled.modelMappings = true
outOfCatalogSourceForm.modelMappings = [{
  sourceModel: 'out-of-catalog-client',
  sourceMatchMode: 'exact',
  sourceEndpointFamily: 'chat_completions',
  targetSupportedModel: 'gpt-5.5',
  targetEndpointFamily: 'chat_completions',
  enabled: true
}]
const outOfCatalogResult = buildAccountBatchEditRequest(accounts, outOfCatalogSourceForm, {
  providerProfile: { protocolCode: 'openai', protocolVersion: 'v1' }
})
assert.ok(outOfCatalogResult.payload, `目录外客户端模型必须可保存：${outOfCatalogResult.message}`)

// 通配客户端源 → 通配支持项目标：前缀替换矩阵可提交。
const wildcardMappingForm = createAccountBatchEditForm()
wildcardMappingForm.enabled.modelMappings = true
wildcardMappingForm.modelMappings = [{
  sourceModel: 'claude-*',
  sourceMatchMode: 'prefix',
  sourceEndpointFamily: 'chat_completions',
  targetSupportedModel: 'gpt-5.*',
  targetEndpointFamily: 'chat_completions',
  enabled: true
}]
const wildcardResult = buildAccountBatchEditRequest(accounts, wildcardMappingForm, {
  providerProfile: { protocolCode: 'openai', protocolVersion: 'v1' }
})
assert.ok(wildcardResult.payload, `通配源→通配目标必须可保存：${wildcardResult.message}`)
assert.deepEqual(
  wildcardResult.payload?.updates.modelMappings?.value,
  [{ ...wildcardMappingForm.modelMappings[0] }],
  '批量映射覆盖载荷必须按对象数组提交，携带 sourceMatchMode/targetSupportedModel'
)

// 目标必须引用本账户支持项名字：目录外目标（不在支持项集合）拒绝。
const missingTargetForm = createAccountBatchEditForm()
missingTargetForm.enabled.modelMappings = true
missingTargetForm.modelMappings = [{
  sourceModel: 'gpt-source',
  sourceMatchMode: 'exact',
  sourceEndpointFamily: 'chat_completions',
  targetSupportedModel: 'not-a-support-item',
  targetEndpointFamily: 'chat_completions',
  enabled: true
}]
assert.match(
  buildAccountBatchEditRequest(accounts, missingTargetForm, {
    providerProfile: { protocolCode: 'openai', protocolVersion: 'v1' }
  }).message ?? '',
  /模型映射的上游支持项必须从账户支持模型中选择/,
  '映射目标必须属于所选账户的支持项'
)

const missingVersionAccounts = accounts.map((account) => ({ ...account, configRevision: undefined }))
const noVersionForm = createAccountBatchEditForm()
noVersionForm.enabled.notes = true
noVersionForm.notes = '批量备注'
assert.match(
  buildAccountBatchEditRequest(missingVersionAccounts, noVersionForm).message ?? '',
  /版本信息缺失/,
  '账户版本缺失时不得提交覆盖'
)

const modalSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/AccountBatchEditModal.vue'), 'utf8')
const formSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/accountBatchEditForm.ts'), 'utf8')
const accountsViewSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/AccountsView.vue'), 'utf8')
const accountApiSource = readFileSync(resolve(frontendRoot, 'src/api/domains/accounts.ts'), 'utf8')
const accountMetaFieldsSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/AccountMetaFields.vue'), 'utf8')
const accountScheduleSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/AccountAvailabilityScheduleSection.vue'), 'utf8')
const accountStrategySource = readFileSync(resolve(frontendRoot, 'src/views/accounts/AccountStrategySection.vue'), 'utf8')
const accountGptOverridesSource = readFileSync(resolve(frontendRoot, 'src/views/accounts/AccountGptRequestOverridesSection.vue'), 'utf8')
const modelsTabSource = modalSource.match(/<a-tab-pane key="models"[\s\S]*?<\/a-tab-pane>/)?.[0] ?? ''
assert.match(modalSource, /batchEditContext\(/, '批量编辑应提供字段级去敏上下文读取')
assert.match(modalSource, /loadedModelContextFields/, '批量编辑必须记录已经按需加载的模型上下文字段')
assert.doesNotMatch(formSource, /account\.credentials/, '批量编辑表单不得依赖完整 credentials')
assert.doesNotMatch(modalSource, /label="上游接口能力"/, '批量编辑不得再提供上游接口能力覆盖字段')
assert.doesNotMatch(modalSource, /form\.enabled\.supportedEndpointModes|form\.enabled\.healthCheckEndpointMode/, '批量编辑不得再提供上游接口能力或检查请求形态覆盖')
assert.doesNotMatch(modalSource, /healthCheckConnectionPresetCode/, '批量编辑不得提交健康检查连接 preset')
assert.equal(accountBatchEditFieldLabels.supportedEndpointModes, undefined, '批量字段摘要不得再包含上游接口能力')
assert.equal(accountBatchEditFieldLabels.healthCheckEndpointMode, undefined, '批量字段摘要不得再包含检查请求形态')
assert.match(modalSource, /v-model:checked="form\.enabled\.rpmLimit"[\s\S]*label="每分钟请求上限"/, '批量弹窗必须提供 RPM 开关 + 标签')
assert.match(modalSource, /v-model:value="form\.rpmLimit"[\s\S]*:min="0"[\s\S]*:precision="0"/, '批量 RPM 数值输入必须 min=0 且整数')
assert.match(modalSource, /v-model:checked="form\.enabled\.protocols"[\s\S]*label="支持协议"/, '批量弹窗必须提供支持协议覆盖开关')
assert.match(modalSource, /v-model:checked="form\.enabled\.testProtocol"[\s\S]*label="检查协议"/, '批量弹窗必须提供检查协议覆盖开关')
assert.match(modalSource, /v-model:checked="form\.enabled\.backgroundProbeEnabled"[\s\S]*label="后台自动探测"/, '批量弹窗必须提供后台自动探测覆盖开关')
assert.match(modalSource, /v-model:checked="form\.enabled\.temporaryUnavailableContinuousProbeEnabled"[\s\S]*label="持续恢复探活"/, '批量弹窗必须提供持续恢复探活覆盖开关')
assert.match(modalSource, /v-model:checked="form\.enabled\.lockConfig"[\s\S]*label="账户锁死配置"/, '批量弹窗必须提供账户锁死配置覆盖开关')
assert.match(modalSource, /v-model:checked="form\.enabled\.balanceQuery"[\s\S]*label="余额查询"/, '批量弹窗必须提供余额查询覆盖开关')
assert.match(modalSource, /:show-test-query="false"/, '批量余额查询不得提供测试查询按钮')
assert.match(modalSource, /v-model:error-handling-rule-overrides="form\.errorHandlingRuleOverrides"/, '批量错误处理策略卡必须接入系统规则覆盖编辑')
assert.match(modalSource, /:inherited-error-policy-rules="inheritedErrorPolicyRules"/, '批量错误处理策略卡必须展示系统继承规则预览')
assert.match(modalSource, /hasFamilyBaselineLocked/, '批量弹窗必须按子账户父基线禁用协议/探活/错误策略字段')
assert.match(
  modalSource,
  /v-model:checked="form\.enabled\.responseInspectionRules"[\s\S]*:disabled="hasFamilyBaselineLocked"/,
  '批量弹窗必须按子账户父基线禁用响应检查策略字段'
)
assert.match(modalSource, /manualProbeMode/, '批量弹窗必须按手动模式禁用持续恢复探活与锁死配置')
assert.match(
  modalSource,
  /v-model:checked="form\.enabled\.temporaryUnavailableContinuousProbeEnabled"[\s\S]*:disabled="hasFamilyBaselineLocked \|\| manualProbeMode"/,
  '手动模式下持续恢复探活整项必须禁用'
)
assert.match(
  modalSource,
  /v-model:checked="form\.enabled\.lockConfig"[\s\S]*:disabled="manualProbeMode"[\s\S]*label="账户锁死配置"/,
  '手动模式下账户锁死配置整项必须禁用，避免默认值被当作显式覆盖提交'
)
assert.match(
  modalSource,
  /if \(!manual\) return[\s\S]*form\.enabled\.lockConfig = false[\s\S]*form\.enabled\.temporaryUnavailableContinuousProbeEnabled = false/,
  '进入手动模式时必须取消锁死配置与持续恢复探活勾选'
)
assert.match(
  modalSource,
  /v-model:checked="form\.enabled\.serviceTierOverride"[\s\S]*:disabled="hasFamilyBaselineLocked"/,
  '子账户父基线必须禁用服务等级字段'
)
assert.match(
  modalSource,
  /v-model:checked="form\.enabled\.reasoningEffortOverride"[\s\S]*:disabled="hasFamilyBaselineLocked"/,
  '子账户父基线必须禁用思考级别字段'
)
assert.match(
  modelsTabSource,
  /form\.enabled\.healthCheckModel[\s\S]*检查请求形态由服务端按协议派生/,
  '模型与协议页签必须保留检查模型覆盖，并说明请求形态由服务端派生'
)
assert.deepEqual({
  tags: accountBatchEditFieldLabels.tags,
  availabilitySchedule: accountBatchEditFieldLabels.availabilitySchedule,
  notes: accountBatchEditFieldLabels.notes,
  modelMappings: accountBatchEditFieldLabels.modelMappings,
  serviceTierOverride: accountBatchEditFieldLabels.serviceTierOverride,
  reasoningEffortOverride: accountBatchEditFieldLabels.reasoningEffortOverride
}, {
  tags: '账户标签',
  availabilitySchedule: '时间计划',
  notes: '说明',
  modelMappings: '账号模型别名',
  serviceTierOverride: '服务等级',
  reasoningEffortOverride: '思考级别'
}, '批量字段标签和确认摘要必须使用单编辑同款中文文案')
for (const [source, expectedText] of [
  [accountMetaFieldsSource, 'label="账户标签"'],
  [accountMetaFieldsSource, 'label="说明"'],
  [accountScheduleSource, 'label="时间计划"'],
  [accountStrategySource, 'label="账号模型别名"'],
  [accountStrategySource, '新增别名'],
  [accountStrategySource, 'placeholder="客户端模型（可输入，末尾 * 通配）"'],
  [accountStrategySource, 'placeholder="账户支持项（精确或通配）"'],
  [accountGptOverridesSource, 'label="服务等级"'],
  [accountGptOverridesSource, 'label="思考级别"']
] as const) {
  assert.ok(source.includes(expectedText), `单编辑必须保留统一文案：${expectedText}`)
  assert.ok(modalSource.includes(expectedText), `批量编辑必须使用统一文案：${expectedText}`)
}
assert.match(modalSource, /isAccountModelMappingProtocolOptionAllowed/, '批量协议选项必须复用单协议结构矩阵过滤')
assert.match(modalSource, /直接覆盖全部目标账户的支持模型，可输入精确名或末尾单星前缀通配（如 gpt-4\*）/, '批量支持模型说明必须提示精确名与末尾单星通配口径')
assert.match(modalSource, /:options="mappingProtocolOptions"/, '批量映射行必须只保留一个协议下拉')
assert.doesNotMatch(modalSource, /placeholder="上游协议"/, '批量映射行不得保留上游协议下拉')
assert.match(modalSource, /handleMappingProtocolChange\(mapping\)/, '批量修改协议必须触发 source/target 同步写入')
assert.match(modalSource, /accountModelMappingTargetForSource/, '批量协议派生必须复用协议等价选项表')
assert.match(modalSource, /mappingSourceModelOptionsFor\(mapping\)/, '批量客户端模型必须复用单编辑来源模型策略（跨供应商池按协议过滤）')
assert.match(modalSource, /:options="mappingTargetOptions"/, '批量上游支持项必须来自账户支持项投影（含未保存项）')
assert.match(modalSource, /intersectAccountSupportedEndpointModes\(accountDetails\.value\)/, '批量协议选项必须使用全部账户能力交集')
assert.doesNotMatch(modalSource, /mappingSourcePoolReady/, '批量 source 池只作输入建议，不得保留保存门禁就绪状态')
assert.doesNotMatch(modalSource, /advancedDetail\(/, '批量编辑不得逐账户读取高级详情')
const modalOpenWatchSource = modalSource.slice(
  modalSource.indexOf('watch(open,'),
  modalSource.indexOf('async function loadContext')
)
assert.doesNotMatch(modalOpenWatchSource, /loadModelOptions\(/, '打开批量编辑弹窗不得预取模型候选')
const initialContextSource = modalSource.slice(
  modalSource.indexOf('async function loadContext'),
  modalSource.indexOf('async function ensureModelContext')
)
assert.doesNotMatch(initialContextSource, /batchEditContext\(/, '打开批量编辑弹窗不得读取支持模型、模型映射或接口能力')
assert.match(initialContextSource, /props\.accounts\.map\(accountBatchEditContextFromListItem\)/, '首开必须直接复用列表行的 ID、版本和协议身份')
const deferredContextSource = modalSource.slice(
  modalSource.indexOf('async function ensureModelContext'),
  modalSource.indexOf('async function loadModelOptions')
)
assert.match(deferredContextSource, /batchEditContext\(accountIds, requestedFields/, '用户启用模型字段后必须只读取该交互依赖的上下文字段')
assert.match(deferredContextSource, /if \(token !== loadToken \|\| !open\.value\) return[\s\S]*catch \(error\) \{[\s\S]*if \(token !== loadToken \|\| !open\.value\) return/, '模型上下文成功和失败响应都必须隔离关闭或重开后的旧请求')
assert.match(deferredContextSource, /revisionChanged[\s\S]*pendingModelContextFields\.add\(field\)[\s\S]*clearAccountModelContext/, '分批上下文遇到版本变化时必须丢弃旧字段并重取，不能混合不同版本快照')
const contextFieldPlannerSource = modalSource.slice(
  modalSource.indexOf('function modelContextFieldsForEnabledForm'),
  modalSource.indexOf('function accountBatchEditContextFromListItem')
)
assert.match(contextFieldPlannerSource, /accountBatchEditContextFieldsForForm\(form, homogeneousAccount\.value\?\.driverCode\)/, '批量弹窗必须复用可执行的字段级上下文规划器')
verifyModelContextFieldPlanning()
const requestOverrideVisibilitySource = modalSource.slice(
  modalSource.indexOf('const requestOverrideGuardModes'),
  modalSource.indexOf('const serviceTierOptions')
)
assert.match(requestOverrideVisibilitySource, /loadedModelContextFields\.has\('supportedEndpointModes'\)[\s\S]*: undefined/, 'Gemini 接口能力尚未加载时必须保留请求覆盖入口')
assert.match(requestOverrideVisibilitySource, /\|\| form\.enabled\.serviceTierOverride[\s\S]*\|\| form\.enabled\.reasoningEffortOverride/, '已勾选的覆盖字段必须保留入口供用户取消，不能隐藏仍会提交的值')
assert.match(
  requestOverrideVisibilitySource,
  /isAccountRequestOverrideProviderSupported\(homogeneousAccount\.value\.driverCode, requestOverrideGuardModes\.value\)[\s\S]*&& \(serviceTierOverrideFieldVisible\.value \|\| reasoningEffortOverrideFieldVisible\.value\)/,
  'Interactions-only Gemini 守卫必须绝对生效，区块按供应商级字段可见性显示'
)
assert.match(
  modalSource.slice(
    modalSource.indexOf('function handleMappingModelOptionsOpen'),
    modalSource.indexOf('function handleMappingModelOptionsSearch')
  ),
  /ensureModelContext\(modelContextFieldsForEnabledForm\(\)\)[\s\S]*loadModelOptions\(token\)/,
  '批量编辑模型候选必须仅在用户展开模型下拉后加载'
)
const supportedModelSelectSource = modelsTabSource.match(/<AccountSupportedModelsSelect[\s\S]*?\/>/)?.[0] ?? ''
assert.match(supportedModelSelectSource, /v-model="form\.supportedModels"/, '支持项必须绑定对象数组表单模型')
assert.match(supportedModelSelectSource, /@search="handleSupportedModelOptionsSearch"/, '支持模型输入搜索必须请求供应商模型目录')
const supportedModelSelectComponentSource = readFileSync(
  resolve(frontendRoot, 'src/views/accounts/AccountSupportedModelsSelect.vue'),
  'utf8'
)
assert.match(supportedModelSelectComponentSource, /mode="tags"/, '支持项必须支持手填目录外名字与末尾星通配')
assert.doesNotMatch(supportedModelSelectSource, /single-line/, '批量编辑不启用普通对话账户的单行显示')
assert.match(supportedModelSelectComponentSource, /:filter-option="singleLine \? filterModel : false"/, '批量编辑必须保留服务端搜索，不能只过滤首批 50 条')
assert.match(supportedModelSelectComponentSource, /@search="\$emit\('search', \$event\)"/, '共享选择器的两种显示方式都必须转发远程搜索')
assert.doesNotMatch(supportedModelSelectComponentSource, /#tagRender|supported-model-tag-mode/, '支持项标签统一走默认渲染，不追加模式文案或按模式区分颜色')
assert.doesNotMatch(supportedModelSelectComponentSource, /精确|通配/, '通配只由名字末尾星号表达，标签不得追加模式文字')
for (const [mappingFormSource, label] of [
  [accountStrategySource, '账户编辑'],
  [modalSource, '批量编辑']
] as const) {
  assert.match(mappingFormSource, /:dropdown-match-select-width="false"/, `${label}映射下拉必须放开宽度，避免模型名被窄列截断`)
  assert.match(mappingFormSource, /minWidth: '320px'/, `${label}映射下拉必须给出最小展开宽度`)
  assert.doesNotMatch(mappingFormSource, /精确目标|通配目标/, `${label}映射预览不得标注支持模式`)
  assert.doesNotMatch(mappingFormSource, /（通配）|（精确）/, `${label}映射候选不得追加模式文案，通配由名字末尾星号表达`)
  assert.doesNotMatch(mappingFormSource, /选择客户端模型与账户支持项后显示实际出站名/, `${label}映射预览不得渲染空状态占位文案`)
}
for (const [start, end, label] of [
  ['function handleMappingModelOptionsOpen', 'function handleMappingModelOptionsSearch', '映射下拉'],
  ['function scheduleModelOptionsSearch', 'function clearModelOptionsSearchTimer', '模型搜索']
] as const) {
  const asynchronousModelLoadSource = modalSource.slice(modalSource.indexOf(start), modalSource.indexOf(end, modalSource.indexOf(start)))
  assert.match(asynchronousModelLoadSource, /const token = loadToken[\s\S]*token === loadToken && open\.value[\s\S]*loadModelOptions\(token/, `${label}等待上下文期间关闭或重开后不得替新弹窗加载模型目录`)
}
const overrideToggleWatcherSource = modalSource.slice(
  modalSource.indexOf('() => [form.enabled.serviceTierOverride'),
  modalSource.indexOf('async function save', modalSource.indexOf('() => [form.enabled.serviceTierOverride'))
)
assert.match(overrideToggleWatcherSource, /void ensureModelContext\(modelContextFieldsForEnabledForm\(\)\)/, '勾选请求覆盖字段只补取 Gemini Interactions-only 守卫所需上下文')
assert.doesNotMatch(overrideToggleWatcherSource, /loadModelOptions\(/, '勾选请求覆盖字段不得触发模型目录加载，避免另一侧字段因目录懒加载完成而突然消失')
assert.match(modalSource, /modelOptions: providerCapabilityModelOptions\.value/, '请求覆盖字段显隐必须读取独立的供应商级能力快照')
assert.match(modalSource, /if \(!keyword\.trim\(\)\) \{[\s\S]*providerCapabilityModelOptions\.value = resolvedOptions[\s\S]*modelOptionsLoaded\.value = true/, '供应商级能力快照只能由无关键词完整目录浏览更新，搜索筛选子集不得覆盖')
const saveSource = modalSource.slice(
  modalSource.indexOf('async function save'),
  modalSource.indexOf('function close')
)
assert.match(saveSource, /const token = loadToken[\s\S]*await ensureModelContext[\s\S]*token !== loadToken \|\| !open\.value/, '保存等待模型上下文期间关闭或重开弹窗后不得继续提交旧表单')
assert.doesNotMatch(saveSource, /loadMappingSourcePool\(\)|loadModelOptions\(token\)/, '保存不得依赖目录建议池（目录不是门禁）')
assert.match(formSource, /configRevision/, '批量编辑请求必须使用乐观版本')
assert.match(accountsViewSource, /@edit="openBatchEdit"/, '账户列表批量工具栏应接入批量编辑入口')
assert.match(accountsViewSource, /AccountBatchDisableConfirmModal/, '批量停用必须使用独立二次确认弹窗')
assert.match(accountsViewSource, /openBatchDisableConfirm/, '批量停用按钮不得直接执行状态更新')
assert.match(accountsViewSource, /AccountBatchDeleteConfirmModal/, '批量删除必须继续使用独立二次确认弹窗')
assert.match(accountApiSource, /batchUpdate:/, '管理侧和用户侧账户 API 应提供批量更新方法')
assert.match(accountApiSource, /batchEditContext:/, '管理侧和用户侧账户 API 应提供批量编辑上下文方法')
assert.doesNotMatch(accountsViewSource, /batchTestSelected|openBatchTestModal/, '账户列表不得恢复批量测试入口')

await verifySupportedModelSearchBeyondFirstPage()

console.log('账户批量编辑前端回归通过：显式覆盖、清空语义、版本校验、按需详情加载与协议/探活/锁死/余额/覆盖扩展字段符合契约')

async function verifySupportedModelSearchBeyondFirstPage(): Promise<void> {
  const originalModelOptions = api.providers.modelOptions
  const catalog = Array.from({ length: 75 }, (_item, index) => {
    const id = `catalog-model-${String(index + 1).padStart(3, '0')}`
    return {
      id,
      name: id,
      supportedApiProtocols: ['responses'] as const,
      supportedServiceTiers: [],
      supportedReasoningEfforts: []
    }
  })
  const queries: Array<{ keyword?: string; limit?: number; modes?: string[] }> = []
  try {
    api.providers.modelOptions = async (params) => {
      queries.push({ keyword: params?.keyword, limit: params?.limit, modes: params?.modes })
      const keyword = params?.keyword?.trim().toLowerCase()
      return catalog
        .filter((item) => !keyword || item.id.includes(keyword))
        .slice(0, params?.limit ?? 50)
    }
    const initial = await loadAccountProviderModelOptionsResource({
      isManagementView: false,
      providerCode: 'gpt'
    })
    assert.equal(initial.data.length, 50, '首次展开只应读取前 50 个模型候选')
    assert.equal(initial.data.some((item) => item.value === 'catalog-model-075'), false, '第 75 个模型不应被首批响应提前加载')

    const searched = await loadAccountProviderModelOptionsResource({
      isManagementView: false,
      providerCode: 'gpt',
      keyword: 'catalog-model-075'
    })
    assert.deepEqual(searched.data.map((item) => item.value), ['catalog-model-075'], '服务端搜索必须能够取到首批 50 条以后的模型')
    // 批量编辑仅覆盖对话域账户：模型候选必须携带对话域目录 mode 白名单。
    const withModes = await loadAccountProviderModelOptionsResource({
      isManagementView: false,
      providerCode: 'gpt',
      modes: ['chat', 'responses']
    })
    assert.equal(withModes.data.length, 50, '携带 modes 时仍保持 50 条窗口')
    assert.deepEqual(queries, [
      { keyword: undefined, limit: 50, modes: undefined },
      { keyword: 'catalog-model-075', limit: 50, modes: undefined },
      { keyword: undefined, limit: 50, modes: ['chat', 'responses'] }
    ], '批量编辑模型目录必须保持 50 条窗口、把搜索词与对话域 modes 发送到服务端')
  } finally {
    api.providers.modelOptions = originalModelOptions
  }
}

function verifyModelContextFieldPlanning(): void {
  const contextFieldsFor = (
    enabledFields: Array<keyof ReturnType<typeof createAccountBatchEditForm>['enabled']>,
    providerCode = 'gpt'
  ) => {
    const candidate = createAccountBatchEditForm()
    for (const field of enabledFields) candidate.enabled[field] = true
    return accountBatchEditContextFieldsForForm(candidate, providerCode)
  }

  assert.deepEqual(contextFieldsFor([]), [], '首开没有启用模型字段时不得请求任何批量模型上下文')
  assert.deepEqual(contextFieldsFor(['supportedModels']), [], '覆盖支持模型不得读取旧支持模型关系')
  assert.deepEqual(contextFieldsFor(['healthCheckModel']), ['supportedModels'], '只覆盖检查模型时只能读取现有支持模型')
  assert.deepEqual(
    contextFieldsFor(['modelMappings']),
    ['supportedModels', 'supportedEndpointModes'],
    '只覆盖模型别名时只能读取其两个现有校验依赖'
  )
  assert.deepEqual(
    contextFieldsFor(['supportedModels', 'modelMappings']),
    ['supportedEndpointModes'],
    '显式覆盖支持模型后，模型别名只需读取现有接口能力'
  )
  assert.deepEqual(contextFieldsFor(['serviceTierOverride']), [], '覆盖字段值域为协议族全集，不再读取现有支持模型')
  assert.deepEqual(
    contextFieldsFor(['reasoningEffortOverride'], 'gemini'),
    ['supportedEndpointModes'],
    'Gemini 覆盖字段只需定点补取接口能力用于 Interactions-only 守卫'
  )
}

function accountFixture(
  id: string,
  configRevision: number,
  supportedEndpointModes: AccountSupportedEndpointMode[] = ['chat_sse'],
  extra: Partial<AccountBatchEditContextItem> = {}
): AccountBatchEditContextItem {
  return {
    id,
    configRevision,
    driverCode: 'gpt',
    providerProtocolProfileId: 'gpt-openai-v1',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    type: 'api_key',
    supportedModels: [
      { model: 'gpt-5.5', matchMode: 'exact' },
      { model: 'gpt-5.4', matchMode: 'exact' },
      { model: 'gpt-5.*', matchMode: 'prefix' }
    ],
    modelMappings: [],
    supportedEndpointModes,
    ...extra
  }
}
