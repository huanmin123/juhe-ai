# Kimi（moonshot）账号接入

> 状态：**已实施（代码/seed/目录/前端/测试），真实 Key 三协议面/余额/缓存冒烟通过；OAuth 退场与协议单选改造已于 2026-11-30 完成并合并**（2026-11-30）。2026-11-30 用户裁决：只接 API Key 账户；第一版接 OpenAI Chat、OpenAI Responses、Anthropic Messages 三套文本面；`vendor_code` 使用 `moonshot`，显示名「Kimi」。registry、目录、seed、gateway 认证/额度/计价、J1 探针、前端常量与文档已落地；合并树 `shared/contracts`（32/39 计数与 fingerprint）、`gateway/internal/accounts`、`jobs/internal/accounthealth` 测试与五模块构建均通过。隔离 rev39 库的网关路径 e2e 已验证两面账户创建、profile 派生、协议预筛、上游 URL/Bearer 与 usage 落库（占位 Key 收上游 401）；仅「真实 Key 经网关的成功链路（tokens/成本/缓存计价）」因凭据未持久化待补。`kimi-k3.1-pro-highspeed` 在该 Key 上 404（官方在售、账户权限待确认），余额不足 429 未实弹。

## 范围

本文记录 Kimi（月之暗面）作为第十家真实厂商接入的供应商身份、连接预设、账户形态、凭据与认证、上游协议差异、模型目录、计价口径、探针与验收标准。

已取证的官方事实（2026-11-30）：

- 开放平台文档域名已由 `platform.moonshot.cn` 301 至 `platform.kimi.com`；国际站为 `platform.kimi.ai`，两站 API Key 不互通。
- 国内站 API 根为 `https://api.moonshot.cn`，认证统一为 `Authorization: Bearer <MOONSHOT_API_KEY>`。
- OpenAI Chat：`POST /v1/chat/completions`。
- 原生 Responses：`POST /v1/responses`，当前仅 `kimi-k3.1-pro`、`kimi-k3.1-pro-highspeed`、`kimi-k3`。
- Anthropic Messages 兼容面：Base 指向 `https://api.moonshot.cn/anthropic`，路径 `/v1/messages`；**认证是 Bearer，不是 `x-api-key`**，与官方 Anthropic 及其他兼容供应商不同。
- 在售模型为 `kimi-k3.1-pro`、`kimi-k3.1-pro-highspeed`、`kimi-k3`；`kimi-k2.6`、`kimi-k2.7-code(-highspeed)` 已停止向新用户开放并计划 2026-12 底下线；`moonshot-v1-*` 与 `kimi-k2-*` 早期系列已下线。
- K3 系列上下文 1,048,576 tokens；Chat 的 `max_completion_tokens` 默认 131072、最大 1048576，Responses 的 `max_output_tokens` 同为默认 131072、最大 1048576。
- `reasoning_effort` 仅 `low/high/max`（默认 `max`）；`temperature` 锁定 `1.0`、`top_p` 锁定 `0.95`、`n` 锁定 `1`、`presence_penalty` / `frequency_penalty` 锁定 `0`，传入其他值上游报错。
- 视觉：`kimi-k3.1-pro` 与 `kimi-k3` 支持文本、图片、视频输入；图片格式 jpeg/png/gif/webp/bmp/heic/heif（SVG 拒绝），视频格式 mp4/mpeg/mov/avi/x-flv/mpg/webm/wmv/3gpp；**不支持公网 URL**，只接受 base64 data URL 或 `ms://<file-id>`（文件先经 `POST /v1/files` 上传，purpose=`image`/`video`）；请求体上限 100MB。Messages 与 Responses 文档只声明图片输入，视频输入仅在 Chat 面取证。
- 自动前缀缓存：Chat/Responses 用 `prompt_cache_options: {mode:"implicit", ttl:"5m"|"1h"}`，Messages 用顶层 `cache_control: {type:"ephemeral", ttl:"5m"|"1h"}`；不传默认 5m。缓存写（5m/1h）与命中分别计价，命中价为未命中价的 1/10；Batch API 标准价 60%。
- usage 字段：Chat `prompt_tokens_details.cached_tokens` / `cache_write_tokens`；Responses `input_tokens_details.cached_tokens` / `cache_write_tokens`；Messages 的 `input_tokens` **不含缓存**，缓存走 `cache_read_input_tokens` / `cache_creation_input_tokens`，并按 `cache_creation.ephemeral_5m_input_tokens` / `ephemeral_1h_input_tokens` 细分。Chat 流式需 `stream_options.include_usage=true` 才在最后 chunk 返回 usage。
- 官方人民币定价（每 1 MTok，2026-11-30 定价页渲染取证）：`kimi-k3.1-pro` 输入 ¥13 / 输出 ¥68 / 缓存命中 ¥1.30 / 缓存写 5m ¥13 / 缓存写 1h ¥26；`kimi-k3.1-pro-highspeed` ¥26 / ¥136 / ¥1.30 / ¥26 / ¥52；`kimi-k3` ¥20 / ¥100 / ¥2.00 / ¥20 / ¥40。
- 限速按累计充值分 Tier0–Tier5：Tier0（¥0）并发 1 / RPM 3 / TPM 500,000 / TPD 1,500,000；Tier1（¥50）15 / 100 / 2,000,000 / 无限；Tier2（¥100）40 / 100 / 3,000,000 / 无限；Tier3（¥500）50 / 200 / 3,000,000 / 无限；Tier4（¥5,000）60 / 200 / 4,000,000 / 无限；Tier5（¥20,000）100 / 300 / 5,000,000 / 无限。最低充值 ¥10，新用户 ¥15 代金券（Highspeed 不适用）。
- 错误码：无 402。余额不足/欠费是 **429 `exceeded_current_quota_error`**；另有 429 `rate_limit_reached_error`（并发/RPM/TPM/TPD）、429 `engine_overloaded_error`、400 `content_filter` / `invalid_request_error`、401 `invalid_authentication_error` / `incorrect_api_key_error`、403 `permission_denied_error`、404 `resource_not_found_error`、499/500/503/504（504 为服务端 900 秒无响应）。
- 扩展端点：`GET /v1/models`（含 `context_length`、`supports_image_in`、`supports_video_in`、`supports_reasoning`）、`GET /v1/users/me/balance`（人民币：`available_balance` / `voucher_balance` / `cash_balance`）、`POST /v1/tokenizers/estimate-token-count`（token 估算，非 Anthropic count_tokens）、files、batch、服务端 `web_search`。
- 联网搜索按次计费：`/v1/tools/search` ¥0.01/次、`/v1/tools/search_pro` ¥0.015/次、`/v1/tools/fetch` ¥0.01/次、Responses `web_search` 工具 ¥0.03/次。
- 官方文档索引与端点一览中**没有** embeddings、rerank、图像/音频/视频生成，也没有 Anthropic `/messages/count_tokens`；本设计按「不具备这些能力域与 mode」处理。

结论：

- 新增供应商 `moonshot`（显示名 Kimi），连接 driver 与 vendor 同名；账户只使用 API Key 凭据。
- 两条连接预设：`moonshot_openai_v1`（OpenAI Chat + Responses）与 `moonshot_anthropic_v1`（Anthropic Messages），均只承接 `chat` 能力域。
- 不接 OAuth：Kimi Code 的 device flow 仅能在第三方实现中确认（`auth.kimi.com` + `api.kimi.com/coding`），官方开放平台文档未公开该授权流程，服务端中转许可未核验；按用户 2026-11-30 裁决不纳入本次范围。

## 非目标

- Kimi Code / Kimi for Coding 订阅的 OAuth 设备码账户、`api.kimi.com/coding` 编码套餐端点。
- Kimi 的 files、batch、hosted agents、web search 服务端工具的对外代理面。
- embedding、rerank、image、audio、video 五域账户与媒体适配。
- 跨协议映射与新协议面：两条预设各自同族直连，复用 `openai_v1` 与 `anthropic_v1`。
- 自动同步 Kimi 上游模型目录到本地目录（`GET /v1/models` 仅用于账户草稿的手动模型发现，沿用现有目录同步边界）。

## 供应商与注册表

```text
vendor_code            = moonshot
connection_driver_code = moonshot
显示名                  = Kimi
账户唯一形态            = vendorCode + protocolFamily + capabilityDomain
                        + 单连接(moonshot_openai_v1 | moonshot_anthropic_v1, baseUrl)
                        + API Key 凭据 + supportedModels[] + healthCheckModel
```

### 连接预设

| preset | 协议面 | 默认 Base URL（版本根） | operation templates | mode 词表 |
| --- | --- | --- | --- | --- |
| `moonshot_openai_v1` | `openai_v1` | `https://api.moonshot.cn/v1` | `POST /chat/completions`、`POST /responses` | `chat_json`、`chat_sse`、`responses_json`、`responses_sse` |
| `moonshot_anthropic_v1` | `anthropic_v1` | `https://api.moonshot.cn/anthropic/v1` | `POST /messages` | `messages_json`、`messages_sse` |

- profile 身份分别为 `profile_moonshot_openai_v1`、`profile_moonshot_anthropic_v1`，由 registry 唯一派生，不另建对照表。
- 默认协议档案为 `moonshot_openai_v1`（`connectorDefaultPresetByVendor`）。
- `messages_json` / `messages_sse` 的 `messages` 指纹按 Anthropic 协议面处理；不给 `message_token_counting`——2026-11-30 真实 Key 实测 `POST /anthropic/v1/messages/count_tokens` 返回 404 `url.not_found`，确认不可用。
- `responses_json` / `responses_sse` 只进 preset 词表；实际候选由模型目录行的 mode 声明精确筛选（仅 K3 三款）。
- 两条 preset 均为 chat 域，`ConnectivityProbe` 登记为 `nil`：chat 域人工测试与健康检查走真实模型探针（J1），与 `glm_coding_anthropic_v1` 同形态，不登记媒体探测规格。

### 注册表计数与指纹

- OAuth 退场与协议单选批后，账户不再有类型维度；连接组合按 `(driver, preset, domain)` 计。
- 允许连接组合 `30 → 32`（两条 preset × chat 域）；chat 域单 mode 组合 `33 → 39`（OpenAI 面 4 个、Anthropic 面 2 个）。
- registry fingerprint 随 tuple 变化，必须同步更新 `connector_registry_test` 的计数、tuple 清单与 fingerprint 钉值；不得只改期望值放行。

### vendor × domain 默认矩阵

| 域 | 默认声明 |
| --- | --- |
| `chat` | `kimi-k3.1-pro`、`kimi-k3.1-pro-highspeed`、`kimi-k3`（exact） |
| `embedding` / `rerank` / `video` / `audio` / `image` | `no_default`（官方文档索引无对应 API） |

## 账户创建形态

前端「添加账户」选择 Kimi 后，第二步按协议单选（选项由 connector options 按 vendor × capabilityDomain 派生）；Kimi 在同一 chat 域下有两个协议族，因此呈现两项：

| 页面协议选项 | protocolFamily | preset | 默认 Base URL | 默认检查模型 |
| --- | --- | --- | --- | --- |
| OpenAI（Chat / Responses） | `openai` | `moonshot_openai_v1` | `https://api.moonshot.cn/v1` | `kimi-k3.1-pro` |
| Anthropic（Messages） | `anthropic` | `moonshot_anthropic_v1` | `https://api.moonshot.cn/anthropic/v1` | `kimi-k3.1-pro` |

保存规则：

- `(vendorCode=moonshot, capabilityDomain=chat, protocolFamily)` 由 registry 唯一解析 preset；创建、PATCH、导入均不再接收 `type`、`accountType`、`oauthType`、`connections[]`、`providerProtocolProfileId`、`endpointModes` 或健康检查连接三件套。
- 凭据只保存单一 `api_key`（必填、敏感；原「多 API Key 放在凭据 JSON 的 Key 池结构内」已随 2026-12-10 多 key 退役删除，账户凭据恒单 Key），不出现 base_url。
- 新建账户默认 `pending_test`，人工测试或真实模型探针通过后才参与调度。
- `base_url` 允许改为同协议代理地址，但必须继续通过 SSRF 与 base URL 路径校验；Base URL 语义为版本根，最终 URL 为 `TrimRight(base_url,"/")` 直拼 `/chat/completions`、`/responses` 或 `/messages`，不做版本段补插。
- 端点形态（chat 域）由 `AllowedEndpointModes(domain, preset)` 自动派生并写入连接行，不再由调用方选择：OpenAI 面 `chat_json`、`chat_sse`、`responses_json`、`responses_sse`，Anthropic 面 `messages_json`、`messages_sse`。
- 编辑时协议只读；切换接入档需要删除重建账户。

## 凭据与认证

- OpenAI 面：沿用 OpenAI v1 driver 的 `Authorization: Bearer <api_key>`。
- Anthropic 面：`applyAnthropicUpstreamAuthHeaders` 默认写 `X-Api-Key`；Kimi 的 `moonshot_anthropic_v1` 必须走 **Bearer API Key** 分支（与 `glm_coding_anthropic_v1` 同模式），不能走 `X-Api-Key`。`anthropic-version` 默认 `2023-06-01`。
- 档案判据来源：`accounts.provider_protocol_profile_id` 列已退役，网关装配账户 secret 时由唯一连接 `connection_preset_code` 经 `contracts.PresetProfileID` 派生（`chain_accounts_secret.go`）；Kimi Anthropic 的 Bearer 分支、缓存计价覆盖与 mode 收窄都读这个派生值。
- 不注入 Anthropic OAuth 身份头、不写 OpenAI 组织头；认证失败按现有 401/403 语义处理。

## 能力域与 endpoint mode

- 只注册 `chat` 能力域；不新增能力域、不扩媒体 lane。
- OpenAI preset 的 chat lane 交集为 4 个 mode，Anthropic preset 为 2 个 mode；连接级 modes 由 `AllowedEndpointModes` 自动派生，不接收调用方提交。
- 模型目录行 `supportedAPIProtocols` 覆盖三面：`chat_completions`、`responses`、`messages`；候选过滤按账户 preset 派生 mode 与目录协议交集决定。
- 五域账户不可创建；写面收到五域组合按 `connection_capability_unsupported` 拒绝。

## 上游协议差异与驱动边界

### 采样参数锁定（定案：不做专项，如实透传）

K3 系列要求 `temperature=1.0`、`top_p=0.95`、`n=1`、`presence_penalty=0`、`frequency_penalty=0`，传入其他值上游报错；官方建议不要显式传入。

2026-11-30 用户裁决「不做专项」：网关不做 Moonshot 专属的参数改写、删除或收敛，客户端提交什么就透传给上游；客户端传 `temperature=0.7` 等非法值时，Kimi 返回的 400 原样透传，不改变业务行为。探针/检查请求不携带这些参数，避免健康检查被参数锁定拒绝。若后续出现大规模客户端失败，再单独立项评估兼容收敛。

### Responses 兼容边界

Kimi Responses 与 OpenAI Responses 存在明确差异：

- 不支持 `previous_response_id`，返回固定 `null`；`conversation` 固定 `null`；`store` 固定 `false`；`background` 固定 `false`。
- `tool_choice` 仅支持 `auto`；`reasoning` 只有 `effort`（`low/high/max`）。
- `input` 只声明文本与图片；图片必须是 data URL，不支持公网 http(s) URL，文档未列 `ms://` 文件引用。
- 工具仅 `function`、`namespace`、`custom`（仅 `apply_patch`）、`web_search`；`web_search` 由服务端执行，¥0.03/次。
- `max_output_tokens` 默认 131072、最大 1048576；达到上限时 `status=incomplete`、`incomplete_details.reason=max_output_tokens`。
- Chat 面的 `tool_choice` 支持 `auto` / `none` / `required`，Messages 面支持 `auto` / `any` / `none`，三面的工具语义不同，网关不做跨面翻译。

网关按现有 Responses 透传链处理，不做本地桥接、不模拟不支持字段；客户端使用不支持字段时保留上游错误。2026-11-30 真实 Key 实测 `previous_response_id` 返回 400 `invalid_request_error`（"responses are stateless (store=false) and cannot be chained"）；网关按既定裁决不做 driver 侧裁剪，错误原样透传。Codex 客户端画像若依赖响应链，需要客户端侧关闭链式调用，网关不伪造支持。

### usage 口径

- Chat：`usage.prompt_tokens` 是总输入，`usage.prompt_tokens_details.cached_tokens` 与 `usage.prompt_tokens_details.cache_write_tokens` 是其中互斥的缓存读/写部分；**未缓存部分 = prompt_tokens − cached_tokens − cache_write_tokens**。直接按 `prompt_tokens` 全量乘输入价再叠加缓存价会重复计费。
- Responses：`usage.input_tokens` 是总输入，缓存字段为 `usage.input_tokens_details.cached_tokens` / `cache_write_tokens`，拆分口径同 Chat。
- Messages：`usage.input_tokens` **不含缓存**；总输入 = `input_tokens + cache_read_input_tokens + cache_creation_input_tokens`；缓存写再按 `usage.cache_creation.ephemeral_5m_input_tokens` 与 `ephemeral_1h_input_tokens` 分档计价。不能复用 OpenAI 的「input 含缓存」归一。
- Chat 流式需 `stream_options.include_usage=true` 才在最后 chunk 返回 usage；客户端未开启时按现有「usage 缺失」口径处理（0 计费 + `usage_missing` 标记），不虚构 usage。
- 计价：缓存命中按 `cacheReadInputTokenCost`；缓存写 5m 按 `cacheCreationInputTokenCost`、1h 按 `cacheCreationInputTokenCostAbove1hr`；未缓存输入按 `inputCostPerToken`。Batch 60% 折扣不在网关侧建模，目录注记留档。
- 落地方式（2026-11-30 实施）：计价引擎按 provider 选择 policy，同一 vendor 无法按协议面区分缓存语义；`moonshot` policy 采用 OpenAI 面语义（`input` 含缓存），网关在 Anthropic Messages 面通过请求级 `CacheAccounting=excluded` 覆盖，使 `input_tokens` 按未缓存部分计价、缓存读/写各计一次。该字段为空时保持 provider policy，其他供应商行为不变。
- 真实 Key 实测（2026-11-30，`kimi-k3`，同一约 1.7k token 长前缀连续两次）：
  - Chat：两次 `prompt_tokens` 均为 1706；第一次 `prompt_tokens_details.cache_write_tokens=1536`，第二次 `cached_tokens=1536`、`cache_write_tokens=0`。未缓存输入 = 1706 − 1536 = 170，证明 OpenAI 面「input 含缓存」。
  - Responses：两次 `input_tokens=1706`、`input_tokens_details.cached_tokens=1536`，口径同 Chat。
  - Messages：第二次 `input_tokens=170`、`cache_read_input_tokens=1536`，同时带兼容字段 `prompt_tokens=1706`；网关必须读 `input_tokens` 并以 `CacheAccounting=excluded` 计价，不能读兼容 `prompt_tokens`，否则会把缓存重复计入。
  - 429 普通限流实测返回 `{"type":"rate_limit_reached_error","message":"... RPM rate limit, limit: 3 ..."}`；该类型不得命中额度不足规则。

### 错误语义

- 保持上游 HTTP 状态与 `{error:{type,message}}` 结构，不做统一文案覆盖。
- **Kimi 没有 402**：余额不足/欠费是 429 `exceeded_current_quota_error`。项目系统额度不足规则的 429 分支只认稳定错误码、不认文案；该码已加入 gateway `insufficientQuotaStableCodes`、管理面系统规则投影与 `accountquality` 镜像（2026-11-30 实施）。
- 429 `rate_limit_reached_error`（并发/RPM/TPM/TPD）与 `engine_overloaded_error`（服务端过载）是普通限流/过载，不得命中额度不足规则。
- 400 `content_filter`（内容安全）与 `invalid_request_error`（格式、参数、输入超上下文）按客户端错误处理，不改变账户状态。
- 401 `invalid_authentication_error` / `incorrect_api_key_error`、403 `permission_denied_error`、404 `resource_not_found_error`（模型不存在或无权限）按现有认证/权限/模型语义处理。
- 504 是服务端 900 秒无响应；长请求应引导流式。499 为客户端断开，按既有客户端取消语义处理。
- `insufficient balance` 等文案不作为 429 的唯一依据，必须依赖稳定错误码。

## 模型目录与计价

### 目录行

| upstream_model | 上下文 | 输出上限 | 输入模态 | 输出 | reasoning | 协议面 | 缓存 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `kimi-k3.1-pro` | 1,048,576 | 1,048,576（默认 131,072） | text、image、video | text | low/high/max，默认 max | chat + responses + messages | 是 |
| `kimi-k3.1-pro-highspeed` | 1,048,576 | 1,048,576（默认 131,072） | text、image、video | text | low/high/max，默认 max | chat + responses + messages | 是 |
| `kimi-k3` | 1,048,576 | 1,048,576（默认 131,072） | text、image、video | text | low/high/max，默认 max | chat + responses + messages | 是 |

2026-11-30 真实 Key 的 `GET /v1/models` 实测：三款 K3 均返回 `supports_video_in=true`、`modalities.input=["text","image","video"]`、`supports_reasoning=true`、`context_length=1048576`；因此目录 `inputModalities` 声明 `video`。视频内容本身未做上传实测（官方文档要求 base64 / `ms://`，公网 URL 不保证可用），目录声明只影响展示，不改变请求透传。

`kimi-k3.1-pro-highspeed`：官方定价页 2026-11-30 渲染确认在售（¥26/136/1.30/26/52），但本次测试 Key 的 `/v1/models` 未返回该模型，调用返回 404 `resource_not_found_error`（"Not found the model ... or Permission denied"）。目录保留官方在售行；账户是否能调度以该账户实际 `/v1/models` 与上游响应为准，创建账户时可取消勾选。

### K2 系列（不纳入内置目录）

官方定价页同时列出仍在售的 K2 系列（`kimi-k2.7-code` 6.5/27/1.3、`kimi-k2.7-code-highspeed` 13/54/2.6、`kimi-k2.6` 6.5/27/1.1，单位 ¥/MTok；上下文 262,144；均 `supports_video_in=true`），并标注 K2 系列自 2026-10-31 起停止向新注册用户开放、计划 2026 年 12 月底下线。本次不写入内置目录：官方表格未列缓存写入价与输出上限，且即将下线；如需使用，由账户支持项手填模型名并按未定价/系列参考价处理，目录后续可按官方更新补录。

### 计价（官方人民币价 ÷7.0 落 USD）

| upstream_model | 输入 ¥/MTok | 输出 ¥/MTok | 缓存命中 ¥/MTok | 缓存写 5m ¥/MTok | 缓存写 1h ¥/MTok |
| --- | ---: | ---: | ---: | ---: | ---: |
| `kimi-k3.1-pro` | 13.00 | 68.00 | 1.30 | 13.00 | 26.00 |
| `kimi-k3.1-pro-highspeed` | 26.00 | 136.00 | 1.30 | 26.00 | 52.00 |
| `kimi-k3` | 20.00 | 100.00 | 2.00 | 20.00 | 40.00 |

目录字段映射（`catalogdata/moonshot.json`）：

- `inputCostPerToken` = 输入价 ÷7.0 ÷1e6；`outputCostPerToken` = 输出价 ÷7.0 ÷1e6。
- `cacheReadInputTokenCost` = 缓存命中价 ÷7.0 ÷1e6。
- `cacheCreationInputTokenCost` = 缓存写 5m 价 ÷7.0 ÷1e6；`cacheCreationInputTokenCostAbove1hr` = 缓存写 1h 价 ÷7.0 ÷1e6。
- `sourcePricingCurrency="CNY"`、`sourceExchangeRateToUsd=7`、`sourceExchangeRateDate="2026-11-30"`；`sourcePricingNote` 记录 `platform.kimi.com/docs/pricing/chat` 2026-11-30 渲染取证与 Batch 60% 注记。
- 参考换算值（USD/1M）：`kimi-k3.1-pro` 输入 1.857142857 / 输出 9.714285714 / 命中 0.185714286 / 写 5m 1.857142857 / 写 1h 3.714285714；`kimi-k3.1-pro-highspeed` 3.714285714 / 19.42857143 / 0.185714286 / 3.714285714 / 7.428571429；`kimi-k3` 2.857142857 / 14.28571429 / 0.285714286 / 2.857142857 / 5.714285714。

其余目录规则：

- 不收录 `kimi-k2.6`、`kimi-k2.7-code(-highspeed)`：已停止新用户开放且 2026-12 底下线，收录会导致上线即过期。
- 输入模态定案为 `text`、`image`、`video`（2026-11-30 真实 Key 复核修订）：官方 `/v1/models` 对三款 K3 均返回 `supports_video_in=true` 与 `modalities.input=["text","image","video"]`，模型级目录据此声明 `video`；Messages 与 Responses 文档只声明图片输入，具体协议面是否接受视频以上游响应为准，网关不做协议面级模态过滤，Chat 面视频请求仍按透传处理。
- 工具矩阵：`chat_completions` 与 `messages` 登记 `function_calling`；`responses` 可登记 `function_calling`，但 `web_search` 由服务端执行且按次计费（¥0.03/次），当前计费链只按 token 计价，登记后会出现成功流量零成本，**默认不登记 `web_search`**，待按次计费能力单独立项。
- K3 系列全部支持 1,048,576 上下文；`maxOutputTokens` 填最大可设值 1,048,576，目录/前端需要同时展示默认 131,072 的说明。
- Batch 仅 `kimi-k3.1-pro` 与 `kimi-k3` 支持（标准价 60%），`kimi-k3.1-pro-highspeed` 不支持；目录行注记，不在网关侧建模。

### 种子与不变量

- `pgSeedProviders` 增加一行：`ID/Code=moonshot`、`Name=Kimi`、描述含 OpenAI Chat/Responses 与 Anthropic Messages 两档、`DefaultSupportedModelsJSON` 为三个 K3 模型。
- `connectorVendorDomainDefaults` 增加 `moonshot` 的 chat 默认与其余五域 `no_default`。
- 模型目录 seed 由 `catalogdata/moonshot.json` 重生成到 `model_catalog_data_gen.go`；`provider_defaults_catalog_invariant_test` 必须通过（默认模型在种子目录可见）。
- `vendorinfer` 静态前缀增加 `kimi-` 与 `moonshot-` 映射到 `moonshot`。

## 探针、健康检查与余额

- 健康检查：chat 域 J1 真实模型探针，默认检查模型 `kimi-k3.1-pro`；不发费用型媒体请求。
- 连通性探测：不登记 preset 规格（`nil`），人工连接测试走真实模型请求，符合「非对话账户才用连通性探测」的分层。
- 探针/检查请求不得携带 `temperature`、`top_p`、`n`、`presence_penalty`、`frequency_penalty`；可带小值 `max_completion_tokens` 控制成本，`stream=false`。
- 余额：`GET /v1/users/me/balance` 返回 `code` + `data.available_balance` / `voucher_balance` / `cash_balance`（人民币元）。现有 `accountbalance` 的 custom adapter 已支持 GET + Bearer + JSON Pointer + divisor，可直接配置 `path=/v1/users/me/balance`、`remainingPointer=/data/available_balance`、`divisor=7`，无需新增 builtin（2026-11-30 真实 Key 验证 `available_balance=8.50684`）；余额快照按折算后 USD 落库。创建/恢复链的自动探测意图沿用 `balance_query_next_refresh_at`。

## 前端

- `providerIcons.ts` 已内置 `moonshot`（Kimi）图标；本次把该 code 与后端 `vendor_code` 对齐并改用 `MOONSHOT_PROVIDER_CODE` 常量，不新增图标资产、不引入网络请求。
- `providerProtocol.ts` 增加 `MOONSHOT_PROVIDER_CODE='moonshot'` 与两条 profile 常量；供应商显示名「Kimi」。
- 账户表单：2026-12-02 去供应商化后管理面新建账户统一为通用中转表单，不再从供应商卡片选择 Kimi；存量 Kimi 厂商账户（或公开 API 显式 `providerCode=moonshot`）仍按协议面单选（OpenAI / Anthropic 两项）、凭据 `api_key`、默认 Base URL、默认检查模型，编辑只允许在当前 preset 声明面内增减；表单不出现 endpoint mode、connection preset 或健康检查连接选择。
- 模型目录/广场：chat 分类、`low/high/max` reasoning 档位、视觉输入标注。
- 帮助文档与渲染产物同步更新。

## 调研取证结果

以下数值已于 2026-11-30 通过浏览器渲染官方文档取证，可直接用于实现：

| 项 | 结论 | 来源 |
| --- | --- | --- |
| 模型定价 | 三个 K3 模型输入/输出/缓存命中/缓存写 5m·1h 人民币单价，见「计价」表 | `platform.kimi.com/docs/pricing/chat` 渲染 |
| 上下文与输出 | 上下文 1,048,576；Chat `max_completion_tokens` 与 Responses `max_output_tokens` 默认 131072、最大 1048576 | `api/chat`、`api/responses`、`api/models-overview` |
| 采样参数 | `temperature=1.0`、`top_p=0.95`、`n=1`、`presence_penalty=0`、`frequency_penalty=0` 固定，其他值报错 | `api/models-overview`、`guide/kimi-k3-1-pro-quickstart` |
| reasoning | `low` / `high` / `max`，默认 `max`；K3 始终开启思考与 Preserved Thinking | `api/models-overview` |
| 视觉输入 | Chat 面支持图片与视频；图片 jpeg/png/gif/webp/bmp/heic/heif，视频 mp4/mpeg/mov/avi/x-flv/mpg/webm/wmv/3gpp；只接受 base64 或 `ms://<file-id>`，不支持公网 URL；SVG 拒绝；请求体 ≤100MB | `guide/use-kimi-vision-model` |
| 文件上传 | 单文件 ≤100 MiB，组织总存储默认 10 GiB；purpose 取 `file-extract`/`image`/`video`/`batch` | `api/files-upload` |
| 缓存 | 默认自动 5m，可显式 5m/1h；命中价为未命中 1/10；Chat/Responses 用 `prompt_cache_options`，Messages 用顶层 `cache_control` | `guide/context-caching` |
| usage 字段 | Chat/Responses 用 `*_tokens_details.cached_tokens` / `cache_write_tokens`；Messages 用 `input_tokens` + `cache_read_input_tokens` + `cache_creation_input_tokens`（含 5m/1h 细分） | `guide/context-caching` |
| 限速 | Tier0–Tier5 并发/RPM/TPM/TPD 表，按累计充值分档；最低充值 ¥10 | `pricing/limits` 渲染 |
| 错误码 | 无 402；余额不足是 429 `exceeded_current_quota_error`；限流/过载/内容安全等码见上文 | `api/errors` |
| Batch | 标准价 60% | `pricing/batch` |
| 联网搜索 | Basic ¥0.01/次、Pro ¥0.015/次、fetch ¥0.01/次、Responses web_search ¥0.03/次 | `pricing/websearch` 渲染 |
| count_tokens | 官方无 Anthropic `/messages/count_tokens`；仅有 `/v1/tokenizers/estimate-token-count` | `api/overview` 端点一览；2026-11-30 真实 Key 实测 `count_tokens` 返回 404 |
| 能力域 | 无 embeddings、rerank、图像/音频/视频生成 | `api/overview` 端点一览、`llms.txt` |

## 实施前仍需裁决或验证

| 项 | 状态 | 处理 |
| --- | --- | --- |
| 采样参数 | 已定案（用户 2026-11-30「不做专项」） | 原样透传，不做 driver 侧改写；测试钉住透传行为 |
| 目录视频模态 | 已定案（声明 `video`，2026-11-30 真实 Key 复核） | 三款 K3 的 `/v1/models` 均返回 `supports_video_in=true`；目录声明 `video`，Messages/Responses 面是否接受以上游为准，网关不做面级过滤 |
| `responses` 面 `web_search` 是否登记 | 已定默认不登记 | 按次计费未建模，登记会产生成功流量零成本；单独立项后再开 |
| Responses 兼容裁剪（Codex） | 已验证透传（2026-11-30 真实 Key） | `previous_response_id` 上游 400 `invalid_request_error`（stateless 不可链式）；网关不裁剪、错误原样透传 |
| `exceeded_current_quota_error` 纳入额度不足白名单 | 已实现 | gateway `insufficientQuotaStableCodes`、管理面系统规则投影与 `accountquality` 镜像均已加入；429 普通限流码不命中 |
| `kimi-api-version` 头 | 已验证非必需 | `api/overview` 与三协议示例均不要求；files 文档中的该头只针对文件接口，网关不注入 |
| 余额 custom 适配器 | 已验证 | `GET /v1/users/me/balance` + Bearer 返回 `data.available_balance=8.50684`；`path=/v1/users/me/balance`、`remainingPointer=/data/available_balance`、`divisor=7` 可用 |
| 真实 Key 三协议面 | 通过（2026-11-30） | Chat `/v1/chat/completions`、Responses `/v1/responses`、Anthropic `/anthropic/v1/messages` 均 200；Anthropic 需 `Authorization: Bearer` + `anthropic-version` |
| `kimi-k3.1-pro-highspeed` 权限 | 待账户确认 | 官方在售且目录保留；测试 Key 的 `/v1/models` 不含该模型，调用 404；其他账户以实际 `/v1/models` 为准 |
| K2 系列是否内置 | 定案不内置 | 官方仍可调用但 2026-12 底下线，且缺缓存写入价与输出上限；账户支持项可手填，按未定价/参考价处理 |
| 真实 Key 冒烟 | 通过（2026-11-30） | 三协议面各一次最小请求、余额查询、429 限流与缓存 usage 拆分均已实测；额度不足 429 因余额充足未实弹 |
| 网关路径 e2e（rev39） | 通过（占位 Key，2026-11-30） | 隔离库创建 OpenAI 面/Anthropic 面账户，profile 分别派生为 `profile_moonshot_openai_v1` / `profile_moonshot_anthropic_v1`；Chat 面命中 `/v1/chat/completions`、Messages 面命中 `/anthropic/v1/messages`，协议互斥预筛正确；上游 401 `invalid_authentication_error` 与 usage 行（provider/profile/endpoint family/错误码）均落库。真实 Key 成功链路待补 |

## 验收标准

实现完成需同时满足：

1. 可创建两个协议选项的 Kimi 账户，`pending_test` 状态、凭据加密、`health_check_supported_model_id` 指向本账户 `exact` 支持项。
2. 人工测试与激活走真实模型请求，`kimi-k3.1-pro` 通过；Anthropic 面 Bearer 认证成功，不出现 `X-Api-Key` 误用。
3. `/v1/chat/completions`、`/v1/responses`、`/v1/messages` 三面经网关派发成功；Responses 仅 K3 三款成为候选，K2 模型名无候选。
4. usage 落库与计价：Chat/Responses 按 `prompt_tokens` / `input_tokens` 减去 `cached_tokens` 与 `cache_write_tokens` 后按未命中价计价；Anthropic 面按 `input_tokens` + `cache_read_input_tokens` + `cache_creation_input_tokens`（5m/1h 分档）计价；缓存命中不重复计费。
5. 三个目录行的输入/输出/缓存命中/缓存写 5m·1h 价格与官方人民币价 ÷7.0 一致，价格锚点测试通过；`sourcePricingNote` 含页面与日期。
6. `/v1/models` 本地目录返回 Kimi 支持项；上游目录不自动同步。
7. 余额 custom 适配器成功读取 `available_balance` 并按 divisor=7 折算写入快照。
8. 429 `exceeded_current_quota_error` 命中系统额度不足规则；429 `rate_limit_reached_error` / `engine_overloaded_error` 不命中。
9. registry 计数（32 / 39）与 fingerprint 钉值、seed parity、供应商默认模型不变量、前端 typecheck 与账户表单回归全部通过。
10. 文档同步：本文、`docs/functions/README.md`、设计 §1.1 表格、架构总览「九家→十家」表述清扫、部署/seed 说明。

## 关联

- [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §1.1 / §2.2 / §3
- [供应商驱动分层规范](../architecture/供应商驱动分层规范.md)
- [AI 账户检查模型与人工测试设计](AI账户检查模型与人工测试设计.md)
- [AI 账户上游余额查询设计](AI账户上游余额查询设计.md)
- [模型价格数据源与取证指南](模型价格数据源与取证指南.md)
- [厂商模型目录更新与清洗指南](厂商模型目录更新与清洗指南.md)
- [DeepSeek 账号接入](DeepSeek账号接入.md)（双协议面接入结构参照）
- [智谱 GLM 账号接入](智谱GLM账号接入.md)（多 preset 与 Bearer Anthropic 分支参照）
