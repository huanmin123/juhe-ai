# OpenAI 兼容 Files 与 File Search 本地运行时设计

> 已废止。此页保留旧链接，并说明网关的文件和检索边界。原本地存储方案可查本文件的 Git 历史。

网关不提供本地文件存储、容器、向量库或 RAG。业务侧负责文件归属、索引、检索和数据保留。网关不解析本地 `file_id` 以模拟上游的 File Search，也不为跨协议请求注入检索结果。

| 请求路径 | 网关行为 |
| --- | --- |
| `/v1/files`、`/v1/containers`、`/v1/vector_stores` | 无本地运行时，按未匹配协议路径返回 404 JSON。 |

具体入口见[对外协议面](对外协议面对齐new-api设计.md)。职责取舍见 [D-132](../decisions/D-132-网关不托管工具运行时.md)，其他工具见[工具执行边界](OpenAI托管工具运行时设计.md)。

## 协议参考

- [OpenAI Images and Vision](https://developers.openai.com/api/docs/guides/images-vision)
- [OpenAI File Search](https://developers.openai.com/api/docs/guides/tools-file-search)
- [OpenAI Retrieval and Vector Stores](https://developers.openai.com/api/docs/guides/retrieval)
- [OpenAI Files API](https://developers.openai.com/api/docs/api-reference/files)
