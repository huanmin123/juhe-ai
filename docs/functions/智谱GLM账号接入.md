# 智谱 GLM 账号接入

> **2026-11-07 退役标注：** 跨协议模型映射已整体退役（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §5.2）。GLM Chat 账号的 `responses -> chat_completions` 显式 bridge 已随退役全链删除：GLM OpenAI v1 账户不再承接 Codex / OpenAI Responses 请求（无候选时被跳过），映射协议强制同族。GLM 承接 Responses 的唯一路径是未来落地独立原生 `profile_glm_coding_openai_responses_v1` 档案（方案目标，待实现）；混合供应商账户已随 2026-11-05 供应商退役消失。本文中所有 Codex bridge / Chat-only bridge 段落为历史截面。
>
> **2026-11-26 目标更新（账户连接器与自由模型名改造，P1-P5 已实施，P6 待切换）：** 账户支持项改为 identity（上游原名 + `matchMode`），允许目录外手填与末尾通配，**且至少保留一个 `exact` 具体项作为检查模型锚点，纯通配集合拒绝**；检查模型是具体支持项引用（允许目录外，禁止通配）；映射右侧只要求命中本账户支持项，不要求 GLM 目录存在、active 或有价。本文“支持模型来自 GLM 目录、检查模型从支持模型中选择、映射右侧按目录校验”等表述属于切换前历史描述，当前实现以[账户模型限制设计](账户模型限制设计.md)与[自定义模型与模型映射设计](自定义模型与模型映射设计.md)为准。
> 2026-06-27 路由分层更新：本文旧段落里提到的 API Key 默认客户端画像和显式桥接配置只作为历史背景；当时目标是客户端画像由网关内部识别，API Key 只绑定策略路由，OpenAI v1 Responses 到 Chat Completions 可由普通 GLM 账号模型别名显式声明，其他跨协议转换落到混合供应商账户。
> 当前代码已移除 API Key / 策略路由层的显式跨协议桥接入口；本文后续如果仍出现“API Key 默认客户端画像”或“API Key 显式混合路由”，均表示待迁移历史设计，不得作为新增实现、测试断言或页面配置依据。

> 2026-09-09 三协议复核（方案阶段）：智谱官方现已在 Coding Plan 接入工具表中明确列出 OpenAI Response 协议及独立端点 `https://open.bigmodel.cn/api/v1`。当前 Go/前端仍只实现下方三个历史档案，尚未注册原生 GLM Responses；本次先固化新增独立 Responses 档案的方案，代码、seed、模型白名单和导入枚举均待后续实施与验证。本文旧段落中“没有原生 Responses”的表述仅代表复核前的实现事实，不能继续作为官网能力结论。

## 范围

> 目录同步边界：GLM 的上游模型目录只由用户手动刷新账户草稿调用，内部标记仅保护该受控转发。账户弹框打开、字段变更、取消以及测试或确认不会自动同步；测试或确认遇到缺少支持模型或检查模型时只提示并中止。人工 / 草稿测试、激活、健康、恢复和调度直接验证 Chat 或 Messages endpoint；目录 `404` 或未开放不能阻断已配置完整模型账户的使用，客户端模型目录仍由本地返回。

本文记录智谱 GLM 供应商的接入结论、账户创建类型、协议档案、网关透传边界、模型目录和后续实现注意事项。当前代码已落地 `glm` 供应商、通用 GLM API Key、GLM Coding Plan OpenAI Chat 和 GLM Coding Plan Anthropic v1 三个协议档案；官网新增的 OpenAI Responses 端点尚未进入运行代码。计划新增独立 `profile_glm_coding_openai_responses_v1`（原 Chat-only bridge 已随 2026-11-07 跨协议映射退役删除，不再保留）。运行事实以“当前实现”与“方案阶段目标”两栏区分。

官方资料显示，智谱当前面向本项目最相关的接入形态有三类：

- 通用 GLM API：支持 OpenAI API 兼容调用，OpenAI SDK 只需要替换 API Key 和 `base_url`，默认地址为 `https://open.bigmodel.cn/api/paas/v4/`。参考 [OpenAI API 兼容](https://docs.bigmodel.cn/cn/guide/develop/openai/introduction) 和 [HTTP API](https://docs.bigmodel.cn/cn/guide/develop/http/introduction)。
- GLM Coding Plan 的 OpenAI Chat Completions 端点：官方文档明确给出 `OpenAI Chat Completions` 协议端点 `https://open.bigmodel.cn/api/coding/paas/v4`，用于支持 OpenAI Compatible 的编程工具。参考 [GLM Coding Plan 接入工具](https://docs.bigmodel.cn/cn/coding-plan/tool/others)。
- GLM Coding Plan 的 Anthropic Messages 端点：官方文档给出 `Anthropic Messages` 协议端点根 `https://open.bigmodel.cn/api/anthropic`；该端点已落地为独立 Anthropic v1 协议档案，不混入 OpenAI v1 档案。网关默认版本根为其官方形式 + `/v1`（`https://open.bigmodel.cn/api/anthropic/v1`），操作路径不含 `/v1` 前缀（`/messages` 直拼），最终上游 URL 不变。
- GLM Coding Plan 的 OpenAI Responses 端点：官方同一张协议表给出 `OpenAI Response` 协议端点 `https://open.bigmodel.cn/api/v1`；[Codex 接入文档](https://docs.bigmodel.cn/cn/coding-plan/tool/codex)进一步要求 `wire_api = "responses"`。官网尚未在接入工具页展开完整 Responses 字段、事件和模型白名单，需按标准协议做 Mock 与最小真实请求核验。

上述三端点证据属于 GLM Coding Plan；不能把 `/api/v1` 反推为通用 GLM API `https://open.bigmodel.cn/api/paas/v4/` 也支持原生 Responses。通用 GLM 档案继续按已验证的 Chat 能力运行，除非智谱另行提供对应官方资料。

结论：

- 智谱官方已公布三种 Coding Plan 接入端点；仓库当前只落地其中 Chat Completions 和 Anthropic Messages，Responses 端点进入“待实现的独立原生档案”，不能把官网事实误写成当前代码已支持。
- Codex / OpenAI 客户端必须使用 Responses 协议时，适配目标是独立 `profile_glm_coding_openai_responses_v1` 直连 `/api/v1/responses`。原 `responses -> chat_completions` Chat-only 显式 bridge 已随 2026-11-07 跨协议映射退役删除；GLM Chat 账户不再承接 Responses 请求。
- 通用 GLM API、GLM Coding Plan OpenAI Chat 和 GLM Coding Plan Anthropic v1 都用 API Key 鉴权，不是 OAuth；创建账户时应像 GPT 一样先区分接入类型，但底层 `accounts.account_type`（revision 38 起由 `type` 更名）仍保存为 `api_key`。
- 通用 GLM API、GLM Coding Plan OpenAI Chat、GLM Coding Plan Anthropic v1 和目标 Responses 档案必须使用不同 `provider_protocol_profile_id`，不能只靠同一个 `glm` 供应商和不同 `base_url` 混用，否则分组、额度、模型目录、账号测试和排障都会混在一起。

## 供应商与协议档案

新增供应商：

```ts
type ProviderCode = 'glm'
```

建议显示名称为 `智谱 GLM`。`glm` 是独立供应商，不能复用 `gpt` 供应商、`profile_gpt_openai_v1` 或 GPT / Codex 客户端策略。通用 `openai` 兼容供应商已于 2026-11-05 退役，不存在 `openai` 聚合目录；GLM 自身账号池、分组、模型价格和响应策略归属于 `glm`。

目标协议档案：

| 档案 | 供应商 | 协议 | 默认 Base URL（版本根） | 账户创建类型 | 客户端画像 | 真实 endpoint mode | 跨协议转换 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `profile_glm_general_openai_v1` | `glm` | `openai/v1` | `https://open.bigmodel.cn/api/paas/v4` | Chat API Key | 网关内部识别 | `chat_json`、`chat_sse` | 不启用 |
| `profile_glm_coding_openai_v1` | `glm` | `openai/v1` | `https://open.bigmodel.cn/api/coding/paas/v4` | Coding API Key | 网关内部识别 | `chat_json`、`chat_sse` | （已随 2026-11-07 退役）原普通账户可显式配置 Responses -> Chat |
| `profile_glm_coding_anthropic_v1` | `glm` | `anthropic/v1` | `https://open.bigmodel.cn/api/anthropic/v1` | Claude API Key | Anthropic API / Claude Code | `messages_json`、`messages_sse` | 不启用 |
| `profile_glm_coding_openai_responses_v1`（方案目标，待实现） | `glm` | `openai/v1` | `https://open.bigmodel.cn/api/v1` | Coding API Key（Responses 档案，落地时以描述文案区分） | OpenAI Responses / Codex | `responses_json`、`responses_sse` | 不启用隐式 bridge |

OpenAI Chat 两套现有档案的账户真实能力仍只声明 `chat_completions`；Anthropic v1 档案只声明 Messages / Models，不默认写入 `message_token_counting`。Responses 档案只有在代码落地且通过 Mock + 最小真实请求后，才可写入 `responses_json/responses_sse`。2026-11-07 跨协议映射退役后，GLM Chat 账户不再承接 Responses / Codex Responses 请求（原“账号模型别名显式声明 `responses -> chat_completions`”的入口已删除）。

存储实现必须允许同一供应商在同一协议版本下存在多条协议档案。协议档案身份由 `shared/contracts` 连接器 registry 的 preset↔profile 唯一映射承载（历史 `provider_protocol_profiles` 表已删除）；GLM 的 `glm_general_openai_v1` 与 `glm_coding_openai_v1` 两条 OpenAI/v1 档案按 preset 独立登记、互不冲突。分组名称唯一约束为 `(system_account_id, name)`、每个系统账户作用域最多一个默认分组；分组实体的 `provider_code` 供应商维度已退役，账户加入分组不再按 `provider_code` 校验（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md)）。

`https://open.bigmodel.cn/api/anthropic` 已接入为独立 Anthropic v1 档案：

- 已新增 `protocolCode=anthropic`、对应协议版本、`messages` 端点族和 Anthropic adapter。
- Anthropic Messages 请求不再塞进 OpenAI v1 Chat Completions 档案。
- 网关仍不把 OpenAI Chat Completions 自动翻译为 Anthropic Messages；两个档案是并列协议入口，而不是互相隐式翻译。

## 创建账户类型

前端创建流程仍按“供应商 -> 接入类型 -> 凭据与调度配置”展开。

当前选择 `智谱 GLM` 后展示三个已落地接入类型；Responses 目标档案在代码实施完成前不得出现在可提交导入枚举中：

| 页面接入类型 | 底层 `accounts.account_type` | 协议档案 | 下游客户端画像 | 凭据字段 | 默认检查模型 |
| --- | --- | --- | --- | --- | --- |
| Chat API Key（通用 GLM） | `api_key` | `profile_glm_general_openai_v1` | 由 API Key / 请求识别 | `api_key`、`base_url` | `glm-5.4` |
| Coding API Key（GLM Coding Plan） | `api_key` | `profile_glm_coding_openai_v1` | 由 API Key / 请求识别 | `api_key`、`base_url` | `glm-5.4` |
| Claude API Key（GLM Coding Anthropic） | `api_key` | `profile_glm_coding_anthropic_v1` | Anthropic API / Claude Code | `api_key`、`base_url` | `glm-5.4` |
| GLM Coding Plan OpenAI Responses Key（方案目标，待实现） | `api_key` | `profile_glm_coding_openai_responses_v1` | OpenAI Responses / Codex | `api_key`、`base_url` | 待模型白名单验证 |

这里的“接入类型”是产品表单概念，不是新增 OAuth 类型。后端保存时仍加密保存 `credentials.api_key`，并通过 `provider_protocol_profile_id` 区分通用 GLM API 与 GLM Coding Plan。

保存规则：

- 新建 GLM 账户默认写入 `pending_test`，测试通过后才允许正常调度。
- `base_url` 默认按所选接入类型填充，允许用户修改为同协议的代理地址或专属部署地址，但必须继续通过 SSRF 防护和 OpenAI-compatible base URL 校验。
- `credentials.supported_endpoint_modes` 省略时，当前两种 GLM OpenAI Chat 接入类型默认 `['chat_json', 'chat_sse']`；目标 Responses 档案实施后单独默认 `['responses_json', 'responses_sse']`，不得按 `glm` 供应商统一回填。
- `profile_glm_coding_anthropic_v1` 的 `credentials.supported_endpoint_modes` 省略时默认 `['messages_json', 'messages_sse']`，不默认启用 `message_token_counting`。
- GLM 账号不再保存账户级客户端兼容开关；当前通用 GLM 和 GLM Coding OpenAI Chat 档案只保存真实 `chat_json/chat_sse` 上游能力。Responses 目标档案实施后才保存真实 `responses_json/responses_sse`，Codex 客户端画像仍由网关内部识别。
- 管理 API、导入协议和公开外部账号推送当前只接收 `providerProtocolProfileId = profile_glm_general_openai_v1 | profile_glm_coding_openai_v1 | profile_glm_coding_anthropic_v1`。代码实施完成并通过验收后，才将 `profile_glm_coding_openai_responses_v1` 加入契约；旧接入类型别名不能解析。
- 已保存 GLM 账户不建议在编辑时切换通用 / Coding OpenAI / Coding Anthropic 接入类型；如果后续允许切换，必须要求账户未绑定分组、无授权实例或完成独立清理计划，不能在已有调度和统计归属上原地改档案。
- GLM 账户不显示 GPT OAuth 字段，不显示 Refresh Token、Access Token 或 ChatGPT Account ID。
- 通用 GLM 账户和 GLM Coding OpenAI Chat 档案只具备 Chat Completions 请求能力。目标 Responses 档案直连 GLM `/api/v1/responses`；（已随 2026-11-07 退役）Chat-only 账号原通过显式声明 `responses -> chat_completions` 承接 Responses / Codex Responses 的入口已删除。
- GLM Coding Anthropic 账户只具备 Anthropic v1 Messages 请求能力，不承接 Codex Responses。
- Coding Plan Key 与平台其他 API Key 不通用；如果用户把通用 API Key 填到 Coding Plan 档案，可能无法使用 Coding 套餐额度，应通过表单提示和测试结果提示区分。

## 网关请求边界

GLM OpenAI Chat 档案复用 OpenAI v1 Chat Completions 协议适配器；方案目标的 Responses 档案复用通用 OpenAI v1 Responses adapter，但两者必须按独立 profile 和 Base URL 选择。

请求路径：

- 客户端可请求 `/chat/completions` 或 `/v1/chat/completions`。
- 网关把请求发往所选档案的版本根 `base_url` + 不含版本前缀的操作路径（`/chat/completions`），`TrimRight(base_url,"/")` 直拼、无 `/v1` 补插；GLM 官方版本根（`/api/paas/v4`、`/api/coding/paas/v4`）直接作为 base，最终 URL 为 `https://open.bigmodel.cn/api/paas/v4/chat/completions`。行为回正披露：旧网关形态曾把 openai 档案文本面多拼 `/v1`（出站 `/api/paas/v4/v1/chat/completions`），与官方形态不符，已随上游 Base URL 版本根语义回正（与探针旧豁免、媒体链既有注释一致）。
- `GET /models` 和 `GET /v1/models` 继续由本地模型目录返回，不主动请求智谱上游模型列表。
- `/responses` 和 `/v1/responses` 默认不进入未配置映射的 GLM 通用 API 或 GLM Coding OpenAI 账号候选；（已随 2026-11-07 退役）原“普通 GLM OpenAI v1 账户声明 `responses -> chat_completions` 后走本地 bridge 改写”的分支已删除，GLM Chat 账户对 Responses 请求一律无候选。

方案目标的原生 Responses 边界：

- 命中 `profile_glm_coding_openai_responses_v1` 且模型目录明确声明 `responses` 时，`POST /responses` 与 `POST /v1/responses` 直连 `https://open.bigmodel.cn/api/v1/responses`（或同协议代理根地址），不经过 Chat bridge。
- Responses profile 只允许 `responses_json`、`responses_sse`；不能因客户端请求形态把 Chat modes 写入该档案，也不能把 Chat profile 的 Base URL 改成 `/api/v1`。
- Responses 的 `previous_response_id`、加密内容、压缩和托管工具等不透明状态按供应商/档案隔离。GPT 与 GLM、或不同 GLM profile 之间不得自动换号；无状态物化或同档案保证时应拒绝并保留原始错误。
- 官方页面尚未说明完整 Responses 字段、事件和模型白名单；未完成验证前，目标档案只在方案文档中存在，不得在账户导入、模型目录或健康检查中宣称已支持。

### 语音（TTS/STT 透传，M6 已实施，2026-10-04）

GLM 官方通用根提供 OpenAI 兼容语音端点（契约 §7.2，B 级官方确认）：glm 账户的语音请求走 **openai 透传分支**（无独立 adapter），与 Chat 同根同凭据。

- 端点：客户端 `POST /v1/audio/speech`（TTS）与 `POST /v1/audio/transcriptions|translations`（STT）；出站 URL 为版本根直拼——base 携带 glm 版本根 `/api/paas/v4`，操作路径为 `/audio/speech|transcriptions|translations`（不含版本前缀），经 `JoinUpstreamURL` 直拼、无服务根去重或 `/v1` 补缀分支（旧 `chainGlmVideoUpstreamURL` 服务根去重条款随版本根语义退役）。报文零改写透传（`response_format` 词表由上游裁决，网关零转码不做本地门禁）。
- 厂商扩展：`metadata`（键即厂商字段名，如声音复刻 `ref_audio`/`ref_text`）只新增并入上游 body 顶层（不覆盖既有字段，冲突 400 `metadata_conflict`），网关私有的 `metadata` 通道键不透传上游；未携带扩展参数时字节级透传。
- 鉴权：与 Chat 相同的 `Authorization: Bearer <GLM API Key>`。
- 端点模式：`audio_speech`/`audio_transcription_json` 属 openai 族共享 token，opt-in 显式勾选（写侧 `glmSpeechEndpointModeSet` 放行），不进默认集（glm 默认集仍只落 chat 对）。
- 目录：`cogtts`/`glm-tts` 两行（mode=audio、协议 `audio_speech`；2026-10-17 口径批起落国内字符价——官方 2 元/万字符 ÷7.0，此前「不落字符价」与更早的 2×10÷7.0 少 10 倍换算均作废）；**GLM-ASR 行待回填**（GLM-ASR-2512 系的官方国内现价页未列明——2026-10-17 复核：目录行保留 z.ai 国际站 $0.03/MTok 存档价，此前注记国内 16 元/百万 tokens 与之矛盾且均无现价佐证，待专门取证——STT 透传链路不依赖目录行，模型门由账户 `supportedModels` 显式配置承载）。GLM 目录主口径为国内站（open.bigmodel.cn，账户档案实连）人民币明文 ÷7.0，逐行取证见《模型价格数据源与取证指南》台账，锚点钉值在 `catalogdata_price_anchors_test.go`。
- 测试：Mock `media_glm_tts_ok`（OpenAI speech 形态回 wav）；链级 `TestChainMediaGlmSpeechUrlPassthroughRefAudio`/`TestChainMediaGlmSpeechUpstreamURLDedup`（出站 URL 归一 + ref_audio 只新增断言）；E2E `TestFullchainMediaSpeechGlmTTS`。

### 三协议模型与验证策略

Responses 模型能力必须独立于 Chat 能力维护。当前目录所有 GLM 模型仍以 `chat_completions` 为已验证事实；`glm-5.4`、`glm-5.3`、`glm-5.3-flash`、`glm-5-turbo` 仅作为待验证候选。通过 Mock JSON/SSE 和最小真实 Coding Plan 请求确认模型、reasoning、tool、usage、上下文和错误语义后，才把 `responses` 写入该模型的 `SupportedAPIProtocolsJSON`。未知或仅 Chat 的模型必须在候选阶段拒绝，不能运行时静默改投 Chat。

请求体：

- 默认保持 raw body passthrough，保留智谱扩展字段，例如 `thinking`、`reasoning_effort`、`tool_stream`、`do_sample` 等官方支持字段。
- 账户测试请求必须使用 Chat Completions 形态，避免沿用 GPT OAuth / Responses 测试路径。
- GLM 对 Chat Completions `messages[].role` 的支持应以官方文档和真实测试为准。若客户端传入 OpenAI 新式 `developer` role，GLM 可能返回角色错误；应在 GLM 供应商兼容层中把 `developer` 限定性降级为 `system`，或在本地提前返回清晰错误，不能把该规则写进全局 OpenAI v1 协议层。
- 一些 OpenAI 客户端允许 `temperature` 大于 `1`，而 GLM 可能只接受更窄范围。默认透传时让上游返回真实错误；如果后续需要本地纠偏，应作为 GLM 供应商兼容规则配置，不能影响 GPT 或其他 OpenAI-compatible 供应商。

请求头：

- 上游鉴权统一写入 `Authorization: Bearer <GLM API Key>`。
- 继续过滤本地认证头、代理链路头、hop-by-hop 头、Cookie、压缩相关头、SDK / tracing / 部署平台噪声头。
- 不从账号配置生成 `OpenAI-Organization`、`OpenAI-Project` 或 GPT / Codex 专属 header。
- Coding Plan 面向指定工具和产品环境；网关不应无故覆盖客户端 `User-Agent`。在安全过滤之后，尽量保留工具侧用于官方识别的普通请求形态，避免影响套餐额度识别。

系统主动请求（人工账户测试、J1 后台探活、J3b 主动模型检测和受控模型目录刷新）与普通网关转发是两个边界：系统请求没有真实下游客户端画像，因此由 `provider_protocol_profile_id` 选择最小的静态渠道身份。`profile_glm_coding_openai_v1` 和 `profile_glm_coding_anthropic_v1` 使用从 ZCode 模型请求确认的静态头（版本跟随 zcode.z.ai 官方 changelog 最新稳定维护，`upstreamidentity.ZCodeVersion`，2026-10-02 锚点 3.14.3）：`User-Agent: ZCode/3.14.3`、`HTTP-Referer: https://zcode.z.ai`、`X-ZCode-App-Version: 3.14.3`、`X-Title: Z Code@electron`。无法识别上游家族的 API Key 系统请求不注入任何客户端身份，保持传输层默认 Go User-Agent（BUG-0201：实测 supeai.cc 等第三方上游对已知代理客户端 UA 挂起，OpenCode UA-only 兜底已删除）。不生成 ZCode 的 `X-Client-Ts`、`X-Client-Sig`、`X-Client-Nonce`、`X-Device-Mid`、`X-Session-Id`、`X-Client-Pow` 等动态安全字段，也不把 ZCode 身份应用到 `profile_glm_general_openai_v1`。ZCode 版本可经系统设置 `upstreamClientVersionOverrides` 的 zcode 键热覆盖，见[上游客户端身份版本覆盖](上游客户端身份版本覆盖.md)。

普通网关请求仍保留真实调用方的客户端身份，不能全局覆盖成 ZCode 或其他客户端；探针使用的内部 `x-juhe-client-profile` 只用于本地构造，不得发送到智谱上游。其他已有精确客户端绑定档案（GPT/Codex、Anthropic OAuth、Gemini Code Assist、Grok OAuth）只在各自支持的请求形态沿用适配器身份；例如 GPT/Codex Responses 身份不套用到 `GET /models`。

## Codex Responses 到 Chat 桥接（已随 2026-11-07 跨协议映射退役删除）

> 本节全部内容为历史截面：GLM Chat 账号的 `responses -> chat_completions` bridge 与网关 summary compact 状态层已随 2026-11-07 跨协议映射退役全链删除，GLM OpenAI v1 账户不再承接 Responses / Codex 请求。GLM 承接 Responses 的唯一路径是未来落地原生 `profile_glm_coding_openai_responses_v1` 档案。

本节只描述 Chat-only 档案的兼容 bridge。原生 Responses 目标档案已发布独立 `/api/v1` 方案后，仍不能把 bridge 当成原生能力；两者要在 profile、endpoint modes、模型能力、审计和指标中分开。

当命中的仍是 GLM Chat 档案且需要兼容 Codex 客户端时，Responses 请求才通过普通 GLM OpenAI v1 账户的模型别名显式表达：下游仍看见 Responses SSE，账号真实上游调用 GLM Chat Completions SSE。API Key 和策略路由层不再保存 `responses -> chat_completions` 显式规则。

通用转换设计见 [Codex Responses 转 Chat 协议转换设计](Codex%20Responses转Chat协议转换设计.md)。GLM、DeepSeek 等只支持 Chat Completions 的 OpenAI v1 供应商通过普通账号 `responses -> chat_completions` 显式模型别名复用共享转换层；Anthropic/Gemini native 等其他跨协议方向仍由混合供应商账户复用共享转换层。

启用条件：

- 命中的账户必须是 GLM OpenAI v1 账户，且该账户显式配置 `responses -> chat_completions` 模型别名。
- 客户端画像由网关内部自动识别；账号模型别名只声明允许的下游协议和模型映射，不接收 API Key 默认画像。
- 下游请求必须命中账号允许的 OpenAI Responses 来源模型。
- 请求必须是 `POST /responses` 或 `POST /v1/responses`，并且是流式 Responses 请求。
- 目标账户真实能力必须支持 `chat_sse`。

请求转换：

- `/v1/responses` 改写为上游 `/chat/completions`，保留查询参数。
- `instructions` 转为 system message。
- Responses `input` 转为 Chat `messages`；`function_call` / `function_call_output` 转为 Chat 工具调用历史。
- 透传 `type=function` 的工具；`custom` 工具包装为 `custom__<name>` Chat function；`web_search`、MCP、image generation、computer use 等 Responses 原生托管工具不由 Chat-only bridge 代执行或伪造。GLM 搜索如走官方 MCP，应由调用方在本地 agent / MCP 配置后自行调用。
- `max_output_tokens` / `max_completion_tokens` 转为 `max_tokens`。
- 清理 Codex 专属 header，并把上游请求固定为 Chat SSE。

响应转换：

- Chat `delta.content` 和 `delta.refusal` 转为 Responses `response.output_text.delta`。
- Chat `delta.reasoning_content` 不转为普通文本，避免把 GLM 推理字段泄露给 Codex 普通输出；后续如需展示 reasoning，必须单独实现 Responses reasoning item 映射。
- Chat `delta.tool_calls` 累积后转为最终 `response.output_item.done` 的 `type=function_call` item。根据本次核对的 Codex 源码，普通 function call 不依赖 `response.function_call_arguments.delta`。
- Chat `web_search` wrapper 只代表普通 Chat function 调用能力，不能等价为 Responses 原生 `web_search`。当前桥接层会对下游传入的 `web_search` 返回正常 agent guidance，不向 GLM Chat 上游发送伪工具，也不输出 `web_search_call` 或 citation。
- Chat usage 转为 Responses usage；`reasoning_tokens` 保留在 `output_tokens_details.reasoning_tokens`。

边界：

- GLM Coding bridge 不等于 GLM 原生支持 OpenAI Responses；Chat 账户的 `supported_endpoint_modes` 仍保存 `chat_json/chat_sse`。原生 Responses 只能命中独立 Responses profile。
- GLM Coding bridge 不由普通 profile 或账号字段隐式开启；必须由普通账号模型别名显式启用。审计和排障应展示命中的账号、真实 GLM 上游和协议转换方向。
- 非 Codex 客户端、非流式 Responses、`web_search`、MCP、image generation 和 computer use 不在 Chat-only bridge 执行范围内；`/responses/compact` 由网关 summary compact 状态层处理，不是上游原生 compact。
- 通用 GLM API Key 不启用 Codex bridge。
- 审计和排障应同时展示下游 `/v1/responses` 与上游 `/chat/completions`，并保留 provider/profile/model 维度。

## 返回与 usage

GLM Chat Completions 返回应优先按 OpenAI v1 Chat 语义解析：

- JSON 响应读取 `choices[].message.content`、`choices[].message.tool_calls`、`finish_reason` 和 `usage`。
- 流式响应读取 `choices[].delta.content`、`choices[].delta.tool_calls` 和最后 usage chunk；如果上游没有返回 usage，只在已有可见输出时按现有估算兜底。
- 如果 GLM 返回 `reasoning_content` 或类似推理文本字段，响应语义检查和诊断展示应把它作为可见 / 诊断语义来源之一，但是否写给下游要遵循客户端协议兼容策略。
- usage 解析在保留 OpenAI Chat 通用字段的同时，要额外识别 GLM 可能返回的缓存命中、推理 token 或厂商扩展 usage 字段；如果字段未被本地归一化，必须在审计摘要中保留有界原始 usage 片段用于后续修正。

成本与统计：

- 通用 GLM API 的 token 成本按 GLM 模型目录价格估算。
- GLM Coding Plan 是套餐权益和 prompt / 周期额度语义，不等同于普通 API 余额扣费。本地仍可记录 token、请求数、错误数和成本估算，但不能把本地美元成本当作 Coding Plan 官方额度。
- Coding Plan 官方文档提到 5 小时和每周使用额度、不同套餐 prompts 额度和模型倍率；这些属于 Coding Plan 专属展示信息。当前不主动抓取或猜测套餐额度，只记录真实上游响应和本地使用统计。
- 不要臆造智谱 rate-limit header。只有真实请求或官方文档确认的响应头才能进入额度快照设计。

## 模型目录

GLM 模型目录必须单独维护在 `glm` 供应商下，不要混进 GPT 价格文件。

当前 GLM Chat 档案目录按官方文本模型维护；视觉、图像、视频、音频模型不混入这两个只声明 Chat Completions 的档案。当前可见文本模型包括，列表顺序同时作为账户测试和模型下拉框的默认优先顺序，按当前官方模型从新到旧维护：

- `glm-5.4`
- `glm-5.3`
- `glm-5.3-flash`
- `glm-5.3-flashx`
- `glm-5.2`
- `glm-5.1`
- `glm-5`
- `glm-5-turbo`
- `glm-4.7`
- `glm-4.7-flashx`
- `glm-4.7-flash`
- `glm-4.6`
- `glm-4.5`
- `glm-4.5-x`
- `glm-4.5-air`
- `glm-4.5-airx`
- `glm-4.5-flash`

`glm-5.2-free` 未出现在本次复核的官方模型和价格页里，已从内置模型与价格目录移除，也不再作为通用 GLM 默认检查模型。第三方中转仍暴露该别名时，只能由用户显式创建自定义模型和映射。

按当前产品目录边界，GLM 只内置 4.5 及更新系列。`glm-4-32b-0414-128k`、`glm-4-flashx-250414`、`glm-4-flash-250414` 已从内置事实源删除，不再为单一旧模型生成批量处理或美元换算列；第三方上游仍提供这些 ID 时只能显式创建自定义模型。

模型目录字段要求：

- `providerCode = glm`
- `model` 使用智谱官方模型 ID，小写和连字符按官方写法保留。
- `supportedApiProtocols` 当前填 `chat_completions`。
- `contextWindowTokens` 以官方模型页或 Coding Plan 工具文档为准；例如 Coding Plan 文档提示 `glm-5.2` 可按 `1000000` 上下文配置，其他模型常见为 `200000`，实际落库前仍需以官方模型页复核。
- `releaseDate` 用官方发布日期或官方文档可确认的上线日期，不确定时留空，不为了排序编造；同一代或日期不确定的模型使用内置目录顺序字段保持下拉框从新到旧。
- 价格只采信智谱官方价格页或官方模型页；第三方价格库和社区表格只能作为线索。
- `glm-5.4`（2026-11-23 Coding Plan 上线）官方按量价格页尚未列出；按用户提供的 Coding Plan 抵扣系数表（5.4 `4.6/1.1/16`、5.3 `6.9/1.7/24`）相对 5.3 官方价折算临时价：输入 `8×4.6/6.9=5.3333 元`、缓存 `2×1.1/1.7=1.2941 元`、输出 `28×16/24=18.6667 元` 每百万 tokens，÷7.0 落 USD，并在 `sourcePricingNote` 标明临时派生口径；官方价公布后按本文件与价格取证台账回正。规格字段（1M 上下文、`text/image` 输入、`low|high|max`）按 Coding Plan 文档与 5.3 同代口径暂记，官方模型页上线后复核。

智谱开源模型，例如 `GLM-4.5`、`GLM-5` 仓库和 Hugging Face / ModelScope 权重，可以作为自托管、vLLM、SGLang 或 Transformers 接入参考，但不等于智谱云 API 的模型 ID、上下文窗口或价格。自托管 GLM 如果通过 OpenAI-compatible vLLM / SGLang 暴露，应作为自定义 OpenAI-compatible 上游或独立自托管供应商处理，不直接套用智谱云价格。

## 分组、授权与 API Key 路由

GLM 默认只创建一个默认分组：默认 GLM 分组（按供应商命名，不绑定供应商）。通用 GLM API、GLM Coding OpenAI Chat、目标 Responses 和 GLM Coding Anthropic Messages 的差异由 AI 账户 `connection_preset_code`（`providerProtocolProfileId` 由其派生）和接入类型表达，不再拆成多个默认分组。

账户加入分组不再按 `providerCode` 校验（分组实体的供应商维度已退役）。分组只负责调度、并发、排序和 API Key 号池，不承接通用 / Coding / Anthropic 的协议语义。

API Key 绑定的路由策略允许跨供应商；一个本地 API Key 可以通过策略路由同时使用 GPT、GLM、DeepSeek 等账户所在的分组。请求进入网关后先按模型和账户能力筛选目标供应商，再在已绑定的分组内按账户自身接入类型、endpoint mode、支持模型和模型映射过滤候选账户。跨供应商路由详见 [自定义模型与模型映射设计](自定义模型与模型映射设计.md) 和 [策略路由设计](策略路由设计.md)。

## 账号测试

GLM 账户测试必须复用真实网关链路：

- OpenAI 标准测试路径使用 `/v1/chat/completions`。
- GLM Coding 账户的普通测试路径使用 `/v1/chat/completions`；**（已随 2026-11-07 退役）** 原“在普通 GLM OpenAI v1 账户配置 `responses -> chat_completions` 模型别名后从 `/v1/responses` 进入本地 bridge”的 Codex Responses bridge 路径已删除；GLM Chat 账户不再承接 Responses 入站。
- 方案目标的 Responses 档案实施后，必须增加独立 `/v1/responses` JSON/SSE 测试，确认请求命中 `/api/v1/responses`；该测试与 Chat bridge 分开计账和审计。
- 新建账户的检查模型由创建事务在最终支持模型集内解析（首个声明该检查形态的模型，无声明时回落首个支持模型），保存后后台检查严格使用账户自己的 `healthCheckModel`。
- OpenAI 标准测试请求不发送 Responses 字段，例如 `input`、`instructions`、`max_output_tokens`、`store` 或 Codex 专属 metadata；Codex bridge 已随 2026-11-07 跨协议映射退役删除。
- 人工测试成功或失败都不改写账户状态、检查模型、调度、冷却或最近错误。
- Coding Plan 测试会消耗套餐资源，应保持最小 prompt、低输出上限和明确的用户提示；账户页面不提供多账户批量测试。

## 接入前缺口审计

> 历史截面：以下为 GLM 正式接入前的缺口审计表。其中 Codex bridge / Responses → Chat 转换相关行已随 2026-11-07 跨协议映射退役删除；保留原表仅作实施过程溯源，现行能力以本文其余章节和 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §5.2 为准。

下列事项是正式实现前必须补齐或明确的缺口，避免把 GLM 当成 GPT API Key 的简单换壳：

| 范围 | 必补事项 | 风险 |
| --- | --- | --- |
| 官方资料 | 已核对 Coding Plan 工具接入表、Codex、Claude Code 和最新模型页：官方列出 Chat、Anthropic Messages、Responses 三个不同 Base URL；Responses 字段、事件和模型白名单仍需真实验证。 | 页面正文对 Responses 展开不足；若未按独立 profile 处理，容易把 `/responses` 错发到 Chat URL 或误把 bridge 当原生能力。 |
| Schema（PostgreSQL） | `provider_protocol_profiles` 必须支持同一 `provider_code + protocol_code + protocol_version` 下多条档案，或新增 `connection_type/profile_kind` 参与业务唯一约束。 | 现有唯一约束如果只按供应商和协议版本，会阻止 `profile_glm_general_openai_v1` 与 `profile_glm_coding_openai_v1` 同时 seed；Anthropic Messages 档案也必须独立保存。（原"SQLite schema"口径为双方言时期表述，已随 2026-10-25 存储收口退役。） |
| 供应商档案 | 在现有三个档案外新增目标 `profile_glm_coding_openai_responses_v1`、Responses profile family 和单个默认 GLM 分组，不复用 GPT 或官方 Anthropic 档案。 | 只靠 `base_url` 区分会导致模型目录、价格、账号测试和错误排障混用。 |
| Driver 注册 | 新增 GLM provider driver、credential driver、model pricing/catalog driver 和前端 provider capability，不只新增数据库 seed。 | 未注册 driver 时会在凭据归一化、上游 URL 构造、模型目录或价格查找处失败。 |
| 账户创建 | 前端、后端写接口、导入协议和外部推送接口都要显式接收 `providerProtocolProfileId`，编辑时默认不允许原地切换接入类型。 | 只保存 `accounts.account_type = api_key`（revision 38 起列名由 `type` 更名）无法区分通用 API Key、Coding Plan Key 与 Coding Anthropic Key，后续无法判断额度、默认模型和测试入口。 |
| 导入导出 | GLM 导出必须输出可 round-trip 的 `providerProtocolProfileId`，导入预览、确认导入和导出 JSON 的字段白名单保持一致。 | 如果导出只保留 `providerCode/type/base_url`，重新导入时只能猜档案，容易把 Coding Key 导成通用账号。 |
| Base URL | 通用档案默认 `https://open.bigmodel.cn/api/paas/v4`，Coding Chat 档案默认 `https://open.bigmodel.cn/api/coding/paas/v4`，Coding Anthropic 档案默认 `https://open.bigmodel.cn/api/anthropic/v1`，目标 Responses 档案默认 `https://open.bigmodel.cn/api/v1`；均为版本根语义（含服务/版本前缀），操作路径不含版本前缀，直拼不得生成重复 `/v1`、漏掉 `/chat/completions`、`/responses` 或误拼 Anthropic `/messages`。 | OpenAI SDK 的 `base_url` 语义与上游 HTTP API 原始路径容易混淆；Chat 与 Responses 根地址不同，错误复用 helper 会导致错端点。 |
| Endpoint mode | 现有 GLM Chat 档案默认仅 `chat_json/chat_sse`，Anthropic 档案仅 Messages；目标 Responses 档案单独允许 `responses_json/responses_sse`。**（已随 2026-11-07 退役）** 原 Chat-only 账号的 `responses -> chat_completions` 显式 bridge 已删除，不再可用。 | 如果沿用 GPT API Key 默认四项能力，Responses 请求可能被误认为上游原生支持；跨协议 bridge 退役后，GLM Chat 账户不承接 Responses 入站，原生 Responses 需独立档案。 |
| 协议转换 | Codex Responses -> Chat Completions 转换必须复用共享 adapter，供应商 driver 只配置启用条件、默认模型、Base URL 和局部差异。 | 如果把转换写死在 GLM，后续 DeepSeek 等供应商会复制协议逻辑，工具调用、reasoning、usage 和错误事件容易分叉。 |
| 请求兼容 | 默认透传 GLM 扩展字段；`developer` role、`response_format`、`temperature`、`thinking/reasoning_effort` 等差异只在 GLM 供应商层处理或提示，不写进全局 OpenAI v1 规则。 | 全局改写会影响 GPT、DeepSeek 和其他 OpenAI-compatible 上游；完全忽略差异会让常见客户端错误难排查。 |
| 错误处理 | 通用客户端完整 `2xx` / 普通 JSON / SSE payload 透明；所有请求的完整非 `2xx` 只按 `response.ok=false` 做内容无关的请求级候选接管，transport / timeout 进入统一错误输入。图片、文件和其他请求在语义未提交时同样切换候选。只有精确客户端画像或用户显式策略才允许解释声明范围内的 `finish_reason` / Coding Plan 错误码。 | 直接按状态码或错误正文硬编码限流 / 异常会破坏协议中立边界。 |
| 账号切换与恢复 | GLM Chat/Anthropic 继续按现有探针；目标 Responses 增加独立 JSON/SSE 探针。原生 Responses 的不透明状态不得在 GPT、GLM 或不同 GLM profile 间自动换号；Chat bridge 仍标记 `responses -> chat_completions`。 | Coding Plan 测试会消耗套餐；后台批量探测或错误恢复如果不节流，会把套餐额度浪费用在恢复任务上。 |
| 模型目录 | GLM 云 API 模型、Coding Plan 模型、历史别名和 `glm-5.2[1m]` 这类工具侧模型后缀要逐项确认；开源权重只作为自托管参考，不等于云 API 模型。 | 把开源模型 ID、工具侧别名或已自动升级旧模型当成官方 API 计价模型，会导致 `/v1/models`、模型映射和成本估算失真。 |
| 价格与 usage | 按官方价格页维护 GLM 价格；解析 `usage.prompt_tokens_details.cached_tokens`、推理 token 和 GLM 扩展 usage 字段；Coding Plan 的本地成本只作估算，不代表官方套餐余额。 | 普通 API 计费和 Coding 套餐权益语义不同，不能把本地美元成本展示成 Coding Plan 额度；漏解析推理 / 缓存字段会导致成本和诊断偏差。 |
| 统计聚合 | `usage_records`、审计尝试、模型排行、错误排行和 AI 性能窗口都必须带 `providerCode=glm`、`providerProtocolProfileId` 和实际 `model`；业务统计继续由 worker 预聚合，不在接口实时扫明细。 | GLM 通用和 Coding 可能有同名模型，仅按 `providerCode + model` 聚合会混掉不同档案的用量和错误。 |
| 模型映射 | 下游模型名必须路由到目标连接 preset；账户级模型映射要保存下游模型和 GLM 实际上游模型，用实际上游模型查价。 | 误把其他供应商的账号池当作 GLM 档案，或让模型名在多个供应商档案中含义不清，会导致跨供应商错调度。 |
| 审计排障 | 审计尝试、使用记录详情和错误详情应展示 `providerProtocolProfileId`、GLM 接入类型、下游模型、实际上游模型、价格模型和有界 usage 摘要。 | Coding Plan Key 错档案、同名模型路由、usage 字段异常时，只靠账号和分组反查定位成本高。 |
| 授权与分组 | GLM 账户加入任意普通分组（分组不绑定供应商）；授权实例继承来源账户档案和上游凭据事实，调度时再按账户接入类型、endpoint mode、支持模型和模型映射过滤。 | 如果把通用 / Coding / Anthropic 写成分组语义，会导致默认分组膨胀，用户创建账户时难以选择正确号池。 |
| 前端体验 | 账户创建页、编辑页、批量导入说明、模型选择、测试连接、错误提示、状态标签和日志筛选要区分通用（Chat API Key）、Coding Plan OpenAI（Coding API Key）、Coding Anthropic（Claude API Key）三个接入类型（2026-10-17 起展示名为协议短词，档案细节由描述文案承载）；目标档案未实施前不得出现在可提交枚举。 | 用户把 Key 填错档案时，如果前端只显示“API Key”，无法定位是 Key 无效还是接入类型选错。 |
| Mock 与验证 | Mock AI 回归脚本和真实烟测需覆盖四档案目标矩阵、Chat JSON/SSE、Messages JSON/SSE、Responses JSON/SSE、未配置映射的 Chat 账号拒绝原生 Responses、错误响应、无 usage 流式、错档案 Key、分组不绑定供应商和统计落库。 | 只测保存账户会漏掉网关调度、协议转换、切号、恢复、usage 和统计链路的集成问题。 |
| Anthropic 端点 | Coding Plan 的 Anthropic Messages 端点已纳入独立 `profile_glm_coding_anthropic_v1`，只启用 Messages JSON/SSE。 | 该端点不能混进 OpenAI Chat 档案；公开 schema、header、usage 和 stream 细节仍需按 mock / 真实上游持续验收。 |
| 套餐规则 | Coding Plan 官方定位为指定开发工具和产品环境使用；中转暴露给通用业务调用前需要确认使用边界。 | 错把 Coding Plan 当普通 GLM API 池对外共享，可能不符合套餐规则或触发公平使用限制。 |

## 导入导出协议

账户导入协议新增 GLM 示例时，应使用项目自定义 JSON，不直接兼容智谱控制台导出格式。

推荐写法：

```json
{
  "name": "智谱 GLM Coding 账号 1",
  "providerCode": "glm",
  "providerProtocolProfileId": "profile_glm_coding_openai_v1",
  "type": "api_key",
  "status": "pending_test",
  "groupName": "默认 GLM 分组",
  "credentials": {
    "api_key": "zhipu-api-key",
    "base_url": "https://open.bigmodel.cn/api/coding/paas/v4",
    "supported_endpoint_modes": ["chat_json", "chat_sse"]
  }
}
```

`providerProtocolProfileId` 是导入协议层用于区分同供应商多 API Key 接入类型的唯一字段。后端落库时以 `providerCode + providerProtocolProfileId` 校验目标档案，再保存 `accounts.account_type = api_key`（revision 38 起列名由 `type` 更名）；不能只靠用户手填 `base_url` 推断档案。

导出 GLM 账户时也必须写回 `providerProtocolProfileId`，保证“导出 JSON -> 导入预览 -> 确认导入”能还原到原 `provider_protocol_profile_id`。

## 实施清单

- [x] 新增 `glm` 供应商种子、供应商常量和 profile family。
- [x] 调整 `provider_protocol_profiles` 唯一约束，允许同一 `glm + openai/v1` 下存在通用和 Coding 两套档案。
- [x] 新增 `profile_glm_general_openai_v1` 和 `profile_glm_coding_openai_v1`。
- [x] 新增 `profile_glm_coding_anthropic_v1`。
- [x] 新增单个默认 GLM 分组，账户按接入类型区分协议档案。
- [x] 新增 GLM provider driver、credential driver、模型价格 / 目录 driver 和前端 provider capability。
- [x] 前端账户创建在选择 `智谱 GLM` 后展示“Chat API Key”“Coding API Key”“Claude API Key”（2026-10-17 起的协议短词展示名；原名分别为“通用 GLM API Key”“GLM Coding Plan Key”“GLM Coding Anthropic Key”）。
- [x] 后端账户创建、编辑、导入、导出和公开推送接口按 `providerProtocolProfileId` 校验 GLM 协议档案，并保证导出导入 round-trip。
- [x] GLM 默认 `supported_endpoint_modes` 只启用 Chat JSON/SSE。
- [x] GLM Coding Anthropic 默认 `supported_endpoint_modes` 只启用 Messages JSON/SSE。
- [x] （已随 2026-11-07 退役）普通 GLM OpenAI v1 账号模型别名不再可承接 `responses -> chat_completions`；Anthropic / Gemini native 等其他跨协议桥接同样不存在账户载体。
- [x] GLM 上游 URL 构造按版本根语义：base 携带 `/api/paas/v4`、`/api/coding/paas/v4` 等版本根，操作路径不含版本前缀，无 `/v1` 补插（openai 档案文本面旧多拼 `/v1` 形态已回正）。
- [x] GLM Anthropic v1 档案复用共享 Anthropic adapter，但保持独立供应商 / 分组 / 统计语义。
- [x] 抽出通用 `Codex Responses -> Chat Completions` bridge；普通 GLM Coding 档案不再隐式启用，由账号模型别名显式复用。
- [x] Mock 回归覆盖普通 GLM Coding OpenAI 标准账号拒绝 Codex / Responses，避免把 Chat-only 账号误认为原生 Responses 上游。
- [x] 账号测试、手动诊断、健康检测和冷却复测默认走 Chat Completions。
- [x] GLM 模型目录和价格目录单独建文件，成本估算按 `providerCode=glm` 查找。
- [x] 模型映射和账号支持模型限制按 GLM 目录校验，并能把下游模型路由到正确 GLM 档案。
- [x] 使用记录、审计尝试、错误处理、冷却恢复和统计链路复用现有 provider / profile / model 维度。
- [x] 导入示例、mock AI 回归脚本、真实烟测脚本和测试说明同步更新。
- [x] 文档、导入协议、接口契约、[PostgreSQL 与 Redis 高性能模式设计](PostgreSQL与Redis高性能模式设计.md)（原 SQLite 存储说明，已随 2026-10-25 存储收口退役）、模型目录清洗和测试说明同步更新。

### 2026-09-09 三协议适配待实施

- [ ] 新增 `profile_glm_coding_openai_responses_v1`，绑定 `https://open.bigmodel.cn/api/v1`、`responses` family 和 `responses_json/responses_sse`。
- [ ] 同步 Go seed、账户 endpoint mode 归一化、URL 构造、后台健康/模型探针、身份 header 白名单和前端 profile/import/export 枚举。
- [ ] 为模型目录建立独立 Responses 能力白名单；在真实证据前不把全部 GLM 模型标记为 `responses`。
- [ ] Mock 覆盖 Responses JSON/SSE、usage/reasoning/tool/error、原生 Responses 与 Chat bridge 分流，以及 GPT/GLM 原生 Responses 不透明状态换号拒绝。
- [ ] 用最小 Coding Plan 请求验证候选模型和真实事件语义，通过后才 Promote 为可用能力。

## 实测记录

2026-06-20 使用真实 `https://vsllm.com/v1` 上游做过验证：

- 直接 Chat Completions：`glm-5.2` 和 `glm-5-turbo` 可返回 200 和 usage；`glm-5.2-free` 在 60 秒窗口内超时。
- 直接 `/v1/responses`：2026-06-20 对 `vsllm.com/v1` 代理的历史请求未按 Codex Responses 协议成功返回；这只能说明当时代理路径未验证通过，不能否定智谱官方当前公布的 `/api/v1` Responses 端点。官方端点仍需按本计划重新做 Mock 与最小真实请求验证。
- （已随 2026-11-07 退役）历史本地 GLM Coding Codex bridge 曾验证 `glm-5.2` 和 `glm-5-turbo` 可返回 Responses SSE；该路径先后从 API Key / 策略路由层移除、又随跨协议映射退役全链删除，GLM 账号不再存在 `responses -> chat_completions` 模型别名入口。
- Mock AI 已覆盖 Chat JSON/SSE、GLM Coding OpenAI 标准账号拒绝 Codex / Responses、错误切号和分组硬边界。

2026-06-24 本轮修订复测：

- `pnpm --filter juhe-ai-backend test:glm-real-gateway-e2e` 当前只覆盖 GLM Chat JSON/SSE 真实能力；旧 bridge 真实记录仅作为历史，不再作为当前验收项。
- 同轮 mock 回归继续覆盖 `web_search` guidance 且不命中 GLM Chat 上游；GLM 搜索不由本地 bridge 代执行，应走调用方本地 MCP、GLM 官方 MCP 或未来上游原生能力。

## 验证要求

当前代码落地后至少覆盖：

- 创建 Chat API Key（通用 GLM）账户，保存后落到 `profile_glm_general_openai_v1`。
- 创建 Coding API Key（GLM Coding Plan）账户，保存后落到 `connection_preset_code=glm_coding_openai_v1`（`providerProtocolProfileId=profile_glm_coding_openai_v1`）。
- 两类账户的连接行默认 endpoint mode 均为 `chat_json/chat_sse`；（已随 2026-11-07 退役）原“显式 `responses -> chat_completions` 模型别名命中时通过 bridge 承接流式 Responses”的分支已删除。
- 两类账户可加入同一普通分组（分组不绑定供应商），账户协议档案由账户接入类型区分。
- OpenAI 标准账户测试使用 `/v1/chat/completions`；GLM Coding 普通账户测试也使用 `/v1/chat/completions`；通用 GLM API 默认模型为 `glm-5.2`，GLM Coding Plan 默认模型为 `glm-5.2`。
- 网关请求通用 GLM API 时命中 `https://open.bigmodel.cn/api/paas/v4/chat/completions`。
- 网关请求 GLM Coding Plan 时命中 `https://open.bigmodel.cn/api/coding/paas/v4/chat/completions`。
- Codex 客户端请求 GLM Coding 普通账户 `/v1/responses` 时一律无候选（跳过该账户）——原 `responses -> chat_completions` 显式映射分支已随 2026-11-07 跨协议映射退役删除，不再存在“命中映射后本地改写”的路径。
- GLM Coding bridge 不向下游泄露 `chat.completion.chunk`，也不把 `reasoning_content` 作为普通 `output_text`。
- 客户端 `GET /v1/models` 返回本地可见 GLM 模型，不请求智谱上游。服务端受控目录探针带内部标记时，通用 GLM / GLM Coding OpenAI API Key 才会转发到账户自身 Base URL 下的 `.../models`；必须保留 `/api/paas/v4` 或 `/api/coding/paas/v4` 路径，不能错误拼成通用 `/v1/models`。
- GLM 响应 usage 能写入使用记录；无 usage 的流式可见输出按现有估算兜底。
- Coding Plan Key 错填到通用档案或通用 Key 错填到 Coding 档案时，测试失败信息能让用户区分接入类型错误。
- 方案目标的 `profile_glm_coding_openai_responses_v1` 仅在模型目录声明 `responses` 且探针确认 `/api/v1/responses` 后可启用；其 JSON/SSE 测试、usage/reasoning/tool 语义和不透明状态换号防火墙必须与 Chat bridge 分开验收。
