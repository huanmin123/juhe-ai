# AI 账户上游余额查询设计

> **历史截面提示。** 本文部分章节撰写于 Node 过渡期，涉及 ops-worker 承载余额刷新 / 快照探测的叙述为历史截面（Node 已于 2026-09-05 归档清零，现行后端为 Go 三项目 `backend-go/projects/{gateway,jobs,maintenance}`，见 `docs/architecture/架构总览.md` 终局声明），不构成当前实现或操作授权。

> 状态：既有核心实现完成；2026-07-16 完成余额查询身份比较、缺失快照自愈和列表最终状态收敛；2026-07-24 完成 MetaAPI 与 One API 系源码审计，并实现 API Key 专属 OpenAI 兼容账单自动适配，待真实上游验证。
>
> 需求来源：Codex 会话 `019f50a8-4d4a-73c1-8506-0dca19b9a684`。

## 1. 目标

为 API Key 类型 AI 账户查询上游中转当前可用余额，并在“我的 AI 账户”列表的“用量（日）”单元格中展示。余额查询是辅助能力，不参与本地用量统计、额度判断、账户状态、健康检查或网关调度。用户可以主动开启；新建账户未主动开启时，系统在首次健康检查成功后异步探测一次，确认支持才自动开启。

首期保持轻量：

- 支持 Sub2API、New API、LiteLLM、通用 `/user/balance` 和受限自定义接口。
- 默认每 5 分钟刷新，可配置 1 至 10 分钟。
- 只保存当前查询结果，不保存余额历史，不做余额告警。
- 新账户只做一次内置适配器自动探测；不做管理员模板、脚本解析或任意 HTTP 请求配置。
- OAuth 账户及其订阅额度刷新已于 2026-11-30 全量退场；余额查询只面向 API Key 账户，按账户唯一 Key 查询（账户内多 Key 逐 Key 查询与全池合计已于 2026-12-10 随多 key 退役删除，见 [AI账户多key退役与批量多账户创建设计](AI账户多key退役与批量多账户创建设计.md)）。

当前生产运行时由 Go jobs J2 承载周期刷新与手动刷新；Node 时期「多 Key 逐 Key 查询、安全合计与 Node/Go 门禁」为历史截面（Node 已于 2026-09-05 归档，多 Key 已于 2026-12-10 退役），不构成现行契约。

## 2. 页面口径

### 2.1 列表展示

余额显示在 `AccountUsageCell` 的本地日用量下方：

```text
剩余：$7.31  ⟳
```

账户级共享额度显示 `共享余额：$890.17`；口径未知时不显示伪造总额，改显示诊断状态（原「多 Key 合计 / 逐 Key 明细」展示已随 2026-12-10 多 key 退役删除）。

- 刷新入口使用 `ReloadOutlined` 图标，不显示边框、背景或“刷新”文字。
- 图标悬浮提示“刷新余额”，查询期间旋转。
- 功能未开启时不显示余额行。
- 账户不可调用时保留当前结果，后台延后自动刷新；物理账户所有者仍可人工刷新，授权实例继续禁止。

列表只展示最终结果：

| 状态 | 展示 | 说明 |
| --- | --- | --- |
| `pending` | 仅展示人工刷新入口 | 已开启但尚无最终结果 |
| `refreshing` | 仅展示人工刷新入口 | 已有成功余额时继续展示旧余额 |
| `fresh` | `剩余：$7.31` | 当前查询成功 |
| `unlimited` | `剩余：不限额` | 上游明确报告无限额度 |
| `unsupported` | `余额查询失败` | 按用户周期继续查询，悬浮显示原因 |
| `failed` | `余额查询失败` | 当前查询失败，悬浮显示本次错误 |

`fresh` 金额允许为零或负数。零表示额度或钱包恰好耗尽；负数表示上游已允许透支，展示为 `-$0.25`，不得归零、截断或误报为查询失败。只有 Sub2API 明确的订阅哨兵值 `-1` 才表示 `unlimited`，钱包、预算和配额的其他负值仍是实际余额。

第 3 次连续临时失败后不展示最后一次成功金额，只保留失败状态与错误摘要；前两次临时失败保留已有成功结果。确定性不支持只进入 `unsupported` 诊断状态，不取消用户配置的周期。下一次成功后恢复金额并清零失败序列。

完整账户表单提交余额字段时，后台必须比较规范化后的余额查询身份，不能按字段是否出现判断变更。身份仅包含启用状态、规范化余额配置、供应商、协议族、有效 API Key 指纹、规范化 Base URL 与代理目标身份（代理池 `proxyPoolId` + 当前有效租约成员档案 ID；无绑定直连时两段为空）。Base URL 比较忽略 query、hash 和尾斜杠，但保留路径。名称、状态、并发、备注和模型等无关字段不重置刷新代次，也不清理余额快照。

### 2.2 编辑配置

AI 账户新增/编辑弹窗增加“余额查询”开关，交互与时间计划一致：关闭时隐藏详细配置，开启时显示：

- 查询类型只展示“内置适配”和“自定义接口”。内置适配由系统维护具体中转规则和最近成功偏好，不要求用户识别中转项目。
- 刷新间隔：整数分钟，默认 5，范围 1 至 10。
- 自定义类型额外显示查询路径、认证方式、余额字段路径、可选总额/已用字段路径和换算除数。
- 配置区提供“测试查询”按钮，非持久化说明只放在标题帮助提示中。测试结果不在表单内保留，通过页面顶部消息显示成功金额或失败原因。

只有 API Key 账户、凭据含有效 Key、非授权实例账户可以开启；后端按账户唯一 Key 执行同一校验，不能依赖前端隐藏或关闭开关。

## 3. 数据契约

### 3.1 账户配置

配置属于物理 AI 账户，直接进入 `accounts` 当前 schema：

| 字段 | 类型 | 默认值 | 用途 |
| --- | --- | --- | --- |
| `balance_query_enabled` | INTEGER / boolean | `false` | 是否启用；供到期任务索引筛选 |
| `balance_query_config_json` | TEXT / JSON | `{}` | 适配器、刷新间隔和自定义规则 |
| `balance_query_next_refresh_at` | TEXT / timestamptz NULL | `NULL` | 已开启余额的自动刷新到期时间，或首次成功健康检查后未配置余额的自动探测意图；业务库中的唯一调度事实 |

```ts
type AccountBalanceBuiltinAdapter =
  | 'sub2api'
  | 'newapi'
  | 'openai_billing'
  | 'litellm'
  | 'user_balance'

type AccountBalanceAdapter =
  | 'builtin'
  | 'custom'

interface AccountBalanceQueryConfig {
  adapter: AccountBalanceAdapter
  intervalMinutes: number
  preferredBuiltinAdapter?: AccountBalanceBuiltinAdapter
  custom?: {
    path: string
    auth: 'bearer' | 'x-api-key' | 'x-goog-api-key' | 'none'
    remainingPointer?: string
    totalPointer?: string
    usedPointer?: string
    divisor: number
  }
}
```

规则：

- 关闭功能时 `balance_query_enabled=false`，配置可保留，重新开启时恢复表单。
- 开启或修改适配器时把 `balance_query_next_refresh_at` 设为当前时间；关闭时清空。
- `balance_query_enabled=false && balance_query_config_json='{}'` 时，非空的 `balance_query_next_refresh_at` 只表示首次自动探测尚未完成，不表示已开启周期余额刷新；该记录只能由首次健康检查成功创建，或由探测自身按条件延后 / 清除。
- 凭据必须含有效 API Key；多 Key 自动关闭余额查询的旧规则已随多 key 退役失去对象（账户恒单 Key）。
- API Key、Base URL、代理池绑定/有效租约成员或配置变化时刷新代次立即失效，旧查询不能写回新凭据。
- `intervalMinutes` 必须为 1 至 10 的整数。
- `adapter=builtin` 时可保存系统最近一次严格查询成功的 `preferredBuiltinAdapter`；该字段不在前端显示，也不能由普通表单任意填写。
- `adapter=custom` 时不允许保存 `preferredBuiltinAdapter`。
- 自定义配置必须提供 `remainingPointer`，或同时提供 `totalPointer` 与 `usedPointer`。
- `divisor` 必须为有限正数，默认 `1`。
- 不在配置中保存第二套密钥、任意 Header、请求体或脚本。

### 3.2 当前快照

复用 `account_usage_snapshots`，新增 `kind='relay_balance'`。主键继续是 `(system_account_id, account_id, kind)`，每个物理账户只保留一行。

```ts
interface RelayBalanceSnapshot {
  status: 'pending' | 'refreshing' | 'fresh' | 'unlimited' | 'unsupported' | 'failed'
  remainingUsd?: string
  rawRemaining?: string
  rawUnit?: 'usd' | 'cny' | 'quota'
  basis?: 'api_key_quota' | 'subscription' | 'wallet' | 'key_budget'
  scope?: 'key' | 'account' | 'unknown'
  aggregation?: 'sum' | 'shared' | 'unknown'
}
```

> 原契约中的 `keyCount` / `queriedKeyCount` / `keyBalances`（逐 Key 明细）三字段已随 2026-12-10 多 key 退役删除，存量字段不再写入。

- 金额使用 decimal string，禁止用浮点数作为持久化事实。
- `refresh_status` 与 `snapshot_json.status` 使用同一状态值。
- `last_attempt_at` 记录本次尝试，成功时写 `last_success_at`。
- `next_refresh_after` 只用于向前端展示下次刷新时间，不参与 worker 候选查询；调度事实固定读取账户表的 `balance_query_next_refresh_at`。
- `last_error_message` 只保存适合展示的错误摘要，不保存响应正文或密钥。
- `failed` 时 `snapshot_json` 不得保留 `remainingUsd`、`rawRemaining` 或旧成功金额。
- 快照与当前配置代次整批替换，禁止混代拼接（原逐 Key 明细 `keyBalances` 的剥离与明细接口规则随多 key 退役删除）。

### 3.3 索引

账户表增加启用账户候选索引：

```sql
CREATE INDEX idx_accounts_balance_query_due
ON accounts(balance_query_next_refresh_at, id)
WHERE status = 'active'
  AND balance_query_enabled = 1
  AND deleted_at IS NULL
  AND authorization_instance_authorization_id IS NULL;
```

业务库和统计库相互独立，禁止跨库 JOIN 判断到期。worker 直接按上述账户索引读取 `balance_query_next_refresh_at <= now` 的候选；列表展示再按当前页账户 ID 批量读取统计快照。候选扫描使用统一稳定排序：`balance_query_next_refresh_at ASC, id ASC`（历史双方言时期表述为 SQLite 与 PostgreSQL 同一排序，现行为 PostgreSQL 单形态），单轮固定上限，禁止无界扫描。

### 3.4 凭据状态收敛

> 本节原为「多 Key 状态收敛」（逐 Key 有界并发 + 全池精确合计），已随 2026-12-10 多 key 退役改写为单 Key 口径；多 Key 机制历史契约见 [AI账户多key退役与批量多账户创建设计](AI账户多key退役与批量多账户创建设计.md)。

账户凭据恒为单 Key，余额查询按该唯一 Key 执行。创建和更新账户时按以下顺序收敛状态：

1. 先完成凭据归一、空值清理和有效 Key 校验（去空白、非空）。
2. 按账户唯一 Key 执行单 Key 查询；`scope=key` / `scope=account` 按快照口径展示，`unknown` 不伪造总额。
3. 查询失败按余额诊断落快照，进入第 8 节临时失败三振序列，不改变账户状态或用户开关。
4. 查询期间账户配置或凭据变化时，复用配置版本与条件写保护丢弃旧结果；旧请求不能重新写回快照、下次刷新时间或启用状态。

后端最终状态是唯一事实来源。普通编辑、管理端编辑、直接管理 API 和导入创建都必须遵守同一规则，不能只修一个页面入口。

## 4. 适配器

适配器接口保持最小：

```ts
interface AccountBalanceAdapterDriver {
  query(context: AccountBalanceQueryContext): Promise<AccountBalanceQueryResult>
}
```

通用请求约束：

- 使用物理账户现有 Base URL、当前单一 API Key 和有效代理目标：无绑定 = 直连；绑定 `proxyPoolId` 时（代理池设计 §10.3），手动查询、首次自动探测、上线全量扫描和周期刷新都必须使用共享解析器读取当前固化租约成员并以其 URL 出站；无有效租约、池停用或成员不可分配时该账户查询失败并记录原因，不直连、不使用旧成员结果写回。余额输入身份摘要 v3 包含 `proxyPoolId` + 有效成员档案 ID，租约迁移视为不同输入并重置刷新代次；授权实例按 source 池/租约键解析。账户仅支持绑池或空，直接代理旧分支已清理。
- 仅发送 `GET`，一次内置适配识别共享最长 15 秒总 deadline，禁止重定向，响应体上限 256 KiB；不能把每个候选适配器各自放大为 15 秒。
- 15 秒是手动刷新、草稿测试、首次自动探测、上线扫描和周期刷新共用的单账户总预算，不新增用户配置项；后台刷新仍保持单轮最多 100 个、并发 4、同账户 30 秒租约，避免慢上游把任务放大为无界等待。
- 自定义路径必须是以 `/` 开头的相对路径；解析后必须与账户 Base URL 同源。
- 只解析 JSON；状态码、鉴权失败、超时、超限和字段错误映射为中文错误摘要。
- 外部查询失败不修改账户状态、最近错误、冷却或网关调度事实；仅允许按本设计更新余额快照和余额自身的下次刷新时间。
- 口径未知（scope 不可判）是余额诊断，不改变账户状态或用户开关。

首批内置规则：

| 适配器 | 路径 | 归一化 |
| --- | --- | --- |
| `sub2api` | `GET /v1/usage` | Key 独立额度优先，其次订阅最紧窗口，最后钱包；上游 USD 直接使用 |
| `newapi` | `GET /api/usage/token/`，必要时 `GET /api/status` | `total_available / quota_per_unit` 转 USD；`unlimited_quota=true` 只表示令牌层不限额，不代表账户无限余额，按 `unsupported` 继续回退 |
| `openai_billing` | `GET /api/status`、`GET /dashboard/billing/subscription`、`GET /dashboard/billing/usage` | 严格匹配 `billing_subscription` 和 `list`；余额为 `hard_limit_usd - total_usage / 100`。用于 One API、New API、OneHub、DoneHub、Veloera 的 API Key 账单路由；仅限上游允许耗尽 Key 进入该路由的部署。|
| `litellm` | `GET /key/info` | 有 `max_budget` 时返回 `max_budget - spend`，否则 `unsupported` |
| `user_balance` | `GET /user/balance` | 读取顶层 `balance`，按 USD 钱包余额归一化；与 CC Switch 通用模板一致 |
| `custom` | 用户配置的同源相对路径 | JSON Pointer 取余额，或总额减已用，再除以 divisor |

所有余额只能来自上述明确查询接口的响应，不允许根据站点类型、本地 usage、账户额度配置或兼容特征推算。解析器必须以真实响应 fixture 做回归，不根据字段名猜测币种。`openai_billing` 必须先读取 `/api/status`：`quota_display_type=USD` 直接使用，`CNY` 只在存在正数 `usd_exchange_rate` 时换算，旧版 `display_in_currency=false` 才按 `quota_per_unit` 换算；`TOKENS`、`CUSTOM` 或未知单位返回 `unsupported`。其他中转统一使用受限自定义接口。

### 4.1 MetaAPI 适配审计

2026-07-24 按 [cita-777/metapi `41767a6`](https://github.com/cita-777/metapi/tree/41767a65ec8e5470a9a70f4615b47dc24949afff/src/server/services/platforms) 审计其平台适配器。该项目的“账号余额”与本项目的“单 API Key 上游余额”不是同一凭据模型：MetaAPI 的 `balanceService` 在 `credentialMode=apikey` 或没有 `accessToken` 时直接返回缓存并标记 `proxy_only`，不调用任何平台 `getBalance`；有站点 `session/access token` 时才使用管理端接口。因此不能把以下路径加入本项目的内置 API Key 自动探测。

| MetaAPI 平台 | MetaAPI 余额路径 / 凭据 | 结论 |
| --- | --- | --- |
| New API、AnyRouter | `GET /api/user/self`，站点 access token；失败时还会尝试 Cookie、用户 ID 头 | 不接入。当前 `newapi` 已用 API Key 专属 `/api/usage/token/` 与 `/api/status`，管理端登录态不可互换。 |
| One API | MetaAPI 使用 `GET /api/user/self` 的站点 access token；官方源码 `8df4a267` 的 dashboard billing 路由使用 `TokenAuth` | 通过 `openai_billing` 自动适配；不得改用 `/api/user/self`。 |
| New API | MetaAPI 的管理端规则是 `GET /api/user/self`；官方源码 `84a79b680` 另有 API Key dashboard billing 路由 | 保留旧 `newapi` 规则，并可回退到 `openai_billing`。CNY 有明确汇率时换算；Token / Custom 单位不误报美元。 |
| OneHub、DoneHub | MetaAPI 使用站点 access token；源码 `387f8bf16`、`1efabd804` 的 dashboard billing 路由使用 `OpenaiAuth`，最终校验模型 API Key | 通过 `openai_billing` 自动适配；不调用 `/api/user/self`。 |
| Veloera | MetaAPI 使用站点 access token 和用户 ID 头；源码 `6525dfce` 的 dashboard billing 路由使用 `TokenAuth` | 通过 `openai_billing` 自动适配；不调用 `/api/user/self`。 |
| Sub2API | `GET /api/v1/auth/me`，JWT/session | 不接入该规则。本项目已支持 API Key 的 `GET /v1/usage`；钱包返回 `balance` 和负数已兼容。 |
| OpenAI、Claude、Gemini、Gemini CLI、Antigravity、CLIProxyAPI | MetaAPI 实现固定返回零或不查询真实货币余额 | 不接入。不能把占位零写成真实余额。 |

One API、New API、OneHub、DoneHub 和 Veloera 的当前源码将 API Key 不限额编码为固定 `100000000` 占位；适配器把它视作 `unsupported`，不能伪装为真实美元余额或通用不限额。自动探测始终在第一次 `401/403` 停止，防止把同一 API Key 发送给多个不匹配的管理端路径。需要接入仍依赖登录态的规则时，必须另建显式的“上游 session 凭据”账户能力：凭据类型、加密与脱敏、过期/撤销、Cookie 禁止默认回退、用户 ID 头来源、手动选择适配器和独立安全审计都要先设计；不得复用或伪装为 API Key 账户。

上述项目的当前主线源码还有一项上游限制：`TokenAuth` / `OpenaiAuth` 最终调用 `ValidateUserToken`，普通 Key 的 `RemainQuota <= 0` 会在进入 dashboard billing handler 前被拒绝。因此，自动适配只能在上游实际返回 subscription/usage JSON 时展示零或负数；上游只返回 `401/403` 时不能凭状态码猜成 `$0.00`，否则会把负余额、已撤销 Key、IP 限制和代理拦截混为同一结果。若要让耗尽 Key 也可查询，必须由上游把这两个只读账单路由改为专用的 read-only token 验证，或另行提供明确返回余额的 API Key 接口。

内置适配查询顺序固定为：先尝试 `preferredBuiltinAdapter`，再按 `sub2api -> newapi -> openai_billing -> litellm -> user_balance` 补齐尚未尝试的规则。任一规则得到 `fresh` 或真正的账户级 `unlimited` 即成功并条件更新偏好；原偏好失败而其他规则成功时，用新规则替换偏好。全部规则都形成确定性不匹配或只返回 `unsupported` 时返回能力不支持，但仍按账户刷新周期等待下一轮；只要本轮存在临时错误，就进入连续失败并使用同一周期。账户 Base URL、API Key、代理池/有效租约成员或上游实现变化后，下一次查询会自动完成回退和偏好修正。

## 5. 后台刷新

当前生产运行时由 Node `ops-worker` 承接一个简单定时任务，每分钟执行一次：

1. 按索引读取状态可用、启用余额查询、非授权实例、至少一个 API Key 的到期物理账户，worker 单轮总容量为 12 个，其中包含自愈预留名额。
2. 每轮固定为自愈保留 4 个名额，再用剩余容量处理正常到期账户。自愈补充“活动、可调度、已开启但刷新时间为空”的账户，包括历史版本留下的 `unsupported` 停止计划；候选扫描使用进程内游标按有界页轮转（历史双方言时期 SQLite 与 PostgreSQL 各自执行，现行为 PostgreSQL 单形态）。扫描页大于本轮返回容量时，游标只推进到本轮最后一个实际检查或消费的账户，不能跳到尚未消费的页末；只有整页消费完成后才允许页末 wrap。
   周期到期和首次探测分别按刷新时间与账户 ID、恢复按账户 ID 维护三个独立的进程内游标。每次有界读取，坏行同样推进，读至末尾后回绕。只读事务成功提交才更新游标，按 ID 读取不使用或改变游标。
3. 到期账户按 `next_refresh_after ASC, account_id ASC` 稳定排序。
4. 以小并发执行查询；自动和手动查询复用现有 `background_job_leases`，以 `account-balance:<accountId>` 为租约 key、30 秒为租期，保证跨进程同一账户同一时刻只有一个查询。
5. 成功、临时失败、确定性失败和 `unsupported` 都写当前快照并按用户配置周期安排下次刷新；余额结果永远不改变账户状态、可调度性或用户开关。
6. 自动刷新在业务状态活动且可调度的基础上读取运行态，只执行 `normal/degraded` 或无阻断记录的账户；短暂避让、待探针、半开和探针失败只延后本轮，不推进到期时间，恢复后立即补查。运行态存储不可用时按数据库状态 fail-open，避免辅助状态源故障饿死余额任务。
7. `account-balance-refresh` 的调度状态只反映本地系统是否完整执行：完整 HTTP、网络或上游超时、中断（包括已收到响应头及部分响应体后的响应体传输中断）、候选截止、适配器不支持与字段解析不匹配都是账户级余额诊断，快照照常保留，整轮任务记为成功，不产生 `partial`、失败计数或告警。租约占用、运行态延期和配置代次过期同样是可恢复的正常调度结果。只有候选扫描、运行态加载、DB/IPC、快照或延期持久化、租约基础设施、程序异常及调度器自身超时等本地错误才允许冒泡为任务失败。未知程序或依赖异常不是外部余额诊断，必须保留原始错误并冒泡；仅在上游请求或响应体读取的传输边界识别到通用网络请求异常时，才显式封装为临时余额诊断。

账户停用或时间计划当前不可用时不领取。重新启用后，若账户表中的 `balance_query_next_refresh_at` 已到期则下一轮立即刷新。worker 重启不丢任务，因为到期时间持久化在账户表中；快照只记录展示状态与最近结果。

J2 周期推进、首次探测意图推进或清除、探测成功开启查询，均在独立的业务库短事务中先取 `AccountListDirty`（7001001），再按各自原有围栏更新 `accounts`，与健康投影保持同一锁序。触发器仍在同一事务内标脏。事务局部 `lock_timeout=2s` 对序列化锁和后续行锁的每次等待都生效。超时回滚并保留 `55P03` 错误，只有正常执行且围栏未命中才返回零行。周期刷新仍先提交 jobs 库 outcome，再推进业务库到期时间。

go-only 形态下，J2 周期余额刷新（jobs 进程 `shared/platform/accountbalance` 服务）在每轮已结算 outcome 后都把该账户的 `balance_query_next_refresh_at` 推进为下一轮刷新时间，与上文第 5 条“成功、临时失败、确定性失败和 `unsupported` 都写当前快照并按用户配置周期安排下次刷新”一致：成功（`fresh`/`unlimited`）与失败（临时失败、连续失败达到阈值后的 `failed`、`unsupported`）结果均按账户余额配置的刷新周期（缺省 5 分钟）加统一的逐轮随机偏移窗口推进，与 `juhe_jobs.account_balance_snapshots.next_refresh_at` 同源同值，失败账户按配置周期等待下一轮而不是按扫描节奏高频重试；上游未返回（transport 失败转为临时诊断）同样结算为 outcome 并推进，仅本地输入/解密错误未产生 outcome 时不推进。写回以 `config_revision` 加候选冻结时的到期值作 fence（自愈账户到期值为 `NULL`，对应 `IS NULL` fence），fence 未命中（期间被手动刷新或配置修改抢先调度）只跳过本次推进，不算失败。更新该列会命中 `accounts` 上的语句级触发器并置可用性 dirty 标记，这是依赖该列做失效检测的设计内行为。首次自动探测的到期推进仍由自动探测使能链负责，手动刷新的到期调度仍由管理端刷新接口负责，两者不走该推进路径。已知排除类：读侧候选扫描只接受 RFC3339 文本（毫秒截断 UTC），历史使能链在 PG 分支曾以原生时间绑定写入 PG 渲染文本，此类非 RFC3339 存量值会被读侧永久跳过——账户不进入"探针→推进"闭环，需按问题-0196 遗留 #4 做格式核查/回填后方可享受周期推进。

go-only 投影与执行落点（2026-09-27；原「多 Key 执行落点」表述已随 2026-12-10 多 key 退役收口为单 Key）：J2 每轮已结算快照落在 `juhe_jobs.account_balance_snapshots`，由 jobs wired job `account-balance-stats-projection`（每分钟、独立 lane、全量 UPSERT、幂等）投影到 `juhe_stats.account_usage_snapshots`（kind='relay_balance'），列集合与冲突键对齐既有 stats 契约，`configRevision` 取 J2 行 `config_revision` 列——第 6 节"账户列表接口按当前页账户 ID 批量加载 relay_balance 快照"与余额明细接口都以该表为读端；gateway 列表投影在 `ListPage` 水合阶段按页批量读取并按 `BalanceSnapshotMatchesConfiguration`（启用 + 余额输入身份摘要匹配，见下段）决定是否携带 `balanceSnapshot`。2026-10-07 起（BUG-0286）判据改为余额输入身份摘要：J2 执行核（`ExecuteAccountBalanceQuery`，周期/首探/自动探测/手动刷新共用入口）在快照负载落 `inputDigest = BalanceInputDigest(provider_code, credential_fingerprint, balance_query_config_json 列原文, 凭据逻辑身份, proxyPoolID, proxyMemberProfileID)`（v3 六参数，规范串 `"v3"` 加 6 段 `\x1f` 连接后取 sha256 前 8 字节 hex）——凭据逻辑身份 = `CredentialBalanceIdentity`（解密凭据提取 `base_url` 与账户唯一 `api_key`；原 `EffectiveAPIKeys` 有效 Key 全池口径随多 key 退役收口），`proxyPoolID` 取账户自身池绑定（授权实例取 source 池，实例自身池不参与），`proxyMemberProfileID` 取当前 `account_proxy_leases` 有效租约成员（租约键 = source account 或账户自身；无池绑定两段均为空串 = 直连）；gateway 读端对账户当前列值现算同一摘要并要求相等（读端 SELECT 扩 `credentials_encrypted`/`proxy_pool_id` 及 source 池与有效租约成员，bridge 闭包解密后同一函数提取，单行解密失败该账户摘要空串 = 不显示快照并留痕）；投影白名单透传该字段。原「configRevision 相等 + `next_refresh_after` 毫秒相等或双空」判据被替换——config_revision 是全账户级版本，任何编辑（改名/备注/状态等非余额字段）都会推进并打断余额显示直到下一轮刷新，next_refresh 毫秒相等则把每个刷新周期边界的投影滞后（≤1 分钟）变成显示空洞；输入身份判据下非余额相关编辑不再打断显示，换 Key /改 base_url/改适配器配置/换绑代理池/租约迁移成员仍立即失效并在下一轮查询（≤5 分钟）自愈（代理档案行内编辑不失效——账户行与租约成员未动，与原判据覆盖面对称），旧形状快照（无 inputDigest 或旧 v2 等旧算法摘要）按不匹配处理随下一轮写入自愈。运行态围栏类 config_revision 用途（派发 CAS、probe fencing、冷却守卫等）不受影响，owner 视图输出 `balanceQueryEnabled/balanceQueryNextRefreshAt/balanceSnapshot`，授权视图不返回（原 `keyBalances` 逐 Key 明细剥离规则随多 key 退役删除）。单 Key 执行面落地在共享核心 `ExecuteAccountBalanceQuery`，周期刷新、首次探测、手动刷新与草稿测试统一经该入口。

J2 租约互斥模型（2026-11-01 手动刷新互斥粒度下沉）：`juhe_jobs.account_balance_owner_leases` 的 `lease_key` 参数化为两个 key 空间——周期/首探批次仍用全局 `account-balance-owner` 行（单批次 writer：一轮只允许一个执行端持锁扫描，fence 世代防止旧批次写回，语义不变）；手动刷新按账户使用独立租约行 `account-balance-owner-manual:<accountId>`（TTL 与 gateway 进程内装配一致为 1 分钟），不同账户的手动刷新互不阻挡；该下沉需同时满足 manual trigger、装配 `ManualOwnerLeaseKeyPrefix` 且恰单 input（runner `runInputs` 的 key 推导条件），任一不满足即回落全局 key——jobs 侧 `Service` 装配未设 prefix，其已无生产调用方的 manual HTTP 端点恒走全局 key。同账户并发手动刷新（双管理员/双端）由 manual owner 行自身互斥（同 key 竞争 `Acquire`，无同 owner 重入分支），到不了账户租约；`juhe_jobs.account_balance_account_leases` 账户级租约承担的是**跨 key 空间**互斥（手动与周期/首探同时查同一账户）：仅该账户的刷新返回 409（`lease_busy`），其他账户不受影响。账户租约接管收窄为「`lease_until` 过期即接管，`fence_token+1`」，删除原「或原持有者全局 owner 行失效即接管」分支：该分支按硬编码全局 key 查原持有者的 owner 行，而手动持有者的 owner 行在其他 key 空间、在该全局行中恒不存在，分支会放行任何调用者在其最长 15 秒上游探测中途立即抢锁——参数化后删除该分支是跨 key 空间公平竞争的必要条件。接管时点此前与此后都是账户租约自身的 `lease_until`（原条件 OR 左臂恒在），删除分支同时保证不再抢走「owner 行已过期或不存在但账户租约仍存活」的合法持有者。fence 世代是唯一的旧持有者拦截机制：每次快照/outcome 写入事务先验调用者自己的 owner lease 再验账户租约，owner/fence 不匹配返回 `ErrOwnerLeaseLost`/`ErrAccountLeaseLost`；`ErrOutcomeStale` 表示 outcome `request_id` 幂等冲突、快照 CAS 未命中或手动刷新时业务池绑定、成员或租约已失效，与 jobs 执行租约丢失分开处理；manual 路径上它经快照 CAS 未命中臂可达（取账户租约之前已有更高代次快照落盘时），`request_id` 幂等臂因 manual 输入 `IssuedAt` 每次刷新新鲜生成、RequestID 随之变化而工程不可达。

首期不引入 Redis 队列、独立任务表、余额专用租约表或余额历史表，只复用现有后台任务租约。多实例部署不在本计划范围；后续真正启用多节点 worker 时再接入现有用户分片方案。

## 6. 手动刷新

接口：

```http
POST /__aisys__/api/accounts/:id/balance/refresh
```

- 仅物理账户所有者或管理员可调用。
- 正式刷新不接收临时配置，账户必须已经保存、启用余额查询且为自有物理账户；人工刷新不受账户状态、可调度性或运行态限制。
- **池绑定账户手动刷新**沿用权限、账户级互斥和草稿边界，只读解析既有租约，不补租约。写回复核在同一事务中以 `FOR SHARE NOWAIT` 锁住池及账户、租约、成员和档案至提交。并发编辑占锁时返回 409 提示稍后重试，不判定租约失效，也不写入或回显结果。池或租约不可用时返回 400 业务错误，不发请求。数据库与解密异常按内部错误处理。出站后在写入结果的同一事务中锁定并复核池、账户、成员、档案和租约（含 generation），失效或迁移返回 409 stale，不写结果或快照、不回显旧结果。无绑定账户沿用直连。
- 请求同步等待外部查询，服务器超时 15 秒；前端图标在请求期间旋转。
- 同一账户已有查询时返回当前 `refreshing` 状态，不重复发起上游请求。
- 成功、无限和失败都返回本次查询结果 DTO；只有本地权限或参数错误使用 4xx。
- 手动刷新无论成功、临时失败或明确不支持，都保存本次结果并按账户周期安排下一次自动刷新。
- 前端收到最新快照后必须替换当前页的目标账户对象和列表数组引用，只重渲染该行余额；禁止为了显示新金额重新请求整张账户列表。当前列表使用 `shallowRef`，不能只修改数组内部对象的 `balanceSnapshot`。
- 列表人工刷新拿到本次结果后先替换当前行；失败或不支持立即显示“余额查询失败”，不能继续展示旧金额。
- 人工刷新允许对当前不可调用账户主动检测；失败只保存本次诊断语义，不能取消自动周期。
- **历史截面（SQLite 模式，已于 2026-10-25 退役）——双方言装配（2026-10-04 起）**：手动刷新执行器曾按模式双方言装配——PG 模式经共享池使用 `juhe_jobs.account_balance_*` 租约四表（与 J2 周期任务同表互斥），SQLite standalone 模式曾经共享核心 `StoreSQLite` 在 `JUHE_AI_ACCOUNT_BALANCE_DATABASE_PATH`（默认 `<数据根>/account-balance.sqlite3`）自建同构四表（gateway 独占；与周期探测 auto-detect-recovery 的 task-runs 租约无四表级互斥，并发仅为幂等读）。SQLite 模式曾由 gateway 直写 `account_usage_snapshots`（kind='relay_balance'）供列表 overlay 读取；PG 模式该通道由 jobs `account-balance-stats-projection` 周期投影承担。现行唯一形态为 PG 路径：手动刷新与 J2 周期任务共用 `juhe_jobs.account_balance_*` 租约四表，快照投影统一走 jobs 周期投影，失败分级不变（租约契约校验失败降级为既有 500/失败快照契约并登记告警；store 打开或执行器创建失败则组合根启动失败，fail-fast）。
- **手动刷新租约粒度（2026-11-01 起）**：手动刷新不再与周期批次争抢同一把全局 owner lease（此前周期侧账户几乎连续持锁时，用户手动刷新高概率秒拒 409「余额查询正在进行」）。gateway 进程内执行器为每次手动刷新按账户领取独立 owner lease 行 `account-balance-owner-manual:<accountId>`（TTL 1 分钟，见第 5 节租约互斥模型）：同账户并发手动刷新由该 manual owner 行互斥，与周期任务同时查同一账户由账户级租约互斥（跨 key 空间），两者都仅返回该账户的 409；不同账户/不同用户的手动刷新完全并行，周期批次不再阻塞其他账户的手动刷新。409 文案、路由契约与错误分级（`stale`/`lease_busy`）不变。

新增/编辑弹窗使用独立草稿测试接口：

```http
POST /__aisys__/api/accounts/balance/test-draft
```

- 请求体包含当前未保存账户草稿和当前余额查询配置，新建与编辑使用同一契约。
- 服务端只构造内存账户快照并请求上游，复用当前 Base URL、账户唯一 API Key、代理目标和适配器。草稿信封为池-only：只接受 `proxyPoolId`，`proxyProfileId`（含 null）在草稿解析层显式拒绝；池草稿执行前按池策略临时选一个可分配成员（不写/不改 `account_proxy_leases`），选定成员仅进入草稿执行快照（`TestDraftSnapshot.ProxyProfileID` 作为执行期有效成员参数保留，不是账户配置列），空池/无可用成员/池停用 400 拒绝、不直连；无池绑定 = 直连；保存后由正式写面按池策略重新分配租约。
- 不保存账户配置，不修改开关，不写调度时间，不领取正式刷新租约，不删除或写入余额快照。
- 查询结果只返回当前请求；前端通过顶部消息提示结果，不改变表单、列表金额或已保存账户状态。
- 用户点击账户“确定”后才保存余额配置；保存后的后台任务按调度时间查询，不要求保存动作同步等待余额接口。
- “测试查询”按钮与“刷新周期”输入框放在同一个表单项内：桌面端位于输入框右侧，窄屏空间不足时在该表单项内换行并右对齐；删除单独占行的测试区域，非持久化说明保留在标题帮助提示中。

账户列表接口按当前页账户 ID 批量加载 `relay_balance` 快照，不逐行查询。普通用户只能看到自有物理账户余额；管理员管理视图可以看到所有物理账户。授权实例和被授权用户响应中不返回余额配置或快照。

## 7. 新账户非阻塞自动探测

新建物理 API Key 账户且用户没有开启余额查询时，首次成功健康检查（激活、周期健康或冷却恢复）必须在同一账户条件写入中保存 `balance_query_next_refresh_at=checkedAt` 作为探测意图；成功提交后再把任务投入 ops-worker 内存队列。投递是常数时间操作，创建 HTTP 请求不等待健康检查或余额请求。内存队列只是低延迟路径，不能是唯一事实源。

「首次激活」按创建形态分两条等价路径：`pending_test` 创建的账户由待检查激活探活（转换 `activation_success`，期望状态 `pending_test`）写入意图；创建事务直接以 `active` 落地的账户由创建后派发的 `reason="activation"` 首探写入意图——该显式首探成功同样分类为 `activation_success`，投影期望状态为 `active`（2026-10-24 T56 修复前该形态被分类为 `health_success`，探测意图永不写入，余额自动探测恒空转）。`reason="activation"` 仅创建首探与 `pending_test` 重置两处派发，后者期望状态已是 `pending_test`，不依赖上述 active 分支。

2026-11-03 T110 补齐上述两条路径的失联情形：`active` 账户的 activation 首探失败，或其结果因期间配置变更被判 `stale` 时，首次成功会来自周期健康检查（`health_success`）或冷却恢复（`cooldown_success`）。投影以 pre-update 的 `last_health_success_at` 为 NULL/空识别「从未成功健康检查」，在这两类成功分支同样写一次探测意图。该回退只对从未成功过的账户生效：已有成功记录的周期检查、旧账户和普通编辑不写；`unsupported` 清除意图后账户已有成功记录，周期/冷却路径不会重复创建意图（`pending_test` 重置与连接身份重置是下述明示的重新获得机会）。自动探测面向「凭据含有效 API Key 的物理 API Key 账户」，按账户唯一 Key 执行（原「多 Key 账户首次成功同样写意图、执行面逐 Key 查询」表述已随多 key 退役删除）。授权实例在投影侧直接跳过（`authorization_instance_source_account_id` 或 `authorization_instance_authorization_id` 任一有值即在 transition 判断与凭据解密之前返回），与规则 2 的「非授权实例」一致。连接身份变更导致健康成功记录被清空（如 Base URL / 代理池绑定/有效租约成员变化，或凭据变更；需后台探测开启且非 audio/video 域）或恢复到 `pending_test` 时，下一次成功检查重新获得一次自动探测机会——这是有意的余额身份变化行为；名称、优先级、备注等普通编辑不清空健康成功记录，也不会写意图。2026-11-03 T110 修复前该路径的探测意图永久丢失。

2026-11-29 T260 补齐媒体域通道的同款缺口：2026-11-21 起媒体域与只声明输入型形态的 chat 账户由连通性健康检查通道（jobs `connectivityhealth`）承载，该通道此前只写健康事实、不写探测意图——非对话域新建账户（图像/音频/视频/向量/重排）的自动探测意图永不写入，余额永不自动开启（生产实证：图像域 xAI 账户健康成功后 `balance_query_next_refresh_at` 恒空）。连通性通道的成功分支现按同款契约写意图：资格硬条件（非授权实例、`api_key`、未开启（`enabled=0` 且配置为空对象，空串按未配置口径归一））照常生效，激活/恢复也不豁免；机会条件为首次成功（pre-update `last_health_success_at` 为空）或激活/恢复场景（`pending_test` 激活、认证失败恢复）其一成立，后者豁免「从未成功」判定、对齐标准链 `activation_success` 的既有语义。探针成功本身已隐含凭据可解密且存在可用 Key，无需重复解密校验；无 Key/不支持上游的收口由 balance-detect worker 执行核兜底。

探测规则：

1. 内存队列低并发、按账户 ID 去重以降低首次等待；ops-worker 每分钟再按持久到期意图有界扫描最多固定小批量，补偿进程重启、队列异常和临时上游失败。补偿只处理已有意图，不扫描所有旧账户或普通编辑账户。
2. 领取时重新读取账户，只接受 `active`、可调度、未删除、非授权实例、至少一个 API Key、`balance_query_enabled=false`、`balance_query_config_json='{}'` 且配置版本仍当前的账户。时间计划关闭、`disabled`、`pending_test`、`error` 和不可调度账户不发起自动上游请求；意图保留到恢复活动可调度后再领取。
3. 以 `adapter=builtin` 调用统一内置适配解析器：优先已有偏好，再尝试其余全部规则；复用账户 Base URL、当前有效代理目标（无绑定直连）、15 秒总超时、256 KiB 限制和严格 JSON 解析。HTML 200、字段缺失、鉴权失败和网络错误都不算支持。
4. 只有得到 `fresh` 或 `unlimited` 快照才算命中。命中后以账户 ID、关闭状态、预期配置版本和预期探测时间为条件写入 `{ adapter: 'builtin', preferredBuiltinAdapter, intervalMinutes }` 并开启功能，同时保存本次快照和下次刷新时间。
5. 全部规则形成明确 `unsupported` 时，以同一条件清除探测意图但不写配置或失败快照，账户继续保持关闭，表示当前无法确认支持。`pending`、`failed`、查询异常和本地 transport 中断不是不支持结论，保留关闭状态并把探测意图延后固定短周期重试。
6. 用户在探测期间编辑账户、主动开启或关闭余额查询时，配置版本、开关、空配置或预期探测时间条件更新失败；后台结果不得覆盖用户选择。

（历史 Node 拓扑描述：DB service、stats-writer 与 server IPC 已随 2026-09-05 Node 归档退役，Go 现行写库边界见 [架构总览](../architecture/架构总览.md) 的「数据访问隔离」节；现行补偿路径见下节 go-only 说明。）SQLite 严格 writer 边界下，ops-worker 不直接写业务库或统计库：业务配置和调度时间通过 DB service 条件提交，租约与余额快照通过 stats-writer 写入；手动刷新所在的 DB service 也通过 server IPC 把统计写操作转交 stats-writer。查询结束时先按 `configRevision + balanceQueryConfig` 提交业务状态，stats-writer 写快照前再次核对当前配置。配置在请求期间发生变化时丢弃旧结果，不恢复旧快照和旧调度时间。

自动探测意图只由新账户首次成功健康检查创建一次；它允许因 worker 重启或临时失败进行受控补偿尝试。已有成功记录的周期健康检查、旧账户和普通编辑不创建新意图，避免持续增加上游请求。导入创建账户沿用同一首次激活流程。

go-only 补偿路径（jobs `worker_balance_detect`）的意图推进与清除与第 5 节 due 写回同语义同格式：`balance_query_next_refresh_at` 为 TEXT 列，写入值统一为 RFC3339Nano UTC 毫秒截断文本，围栏以 `::timestamptz` 等值比较（历史双方言时期 SQLite 分支为同格式文本等值，已随 2026-10-25 存储收口退役）；围栏未命中（期间被用户编辑或手动刷新抢先）只跳过本次推进/清除，不算失败。命中 `unsupported` 时清除意图（收口），临时失败按固定短周期延后，命中 `fresh/unlimited` 时开启配置并安排下次刷新。围栏格式失配会让意图永不收口、候选被 J2 探测循环按扫描节奏反复执行（见问题-0204），该格式家族回归由毫秒截断往返测试锁定。

（历史 Node 时代首次上线的维护命令记录：命令与进程拓扑已随 Node 归档失效，仅作历史对照；现行一次性维护命令统一由 `juhe-ai-maintenance` 承载。）本功能首次上线后在 release 根目录执行一次维护命令 `pnpm --filter juhe-ai-backend maintenance:backfill-account-balance`，覆盖所有系统账户作用域下尚未开启余额查询的合格物理账户。发布包保留该命令和编译脚本。PostgreSQL 可在主服务运行时后台执行；SQLite 必须先停止主服务并设置 `JUHE_AI_SQLITE_OFFLINE_MAINTENANCE_CONFIRMED=1`，由专用离线维护启动器独占 business/stats 写入，禁止与在线 DB service/worker 并行。命令按账户 ID 游标每页 50 条读取、并发 2 探测，逐页输出 `scanned/enabled/unsupported/stale` 进度；不把全部账户载入内存，也不阻塞 PostgreSQL 主服务。上线后的常态只保留新账户首次激活探测，不把全量扫描注册为周期任务。

## 8. 后台连续失败判定

周期刷新只对后台自动请求启用连续失败判定，人工列表刷新和新增/编辑草稿测试不参与该序列。

- 临时失败只表示本地连接、绝对超时、读取中断或未完成 framing。连续第 1、2 次临时失败只更新 `consecutiveTransientFailures`、`lastTransientErrorMessage`、`lastTransientFailureAt`，不把余额状态改成 `failed`；第 1、2、3 次及后续失败都按账户 `intervalMinutes` 安排下一次查询，不另行覆盖用户配置周期。完整 HTTP（无论状态码）和完整业务正文只作为余额诊断，不产生账户健康或能力语义。
- 已有 `fresh` 或 `unlimited` 快照时，前两次临时失败保留原状态、金额、依据和 `lastSuccessAt`；列表继续显示上次成功结果，并在 tooltip 中说明“刷新暂时失败（1/3 或 2/3）”。
- 从未成功且没有可保留结果时，前两次临时失败保存 `status='pending'`，列表显示“待重试（1/3 或 2/3）”，而不是“查询失败”。
- 连续第 3 次本地 transport 失败才保存 `status='failed'`、清除旧金额并显示最近错误；后续本地 transport 失败把计数封顶在 3，并继续按账户配置周期查询。完整 framing 中性，不推进该序列；正式查询成功按余额快照自身代次清理临时诊断并继续用户配置周期。
- 确定性结果只包括账户缺少 Base URL 或单一 API Key、自定义查询缺少配置、跨 Origin 路径、全部内置适配器确定性不匹配以及明确的本地配置校验失败；完整上游 HTTP 状态码不属于确定性能力判断。后台保存 `status='unsupported'` 和可解释原因，并继续写入下一次刷新时间；错误类型只影响展示与诊断，不决定是否继续调度。
- 口径未知不属于确定性查询错误；worker 和人工刷新可以处理已启用的账户，未知口径只作为余额诊断。
- 内置适配器会继续按偏好和全量回退顺序识别。只要本轮存在本地 transport 未完成且最终未命中，就按临时错误累计；完整 HTTP 结果保持中性，全部候选都形成确定性不匹配或只返回 `unsupported` 时保存诊断并等待下一周期。
- 失败次数随现有 `relay_balance` 快照 JSON 保存，不新增数据库列、不重建非业务 schema。配置关闭或更换后删除旧快照，自然清零失败序列。
- `balance_query_enabled=1` 表示用户意愿开启，启用期间 `balance_query_next_refresh_at` 必须保持下一次计划；`relay_balance.status='unsupported'` 仅保存可解释原因。只有用户关闭余额查询或账户删除时才允许清空计划。

## 9. 安全边界

- API Key 只在服务端内存中用于当前上游请求，不返回前端、不写日志、不写错误摘要。
- 自定义 URL 必须复用现有上游 URL 安全校验和有效代理目标，不允许访问另一 Origin。
- 出站与 `/v1` 派发共用部署级 `upstreamhttp.DialGuard`（`QueryOptions.DialGuard` / `RunnerConfig.DialGuard` / jobs J2 `RuntimeConfig.DialGuard`，由各进程组合根从同一 `URLSecurityConfig` 构造）：strict 模式下直连在拨号期解析并只拨号校验通过的地址（本地解析 socks5 同口径）；代理分支在发送前对**最终目标 host** 执行同一 `ValidateHost`，因为代理 transport 的拨号期守卫只看得到代理主机（socks5h 为远端解析，预检为 best-effort；混合放行同样只约束本地预检，远端代理仍可能自行选择 blocked 地址，属已接受边界）。解析语义为混合放行：至少一个解析地址不命中 blocked ranges 即通过，只有解析结果全部命中 blocked ranges 才拒绝——本地 DNS 污染混入 blocked 地址不会掩盖可用的公网地址。strict 模式（`JUHE_AI_ALLOW_PRIVATE_UPSTREAM_BASE_URLS=false`/`0`）下被拒绝的目标返回非临时诊断 `upstream_blocked`（错误摘要不包含解析结果），适配器循环内每条候选都在本地拒绝、不发出任何上游请求；默认放行口径与 2026-09-19 决策一致。J2 部署环境取值非法时 `LoadRuntimeConfig` fail-closed（不启动 J2），不静默放行。
- 禁止重定向，避免同源入口把 Authorization 转发到其他主机。
- JSON Pointer 只读取已解析、受大小限制的 JSON，不支持表达式、模板、JavaScript 或动态代码。
- 错误摘要区分超时、HTTP 状态、鉴权失败、JSON 非法和字段不可解析，不包含完整响应正文。
- 余额查询不能改变账户可调度性，也不能作为自动停用、切号或告警依据。
- 禁止把 API Key 当作管理端 session/access token，也禁止为适配器自动构造 Cookie、猜测用户 ID 或执行网页登录；这些都是另一种凭据能力，必须显式建模并单独授权。

## 10. 状态与删除

- 创建账户时默认关闭；首次创建链路投递的健康检查成功后可按第 7 节自动开启。保存时选择 `active` 的未配置单 API Key 账户也必须投递一次该检查，但保持 `active` 状态不变；这避免保存前测试或克隆来源状态绕过余额自动探测。
- 编辑配置后如果开启，清空旧适配器快照并立即到期；如果关闭，保留配置但删除 `relay_balance` 快照，列表立即隐藏。
- 创建或编辑账户时保留用户明确提交的余额开关；API Key 变化会清理旧快照并立即启动新的查询代次。
- 有效 Key 数量以凭据归一化后的去空白、去重结果为准。标准创建、完整编辑、基础编辑、管理端、自有账户接口、批量编辑和导入最终都进入同一写入规则；不能在路由层用局部凭据或仅靠前端隐藏判断。
- 配置版本递增与余额代次更新在同一业务库事务完成；Key 集合、Base URL、代理池/有效租约成员或适配器变化后，统计侧旧 `relay_balance` 快照必须被条件写保护淘汰。
- 删除物理账户时沿用现有账户清理流程删除对应快照。
- 授权实例不复制来源账户配置或快照。
- `juhe_jobs.account_balance_outcomes` 是每次余额刷新的运行遥测（按 `request_id` 幂等写入），由 jobs `data-retention-cleanup` 按 `observed_at` 滚动保留 35 天，最旧优先分批删除；与 `account_health_outcomes` 同窗口、同批次语义。`account_balance_snapshots` 是按账号 upsert 的当前态快照，不按时间清理，随账户删除流程处理。
- 不保留旧 schema、旧字段或旧 DTO 兼容分支；上线按当前 schema 单独同步数据库。

## 11. 验收

- 五类适配器都有成功、无限/未提供、鉴权失败、超时和字段异常回归。
- 开启、关闭、修改间隔和修改适配器时，配置读写行为一致（历史双方言时期表述为 SQLite/PostgreSQL 读写一致，现行为 PostgreSQL 单形态）。
- 自动刷新只处理到期且可用的物理 API Key 账户，单轮有界且稳定排序。
- 自动刷新和首次探测恢复都只领取 `active && schedulable` 的物理账户；停用、错误和待检查账户保留用户配置或探测意图但不自动请求上游。人工刷新仍可跨账户状态用于诊断。
- 后台临时错误前两次保留上次成功余额或显示“待重试”，连续第 3 次才显示“查询失败”并清空金额；每次临时失败都按账户配置的刷新周期继续查询，任意成功清零失败次数。
- NewAPI `unlimited_quota=true` 不再显示“无限”；其他适配器仍未命中时显示“余额查询失败”，用户开关和后台周期保持开启。
- 确定性不支持不关闭用户开关、不取消余额调度，也不改变账户状态。
- 列表人工刷新不会重复并发请求；失败时立即提示并写入本次失败快照，但不累计后台失败次数，仍按用户周期安排下一次自动刷新。
- 授权实例和被授权用户看不到余额；管理员和物理账户所有者权限正确。
- 列表按页批量补齐快照，不出现 N+1 查询。
- 前端桌面和移动端不重叠，刷新图标无按钮外观，加载旋转和悬浮错误正常。
- 点击列表余额刷新图标后，当前行金额立即使用接口返回快照更新，分页、筛选、排序和其他行不重新加载。
- 新账户创建响应不等待余额探测；首次健康成功原子保存探测意图，worker 重启后仍可恢复。首次探测成功后只在严格命中时自动开启，确定不支持或配置版本变化时保持关闭，临时失败仅延后重试。
- 已开启但尚无快照的不可自动调度账户显示“待查询”并明确提示恢复可调度后自动查询、也可手动刷新，避免把状态边界误解为缓存未更新。
- 新增和编辑弹窗“测试查询”使用当前表单草稿，无持久化副作用；成功金额只通过顶部消息显示。
- 编辑弹窗的“测试查询”位于“刷新周期”输入框右侧，不再单独占据一行；桌面和移动端无重叠或横向溢出。
- 新建账户即使请求携带余额开启状态也能正常保存，最终保留 `balanceQueryEnabled=true` 和余额刷新时间，并按账户唯一 Key 查询。
- 草稿点击“测试查询”时按账户唯一 Key 请求；结果按快照口径展示，口径未知时不伪造总额（原多 Key 草稿逐 Key 请求验收随多 key 退役删除）。
- 前端隐藏、基础编辑、完整编辑、管理端和直接 API 写入都不能绕过后端的 Key scope、权限和代次校验。
- 上述三处业务库写入等待 7001001 时，另一事务能以 `FOR UPDATE NOWAIT` 获取目标账户行。超时或围栏冲突均不修改账户和脏标记，成功后账户变更与脏标记一同可见。

## 12. 非目标

- 余额历史、趋势、告警和自动停用。
- 管理员连接器模板市场。
- 对旧账户、周期健康检查或所有中转持续自动探测。
- 任意 Header、第二套密钥、POST 请求或脚本解析。
- 余额参与本地用量、额度、路由、质量评分或账户健康状态。
- 因余额接口不支持、鉴权失败或网络失败，不自动关闭用户开关；这些都属于余额诊断，不改变账户调度事实。
