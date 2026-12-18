import { existsSync, readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

const proxiesDir = path.resolve(process.cwd(), 'src/views/proxies')
const profilesPanelSource = readFileSync(path.resolve(proxiesDir, 'ProxyProfilesPanel.vue'), 'utf8')
const poolsPanelSource = readFileSync(path.resolve(proxiesDir, 'ProxyPoolsPanel.vue'), 'utf8')
const displaySource = readFileSync(path.resolve(proxiesDir, 'proxyDisplay.ts'), 'utf8')

describe('代理档案表单所属代理池（D2 源码级）', () => {
  it('表单包含「所属代理池」多选并绑定 form.poolIds', () => {
    expect(profilesPanelSource).toContain('label="所属代理池"')
    expect(profilesPanelSource).toMatch(/<a-select[\s\S]*?v-model:value="form\.poolIds"[\s\S]*?mode="multiple"[\s\S]*?show-search/)
    expect(profilesPanelSource).toContain(':options="poolSelectOptions"')
    expect(profilesPanelSource).toContain('@dropdown-visible-change="handlePoolOptionsDropdown"')
    expect(profilesPanelSource).toContain('@search="handlePoolOptionsSearch"')
  })

  it('列表与移动端卡片展示所属代理池，池名缺失使用占位 helper', () => {
    expect(profilesPanelSource).toContain("column.key === 'pools'")
    expect(profilesPanelSource).toContain('proxyPoolDisplayName(pool)')
    expect(profilesPanelSource).toContain('proxyPoolTagColor(pool)')
    expect(profilesPanelSource).toContain('<span>所属代理池</span>')
    expect(profilesPanelSource).toContain('proxyPoolsOf(record)')
  })

  it('编辑回填直接使用列表行 pools，不预取详情；提交走基线差量', () => {
    expect(profilesPanelSource).not.toMatch(/api\.proxies\.detail\s*\(/)
    expect(profilesPanelSource).toContain('editingPools.value = proxy.pools ?? []')
    expect(profilesPanelSource).toContain('poolIds: [...new Set((proxy.pools ?? []).map((pool) => pool.id).filter(Boolean))]')
    expect(profilesPanelSource).toContain('buildProxyPatchPayload(baseline, form)')
    expect(profilesPanelSource).toContain('applyEditedProxyMutation(mutation)')
  })
})

describe('代理池编辑器去添加成员 + 文案（D4 源码级）', () => {
  it('添加成员下拉与相关状态/逻辑/文件已删除', () => {
    expect(existsSync(path.resolve(proxiesDir, 'proxyPoolMemberOptions.ts'))).toBe(false)
    expect(poolsPanelSource).not.toContain('member-options')
    expect(poolsPanelSource).not.toContain('memberAddValue')
    expect(poolsPanelSource).not.toContain('memberAddResetKey')
    expect(poolsPanelSource).not.toContain('memberOptions')
    expect(poolsPanelSource).not.toContain('memberOptionSelects')
    expect(poolsPanelSource).not.toContain('handleMemberAddValue')
    expect(poolsPanelSource).not.toContain('addMember')
    expect(poolsPanelSource).not.toContain('useProxyPoolMemberOptions')
    expect(poolsPanelSource).not.toContain('添加成员代理')
  })

  it('页面空态与成员空态改为代理档案表单绑定所属代理池引导', () => {
    expect(poolsPanelSource).toContain('请先在「代理池」标签页创建代理池，再到「代理」标签页的代理档案表单绑定所属代理池')
    expect(poolsPanelSource).toContain('请到「代理」标签页的代理档案表单中，为代理选择所属代理池并绑定')
    expect(poolsPanelSource).not.toContain('直接在账户中选择代理')
    expect(poolsPanelSource).not.toContain('再在此处加入代理池')
    // 首次进入标签页即加载列表（与代理档案面板一致），不依赖手动点刷新。
    expect(poolsPanelSource).toContain('onMounted(loadData)')
  })

  it('成员表既有功能保留（权重/顺序编辑、启停、按成员 id 移除、PATCH 重拉 detail、两态 scroll.x）', () => {
    expect(poolsPanelSource).toContain('<AccountPriorityEditor')
    expect(poolsPanelSource).toContain('saveMemberWeight')
    expect(poolsPanelSource).toContain('saveMemberOrder')
    expect(poolsPanelSource).toContain('toggleMemberEnabled')
    expect(poolsPanelSource).toContain('removeMember')
    expect(poolsPanelSource).toContain('item.proxyProfileId === member.proxyProfileId')
    expect(poolsPanelSource).toContain('api.proxyPools.detail(result.id)')
    expect(poolsPanelSource).toContain('{ x: editingId.value ? 1360 : 790 }')
  })
})

describe('代理删除确认文案（D2 源码级）', () => {
  it('仅提示池成员引用，不再暗示直接绑定账户', () => {
    expect(displaySource).not.toContain('被账号绑定')
    expect(displaySource).not.toContain('解绑或改绑')
    expect(displaySource).toContain('若代理仍是代理池成员，删除会被拒绝')
  })
})