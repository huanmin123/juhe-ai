import type { AccountModelMapping, AccountSupportedModelInput } from '@/types/domain'
import { accountModelMappingTargetForSource } from './accountModelMappingProtocolMatrix'
import {
  ACCOUNT_SUPPORT_MATCH_EXACT,
  ACCOUNT_SUPPORT_MATCH_PREFIX,
  supportModelMatchModeOf,
  supportModelNamesOverlap,
  validateSupportedModelSyntax
} from './accountSupportedModels'

// 账号模型别名输入（自定义模型与模型映射设计 §6.2/§6.3/§11.6）：左侧名字末尾
// 单星即 prefix 模式，右侧引用本账户支持项名字（prefix 目标携带末尾星号）。
// 目录只提供左侧建议，不参与保存门禁；右侧候选完全来自表单支持项（含未保存项）。

export function normalizeAccountModelMappings(
  value: readonly AccountModelMapping[] | undefined
): AccountModelMapping[] {
  const output: AccountModelMapping[] = []
  const seenSources = new Set<string>()
  for (const item of value ?? []) {
    const sourceModel = item.sourceModel.trim()
    const targetSupportedModel = item.targetSupportedModel.trim()
    // 空行不进入载荷；半填行保留给保存校验给出明确提示。
    if (!sourceModel && !targetSupportedModel) continue
    const sourceMatchMode = supportModelMatchModeOf(sourceModel)
    const sourceEndpointFamily = item.sourceEndpointFamily
    const targetEndpointFamily = item.targetEndpointFamily
      || accountModelMappingTargetForSource(sourceEndpointFamily)
    const sourceKey = `${sourceEndpointFamily}\n${sourceMatchMode}\n${sourceModel}`
    if (sourceModel && seenSources.has(sourceKey)) continue
    if (sourceModel) seenSources.add(sourceKey)
    output.push({
      sourceModel,
      sourceMatchMode,
      sourceEndpointFamily,
      targetSupportedModel,
      targetEndpointFamily,
      enabled: item.enabled !== false
    })
  }
  return output
}

/** 单行保存校验（语法、目标引用、自反/左精确右通配）。 */
export function validateAccountModelMappingRow(mapping: AccountModelMapping): string | undefined {
  const sourceModel = mapping.sourceModel.trim()
  const targetSupportedModel = mapping.targetSupportedModel.trim()
  if (!sourceModel || !targetSupportedModel) {
    return '模型映射需要同时填写客户端模型和选择上游支持项'
  }
  const sourceMode = supportModelMatchModeOf(sourceModel)
  const sourceSyntax = validateSupportedModelSyntax(sourceModel, sourceMode)
  if (sourceSyntax) return sourceSyntax
  const targetMode = supportModelMatchModeOf(targetSupportedModel)
  const targetSyntax = validateSupportedModelSyntax(targetSupportedModel, targetMode)
  if (targetSyntax) return targetSyntax
  if (sourceMode === ACCOUNT_SUPPORT_MATCH_EXACT && targetMode === ACCOUNT_SUPPORT_MATCH_PREFIX) {
    return `模型映射 ${sourceModel} 不允许精确客户端名改写为通配上游目标（无后缀可拼接）`
  }
  if (sourceModel === targetSupportedModel && sourceMode === targetMode) {
    return `模型映射左右恒等改写被拒绝：${sourceModel} 不能映射到自身`
  }
  return undefined
}

/** 映射源不得与本账户任一支持项同名/通配重叠（含未保存项，§6.2）。 */
export function accountModelMappingOverlapsSupportItems(
  mapping: Pick<AccountModelMapping, 'sourceModel'>,
  supportedModels: readonly AccountSupportedModelInput[] | undefined
): string | undefined {
  const sourceModel = mapping.sourceModel.trim()
  if (!sourceModel) return undefined
  const source = { model: sourceModel, matchMode: supportModelMatchModeOf(sourceModel) }
  for (const item of supportedModels ?? []) {
    const target = { model: item.model.trim(), matchMode: item.matchMode }
    if (supportModelNamesOverlap(source, target)) {
      return `模型映射客户端模型 ${sourceModel} 与本账户支持模型 ${target.model} 重叠：同一账户内一个名字只能是直连声明或别名`
    }
  }
  return undefined
}

/**
 * 实际出站名预览（§6.3）：仅通配源 + 通配目标展示前缀替换说明；固定转发
 * 行（精确→精确、通配→精确）返回空串不展示预览——行内目标支持项已自明
 * 出站名（2026-11-30 用户裁决，去掉固定转发描述行）。
 */
export function accountModelMappingOutboundPreview(mapping: AccountModelMapping): string {
  const sourceModel = mapping.sourceModel.trim()
  const targetSupportedModel = mapping.targetSupportedModel.trim()
  if (!sourceModel || !targetSupportedModel) return ''
  const sourceMode = supportModelMatchModeOf(sourceModel)
  const targetMode = supportModelMatchModeOf(targetSupportedModel)
  if (sourceMode === ACCOUNT_SUPPORT_MATCH_PREFIX && targetMode === ACCOUNT_SUPPORT_MATCH_PREFIX) {
    const sourcePrefix = sourceModel.slice(0, -1)
    const targetPrefix = targetSupportedModel.slice(0, -1)
    return `前缀替换：${sourcePrefix}{后缀} → ${targetPrefix}{后缀}`
  }
  return ''
}
