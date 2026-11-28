# OpenAI 账号接入

> **2026-11-07 退役标注：** 跨协议模型映射已整体退役（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §5.2）。OpenAI v1 账户的显式 `responses -> chat_completions` 模型别名桥接已随退役全链删除：Chat-only 上游不再承接 Responses / Codex Responses 入站，Responses 请求只能落到声明 `responses_json` / `responses_sse` 的账户。接口能力矩阵（`supported_endpoint_modes`，现行配置面为 `account_endpoint_modes`）与映射协议同族约束仍然有效。
>
> **2026-11-26 目标更新（账户连接器与自由模型名改造，P1-P5 已实施，P6 待切换）：** 账户支持项改为 identity（上游原名 + `matchMode`），允许目录外手填与末尾通配，**且每个账户必须至少保留一个 `exact` 具体项作为检查模型锚点，纯通配集合拒绝**；新建账户不再按供应商默认模型回填作为隐式来源（OAuth 托管/导入仅缺省回填一次）。检查模型是账户具体支持项引用（允许目录外，禁止通配），不是自由文本。映射右侧只要求命中本账户支持项（具体或通配），不要求供应商目录存在、active 或有价；family pair 为 10 个（7 个文本/媒体协议等价 + `images`/`embeddings`/`rerank` 同域改名）。`GET /v1/models` 成员资格改为可达账户支持项/有效映射源并集，不再由供应商目录决定。本文“支持模型选项来自目录、新建从默认回填、映射右侧必须来自支持模型目录”等表述属于切换前历史描述，当前实现以[账户模型限制设计](账户模型限制设计.md)与[自定义模型与模型映射设计](自定义模型与模型映射设计.md)为准。

## 范围

> 目录同步边界：上游模型目录只由用户点击“同步上游模型”手动刷新触发，受控内部标记只适用于该草稿目录操作。账户弹框打开、字段变更、取消以及测试或确认均不会自动同步；后两者遇到缺少支持模型或检查模型时只提示并中止。人工 / 草稿测试、激活、健康、恢复和调度直接验证账户配置的真实生成或图片 endpoint；上游 `/models` 不开放或返回 `404` 不得阻断已配置完整模型的这些流程，客户端 `GET /models` / `GET /v1/models` 继续返回本地目录。

当前版本启用两个使用 OpenAI v1 协议的供应商，并通过 OpenAI-compatible 入口对外提供兼容网关：

- `openai`：通用 OpenAI-compatible 供应商，只支持 API Key 透传；模型目录聚合自身和显式纳入聚合的 OpenAI-compatible 子供应商模型，不自动包含 DeepSeek 等独立供应商。
- `gpt`：GPT 子供应商，父供应商为 `openai`，支持 GPT API Key 和 GPT OAuth，并叠加 Codex Responses 等 GPT 专属能力；模型目录只看 GPT 自身模型。资料不完整的 `codex-auto-review` 已从内置目录和新账户默认支持模型移除。

Anthropic、Gemini、智谱 GLM、DeepSeek 的接入细节分别写在 [Anthropic 账号接入](Anthropic账号接入.md)、[Gemini 账号接入](Gemini账号接入.md)、[智谱 GLM 账号接入](智谱GLM账号接入.md) 和 [DeepSeek 账号接入](DeepSeek账号接入.md)。本文只维护 OpenAI 与 GPT 语义，避免把其他厂商兼容差异和 OpenAI / GPT 账户接入混在一起。

这里的 `openai` 有两种层级语义：`protocolCode=openai` 表示客户端入口和上游适配遵循 OpenAI-compatible / v1 形态；`providerCode=openai` 表示通用 OpenAI-compatible 供应商。两者同名但字段不同，不能混淆。AI 账户、分组、模型目录和价格目录归属在供应商层；后续如果增加 Qwen 等 OpenAI-compatible 厂商，应新增各自供应商编码并声明 `protocolCode=openai`、`protocolVersion=v1`。Gemini OpenAI Chat、智谱 GLM 和 DeepSeek 虽然都提供 OpenAI-compatible surface，但已按独立专题接入。

本文覆盖的可创建和可调度供应商协议档案只有 `profile_openai_openai_v1` 和 `profile_gpt_openai_v1`。xAI、Anthropic、Gemini、GLM、DeepSeek 档案以各自专题为准。AI 账户、账号测试任务、导入协议和公开账号推送接口按账户类型带上或由供应商解析出档案；后端会把账户档案冗余为 `providerProtocolProfileId`、`protocolCode` 和 `protocolVersion` 返回给前端和外部接口。分组只绑定 `providerCode`，不定义协议档案、协议版本或跨协议转换语义。

对外中转入口统一使用 OpenAI 兼容协议：客户端 Base URL 可填服务根地址或 `/v1`，例如开发环境 `http://127.0.0.1:3000` 或 `http://127.0.0.1:3000/v1`；API Key 填 `API Key 管理` 或 `我的 API Key` 页面生成的本地网关密钥。后续即使增加其他主流厂商，也先适配为 OpenAI 兼容请求格式。

“OpenAI 兼容”在这里指本地客户端入口、认证方式和返回错误结构尽量兼容 OpenAI 协议；不同账户类型的上游能力不完全相同，具体以能力矩阵为准。

| 账户类型 | 上游链路 | 当前路径策略 | 主要限制 |
| --- | --- | --- | --- |
| 通用 OpenAI 兼容 API Key | 任意 OpenAI-compatible API，账户 `base_url` 为上游版本根（含 `/v1`） | 网关不维护逐路径白名单；客户端访问根路径或 `/v1/*` 时，入站 `/v1` 归一保留，发往上游按版本根 `base_url` + 不含版本前缀的操作路径直拼透传（运行时不再自动补 `/v1`）。`GET /models` / `/v1/models` 由本地模型目录直接返回。 | 只支持 `api_key`；请求体默认 raw passthrough；本地过滤危险 header 和本地认证 header；不启用 GPT OAuth、Codex adapter 或 Codex 专属客户端策略。某条路径最终能否成功取决于该 API Key 上游 `base_url` 本身是否支持。 |
| GPT API Key | 公开 OpenAI-compatible API，账户 `base_url` 为上游版本根（含 `/v1`） | 网关不维护逐路径白名单；客户端访问根路径或 `/v1/*` 时，入站 `/v1` 归一保留，发往上游按版本根 `base_url` + 不含版本前缀的操作路径直拼（例如 `/responses`、`/v1/responses` 都命中 `base_url` + `/responses`）。`GET /models` / `/v1/models` 由本地模型目录直接返回。 | 账号能力同时覆盖 OpenAI 标准和 Codex Responses；只有请求被识别为 Codex Responses 客户端形态时才改写 `/responses` 请求，普通 OpenAI Responses 请求仍按 raw body 透传。本地过滤危险 header 和本地认证 header；不自动生成 OpenAI 组织、项目或 Beta 配置。某条路径最终能否成功取决于该 API Key 上游 `base_url` 本身是否支持。 |
| GPT OAuth | ChatGPT / Codex backend 的 `openai_oauth_codex` adapter | 只为 `POST /responses`、`POST /v1/responses`、`POST /responses/compact` 和 `POST /v1/responses/compact` 构造 Codex 上游请求；`GET /models` / `/v1/models` 由本地模型目录返回。 | 账号能力固定为 Codex Responses，不提供用户侧切换；不等价于公开 OpenAI API Key；不承诺 `/chat/completions` 到 Responses 的重型协议翻译，也不承诺公开 Responses API 全字段原样进入 Codex backend。OAuth-only 分组请求不支持的路径时不会落到公开 OpenAI API。 |

混合分组中如果同时存在 API Key 账号和 OAuth 账号，某条路径是否可用取决于调度命中的账号类型：OAuth 账号不支持的路径会跳过该账号，仍可由同分组内可用的 API Key 账号承接；如果当前 API Key 所选路由策略还有后续号池，且当前分组没有任何账号类型能承接该路径，网关应继续尝试下一号池；如果所有号池都没有可用账号，则返回“没有可用的上游账户”一类网关错误，而不是自动协议翻译。多号池混合规则见 [策略路由设计](策略路由设计.md)。

`GET /models` / `GET /v1/models` 始终读取本地供应商模型目录，不请求某个上游账号。默认 OpenAI-compatible 客户端返回标准 `{"object":"list","data":[...]}`；Codex 模型刷新请求会携带 `client_version` query 参数，或带有可识别的 Codex `originator` / User-Agent，此时返回 Codex `{"models":[...]}` 包装和 `ModelInfo` 字段，避免 Codex 客户端初始化阶段把标准 OpenAI 列表解析失败。Codex `ModelInfo` 的默认 reasoning、支持级别、服务等级和多代理版本必须由模型目录精确能力驱动，不再给所有模型伪造统一值；OpenAI API wire reasoning 与 Codex `ultra` 分开建模。

单次流式 response 的 raw chunk 停顿、连接读取异常或 transport EOF，在 `semanticCommitted = false` 且预算允许时按统一规则进入服务端候选切换；副作用型 Responses、图片、音频、文件/资源、后台任务和 hosted tool 不设例外。SSE 等待账号期间网关可写 comment 心跳，该心跳只设置 `transportCommitted`，不等同于语义提交。通用 OpenAI-compatible 客户端不解析上游 comment、失败事件或终止事件来决定切号；2026-10-24 起其文本流语义提交点后移至受限重放窗口关闭（B=8KB/T=2000ms 真实截止，窗口内失败无感换号；媒体域/桥接流/hosted tool 副作用请求不启用），解析失败（非法 JSON）事件字节一律隔离不透传，EOF 前存在解析失败事件时判 `upstream_stream_abnormal_eof` 失败（详见 [流式提交边界受限重放与异常终局处置设计](流式提交边界受限重放与异常终局处置设计.md)）。Codex Responses、Claude Code Messages 和 Gemini CLI 精确画像才解释各自协议语义并使用对应失败事件；真实协议事件写出后禁止拼接第二条上游流。调研结论见 [流式中断与客户端重试调研](流式中断与客户端重试调研.md)。

Codex Responses SSE 在建流前遇到上游 HTTP 非 `2xx`，或精确协议确认失败且 `semanticCommitted = false`、预算允许时，按统一规则切换账号；副作用型 Responses、图片、音频、文件/资源、后台任务和 hosted tool 同样执行。服务端耗尽后写 `response.failed/upstream_retryable_error` 并结束连接；例外是加密上下文信号（如 `encrypted_context_invalid`）命中且下游语义未提交时，网关先执行服务端一次性兼容清理并钉住同账户重放一次，仍不可恢复时下发加密上下文恢复终态文案而非可重试文案。Claude Code 和 Gemini CLI 使用各自协议事件。通用客户端不解释具体状态码或正文；所有端点只按 `response.ok=false` 做内容无关的请求级 Key/账号接管，整个请求最多 64 次真实 attempt，且不写共享 Key/账户状态。完整 `2xx` 继续按协议透明或验证边界处理。

Codex 的跨请求 turn 避让只接受合法 `x-codex-turn-metadata.turn_id` 与官方 `session-id` 的 resolver 结果；metadata 中的 `session_id` / `thread_id`、请求 body、body hash、User-Agent 和显式客户端画像都不提供会话或共享避让亲和。没有官方会话时，仅在已有 API Key 和客户端 IP 时才使用短 TTL 的 HMAC IP 桶；官方会话非法或冲突时不降级，且无 IP 时不创建跨请求状态。该规则只影响候选顺序：来源避让的排序影响保持在准备层，固化为通用调度排除集并把最终候选顺序表达为有序分派段（分派段 = 外层调度分段与 dispatch priority tier 四元组 `modelRank:fallbackRank:superRank:priority` 的联合连续 run）；调度引擎按分派段推进，被避让账号只让位给同段候选，段内候选耗尽或被硬门跳过时才动态翻回（只解除软排除、不绕过硬门，每账号每次引擎调用至多释放一次）并按原顺序尝试，绝不跨段降级。该规则不修改账户健康、account circuit 或 `temporary_unavailable` 恢复路径。首次来源避让只会投递已有后台健康检查；来源逻辑本身不直接探测上游，后台单飞 owner 才能以现有健康分类结算账户状态并按匹配来源 generation 清理避让。

## 协议与供应商定义

```ts
type ProtocolCode = 'openai'
type ProtocolVersion = 'v1'
type ProviderCode = 'openai' | 'gpt'
type ProviderProtocolProfileId = 'profile_openai_openai_v1' | 'profile_gpt_openai_v1'
type EndpointFamily = 'chat_completions' | 'responses'
type AccountSupportedEndpointMode = 'chat_json' | 'chat_sse' | 'responses_json' | 'responses_sse'
type OpenAICompatibleAccountType = 'api_key'
type GptAccountType = 'api_key' | 'oauth'
```

上面的类型块只表达本文覆盖的 OpenAI / GPT 范围；GLM 已扩展为 `ProviderCode = 'glm'`，并包含 `profile_glm_general_openai_v1`、`profile_glm_coding_openai_v1` 与 `profile_glm_coding_anthropic_v1`，详见 GLM 专题文档；DeepSeek 已扩展为 `ProviderCode = 'deepseek'`，并包含 `profile_deepseek_openai_v1` 与 `profile_deepseek_anthropic_v1`，详见 DeepSeek 专题文档。

默认协议定义：

- `protocolCode`: `openai`
- `protocolVersion`: `v1`
- `endpointFamilies`: `chat_completions`、`responses`

内置供应商定义：

- `openai`：通用 OpenAI-compatible 供应商，作为同协议优化的父层，只提供 API Key 透传，模型目录聚合自身和显式纳入聚合的 OpenAI-compatible 子供应商模型；DeepSeek 等独立供应商不进入该聚合目录。
- `gpt`：GPT 子供应商，`parent_code = openai`，继承通用 OpenAI-compatible 能力，并叠加 GPT OAuth / Codex 专属能力，模型目录只看 GPT 自身模型。

内置供应商协议档案：

- `profile_openai_openai_v1`：`providerCode = openai`，`accountTypes = api_key`，用于通用 OpenAI-compatible 透传。
- `profile_gpt_openai_v1`：`providerCode = gpt`，`accountTypes = api_key / oauth`，用于 GPT API Key 透传和 GPT OAuth / Codex 适配。

默认能力：

- Responses
- Chat

账户级接口能力限制保存于凭据的非敏感字段 `credentials.supported_endpoint_modes`（现行配置面为 `account_endpoint_modes`），用于表达当前上游实际支持的 OpenAI v1 请求形态：`chat_json`、`chat_sse`、`responses_json`、`responses_sse`。网关候选账号筛选必须遵守该矩阵；例如只支持 `chat_json/chat_sse` 的通用 OpenAI-compatible 上游不会按原生 Responses 账号参与 `/v1/responses` 调度。测试弹窗中的“测试请求形态”可选项来自该接口能力限制；前端提交哪个 `testEndpointMode`，后端就按该 endpoint mode 构造测试请求，并校验它必须在账号 `supported_endpoint_modes` 内。测试失败即表示该账号不能按本次形态使用；不会根据最近真实请求、客户端画像或供应商偏好改写测试形态。省略接口能力限制时，通用 `openai` API Key 默认启用 Chat JSON/SSE，GPT API Key 默认四项全开，GPT OAuth 默认 Responses JSON/SSE。原生 Codex Responses 请求必须命中具备 `responses_sse` 的账号（原“OpenAI v1 普通账号显式配置 `responses -> chat_completions` 模型别名后用真实 `chat_sse` 能力承接流式 Responses / Codex Responses 入站”已随 2026-11-07 跨协议映射退役删除）。OAuth 账户只能选择 Responses JSON/SSE，不支持 Chat Completions。

默认检查模型：

- 供应商级默认检查模型不再配置或持久化（相关表已随《供应商与上游协议面重构设计》§9.11 删除）。模型目录页的 GPT 默认检查模型由系统按最新发布时间且可用于文本生成的目录模型只读派生；新账户的 `healthCheckModel` 由创建事务在最终支持模型集内解析，已有账户和后台系统检查始终读取账户自己的检查模型。

## GPT OAuth 创建方式

当前支持手动授权链接和直接粘贴 Refresh Token 两种创建方式。

表单字段：

- 账户名称
- `access_token`
- `refresh_token`
- 支持模型（必选；新建时从供应商默认支持模型回填）
- 检查模型（必选；从支持模型中选择，新建时按有效默认检查模型初始化）
- 服务等级覆盖、思考级别覆盖（可选；选项为 openai 协议族全集，按供应商级能力决定字段显示）
- 账户标签（可选，可输入新标签）
- 代理
- 并发上限
- 账户到期时间（可选，套餐/账号购买到期时间）
- 时间计划（可选，按系统时区在指定星期和时间段内参与调度）
- 备注

`expires_at`、`account_id` 属于 OpenAI OAuth token 响应或 token 解析出的系统元数据，不作为用户表单输入项。`account_expires_at` 是本系统的账户套餐到期时间，可选填写，和 OAuth token 的 `expires_at` 不是同一个字段。

保存要求：

- token 加密存储
- 新建 OAuth 账户默认写入 `status = pending_test` 且 `schedulable = false`，事务完成后投递后台激活检查；只有系统检查成功才转为正常账户。添加账户表单明确选择 `可调度`（`status = active`）时，后端才派生跳过首次健康检查和 `schedulable = true`，账户立即参与调度；套餐过期仍可限制实际状态；当前时间计划只限制实际可用性（派生闸门 `availability_schedule_gate`），不改写 `status`。创建前草稿测试只用于人工诊断，不能作为激活凭证；OAuth token 刷新成功只更新凭据，不自动把待检查账户恢复正常。
- OAuth 账户允许重复添加相同凭据；同一个 `refresh_token` 或兜底 `access_token` 可以创建多个账户。系统只保留凭据指纹用于排查相同 token，不承担唯一约束。
- 列表不展示 Access Token 与 Refresh Token，编辑弹窗可查看和修改
- `expires_at` 由后端根据 OpenAI 返回的 `expires_in` 自动计算和刷新
- `account_expires_at` 表示本地套餐/账号购买到期时间；未填写则不过期，到期后账户自动改为停用并退出调度
- 时间计划与人工启停已解耦（[时间计划闸门与账户状态解耦设计](时间计划闸门与账户状态解耦设计.md)）：计划只维护派生列 `availability_schedule_gate`（NULL = 无计划 / 1 = 时段内 / 0 = 时段外），后台每轮按当前时刻重算，不再改写 `accounts.status`。人工启用 / 停用只提交 `status` 且持久生效，不会被下一个窗口边界自动恢复。计划不会把 `pending_test`、`error`、`rate_limited`、`temporary_unavailable` 自动恢复为正常；时段外账户在列表呈现为「正常 · 非时间段」。时区跟随系统默认值，用户表单不提供时区配置。
- 可手动启用 / 停用
- `refresh_token` 只对 OAuth 账户需要，账户列表不展示

OAuth 运行时修复口径：

- Access Token 刷新使用与下游模型请求独立的取消边界；触发刷新请求的客户端断开不会取消共享 token 交换，其他并发请求可以复用已完成结果。
- OAuth 授权 session 绑定创建者系统账户，回调成功后按原子 compare-delete 消费 `state`，不能跨账户重放；授权 URL 路由的异步异常统一进入 API 错误处理。
- token 响应的 `expires_in` 必须是正整数并在当前字段契约内计算 `expires_at`；无效或缺失值拒绝写入，不以默认时长掩盖上游错误。
- 授权回调、Refresh Token 兑换和后台预刷新只保存必要的脱敏诊断，不记录完整授权码、Access Token、Refresh Token 或上游响应正文。

## GPT API Key 创建方式

表单字段：

- 账户名称
- `api_key`，新增账户时支持在同一个账户内配置多个 API Key；多个 Key 共享同一 Base URL 和账户调度配置
- `base_url`
- 支持模型（必选；新建时从供应商默认支持模型回填）
- 检查模型（必选；从支持模型中选择，新建时按有效默认检查模型初始化）
- 服务等级覆盖、思考级别覆盖（可选；选项为 openai 协议族全集，按供应商级能力决定字段显示）
- 账户标签（可选，可输入新标签）
- 代理
- 并发上限
- 账户到期时间（可选，套餐/账号购买到期时间）
- 时间计划（可选，按系统时区在指定星期和时间段内参与调度）
- 备注

保存要求：

- API Key 加密存储；单 Key 账户保存 `credentials.api_key`，多 Key 账户额外保存 `credentials.api_keys`、`credentials.api_key_strategy` 和可选 `credentials.api_key_weights`
- 新增 API Key 账户时默认展示一个 API Key 输入框；可继续添加输入框，也可粘贴多行文本，前端会提取 `sk-` 开头的密钥并生成多条输入。多个密钥只创建一个账户，复用同一 Base URL、分组、代理、支持模型、时间计划和错误处理策略。
- 只有配置多个 API Key 时才显示账户内 Key 策略；默认 `failover` 主备，第一行 Key 为主 Key，后续 Key 按顺序作为备用；也可切换为 `round_robin` 轮询或 `weighted_round_robin` 权重轮询。策略在会话黏性失配后生效：亲和命中且 Key 池隔离开启时，同会话请求优先复用上次协议成功的 Key（见 [账户内 API Key 会话亲和设计](账户内APIKey会话亲和设计.md)）。账户内 Key 选择发生在系统已选中该账户之后，不改变分组内账户切号、并发和授权边界。所有请求按 [账户内 API Key 故障隔离设计](账户内APIKey故障隔离设计.md) 在未交付结果时唯一尝试当前可执行 Key，再切后续账户；跨账户物理凭据去重，整个请求最多 64 次真实上游 attempt。未知 HTTP 状态/正文只产生请求内排除，不写共享 Key 状态；图片、音频、文件/资源创建和其他请求同样轮换候选。
- 多 Key API Key 账户的人工测试可以诊断账户内所有 Key，账户级结果只要求至少 1 个 Key 可用；测试只返回逐 Key 脱敏结果，不改写、初始化、恢复或摘除 Key 运行态。Key 初始化和恢复由后台激活检查、Key 检查与恢复探针负责。
- 新建 API Key 账户默认写入 `status = pending_test` 且 `schedulable = false`，事务完成后投递后台激活检查；添加账户表单明确选择 `可调度`（`status = active`）时，后端才派生跳过首次健康检查和 `schedulable = true`，账户立即参与调度；套餐过期仍可限制实际状态；当前时间计划只限制实际可用性（派生闸门 `availability_schedule_gate`），不改写 `status`。创建请求不接受人工测试任务 ID 作为直接激活凭证。
- API Key 账户允许重复添加相同凭据；同一个固定 API Key 即使指向同一上游域名，也可以创建多个账户。系统只保留凭据指纹用于排查相同 API Key，不承担唯一约束。
- 列表不展示 API Key，编辑弹窗可查看和修改
- `base_url` 默认使用 OpenAI 官方版本根地址 `https://api.openai.com/v1`
- 高级配置中的“接口能力限制”用于声明该上游支持的 Chat / Responses 与 JSON / SSE 组合；网关调度会按该配置筛选，不做未声明的 Chat 与 Responses 自动互转。测试弹窗中的“测试请求形态”从接口能力限制中选择，本次提交后只按所选 `testEndpointMode` 测试，不回写账户，也不从最近真实请求或客户端画像推导。（已随 2026-11-07 退役）原“需要让 Chat-only OpenAI v1 上游承接 Responses 入站时，在账号模型别名中显式配置 `responses -> chat_completions`”的入口已删除；Chat-only 上游不再承接 Responses 入站。
- `base_url` 保存时按 OpenAI-compatible 上游版本根校验：必须是完整绝对地址，协议允许 `http` 和 `https`，主机允许域名和公网 / 私网 IP；按 2026-09-19 决策默认放行私网 / 本机上游（SSRF 拒绝面仍覆盖本机、内网、链路本地、CGNAT 与保留地址，只有部署者显式配置 `JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS=false` / `0` 时才恢复限制）。`JUHE_AI_UPSTREAM_BASE_URL_PRIVATE_ALLOWLIST` 语义保留：需要精确放行时按匹配 `scheme + IP + effective port` 配置，默认不预置，路径不参与白名单匹配（配置与保存侧按精确 origin 匹配；运行时 `DialGuard` 按 host 级命中放行任意端口，scheme 由保存侧/上游 static 校验覆盖，2026-11-21 裁决）。保存侧校验与出站 `upstreamhttp.DialGuard` 同时覆盖 `/v1` 派发、账户手动测试、jobs 健康探针、模型检测探针（含题库提交门禁测试执行器，共用同一 Dispatcher 组合与部署级 `URLSecurityConfig`）、账户余额查询（手动草稿/手动刷新与 jobs 周期/自动探测）、账户模型目录刷新（上游 `/models` 凭据发现）和 xAI Grok 用量快照（凭据 base_url 派生的 billing/settings 端点）：strict 模式下直连在拨号期解析并过滤（只拨号校验通过的地址），本地解析 SOCKS5 同样只发送校验通过的地址；代理分支在发送前对目标 host 做同一 `ValidateHost` 预检（代理 transport 的 guard 只校验代理主机），远端解析代理（HTTP(S)、socks5h）的预检为 best-effort；strict 模式（上述开关为 `false` / `0`）下只有解析结果全部命中 blocked ranges 才拒绝，混合解析（至少一个非 blocked 地址）放行。模型检测探针在 key-model / 熔断准入之前完成目标校验，被拒绝的目标不消耗准入、不计入账户传输失败。禁止用户名密码、查询参数、片段、反斜杠、协议后多余斜杠、路径连续斜杠、`.` / `..` 路径段和编码后的斜杠。Base URL 语义为版本根，应填写含 `/v1` 的版本根地址，例如 `https://api.openai.com/v1`、`http://103.236.84.213:48222/v1`、`https://example.com/openai/v1`；运行时不再自动补 `/v1`（存量裸根历史值由 maintenance 迁移命令回填版本根），不推荐再填写裸根地址；不能填写 `/responses`、`/chat/completions` 等具体接口路径。
- 不提供 `OpenAI-Organization`、`OpenAI-Project` 和 `OpenAI-Beta` 的账号表单配置；组织 / 项目属于 OpenAI 账号上下文，服务端不凭空生成，Beta 由客户端按公开 API 需求显式传入
- `account_expires_at` 表示本地套餐/账号购买到期时间；未填写则不过期，到期后账户自动改为停用并退出调度
- 时间计划与人工启停已解耦（[时间计划闸门与账户状态解耦设计](时间计划闸门与账户状态解耦设计.md)）：计划只维护派生列 `availability_schedule_gate`（NULL = 无计划 / 1 = 时段内 / 0 = 时段外），后台每轮按当前时刻重算，不再改写 `accounts.status`。人工启用 / 停用只提交 `status` 且持久生效，不会被下一个窗口边界自动恢复。计划不会把 `pending_test`、`error`、`rate_limited`、`temporary_unavailable` 自动恢复为正常；时段外账户在列表呈现为「正常 · 非时间段」。时区跟随系统默认值，用户表单不提供时区配置。
- 可手动启用 / 停用

透传策略：GPT 账户默认按供应商网关策略透传，用户侧不提供通用透传开关；服务端只保留本地鉴权、账号调度、上游认证替换、安全头剔除、流式转发和错误兜底等必要中转职责。GPT API Key 账号同时具备 OpenAI 标准和 Codex Responses 兼容能力；普通 OpenAI 请求继续使用客户端 `rawBody`，只有请求侧 `requestClientCompatibility = codex_responses` 时，才对 `POST /responses` / `POST /v1/responses` 按 Codex Responses 形态补齐请求体和必要流式请求头。Header 会过滤本地认证、代理链路、SDK / tracing 噪声和客户端传入的 `OpenAI-Organization` / `OpenAI-Project`，不从账号凭据生成这些上游账号上下文头。OAuth Codex 缺少 `OpenAI-Beta` 时补 `responses=experimental`，客户端显式值继续保留；Responses Multi-agent Beta 不作为本期账户覆盖。OAuth 账号固定进入 `openai_oauth_codex` adapter，不读取也不接受用户侧账号兼容覆盖。

### 账户支持模型限制

账户必须配置支持模型列表，选项来自账号所有者可见的所属供应商模型目录；新建账户时默认从供应商默认支持模型回填。网关调度时在账号池缓存快照内按客户端请求体里的下游 `model` 做内存过滤，只有精确支持该下游模型，或启用模型映射命中且映射上游模型在支持模型内的账号才进入上游尝试。因模型不匹配被跳过的账号不算失败，不触发账户错误处理策略、本地屏蔽或临时不可调用。

如果分组内所有可用账号都不支持当前请求模型，网关直接返回本地错误，不继续逐个请求上游。`GET /models` / `GET /v1/models` 仍由本地供应商模型目录返回，不参与账号模型限制过滤。账号模型映射发生在选中具体账号之后，只把下游模型改写为该账号的上游模型；映射右侧必须来自账号支持模型。完整设计见 [账户模型限制设计](账户模型限制设计.md) 和 [自定义模型与模型映射设计](自定义模型与模型映射设计.md)。

### GPT 请求覆盖

GPT API Key 和 OAuth 账户的 `credentials` 可选保存 `service_tier_override=default|priority|flex` 与 `reasoning_effort_override=none|minimal|low|medium|high|xhigh|max`（openai 协议族全集）。空值表示完全保留客户端请求；保存校验只做 token 形状与族集校验，不再要求已选模型在目录声明该值，API Key 与 OAuth 不因认证方式区分 Flex。运行时在模型映射后按最终上游模型逐字段判断：思考级别不被最终模型支持时按档位序向下兼容降级到声明值中不高于配置值的最高档，无可用档位时保留对应客户端字段；服务等级不降级，`default` 恒删除客户端 `service_tier`，`priority`/`flex` 仅在最终模型声明支持时写入；一个字段无法应用不影响另一项。后端拒绝 `fast`、`auto`、`ultra`。

覆盖发生在选中真实账户、完成模型映射、确定 endpoint family 且协议桥接生成目标请求体之后，最终字段清洗和 JSON 序列化之前。Responses 按最终模型能力改写 `service_tier` 与 `reasoning.effort`（effort 不被支持时降级到不高于配置值的最高可用档），Chat Completions 同理改写 `service_tier` 与顶层 `reasoning_effort`；`default` 恒删除客户端 `service_tier`。API Key 大请求只有至少一个覆盖可能生效时才进入结构化改写，并复用 JSON worker，不能在主线程完整解析。`ultra` 只属于 Codex 客户端多代理能力，不能作为上游 wire effort；公共 Responses Multi-agent Beta 不在本期实现。

## 账户分组绑定

当前关系规则：

- `accounts.system_account_id` 表示当前账户行所属系统账户；账户所有者把 AI 账户授权给其他系统账户后，系统会为被授权人创建独立授权实例账户。
- `accounts.provider_protocol_profile_id` 是账户自身接入类型、测试、模型映射和网关候选过滤的硬边界；分组实体已无供应商维度（`groups.provider_code` 已退役，账户加入分组和授权实例绑定不再按分组的供应商一致性校验，见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md)）。本文账户档案覆盖值为 `profile_openai_openai_v1` 和 `profile_gpt_openai_v1`，其他当前启用档案以 Anthropic、Gemini、GLM、DeepSeek 专题为准。
- `group_accounts` 表示某个使用方的本地分组绑定；自有账户绑定自有账户 ID，授权账户绑定被授权人自己的授权实例账户 ID，并记录稳定的 `account_authorization_id`。
- 一个账户在同一个使用方作用域内同一时间只保留一个有效分组绑定；自有账户在所有者作用域内创建 / 编辑时选择分组，被授权账户在授权创建时必须绑定被授权用户自己的本地分组，后续通过账户编辑弹窗调整分组和分组内优先级。
- 账户标签按系统账户维度保存，一个账户可以绑定多个标签；新增和编辑弹窗支持从下拉选择已有标签，也支持直接输入新标签。下拉内可删除未绑定任何账户的标签；标签已绑定账户时禁止删除。
- 被授权用户把授权实例加入自己的同供应商分组后，自己的 API Key 所选路由策略才能通过该分组调度该授权实例；这只是本地调度绑定，不改变授权方原账户的分组绑定。
- 授权实例账户自己的状态、冷却、错误和流失败诊断窗口与授权方原账户隔离；真实网关失败产生的调度降级和事前确认运行态只保存在当前 Web 进程内，并由该进程内后台探针按授权实例绑定维度恢复或确认。当前分组内优先级、超级优先和降级备用来自 `group_accounts.local_priority / local_super_priority_enabled / local_fallback_enabled`，只影响当前使用方当前分组绑定。
- 授权实例运行时的 OpenAI 凭据、`base_url`、账号类型、支持模型、代理、并发、可用时段和账户追加流式规则从来源账户补齐；父账户 API Key、OAuth token、模型或代理更新后，被授权实例列表、测试和网关缓存都应读取最新来源资源事实。
- 被授权用户不能编辑来源账户、查看敏感凭据、修改来源账户代理 / 并发 / 模型 / 凭据 / 账户追加流式规则，也不能继续转授权；被授权用户可以像使用自有账户一样，在自己的分组内绑定 / 调整授权实例、执行账户测试、停用或恢复自己的授权实例、迁移流量，调整当前分组内优先级、超级优先和降级备用。锁死 / 解除锁死及锁死死亡窗口、锁死重试间隔方案已确定，当前账户页和接口尚未提供；实施时上述写入只应影响当前被授权用户的授权实例和分组绑定，不回写授权方原账户。被授权用户不想继续使用个人直授权账户时只能归还个人授权，不删除授权实例账户行或授权方原账户；团队来源授权账户不提供个人归还入口。
- 统一授权管理支持分组授权；分组所有者可以把整个分组授权给系统账户或系统团队使用，授权共享该分组内当前全部可共享账户；有效授权分组可直接作为被授权方路由策略的号池
- 被授权用户可以把自己的路由策略绑定到有效授权分组；也可以在分组页查看授权分组信息，并本地调整该授权分组的启用状态、分组类型和高并发调度配置。该本地配置只影响当前被授权人的路由策略号池和网关调度，不修改授权方原分组。
- 授权暂停、过期、回收、归还、额度不可用或被授权人本地停用授权分组时，该号池配置保留但运行态不可用。个人直授权分组可从分组页归还；团队来源授权分组不提供个人归还入口。
- 分组可以汇总多个 GPT 账户，但只能汇总同一 `providerCode` 下的账户；账号真实协议档案继续由账户字段和候选过滤控制
- API Key 只选择一条路由策略；路由策略可以绑定调用方自己的一个或多个分组，也可以绑定有效授权给调用方的分组；统一授权不提供来源资源编辑、删除或转授权权限，但被授权用户可在自己的授权实例上执行既有使用侧调度操作。
- 请求进入后先按路由策略号池优先级选择一个可承接分组，再只能使用该分组内调用方有权使用的账户

## 当前页面入口

1. 供应商页：展示 OpenAI 兼容、GPT、支持的账户类型和本地供应商模型目录。
2. 账户页：通用 OpenAI 兼容 API Key、GPT API Key、GPT OAuth 创建、编辑、状态切换、测试、删除、批量删除、授权来源和 OAuth 额度进度展示。
3. 分组页：维护分组基础信息、查看账户数量与聚合状态、绑定自有或授权账户。
4. 统一授权页：统一维护账户 / 分组授权、系统账户 / 团队授权对象和授权到期（授权额度已随 revision 31 退役）。
5. 团队消耗明细 / 用户消耗明细：按日期范围查看授权团队和最终用户消耗。
6. API Key 页：创建本地网关密钥并选择当前系统账户可用的路由策略；路由策略绑定一个或多个分组号池，包含自有分组和有效授权分组；授权账户需要先加入该用户自己的分组后再参与自有分组调度。
7. 代理页：维护代理并给账户选择，支持手动代理检测和出口信息缓存。
8. 使用记录页、用量统计页、AI 性能监控页、日志和审计页面：查看 OpenAI 网关请求事实、统计缓存、性能趋势和排障链路。
9. 系统设置页：维护当前白名单内的网关、后台任务、操作日志和数据保留策略。

## 当前接口入口

> 2026-07-27 状态闭环修订：后台激活和周期健康以固定健康模型的协议诊断结果判断通用可用性；完整 framing 失败对 transport 电路仍中性，但会累计账户健康失败阈值。下方历史总览中“只有 transport failure 才推进激活检查”的旧表述不再适用于激活和周期健康。

- 系统后台 API 统一在 `/__aisys__/api/*` 下，用户侧接口使用 `/__aisys__/api/my-*`，管理侧接口使用 `/__aisys__/api/*` 并按需要求管理员权限。
- OpenAI 兼容 / GPT 账号接入相关接口包括 `providers`、`accounts` / `my-accounts`、`openai-oauth` / `my-openai-oauth`、`groups` / `my-groups`、`api-keys` / `my-api-keys`、`authorizations` / `my-authorizations`、`system-teams` / `my-teams`、`proxies` 和 `stats` / `my-stats`。账户和测试相关 DTO 返回 `providerProtocolProfileId`、`protocolCode` 和 `protocolVersion`，用于账户类型、表单默认值和运行时诊断；分组 DTO 不返回这些协议档案字段。
- 授权消耗明细接口固定使用 `startDate=YYYY-MM-DD`、`endDate=YYYY-MM-DD`、`page` 和 `pageSize` 参数读取窗口分页，管理侧为 `/__aisys__/api/authorizations/usage/team-details`、`/__aisys__/api/authorizations/usage/user-details`，用户侧为 `/__aisys__/api/my-authorizations/usage/team-details`、`/__aisys__/api/my-authorizations/usage/user-details`。
- 客户端网关入口是根路径和 `/v1/*`，不使用后台登录态，只使用本地 API Key。

## 当前不包含

- 其他供应商的页面创建和网关适配。
- 非 OpenAI 兼容协议的专用客户端网关。
- 重型计费结算系统。
- 多实例 / 多租户商业化体系。
- 面向排序或展示的账号质量主动测速；账号质量只来自真实请求统计。近窗口真实请求频繁失败只会触发后台故障确认探针，确认流量标记为 `cooldown_retest`，不写入普通账号质量样本。



## OpenAI OAuth 授权方式

`juhe-ai` 为 GPT OAuth 账户实现两种轻量授权方式，底层使用 OpenAI OAuth 授权服务：

### 手动授权

1. 后端生成 `state`、`code_verifier`、`code_challenge` 和授权链接。
2. 前端打开 `https://auth.openai.com/oauth/authorize`。
3. 用户登录 OpenAI 后浏览器会跳转到 `http://localhost:1455/auth/callback`。
4. 如果本机没有监听该端口，浏览器显示连接失败也没关系；可粘贴完整 URL、裸 query 或 `code#state` 授权结果。
5. 前端把授权结果提交给后端，后端校验 `state` 并用 PKCE `code_verifier` 换取 token；Client ID 与 Redirect URI 使用后端内置默认值。
6. 创建 GPT OAuth 账户，保存 `access_token`、`refresh_token`、`expires_at`、`client_id`、邮箱、必需的 `account_id` 和可选的 `account_expires_at`；`account_id` 从 ID Token 与 Access Token 按字段回退提取，并兼容导入字段 `chatgpt_account_id`。
7. 账户落库后不主动请求模型接口获取额度；额度快照只等待真实网关请求返回 Codex rate-limit 响应头后被动更新，人工测试不更新生产额度快照。
8. 创建接口允许通过客户端补丁写入账户本地错误处理规则；`access_token`、`refresh_token`、`expires_at`、`client_id` 和 `base_url` 必须以 OpenAI token endpoint 返回或服务端 fallback 为准，不能被请求体覆盖。账户错误处理规则只进入 `credentials.error_handling_rules`。

授权会话安全边界：

- 授权 session 默认 TTL 为 30 分钟，校验 state 和 owner 后以 compare-delete 单次消费；owner 不匹配不会提前删除合法 session。
- memory runtime state 使用主动清扫定时器，最多保存 1024 个 session，单个 owner 最多保留 8 个活跃 session；达到上限时淘汰最旧会话，避免反复生成授权链接造成无界内存增长。
- Redis runtime state 继续使用带 TTL 的共享 key 和原子 compare-delete，供多进程部署共享授权 session。

### Refresh Token 授权

1. 用户直接粘贴已有 `refresh_token`。
2. 后端默认使用内置 Client ID，以 `application/x-www-form-urlencoded` 发送 `grant_type=refresh_token` 和 `scope=openid profile email`；导入其他已知 OAuth client 签发的 Refresh Token 时可同时提交对应 `client_id`。
3. 刷新成功后创建 GPT OAuth 账户，并持久化本次实际使用的 `client_id`，用于后续轮换。
4. 账户落库后不主动请求模型接口获取额度；额度快照只等待真实网关请求返回 Codex rate-limit 响应头后被动更新，人工测试不更新生产额度快照。
5. 如果 OpenAI 没返回新的 `refresh_token`，继续保留用户输入的原始 `refresh_token`。

### 调度与授权刷新

- API Key 账户使用 `credentials.api_key` 作为上游 Bearer token。
- OAuth 账户使用 `credentials.access_token` 作为上游 Bearer token。
- API Key 账户继续按账户 `base_url` 转发，默认指向 `https://api.openai.com/v1`（版本根），承接客户端网关 `/*` 和 `/v1/*` 请求；GPT API Key 上游版本段由 `base_url` 承载，操作路径不含版本前缀。
- OAuth 账户不把 `access_token` 当作官方 OpenAI API Key 打到 `api.openai.com/v1`；真实转发走 ChatGPT / Codex backend 专用链路 `https://chatgpt.com/backend-api/codex`，账号协议能力固定为 Codex Responses。
- OAuth Codex 网关当前支持 Codex 原生 `POST /responses` 和 `POST /responses/compact`，暂不做 `/chat/completions` 到 Responses 的重型协议翻译。
- `GET /v1/models` 由本地供应商模型目录返回，并叠加调用方可见的内置、全局自定义和个人自定义模型；它不依赖某个上游账号是否可调度，避免 OAuth-only 分组在客户端初始化阶段失败。
- OAuth Codex 转发会补齐必要 Codex CLI 协议头，并在账号凭据包含 `account_id` 时写入 `chatgpt-account-id`；客户端传入的同名头不会透传，避免跨账号伪造。
- OAuth Codex 上游请求强制使用精确 `Content-Type: application/json`；新建、重新授权和凭据归一化均拒绝缺少 `account_id` 的 OAuth Access Token，避免出现绑定成功但首次请求失败。
- 网关发现 OAuth Access Token 缺失、过期、过期时间无效或距离过期不超过 5 秒时，会在当前请求内用 `refresh_token` 刷新并写回账户，避免把已不可用 token 发给上游。
- 网关发现 OAuth Access Token 距离过期小于 60 秒但仍超过 5 秒时，不阻塞当前请求；当前请求继续使用现有 Access Token，同时按账号触发一次后台预热刷新。预热刷新按账号去重，同一账号已有预热任务时不会重复排队；预热成功只写回新凭据并清理运行缓存，预热失败只写运行日志，不把当前请求卡在 token endpoint 上。
- OAuth Access Token 刷新按账户串行执行；刷新前会在锁内重读账户，避免使用缓存里的旧 `refresh_token`。刷新成功后 server 进程会短 TTL 记住最近新凭据，同一波临期请求复用该结果，不再逐个重复读写 DB service。如果 OpenAI 返回 `refresh_token_reused` / `invalid_grant` 且重读后发现账户凭据已经被其他请求或后台任务更新，会采用最新凭据恢复，不把竞争误判为账户失效。
- 授权码和 Refresh Token 重新授权复用同一账户级 OAuth 刷新锁；锁内重新读取凭据，写回使用 `config_revision` CAS。等待锁期间 token 已变化时返回冲突，不用旧页面快照覆盖新 token。真正的重新授权不受旧 `error` 状态门禁阻断；成功后按统一恢复边界清除可恢复失败态并回到待检查，不覆盖账户到期或显式错误策略保护。
- 后台 worker 另有 `openai-oauth-access-token-refresh` 专职任务，默认每 60 秒扫描所有仍存在、未删除、有 `refresh_token` 且 Access Token 距离过期小于 5 分钟的 GPT OAuth 账户，提前刷新并写回凭据；扫描不受 `active`、`pending_test`、`disabled`、`error`、`rate_limited`、`temporary_unavailable` 或 `schedulable` 状态影响。后台预刷新只做本地 token 生命周期保活，成功时不恢复普通冷却状态、不清理无关错误；失败按本地授权维护任务退避并记录有界诊断，不得从 token endpoint 的 HTTP status/body 推断凭据失效，更不得因任意刷新异常自动写 `status = error`。只有本地可验证的凭据缺失、解密失败或用户明确重新授权流程进入独立授权维护路径；手动停用和用户显式状态不会被后台刷新覆盖。
- 待检查账户不属于冷却恢复状态；OAuth 后台刷新、后台冷却复测、手动启用和人工账户测试都不能隐式把 `pending_test` 改成 `active`。新建或导入账户由后台激活检查成功后转为正常；关键连接配置编辑同样交由后台复检。只有账户所有者在统一“恢复正常”入口明确确认风险时，服务端才允许精确的待检查账户直接放行；“重新检查”不会直接放行。
- 后台不再为了 OAuth 额度快照发起模型请求；额度快照只从真实网关请求返回的 Codex rate-limit 响应头被动更新。账户人工测试不更新生产额度快照。测试和模型检测展示用上游响应体只保留 `256KB` 有界预览，避免 DB service 在诊断请求内同步解析大文本。OpenAI OAuth token endpoint 的响应体同样只允许收集 `256KB`，异常大响应会主动中断并返回错误，避免刷新 token 时无界占用内存。access token 临近过期时，真实网关请求会按 5 秒硬阻塞阈值和 60 秒后台预热阈值处理。
- OAuth token 响应里的 `expires_in` 只用于计算 `credentials.expires_at`，表示 access token 过期时间；账户购买/套餐到期时间使用单独的 `account_expires_at`。
- 账户 `account_expires_at` 到期后直接停用、关闭调度，不再参与网关选号；OAuth 额度快照只会在真实请求命中该账号时被动更新。
- 账户时间计划只维护派生列 `availability_schedule_gate`，请求热链路不解析计划 JSON，允许一个后台同步周期的切换延迟。闸门每轮按当前时刻重算并在变化时写入，错过边界由下一轮天然纠正；人工启停只写 `status`，与闸门正交、互不覆盖。闸门不会覆盖待检查、异常、限流、临时不可调用或到期保护状态。
- 账户页不提供常驻“刷新授权”或“刷新用量”按钮；授权续期由请求前懒刷新和后台 Access Token 预刷新维护，额度快照由真实请求响应头被动维护。
- OAuth token 刷新、人工测试和后台系统检查都优先使用账户绑定代理；没有绑定代理时默认直连。账户创建、导入和离线修复不得自动绑定本机固定端口代理，代理必须由用户显式配置。
- 人工测试复用受控的真实 OpenAI 网关请求执行器并写入使用记录与审计，不能在测试服务里单独直连上游。新增和编辑表单测试默认使用当前表单 `healthCheckModel`，弹窗内可切换草稿选项接口返回的目录候选且不回写表单；列表单项测试打开时立即请求 `{ id, name, testEndpointModes }` 的可测试模型目录，加载完成前或失败后禁止提交，切换模型直接使用该项请求形态。候选不受 `supportedModels` 限制。完整诊断在网关为普通客户端改写失败响应时，测试结果的 `responseText`、`responseHeaders`、`message` 和 `errorCode` 仍优先使用最后一次真实上游尝试的有界原始诊断，不能把网关生成的 `upstream_retryable_error` 当成上游返回展示；未捕获上游正文时才保留下游兜底响应。人工测试不保存本次模型，不追加支持模型，也不更新 OAuth 生产额度快照。
- 人工测试成功或失败都不修改账户、授权实例、来源账户、账户内 Key、健康事实、状态、调度、冷却、最近错误、代理桶、客户端 IP / Codex turn 回避或会话亲和。每次单账户测试使用独立 `testSessionId`；账户 A 与账户 B 可并行启动，停止操作只取消当前会话。账户页面不提供多账户批量测试。
- 后台激活、周期健康、质量失败确认、运行态恢复、账号级冷却复测和 Key 恢复探针严格使用账户 `healthCheckModel`。后台激活、周期健康和质量失败确认以受控协议诊断是否成功判断通用账户可用性；完整 HTTP 失败和 transport failure 都可以形成失败证据，但不得解释成凭据死亡、限流或封禁。运行态 transport 恢复、账号级冷却复测和 Key 恢复仍按匹配 provenance 消费 transport 结果；`probe_task_failure/stale/unknown` 不计数不改状态。用户显式 `temporary_unavailable / rate_limited` 只按其 TTL、匹配恢复动作或人工恢复清理。恢复探活使用专用 traffic source 写入明细和审计，不进入普通业务质量统计。
- 后台激活和周期健康检查不得按完整 `4xx/5xx`、错误正文或 `2xx-invalid-body` 派生具体错误类型；协议成功可以激活/记录正向健康，协议未成功只推进通用健康失败阈值，本地配置/解密硬错误进入对应配置异常路径。

账号质量主动探测指为排序或展示而主动测速；这类能力仍不恢复。真实 gateway 请求的 opaque 完整失败只负责按账户去重、10 分钟限频地投递独立健康检查；通用协议成功保留账户，完整 HTTP 协议失败或 transport failure 累计通用健康失败阈值。确认过程不读取状态码/正文推断具体语义，并使用专用 traffic source，避免探针结果回灌普通账号质量统计。

## 会话亲和调度

OpenAI 网关使用短期会话亲和，只影响账号排序，不绕过本地 API Key、分组授权、账号状态、冷却、到期时间、并发、账户错误处理策略和上游可用性判断。

- 当前 OpenAI/Codex 只在请求已被合法 `x-codex-turn-metadata.turn_id` 识别为 Codex 时，使用官方 `session-id` Header 建立会话身份；仅发送 `session-id` 的通用 OpenAI 请求保持 `generic_openai`。
- 请求 body 的 `previous_response_id`、`session_id`、`conversation_id`、`prompt_cache_key`、`metadata.session_id`、`metadata.conversation_id`、`metadata.user_id`，以及 `thread-id`、`turn-id`、`agent-id`、`x-client-request-id` 都不参与会话识别或亲和。
- 会话身份先按 `system_account_id + api_key_id + semanticNamespace + rawSessionId` HMAC 为 `conversationKey`；亲和键再加入路由策略、分组和协议档案池，避免不同本地 API Key、路由或协议池共享绑定。原始会话 Header 不写入亲和 Redis key。
- 手动迁移流量时，会话亲和迁移按源账号、系统账户和可选 API Key 反向索引定位候选绑定，不扫描全部亲和缓存；默认的“不影响原账户”只把已有且当前命中源账号的客户端会话迁到目标账户，不写源账号状态，也不记录整组新请求目标偏向。选择“临时不可调用”或“停用账户”时，才同时按本地系统账户和分组记录短期运行态目标偏向，在源账号仍未回到候选池前，后续请求会优先尝试迁移目标账户。迁移目标偏向是当前作用域内的短期最高排序覆盖，优先于会话亲和、超级优先、主池 / 备用池分层、账号优先级和质量分；但不绕过 API Key / 系统账户 / 分组 / 授权作用域 / 模型 / 状态 / 额度 / 硬并发等候选硬条件。同一 API Key 所选路由策略下不同分组仍共享同一亲和绑定。
- OAuth Codex adapter 对上游协议字段的透传与本地会话身份分离；同一个本地 API Key 路由下因失败、冷却或并发切换上游账号时，只在官方 Header 已确认的会话内尽量保留连续性。
- 首次成功命中账号后写入短期绑定；同一会话后续请求在同一调度层级内优先尝试同一账号，降低 Codex / Responses 多轮会话被调度到不同 OAuth 账号的概率。多 Key `api_key` 账户上，绑定进一步黏住账户内一把上游 Key：黏住 Key 仍健康时直接复用，最终协议成功后才把该次 Key 指纹写回绑定（见 [账户内 API Key 会话亲和设计](账户内APIKey会话亲和设计.md)）。
- 客户可用性优先于粘性：会话亲和不会跨过超级优先、账号优先级和更优质量候选。绑定账号并发满时会先在本请求内做很短的同账号等待和重查，尽量复用上游会话 / 缓存；短等后仍满、账号不可用或请求失败时才让后续候选继续尝试。
- 绑定保存在 Redis（cache driver 为 Redis 时，TTL 1 小时）或进程内存（memory 降级路径，TTL 24 小时）；服务重启、缓存淘汰、账号失败、流式首包失败、流式中断、冷却、停用或到期都会自然失效或被清理。
- 会话亲和不是客户端身份认证，也不是 Codex 重试计数依据。服务端隐藏重试成功时不记录 Codex turn 失败；提交后失败的避让证据来源为提交后中断处置与对应失败审计行（2026-10-23 契约收口：不再向 Codex 写出可见的 `response.failed/upstream_retryable_error` 失败事件）。Codex turn 状态必须有可解析的 `turn_id`，并在官方会话身份或规范化 IP 软桶的严格来源边界内保存；识别不到时不使用 metadata session/thread、body、body hash、User-Agent、显式 profile 或 `x-client-request-id` 回退。后续同一 turn 到达时在所属分派段内避让已发生客户端可见失败的账号；段内普通候选全部耗尽或被硬门跳过后，被避让账号解除软排除按原顺序翻回尝试（每账号每次调度至多一次），不得跨段降级到更低分派段。正式请求热路径不执行额外同步探针：首次 activation 只把 HMAC source fence 交给后台 worker，worker success 仅精确清该来源账户避让；unknown/task failure 不改变账户状态，confirmed health failure 才进入既有健康阈值。后台探活仍保留 `20s -> 30s -> 40s` 档位（2026-10-07 自 `10s -> 20s -> 30s` 统一上调）。

### OpenAI OAuth 额度进度

GPT OAuth 账户受上游 Codex/ChatGPT 使用窗口限制，常见窗口包括约 `5h` 窗口和 `7d` 窗口；这类额度不是 API Key 的 token / 成本用量，必须单独展示和处理。

- 数据来源只使用真实网关请求返回的 Codex rate-limit 响应头：`x-codex-primary-used-percent`、`x-codex-primary-reset-after-seconds`、`x-codex-primary-window-minutes`、`x-codex-secondary-used-percent`、`x-codex-secondary-reset-after-seconds`、`x-codex-secondary-window-minutes`。人工测试不更新生产额度快照，后台也不为额度快照主动探测。
- 归一化规则：只按 `window_minutes` 判断窗口，`<= 360` 分钟归为 `5h`，更长归为 `7d`；没有窗口长度的 primary / secondary 原始 header 只保存原始字段，不生成 `codex_5h_*` 或 `codex_7d_*` 归一化字段。
- 存储字段保存为账号运行态快照，并按 `system_account_id + account_id + kind` 隔离：`codex_5h_used_percent`、`codex_5h_reset_after_seconds`、`codex_5h_reset_at`、`codex_5h_window_minutes`、`codex_7d_used_percent`、`codex_7d_reset_after_seconds`、`codex_7d_reset_at`、`codex_7d_window_minutes`、`codex_usage_updated_at`、`last_attempt_at`、`last_success_at`、`next_refresh_after`、`refresh_status`、`last_error_message`。
- 获取策略：列表只读已缓存快照，不因展示批量探测；新建 OAuth 账户不触发首次快照刷新，缺失或过期时等待真实网关请求的响应头更新。
- 后台策略：不再注册 OAuth 额度快照主动探测任务；后台只保留 Access Token 预刷新。
- 官方限额处理：收到 OpenAI OAuth / Codex 额度响应头时，只更新 OAuth 额度快照和下次刷新参考时间，不改变账号状态。命中用户显式账户错误策略时按配置动作执行；未命中策略或只执行请求级 `retry_next` 时，完整 HTTP/协议结果绝不写当前账号 `temporary_unavailable`。只有本地 transport failure 可以进入系统自动确认，代码不得按官方限额、余额不足、状态码、错误码或错误文案推断共享状态。
- UI 展示：OAuth 行在“用量情况”里显示本地请求/token/成本摘要，同时额外显示 `5h`、`7d` 两条进度条、百分比、倒计时/恢复时间、快照更新时间和快照来源；API Key 行不显示这两条 OAuth 额度进度。
- 授权展示：OAuth 额度快照是授权实例的非敏感运行态，被授权用户获得该 OAuth 账户使用权后，会在自己的授权实例账户上看到 `5h` / `7d` 额度进度，但仍不能查看 Access Token、Refresh Token 或完整请求内容。
- UI 限制：更多菜单不提供“刷新用量”按钮；快照缺失或过期时显示“等待真实请求更新”或“暂无快照”，不触发前端即时探测。

## 账户列表字段

账户列表只展示运维判断需要的信息：

- 账户名称
- 来源：自有账户 / 授权账户
- 所有者摘要：仅授权账户展示
- 账户类型
- 供应商
- 并发数
- 状态（正常、待检查、停用、异常、限流中、临时不可调用；授权账户额外按有效性展示授权到期、授权已失效，账户套餐过期展示账户到期）
- 用量情况
- 标签
- 优先级
- 最近使用时间
- 到期时间（授权账户优先展示授权到期时间；没有授权到期时间时展示账户到期时间）
- 操作

操作区提供编辑、删除和“更多”菜单；更多菜单包含测试、迁移流量、停用/启用账户和恢复正常，不再提供分散的授权入口，授权关系统一到管理侧 `统一授权管理 / 统一授权` 或用户侧 `我的授权 / 授权操作` 维护。编辑弹窗只维护名称、凭据、分组、标签、并发、优先级、代理、过期时间、备注、账户错误处理规则、账户响应检查规则和接口能力限制等配置；客户端兼容只展示账号可承接能力，不提供账号级手工切换，创建、编辑和草稿测试账号 payload 都不得提交 `clientCompatibility`。不提供状态修改；保存编辑时也不得提交 `status`，避免覆盖后台自动恢复、错误处理或网关冷却刚写入的状态。迁移流量用于人工处理上游返回状态码正常但内容异常、自动响应检查或账户错误处理策略未识别的情况；弹窗展示当前账户、同分组可用目标账户和迁移后原账户状态，默认“不影响原账户”，只把已识别且当前命中源账户的客户端会话迁到目标账户；也可把原账户改为临时不可调用或停用账户。该动作只影响后续请求，不主动打断当前正在输出的流式连接；只有选择临时不可调用或停用时，迁移后当前分组才会在源账号仍不可候选时短期偏向目标账户，目标不可用或并发不可承接时继续按原有候选顺序降级。`待检查` 是新建账户的默认隔离状态，不能参与调度；人工测试成功或失败都保持待检查，不能由测试任务隐式开启调度。后台激活检查只有独立 `transport_incomplete` 才增加失败计数并固定每 1 小时复检，从首次 transport 失败起满 24 小时后的再次独立 transport 失败才转为 `error`；完整 framing 中性与任务 unknown 不推进窗口。有 transport 失败事实的待检查账户提供“重新检查”，先清空失败窗口并立即重新投递检查。手动启用只针对真正已停用的账户；自有账户在所有非停用状态都允许人工停用。停用态是人工硬边界，不能被账户测试、后台冷却复测、OAuth 刷新成功或网关异步错误处理自动恢复，也不能被这些后台路径改为临时不可调用。时间计划不再有单独的提前启用/提前关闭状态，也不写 `status`：计划只维护 `availability_schedule_gate`，人工启停只写 `status`，两者正交；闸门不会覆盖 `pending_test`、`error`、`rate_limited` 或 `temporary_unavailable`。`限流中` 和 `临时不可调用` 可通过更多菜单的“恢复正常”手动清理冷却与最近错误并恢复调度（状态原子恢复 `active`，受套餐到期约束；时段外由闸门表达为「非时间段」）；用户显式状态只由 TTL、匹配来源恢复动作或人工恢复清理。后台冷却复测固定启用，会在冷却时间到期后复测；`complete_success` 只恢复匹配来源，完整 framing 中性只顺延，只有 `transport_incomplete` 才短重试并按指数退避，且从首次独立 transport 失败起满 7 天后的再次独立 transport 失败才转为 `error`。`异常` 使用 `status = error` 作为统一硬状态，页面状态标签显示“异常”，tooltip 展示 `last_error_code` 对应的异常类型和 `last_error_message` 详情；OAuth token 刷新失败只进入本地授权维护诊断和退避，不因任意刷新异常自动写账户 `error`。其它显式硬异常仍保留编辑（状态锁定为异常）、删除、测试、“异常恢复”和停用入口。人工异常恢复只重置到不可调度的 `pending_test` 并立即投递后台激活检查，人工测试成功也不作为恢复入口。授权额度已随 revision 31 退役，不再有“授权额度已用完”展示层状态，授权侧 429 只来自授权暂停 / 到期 / 绑定失效等关系状态；只有用户显式账户错误策略写入 `rate_limited` 时才显示“限流中”。账户套餐到期显示“账户到期”，授权到期或绑定的稳定授权 ID 失效显示“授权到期 / 授权已失效”。

编辑保存按变更影响分层：凭据、Base URL、协议档案或关键代理变化后进入 `pending_test` 并投递后台激活复检；检查模型变化保持原状态但立即投递后台健康检查；支持模型变化必须保证检查模型仍有效；名称、标签、备注和优先级等非连接配置不改变状态。人工测试结果不参与保存或复检决策。

“频繁失败”和“近期不稳”是账号质量反馈标签，不是新的物理状态；状态筛选仍按 `status`、冷却和实际可用性判断。频繁失败标签会触发后台故障确认，确认失败后才会升级为“临时不可调用”，确认成功则继续保持正常。

批量工具栏支持“批量恢复”，只处理选中账户中可恢复的异常、限流、临时不可调用、冷却或网关运行态避让账户；动作逐个复用单账户恢复语义，跳过待检查、停用、到期、授权失效、授权暂停或无权恢复的账户。授权实例恢复只清理被授权用户自己的实例运行态，不修改授权方原账户。

批量工具栏另提供独立“批量编辑”，只处理至少 2 个同一作用域内可编辑的自有物理账户。请求使用显式字段覆盖白名单和 `expectedVersions` 乐观锁，在一个事务内全量校验、全成全败；名称、分组、供应商、协议档案、类型、凭据、Base URL、状态、健康事实和运行态均不可批量修改，授权实例不可进入。模型区只在全部目标具有相同 `providerCode + providerProtocolProfileId + type` 时开放。

自有账户测试入口不因停用状态隐藏；只要账户仍绑定分组且凭据可读取，待检查、停用、异常、限流、临时不可调用或不可调度账户都可以固定测试当前账号。测试结果只作为诊断，无论成功或失败都不会恢复、降级或改写任何账户、授权实例、Key、健康或调度状态。多 Key API Key 账户测试可返回逐 Key 诊断，但不会把失败 Key 从已保存账户的可调度池摘除。授权账户测试还必须满足授权可用、额度未耗尽、已绑定当前用户分组、账户未到期；授权用户只看到脱敏结果，完整诊断仅对所有者或管理员开放。

新增 / 编辑表单测试默认使用当前表单 `healthCheckModel`，可在弹窗内切换目录候选且不回写表单；列表测试弹窗打开时立即请求候选，并在返回 `{ id, name, testEndpointModes }` 前禁用提交。用户可临时选择账户供应商、协议档案和所有者作用域可见的其他启用模型，不受 `supportedModels` 限制。文本模型按协议生成形态测试。OpenAI API Key 纯图片模型的人工测试通过一次 `/v1/images/generations` 请求验证精确图片协议；后台激活、周期健康、冷却复测和事前确认通过 `GET /v1/models` 确认目录精确包含检查模型，不产生图片费用。测试弹窗展示异步任务状态、排队等待、诊断过程、成败、返回内容和总耗时；测试固定命中当前账号，并只等待诊断结果、使用记录和审计落地。

OpenAI 图像账户的当前检查边界：自动激活、健康和恢复与人工测试都走实际 `Images API` 请求形态和协议成功证据，不再调用上游模型目录。上游 `/models` 未开放或返回 `404` 不影响已配置完整模型的账户使用；模型目录受控转发只由用户手动刷新触发。

每次单账户测试使用独立 `testSessionId`，账户 A 的任务不能阻止账户 B 启动，停止操作只取消当前会话；项目不提供多账户批量测试或用户级全局测试锁。人工测试不得推进账户内 Key 轮换，不得写入、确认或清理生产上游桶、客户端 IP 熔断、客户端 IP / Codex turn 账号回避、会话亲和或 OAuth 额度快照。真实网关流量和各类后台系统检查继续独占生产运行态副作用。

## 统一授权管理

GPT 账户不再分别设计账户授权弹窗和分组授权弹窗，授权关系统一进入管理侧 `统一授权管理 / 统一授权` 或用户侧 `我的授权 / 授权操作`。完整规则见 [系统团队与统一授权设计](系统团队与统一授权设计.md)。

- 授权资源支持 AI 账户和分组。
- 授权对象支持系统账户和系统团队。
- 新增授权时选择资源类型、自有资源、授权对象类型、系统账户或团队和备注。
- 回收授权只把授权状态改成 `revoked`，归还授权只把授权状态改成 `returned`，都不删除历史行；被授权用户已绑定的授权账户分组关系和路由策略授权分组绑定关系会保留但运行时不可用，重新授权同一用户后可按同一稳定授权 ID 恢复使用。
- 分组页对授权分组提供本地使用配置编辑和个人直授权归还入口。被授权人只能修改自己的 `enabled`、`groupType` 和 `schedulingPolicy`，不能修改授权方原分组的名称、供应商、说明、默认状态或账户集合；个人直授权分组归还后只隐藏被授权人侧可见资源，不删除授权方原分组。
- 使用统计按统一授权 ID 聚合展示请求次数、成功次数、错误次数、输入 Token、输出 Token、缓存读取 Token、总 Token、成本、最后使用时间和最近模型；统计 worker 只聚合 `traffic_source = gateway` 的真实网关请求和 `manual_account_test` 的手动账户测试，`cooldown_retest` 后台恢复探活只保留明细和审计，不进入授权消耗统计、业务统计或账户质量统计。未产生 token / cost 的失败记录按 0 token、0 cost 计入对应统计口径的请求和错误次数。
- 团队授权展开为成员用户授权；统计仍按“资源 × 用户”展示，团队视图只是成员用户用量的筛选汇总。
- 授权消耗统计不包含授权方自己的自用消耗；账号授权实例的 `account_authorization` 额度与授权账户列表用量按被授权实例所属系统账户聚合，授权方查看团队 / 用户消耗明细时读取授权报表窗口。
- 分组授权是动态使用权，分组所有者后续新增、移除或停用可共享账户，会直接影响被授权用户通过该分组可调度的账户集合。
- 授权分组只共享分组所有者自有账户；如果分组里包含别人授权来的账户，不能通过分组授权继续共享给第三方。
- 资源所有者只能看授权聚合用量，不能看被授权用户的请求快照、响应快照、客户端 IP、API Key 明文或业务请求内容。
## 统计口径

- 网关会记录调用方系统账户、账户所有者、分组所有者、统一授权 ID、授权对象类型、命中账户、API Key、分组、模型、状态、IP、首 token、总耗时、错误和 token。
- 授权账户调用时，请求日志归实际调用方；命中账户 ID 是被授权人的授权实例账户 ID，实例账户用量按被授权实例所属系统账户聚合；授权方需要查看对外授权消耗时读取授权团队 / 用户报表窗口。
- 授权分组调用时，请求日志归实际调用方；分组真实用量按同一个 `group_id` 统一累计；授权消耗明细按 `group_authorization_id` 或被授权用户聚合。
- OpenAI JSON 响应读取 `usage.input_tokens`、`usage.output_tokens` 和 `usage.input_tokens_details.cached_tokens`。
- OpenAI SSE 响应读取 `response.completed` / `response.done` / `response.failed` 事件里的 `response.usage`。
- 成本按 OpenAI 官方 API 价格表做轻量估算；没有覆盖的模型先只记 token。
- OpenAI OAuth `5h` / `7d` 额度进度来自上游 Codex 限制快照，只用于判断账号剩余额度和恢复时间，不计入 `usage_records.cost_usd`，也不替代本地 token 用量统计。
