# OpenAI 账号接入

> **2026-11-07 退役标注：** 跨协议模型映射已整体退役（见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md) §5.2）。OpenAI v1 账户的显式 `responses -> chat_completions` 模型别名桥接已随退役全链删除：Chat-only 上游不再承接 Responses / Codex Responses 入站，Responses 请求只能落到声明 `responses_json` / `responses_sse` 的账户。接口能力矩阵（`supported_endpoint_modes`，现行配置面为 `account_endpoint_modes`）与映射协议同族约束仍然有效。
>
> **2026-11-26 目标更新（账户连接器与自由模型名改造，P1-P5 已实施，P6 待切换）：** 账户支持项改为 identity（上游原名 + `matchMode`），允许目录外手填与末尾通配，**且每个账户必须至少保留一个 `exact` 具体项作为检查模型锚点，纯通配集合拒绝**；新建账户不再按供应商默认模型回填作为隐式来源（导入仅缺省回填一次）。检查模型是账户具体支持项引用（允许目录外，禁止通配），不是自由文本。映射右侧只要求命中本账户支持项（具体或通配），不要求供应商目录存在、active 或有价；family pair 为 10 个（7 个文本/媒体协议等价 + `images`/`embeddings`/`rerank` 同域改名）。`GET /v1/models` 成员资格改为可达账户支持项/有效映射源并集，不再由供应商目录决定。本文“支持模型选项来自目录、新建从默认回填、映射右侧必须来自支持模型目录”等表述属于切换前历史描述，当前实现以[账户模型限制设计](账户模型限制设计.md)与[自定义模型与模型映射设计](自定义模型与模型映射设计.md)为准。
>
> **2026-11-30 OAuth 退场（schema revision 39）：** GPT 账户唯一形态为 API Key；`account_type` / `oauth_type` / `oauth_*` 列、OAuth 创建/刷新/重新授权路由、OAuth 用量快照与 `oauthAccessTokenRefresh*` 设置键均已删除。本文 OAuth 相关章节已移除，历史实现不再作为当前契约。

## 范围

> 目录同步边界：上游模型目录只由用户点击“同步上游模型”手动刷新触发，受控内部标记只适用于该草稿目录操作。账户弹框打开、字段变更、取消以及测试或确认均不会自动同步；后两者遇到缺少支持模型或检查模型时只提示并中止。人工 / 草稿测试、激活、健康、恢复和调度直接验证账户配置的真实生成或图片 endpoint；上游 `/models` 不开放或返回 `404` 不得阻断已配置完整模型的这些流程，客户端 `GET /models` / `GET /v1/models` 继续返回本地目录。

当前本文覆盖的供应商只有 `gpt` 一家，网关统一通过 OpenAI-compatible 入口对外提供兼容服务：

- `gpt`：GPT 供应商，只支持 GPT API Key，并叠加 Codex Responses 等 GPT 专属能力；模型目录只看 GPT 自身模型。资料不完整的 `codex-auto-review` 已从内置目录和新账户默认支持模型移除。OAuth 账户已于 2026-11-30 退场。

Anthropic、Gemini、智谱 GLM、DeepSeek 的接入细节分别写在 [Anthropic 账号接入](Anthropic账号接入.md)、[Gemini 账号接入](Gemini账号接入.md)、[智谱 GLM 账号接入](智谱GLM账号接入.md) 和 [DeepSeek 账号接入](DeepSeek账号接入.md)。本文只维护 GPT 供应商语义，避免把其他厂商兼容差异和 GPT 账户接入混在一起。

这里的 `openai` 只保留协议层语义：`protocolCode=openai` 表示客户端入口和上游适配遵循 OpenAI-compatible / v1 形态。供应商层为十家真实厂商与 `generic` 通用中转，`providerCode=openai` 通用兼容供应商已于 2026-11-05 退役，提交该值返回「不支持的供应商」；GPT 由 `gpt` 供应商承载。AI 账户、分组、模型目录和价格目录归属在供应商层；Qwen、Gemini OpenAI Chat、智谱 GLM 和 DeepSeek 都声明 `protocolCode=openai`、`protocolVersion=v1`，但各自使用独立供应商编码与专题接入。

本文覆盖 `gpt` 供应商的唯一可创建档案：`profile_gpt_openai_v1`（API Key）。`profile_openai_openai_v1` 已随 `openai` 兼容供应商退役，不再是可创建档案。xAI、Anthropic、Gemini、GLM、DeepSeek 档案以各自专题为准。AI 账户创建 / 编辑 / 导入与公开账号推送按 `protocolFamily` 单选协议族（GPT 固定 `openai`），端点形态与唯一连接行由 registry preset 自动派生；`providerProtocolProfileId`、`protocolCode`、`protocolVersion` 仅作历史兼容字段返回，不再作为接入选择或写入口。分组只承载账户，不绑定供应商，也不定义协议档案、协议版本或跨协议转换语义。

对外中转入口统一使用 OpenAI 兼容协议：客户端 Base URL 可填服务根地址或 `/v1`，例如开发环境 `http://127.0.0.1:3000` 或 `http://127.0.0.1:3000/v1`；API Key 填 `API Key 管理` 或 `我的 API Key` 页面生成的本地网关密钥。后续即使增加其他主流厂商，也先适配为 OpenAI 兼容请求格式。

“OpenAI 兼容”在这里指本地客户端入口、认证方式和返回错误结构尽量兼容 OpenAI 协议；账户唯一形态为 API Key，不同能力域的上游能力不完全相同，具体以能力矩阵为准。

| 账户形态 | 上游链路 | 当前路径策略 | 主要限制 |
| --- | --- | --- | --- |
| GPT API Key | 公开 OpenAI-compatible API，账户 `base_url` 为上游版本根（含 `/v1`） | 网关不维护逐路径白名单；客户端访问根路径或 `/v1/*` 时，入站 `/v1` 归一保留，发往上游按版本根 `base_url` + 不含版本前缀的操作路径直拼（例如 `/responses`、`/v1/responses` 都命中 `base_url` + `/responses`）。`GET /models` / `/v1/models` 由本地模型目录直接返回。 | 账号能力同时覆盖 OpenAI 标准和 Codex Responses；只有请求被识别为 Codex Responses 客户端形态时才改写 `/responses` 请求，普通 OpenAI Responses 请求仍按 raw body 透传。本地过滤危险 header 和本地认证 header；不自动生成 OpenAI 组织、项目或 Beta 配置。某条路径最终能否成功取决于该 API Key 上游 `base_url` 本身是否支持。 |

分组内账户全部为 API Key；某条路径是否可用取决于账户协议族与 registry 派生的端点形态。当前分组没有可承接该路径的账户时，推进到路由策略的下一号池；所有号池都无可用账户则返回“没有可用的上游账户”一类网关错误，不做自动协议翻译。多号池规则见 [策略路由设计](策略路由设计.md)。OAuth Codex 专用链路已于 2026-11-30 删除，不再存在 API Key 与 OAuth 混合分组的账号类型分支。

`GET /models` / `GET /v1/models` 始终读取本地供应商模型目录，不请求某个上游账号。默认 OpenAI-compatible 客户端返回标准 `{"object":"list","data":[...]}`；Codex 模型刷新请求会携带 `client_version` query 参数，或带有可识别的 Codex `originator` / User-Agent，此时返回 Codex `{"models":[...]}` 包装和 `ModelInfo` 字段，避免 Codex 客户端初始化阶段把标准 OpenAI 列表解析失败。Codex `ModelInfo` 的默认 reasoning、支持级别、服务等级和多代理版本必须由模型目录精确能力驱动，不再给所有模型伪造统一值；OpenAI API wire reasoning 与 Codex `ultra` 分开建模。

普通文本的首响应等待上限默认流式 120 秒、非流式 600 秒。重试和换号共享[派发预算](网关异常重试与兜底策略.md#普通文本的派发预算)，流式 270 秒、非流式默认 720 秒。

单次流式 response 的 raw chunk 停顿、连接读取异常或 transport EOF，在 `semanticCommitted = false` 且预算允许时按统一规则进入服务端候选切换；副作用型 Responses、图片、音频、文件/资源、后台任务和 hosted tool 不设例外。SSE 等待账号期间网关可写 comment 心跳，该心跳只设置 `transportCommitted`，不等同于语义提交。通用 OpenAI-compatible 客户端不解析上游 comment、失败事件或终止事件来决定切号；2026-10-24 起其文本流语义提交点后移至受限重放窗口关闭（B=8KB/T=2000ms 真实截止，窗口内失败无感换号；媒体域/桥接流/hosted tool 副作用请求不启用），解析失败（非法 JSON）事件字节一律隔离不透传，EOF 前存在解析失败事件时判 `upstream_stream_abnormal_eof` 失败（详见 [流式提交边界受限重放与异常终局处置设计](流式提交边界受限重放与异常终局处置设计.md)）。Codex Responses、Claude Code Messages 和 Gemini CLI 精确画像才解释各自协议语义并使用对应失败事件；真实协议事件写出后禁止拼接第二条上游流。调研结论见 [流式中断与客户端重试调研](流式中断与客户端重试调研.md)。

Codex Responses SSE 在建流前遇到上游 HTTP 非 `2xx`，或精确协议确认失败且 `semanticCommitted = false`、预算允许时，按统一规则切换账号；副作用型 Responses、图片、音频、文件/资源、后台任务和 hosted tool 同样执行。服务端耗尽后写 `response.failed/upstream_retryable_error` 并结束连接；例外是加密上下文信号（如 `encrypted_context_invalid`）命中且下游语义未提交时，网关先执行服务端一次性兼容清理并钉住同账户重放一次，仍不可恢复时下发加密上下文恢复终态文案而非可重试文案。Claude Code 和 Gemini CLI 使用各自协议事件。通用客户端不解释具体状态码或正文；所有端点只按 `response.ok=false` 做内容无关的请求级 Key/账号接管，整个请求最多 64 次真实 attempt，且不写共享 Key/账户状态。完整 `2xx` 继续按协议透明或验证边界处理。

Codex 的跨请求 turn 避让只接受合法 `x-codex-turn-metadata.turn_id` 与官方 `session-id` 的 resolver 结果；metadata 中的 `session_id` / `thread_id`、请求 body、body hash、User-Agent 和显式客户端画像都不提供会话或共享避让亲和。没有官方会话时，仅在已有 API Key 和客户端 IP 时才使用短 TTL 的 HMAC IP 桶；官方会话非法或冲突时不降级，且无 IP 时不创建跨请求状态。该规则只影响候选顺序：来源避让的排序影响保持在准备层，固化为通用调度排除集并把最终候选顺序表达为有序分派段（分派段 = 外层调度分段与 dispatch priority tier 七元组 `modelRank:familyFallbackRank:familySuperRank:familyTier:childFallbackRank:childSuperRank:childPriority` 的联合连续 run）；调度引擎按分派段推进，被避让账号只让位给同段候选，段内候选耗尽或被硬门跳过时才动态翻回（只解除软排除、不绕过硬门，每账号每次引擎调用至多释放一次）并按原顺序尝试，绝不跨段降级。该规则不修改账户健康、account circuit 或 `temporary_unavailable` 恢复路径。首次来源避让只会投递已有后台健康检查；来源逻辑本身不直接探测上游，后台单飞 owner 才能以现有健康分类结算账户状态并按匹配来源 generation 清理避让。

## 协议与供应商定义

```ts
type ProtocolCode = 'openai'
type ProtocolVersion = 'v1'
type ProviderCode = 'gpt'
type ProviderProtocolProfileId = 'profile_gpt_openai_v1' // 仅历史兼容展示
type EndpointFamily = 'chat_completions' | 'responses'
type AccountSupportedEndpointMode = 'chat_json' | 'chat_sse' | 'responses_json' | 'responses_sse'
type GptAccountAuth = 'api_key'
```

上面的类型块只表达本文覆盖的 `gpt` 供应商范围；GLM 已扩展为 `ProviderCode = 'glm'`，并包含 `profile_glm_general_openai_v1` 与 `profile_glm_coding_anthropic_v1`，详见 GLM 专题文档；DeepSeek 已扩展为 `ProviderCode = 'deepseek'`，并包含 `profile_deepseek_openai_v1` 与 `profile_deepseek_anthropic_v1`，详见 DeepSeek 专题文档。

默认协议定义：

- `protocolCode`: `openai`
- `protocolVersion`: `v1`
- `endpointFamilies`: `chat_completions`、`responses`

内置供应商定义：

- `gpt`：GPT 供应商，只支持 GPT API Key 透传并叠加 Codex 专属能力，模型目录只看 GPT 自身模型。

内置供应商协议档案：

- `profile_gpt_openai_v1`：`providerCode = gpt`，只承载 API Key，用于 GPT API Key 透传和 Codex Responses 适配。

默认能力：

- Responses
- Chat

账户端点形态由 `(providerCode=gpt, capabilityDomain, protocolFamily)` 解析的 preset 自动派生并写入 `account_endpoint_modes`（凭据侧只保留兼容影子副本），用于表达当前上游实际支持的 OpenAI v1 请求形态：`chat_json`、`chat_sse`、`responses_json`、`responses_sse`。网关候选账号筛选必须遵守该矩阵；例如只支持 `chat_json/chat_sse` 的 Chat-only 上游不会按原生 Responses 账号参与 `/v1/responses` 调度。测试弹窗中的“测试请求形态”可选项来自该接口能力限制；前端提交哪个 `testEndpointMode`，后端就按该 endpoint mode 构造测试请求，并校验它必须在账号端点形态集内。测试失败即表示该账号不能按本次形态使用；不会根据最近真实请求、客户端画像或供应商偏好改写测试形态。GPT API Key 默认四项全开；创建 / 编辑不再接收 `endpointModes` 或 `supported_endpoint_modes` 显式覆盖。原生 Codex Responses 请求必须命中具备 `responses_sse` 的账号（原“OpenAI v1 普通账号显式配置 `responses -> chat_completions` 模型别名后用真实 `chat_sse` 能力承接流式 Responses / Codex Responses 入站”已随 2026-11-07 跨协议映射退役删除）。

默认检查模型：

- 供应商级默认检查模型不再配置或持久化（相关表已随《供应商与上游协议面重构设计》§9.11 删除）。模型目录页的 GPT 默认检查模型由系统按最新发布时间且可用于文本生成的目录模型只读派生；新账户的 `healthCheckModel` 由创建事务在最终支持模型集内解析，已有账户和后台系统检查始终读取账户自己的检查模型。

## GPT API Key 创建方式

表单字段：

- 账户名称
- `api_key`，每个账户只绑定一个上游 API Key（账户内多 Key 机制已于 2026-12-10 退役，见下）；需要多把 Key 时使用批量创建多个单 Key 账户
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

- API Key 加密存储；账户凭据只保存单个 `credentials.api_key`（原多 Key 三键 `api_keys` / `api_key_strategy` / `api_key_weights` 已随 2026-12-10 多 key 退役删除）
- 新增 API Key 账户时默认展示一个 API Key 输入框；编辑态只接受单 Key，粘贴多把 Key 会阻止提交并提示走批量创建。创建态粘贴识别到多把 Key（多行 / 逗号、分号、空白分隔，`sk-` 前缀匹配保留为增强规则）时，表单内联提示「将创建 N 个账户」并预览编号名（`名称-1` … `名称-N`），提交走 `POST /accounts/batch` 整批原子创建：每个账户除 `api_key` 外共享全部表单配置（Base URL、分组、代理、支持模型、时间计划和错误处理策略），重名冲突整批拒绝，单批上限 20。批量创建契约见 [AI账户多key退役与批量多账户创建设计](AI账户多key退役与批量多账户创建设计.md)。
- 账户内 Key 策略（主备 / 轮询 / 权重）、Key 级会话黏性与 Key 池派生可用性已随多 key 退役删除：账户选中后直接使用唯一 Key，账户失败语义回归既有账户级流水线（错误策略匹配 → 账户冷却 / 熔断 / 请求内切账户 / 切分组）；跨账户物理凭据去重与整个请求最多 64 次真实上游 attempt 的安全上限保留（它与账户内 Key 池无关，是请求级预算）。轮询分摊、故障转移、权重倾斜等原多 Key 场景由分组内多账户调度原生承接。原机制历史契约见 [账户内 API Key 故障隔离设计](账户内APIKey故障隔离设计.md) 与 [账户内 API Key 会话亲和设计](账户内APIKey会话亲和设计.md)（均已标注退役）。
- 人工测试按账户唯一 Key 执行单 Key 探测；测试只返回脱敏诊断结果，不改写、初始化、恢复或摘除任何账户运行态。激活与恢复由后台激活检查、账户级冷却复测与探针负责。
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

透传策略：GPT 账户默认按供应商网关策略透传，用户侧不提供通用透传开关；服务端只保留本地鉴权、账号调度、上游认证替换、安全头剔除、流式转发和错误兜底等必要中转职责。GPT API Key 账号同时具备 OpenAI 标准和 Codex Responses 兼容能力；普通 OpenAI 请求继续使用客户端 `rawBody`，只有请求侧 `requestClientCompatibility = codex_responses` 时，才对 `POST /responses` / `POST /v1/responses` 按 Codex Responses 形态补齐请求体和必要流式请求头。Header 会过滤本地认证、代理链路、SDK / tracing 噪声和客户端传入的 `OpenAI-Organization` / `OpenAI-Project`，不从账号凭据生成这些上游账号上下文头。Codex 形态缺少 `OpenAI-Beta` 时补 `responses=experimental`，客户端显式值继续保留；Responses Multi-agent Beta 不作为本期账户覆盖。

### 账户支持模型限制

账户必须配置支持模型列表，允许目录外手填与末尾通配，不再按供应商默认支持模型回填（导入旧包仅在缺省时回填一次）。网关调度时在账号池缓存快照内按客户端请求体里的下游 `model` 做内存过滤，只有精确支持该下游模型，或启用模型映射命中且映射上游模型在支持模型内的账号才进入上游尝试。因模型不匹配被跳过的账号不算失败，不触发账户错误处理策略、本地屏蔽或临时不可调用。

如果分组内所有可用账号都不支持当前请求模型，网关直接返回本地错误，不继续逐个请求上游。`GET /models` / `GET /v1/models` 仍由本地供应商模型目录返回，不参与账号模型限制过滤。账号模型映射发生在选中具体账号之后，只把下游模型改写为该账号的上游模型；映射右侧必须来自账号支持模型。完整设计见 [账户模型限制设计](账户模型限制设计.md) 和 [自定义模型与模型映射设计](自定义模型与模型映射设计.md)。

### GPT 请求覆盖

GPT 账户的 `credentials` 可选保存 `service_tier_override=default|priority|flex` 与 `reasoning_effort_override=none|minimal|low|medium|high|xhigh|max`（openai 协议族全集）。空值表示完全保留客户端请求；保存校验只做 token 形状与族集校验，不再要求已选模型在目录声明该值。运行时在模型映射后按最终上游模型逐字段判断：思考级别不被最终模型支持时按档位序向下兼容降级到声明值中不高于配置值的最高档，无可用档位时保留对应客户端字段；服务等级不降级，`default` 恒删除客户端 `service_tier`，`priority`/`flex` 仅在最终模型声明支持时写入；一个字段无法应用不影响另一项。后端拒绝 `fast`、`auto`、`ultra`。

覆盖发生在选中真实账户、完成模型映射、确定 endpoint family 且协议桥接生成目标请求体之后，最终字段清洗和 JSON 序列化之前。Responses 按最终模型能力改写 `service_tier` 与 `reasoning.effort`（effort 不被支持时降级到不高于配置值的最高可用档），Chat Completions 同理改写 `service_tier` 与顶层 `reasoning_effort`；`default` 恒删除客户端 `service_tier`。API Key 大请求只有至少一个覆盖可能生效时才进入结构化改写，并复用 JSON worker，不能在主线程完整解析。`ultra` 只属于 Codex 客户端多代理能力，不能作为上游 wire effort；公共 Responses Multi-agent Beta 不在本期实现。

## 账户分组绑定

当前关系规则：

- `accounts.system_account_id` 表示当前账户行所属系统账户；账户所有者把 AI 账户授权给其他系统账户后，系统会为被授权人创建独立授权实例账户。
- `accounts.provider_protocol_profile_id` 仅作历史兼容展示；账户自身接入、测试、模型映射和网关候选过滤的硬边界是 `protocolFamily` 与连接 preset。分组实体已无供应商维度（`groups.provider_code` 已退役，账户加入分组和授权实例绑定不再按分组的供应商一致性校验，见 [供应商与上游协议面重构设计](供应商与上游协议面重构设计.md)）。本文账户协议族覆盖值为 `openai`，其他当前启用协议族以 Anthropic、Gemini、GLM、DeepSeek 专题为准。
- `group_accounts` 表示某个使用方的本地分组绑定；自有账户绑定自有账户 ID，授权账户绑定被授权人自己的授权实例账户 ID，并记录稳定的 `account_authorization_id`。
- 一个账户在同一个使用方作用域内同一时间只保留一个有效分组绑定；自有账户在所有者作用域内创建 / 编辑时选择分组，被授权账户在授权创建时必须绑定被授权用户自己的本地分组，后续通过账户编辑弹窗调整分组和分组内优先级。
- 账户标签按系统账户维度保存，一个账户可以绑定多个标签；新增和编辑弹窗支持从下拉选择已有标签，也支持直接输入新标签。下拉内可删除未绑定任何账户的标签；标签已绑定账户时禁止删除。
- 被授权用户把授权实例加入自己的分组后，自己的 API Key 所选路由策略才能通过该分组调度该授权实例；这只是本地调度绑定，不改变授权方原账户的分组绑定。
- 授权实例账户自己的状态、冷却、错误和流失败诊断窗口与授权方原账户隔离；真实网关失败产生的调度降级和事前确认运行态只保存在当前 Web 进程内，并由该进程内后台探针按授权实例绑定维度恢复或确认。当前分组内优先级、超级优先和降级备用来自 `group_accounts.local_priority / local_super_priority_enabled / local_fallback_enabled`，只影响当前使用方当前分组绑定。
- 授权实例运行时的 OpenAI 凭据、`base_url`、协议族、支持模型、代理、并发、可用时段和账户追加流式规则从来源账户补齐；父账户 API Key、模型或代理更新后，被授权实例列表、测试和网关缓存都应读取最新来源资源事实。
- 被授权用户不能编辑来源账户、查看敏感凭据、修改来源账户代理 / 并发 / 模型 / 凭据 / 账户追加流式规则，也不能继续转授权；被授权用户可以像使用自有账户一样，在自己的分组内绑定 / 调整授权实例、执行账户测试、停用或恢复自己的授权实例、迁移流量，调整当前分组内优先级、超级优先和降级备用。锁死 / 解除锁死及锁死死亡窗口、锁死重试间隔方案已确定，当前账户页和接口尚未提供；实施时上述写入只应影响当前被授权用户的授权实例和分组绑定，不回写授权方原账户。被授权用户不想继续使用个人直授权账户时只能归还个人授权，不删除授权实例账户行或授权方原账户；团队来源授权账户不提供个人归还入口。
- 统一授权管理支持分组授权；分组所有者可以把整个分组授权给系统账户或系统团队使用，授权共享该分组内当前全部可共享账户；有效授权分组可直接作为被授权方路由策略的号池
- 被授权用户可以把自己的路由策略绑定到有效授权分组；也可以在分组页查看授权分组信息，并本地调整该授权分组的启用状态、分组类型和高并发调度配置。该本地配置只影响当前被授权人的路由策略号池和网关调度，不修改授权方原分组。
- 授权暂停、过期、回收、归还、额度不可用或被授权人本地停用授权分组时，该号池配置保留但运行态不可用。个人直授权分组可从分组页归还；团队来源授权分组不提供个人归还入口。
- 分组只承载账户，可汇总多个 GPT 账户但不绑定供应商；账号真实协议族继续由账户字段和候选过滤控制
- API Key 只选择一条路由策略；路由策略可以绑定调用方自己的一个或多个分组，也可以绑定有效授权给调用方的分组；统一授权不提供来源资源编辑、删除或转授权权限，但被授权用户可在自己的授权实例上执行既有使用侧调度操作。
- 请求进入后先按路由策略号池优先级选择一个可承接分组，再只能使用该分组内调用方有权使用的账户

## 当前页面入口

1. 供应商页：展示 `gpt` 供应商、支持的协议族和本地供应商模型目录。
2. 账户页：GPT API Key 账户的创建、编辑、状态切换、测试、删除、批量删除和授权来源展示。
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
- OpenAI 兼容 / GPT 账号接入相关接口包括 `providers`、`accounts` / `my-accounts`、`groups` / `my-groups`、`api-keys` / `my-api-keys`、`authorizations` / `my-authorizations`、`system-teams` / `my-teams`、`proxies` 和 `stats` / `my-stats`。OAuth 创建、刷新与重新授权路由已全部删除。账户和测试相关 DTO 返回 `protocolFamily` 与连接 preset（`providerProtocolProfileId`、`protocolCode`、`protocolVersion` 仅历史兼容），用于表单回显和运行时诊断；分组 DTO 不返回这些协议字段。
- 授权消耗明细接口固定使用 `startDate=YYYY-MM-DD`、`endDate=YYYY-MM-DD`、`page` 和 `pageSize` 参数读取窗口分页，管理侧为 `/__aisys__/api/authorizations/usage/team-details`、`/__aisys__/api/authorizations/usage/user-details`，用户侧为 `/__aisys__/api/my-authorizations/usage/team-details`、`/__aisys__/api/my-authorizations/usage/user-details`。
- 客户端网关入口是根路径和 `/v1/*`，不使用后台登录态，只使用本地 API Key。

## 当前不包含

- 其他供应商的页面创建和网关适配。
- 非 OpenAI 兼容协议的专用客户端网关。
- 重型计费结算系统。
- 多实例 / 多租户商业化体系。
- 面向排序或展示的账号质量主动测速；账号质量只来自真实请求统计。近窗口真实请求频繁失败只会触发后台故障确认探针，确认流量标记为 `cooldown_retest`，不写入普通账号质量样本。



## 账户列表字段

账户列表只展示运维判断需要的信息：

- 账户名称
- 来源：自有账户 / 授权账户
- 所有者摘要：仅授权账户展示
- 协议族
- 供应商
- 并发数
- 状态（正常、待检查、停用、异常、限流中、临时不可调用；授权账户额外按有效性展示授权到期、授权已失效，账户套餐过期展示账户到期）
- 用量情况
- 标签
- 优先级
- 最近使用时间
- 到期时间（授权账户优先展示授权到期时间；没有授权到期时间时展示账户到期时间）
- 操作

操作区提供编辑、删除和“更多”菜单；更多菜单包含测试、迁移流量、停用/启用账户和恢复正常，不再提供分散的授权入口，授权关系统一到管理侧 `统一授权管理 / 统一授权` 或用户侧 `我的授权 / 授权操作` 维护。编辑弹窗只维护名称、凭据、分组、标签、并发、优先级、代理、过期时间、备注、账户错误处理规则、账户响应检查规则和接口能力限制等配置；客户端兼容只展示账号可承接能力，不提供账号级手工切换，创建、编辑和草稿测试账号 payload 都不得提交 `clientCompatibility`。不提供状态修改；保存编辑时也不得提交 `status`，避免覆盖后台自动恢复、错误处理或网关冷却刚写入的状态。迁移流量用于人工处理上游返回状态码正常但内容异常、自动响应检查或账户错误处理策略未识别的情况；弹窗展示当前账户、同分组可用目标账户和迁移后原账户状态，默认“不影响原账户”，只把已识别且当前命中源账户的客户端会话迁到目标账户；也可把原账户改为临时不可调用或停用账户。该动作只影响后续请求，不主动打断当前正在输出的流式连接；只有选择临时不可调用或停用时，迁移后当前分组才会在源账号仍不可候选时短期偏向目标账户，目标不可用或并发不可承接时继续按原有候选顺序降级。`待检查` 是新建账户的默认隔离状态，不能参与调度；人工测试成功或失败都保持待检查，不能由测试任务隐式开启调度。后台激活检查只有独立 `transport_incomplete` 才增加失败计数并固定每 1 小时复检，从首次 transport 失败起满 24 小时后的再次独立 transport 失败才转为 `error`；完整 framing 中性与任务 unknown 不推进窗口。有 transport 失败事实的待检查账户提供“重新检查”，先清空失败窗口并立即重新投递检查。手动启用只针对真正已停用的账户；自有账户在所有非停用状态都允许人工停用。停用态是人工硬边界，不能被账户测试、后台冷却复测或网关异步错误处理自动恢复，也不能被这些后台路径改为临时不可调用。时间计划不再有单独的提前启用/提前关闭状态，也不写 `status`：计划只维护 `availability_schedule_gate`，人工启停只写 `status`，两者正交；闸门不会覆盖 `pending_test`、`error`、`rate_limited` 或 `temporary_unavailable`。`限流中` 和 `临时不可调用` 可通过更多菜单的“恢复正常”手动清理冷却与最近错误并恢复调度（状态原子恢复 `active`，受套餐到期约束；时段外由闸门表达为「非时间段」）；用户显式状态只由 TTL、匹配来源恢复动作或人工恢复清理。后台冷却复测固定启用，会在冷却时间到期后复测；`complete_success` 只恢复匹配来源，完整 framing 中性只顺延，只有 `transport_incomplete` 才短重试并按指数退避，且从首次独立 transport 失败起满 7 天后的再次独立 transport 失败才转为 `error`。`异常` 使用 `status = error` 作为统一硬状态，页面状态标签显示“异常”，tooltip 展示 `last_error_code` 对应的异常类型和 `last_error_message` 详情。其它显式硬异常仍保留编辑（状态锁定为异常）、删除、测试、“异常恢复”和停用入口。人工异常恢复只重置到不可调度的 `pending_test` 并立即投递后台激活检查，人工测试成功也不作为恢复入口。授权额度已随 revision 31 退役，不再有“授权额度已用完”展示层状态，授权侧 429 只来自授权暂停 / 到期 / 绑定失效等关系状态；只有用户显式账户错误策略写入 `rate_limited` 时才显示“限流中”。账户套餐到期显示“账户到期”，授权到期或绑定的稳定授权 ID 失效显示“授权到期 / 授权已失效”。

编辑保存按变更影响分层：凭据、Base URL、协议族或关键代理变化后进入 `pending_test` 并投递后台激活复检；检查模型变化保持原状态但立即投递后台健康检查；支持模型变化必须保证检查模型仍有效；名称、标签、备注和优先级等非连接配置不改变状态。人工测试结果不参与保存或复检决策。

“频繁失败”和“近期不稳”是账号质量反馈标签，不是新的物理状态；状态筛选仍按 `status`、冷却和实际可用性判断。频繁失败标签会触发后台故障确认，确认失败后才会升级为“临时不可调用”，确认成功则继续保持正常。

批量工具栏支持“批量恢复”，只处理选中账户中可恢复的异常、限流、临时不可调用、冷却或网关运行态避让账户；动作逐个复用单账户恢复语义，跳过待检查、停用、到期、授权失效、授权暂停或无权恢复的账户。授权实例恢复只清理被授权用户自己的实例运行态，不修改授权方原账户。

批量工具栏另提供独立“批量编辑”，只处理至少 2 个同一作用域内可编辑的自有物理账户。请求使用显式字段覆盖白名单和 `expectedVersions` 乐观锁，在一个事务内全量校验、全成全败；名称、分组、供应商、协议族、凭据、Base URL、状态、健康事实和运行态均不可批量修改，授权实例不可进入。模型区只在全部目标具有相同 `providerCode + protocolFamily` 时开放；端点形态由 registry 自动派生，批量编辑不接受 `supportedEndpointModes`。

自有账户测试入口不因停用状态隐藏；只要账户仍绑定分组且凭据可读取，待检查、停用、异常、限流、临时不可调用或不可调度账户都可以固定测试当前账号。测试结果只作为诊断，无论成功或失败都不会恢复、降级或改写任何账户、授权实例、健康或调度状态。授权账户测试还必须满足授权可用、额度未耗尽、已绑定当前用户分组、账户未到期；授权用户只看到脱敏结果，完整诊断仅对所有者或管理员开放。

新增 / 编辑表单测试默认使用当前表单 `healthCheckModel`，候选取「目录可测模型 ∪ 表单 exact 支持项」（含目录外自定义模型），可在弹窗内自由切换且不回写表单；列表测试在模型下拉首次展开时请求候选，并在返回 `{ id, name, testEndpointModes }` 前禁用提交。用户可临时选择账户供应商、协议族和所有者作用域可见的其他启用模型，不受 `supportedModels` 调度过滤限制。文本模型按协议生成形态测试。OpenAI API Key 纯图片模型的人工测试通过一次 `/v1/images/generations` 请求验证精确图片协议；后台激活、周期健康、冷却复测和事前确认通过 `GET /v1/models` 确认目录精确包含检查模型，不产生图片费用。测试弹窗展示异步任务状态、排队等待、诊断过程、成败、返回内容和总耗时；测试固定命中当前账号，并只等待诊断结果、使用记录和审计落地。

OpenAI 图像账户的当前检查边界：自动激活、健康和恢复与人工测试都走实际 `Images API` 请求形态和协议成功证据，不再调用上游模型目录。上游 `/models` 未开放或返回 `404` 不影响已配置完整模型的账户使用；模型目录受控转发只由用户手动刷新触发。

每次单账户测试使用独立 `testSessionId`，账户 A 的任务不能阻止账户 B 启动，停止操作只取消当前会话；项目不提供多账户批量测试或用户级全局测试锁。人工测试不得写入、确认或清理生产上游桶、客户端 IP 熔断、客户端 IP / Codex turn 账号回避或会话亲和。真实网关流量和各类后台系统检查继续独占生产运行态副作用。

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
