import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

// 项目 vitest 配置未接入 @vitejs/plugin-vue（未安装 @vue/test-utils），按既有
// AccountProtocolField.test.ts 惯例对 ProxySelect.vue 做源码级契约断言：值编码
// 裸池 id、池-only 候选/回填/占位与标签缓存。
const proxySelectSource = readFileSync(
  path.resolve(process.cwd(), 'src/components/ProxySelect.vue'),
  'utf8'
)

function componentTemplate(source: string): string {
  return source.slice(source.indexOf('<template>'), source.lastIndexOf('</template>'))
}

function componentScript(source: string): string {
  return source.slice(source.indexOf('<script setup'), source.indexOf('</script>'))
}

const template = componentTemplate(proxySelectSource)
const script = componentScript(proxySelectSource)

describe('ProxySelect 代理池单值选择器池-only', () => {
  it('值 prop/emit 为单值 string（裸池 id），默认缓存键为 proxyPools', () => {
    expect(script).toMatch(/value\?: string/)
    expect(script).toMatch(/pools\?: ProxyPoolOptionLike\[\]/)
    expect(script).toMatch(/cacheKey:\s*'proxyPools'/)
    expect(script).toMatch(/\(event: 'update:value', value: string \| undefined\): void/)
    expect(script).toMatch(/\(event: 'change', value: string \| undefined, option: unknown\): void/)
    expect(script).toMatch(/const proxyPoolCacheKey = computed\(\(\) => props\.cacheKey \|\| 'proxyPools'\)/)
    expect(script).toMatch(/const displayValue = computed\(\(\) => props\.value\)/)
  })

  it('模板经 CachedSelect 透传裸值、池选项、缓存键与搜索事件', () => {
    expect(template).toContain('<CachedSelect')
    expect(template).toContain(':value="displayValue"')
    expect(template).toContain(':options="selectOptions"')
    expect(template).toContain(':cache-key="proxyPoolCacheKey"')
    expect(template).toContain('@change="handleChange"')
    expect(template).toContain('@search="handleSearch"')
    expect(template).not.toContain('profile:')
    expect(template).not.toContain(':options="proxyOptions"')
  })

  it('候选标签只走池格式；已选池缺失时注入占位并禁用以避免裸 id 展示', () => {
    expect(script).toContain('proxyPoolOptionLabel(pool)')
    expect(script).toContain('proxyPoolSelectionForId(id, props.pools)')
    expect(script).toContain('PROXY_POOL_MISSING_LABEL')
    expect(script).toMatch(/disabled: pool\.enabled === false/)
    expect(script).toMatch(/\.\.\.\(selection \? \{\} : \{ disabled: true \}\)/)
    expect(script).toContain('rememberProxyPoolLabels(pools)')
    expect(script).toContain('rememberProxyPoolSelection')
    expect(script).not.toContain('rememberProxyLabels(')
    expect(script).not.toContain('joinProxyCompositeValue')
    expect(script).not.toContain('splitProxyOptionItems')
    expect(script).not.toContain("kind === 'profile'")
    expect(script).not.toContain('kind-profile')
  })

  it('输入值归一化为去空白单值裸池 id', () => {
    expect(script).toMatch(
      /function normalizeSelectValue\(value: string \| string\[\] \| undefined\): string \| undefined \{\s*if \(Array\.isArray\(value\)\) return value\[0\]\?\.trim\(\) \|\| undefined\s*return value\?\.trim\(\) \|\| undefined\s*\}/
    )
  })
})