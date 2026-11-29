# 官方可落地 OAuth 账户接入设计

> 状态：已落地。OpenAI 管理式 OAuth 与 Gemini / Anthropic / Grok OAuth 均由 Go 承接：`backend-go/projects/gateway/internal/oauthmgmt`（授权、换码、刷新、SSO device flow）与 `backend-go/projects/jobs/internal/oauthrefresh`（保活刷新）；Anthropic 托管接入细则见 [Anthropic官方OAuth托管接入设计](Anthropic官方OAuth托管接入设计.md)。本文保留跨供应商统一建模、能力矩阵与刷新策略契约；文中 Node 时代措辞已按 Go 现行口径修订。
>
> 本文撰写于 Node 后端时代（Node 已于 2026-09-05 归档清零，现行后端为 Go 三项目 `backend-go/projects/{gateway,jobs,maintenance}`）。目标是在 `juhe-ai` 内独立支持已验证、可长期维护的 OAuth 账户接入，不复制第三方订阅代理内核。

## 背景

当前仓库已经有管理式 OAuth 能力，但不同供应商的账户类型、授权客户端和上游 runtime 并不相同：

- OpenAI 属于项目内可管理的授权 / 刷新链路。
- Gemini 使用 `google_oauth`，支持 `code_assist`、`google_one`、`ai_studio` 三种托管授权模式；前两者使用 Code Assist runtime，后者使用 Gemini Developer API。
- Anthropic 当前已独立落地两类能力：
  - 用户已持有官方 OAuth / Claude Code 体系产生的 Bearer token，可直接导入账户；
  - 项目内发起 Anthropic 官方 OAuth / PKCE 浏览器换码，并支持 Refresh Token 创建与重新授权。
  仍不复用第三方 client identity，也不接入订阅代理语义。
- xAI / Grok 使用 `oauth`，支持 xAI PKCE 授权、Refresh Token、直接 Access Token，以及 Grok Web SSO Cookie 通过 device flow 转换成可刷新的 OAuth 凭据；Grok OAuth 运行时只承接 Responses。

这些已可落地的语义已统一进现有账户模型、网关鉴权、前端账户表单和测试链路（实现落点见“后端设计”），而不是把 CLIProxyAPI、sub2api_source 或其他项目里的私有订阅代理整体移植进来。

## 目标

- 统一 `oauth` 账户在不同供应商下的能力矩阵和校验边界。
- 保留 OpenAI 现有管理式 OAuth。
- 补齐 Gemini 三种托管 OAuth 模式和 Code Assist runtime。
- 新增 Anthropic Bearer Token 型 OAuth 账户。
- 补齐 Grok OAuth、请求前刷新和 SSO device flow。
- 让账户页、账户测试、网关转发、endpoint modes 和长期文档都与真实供应商语义一致。

## 范围边界

### 本次包含

- OpenAI 管理式 OAuth 账户维持现有创建 / 刷新链路。
- Gemini Google OAuth 支持站内 PKCE、Refresh Token 与 Access Token 创建，按 `oauth_type` 选择 AI Studio 或 Code Assist runtime。
- Anthropic `oauth` 账户新增直接录入 `access_token` 的独立部署能力。
- Grok `oauth` 支持授权回调、Refresh Token、Access Token 和 SSO Cookie 批量转换，固定 Responses-only。
- 前后端统一按供应商 / 协议档案决定 OAuth 行为，而不是把 `oauth` 全局等同于 OpenAI。

### 本次不包含

- Claude.ai / Claude Code 订阅代理、固定第三方 client ID、client secret、cookie/sessionKey 链路。
- TLS 指纹伪装、bot detection 绕行、浏览器劫持、CLI 签名模拟。
- 新增依赖外部 sidecar 的运行时认证内核。
- Vertex AI、Google Workspace 管理授权、Google ADC / Service Account JWT。
- Grok OAuth / SSO device flow 之外的 X 会话代理、浏览器自动化和任意 Cookie 长期网关认证。
- Antigravity、Kimi 等尚未建立 Go driver 与凭据闭环的私有 OAuth 链路。

## 供应商 OAuth 矩阵

| 供应商 | 账户语义 | 项目内创建方式 | 必要凭据 | 上游认证方式 | 刷新策略 |
| --- | --- | --- | --- | --- | --- |
| OpenAI / GPT | 官方管理式 OAuth | 项目内发起授权 | `access_token`、`refresh_token` | `Authorization: Bearer` | 继续走现有刷新链路 |
| Gemini | 三模式托管 Google OAuth | 站内 PKCE、Refresh Token 或 Access Token | token、`oauth_type`、模式 client、project / tier | AI Studio Bearer；Code Assist Bearer + request wrapper | 按模式 client 刷新 |
| Anthropic | 官方托管 OAuth + Bearer Token 导入 | 站内授权或直接录入凭据 | `access_token` / `refresh_token` | `Authorization: Bearer` | 支持 Refresh Token 创建、刷新与重新授权 |
| xAI / Grok | 官方 CLI OAuth + SSO device flow | PKCE、Refresh Token、Access Token 或 SSO Cookie | `access_token`、`refresh_token` 及公开 claims | `Authorization: Bearer` + Grok CLI headers | 请求前单飞刷新 |

Anthropic 这里的 “OAuth” 现在同时覆盖两种入口：

- 官方 OAuth / PKCE 浏览器授权后由项目内换码创建；
- 官方 OAuth / Claude Code 体系产出的 Bearer token 直接导入。

Gemini 的 “Google OAuth” 必须继续区分三种模式：

- `code_assist`：内置 Gemini CLI client，使用 `cloudcode-pa.googleapis.com`，Project 必填（可由探测链自动取得，见下）。
- `google_one`：内置 Gemini CLI client，使用 Code Assist runtime，并增加 Drive metadata scope 识别订阅档位。
- `ai_studio`：自定义 Google OAuth client，使用 `generativelanguage.googleapis.com`。
- code_assist / google_one 建号（`create-from-code` / `create-from-refresh-token`）的 Project 来源：用户显式提交 projectId 优先（不探测，现状不变）；凭据未携带 projectId 时，换发成功后对 cloudcode-pa 执行一次 `loadCodeAssist` →（无 project 时）`onboardUser` 探测链，探测到的 cloudaicompanionProject 与档位（paidTier 优先于 currentTier）经 `canonicalGeminiTierID` 归一后写入凭据；探测 / onboarding 失败时，建号请求显式提交过 tierId（归一非空）则按现状继续建号并落日志，否则建户返回 400 并提示手填 projectId，不静默产出不可用账户。`ai_studio` 不参与该探测；重新授权、keepalive 回填与模型检测探针侧的 project / tier 探测均不在范围。

## 统一建模

### 账户类型

- OpenAI、Anthropic、Grok 复用 `accounts.account_type = 'oauth'`；Gemini 保持 `accounts.account_type = 'google_oauth'`（revision 38 起物理列由 `type` 更名 `account_type`）。
- 具体是管理式还是导入型，由 `provider_protocol_profile_id` 和供应商能力矩阵决定。
- `oauth` 不再隐含“必然是 OpenAI Responses/Chat 兼容账户”。

### 凭据模型

- OpenAI：继续允许现有 refresh token 生命周期。
- Gemini：保存 token、模式 client、`oauth_type`、project、tier、base URL；Google One 可附带 Drive 配额快照。
- Anthropic：最小必填为 `access_token`；允许预留 `refresh_token` 字段，但导入型运行时只消费 `access_token`（托管型有 refresh 刷新链路，口径见 [Anthropic官方OAuth托管接入设计](Anthropic官方OAuth托管接入设计.md)）。
- Grok：保存 access / refresh / ID token、client、scope、到期时间及可取得的用户、团队和订阅 claims；SSO Cookie 不落入账户凭据。

### endpoint modes

- endpoint modes 由供应商协议档案决定。
- OpenAI OAuth 继续对应 Responses / Chat 能力。
- Gemini AI Studio 按 native 档案能力；Code Assist / Google One 只对应 `generate_content_json`、`generate_content_sse`。
- Anthropic OAuth 对应 `messages_json`、`messages_sse`、`message_token_counting`。
- Grok OAuth 只对应 `responses_json`、`responses_sse`；xAI API Key 仍可按档案使用 Chat / Responses。
- 不再把所有 `oauth` 账户统一压成 OpenAI Responses 能力集合。

## 后端设计

实现落点（Go）：管理面授权、换码、刷新与 SSO device flow 位于 `backend-go/projects/gateway/internal/oauthmgmt`（按供应商拆分为 `openai.go`、`gemini.go`、`anthropic.go`、`grok.go`、`groksso.go` 等，路由见 `routes.go`）；后台保活刷新位于 `backend-go/projects/jobs/internal/oauthrefresh/keepalive.go`，Anthropic / Gemini 提前量为 60 秒、Grok 为 5 分钟，单批默认 20 个账户。网关请求面对 chat 域 `oauth` / `google_oauth` 账户的完整上游 `401` 提供兜底刷新：未命中账户级 `error_handling_rules` 的 `401` 规则时按账户单飞就地刷新一次并用新凭据同账户重试（刷新后的重新水合按账户实际绑定组直读候选——超级分组路由下窗口组是超级分组本身、账户绑定行在成员分组，水合同样生效，不落组过滤空集），上游换发失败（含 `invalid_grant`）记 5 分钟不再自动刷新并回落既有 `SkipAccount` 换账户行为（本地错误仅本次跳过），触发条件、节流与状态边界以 [AI账户错误语义与状态变更边界](AI账户错误语义与状态变更边界.md) 为权威。anthropic / gemini / grok 三族 keepalive 失败已接入与 OpenAI 族同口径的账户级 failurestate 记账：本地可验证失败与上游失败均记 300s 退避（批内读退避失败保守跳过本轮），本地可验证失败累计 3 次且账户 active 时写 `oauth_token_refresh_local_configuration_invalid` 并停止该账户自动刷新，上游失败永不写账户终态，刷新成功清账并恢复 `error` / 管理码账户；三族 Redis key 使用独立前缀，OpenAI 既有 key 不变。

刷新互斥与凭据版本（2026-11-06，[网关与 jobs 跨进程共享状态改造计划](../plans/计划-20261106T024618000Z-网关与jobs跨进程共享状态改造.md) Tier 1）：gateway 手动刷新 / 上游 401 自动刷新与 jobs 定时 refresh / keepalive 通过共享 Redis 账户锁互斥——`juhe-ai:{<namespace>:oauth}:lock:oauth-refresh:<account_id>`，`SET NX PX 60s`、随机 token、compare-delete 释放；锁被占用时 gateway 自动刷新本轮跳过（不进入 5 分钟上游失败静默）、管理面手动刷新返回 409、jobs 批量计入 `SkippedLocked`；锁后端不可用时回退 PG `config_revision` CAS（jobs 另有进程内锁；告警后继续，不阻断刷新）。凭据事务提交成功后双方把 `juhe-ai:{<namespace>:oauth}:version:account-credentials:<account_id>` 单调推进到该次提交的 `config_revision`（`SET max`，30 天 TTL，只在 PG 提交后写）；gateway runtime 缓存与 accounts 缓存条目记录版本快照，命中时批量比较（50ms 预算），变化则同步重载（runtime 复用既有单飞），版本读失败/重载失败按既有 60s revalidate 窗口回退；装载时若快照版本领先于数据行 `config_revision`（读数据早于最近提交）：accounts 路径重读一次，runtime 路径直接丢弃版本快照；仍未收敛时退回 60s 窗口（不永久禁用缓存）。共享缓存模式（`cacheDriver=redis`）下 accounts 缓存恒禁用、不读版本键，但 runtime 缓存仍启用，主 `/v1` 路径由 runtime 版本比较覆盖。`reauthorize-from-code` / `reauthorize-from-refresh-token` 使用调用方提交的授权材料，不参与该刷新锁；与并发刷新的冲突由 `config_revision` CAS 收敛。Redis 只存锁 token 与整型版本，不写 access/refresh token；PG 仍是唯一凭据事实源。

刷新失败退避共享（2026-11-06，S13）：jobs 的 OAuth 刷新失败状态按族分键——OpenAI 刷新族 `openai-oauth-refresh-failure`，anthropic/gemini/xai keepalive 族 `oauth-keepalive-failure`，均带 `<namespace>:oauth` hash tag 与 `base64url(sha256(account_id))` 后缀，是刷新退避的唯一账本。gateway 401 自动刷新在换发 token 前按账户 vendor 选择对应族读取同一键，`configRevision` 与当前账户一致且 `backoffUntil` 未过期时直接跳过本轮（不调 token 端点）。gateway 只读，不写 jobs 的计数/退避账本；读取失败按分钟级告警回退既有进程内节流（成功 60s / 上游失败 5min），不阻断刷新。键形状、JSON 与 revision 守卫固化在 `backend-go/shared/platform/oauthfailure`，jobs `RedisFailureStateStore` 与 gateway 适配器共用，避免两侧键/字段漂移。

以下小节保留设计契约。

### 存储与默认档案

- 在供应商协议档案中声明哪些 profile 支持 `oauth`。
- Anthropic 官方档案开放 `api_key` 与 `oauth` 两种账户类型。
- Gemini native 档案开放 `api_key` 与 `google_oauth`；xAI 档案开放 `api_key` 与 `oauth`。

### 凭据归一化与校验

- `oauth` 凭据归一化改为按 profile 做最小必填校验。
- Anthropic OAuth 缺少 `access_token` 时直接拒绝保存或测试。
- Gemini code_assist / google_one 建号缺省 projectId 时先走 `loadCodeAssist` / `onboardUser` 探测链自动开通（口径见「供应商 OAuth 矩阵」），探测 / onboarding 失败时，建号请求显式提交过 tierId（归一非空）则按现状继续建号并落日志，否则拒绝创建并提示手填 projectId，不静默产出不可用账户；用户显式提交 projectId 时维持直接校验、不探测。Grok OAuth 缺少 `access_token` 时拒绝派发。
- 不能沿用“有 refresh token 即视为可用 OAuth”这类 OpenAI 假设。

### 网关鉴权

- 上游认证头由供应商驱动决定。
- OpenAI、Gemini、Anthropic、Grok 都可能使用 Bearer token，但 endpoint mode、协议路径、请求包装、headers 和失败语义保持各自独立。
- Anthropic 驱动与路由辅助逻辑必须允许 `oauth` 账户参与候选和转发。
- Gemini driver 按 `oauth_type` 分流 AI Studio / Code Assist；xAI driver 让 Grok OAuth 只参与 Responses 候选。

### 账户测试与运行时

- 账户测试取密逻辑按供应商区分。
- 四个供应商都通过各自独立路由执行刷新和重新授权，不能互相复用 client identity 或 token endpoint。
- Anthropic 托管 OAuth 支持项目内换码、Refresh Token 创建、手动刷新和重新授权；直接导入型 Bearer Token 继续走“直接验证 access token 是否可调用”的路径。
- Gemini Code Assist / Google One 请求前使用保存的 client 刷新并调用 Cloud Code wrapper；AI Studio 继续调用 Developer API。
- Grok SSO 批量转换最多 3 路并发、逐项返回成功 / 失败；`credentialsPatch` 与 create-from-* 臂同语义应用（patch 优先合并进 token 构造凭据，DD2-D1 补齐此前静默丢弃的缺口）；成功后只使用标准 OAuth 凭据运行。

## 前端设计

### 能力矩阵

- UI 区分“支持 OAuth 账户类型”和“支持管理式 OAuth 授权按钮”两个概念。
- OpenAI：支持管理式授权按钮。
- Gemini：支持三模式选择、capabilities、授权回调、Refresh Token 和 Access Token，默认模式为 Code Assist。
- Anthropic：支持 OAuth 账户类型，同时支持托管授权按钮、Refresh Token 和直接录入凭据。
- Grok：支持授权回调、Refresh Token、Access Token 和 SSO Cookie 批量导入。

### 表单交互

- 新建 Anthropic / Gemini / Grok OAuth 账户时按供应商能力展示授权回调 URL、Refresh Token、Access Token；Grok 额外展示 SSO Cookie，Gemini 额外展示模式、Project、Tier 和 AI Studio client 字段。
- OpenAI 保持现有授权按钮与回填逻辑。
- endpoint modes、文案说明、可选协议能力说明都按供应商 profile 切换。
- chat 域托管 OAuth（`oauth` / `google_oauth`）建号创建态不收集支持模型与检查模型（直接 Token 录入形态除外，仍显式选择），由后端派生；经托管路由（手动授权 / Refresh Token）创建成功后弹窗直接切换为该账户编辑模式。口径权威出处：[样式规范 §8.1](../architecture/frontend/样式规范.md) 与 [AI账户检查模型与人工测试设计](AI账户检查模型与人工测试设计.md)。

### 编辑与维护

- Anthropic OAuth 暴露独立的“刷新令牌”和“重新授权”操作，但语义绑定到 Anthropic 路由而不是复用 OpenAI 文案。
- Gemini / Grok 同样调用各自路由；重新授权保留账户名称、分组、代理、并发和自定义 Base URL。
- OAuth 建号支持 `proxyPoolId`（代理池设计 §6.1/§8.3）：建号前用池做一次临时成员分配（不落租约），token 交换固定使用该成员；账户落库时重新校验成员仍可分配并把同一成员固化为租约（reason=`initial`），校验失败明确失败、不静默换出口或直连。重新授权/轮换/自动刷新/jobs 保活使用账户已固化租约成员；租约不可用时失败，不在 token 刷新中途换 IP。
- 编辑时仍允许直接替换 access token；若仅替换裸 access token，继续通过编辑保存而不是“重新授权”接口。

## 测试策略

### 自动化回归

- 后端按 Go 三项目验收入口执行 `go build ./...` 与 `go test ./...`（`backend-go/projects/{gateway,jobs,maintenance}`，见 [Go三项目架构基线](../architecture/Go三项目架构基线.md)；原 Node 后端 typecheck 与 pnpm 回归清单已随 Node 后端归档）
- 前端 typecheck 与回归按前端现行测试入口执行（见 `docs/develop/README.md`）
- 账户能力 / endpoint mode 纯函数回归
- Anthropic 网关 mock 回归
- Gemini OAuth 协议契约、Code Assist runtime 与 token refresh 回归
- Grok OAuth 协议契约、Responses-only、请求前刷新与 SSO device flow 回归
- 凭据归一化与账户测试相关回归

### 真实联调

- PostgreSQL / Redis 使用测试环境 `192.168.1.203`
- 真实模型密钥按需从 `.local/project-resources/` 引用的外部文件读取
- 不在仓库保存真实 OAuth token

## 风险与注意事项

- `oauth` 是账户类型，不是供应商协议；任何“按类型推断供应商能力”的旧逻辑都要收口。
- Gemini 的 `google_oauth` 也不能只按账户类型推断 runtime，必须读取 `oauth_type`。
- Anthropic 当前既支持项目内托管的官方 OAuth 浏览器授权，也支持 token 导入型 OAuth。
- 后续若要新增其他供应商 OAuth，必须先补充独立的供应商矩阵、凭据语义、刷新方式和真实 E2E 证据。

## 关联文档

- [供应商订阅认证接入安全设计](供应商订阅认证接入安全设计.md)
- [Anthropic官方OAuth托管接入设计](Anthropic官方OAuth托管接入设计.md)
- [OpenAI 账号接入](OpenAI账号接入.md)
- [Gemini 账号接入](Gemini账号接入.md)
- [Anthropic 账号接入](Anthropic账号接入.md)
- [xAI / Grok 账号接入](xAI账号接入.md)
- PLAN-20260727T174540632Z Gemini 与 Grok OAuth 完整补全（已清理，git 历史可溯）
- [PLAN-20260722T145435019Z 供应商订阅认证安全扩展](../plans/计划-20260722T145435019Z-供应商订阅认证安全扩展.md)
- PLAN-20260722T155636479Z CLIProxyAPI 本地 Sidecar 接入（已清理，git 历史可溯）
