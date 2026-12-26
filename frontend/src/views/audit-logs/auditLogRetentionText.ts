type AuditRetentionSettings = {
  enabled: boolean
  successHotRetentionHours: number
  successRetentionDays: number
  successSampleRate: number
}

export function auditLogEmptyDescription(settings?: AuditRetentionSettings): string {
  if (!settings) return '暂无审计日志。普通成功在写入时采样，未采样的正文无法搜索。'
  if (!settings.enabled) return '原始审计已通过部署配置临时关闭。'
  const samplePercent = settings.successSampleRate * 100
  if (samplePercent === 0 && settings.successRetentionDays === 0) {
    return settings.successHotRetentionHours > 0
      ? `暂无审计日志。普通成功仅保留最近 ${settings.successHotRetentionHours} 小时的元数据。`
      : '暂无审计日志。当前不记录普通成功请求。'
  }
  return `暂无审计日志。普通成功在写入时按 ${formatPercentage(samplePercent)}% 采样，未命中仅留元数据。问题链路不受该采样率影响。`
}

function formatPercentage(value: number): string {
  return Number.isInteger(value) ? String(value) : value.toFixed(2).replace(/0+$/, '').replace(/\.$/, '')
}
