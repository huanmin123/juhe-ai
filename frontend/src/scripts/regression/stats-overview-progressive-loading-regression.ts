import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { hasDailyConsumptionData } from '../../views/stats/statsChartOptions'

const viewSource = readFileSync(new URL('../../views/stats/StatsView.vue', import.meta.url), 'utf8')
const routerSource = readFileSync(new URL('../../router/index.ts', import.meta.url), 'utf8')
const layoutSource = readFileSync(new URL('../../layouts/AppLayout.vue', import.meta.url), 'utf8')
const apiSource = readFileSync(new URL('../../api/domains/stats.ts', import.meta.url), 'utf8')
const chartSource = readFileSync(new URL('../../views/stats/statsChartOptions.ts', import.meta.url), 'utf8')
// Node backend 已归档（X02），sqlite-read-worker.ts 契约源未随归档保留，
// stats.routes.ts 归档快照也已死；usage-overview 路由与分节查询契约的现役
// 等价实现是 Go gateway statreads（statreads.go 注册 /usage-overview/<section>，
// usageoverview.go 按分节分发独立只读查询；Node SQLite read worker 概念无 Go 对应物）。
const statreadsMountSource = readFileSync(new URL('../../../../backend-go/projects/gateway/internal/statreads/statreads.go', import.meta.url), 'utf8')
const usageOverviewSource = readFileSync(new URL('../../../../backend-go/projects/gateway/internal/statreads/usageoverview.go', import.meta.url), 'utf8')

assert.doesNotMatch(viewSource, /api\.(?:stats|myStats)\.usageOverview\(/, '统计首页不得继续调用旧组合 usage-overview')
assert.match(viewSource, /usageOverviewSummary\(/, '统计首页首屏必须调用独立 summary')
assert.match(viewSource, /if \(dateRangeExplicit\.value\) \{[\s\S]*void windowLoad\.catch\(\(\) => undefined\)[\s\S]*\} else \{[\s\S]*await windowLoad/, '显式日期范围不得等待 usage-window 才请求摘要')
assert.match(viewSource, /IntersectionObserver/, '四个图表必须按视口触发加载')
assert.match(viewSource, /const defaultDateRange = \(\) => recentDateRange\(MAX_RANGE_DAYS\)/, '统计概览浏览器初始展示必须为近 31 天')
assert.match(viewSource, /usageOverviewDailyTrend\(\{ \.\.\.rangeParams, systemAccountId \}\)/, '管理端日趋势必须携带当前筛选范围')
assert.match(viewSource, /api\.myStats\.usageOverviewDailyTrend\(rangeParams\)/, '个人端日趋势必须携带当前筛选范围')
assert.match(viewSource, /const rangeParams = resolvedOverviewRangeParams\(\)/, '子图必须使用 summary 已归一化的权威日期范围')
assert.match(viewSource, /function resolvedOverviewRangeParams\(\)[\s\S]*usageOverview\.value\?\.range[\s\S]*startDate: range\.startDate, endDate: range\.endDate/, '默认日期子图不得在跨日时重新推导服务端窗口')
assert.match(viewSource, /async function loadDailyTrend[\s\S]*if \(!usageOverview\.value \|\|/, '日趋势进入视口早于摘要完成时不得提前发请求')
const loadDataSource = viewSource.slice(
  viewSource.indexOf('async function loadData'),
  viewSource.indexOf('async function loadDailyTrend')
)
const clearOverviewIndex = loadDataSource.indexOf('usageOverview.value = undefined')
const requestSummaryIndex = loadDataSource.indexOf('usageOverviewSummary(')
const commitSummaryIndex = loadDataSource.indexOf('usageOverview.value = {')
const requestDailyTrendIndex = loadDataSource.indexOf('if (dailyTrendLoaded.value) void loadDailyTrend(')
assert(
  clearOverviewIndex >= 0 && requestSummaryIndex >= 0 && clearOverviewIndex < requestSummaryIndex,
  '刷新开始必须先清除旧 summary 上下文，避免日趋势复用上一代范围'
)
assert(
  commitSummaryIndex >= 0 && requestDailyTrendIndex >= 0 && commitSummaryIndex < requestDailyTrendIndex,
  'summary 必须先写入权威范围，再允许已进入视口的日趋势发请求'
)
assert.match(viewSource, /const signature = JSON\.stringify\(\[pageSeq, \.\.\.currentAuthSignature\(\), isManagementView\.value \? 'admin' : 'self', systemAccountId \?\? '', rangeParams\.startDate \?\? '', rangeParams\.endDate \?\? ''\]\)/, '日趋势请求签名必须包含页面序号、身份、统计主体和日期筛选')
assert.match(viewSource, /resetDailyTrend\(\)[\s\S]*if \(dailyTrendLoaded\.value\) void loadDailyTrend\(options\.force === true, quiet\)/, '日期筛选刷新必须失效并重新请求日趋势，静默刷新不得切图表 loading')
assert.match(viewSource, /usageOverviewHourlyTrend\(/, '小时趋势必须使用独立端点')
assert.match(viewSource, /usageOverviewModelDistribution\(/, '模型分布必须使用独立端点')
assert.match(viewSource, /usageOverviewErrors\(/, '错误榜必须使用独立端点')
for (const description of [
  '请求和失败按次数统计；平均总耗时取网关均值。',
  '按模型汇总 Token 消耗；没有 Token 的记录会用请求次数参与展示。',
  '统计窗口内失败请求按错误码聚合；悬浮可查看状态码和错误信息。'
]) {
  assert(!viewSource.includes(description), `统计概览不应展示说明文案：${description}`)
}
assert.match(viewSource, /const chartRequestSeq = \{ hourlyTrend: 0, modelDistribution: 0, errors: 0 \}/, '三个图表必须拥有独立请求代次')
assert.match(viewSource, /rangeSignature\(result\.range\) !== rangeSignature\(currentOverview\.range\)/, '图表结果必须校验服务端归一化 range')
assert.match(viewSource, /dailyTrendError\.value = '图表范围已变化，请重试'/, '日趋势结果也必须执行 range fence')
assert.match(viewSource, /chartObserver\?\.unobserve\(entry\.target\)/, '图表首次进入视口后不得重复观察并发请求')
assert.match(viewSource, /if \(disposed \|\| !pageActive\.value\) return/, '失活或卸载后排队的视口回调不得重新发起图表请求')
assert.match(viewSource, /await windowLoad\s+if \(requestSeq !== statsRequestSeq\) return/, '等待统计窗口期间失效的请求不得继续发起摘要请求')
assert.match(viewSource, /\.\.\.currentAuthSignature\(\)/, '请求签名必须包含 auth revision 与当前用户身份')
assert.match(viewSource, /onDeactivate:\s*handlePageDeactivate/, 'KeepAlive 失活必须使在途统计请求失效')
const activatedSource = viewSource.match(/onActivated\(\(\) => \{[\s\S]*?\n\}\)/)?.[0] ?? ''
assert.match(activatedSource, /setupChartObservers\(false\)/, 'KeepAlive 重新激活必须只恢复图表观察')
assert.match(activatedSource, /initialLoadInterrupted[\s\S]*!usageOverview\.value[\s\S]*loadData\(\{ forceUsageWindow:/, 'KeepAlive 仅能在初始请求失活中断且无首个结果时恢复必要加载')
assert.match(viewSource, /const pendingTargets = targets\.filter\(\(\[, section\]\) => !isSectionLoaded\(section\)\)/, '重新激活只能恢复尚未完成首次渐进加载的图表观察')
assert.match(viewSource, /function isSectionLoaded[\s\S]*dailyTrendResolved[\s\S]*chartSectionResolved\.hourlyTrend[\s\S]*chartSectionResolved\.modelDistribution[\s\S]*chartSectionResolved\.errors/, 'section 是否完成必须以成功写入为准；失活作废在途请求后必须允许重新观察补拉')
const authRevisionWatcher = viewSource.match(/watch\(\(\) => authState\.revision\.value, \(\) => \{[\s\S]*?\n\}\)/)?.[0] ?? ''
assert.doesNotMatch(authRevisionWatcher, /\b(?:loadData|loadUsageStatsWindow|load)\s*\(/, '身份变化不得加载统计数据或系统账户选项')
assert.match(authRevisionWatcher, /invalidateStatsRequests\(\)[\s\S]*invalidateSystemAccountOptions\(\)[\s\S]*systemAccounts\.value = \[\][\s\S]*selectedSystemAccountId\.value = allSystemAccountsValue[\s\S]*selectedSystemAccount\.value = undefined[\s\S]*resetSystemAccountOptionsSearch\(\)/, '身份变化必须使系统账户选项失效并清空旧筛选')
assert.match(viewSource, /:error="summaryError"/, 'summary 加载失败必须显示可区分于零数据的区块错误态')
assert.match(viewSource, /:on-retry="\(\) => loadData\(\{ force: true \}\)"/, 'summary 错误态必须允许定点重试')

function routeDefinition(path: string): string {
  const start = routerSource.indexOf(`path: '${path}'`)
  const end = routerSource.indexOf('\n  },', start)
  assert(start >= 0 && end > start, `路由 ${path} 必须存在且边界可识别`)
  return routerSource.slice(start, end)
}

for (const path of ['/my-stats', '/stats']) {
  const definition = routeDefinition(path)
  assert.match(definition, /keepAlive: true/, `${path} 切换菜单后必须保留统计页实例和筛选状态`)
  assert.match(definition, /keepAliveName: 'StatsView'/, `${path} 必须登记 KeepAlive include 的组件名`)
}
assert.match(layoutSource, /<KeepAlive :include="keepAliveComponentNames" :max="keepAliveMax">/, 'AppLayout 必须始终渲染同一个 KeepAlive 容器并按 include 名单缓存')
assert.doesNotMatch(layoutSource, /<KeepAlive v-if=|<KeepAlive v-else/, '不得再用条件 KeepAlive；统计视图切换时容器销毁会清空全部缓存')
assert.match(layoutSource, /meta\.keepAlive === true[\s\S]*meta\.keepAliveName/, 'include 名单必须从路由 meta 汇总，管理页默认不保活')
assert.match(viewSource, /defineOptions\(\{ name: 'StatsView' \}\)/, 'StatsView 必须显式声明与 keepAliveName 一致的组件名')
assert.match(viewSource, /useStatsPageLifecycle\(\{[\s\S]*quiet: true[\s\S]*force: true/, '统计概览重新激活超过 60s 必须静默全量刷新本页数据')

for (const path of ['summary', 'hourly-trend', 'model-distribution', 'errors']) {
  assert(statreadsMountSource.includes(`"/usage-overview/${path}"`), `Go gateway 必须注册 usage-overview/${path}`)
  assert(apiSource.includes(`/stats/usage-overview/${path}`), `管理端 API 必须暴露 usage-overview/${path}`)
  assert(apiSource.includes(`/my-stats/usage-overview/${path}`), `个人端 API 必须暴露 usage-overview/${path}`)
}
assert(!statreadsMountSource.includes('"/usage-overview",'), 'Go gateway 不得继续公开无生产消费者的旧组合 usage-overview')
assert(!apiSource.includes('usageOverview: '), '前端 API 不得继续暴露旧组合 usage-overview')
assert(statreadsMountSource.includes('"/usage-overview/daily-trend"'), 'Go gateway 必须注册 usage-overview/daily-trend')
assert(apiSource.includes('/stats/usage-overview/daily-trend'), '管理端 API 必须暴露 usage-overview/daily-trend')
assert(apiSource.includes('/my-stats/usage-overview/daily-trend'), '个人端 API 必须暴露 usage-overview/daily-trend')
// Node 时代 5 个 get_usage_stats_overview_*_read_only worker operation 的等价契约：
// overviewSectionHandler 按 5 个分节分发到独立只读查询函数。
const usageOverviewSections: Array<[string, string]> = [
  ['summary', 'usageOverviewSummary'],
  ['daily-trend', 'usageOverviewDailyTrend'],
  ['hourly-trend', 'usageOverviewHourlyTrend'],
  ['model-distribution', 'usageOverviewModelDistribution'],
  ['errors', 'usageOverviewErrors']
]
for (const [section, reader] of usageOverviewSections) {
  assert(usageOverviewSource.includes(`case "${section}":`), `usage-overview/${section} 必须有独立分节分发`)
  assert(usageOverviewSource.includes(`d.${reader}(r, scope, rng)`), `${reader} 必须作为独立只读分节查询实现`)
}

const usageTrendOptionSource = chartSource.slice(
  chartSource.indexOf('export function buildUsageTrendOption'),
  chartSource.indexOf('export function hasDailyConsumptionData')
)
assert.doesNotMatch(usageTrendOptionSource, /Token 消耗|item\.totalTokens|name: 'Token'/, '小时趋势图不得继续渲染 Token 系列或 Token 纵轴')
const dailyTrendOptionSource = chartSource.slice(
  chartSource.indexOf('export function buildDailyConsumptionOption'),
  chartSource.indexOf('export function buildModelDistributionOption')
)
const modelDistributionOptionSource = chartSource.slice(
  chartSource.indexOf('export function buildModelDistributionOption'),
  chartSource.indexOf('export function buildErrorOption')
)
assert.match(modelDistributionOptionSource, /value: item\.requestCount/, '模型分布 pie 切片 value 必须固定按请求次数')
assert.doesNotMatch(modelDistributionOptionSource, /value: item\.totalTokens|item\.totalTokens > 0|value\s*:\s*[^,\n]*totalTokens/, '模型分布 pie 切片 value 不得使用 Token 或 fallback')
assert.match(dailyTrendOptionSource, /type: 'bar'/, '筛选范围日消耗必须使用柱状图')
assert.doesNotMatch(dailyTrendOptionSource, /isCost|DailyConsumptionMetric|metric/, '日消耗图必须固定 Token 视图，不得保留指标切换分支')
assert.match(dailyTrendOptionSource, /value: item\.totalTokens/, '日消耗柱高必须固定按 Token')
assert.match(dailyTrendOptionSource, /name: 'Token'/, '日消耗纵轴必须固定标注 Token')
assert.match(dailyTrendOptionSource, /totalCost: item\.totalCost/, '日消耗柱数据必须继续携带成本供 tooltip 展示')
assert.match(viewSource, /hasDailyConsumptionData\(dailyTrend\.value\?\.dailyTrend \?\? \[\]\)/, '日消耗空态必须按 Token 判定')
assert.doesNotMatch(viewSource, /dailyTrendMetric/, '统计概览不得保留 Token/成本指标切换状态')
const costOnlyTrend = [{ statDate: '2026-11-21', totalTokens: 0, totalCost: 0.05 }]
assert.equal(hasDailyConsumptionData(costOnlyTrend), false, '零 Token 的成本记录不得让 Token 图显示有数据')
assert.doesNotMatch(chartSource, /formatCompactInteger\(totalTokens\).*formatInteger\(totalTokens\)/, '日趋势 tooltip 不得在阶梯单位后重复展示精确 Token 数量')

console.log('stats overview progressive loading regression passed')
