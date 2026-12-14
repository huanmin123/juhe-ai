import type { AnnouncementLevel, AnnouncementStatus } from '@/types/domain'

export function announcementLevelText(level: AnnouncementLevel): string {
  if (level === 'critical') return '重要'
  if (level === 'warning') return '提醒'
  if (level === 'normal') return '普通'
  return '通知'
}

export function announcementLevelColor(level: AnnouncementLevel): string {
  if (level === 'critical') return 'red'
  if (level === 'warning') return 'orange'
  if (level === 'normal') return 'default'
  return 'blue'
}

// 仅用于 a-timeline-item :color（AntD 4.2.6 对非预设字符串直接作内联 CSS 颜色），消费主题令牌
export function announcementTimelineColor(level: AnnouncementLevel): string {
  if (level === 'critical') return 'var(--juhe-danger)'
  if (level === 'warning') return 'var(--juhe-warn)'
  if (level === 'normal') return 'var(--juhe-faint)'
  return 'var(--juhe-accent)'
}

export function announcementStatusText(status: AnnouncementStatus): string {
  if (status === 'published') return '已发布'
  if (status === 'archived') return '已下线'
  return '草稿'
}

export function announcementStatusColor(status: AnnouncementStatus): string {
  if (status === 'published') return 'green'
  if (status === 'archived') return 'default'
  return 'gold'
}
