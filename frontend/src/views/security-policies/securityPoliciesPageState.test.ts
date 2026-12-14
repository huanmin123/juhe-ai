import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

// 契约：docs/architecture/frontend/README.md §4（以 ID 提交的筛选下拉，页状态
// 同时保存已选项名称，恢复后以名称回显）。安全策略页恢复页状态时把对象形态的
// 已选系统账户丢弃，筛选框显示裸 `sys_admin`（BUG-0389）。
// 注：vitest 配置未接入 @vitejs/plugin-vue，SFC 用源码级断言。
const viewSource = readFileSync(path.resolve(process.cwd(), 'src/views/security-policies/SecurityPoliciesView.vue'), 'utf8')

function sanitizeSystemAccountSelectionBody(): string {
  const match = /function sanitizeSystemAccountSelection\(value: unknown\): PrincipalSelection \| undefined \{([\s\S]*?)\n\}/.exec(viewSource)
  expect(match, 'SecurityPoliciesView 应保留 sanitizeSystemAccountSelection').not.toBeNull()
  return match?.[1] ?? ''
}

describe('SecurityPoliciesView 页状态恢复（源码级）', () => {
  it('对象形态的已选系统账户被保留，不得被判断写反丢弃', () => {
    const body = sanitizeSystemAccountSelectionBody()
    expect(body).toMatch(/if \(!value \|\| typeof value !== 'object'\) return undefined/)
    expect(body).not.toMatch(/typeof value === 'object'/)
  })

  it('已选项随页状态持久化并在恢复时回填', () => {
    expect(viewSource).toMatch(/systemAccountFilterSelection: sanitizeSystemAccountSelection\(source\.systemAccountFilterSelection\)/)
    expect(viewSource).toMatch(/systemAccountFilterSelection: systemAccountFilterSelection\.value/)
  })
})
