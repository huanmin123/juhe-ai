import { message } from '@/lib/antd'
import { ref, watch, type ComputedRef } from 'vue'

import { api } from '@/api/client'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import type { AccountScopeParams } from './accountOperationScope'

/** 供应商模型目录单次取数窗口（后端 `/providers/models/options` 硬上限）。 */
export const ACCOUNT_MODEL_OPTIONS_LIMIT = 50

/** 单次目录取数结果：候选列表 + 服务端截断元数据（多批次补拉时无元数据）。 */
export interface AccountModelOptionsPage {
  data: AccountModelSelectOption[]
  /**
   * 服务端 hasMore（当前筛选条件下的候选总数超过本批返回条数）。仅在单批次
   * 请求时有定义；selectedIds 超过 50 切多批的合并结果无法用单响应元数据表达。
   */
  hasMore?: boolean
}

interface UseAccountProviderModelOptionsOptions {
  currentProviderCode: () => string
  extractApiErrorMessage: (error: unknown, fallback: string) => string
  isManagementView: ComputedRef<boolean>
  modelScopeParams: ComputedRef<AccountScopeParams>
}

interface ProviderAccountModelResourceOptions {
  isManagementView: boolean
  providerCode: string
  scopeParams?: AccountScopeParams
  selectedIds?: string[]
  keyword?: string
  /** 目录 mode 白名单（DOMAIN_MODEL_MODES[域]）；缺省不过滤。 */
  modes?: string[]
}

export async function loadAccountProviderModelOptionsResource(
  options: ProviderAccountModelResourceOptions
): Promise<AccountModelOptionsPage> {
  // 空 providerCode = 全供应商目录（2026-12-02 账户去供应商化）：通用中转
  // 账户的模型候选按能力域过滤，不再按供应商收窄。
  const code = options.providerCode.trim()
  const scopeParams = options.scopeParams ? { ...options.scopeParams } : undefined
  const selectedIds = normalizedSelectedModelIds(options.selectedIds)
  return loadAccountModelOptions(
    code,
    scopeParams,
    selectedIds,
    options.keyword?.trim() || undefined,
    normalizedModes(options.modes)
  )
}

export function useAccountProviderModelOptions(options: UseAccountProviderModelOptionsOptions) {
  const providerModelOptions = ref<AccountModelSelectOption[]>([])
  const providerModelsLoading = ref(false)
  // 当前目录 scope 下是否完成过至少一次候选加载（v8-D）：模型候选是懒加载
  // （弹窗打开/下拉展开/搜索时请求，切供应商即 reset 清空），“未加载”与
  // “加载后确认为空”必须区分，空态提示只允许在 settled 后出现。
  const providerModelOptionsSettled = ref(false)
  // 当前目录 scope 最近一次非搜索取数是否被服务端判定为截断（下拉底部截断
  // 提示依据）。T25：判定改用响应的 hasMore 元数据——浏览取数与纯 selectedIds
  // 补拉（无 keyword、单批次）都以服务端判定为准（编辑已有账户的取数恒带
  // selectedIds，旧"无 selectedIds 才判定"口径让编辑态拿不到提示）；带 keyword
  // 的搜索不参与判定；元数据缺失（旧响应/多批次）按无法判定处理不改写。随
  // scope 切换/reset 清空。
  const providerModelOptionsTruncated = ref(false)
  let latestRequestId = 0
  let loadingKey: string | undefined
  let loadingPromise: Promise<void> | undefined

  watch(
    currentProviderModelCatalogScopeKey,
    (nextScopeKey, previousScopeKey) => {
      if (nextScopeKey === previousScopeKey) return
      resetProviderModelOptions()
    },
    { flush: 'sync' }
  )

  function resetProviderModelOptions(): void {
    latestRequestId += 1
    providerModelOptions.value = []
    providerModelsLoading.value = false
    providerModelOptionsSettled.value = false
    providerModelOptionsTruncated.value = false
    loadingKey = undefined
    loadingPromise = undefined
  }

  async function loadProviderModelOptions(providerCode: string, request: { keyword?: string; selectedIds?: string[]; modes?: string[] } = {}): Promise<void> {
    // 空 providerCode = 全供应商目录（通用中转账户），不是「未选供应商」的
    // 清空信号；目录仍按能力域 modes 过滤。
    const code = providerCode.trim()
    const selectedIds = normalizedSelectedModelIds(request.selectedIds)
    const keyword = request.keyword?.trim() || undefined
    const modes = normalizedModes(request.modes)
    const scopeParams = options.modelScopeParams.value
      ? { ...options.modelScopeParams.value }
      : undefined
    const requestCatalogScopeKey = providerModelCatalogScopeKey(
      options.isManagementView.value,
      scopeParams,
      code
    )
    const requestKey = providerModelRequestKey(requestCatalogScopeKey, keyword, selectedIds, modes)
    if (loadingKey === requestKey && loadingPromise) return loadingPromise

    const requestId = latestRequestId + 1
    latestRequestId = requestId
    loadingKey = undefined
    loadingPromise = undefined
    providerModelOptions.value = []
    providerModelsLoading.value = true
    const promise = (async () => {
      try {
        const modelOptions = await loadAccountModelOptions(code, scopeParams, selectedIds, keyword, modes)
        if (isCurrentRequest(requestId, requestCatalogScopeKey)) {
          providerModelOptions.value = modelOptions.data
          if (!keyword && modelOptions.hasMore !== undefined) {
            providerModelOptionsTruncated.value = modelOptions.hasMore
          }
        }
      } catch (error) {
        if (!isCurrentRequest(requestId, requestCatalogScopeKey)) return
        console.error(error)
        message.error(options.extractApiErrorMessage(error, '加载供应商模型失败'))
      } finally {
        if (requestId === latestRequestId) {
          providerModelsLoading.value = false
          providerModelOptionsSettled.value = true
          loadingKey = undefined
          loadingPromise = undefined
        }
      }
    })()
    loadingKey = requestKey
    loadingPromise = promise
    return promise
  }

  function providerModelRequestKey(catalogScopeKey: string, keyword?: string, selectedIds: string[] = [], modes: string[] = []): string {
    return JSON.stringify([
      catalogScopeKey,
      keyword ?? '',
      selectedIds,
      modes
    ])
  }

  function currentProviderModelCatalogScopeKey(): string {
    return providerModelCatalogScopeKey(
      options.isManagementView.value,
      options.modelScopeParams.value,
      options.currentProviderCode()
    )
  }

  function isCurrentRequest(requestId: number, requestCatalogScopeKey: string): boolean {
    return requestId === latestRequestId
      && requestCatalogScopeKey === currentProviderModelCatalogScopeKey()
  }

  return {
    loadProviderModelOptions,
    providerModelOptions,
    providerModelOptionsSettled,
    providerModelOptionsTruncated,
    providerModelsLoading,
    resetProviderModelOptions
  }
}

function providerModelCatalogScopeKey(
  isManagementView: boolean,
  scopeParams: AccountScopeParams | undefined,
  providerCode: string
): string {
  return JSON.stringify([
    isManagementView ? 'management' : 'self',
    scopeParams?.systemAccountId?.trim() ?? '',
    providerCode.trim()
  ])
}

async function loadAccountModelOptions(
  providerCode: string,
  scopeParams: AccountScopeParams | undefined,
  selectedIds: string[],
  keyword?: string,
  modes: string[] = []
): Promise<AccountModelOptionsPage> {
  const selectedIdBatches = chunkedSelectedModelIds(selectedIds)
  const responses = await Promise.all((selectedIdBatches.length ? selectedIdBatches : [[]]).map((batch) => (
    api.providers.modelOptions({
      ...scopeParams,
      providerCode,
      limit: ACCOUNT_MODEL_OPTIONS_LIMIT,
      ...(keyword ? { keyword } : {}),
      ...(modes.length ? { modes } : {}),
      ...(batch.length ? { selectedIds: batch } : {})
    })
  )))
  // hasMore 元数据只在单批次请求时有定义：多批 selectedIds 补拉（已选超过
  // 50 个）的合并结果无法用单响应元数据表达截断。
  const hasMore = responses.length === 1 ? responses[0].hasMore : undefined
  const models = responses.flat()
  return {
    data: dedupeAccountModelOptions(models.map((item) => {
      return {
        label: item.name,
        value: item.id,
        supportedApiProtocols: item.supportedApiProtocols,
        supportedServiceTiers: item.supportedServiceTiers,
        supportedReasoningEfforts: item.supportedReasoningEfforts,
        defaultReasoningEffort: item.defaultReasoningEffort
      }
    })),
    hasMore
  }
}

function normalizedModes(values: string[] | undefined): string[] {
  return [...new Set((values ?? []).map((value) => value.trim()).filter(Boolean))]
}

function normalizedSelectedModelIds(values: string[] | undefined): string[] {
  return [...new Set((values ?? []).map((value) => value.trim()).filter(Boolean))]
}

function chunkedSelectedModelIds(values: string[]): string[][] {
  const output: string[][] = []
  for (let index = 0; index < values.length; index += ACCOUNT_MODEL_OPTIONS_LIMIT) {
    output.push(values.slice(index, index + ACCOUNT_MODEL_OPTIONS_LIMIT))
  }
  return output
}

function dedupeAccountModelOptions(options: AccountModelSelectOption[]): AccountModelSelectOption[] {
  const seen = new Set<string>()
  const output: AccountModelSelectOption[] = []
  for (const option of options) {
    const model = option.value.trim()
    if (!model || seen.has(model)) continue
    seen.add(model)
    output.push({
      label: option.label.trim() || model,
      value: model,
      ...(option.supportedApiProtocols?.length ? { supportedApiProtocols: [...option.supportedApiProtocols] } : {}),
      ...(option.supportedServiceTiers?.length ? { supportedServiceTiers: [...option.supportedServiceTiers] } : {}),
      ...(option.supportedReasoningEfforts?.length ? { supportedReasoningEfforts: [...option.supportedReasoningEfforts] } : {}),
      ...(option.defaultReasoningEffort ? { defaultReasoningEffort: option.defaultReasoningEffort } : {})
    })
  }
  return output
}
