import type { AccountDraftTestAccountPayload } from '@/api/client'
import type { AccountTestModelOption } from '@/api/domains/accounts'
import type { AccountListItem, AccountSupportedEndpointMode } from '@/types/domain'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { MODEL_TEST_ENDPOINT_MODES } from './accountCapabilityDomains'
import {
  accountProtocolFaceLabel,
  accountProtocolFamilyForFace,
  accountProtocolSelectionModes,
  accountTestProtocolHealthCheckMode
} from './accountProtocolFaces'
import { exactSupportedModelNames } from './accountSupportedModels'

type Mode = AccountSupportedEndpointMode
export const chatTestMock = import.meta.env?.DEV && import.meta.env.MODE === 'chat-accounts-mock'
export type ChatTestSelection = { model: string; mode: Mode; catalogOnly?: boolean }
export type ChatDraftTargets = ReturnType<typeof chatDraftTargets>

// 以账户声明为边界，目录只参与排序。自定义模型同样可以选择任一已声明的生成协议。
export function chatDraftTargets(
  draft: Pick<AccountDraftTestAccountPayload, 'protocols' | 'supportedModels'>,
  catalog: readonly AccountModelSelectOption[],
  previous?: ChatTestSelection
) {
  const models = exactSupportedModelNames(draft.supportedModels)
  const faces = new Map<Mode, string>()
  for (const face of draft.protocols ?? []) {
    const modes = accountProtocolSelectionModes([face]).filter(mode => MODEL_TEST_ENDPOINT_MODES.includes(mode))
    const first = accountTestProtocolHealthCheckMode(face)
    if (first && modes.includes(first)) faces.set(first, face)
    for (const mode of modes) faces.set(mode, face)
  }
  const modes = [...faces.keys()]
  const protocols = new Map(catalog.map(item => [item.value, item.supportedApiProtocols ?? []]))
  function recommended(model: string): Mode[] {
    const supported = protocols.get(model)
    if (!supported?.length) return []
    return modes.filter(mode => {
      if (mode.startsWith('interactions_')) return supported.includes('interactions')
      if (mode === 'generate_content_sse') return supported.includes('stream_generate_content')
      return supported.some(protocol => protocol === faces.get(mode))
    })
  }

  function option(model: string, label = model): AccountTestModelOption {
    const preferred = recommended(model)
    return { label, value: model, testEndpointModes: [...preferred, ...modes.filter(mode => !preferred.includes(mode))] }
  }

  const choices = models.map(model => option(model))
  // 目录补充项在本次表单中仍可测试。原来由表单提供的模型一旦移除，不复用旧选择。
  const keep = previous && faces.has(previous.mode)
    && (models.includes(previous.model) || (previous.catalogOnly && protocols.has(previous.model)))
  const model = keep ? previous.model : models.find(name => recommended(name).length) ?? models[0]
  const mode = keep ? previous.mode : choices.find(choice => choice.value === model)?.testEndpointModes[0]
  if (keep && !models.includes(model)) choices.push(option(model))
  return { choices, models, model, mode, faces, recommended, option }
}

// 本地列表夹具已带完整支持项和目录摘要，打开和搜索都不需要读取含凭据的编辑详情。
export function mockListChatTargets(account: AccountListItem & {
  supportedModels?: AccountDraftTestAccountPayload['supportedModels']
  mockTestCatalog?: AccountModelSelectOption[]
}) {
  const { supportedModels, protocols, mockTestCatalog } = account
  if (account.capabilityDomain !== 'chat' || account.rowType === 'family' || account.familyId
    || account.accessType !== 'owner' || !supportedModels || !mockTestCatalog) return
  const chat = chatDraftTargets({ supportedModels, protocols }, mockTestCatalog)
  const configured = new Set(chat.models)
  for (const { value, label } of mockTestCatalog) {
    if (!configured.has(value)) chat.choices.push(chat.option(value, label))
  }
  return chat
}

export function chatTestProtocolLabel(face: string, mode: Mode): string {
  const name = mode.startsWith('interactions_') ? 'Gemini Interactions' : accountProtocolFaceLabel({ code: face, label: face })
  return name + (mode.endsWith('_sse') ? '（流式）' : '（非流式）')
}

// 仅改这次请求的副本。通用中转跨族选择时不能携带原协议的连接预设。
export function chatTestDraftForFace(draft: AccountDraftTestAccountPayload, face: string): AccountDraftTestAccountPayload {
  const family = accountProtocolFamilyForFace(face)
  if (!family || !draft.protocols?.includes(face)) throw new Error('请选择账户支持的测试协议')
  const payload = {
    ...draft,
    protocolFace: face,
    testProtocol: face,
    protocolFamily: family,
    healthCheckEndpointMode: accountTestProtocolHealthCheckMode(face)
  }
  if (family !== draft.protocolFamily) delete payload.connectionPresetCode
  return payload
}
