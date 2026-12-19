<template>
  <div class="family-status-cell">
    <a-tooltip :title="presentation.tooltip">
      <StatusTag
        class="family-status-tag"
        :color="availableTone"
        :label="`${availableCount}/${memberCount} 可用`"
      />
    </a-tooltip>
    <StatusTag
      v-if="presentation.scheduleLabel"
      class="family-status-tag"
      color="blue"
      :label="presentation.scheduleLabel"
    />
    <!-- 族级特权带「整族」前缀点名作用维度，与父行“更多”菜单、父编辑“特权”下拉一致。 -->
    <a-tooltip v-if="account.superPriorityEnabled" title="整族超级优先：整族优先于普通族与独立账户">
      <StatusTag class="family-status-tag" color="gold" label="整族超级优先" />
    </a-tooltip>
    <a-tooltip v-else-if="account.fallbackEnabled" title="整族降级备用：仅在其他账户都不可用后尝试整族">
      <StatusTag class="family-status-tag" color="purple" label="整族降级备用" />
    </a-tooltip>
    <a-tooltip v-if="account.familyLockEnabled" title="整族锁死：请求只在族内子账户之间切换，不切出该族">
      <StatusTag class="family-status-tag" color="red" label="族级锁死" />
    </a-tooltip>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import StatusTag from '@/components/StatusTag.vue'
import type { AccountListItem } from '@/types/domain'
import { accountFamilyStatusPresentation } from './accountStatusPresentation'

const props = defineProps<{
  account: AccountListItem
}>()

const memberCount = computed(() => props.account.memberCount ?? 0)
const availableCount = computed(() => props.account.availableCount ?? 0)
const availableTone = computed(() => {
  if (!memberCount.value || !availableCount.value) return 'red'
  if (availableCount.value >= memberCount.value) return 'green'
  return 'orange'
})
const presentation = computed(() => accountFamilyStatusPresentation(props.account))
</script>

<style scoped>
.family-status-cell {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.family-status-tag {
  width: max-content;
  max-width: 100%;
  margin-inline-end: 0;
  white-space: nowrap;
}
</style>
