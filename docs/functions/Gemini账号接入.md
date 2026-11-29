# Gemini 账号接入

> **2026-11-07 退役标注：** 跨协议模型映射已整体退役（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §5.2）。Gemini OpenAI Chat 账号的显式 `responses -> chat_completions` 模型别名桥接已随退役全链删除：Gemini OpenAI Chat 账户只承接 OpenAI Chat Completions 直连，不再承接 Codex / OpenAI Responses 入站（无候选时被跳过）；Responses 客户端只能落到原生 Responses 账户（gpt、xai、deepseek）。混合供应商账户已随 2026-11-05 供应商退役消失，本文中“混合供应商账户承接跨协议转换”的段落为双重过期历史截面；Gemini native 同族归一 `stream_generate_content → generate_content` 映射仍然现行。
> 2026-06-27 路由分层更新（历史）：本文旧段落里提到的 API Key 显式桥接配置只作为历史背景；当时目标是 API Key 只绑定策略路由，策略路由负责分组和模型调度，Gemini OpenAI Chat 可由普通账号模型别名显式承接 Responses -> Chat，Gemini native 等其他跨协议转换落到混合供应商账户。
> 当前代码已移除 API Key / 策略路由层的显式跨协议桥接入口；本文后续如果仍出现“API Key 显式混合路由”，均表示待迁移历史设计，不得作为新增实现、测试断言或页面配置依据。

## 范围

> 目录同步边界：Gemini native / OpenAI Chat 只在用户手动刷新账户草稿时，通过内部标记的受控请求读取上游目录。账户弹框打开、字段变更、取消以及测试或确认均不自动同步；测试或确认遇到缺少支持模型或检查模型时只提示并中止。生成、Interactions、测试、激活、健康、恢复和调度都不依赖目录；目录 `404` 或未开放不影响已配置完整模型账户的实际 endpoint 验证，客户端模型目录继续本地响应。

本文记录 Google Gemini 供应商的接入设计、协议档案、账户创建类型、三种托管 OAuth 模式、AI Studio / Code Assist runtime 边界、`gemini-cli` 兼容方式、Interactions API、模型目录、usage 统计和后续验证要求。后端和前端 mock 阶段实现已落地；后续真实联调以本文和 [Gemini 协议兼容设计](Gemini协议兼容设计.md) 为长期功能事实。

本次目标包含两个 Gemini 协议档案和三个请求面：Gemini 原生 GenerateContent / Interactions 直连共用 native 档案，另有 Gemini 官方 OpenAI Chat 兼容直连档案。Gemini 官方 OpenAI compatibility 只承接 OpenAI Chat Completions 客户端（原“模型别名显式承接 Responses -> Chat”已随 2026-11-07 跨协议映射退役删除），因此本项目不把 Gemini native 或 Interactions 伪装成 OpenAI Responses；跨协议桥接不再由任何账户承接（混合供应商账户已退役）。客户端发送什么协议，网关就按对应协议档案直连对应上游：

- Gemini native 客户端：走 `gemini/v1beta` 原生协议档案。
- Gemini `google_oauth` 账户按 `credentials.oauth_type` 分流：`ai_studio` 调用 Gemini Developer API；`code_assist` / `google_one` 调用 `cloudcode-pa.googleapis.com` Code Assist runtime，并保持下游 GenerateContent JSON / SSE 形态。
- OpenAI Chat 客户端：走 Gemini 供应商下的 `profile_gemini_openai_chat_v1beta`，上游为 Gemini 官方 OpenAI compatibility endpoint。
- Interactions 客户端：走 `profile_gemini_native_v1beta` 的 `/v1beta/interactions` 资源族；创建流式 Interaction 时在 POST body 发送 `stream: true` 并使用 `Accept: text/event-stream`，读取既有 Interaction 的流时使用 `GET /v1beta/interactions/{id}?stream=true`，SSE 事件类型来自 JSON `event_type`。
- （已随 2026-11-07 退役）Codex / OpenAI Responses 客户端不再承接 Gemini 账户：原“命中显式配置 `responses -> chat_completions` 的普通 Gemini OpenAI Chat 账户”与“混合供应商账户转换”两条路径均已删除，Responses 请求只能落到原生 Responses 账户。不允许走 Gemini native 自动转换，也不允许 Anthropic Messages 自动转到 Gemini。
- （混合供应商账户已随 2026-11-05 退役）Gemini CLI / Gemini SDK 只能调用各自协议原生账户；不做基于模型名或客户端画像的自动转换。

本次参考：

- 本地 `gemini-cli` 源码：`F:\temp-project\agent\gemini-cli`
- Gemini CLI 版本：`@google/gemini-cli` `0.49.0-nightly.20260617.g4d3dcdce1`
- Gemini CLI SDK 依赖：`@google/genai` `1.30.0`
- 官方 Gemini API 文档：见本文末尾“官方资料”。

## 结论

- 新增供应商：`gemini`。
- 新增原生协议：`gemini/v1beta`，优先支持 Gemini API Developer API 的 REST / SSE 形态。
- 默认账户类型：Gemini API Key，底层仍为 `accounts.account_type = api_key`；另外支持托管 Google OAuth，底层为 `accounts.account_type = google_oauth`（revision 38 起物理列由 `type` 更名 `account_type`），授权模式为 `code_assist`、`google_one` 或 `ai_studio`。
- 默认协议档案：`profile_gemini_native_v1beta`。
- API Key / AI Studio 默认 Base URL 为 `https://generativelanguage.googleapis.com`；Code Assist / Google One 默认 Base URL 为 `https://cloudcode-pa.googleapis.com`。
- 默认本地调用路径支持 `/v1beta/models/{model}:generateContent`、`/v1beta/models/{model}:streamGenerateContent`、`/v1beta/models/{model}:countTokens`、`/v1beta/models/{model}:embedContent`、`/v1beta/interactions`、`/v1beta/interactions/{id}`、`/v1beta/interactions/{id}/cancel`、`/v1beta/models`。
- Files、Cached Contents、Batch / long-running operations、Live API 等能力按 Gemini native endpoint family 预留；Interactions 已落地，但仍按独立 endpoint mode 管理，不能与 GenerateContent 的 JSON / SSE 语义混用。
- `gemini-cli` 既可继续用 `GOOGLE_GEMINI_BASE_URL` + 本地 API Key 访问本项目，也可由项目内托管的 `code_assist` / `google_one` OAuth 账户在上游调用 Code Assist runtime；客户端登录态与上游账户授权仍是两层独立身份。

## 当前落地状态

截至 `2026-07-28`：

- 已完成设计文档、计划文档、后端 Gemini native 协议 / 供应商驱动、Gemini OpenAI Chat 兼容档案、默认种子、模型目录、usage / error / SSE 解析和 mockai 回归。
- 已完成前端 Gemini fallback provider、协议识别、endpoint mode 默认值与校验。
- 已完成 Gemini OpenAI Chat mockai 覆盖：OpenAI Chat 直连、普通 Gemini OpenAI Chat 账号通过显式 `responses -> chat_completions` 承接 Codex / Responses、Anthropic Messages 映射禁用。
- 已完成 Gemini native mockai 覆盖：`generateContent` / `streamGenerateContent` / `Interactions` 原生直连、普通 Gemini native / OpenAI-compatible / Anthropic 账号不再通过旧显式混合映射承接跨协议请求。
- 已完成 Gemini 托管 OAuth：三种模式都支持 PKCE 浏览器授权、Refresh Token 创建、直接 Access Token、手动刷新和重新授权；管理端与个人端通过 capabilities 返回模式、回调地址、scope 和可用 endpoint modes。
- 已完成 Code Assist runtime：`code_assist` / `google_one` 将 GenerateContent 请求包装为 Cloud Code 内部请求，始终调用流式上游，再按下游要求透传 SSE 或聚合为 JSON；`ai_studio` 继续使用现有 Gemini Developer API native driver。
- 已按 Google 官方 Gemini API Models / Pricing 页面核对内置 Gemini 模型目录；内置目录只收录 Google 官方模型 ID，不收录 `vsllm.com` 等中转商自定义的 `*-antigravity*` 型号。
- 已安装本机 `gemini` CLI `0.47.0`。
- 已使用真实 `vsllm.com` 账号执行 Gemini OpenAI Chat E2E，覆盖 `/v1/models`、Chat JSON 和 Chat SSE；Responses -> Chat bridge 通过普通账号显式模型别名验收。
- 已使用真实 `vsllm.com` 账号执行 `gemini-cli` E2E，CLI 通过本地 `/v1beta` 网关命中 `:streamGenerateContent?alt=sse` 并返回固定标记。

## 供应商与协议档案

新增官方直连供应商：

```ts
type ProviderCode = 'gemini'
type NativeProtocolCode = 'gemini'
type NativeProtocolVersion = 'v1beta'
type OpenAIChatProtocolCode = 'openai'
type OpenAIChatProtocolVersion = 'v1'
type ProviderProtocolProfileId = 'profile_gemini_native_v1beta' | 'profile_gemini_openai_chat_v1beta'
type GeminiAccountType = 'api_key' | 'google_oauth'
```

建议显示名称为 `Google Gemini`。`gemini` 是 Gemini 官方 API Key 账号池、分组、模型目录、价格目录和响应策略归属。它不能复用 `openai`、`gpt`、`anthropic`、`deepseek` 或 `glm` 的账号池、默认分组和价格目录。

目标协议档案：

| 档案 | 供应商 | 协议 | 默认 Base URL | 账户创建类型 | 默认能力 |
| --- | --- | --- | --- | --- | --- |
| `profile_gemini_native_v1beta` | `gemini` | `gemini/v1beta` | `https://generativelanguage.googleapis.com` 或 `https://cloudcode-pa.googleapis.com` | Gemini API Key / Gemini OAuth | API Key / AI Studio 为 native 档案能力；Code Assist / Google One 仅 `generate_content_json`、`generate_content_sse` |
| `profile_gemini_openai_chat_v1beta` | `gemini` | `openai/v1` | `https://generativelanguage.googleapis.com/v1beta/openai` | Chat API Key | `chat_json`、`chat_sse` |

可选 endpoint modes：

| mode | Gemini 原生端点 | 当前策略 |
| --- | --- | --- |
| `generate_content_json` | `POST /v1beta/models/{model}:generateContent` | 默认启用 |
| `generate_content_sse` | `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` | 默认启用 |
| `count_tokens` | `POST /v1beta/models/{model}:countTokens` | 默认启用 |
| `interactions_json` | `POST /v1beta/interactions`、`GET /v1beta/interactions/{id}`、`DELETE /v1beta/interactions/{id}`、`POST /v1beta/interactions/{id}/cancel` | 可选启用；使用 Interaction JSON / 资源操作语义 |
| `interactions_sse` | `POST /v1beta/interactions` + body `stream: true`、`GET /v1beta/interactions/{id}?stream=true`，均使用 `Accept: text/event-stream` | 可选启用；事件类型读取 JSON `event_type`，不追加 `alt=sse` |
| `models` | `GET /v1beta/models`、`GET /v1beta/models/{model}` | 本地目录响应，不作为账户 endpoint mode 保存 |
| `embed_content` | `POST /v1beta/models/{model}:embedContent`、`batchEmbedContents` | 账号可选启用，先 mock 验证 |
| `files` | `/upload/v1beta/files`、`/v1beta/files/*` | 账号可选启用，必须流式处理上传 |
| `cached_contents` | `/v1beta/cachedContents` | 账号可选启用，必须保留 cache usage |
| `batch` | batch / long-running operations | 后续专项启用 |
| `live` | Live API / WebSocket | 后续专项启用，不混入 HTTP SSE |

版本策略：

- 当前已实现版本为 `v1beta`。
- 真实 `gemini-cli` 验收时显式设置 `GOOGLE_GENAI_API_VERSION=v1beta`。
- 后续如需支持 Gemini `/v1/*`，应新增或扩展 Gemini 协议档案并补 mock / 真实回归；不要把 Gemini `v1beta` 当成 OpenAI `/v1`。

## 创建账户类型

前端创建流程仍按“供应商 -> 接入类型 -> 凭据与调度配置”展开。页面接入类型自 2026-10-17 起展示为协议短词：`Gemini API Key`（原生）、`Chat API Key`（OpenAI Chat 兼容）、`Gemini OAuth`（三种 OAuth 模式在凭据表单内区分，不再逐模式单列接入类型）。

| 页面接入类型 | 底层 `accounts.account_type` | 协议档案 | 凭据字段 | 默认检查模型 |
| --- | --- | --- | --- | --- |
| Gemini API Key | `api_key` | `profile_gemini_native_v1beta` | `api_key`、`base_url`、`supported_endpoint_modes` | `gemini-3.5-flash` |
| Gemini Code Assist OAuth | `google_oauth` | `profile_gemini_native_v1beta` | 内置 CLI client；`oauth_type=code_assist`、token、`project_id`（缺省时探测链自动开通，见「Google OAuth 认证边界」）、`tier_id`、`base_url` | `gemini-3.5-flash` |
| Google One OAuth | `google_oauth` | `profile_gemini_native_v1beta` | 内置 CLI client；`oauth_type=google_one`、token、自动探测的 `project_id` / `tier_id` | `gemini-3.5-flash` |
| Google AI Studio OAuth | `google_oauth` | `profile_gemini_native_v1beta` | 自定义 Client ID / Secret；`oauth_type=ai_studio`、token、可选 `quota_project_id` / `project_id` | `gemini-3.5-flash` |
| Chat API Key | `api_key` | `profile_gemini_openai_chat_v1beta` | `api_key`、`base_url`、`supported_endpoint_modes`、可选同协议 `modelMappings` | `gemini-3.5-flash` |

保存规则：

- API Key 加密保存；列表不展示，编辑弹窗可查看和修改。
- Gemini native API Key / AI Studio `base_url` 默认 `https://generativelanguage.googleapis.com`；Code Assist / Google One 默认 `https://cloudcode-pa.googleapis.com`；Gemini OpenAI Chat 默认 `https://generativelanguage.googleapis.com/v1beta/openai`。允许修改时仍必须通过 SSRF 防护。
- Gemini native API Key / AI Studio 省略 endpoint modes 时按 native 档案能力处理；Code Assist / Google One 强制为 `['generate_content_json', 'generate_content_sse']`，不开放 Count Tokens、Interactions、Embedding、Files 或 Live；Gemini OpenAI Chat 省略时默认 `['chat_json', 'chat_sse']`。
- 账户凭据中的 `service_tier_override` / `reasoning_effort_override` 属 gemini 协议族（思考级别 `minimal|low|medium|high`，服务等级 `default|priority|flex`），保存只做 token 形状与族集校验；当前只在 GenerateContent（含 OpenAI / Anthropic 到 Gemini 的 GenerateContent bridge）请求体中按 Gemini 原生字段应用，运行时思考级别向下兼容降级到最终模型不高于配置值的最高档、服务等级不降级且仅在最终模型声明支持时写入。Interactions 是独立原生资源协议，保持透明转发并保留上游返回的 `service_tier` / usage，不把 GenerateContent 专用覆盖字段猜测性写入 Interactions，Interactions-only 账户不显示请求覆盖区块。需要 Interactions 专属生成参数时由调用方按 Google 官方请求体提交。
- 新建账户默认写入 `pending_test`，测试通过后才允许调度。
- Gemini native API Key / Google OAuth 账户不展示 OpenAI Organization、OpenAI Project、Anthropic Version、Anthropic Beta、Codex Responses、Claude Code 客户端兼容或 GPT OAuth 字段；Google OAuth 只展示当前模式声明的 Client、Project 与 Tier 字段。
- Gemini OpenAI Chat 档案当前只开放 API Key，账户只保存真实上游能力 `chat_json`、`chat_sse`。（已随 2026-11-07 退役）原“承接 Codex / Responses 需在普通账号 `modelMappings` 显式声明 `responses -> chat_completions`”的入口已删除；该档案只承接 Chat Completions 直连（混合供应商账户已随 2026-11-05 退役）。
- 同一上游 Gemini Key 如需同时给 Gemini native 直连和 OpenAI-compatible 客户端使用，建议创建两个本地账户：一个走 `profile_gemini_native_v1beta`，另一个走 `profile_gemini_openai_chat_v1beta`。跨协议桥接不再由任何账户承接（2026-11-07 退役），不把同一个普通账户同时伪装成 Gemini native 上游和 OpenAI Chat 上游。

### Google OAuth 认证边界

- `GET /gemini-oauth/capabilities` 与个人端同源接口返回三种模式；默认是 `code_assist`。授权 URL 与 code 换取 token 都使用 Google 官方 OAuth endpoint、PKCE S256、30 分钟一次性会话和账户作用域绑定。
- `code_assist` / `google_one` 使用内置 Gemini CLI client，回调为 `https://codeassist.google.com/authcode`；当前新授权 scope 都是 Cloud Platform + userinfo email/profile。只有历史凭据实际包含 Drive metadata scope 时才 best-effort 读取 Drive 配额，不再为新授权扩大 scope。
- `ai_studio` 必须提供自定义 Client ID 与 Client Secret（请求字段或后端环境变量），回调为 `http://localhost:1455/auth/callback`，scope 为 Cloud Platform + Generative Language Retriever。
- 三种模式都支持回调 URL、Refresh Token 和直接 Access Token 创建。凭据保存 `access_token`、`refresh_token`、`client_id`、`client_secret`、`token_type`、`scope`、`expires_at`、`oauth_type`、`project_id`、`tier_id`、`quota_project_id`、`base_url`、`supported_endpoint_modes`。gateway 建号与刷新链不再写入 Drive 配额字段；存量含 Drive metadata scope 的 google_one 凭据在后台保活刷新中仍按 scope 门控 best-effort 探测 Drive 配额并更新写回 `drive_storage_limit` / `drive_storage_usage` / `drive_tier_updated_at`（探测失败保留存量值）。
- Code Assist / Google One 建号缺省 projectId 时经 `loadCodeAssist` →（无 project 时）`onboardUser` 探测链自动取得 Project 与档位（paidTier 优先于 currentTier，经 `canonicalGeminiTierID` 归一，无 Resource Manager fallback）；探测 / onboarding 失败时，建号显式提交过 tierId 则按现状继续建号并落日志，否则拒绝创建并提示手填 projectId。档位缺省仍为 `gcp_standard` / `google_one_free`，AI Studio 默认 `aistudio_free`。
- Google token 刷新复用账户绑定代理和 `256 KiB` 响应上限，不把 token 写入 URL、模型目录、错误文本或日志。429/5xx 使用最多四次的有界退避；`invalid_grant`、`invalid_client`、`unauthorized_client` 和 `access_denied` 不做普通重试。内置 client 收到 `unauthorized_client` 且历史凭据同时保存了不同的 client ID/Secret 时，只回退一次到原 client。Access-only 账户按静态 token 使用。

### Code Assist runtime

- `code_assist` / `google_one` 只接受 GenerateContent 与 StreamGenerateContent；其他 native 资源在候选过滤阶段拒绝，不能因为同属 `profile_gemini_native_v1beta` 而继承 AI Studio 的 Count Tokens / Interactions / Embedding 能力。
- 上游固定调用 `POST https://cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse`，使用 Bearer Access Token 和 Gemini CLI User-Agent；请求体包装为 `{ model, project, request }`。
- 上游始终返回 SSE。下游流式请求逐事件解包 `response`；下游 JSON 请求收集 SSE，合并文本 parts 并返回标准 Gemini `GenerateContentResponse`。OpenAI / Anthropic 到 Gemini 的白名单 bridge 仍可在包装前生成 Gemini native 请求体。
- `ai_studio` 继续按现有 native URL、Bearer token 和可选 `x-goog-user-project` 调用 Gemini Developer API，不进入 Code Assist wrapper。
- 旧 Google OAuth 凭据没有 `oauth_type` 时，仅在存在 `project_id` 时按 Code Assist 解释，否则按 AI Studio 解释；新建和重新授权必须显式保存 `oauth_type`。

当前不纳入目标：

- Vertex AI Gemini。
- Google Workspace / 企业授权。
- Google Cloud ADC 文件发现和 Service Account JWT。
- Gemini Live API WebSocket 代理。

这些能力涉及不同身份、WebSocket 或 Vertex 路由语义，必须作为独立供应商协议档案或独立需求验证，不能塞进当前三种 Google OAuth 模式。

## 本地网关入口

Gemini native 入口使用 Google Gemini API 路径，不复用 OpenAI Chat / Responses 字段路径。

当前目标入口：

| 本地路径 | 方法 | 语义 | 上游路径 |
| --- | --- | --- | --- |
| `/v1beta/models` | `GET` | Gemini 模型列表 | 本地模型目录 |
| `/v1beta/models/{model}` | `GET` | Gemini 单模型信息 | 本地模型目录 |
| `/v1beta/models/{model}:generateContent` | `POST` | 非流式生成 | `<base_url>/v1beta/models/{model}:generateContent` |
| `/v1beta/models/{model}:streamGenerateContent` | `POST` | SSE 流式生成 | `<base_url>/v1beta/models/{model}:streamGenerateContent?alt=sse` |
| `/v1beta/models/{model}:countTokens` | `POST` | Token 计数 | `<base_url>/v1beta/models/{model}:countTokens` |
| `/v1beta/models/{model}:embedContent` | `POST` | Embedding | `<base_url>/v1beta/models/{model}:embedContent` |
| `/v1beta/interactions` | `POST` | Interactions JSON；body `stream: true` + SSE Accept 时为流式创建 | `<base_url>/v1beta/interactions` |
| `/v1beta/interactions/{id}?stream=true` | `GET` | 流式读取 Interaction 资源 | `<base_url>/v1beta/interactions/{id}?stream=true` |
| `/v1beta/interactions/{id}` | `GET` / `DELETE` | 查询 / 删除 Interaction 资源 | `<base_url>/v1beta/interactions/{id}` |
| `/v1beta/interactions/{id}/cancel` | `POST` | 取消 Interaction | `<base_url>/v1beta/interactions/{id}/cancel` |

上表是 API Key / AI Studio native 上游路径。Code Assist / Google One 只承接前两种 GenerateContent 生成入口，二者都改写到 `https://cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse`；非流式下游由网关聚合该 SSE，不调用单独的 Cloud Code JSON 端点。

本地认证：

- 优先支持 `Authorization: Bearer <本地 API Key>`。
- 同时支持 Gemini SDK 常见的 `x-goog-api-key: <本地 API Key>`。
- 兼容官方 curl 示例中的 `?key=<本地 API Key>`，但进入上游前必须移除本地 query key。
- 如果多种凭据同时存在，优先级为 `Authorization` -> `x-goog-api-key` -> query `key`，并在审计摘要记录本地认证来源。
- API Key 账户的上游请求必须替换为账户 Gemini API Key，优先写 `x-goog-api-key`；AI Studio OAuth 改用 `Authorization: Bearer <access_token>`，并在配置时可附带 `x-goog-user-project`；Code Assist / Google One 使用 Bearer token + Gemini CLI User-Agent 和 Cloud Code wrapper。任何账户都不能把本地 API Key 或本地 query `key` 透传上游。

请求体：

- 原生 Gemini 请求体尽量 raw passthrough，支持 `contents`、`systemInstruction`、`tools`、`toolConfig`、`safetySettings`、`generationConfig`、`cachedContent`、`labels` 等字段。
- 模型来自路径 `{model}`，不是请求体 `model`。
- Gemini native 直连账号不在账号 `modelMappings` 中承接跨协议桥接。Gemini native 下游只有 `generateContent` / `streamGenerateContent` 两个生成入口可以作为混合供应商账户允许的下游来源；`countTokens`、`embedContent`、Files、Cached Contents 和 Live 不参与桥接。
- JSON body 小请求可按现有网关解析阈值读取元数据；文件上传、二进制和大 payload 必须按 stream / 分块处理，不能完整读入内存再分页或解析。

响应体：

- JSON 响应保留 Gemini `GenerateContentResponse` 形态。
- SSE 响应按 `data: <GenerateContentResponse JSON>` 逐块透传；不要改成 OpenAI `chat.completion.chunk` 或 Responses 事件。
- Interactions JSON 保留官方 `interaction` 对象、`steps`、`status` 和 `metadata.total_usage` 字段；Interactions SSE 从每个 `data:` JSON 的 `event_type` 读取 `step.delta`、`interaction.completed` 或 `interaction.failed`，同时保留 payload 自身的 `type` 字段，不合成 GenerateContent chunk。`metadata.total_usage` 是累计快照，流式检查只保留最新已报告累计值，不能把多帧重复相加。
- `DELETE /v1beta/interactions/{id}` 的任意 2xx（包括 204）允许空响应体，按零 usage 成功完成，不触发空响应惩罚、账号切换或重试；该例外不扩散到 GET、collection、cancel 或非 2xx 响应。
- Interactions 请求未显式提供 `Api-Revision` 时，上游默认使用 `2026-05-20`；客户端显式值保持不变。POST body 的 `stream: true` 会强制上游 `Accept: text/event-stream`，反过来 SSE Accept 也会在上游 body 补 `stream: true`。
- 创建成功后，网关只提取 Interaction ID 作为协议内部元数据，不依赖成功响应审计正文是否开启；映射按系统账户和 API Key 隔离，并记录实际分组、provider、协议档案和创建账号。普通模式使用最多 20000 条、7 天 TTL 的进程内 LRU，进程重启会丢失该亲和状态；performance 模式使用 Redis runtime state 并在资源访问时续期，Redis 状态保留时可跨网关进程重启继续命中。
- `GET`、`cancel` 和 `DELETE` 必须命中创建该资源的账号；亲和记录缺失（包括普通模式进程重启后）返回 `404 interaction_affinity_not_found`，创建账号不可用返回 `interaction_affinity_account_unavailable`，不能切换到其他账号或后备分组。DELETE 成功后移除映射；通过其他 API Key 创建或直接在上游创建的资源不能由当前 API Key 猜测账号访问。
- 亲和写入在响应提交下游之前完成：创建成功（响应体含 Interaction ID）时先写入映射再提交成功响应；DELETE 命中创建账号且上游 2xx 时先移除映射再提交响应。写入或移除失败时该请求以 `503 interaction_affinity_unavailable` 失败收尾、响应不提交，不降级为透传成功；失败记录 `gateway_gemini_interaction_affinity_update_failed` 日志与 `gemini_interaction_account_affinity_update_failed` 审计元数据，成功记录 `gemini_interaction_account_affinity_update`（`commitPhase: before_downstream_commit`）。创建 2xx 但响应体不含 Interaction ID 时跳过写入（`action: none`），不写空键。
- 本地错误信封：`{ "error": { "message": string, "status": string, "code": string } }`——`status` 为 Google 状态名（由错误类型映射：`rate_limit_exceeded` → `RESOURCE_EXHAUSTED`、`service_unavailable` → `UNAVAILABLE`、超时/截止类码 → `DEADLINE_EXCEEDED`、其余按 `INVALID_ARGUMENT`/`UNAUTHENTICATED`/`PERMISSION_DENIED`/`NOT_FOUND`/`INTERNAL` 族），`code` 为字符串错误码、为空时省略该字段（如亲和写失败为 `interaction_affinity_unavailable`）；Google 官方错误体的数字 `code` 与 `details` 不出现在本地错误信封中。

## gemini-cli 兼容方式

`gemini-cli` 当前关键源码观察：

- `AuthType.GATEWAY` 会在存在 `GOOGLE_GEMINI_BASE_URL` 时启用，但 `0.47.0` 的 headless 非交互认证校验不接受 Gateway。
- 自动化验收应在临时 HOME 写入 `.gemini/settings.json`，将 `security.auth.selectedType` 设为 `gemini-api-key`，同时用 `GOOGLE_GEMINI_BASE_URL` 指向本项目。
- `GEMINI_API_KEY` 填本地网关 API Key，`@google/genai` 会把它传给本地网关。
- `@google/genai` client 会使用 `models.generateContent`、`models.generateContentStream`、`countTokens`、`embedContent` 等方法。
- `GOOGLE_GENAI_API_VERSION` 可覆盖 API 版本，例如 `v1beta` 或 `v1`。
- `GEMINI_API_KEY_AUTH_MECHANISM=bearer` 可让 SDK 用 `Authorization: Bearer`；默认更接近 `x-goog-api-key`。
- 非交互输出支持 `--output-format json` 和 `--output-format stream-json`，适合真实 E2E。

本地网关对 `gemini-cli` 增加客户端画像：

- 显式 `x-juhe-client-profile: gemini_cli` 或 `GeminiCLI` / `proxy_client=geminicli` User-Agent + Gemini 认证信号命中时，识别为 `gemini_cli`。
- 普通 Gemini SDK / curl 请求识别为 `generic_gemini`；`x-goog-api-client` 只说明 SDK，不用于升级 CLI 画像。
- `gemini_cli` 画像下，默认响应策略会把 `RESOURCE_EXHAUSTED`、`UNAVAILABLE`、`DEADLINE_EXCEEDED`、`INTERNAL`、`CANCELLED` 这类 `gemini-cli` 已知可重试 Google canonical error 在写出前切到下一个账号。
- 上述错误类型匹配只存在于 `gemini_cli` 客户端画像下；项目规范仍禁止对普通上游响应状态码 / 错误类型做全局猜测。

真实验证建议：

```powershell
$env:GOOGLE_GEMINI_BASE_URL = "http://127.0.0.1:3000"
$env:GEMINI_API_KEY = "<本地网关 API Key>"
$env:GOOGLE_GENAI_API_VERSION = "v1beta"
gemini -m gemini-3.5-flash -p "只回复 JUHE_GEMINI_OK" --output-format json
gemini -m gemini-3.5-flash -p "分两段输出 JUHE 和 GEMINI" --output-format stream-json
Remove-Item Env:\GOOGLE_GEMINI_BASE_URL, Env:\GEMINI_API_KEY, Env:\GOOGLE_GENAI_API_VERSION -ErrorAction SilentlyContinue
```

如果本机未安装：

```powershell
npm install -g @google/gemini-cli@latest
gemini --version
```

仓库内置真实 E2E 脚本：

```powershell
$env:JUHE_REAL_GEMINI_OPENAI_CHAT_API_KEY = "sk-..."
$env:JUHE_REAL_GEMINI_OPENAI_CHAT_BASE_URL = "https://vsllm.com"
$env:JUHE_REAL_GEMINI_OPENAI_CHAT_MODEL = "gemini-3.5-flash"
pnpm --filter juhe-ai-backend test:gemini-openai-chat-real

$env:JUHE_REAL_GEMINI_API_KEY = "sk-..."
$env:JUHE_REAL_GEMINI_BASE_URL = "https://vsllm.com"
$env:JUHE_REAL_GEMINI_CLI_MODEL = "gemini-3.5-flash"
pnpm --filter juhe-ai-backend test:gemini-cli-real-gateway

Remove-Item Env:\JUHE_REAL_GEMINI_OPENAI_CHAT_API_KEY, Env:\JUHE_REAL_GEMINI_OPENAI_CHAT_BASE_URL, Env:\JUHE_REAL_GEMINI_OPENAI_CHAT_MODEL, Env:\JUHE_REAL_GEMINI_API_KEY, Env:\JUHE_REAL_GEMINI_BASE_URL, Env:\JUHE_REAL_GEMINI_CLI_MODEL -ErrorAction SilentlyContinue
```

如果第三方中转只开放 `gemini-3.5-flash-antigravity`、`gemini-3.5-flash-antigravity-ultra` 等自定义型号，不能把这些型号加入 Gemini 官方内置供应商模型目录；应由用户在 `gemini` 供应商下创建自定义模型，并绑定对应账号或模型映射后再测试。

验收重点：

- `gemini-cli` 请求命中本地 `/v1beta/models/{model}:generateContent` 或 `:streamGenerateContent`。
- 本地 API Key 可以通过 `x-goog-api-key` 或 `Authorization` 认证。
- 上游收到的是账户 Gemini API Key，不是本地 Key。
- 流式输出能被 `gemini-cli --output-format stream-json` 正常解析。
- `gemini_cli` 专属响应策略只影响 CLI 客户端画像，普通 Gemini 请求不触发换账号。
- 工具调用、function call、图片 / 文件输入不被 OpenAI adapter 改写。
- Gemini native 到 Chat bridge 只在混合供应商账户命中时改写请求体；未命中混合供应商账户的 Gemini native 请求仍走 Gemini 原生上游，不按模型名猜测 Chat 上游。
- 使用记录和审计保存 Gemini native protocol / endpoint / downstream model / upstream model / usage。

## 模型目录

Gemini 模型目录必须单独维护在 `providerCode = gemini` 下。

当前内置目录按 `2026-07-15` Google 官方页面快照基线维护，2026-10 补全/复核/核对/取证批逐项以官方 Models / Pricing / Deprecations 页原文回正与扩充（计价与能力事实源见 `backend-go/projects/gateway/internal/pricing/data_gemini.go` 行注释），现收录 31 行：

- 文本 / 多模态生成模型（14 行）：`gemini-omni-1.1-flash`（官方定位视频生成/编辑，价格按官方 GA=Preview 同价落 `$1.50` 统一输入 / `$9.00` text 输出）、`gemini-3.8-live`（Live 实时音频对话）、`gemini-3.8-flash`、`gemini-3.7-flash`、`gemini-3.6-flash`、`gemini-3.5-flash`、`gemini-3.5-flash-lite`、`gemini-3.1-pro-preview`、`gemini-3.1-pro-preview-customtools`、`gemini-3-flash-preview`、`gemini-3.1-flash-lite`、`gemini-2.5-pro`、`gemini-2.5-flash`、`gemini-2.5-flash-lite`。
- Embedding 模型：`gemini-embedding-2`。`gemini-embedding-001` 已于 `2026-07-14` shutdown，不再进入当前可用目录。
- 图像生成模型（3 行，mode=image_generation、走 generate_content 出图）：`gemini-3.1-flash-image`（Nano Banana 2）、`gemini-3-pro-image`（Nano Banana Pro）、`gemini-3.1-flash-lite-image`（Nano Banana 2 Lite）；按 image-token 价计费（`OutputCostPerImageToken`）。
- 语音合成模型（5 行，audio_speech 协议）：`gemini-3.8-flash-tts`、`gemini-3.8-flash-lite-tts`、`gemini-3.1-flash-tts-preview`（官方标 legacy）、`gemini-2.5-flash-preview-tts`、`gemini-2.5-pro-preview-tts`。
- 转写 / 实时翻译模型（3 行）：`gemini-3.5-transcribe`、`gemini-3.5-transcribe-live`、`gemini-3.5-live-translate-preview`（Live API speech-to-speech 翻译，realtime 面）。
- 视频生成模型（5 行，video 协议）：`veo-3.0-generate-preview`（已 shutdown 2025-11-12）、`veo-3.0-fast-generate-preview`（同上）、`veo-3.1-fast-generate-preview`、`veo-3.1-generate-preview`、`veo-3.1-lite-generate-preview`；按秒价计费（`VideoOutputCostPerSecond` 主档）。

不收录规则：

- 第三方中转自定义型号，例如 `gemini-3.5-flash-antigravity`、`gemini-3.5-flash-antigravity-ultra`，不是 Google 官方 Gemini API model ID，必须由用户按自定义模型添加。
- Google 官方页面上尚未补齐对应 endpoint family、usage 与响应语义的专用模型（Imagen、Lyria、Robotics，及端点面未建的 Live Translate 等），在补齐前不加入目录；已补齐的 Veo（video 面）、TTS / transcribe（audio 面）按上表收录。
- 已 shutdown 或官方模型页不再作为当前可用模型展示的历史 ID 不进入默认可见目录；如需历史计价，只能作为隐藏计价项并写明 shutdown date。

字段要求：

- `providerCode = gemini`。
- `model` 使用官方模型 ID，保留连字符和大小写。
- 文本生成模型的 `supportedApiProtocols` 按 Google 官方端点表记录 `chat_completions`、`generate_content`、`stream_generate_content`、`count_tokens` 和已确认支持的 `interactions`；`chat_completions` 仅表示可作为 Gemini OpenAI Chat 档案上游，不表示 Gemini native 可接收 OpenAI 请求。`gemini-3.1-pro-preview-customtools` 当前不因同族名称自动继承 `interactions`。
- Embedding 模型按能力填 `embed_content`。
- `contextWindowTokens`、`maxOutputTokens`、`releaseDate`、`shutdownDate` 以官方模型文档或 Models API 为准；不确定时留空，不编造。
- 官方价格按 Google Pricing 页 Standard / Priority / Flex 分档记录；Gemini Pro 的 `<=200k` / `>200k` 输入分档通过长上下文阈值和倍率计费。Interactions 的 token usage 复用 Gemini 语义，但远端步骤 / 工具执行费用若有单独价格，当前 schema 不能单独落账。
- Gemini native 模型不进入官方 Anthropic 目录；Gemini OpenAI Chat 档案作为 `protocolCode = openai` 的直连档案，会进入 OpenAI-compatible 协议模型池，供普通 Chat 直连和后续混合供应商账户选择真实上游模型。
- `GET /v1beta/models` 默认由本地目录返回，不在网关热路径请求上游。用户手动刷新账户草稿时，服务端受控请求会携带内部标记，并对 Gemini API Key 或 AI Studio OAuth 账户转发到其自身上游 `/v1beta/models`；Code Assist、Google One 等 Cloud Code runtime 账户仍只承接生成请求。

## usage 与计费

Gemini native usage 语义不能按 OpenAI `prompt_tokens/completion_tokens` 或 Anthropic cache 字段硬套。

初始字段映射建议：

| Gemini 字段 | 本地语义 |
| --- | --- |
| `usageMetadata.promptTokenCount` | 输入 token |
| `usageMetadata.candidatesTokenCount` | 输出 token |
| `usageMetadata.totalTokenCount` | 总 token |
| `usageMetadata.cachedContentTokenCount` | 缓存命中 / cached content token |
| `usageMetadata.thoughtsTokenCount` | thinking / reasoning token |
| `usageMetadata.toolUsePromptTokenCount` | 工具相关输入 token |
| `usageMetadata.promptTokensDetails[]` | 多模态输入明细 |
| `usageMetadata.candidatesTokensDetails[]` | 多模态输出明细 |
| `metadata.total_usage.input_tokens` / `output_tokens` / `thought_tokens` / `cached_tokens` | Interactions JSON / SSE 的累计输入、输出、思考和缓存 token 快照 |

策略：

- 使用记录保存 `usage_semantic = gemini`。
- 保存 Gemini 原生 usage 摘要，保留未知 usage 字段的有界 raw 片段用于后续修正。
- 成本按 `providerCode = gemini` 和实际计价模型查找。
- 缓存、thinking、多模态 token 不要折叠成普通 input / output 后丢失来源。
- Interactions 的 `total_*_tokens` 与 GenerateContent `usageMetadata` 统一归一到 Gemini usage semantic；步骤事件和终止状态只作为响应语义，不重复计费。
- 业务统计、趋势和 TopN 仍必须由 worker 增量聚合，不在 API 路由扫描明细。

## 分组、授权与 API Key 路由

默认只创建一个默认分组：默认 Gemini 分组（按供应商命名，不绑定供应商）。Gemini native 和 Gemini OpenAI Chat 的差异由账户接入类型和 `connection_preset_code`（`provider_protocol_profile_id` 由其派生）表达，不拆成多个默认分组。

规则：

- 分组不绑定供应商（`groups.provider_code` 已删除），Gemini 账户可加入任意普通分组。
- Gemini OpenAI Chat 账户真实能力仍是 Chat Completions，由账户协议档案和 endpoint mode 过滤。
- API Key 可以选择绑定多个分组的路由策略（分组可按供应商命名，但本身不绑定供应商）。
- Gemini native 请求通过路径协议和路径模型定位 Gemini 供应商，再在当前本地 API Key 所选路由策略已绑定的分组内按账户连接预设、endpoint mode、支持模型和模型映射调度。
- Gemini native `generateContent` / `streamGenerateContent` 请求只按 Gemini native 账户直连调度；混合供应商账户已随 2026-11-05 退役，不再存在由其承接 Chat / Anthropic 上游的路径。
- OpenAI Chat 请求不会因为模型名是 `gemini-*` 就自动进入 Gemini native 账户；如要用 Gemini 官方 OpenAI compatibility，必须命中 Gemini OpenAI Chat 账户。
- （已随 2026-11-07 退役）Codex / Responses 请求不再承接 Gemini Chat 上游（原“普通 Gemini OpenAI Chat 账户声明 `responses -> chat_completions`”路径已删除）；API Key 只绑定能调度到账户所在分组的策略路由。
- 跨协议映射已整体退役：Anthropic Messages 不桥接到 Gemini OpenAI Chat，Gemini native 不桥接到 Responses / Chat Completions / Anthropic Messages；仅保留 Gemini native 同族归一 `stream_generate_content → generate_content`。
- 模型不匹配、端点不支持、本地认证失败、额度不足和分组无账号都不写 Gemini 账号状态。

## 账号测试

Gemini 账户测试必须复用真实网关链路。

测试请求：

```json
{
  "contents": [
    {
      "role": "user",
      "parts": [
        { "text": "请只回复 OK" }
      ]
    }
  ],
  "generationConfig": {
    "maxOutputTokens": 16
  }
}
```

测试要求：

- 测试路径使用 `/v1beta/models/{model}:generateContent`。
- 新建账户的检查模型由创建事务在最终支持模型集内解析（首个声明该检查形态的模型，无声明时回落首个支持模型）；用户可在表单支持模型中选择其他 Gemini 文本模型作为账户检查模型。
- 测试请求必须走账户绑定代理。
- 人工测试成功或失败都不改写账户状态、检查模型、调度、冷却或最近错误。
- `pending_test` 账户由后台检查成功后进入正常调度，人工测试不负责激活。
- 停用账户测试只保留诊断，不自动恢复停用状态。

## 易遗漏风险矩阵

| 风险点 | 易出错表现 | 约束 |
| --- | --- | --- |
| 协议误混 | `/v1beta/models/*:generateContent` 被 OpenAI adapter 解析 | Gemini native 必须有独立 ProtocolDriver |
| 本地 Key 泄漏 | query `key` 或 `x-goog-api-key` 原样打到上游 | 本地认证后必须替换为账户 Key |
| OpenAI 映射误扩散 | OpenAI Chat 请求自动翻译成 Gemini native | 不做 Gemini 专属协议映射；OpenAI 客户端走 Gemini OpenAI Chat 直连档案 |
| 模型来源错误 | 只从请求体 `model` 找 Gemini 模型 | Gemini native 模型来自路径 `{model}` |
| SSE 事件错误 | 把 Gemini SSE 改成 OpenAI chunk 或要求 `[DONE]` | Gemini SSE 透传 `data: JSON`，不合成 OpenAI 事件 |
| usage 口径错误 | `totalTokenCount` 又叠加 prompt / candidates 导致重复 | 按 Gemini usage semantic 单独归一 |
| Files 上传爆内存 | resumable upload 先完整读入内存 | 必须按 stream / 分块窗口处理 |
| OAuth runtime 走错链路 | Code Assist token 发到 Developer API，或 AI Studio token 发到 Cloud Code | 必须按 `credentials.oauth_type` 选择 runtime；旧凭据只按 `project_id` 做受控兼容判断 |
| Vertex 混入 | Vertex AI Base URL / project / location 和 Gemini API Key 账户混用 | Vertex 后续单独档案 |
| 模型目录不稳定 | 把 preview / shutdown 模型永久硬编码 | 目录按官方文档和 Models API 清洗，有 shutdown date 的到期隐藏 |

## 实施清单

- 新增 `gemini` 供应商种子。
- 新增 `protocolCode = gemini`、`protocolVersion = v1beta`。
- 新增 `profile_gemini_native_v1beta`、`profile_gemini_openai_chat_v1beta` 和默认 Gemini 分组。
- 新增 Gemini native ProtocolDriver：路径识别、模型提取、本地错误 shape、JSON / SSE 语义帧、Gemini 模型列表响应。
- 新增 Gemini ProviderDriver：凭据归一化、Base URL 拼接、`x-goog-api-key` 上游认证、query `key` 清理、账号测试请求。
- 新增三模式 Google OAuth 托管授权：capabilities、PKCE、授权码换取、Refresh Token、直接 Access Token、手动刷新和重新授权；凭据显式保存 `oauth_type`、project、tier 和模式 client。
- 新增 Code Assist runtime：Code Assist / Google One 请求包装、Cloud Code SSE 解包和非流式聚合；AI Studio 继续使用 Gemini native Developer API。
- 前端账户创建支持 Gemini API Key、三模式 Google OAuth、Base URL、endpoint modes，并区分 Gemini 原生和 Gemini OpenAI Chat。
- 网关本地认证支持 `Authorization`、`x-goog-api-key`、query `key`。
- 新增 Gemini native response semantic：文本、thought、functionCall、functionResponse、inlineData、fileData、finishReason、safetyRatings、promptFeedback、usageMetadata。
- 新增 Gemini Interactions response semantic：JSON `interaction/steps`、SSE JSON `event_type`、`interaction.completed` / `interaction.failed` 和 `metadata.total_usage` 累计 usage。
- 新增 Gemini 模型目录和价格目录。
- 新增 `usage_semantic = gemini`。
- Gemini OpenAI Chat 档案使用 OpenAI usage semantic；（已随 2026-11-07 退役）原“显式 `responses -> chat_completions` 模型别名启用 Responses-to-Chat bridge”已删除。Gemini native 到 Chat bridge 仅在后续混合供应商账户命中时生效的设计已随 Hybrid 退役失效，并在下游还原 Gemini JSON / SSE 的行为只保留于历史截面。
- mockai 覆盖 JSON、SSE、countTokens、模型列表、Gemini error object、流内坏 chunk、usage。
- 新增 Google OAuth 协议契约、Code Assist runtime、token refresh、Interactions 定向回归，以及真实 Gemini OpenAI Chat E2E 和真实 `gemini-cli` E2E；真实 E2E 仍需用户提供可用账号和网络条件，不能用 mock 结果替代。
- 更新导入协议、接口契约、[PostgreSQL 与 Redis 高性能模式设计](PostgreSQL与Redis高性能模式设计.md)（原 SQLite 存储说明，已随 2026-10-25 存储收口退役）、模型目录清洗、模型价格和测试说明。

## 验证要求

正式落地后至少覆盖：

- 默认创建 Gemini API Key 账户后落到 `profile_gemini_native_v1beta`；显式选择 Gemini OpenAI Chat 时落到 `profile_gemini_openai_chat_v1beta`。
- 新 Gemini native API Key / AI Studio OAuth 账户使用 native 档案 endpoint modes；Code Assist / Google One 强制只有 `generate_content_json/generate_content_sse`；新 Gemini OpenAI Chat 账户默认 `chat_json/chat_sse`。
- Gemini 账户可加入任意普通分组（分组不绑定供应商），协议档案由账户接入类型决定。
- 本地 `x-goog-api-key`、`Authorization` 和 query `key` 都可作为本地 API Key 认证来源。
- API Key 账户上游请求使用账户 `x-goog-api-key`；AI Studio OAuth 使用 Bearer token 和可选 `x-goog-user-project`；Code Assist / Google One 使用 Bearer token、Project wrapper 和 Cloud Code runtime，均不泄漏本地 Key 或 Refresh Token。
- `pnpm --filter juhe-ai-backend test:gemini-oauth-protocol-contract` 覆盖三模式 capabilities、client、redirect、scope、PKCE、凭据和管理 / 个人路由。
- `pnpm --filter juhe-ai-backend test:gemini-code-assist-runtime` 覆盖 runtime 分流、请求包装、SSE 解包、JSON 聚合和 AI Studio 不误入 Cloud Code。
- `pnpm --filter juhe-ai-backend test:gemini-google-oauth-token` 覆盖请求前 token 刷新、单飞和代理边界。
- `POST /v1beta/models/gemini-3.5-flash:generateContent` JSON 返回 Gemini 原生 response。
- `POST /v1beta/models/gemini-3.5-flash:streamGenerateContent?alt=sse` 能增量转发 SSE。
- `POST /v1beta/models/gemini-3.5-flash:countTokens` 返回 Gemini token count shape。
- `POST /v1beta/interactions` 返回 Interaction JSON；body `stream: true` + `Accept: text/event-stream` 时返回带 JSON `event_type` 的 SSE，且上游 URL 不追加 `alt=sse`。`GET /v1beta/interactions/{id}?stream=true` 进入 SSE 请求元数据、客户端协议画像和 `interactions_sse` endpoint mode；DELETE 2xx 空 body 成功，`POST /v1beta/interactions/{id}/cancel` 可透传。
- `GET /v1beta/models` 返回本地 Gemini 模型目录。
- Function calling、thought、inlineData、fileData、safetyRatings、promptFeedback、usageMetadata 不被 OpenAI / Anthropic 适配器破坏。
- OpenAI Chat 请求不会自动路由到 Gemini native。
- （已随 2026-11-07 退役）Codex / Responses 使用 Gemini OpenAI Chat 的显式 `responses -> chat_completions` 模型别名路径已删除；Anthropic Messages 不允许映射到普通 Gemini OpenAI Chat 账号。
- `gemini-cli` 通过 `GOOGLE_GEMINI_BASE_URL` 真实调用本项目成功。

## 官方资料

- Gemini API 文档入口：<https://ai.google.dev/gemini-api/docs>
- Interactions API：<https://ai.google.dev/api/interactions>
- Generate content API：<https://ai.google.dev/api/generate-content>
- Text generation：<https://ai.google.dev/gemini-api/docs/text-generation>
- Function calling：<https://ai.google.dev/gemini-api/docs/function-calling>
- OpenAI compatibility：<https://ai.google.dev/gemini-api/docs/openai>
- Files API：<https://ai.google.dev/gemini-api/docs/files>
- Context caching：<https://ai.google.dev/gemini-api/docs/caching>
- Embeddings：<https://ai.google.dev/gemini-api/docs/embeddings>
- Token counting：<https://ai.google.dev/gemini-api/docs/token-counting>
- Models：<https://ai.google.dev/gemini-api/docs/models>
- OAuth：<https://ai.google.dev/gemini-api/docs/oauth>
- Interactions API：<https://ai.google.dev/gemini-api/docs/interactions-overview>
- Live API：<https://ai.google.dev/gemini-api/docs/live>
- Gemini CLI GitHub：<https://github.com/google-gemini/gemini-cli>
