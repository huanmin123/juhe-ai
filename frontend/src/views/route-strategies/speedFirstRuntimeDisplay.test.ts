import { describe, expect, it } from 'vitest'

import { speedFirstGroupDisplay } from './speedFirstRuntimeDisplay'

describe('speedFirstGroupDisplay', () => {
  it('groupName 存在时显示分组名', () => {
    expect(speedFirstGroupDisplay({ groupName: '出海主分组' })).toBe('出海主分组')
  })

  it('groupName 缺席（分组已删除或解析不到）时显示中文占位', () => {
    expect(speedFirstGroupDisplay({})).toBe('已删除或未知')
    expect(speedFirstGroupDisplay({ groupName: undefined })).toBe('已删除或未知')
  })

  it('groupName 为空白时不把空白当名称', () => {
    expect(speedFirstGroupDisplay({ groupName: '  ' })).toBe('已删除或未知')
  })
})
