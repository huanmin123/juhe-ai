import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

// 说明：项目 vitest 配置未接入 @vitejs/plugin-vue，依赖也未安装 @vue/test-utils
// （见 vitest.config.ts 与 accountMediaFormBlocks.test.ts 顶部约定），.vue 文件
// 不能在单测中导入挂载。按项目既有组件契约测试惯例，本文件对 SFC 模板与
// <script setup> 做源码级断言，逐项覆盖五域协议字段的 0 / 1 / >1 候选、
// 加载态、编辑锁定态与「协议未知」兜底。
const protocolFieldSource = readFileSync(
  path.resolve(process.cwd(), 'src/views/accounts/AccountProtocolField.vue'),
  'utf8'
)

function componentTemplate(source: string): string {
  return source.slice(source.indexOf('<template>'), source.lastIndexOf('</template>'))
}

function componentScript(source: string): string {
  return source.slice(source.indexOf('<script setup'), source.indexOf('</script>'))
}

function componentStyle(source: string): string {
  return source.slice(source.indexOf('<style scoped>'), source.lastIndexOf('</style>'))
}

const template = componentTemplate(protocolFieldSource)
const script = componentScript(protocolFieldSource)
const style = componentStyle(protocolFieldSource)

describe('AccountProtocolField 五域协议字段', () => {
  it('0 候选 + 加载中：占位「协议候选加载中…」、tooltip 为加载中文案且不追加「协议未知」', () => {
    expect(script).toMatch(/const domainProtocolPlaceholder = computed\(\(\) => \(/)
    expect(script).toMatch(/props\.domainProtocolLoading \? '协议候选加载中…' : '暂无可用协议'/)
    expect(script).toMatch(
      /if \(props\.domainProtocolLoading && props\.domainProtocolOptions\.length === 0\) \{\s*return '正在加载该能力域可用的上游协议。'/
    )
    // 候选未就绪时提前返回空列表，哨兵项只在有候选后追加。
    expect(script).toMatch(
      /if \(!options\.length\) return options[\s\S]*?value: UNKNOWN_DOMAIN_PROTOCOL_VALUE,\s*label: '协议未知',\s*disabled: true/
    )
    expect(template).toMatch(/:placeholder="domainProtocolPlaceholder"/)
  })

  it('0 候选 + 非加载：占位「暂无可用协议」、tooltip 为无可用协议文案', () => {
    expect(script).toMatch(/props\.domainProtocolLoading \? '协议候选加载中…' : '暂无可用协议'/)
    expect(script).toMatch(
      /if \(props\.domainProtocolOptions\.length === 0\) \{\s*return '当前能力域暂无可用的上游协议，请刷新或检查连接器配置。'/
    )
  })

  it('1 候选 + 锁定：禁用态展示选中值并带 domain-protocol-select 类，tooltip 为唯一候选文案', () => {
    expect(template).toMatch(/class="domain-protocol-select"/)
    expect(template).toMatch(/:value="domainProtocolValueForSelect"/)
    expect(template).toMatch(/:options="domainProtocolSelectOptions"/)
    expect(template).toMatch(/:disabled="domainProtocolLocked"/)
    // 选中值 ∈ 候选时原样回显；否则在候选非空时落「协议未知」哨兵。
    expect(script).toMatch(
      /const value = props\.domainProtocolValue\?\.trim\(\)\s*if \(value && props\.domainProtocolOptions\.some\(\(option\) => option\.value === value\)\) \{\s*return value\s*\}\s*return props\.domainProtocolOptions\.length \? UNKNOWN_DOMAIN_PROTOCOL_VALUE : undefined/
    )
    expect(script).toMatch(
      /if \(props\.domainProtocolOptions\.length === 1\) \{\s*return '该能力域目前只有一种上游协议，创建后不可更改。'/
    )
    // 禁用态文字对比度：保留灰底/箭头，仅抬升已选中项文字颜色。
    expect(style).toMatch(
      /:deep\(\.domain-protocol-select\.ant-select-disabled \.ant-select-selection-item\) \{\s*color: var\(--juhe-fg-soft\);/
    )
  })

  it('>1 候选：可选并在变更时 emit select-domain-protocol（不落哨兵值）', () => {
    expect(script).toMatch(
      /return '选择上游协议：通用中转按 OpenAI 兼容接口对接你的中转站；厂商原生协议按该厂商官方接口对接，创建后不可更改。'/
    )
    expect(template).toMatch(/@change="handleDomainProtocolChange"/)
    expect(script).toMatch(
      /function handleDomainProtocolChange\(value: unknown\): void \{\s*const code = String\(value \?\? ''\)\.trim\(\)\s*if \(!code \|\| code === UNKNOWN_DOMAIN_PROTOCOL_VALUE\) return\s*emit\('select-domain-protocol', code\)/
    )
  })

  it('editing=true：禁用且 tooltip 优先返回编辑锁定文案', () => {
    expect(script).toMatch(
      /const domainProtocolTooltip = computed\(\(\) => \{\s*if \(props\.editing\) \{\s*return '协议在创建后不可更改；需要更换协议请新建账户。'/
    )
    expect(template).toMatch(/:disabled="domainProtocolLocked"/)
  })

  it('当前值不在候选内：追加禁用「协议未知」兜底项且不 emit 哨兵值', () => {
    expect(script).toMatch(
      /return \[\.\.\.options, \{ value: UNKNOWN_DOMAIN_PROTOCOL_VALUE, label: '协议未知', disabled: true \}\]/
    )
    expect(script).toMatch(/const UNKNOWN_DOMAIN_PROTOCOL_VALUE = '__unknown__'/)
    expect(script).toMatch(/if \(!code \|\| code === UNKNOWN_DOMAIN_PROTOCOL_VALUE\) return/)
  })
})
