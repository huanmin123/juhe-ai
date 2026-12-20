# OpenAI 到 Anthropic Messages 协议桥接设计

> 已废止。本文保留 PLAN-0058 的引用入口，具体桥接规则仅供 Git 历史追溯。

网关不把 OpenAI Chat Completions 或 Responses 转为 Anthropic Messages。JSON 与 SSE 请求均需匹配账户原生端点能力，API Key、路由策略和账户模型别名均不能开启跨协议转换。

接入请查阅 [OpenAI 账号接入](OpenAI账号接入.md)、[Anthropic 账号接入](Anthropic账号接入.md)和[模型映射规则](自定义模型与模型映射设计.md)。取舍见 [D-020](../decisions/D-020-同族模型映射.md)，原方案的扩展范围见[高兼容能力矩阵](OpenAI到Anthropic高兼容能力矩阵.md)。

## 协议参考

- OpenAI Chat Completions：<https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create>
- OpenAI Responses：<https://developers.openai.com/api/reference/resources/responses/methods/create>
- OpenAI Responses 迁移注意事项：<https://developers.openai.com/api/docs/guides/migrate-to-responses>
- Anthropic Messages API：<https://platform.claude.com/docs/en/api/messages>
- Anthropic Streaming Messages：<https://platform.claude.com/docs/en/build-with-claude/streaming>
- Anthropic Tool Use：<https://platform.claude.com/docs/en/agents-and-tools/tool-use/overview>
- Anthropic Structured Outputs：<https://platform.claude.com/docs/en/build-with-claude/structured-outputs>
