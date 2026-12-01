import type { AccountClientCompatibility, AccountHealthCheckEndpointMode, AccountSupportedEndpointMode, ProviderDefinition, ProviderProtocolProfileDefinition } from '@/types/domain'
import {
  type AccountProviderProfileLike,
  allAccountEndpointModes,
  accountProviderProtocolKind,
  defaultEndpointModesForAccount
} from './accountProviderCapabilities'
import { accountRestrictModesToProtocolFace } from './accountProtocolFaces'

export type AccountEndpointModeLabelContext = AccountProviderProfileLike | ProviderProtocolProfileDefinition | ProviderDefinition | undefined
export type AccountTestEndpointModeSource = AccountProviderProfileLike & {
  credentials?: Record<string, unknown>
  healthCheckEndpointMode?: AccountHealthCheckEndpointMode
  protocolFace?: string
  capabilityDomain?: string
}
export type AccountTestEndpointModeDraftSource = {
  providerCode?: string
  providerProtocolProfileId?: string
  protocolCode?: string
  protocolVersion?: string
  credentials?: Record<string, unknown>
  clientCompatibility?: AccountClientCompatibility
  healthCheckEndpointMode?: AccountHealthCheckEndpointMode
  protocolFace?: string
  capabilityDomain?: string
}

export const accountEndpointModeOptions: Array<{ label: string; value: AccountSupportedEndpointMode }> = [
  { label: 'Images API', value: 'images_json' },
  { label: 'Audio Speech (TTS)', value: 'audio_speech' },
  { label: 'Audio Transcription (JSON)', value: 'audio_transcription_json' },
  { label: 'Videos API (Create)', value: 'video_create' },
  { label: 'Videos API (Get)', value: 'video_get' },
  { label: 'Videos API (Content)', value: 'video_content' },
  { label: 'Videos API (Cancel)', value: 'video_cancel' },
  { label: 'Audio Jobs API (Create)', value: 'audio_job_create' },
  { label: 'Audio Jobs API (Get)', value: 'audio_job_get' },
  { label: 'Audio Jobs API (Content)', value: 'audio_job_content' },
  { label: 'Audio Jobs API (Cancel)', value: 'audio_job_cancel' },
  { label: 'Realtime Sessions (WebSocket)', value: 'realtime_session' },
  { label: 'Chat Completions (JSON)', value: 'chat_json' },
  { label: 'Chat Completions (Streaming)', value: 'chat_sse' },
  { label: 'Responses API (JSON)', value: 'responses_json' },
  { label: 'Responses API (Streaming)', value: 'responses_sse' },
  { label: 'Messages API (JSON)', value: 'messages_json' },
  { label: 'Messages API (Streaming)', value: 'messages_sse' },
  { label: 'Count tokens', value: 'message_token_counting' },
  { label: 'generateContent (JSON)', value: 'generate_content_json' },
  { label: 'streamGenerateContent (SSE)', value: 'generate_content_sse' },
  { label: 'countTokens', value: 'count_tokens' },
  { label: 'embedContent', value: 'embed_content' },
  { label: 'Embeddings API', value: 'embeddings_json' },
  { label: 'Rerank API', value: 'rerank_json' },
  { label: 'Interactions API (JSON)', value: 'interactions_json' },
  { label: 'Interactions API (SSE)', value: 'interactions_sse' }
]

export function defaultAccountEndpointModes(
  providerCode: string,
  clientCompatibility?: AccountClientCompatibility,
  context: {
    provider?: ProviderDefinition
    protocolProfile?: ProviderProtocolProfileDefinition | AccountProviderProfileLike
  } = {}
): AccountSupportedEndpointMode[] {
  // P5c2：档案/供应商缺失时不再回落本地供应商表——投影未就绪（页面错误态）
  // 时默认集为空，由创建/编辑门禁拦截。
  const provider = context.provider
  const protocolProfile = context.protocolProfile
    ?? provider?.protocolProfiles.find((item) => item.id === provider.defaultProtocolProfileId)
    ?? provider?.protocolProfiles.find((item) => item.enabled)
    ?? provider?.protocolProfiles[0]
  return defaultEndpointModesForAccount({
    provider,
    profile: protocolProfile ?? provider,
    clientCompatibility
  })
}

export function normalizeAccountEndpointModes(
  value: unknown,
  fallback: AccountSupportedEndpointMode[]
): AccountSupportedEndpointMode[] {
  if (!Array.isArray(value)) return [...fallback]
  const allowed = new Set<AccountSupportedEndpointMode>(allAccountEndpointModes)
  const output: AccountSupportedEndpointMode[] = []
  const seen = new Set<AccountSupportedEndpointMode>()
  for (const item of value) {
    if (!allowed.has(item) || seen.has(item)) continue
    seen.add(item)
    output.push(item)
  }
  return output.length ? output : [...fallback]
}

export function endpointModesEqual(left: AccountSupportedEndpointMode[], right: AccountSupportedEndpointMode[]): boolean {
  return stableEndpointModeKey(left) === stableEndpointModeKey(right)
}

export function accountEndpointModeText(value: unknown, context?: AccountEndpointModeLabelContext): string {
  const modes = normalizeAccountEndpointModes(value, [])
  if (!modes.length) return '-'
  return modes.map((mode) => accountEndpointModeLabel(mode, context)).join('、')
}

export function accountEndpointModeOptionsForProfile(context?: AccountEndpointModeLabelContext): Array<{ label: string; value: AccountSupportedEndpointMode }> {
  return accountEndpointModeOptions.map((option) => ({
    ...option,
    label: accountEndpointModeLabel(option.value, context)
  }))
}

// 协议名固定为全名（Chat Completions / Messages / generateContent …），不再按供应商
// 改写（2026-12-01 裁决：名称不应该是 chat 之类的简称或中文别名）。context 仅为
// 调用方签名兼容保留，不参与文案。
const CHAT_COMPLETIONS_NAME = 'Chat Completions'

export function accountEndpointModeLabel(mode: AccountSupportedEndpointMode, _context?: AccountEndpointModeLabelContext): string {
  switch (mode) {
    case 'images_json':
      return 'Images API'
    case 'audio_speech':
      return 'Audio Speech (TTS)'
    case 'audio_transcription_json':
      return 'Audio Transcription (JSON)'
    case 'video_create':
      return 'Videos API (Create)'
    case 'video_get':
      return 'Videos API (Get)'
    case 'video_content':
      return 'Videos API (Content)'
    case 'video_cancel':
      return 'Videos API (Cancel)'
    case 'audio_job_create':
      return 'Audio Jobs API (Create)'
    case 'audio_job_get':
      return 'Audio Jobs API (Get)'
    case 'audio_job_content':
      return 'Audio Jobs API (Content)'
    case 'audio_job_cancel':
      return 'Audio Jobs API (Cancel)'
    case 'realtime_session':
      return 'Realtime Sessions (WebSocket)'
    case 'chat_json':
      return `${CHAT_COMPLETIONS_NAME} (JSON)`
    case 'chat_sse':
      return `${CHAT_COMPLETIONS_NAME} (Streaming)`
    case 'messages_json':
      return 'Messages API (JSON)'
    case 'messages_sse':
      return 'Messages API (Streaming)'
    case 'message_token_counting':
      return 'Count tokens'
    case 'generate_content_json':
      return 'generateContent (JSON)'
    case 'generate_content_sse':
      return 'streamGenerateContent (SSE)'
    case 'count_tokens':
      return 'countTokens'
    case 'embed_content':
      return 'embedContent'
    case 'embeddings_json':
      return 'Embeddings API'
    case 'rerank_json':
      return 'Rerank API'
    case 'interactions_json':
      return 'Interactions API (JSON)'
    case 'interactions_sse':
      return 'Interactions API (SSE)'
    default:
      return accountEndpointModeOptions.find((item) => item.value === mode)?.label ?? mode
  }
}

export function accountTestEndpointModesForAccount(
  account?: AccountTestEndpointModeSource,
  draftAccount?: AccountTestEndpointModeDraftSource
): AccountSupportedEndpointMode[] {
  if (!account && !draftAccount) return []
  const source = {
    ...(account ?? {}),
    ...(draftAccount ?? {}),
    credentials: draftAccount?.credentials ?? account?.credentials
  }
  const ordered = accountTestEndpointModeOrder(source)
  const fallback = defaultAccountEndpointModes(
    source.providerCode ?? source.code ?? '',
    source.clientCompatibility,
    { protocolProfile: source }
  )
  // P5c2：列表行/详情行不携带 connector-options 投影的 connectorUsage，默认集
  // 可能为空；此时测试形态候选退化为协议面顺序词表（本文件既有的协议口径，
  // 无供应商分支）。真实账户凭据通常带 supported_endpoint_modes，走上一分支。
  const supportedModes = normalizeAccountEndpointModes(
    source.credentials?.supported_endpoint_modes,
    fallback.length ? fallback : ordered
  )
  const supportedSet = new Set(supportedModes)
  const modes = prioritizeAccountTestEndpointModes(
    ordered.filter((mode) => supportedSet.has(mode)),
    source.healthCheckEndpointMode
  )
  // 单协议（2026-12-01）：账户/草稿带协议时，测试形态只在所选协议的能力集内。
  // 新建草稿的凭据没有 supported_endpoint_modes，档案默认词表会带出同档案其他
  // 协议的形态（如 Responses 草稿列出 Chat Completions）；已保存账户的凭据影子
  // 已等于该协议能力集，收窄是幂等的。五域不收窄（面 = 域名，没有 chat 面词表）。
  return accountRestrictModesToProtocolFace(modes, source)
}

export function accountTestEndpointModesForModel(
  account: AccountTestEndpointModeSource,
  draftAccount?: AccountTestEndpointModeDraftSource,
  capabilities?: { supportedApiProtocols?: readonly string[] }
): AccountSupportedEndpointMode[] {
  const source = { ...account, ...(draftAccount ?? {}) }
  const accountModes = accountTestEndpointModesForAccount(account, draftAccount)
  const protocols = capabilities?.supportedApiProtocols ?? []
  if (!protocols.length) return accountModes
  const output = accountModes.filter((mode) => protocols.includes(testEndpointModeProtocol(mode)))
  if (
    protocols.includes('images')
    && accountProviderProtocolKind(source) === 'openai_v1'
  ) {
    output.push('images_json')
  }
  return [...new Set(output)]
}

// testEndpointModeProtocol 只覆盖人工测试框架已实现的对话/图像请求形态。
// embeddings_json / rerank_json 暂无手工测试请求模板（后端
// AccountTestEndpointModeOrder 同样不产出），不在映射层伪造可测性。
function testEndpointModeProtocol(mode: AccountSupportedEndpointMode): string {
  if (mode === 'chat_json' || mode === 'chat_sse') return 'chat_completions'
  if (mode === 'responses_json' || mode === 'responses_sse') return 'responses'
  if (mode === 'messages_json' || mode === 'messages_sse') return 'messages'
  if (mode === 'generate_content_json') return 'generate_content'
  if (mode === 'generate_content_sse') return 'stream_generate_content'
  if (mode === 'interactions_json' || mode === 'interactions_sse') return 'interactions'
  return mode === 'images_json' ? 'images' : mode
}

export function prioritizeAccountTestEndpointModes(
  modes: readonly AccountSupportedEndpointMode[],
  healthCheckMode?: AccountHealthCheckEndpointMode
): AccountSupportedEndpointMode[] {
  const normalized = [...new Set(modes)]
  if (!healthCheckMode) return normalized
  return normalized.includes(healthCheckMode)
    ? [healthCheckMode, ...normalized.filter((mode) => mode !== healthCheckMode)]
    : normalized
}

export function defaultAccountTestEndpointModeForSelection(
  selection?: AccountTestEndpointModeSource | AccountTestEndpointModeSource[],
  draftAccount?: AccountTestEndpointModeDraftSource
): AccountSupportedEndpointMode | undefined {
  const accounts = Array.isArray(selection) ? selection : selection ? [selection] : []
  if (!accounts.length) return undefined
  const firstModes = accountTestEndpointModesForAccount(accounts[0], draftAccount)
  if (accounts.length === 1) return firstModes[0]
  const shared = accounts.slice(1).reduce((current, account) => {
    const modes = new Set(accountTestEndpointModesForAccount(account))
    return current.filter((mode) => modes.has(mode))
  }, firstModes)
  return shared[0]
}

// accountTestEndpointModeOrder 与后端 accounts/accountstest.AccountTestEndpointModeOrder
// 同序：流式优先（2026-10-19 定案），同一协议内 _sse 恒在 _json 之前。
export function accountTestEndpointModeOrder(account?: AccountProviderProfileLike): AccountSupportedEndpointMode[] {
  const protocolKind = accountProviderProtocolKind(account)
  if (protocolKind === 'anthropic_v1') return ['messages_sse', 'messages_json']
  if (protocolKind === 'gemini_v1beta') return ['interactions_sse', 'generate_content_sse', 'interactions_json', 'generate_content_json']
  return ['chat_sse', 'responses_sse', 'chat_json', 'responses_json']
}

function stableEndpointModeKey(value: AccountSupportedEndpointMode[]): string {
  return [...new Set(value)].sort().join('\n')
}
