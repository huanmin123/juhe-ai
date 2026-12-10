import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

// T338（2026-12-10 dev E2E 发现）：持久化恢复的「模型系列」筛选短值（<3 字）
// 曾直接随首屏列表请求发出，被服务端 400（modelPrefix 长度界 3..60，模型系列
// 筛选设计 §3.1 用户裁决）拒绝，列表显示「加载账户失败」。守卫契约：不足 3 字
// 的 modelPrefix 一律视同不过滤——恢复层清洗 + 请求层兜底，与输入 debounce
// 守卫（useAccountFilterInteractions 1-2 字中间态不触发请求）同口径。

const accountListSource = readFileSync(fileURLToPath(new URL('../../views/accounts/useAccountListData.ts', import.meta.url)), 'utf8')
const filterInteractionsSource = readFileSync(fileURLToPath(new URL('../../views/accounts/useAccountFilterInteractions.ts', import.meta.url)), 'utf8')

// 守卫函数必须存在，且下界与后端契约一致（3 字）。
const guard = accountListSource.match(/function sanitizedModelPrefix\(value: string\): string \{[\s\S]*?\n\}/)?.[0] ?? ''
assert.ok(guard, '必须存在 sanitizedModelPrefix 守卫函数')
assert.match(guard, /trimmed\.length < 3/, '守卫必须按服务端契约下界 3 字判断短值')

// 恢复层：持久化状态读出后必须先清洗再进 filters（根因路径）。
assert.match(
  accountListSource,
  /initialPageState\.filters\.modelPrefix = sanitizedModelPrefix\(initialPageState\.filters\.modelPrefix\)/,
  '持久化恢复的 modelPrefix 必须先经守卫清洗（短值视同不过滤）',
)

// 请求层：列表请求组装必须经守卫，兜住恢复以外的任何来源。
assert.match(
  accountListSource,
  /modelPrefix: sanitizedModelPrefix\(filters\.modelPrefix\) \|\| undefined/,
  '列表请求组装的 modelPrefix 必须经守卫（短值不下发参数）',
)

// 输入层既有守卫不得回退：1-2 字中间态不触发请求。
assert.match(
  filterInteractionsSource,
  /if \(next !== "" && next\.length < 3\) \{\s*\n\s*return\s*\n\s*\}/,
  '输入 debounce 守卫（1-2 字不触发请求）必须保留',
)

console.log('账户列表 modelPrefix 守卫回归通过：持久化恢复与请求组装均清洗不足 3 字的短值，输入 debounce 守卫保留')
