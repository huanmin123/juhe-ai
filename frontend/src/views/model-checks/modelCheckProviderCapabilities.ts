import type { AccountOptionSummary } from '@/types/domain'

export type ModelCheckAccountProfile = Pick<
  AccountOptionSummary,
  'id' | 'name' | 'driverCode' | 'providerProtocolProfileId' | 'protocolCode' | 'protocolVersion'
> & { modelCheckModels?: string[] }

// 内置模型目录/供应商静态规则已退役（2026-12-17）：候选模型只来自后端
// account-options 按账户定点补拉的 modelCheckModels（账户 exact 支持项中可
// 解析者），前端不再维护任何供应商模型清单或目录回退；账户准入由后端
// account-options 谓词过滤，前端只做名称与排除账户过滤。可信对比已随 r6
// 单档检测退役（2026-12-18），原 canSelectTrustedModelCheckAccount 与
// sameModelCheckAccountProfile（同连接预筛）随之删除。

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
