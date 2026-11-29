import type { AccountSupportedMatchMode, AccountSupportedModelInput } from '@/types/domain'

// 账户支持项（自定义模型与模型映射设计 §5.2/§11.2）：管理面统一对象数组
// { model, matchMode }；prefix 模式的名字携带末尾单星，名字正文白名单与后端
// buildSupportModelSet 同口径。本模块是前端唯一的支持项解析/归一/语法校验
// 入口，表单、批量、导入协议与保存载荷都从这里取语义。

export const ACCOUNT_SUPPORT_MATCH_EXACT: AccountSupportedMatchMode = 'exact'
export const ACCOUNT_SUPPORT_MATCH_PREFIX: AccountSupportedMatchMode = 'prefix'

export const MAX_SUPPORTED_MODELS_PER_ACCOUNT = 64
export const SUPPORT_MODEL_MAX_BYTES = 200

const SUPPORT_MODEL_BODY_CHARS = /^[A-Za-z0-9._\-:@/+]+$/

/** 名字是否携带末尾单星（prefix 模式）；支持项名字本身含星即模式标记。 */
export function supportModelMatchModeOf(value: string): AccountSupportedMatchMode {
  return value.trim().endsWith('*') ? ACCOUNT_SUPPORT_MATCH_PREFIX : ACCOUNT_SUPPORT_MATCH_EXACT
}

/** 单条文本 → 支持项输入；空白返回 undefined。末尾单星推导 prefix，其余 exact。 */
export function supportModelInputFromText(value: string): AccountSupportedModelInput | undefined {
  const model = value.trim()
  if (!model) return undefined
  return { model, matchMode: supportModelMatchModeOf(model) }
}

/** 名字 + 模式 → 支持项输入（加载后端对象数组时补模式缺省）。 */
export function supportModelInputFromName(
  model: string,
  matchMode?: AccountSupportedMatchMode
): AccountSupportedModelInput | undefined {
  const name = model.trim()
  if (!name) return undefined
  const mode = matchMode === ACCOUNT_SUPPORT_MATCH_PREFIX ? ACCOUNT_SUPPORT_MATCH_PREFIX : ACCOUNT_SUPPORT_MATCH_EXACT
  return { model: name, matchMode: mode }
}

export function supportModelItemKey(item: AccountSupportedModelInput): string {
  return `${item.matchMode}\n${item.model.trim()}`
}

/** 去首尾空白、去空、按「模式 + 原名」去重（保序）。 */
export function normalizeSupportedModelInputs(
  items: readonly AccountSupportedModelInput[] | undefined
): AccountSupportedModelInput[] {
  const output: AccountSupportedModelInput[] = []
  const seen = new Set<string>()
  for (const item of items ?? []) {
    const normalized = supportModelInputFromName(item.model, item.matchMode)
    if (!normalized) continue
    const key = supportModelItemKey(normalized)
    if (seen.has(key)) continue
    seen.add(key)
    output.push(normalized)
  }
  return output
}

/** 字符串数组 → exact 支持项（目录同步、默认值、程序化入口）。 */
export function supportedModelInputsFromNames(names: readonly string[] | undefined): AccountSupportedModelInput[] {
  return normalizeSupportedModelInputs(
    (names ?? []).map((name) => ({ model: name, matchMode: ACCOUNT_SUPPORT_MATCH_EXACT }))
  )
}

/** 支持项名字投影（含 prefix 的末尾星号，供映射目标引用与目录候选去重）。 */
export function supportedModelNames(items: readonly AccountSupportedModelInput[] | undefined): string[] {
  return normalizeSupportedModelInputs(items).map((item) => item.model)
}

/** exact 支持项名字（检查模型锚点与草稿/目录载荷只接受具体名）。 */
export function exactSupportedModelNames(items: readonly AccountSupportedModelInput[] | undefined): string[] {
  return normalizeSupportedModelInputs(items)
    .filter((item) => item.matchMode === ACCOUNT_SUPPORT_MATCH_EXACT)
    .map((item) => item.model)
}

/** exact 支持项对象（后端 test-dispatch 草稿载荷契约形态：{model, matchMode} 对象数组）。 */
export function exactSupportedModelItems(items: readonly AccountSupportedModelInput[] | undefined): AccountSupportedModelInput[] {
  return normalizeSupportedModelInputs(items)
    .filter((item) => item.matchMode === ACCOUNT_SUPPORT_MATCH_EXACT)
}

/** 支持项与目录建议的交集：名字集合按「模式 + 原名」对齐。 */
export function intersectSupportedModelInputs(
  left: readonly AccountSupportedModelInput[] | undefined,
  right: readonly AccountSupportedModelInput[] | undefined
): AccountSupportedModelInput[] {
  const rightKeys = new Set(normalizeSupportedModelInputs(right).map(supportModelItemKey))
  return normalizeSupportedModelInputs(left).filter((item) => rightKeys.has(supportModelItemKey(item)))
}

/** 支持项语法 + 集合校验（与后端 §5.2/§5.3 同口径，文案面向表单）。 */
export function validateSupportedModelInputs(
  items: readonly AccountSupportedModelInput[] | undefined,
  options: { allowEmpty?: boolean } = {}
): string | undefined {
  const normalized = normalizeSupportedModelInputs(items)
  if (!normalized.length) {
    return options.allowEmpty ? undefined : '请选择或输入至少一个支持模型'
  }
  if (normalized.length > MAX_SUPPORTED_MODELS_PER_ACCOUNT) {
    return `单个账户最多配置 ${MAX_SUPPORTED_MODELS_PER_ACCOUNT} 个支持模型`
  }
  const seenNames = new Map<string, AccountSupportedMatchMode>()
  for (const item of normalized) {
    const syntaxError = validateSupportedModelSyntax(item.model, item.matchMode)
    if (syntaxError) return syntaxError
    const previous = seenNames.get(item.model)
    if (previous && previous !== item.matchMode) {
      return `支持模型 ${item.model} 不能同时以精确与通配两种模式提交`
    }
    seenNames.set(item.model, item.matchMode)
  }
  if (!normalized.some((item) => item.matchMode === ACCOUNT_SUPPORT_MATCH_EXACT)) {
    return '账户支持模型必须至少包含一个精确（exact）模型作为检查模型锚点，纯通配集合不允许保存'
  }
  return undefined
}

/**
 * 单条支持项语法校验：exact 不得含星；prefix 必须末尾单个星且星号前非空；
 * 正文白名单 `A-Za-z0-9._-:@/+`、拒绝 `..`、单项 ≤200 UTF-8 bytes。
 */
export function validateSupportedModelSyntax(model: string, matchMode: AccountSupportedMatchMode): string | undefined {
  const name = model.trim()
  if (!name) return '支持模型不能为空'
  if (utf8ByteLength(name) > SUPPORT_MODEL_MAX_BYTES) {
    return `支持模型长度不能超过 ${SUPPORT_MODEL_MAX_BYTES} 字节：${name}`
  }
  if (matchMode === ACCOUNT_SUPPORT_MATCH_EXACT) {
    if (name.includes('*')) return `支持模型 ${name} 为精确匹配，不允许包含通配星号`
    return validateSupportModelBody(name, name)
  }
  if (!name.endsWith('*')) return `支持模型 ${name} 为前缀匹配，必须以单个末尾星号结尾`
  const body = name.slice(0, -1)
  if (!body) return '通配支持模型星号前必须至少有一个字符'
  if (body.includes('*')) return `支持模型 ${name} 只允许末尾单个星号`
  return validateSupportModelBody(body, name)
}

function validateSupportModelBody(body: string, display: string): string | undefined {
  if (body.includes('..')) return `支持模型不能包含 .. 路径段：${display}`
  if (!SUPPORT_MODEL_BODY_CHARS.test(body)) {
    return `支持模型只能包含字母、数字和 . _ - : / @ +（通配仅允许末尾单星）：${display}`
  }
  return undefined
}

/**
 * 支持项与映射源的重叠判定（§6.2）：一个名字在账户内只能是一种意图。
 * 精确源 S 与精确支持项相等；精确 ↔ 通配要求存在非空后缀；两个通配前缀
 * 互为前缀（含相等）即重叠。
 */
export function supportModelNamesOverlap(
  left: { model: string; matchMode: AccountSupportedMatchMode },
  right: { model: string; matchMode: AccountSupportedMatchMode }
): boolean {
  const leftPrefix = left.matchMode === ACCOUNT_SUPPORT_MATCH_PREFIX
  const rightPrefix = right.matchMode === ACCOUNT_SUPPORT_MATCH_PREFIX
  const leftName = left.model.trim()
  const rightName = right.model.trim()
  if (!leftPrefix && !rightPrefix) return leftName === rightName
  if (!leftPrefix && rightPrefix) {
    const prefix = prefixBody(rightName)
    return leftName.startsWith(prefix) && leftName.length > prefix.length
  }
  if (leftPrefix && !rightPrefix) {
    const prefix = prefixBody(leftName)
    return rightName.startsWith(prefix) && rightName.length > prefix.length
  }
  const leftBody = prefixBody(leftName)
  const rightBody = prefixBody(rightName)
  return leftBody.startsWith(rightBody) || rightBody.startsWith(leftBody)
}

function prefixBody(name: string): string {
  return name.endsWith('*') ? name.slice(0, -1) : name
}

function utf8ByteLength(value: string): number {
  return new TextEncoder().encode(value).length
}
