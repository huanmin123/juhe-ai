import type { ModelCheckOptions } from '@/types/domain'

// 内置模型目录已退役（2026-12-17）：/options 不再返回 supportedModels/defaultModel，
// 目标模型只来自目标账户定点补拉的 modelCheckModels。此回退仅保留档位与
// 可信对比摘要，请求失败时让页面维持可渲染的最小契约。
export const modelCheckFallbackOptions: ModelCheckOptions = {
  supportedProfiles: [
    { value: 'quick', label: '快速检测', description: '轻量通用文本辅助探针与题库；未配置题库时不产生质量分' },
    { value: 'full', label: '深度检测', description: '完整通用辅助探针、采样统计与可信对比；题库仍为唯一质量分' }
  ],
  trustedComparison: { enabledByDefault: false, available: true, message: '可信对比默认关闭；选择可信账户后会额外消耗该账户额度。' },
  defaultProfile: 'quick'
}

export const modelCheckHistoryColumns: Array<Record<string, any>> = [
  { title: '目标', key: 'target', width: 280 },
  { title: '账户类型', key: 'targetType', width: 110 },
  { title: '供应商', key: 'providerCode', width: 110 },
  { title: '模型', key: 'model', width: 130 },
  { title: '模式', key: 'profile', width: 110 },
  { title: '来源', key: 'triggerKind', width: 110 },
  { title: '状态', key: 'status', width: 110 },
  { title: '级别', key: 'level', width: 100 },
  { title: '摘要', key: 'summary', width: 320 },
  { title: '创建时间', key: 'createdAt', width: 180 },
  { title: '操作', key: 'actions', fixed: 'right' }
]

export const modelCheckPageSize = 20
