# Go 三项目架构基线

> 进程职责、模块依赖和运行边界以本文为准。划分依据见 [D-001](../decisions/D-001-Go三项目.md)。

## 1. 最终项目划分

| 项目 | 运行形态 | 负责 | 不负责 |
| --- | --- | --- | --- |
| `gateway` | 长驻 HTTP 服务 | 管理 API、公开 API、AI 接口桥接上游、请求鉴权、请求级业务处理；承载 J3b 完整 runtime/scheduler/projector | 一般定时扫描、统计批处理、离线迁移和历史回填 |
| `jobs` | 可独立部署的长驻定时服务 | 账号复制/探活、除 J3b 外的模型质量任务（明确不含 J3b）、统计聚合、定时保留清理及其他周期任务 | 对外业务 HTTP、AI 请求代理、一次性人工维护命令；J3b runtime、scheduler、listener、store 和 projector |
| `maintenance` | 独立执行的一次性命令 | schema 校验/迁移、历史数据回填、重建索引、诊断、人工触发的清理和导出 | 常驻调度、对外 HTTP、请求链路业务逻辑 |

第三个项目为 `maintenance` 控制面。它是一次性运维与数据工具，不是第三个常驻 worker；如果后续确认项目3需要承载其他长期职责，必须先修改本基线和模块边界，再迁移业务。

`jobs` 多副本部署时以 `background_job_leases` 的全局租约选主：leader 执行全部常驻组件与周期任务，standby 只保留健康面、任务返回 `skipped`、组件阻塞在 leader gate；失租进程退出并由编排重启。现有 per-job `withLease` 继续保留为第二层防重。

三项目必须支持独立构建、独立配置、独立发布、独立重启和独立健康检查。一个项目退出、升级或依赖故障，不得通过进程内 import 或进程看护让另外两个项目被动退出。

后台任务不得通过调用 gateway 获取业务状态。J3b 由 gateway 在进程内独占。jobs 只能使用稳定数据契约或业务方单向推送的签名、版本化输入协议。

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
  - 受控例外 1（gateway go.mod 与 maintenance/bootstrap 包注释）：仅 gateway cmd 层测试可导入 `backend-go-maintenance/bootstrap`，通过 `bootstrap.EnsurePostgres` 为 pgtestkit 隔离库注入 DDL。生产路径不触发，schema 初始化入口为 `juhe-ai-maintenance --ensure-schema`。
  - 受控例外 2（BUG-0182 统计缓存离线重建 CLI；登记于 maintenance go.mod 与 jobs/statsrebuild 包注释）：`maintenance` 的 `rebuild-usage-stats` 子命令可 import `backend-go-jobs/statsrebuild`，以复用 jobs `internal/statsagg` 的聚合口径重建统计缓存（BUG-0182 建议方案明确禁止第二套口径实现）；该包只暴露重建编排入口，聚合、游标与窗口阶段全部委托 `internal/statsagg`，自身不含口径 SQL。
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
- 一般不启动业务定时器； J3b scheduler 是显式注册、可取消、可观测的唯一例外，且不得导入 `jobs` 的内部实现。不在请求结束后偷偷启动无 owner 的 goroutine。
- 代理绑定边界：AI 账户只接受 `proxyPoolId`（空=直连），请求体出现 `proxyProfileId` 在解析入口显式 400 拒绝；代理档案通过 `poolIds` 绑定 0..N 个代理池（PATCH 三态：缺省不改 / `[]` 全解绑 / 数组替换），`GET /proxies/options` 只返回池项（`kind: 'pool'`，含 `memberCount/assignableMemberCount`）；池编辑器只调成员属性。网关运行时只保留「有效池成员」与「无绑定直连」两条路径；`gatewayruntimecache` 的 `ProxyProfileID` 键继续表示有效成员档案 ID（无绑定时为空）。余额输入身份摘要为 v3 六参（`providerCode`、`credentialFingerprint`、`configJSON`、`credentialIdentity`、`proxyPoolID`、`proxyMemberProfileID`），无绑定两段空串；既有 v2 摘要全部失效，下一轮查询自愈。
- 业务成功后产生的事实必须按对应功能契约持久化；需要异步处理的功能使用持久事实或明确的外部协议发现工作，不把进程内 channel 当作可靠队列。

### `jobs`

- 只注册周期任务和可恢复的后台执行。任务必须有稳定 ID、owner lease/单 owner 规则、取消上下文、超时、下一轮重试和可观察结果。
- 复制、探活、统计、窗口聚合和保留清理由 jobs 负责，禁止双写或多个执行方同时接管。
- 可实时的探活、账号检测和独立外部 I/O 按候选窗口直接 fan-out goroutine；统计按游标/批次并发；低优先级历史扫描和冷数据清理使用较小窗口，让位于实时任务。
- `jobs` 不提供通用业务 API。对已由 `jobs` 完整拥有的后台功能，允许提供受认证、精确路由的管理命令入口（例如 J3a）；J3b 不在此列，其入口和 runtime 由 gateway 在同一进程内提供。任何功能的入口都不得转发给另一个 Go 项目，也不得演化为通用业务代理。
- `jobs` 直接向账户配置的上游执行轻量诊断，不经 gateway。J3b 由 gateway 进程内直接向上游执行，其诊断入口不经过 jobs。两者都不实现未获授权的用户请求路由、配额或跨项目写回。
- 通过稳定数据库契约访问 PostgreSQL，不以 gateway RPC 为 fallback。
- 账户健康探针输入在派发上游前执行 `accounts.config_revision` 新鲜度门（适用于所有账户行配置变更）：输入 JSON 校验与 TTL 校验通过后、构造上游请求前按 `input.AccountID` 重读账户 `config_revision`，与 `input.ConfigRevision` 不一致即拒绝上游调用。查询落在 PG 直读 reader 的 `LoadAccountConfigRevision`（业务库连接面），由 `NewRunnerWithDirectInputReader` 注入 Runner，不经 jobs Store（从 PostgreSQL 直读业务库）。作用域仅是 `accounts` 行配置，不覆盖全局调度设置；线性化点是 freshness SELECT 返回后、构造上游请求前，门后提交的补丁竞态允许请求已发出，写回由既有 fence 拒绝。数据库读失败或账户不存在按失败关闭（`input_freshness_unavailable`，不写回账户状态、不计失败，按账户 10 分钟限频）；定时路径拒绝记 `account_health_input_stale_before_dispatch` Warn 日志（零写回、零计数、零退避），显式请求路径以 `input_stale_before_dispatch` / `input_freshness_unavailable` 终态消费请求（audit-only，`account_health_current_state` 零写入）。完整契约见 [AI 账户特供快速恢复通道设计](../functions/AI账户特供快速恢复通道设计.md)。
- 代理相关后台路径只保留池绑定/有效成员分支：余额自动探测、账号脱敏清理、延迟投影、模型目录与能力探测、授权版本失效等均按池绑定处理（无池绑定账户按直连处理，绑定池账户无有效租约时按失败/重试语义处理，不静默回落直连）；后台余额探测输入摘要走 v3 六参，池绑定候选携带租约成员 ID，无绑定保持空串。

### `maintenance`

- 命令启动后完成一次明确工作并退出，必须支持 dry-run（若命令会写数据）或明确列出影响范围、失败位置和恢复方式。
- 只能调用共享契约和自己的 maintenance adapter；不能复用 `gateway`/`jobs` 的内部 service。
- 历史迁移、schema 校验、索引重建和审计/操作日志一致性修复都应有独立命令和报告，不放进常驻定时循环。
- 当前 schema 契约由 `shared/contracts` 统一声明：`SchemaRevision = 52`、`MinRequiredRevision = SchemaRevision`、业务契约 `business-postgres-gateway-v37`。revision 52 由 `internal/poolhealthretirement` 重装池标脏触发器、删除独立探测的三列与索引，需停写和全量备份，详见[部署指南 §9.2](../deploy/部署指南.md)。代理池关系反转包含两个 `Destructive=true` + `RequiredBeforeStartup=true` 步骤，执行 SQL/DDL 全部收敛在 `internal/directproxymigration` 包（`ImplVersion=1`）：revision 50 `direct-proxy-account-pool-migration`（存量直连代理账户含软删行与家庭 `shared_config` 旧键迁移为共享单成员代理池、写粘性租约，单事务无映射表幂等，Preflight 阻断项 fail-closed）与 revision 51 `accounts-direct-proxy-binding-retirement`（删除 `accounts.proxy_profile_id` 列、互斥 CHECK、外键、索引并重装可用性/代理池 dirty 触发器收敛直连分支；`DestructiveTargets` 仅登记 `juhe_business.accounts.proxy_profile_id` 并由该包导出，`upgrade_steps.go` 与 `print-destructive-targets` 动态引用）。两步仅在 `contract`/`all` 相位执行，`expand` 被前置门禁 blocked；必须在停写/停服窗口一次完成 rev50、rev51 和 rev52 后再启动新版进程（rev51 删列后旧二进制按 contracts v35 清单 fail-fast，rev50 改写家庭 `shared_config` 后即进入旧二进制不兼容窗口）。rev50 会改写账户行/家庭 JSON 并新建池/成员/租约，定向 DROP 目标不覆盖数据改写，因此发布窗必须执行全量整库备份（`JUHE_AI_DEPLOY_FULL_BACKUP=1`）；回滚 = 恢复发布前全量备份 + 旧镜像，不可仅回退镜像。结构定义收敛点与冻结历史触发器保护见 [代理池设计](../functions/代理池设计.md) 与 [升级兼容与迁移账本设计](../functions/升级兼容与迁移账本设计.md) revision 50–52 条目。

## 4. 并发和任务优先级

goroutine 是默认执行单元，但“并发多”不等于“无边界”：边界来自真实资源和正确性。

1. 先按独立 I/O、独立账户、独立上游、独立文件或独立批次识别 fan-out 单元，再直接使用 `context` + goroutine（必要时使用已选 `errgroup`）并汇总结果。
2. 不设置迁移层全局小并发常量。按 PostgreSQL pool、HTTP transport、代理、FD、CPU、payload、上游 `429/503` 和任务 deadline 设置实际边界。
3. 实时探活和高价值可恢复任务优先获得并发和新鲜度；统计批处理受游标/窗口控制；低价值历史重建和冷数据清理可以慢，但不能阻塞实时任务。
4. 单条业务失败必须记录并返回该条失败；不能杀死整个 jobs listener。租约丢失、进程退出和不可恢复基础设施错误才进入项目重启边界。
5. 每个 goroutine 都必须属于项目生命周期或具体任务 context，具备取消、超时、幂等键和结果观测。禁止无 owner goroutine、无限内存 backlog、无限重试和静默 fallback。
6. 并发调优用吞吐、P95/P99、pool/锁等待、错误率、heap、goroutine、FD 和取消延迟证据决定；不能仅凭“goroutine 占用内存很小”跳过资源和依赖约束。

## 5. 后台任务优先级

| 优先级 | 任务域 | 所属项目 | 执行要求 |
| --- | --- | --- | --- |
| P0 实时 | 账号复制、账号健康探活、冷却复测 | `jobs` | 先冻结状态机、lease、取消和上游超时；按账户/上游直接 fan-out，单账户失败隔离。模型检测按 J3b 由 gateway 单进程 owner 承担 |
| P0 实时 | 授权到期扫描 | `jobs` | 授权事实必须幂等；外部 I/O 与数据库写入分 lane，不能阻塞探活 |
| P1 批处理 | 用量聚合、IP/分组统计、趋势和窗口刷新 | `jobs` | 以 cursor/window 增量读取，统计写入独立 owner；按窗口并发，不回请求路径实时汇总 |
| P2 冷任务 | retention、历史扫描、索引/派生数据重建 | `jobs` 或 `maintenance` | 周期清理进入 jobs；一次性重建/回填进入 maintenance；大批次可慢但必须可恢复、可报告 |

## 6. 发布和配置契约

- 配置按项目命名空间隔离：`JUHE_AI_GATEWAY_*`、`JUHE_AI_JOBS_*`、`JUHE_AI_MAINTENANCE_*`。共享数据库连接只在明确 owner 的项目中配置，不能通过“默认共享全部 env”隐藏依赖。
- 每个项目有独立 release、日志目录、健康/就绪端点、进程身份和重启策略。部署编排可以放在同一机器，但不能以同一进程或同一 supervisor 作为运行前提。
- `gateway` 的健康检查覆盖 HTTP/API 和上游桥接依赖；`jobs` 的健康检查覆盖 scheduler、lease、任务滞后和关键 Store；`maintenance` 以退出码和报告文件验收，不伪造长驻 health。

### gateway 进程关停契约

- 三个 HTTP 监听按固定预算串行有界排空（`shutdownGatewayHTTPServers`）：主 system-api 端点 10s、J3b 管理别名 5s、回环 health 5s，随后回收各 Serve goroutine。HTTP 排空注册为最后一个 supervisor 组件（逆序 Close 最先执行），保证排空先于 F4 operationLease/operationStore 与 F3 auditStore 的租约释放与 store 关闭。
- 预算用尽（主端点 `Shutdown` 返回 `context.DeadlineExceeded`）是「有界排空、超预算截断」的既定结果，不是运行失败：记一条 WARN `gateway_shutdown_drain_budget_exceeded`（字段 `budget`、`elapsedMs`、`activeConnections`）后继续有序关闭（回收主端点 Serve 结果 → J3b 管理别名 → health），主端点预算用尽本身不再导致非零退出。`activeConnections` 由主端点 `ConnState` 钩子按连接去重统计：连接首次进入 `StateNew`/`StateActive` 时加一，回到 `StateIdle`、被 `StateHijacked` 或 `StateClosed` 时减一，读数是预算用尽时仍在 New/Active 的连接数（空闲与 Hijacked 连接不计）。超预算的在途请求（流式转发单次 attempt 可达 1800s，主端点无写超时）随进程退出截断；不加 `Close` 强断，不调预算值。
- 运行失败（ERROR `gateway runtime failure` + exit 1，`failRuntime`）的判据：任一端点 Serve 异常返回（非 `http.ErrServerClosed`）、主端点 `Shutdown` 返回非预算用尽的错误（监听器关闭失败）、health 端点 `Shutdown` 的任何错误（含其 5s 预算用尽）。J3b 管理别名的 `Shutdown` 错误沿用既有行为忽略。走该路径时 supervisor 后续 Close（registry、F4/F3 租约释放与 store 关闭）被跳过；排空钩子只复用 composed 排空并尽力释放 F4 写租约，F3 写租约不在此路径释放，滞留到 TTL，由部署侧 acquire-wait 兜底。
- Hijacked 连接（realtime WebSocket）进入 `StateHijacked` 时即被标准库移出 `Shutdown` 等待表，不被排空等待，属 Go 语义；停机截断无关闭帧另见待办 T362。
- 部署宽限期必须大于三段预算之和（10s + 5s + 5s = 20s）：单机 compose `stop_grace_period: 30s` 满足；调整任一预算时必须同步核对宽限期。除 HTTP 排空外，supervisor 逆序 Close、`composed.Shutdown` 的组件钩子（各有界）与 main defer 链也占用同一宽限期，整体没有总预算；外部依赖异常时各钩子预算可累加，理论上存在被宽限期 SIGKILL 的残余风险（见待办 T367）。

## 7. 验收门

- 三个模块可分别 `go test ./...`、构建和查看版本；模块间除 §2 的受控例外外无直接 import。
- 新 jobs 任务有单元测试、取消/超时测试、单条失败隔离测试和 PostgreSQL 真实 smoke（存储测试统一经 pgtestkit 隔离库在真实 PG 上执行，PG 不可达时显式失败而非 skip；属于授权外部链路——`JUHE_AI_TEST_EXTERNAL=1`，未授权 SKIP 不作通过证据、授权后行为不变，口径见[后端测试分层规则](../develop/后端测试分层规则.md) §3.6）。
- 文档、启动器、Docker、systemd/launchd/PowerShell 和回归脚本必须以三项目边界为准；只更新代码不算架构完成。
