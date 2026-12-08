import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

import type { ProviderDefinition } from '@/types/domain'
import { applyProviderDefinitionDefaultsAfterLoad, mergeAccountProviderDefinitions } from '../../views/accounts/useAccountEditForm'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import { testProviderByCode } from '../../views/accounts/__testkit__/providerFixtures'

const accountListDataSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/useAccountListData.ts', import.meta.url)),
  'utf8'
)
const accountsViewSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountsView.vue', import.meta.url)),
  'utf8'
)
const accountFilterToolbarSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountFilterToolbar.vue', import.meta.url)),
  'utf8'
)
const filterInteractionsSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/useAccountFilterInteractions.ts', import.meta.url)),
  'utf8'
)
const accountListSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountList.vue', import.meta.url)),
  'utf8'
)
const accountTableCellSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountTableCell.vue', import.meta.url)),
  'utf8'
)
const accountEditFormSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/useAccountEditForm.ts', import.meta.url)),
  'utf8'
)
const connectorProjectionSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/accountConnectorProviderDefinitions.ts', import.meta.url)),
  'utf8'
)
const providerResourceSource = readFileSync(
  fileURLToPath(new URL('../../composables/useProviderOptionsResource.ts', import.meta.url)),
  'utf8'
)

const fetchPageSource = sourceBetween(accountListDataSource, 'fetchPage: async', 'requestSignature:')
const lightOptionsSource = sourceBetween(accountListDataSource, 'async function loadAccountOptions(', 'async function ensureProviderDefinition(')
const definitionsSource = sourceBetween(accountListDataSource, 'async function ensureProviderDefinition(', 'function isCurrentProviderDefinitionsRequest(')
const definitionsFenceSource = sourceBetween(accountListDataSource, 'function isCurrentAccountOptionsRequest(', 'function currentAccountProviderScopeKey(')
const scopeKeySource = sourceBetween(accountListDataSource, 'function accountProviderScopeKey(', 'function accountListParams(')

assert.doesNotMatch(fetchPageSource, /loadAccountOptions\(/, '账户列表首屏不得为名称映射或筛选器预取供应商 options')
assert.doesNotMatch(fetchPageSource, /ensureProviderDefinition|includeDefinitions/, '账户列表首屏不得触发供应商详情')
assert.match(accountsViewSource, /function openImportModal[\s\S]*?importModalOpen/, '导入入口保持独立弹窗')
// 2026-12-02 走查裁决：列表筛选恢复「供应商」下拉，但装载语义不变——首次展开
// 下拉才按需加载轻量 options，列表首屏仍不预取（fetchPage 断言保留）。
assert.match(accountsViewSource, /function handleProviderFilterDropdown\(open: boolean\): void \{\s*if \(!open\) return\s*void loadAccountOptions\(/, '模型系列筛选下拉打开时才按需加载 options（用户触发，不在首屏预取）')
assert.match(accountsViewSource, /@provider-dropdown="handleProviderFilterDropdown"/, '筛选下拉展开事件必须接入按需装载入口')
assert.match(accountsViewSource, /@update:model-prefix="handleModelPrefixFilterChange"/, '模型系列筛选值必须经 update:model-prefix 上抛并触发服务端过滤')
assert.match(accountFilterToolbarSource, /label="模型系列"[\s\S]*?a-auto-complete[\s\S]*?allow-clear[\s\S]*?placeholder="模型前缀，至少 3 字，如 deepseek"/, '筛选抽屉为模型系列 auto-complete（自由前缀 + 厂商建议，清空=不过滤，下界 3 字）')
assert.match(accountFilterToolbarSource, /<span>模型系列<\/span>[\s\S]*?a-auto-complete/, '移动端筛选为模型系列 auto-complete')
assert.match(accountFilterToolbarSource, /\(event: 'update:modelPrefix', value: string\): void/, '模型系列筛选经 update:modelPrefix 事件上抛')
assert.match(accountFilterToolbarSource, /modelPrefixOptions = computed\(\(\) => props\.providers\s*\n\s*\.filter\(\(provider\) => provider\.code !== 'generic'\)/, '模型系列建议项必须显式排除 generic（providers/list 自 rev42 含 generic 正式行，generic 无前缀语义）')
// 建议项 label=小写 code（2026-12-08 用户裁决：不显示中文名，筛选语义即模型名前缀）。
assert.match(accountFilterToolbarSource, /label: provider\.enabled === false \? `\$\{provider\.code\}（停用）` : provider\.code,/, '模型系列建议项 label 与 value 均为小写厂商 code（不显示中文名）')
// 长度下界 3 的前端配合：1-2 字中间态只更新本地值，不触发列表请求（§3.1 用户裁决）。
assert.match(filterInteractionsSource, /cancelModelPrefixDebounce\(\)\s*\n\s*if \(next !== "" && next\.length < 3\) \{\s*\n\s*return\s*\n\s*\}/, '模型系列 1-2 字中间态只更新本地值、不触发列表请求')
assert.doesNotMatch(accountTableCellSource, /providerName|ProviderIcon/, '桌面列表单元格不得再渲染供应商名称或图标')
assert.doesNotMatch(accountListSource, /providerName|ProviderIcon/, '移动列表卡片不得再渲染供应商名称或图标')
assert.match(lightOptionsSource, /includeDefinitions:\s*false/, '列表辅助数据必须显式请求轻量 provider options')
assert.doesNotMatch(lightOptionsSource, /includeDefinitions:\s*true|providerDefinitions\.value/, '轻量 loader 不得读取或写入完整供应商定义')

assert.match(accountListDataSource, /const providers = ref<ProviderDefinition\[]>\(\[\]\)/, '列表轻量 providers 必须保持独立状态')
assert.match(accountListDataSource, /const providerDefinitions = ref<ProviderDefinition\[]>\(\[\]\)/, '表单完整 providerDefinitions 必须保持独立状态')
assert.equal(
  (accountListDataSource.match(/ensureProviderDefinition\(/g) ?? []).length,
  1,
  '供应商详情 loader 只能暴露为显式交互入口，列表内部不得自行调用'
)
assert.match(definitionsSource, /api\.providers\.detail\(\s*code,/, '显式 ensure 入口必须只请求当前供应商详情')
assert.doesNotMatch(definitionsSource, /api\.providers\.definitions|includeDefinitions:\s*true/, '选择一个供应商不得读取全部 definitions')
assert.match(definitionsSource, /requestKey = JSON\.stringify\(\[scopeKey, code\]\)/, '供应商详情缓存键必须同时包含 owner scope 与 provider code')
assert.match(definitionsSource, /providerDefinitionsInFlight\.get\(requestKey\)/, '同一 owner 和供应商详情请求必须 singleflight')
assert.match(definitionsSource, /return existingRequest\.promise/, '同一供应商在途请求必须复用同一个 Promise')
assert.match(definitionsSource, /providerDefinitionsScopeKey\.value !== scopeKey[\s\S]*providerDefinitions\.value = \[\]/, '切换作用域必须先清空旧完整定义')
assert.match(definitionsFenceSource, /requestId === providerDefinitionsRequestId[\s\S]*scopeKey === accountProviderScopeKey\(systemAccountId\)/, '完整定义写回必须同时校验请求代次、身份与显式 owner 作用域')
assert.match(definitionsFenceSource, /listScopeAnchorKey[\s\S]*currentAccountProviderScopeKey\(\)/, '未显式指定 owner 时，完整定义请求必须绑定当前列表目标作用域')
assert.match(scopeKeySource, /authState\.revision\.value/, 'definitions 作用域必须包含认证 revision')
assert.match(scopeKeySource, /viewer\?\.id/, 'definitions 作用域必须包含当前登录用户')
assert.match(scopeKeySource, /viewer\?\.role/, 'definitions 作用域必须包含当前登录角色')
assert.match(scopeKeySource, /options\.isManagementView\.value/, 'definitions 作用域必须区分用户视图与管理视图')
assert.match(scopeKeySource, /systemAccountId \?\? 'all'/, '管理视图 definitions 作用域必须区分目标系统账户')

const openCreateSource = sourceBetween(accountEditFormSource, 'async function openCreate()', 'watch(')
const providerSelectSource = sourceBetween(accountEditFormSource, 'function selectProvider(', 'function selectProtocol(')
const defaultFormSource = sourceBetween(accountEditFormSource, 'function defaultForm(', 'function resetForm(')
const mergedDefinitionsSource = sourceBetween(accountEditFormSource, 'export function mergeProviderDefinition(', 'function authorizedAccountBasicDetail(')
assert.doesNotMatch(openCreateSource, /ensureProviderDefinition|providers\.detail|providers\.definitions/, '打开新增弹窗不得加载供应商详情')
assert.match(providerSelectSource, /ensureProviderDefinition\(providerCode, systemAccountId\)/, '只有用户选择供应商后才加载该供应商详情')
assert.match(providerSelectSource, /applyProviderDefinitionDefaultsAfterLoad\(/, '供应商选择流程必须在 detail 返回后安全回填权威默认值')
assert.match(providerSelectSource, /void nextTick\(\)\.then/, 'pristine 快照必须延后到 flush 落定的 microtask：域默认 watch 先落定再拍快照，回填判定不得被同周期改写误判')
assert.match(connectorProjectionSource, /export function loadAccountConnectorCatalog\(/, '连接器目录投影装配必须由独立模块提供')
assert.match(connectorProjectionSource, /export async function enrichProviderDefinitionsWithConnectors\(/, '供应商完整定义必须由投影装配补齐协议档案')
assert.match(accountListDataSource, /enrichProviderDefinitionsWithConnectors\(/, '账户列表装载必须使用投影装配补齐供应商定义')
assert.doesNotMatch(accountListDataSource, /FALLBACK_PROVIDERS/, '账户列表装载不得回落本地供应商常量')
assert.doesNotMatch(accountEditFormSource, /FALLBACK_PROVIDERS/, '编辑表单不得回落本地供应商常量')
assert.match(accountEditFormSource, /const availableProviders = computed\(mergedProviderDefinitions\)/, '表单展示与默认值必须共用同一套供应商定义合并逻辑')
assert.match(defaultFormSource, /defaultAccountForm\(providerCode, protocolFamily, mergedProviderDefinitions\(\), providerProtocolProfileId, capabilityDomain\)/, '表单默认值必须使用已合并的完整供应商定义')
assert.doesNotMatch(defaultFormSource, /defaultAccountForm\([^\n]*options\.providers\.value/, '表单默认值不得直接使用缺少协议档案的轻量供应商 options')
assert.match(mergedDefinitionsSource, /mergeProviderDefinition\(provider, loadedByCode\.get/, '合并必须以投影装配的基座定义为主')
assert.doesNotMatch(mergedDefinitionsSource, /loaded\.protocolProfiles\.length > 0/, '服务端旧档案存在时不得整体反超投影')
assert.match(mergedDefinitionsSource, /protocolProfiles: fallback\.protocolProfiles/, '服务端旧档案不得覆盖投影装配的协议档案')
assert.match(accountsViewSource, /providerDefinitions,[\s\S]*ensureProviderDefinition,[\s\S]*useAccountEditForm\([\s\S]*ensureProviderDefinition,[\s\S]*providerDefinitions,/, '账户页必须把按需详情状态和加载入口接入编辑表单')

assert.match(providerResourceSource, /options\.includeDefinitions[\s\S]*api\.providers\.definitions/, '完整 definitions 标志必须路由到 definitions API')
assert.match(providerResourceSource, /api\.providers\.options/, '轻量路径必须路由到 provider options API')

await verifyAsyncProviderDefinitionDefaults()
verifyRetiredProtocolShapeMerge()

console.log('账户供应商定义按需加载回归通过：列表首屏零供应商 options、模型系列筛选 a-auto-complete（厂商建议懒加载 + 自由前缀）按需装载，表单按需只读取当前供应商详情')

function verifyRetiredProtocolShapeMerge(): void {
  // 协议档案表退役后 GET /providers/{code} 的空形状（vendor 身份 + 恒空协议键）。
  // P5c2 起协议档案唯一来源是 connector-options 投影装配；服务端旧档案只允许
  // 覆盖供应商级元数据，不得反超投影。
  const retiredDeepSeek = {
    id: 'deepseek',
    code: 'deepseek',
    name: 'DeepSeek',
    enabled: true,
    defaultProtocolProfileId: '',
    protocolCode: '',
    protocolVersion: '',
    baseUrl: '',
    defaultHealthCheckModel: '',
    defaultSupportedModels: [],
    capabilities: [],
    protocolProfiles: []
  } as ProviderDefinition
  const projectedDeepSeek = testProviderByCode('deepseek')
  const merged = mergeAccountProviderDefinitions([projectedDeepSeek], [retiredDeepSeek])
  const form = defaultAccountForm('deepseek', '', merged)
  assert.equal(form.protocolFamily, 'openai', '投影装配必须持续提供账户协议族（否则协议只读展示为空）')
  assert.equal(merged[0].defaultProtocolProfileId, 'deepseek_openai_v1', '投影默认档案取 registry 默认标记（OpenAI 档），不是字典序第一的 Anthropic 档')
  assert.equal(form.providerProtocolProfileId, 'deepseek_openai_v1', '详情未加载时表单必须使用投影默认档案')
  assert.equal(merged[0].protocolProfiles.length, 2, '投影装配的 DeepSeek 两个协议档案不得被空的服务端定义覆盖')

  const staleDefinition = {
    ...retiredDeepSeek,
    defaultProtocolProfileId: 'profile_server_v1',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    baseUrl: 'https://server.example/v1',
    defaultSupportedModels: ['server-model'],
    capabilities: ['chat'],
    protocolProfiles: [{
      id: 'profile_server_v1',
      providerCode: 'deepseek',
      name: 'server profile',
      enabled: true,
      protocolCode: 'openai',
      protocolVersion: 'v1',
      baseUrl: 'https://server.example/v1',
      defaultHealthCheckModel: 'deepseek-v4-flash',
      protocolFamily: 'openai',
      capabilities: ['chat'],
      endpointFamilies: []
    }]
  } as ProviderDefinition
  const mergedWithServerProfiles = mergeAccountProviderDefinitions([projectedDeepSeek], [staleDefinition])
  assert.deepEqual(mergedWithServerProfiles[0].protocolProfiles, projectedDeepSeek.protocolProfiles, '服务端旧档案不得覆盖投影装配的协议档案')
  assert.equal(mergedWithServerProfiles[0].defaultProtocolProfileId, projectedDeepSeek.defaultProtocolProfileId, '默认档案必须以投影为准')
  assert.equal(mergedWithServerProfiles[0].baseUrl, 'https://server.example/v1', '供应商级 Base URL 元数据允许由服务端详情覆盖')
  assert.deepEqual(mergedWithServerProfiles[0].defaultSupportedModels, ['server-model'], '供应商级默认模型元数据允许由服务端详情覆盖')
}

async function verifyAsyncProviderDefinitionDefaults(): Promise<void> {
  const initialDefaults = providerDefaults({
    providerProtocolProfileId: 'fallback-profile',
    baseUrl: 'https://fallback.example/v1'
  })
  const resolvedDefaults = providerDefaults({
    providerProtocolProfileId: 'server-profile',
    connectionPresetCode: 'server-preset',
    protocolFace: 'chat_completions',
    baseUrl: 'https://server.example/v1'
  })
  const form = providerDefaults(initialDefaults)
  const definitionDeferred = deferred<ProviderDefinition | undefined>()
  const applyPromise = applyProviderDefinitionDefaultsAfterLoad({
    ensureDefinition: () => definitionDeferred.promise,
    form,
    initialDefaults,
    isCurrent: () => true,
    resolvedDefaults: () => resolvedDefaults
  })

  assert.equal(form.baseUrl, initialDefaults.baseUrl, '详情返回前不得提前应用未加载的默认值')
  definitionDeferred.resolve({ code: 'gpt' } as ProviderDefinition)
  await applyPromise
  assert.deepEqual(form, resolvedDefaults, '详情返回后必须用权威 definition 的 profile 和 Base URL 替换 fallback 默认值')

  const editedForm = providerDefaults(initialDefaults)
  const editedDeferred = deferred<ProviderDefinition | undefined>()
  const editedApplyPromise = applyProviderDefinitionDefaultsAfterLoad({
    ensureDefinition: () => editedDeferred.promise,
    form: editedForm,
    initialDefaults,
    isCurrent: () => true,
    resolvedDefaults: () => resolvedDefaults
  })
  editedForm.baseUrl = 'https://user.example/v1'
  editedDeferred.resolve({ code: 'gpt' } as ProviderDefinition)
  await editedApplyPromise
  assert.equal(editedForm.baseUrl, 'https://user.example/v1', '详情请求期间的用户输入不得被异步回填覆盖')
  assert.equal(editedForm.providerProtocolProfileId, 'server-profile', '字段级 pristine 判定：只保留被触碰的字段，未触碰默认字段仍回填（域默认 watch 改写不再整体阻断回填）')
}

function providerDefaults(overrides: Partial<{
  providerProtocolProfileId: string
  connectionPresetCode: string
  protocolFamily: 'openai'
  protocolFace: '' | 'chat_completions' | 'responses'
  baseUrl: string
  clientCompatibility: 'openai_standard'
  supportedEndpointModes: ['chat_json']
  healthCheckEndpointMode: 'chat_json'
}> = {}) {
  return {
    providerProtocolProfileId: 'fallback-profile',
    connectionPresetCode: 'fallback-preset',
    protocolFamily: 'openai' as const,
    protocolFace: '' as '' | 'chat_completions' | 'responses',
    baseUrl: 'https://fallback.example/v1',
    clientCompatibility: 'openai_standard' as const,
    supportedEndpointModes: ['chat_json'] as ['chat_json'],
    healthCheckEndpointMode: 'chat_json' as const,
    ...overrides
  }
}

function deferred<T>(): { promise: Promise<T>; resolve: (value: T) => void } {
  let resolvePromise!: (value: T) => void
  const promise = new Promise<T>((resolve) => {
    resolvePromise = resolve
  })
  return { promise, resolve: resolvePromise }
}

function sourceBetween(source: string, start: string, end: string): string {
  const startIndex = source.indexOf(start)
  const endIndex = source.indexOf(end, startIndex + start.length)
  assert.notEqual(startIndex, -1, `未找到源码起点：${start}`)
  assert.notEqual(endIndex, -1, `未找到源码终点：${end}`)
  return source.slice(startIndex, endIndex)
}
