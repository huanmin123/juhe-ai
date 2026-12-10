import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

import { AxiosError, type AxiosAdapter } from 'axios'

import { accountsApi, myAccountsApi } from '../../api/domains/accounts'
import { http } from '../../api/http'
import { testProviderDefinitions } from '../../views/accounts/__testkit__/providerFixtures'
import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import { buildAccountSavePayload } from '../../views/accounts/accountSavePayload'
import {
  ACCOUNT_API_KEY_BATCH_CREATE_LIMIT,
  batchAccountPreviewNames,
  describeAccountBatchCreateError,
  extractApiKeysFromText
} from '../../views/accounts/apiKeyPaste'

// ---- 粘贴识别泛化（多 key 退役设计 §5.1）：多行 / 逗号 / 分号 / 空白切分 → trim → 去重 → 保序 ----

const keyA = 'sk-aaa111bbb222ccc333'
const keyB = 'sk-bbb444ccc555ddd666'
const keyC = 'ccc777ddd888eee999000'
assert.deepEqual(
  extractApiKeysFromText(`  ${keyA}\n${keyB}\r\n${keyC}  `),
  [keyA, keyB, keyC],
  '多行粘贴必须按行识别并保持出现顺序'
)
assert.deepEqual(
  extractApiKeysFromText(`${keyA}, ${keyB}；${keyC}，${keyA}`),
  [keyA, keyB, keyC],
  '逗号 / 中文逗号 / 分号分隔必须切分且重复 Key 去重保序'
)
assert.deepEqual(
  extractApiKeysFromText(`1. ${keyA}。\n2) "${keyB}"，\n3. [${keyC}]`),
  [keyA, keyB, keyC],
  '编号列表、中文尾标点与引号/括号包裹必须在识别时清洗掉'
)
assert.deepEqual(
  extractApiKeysFromText(`${keyA}\n\ntodo 明天重试 up 123`),
  [keyA],
  '非 Key 杂讯片段（过短、纯文字）不得混入识别结果'
)
assert.deepEqual(extractApiKeysFromText('sk-short'), ['sk-short'], 'sk- 前缀片段即便长度不足也必须收录（增强规则）')
assert.deepEqual(extractApiKeysFromText('   \n\t'), [], '空白粘贴不得产生任何识别结果')
assert.deepEqual(extractApiKeysFromText(keyC), [keyC], '单行单个 Key 的识别结果必须等于该 Key（单 key 行为等价）')
assert.equal(ACCOUNT_API_KEY_BATCH_CREATE_LIMIT, 20, '批量创建单批上限 = 20（2026-12-10 用户裁决）')

// ---- 编号名预览（设计 §6）：`<基础名>-1 … <基础名>-N`，跟随名称输入实时生成 ----

assert.deepEqual(batchAccountPreviewNames('GPT 池', 3), ['GPT 池-1', 'GPT 池-2', 'GPT 池-3'], '预览名必须按「基础名-N」编号')
assert.deepEqual(batchAccountPreviewNames('  GPT 池  ', 1), ['GPT 池-1'], '预览名基础名必须 trim')
assert.equal(batchAccountPreviewNames('GPT 池', 0).length, 0, '无可识别 Key 时不得生成预览名')
const longBaseName = '长'.repeat(128)
assert.deepEqual(
  batchAccountPreviewNames(longBaseName, 2),
  [`${'长'.repeat(126)}-1`, `${'长'.repeat(126)}-2`],
  '编号后超长的基础名必须按名称长度上限截断后再编号'
)

// ---- 提交契约（设计 §6）：POST /accounts/batch = 创建载荷 + apiKeys；响应 = N 个账户摘要 ----

interface CapturedRequest {
  method: string
  url: string
  data: unknown
  params: unknown
}

const capturedRequests: CapturedRequest[] = []
const originalAdapter = http.defaults.adapter

const providers = testProviderDefinitions()
const batchForm = defaultAccountForm('gpt', 'openai', providers)
batchForm.name = 'GPT 池'
batchForm.groupId = 'grp-batch'
batchForm.apiKey = `${keyA}\n${keyB}`
batchForm.baseUrl = 'https://api.openai.com/v1'
batchForm.supportedModels = [{ model: 'gpt-5.4-mini', matchMode: 'exact' }]
batchForm.healthCheckModel = 'gpt-5.4-mini'
const batchPayload = buildAccountSavePayload({
  accounts: [],
  form: batchForm,
  errorPolicyRules: [],
  responseInspectionRules: []
})

const successAdapter: AxiosAdapter = async (config) => {
  capturedRequests.push({
    method: String(config.method ?? '').toUpperCase(),
    url: String(config.url ?? ''),
    data: config.data,
    params: config.params
  })
  return {
    data: {
      data: {
        accounts: [
          { id: 'acc-batch-1', name: 'GPT 池-1' },
          { id: 'acc-batch-2', name: 'GPT 池-2' }
        ]
      }
    },
    status: 200,
    statusText: 'OK',
    headers: {},
    config
  }
}

try {
  http.defaults.adapter = successAdapter
  const created = await accountsApi.createBatch({
    ...batchPayload,
    apiKeys: [keyA, keyB]
  })
  assert.deepEqual(created.accounts, [
    { id: 'acc-batch-1', name: 'GPT 池-1' },
    { id: 'acc-batch-2', name: 'GPT 池-2' }
  ], '批量创建响应（201 信封 data 内键 accounts）必须返回 N 个账户摘要（id/name）')
} finally {
  http.defaults.adapter = originalAdapter
}

assert.equal(capturedRequests.length, 1, '批量创建必须恰好发出一次请求')
assert.equal(capturedRequests[0]?.method, 'POST', '批量创建必须使用 POST')
assert.equal(capturedRequests[0]?.url, '/accounts/batch', '批量创建必须提交到 /accounts/batch')
const sentBody = JSON.parse(String(capturedRequests[0]?.data ?? '{}')) as {
  name?: string
  credentials?: { api_key?: string }
  apiKeys?: string[]
}
assert.equal(sentBody.name, 'GPT 池', '批量创建请求必须携带账户基础名（编号命名由服务端执行）')
// E2E 缺陷 F2 修复后的契约：credentials.api_key 必须是解析后的第一把 Key，
// 粘贴原文（多行拼接）不得进凭据——否则服务端与 apiKeys 合并去重会多出一个
// 以原文为 Key 的无效账户（2026-12-10 dev E2E 实测 3 key 建 4 账户）。
assert.equal(sentBody.credentials?.api_key, keyA, '批量创建请求凭据必须携带解析后的第一把 Key（不得携带粘贴原文），不得出现 api_keys 池键')
assert.equal('api_key_strategy' in (sentBody.credentials ?? {}), false, '批量创建请求凭据不得携带池策略')
assert.deepEqual(sentBody.apiKeys, [keyA, keyB], '批量创建请求必须携带待创建 Key 清单 apiKeys')

// 公开面 my-accounts 不提供批量创建（设计 §3 非目标）。
assert.equal('createBatch' in myAccountsApi, false, '公开面 my-accounts 不得提供批量创建入口')
const accountsApiSource = readFileSync(fileURLToPath(new URL('../../api/domains/accounts.ts', import.meta.url)), 'utf8')
assert.doesNotMatch(accountsApiSource, /my-accounts\/batch(?![\w-])/, '账户 API 不得为公开面暴露批量创建路径（既有 my-accounts/batch-edit-context、batch-update 不受影响）')
assert.equal((accountsApiSource.match(/\/accounts\/batch(?![\w-])/g) ?? []).length, 1, '批量创建路径只能定义一处（既有 batch-edit-context、batch-update 不受影响）')

// ---- 入口约束与错误呈现（设计 §6）：仅管理面新建、非克隆；整批 400 结构化错误逐条呈现 ----

const saveFlowSource = readFileSync(fileURLToPath(new URL('../../views/accounts/useAccountEditSaveFlow.ts', import.meta.url)), 'utf8')
const batchEntrySource = saveFlowSource.slice(
  saveFlowSource.indexOf('const batchApiKeys'),
  saveFlowSource.indexOf('const advancedDetail')
)
assert.match(
  batchEntrySource,
  /!options\.editingId\.value\s*&&\s*batchApiKeys\.length >= 2\s*&&\s*options\.isManagementView\.value\s*&&\s*!options\.cloningSourceId\?\.value/,
  '批量创建入口 = 管理面新建（非编辑、非克隆）'
)
assert.match(
  saveFlowSource,
  /api\.accounts\.createBatch\(\s*\{\s*\.\.\.payload,\s*apiKeys:\s*batchApiKeys\s*\}/,
  '批量创建提交必须是创建载荷 + apiKeys'
)
assert.match(saveFlowSource, /saveCreatedAccountLockConfigs\(created\.accounts\.map\(\(item\) => item\.id\)\)/, '批量创建成功后锁死配置链必须覆盖全部新建账户')
assert.match(saveFlowSource, /describeAccountBatchCreateError\(error\)/, '批量创建失败必须优先尝试结构化错误呈现')

function structuredBatchError(data: unknown): AxiosError {
  return new AxiosError(
    'Request failed with status code 400',
    AxiosError.ERR_BAD_REQUEST,
    {} as never,
    undefined,
    { data, status: 400, statusText: 'Bad Request', headers: {}, config: {} as never }
  )
}

const nameConflictText = describeAccountBatchCreateError(structuredBatchError({
  code: 'account_batch_name_conflict',
  conflictNames: ['GPT 池-1', 'GPT 池-2']
}))
assert.match(nameConflictText ?? '', /以下账户名称已存在/, '重名错误必须给出可读标题')
assert.match(nameConflictText ?? '', /· GPT 池-1[\s\S]*· GPT 池-2/, '重名错误必须列出全部冲突名')

const keyInvalidText = describeAccountBatchCreateError(structuredBatchError({
  code: 'account_batch_key_invalid',
  keyErrors: [
    { index: 0, message: 'Key 格式不合法' },
    { index: 2 }
  ]
}))
assert.match(keyInvalidText ?? '', /以下 API Key 校验未通过/, 'Key 校验错误必须给出可读标题')
assert.match(keyInvalidText ?? '', /· 第 1 把 Key：Key 格式不合法/, 'Key 校验错误必须逐条携带序号与原因')
assert.match(keyInvalidText ?? '', /· 第 3 把 Key：Key 校验失败/, '缺失原因的 Key 校验条目必须回落通用文案并保留原始序号')

assert.equal(describeAccountBatchCreateError(new Error('普通错误')), undefined, '非 axios 错误必须回落通用错误文案')
assert.equal(describeAccountBatchCreateError(undefined), undefined, '空错误必须回落通用错误文案')
assert.equal(
  describeAccountBatchCreateError(new AxiosError('网络中断', AxiosError.ERR_NETWORK)),
  undefined,
  '无响应体的 axios 错误必须回落通用错误文案'
)
assert.equal(
  describeAccountBatchCreateError(structuredBatchError({ code: 'account_batch_name_conflict', conflictNames: [] })),
  undefined,
  '无冲突名清单的重名错误必须回落通用错误文案'
)

console.log('账户批量创建回归通过：粘贴识别泛化、编号名预览、/accounts/batch 提交契约与结构化错误呈现均符合多 key 退役设计 §5.1/§6')
