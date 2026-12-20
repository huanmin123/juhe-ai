# Codex Responses 转 Chat 协议转换设计

> 本设计已废止。协议映射边界见[供应商与上游协议面重构设计](供应商与上游协议面重构设计.md)。

Codex / OpenAI Responses 请求只能交给支持原生 Responses 的账户。Chat Completions 账户不能通过模型别名承接 Responses。网关不恢复携带 `juhecmp.v1/v2` 或内部 bridge response ID 的旧桥接会话。

旧桥接方案及其验证记录可在 Git 历史中查阅（提交 `f3cc4f751` 的本文件）。
