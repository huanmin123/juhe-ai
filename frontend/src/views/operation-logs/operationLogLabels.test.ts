import { readFileSync, readdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { actionText, moduleText, relationText, resourceTypeText } from './operationLogLabels'

// 后端写入点以外的取值登记：动作经由变量 / 常量传入 OperationLogEntry，
// 源码字面量扫描不可见（登记处见注释）。后端改动这些调用点时同步维护。
const backendVariableActions: readonly string[] = [
  // aipublic/accounts.go：recordAccountWriteLog(r, context, "account_add"/"account_update", …)
  'account_add',
  'account_update',
  // announcements/routes.go：announcementVersionAction(…, "publish"/"unpublish", …)
  'publish',
  'unpublish',
  // authsys/app.go：action := "update"；input.Password != nil 时 "reset_password"
  'reset_password',
  // ipstats/routes.go：action := policyType（PolicyTypeAllowlist/Blacklist 常量）；
  // 撤销策略分支 action = "unallowlist" / "unblock"
  'allowlist',
  'blacklist',
  'unallowlist',
  'unblock',
  // accounts/routes.go：update_tags（标签）、account_background_probe_enabled/disabled
  // （后台自动探测开关）、lock/unlock（锁死，族操作 family_ops_routes.go 同值）
  'update_tags',
  'account_background_probe_enabled',
  'account_background_probe_disabled',
  'lock',
  'unlock',
  // accounts/accountsreset/runtime_reset.go → accounts/runtime_reset_routes.go：runtime_reset
  'runtime_reset',
  // modelcheckquestionbank/http.go：approve / reject（题库审核）
  'approve',
  'reject',
  // policyreads/external_http_write.go → external_opslog.go：内置测试 Token 与外部集成 Token
  'reset_builtin_test_token',
  'create_token',
  'update_token'
]

// 后端操作日志写入点全集（backend-go/projects/gateway 非测试 Go 源码）：
// 字面量扫描 `\bModule:\s*"…"` / `\bAction:\s*"…"` / `\bResourceType:\s*"…"`
// （\b 词边界排除 PenaltyAction 等同前缀字段），再加变量路径补充清单。
// 四条断言共享一次全量扫描的结果，避免每次核对都重新遍历仓库。
function collectBackendEnums() {
  const root = resolve(process.cwd(), '../backend-go/projects/gateway')
  const values = {
    module: new Set<string>(),
    action: new Set<string>(backendVariableActions),
    resourceType: new Set<string>()
  }
  const walk = (dir: string): void => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const fullPath = join(dir, entry.name)
      if (entry.isDirectory()) {
        walk(fullPath)
        continue
      }
      if (!entry.name.endsWith('.go') || entry.name.endsWith('_test.go')) continue
      const source = readFileSync(fullPath, 'utf8')
      for (const match of source.matchAll(/\b(Module|Action|ResourceType):\s*"([a-z0-9_-]+)"/g)) {
        const kind = match[1] === 'Module' ? 'module' : match[1] === 'Action' ? 'action' : 'resourceType'
        values[kind].add(match[2])
      }
    }
  }
  walk(root)
  return values
}

const backendEnums = collectBackendEnums()

function backendEnumValues(kind: keyof typeof backendEnums): string[] {
  return [...backendEnums[kind]].sort()
}

describe('operationLogLabels 中文映射', () => {
  it('模块 / 动作 / 资源类型映射返回中文（抽样已知取值）', () => {
    expect(moduleText('accounts')).toBe('AI 账户')
    expect(moduleText('route_strategies')).toBe('路由策略')
    expect(moduleText('proxy-pools')).toBe('代理池')
    expect(actionText('reveal_secret')).toBe('查看密钥')
    expect(actionText('delete_binding_reset')).toBe('删除并重置绑定')
    expect(actionText('lock')).toBe('锁死')
    expect(actionText('runtime_reset')).toBe('清理运行状态')
    expect(actionText('create_token')).toBe('生成 Token')
    expect(resourceTypeText('account_family')).toBe('AI 账户族')
    expect(resourceTypeText('proxy_pool')).toBe('代理池')
  })

  it('原型键不会命中映射表返回函数', () => {
    expect(actionText('constructor')).toBe('未知操作')
    expect(moduleText('__proto__')).toBe('未知模块')
    expect(resourceTypeText('toString')).toBe('未知资源类型')
    expect(relationText('updated')).toBe('更新')
    expect(relationText('constructor')).toBe('constructor')
  })

  it('未命中映射表时返回中文兜底，不透出英文下划线内部码', () => {
    expect(moduleText('brand_new_module')).toBe('未知模块')
    expect(actionText('brand_new_action')).toBe('未知操作')
    expect(resourceTypeText('brand_new_type')).toBe('未知资源类型')
    expect(moduleText('brand_new_module')).not.toMatch(/_/)
    expect(actionText('brand_new_action')).not.toMatch(/_/)
    expect(resourceTypeText('brand_new_type')).not.toMatch(/_/)
  })
})

// 漂移测试：后端新增模块 / 动作 / 资源类型而前端映射表未覆盖时在此失败，
// 提示同步补 operationLogLabels.ts 文案（与后端写入点同批交付）。
describe('operationLogLabels 与后端取值漂移守护', () => {
  it('后端模块取值 ⊆ 前端 moduleTextMap', () => {
    const missing = backendEnumValues('module').filter((value) => moduleText(value) === '未知模块')
    expect(missing).toEqual([])
  })

  it('后端动作取值 ⊆ 前端 actionTextMap', () => {
    const missing = backendEnumValues('action').filter((value) => actionText(value) === '未知操作')
    expect(missing).toEqual([])
  })

  it('后端资源类型取值 ⊆ 前端 resourceTypeTextMap', () => {
    const missing = backendEnumValues('resourceType').filter((value) => resourceTypeText(value) === '未知资源类型')
    expect(missing).toEqual([])
  })

  it('后端源码扫描确实取到了写入点（防扫描静默失效）', () => {
    expect(backendEnumValues('module')).toContain('accounts')
    expect(backendEnumValues('action')).toContain('create')
    expect(backendEnumValues('resourceType')).toContain('account')
  })
})
