import { http, unwrap } from '../http'

// GET /__aisys__/api/accounts/connector-options 的 registry 只读投影
// （自定义模型与模型映射设计 §304）：连接器身份、协议族、默认 Base URL 与
// 默认支持模型。OAuth 账户退场后投影不再携带 accountType/oauthType/oauth；
// 创建/编辑表单按 vendorCode + capabilityDomain + protocolFamily 选取唯一连接器。

export type ConnectorCapabilityDomain = 'chat' | 'embedding' | 'rerank' | 'video' | 'audio' | 'image'

export type ConnectorProtocolFamily = 'openai' | 'anthropic' | 'gemini' | 'media'

export interface ConnectorCredentialField {
  key: string
  label: string
  inputType: 'text' | 'password'
  required: boolean
  sensitive: boolean
}

export interface ConnectorDefaultModel {
  model: string
  matchMode: 'exact' | 'prefix'
}

export interface ConnectorProtocolFace {
  code: string
  label: string
}

/** 五域上游协议（同协议多档案同值；chat 域响应不携带该键）。 */
export interface ConnectorDomainProtocol {
  code: string
  label: string
}

export interface ConnectorOption {
  /** `<driver>.<preset>`。 */
  connectorId: string
  displayName: string
  domains: ConnectorCapabilityDomain[]
  vendorCode: string
  driverCode: string
  /** 协议族单选维度（openai/anthropic/gemini/media），由 preset 协议面派生。 */
  protocolFamily: ConnectorProtocolFamily
  /** registry 连接预设 code；只作内部身份，不作为创建载荷输入。 */
  protocolProfileId: string
  /** 该连接器所属 preset 是其 vendor 的新建默认协议档案（每 vendor 恰一个 preset）。 */
  defaultProtocolProfile: boolean
  protocolSurfaceCode: string | null
  /** 账户创建可选的协议面：chat 域按 preset 面声明表，五域单元素域名面。 */
  protocolFaces: ConnectorProtocolFace[]
  /** 五域投影携带的上游协议；仅五域响应出现，chat 域响应不携带该键。 */
  domainProtocol?: ConnectorDomainProtocol
  credentialFields: ConnectorCredentialField[]
  defaultBaseUrl: string
  defaultSupportedModels: ConnectorDefaultModel[]
  /** chat 域可声明 endpoint mode 组合；五域恒为空数组。 */
  endpointModeCombos: string[]
}

export const connectorOptionsApi = {
  list: (domain: ConnectorCapabilityDomain) =>
    unwrap<ConnectorOption[]>(http.get('/accounts/connector-options', { params: { domain } }))
}
