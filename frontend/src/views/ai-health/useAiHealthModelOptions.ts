import { computed, ref } from 'vue'

import type { AiHealthModelOptionsResult } from '@/types/domain'
import { isAiHealthCanceledRequest } from './aiHealthRequestCoordinator'

export function useAiHealthModelOptions(
  request: (keyword: string, signal: AbortSignal) => Promise<AiHealthModelOptionsResult>,
  onError: (error: unknown) => void
) {
  const loading = ref(false)
  const models = ref<string[]>([])
  const truncated = ref(false)
  const options = computed(() => models.value.map(model => ({ label: model, value: model, providerCode: '' })))
  let open = false
  let pending: AbortController | undefined
  let timer: ReturnType<typeof setTimeout> | undefined

  function cancel(): void {
    clearTimeout(timer)
    pending?.abort()
    loading.value = false
    models.value = []
    truncated.value = false
  }

  async function load(keyword: string): Promise<void> {
    const controller = new AbortController()
    pending = controller
    try {
      const result = await request(keyword, controller.signal)
      if (controller.signal.aborted) return
      models.value = result.items
      truncated.value = !keyword && result.hasMore
    } catch (error) {
      if (!controller.signal.aborted && !isAiHealthCanceledRequest(error)) onError(error)
    } finally {
      if (!controller.signal.aborted) loading.value = false
    }
  }

  function setOpen(value: boolean): void {
    open = value
    cancel()
    if (!open) return
    loading.value = true
    void load('')
  }

  function search(keyword: string): void {
    if (!open) return
    cancel()
    loading.value = true
    timer = setTimeout(() => void load(keyword.trim()), 200)
  }

  return { options, loading, truncated, search, setOpen }
}
