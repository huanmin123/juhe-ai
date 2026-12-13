<template>
  <div class="family-notice" :class="`family-notice--${tone}`" role="note">
    <component :is="icon" class="family-notice-icon" />
    <div class="family-notice-body">
      <div v-if="title" class="family-notice-title">{{ title }}</div>
      <div v-if="description" class="family-notice-description">{{ description }}</div>
      <slot />
    </div>
    <div v-if="$slots.action" class="family-notice-action">
      <slot name="action" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { ExclamationCircleOutlined, InfoCircleOutlined } from '@ant-design/icons-vue'
import { computed } from 'vue'

const props = withDefaults(defineProps<{
  tone?: 'info' | 'warning'
  title?: string
  description?: string
}>(), {
  tone: 'info',
  title: '',
  description: ''
})

const icon = computed(() => props.tone === 'warning' ? ExclamationCircleOutlined : InfoCircleOutlined)
</script>

<style scoped>
.family-notice {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 10px 12px;
  border: 1px solid var(--juhe-border);
  border-radius: 10px;
  color: var(--juhe-fg);
  font-size: 13px;
  line-height: 1.6;
}

.family-notice--info {
  background: var(--juhe-accent-soft);
}

.family-notice--warning {
  background: var(--juhe-warn-soft);
  border-color: var(--juhe-warn);
}

.family-notice-icon {
  flex: none;
  margin-top: 2px;
  color: var(--juhe-accent-mid);
}

.family-notice--warning .family-notice-icon {
  color: var(--juhe-warn);
}

.family-notice-body {
  min-width: 0;
  flex: 1;
}

.family-notice-title {
  font-weight: 600;
}

.family-notice-description {
  color: var(--juhe-muted);
  font-size: 12px;
}

.family-notice-action {
  flex: none;
  align-self: center;
}
</style>
