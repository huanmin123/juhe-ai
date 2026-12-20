# Gemini 协议兼容设计

## 范围

本文说明 Gemini native、Gemini 官方 OpenAI compatibility、`gemini-cli`、普通 OpenAI SDK 和网关协议映射之间的边界。本文不重复账号创建字段，账号接入见 [Gemini 账号接入](Gemini账号接入.md)。

接入边界如下。

- Gemini native 是独立协议 `gemini/v1beta`，使用自己的请求体、路径模型、SSE chunk、usage 和错误结构；Interactions 是同一协议下独立的 `interactions` endpoint family，不复用 GenerateContent 语义。
- Gemini 官方 OpenAI compatibility 是 OpenAI Chat Completions 兼容入口，在本项目中落为 `profile_gemini_openai_chat_v1beta`，不是本项目自研协议转换。
- 客户端请求按协议直连。Gemini native 同族允许 `stream_generate_content → generate_content` 归一，其他同族映射只改模型名，见[供应商与上游协议面重构设计](供应商与上游协议面重构设计.md)。

## 协议形态对比

| 维度 | Gemini native | Gemini OpenAI compatibility | 本项目处理 |
| --- | --- | --- | --- |
| 下游路径 | `/v1beta/models/{model}:generateContent` | `/v1/chat/completions` 或 OpenAI SDK 等价路径 | 按路径识别协议，不按模型名猜 |
| Interactions 路径 | `/v1beta/interactions`、`/v1beta/interactions/{id}`、`/v1beta/interactions/{id}/cancel` | 不适用 | 按 `interactions_json` / `interactions_sse` 独立调度 |
| 上游默认 Base URL | `https://generativelanguage.googleapis.com` | `https://generativelanguage.googleapis.com/v1beta/openai` | 分属不同协议档案 |
| 模型字段 | 路径 `{model}` | 请求体 `model` | 各自协议适配器提取 |
| 请求内容 | `contents[].parts[]`、`systemInstruction`、`tools`、`generationConfig` | `messages[]`、`tools`、`tool_choice` 等 OpenAI Chat 字段 | 不互转 |
| 流式 | `:streamGenerateContent?alt=sse`，`data: GenerateContentResponse` | OpenAI Chat SSE chunk | 保持各自原始事件 |
| Interactions 流式 | POST body `stream: true` 或 GET query `stream=true`，并使用 `Accept: text/event-stream` | 不适用 | 从 `data:` JSON 的 `event_type` 识别事件，不追加 `alt=sse`，不合成 GenerateContent chunk |
| usage | `usageMetadata` | OpenAI compatible `usage` | 单独 usage semantic |
| 错误 | Google API error shape | OpenAI error shape | 按下游协议渲染本地错误 |
| 全功能覆盖 | Gemini 原生能力最完整 | OpenAI Chat 子集 / 兼容层 | Gemini native 是默认深度适配目标 |

## 路由原则

运行时必须按“请求协议 + endpoint family + model route + API Key 所选路由策略分组”共同收敛：

1. 先由路径识别下游协议和 endpoint family。
2. Gemini native 路径解析为 `protocolCode = gemini`、`endpointFamily = generate_content|stream_generate_content|count_tokens|interactions|...`；GenerateContent 从路径提取模型，Interactions 从请求体 / Interaction 资源语义读取目标模型。
3. Gemini native 的 `generate_content` / `stream_generate_content` 只走 Gemini native 档案候选。
4. OpenAI Chat / Responses 路径按 OpenAI 协议解析 source family，不进入 Gemini native。
5. Anthropic Messages 路径按 Anthropic 协议解析 source family，不进入 Gemini native。
6. 模型名只在已识别协议和显式映射范围内参与路由，不跨协议猜测。
7. 当前 API Key 所选路由策略没有绑定可用分组，或已绑定分组内没有可承接目标供应商与模型的账号时，返回本地错误，不全局兜底。

禁止行为：

- 看到 `model = gemini-*` 就把 OpenAI Chat 请求发往 Gemini native。
- 把 `/v1beta/models/*` 请求转换成 OpenAI Chat。
- 把 Gemini native 账号的 `supported_endpoint_modes` 伪装成 `chat_json`、`responses_json` 或 `messages_json`。
- 在非 Gemini native 档案账号上配置右侧 `generate_content`。
- 把右侧 `stream_generate_content` 暴露为独立目标协议，导致用户为同一模型重复维护 JSON / SSE 两条映射。
- 在账号模型映射中新增 `generate_content|stream_generate_content -> responses`、`count_tokens -> chat_completions/messages` 或 `embed_content -> chat_completions/messages`。
- 为了让 Codex / OpenAI SDK 使用 Gemini，临时合成 Responses 状态机。

允许行为：

- 用户创建 Gemini OpenAI Chat 账号，协议档案为 `profile_gemini_openai_chat_v1beta`，Base URL 默认为 `https://generativelanguage.googleapis.com/v1beta/openai`。
- OpenAI Chat 客户端直连该档案的 Chat Completions。

第三方 NewAPI / OpenAI-compatible 聚合入口如果给的是根地址，例如 `https://vsllm.com`，Gemini OpenAI Chat 档案仍按 OpenAI-compatible 规则拼接 `/v1/chat/completions`；只有官方形态 `.../v1beta/openai` 会去掉本地下游 `/v1` 前缀后拼接 `/chat/completions`。真实账号导入时不要靠模型名猜测协议，必须按该账号实际暴露的 Base URL 填写。

同一 NewAPI 根地址如果按通用 OpenAI-compatible 账号导入，可以保留 `https://vsllm.com`；如果按 GLM 专用 OpenAI v1 档案导入，应填写 `https://vsllm.com/v1` 这类真实 OpenAI v1 根路径。否则 GLM 专用档案会按其协议规则访问 `/chat/completions`，在只暴露 OpenAI-compatible 根地址的中转站上可能命中 HTML 根站。

### 模型映射边界

Gemini 相关模型映射只允许下面这些生成类方向：

| 客户端协议 | Gemini 上游档案 | 上游协议 | 是否支持 | 说明 |
| --- | --- | --- | --- | --- |
| OpenAI Chat Completions | `profile_gemini_openai_chat_v1beta` | Chat Completions | 支持 | 直连，不需要协议转换 |
| OpenAI Responses / Codex | `profile_gemini_openai_chat_v1beta` | Chat Completions | 不支持 | 只允许同协议请求 |
| OpenAI Chat Completions | `profile_gemini_native_v1beta` | Gemini native GenerateContent | 不支持 | 只允许同协议请求 |
| OpenAI Responses / Codex | `profile_gemini_native_v1beta` | Gemini native GenerateContent | 不支持 | 只允许同协议请求 |
| Anthropic Messages | `profile_gemini_native_v1beta` | Gemini native GenerateContent | 不支持 | 只允许同协议请求 |
| Gemini native | `profile_gemini_native_v1beta` | Gemini native | 支持 | 原生直连，不进入模型映射协议转换 |
| Gemini native GenerateContent / StreamGenerateContent | OpenAI 协议 Chat 上游档案 | Chat Completions | 不支持 | 只允许同协议请求 |
| Gemini native GenerateContent / StreamGenerateContent | Anthropic 协议 Messages 上游档案 | Anthropic Messages | 不支持 | 只允许同协议请求 |
| Anthropic Messages | `profile_gemini_openai_chat_v1beta` | OpenAI Chat compatibility | 不支持 | 只允许同协议请求 |
| Gemini native CountTokens / EmbedContent / Files / Cache / Live / Interactions | OpenAI / Anthropic 上游 | 任意 | 不支持 | Interactions 保留为 Gemini 原生端点；不把它转换成 Chat / Messages |

## Gemini native 端点族

| endpoint family | 端点 | 下游响应 | 实现要求 |
| --- | --- | --- | --- |
| `generate_content` | `POST /v1beta/models/{model}:generateContent` | Gemini JSON | JSON / usage / safety / function call 语义帧 |
| `stream_generate_content` | `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` | Gemini SSE | 增量 SSE parser，坏 chunk 受控错误 |
| `interactions` | `POST /v1beta/interactions`、`GET/DELETE /v1beta/interactions/{id}`、`POST /v1beta/interactions/{id}/cancel` | Interaction JSON / SSE / 空成功响应 | `interactions_json` / `interactions_sse`，解析 `steps`、JSON `event_type`、完成 / 失败状态和 `metadata.total_usage` |
| `count_tokens` | `POST /v1beta/models/{model}:countTokens` | Gemini JSON | 透传 request，记录 token count 审计 |
| `models` | `GET /v1beta/models`、`GET /v1beta/models/{model}` | Gemini model list / model | 本地目录渲染 |
| `embed_content` | `POST /v1beta/models/{model}:embedContent` | Embedding JSON | usage / 向量响应不进入文本语义 |
| `files` | `/upload/v1beta/files`、`/v1beta/files/*` | Gemini file object | 上传必须流式，列表分页 |
| `cached_contents` | `/v1beta/cachedContents/*` | Cached content object | cache token 进入 usage 语义 |
| `batch` | batch / operations | operation object | 不能在热路径轮询大任务 |
| `live` | WebSocket | 双向事件 | 后续专项，不混入 HTTP 网关 |

第一阶段 mockai 必须覆盖 `generate_content`、`stream_generate_content`、`count_tokens`、`interactions` 和 `models`。Files / cache / embeddings 可以先完成协议落点和 endpoint mode，但真实验收前不能在 UI 宣称“全部已验证”。

## 请求兼容细节

### 路径模型

Gemini native 的模型来自路径：

```text
/v1beta/models/gemini-3.5-flash:generateContent
```

ProtocolDriver 必须能提取：

- `protocol_version = v1beta`
- `endpoint_family = generate_content`
- `model = gemini-3.5-flash`

模型名可能包含 `/`、`.`、`-` 等字符；路径 helper 必须只解析 `/models/` 和冒号动作之间的部分，不用简单 `split(':')` 误切 Windows 路径或 URL scheme。上游 URL 构造必须编码模型路径片段，避免模型名中的特殊字符破坏路径。

### Query 参数

允许：

- `alt=sse`
- `$fields`
- 官方 paging 参数，例如 `pageSize`、`pageToken`

特殊处理：

- `key` 只作为本地认证来源；认证成功后从上游 query 中移除。
- 上游认证优先使用 `x-goog-api-key`，避免把上游 Key 写进 URL。

### Header 过滤

转发上游时保留：

- `Content-Type`
- `User-Agent`，但允许按现有安全过滤策略裁剪
- Gemini SDK 需要的普通 tracing / request id header，必须先经过 header 安全白名单
- `x-goog-api-client` 可作为 SDK 诊断 header 透传候选

必须移除或替换：

- 本地 `Authorization`
- 本地 `x-goog-api-key`
- query `key`
- Cookie
- hop-by-hop header
- OpenAI / Anthropic / Codex / Claude Code 专属本地画像 header
- 代理链路 header

账户认证：Gemini 账户只支持 API Key，上游写入 `x-goog-api-key`（OpenAI Chat preset 使用 `Authorization: Bearer <api_key>`，由 driver 按 registry 规格选择）。客户端传入的本地 `Authorization`、`x-goog-api-key` 和 query `key` 都先移除，不能直接透传。

### 请求体透传

Gemini native 直连请求体字段扩展较快，默认保持 raw passthrough。ProtocolDriver 只解析轻量元数据，不重构未知字段。

需要识别的顶层字段：

- `contents`
- `systemInstruction`
- `tools`
- `toolConfig`
- `safetySettings`
- `generationConfig`
- `cachedContent`
- `labels`

如果命中 Gemini native 直连账号模型别名，只改 URL 中的 `{model}`，不改请求体。

## 响应兼容细节

### JSON

`GenerateContentResponse` 语义帧提取：

| Gemini 字段 | 语义 |
| --- | --- |
| `candidates[].content.parts[].text` | 可见文本 |
| `candidates[].content.parts[].functionCall` | 工具调用请求 |
| `candidates[].content.parts[].functionResponse` | 工具调用结果 |
| `candidates[].content.parts[].inlineData` | 内联二进制 / 多模态片段 |
| `candidates[].content.parts[].fileData` | 文件引用 |
| `candidates[].finishReason` | 完成原因 |
| `candidates[].safetyRatings` | 安全评级 |
| `promptFeedback` | prompt 拦截 / 安全反馈 |
| `usageMetadata` | usage |

语义帧用于响应检查、使用记录、审计和账号错误策略输入；下游仍收到 Gemini 原生 JSON，不渲染成 OpenAI。

### Interactions JSON / SSE

Interactions JSON 以官方 `interaction` 对象为根，保留 `id`、`status`、`steps`、`model` 和 `metadata.total_usage`。文本步骤从 `steps[].content` 提取为可见输出，工具 / 模型步骤只作为语义摘要和审计元数据，不改写为 GenerateContent `candidates`。

Interactions 创建流由 POST body `stream: true` 与 `Accept: text/event-stream` 协商，读取既有资源的流由 `GET /v1beta/interactions/{id}?stream=true` 与同一 Accept 协商；两者都不得追加 GenerateContent 专用的 `alt=sse`。每个 SSE `data:` JSON 的 `event_type` 决定 `step.delta`、`interaction.completed` 或 `interaction.failed`，payload 的 `type` 保持原值。流式检查器必须在完成 / 失败事件后结束下游响应，即使上游连接没有立即 EOF；空心跳或未闭合事件不计为可见输出。`metadata.total_usage` 中 input/output/thought/cache token 作为累计快照归一到 Gemini usage semantic，后帧覆盖相同累计维度，不能逐帧求和。

Interaction 资源支持 `POST /v1beta/interactions/{id}/cancel`。`DELETE /v1beta/interactions/{id}` 的 2xx 空 body（包括 204）由通用响应最终化按 endpoint + method + status 精准识别，记录零 usage 成功结果并删除亲和映射。GET / HEAD 等读取的完整响应继续保持 `generic_gemini` 透明；Interactions 创建、cancel、DELETE 和其他动作的完整非 `2xx` 或结果未知，在下游尚未语义提交时按统一规则切换 Key / 账户，已提交时结束或断流，供应商原始错误只进有界诊断。精确客户端策略可以解释声明的协议结构或执行状态动作，但这些状态动作不建立另一套切号规则。

### SSE

Gemini streaming 使用 SSE。每个有效事件的 `data:` 是 Gemini response chunk JSON。实现要求：

- 按增量读取，不拼接完整响应体。
- 支持多行 `data:` 合并。
- 空行表示一个 SSE event 结束。
- 注释 / keep-alive 行只刷新活跃时间，不当作可见输出。
- `generic_gemini` 的坏 JSON chunk 原样转发，不触发切号或账户副作用；只有允许上游语义解释的精确 `gemini_cli` 策略才把坏 chunk 作为协议错误，并且在下游尚未写出可见输出且对应 lane 预算允许时尝试切号。Interactions 和其他请求使用同一候选切换准入；写出后按当前流式失败规则结束或断流。
- 不要求 `[DONE]`。
- 不把 Gemini chunk 改成 `chat.completion.chunk`。

### 本地错误

Gemini native 本地错误统一渲染为 Google 风格信封（`message` + `status` + 可选字符串 `code`，字段级契约见《Gemini账号接入.md》响应体「本地错误信封」条目）：

```json
{
  "error": {
    "message": "模型不可用或当前 API Key 的路由策略未绑定 Gemini 分组",
    "status": "INVALID_ARGUMENT"
  }
}
```

`status` 由错误类型映射（`rate_limit_exceeded` → `RESOURCE_EXHAUSTED`、`service_unavailable`/`server_overloaded` → `UNAVAILABLE`、`invalid_request_error` → `INVALID_ARGUMENT`/`UNAUTHENTICATED`、超时与截止类码 → `DEADLINE_EXCEEDED`、未匹配类型 → `INTERNAL`）；`code` 为字符串错误码，为空时省略字段。数字 `code` 与 `details` 属 Google 上游错误体形状，不出现在本地错误信封中。

错误 status 建议（设计建议值；当前实现的 `status` 只由上述错误类型映射产出，`FAILED_PRECONDITION` 与 `BAD_GATEWAY` 暂无产出路径，未匹配类型回退 `INTERNAL`）：

| 场景 | status | HTTP |
| --- | --- | --- |
| 缺少本地 API Key | `UNAUTHENTICATED` | 401 |
| 本地 API Key 无效 | `UNAUTHENTICATED` | 401 |
| 模型不可见 / 不可路由 | `INVALID_ARGUMENT` | 400 |
| 当前 API Key 的路由策略未绑定 Gemini 分组 | `FAILED_PRECONDITION` | 400 |
| 额度已用完 | `RESOURCE_EXHAUSTED` | 429 |
| 无可用账号 | `UNAVAILABLE` | 503 |
| 请求体过大 | `RESOURCE_EXHAUSTED` | 413 |
| 上游协议坏形态 | `BAD_GATEWAY` 或 `INTERNAL` | 502 |

本地错误文案仍使用中文；`status` 是机器字段，不翻译。

## OpenAI compatibility 边界

Gemini 官方 OpenAI compatibility 允许 OpenAI Chat Completions 客户端直接调用 Gemini，但这是另一个直连 surface。

本项目策略：

- 不在 Gemini native adapter 中做无映射的 `messages[] -> contents[]` 自动转换。
- Gemini 账户不承接 Codex Responses。
- 不把 Anthropic Messages 请求桥接到 Gemini OpenAI Chat。
- 不转换其他协议的工具、usage 或响应形态。

如果用户要让 OpenAI SDK 使用 Gemini，上游使用 Gemini 官方 OpenAI compatibility endpoint：

```text
profile_gemini_openai_chat_v1beta
providerCode = gemini
protocolCode = openai
protocolVersion = v1
baseUrl = https://generativelanguage.googleapis.com/v1beta/openai
endpointFamilies = [chat_completions]
```

该档案只用于 Gemini 上游的 OpenAI Chat 直连，不承接 Responses 或 Anthropic Messages。

## gemini-cli 请求矩阵

| gemini-cli 模式 | 是否本次支持 | 说明 |
| --- | --- | --- |
| `GEMINI_API_KEY + GOOGLE_GEMINI_BASE_URL` | 支持 | 主验收路径，自动化脚本使用临时 settings 选择 `gemini-api-key`，同时用 Base URL 指向本项目 |
| `GEMINI_API_KEY` 直连官方 | 不经过本项目 | 用于对照排障 |
| `GOOGLE_GENAI_API_VERSION=v1beta` | 支持 | 本地和上游版本一致 |
| `GEMINI_API_KEY_AUTH_MECHANISM=bearer` | 支持 | 本地认证读取 `Authorization` |
| 默认 `x-goog-api-key` | 支持 | 本地认证读取 `x-goog-api-key` |
| 项目托管的 Gemini API Key 上游账户 | 支持 | 唯一账户形态 |
| `gemini-cli` 自己完成 Google 登录后再指向本项目 | 不支持 | CLI 本地登录态不会自动变成本项目管理的上游账户；管理页面只创建 API Key 账户，OAuth 授权入口已删除 |
| Vertex AI | 不支持 | 后续单独供应商档案 |
| `--output-format json` | 支持 | 非流式 E2E |
| `--output-format stream-json` | 支持 | 流式 E2E |

`gemini-cli` `0.47.0` 在 headless 模式下如果只靠 `GOOGLE_GEMINI_BASE_URL` 推断 `AuthType.GATEWAY`，非交互认证校验会拒绝 Gateway。真实验收脚本应在临时 HOME 下写入 `.gemini/settings.json`，将 `security.auth.selectedType` 设为 `gemini-api-key`；不要写用户全局 Gemini CLI 配置。

## gemini-cli 客户端画像与响应策略

`gemini-cli` 是下游客户端画像，不是供应商、协议档案或账号能力。服务端识别只用于本地响应策略和审计，不改变上游认证方式，不把本地画像 header 透传上游。

识别规则：

- 显式本地 header：Gemini native 请求携带 `x-juhe-client-profile: gemini_cli` 时识别为 `gemini_cli`。
- 自动签名：请求必须是 Gemini native `generateContent` 或 `streamGenerateContent`，并且 `User-Agent` 包含 `GeminiCLI` 或 `proxy_client=geminicli`，同时存在 Gemini 本地认证信号（`Authorization`、`x-goog-api-key`、`x-api-key` 或 query `key`）。
- 未命中以上条件时，Gemini native 请求统一识别为 `generic_gemini`。
- `x-goog-api-client` 来自 `@google/genai` SDK，不是 `gemini-cli` 专属信号，不能单独用于升级客户端画像。

响应策略：

- `generic_gemini` 的完整 JSON / SSE 响应不解释失败语义：`200 + error` 和普通流内 error 保持 payload 透明；所有端点的完整非 `2xx` 只按 `response.ok=false` 做内容无关的请求级 Key/账号接管，不写共享状态。Interactions / 资源创建同样使用该规则。协议解析器仍可有界提取 usage 和 Interactions 资源 ID，但不得借此升级失败语义。
- `gemini_cli` 专属默认规则只在 `clientProfiles = ['gemini_cli']` 时匹配 Google canonical `error.status`：`RESOURCE_EXHAUSTED`、`UNAVAILABLE`、`DEADLINE_EXCEEDED`、`INTERNAL`、`CANCELLED`。
- 该专属规则动作为 `retry_next_account`，只在可安全重放文本 GenerateContent 的写出前窗口表达重放意图；Interactions、资源和其他副作用请求不进入该白名单。普通 `generic_gemini`、OpenAI、Anthropic 客户端不会继承。
- 不伪造 `TOS_VIOLATION`、`VALIDATION_REQUIRED` 等 Google 特定 reason；这些会触发 `gemini-cli` 账号封禁或验证流程语义。
- 对安全拦截、空输出和坏 SSE，优先返回可解析的 Gemini error shape 或带文本的正常 Gemini 响应，不返回空成功 chunk。

真实 E2E 前置条件：

- 本项目启动本地网关。
- 已创建 Gemini API Key 账户、默认 Gemini 分组和本地 API Key。
- 本地 API Key 绑定的路由策略包含 Gemini 分组。
- 本机已安装 `gemini` CLI。
- 用户提供真实 Gemini API Key。

## mockai 覆盖矩阵

正式实现时先用 mockai 覆盖：

| 场景 | 输入 | 预期 |
| --- | --- | --- |
| 非流式文本 | `generateContent` | 返回 Gemini JSON，usage 写入 |
| 流式文本 | `streamGenerateContent?alt=sse` | 客户端收到 Gemini SSE chunks |
| function call | `tools.functionDeclarations` | 语义帧识别 functionCall |
| function response | `contents.parts.functionResponse` | 透传上游 |
| safety block | mock `promptFeedback` | 本地错误 / 语义检查按 Gemini shape |
| no candidates | `candidates=[]` | 上游协议异常，未写出时可切号 |
| malformed SSE chunk | 坏 `data:` | 受控协议错误 |
| countTokens | `countTokens` | 返回 token count，不写生成文本 |
| models list | `GET /v1beta/models` | 本地目录 shape |
| auth header | `x-goog-api-key` / bearer / query key | 均可本地认证，均不泄漏上游 |
| gemini-cli 客户端画像 | `GeminiCLI` User-Agent + Gemini 认证信号 | 识别为 `gemini_cli`，审计写入客户端画像 |
| 通用 Gemini 隔离 | 普通 SDK / curl 请求 | 识别为 `generic_gemini`，不继承 CLI 专属切号 |
| CLI 专属可重试错误 | `gemini_cli` + 可安全重放文本 GenerateContent + `error.status=UNAVAILABLE` | 写出前请求下一个账号，成功后返回 Gemini native 响应；Interactions 不重放 |
| OpenAI 路径隔离 | `/v1/chat/completions` | 不进入 Gemini native |
| Gemini OpenAI Chat | `/v1/chat/completions` | 命中 `/v1beta/openai/chat/completions`，使用账号 Bearer Key |
| 跨协议隔离 | Responses、Messages 到 Gemini，或 Gemini native 到 Chat、Messages | 不允许保存跨协议映射，不命中异族账户 |
| Anthropic 映射禁用 | `messages -> chat_completions` | Gemini OpenAI Chat 档案保存失败 |

真实账号补测再覆盖：

- `gemini-cli --output-format json`
- `gemini-cli --output-format stream-json`
- 官方 curl native JSON / SSE
- countTokens
- 文件输入或图片输入
- function calling
- 错误 Key / 额度 / 限流

## 非目标

- 不在 Gemini native 与 OpenAI、Anthropic 之间转换请求。
- 不把 `gemini-cli` 本地 Google 登录态导入为项目账户，项目只管理 Gemini API Key 账户。
- 不实现 Vertex AI 或 Workspace 账号。
- 不实现 Live API WebSocket 代理。
- 不让 Gemini native 直连账号进入 OpenAI Chat / Responses 调度。
- 不让 OpenAI Chat 账户进入 Gemini native 调度。
- 不暴露右侧 `stream_generate_content` 作为单独模型映射目标。
- 不把 `gemini-*` 模型名作为跨协议自动路由依据。

## 自审清单

- Gemini native 是否有独立 `ProtocolDriver`。
- 请求模型是否从路径提取，而不是从 JSON body `model` 提取。
- 本地 `x-goog-api-key` / query `key` 是否被替换，不能泄漏到上游。
- SSE 是否保持 Gemini 原生 chunk，而不是 OpenAI chunk。
- 本地错误是否按 Gemini / Google API error shape 返回。
- usage 是否使用 `usage_semantic = gemini`。
- Gemini native 与 OpenAI、Anthropic 是否保持双向隔离，Gemini JSON / SSE 是否保持原生形态。
- `gemini-cli` 网关 E2E 是否使用 `GOOGLE_GEMINI_BASE_URL` 和本地 API Key；项目侧账户是否为 API Key 账户，未混用 CLI 本地登录态或任何 OAuth 授权。
