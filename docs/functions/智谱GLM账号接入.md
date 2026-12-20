# 智谱 GLM 账号接入

## 范围

> 目录同步边界：GLM 的上游模型目录只由用户手动刷新账户草稿调用，内部标记仅保护该受控转发。账户弹框打开、字段变更、取消以及测试或确认不会自动同步；测试或确认遇到缺少支持模型或检查模型时只提示并中止。人工 / 草稿测试、激活、健康、恢复和调度直接验证 Chat 或 Messages endpoint；目录 `404` 或未开放不能阻断已配置完整模型账户的使用，客户端模型目录仍由本地返回。

智谱 GLM 支持两个 preset，分别为 `glm_general_openai_v1`（OpenAI 兼容 Chat，含视频 / 音频域）和 `glm_coding_anthropic_v1`（Anthropic Messages）。客户端画像由网关识别。账户支持项允许目录外原名与末尾通配，检查模型须为具体支持项，见[自定义模型与模型映射设计](自定义模型与模型映射设计.md)。

官方资料显示，智谱面向本项目最相关的接入形态：

- 通用 GLM API：支持 OpenAI API 兼容调用，OpenAI SDK 只需要替换 API Key 和 `base_url`，默认地址为 `https://open.bigmodel.cn/api/paas/v4/`。参考 [OpenAI API 兼容](https://docs.bigmodel.cn/cn/guide/develop/openai/introduction) 和 [HTTP API](https://docs.bigmodel.cn/cn/guide/develop/http/introduction)。
- GLM Coding Plan 的 Anthropic Messages 端点：官方文档给出 `Anthropic Messages` 协议端点根 `https://open.bigmodel.cn/api/anthropic`；该端点落地为 `glm_coding_anthropic_v1` preset，不混入 OpenAI 兼容 preset。网关默认版本根为官方形式 + `/v1`（`https://open.bigmodel.cn/api/anthropic/v1`），操作路径不含 `/v1` 前缀（`/messages` 直拼）。
- GLM Coding Plan 的 OpenAI Chat Completions 端点 `https://open.bigmodel.cn/api/coding/paas/v4` 与 OpenAI Responses 端点 `https://open.bigmodel.cn/api/v1` 仅保留为官方资料事实；本项目没有对应可创建 preset，旧 `glm_coding_openai_v1` 已删除，不得通过手填 Base URL 伪装为 Coding OpenAI 账户。

结论：

- GLM 账户唯一形态为 API Key，创建时只选择协议族 `openai` 或 `anthropic`；底层 `account_type` / `oauth_type` 维度已由 revision 39 删除。
- `openai` 协议族唯一解析为 `glm_general_openai_v1`（默认 Base URL `https://open.bigmodel.cn/api/paas/v4`）；`anthropic` 协议族唯一解析为 `glm_coding_anthropic_v1`（默认 Base URL `https://open.bigmodel.cn/api/anthropic/v1`）。
- 创建、编辑和导入按接入档案填写协议、检查协议与 `baseUrl`，不接受 `type`、`accountType`、`connections[]`、`providerProtocolProfileId`、`endpointModes`、`healthCheckConnectionPresetCode` 或 `healthCheckEndpointMode`；公开 API `/__aipublic__/account/add|update` 兼容旧 `providerProtocolProfileId` 作为 `protocolFamily` 的历史档案别名（映射到该 vendor 的 chat 协议族、须与显式协议族一致，OAuth 档案别名拒绝）。端点形态由 registry 自动派生。
- GLM Coding Plan Key 与通用 GLM API Key 不通用；把 Key 填错协议族或 Base URL 会表现为测试失败或额度不可用，前端只通过测试结果提示，不再用账户类型分段区分。

## 供应商与协议族

新增供应商：

```ts
type ProviderCode = 'glm'
type ProtocolFamily = 'openai' | 'anthropic'
type ProviderProtocolProfileId = 'profile_glm_general_openai_v1' | 'profile_glm_coding_anthropic_v1' // 仅历史兼容展示
```

建议显示名称为 `智谱 GLM`。`glm` 是独立供应商，不能复用 `gpt` 供应商、`profile_gpt_openai_v1` 或 GPT / Codex 客户端策略。不存在 `openai` 聚合目录；GLM 自身账号池、分组、模型价格和响应策略归属于 `glm`。

目标协议族与 preset：

| preset | 协议 | 默认 Base URL（版本根） | 协议族 | 支持能力域 | 真实 endpoint mode |
| --- | --- | --- | --- | --- | --- |
| `glm_general_openai_v1` | `openai/v1` | `https://open.bigmodel.cn/api/paas/v4` | `openai` | chat / video / audio | chat 域 `chat_json`、`chat_sse` |
| `glm_coding_anthropic_v1` | `anthropic/v1` | `https://open.bigmodel.cn/api/anthropic/v1` | `anthropic` | chat | `messages_json`、`messages_sse`（不含 Count Tokens） |

协议族身份由 `shared/contracts` 连接器 registry 的 preset↔profile 唯一映射承载。分组名称唯一约束为 `(system_account_id, name)`、每个系统账户作用域最多一个默认分组；分组实体的 `provider_code` 供应商维度已退役，账户加入分组不再按 `provider_code` 校验（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md)）。

## 创建账户

前端创建流程为“供应商 -> 协议族 -> 凭据与调度配置”。选择 `智谱 GLM` 后只展示协议族选择：`openai`（通用 GLM OpenAI 兼容）或 `anthropic`（GLM Coding Anthropic Messages）。

| 协议族 | preset | 凭据字段 | 默认检查模型 |
| --- | --- | --- | --- |
| `openai` | `glm_general_openai_v1` | `api_key`、`base_url` | `glm-5.4` |
| `anthropic` | `glm_coding_anthropic_v1` | `api_key`、`base_url` | `glm-5.4` |

保存规则：

- 新建 GLM 账户默认写入 `pending_test`，测试通过后才允许正常调度。
- `base_url` 默认按协议族填充，允许用户修改为同协议的代理地址或专属部署地址，但必须继续通过 SSRF 防护和对应协议 base URL 校验。
- 端点形态由 registry 自动派生：`openai` 协议族 chat 域播种 `chat_json` / `chat_sse`；`anthropic` 协议族播种 `messages_json` / `messages_sse`，不默认启用 `message_token_counting`。创建 / 编辑不接受 `supported_endpoint_modes` 或 `endpointModes` 显式覆盖。
- GLM 账号不保存账户级客户端兼容开关；Codex / Claude Code 等客户端画像仍由网关内部识别。
- 编辑不允许切换协议族或协议面（均不可变，换协议请新建账户）；Base URL 可编辑，服务端按库中行 `(vendor=glm, domain, protocolFamily, protocolFace)` 重算 preset、连接行与端点形态，但不会迁移既有分组、授权实例或历史统计归属，用户需自行确认模型与调度兼容性。
- GLM 账户只支持 API Key。
- 通用 GLM OpenAI 账户只具备 Chat Completions 请求能力（视频 / 音频域按 registry 能力另计）；Anthropic 账户只具备 Anthropic v1 Messages 请求能力，不承接 Codex Responses。
- Coding Plan Key 与平台其他 API Key 不通用；如果用户把通用 API Key 与 Coding Plan Base URL 混配，可能无法使用 Coding 套餐额度，应通过表单提示和测试结果提示区分。

## 网关请求边界

GLM OpenAI Chat 档案复用 OpenAI v1 Chat Completions 协议适配器。

请求路径：

- 客户端可请求 `/chat/completions` 或 `/v1/chat/completions`。
- 网关把请求发往所选档案的版本根 `base_url` + 不含版本前缀的操作路径（`/chat/completions`），`TrimRight(base_url,"/")` 直拼、无 `/v1` 补插；GLM 官方版本根（`/api/paas/v4`）直接作为 base，最终 URL 为 `https://open.bigmodel.cn/api/paas/v4/chat/completions`。
- `GET /models` 和 `GET /v1/models` 继续由本地模型目录返回，不主动请求智谱上游模型列表。
- GLM 不承接 `/responses` 和 `/v1/responses`，模型别名不能改变协议。

### 语音（TTS/STT 透传）

GLM 官方通用根提供 OpenAI 兼容语音端点（契约 §7.2，B 级官方确认）：glm 账户的语音请求走 **openai 透传分支**（无独立 adapter），与 Chat 同根同凭据。

- 端点：客户端 `POST /v1/audio/speech`（TTS）与 `POST /v1/audio/transcriptions|translations`（STT）；出站 URL 为版本根直拼——base 携带 glm 版本根 `/api/paas/v4`，操作路径为 `/audio/speech|transcriptions|translations`（不含版本前缀），经 `JoinUpstreamURL` 直拼、无服务根去重或 `/v1` 补缀分支。报文零改写透传（`response_format` 词表由上游裁决，网关零转码不做本地门禁）。
- 厂商扩展：`metadata`（键即厂商字段名，如声音复刻 `ref_audio`/`ref_text`）只新增并入上游 body 顶层（不覆盖既有字段，冲突 400 `metadata_conflict`），网关私有的 `metadata` 通道键不透传上游；未携带扩展参数时字节级透传。
- 鉴权：与 Chat 相同的 `Authorization: Bearer <GLM API Key>`。
- 端点模式：`audio_speech`/`audio_transcription_json` 属 openai 族共享 token，opt-in 显式勾选（写侧 `glmSpeechEndpointModeSet` 放行），不进默认集（glm 默认集仍只落 chat 对）。
- 目录：`cogtts`/`glm-tts` 两行（mode=audio、协议 `audio_speech`；国内字符价——官方 2 元/万字符 ÷7.0，此前「不落字符价」与更早的 2×10÷7.0 少 10 倍换算均作废）；**GLM-ASR 行待回填**（GLM-ASR-2512 系的官方国内现价页未列明——2026-10-17 复核：目录行保留 z.ai 国际站 $0.03/MTok 存档价，此前注记国内 16 元/百万 tokens 与之矛盾且均无现价佐证，待专门取证——STT 透传链路不依赖目录行，模型门由账户 `supportedModels` 显式配置承载）。GLM 目录主口径为国内站（open.bigmodel.cn，账户档案实连）人民币明文 ÷7.0，逐行取证见《模型价格数据源与取证指南》台账，锚点钉值在 `catalogdata_price_anchors_test.go`。
- 测试：Mock `media_glm_tts_ok`（OpenAI speech 形态回 wav）；链级 `TestChainMediaGlmSpeechUrlPassthroughRefAudio`/`TestChainMediaGlmSpeechUpstreamURLDedup`（出站 URL 归一 + ref_audio 只新增断言）；E2E `TestFullchainMediaSpeechGlmTTS`。

### 模型与验证边界

Responses 模型能力必须独立于 Chat 能力维护。当前目录所有 GLM 模型仍以 `chat_completions` 为已验证事实；`glm-5.4`、`glm-5.3`、`glm-5.3-flash`、`glm-5-turbo` 仅作为待验证候选。通过 Mock JSON/SSE 和最小真实 Coding Plan 请求确认模型、reasoning、tool、usage、上下文和错误语义后，才把 `responses` 写入该模型的 `SupportedAPIProtocolsJSON`。未知或仅 Chat 的模型必须在候选阶段拒绝，不能运行时静默改投 Chat。

请求体：

- 默认保持 raw body passthrough，保留智谱扩展字段，例如 `thinking`、`reasoning_effort`、`tool_stream`、`do_sample` 等官方支持字段。
- OpenAI 账户测试请求必须使用 Chat Completions 形态，避免沿用 GPT / Responses 测试路径。
- GLM 对 Chat Completions `messages[].role` 的支持应以官方文档和真实测试为准。若客户端传入 OpenAI 新式 `developer` role，GLM 可能返回角色错误；应在 GLM 供应商兼容层中把 `developer` 限定性降级为 `system`，或在本地提前返回清晰错误，不能把该规则写进全局 OpenAI v1 协议层。
- 一些 OpenAI 客户端允许 `temperature` 大于 `1`，而 GLM 可能只接受更窄范围。默认透传时让上游返回真实错误；如果后续需要本地纠偏，应作为 GLM 供应商兼容规则配置，不能影响 GPT 或其他 OpenAI-compatible 供应商。

请求头：

- 上游鉴权统一写入 `Authorization: Bearer <GLM API Key>`。
- 继续过滤本地认证头、代理链路头、hop-by-hop 头、Cookie、压缩相关头、SDK / tracing / 部署平台噪声头。
- 不从账号配置生成 `OpenAI-Organization`、`OpenAI-Project` 或 GPT / Codex 专属 header。
- Coding Plan 面向指定工具和产品环境；网关不应无故覆盖客户端 `User-Agent`。在安全过滤之后，尽量保留工具侧用于官方识别的普通请求形态，避免影响套餐额度识别。

系统主动请求（人工账户测试、J1 后台探活、J3b 主动模型检测和受控模型目录刷新）与普通网关转发是两个边界：系统请求没有真实下游客户端画像，因此由 vendor + 连接 preset 选择最小的静态渠道身份。`glm_coding_anthropic_v1` 使用从 ZCode 模型请求确认的静态头（版本跟随 zcode.z.ai 官方 changelog 最新稳定维护，`upstreamidentity.ZCodeVersion`，2026-10-02 锚点 3.14.3）：`User-Agent: ZCode/3.14.3`、`HTTP-Referer: https://zcode.z.ai`、`X-ZCode-App-Version: 3.14.3`、`X-Title: Z Code@electron`。无法识别上游家族的 API Key 系统请求不注入任何客户端身份，保持传输层默认 Go User-Agent（BUG-0201：实测 supeai.cc 等第三方上游对已知代理客户端 UA 挂起，OpenCode UA-only 兜底已删除）。不生成 ZCode 的 `X-Client-Ts`、`X-Client-Sig`、`X-Client-Nonce`、`X-Device-Mid`、`X-Session-Id`、`X-Client-Pow` 等动态安全字段，也不把 ZCode 身份应用到 `glm_general_openai_v1`。ZCode 版本可经系统设置 `upstreamClientVersionOverrides` 的 zcode 键热覆盖，见[上游客户端身份版本覆盖](上游客户端身份版本覆盖.md)。

普通网关请求仍保留真实调用方的客户端身份，不能全局覆盖成 ZCode 或其他客户端；探针使用的内部 `x-juhe-client-profile` 只用于本地构造，不得发送到智谱上游。其他已有精确客户端绑定档案（GPT/Codex、GLM Coding Anthropic / ZCode 等）只在各自支持的请求形态沿用适配器身份；例如 GPT/Codex Responses 身份不套用到 `GET /models`。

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

GLM 默认只创建一个默认分组：默认 GLM 分组（按供应商命名，不绑定供应商）。OpenAI 兼容与 Anthropic Messages 的差异由 AI 账户 `connection_preset_code`（由 `protocolFamily` 派生）表达，不再拆成多个默认分组。

账户加入分组不再按 `providerCode` 校验。分组只负责调度、并发、排序和 API Key 号池，不承接 OpenAI / Anthropic 的协议语义。

API Key 绑定的路由策略允许跨供应商；一个本地 API Key 可以通过策略路由同时使用 GPT、GLM、DeepSeek 等账户所在的分组。请求进入网关后先按模型和账户能力筛选目标供应商，再在已绑定的分组内按账户自身协议族、endpoint mode、支持模型和模型映射过滤候选账户。跨供应商路由详见 [自定义模型与模型映射设计](自定义模型与模型映射设计.md) 和 [策略路由设计](策略路由设计.md)。

## 账号测试

GLM 账户测试必须复用真实网关链路：

- OpenAI 标准测试路径使用 `/v1/chat/completions`。
- Coding Plan 的 Anthropic 账户使用 `/v1/messages`。
- 新建账户的检查模型由创建事务在最终支持模型集内解析（首个声明该检查形态的模型，无声明时回落首个支持模型），保存后后台检查严格使用账户自己的 `healthCheckModel`。
- OpenAI 标准测试请求不发送 Responses 字段，例如 `input`、`instructions`、`max_output_tokens`、`store` 或 Codex 专属 metadata。
- 人工测试成功或失败都不改写账户状态、检查模型、调度、冷却或最近错误。
- Coding Plan 测试会消耗套餐资源，应保持最小 prompt、低输出上限和明确的用户提示；账户页面不提供多账户批量测试。

## 导入导出协议

账户导入协议新增 GLM 示例时，应使用项目自定义 JSON，不直接兼容智谱控制台导出格式。

使用[账户导入协议](AI账户导入协议.md)的 v4 或 v5 结构，`providerCode` 为 `glm`，支持协议与检查协议须符合所选接入档案。通用 OpenAI 接入的 `baseUrl` 为 `https://open.bigmodel.cn/api/paas/v4`。`glm_coding_openai_v1` 已删除，导入或公开推送提交该 preset / Coding OpenAI 类型一律拒绝。

## 验证要求

至少覆盖以下场景。

- 创建 `protocolFamily=openai` 的 GLM API Key 账户，保存后落到 `glm_general_openai_v1` preset。
- 创建 `protocolFamily=anthropic` 的 GLM API Key 账户，保存后落到 `glm_coding_anthropic_v1` preset；`glm_coding_openai_v1` 提交一律拒绝。
- OpenAI 协议族 chat 域连接行默认端点形态为 `chat_json/chat_sse`；Anthropic 协议族为 `messages_json/messages_sse`。
- 两类账户可加入同一普通分组（分组不绑定供应商），账户协议族由创建时单选决定。
- GLM OpenAI 账户测试使用 `/v1/chat/completions`；Anthropic 账户测试使用 `/v1/messages`；默认模型以账户支持项为准。
- 网关请求 GLM OpenAI 协议族时命中 `https://open.bigmodel.cn/api/paas/v4/chat/completions`。
- 网关请求 GLM Anthropic 协议族时命中 `https://open.bigmodel.cn/api/anthropic/v1/messages`。
- Codex 客户端请求 GLM OpenAI 账户 `/v1/responses` 时一律无候选（跳过该账户）。
- 客户端 `GET /v1/models` 返回本地可见 GLM 模型，不请求智谱上游。服务端受控目录探针带内部标记时，GLM OpenAI API Key 才会转发到账户自身 Base URL 下的 `.../models`；必须保留 `/api/paas/v4` 路径，不能错误拼成通用 `/v1/models`。
- GLM 响应 usage 能写入使用记录；无 usage 的流式可见输出按现有估算兜底。
- Coding Plan Key 与通用 API Key / Base URL 错配时，测试失败信息能让用户区分凭据与端点错误；不再通过账户类型枚举判断。
- 方案目标 `glm_coding_openai_responses_v1` 未落地，不得出现在可提交枚举或验收清单中；如果未来重启，必须作为独立 preset 重新立项并完成模型白名单与真实探针验证。
