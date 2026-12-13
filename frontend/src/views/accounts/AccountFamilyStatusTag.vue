<template>
  <div class="family-status-cell">
    <a-tooltip :title="tooltip">
      <StatusTag
        class="family-status-tag"
        :color="availableTone"
        :label="`${availableCount}/${memberCount} 可用`"
      />
    </a-tooltip>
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
const tooltip = computed(() => {
  const counts = props.account.statusCounts
  const base = [`父容器共 ${memberCount.value} 个子账户，当前 ${availableCount.value} 个可调度。`]
  if (counts) {
    base.push(
      `正常 ${counts.active} · 待检查 ${counts.pendingTest} · 临时不可用 ${counts.temporaryUnavailable}`,
      `异常 ${counts.error} · 停用 ${counts.disabled}`
    )
  }
  base.push('父账户不是调度候选；请求由现有账户级调度直接命中子账户。')
  return base.join('\n')
})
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
