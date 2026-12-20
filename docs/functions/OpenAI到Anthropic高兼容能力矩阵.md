# OpenAI 到 Anthropic 高兼容能力矩阵

> 已废止。本文保留旧矩阵的引用入口，不能据此承诺上游能力或恢复协议转换。

OpenAI Chat 与 Responses 请求只由支持对应端点的账户承接。Anthropic Messages 的工具、结构化输出、图片和推理能力不能作为 OpenAI 端点的替代能力。可用范围按[同族映射规则](自定义模型与模型映射设计.md)和[供应商协议面](供应商与上游协议面重构设计.md)判断。

- [D-020 同族模型映射](../decisions/D-020-同族模型映射.md)说明协议选择的依据。
- [D-132 网关不托管工具运行时](../decisions/D-132-网关不托管工具运行时.md)说明工具执行与文件检索的责任边界。
- [高兼容桥接增强计划](../plans/计划-20260624T070513001Z-OpenAI到Anthropic高兼容桥接增强.md)保存原方案的实施范围和验证证据。旧矩阵可查本文件的 Git 历史。

## 协议参考

OpenAI：

- [Using tools](https://developers.openai.com/api/docs/guides/tools)
- [Images and vision](https://developers.openai.com/api/docs/guides/images-vision)
- [Files API](https://developers.openai.com/api/docs/api-reference/files)
- [File inputs](https://developers.openai.com/api/docs/guides/file-inputs)
- [File search](https://developers.openai.com/api/docs/guides/tools-file-search)
- [Retrieval and Vector Stores](https://developers.openai.com/api/docs/guides/retrieval)
- [Image generation](https://developers.openai.com/api/docs/guides/image-generation)
- [Migrate to the Responses API](https://developers.openai.com/api/docs/guides/migrate-to-responses)
- [Conversation state and compaction](https://developers.openai.com/api/docs/guides/conversation-state)
- [Structured Outputs](https://developers.openai.com/api/docs/guides/structured-outputs)
- [Responses create reference](https://developers.openai.com/api/reference/resources/responses/methods/create)
- [Chat Completions create reference](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create)

Anthropic：

- [Tool use overview](https://docs.anthropic.com/en/docs/build-with-claude/tool-use/overview)
- [Vision](https://docs.anthropic.com/en/docs/build-with-claude/vision)
- [PDF support](https://docs.anthropic.com/en/docs/build-with-claude/pdf-support)
- [Extended thinking](https://docs.anthropic.com/en/docs/build-with-claude/extended-thinking)
- [Structured outputs](https://docs.anthropic.com/en/docs/build-with-claude/structured-outputs)
- [Web search tool](https://docs.anthropic.com/en/docs/agents-and-tools/tool-use/web-search-tool)
- [Computer use tool](https://docs.anthropic.com/en/docs/agents-and-tools/tool-use/computer-use-tool)
- [Code execution tool](https://docs.anthropic.com/en/docs/agents-and-tools/tool-use/code-execution-tool)
- [MCP connector](https://docs.anthropic.com/en/docs/agents-and-tools/mcp-connector)
