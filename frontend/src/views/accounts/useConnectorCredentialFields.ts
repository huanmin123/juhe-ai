import { ref, watch, type Ref } from 'vue'
import type { ConnectorCredentialField } from '@/api/domains/connectorOptions'
import type { AccountCapabilityDomain } from './accountCapabilityDomains'
import {
  connectorOptionForIdentity,
  loadConnectorOptions,
  type ConnectorIdentity
} from './accountConnectorCredentialFields'

/**
 * 按当前表单身份加载 connector-options 的凭据字段投影。
 *
 * `identityKey` 必须是能稳定比较的同步签名（同一身份得到同一字符串），
 * 用于触发重新加载；`identity()` 只在加载时读取一次并做竞态复核。
 * `enabled()` 为 false 时清空字段（非 OAuth 表单不请求投影）。
 */
export function useConnectorCredentialFields(options: {
  domain: () => AccountCapabilityDomain
  identityKey: () => string
  identity: () => ConnectorIdentity
  enabled?: () => boolean
}): {
  fields: Ref<ConnectorCredentialField[]>
  loaded: Ref<boolean>
  loading: Ref<boolean>
  error: Ref<unknown>
  retry: () => Promise<void>
} {
  const fields = ref([]) as Ref<ConnectorCredentialField[]>
  const loaded = ref(false)
  const loading = ref(false)
  const error = ref<unknown>(undefined)
  let requestId = 0

  async function reload(): Promise<void> {
    const currentRequest = ++requestId
    if (options.enabled && !options.enabled()) {
      fields.value = []
      loaded.value = false
      loading.value = false
      error.value = undefined
      return
    }
    const key = options.identityKey()
    const identity = options.identity()
    loading.value = true
    error.value = undefined
    try {
      const connectors = await loadConnectorOptions(options.domain())
      if (currentRequest !== requestId || options.identityKey() !== key) return
      const connector = connectorOptionForIdentity(connectors, identity)
      fields.value = connector?.credentialFields ?? []
      loaded.value = Boolean(connector)
    } catch (caught) {
      if (currentRequest !== requestId || options.identityKey() !== key) return
      // 不静默降级：调用方据 error 阻止依赖该投影的保存并展示原始错误。
      console.error(caught)
      fields.value = []
      loaded.value = false
      error.value = caught
    } finally {
      if (currentRequest === requestId && options.identityKey() === key) loading.value = false
    }
  }

  watch(
    [options.identityKey, options.domain, options.enabled ?? (() => true)],
    () => { void reload() },
    { immediate: true }
  )

  return { fields, loaded, loading, error, retry: reload }
}
