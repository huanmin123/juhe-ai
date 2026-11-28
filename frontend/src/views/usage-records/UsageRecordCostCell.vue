<template>
  <span class="cost-cell">
    {{ formatCost(record.costUsd) }}
    <a-tooltip v-if="statusBadge" :title="statusBadge.tooltip">
      <a-tag class="pricing-status-tag" :color="statusBadge.color">{{ statusBadge.text }}</a-tag>
    </a-tooltip>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { UsageRecordListItem } from '@/types/domain'
import { formatCost, pricingStatusBadge } from './usageRecordFormatters'

const props = defineProps<{
  record: UsageRecordListItem
}>()

const statusBadge = computed(() => pricingStatusBadge(props.record.pricingStatus, props.record.pricingStatusReason))
</script>

<style scoped>
.cost-cell {
  color: var(--juhe-ok);
  font-family: Consolas, 'Courier New', monospace;
}

.pricing-status-tag {
  margin-left: 4px;
  font-family: inherit;
}
</style>
