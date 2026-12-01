# xAI / Grok 账号接入

> **2026-11-07 退役标注：** 跨协议模型映射已整体退役（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §5.2）。xAI 账户只承接 OpenAI v1 原生请求（2026-12-01 后补取证批起 chat 域播种 Chat + Responses 面，官方 `xai-sdk-ts` 已覆盖 Responses API；本节为 2026-11-07 当批行为叙述），映射协议强制同族后行为不变；“跨协议拒绝”测试语义不变，混合供应商账户载体已随 2026-11-05 退役消失。
>
> **2026-11-26 目标更新（账户连接器与自由模型名改造，P1-P5 已实施，P6 待切换）：** 账户支持项改为 identity（上游原名 + `matchMode`），允许目录外手填与末尾通配，**且至少保留一个 `exact` 具体项作为检查模型锚点，纯通配集合拒绝**；检查模型是具体支持项引用（允许目录外，禁止通配）。映射右侧只要求命中本账户支持项，不要求目录存在、active 或有价；family pair 为 10 个（含 `images`/`embeddings`/`rerank` 同域改名，xAI 可用面以连接器模式为准）。本文“`supportedModels` 声明某目录模型、检查模型从支持模型中选择、目录协议决定能否绑定”等表述属于切换前历史描述，当前实现以[账户模型限制设计](账户模型限制设计.md)与[自定义模型与模型映射设计](自定义模型与模型映射设计.md)为准。

## 范围与结论

本文记录 xAI 官方 API Key、Grok 模型目录、usage / 计价口径和当前限制。xAI 与 OpenAI-compatible 只是接口形态复用关系，供应商、凭据、模型目录和价格必须保持独立。Grok OAuth 与 Web SSO 转 OAuth 已于 2026-11-30 全量退场，`account_type` / `oauth_type` / `oauth_*` 列由 schema revision 39 删除。

当前结论：

- xAI 作为独立 `providerCode = xai` 接入，唯一 preset 为 `xai_openai_v1`，协议族固定 `openai`。
- 账户唯一形态为官方 xAI API Key，复用 OpenAI v1 Chat Completions / Responses；视频能力由独立 `capabilityDomain=video` 账户承接。**Responses 面已声明（2026-12-01 后补 xAI 取证批）**：官方 `xai-sdk-ts` 明确覆盖 Responses API（`client.responses.create`、`stream: true`、store/按 ID 检索），registry 面声明表与词表恢复 Chat + Responses；存量账户落库 modes 不受影响，新建账户按所选协议面播种。
- Grok OAuth 浏览器 PKCE、Refresh Token、Access Token 与 Grok Web SSO Cookie 转 device flow 均已删除；SSO key 不再有任何受理入口。
- API Key 默认 Base URL 为 `https://api.x.ai/v1`，上游认证使用 `Authorization: Bearer`；不存在 `cli-chat-proxy.grok.com` OAuth 上游或按账户类型分叉的请求准备语义。

## 供应商与协议族

```ts
type ProviderCode = 'xai'
type ProtocolCode = 'openai'
type ProtocolVersion = 'v1'
type ProtocolFamily = 'openai'
type ProviderProtocolProfileId = 'profile_xai_openai_v1' // 仅历史兼容展示，运行时 preset 为 xai_openai_v1
type AccountSupportedEndpointMode = 'chat_json' | 'chat_sse' | 'responses_json' | 'responses_sse' | 'video_create' | 'video_get' | 'video_content' | 'video_cancel' // chat 域按所选单面播种；2026-12-01 后补取证批恢复 Responses
```

| preset | 默认 Base URL | 协议族 | 默认模型 | 默认能力 |
| --- | --- | --- | --- | --- |
| `xai_openai_v1` | `https://api.x.ai/v1` | `openai` | `grok-4.7` | Chat JSON/SSE + Responses JSON/SSE（官方 xai-sdk-ts 覆盖 Responses API）；视频域账户按 registry 播种 `video_*` 四值 |

账户保存规则：

- `credentials.api_key` 加密保存，列表和导入回显不得暴露完整值；账户测试与网关都从命中账户替换本地认证头。
- 端点形态由 `(providerCode=xai, capabilityDomain, protocolFamily=openai)` 解析的 preset 自动派生：chat 域按所选单面播种（Chat Completions → `chat_json` / `chat_sse`；Responses → `responses_json` / `responses_sse`）；视频域播种 `video_create` / `video_get` / `video_content` / `video_cancel`。创建 / 编辑不接受 `supported_endpoint_modes`、`endpointModes`、`connections`、`healthCheckConnectionPresetCode` 或 `healthCheckEndpointMode`。
- 视频能力由 `capabilityDomain=video` 的独立账户承接 `/v1/video/generations` 媒体链（2026-10-04 M3 回填批，契约 §6.1）：`supportedModels` 声明 `grok-imagine-video-1.5`；取消为本地收敛（上游无取消端点）。
- xAI API Key 账户默认写入 `pending_test`，由后台检查通过后才允许调度；人工测试只生成诊断、使用记录和审计，不改变账户健康事实。
- 默认数据初始化和系统账户创建都会在每个系统账户缺少默认分组时，幂等创建启用的默认分组（`is_default = 1`，不绑定供应商）；已有默认分组不改变其启停状态。分组不绑定供应商（`groups.provider_code` 已删除），xAI 账户可加入任意普通分组；分组只负责调度、并发、排序与 API Key 号池。API Key / 路由策略只负责入口和分组调度，不保存 xAI 专属客户端画像或跨协议转换规则。
- Grok OAuth、Grok Web SSO 转 OAuth、`/grok-oauth/*` / `/my-grok-oauth/*` 路由、OAuth 凭据列与刷新/重新授权链路已于 2026-11-30 全量退场；SSO key 不再有任何受理入口。

## 协议边界

| 本地请求 | 上游请求 | 语义 |
| --- | --- | --- |
| API Key：`/v1/chat/completions`、`/chat/completions` | `<base_url>/chat/completions` | OpenAI Chat Completions 直连 |
| API Key：`/v1/responses`、`/responses` | `<base_url>/responses` | Responses 直连（2026-12-01 后补取证批恢复；官方 xai-sdk-ts 覆盖 create / stream / 按 ID 检索） |
| API Key：`/v1/video/generations` 族（创建/轮询/产物） | `<base_url>/videos/generations` 创建 + `<base_url>/videos/{request_id}` 轮询/产物 | Grok Imagine Video 异步视频（video 能力域账户由 registry 播种 `video_*` 端点模式；契约 §6.1；统一参数经媒体 adapter 改写，受理凭据 = `request_id`） |

请求体默认 raw passthrough；只在账户模型映射、Codex 客户端兼容或 GPT 受控参数覆盖明确命中时做最小 JSON 改写。Chat 与 Responses 的 usage 分别复用 OpenAI `prompt_tokens`/`completion_tokens` 与 `input_tokens`/`output_tokens` 语义，`providerCode`、`protocolFamily`、连接 preset 和真实上游模型仍记录为 xAI 事实。

当前禁止：

- xAI 账号承接 Anthropic Messages、Gemini native、Gemini Interactions 或其他非 OpenAI v1 原生请求。
- 通过模型名把 OpenAI Chat / Responses 自动转换为另一协议。跨协议承接已整体退役（2026-11-07）：模型映射协议强制同族，且混合供应商账户已于 2026-11-05 退役——不存在任何可表达跨协议映射的账户载体。
- 把任何 OAuth / SSO 凭据当作 xAI API Key 或 GPT / Claude / Gemini OAuth 凭据处理；OAuth 与 SSO 入口已退场，不存在 Grok OAuth 账户或 `grok-oauth/*` 路由。

## 模型目录与价格快照

- 账户模型同步和人工测试的模型目录检查会在服务端以内部标记发起受控 `GET /v1/models`。仅 API Key 账户可将该检查转发至其 `base_url`，用于读取账户可用模型；未标记的客户端 `GET /v1/models` 仍不是 xAI 网关路由。
本地内置目录按 `2026-07-18` xAI 官方模型页和价格页快照基线维护（2026-10 补全/复核/核对批逐项以官方页面原文回正与扩充；**2026-10-17 口径核对批：chat 8 行与 image 三行复核一致，video-1.5 确认 720p 主档，voice-agent 按官方现价回正，全行补 `sourcePricingNote` 取证注记；同日缺口补录批 +2：`grok-imagine-video-1.5-lite` 与 `grok-tts` 占位行**，见 `data_xai.go` 行注释与《模型价格数据源与取证指南》台账），当前包含：

- 文本模型：`grok-4.7`、`grok-4.6`、`grok-4.5`、`grok-4.3`、`grok-4.20-0309-reasoning`、`grok-4.20-0309-non-reasoning`、`grok-build-0.1`、`grok-4.20-multi-agent-0309`。官方模型页均记录 `Text, Image -> Text`，本地目录按模型保留图片输入能力。`grok-4.7`（2026-09-21 发布公告日）与 `grok-4.6`（2026-08-12）为补全批收录；`grok-4.3` 于复核批确认现售后收录（官方模型页无首发日明文，按首发报道锚定 2026-05-01，行注释登记）。`grok-4.20` 系与 `grok-build-0.1` 官方 may-15-retirement 明文 2026-05-15 退役，目录行保留 shutdown 日期。
- 图片模型计价项：`grok-imagine-image-2.0` 每张 0.04 USD（2026-08-07 发布）、`grok-imagine-image` 每张 0.02 USD、`grok-imagine-image-quality` 每张 0.05 USD（官方 60 天通知期 2026-09-02 起，到期后 slug 由 `grok-imagine-image-2.0` quality=low 承接）。图片专用模型按 images 协议可过目录协议校验，但网关当前无 xAI Images 出站 driver，实际使用图片模型前需补专用 Images driver / 回归。
- 视频模型：`grok-imagine-video-1.5`（2026-10-04 M3 回填批收录，mode=video、目录协议 `video`，1–15 秒 / 七档宽高比 / 480p–1080p / 音轨默认开启，契约 §6.1）。`capabilityDomain=video` 的账户声明该模型即可承接 `/v1/video/generations` 链；端点形态由 registry 自动播种。官方 USD 秒价已核实并落静态层——三档明文 480p $0.08 / 720p $0.14 / 1080p $0.25 per sec，目录单槽位沿「非最低档主档」先例落 720p **$0.14/s**（2026-10-05 核对批回正）；done 的 `video.duration` 秒计量照抽并按目录秒价计费（0 计费兜底已解除，链级/全链路断言钉 6s = $0.84）。`grok-imagine-video-1.5-lite`（2026-10-17 缺口补录批，Text/Image→Video）同规则落 720p 主档 **$0.03/s**（480p $0.02 / 1080p $0.14 留注记；输入 $0.01/img 留档）；旧版 `grok-imagine-video`（2026-10-17 缺口补录第二批，Text/Image/Video→Video）同规则落 720p 主档 **$0.07/s**（480p $0.05 留注记；输入 $0.002/img、视频输入 $0.01/sec 留档；官方页无发布日期，公开发布时间线 2025-10 Imagine 上线满足收录下限）。
- 语音模型：`grok-voice-transcribe-2.0`（录音转写，官方 REST 批量面 $0.10/hr 明文直除落每秒价；上一轮误按 Streaming $0.20/hr 换算已回正）与 `grok-voice-agent`（实时语音对话；**2026-10-17 口径批回正：官方现役 STS grok-voice-3.0 $0.08/分钟（$4.80/小时）+ $0.004/文本输入，折秒 0.08÷60 落每秒价，另加文本输入费无槽位留注记；此前落 $0.05/分钟（$3/小时）为 grok-voice-2.0 时代旧价**；grok-voice-2.0 官方已标 deprecated，官方 `-latest` 别名当前指向本行，别名不落目录行、由行注释登记）。**`grok-tts`（2026-10-17 缺口补录批）为占位行**：官方 Text to Speech `POST /v1/tts` 请求体无 model 字段（`text`/`voice_id`/`language`），端点级定价 $15.00/1M chars 折 `TtsInputCostPerChar` $1.5e-05/字符——行名仅作统一面路由与计价载体（doubao-tts 占位先例），非官方模型 ID；网关当前无 xAI TTS 出站 adapter，承接前请求不路由。计价与秒计量事实见 `data_xai.go`。
- 思考档位：`grok-4.7`/`grok-4.6`/`grok-4.5` 目录行带 `reasoning_effort` 枚举 `low/medium/high/xhigh`（默认 `high`）；`grok-4.3` 为 `none/low/medium/high`（默认 `low`）；`grok-4.20-multi-agent-0309` 的 effort 官方语义是协作 agent 数量（low/medium = 4，high/xhigh = 16），不是推理深度；`grok-4.20-0309` 基础行无官方枚举，目录保持空数组。模型名中的 reasoning / non-reasoning 事实不等于可任意猜测请求参数。

文本价格以 USD / 1M token 记录（`< 200K` 档；输入达到 200K 阈值时对整次请求按两倍倍率计，`grok-4.5` 长上下文档 cached 为 $0.60、`grok-4.6`/`grok-4.7` 为 $1.00）：

| 模型 | Input | Cached input | Output | 上下文 |
| --- | ---: | ---: | ---: | ---: |
| `grok-4.7` | 2.00 | 0.50 | 6.00 | 500K |
| `grok-4.6` | 2.00 | 0.50 | 6.00 | 500K |
| `grok-4.5` | 2.00 | 0.30 | 6.00 | 500K |
| `grok-4.3` | 1.25 | 0.20 | 2.50 | 1M |
| `grok-4.20-*` | 1.25 | 0.20 | 2.50 | 1M |
| `grok-build-0.1` | 1.00 | 0.20 | 2.00 | 256K |

价格驱动同时保存 `priority` 两倍价格、输入达到 200K 阈值时对整次请求应用的长上下文两倍倍率，以及 prompt caching。阈值包含性是逐模型价格元数据：xAI 使用 `>= 200K`，Gemini 仍使用 `> 200K`。历史使用记录在写入时固化成本快照；后续价格变化必须新增快照，不按当前目录重算历史账单。

xAI 官方价格页列出的 Web Search、X Search 和 Code Execution 均按 5 USD / 1K calls 收费。当前项目价格 schema 没有独立的工具调用次数 / 工具名价格维度，因此收费服务端工具不写入公开 `supportedTools`，My Chat 不自动启用，也不能声称已纳入精确美元成本；后续若要对账，应先新增价格维度和 usage 字段，再逐工具接入，不能用 token 或固定倍率临时估算。

## usage 与验证

- Chat Completions 使用 `prompt_tokens`、`completion_tokens`、`prompt_tokens_details.cached_tokens`，Responses 使用 `input_tokens`、`output_tokens` 等语义，统一写入对应 OpenAI usage semantic。
- `pnpm --filter juhe-ai-backend test:xai-provider` 覆盖 seed、API Key 凭据、Chat URL、Bearer 头、视频链和跨协议拒绝。
- `pnpm --filter juhe-ai-frontend test:xai-account-capability` 覆盖 API Key 创建、协议族 `openai`、默认 Base URL 和中文文案。
- `pnpm --filter juhe-ai-backend test:model-catalog` 覆盖 xAI 模型目录、价格来源和默认模型；真实 xAI E2E 需要用户提供临时 API Key，不能把密钥写入文档、日志或提交。Grok OAuth / SSO 专项测试已随 2026-11-30 功能退场删除。

## 官方资料

- 模型列表：[xAI Models](https://docs.x.ai/developers/models)
- 价格：[xAI Pricing](https://docs.x.ai/developers/pricing)
- API 文档：[xAI API Documentation](https://docs.x.ai/)
