# OpenAI 托管工具运行时设计

> 已废止。此页保留原方案的引用入口。执行器配置和兼容桥实现可查本文件的 Git 历史。

网关不在中转服务端运行代码、启动容器、控制浏览器或代理 MCP。客户端可自行运行工具，也可以选用原生支持相应能力的上游。上游返回的工具调用事件按协议处理，不能据此推断网关执行过工具或持有工具产物。

文件与检索由业务侧管理，见[文件与检索边界](OpenAI兼容Files与FileSearch本地运行时设计.md)。职责取舍见 [D-132](../decisions/D-132-网关不托管工具运行时.md)。[托管工具适配计划](../plans/计划-20260624T140906001Z-OpenAI托管工具运行时适配.md)保留原执行器的隔离、权限、审计和验证要求。

## 协议参考

- [OpenAI MCP and Connectors](https://developers.openai.com/api/docs/guides/tools-connectors-mcp)
- [OpenAI Responses API](https://developers.openai.com/api/docs/api-reference/responses/create)
- [Model Context Protocol](https://modelcontextprotocol.io/introduction)
