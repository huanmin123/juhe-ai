import { describe, expect, it } from 'vitest'
import { reactive } from 'vue'
import { videoSubmissionSnapshot } from './videoSubmissionSnapshot'

describe('视频生成恢复记录', () => {
  it('将嵌套响应式请求变为可克隆的独立快照，并保留请求内容', () => {
    const payload = reactive({ viewerId: 'user', payload: { requestId: 'request', promptParts: [{ type: 'asset', assetId: 'image' }], inputs: { referenceAssetIds: ['image'] } } })
    expect(() => structuredClone(payload)).toThrow()
    const snapshot = videoSubmissionSnapshot(payload)
    expect(structuredClone(snapshot)).toEqual(snapshot)
    payload.payload.inputs.referenceAssetIds.push('another')
    expect(snapshot.payload.inputs.referenceAssetIds).toEqual(['image'])
    expect(snapshot.payload.requestId).toBe('request')
  })
})
