import { normalizeProviderToken } from '@/shared/providerProtocol'
import type { AccountOptionSummary } from '@/types/domain'

export type ModelCheckAccountProfile = Pick<
  AccountOptionSummary,
  'id' | 'name' | 'driverCode' | 'providerProtocolProfileId' | 'protocolCode' | 'protocolVersion'
> & { modelCheckModels?: string[] }

// 内置模型目录/供应商静态规则已退役（2026-12-17）：候选模型只来自后端
// account-options 按账户定点补拉的 modelCheckModels（账户 exact 支持项中可
// 解析者），前端不再维护任何供应商模型清单或目录回退；账户准入由后端
// account-options 谓词过滤，前端只做名称与排除账户过滤。

export function canSelectModelCheckAccount(
  account: ModelCheckAccountProfile,
  options: { excludedAccountId?: string } = {}
): boolean {
  if (options.excludedAccountId && account.id === options.excludedAccountId) return false
  return Boolean(account.name.trim())
}

export function modelCheckModelsForAccount(account: ModelCheckAccountProfile | undefined): string[] {
  return [...(account?.modelCheckModels ?? [])]
}

export interface ModelCheckRunModelOption {
  label: string
  value: string
}

// 账户候选模型转下拉选项：完整模型 ID 直出 label（无目录别名）。
export function modelCheckRunModelOptions(account: ModelCheckAccountProfile | undefined): ModelCheckRunModelOption[] {
  return modelCheckModelsForAccount(account).map((model) => ({ label: model, value: model }))
}

export function canUseModelCheckModelForAccount(account: ModelCheckAccountProfile | undefined, model: string | undefined): boolean {
  const normalizedModel = model?.trim()
  if (!normalizedModel) return false
  return modelCheckModelsForAccount(account).includes(normalizedModel)
}

export function canSelectTrustedModelCheckAccount(
  account: ModelCheckAccountProfile,
  options: { targetAccount?: ModelCheckAccountProfile; model?: string; excludedAccountId?: string } = {}
): boolean {
  if (!canSelectModelCheckAccount(account, { excludedAccountId: options.excludedAccountId })) return false
  if (!options.targetAccount) return true
  if (!sameModelCheckAccountProfile(account, options.targetAccount)) return false
  // 候选的精确可检模型未知（账户候选列表不携带 modelCheckModels）时不做模型
  // 维度预筛：选定后会定点补拉并清除不兼容项，发起运行时后端也会对对比账户
  // 按模型/协议强校验。
  if (account.modelCheckModels === undefined) return true
  return canUseModelCheckModelForAccount(account, options.model)
}

// 同连接可信对比预筛：同连接驱动 + 同协议连接 profile（driverCode +
// providerProtocolProfileId）。
export function sameModelCheckAccountProfile(left: ModelCheckAccountProfile | undefined, right: ModelCheckAccountProfile | undefined): boolean {
  const leftProviderCode = normalizeProviderToken(left?.driverCode)
  const rightProviderCode = normalizeProviderToken(right?.driverCode)
  const leftProfileId = normalizeProviderToken(left?.providerProtocolProfileId)
  const rightProfileId = normalizeProviderToken(right?.providerProtocolProfileId)
  return Boolean(leftProviderCode && rightProviderCode && leftProviderCode === rightProviderCode && leftProfileId && leftProfileId === rightProfileId)
}
