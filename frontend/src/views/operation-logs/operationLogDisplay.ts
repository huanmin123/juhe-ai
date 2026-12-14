import type { OperationLogListItem } from '@/types/domain'

import { resourceTypeText } from './operationLogLabels'

export function actorText(record: OperationLogListItem): string {
  return displayName(record.actorDisplayName ?? record.actorSystemAccountName)
}

export function displayName(name?: string, id?: string): string {
  return name || id || '-'
}

// 详情「资源」栏：后端未写 ResourceName（资源已删除或写入点未携带名称）时
// 显示中文占位，不回退展示裸资源 ID（操作日志设计·前端页面）。
export function resourceText(record: { resourceType: string; resourceId?: string; resourceName?: string }): string {
  const name = record.resourceName || (record.resourceId ? '已删除或未知' : '-')
  return `${resourceTypeText(record.resourceType)}：${name}`
}

export function requestText(record: { method?: string; path?: string }): string {
  return [record.method, record.path].filter(Boolean).join(' ') || '-'
}

export function valueText(value: unknown): string {
  if (value === undefined || value === null || value === '') return '-'
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}
