import type {
  AccountFamilyDetail,
  AccountFamilySharedConfig,
  AccountFamilySharedConfigPatch
} from '@/types/domain'

/**
 * 父详情 shared 的 wire 归一（父子账户设计 §7.1）：后端
 * `accountscore.FamilySharedConfig` 全字段 `omitempty`，空数组、空串、缺省
 * true 的探测开关不会出现在 JSON 上。前端类型按表单/编辑语义声明为必填，
 * 因此读取父详情时必须先补齐缺省键；只补缺省的键，不改写已出现的值。
 */
export type AccountFamilySharedConfigDefaults = Required<Pick<
  AccountFamilySharedConfigPatch,
  | 'protocols'
  | 'testProtocol'
  | 'supportedModels'
  | 'tags'
  | 'modelMappings'
  | 'errorPolicyRules'
  | 'responseInspectionRules'
>> & {
  temporaryUnavailableContinuousProbeEnabled: boolean
  backgroundProbeEnabled: boolean
}

export function accountFamilySharedConfigWithDefaults<
  T extends Partial<AccountFamilySharedConfigPatch>
>(shared: T): T & AccountFamilySharedConfigDefaults {
  return {
    ...shared,
    protocols: shared.protocols ?? [],
    testProtocol: shared.testProtocol ?? '',
    supportedModels: shared.supportedModels ?? [],
    tags: shared.tags ?? [],
    modelMappings: shared.modelMappings ?? [],
    errorPolicyRules: shared.errorPolicyRules ?? [],
    responseInspectionRules: shared.responseInspectionRules ?? [],
    // 后端 nil 指针等价于开启（与账户行口径一致）；缺省不能显示成「关」。
    temporaryUnavailableContinuousProbeEnabled:
      shared.temporaryUnavailableContinuousProbeEnabled ?? true,
    backgroundProbeEnabled: shared.backgroundProbeEnabled ?? true
  }
}

export function accountFamilyDetailWithDefaults(detail: AccountFamilyDetail): AccountFamilyDetail {
  return {
    ...detail,
    shared: accountFamilySharedConfigWithDefaults(detail.shared) as AccountFamilySharedConfig
  }
}
