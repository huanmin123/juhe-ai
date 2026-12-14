// lookup 用 hasOwn 判存在：直接下标查会把 constructor / __proto__ 这类原型键
// 命中成函数。后端取值是封闭集合，这里只做兜底防御。
function lookup(table: Record<string, string>, key: string, fallback: string): string {
  return Object.hasOwn(table, key) ? table[key] : fallback
}

export function moduleText(value: string): string {
  return lookup(moduleTextMap, value, '未知模块')
}

export function actionText(value: string): string {
  return lookup(actionTextMap, value, '未知操作')
}

export function actionColor(value: string): string {
  if (value.includes('delete') || value.includes('revoke') || value.includes('remove') || value.includes('cleanup')) return 'red'
  if (value.includes('create') || value.includes('publish') || value.includes('add')) return 'green'
  if (value.includes('test') || value.includes('refresh')) return 'cyan'
  if (value.includes('password') || value.includes('restore')) return 'orange'
  return 'blue'
}

export function resourceTypeText(value: string): string {
  return lookup(resourceTypeTextMap, value, '未知资源类型')
}

export function visibilityText(value: string): string {
  if (value === 'all_users') return '所有用户'
  if (value === 'admin_only') return '仅管理员'
  return '相关用户'
}

export function relationText(value: string): string {
  return lookup(relationTextMap, value, value)
}

export function visibilityReasonText(value: string): string {
  return lookup(visibilityReasonTextMap, value, value)
}

const moduleTextMap: Record<string, string> = {
  accounts: 'AI 账户',
  announcements: '公告中心',
  api_keys: 'API Key',
  auditlog: '审计日志',
  auth: '认证',
  authorizations: '统一授权',
  client_ip_stats: 'IP 管理',
  external_integration_sources: '外部集成来源',
  external_integrations: '外部集成',
  groups: '分组',
  model_check_question_bank: '模型检测题库',
  openai_oauth: 'OpenAI OAuth',
  providers: '供应商模型',
  proxies: '代理',
  'proxy-pools': '代理池',
  response_inspection_policies: '响应检查策略',
  route_strategies: '路由策略',
  scheduling_preferences: '调度偏好',
  security_policies: '安全策略',
  settings: '系统设置',
  system_accounts: '系统账户',
  system_teams: '系统团队'
}

const actionTextMap: Record<string, string> = {
  account_add: '新增账户',
  account_background_probe_disabled: '关闭后台自动探测',
  account_background_probe_enabled: '开启后台自动探测',
  account_delete: '删除账户',
  account_update: '修改账户',
  add_members: '添加成员',
  allowlist: '加入白名单',
  approve: '审核通过',
  authorized_dispatch: '调整授权使用',
  batch_update: '批量更新',
  bind_group: '绑定分组',
  blacklist: '封禁',
  change_password: '修改登录密码',
  cleanup: '清理',
  cleanup_non_business_data: '清理非业务数据',
  cleanup_usage_records: '清理使用记录',
  create: '创建',
  create_account: '创建账户',
  create_from_code: '授权码创建账户',
  create_from_refresh_token: 'Refresh Token 创建账户',
  create_offer: '发起授权',
  create_token: '生成 Token',
  delete: '删除',
  delete_binding_reset: '删除并重置绑定',
  dissolve: '解散',
  export: '导出',
  force_activate: '人工恢复',
  import: '导入',
  lock: '锁死',
  'lock-config': '更新锁死配置',
  publish: '发布',
  reauthorize_from_code: '重新授权',
  reauthorize_from_refresh_token: '重新授权',
  refresh_key: '刷新密钥',
  refresh_token: '刷新 Token',
  reject: '审核驳回',
  remove_member: '移除成员',
  reset_builtin_test_token: '重置内置测试 Token',
  reset_password: '重置密码',
  restore: '恢复',
  reveal_secret: '查看密钥',
  revoke: '回收',
  runtime_reset: '清理运行状态',
  test: '检测',
  test_status_changed: '测试改状态',
  traffic_migration: '流量迁移',
  traffic_migration_inbound: '流量迁入',
  unallowlist: '移出白名单',
  unblock: '解封',
  unlock: '解除锁死',
  unpublish: '下线',
  update: '更新',
  update_expire: '更新有效期',
  update_global: '更新全局设置',
  update_model_configuration: '更新模型配置',
  update_settings: '更新系统设置',
  update_tags: '更新标签',
  update_token: '更新 Token'
}

const resourceTypeTextMap: Record<string, string> = {
  account: 'AI 账户',
  account_batch: 'AI 账户批次',
  account_family: 'AI 账户族',
  announcement: '公告',
  api_key: 'API Key',
  audit_logs: '审计日志',
  authorization: '授权',
  client_ip: '客户端 IP',
  external_integration_source: '外部集成来源',
  global_settings: '全局设置',
  group: '分组',
  model_check_question: '题库题目',
  provider_model: '供应商模型',
  proxy: '代理',
  proxy_pool: '代理池',
  response_inspection_policy: '响应检查策略',
  route_strategy: '路由策略',
  scheduling_preference: '调度偏好',
  security_policy: '安全策略',
  system_account: '系统账户',
  system_settings: '系统设置',
  system_session: '系统会话',
  system_team: '系统团队',
  non_business_data: '非业务数据',
  usage_records: '使用记录'
}

const relationTextMap: Record<string, string> = {
  affected: '受影响',
  bound_resource: '绑定资源',
  created: '新建',
  deleted: '删除',
  grantee: '被授权',
  owner: '所有者',
  primary: '主资源',
  team_member: '团队成员',
  updated: '更新'
}

const visibilityReasonTextMap: Record<string, string> = {
  actor_self: '本人操作',
  admin_managed_my_resource: '管理员代操作',
  authorization_grantee: '被授权用户',
  authorization_owner: '资源所有者',
  bound_resource_affected: '绑定资源影响',
  global_affected: '全局影响',
  resource_owner: '资源所有者',
  team_authorization: '团队授权',
  team_member: '团队成员'
}
