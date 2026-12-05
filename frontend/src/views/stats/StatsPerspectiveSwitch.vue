<template>
  <a-segmented
    :value="value"
    :options="options"
    :disabled="disabled"
    class="stats-perspective-switch"
    aria-label="统计视角"
    @change="handleChange"
  />
</template>

<script setup lang="ts">
import { useRoute, useRouter } from 'vue-router'

import { useScopedMenuView } from '@/composables/useScopedMenuView'
import { useStatsWorkspaceLink } from './useStatsWorkspaceFilters'

type Perspective = 'overview' | 'account'

const props = defineProps<{
  value: Perspective
  disabled?: boolean
}>()

const options = [
  { label: '总览', value: 'overview' },
  { label: '按账户看', value: 'account' }
] satisfies Array<{ label: string; value: Perspective }>

const router = useRouter()
const route = useRoute()
const { isManagementView } = useScopedMenuView()
const workspaceLink = useStatsWorkspaceLink()

function handleChange(next: string | number) {
  if (props.disabled || next === props.value) return
  const perspective = String(next) as Perspective
  if (perspective !== 'overview' && perspective !== 'account') return

  const target = perspective === 'overview'
    ? (isManagementView.value ? '/stats' : '/my-stats')
    : (isManagementView.value ? '/usage-stats' : '/my-usage-stats')

  // 总览与按账户看属于用量分析内部的同一业务视图，切换时沿用日期；
  // 统计与监控主视图之间不传日期，各视图独立保留自己的范围。
  if (route.path !== target) void router.push(workspaceLink(target, { carryRange: true }))
}
</script>

<style scoped>
.stats-perspective-switch {
  flex: 0 0 auto;
}
</style>
