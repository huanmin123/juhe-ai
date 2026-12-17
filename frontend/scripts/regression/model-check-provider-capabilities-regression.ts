import { strict as assert } from 'node:assert'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import type { AccountOptionSummary } from '../../src/types/domain'
import {
  canSelectModelCheckAccount,
  canSelectTrustedModelCheckAccount,
  canUseModelCheckModelForAccount,
  modelCheckModelsForAccount,
  modelCheckRunModelOptions,
  sameModelCheckAccountProfile
} from '../../src/views/model-checks/modelCheckProviderCapabilities'

const currentDir = dirname(fileURLToPath(import.meta.url))
const frontendRoot = resolve(currentDir, '../..')
const accountOptionsSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/useModelCheckAccountOptions.ts'), 'utf8')
const capabilitySource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/modelCheckProviderCapabilities.ts'), 'utf8')
const pageConfigSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/modelCheckPageConfig.ts'), 'utf8')
const schedulesModalSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/ModelQualitySchedulesModal.vue'), 'utf8')
const modelChecksViewSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/ModelChecksView.vue'), 'utf8')
const qualityConfigSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/ModelQualityConfigForm.vue'), 'utf8')
const runPanelSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/ModelCheckRunPanel.vue'), 'utf8')
const questionBankModalSource = readFileSync(resolve(frontendRoot, 'src/views/model-checks/QuestionBankModal.vue'), 'utf8')
const runModelOptionsSource = computedSource(modelChecksViewSource, 'const runModelOptions = computed')
const historyModelOptionsSource = computedSource(modelChecksViewSource, 'const historyModelOptions = computed')
const openSchedulesSource = functionSource(modelChecksViewSource, 'async function openSchedules')
const scheduleAccountDropdownSource = functionSource(modelChecksViewSource, 'function handleScheduleAccountOptionsDropdown')
const loadScheduleAccountOptionsSource = functionSource(modelChecksViewSource, 'async function loadScheduleAccountOptions')
const scheduleModelDropdownSource = functionSource(modelChecksViewSource, 'function handleScheduleModelOptionsDropdown')
const loadScheduleAccountModelOptionsSource = functionSource(modelChecksViewSource, 'async function loadScheduleAccountModelOptions')
const loadSchedulesSource = functionSource(modelChecksViewSource, 'async function loadSchedules')
const editScheduleSource = functionSource(schedulesModalSource, 'function edit')

const namedAccount = accountFixture({ id: 'acct_model_check_named', name: '模型检测账户' })
const unnamedAccount = accountFixture({ id: 'acct_model_check_unnamed', name: '   ' })
const anthropicAccount = accountFixture({
  id: 'acct_model_check_anthropic',
  driverCode: 'anthropic',
  providerProtocolProfileId: 'profile_anthropic_anthropic_v1',
  protocolCode: 'anthropic',
  protocolVersion: 'v1'
})
const secondAnthropicAccount = accountFixture({
  id: 'acct_model_check_anthropic_trusted',
  driverCode: 'anthropic',
  providerProtocolProfileId: 'profile_anthropic_anthropic_v1',
  protocolCode: 'anthropic',
  protocolVersion: 'v1'
})
const glmAccount = accountFixture({
  id: 'acct_model_check_glm',
  driverCode: 'glm',
  providerProtocolProfileId: 'profile_glm_general_openai_v1',
  protocolCode: 'openai',
  protocolVersion: 'v1'
})

// —— 内置模型目录退役：候选只来自账户定点补拉的 modelCheckModels，无目录回退 ——
assert.deepEqual(modelCheckModelsForAccount(namedAccount), [], '账户未定点补拉 modelCheckModels 时候选必须为空（不得回退目录）')
assert.deepEqual(modelCheckModelsForAccount({ ...namedAccount, modelCheckModels: ['glm-5.2', 'claude-opus-4-8'] }), ['glm-5.2', 'claude-opus-4-8'], '候选必须原样返回后端账户级 modelCheckModels')
assert.deepEqual(modelCheckModelsForAccount({ ...namedAccount, modelCheckModels: [] }), [], '没有可用检测模型的账户候选必须为空')
assert.deepEqual(modelCheckRunModelOptions({ ...namedAccount, modelCheckModels: ['glm-5.2'] }), [{ label: 'glm-5.2', value: 'glm-5.2' }], '候选下拉选项必须以完整模型 ID 直出 label')
assert(!capabilitySource.includes('gpt-5.6-sol'), '能力 helper 不得再内置 GPT 模型清单')
assert(!capabilitySource.includes('claude-opus-5'), '能力 helper 不得再内置 Anthropic 模型清单')
assert(!capabilitySource.includes('glm-5.2'), '能力 helper 不得再内置 GLM 模型清单')
assert(!capabilitySource.includes('deepseek-v4-flash'), '能力 helper 不得再内置 DeepSeek 模型清单')
assert(!capabilitySource.includes('gemini-3.5-flash'), '能力 helper 不得再内置 Gemini 模型清单')
assert(!capabilitySource.includes('grok-4.7'), '能力 helper 不得再内置 xAI 模型清单')
assert(!capabilitySource.includes('modelCheckAccountProfileRules'), '能力 helper 不得再保留供应商静态规则表')
assert(!capabilitySource.includes('mergeModelCheckRunModelOptions'), '目录 ∪ 账户模型合并函数必须随目录退役删除')
assert(!pageConfigSource.includes('.supportedModels'), '页面回退契约不得再消费全局模型目录字段')
assert(!pageConfigSource.includes('.defaultModel'), '页面回退契约不得再消费默认模型字段')
assert(!pageConfigSource.includes('gpt-5.6-sol'), '页面回退契约不得再内置模型目录清单')
assert(pageConfigSource.includes("defaultProfile: 'quick'"), '页面回退契约必须保留 defaultProfile=quick')
assert(pageConfigSource.includes('trustedComparison'), '页面回退契约必须保留可信对比摘要')

// —— 前端准入只做名称/排除过滤；同连接 profile 比较与模型成员校验保留 ——
assert.equal(canSelectModelCheckAccount(namedAccount), true, '有名称账户应可被选择（账户准入由后端 account-options 谓词过滤）')
assert.equal(canSelectModelCheckAccount(namedAccount, { excludedAccountId: namedAccount.id }), false, '可信对比账户不能选择当前检测目标')
assert.equal(canSelectModelCheckAccount(unnamedAccount), false, '无名称账户不应出现在模型检测选项中')
assert.equal(sameModelCheckAccountProfile(anthropicAccount, secondAnthropicAccount), true, '同连接驱动同协议 profile 的账户应视为同连接')
assert.equal(sameModelCheckAccountProfile(anthropicAccount, glmAccount), false, '跨连接 profile 账户不得视为同连接')
assert.equal(canUseModelCheckModelForAccount({ ...anthropicAccount, modelCheckModels: ['claude-opus-4-8'] }, 'claude-opus-4-8'), true, '账户候选内模型应通过成员校验')
assert.equal(canUseModelCheckModelForAccount({ ...anthropicAccount, modelCheckModels: ['claude-opus-4-8'] }, 'gpt-5.5'), false, '账户候选外模型必须被成员校验拒绝')
assert.equal(canUseModelCheckModelForAccount({ ...anthropicAccount, modelCheckModels: [] }, 'claude-opus-4-8'), false, '空候选账户不得通过任何模型成员校验')
assert.equal(canSelectTrustedModelCheckAccount(secondAnthropicAccount, {
  targetAccount: anthropicAccount,
  model: 'claude-opus-5',
  excludedAccountId: anthropicAccount.id
}), true, '同连接 profile 候选在精确模型未知时应可作为可信对比（选定后定点补拉校验）')
assert.equal(canSelectTrustedModelCheckAccount({ ...secondAnthropicAccount, modelCheckModels: ['claude-opus-5'] }, {
  targetAccount: { ...anthropicAccount, modelCheckModels: ['claude-opus-5'] },
  model: 'claude-opus-5',
  excludedAccountId: anthropicAccount.id
}), true, '同连接 profile 且模型候选覆盖目标模型时应可作为可信对比')
assert.equal(canSelectTrustedModelCheckAccount({ ...secondAnthropicAccount, modelCheckModels: ['claude-opus-4-8'] }, {
  targetAccount: { ...anthropicAccount, modelCheckModels: ['claude-opus-5'] },
  model: 'claude-opus-5',
  excludedAccountId: anthropicAccount.id
}), false, '对比账户候选不含目标模型时必须拒绝')
assert.equal(canSelectTrustedModelCheckAccount(glmAccount, {
  targetAccount: anthropicAccount,
  model: 'claude-opus-5',
  excludedAccountId: anthropicAccount.id
}), false, '可信对比账户不能跨连接 profile 选择')

assert.match(accountOptionsSource, /from '\.\/modelCheckProviderCapabilities'/, '模型检测账户选项应通过能力 helper 过滤')
assert.match(accountOptionsSource, /purpose: 'run'/, '运行下拉必须请求专用 run purpose options')
assert.match(accountOptionsSource, /purpose: 'history'/, '历史筛选必须请求专用 history purpose options')
assert.match(accountOptionsSource, /selectedIds(?:\s*:\s*|\s*\n)/, '模型检测选项请求必须携带已选 ID 以避免搜索窗口丢失当前值')
assert.match(accountOptionsSource, /systemAccountId === input\.modelCheckScopeParams\.value\?\.systemAccountId/, '模型检测选项不得让旧身份请求覆盖新身份状态')
assert.doesNotMatch(accountOptionsSource, /isGptVendorCode|GPT_VENDOR_CODE/, '模型检测账户选项不应再绑定 GPT 供应商名')
assert.doesNotMatch(accountOptionsSource, /isOpenAIProtocolProfile/, '模型检测账户选项不应内联协议判断')
assert.match(capabilitySource, /account\?\.modelCheckModels \?\? \[\]/, '能力 helper 必须只返回后台账户级可用检测模型')
assert.match(accountOptionsSource, /accountCachedModels/, '账户选项 composable 必须暴露定点补拉的账户缓存模型（历史筛选派生）')

assert.match(schedulesModalSource, /<a-form\s+:model="form"/, '定时检查表单必须绑定 model，确保提交事件实际触发')
assert.match(schedulesModalSource, /selectedModelOptions/, '定时检查模型必须随账户模型能力联动')
assert.match(schedulesModalSource, /account\.modelCheckModels \?\? \[\]\)\.map/, '定时检查模型候选必须只来自账户定点补拉的 modelCheckModels')
assert.doesNotMatch(schedulesModalSource, /mergeModelCheckRunModelOptions|modelOptions/, '定时检查模型候选不得再消费目录模型选项')
assert.match(schedulesModalSource, /@dropdown-visible-change="emit\('account-dropdown-visible-change', \$event, form\.accountId\)"/, '定时检查账户候选必须由用户展开下拉后按需加载并携带当前已选账户')
assert.match(schedulesModalSource, /@dropdown-visible-change="emit\('model-dropdown-visible-change', \$event, form\.accountId\)"/, '定时检查模型候选必须由模型下拉展开后按当前账户加载')
assert.match(schedulesModalSource, /:options="effectiveAccountOptions"/, '定时检查账户下拉必须合并本地已选项和远程候选')
assert.match(schedulesModalSource, /props\.resetToken/, '定时检查保存或删除成功后必须清除旧 revision 编辑态')
assert.match(schedulesModalSource, /class="schedule-form-actions"/, '定时检查操作按钮必须使用独立布局容器')
assert.match(schedulesModalSource, /grid-column:\s*1\s*\/\s*-1/, '定时检查操作按钮必须跨列收口，避免编辑态按钮溢出弹窗')
assert.match(schedulesModalSource, /align-items:\s*start/, '定时检查表单项必须顶部对齐，避免单项校验提示压低同排字段')
assert.match(schedulesModalSource, /ant-form-item-control\)\s*\{\s*min-height:/, '定时检查桌面表单必须为校验提示预留稳定空间')
assert.match(schedulesModalSource, /v-model:value="form\.profile"/, '每条定时计划必须独立绑定快速或深度检测模式')
assert.match(schedulesModalSource, /v-model:value="form\.penaltyThreshold"/, '每条定时计划必须独立绑定处罚阈值')
assert.match(schedulesModalSource, /v-model:value="form\.penaltyAction"/, '每条定时计划必须独立绑定处罚方式')
assert.match(schedulesModalSource, /form\.penaltyAction === 'quality_isolate'/, '定时计划仅在质量隔离时显示独立恢复周期')
assert.match(schedulesModalSource, /检测配置和处理规则彼此独立/, '定时计划必须明确不继承外部手动配置')
assert.match(schedulesModalSource, /题库是唯一质量分来源/, '定时计划题库说明必须按唯一质量分口径')
assert.match(qualityConfigSource, /v-if="form\.penaltyAction === 'quality_isolate'"/, '只有质量隔离处罚才应显示恢复周期')
assert.match(qualityConfigSource, /耗时更长且消耗更多 Token/, '深度检测说明必须明确耗时和 Token 成本')
assert.match(qualityConfigSource, /关闭后仅记录检测结果与健康状态，不修改账户/, '手动处罚说明必须明确关闭后的行为边界')
assert.match(qualityConfigSource, /仅用于页面手动检查；定时计划使用各自独立配置/, '外部质量配置必须明确只作用于手动检查')
assert.match(qualityConfigSource, /题库是唯一质量分来源/, '手动质量配置题库说明必须按唯一质量分口径')
assert.match(qualityConfigSource, /未配置题库时本次检测不产生质量分/, '手动质量配置必须提示无题库无分')
assert.match(qualityConfigSource, /阈值按题库质量分的百分比口径/, '处罚阈值必须说明百分比口径')
assert.match(modelChecksViewSource, /modelCheckModels:\s*\[\.\.\.\(item\.modelCheckModels \?\? \[\]\)\]/, '定时检查账户选项必须保留后台按需返回的账户级模型能力并兼容空能力事实')

// —— 发起模型下拉收敛为账户定点补拉候选：未选账户禁用，无目录回退 ——
assert.match(runModelOptionsSource, /modelCheckRunModelOptions\(accountProfile\)/, '账户候选加载后发起模型下拉必须只展示账户定点补拉候选')
assert.match(runModelOptionsSource, /modelCheckModels === undefined\) return \[\]/, '账户模型能力未按需加载前发起模型下拉候选必须为空')
assert.doesNotMatch(runModelOptionsSource, /supportedModels/, '发起模型下拉不得回退全局模型目录')
assert.doesNotMatch(historyModelOptionsSource, /supportedModels/, '历史模型筛选不得回退全局模型目录')
assert.match(historyModelOptionsSource, /for \(const run of runs\.value\)/, '历史模型筛选必须由已加载历史记录模型派生')
assert.match(historyModelOptionsSource, /accountCachedModels\.value/, '历史模型筛选必须由账户缓存模型派生')
assert.match(modelChecksViewSource, /:model="runModelSelectValue"/, '发起下拉展示值必须收敛为账户支持模型，超出候选时显示占位文案')
assert.match(modelChecksViewSource, /:model-options-loading="runModelSelectLoading"/, '发起下拉加载态必须覆盖账户模型能力未加载状态')
assert.match(runPanelSource, /const modelSelectDisabled = computed\(\(\) => props\.submitting \|\| !props\.targetId\?\.trim\(\)\)/, '未选择检测账户时模型下拉必须禁用')
assert.match(runPanelSource, /'请先选择检测账户'/, '未选择检测账户时模型下拉必须提示先选择检测账户')
assert.match(runPanelSource, /'正在加载该账户支持的模型'/, '账户模型能力未加载时模型下拉必须提示加载中')
assert.equal((runPanelSource.match(/:disabled="modelSelectDisabled"/g) ?? []).length, 1, '发起检测抽屉的模型下拉必须应用禁用语义（桌面与手机共用同一抽屉）')
assert.equal((runPanelSource.match(/:placeholder="modelSelectPlaceholder"/g) ?? []).length, 1, '发起检测抽屉的模型下拉必须应用占位文案（桌面与手机共用同一抽屉）')
assert.match(schedulesModalSource, /:disabled="!form\.accountId\.trim\(\)"/, '定时检查未选检查账户时模型下拉必须禁用')
assert.match(questionBankModalSource, /无静态目录回退/, '题库测试弹窗模型候选必须按无目录回退口径')

assert.match(modelChecksViewSource, /scheduleFormResetToken\.value \+= 1/, '定时检查成功写入后必须推进表单重置代次')
assert.doesNotMatch(openSchedulesSource, /loadScheduleAccountOptions/, '打开定时检查弹窗不得预取账户候选')
assert.match(openSchedulesSource, /await loadSchedules\(\)/, '打开定时检查弹窗仍应加载计划列表')
assert.match(modelChecksViewSource, /@account-dropdown-visible-change="handleScheduleAccountOptionsDropdown"/, '父页面必须接入账户下拉展开事件')
assert.match(modelChecksViewSource, /@model-dropdown-visible-change="handleScheduleModelOptionsDropdown"/, '父页面必须接入模型下拉展开事件')
assert.match(modelChecksViewSource, /@account-change="handleScheduleAccountChange"/, '父页面必须在账户切换时作废旧账户的模型能力请求')
assert.match(scheduleAccountDropdownSource, /if \(!open\) return[\s\S]*loadScheduleAccountOptions\('', accountId\)/, '只有账户下拉打开时才允许按需加载默认候选并保留已选账户')
assert.match(scheduleModelDropdownSource, /!open \|\| !accountId\.trim\(\)/, '关闭模型下拉或未选账户时不得请求模型候选')
assert.match(scheduleModelDropdownSource, /loadScheduleAccountModelOptions\(accountId\)/, '展开模型下拉必须只加载当前账户能力')
assert.match(loadScheduleAccountOptionsSource, /scheduleAccountOptionsRequestId/, '账户候选搜索必须隔离迟到响应')
assert.match(loadScheduleAccountOptionsSource, /scheduleAccountOptionsLoadedKeyword === requestKey/, '账户候选必须按关键词和已选账户共同去重')
assert.match(loadScheduleAccountOptionsSource, /selectedIds: normalizedSelectedAccountId \? \[normalizedSelectedAccountId\] : undefined/, '账户候选搜索必须携带当前已选账户，避免搜索窗口丢失回显')
assert.doesNotMatch(loadScheduleAccountOptionsSource, /item\.modelCheckModels|scheduleAccountModelOptionsLoadedIds\.add/, '账户候选列表不得预取或伪装已加载模型能力')
assert.match(loadScheduleAccountOptionsSource, /isCurrentScheduleAccountOptionsRequest\(/, '账户候选写回和错误提示必须校验弹窗、身份与 owner 上下文')
assert.match(loadScheduleAccountModelOptionsSource, /accountId: selectedId/, '模型下拉必须按当前账户 ID 精确请求，不得加载前 50 个无关账户')
assert.match(loadScheduleAccountModelOptionsSource, /limit: 1/, '模型下拉的账户能力请求必须限制为单个已选账户')
assert.match(loadScheduleAccountModelOptionsSource, /scheduleAccountModelOptionsLoadedIds\.has\(selectedId\)/, '当前账户模型能力成功加载后必须避免重复请求')
assert.match(loadScheduleAccountModelOptionsSource, /isCurrentScheduleAccountModelOptionsRequest\(/, '切换账户后的迟到模型能力不得覆盖当前状态')
assert.match(modelChecksViewSource, /function handleScheduleAccountChange[\s\S]*scheduleAccountModelRequestCoordinator\.invalidate\(\)[\s\S]*scheduleAccountModelOptionsLoading\.value = false/, '切换计划账户必须立即作废旧模型能力请求并结束旧 loading')
assert.equal((loadScheduleAccountModelOptionsSource.match(/message\.error\(/g) ?? []).length, 1, '模型能力请求失败只能在一个 UI 边界提示一次')
assert.match(editScheduleSource, /selectedScheduleAccountOption\.value = [\s\S]*item\.accountName \|\| item\.accountId[\s\S]*modelCheckModels: \[item\.model\]/, '编辑计划必须直接用列表行构造已选账户回显')
assert.doesNotMatch(editScheduleSource, /emit\('account-search'/, '编辑计划不得为了回显已选账户而发起搜索')
assert.match(schedulesModalSource, /preserveUnresolvedEditModel[\s\S]*!pinnedAccount\.capabilitiesKnown[\s\S]*!remoteAccount/, '仅编辑账户能力未加载时允许保留计划中的原模型回显')
assert.match(schedulesModalSource, /if \(preserveUnresolvedEditModel && form\.model[\s\S]*label: form\.model/, '编辑计划的原模型必须在精确能力返回前本地回显')
assert.match(schedulesModalSource, /function handleAccountChange[\s\S]*props\.accountOptions\.find[\s\S]*capabilitiesKnown: true/, '用户选择的新账户必须固定已选标签和能力，后续搜索不得丢失')
assert.match(schedulesModalSource, /selectedModelOptions\.value\.some\(\(item\) => item\.value === form\.model\)/, '保存计划前必须拒绝当前账户不支持的旧模型')
assert.match(loadSchedulesSource, /schedulesRequestSignature[\s\S]*isCurrentSchedulesRequest/, '计划列表分页和 owner 切换必须隔离迟到响应')
assert.match(modelChecksViewSource, /watch\(schedulesOpen,[\s\S]*invalidateSchedulesRequest\(\)[\s\S]*resetScheduleAccountOptionsState\(\)/, '关闭计划弹窗必须作废列表与候选请求')
assert.match(modelChecksViewSource, /onDeactivated\([\s\S]*pageActive = false[\s\S]*invalidateSchedulesRequest\(\)[\s\S]*resetScheduleAccountOptionsState\(\)/, 'KeepAlive 停用必须作废计划列表与候选请求')

console.log('模型检测供应商能力回归通过：无内置模型目录，候选只来自账户定点补拉 modelCheckModels，同连接 profile 比较与模型成员校验保留')

function accountFixture(overrides: Partial<AccountOptionSummary> = {}): AccountOptionSummary {
  return {
    id: 'acct_model_check',
    systemAccountId: 'sys_admin',
    systemAccountName: '系统账户',
    ownerSystemAccountId: 'sys_admin',
    ownerSystemAccountName: '系统账户',
    driverCode: 'gpt',
    providerProtocolProfileId: 'profile_gpt_openai_v1',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    name: '模型检测账户',
    type: 'api_key',
    status: 'active',
    accessType: 'owner',
    accountAuthorizationId: undefined,
    authorizationStatus: undefined,
    authorizationExpiresAt: undefined,
    accountExpiresAt: undefined,
    permissions: {
      canUse: true,
      canEdit: true,
      canDelete: true,
      canAuthorize: true,
      canViewCredentials: true,
      canBindToApiKey: true
    },
    ...overrides
  } as AccountOptionSummary
}

function functionSource(source: string, signature: string): string {
  const start = source.indexOf(signature)
  assert.notEqual(start, -1, `必须找到 ${signature}`)
  const next = source.slice(start + signature.length).search(/\n(?:async\s+)?function\s+/)
  return source.slice(start, next < 0 ? undefined : start + signature.length + next)
}

function computedSource(source: string, signature: string): string {
  const start = source.indexOf(signature)
  assert.notEqual(start, -1, `必须找到 ${signature}`)
  const next = source.slice(start + signature.length).search(/\nconst \w+ = (?:computed|ref|reactive)\(/)
  return source.slice(start, next < 0 ? undefined : start + signature.length + next)
}
