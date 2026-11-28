import { http, unwrap } from '../http'

// GET /__aisys__/api/accounts/connector-options 的 registry 只读投影
// （自定义模型与模型映射设计 §304）：连接器身份、凭据字段形状、默认模型与
// 可执行 endpoint mode 组合。前端建号/编辑表单的连接器清单与凭据规则只读
// 本投影，不再维护第二份供应商/字段常量。

export type ConnectorCapabilityDomain = 'chat' | 'embedding' | 'rerank' | 'video' | 'audio' | 'image'

export interface ConnectorCredentialCondition {
  /** 表单上下文键：oauthType / oauthMode。 */
  field: string
  /** 任一取值命中即条件成立；同一字段的多个条件之间为 AND。 */
  values: string[]
}

export interface ConnectorCredentialOption {
  value: string
  label: string
}

export interface ConnectorCredentialField {
  key: string
  label: string
  inputType: 'text' | 'password' | 'select'
  required: boolean
  sensitive: boolean
  requiredWhen?: ConnectorCredentialCondition[]
  options?: ConnectorCredentialOption[]
  defaultValue?: string
}

export interface ConnectorOAuthInfo {
  authorizationUrl: string
  refreshUrl: string
  oauthType: string
}

export interface ConnectorDefaultModel {
  model: string
  matchMode: 'exact' | 'prefix'
}

export interface ConnectorOption {
  connectorId: string
  displayName: string
  domains: ConnectorCapabilityDomain[]
  vendorCode: string
  driverCode: string
  accountType: string
  oauthType: string
  protocolProfileId: string
  /** preset 对应的历史档案 id（registry ProfileID 投影；管理面表单身份）。 */
  providerProtocolProfileId: string
  /** 该连接器所属 preset 是其 vendor 的新建默认协议档案（每 vendor 恰一个 preset）。 */
  defaultProtocolProfile: boolean
  protocolSurfaceCode: string | null
  credentialFields: ConnectorCredentialField[]
  defaultBaseUrl: string
  oauth: ConnectorOAuthInfo | null
  defaultSupportedModels: ConnectorDefaultModel[]
  endpointModeCombos: string[]
}

export const connectorOptionsApi = {
  list: (domain: ConnectorCapabilityDomain) =>
    unwrap<ConnectorOption[]>(http.get('/accounts/connector-options', { params: { domain } }))
}
