// 演练场 §4.1 v1.6 包装标签清洗单测：think 折叠提取（闭合/多条/流式未闭合）、
// response/reasoning/answer 剥壳留内容、未知标签不动（转义底线归
// PlaygroundMarkdown）、多轮 history 不受影响（本函数纯展示层）。
import { describe, expect, it } from 'vitest'

import { splitAssistantContent } from './assistantTagScrub'

describe('splitAssistantContent', () => {
  it('截图场景：句中 response 残留剥壳留内容', () => {
    const split = splitAssistantContent(
      '你好！很高兴见到你 😊 有什么我可以帮 <response> 帮你的吗？ </response>\n\n无论是学习、工作、生活上的问题，都可以跟我说说 ~'
    )
    expect(split.reasoning).toBe('')
    // 剥壳只删标签壳，不压缩原文空格（</response> 前后的空格按原文保留）
    expect(split.content).toBe(
      '你好！很高兴见到你 😊 有什么我可以帮  帮你的吗？ \n\n无论是学习、工作、生活上的问题，都可以跟我说说 ~'
    )
    expect(split.thinkingOpen).toBe(false)
  })

  it('think 闭合块提取为 reasoning，正文保留', () => {
    const split = splitAssistantContent('<think>用户在打招呼</think>你好！')
    expect(split.reasoning).toBe('用户在打招呼')
    expect(split.content).toBe('你好！')
    expect(split.thinkingOpen).toBe(false)
  })

  it('多条 think 块合并，中间正文保留', () => {
    const split = splitAssistantContent('<think>a</think>第一段<think>b</think>第二段')
    expect(split.reasoning).toBe('a\n\nb')
    expect(split.content).toBe('第一段第二段')
  })

  it('流式未闭合 think：剩余全部为思考，thinkingOpen=true', () => {
    const split = splitAssistantContent('前言<think>正在推理中')
    expect(split.reasoning).toBe('正在推理中')
    expect(split.content).toBe('前言')
    expect(split.thinkingOpen).toBe(true)
  })

  it('thinking 变体与大小写不敏感', () => {
    const split = splitAssistantContent('<THINK>大写</THINK>正文')
    expect(split.reasoning).toBe('大写')
    expect(split.content).toBe('正文')
    const split2 = splitAssistantContent('<thinking>变体</thinking>正文')
    expect(split2.reasoning).toBe('变体')
    expect(split2.content).toBe('正文')
  })

  it('reasoning/answer 剥壳留内容（含带属性形态）', () => {
    const split = splitAssistantContent('<reasoning>理由</reasoning>结论 <answer class="x">42</answer>')
    expect(split.content).toBe('理由结论 42')
  })

  it('未知标签不碰（交由 PlaygroundMarkdown 转义显示）', () => {
    const raw = '标签 <custom> 保留'
    expect(splitAssistantContent(raw).content).toBe(raw.trim())
  })

  it('纯思考流式：content 空、thinkingOpen=true（气泡显示思考中）', () => {
    const split = splitAssistantContent('<think>只有思考')
    expect(split.content).toBe('')
    expect(split.reasoning).toBe('只有思考')
    expect(split.thinkingOpen).toBe(true)
  })

  it('无标签的普通消息原样返回（仅 trim）', () => {
    expect(splitAssistantContent('  普通回复  ')).toEqual({
      reasoning: '',
      content: '普通回复',
      thinkingOpen: false
    })
  })
})
