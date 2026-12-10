// 助手消息包装标签清洗（演练场设计 §4.1 v1.6，2026-12-08 用户裁决）。
// 第三方上游与 generic 中转账户的模型常把包装标签内联在 content：思考类
// <think>/<thinking>（DeepSeek-R1、Qwen3 等推理模型在 OpenAI 兼容中转下会把
// 思考内联进 content，官方 API 走独立 reasoning_content 字段不受影响）与
// <response>/<reasoning>/<answer> 等残留包装。业界（Open WebUI / LobeChat /
// LibreChat）均在 UI 层剥离或折叠、不转义展示，本函数对齐主流：
//   - think/thinking 块（闭合 + 流式未闭合）提取为思考过程，渲染折叠区；
//   - response/reasoning/answer 剥壳留内容；
//   - 其余未知标签不碰，维持 PlaygroundMarkdown 的 raw HTML 转义显示。
// 清洗只发生在渲染层：多轮 history 回传上游仍用原始 content（OpenAI 契约）。

const THINK_BLOCK_RE = /<(?:think|thinking)>([\s\S]*?)<\/(?:think|thinking)>/gi
const THINK_OPEN_RE = /<(?:think|thinking)>/i
const WRAPPER_SHELL_RE = /<\/?(?:response|reasoning|answer)\b[^>]*>/gi

export interface AssistantContentSplit {
  /** 思考过程（think/thinking 块内容，多条以空行合并；无则为空串） */
  reasoning: string
  /** 正文（剥掉 think 块与包装标签壳后的剩余内容） */
  content: string
  /** 流式期间存在未闭合的 think 块（思考仍在生成） */
  thinkingOpen: boolean
}

export function splitAssistantContent(raw: string): AssistantContentSplit {
  const reasoningParts: string[] = []
  let rest = raw
  // 先摘闭合块（可多条）
  rest = rest.replace(THINK_BLOCK_RE, (_, inner: string) => {
    reasoningParts.push(inner.trim())
    return ''
  })
  // 流式未闭合 / 上游未闭合收尾：<think> 之后全部视为思考内容
  let thinkingOpen = false
  const openMatch = rest.match(THINK_OPEN_RE)
  if (openMatch && openMatch.index !== undefined) {
    thinkingOpen = true
    const tail = rest.slice(openMatch.index + openMatch[0].length)
    const tailTrimmed = tail.trim()
    if (tailTrimmed) reasoningParts.push(tailTrimmed)
    rest = rest.slice(0, openMatch.index)
  }
  // 剥掉包装标签壳，保留内部文本
  rest = rest.replace(WRAPPER_SHELL_RE, '')
  return {
    reasoning: reasoningParts.join('\n\n').trim(),
    content: rest.trim(),
    thinkingOpen
  }
}
