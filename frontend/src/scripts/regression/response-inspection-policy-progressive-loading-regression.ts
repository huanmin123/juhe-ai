import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import type {
  ResponseInspectionPolicyDetail,
  ResponseInspectionPolicyListResult
} from '@/types/domain'
import { createResponseInspectionPolicyLoadCoordinator } from '@/views/response-inspection-policies/responseInspectionPolicyLoadCoordinator'
import {
  buildResponseInspectionPolicyPatch,
  hasResponseInspectionPolicyChanges,
  responseInspectionPolicyPayloadFromDetail
} from '@/views/response-inspection-policies/responseInspectionPolicyMutation'

const emptyList: ResponseInspectionPolicyListResult = { defaultRules: [], policies: [] }

await verifyRequestMatrix()
await verifyListRaceIsolation()
await verifyModalIntentAndDetailRaceIsolation()
verifyFieldLevelMutationPayloads()
verifyViewUsesCoordinator()

console.log('响应检查策略前端渐进加载回归通过：请求矩阵、按需详情、协议变更和竞态隔离均符合预期')

async function verifyRequestMatrix(): Promise<void> {
  const calls = { list: 0, detail: [] as string[] }
  const coordinator = createResponseInspectionPolicyLoadCoordinator({
    list: async () => {
      calls.list += 1
      return emptyList
    },
    detail: async (id) => {
      calls.detail.push(id)
      return detail(id)
    }
  })

  assert.deepEqual(calls, { list: 0, detail: [] }, '创建页面协调器时不得预取任何资源')
  await coordinator.loadList()
  assert.deepEqual(calls, { list: 1, detail: [] }, '首屏只能请求一次 overview 列表')

  const viewIntent = coordinator.beginModalIntent('policy_view')
  assert.equal((await coordinator.loadDetail(viewIntent, 'policy_view'))?.id, 'policy_view')
  assert.deepEqual(calls, { list: 1, detail: ['policy_view'] }, '查看只能按需请求 detail，不得请求 provider options')

  coordinator.beginModalIntent()
  assert.deepEqual(calls, { list: 1, detail: ['policy_view'] }, '打开创建弹窗不得请求 provider options')

  coordinator.dispose()

  const editCalls = { list: 0, detail: 0 }
  const editCoordinator = createResponseInspectionPolicyLoadCoordinator({
    list: async () => {
      editCalls.list += 1
      return emptyList
    },
    detail: async (id) => {
      editCalls.detail += 1
      return detail(id)
    }
  })
  const editIntent = editCoordinator.beginModalIntent('policy_edit')
  const editDetail = await editCoordinator.loadDetail(editIntent, 'policy_edit')
  assert.equal(editDetail?.id, 'policy_edit')
  assert.deepEqual(editCalls, { list: 0, detail: 1 }, '打开编辑弹窗只能请求 detail，不得预取 provider options')
  editCoordinator.dispose()
}

async function verifyListRaceIsolation(): Promise<void> {
  const requests: Array<Deferred<ResponseInspectionPolicyListResult>> = []
  const signals: AbortSignal[] = []
  const coordinator = createResponseInspectionPolicyLoadCoordinator({
    list: async (signal) => {
      signals.push(signal)
      const request = deferred<ResponseInspectionPolicyListResult>()
      requests.push(request)
      return request.promise
    },
    detail: async (id) => detail(id)
  })

  const oldRequest = coordinator.loadList()
  const newRequest = coordinator.loadList()
  assert.equal(signals[0]?.aborted, true, '新 overview 请求必须中止旧请求')
  requests[1]?.resolve({ defaultRules: [], policies: [overview('new')] })
  assert.equal((await newRequest)?.policies[0]?.id, 'new')
  requests[0]?.resolve({ defaultRules: [], policies: [overview('old')] })
  assert.equal(await oldRequest, undefined, '迟到 overview 响应不得返回给页面覆盖新列表')
  coordinator.dispose()
}

async function verifyModalIntentAndDetailRaceIsolation(): Promise<void> {
  const requests = new Map<string, Deferred<ResponseInspectionPolicyDetail>>()
  const signals = new Map<string, AbortSignal>()
  const coordinator = createResponseInspectionPolicyLoadCoordinator({
    list: async () => emptyList,
    detail: async (id, signal) => {
      signals.set(id, signal)
      const request = deferred<ResponseInspectionPolicyDetail>()
      requests.set(id, request)
      return request.promise
    }
  })

  const alphaIntent = coordinator.beginModalIntent('alpha')
  const alphaRequest = coordinator.loadDetail(alphaIntent, 'alpha')
  const betaIntent = coordinator.beginModalIntent('beta')
  const betaRequest = coordinator.loadDetail(betaIntent, 'beta')
  assert.equal(signals.get('alpha')?.aborted, true, '切换查看目标必须中止旧 detail 请求')
  requests.get('beta')?.resolve(detail('beta'))
  assert.equal((await betaRequest)?.id, 'beta')
  requests.get('alpha')?.resolve(detail('alpha'))
  assert.equal(await alphaRequest, undefined, '旧目标 detail 迟到后不得覆盖当前弹窗')

  const closeIntent = coordinator.beginModalIntent('close-me')
  const closeRequest = coordinator.loadDetail(closeIntent, 'close-me')
  coordinator.cancelModalIntent()
  assert.equal(signals.get('close-me')?.aborted, true, '关闭弹窗必须中止 detail 请求')
  requests.get('close-me')?.resolve(detail('close-me'))
  assert.equal(await closeRequest, undefined, '弹窗关闭后的 detail 迟到响应必须丢弃')
  coordinator.dispose()
}

function verifyFieldLevelMutationPayloads(): void {
  const baseline = responseInspectionPolicyPayloadFromDetail(detail('mutation'))
  assert.deepEqual(buildResponseInspectionPolicyPatch(baseline, structuredClone(baseline)), {}, '同值表单必须生成空 patch')
  assert.equal(hasResponseInspectionPolicyChanges({}), false, '空 patch 必须被识别为 no-op')
  assert.deepEqual(
    buildResponseInspectionPolicyPatch(baseline, { ...structuredClone(baseline), priority: 9 }),
    { priority: 9 },
    '单字段修改只能提交目标字段'
  )
  assert.deepEqual(
    buildResponseInspectionPolicyPatch(baseline, { ...structuredClone(baseline), notes: undefined }),
    { notes: null },
    '清空备注必须显式提交 null'
  )
  assert.deepEqual(
    buildResponseInspectionPolicyPatch(baseline, { ...baseline, protocolCode: 'gemini' }),
    { protocolCode: 'gemini' },
    '修改协议只提交 protocolCode'
  )
}

function verifyViewUsesCoordinator(): void {
  const source = readFileSync(resolve('../frontend/src/views/response-inspection-policies/ResponseInspectionPoliciesView.vue'), 'utf8')
  const modalSource = readFileSync(resolve('../frontend/src/views/response-inspection-policies/ResponseInspectionPolicyFormModal.vue'), 'utf8')
  const apiSource = readFileSync(resolve('../frontend/src/api/domains/responseInspectionPolicies.ts'), 'utf8')
  assert.match(source, /onMounted\(loadPolicies\)/, '页面首屏必须从 overview loader 启动')
  assert.match(source, /list:\s*\(signal\)[\s\S]{0,180}responseInspectionPolicies\.list\(\{ signal \}\)/, 'overview 请求必须受协调器 AbortSignal 管理')
  const createFunction = functionSource(source, 'function openCreate')
  assert.match(createFunction, /modalOpen\.value = true/, '创建操作必须直接打开弹窗')
  assert.doesNotMatch(createFunction, /providerOptions|loadProviderOptions/, '打开创建弹窗不得加载 provider options')
  const viewFunction = functionSource(source, 'async function openView')
  assert.match(viewFunction, /loadPolicyDetailForIntent\(intent, policy\.id\)/, '查看操作必须按需加载 detail')
  assert.doesNotMatch(viewFunction, /providerOptions|loadProviderOptions/, '查看操作不得加载 provider options')
  const editFunction = functionSource(source, 'async function openEdit')
  assert.match(editFunction, /loadPolicyDetailForIntent\(intent, policy\.id\)/, '编辑操作必须加载必要 detail')
  assert.doesNotMatch(editFunction, /Promise\.all|providerOptions|loadProviderOptions/, '打开编辑弹窗不得并行或提前加载 provider options')
  const saveFunction = functionSource(source, 'async function savePolicy')
  assert.match(saveFunction, /buildResponseInspectionPolicyPatch\(editingBaseline\.value, payload\)/, '编辑保存必须按详情基线生成字段差量')
  assert.match(saveFunction, /expectedUpdatedAt: editingExpectedUpdatedAt\.value/, '编辑 PATCH 必须提交 CAS 版本')
  assert.match(saveFunction, /hasResponseInspectionPolicyChanges\(patch\)/, '编辑无变化必须在前端阻止请求')
  assert.doesNotMatch(saveFunction, /loadPolicies\(/, '保存成功后必须本地合并，不得重拉列表')
  assert.match(source, /responseInspectionPolicies\.update\(targetId, \{/, '编辑保存必须走字段级 update API')
  assert.match(apiSource, /update:[\s\S]{0,220}http\.patch\(`/, '响应检查策略更新 API 必须使用 PATCH')
  assert.doesNotMatch(apiSource, /update:[\s\S]{0,220}http\.put\(`/, '响应检查策略更新 API 不得保留 PUT 全量替换')
  const removeFunction = functionSource(source, 'async function removePolicy')
  assert.doesNotMatch(removeFunction, /loadPolicies\(/, '删除成功后必须本地移除，不得重拉列表')
  const listSource = readFileSync(resolve('../frontend/src/views/response-inspection-policies/ResponseInspectionPolicyList.vue'), 'utf8')
  for (const component of [source, listSource, modalSource, apiSource]) {
    assert.doesNotMatch(component, /scopeType|providerCode|providerName|providerOptions|provider-options|供应商层|协议层|作用层级/)
  }
  assert.match(modalSource, /v-model:value="form.protocolCode"/)
  const mountedFunction = functionSource(source, 'async function loadPolicies')
  assert.doesNotMatch(mountedFunction, /\.detail\(|providerOptions|loadProviderOptions/, '首屏 overview loader 不得夹带 detail 或 provider options')
}

function overview(id: string) {
  return {
    id,
    defaultRule: false,
    editable: true,
    name: id,
    enabled: true,
    priority: 1,
    protocolCode: 'openai' as const,
    action: 'observe' as const,
    updatedAt: '2026-07-23T00:00:00.000Z'
  }
}

function detail(id: string): ResponseInspectionPolicyDetail {
  const item = overview(id)
  return {
    id: item.id,
    name: item.name,
    enabled: item.enabled,
    priority: item.priority,
    protocolCode: item.protocolCode,
    action: item.action,
    updatedAt: item.updatedAt,
    match: { outputTextIncludes: [id] },
    notes: `${id} notes`
  }
}

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((nextResolve) => { resolve = nextResolve })
  return { promise, resolve }
}

function functionSource(source: string, signature: string): string {
  const start = source.indexOf(signature)
  assert.notEqual(start, -1, `必须找到 ${signature}`)
  const next = source.slice(start + signature.length).search(/\n(?:async\s+)?function\s+/)
  return source.slice(start, next < 0 ? undefined : start + signature.length + next)
}
