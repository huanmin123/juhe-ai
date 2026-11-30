import type { AccountSummary, AccountUsageSummary } from '@/types/domain'
import {
  accountClientCompatibilityText,
  accountDisplayExpiresAt,
  accountDisplayName,
  accountLastUsedAt,
  asString,
  compareAccountConcurrency,
  compareAccountExpiresAt,
  compareAccountLastUsedAt,
  isAccountDisplayExpired,
  normalizeKeyword
} from '../../views/accounts/accountBasicFormatters'
import {
  accountDisplayName as facadeAccountDisplayName,
  accountProtocolFamilyText,
  isAuthorizedAccount
} from '../../views/accounts/accountFormatters'
import { accountMenuItems, canBatchEditAccount } from '../../views/accounts/accountRules'
import {
  accountClientCompatibilityCapabilities,
  canSelectClientCompatibility,
  defaultEndpointModesForAccount,
  effectiveAccountTestClientCompatibility,
  profileSupportsCodexResponsesChatBridge
} from '../../views/accounts/accountProviderCapabilities'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import {
  TEST_PROFILE_IDS,
  testProfileById,
  testProviderDefinitions
} from '../../views/accounts/__testkit__/providerFixtures'
import { GLM_GENERAL_OPENAI_V1_PROFILE_ID } from '../../shared/providerProtocol'

const providers = testProviderDefinitions()

const standardAccount = accountFixture({
  name: '标准账户',
  accountExpiresAt: '2026-06-17T00:00:00.000Z',
  lastUsedAt: '2026-06-15T00:00:00.000Z'
})
const authorizedAccount = accountFixture({
  accessType: 'authorized',
  name: '共享账户（授权 张三）',
  accountExpiresAt: '2026-06-20T00:00:00.000Z',
  authorizationExpiresAt: '2026-06-15T23:00:00.000Z',
  lastUsedAt: '2026-06-16T00:00:00.000Z'
})

assertEqual(accountProtocolFamilyText('openai'), 'OpenAI', 'OpenAI 协议族文案应固定')
assertEqual(accountProtocolFamilyText('anthropic'), 'Anthropic', 'Anthropic 协议族文案应固定')
assertEqual(accountProtocolFamilyText('gemini'), 'Gemini', 'Gemini 协议族文案应固定')
assertEqual(accountProtocolFamilyText('media'), '媒体', '媒体协议族文案应固定')
assertEqual(accountClientCompatibilityText('codex_responses'), 'Codex Responses', 'Codex 兼容文案应保持不变')
assertEqual(accountClientCompatibilityText('openai_standard'), 'OpenAI-compatible', 'OpenAI-compatible 兼容文案应保持不变')
assertEqual(accountClientCompatibilityText(), 'OpenAI-compatible', '空客户端兼容应按 OpenAI-compatible 展示')

assertEqual(asString('hello'), 'hello', '字符串值应原样返回')
assertEqual(asString(123), '', '非字符串值应返回空字符串')
assertEqual(normalizeKeyword('  AbC  '), 'AbC', '关键词应 trim 并保留大小写')
assertEqual(normalizeKeyword(null), '', '空关键词应归一为空字符串')

assertEqual(accountDisplayName(standardAccount), '标准账户', '普通账户显示名不应剥离授权后缀')
assertEqual(accountDisplayName(authorizedAccount), '共享账户', '授权账户显示名应剥离授权来源后缀')
assertEqual(accountDisplayName(accountFixture({ accessType: 'authorized', name: '（授权 张三）' })), '（授权 张三）', '授权账户显示名剥离为空时应回退原名')
assertEqual(accountDisplayExpiresAt(standardAccount), '2026-06-17T00:00:00.000Z', '普通账户应展示账户到期时间')
assertEqual(accountDisplayExpiresAt(authorizedAccount), '2026-06-15T23:00:00.000Z', '授权账户应优先展示授权到期时间')
assertEqual(accountLastUsedAt(authorizedAccount), '2026-06-16T00:00:00.000Z', '最后使用时间应直接读取账户字段')

const originalNow = Date.now
Date.now = () => Date.parse('2026-06-16T00:00:00.000Z')
try {
  assertEqual(isAccountDisplayExpired(authorizedAccount), true, '授权展示到期时间早于当前时间时应标记过期')
  assertEqual(isAccountDisplayExpired(standardAccount), false, '未来账户到期时间不应标记过期')
  assertEqual(isAccountDisplayExpired(accountFixture({ accountExpiresAt: 'bad-date' })), false, '非法到期时间不应标记过期')
} finally {
  Date.now = originalNow
}

assertTrue(compareAccountLastUsedAt(standardAccount, authorizedAccount) < 0, '最后使用时间排序应按时间戳升序')
assertTrue(compareAccountExpiresAt(authorizedAccount, standardAccount) < 0, '展示到期时间排序应按授权优先后的时间戳升序')
assertTrue(compareAccountConcurrency(
  accountFixture({ name: '乙', concurrencyLimit: 1, currentConcurrency: 1 }),
  accountFixture({ name: '甲', concurrencyLimit: 2, currentConcurrency: 0 })
) < 0, '并发排序应优先按并发上限升序')
assertTrue(compareAccountConcurrency(
  accountFixture({ name: '乙', concurrencyLimit: 1, currentConcurrency: 0 }),
  accountFixture({ name: '甲', concurrencyLimit: 1, currentConcurrency: 1 })
) < 0, '并发排序应其次按当前并发升序')

assertEqual(facadeAccountDisplayName(authorizedAccount), accountDisplayName(authorizedAccount), 'accountFormatters 门面应继续导出相同显示名行为')
assertEqual(isAuthorizedAccount(authorizedAccount), true, '授权账户谓词应继续由 accountFormatters 导出')
assertEqual(isAuthorizedAccount(standardAccount), false, '普通账户谓词应继续由 accountFormatters 导出')

const apiKeyAccount = accountFixture({ protocolFamily: 'openai' })
const menuKeys = accountMenuItems(apiKeyAccount).map((item) => item.key)
assertFalse(menuKeys.includes('refresh-oauth-token'), 'API Key 账户菜单不应再包含刷新 OAuth 令牌')
assertFalse(menuKeys.includes('reauthorize-oauth'), 'API Key 账户菜单不应再包含重新授权')
assertEqual(canBatchEditAccount(apiKeyAccount), true, '自有 API Key 账户应允许批量编辑')

assertEqual(accountClientCompatibilityCapabilities(accountFixture({ providerCode: 'xai', protocolFamily: 'openai', supportedEndpointModes: ['responses_json', 'responses_sse'] })).join(','), 'openai_standard,codex_responses', 'xAI OpenAI 协议账户应支持 OpenAI-compatible 与 Codex Responses 客户端兼容')
assertEqual(effectiveAccountTestClientCompatibility(accountFixture({ providerCode: 'xai', protocolFamily: 'openai' }), 'account_default'), 'openai_standard', 'xAI 测试请求应保持 OpenAI-compatible')
assertEqual(defaultEndpointModesForAccount({ profile: testProfileById(TEST_PROFILE_IDS.xai) }).join(','), 'chat_json,chat_sse,responses_json,responses_sse', 'xAI 投影默认集应包含 Chat 与 Responses')
assertEqual(
  accountClientCompatibilityCapabilities(accountFixture({ providerCode: 'anthropic', protocolFamily: 'anthropic', protocolCode: 'anthropic', protocolVersion: 'v1' })).join(','),
  'anthropic_native,claude_code',
  'Anthropic 协议账户只应展示 Anthropic 原生与 Claude Code 客户端兼容'
)
assertEqual(
  defaultEndpointModesForAccount({ profile: testProfileById(TEST_PROFILE_IDS.anthropic) }).join(','),
  'messages_json,messages_sse,message_token_counting',
  'Anthropic 默认应保留 Messages JSON/Streaming 和 count_tokens 能力'
)

const deepSeekBridgeProfile = {
  ...testProfileById(TEST_PROFILE_IDS.deepseekOpenAI),
  clientCompatibility: 'codex_responses' as const
}
assertEqual(profileSupportsCodexResponsesChatBridge(deepSeekBridgeProfile), true, '前端应识别 DeepSeek 支持 Codex Responses 到 Chat SSE 桥接')
assertEqual(canSelectClientCompatibility(deepSeekBridgeProfile), true, 'DeepSeek API Key 应允许选择 Codex Responses 客户端兼容')
assertEqual(
  accountClientCompatibilityCapabilities(deepSeekBridgeProfile).join(','),
  'openai_standard,codex_responses',
  'DeepSeek bridge 账号应同时展示 OpenAI-compatible 与 Codex Responses 客户端兼容能力'
)
assertEqual(
  defaultEndpointModesForAccount({
    profile: deepSeekBridgeProfile,
    clientCompatibility: 'codex_responses'
  }).join(','),
  'chat_json,chat_sse,responses_json,responses_sse',
  'DeepSeek Codex bridge 账号默认集应取自投影的 chat 可声明集（Chat Completions + Responses）'
)
assertEqual(
  profileSupportsCodexResponsesChatBridge({
    ...deepSeekBridgeProfile,
    id: GLM_GENERAL_OPENAI_V1_PROFILE_ID,
    providerCode: 'glm'
  }),
  true,
  'GLM 通用 OpenAI Chat 档案应支持显式 Responses 到 Chat bridge'
)
assertEqual(
  defaultAccountForm('glm', '', providers).providerProtocolProfileId,
  'glm_coding_openai_v1',
  'P5c2：GLM 默认档案取 registry 默认标记（coding OpenAI 档），不是字典序第一的 Anthropic 档'
)

console.log('账户基础 formatter 回归通过：协议族文案、授权展示、到期优先级、排序、客户端兼容门与默认档案均符合预期')

function accountFixture(overrides: Partial<AccountSummary> = {}): AccountSummary {
  return {
    id: 'account_basic_formatter_regression',
    providerCode: 'gpt',
    protocolCode: 'openai',
    protocolVersion: 'v1',
    protocolFamily: 'openai',
    name: '基础 formatter 回归账户',
    credentials: {},
    status: 'active',
    concurrencyLimit: 1,
    rpmLimit: 0,
    currentConcurrency: 0,
    priority: 0,
    superPriorityEnabled: false,
    fallbackEnabled: false,
    clientCompatibility: 'openai_standard',
    schedulable: true,
    todayUsage: emptyUsage(),
    usage: emptyUsage(),
    ...overrides
  }
}

function emptyUsage(): AccountUsageSummary {
  return {
    requestCount: 0,
    inputTokens: 0,
    outputTokens: 0,
    cacheReadTokens: 0,
    cacheReadCost: 0,
    cacheWriteTokens: 0,
    cacheWrite1hTokens: 0,
    cacheWriteCost: 0,
    thinkingTokens: 0,
    inputImageTokens: 0,
    outputImageTokens: 0,
    totalTokens: 0,
    totalCost: 0
  }
}

function assertEqual<T>(actual: T, expected: T, message: string): void {
  if (actual !== expected) {
    throw new Error(`${message}，期望 ${String(expected)}，实际 ${String(actual)}`)
  }
}

function assertTrue(value: boolean, message: string): void {
  if (!value) {
    throw new Error(message)
  }
}

function assertFalse(value: boolean, message: string): void {
  if (value) {
    throw new Error(message)
  }
}
