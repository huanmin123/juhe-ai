import { describe, expect, it } from 'vitest'

import { AxiosError } from 'axios'

import {
  ACCOUNT_API_KEY_BATCH_CREATE_LIMIT,
  batchAccountPreviewNames,
  describeAccountBatchCreateError,
  extractApiKeysFromText
} from './apiKeyPaste'

const keyA = 'sk-aaa111bbb222ccc333'
const keyB = 'sk-bbb444ccc555ddd666'
const keyC = 'ccc777ddd888eee999000'

describe('extractApiKeysFromText 粘贴识别泛化（多 key 退役设计 §5.1）', () => {
  it('多行粘贴按空白切分并保持出现顺序', () => {
    expect(extractApiKeysFromText(`  ${keyA}\n${keyB}\r\n${keyC}  `)).toEqual([keyA, keyB, keyC])
  })

  it('逗号、中文逗号、分号与空白混合分隔均可切分', () => {
    expect(extractApiKeysFromText(`${keyA},${keyB}；\t${keyC}，${keyA}`)).toEqual([keyA, keyB, keyC])
  })

  it('重复 Key 去重并保留首次出现顺序', () => {
    expect(extractApiKeysFromText(`${keyB} ${keyA} ${keyB}`)).toEqual([keyB, keyA])
  })

  it('编号列表、中文尾标点与引号/括号包裹在识别时清洗', () => {
    expect(extractApiKeysFromText(`1. ${keyA}。\n2) "${keyB}"，\n3. [${keyC}]`)).toEqual([keyA, keyB, keyC])
  })

  it('非 Key 杂讯片段（过短、无字母数字）不得混入识别结果', () => {
    expect(extractApiKeysFromText(`${keyA}\n\ntodo 明天重试 up 123 ----`)).toEqual([keyA])
  })

  it('sk- 前缀片段即便长度不足也收录（增强规则）', () => {
    expect(extractApiKeysFromText('sk-short')).toEqual(['sk-short'])
  })

  it('单行单个 Key 的识别结果等于该 Key（单 key 行为等价）', () => {
    expect(extractApiKeysFromText(keyC)).toEqual([keyC])
  })

  it('空白输入返回空数组', () => {
    expect(extractApiKeysFromText('   \n\t')).toEqual([])
  })
})

describe('batchAccountPreviewNames 编号名预览（设计 §6）', () => {
  it('按「基础名-N」生成 N 个预览名', () => {
    expect(batchAccountPreviewNames('GPT 池', 3)).toEqual(['GPT 池-1', 'GPT 池-2', 'GPT 池-3'])
  })

  it('基础名 trim 后参与编号', () => {
    expect(batchAccountPreviewNames('  GPT 池  ', 1)).toEqual(['GPT 池-1'])
  })

  it('数量为 0 或负数时不生成预览名', () => {
    expect(batchAccountPreviewNames('GPT 池', 0)).toEqual([])
    expect(batchAccountPreviewNames('GPT 池', -2)).toEqual([])
  })

  it('编号后超长的基础名按名称长度上限截断后再编号', () => {
    const base = '长'.repeat(128)
    expect(batchAccountPreviewNames(base, 2)).toEqual([`${'长'.repeat(126)}-1`, `${'长'.repeat(126)}-2`])
  })
})

describe('describeAccountBatchCreateError 结构化错误呈现（设计 §6）', () => {
  function structuredBatchError(data: unknown): AxiosError {
    return new AxiosError(
      'Request failed with status code 400',
      AxiosError.ERR_BAD_REQUEST,
      {} as never,
      undefined,
      { data, status: 400, statusText: 'Bad Request', headers: {}, config: {} as never }
    )
  }

  it('account_batch_name_conflict 列出全部冲突名', () => {
    const text = describeAccountBatchCreateError(structuredBatchError({
      error_code: 'account_batch_name_conflict',
      conflictNames: ['GPT 池-1', 'GPT 池-3']
    }))
    expect(text).toContain('以下账户名称已存在')
    expect(text).toContain('· GPT 池-1')
    expect(text).toContain('· GPT 池-3')
  })

  it('account_batch_key_invalid 逐条列出序号与原因，缺失原因回落通用文案', () => {
    const text = describeAccountBatchCreateError(structuredBatchError({
      error_code: 'account_batch_key_invalid',
      keyErrors: [
        { index: 0, message: 'Key 格式不合法' },
        { index: 2 }
      ]
    }))
    expect(text).toContain('以下 API Key 校验未通过')
    expect(text).toContain('· 第 1 把 Key：Key 格式不合法')
    expect(text).toContain('· 第 3 把 Key：Key 校验失败')
  })

  it('无结构化体或空清单时返回 undefined，由调用方回落通用错误文案', () => {
    expect(describeAccountBatchCreateError(new Error('普通错误'))).toBeUndefined()
    expect(describeAccountBatchCreateError(undefined)).toBeUndefined()
    expect(describeAccountBatchCreateError(new AxiosError('网络中断', AxiosError.ERR_NETWORK))).toBeUndefined()
    expect(describeAccountBatchCreateError(structuredBatchError({ error_code: 'account_batch_name_conflict' }))).toBeUndefined()
    expect(describeAccountBatchCreateError(structuredBatchError({ error_code: 'unknown_code' }))).toBeUndefined()
  })
})

describe('ACCOUNT_API_KEY_BATCH_CREATE_LIMIT 批量上限', () => {
  it('单批上限 = 20（2026-12-10 用户裁决）', () => {
    expect(ACCOUNT_API_KEY_BATCH_CREATE_LIMIT).toBe(20)
  })
})
