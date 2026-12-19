# Go 三项目架构基线

> 状态：架构落地第一阶段（项目边界与工程骨架），不代表三个项目已经完成业务接管或生产切流。
>
> 本文是 Go 后续迁移的边界契约。F1/F2 已物理迁入 `jobs`，F3/F4 已物理迁入 `gateway`（原 F2 表监控组件已于 2026-10-14 随监控改造删除，jobs 域仅余 J3a，见 [Prometheus 指标暴露设计](../functions/Prometheus指标暴露设计.md)）；`backend-go` 根目录只保留工作区定义。一般新迁移的定时功能进入 `jobs`；J3b 是经方案 A 明确批准的例外：其管理入口、调度和投影与业务库 owner 同进程落在 `gateway`。当前 Gateway 已具备 J3b 的实现装配基线，但 Business 全量 handoff、三库回填、切换/回滚与 Node active-path-zero 尚未通过，不代表 J3b 已完成接管。存储形态自 2026-10-25 起为 PostgreSQL + Redis 唯一形态（SQLite / memory 本地模式已整体退役，见 [PostgreSQL 与 Redis 高性能模式设计](../functions/PostgreSQL与Redis高性能模式设计.md) 收口决策记录）。
>
> **终局补记（2026-09-30）**：上述迁移已全部完成——Node 后端已于 2026-09-05 全量清零（归档已移出仓库，git 历史可溯），Go 三项目为唯一后端实现，现行生产形态为国内单机 Docker go-only（部署配置见 `docker/single-server/`）。本文的项目边界、依赖方向、运行数据边界、并发任务优先级、发布配置契约与验收门（§1-§4、§6-§7）继续作为现行契约生效；§5"定时迁移顺序"是迁移期的历史规划存档，仅作过程溯源，不再是执行计划；文中其余 Node 共存期措辞（如"Node 尚未迁移时"）按历史背景理解。

## 1. 最终项目划分

| 项目 | 运行形态 | 负责 | 不负责 |
| --- | --- | --- | --- |
| `gateway` | 长驻 HTTP 服务 | 管理 API、公开 API、AI 接口桥接上游、请求鉴权、请求级业务处理；方案 A 下承载 J3b 完整 runtime/scheduler/projector | 一般定时扫描、统计批处理、离线迁移和历史回填 |
| `jobs` | 可独立部署的长驻定时服务 | 账号复制/探活、除 J3b 外的模型质量任务（明确不含 J3b）、统计聚合、定时保留清理及其他周期任务 | 对外业务 HTTP、AI 请求代理、一次性人工维护命令；J3b runtime、scheduler、listener、store 和 projector；OAuth 保活已随 2026-11-30 账户退场删除 |
| `maintenance` | 独立执行的一次性命令 | schema 校验/迁移、历史数据回填、重建索引、诊断、人工触发的清理和导出 | 常驻调度、对外 HTTP、请求链路业务逻辑 |

项目3按当前 Go 基线定义为 `maintenance` 控制面。它是一次性运维与数据工具，不是第三个常驻 worker；如果后续确认项目3需要承载其他长期职责，必须先修改本基线和模块边界，再迁移业务。

`jobs` 多副本部署时以 `background_job_leases` 的全局租约选主（2026-11-07 实施）：leader 执行全部常驻组件与周期任务，standby 只保留健康面、任务返回 `skipped`、组件阻塞在 leader gate；失租进程退出并由编排重启。现有 per-job `withLease` 继续保留为第二层防重。

三项目必须支持独立构建、独立配置、独立发布、独立重启和独立健康检查。一个项目退出、升级或依赖故障，不得通过进程内 import 或进程看护让另外两个项目被动退出。

当前 Node 网关与主业务尚未迁移时，Go `gateway` 不是 `jobs` 的服务依赖；后台任务不得调用 Node 或 Go gateway。J3b 不属于该通用后台例外：其代码必须在 gateway 进程内完成，jobs 不得调用 gateway。其他任务只能使用本基线规定的稳定数据契约，或由当前业务 owner 单向推送的签名、版本化 jobs 输入协议。

## 2. 源码与依赖方向

```text
gateway       jobs       maintenance
   |            |             |
   +------------+-------------+
                |
          shared/contracts
```

- 三个项目各自拥有独立 `go.mod`、`cmd`、`internal`、测试和发布产物。
- 项目之间禁止直接 import：`gateway` 不得依赖 `jobs` 或 `maintenance`；`jobs` 不得依赖 `gateway`；`maintenance` 不得依赖前两个项目。受控例外共两项，均只暴露单一入口包、无自身业务逻辑，其余内部包仍不可被跨项目引用，并在回归脚本 go-project-boundary-regression.mjs 白名单同款收口：
  - 受控例外 1（2026-09-04 用户批准，X05 / BUG-0167-0168；登记于 gateway go.mod 与 maintenance/bootstrap 包注释）：`gateway` 组合根可 import `backend-go-maintenance/bootstrap`。原始用途是 SQLite 启动时的六库 ensure+seed 引导；2026-10-24/25 存储形态收口后运行时引导面已删除（schema 初始化唯一入口是 `juhe-ai-maintenance --ensure-schema`），该例外当前仅剩测试专用——gateway cmd 层测试经 `bootstrap.EnsurePostgres` 为 pgtestkit 隔离库注入 DDL（gateway go.mod 对 maintenance 的 replace 同步保留测试面），生产路径不触发。
  - 受控例外 2（2026-10-06，BUG-0182 统计缓存离线重建 CLI；登记于 maintenance go.mod 与 jobs/statsrebuild 包注释）：`maintenance` 的 `rebuild-usage-stats` 子命令可 import `backend-go-jobs/statsrebuild`，以复用 jobs `internal/statsagg` 的聚合口径重建统计缓存（BUG-0182 建议方案明确禁止第二套口径实现）；该包只暴露重建编排入口，聚合、游标与窗口阶段全部委托 `internal/statsagg`，自身不含口径 SQL。
- 共享代码只能进入明确的、无业务编排的库，例如 DTO、枚举、错误码、协议版本和稳定 ID 规则。共享库不得反向 import 任一项目，也不得放入“万能 service”“跨项目 repository”或隐含 owner 的全局状态。
- 数据库驱动、HTTP client、日志、配置解析、租约和并发工具优先复用已有经过验证的 Go 基础设施；抽取共享实现前先检查现有 `backend-go/projects/*/internal`、`shared/platform` 能力和已选官方/成熟开源库，不能因项目拆分各写一套。
- 业务表 schema、Store 和 owner 仍按完整功能归属项目；共享库不拥有业务数据。跨项目只通过稳定的数据库契约、外部协议或一次性维护输入交互，不通过 Go 包调用对方 service。

工程骨架位于：

```text
backend-go/
  go.work                        # 本地同时开发全部模块，不作为发布依赖
  shared/contracts/              # 非部署库，仅放跨项目稳定契约
  projects/gateway/              # 独立 Go 项目
  projects/jobs/                 # 独立 Go 项目
  projects/maintenance/          # 独立 Go 项目
```

## 3. 运行和数据边界

### `gateway`

- 只处理请求生命周期内的工作：鉴权、业务事务、上游协议适配、响应和必要的热状态。
- 调度内核（候选选择、排序、过滤、重试、超时）只接受通用参数（优先级、熔断状态、超时预算、重试预算、通用排除集），不感知客户端画像与供应商身份；客户端与供应商差异只存在于协议适配层与用户显式配置，来源避让等画像侧信号先由准备层固化为通用调度排除集与有序分派段。
- 一般不启动业务定时器；方案 A 的 J3b scheduler 是显式注册、可取消、可观测的唯一例外，且不得导入 `jobs` 的内部实现。不在请求结束后偷偷启动无 owner 的 goroutine。
- 代理绑定边界（2026-12-18 关系反转后）：AI 账户只接受 `proxyPoolId`（空=直连），请求体出现 `proxyProfileId` 在解析入口显式 400 拒绝；代理档案通过 `poolIds` 绑定 0..N 个代理池（PATCH 三态：缺省不改 / `[]` 全解绑 / 数组替换），`GET /proxies/options` 只返回池项（`kind: 'pool'`，含 `memberCount/assignableMemberCount`）；池编辑器只调成员属性，`member-options` 已退役。网关运行时只保留「有效池成员」与「无绑定直连」两条路径，直连 profile 分支已清理；`gatewayruntimecache` 的 `ProxyProfileID` 键继续表示有效成员档案 ID（无绑定时为空）。余额输入身份摘要为 v3 六参（`providerCode`、`credentialFingerprint`、`configJSON`、`credentialIdentity`、`proxyPoolID`、`proxyMemberProfileID`），无绑定两段空串；既有 v2 摘要全部失效，下一轮查询自愈。
- 业务成功后产生的事实必须按对应功能契约持久化；需要异步处理的功能使用持久事实或明确的外部协议发现工作，不把进程内 channel 当作可靠队列。

### `jobs`

- 只注册周期任务和可恢复的后台执行。任务必须有稳定 ID、owner lease/单 owner 规则、取消上下文、超时、下一轮重试和可观察结果。
- 复制、探活、统计、窗口聚合和保留清理由这里逐项迁移。迁移一个完整功能后，Node 原 scheduler/worker 和旧 Go owner 必须退出活跃路径并归档，不做长期双写。
- 可实时的探活、账号检测和独立外部 I/O 按候选窗口直接 fan-out goroutine；统计按游标/批次并发；低优先级历史扫描和冷数据清理使用较小窗口，让位于实时任务。
- `jobs` 不提供通用业务 API。对已由 `jobs` 完整拥有的后台功能，允许提供受认证、精确路由的管理命令入口（例如 J3a）；J3b 不在此列，其入口和 runtime 由 gateway 在同一进程内提供。任何功能的入口都不得转发给 Node 或另一个 Go 项目，也不得演化为通用业务代理。
- `jobs` 直接向账户配置的上游执行轻量诊断，不经 Node 或 Go gateway。J3b 由 gateway 进程内直接向上游执行，其诊断入口不经过 jobs。两者都不实现未获授权的用户请求路由、配额或跨项目写回。
- PostgreSQL 使用稳定数据库契约（唯一存储形态）。`jobs` 绝不成为历史 Node SQLite 文件的第二 writer，也不以 Node/gateway RPC 为 fallback（该边界随 2026-09-05 Node 清零与 2026-10-25 存储收口成为纯历史约束，保留防止回归）。
- 账户健康探针输入在派发上游前执行 `accounts.config_revision` 新鲜度门（2026-10-10 起，随 AI 账户特供快速恢复通道落地，对所有账户行配置变更通用）：输入 JSON 校验与 TTL 校验通过后、构造上游请求前按 `input.AccountID` 重读账户 `config_revision`，与 `input.ConfigRevision` 不一致即拒绝上游调用。查询落在 PG 直读 reader 的 `LoadAccountConfigRevision`（业务库连接面），由 `NewRunnerWithDirectInputReader` 注入 Runner，不经 jobs Store（2026-10-24/25 存储收口后输入源恒 PostgreSQL 直读业务库；原 sqlite 直读臂、files 文件输入后备通道与签名文件通道已分别随存储收口和 2026-11-28 A02 退役，相关 env 一并退役）。作用域仅是 `accounts` 行配置，不覆盖全局调度设置；线性化点是 freshness SELECT 返回后、构造上游请求前，门后提交的补丁竞态允许请求已发出，写回由既有 fence 拒绝。数据库读失败或账户不存在按失败关闭（`input_freshness_unavailable`，不写回账户状态、不计失败，按账户 10 分钟限频）；定时路径拒绝记 `account_health_input_stale_before_dispatch` Warn 日志（零写回、零计数、零退避），显式请求路径以 `input_stale_before_dispatch` / `input_freshness_unavailable` 终态消费请求（audit-only，`account_health_current_state` 零写入）。完整契约见 [AI 账户特供快速恢复通道设计](../functions/AI账户特供快速恢复通道设计.md)。
- 代理相关后台路径随 2026-12-18 关系反转只保留池绑定/有效成员分支：余额自动探测、账号脱敏清理、延迟投影、模型目录与能力探测、授权版本失效等直连 `proxy_profile_id` 分支已清理（无池绑定账户按直连处理，绑定池账户无有效租约时按失败/重试语义处理，不静默回落直连）；后台余额探测输入摘要走 v3 六参，池绑定候选携带租约成员 ID，无绑定保持空串。

### `maintenance`

- 命令启动后完成一次明确工作并退出，必须支持 dry-run（若命令会写数据）或明确列出影响范围、失败位置和恢复方式。
- 只能调用共享契约和自己的 maintenance adapter；不能复用 `gateway`/`jobs` 的内部 service。
- 历史迁移、schema 校验、索引重建和审计/操作日志一致性修复都应有独立命令和报告，不放进常驻定时循环。
- 当前 schema 契约由 `shared/contracts` 统一声明：`SchemaRevision = 52`、`MinRequiredRevision = SchemaRevision`、业务契约 `business-postgres-gateway-v37`。revision 52 由 `internal/poolhealthretirement` 重装池标脏触发器、删除独立探测的三列与索引，需停写和全量备份，详见[部署指南 §9.2](../deploy/部署指南.md)。2026-12-18 代理池关系反转包含两个 `Destructive=true` + `RequiredBeforeStartup=true` 步骤，执行 SQL/DDL 全部收敛在 `internal/directproxymigration` 包（`ImplVersion=1`）：revision 50 `direct-proxy-account-pool-migration`（存量直连代理账户含软删行与家庭 `shared_config` 旧键迁移为共享单成员代理池、写粘性租约，单事务无映射表幂等，Preflight 阻断项 fail-closed）与 revision 51 `accounts-direct-proxy-binding-retirement`（删除 `accounts.proxy_profile_id` 列、互斥 CHECK、外键、索引并重装可用性/代理池 dirty 触发器收敛直连分支；`DestructiveTargets` 仅登记 `juhe_business.accounts.proxy_profile_id` 并由该包导出，`upgrade_steps.go` 与 `print-destructive-targets` 动态引用）。两步仅在 `contract`/`all` 相位执行，`expand` 被前置门禁 blocked；必须在停写/停服窗口一次完成 rev50、rev51 和 rev52 后再启动新版进程（rev51 删列后旧二进制按 contracts v35 清单 fail-fast，rev50 改写家庭 `shared_config` 后即进入旧二进制不兼容窗口）。rev50 会改写账户行/家庭 JSON 并新建池/成员/租约，定向 DROP 目标不覆盖数据改写，因此发布窗必须执行全量整库备份（`JUHE_AI_DEPLOY_FULL_BACKUP=1`）；回滚 = 恢复发布前全量备份 + 旧镜像，不可仅回退镜像。结构定义收敛点与冻结历史触发器保护见 [代理池设计](../functions/代理池设计.md) 与 [升级兼容与迁移账本设计](../functions/升级兼容与迁移账本设计.md) revision 50–52 条目。

## 4. 并发和任务优先级

Go 不复刻 Node 的事件循环、worker thread 或低并发队列。goroutine 是默认执行单元，但“并发多”不等于“无边界”：边界来自真实资源和正确性。

1. 先按独立 I/O、独立账户、独立上游、独立文件或独立批次识别 fan-out 单元，再直接使用 `context` + goroutine（必要时使用已选 `errgroup`）并汇总结果。
2. 不设置迁移层全局小并发常量。按 PostgreSQL pool、HTTP transport、代理、FD、CPU、payload、上游 `429/503` 和任务 deadline 设置实际边界。
3. 实时探活和高价值可恢复任务优先获得并发和新鲜度；统计批处理受游标/窗口控制；低价值历史重建和冷数据清理可以慢，但不能阻塞实时任务。
4. 单条业务失败必须记录并返回该条失败；不能杀死整个 jobs listener。租约丢失、进程退出和不可恢复基础设施错误才进入项目重启边界。
5. 每个 goroutine 都必须属于项目生命周期或具体任务 context，具备取消、超时、幂等键和结果观测。禁止无 owner goroutine、无限内存 backlog、无限重试和静默 fallback。
6. 并发调优用吞吐、P95/P99、pool/锁等待、错误率、heap、goroutine、FD 和取消延迟证据决定；不能仅凭“goroutine 占用内存很小”跳过资源和依赖约束。

## 5. 定时迁移顺序

> 历史存档（2026-09-30 标注）：本节为迁移期规划，迁移已随 2026-09-05 Node 清零全部完成，以下顺序仅作过程溯源，不再是执行计划。

1. 先完成 `jobs` 项目骨架、任务 registry、生命周期、lease、指标和 SQLite/PostgreSQL Store 接入边界。
2. 按完整功能迁移 Node 定时域：先复制/探活等 jobs 域实时外部 I/O；J3b 按方案 A 在 gateway 内完成；再迁移统计窗口和聚合，最后低优先级维护/保留清理。
3. 每一项迁移先冻结字段、状态、幂等、租约、失败和恢复契约，再实现 Go job；Node 只保留生产者/读适配所需的最小边界。
4. 在 `jobs` 独立实例通过 SQLite 和 PostgreSQL/Redis 开发验证后，停止对应 Node scheduler/worker，验证无双 owner，再归档 Node 专属文件。
5. `gateway` 的业务 API、AI 桥接及方案 A 的 J3b runtime 按各自契约迁移；不得为了让 jobs 复用代码而把 gateway 业务 service 放进 shared。
6. `maintenance` 命令与常驻 jobs 分开验收；历史 blob、schema 和数据一致性修复不作为定时任务 fallback。

### 5.1 首批定时域优先级

| 优先级 | 当前 Node 角色/任务域 | 目标项目 | 迁移要求 |
| --- | --- | --- | --- |
| P0 实时 | `ops-worker` 账号复制、账号健康探活、冷却复测 | `jobs` | 先冻结状态机、lease、取消和上游超时；按账户/上游直接 fan-out，单账户失败隔离。模型检测按 J3b 方案 A 由 gateway 单进程 owner 承担 |
| P0 实时 | 授权到期扫描（OAuth token 保活已随 2026-11-30 账户退场删除） | `jobs` | 授权事实必须幂等；外部 I/O 与数据库写入分 lane，不能阻塞探活 |
| P1 批处理 | `stats-worker` 用量聚合、IP/分组统计、趋势和窗口刷新 | `jobs` | 以 cursor/window 增量读取，统计写入独立 owner；按窗口并发，不回请求路径实时汇总 |
| P2 冷任务 | retention、历史扫描、索引/派生数据重建 | `jobs` 或 `maintenance` | 周期清理进入 jobs；一次性重建/回填进入 maintenance；大批次可慢但必须可恢复、可报告 |

下列内容暂不随本次项目骨架迁移：F3/F4 已上线或切换前实现的主链路、网关请求处理、管理 API、AI 上游桥接和历史 Node 业务 worker。它们必须分别按照完整功能契约和 L1-L4 门禁迁移，不能把“已经有 jobs 模块”当作接管证据。

## 6. 发布和配置契约

- 配置按项目命名空间隔离：`JUHE_AI_GATEWAY_*`、`JUHE_AI_JOBS_*`、`JUHE_AI_MAINTENANCE_*`。共享数据库连接只在明确 owner 的项目中配置，不能通过“默认共享全部 env”隐藏依赖。
- 每个项目有独立 release、日志目录、健康/就绪端点、进程身份和重启策略。部署编排可以放在同一机器，但不能以同一进程或同一 supervisor 作为运行前提。
- `gateway` 的健康检查覆盖 HTTP/API 和上游桥接依赖；`jobs` 的健康检查覆盖 scheduler、lease、任务滞后和关键 Store；`maintenance` 以退出码和报告文件验收，不伪造长驻 health。
- 当前源码已将 F1/F2 放入 `jobs`、F3/F4 放入 `gateway`（原 F2 表监控组件已于 2026-10-14 随监控改造删除）；J3b 的目标 owner 由方案 A 改为 gateway。历史注记：原「由部署、健康、读回和回滚证据确认实际常驻 owner」的 Node→Go 切流门禁（business/J3b 切流语义 env 家族 + cutover evidence/readback 校验）已于 2026-09-30 随迁移完成整体退役，gateway 与 J3b 启动一律 auto-claim 业务库 owner，历史机制见 git 历史；除 J3b 外不把新定时功能放入 gateway。

### gateway 进程关停契约

- 三个 HTTP 监听按固定预算串行有界排空（`shutdownGatewayHTTPServers`）：主 system-api 端点 10s、J3b 管理别名 5s、回环 health 5s，随后回收各 Serve goroutine。HTTP 排空注册为最后一个 supervisor 组件（逆序 Close 最先执行），保证排空先于 F4 operationLease/operationStore 与 F3 auditStore 的租约释放与 store 关闭。
- 预算用尽（主端点 `Shutdown` 返回 `context.DeadlineExceeded`）是「有界排空、超预算截断」的既定结果，不是运行失败（2026-12-15 T355 裁决）：记一条 WARN `gateway_shutdown_drain_budget_exceeded`（字段 `budget`、`elapsedMs`、`activeConnections`）后继续有序关闭（回收主端点 Serve 结果 → J3b 管理别名 → health），主端点预算用尽本身不再导致非零退出。`activeConnections` 由主端点 `ConnState` 钩子按连接去重统计：连接首次进入 `StateNew`/`StateActive` 时加一，回到 `StateIdle`、被 `StateHijacked` 或 `StateClosed` 时减一，读数是预算用尽时仍在 New/Active 的连接数（空闲与 Hijacked 连接不计）。超预算的在途请求（流式转发单次 attempt 可达 1800s，主端点无写超时）随进程退出截断；不加 `Close` 强断，不调预算值。
- 运行失败（ERROR `gateway runtime failure` + exit 1，`failRuntime`）的判据：任一端点 Serve 异常返回（非 `http.ErrServerClosed`）、主端点 `Shutdown` 返回非预算用尽的错误（监听器关闭失败）、health 端点 `Shutdown` 的任何错误（含其 5s 预算用尽）。J3b 管理别名的 `Shutdown` 错误沿用既有行为忽略。走该路径时 supervisor 后续 Close（registry、F4/F3 租约释放与 store 关闭）被跳过；排空钩子只复用 composed 排空并尽力释放 F4 写租约，F3 写租约不在此路径释放，滞留到 TTL，由部署侧 acquire-wait 兜底。
- Hijacked 连接（realtime WebSocket）进入 `StateHijacked` 时即被标准库移出 `Shutdown` 等待表，不被排空等待，属 Go 语义；停机截断无关闭帧另见待办 T362。
- 部署宽限期必须大于三段预算之和（10s + 5s + 5s = 20s）：单机 compose `stop_grace_period: 30s` 满足；调整任一预算时必须同步核对宽限期。除 HTTP 排空外，supervisor 逆序 Close、`composed.Shutdown` 的组件钩子（各有界）与 main defer 链也占用同一宽限期，整体没有总预算；外部依赖异常时各钩子预算可累加，理论上存在被宽限期 SIGKILL 的残余风险（2026-12-15 T355 终审裁决 A：接受现状，不改代码，另见待办 T367）。

## 7. 验收门

- 三个模块可分别 `go test ./...`、构建和查看版本；模块间无直接 import。
- 新 jobs 任务有单元测试、取消/超时测试、单条失败隔离测试和 PostgreSQL 真实 smoke（存储测试统一经 pgtestkit 隔离库在真实 PG 上执行，PG 不可达时显式失败而非 skip；2026-10-27 测试链路治理起属授权外部链路——`JUHE_AI_TEST_EXTERNAL=1`，未授权 SKIP 不作通过证据、授权后行为不变，口径见[后端测试分层规则](../develop/后端测试分层规则.md) §3.6）。
- 迁移完成前必须保留旧 owner 的回切证据；迁移完成后扫描 Node 活跃 import、旧 queue/worker、双写和 fallback 引用均为零。（迁移期门禁的历史记录：迁移已于 2026-09-05 完成验收，切流门禁与回切证据机制已于 2026-09-30 清理退役。）
- 文档、启动器、Docker、systemd/launchd/PowerShell 和回归脚本必须以三项目边界为准；只更新代码不算架构完成。
