import type {
  ResponseInspectionPolicyDetail,
  ResponseInspectionPolicyListResult
} from '@/types/domain'

export interface ResponseInspectionPolicyModalIntent {
  revision: number
  policyId?: string
}

interface ResponseInspectionPolicyLoaders {
  list: (signal: AbortSignal) => Promise<ResponseInspectionPolicyListResult>
  detail: (policyId: string, signal: AbortSignal) => Promise<ResponseInspectionPolicyDetail>
}

export function createResponseInspectionPolicyLoadCoordinator(loaders: ResponseInspectionPolicyLoaders) {
  let disposed = false
  let listRevision = 0
  let listController: AbortController | undefined
  let detailRevision = 0
  let detailPolicyId = ''
  let detailController: AbortController | undefined
  let modalRevision = 0
  let modalPolicyId: string | undefined

  async function loadList(): Promise<ResponseInspectionPolicyListResult | undefined> {
    listController?.abort()
    const revision = ++listRevision
    const controller = new AbortController()
    listController = controller
    try {
      const result = await loaders.list(controller.signal)
      return isCurrentListRequest(revision, controller) ? result : undefined
    } catch (error) {
      if (isCanceledRequest(error) || !isCurrentListRequest(revision, controller)) return undefined
      throw error
    } finally {
      if (isCurrentListRequest(revision, controller)) listController = undefined
    }
  }

  async function loadDetail(
    intent: ResponseInspectionPolicyModalIntent,
    policyId: string
  ): Promise<ResponseInspectionPolicyDetail | undefined> {
    if (!isCurrentModalIntent(intent, policyId)) return undefined
    detailController?.abort()
    const revision = ++detailRevision
    const controller = new AbortController()
    detailController = controller
    detailPolicyId = policyId
    try {
      const detail = await loaders.detail(policyId, controller.signal)
      return isCurrentDetailRequest(revision, policyId, controller) && isCurrentModalIntent(intent, policyId)
        ? detail
        : undefined
    } catch (error) {
      if (
        isCanceledRequest(error)
        || !isCurrentDetailRequest(revision, policyId, controller)
        || !isCurrentModalIntent(intent, policyId)
      ) return undefined
      throw error
    } finally {
      if (isCurrentDetailRequest(revision, policyId, controller)) detailController = undefined
    }
  }

  function beginModalIntent(policyId?: string): ResponseInspectionPolicyModalIntent {
    detailController?.abort()
    detailController = undefined
    detailPolicyId = ''
    detailRevision += 1
    modalRevision += 1
    modalPolicyId = policyId
    return { revision: modalRevision, policyId }
  }

  function cancelModalIntent(): void {
    beginModalIntent()
  }

  function isCurrentModalIntent(intent: ResponseInspectionPolicyModalIntent, policyId = intent.policyId): boolean {
    return !disposed
      && intent.revision === modalRevision
      && modalPolicyId === policyId
  }

  function dispose(): void {
    disposed = true
    listRevision += 1
    detailRevision += 1
    modalRevision += 1
    listController?.abort()
    detailController?.abort()
    listController = undefined
    detailController = undefined
  }

  function isCurrentListRequest(revision: number, controller: AbortController): boolean {
    return !disposed && revision === listRevision && listController === controller
  }

  function isCurrentDetailRequest(revision: number, policyId: string, controller: AbortController): boolean {
    return !disposed
      && revision === detailRevision
      && detailPolicyId === policyId
      && detailController === controller
  }

  return {
    beginModalIntent,
    cancelModalIntent,
    dispose,
    isCurrentModalIntent,
    loadDetail,
    loadList
  }
}

export function isCanceledRequest(error: unknown): boolean {
  const candidate = error as { code?: unknown; name?: unknown } | undefined
  return candidate?.code === 'ERR_CANCELED'
    || candidate?.name === 'CanceledError'
    || candidate?.name === 'AbortError'
}
