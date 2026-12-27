import type { AiHealthHourSource } from '@/types/domain'

export function healthSourceLabel(source: AiHealthHourSource | undefined, model?: string): string {
  if (source === 'health_check') return model ? '模型验证' : '健康检查'
  if (source === 'usage_success') return model ? '真实请求成功' : '成功用量记录'
  return '-'
}
