<template>
  <a-modal
    :open="open"
    title="添加子账户"
    :width="560"
    :confirm-loading="saving"
    ok-text="添加"
    cancel-text="取消"
    @ok="submit"
    @cancel="$emit('close')"
  >
    <a-form layout="vertical">
      <a-form-item label="API Key" required>
        <a-input
          v-model:value="apiKey"
          autocomplete="new-password"
          data-lpignore="true"
          data-1p-ignore="true"
          data-form-type="other"
          placeholder="粘贴完整 API Key"
        />
      </a-form-item>
      <div class="family-member-add-grid">
        <a-form-item label="优先级" tooltip="只在同族子账户之间排序，越小越靠前；不改变族档位。">
          <a-input-number v-model:value="priority" class="family-member-add-number" :min="0" :precision="0" />
        </a-form-item>
        <a-form-item label="并发上限">
          <a-input-number v-model:value="concurrencyLimit" class="family-member-add-number" :min="1" :precision="0" />
        </a-form-item>
        <a-form-item label="每分钟请求上限" tooltip="0 表示不限制；上限只作用于该子账户。">
          <a-input-number v-model:value="rpmLimit" class="family-member-add-number" :min="0" :precision="0" />
        </a-form-item>
      </div>
    </a-form>
  </a-modal>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'

import { message } from '@/lib/antd'

export interface AccountFamilyMemberCreateForm {
  apiKey: string
  priority: number
  concurrencyLimit: number
  rpmLimit: number
}

const props = withDefaults(defineProps<{
  open: boolean
  saving?: boolean
}>(), {
  saving: false
})

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'submit', payload: AccountFamilyMemberCreateForm): void
}>()

const apiKey = ref('')
const priority = ref(0)
const concurrencyLimit = ref(10)
const rpmLimit = ref(0)

watch(
  () => props.open,
  (open) => {
    if (!open) return
    apiKey.value = ''
    priority.value = 0
    concurrencyLimit.value = 10
    rpmLimit.value = 0
  },
  { immediate: true }
)

function submit(): void {
  const key = apiKey.value.trim()
  if (!key) {
    message.warning('请填写 API Key')
    return
  }
  emit('submit', {
    apiKey: key,
    priority: priority.value ?? 0,
    concurrencyLimit: concurrencyLimit.value ?? 10,
    rpmLimit: rpmLimit.value ?? 0
  })
}
</script>

<style scoped>
.family-member-add-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px;
}

.family-member-add-number {
  width: 100%;
}

@media (max-width: 640px) {
  .family-member-add-grid {
    grid-template-columns: 1fr;
  }
}
</style>
