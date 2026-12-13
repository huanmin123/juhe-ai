<template>
  <!-- 账户标签属父基线共享字段（子账户编辑只读）：inert 阻断鼠标与键盘，值照常显示；
       说明是子账户自己的配置，保持可编辑。 -->
  <a-form-item class="tag-form-item" label="账户标签" :inert="baselineReadonly" :class="{ 'account-baseline-readonly': baselineReadonly }">
    <AccountTagSelect
      v-model:value="form.tags"
      :deleting-tag-id="deletingTagId"
      :loading="tagOptionsLoading"
      :options="tagOptions"
      @delete="$emit('delete-tag', $event)"
      @dropdown-visible-change="$emit('tag-options-dropdown', $event)"
    />
  </a-form-item>
  <a-form-item class="notes-form-item" label="说明">
    <a-textarea v-model:value="form.notes" :rows="2" :disabled="readonly" placeholder="可填写来源、用途或额度说明" />
  </a-form-item>
</template>

<script setup lang="ts">
import { inject, ref } from 'vue'

import type { AccountTagSummary } from '@/types/domain'
import AccountTagSelect from './AccountTagSelect.vue'
import { ACCOUNT_BASELINE_READONLY_KEY } from './accountBaselineReadonly'
import type { AccountFormModel } from './accountFormTypes'

defineProps<{
  deletingTagId?: string
  form: AccountFormModel
  readonly?: boolean
  tagOptions: AccountTagSummary[]
  tagOptionsLoading: boolean
}>()

defineEmits<{
  (event: 'delete-tag', tagId: string): void
  (event: 'tag-options-dropdown', open: boolean): void
}>()

// 子账户编辑（父基线只读）标记：只作用于账户标签项；说明是子账户自己的配置，保持可编辑。
// 由 AccountEditModal 在 familyMember 形态下 provide；未 provide 时缺省 false。
const baselineReadonly = inject(ACCOUNT_BASELINE_READONLY_KEY, ref(false))
</script>

<style scoped>
.tag-form-item,
.notes-form-item {
  grid-column: 1 / -1;
}
</style>
