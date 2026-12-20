# AI 账户特供快速恢复通道设计

> 特供是冷却复测的加速属性。状态机与恢复出口见 [AI 账户运行态探针恢复设计](AI账户运行态探针恢复设计.md)，取舍见 [D-112](../decisions/D-112-特供恢复.md)。
>
> 实现归属（现行）：jobs 冷却复测在 `backend-go/projects/jobs/internal/accounthealth/`（调度决策 `scheduler.go`、PG 直读输入 `direct_input_reader_pg.go`、outbox 显式请求 `outbox_drain.go`）；共享探针契约在 `backend-go/shared/platform/accounttest/exactkeyprobe/types.go`；调度 jitter 在 `backend-go/shared/platform/schedulejitter/jitter.go`；账户补丁与管理面在 `backend-go/projects/gateway/internal/accounts/`；系统账户限制在 `backend-go/projects/gateway/internal/authsys/`；schema 在 `backend-go/projects/maintenance/internal/schema/`。J1 输入来自 PG 直读与 outbox。
## 1. 背景与目标

部分 AI 账户处于"临期 + 极不稳定"形态：频繁被后台确认落入持久冷却态（`temporary_unavailable`），而现行恢复节奏是全局统一档——真实上游尝试的非成功结果（`upstream_failure` 与 `upstream_http_failure` 二元归一）统一按 `3`、`6`、`12`、`24`、`48` 秒快速道推进，第 6 轮起进入 `60` 秒慢速道（jitter 后 30–90 秒），超过最大恢复观察窗（默认 12 小时）降为 1 小时长期道；无真实上游尝试的本地任务故障另按 `30` 秒基数、封顶 15 分钟顺延。对存活窗口本来就有限的临期账户，这套节奏意味着"还活着的时间被恢复检测延迟吃掉"。

本文定义一个按账户显式标记的**恢复道加速档**，展示名"特供"：

- **目标**：特供账户在**具备合法冷却 fence 且被归类为冷却复测的持久冷却任务**中，复测更密、候补扫描更靠前（大积压下不被 LIMIT 饿死）、不被短观察终态提前打死；用户显式限流/停用等无 fence 状态不在目标范围内。
- **非目标**：不改变 `/v1` 请求调度、候选资格和路由结果；不降低复活证据标准；不以改变普通账户节奏为代价（特供只作用于被标记账户，普通账户节奏由全局冷却复测契约决定）；不加速 gateway 运行态道（`precheck_pending` / `runtime_degraded` / `latency_degraded`，二期另议）；不加速 Key 级恢复；不加速 `pending_test` 激活检查。

## 2. 术语与命名

| 术语 | 值 | 说明 |
| --- | --- | --- |
| 特供 | `expedited recovery` | 账户属性标记，非账户状态 |
| 账户列 | `accounts.expedited_recovery_enabled` | `integer NOT NULL DEFAULT 0 CHECK (IN (0, 1))`，与 `temporary_unavailable_continuous_probe_enabled` 同构 |
| 用户限制列 | `system_accounts.expedited_account_limit` | `integer NULL CHECK (BETWEEN 0 AND 100)`；NULL 语义为默认值 3（读侧 `COALESCE` 归一，不写回） |
| API 字段 | `expeditedRecoveryEnabled` / `expeditedAccountLimit` | 驼峰，与现有补丁字段一致 |
| 共享契约字段 | `Eligibility.ExpeditedRecovery`（JSON `expedited_recovery`） | 随输入 JSON 冻结传播，见 §6 |

## 3. 使用限制

特供只加速 jobs 冷却复测，使用固定档位。gateway 运行态探针保持原节奏。特供由用户设置和取消，无独立过期时间。只有来源匹配的 `complete_success` 才能恢复账户。
名额按系统账户计算，默认 3，范围 0–100。授权实例也占用名额。0 表示禁止新增和重新启用，不清除存量标记。克隆和导出不携带特供标记，导入含 `expeditedRecoveryEnabled` 的条目按未知字段拒绝，不落库。

## 4. 边界契约

| 边界 | 契约 |
| --- | --- |
| 调度边界 | 不改变 `/v1` 请求调度、候选资格和路由结果；只改变 jobs 恢复扫描在冷却类内部的候选排序与恢复探针节奏。`accounts.status`、`schedulable`、账户排序、超级优先、降级备用、会话亲和的任何比特都不受特供影响。 |
| 超级优先边界 | 可共存：超级优先只作用于 `/v1` 候选排序，特供只作用于 jobs 冷却复测，两者互不读取、互不覆盖；同一账户可同时开启。特供不得被展示或实现为调度优先级，也不改变超级优先排序。 |
| 锁死边界 | 可共存：锁死判死结算写入 `temporary_unavailable` + 合法冷却 fence 后，由特供加速复测；特供不改变锁死死亡窗口、死期结算、切号否决与锁死状态保留。特供不把后台探针成功当作锁死窗口的存活证据，也不提前解除锁死。 |
| 证据边界 | 复活条件不变：匹配来源 `complete_success`；`upstream_http_failure` / `unknown` 的语义与现行完全一致（HTTP 失败在 7 天观察窗内按与 transport 失败一致的失败快速道复测，满窗后的下一次 HTTP 失败结果按上位设计写 `cooldown_retest_http_failure_timeout`；unknown 不计数不推进）。特供不新增任何"成功"形态，也不豁免 HTTP 失败终态。历史存量 `framing_complete_neutral` 在读取侧归一为 `upstream_http_failure`。 |
| 状态覆盖边界 | 特供只作用于**已具备合法冷却 fence、且被归类为冷却复测任务的** `temporary_unavailable` / `rate_limited`（`nextDue` 对两类同判据，无合法五元 fence 即不进入复测）。用户显式限流/停用状态没有冷却 fence，本就不进入冷却复测：特供不得使其进入，也不得被无关 transport 复测接管（沿用上位设计的用户显式状态来源保护）。`pending_test` 激活检查（含 24 小时 `account_activation_check_timeout`）、`error` 终态的人工恢复、Key 级冷却复测不加速。 |
| 授权实例边界 | 特供标记打在授权实例自己的 `accounts` 行上，名额计入被授权方系统账户（见 §3）；来源账户的特供不传染实例，实例特供不回写来源（与"来源可用性参与 `effectiveAvailability`、运行态不回写"的既有授权边界一致）。 |
| 名额边界 | 默认 3；`expedited_account_limit = 0` 表示该用户**禁止新增/重新启用**特供（语义有意不同于 `aiAccountLimit` 的"0 = 不限制"，见 §3）。已有特供标记按"上限下调不回溯"保留，直至用户显式取消；管理员可调范围 0–100。设置特供走"事务 + 锁 + 计数"校验（§9）；取消特供无条件允许、不校验。 |
| 手动模式边界 | 账户级「后台自动探测」总开关关闭（手动模式，见 [AI 账户后台自动探测总开关设计](AI账户后台自动探测总开关设计.md)）的账户特供不可用：进入手动模式时自动取消并释放名额，手动模式下重新设置返回 400；重新开启总开关后不自动恢复特供，需按名额重新申请。 |
| 展示边界 | 特供徽章只表达"恢复道加速"，不表达账户健康、可用性或调度优先级；前端不得把特供渲染成"优先调度"或"状态正常"。管理员下调名额造成存量超限时，列表必须可见地展示"已超限"（§9）。 |
| 观察边界 | 特供改变的是调度节奏与优先级，全部参数可从代码与日志核对；审计日志必须能区分"用户开了持续探针"与"特供视同持续探针"两种来源。 |
| 时间语义边界 | 本文所有间隔均为**基准值**，实际生效值 = 基准值 + 全局被动 jitter（`schedulejitter.Delay`：<1 分钟间隔窗口 ±interval/2，1 分钟–1 小时窗口 ±30 秒，且恒不等于基准值）。本文不引入特供专属 jitter 策略；量化承诺一律按"基准值（jitter 后区间）"表述。 |

## 5. 行为契约：特供档位表

现状参数均见 `backend-go/projects/jobs/internal/accounthealth/scheduler.go` 与 `direct_input_reader.go`；特供在每个账户的探针输入装配点生效，契约见 §6。

| 行为点 | 现行（全部账户） | 特供档位 | 实现落点 | 理由 |
| --- | --- | --- | --- | --- |
| HTTP 失败复测节奏 | 与 transport 失败完全一致（成功 / 非成功二元）：第 1–5 轮 3/6/12/24/48 秒，第 6 轮起进入下表慢速道；不再按 30 秒基数翻倍并封顶 15 分钟 | 不单独设档：与 transport 失败同走失败快速道与慢速道（第 6 轮起基准 **15s**，jitter 后 7.5–22.5 秒） | `applyCooldownDecision` 对 `upstream_http_failure` 复用失败计数与快速道 | HTTP 失败不再是慢道，此项特供收益收敛为慢速道加速 |
| 失败慢速道 | 连续失败 >5 轮后固定 60s（jitter 后 30–90s） | 基准 **15s**（jitter 后 7.5–22.5s） | `cooldownSlowRetryDelay` 按 `Eligibility.ExpeditedRecovery` 分支 | 持续失败的特供号保持高压复测，不因失败次数而松弛 |
| 长期降频道 | 超过最大恢复观察窗（设置 `cooldownAccountRetestMaxBackoffHours`，默认 12h）降为 1 小时/轮（jitter 后 30–90 分钟）；`upstream_failure` 与 `upstream_http_failure` 同判 | **不降频**，保持特供节奏 | `applyCooldownDecision` 长期道分支按 `ExpeditedRecovery` 跳过 | 12 小时降频对临期账户无意义；探针密度已有名额约束兜底 |
| 有界观察 10 分钟 `error` | 未开持续探针的 `temporary_unavailable` 在独立 transport 失败（`upstream_failure`）超过 10 分钟有界观察写 `cooldown_retest_limited_probe_timeout`；`upstream_http_failure` 不触发终态 | **视同持续探针**，不适用 | `boundedCooldownRemaining` 判定追加 `ExpeditedRecovery` | 见 §3 |
| 7 天观察超时 `error` | transport 失败写 `cooldown_retest_observation_timeout`；满窗后的 HTTP 失败结果写 `cooldown_retest_http_failure_timeout` | **保留** | 不改 | 防无限烧探针的停损（§3） |
| 失败初始退避 | 3s 基准（jitter 后 1.5–4.5s） | 不变 | 不改 | 首轮复测已经够快 |
| 失败指数退避 | 3s 起每轮 ×2 | 不变 | 不改 | 特供只改慢速道基准 |
| 本地任务故障顺延基数 | 30s 基准（jitter 后 15–45s），仅用于 `probe_task_failure` / `unknown` 等无真实上游尝试的本地故障 | 不变 | 不改 | 本地故障不是账户可用性证据，保持慢速有界重排 |
| 候补扫描排序 | 冷却类内按 `cooldown_until` ASC | 冷却类内特供账户**最优先层**，层内仍按 `cooldown_until` ASC | `directInputCandidatesSQL` ORDER BY | 大积压 + LIMIT 下特供不被饿死；名额大小不改变排序规则，普通账户受影响的边界与实际候选数见 §10 第 5 项 |
| `pending_test` 激活 | 全局第一优先类，5 分钟失败重试，24h 终态 | 不变 | 不改 | §3 |
| active 常规巡检 | 全局设置（默认 1 小时） | 不变 | 不覆盖 `HealthIntervalMS` | 特供管"恢复快"，不管"巡检勤"，控制探针成本 |
| jitter | 全局被动 jitter | 不变 | 不改 | §4 时间语义边界；特供账户 due 由各自冷却时点天然错开，全局被动 jitter 已提供非零偏移——该决策与名额数无关，不因名额调大而改变 |

**量化效果**（含 jitter 上下界）：特供剩余收益 = 持续失败 15s 高压复测（7.5–22.5 秒/轮）+ 跳过 12 小时降频 + 绕开 10 分钟有界终态；复活检测最坏延迟普通账户也已约 **90 秒**（慢速道基准 60s + 上界 jitter 30s），特供账户 7.5–22.5 秒/轮。

## 6. jobs / shared 输入契约（新增字段与传播链）

现行 `exactkeyprobe.Input` 是 PG 直读与 outbox 任务契约（`exactkeyprobe.Input` JSON 序列化 → worker 反序列化）；`Schedule` 随输入版本冻结，`Eligibility` 是随输入冻结的业务状态快照。特供沿既有形态扩展，共两处 shared 字段变更：

1. **`Eligibility.ExpeditedRecovery bool`，JSON `expedited_recovery,omitempty`**（`exactkeyprobe/types.go`）。消费点三处，全在 `scheduler.go`：慢速道 15s 分支、长期道跳过、有界观察绕开。放在 `Eligibility` 而非 `Schedule` 的理由：它是"该账户是什么"的事实布尔（与 `TemporaryUnavailableContinuousProbeEnabled *bool` 同类），而行为数值继续走 `Schedule`。
2. **`Schedule.CooldownNeutralMaxMS` 按账户覆盖**，不新增字段：reader 装配输入时，特供账户写 `60_000`，普通账户维持现行 `900_000`。`Schedule` 随输入版本冻结的既有语义仍成立；对账户行配置发生变更的输入，先由 §6.3 新鲜度门拒绝旧输入，再由下一轮 reader 生成新档位，避免旧配置在门后继续发出探针。v3.5 起 HTTP 失败结果不再读取该字段（改走与 transport 失败一致的失败快速道），该覆盖只约束无真实上游尝试的本地任务故障顺延上限；字段与装配保持不变。
3. **执行前新鲜度门（新增通用机制，本设计的动机案例是特供）。** 现行 PG 直读/outbox 输入默认 TTL 为 24 小时（`JUHE_AI_ACCOUNT_HEALTH_INPUT_TTL_MS`，`config.go` 默认 24h、钳制 1 分钟–7 天），`validateScheduledInput` 只校验 `ExpiresAt`——特供开关变更后，已生成的旧输入在 TTL 内仍会通过校验并照常发出**旧档位**上游探针，只是结果在写回时被 fence 拒绝。

   - 门必须落在两条真实 dispatch 路径的 `ExecuteInputProbe` 之前：定时输入的 `prepareScheduledInput`，以及显式探活请求的 `runExplicitRequest`。两者都在签名验证与 `validateScheduledInput` 通过后，按 `input.AccountID` 重读 `accounts.config_revision` 单列，与 `input.ConfigRevision` 不一致即拒绝上游调用。
   - 对定时输入，拒绝结果不写回 `account_health_current_state`、不改变账户失败计数、不推进退避，记录 `input_stale_before_dispatch` 诊断事件；下一轮由数据库 reader 重新装配。对显式请求，允许沿用现有请求终态落库以消费该请求，但同样不得写回账户健康状态或失败计数。
   - **作用域**仅是 `accounts` 行配置（包括特供标记）；它不覆盖全局调度设置或其他未进入 `config_revision` 的配置。若将来要求全局设置变更也立即失效，必须把对应 settings revision 纳入输入 JSON 并纳入同一门，不能把本门的账户行复核当作全局保证。
   - **线性化点与竞态边界**：门的线性化点是 freshness SELECT 成功返回后、构造上游请求前的最后一次判定。补丁事务在该点之前提交，必须拒绝旧输入；补丁在该点之后提交，可能与上游请求并发，允许请求已发出，但写回仍须由现有 fence 拒绝。若产品要求“任意补丁提交后绝不发出旧请求”的更强保证，需要账户级 dispatch lease/锁，超出本设计范围。
   - **读失败或账户不存在按失败关闭**：不能把数据库错误当作新鲜，也不能继续上游请求；记录 `input_freshness_unavailable`，不写回账户状态、不计失败。PG 直读 reader 模式下当前输入结束并由下一轮重新装配，旧输入不得原样重试；每轮拒绝上游调用并对诊断限频。该结果是本任务已处理的 skip/terminal，不得作为本轮首个错误阻断其余账户，也不得把 freshness 拒绝当作可重试的上游失败。
   - 该门是所有账户行配置变更的通用保护，非特供专属；成本为每任务一次主键单列 SELECT，相对一次真实上游探针可忽略。
   - **执行前检查**：① 新鲜度查询落在 PG 直读 reader 的 `LoadAccountConfigRevision`（业务库连接面），由 `NewRunnerWithDirectInputReader` 注入 Runner——不落在 jobs Store（PG 模式下 jobs Store 对业务库无读权限），不改变上文门的位置与拒绝语义；② J1 输入唯一来源为 PG 直读与 outbox，陈旧输入的上界由输入 24h TTL 兜底。

**传播链（实施必须逐环落位）**：

```text
PG reader    directInputCandidatesSQL 增列 a.expedited_recovery_enabled
  → scanDirectCandidate / directCandidate 增字段
  → 输入装配：Eligibility.ExpeditedRecovery = 列值；
              Schedule.CooldownNeutralMaxMS = 特供 ? 60_000 : 900_000
  → input JSON（expedited_recovery 随 Eligibility 自动序列化）
  → worker 反序列化
  → 执行前新鲜度门（config_revision 复核，§6.3）
  → scheduler 三处消费（慢速道 / 长期道 / 有界绕开）
```

单一 compose 形态 gateway/jobs 同包发布，无跨版本 skew 窗口；输入 JSON 字段为加法变更，新旧输入可在同一发布窗口共存。排障字段（错误码、诊断、`account_health_cooldown_*` 日志）需携带 `expedited` 维度以便区分来源。

## 7. 存储与 schema 变更

1. **PG**（`pg_schema_business_tables.go`）：
   - `accounts` 建表 DDL 增 `expedited_recovery_enabled integer NOT NULL DEFAULT 0 CHECK (expedited_recovery_enabled IN (0, 1))`（照 `temporary_unavailable_continuous_probe_enabled` 同位置）；
   - **`new_accounts` / `old_accounts` 触发器 ROW 投影两处清单同步加列**（该 ROW `IS DISTINCT FROM` 比较是 accounts 变更检测投影，漏加任一侧会导致该列变更不触发投影）；
   - **`accounts` 既有库守卫（BUG-0305）**：`ALTER TABLE accounts ADD COLUMN IF NOT EXISTS expedited_recovery_enabled integer NOT NULL DEFAULT 0 CHECK (expedited_recovery_enabled IN (0, 1))`——CREATE TABLE 只救新库，存量 PG 库（生产与开发主库）缺它时新二进制启动契约校验缺列 fail-closed 崩溃循环；"probe 列无 ALTER"的先例不成立（该列先于存量库存在，新列没有这个前提）。
   - `system_accounts` 建表 DDL 同步增加 `expedited_account_limit integer CHECK (expedited_account_limit BETWEEN 0 AND 100)`，既有库再照 `ai_account_limit` 模式执行 `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`。
2. 两列进 contracts 契约清单与 bootstrap 守卫测试（加列后守卫早退的幂等断言）。
3. maintenance bootstrap 加法幂等，随 `--ensure-schema` 生效，**无独立迁移命令、无新增环境变量**。

## 8. API 与交互

**账户侧（`PATCH /api/accounts/{id}`，照 `temporaryUnavailableContinuousProbeEnabled` 全链路）**：

1. 请求：`patchBody` 严格白名单增 `expeditedRecoveryEnabled`（bool）；`expectedConfigRevision` 乐观锁照旧必填。账户创建通道（`createBody` 白名单，routes.go:900 一族）同步接受该字段并执行同一名额校验。
2. 响应：列表与详情投影（`m11_reads.go` 一族）增 `expeditedRecoveryEnabled`；列表按归属人上限与当前计数派生"已超限"展示位（§9）。
3. 权限：沿用账户编辑权限面（归属人或 `CanAccessAll` 管理员），不新增权限点。
4. 写入语义：字段变更随补丁事务无条件 `config_revision = config_revision + 1` 与 `updated_at`（patch.go:1216 既有行为）；**不进入 `accountPatchGatewayRuntimeFields`**——特供的消费方是 jobs 恢复道，无需 gateway 运行态失效；进行中复测的迟到结果因账户 `ConfigRevision`（授权实例另含来源 `SourceConfigRevision`）CAS 校验按"未变更"返回，下一轮候选扫描从实时行值重建输入即按新档位执行（验证项 §11.4 锁定该断言，不要求 bump `account_health_jobs_input_versions`——该版本表是输入代次，由 create/delete 维护，与配置变更传播无关）。
5. 审计：变更进既有补丁审计与 `PatchChange` 记录；账户侧错误沿用 `ValidationError` 并由 accounts 路由返回 HTTP 400，至少区分“名额已满”和“值不在 0–100”的消息/日志原因（内部可使用 `expedited_account_limit_reached` / `expedited_account_limit_invalid`），不得返回成功或静默降级为不设置。
6. **克隆 / 导出 / 导入**：一律不携带该字段（§3）。克隆副本、导入创建的账户恒为未标记；导出载荷不含 `expeditedRecoveryEnabled` 键。
7. **批量编辑**：当前 `accountstransfer` batch-edit 字段白名单不加入该字段；载荷若提交该字段按既有“不支持字段”错误拒绝，不得把逐账户名额校验隐式扩展成批量绕过。若未来要开放批量设置，必须在同一系统账户锁内按整批启用增量一次性校验并定义部分成功/全量回滚契约。

**系统账户侧（编辑系统账户，`authsys` 一族，照 `aiAccountLimit`）**：

1. 请求/响应：`expeditedAccountLimit`（响应为 `int|null`；请求采用三态：字段缺省=不修改，显式 `null`=清除覆盖值并恢复 NULL/默认 3，整数=设置 0–100；值为 0 时禁止新增/重新启用，存量标记不回溯清除）；store `store_accounts.go` 读写列、owner_gate 投影列同步。
2. 校验：非空时必须为 0–100 整数；审计与 `updated_at` 沿用系统账户补丁既有链路。
3. 前端：系统账户编辑弹窗"用户限制"区增"特供账户上限"输入框，占位说明"默认 3，0 = 禁止新增/重新启用"。
4. 账户列表：行操作"设为特供 / 取消特供"；特供徽章；状态卡片在特供账户上展示加速节奏摘要（例如"特供恢复：持续失败复测基准 15 秒，实际 7.5–22.5 秒"），不得表述为调度优先级。
5. 个人信息：`GET /__aisys__/api/auth/profile` 响应新增 `effectiveExpeditedAccountLimit`（`{limit, source=global|user}`；覆盖 → `source=user`，NULL → 内置默认 3、`source=global`，`0` 语义为禁止新增/重新启用），个人信息页「账户上限」卡片向归属用户只读展示其名额与来源，契约见 [接口契约与权限矩阵](接口契约与权限矩阵.md)「auth/profile」。

## 9. 名额校验与并发（精确契约）

- **计数口径**（有意偏离 `aiAccountLimit`，见 §3）：

```sql
SELECT COUNT(*) FROM accounts
WHERE system_account_id = ?        -- 归属系统账户（授权实例行的归属即被授权方）
  AND deleted_at IS NULL           -- 软删不计
  AND expedited_recovery_enabled = 1
-- 不过滤 status：停用/异常行仍占名额（标记是显式运维意图，
-- 按 status 过滤会被"先停用再新设"绕过）
```

- **校验时序**：设置 `expeditedRecoveryEnabled = true` 的补丁事务内，先读归属行并加写锁（PG `LIMIT 1 FOR UPDATE`，照 `assertAiAccountCreationLimit` 的 `s.forUpdate()` 模式），再执行上述计数；`COALESCE(expedited_account_limit, 3)` 为上限，`0` 直接拒绝新增/重新启用；计数 ≥ 上限时整体回滚并返回上限错误。创建通道必须在同一事务内计入本次待插入行（或等价地使用 `当前计数 + 本次请求增量`），不得先校验后插入造成超卖；已是特供的补丁幂等更新不重复占用名额。
- **上限下调不回溯**：管理员下调后，已设特供的账户保留标记，只是不能再新增；当上限为 `0` 时也按此规则处理，表示禁止新增/重新启用，不强制清除存量标记。**列表必须可见地展示"已超限"状态**（归属人上限 < 当前特供计数时，账户列表对双方都展示超限标记），不得静默。
- 取消特供不校验、无条件允许。

## 10. 风险与取舍

1. **上游风控**：特供号的非成功复测与 transport 失败同档，**第 6 轮起进入慢速道基准 15 秒（jitter 后 7.5–22.5 秒，单账户理论上界约 11,520 次探针/天）**。探针成本与风控压力必须按当前名额 N 评估（N 为该系统账户 `COALESCE(expedited_account_limit, 3)`，可配置到 100）：默认 N=3 时全池最坏约 3.5 万次/天（最小请求、走账户自有凭据）；N 调大则上界随 N 线性增长，调大名额即代表接受相应上游压力。文档与界面文案不承诺"特供能救活"，只承诺"复活会被最快发现"。
2. **临期终局**：特供不阻止死亡；7 天观察超时仍写 `error` 停损。特供的价值区间是"账户尚能复活的窗口期"。
3. **探针成本**：默认名额 3、常规复测路径（≤90 秒/轮）对探针池与 DB service 窗口可忽略；持续失败路径与更大名额按本节第 1 条的 N 上界评估，不由实现或文档宣称"可忽略"。约 11,520 次/天/账户是没有并发、限速、租约和上游拒绝等其他预算时的**策略路径理论最密上界**，实际吞吐只能更低；N=100 时单池理论上界约 1,152,000 次/天。
4. **误判不变性**：因证据标准未降，特供不会让坏号进入调度；加速的全部代价是探针密度。
5. **普通账户公平性**：扫描排序特供层只影响冷却类内部次序，类间槽位份额机制保留；普通账户的复测节奏参数不因特供改变（回归测试锁定）。大名额下（极端 N=100），普通账户可能因当轮实际入选的特供候选而延后出本轮扫描；设计上受影响幅度与该轮特供候选数同阶，不能把配置上限 N 直接当成每轮必后移的精确值，具体边界由 PostgreSQL 同 SQL 回归锁定。

## 11. 验证要求

实现时至少覆盖（Mock 优先，双方言）：

1. jobs `accounthealth` 单测：特供慢速道 15s、长期道跳过、有界 10 分钟 `error` 绕开；HTTP 失败结果与 `upstream_failure` 同走 3/6/12/24/48 秒快速道与慢速道（不按状态码分叉）；**普通账户回归**（第 6 轮起 60 秒慢速道、1 小时长期道仍生效、只有 transport 失败触发 10 分钟有界终态）；jitter 上下界断言按 §4 换算（60s → [30s, 90s]，15s → [7.5s, 22.5s]，3s → [1.5s, 4.5s]，且恒不等于基准值）。
2. 7 天观察超时对特供同样生效的终态测试。
3. reader：PostgreSQL 回归——新列读取、`Eligibility.ExpeditedRecovery` / `CooldownNeutralMaxMS` 装配正确；排序特供在冷却类内优先、激活类仍全局第一优先。
4. **特供变更传播**：补丁后下一轮扫描重建的输入携带新档位与新的账户 `ConfigRevision`；只有授权实例且存在来源账户时，相关来源版本才填入 `SourceConfigRevision`。旧代次输入的迟到结果按 fence 校验返回未变更。执行前新鲜度门（§6.3）必须覆盖“补丁在 freshness 判定前提交”这一时序（Mock 观测零上游请求、零状态写回、失败计数不变）；补丁在判定后提交的竞态允许请求已发出，但必须验证写回 fence 拒绝，不能把该时序写成绝对的零上游请求保证。
5. 输入 JSON 回路：`expedited_recovery` 随 Eligibility 序列化 → 反序列化无损。
6. gateway 补丁：默认上限 3、管理员调整生效、显式 `null` 清除覆盖值、`0` 禁止新增/重新启用、超限文案与事务回滚、并发双写不超卖（PG `FOR UPDATE` 语义真实驱动验证）、取消不校验、上限下调后列表"已超限"展示；审计与 `config_revision` 断言。
7. 克隆 / 导出 / 导入：克隆产物与导出载荷恒不含该标记；导入载荷含 `expeditedRecoveryEnabled` 键时按既有未知字段策略将**该条目标记失败且不落库**（`import.go` 未知键错误路径），不得新增"忽略未知键"特例。
8. schema：PG 建表 DDL + `new/old_accounts` 投影 + system_accounts `ADD COLUMN IF NOT EXISTS`；contracts 清单与守卫测试同步。
9. Mock AI 覆盖全链路：特供账户失败 → 持续不可用 → 复活，复活发现延迟显著小于普通账户；授权实例特供与来源账户隔离、实例计入被授权方名额。
10. 人工测试（账户测试按钮）对特供状态零副作用，与现行一致。
11. 新鲜度门专项：定时 `prepareScheduledInput` 与显式 `runExplicitRequest` 都在 `ExecuteInputProbe` 前执行门；补丁在门前提交时验证 `input_stale_before_dispatch`（零上游请求、零账户状态写回、失败计数不变；显式请求只允许写入自身终态以消费请求）；补丁在门后提交时验证允许请求竞态但 fence 拒绝账户状态写回；数据库读失败或账户不存在时按失败关闭，旧输入不得原样重试且诊断限频。
12. 批量编辑：提交 `expeditedRecoveryEnabled` 时按既有不支持字段错误拒绝；若将来开放，验证同一系统账户锁内按整批启用增量校验，且全量回滚/部分成功语义明确。

## 12. 文档同步清单（实现交付内完成）

| 文档 | 同步内容 |
| --- | --- |
| `docs/architecture/架构总览.md` | 账户运行态/恢复段落补特供一句（属性标记、只改变 jobs 恢复扫描排序与节奏，不改变 `/v1` 调度） |
| `docs/functions/AI账户运行态探针恢复设计.md` | 持久状态恢复/冷却复测段补特供覆盖档引用与来源区分 |
| `docs/functions/账号健康检测设计.md` | 探针节奏参数表补特供档 |
| `docs/functions/接口契约与权限矩阵.md` | 两个 API 字段、错误语义、权限面 |
| `docs/architecture/功能开发指导.md` | 字段与写入契约 |
| `docs/functions/PostgreSQL与Redis高性能模式设计.md` 与 schema 契约文档 | PG 列形状与 ensure 守卫 |
| `docs/architecture/frontend/README.md` | 列表操作、徽章、已超限展示、系统账户限制输入 |
| `docs/functions/README.md` | 权威功能索引、当前设计稿版本与“未实施/待终审”状态 |
| `docker/single-server/README.md`、`docs/deploy/部署指南.md` | schema 加列随 ensure-schema 生效，无额外命令、无新环境变量 |
| `backend-go/README.md` 或 jobs 执行契约文档 | 执行前 `config_revision` 新鲜度门的作用域、竞态线性化点、失败关闭与租约结束语义 |
