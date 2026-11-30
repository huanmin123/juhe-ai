# AI 账户健康状态收敛设计

## 1. 目标

本文固定 AI 账户后台检查失败后的复检、终止和人工操作语义，避免账户长期停留在没有明确终点的 `pending_test` 或长期不可用状态。

本设计只调整账户持久状态机。人工“测试”默认仍是无状态诊断；唯一例外是已保存自有账户以保存的检查模型和精确请求形态完成列表测试、协议成功且当前持久不可调度时，可在任务终态和配置版本 CAS 同时匹配后恢复持久调度资格。该例外不适用于草稿、授权实例、停用或质量隔离账户，也不替代后台激活检查。

## 2. 自动探针结果契约

后台激活、周期健康、请求失败确认、质量失败确认、运行态恢复和冷却复测统一消费四类结果，但按任务职责区分账户可用性与 transport 状态：

- `complete_success`：协议成功且 framing 完整；按当前任务职责激活、记录正向健康或恢复匹配来源的自动状态。
- `upstream_http_failure`：真实上游 HTTP 交换完成但未取得协议成功证据（非 `2xx`、`2xx-invalid-body`、协议错误对象等）。对恢复决策它就是一次失败：冷却复测的复测节奏与 `upstream_failure` 完全一致（成功 / 非成功二元判定），但不触发 10 分钟有界 `error` 终态（该终态只对 transport 证据生效），也不据此推断凭据失效或账户死亡。对固定模型、固定协议的后台激活、周期健康、请求失败确认（J1）以及质量失败确认（其独立契约仍名 `framing_complete_neutral`，语义相同）属于一次账户可用性失败。正常 `scheduled` 周期探针在完整诊断后对该结果与 `upstream_failure` 统一立即隔离；其他任务仍按自身阈值和状态机处理。
- `upstream_failure`：仅限连接失败、硬超时、读取中断或 framing 未完成的 `transport_incomplete`，`StatusCode == 0`；既是 transport 状态机负向证据，也是账户可用性失败。
- `probe_task_failure`、`stale` 或其他 `unknown`：任务、本地配置、解密、版本过期或无法归因；不计数、不改变状态。

范围说明：本节的 `upstream_http_failure` 命名适用于 J1 账户健康探针（后台激活、周期健康、请求失败确认、冷却复测）；质量失败确认（`accountquality`）与网关运行态恢复探针仍使用各自独立契约的 `framing_complete_neutral`，直到各自迁移。

历史存量（2026-11-04 前写入的 `framing_complete_neutral` 行）在 outcome 投影 replay 与 current-state 读取时归一为 `upstream_http_failure`，新探针不再产生旧值。

不得从上游 HTTP status/body 推断凭据失效、授权失败、限流、封禁或服务故障。本地可验证的配置、解密和 API Key 凭据问题走独立路径；OAuth token 生命周期已于 2026-11-30 随账户退场删除，不再存在该分支。人工测试与模型检测始终无状态。（2026-11-22 回正：原「精确匹配保存检查配置的列表测试恢复例外」（§8 `account-test-local-restore-regression`）为 Node 时代设计，Go 未迁移——`manualtest` 执行链只写 `account_test_*` 结果表，无任何账户状态恢复 mutation，代码落在更严格读法；本文 §8 对应条目已同步注销，与《AI账户检查模型与人工测试设计》「人工测试没有任何状态恢复例外」口径归一。）

## 3. 待检查 transport 失败

未显式指定状态的新建账户、所有导入账户和需要重新确认连接配置的账户进入 `pending_test`，在后台检查通过前保持 `schedulable = false`。普通创建接口显式提交 `status = active` 是创建时一次性的人工风险确认：直接保存为 `active + schedulable` 并跳过首次后台检查；`status = disabled` 仍保持停用且不投递检查。导入载荷中的 `active` 仍先规范化为 `pending_test`。该例外不改变默认创建、导入、配置变更重新检查或异常恢复进入 `pending_test` 的状态机。管理页面对已存在待检查账户仍提供“恢复可调度”显式确认；该确认只受套餐过期状态约束，时间计划不再改写账户状态（时段外由 `availability_schedule_gate=0` 表达为「非时间段」，见[时间计划闸门与账户状态解耦设计](时间计划闸门与账户状态解耦设计.md)）。

- 第一次独立账户可用性失败写入 `health_check_failure_started_at`；只有后续独立、同配置 revision 且通过 CAS 的可用性失败才累计并保留最早起点。
- `last_health_check_*` 保存最近一次诊断；`transport_incomplete` 与受控探针的 `upstream_http_failure` 都增加健康失败计数，任务故障和 stale/unknown 只更新有界调度。
- 从首次账户可用性失败起满 24 小时后的下一次独立失败，repository 才可原子写入 `status = error`、`schedulable = false`、`last_error_code = account_activation_check_timeout` 和明确的 `last_error_message`，同时停止继续安排 `pending_test` 复检。
- `complete_success` 清空自动 transport 失败计数和首次失败时间，将持久 `schedulable` 开关恢复为允许调度，`status` 恢复为 `active`（时间计划不再改写 `status`），同时按账户时间计划把派生列 `availability_schedule_gate` 写为 1/0/NULL；时间计划不得反向关闭持久调度开关。
- `probe_task_failure` / `stale` / `unknown` 不修改计数或状态，只做有界重排。

页面只对同时满足 `status = pending_test` 和存在 `last_health_check_at + last_health_check_error_*` 的自有账户显示“重新检查”。该操作原子重置为新账户式待检查状态，清空健康检查、冷却和运行失败标记，并立即投递后台激活检查。

自有待检查账户还可以在操作菜单中执行“恢复可调度”。该人工恢复要求操作者确认账户当前可用，原子恢复账户的持久调度资格并清理运行态可用性；时间计划不再改写状态，时段外表现为「正常 · 非时间段」（`availability_schedule_gate=0`），不参与调度但仍属正常状态。此操作不适用于授权账户；健康检查失败时保留“重新检查”入口，供不跳过检查的恢复路径使用。

## 4. 长期不可用

`temporary_unavailable` 和 `rate_limited` 继续使用 `cooldown_retest_observation_started_at` 作为自动恢复观察起点。

- `temporaryUnavailableContinuousProbeEnabled = true` 时保持现有长期恢复与 7 天终态。
- 该字段为 `false` 且状态为 `temporary_unavailable` 时，观察窗口固定为 10 分钟：**transport 证据**的有界窗口内退避不得越过截止点，截止后必须执行一次真实最终探针，`complete_success` 可按来源恢复，只有独立 `transport_incomplete` 才写入 `cooldown_retest_limited_probe_timeout` 并转为 `error`。HTTP 失败结果不参与该有界窗口（延迟不被剩余预算截断，也不触发该终态）；完整 HTTP / 协议失败、worker 停止或任务未形成真实上游尝试时不能只按墙钟判异常。
- 已处于 `temporary_unavailable` 时真实 `true -> false` 保存会从保存时间重开 10 分钟窗口并清理本轮复测计数；重复保存 `false` 不续期。`rate_limited` 始终沿用原恢复规则。

- 真实上游尝试的非成功结果（`upstream_failure` 与 `upstream_http_failure`）统一推进冷却恢复失败计数和快速复测道：第 1 至 5 次按 `3`、`6`、`12`、`24`、`48` 秒策略基线进入快速通道；第 6 次起进入慢速通道，每轮基准 `60` 秒并按全局被动策略偏移一次，不受 `maxPauseMinutes` 截断；满 `MaxRecoveryHours`（默认 `12` 小时）后每 `1` 小时一轮。长期道（`12` 小时后 `1` 小时/轮）只按固定 `1` 小时降频，失败计数仅供诊断、不参与长期道延迟选择（HTTP 失败保持原计数，transport 失败继续按轮次累加）。只有 `transport_incomplete`（`upstream_failure`）可触发 10 分钟有界 `cooldown_retest_limited_probe_timeout`，HTTP 失败结果不触发。
- `probe_task_failure` 和其他已执行但无法归因的 `unknown` 都不增加持久失败计数、不进入快速复测道，保持 `CooldownNeutralBaseMS`（默认 `30` 秒）为基数、随观察时长翻倍并封顶 `CooldownNeutralMaxMS`（默认 `15` 分钟）顺延（该字段只约束本地任务故障，不再影响真实上游非成功结果）；`upstream_http_failure` 进入快速复测道，但 7 天观察终态证据写 `cooldown_retest_http_failure_timeout`。`stale` 队列项由投递和写回围栏直接丢弃，不安排新的复测。
- 默认从 `cooldown_retest_observation_started_at` 连续累计真实上游非成功结果（`upstream_failure` / `upstream_http_failure`）满 `12` 小时后的下一次真实非成功结果进入长期不可用阶段；长期阶段固定每 `1` 小时复检一次，不使用更长的配置间隔。
- 从观察起点满 7 天仍未出现任何 `complete_success` 时，下一次真实上游结果即收敛终态：独立 `transport_incomplete` 写入 `cooldown_retest_observation_timeout`，独立 `upstream_http_failure` 写入 `cooldown_retest_http_failure_timeout`；两者都原子写入 `status = error`、`schedulable = false`、清空 `cooldown_until`。观察起点在每次 `cooldown_success` 恢复时清空，因此该字段等价于"连续未成功时长"。`probe_task_failure` / `stale` / `unknown` 不计数、不触发终态。
- 终态错误信息必须包含观察起点、持续 7 天和最后一次真实上游结果（transport 错误或 HTTP 失败状态），便于运维定位；不得用上游业务 status/body 推断凭据失效或授权失败，HTTP 失败终态只陈述"完整响应但持续未成功"这一本地可验证事实。
- 转为 `error` 后不再进入冷却复检候选。

用户显式 `temporary_unavailable` / `rate_limited` 不进入无来源自动清理：只允许 TTL、匹配来源恢复动作或人工恢复；普通/后台无 provenance 成功不得清理。

## 5. 异常恢复和停用

- 页面和提示统一使用“异常恢复”。
- 自有 `error` 账户执行异常恢复时只能进入 `pending_test`，不能直接进入 `active`。
- 异常恢复会清空健康检查、冷却复测和运行失败标记，关闭调度并立即投递后台激活检查；只有后台检查成功才能恢复正常。
- 所有非 `disabled` 的自有账户都允许执行“停用账户”，包括 `pending_test`、`error`、`temporary_unavailable` 和 `rate_limited`。
- 手动启用仍只针对真正的 `disabled` 账户；待检查、异常和冷却状态不能借“启用账户”直接变为正常。待检查账户仅可通过上述确认风险的“恢复可调度”人工操作例外直接恢复。（2026-11-22 回正：本节收敛是**前端菜单入口**口径；后端 API `PATCH status` 按「请求值」放行（`patch_runtime_state.go` `assertStatusMutationAllowed` 只校验目标值合法性），`error`/`temporary_unavailable` 直接 PATCH `active` 会被接受并按 active 臂清冷却/错误/复测列族，属受控人工动作，与「异常恢复」等效但绕过 pending_test 激活检查闸门。前端不暴露该入口；如需 API 面强制本节收敛须另行立项。）
- 正常自有账户提供“人工隔离”操作。该名称只表示人工触发动作，不新增账户状态；操作与“超级优先”一致，点击后不做二次确认，立即把账户写为 `temporary_unavailable`，由现有路由过滤、网关缓存失效、账号级冷却复测和成功恢复链路接管。授权账户实例不提供该操作，避免使用方改变来源账户的持久运行态。
- 授权实例沿用自身的本地调度状态规则，本次“所有状态可停用”只扩展自有账户。
- 列表“恢复可调度/异常恢复”（`clearFailureState`）原子翻转持久状态：`temporary_unavailable` / `rate_limited` 直接恢复 `active + schedulable`（只受套餐到期约束；时段外由 `availability_schedule_gate=0` 表达为「非时间段」，不改写 `status`），`error` 进入不可调度的 `pending_test` 并立即投递后台激活检查；与授权实例恢复（`patchAuthorizedDispatchTx`）同语义，恢复后不得残留“冷却态但无冷却锚点”的账户行（BUG-0288）。

## 6. 存储契约

PostgreSQL migration（历史双方言时期另有 SQLite 当前 schema，已随 2026-10-25 存储收口退役）均包含：

```text
accounts.health_check_failure_started_at
```

字段为空表示当前没有连续的待检查账户可用性失败窗口；是否累计由该任务的探针结果契约决定。生产 PostgreSQL 上线前必须执行 `000042_w1b_account_health_failure_window.sql`；运行时代码不提供旧结构兼容或自动补列。

状态终止错误码：

| 场景 | 错误码 |
| --- | --- |
| 待检查从首次独立 `transport_incomplete` 起满 24 小时 | `account_activation_check_timeout` |
| 冷却恢复从独立 `transport_incomplete` 观察起点满 7 天 | `cooldown_retest_observation_timeout` |
| 冷却恢复观察起点满 7 天且下一次为独立 `upstream_http_failure` | `cooldown_retest_http_failure_timeout` |

## 7. 并发和原子性

- 写入在业务事务中读取并更新账户行（历史双方言时期该条款按 SQLite 单文件库表述；现行为 PostgreSQL 单形态）。
- PostgreSQL 使用 `SELECT ... FOR UPDATE` 锁定账户行，并在同一事务内计算失败窗口和写入终态。
- 健康检查写回继续使用 `config_revision` 和真实成功时间守卫；配置已变化或检查期间出现更新成功信号时，旧失败不得覆盖新状态。
- 终态转换 SQL 同时校验当前状态，已被人工停用或其他任务改变的账户不得被迟到结果改写。

## 8. 验证

- `account-pending-test-regression`：完整 HTTP / 协议失败（`upstream_http_failure`）、独立 transport 失败的 1 小时复检与 24 小时终态、重新检查和异常恢复。
- `account-health-check-regression`：PostgreSQL 行锁与写入契约（历史双方言时期含 SQLite 字段与双存储写入契约对照，已随 2026-10-25 存储收口退役）。
- `cooldown-retest-recovery-regression`：长期阶段每小时复检、transport 与 HTTP 失败证据各自推进 7 天终态、本地任务失败不触发终态、显式来源恢复边界及终态恢复。
- `disabled-account-state-guard-regression`：待检查和异常自有账户均可停用，异常恢复不直接激活。
- `account-status-formatters-regression`：菜单名称、重新检查资格、异常/待检查停用入口和提示文案。
- ~~`account-test-local-restore-regression`~~：已注销（2026-11-22 回正）——保存账户的模型和精确请求形态匹配时仅恢复自有不可调度账户。该例外为 Node 时代设计，Go 未迁移（`manualtest` 执行链无任何账户状态恢复 mutation），现行契约见《AI账户检查模型与人工测试设计》「人工测试没有任何状态恢复例外」。
- Go migration 契约测试：PostgreSQL 新字段和非破坏性 Down 约束。
