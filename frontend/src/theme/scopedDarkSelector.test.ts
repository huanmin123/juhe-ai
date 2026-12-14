import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

const srcRoot = resolve(process.cwd(), 'src')

function collectVueFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((entry) => {
    const fullPath = join(dir, entry)
    if (statSync(fullPath).isDirectory()) return collectVueFiles(fullPath)
    return entry.endsWith('.vue') ? [fullPath] : []
  })
}

// Vue 3.5 的 scoped 编译会丢弃 `:global(...)` 之后的组合器与后代选择器：
// `:global(html[data-color-scheme='dark']) .foo` 实际生成 `html[data-color-scheme='dark'] { ... }`，
// 规则落到 <html>。登录页 `.glow { opacity: .35 }` 曾因此把整页压到 35% 透明度。
// 正确写法：`html[data-color-scheme='dark'] .foo`，或整条选择器包进 `:global(...)`。
describe('scoped dark selectors', () => {
  it('never puts descendants after a :global() color-scheme hook in .vue styles', () => {
    const offenders = collectVueFiles(srcRoot).flatMap((file) => {
      const source = readFileSync(file, 'utf8')
      const matches = source.match(/:global\(\s*html\[data-color-scheme[^\]]*\]\s*\)\s+[^\s{]/g) ?? []
      return matches.map((match) => `${file}: ${match}`)
    })
    expect(offenders).toEqual([])
  })
})
