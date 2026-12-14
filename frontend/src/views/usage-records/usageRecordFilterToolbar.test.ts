import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

// 契约：docs/architecture/frontend/通用组件规范.md §3.3（哨兵值 all 必须有对应选项）。
// 使用记录的系统账户筛选默认值是哨兵 `all`；SystemPrincipalSelect 找不到对应
// option 时会把原始值当标签显示，筛选框直接出现 `all`（BUG-0389）。
// 注：vitest 配置未接入 @vitejs/plugin-vue，SFC 用源码级断言。
const toolbarSource = readFileSync(path.resolve(process.cwd(), 'src/views/usage-records/UsageRecordsFilterToolbar.vue'), 'utf8')

describe('UsageRecordsFilterToolbar 系统账户筛选（源码级）', () => {
  it('桌面与手机两处 SystemPrincipalSelect 都声明 include-all，哨兵值 all 以「全部系统账户」回显', () => {
    const openingTags = toolbarSource.match(/<SystemPrincipalSelect\b[^>]*>/g) ?? []
    expect(openingTags).toHaveLength(2)
    for (const tag of openingTags) {
      expect(tag).toMatch(/\sinclude-all\b/)
    }
  })
})
