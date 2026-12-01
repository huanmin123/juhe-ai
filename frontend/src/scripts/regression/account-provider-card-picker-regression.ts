import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const selectorSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountFormSelector.vue', import.meta.url)),
  'utf8'
)
const modalSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountEditModal.vue', import.meta.url)),
  'utf8'
)
const accountsViewSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountsView.vue', import.meta.url)),
  'utf8'
)
const protocolFieldSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountProtocolField.vue', import.meta.url)),
  'utf8'
)

const selectorTemplate = componentTemplate(selectorSource)
const selectorScript = componentScript(selectorSource)
const protocolFieldTemplate = componentTemplate(protocolFieldSource)
const protocolFieldScript = componentScript(protocolFieldSource)

// ---- ① 新建态卡片墙：搜索、grid、ProviderIcon、卡片点击只 emit 既有事件 ----

const cardGridSource = sourceBetween(selectorTemplate, '<div v-if="pickerExpanded" class="provider-picker">', '</section>')
assert.match(selectorTemplate, /v-model:value="searchKeyword"/, '卡片墙必须提供搜索框绑定')
assert.match(selectorTemplate, /placeholder="搜索供应商名称或代码"/, '搜索框必须可辨识')
assert.match(cardGridSource, /class="provider-card-grid"/, '卡片墙必须是 grid 布局')
assert.match(cardGridSource, /v-for="provider in visibleProviders"/, '卡片必须按过滤+排序后的清单渲染')
assert.match(cardGridSource, /@click="handleProviderCardClick\(provider\.code\)"/, '卡片必须可点击')
assert.match(cardGridSource, /accountCountText\(provider\.code\)/, '卡片必须渲染账户计数文案')
assert.match(cardGridSource, /没有匹配的供应商/, '搜索无结果必须给空态文案')

// 横向卡片解剖：左 logo 块（ProviderIcon），右侧 名称→账户数 纵向排列。
// 协议标签整行已按用户裁决删除，不做间距补偿、不新增其他协议徽标。
const cardItemSource = sourceBetween(cardGridSource, '<button', '</button>')
assert.match(cardItemSource, /class="provider-card-logo"[\s\S]*?<ProviderIcon[\s\S]*?:size="26"/, '左侧 logo 块必须承载 ProviderIcon（size 26）')
assert.match(cardItemSource, /class="provider-card-body"[\s\S]*?provider-card-name[\s\S]*?provider-card-count/, '卡片主体必须按 名称→账户数 排列')
assert.doesNotMatch(cardItemSource, /provider-card-types/, '卡片不得再渲染协议标签行')
assert.doesNotMatch(cardItemSource, /type-tag|protocolFamily/, '卡片不得以其他徽标形式重新引回协议族')
assert.doesNotMatch(cardItemSource, /provider\.description/, '卡片按新设计不再渲染供应商描述')
assert.doesNotMatch(selectorSource, /provider-card-types|providerAccountTypeTags|accountProtocolFamilyText/, '卡片协议标签与协议族文案依赖必须整体退场')

const countTextSource = sourceBetween(selectorSource, 'function accountCountText(', '</script>')
assert.match(countTextSource, /个账户/, '有账户的卡片必须显示「N 个账户」')
assert.match(countTextSource, /还没有账户/, '零账户卡片必须显示「还没有账户」')

const visibleProvidersSource = sourceBetween(selectorScript, 'const visibleProviders = computed', '// 点选卡片只上报既有 select-provider 事件')
assert.match(selectorScript, /const enabledProviders = computed\(\(\) => props\.providers\.filter\(\(provider\) => provider\.enabled\)\)/, '卡片墙只展示 enabled 供应商')
assert.match(visibleProvidersSource, /provider\.name\.toLowerCase\(\)\.includes\(keyword\)[\s\S]*?provider\.code\.toLowerCase\(\)\.includes\(keyword\)/, '搜索必须按名称与 code 不区分大小写过滤')
assert.match(visibleProvidersSource, /\.sort\(\(a, b\) => b\.count - a\.count \|\| a\.index - b\.index\)/, '有账户必须在前按数量降序')
assert.match(visibleProvidersSource, /const withoutAccounts = ranked[\s\S]*?a\.index - b\.index/, '无账户供应商必须保持传入顺序')
assert.match(visibleProvidersSource, /props\.accountCounts\[provider\.code\] \?\? 0/, '账户计数必须来自 accountCounts prop')

const cardClickSource = sourceBetween(selectorScript, 'function handleProviderCardClick(', 'function accountCountText(')
assert.match(cardClickSource, /emit\('select-provider', code\)/, '卡片点击必须 emit 既有 select-provider 事件')
assert.match(cardClickSource, /pickerExpanded\.value = false/, '卡片点击后必须收起为配置态')
assert.match(cardClickSource, /emit\('picker-expanded-change', false\)/, '点选卡片进入配置阶段必须通知上层展示配置区')
assert.doesNotMatch(cardClickSource, /loadCurrentProviderModelOptions|providers\.definitions|api\./, '卡片点击不得预取模型目录或全量 definitions')

// ---- ② 阶段二：摘要条与「更换」入口已删（2026-12-01 用户裁决）——图标上移标题，更换=关弹窗重选 ----

assert.match(selectorTemplate, /'picker-collapsed': !pickerExpanded/, '收起态必须整节隐藏（不留空摘要区）')
assert.doesNotMatch(selectorSource, /provider-summary-bar|provider-summary-name|handlePickerExpand|>更换</, '摘要条与「更换」入口必须整体退场')
assert.match(cardGridSource, /v-if="pickerExpanded"/, '卡片墙必须受展开状态控制')

// ---- 展开状态：弹窗每次打开复位——新建展开，克隆保持收起 ----

const expandResetSource = sourceBetween(selectorScript, 'watch(() => props.open', 'const enabledProviders')
assert.match(expandResetSource, /if \(!next\) return[\s\S]*?pickerExpanded\.value = !props\.cloning/, '弹窗打开复位必须区分新建与克隆：新建展开卡片墙，克隆保持收起直接进入阶段二')
assert.match(expandResetSource, /emit\('picker-expanded-change', pickerExpanded\.value\)/, '弹窗打开复位必须按「新建展开/克隆收起」语义通知上层')

// ---- 对外契约：协议选择整体迁出选择器（改由检查模型右侧的 AccountProtocolField 承载） ----

for (const prop of [
  'providerCode: string',
  'providers: ProviderDefinition[]',
  'selectedProvider?: ProviderDefinition',
  'accountCounts?: Record<string, number>',
  'cloning?: boolean',
  'open?: boolean'
]) {
  assert.ok(selectorScript.includes(prop), `AccountFormSelector 既有 prop 不得缺失或改名：${prop}`)
}
assert.match(selectorScript, /\(event: 'select-provider', providerCode: string\): void/, 'select-provider 事件名不得变化')
assert.match(selectorScript, /\(event: 'picker-expanded-change', expanded: boolean\): void/, '选择器必须声明展开状态外报事件')
assert.doesNotMatch(selectorScript, /protocolChoices|protocolFamily|selectedProtocolProfile|select-protocol|editing: boolean/, '选择器不得再承载协议/编辑态契约')
assert.doesNotMatch(selectorSource, /a-segmented|protocol-readonly|accountProtocolFamilyText|a-dropdown|a-menu|handleProviderMenuClick|providerAccountTypeCount/, '协议单选、只读协议、旧下拉与账户类型选择必须整体退场')
assert.doesNotMatch(selectorSource, /accountTypeChoices|select-type-choice|accountTypeText/, '账户类型选择契约必须整体退场')

// ---- ③ AccountProtocolField：检查模型右列下拉；编辑/单选项/非 chat/投影缺失一律静态文本 ----

assert.match(protocolFieldTemplate, /<span>协议<\/span>/, '协议字段标签必须是「协议」')
assert.match(protocolFieldTemplate, /账户只承接所选协议；创建后不可修改。/, '协议帮助提示必须说明单协议承接与创建后不可改')
const protocolFacesSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/accountProtocolFaces.ts', import.meta.url)),
  'utf8'
)
assert.doesNotMatch(protocolFacesSource, /全部（|仅 Chat|仅 Responses|join\(' \/ '\)/, '协议下拉不得再有「全部」组合项、「仅」前缀或声明面拼接回退')
assert.match(protocolFacesSource, /for \(const face of orderedChatFaces\(profile\.protocolFaces \?\? \[\]\)\) \{\s*options\.push\(accountProtocolChoiceOption\(profile\.id, face\.code, accountProtocolFaceLabel\(face\)\)\)/, '选项必须按档案声明面逐项派生')
assert.match(protocolFacesSource, /Gemini GenerateContent/, 'Gemini 协议名必须是全名 Gemini GenerateContent')
assert.match(protocolFieldTemplate, /v-if="readonly" class="protocol-readonly"/, '编辑/单选项/非 chat/投影缺失必须静态文本展示')
assert.match(protocolFieldTemplate, /<a-select[\s\S]*?:options="options"[\s\S]*?:value="selectedValue"/, '协议下拉必须绑定面选项与当前选择值')
assert.doesNotMatch(protocolFieldTemplate, /:disabled="true"|<a-select[^>]*disabled/, '协议字段不得渲染 disabled select')
assert.doesNotMatch(protocolFieldTemplate, /a-select-opt-group|a-optgroup|optGroup/, '协议下拉必须使用扁平 options（不得分组）')
assert.match(protocolFieldScript, /accountProtocolChoiceOptions/, '选项派生必须来自统一面文案层')
assert.match(protocolFieldScript, /accountIdentityProtocolText/, '只读文案必须来自统一身份面文案层')
assert.match(protocolFieldScript, /props\.editing[\s\S]*?props\.form\.capabilityDomain !== 'chat'[\s\S]*?options\.value\.length <= 1/, '只读判定必须覆盖编辑态、非 chat 域与单选项')
assert.match(protocolFieldScript, /暂无可用协议/, '投影缺失时必须展示「暂无可用协议」')
assert.match(protocolFieldScript, /emit\('select-protocol-choice', \{ profileId: option\.profileId, face: option\.face \}\)/, '选择必须上报 select-protocol-choice { profileId, face }')

// ---- ④ AccountEditModal：选择器不绑协议；协议面事件从凭据段透传到页面 ----

assert.match(modalSource, /accountCounts\?: Record<string, number>/, 'AccountEditModal 必须以 accountCounts prop 接收卡片墙全量计数')
assert.match(modalSource, /accountCounts: \(\) => \(\{\}\)/, 'accountCounts prop 必须缺省空对象（计数未加载时不显示旧值）')
assert.doesNotMatch(modalSource, /const accountCounts = computed/, '卡片计数不得再由弹窗内部从已加载账户行归并')
assert.doesNotMatch(modalSource, /accounts\?: AccountListItem\[\]/, 'accounts prop 必须移除（计数改为 provider-counts 读时聚合）')

const modalSelectorSlice = sourceBetween(modalSource, '<AccountFormSelector', '/>')
assert.match(modalSelectorSlice, /:account-counts="accountCounts"/, '统一 AccountFormSelector 必须接收 accountCounts')
assert.match(modalSelectorSlice, /:open="open"/, '统一 AccountFormSelector 必须接收 open 以复位展开状态')
assert.match(modalSelectorSlice, /@select-provider="\$emit\('select-provider', \$event\)"/, 'select-provider 事件必须原样上抛')
assert.match(modalSelectorSlice, /@picker-expanded-change="providerPickerExpanded = \$event"/, '弹窗必须监听选择器展开状态事件')
assert.match(modalSelectorSlice, /:cloning="cloning"/, '统一 AccountFormSelector 必须接收 cloning')
assert.doesNotMatch(modalSelectorSlice, /protocol|editing="editing"|@select-protocol/, '选择器不再承载协议选项与编辑态')

const modalApiKeySlice = sourceBetween(modalSource, '<AccountApiKeySection', '/>')
assert.match(modalApiKeySlice, /:selected-provider="selectedProvider"/, '凭据段必须接收当前供应商（协议面选项来源）')
assert.match(modalApiKeySlice, /:selected-protocol-profile="selectedProtocolProfile"/, '凭据段必须接收当前协议档案（只读面文案来源）')
assert.match(modalApiKeySlice, /@select-protocol-choice="\$emit\('select-protocol-choice', \$event\)"/, 'select-protocol-choice 必须从凭据段原样上抛')
assert.match(accountsViewSource, /@select-protocol-choice="selectProtocolChoice"/, '页面必须接入 selectProtocolChoice（跨档案走 selectProtocol 重置链）')
assert.match(accountsViewSource, /selectProtocolChoice,/, '页面必须从组合式函数取出 selectProtocolChoice')

// 既有 open-watch 默认名逻辑与第 3 步探活文案不受影响
assert.match(modalSource, /if \(!props\.editing && !props\.form\.name\.trim\(\)\) \{[\s\S]*?defaultAccountNameFromBaseUrl\(props\.form\.baseUrl\)/, 'open-watch 默认名逻辑不得移动')
assert.equal((modalSource.match(/持续恢复探活/g) ?? []).length, 2, '第 3 步「持续恢复探活」文案位置不得变化')
assert.doesNotMatch(modalSource, /<AccountMediaForm|AccountMediaForm\.vue/, '媒体域独立表单已退役，所有域共用三步向导')

// ---- ⑤ provider-counts 读时聚合全链：AccountsView 打开创建弹窗拉一次，prop 直达卡片 ----

const accountsViewModalSlice = sourceBetween(accountsViewSource, '<AccountEditModal', '/>')
assert.match(accountsViewModalSlice, /:account-counts="providerAccountCounts"/, 'AccountsView 必须向 AccountEditModal 传入读时聚合的全量计数')
assert.doesNotMatch(accountsViewModalSlice, /:accounts="/, 'AccountsView 不得再把已加载列表行传给弹窗当计数源')
assert.match(accountsViewModalSlice, /:cloning="Boolean\(cloningSourceId\)"/, 'AccountsView 必须以 cloningSourceId 驱动弹窗克隆态')

const countsLoaderSource = sourceBetween(accountsViewSource, 'async function loadProviderAccountCounts(', 'watch(modalOpen')
assert.match(countsLoaderSource, /api\.accounts\.providerCounts\(params\)/, '管理面必须调用 accounts.providerCounts 读时聚合接口')
assert.match(countsLoaderSource, /api\.myAccounts\.providerCounts\(params\)/, '用户面必须调用 myAccounts.providerCounts 读时聚合接口')
assert.match(countsLoaderSource, /domain: capabilityDomain\.value/, '计数请求必须携带当前能力域')
assert.match(countsLoaderSource, /systemAccountId: scope\.systemAccountId/, '管理面计数必须随 systemAccountId 范围参数')
assert.match(countsLoaderSource, /message\.error\(extractApiErrorMessage\(error, '加载供应商账户计数失败'\)\)/, '计数拉取失败必须显式报错，不得静默显示 0')

const countsWatchSource = sourceBetween(accountsViewSource, 'watch(modalOpen', 'watch(')
assert.match(countsWatchSource, /if \(!editingId\.value\) void loadProviderAccountCounts\(\)/, '只有创建态打开弹窗才拉取计数（编辑态无卡片墙）')

// ---- ⑥ 两阶段交互：阶段一弹窗只呈现供应商卡片 ----

assert.match(modalSource, /const providerPickerExpanded = ref\(true\)/, '弹窗必须持有卡片墙展开状态')
assert.match(modalSource, /const providerSelectionStage = computed\(\(\) => !props\.editing && !props\.cloning && providerPickerExpanded\.value\)/, '弹窗必须以「卡片墙展开且非编辑/克隆」判定阶段一（克隆豁免阶段一）')
assert.match(modalSource, /v-show="editing \|\| \(wizardStep === 1 && !providerPickerExpanded\)"/, '凭据配置区必须在卡片墙展开期间隐藏')
assert.match(modalSource, /<span v-if="!editing \|\| loading" class="modal-title-create">/, '标题槽必须经 displayTitle 呈现（创建/克隆配置态为图标+标题容器）')
assert.match(modalSource, /v-if="!editing && !providerSelectionStage && !loading"/, '阶段一（供应商未选）标题不得显示供应商图标')
assert.match(modalSource, /const displayTitle = computed\(\(\) => \(providerSelectionStage\.value \? '添加账户' : props\.title\)\)/, '阶段一标题必须是中性的「添加账户」')
assert.match(modalSource, /:footer="modalFooter"/, '阶段一必须隐藏底部按钮区')
assert.match(modalSource, /const modalFooter = computed\(\(\) => \(providerSelectionStage\.value \|\| props\.authorizedEditing \? null : undefined\)\)/, '阶段一与授权详情态必须隐藏底部按钮区，由 modalFooter 控制而非写死')
assert.match(modalSource, /v-if="!editing && !providerSelectionStage" class="wizard-steps"/, '阶段一必须隐藏向导步骤指示')

console.log('账户供应商卡片墙回归通过：阶段一弹窗只呈现供应商卡片（中性标题/无向导/无凭据头/无底部按钮）+ 横向卡片（logo/名称/账户数，协议标签已删除且无补偿徽标）+ 阶段二摘要条与「更换」入口已删（图标上移标题，更换=关弹窗重选）+ 全量计数读时聚合（provider-counts 双面接口，不受分页筛选影响）+ 搜索/排序 + 协议选择迁至检查模型右列（编辑/单选项/非 chat/投影缺失静态文本）+ 克隆态豁免阶段一 + 卡片点击零预取 + 媒体域复用统一向导（AccountMediaForm 已退役）')

function componentTemplate(source: string): string {
  return source.slice(source.indexOf('<template>'), source.lastIndexOf('</template>'))
}

function componentScript(source: string): string {
  return source.slice(source.indexOf('<script setup'), source.indexOf('</script>'))
}

function sourceBetween(source: string, start: string, end: string): string {
  const startIndex = source.indexOf(start)
  const endIndex = source.indexOf(end, startIndex + start.length)
  assert.notEqual(startIndex, -1, `未找到源码起点：${start}`)
  assert.notEqual(endIndex, -1, `未找到源码终点：${end}`)
  return source.slice(startIndex, endIndex)
}
