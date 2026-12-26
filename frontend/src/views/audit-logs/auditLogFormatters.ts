import type { AuditOutcome, AuditPayloadPartType, AuditTrafficSource } from '@/types/domain'
import { accountLabelForId } from '@/shared/accountLabelCache'
import { displayGroupName } from '@/shared/groupLabelCache'
import { principalLabelForId } from '@/shared/principalLabelCache'
import { formatMillisecondsAsSeconds } from '@/shared/formatters'

export { formatDateTime } from '@/shared/formatters'

export function outcomeText(value: AuditOutcome): string {
  return {
    success: '成功',
    success_after_retry: '重试后成功',
    gateway_succeeded: '网关成功',
    gateway_failed: '网关失败',
    upstream_failed: '上游失败',
    proxy_failed: '代理失败',
    stream_failed: '流式失败',
    downstream_closed: '下游连接关闭'
  }[value]
}

export function outcomeColor(value: AuditOutcome): string {
  if (value === 'success' || value === 'gateway_succeeded') return 'green'
  if (value === 'success_after_retry') return 'blue'
  if (value === 'downstream_closed') return 'orange'
  return 'red'
}

export function payloadPartText(value: AuditPayloadPartType): string {
  return {
    client_request: '客户端请求',
    upstream_request: '上游请求',
    upstream_response: '上游响应',
    gateway_response: '返回客户端',
    gateway_error: '网关错误',
    gateway_metadata: '网关元信息'
  }[value]
}

export function trafficSourceText(value: AuditTrafficSource): string {
  return {
    gateway: '网关请求',
    manual_account_test: 'AI账户测试'
  }[value] ?? '网关请求'
}

export function trafficSourceColor(value: AuditTrafficSource): string {
  if (value === 'manual_account_test') return 'cyan'
  return 'default'
}

export function statusColor(statusCode: number | undefined, success: boolean): string {
  if (success) return 'green'
  if (!statusCode) return 'default'
  return statusCode >= 500 ? 'red' : 'orange'
}

export function statusText(statusCode: number | undefined, success: boolean): string {
  if (!success) return '失败'
  return statusCode === undefined ? '-' : String(statusCode)
}

export function transportStatusText(statusCode: number | undefined, success: boolean): string {
  if (statusCode === undefined) return '-'
  return success ? String(statusCode) : `HTTP ${statusCode}（头已提交）`
}

export function displayName(name?: string, _id?: string): string {
  return name || '-'
}

export function displayAuditGroupName(name?: string, id?: string): string {
  return displayGroupName(name, id)
}

export function displayAuditAccountName(name?: string, id?: string): string {
  if (name?.trim()) return name
  const cached = accountLabelForId(id)
  if (cached) return cached
  return id ? '已删除或未知' : '-'
}

export function displayAuditSystemAccountName(name?: string, id?: string): string {
  if (name?.trim()) return name
  const cached = principalLabelForId('system_account', id)
  if (cached) return cached
  return id ? '已删除或未知' : '-'
}

export function formatDuration(value?: number): string {
  return formatMillisecondsAsSeconds(value)
}

export function formatBytes(value: number): string {
  if (value >= 1024 * 1024) return `${(value / 1024 / 1024).toFixed(2)} MB`
  if (value >= 1024) return `${(value / 1024).toFixed(1)} KB`
  return `${value} B`
}

export function prettyJson(value: unknown): string {
  return JSON.stringify(value, null, 2)
}

export function formatHashPreview(value?: string): string {
  if (!value) return '-'
  return value.length > 8 ? `${value.slice(0, 4)}....${value.slice(-4)}` : value
}

export function formatSessionIdPreview(value?: string): string {
  if (!value) return '-'
  return value.length > 16 ? `${value.slice(0, 8)}...${value.slice(-8)}` : value
}

// 客户端画像封闭取值（gatewaycodex/strategy.go ClientProfile* 常量）；
// `claude-code` 为历史数据兼容写法。
export function sessionClientTypeText(value?: string): string {
  return {
    codex: 'Codex',
    claude_code: 'Claude Code',
    'claude-code': 'Claude Code',
    gemini_cli: 'Gemini CLI',
    generic_openai: 'OpenAI 兼容客户端',
    generic_anthropic: 'Anthropic 兼容客户端',
    generic_gemini: 'Gemini 兼容客户端'
  }[value || ''] ?? '未识别'
}

// 采样原因封闭取值（gatewayusage/audit_capture.go sampleReasonForOutcome）；
// 普通成功采样带格式化采样率后缀（success_sample_<rate>），捕获降级为仅元
// 信息时带流量来源前缀（<traffic_source>_metadata_only）。未登记取值带中文
// 前缀透出，不吞诊断信息（原始审计日志设计·采样规则）。
export function sampleReasonText(value?: string): string {
  const trimmed = value?.trim() ?? ''
  if (!trimmed) return '-'
  const known = sampleReasonLabels[trimmed]
  if (known) return known
  if (trimmed.startsWith('success_sample_')) {
    return `普通成功采样命中（采样率 ${trimmed.slice('success_sample_'.length)}）`
  }
  if (trimmed.endsWith('_metadata_only')) {
    const source = trimmed.slice(0, -'_metadata_only'.length)
    return `仅捕获元信息（${trafficSourceText(source as AuditTrafficSource)}）`
  }
  return `未知采样原因：${trimmed}`
}

const sampleReasonLabels: Record<string, string> = {
  full_capture: '问题链路（不按成功采样率筛选）',
  success_hot_full_retention: '成功热窗口全量留存',
  success_metadata_only: '成功仅保留元信息',
  gateway_metadata_only: '仅捕获元信息（网关请求）',
  manual_account_test_metadata_only: '仅捕获元信息（AI账户测试）'
}

export function compressionText(rawBytes: number, compressedBytes: number): string {
  if (!rawBytes) return '-'
  if (!compressedBytes || compressedBytes >= rawBytes) return '未压缩'
  const ratio = Math.max(0, Math.round((1 - compressedBytes / rawBytes) * 100))
  return `${formatBytes(compressedBytes)} / 节省 ${ratio}%`
}

export function captureStatusText(value?: string): string {
  return {
    complete: '完整',
    summary_only: '仅摘要',
    hash_only: '仅 Hash',
    expired: '已过期',
    overflow: '超限丢弃',
    dropped: '已裁剪',
    deduped: '已去重'
  }[value || ''] ?? (value || '-')
}

export function normalizedStatusCode(value: string): number | undefined {
  const text = value.trim()
  if (!text) return undefined
  const statusCode = Number(text)
  return Number.isInteger(statusCode) && statusCode >= 100 && statusCode <= 599 ? statusCode : undefined
}
