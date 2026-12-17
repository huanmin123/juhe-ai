import type { ModelCheckOptions } from '@/types/domain'

// 内置模型目录与快速/深度双档均已退役（2026-12-17/18）：/options 当前为空契约
// （r6 单档检测），目标模型只来自目标账户定点补拉的 modelCheckModels；此回退
// 仅维持请求失败时页面可渲染的最小空契约。
export const modelCheckFallbackOptions: ModelCheckOptions = {}

// 「账户类型」列恒为「账户」、「模式」列只表达已退役的快速/深度两档，
// 均随 r6 单档检测裁决删除（设计 §5.3，AC-12）；profile/targetType 接口字段
// 保留但不再有任何界面展示。
export const modelCheckHistoryColumns: Array<Record<string, any>> = [
  { title: '目标', key: 'target', width: 280 },
  { title: '供应商', key: 'providerCode', width: 110 },
  { title: '模型', key: 'model', width: 130 },
  { title: '来源', key: 'triggerKind', width: 110 },
  { title: '状态', key: 'status', width: 110 },
  { title: '级别', key: 'level', width: 100 },
  { title: '摘要', key: 'summary', width: 320 },
  { title: '创建时间', key: 'createdAt', width: 180 },
  { title: '操作', key: 'actions', fixed: 'right' }
]

export const modelCheckPageSize = 20
