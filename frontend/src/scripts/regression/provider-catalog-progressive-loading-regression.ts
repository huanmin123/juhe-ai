import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

// 模型广场页与供应商目录退役设计 §4.4/§5：原 ProvidersView 弹窗取数时序断言整体改写为
// 锁 ModelPlazaView 的广场页取数时序——进入页面加载一次、created/deleted 重载、
// updated 就地替换、无手动刷新入口、KeepAlive 失活/身份切换不作废页面激活门禁、无自动刷新。
// 2026-11-26 目标：个人目录退役，用户面只读、管理员只维护 global 与 builtin 价格改配，
// 广场不再有归属筛选/systemAccountId 代维。
const view = readFileSync(new URL('../../views/providers/ModelPlazaView.vue', import.meta.url), 'utf8')
const api = readFileSync(new URL('../../api/domains/providers.ts', import.meta.url), 'utf8')

function sourceBetween(source: string, start: string, end: string): string {
  const startIndex = source.indexOf(start)
  const endIndex = source.indexOf(end, startIndex + start.length)
  assert.notEqual(startIndex, -1, `缺少源码片段起点：${start}`)
  assert.notEqual(endIndex, -1, `缺少源码片段终点：${end}`)
  return source.slice(startIndex, endIndex)
}

// 聚合读接口：广场页只走一次聚合加载，不再逐供应商请求目录
assert.match(api, /modelPlaza:.*\/providers\/models\/plaza/, '广场必须使用聚合读接口一次加载')
assert.doesNotMatch(view, /providers\.detail|loadProviderModelCatalogResource|api\.providers\.models\(/, '广场页不得夹带逐供应商目录或完整 provider detail 请求')
assert.match(view, /function plazaQueryParams\(\): ProviderModelPlazaParams \| undefined \{\s*[\s\S]*?return isManagementView\.value \? \{ viewScope: 'admin' \} : undefined/, '用户面请求不带参数；管理面只带 viewScope')
assert.doesNotMatch(view, /systemAccountId|SystemPrincipalSelect|useRemoteSystemAccountOptions|system-account-filter/, '个人目录退役后广场不再有归属筛选与系统账户代维')
assert.match(view, /v-if="isManagementView" type="primary" :disabled="loading" @click="openCreateModel"/, '「添加模型」仅管理面显示，用户面只读')

// 进入页面加载一次：无前置详情请求
const onMountedSource = sourceBetween(view, 'onMounted(() => {', 'onDeactivated(')
assert.match(onMountedSource, /void reloadPlaza\(\)/, '进入页面必须加载一次聚合数据')
assert.doesNotMatch(onMountedSource, /providers\.detail|ensureActiveProviderDetail/, '进入广场不得预取完整 provider detail')

// 迟到响应隔离：请求代次 + 身份签名双门禁
assert.match(view, /const requestSequence = \+\+plazaRequestSequence/, '广场加载必须使用独立请求代次隔离迟到响应')
assert.match(view, /authState\.revision\.value[\s\S]*viewer\?\.id[\s\S]*viewer\?\.role[\s\S]*query\?\.viewScope/, '聚合请求签名必须包含 auth revision、viewer 与 viewScope')
assert.match(view, /if \(!isCurrentPlazaRequest\(requestSequence, requestSignature\)\) return/, '广场写回、错误和 loading 必须校验当前身份上下文')
assert.match(view, /finally \{\s*if \(requestSequence === plazaRequestSequence\) loading\.value = false\s*\}/, '旧请求的 finally 只能清除自身仍为当前代次的加载态，不能覆盖新请求')

// 刷新契约：顶部工具栏与状态行已移除，不提供手动刷新入口；分页底部显示总数；无激活自动刷新与轮询
assert.doesNotMatch(view, /ResponsiveListToolbar/, '模型广场顶部工具栏与刷新入口已移除')
assert.doesNotMatch(view, /@refresh=/, '模型广场不提供手动刷新入口')
assert.doesNotMatch(view, /plaza-status-line|plaza-status-meta|USD 结算|家供应商/, '模型广场顶部状态行与 USD 结算标识已移除')
assert.match(view, /:show-total="plazaPaginationTotal"/, '模型广场总数必须在底部分页显示')
assert.match(view, /onActivated\(\(\) => \{\s*pageActive = true\s*\}\)/, '重新激活只能恢复请求门禁，不得自动加载')
assert.doesNotMatch(view, /setInterval|setTimeout\([\s\S]*reloadPlaza/, '广场不得周期轮询或延时自动刷新聚合数据')

// 创建/删除成功后重载；编辑成功就地替换
const formSavedSource = sourceBetween(view, 'function handleFormSaved', 'function rowActions')
assert.match(formSavedSource, /record\.value = null/, '表单操作成功后必须关闭详情抽屉，避免展示过期快照')
assert.match(formSavedSource, /if \(payload\.kind === 'updated'\) \{\s*plazaItems\.value = plazaItems\.value\.map\(\(item\) => item\.id === payload\.result\.id \? payload\.result : item\)\s*return\s*\}/, '编辑成功必须就地替换同 id 行，不得整表重载')
assert.match(formSavedSource, /\}\s*void reloadPlaza\(\)/, '创建与删除成功后必须重载聚合数据')

// 「查看模型」跳转预选：路由 query 直接映射厂商标签
assert.match(view, /if \(routeProviderCode\) selectedVendor\.value = routeProviderCode/, '进入页面必须按路由 providerCode 预选厂商标签')
assert.match(view, /watch\(\(\) => route\.query\.providerCode[\s\S]*selectVendor\(code\)/, 'KeepAlive 存活期的新跳转也必须同步厂商标签预选')

// KeepAlive 失活/身份切换：作废请求但不清数据、不关页面激活门禁
assert.match(view, /onDeactivated\(\(\) => \{\s*deactivatePlazaPage\(\)\s*\}\)/, 'KeepAlive 停用必须关闭请求门禁并作废聚合请求')
assert.match(view, /function deactivatePlazaPage\(\): void \{\s*pageActive = false[\s\S]*invalidatePlazaRequests\(\)/, 'KeepAlive 停用必须单独关闭请求门禁并作废请求')
const invalidatePlazaRequestsSource = sourceBetween(view, 'function invalidatePlazaRequests', 'function deactivatePlazaPage')
assert.doesNotMatch(invalidatePlazaRequestsSource, /plazaProviders\.value = \[\]|plazaItems\.value = \[\]/, 'KeepAlive 停用不得清空已加载聚合数据')
assert.doesNotMatch(invalidatePlazaRequestsSource, /pageActive\s*=/, '请求失效不得关闭当前页面的激活门禁')
assert.match(invalidatePlazaRequestsSource, /plazaRequestSequence \+= 1[\s\S]*loading\.value = false/, '请求失效必须复位加载态，避免旧 finally 因代次失效而遗留禁用状态')
const resetPlazaPageStateSource = sourceBetween(view, 'function resetPlazaPageState', 'function selectVendor')
assert.match(resetPlazaPageStateSource, /plazaProviders\.value = \[\][\s\S]*plazaItems\.value = \[\]/, '身份切换必须通过独立重置路径清空旧聚合数据')
assert.doesNotMatch(resetPlazaPageStateSource, /pageActive\s*=/, '身份切换清空广场状态后必须保留当前页面的激活门禁')
const authRevisionWatcherSource = sourceBetween(view, 'watch(() => authState.revision.value', 'async function reloadPlaza')
assert.match(authRevisionWatcherSource, /resetPlazaPageState\(\)[\s\S]*formModalOpen\.value = false/, '身份切换必须作废聚合数据并关闭表单')
assert.doesNotMatch(authRevisionWatcherSource, /invalidateSystemAccountOptions|systemAccountFilter|systemAccounts/, '身份切换不再有归属选项可失效')
assert.doesNotMatch(authRevisionWatcherSource, /reloadPlaza/, '身份切换必须清空旧聚合数据，且不自动加载新身份数据')

// 加载态与操作区门禁：刷新期间拒绝旧行操作；行操作按管理面/用户面分流
assert.match(view, /function rowActions\(record: ProviderModelPricing\): RowActionItem\[\] \{\s*if \(loading\.value\) return \[\]/, '聚合刷新期间不得保留旧行操作')
assert.match(view, /buildPlazaRowActions\(record, \{ isManagementView: isManagementView\.value \}\)/, '行操作必须按管理面/用户面分流，用户面只读')
assert.match(view, /function handleModelAction\(key: string, record: ProviderModelPricing\) \{\s*if \(loading\.value\) return/, '聚合刷新期间必须在事件入口拒绝旧行操作')

// 状态优先级与错误透出：loading > 错误/空 > 筛选空；错误原文透出
assert.match(view, /v-if="loading" class="model-card-grid"/, '加载期必须只渲染骨架，不得闪现筛选空态')
assert.match(view, /v-else-if="loadError \|\| !plazaItems\.length"/, '错误与空数据共用空态分支（优先级 loading > 错误/空 > 筛选空）')
assert.match(view, /v-else-if="!filteredModels\.length" class="page-empty-card" description="没有匹配的模型"/, '筛选无结果必须与加载/错误空态区分')
assert.match(view, /extractModelErrorMessage\(error, '加载模型广场失败'\)/, '加载失败必须透出错误信息')
console.log('provider-catalog-progressive-loading-regression: ok')
