import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const modalSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountEditModal.vue', import.meta.url)),
  'utf8'
)
const accountsViewSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountsView.vue', import.meta.url)),
  'utf8'
)
const apiKeySectionSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountApiKeySection.vue', import.meta.url)),
  'utf8'
)
const protocolFieldSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountProtocolField.vue', import.meta.url)),
  'utf8'
)
const checkProtocolFieldSource = readFileSync(
  fileURLToPath(new URL('../../views/accounts/AccountCheckProtocolField.vue', import.meta.url)),
  'utf8'
)
const selectorPath = fileURLToPath(new URL('../../views/accounts/AccountFormSelector.vue', import.meta.url))

const modalTemplate = componentTemplate(modalSource)
const modalScript = componentScript(modalSource)
const protocolFieldTemplate = componentTemplate(protocolFieldSource)
const protocolFieldScript = componentScript(protocolFieldSource)
const checkProtocolFieldTemplate = componentTemplate(checkProtocolFieldSource)
const checkProtocolFieldScript = componentScript(checkProtocolFieldSource)
const apiKeySectionTemplate = componentTemplate(apiKeySectionSource)

// ---- ① 去供应商卡片墙：六域直接进表单，「添加账户」不再先选供应商 ----
//
// 2026-12-02 用户裁决：账户创建不再有供应商卡片墙，表单以 generic 身份直接
// 打开；供应商仅在账户表单内作为可选项。AccountFormSelector 组件整体退役。

assert.equal(existsSync(selectorPath), false, 'AccountFormSelector 卡片墙组件必须删除（去供应商选择）')
assert.doesNotMatch(modalTemplate, /AccountFormSelector|provider-picker|provider-card-grid/, '弹窗模板不得再渲染供应商卡片墙')
assert.doesNotMatch(modalScript, /providerPickerExpanded|providerSelectionStage|wizardProviders|picker-expanded-change/, '供应商卡片墙展开/阶段状态必须整体退场')
assert.doesNotMatch(modalScript, /accountCounts|select-provider/, '卡片账户计数与 select-provider 契约必须整体退场')
assert.doesNotMatch(accountsViewSource, /providerAccountCounts|loadProviderAccountCounts|providerCounts\(|select-provider/, '页面不得再拉取或透传供应商账户计数/选择事件')

// ---- ② AccountProtocolField / AccountCheckProtocolField：支持协议多选 + 检查协议单选 ----

assert.match(protocolFieldTemplate, /<span>支持协议<\/span>/, '协议字段标签必须包含「支持协议」')
assert.doesNotMatch(protocolFieldTemplate, /<span>测试协议<\/span>|测试协议/, '支持协议字段不得再混入测试协议文案')
assert.match(protocolFieldTemplate, /至少一个/, '支持协议帮助提示必须说明至少选一个')
assert.match(
  protocolFieldTemplate,
  /mode="multiple"[\s\S]*?:value="selectedProtocols"[\s\S]*?:options="faceOptions"[\s\S]*?@change="handleProtocolsChange"/,
  '支持协议必须是多选下拉并绑定 faceOptions'
)
assert.match(protocolFieldTemplate, /faceOptions\.length === 1/, '唯一候选时支持协议必须静态展示')
assert.match(protocolFieldTemplate, /v-else[\s\S]*?ACCOUNT_CAPABILITY_DOMAIN_LABELS|domainLabel/, '非 chat 域必须回落域名静态文案')
assert.doesNotMatch(protocolFieldTemplate, /select-protocol-choice|accountProtocolChoiceOptions|v-if="readonly"|:disabled="true"/, '旧单选协议选择契约必须整体退场')
assert.doesNotMatch(protocolFieldScript, /props\.editing|select-protocol-choice/, '协议字段不再依赖编辑态或旧选择事件')

assert.match(protocolFieldScript, /\(event: 'update-protocols', protocols: string\[\]\): void/, '必须声明 update-protocols 事件')
assert.doesNotMatch(protocolFieldScript, /update-test-protocol|handleTestProtocolChange|testProtocolOptions/, '支持协议字段不得再承担检查协议职责')
assert.match(protocolFieldScript, /emit\('update-protocols', protocols\)/, '支持协议变更必须上报完整协议集合')

assert.match(checkProtocolFieldTemplate, /<span>检查协议<\/span>/, '检查协议字段标签必须为「检查协议」')
assert.doesNotMatch(checkProtocolFieldTemplate, /测试协议/, '检查协议字段不得再出现「测试协议」文案')
assert.match(
  checkProtocolFieldTemplate,
  /<a-select[\s\S]*?:value="form\.testProtocol"[\s\S]*?:options="options"[\s\S]*?@change="handleChange"/,
  '检查协议必须是单选下拉并绑定已选协议候选'
)
assert.match(checkProtocolFieldTemplate, /options\.length <= 1/, '检查协议唯一候选时必须静态展示')
assert.match(
  checkProtocolFieldScript,
  /const options = computed\(\(\) => props\.faceOptions\.filter\(\(option\) => \(\s*props\.form\.protocols\.includes\(option\.value\)\s*\)\)\)/,
  '检查协议候选必须严格来自已选支持协议'
)
assert.match(checkProtocolFieldScript, /emit\('update-test-protocol', String\(value \?\? ''\)\)/, '检查协议变更必须上报单值')

// ---- ③ AccountEditModal：面候选经凭据段透传，事件原样上抛 ----

assert.match(modalScript, /protocolFaceOptions: AccountChatProtocolFaceOption\[\]/, '弹窗必须以 protocolFaceOptions prop 接收面候选')
const modalApiKeySlice = sourceBetween(modalSource, '<AccountApiKeySection', '/>')
assert.match(modalApiKeySlice, /:face-options="protocolFaceOptions"/, '凭据段必须接收面候选')
assert.match(modalApiKeySlice, /@update-protocols="\$emit\('update-protocols', \$event\)"/, 'update-protocols 必须从凭据段原样上抛')
assert.match(modalApiKeySlice, /@update-test-protocol="\$emit\('update-test-protocol', \$event\)"/, 'update-test-protocol 必须从凭据段原样上抛')

// ---- ④ AccountsView：面候选与更新事件接到组合式函数 ----

const accountsViewModalSlice = sourceBetween(accountsViewSource, '<AccountEditModal', '/>')
assert.match(accountsViewModalSlice, /:protocol-face-options="accountProtocolFaceOptions"/, '页面必须向弹窗传入面候选')
assert.match(accountsViewModalSlice, /@update-protocols="updateAccountProtocols"/, '页面必须接入 updateAccountProtocols')
assert.match(accountsViewModalSlice, /@update-test-protocol="updateAccountTestProtocol"/, '页面必须接入 updateAccountTestProtocol')
assert.match(accountsViewSource, /accountProtocolFaceOptions,/, '页面必须从组合式函数取出面候选')
assert.match(accountsViewSource, /updateAccountProtocols,/, '页面必须从组合式函数取出 updateAccountProtocols')
assert.match(accountsViewSource, /updateAccountTestProtocol,/, '页面必须从组合式函数取出 updateAccountTestProtocol')

// ---- ⑤ AccountApiKeySection：支持协议独占一行；检查模型右侧为检查协议 ----

assert.equal(
  (apiKeySectionTemplate.match(/:face-options="faceOptions"/g) ?? []).length,
  4,
  '支持协议与检查协议字段在常规表单和连接测试表单各渲染一次'
)
assert.equal(
  (apiKeySectionTemplate.match(/@update-protocols="\$emit\('update-protocols', \$event\)"/g) ?? []).length,
  2,
  '两处支持协议字段都必须透传 update-protocols'
)
assert.equal(
  (apiKeySectionTemplate.match(/@update-test-protocol="\$emit\('update-test-protocol', \$event\)"/g) ?? []).length,
  2,
  '两处检查协议字段都必须透传 update-test-protocol'
)
assert.match(
  apiKeySectionTemplate,
  /支持模型[\s\S]*<AccountProtocolField[\s\S]*v-if="!connectionTest"[\s\S]*health-check-config-grid[\s\S]*<AccountHealthCheckModelField[\s\S]*<AccountCheckProtocolField/,
  '支持协议必须独占一行位于支持模型下方，检查协议必须位于检查模型右侧'
)
assert.match(
  apiKeySectionTemplate,
  /v-if="connectionTest"[\s\S]*<AccountProtocolField[\s\S]*<AccountCheckProtocolField/,
  '连接测试表单必须依次渲染支持协议与检查协议（无检查模型可占右列）'
)
assert.match(apiKeySectionSource, /\(event: 'update-protocols', protocols: string\[\]\): void/, '凭据段必须声明 update-protocols')
assert.match(apiKeySectionSource, /\(event: 'update-test-protocol', face: string\): void/, '凭据段必须声明 update-test-protocol')

// 通用中转 Base URL：站点根 + 自动派生版本根提示（/v1、/v1beta）。
assert.match(apiKeySectionSource, /isGenericAccount/, 'Base URL 帮助必须区分通用中转身份')
assert.match(apiKeySectionSource, /系统按协议族自动派生连接版本根/, '通用中转必须说明按协议族派生版本根')
assert.match(apiKeySectionSource, /\/v1beta/, '通用中转必须说明 Gemini 追加 /v1beta')

// 支持模型通配口径（2026-12-02）：tooltip/placeholder/空态必须让用户知道末尾单星前缀通配与精确锚点约束。
assert.match(
  apiKeySectionSource,
  /可输入精确模型名或末尾单星前缀通配（如 gpt-4\*）[\s\S]*?必须至少保留一个精确模型作为检查模型锚点/,
  '支持模型提示必须说明末尾单星前缀通配与精确锚点约束'
)
assert.equal(
  (apiKeySectionSource.match(/支持末尾 \* 前缀通配（如 gpt-4\*）/g) ?? []).length,
  2,
  '支持模型占位提示与目录空态都必须展示末尾单星通配写法'
)

// 既有 open-watch 默认名逻辑与第 3 步探活文案不受影响
assert.match(modalScript, /if \(!props\.editing && !props\.form\.name\.trim\(\)\) \{[\s\S]*?defaultAccountNameFromBaseUrl\(props\.form\.baseUrl\)/, 'open-watch 默认名逻辑不得移动')
assert.equal((modalSource.match(/持续恢复探活/g) ?? []).length, 2, '第 3 步「持续恢复探活」文案位置不得变化')
assert.doesNotMatch(modalSource, /<AccountMediaForm|AccountMediaForm\.vue/, '媒体域独立表单已退役，所有域共用三步向导')

console.log('账户去供应商回归通过：六域直接进表单（卡片墙组件与计数/选择事件整体退场）+ 支持协议多选（≥1）独占一行 + 检查协议单选（候选=已选协议）位于检查模型右侧 + 面候选经凭据段透传 + 通用中转 Base URL 派生 /v1 与 /v1beta 提示 + 连接测试独立行渲染协议字段')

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
