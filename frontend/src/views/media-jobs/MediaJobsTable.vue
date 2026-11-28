<template>
  <ResponsiveDataList
    table-class="page-table media-jobs-table"
    :columns="columns"
    :data-source="records"
    row-key="id"
    :loading="loading"
    :pagination="pagination"
    :scroll-x="mediaJobTableScrollX"
    mobile-pagination
    :mobile-has-more="mobileHasMore"
    :loading-more="mobileLoadingMore"
    :refreshing="loading"
    @change="$emit('change', $event)"
    @mobile-load-more="$emit('mobile-load-more')"
    @mobile-refresh="$emit('mobile-refresh')"
  >
    <template #emptyText>
      <a-empty class="page-empty-card" description="当前条件下没有媒体任务。" />
    </template>
    <template #bodyCell="{ column, record }">
      <template v-if="column.key === 'id'">
        <div class="job-id-cell">
          <span class="job-id-text">{{ record.id }}</span>
          <span class="job-id-actions">
            <a-tooltip title="复制任务 ID">
              <a-button size="small" type="text" @click.stop="$emit('copy-job-id', record.id)">
                <template #icon><copy-outlined /></template>
              </a-button>
            </a-tooltip>
          </span>
        </div>
      </template>
      <template v-else-if="column.key === 'kind'">
        <a-tag color="geekblue">{{ formatMediaJobKind(record.kind) }}</a-tag>
      </template>
      <template v-else-if="column.key === 'status'">
        <a-tag :color="mediaJobStatusColor(record.status)">{{ formatMediaJobStatus(record.status) }}</a-tag>
      </template>
      <template v-else-if="column.key === 'model'">
        <a-tooltip v-if="record.model" :title="record.model" placement="topLeft">
          <a-tag class="model-tag" color="blue">{{ record.model }}</a-tag>
        </a-tooltip>
        <span v-else class="muted-cell">-</span>
      </template>
      <template v-else-if="column.key === 'promptSummary'">
        <span v-if="record.promptSummary" class="prompt-cell">{{ record.promptSummary }}</span>
        <span v-else class="muted-cell">-</span>
      </template>
      <template v-else-if="column.key === 'apiKeyName'">
        <span :class="record.apiKeyName ? 'name-cell' : 'muted-cell'">{{ record.apiKeyName || '-' }}</span>
      </template>
      <template v-else-if="column.key === 'costUsd'">
        <span :class="record.costUsd !== undefined ? 'mono-cell' : 'muted-cell'">{{ formatMediaJobCost(record.costUsd) }}</span>
      </template>
      <template v-else-if="column.key === 'createdAt'">
        <span class="mono-cell muted-cell">{{ formatDateTime(record.createdAt) }}</span>
      </template>
      <template v-else-if="column.key === 'actions'">
        <a-button size="small" type="link" @click.stop="$emit('open-detail', record.id)">详情</a-button>
      </template>
    </template>
    <template #card="{ record }">
      <article class="media-job-mobile-card">
        <div class="media-job-mobile-card-head">
          <div>
            <strong>{{ formatMediaJobKind(record.kind) }}</strong>
            <span class="media-job-mobile-id">{{ record.id }}</span>
          </div>
          <a-tag :color="mediaJobStatusColor(record.status)">{{ formatMediaJobStatus(record.status) }}</a-tag>
        </div>
        <div class="media-job-mobile-grid">
          <span>模型</span>
          <strong>{{ record.model || '-' }}</strong>
          <span>提示词</span>
          <strong class="media-job-mobile-prompt">{{ record.promptSummary || '-' }}</strong>
          <span>成本</span>
          <strong>{{ formatMediaJobCost(record.costUsd) }}</strong>
          <span>创建时间</span>
          <strong>{{ formatDateTime(record.createdAt) }}</strong>
        </div>
        <div class="media-job-mobile-actions">
          <a-button size="small" type="primary" @click.stop="$emit('open-detail', record.id)">查看详情</a-button>
          <a-button size="small" @click.stop="$emit('copy-job-id', record.id)">复制任务 ID</a-button>
        </div>
      </article>
    </template>
  </ResponsiveDataList>
</template>

<script setup lang="ts">
import { CopyOutlined } from '@ant-design/icons-vue'

import ResponsiveDataList from '@/components/ResponsiveDataList.vue'
import { formatDateTime } from '@/shared/formatters'
import type { MediaJobListItem } from '@/types/domain'
import {
  formatMediaJobCost,
  formatMediaJobKind,
  formatMediaJobStatus,
  mediaJobStatusColor
} from './mediaJobsDisplay'
import { mediaJobTableScrollX } from './mediaJobsOptions'

defineProps<{
  columns: Array<Record<string, unknown>>
  loading: boolean
  mobileHasMore: boolean
  mobileLoadingMore: boolean
  pagination: Record<string, unknown> | false
  records: MediaJobListItem[]
}>()

defineEmits<{
  (event: 'change', paginationInfo: unknown): void
  (event: 'copy-job-id', jobId: string): void
  (event: 'open-detail', jobId: string): void
  (event: 'mobile-load-more'): void
  (event: 'mobile-refresh'): void
}>()
</script>

<style scoped>
.media-jobs-table :deep(.ant-table-cell) {
  white-space: nowrap;
}

.media-jobs-table :deep(.ant-empty) {
  margin: 12px 0;
}

.mono-cell,
.job-id-text {
  font-family: Consolas, 'Courier New', monospace;
  font-size: 12px;
}

.muted-cell {
  color: var(--juhe-muted);
}

.job-id-cell {
  display: inline-flex;
  align-items: center;
  max-width: 200px;
  gap: 4px;
  vertical-align: bottom;
}

.job-id-actions {
  display: inline-flex;
  flex: none;
}

.job-id-text {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg-soft);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.name-cell {
  display: inline-block;
  max-width: 140px;
  overflow: hidden;
  color: var(--juhe-fg);
  text-overflow: ellipsis;
  vertical-align: bottom;
  white-space: nowrap;
}

.prompt-cell {
  display: inline-block;
  max-width: 220px;
  overflow: hidden;
  color: var(--juhe-fg-soft);
  text-overflow: ellipsis;
  vertical-align: bottom;
  white-space: nowrap;
}

.model-tag {
  max-width: 100%;
  overflow-wrap: anywhere;
  white-space: normal;
}

.media-job-mobile-card {
  display: grid;
  gap: 10px;
  padding: 12px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
  background: var(--juhe-surface);
  justify-items: start;
}

.media-job-mobile-card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
  width: 100%;
}

.media-job-mobile-card-head div {
  display: grid;
  min-width: 0;
  gap: 3px;
}

.media-job-mobile-card-head strong,
.media-job-mobile-card-head span {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}

.media-job-mobile-id {
  color: var(--juhe-muted);
  font-family: Consolas, 'Courier New', monospace;
  font-size: 12px;
}

.media-job-mobile-grid {
  display: grid;
  grid-template-columns: minmax(86px, auto) minmax(0, 1fr);
  gap: 6px 10px;
  color: var(--juhe-muted);
  font-size: 12px;
  width: 100%;
}

.media-job-mobile-grid strong {
  min-width: 0;
  overflow: hidden;
  color: var(--juhe-fg);
  overflow-wrap: anywhere;
  text-overflow: ellipsis;
}

.media-job-mobile-grid strong.media-job-mobile-prompt {
  max-width: 100%;
  white-space: nowrap;
}

.media-job-mobile-actions {
  display: flex;
  gap: 8px;
}
</style>
