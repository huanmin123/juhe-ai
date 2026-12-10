import axios from 'axios'

/**
 * API Key 粘贴识别与批量创建辅助（账户多 key 退役设计 §5.1/§6/§8.2）：
 * - 识别规则泛化（不再要求 `sk-` 前缀）：多行 / 逗号 / 分号 / 空白切分 →
 *   trim → 去重 → 长度阈值 + 字符集启发（不含空白、至少含一个字母或数字）
 *   过滤明显非 Key 片段；
 * - `sk-` 前缀匹配保留为增强规则（sk- 开头的 token 即便长度不足或带引号
 *   包裹也收录）；
 * - 单行单个 Key 时识别结果 = 该 Key 本身，与旧版单 key 粘贴行为一致；
 *   识别结果保持粘贴文本中的出现顺序。
 */

/** 批量创建单批上限（服务端为权威校验，前端仅提示；设计 §6/§14 裁决 = 20）。 */
export const ACCOUNT_API_KEY_BATCH_CREATE_LIMIT = 20

/** 非 `sk-` 片段的长度阈值：低于该值的片段视为杂讯而非 Key。 */
const API_KEY_MIN_LENGTH = 16

/** 账户名称长度上限（与编辑弹窗名称输入 maxlength 一致）；编号后超长时按此截断（设计 §6）。 */
const ACCOUNT_NAME_MAX_LENGTH = 128

export function extractApiKeysFromText(value: string): string[] {
  const text = value ?? ''
  if (!text.trim()) return []
  const tokens = text.split(/[\s,;，；]+/)
  return uniqueNonEmptyStrings(tokens.map((token) => {
    const cleaned = cleanApiKeyText(token)
    if (cleaned.startsWith('sk-')) return cleaned
    return isPlausibleApiKey(cleaned) ? cleaned : ''
  }))
}

/**
 * 批量创建编号名预览：`<基础名>-1` … `<基础名>-N`（半角连字符 + 十进制序号）；
 * 基础名超长时按名称长度上限截断后编号（设计 §6）。仅作预览展示，
 * 权威命名以后端为准。
 */
export function batchAccountPreviewNames(baseName: string, count: number): string[] {
  const base = (baseName ?? '').trim()
  return Array.from({ length: Math.max(0, count) }, (_, index) => {
    const suffix = `-${index + 1}`
    const truncated = base.length + suffix.length > ACCOUNT_NAME_MAX_LENGTH
      ? base.slice(0, Math.max(0, ACCOUNT_NAME_MAX_LENGTH - suffix.length))
      : base
    return `${truncated}${suffix}`
  })
}

/**
 * 批量创建结构化错误呈现（设计 §6）：400 `account_batch_name_conflict`
 * 列出全部冲突名；`account_batch_key_invalid` 逐条列出 Key 校验错误。
 * 非 axios 响应体结构化错误返回 undefined，由调用方回落通用错误文案。
 */
export function describeAccountBatchCreateError(error: unknown): string | undefined {
  if (!axios.isAxiosError(error)) return undefined
  const data: unknown = error.response?.data
  if (!data || typeof data !== 'object' || Array.isArray(data)) return undefined
  const record = data as Record<string, unknown>
  const errorCode = typeof record.code === 'string' ? record.code : ''
  if (errorCode === 'account_batch_name_conflict') {
    const names = stringList(record.conflictNames)
    if (!names.length) return undefined
    return `以下账户名称已存在，请修改账户名称后重试：\n${names.map((name) => `· ${name}`).join('\n')}`
  }
  if (errorCode === 'account_batch_key_invalid') {
    const keyErrors = record.keyErrors
    if (!Array.isArray(keyErrors) || !keyErrors.length) return undefined
    const lines: string[] = []
    keyErrors.forEach((item, position) => {
      const entry = item && typeof item === 'object' && !Array.isArray(item)
        ? item as Record<string, unknown>
        : {}
      const message = typeof entry.message === 'string' && entry.message.trim()
        ? entry.message.trim()
        : 'Key 校验失败'
      const index = typeof entry.index === 'number' ? entry.index : position
      lines.push(`· 第 ${index + 1} 把 Key：${message}`)
    })
    return `以下 API Key 校验未通过，请修正后重试：\n${lines.join('\n')}`
  }
  return undefined
}

function stringList(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  return value
    .filter((item): item is string => typeof item === 'string' && Boolean(item.trim()))
    .map((item) => item.trim())
}

/** 去掉粘贴片段首尾的引号/括号包裹与常见中文尾标点（Key 本身不含这些字符）。 */
function cleanApiKeyText(value: string): string {
  return value.trim()
    .replace(/^["'`<([{]+/, '')
    .replace(/[)\]}"'`<>。！？!?.,，;；:：]+$/g, '')
}

function isPlausibleApiKey(value: string): boolean {
  if (value.length < API_KEY_MIN_LENGTH) return false
  return /[a-zA-Z0-9]/.test(value)
}

function uniqueNonEmptyStrings(values: string[]): string[] {
  const output: string[] = []
  const seen = new Set<string>()
  for (const value of values) {
    const text = value.trim()
    if (!text || seen.has(text)) continue
    seen.add(text)
    output.push(text)
  }
  return output
}
