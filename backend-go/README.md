# Go 后端迁移层

## 项目拓扑

最终 Go 后端拆为三个可独立构建和部署的项目：

- `projects/gateway`：管理 API、公开 API 和 AI 上游桥接。
- `projects/jobs`：定时探活、复制、统计和周期维护。
- `projects/maintenance`：一次性 schema、迁移、回填、重建和诊断。

三个项目只共享 `shared/contracts` 和无业务编排的 `shared/platform`，互相禁止 import；唯一受控例外是 gateway（cmd 层测试专用）经 `maintenance/bootstrap.EnsurePostgres` 为 pgtestkit 隔离库注入 DDL（运行时 schema 引导已随 2026-10-24/25 SQLite 退役删除，唯一入口是 `juhe-ai-maintenance --ensure-schema`；登记于《Go 三项目架构基线》）。项目边界、并发和迁移顺序见 [Go 三项目架构基线](../docs/architecture/Go三项目架构基线.md) 与 [Go 开发手册](../docs/architecture/Go开发手册.md)。

`shared/platform` 还提供无业务的 `sqlpool` 生命周期/引用计数基础设施；gateway/jobs 只保留各自的 `pgx` opener 和项目薄适配层。`shared/platform/crossprocessstate` 是 gateway/jobs 共享的跨进程状态契约：键 shape（`juhe-ai:{<namespace>}:<entity>:<id>`）、账户级锁（SET NX PX + token compare-delete）与单调版本号（与 PG `config_revision` 同值的 max 写入 + 批量 MGET）；只放原语，不放业务判定，也不写 token/密码/完整凭据。`shared/platform/accountmodel` 是账户支持项/模型映射运行时解析的唯一实现（gateway 运行时、后台探针与人工测试共用；gateway `internal/accountmodel` 仅作兼容转发）。`shared/platform/upstreamhttp` 是跨项目的上游传输基础设施：统一直连与 HTTP(S)/SOCKS5(SOCKS5H) 代理、禁用环境代理、HTTP/2、响应头大小/超时、无重定向 client、SOCKS5 握手和有界响应体读取/排空。它不包含供应商协议、SSE、余额适配器、探测结果或重试策略。当前 `jobs` 的 J1 健康探活、J2 余额查询和 J3a 代理延迟/出口检测都使用该包；`gateway` 的 `/v1` 转发链生产上游 client 位于 `projects/gateway/internal/gatewaydispatch/gatewayupstream`（transport.go 等），`maintenance` 当前没有上游请求。

当前常驻入口是 `projects/jobs/cmd/juhe-ai-jobs` 与 `projects/gateway/cmd/juhe-ai-gateway`：

- `jobs` 运行 jobregistry 注册的探针/统计/retention 任务族与 J3a 代理延迟检测；原 F1 运行日志索引（2026-11-09）与 F2 表存储监控采样（2026-10-14）均已退役。
- `gateway` 承载管理面 `/__aisys__/api` 全部业务域、公开面 `/__aipublic__` 和 `/v1` 网关链；F3 原始审计日志、F4 操作日志的本机签名输入、读取与保留也在 gateway 内。Node 后端已于 2026-09-05 全量清零，对外 API 与 AI 桥接由 gateway 唯一承担。权威挂载矩阵见 `cmd/juhe-ai-gateway/compose.go`（同源引用先例见 `docs/functions/README.md` 头部）。

每个项目独立加载配置、Store、schema 和 owner lease。普通单条或单轮错误必须记录并由组件的下一轮处理；租约丢失和不可恢复基础设施错误只影响所属项目，由该项目的服务管理器重启，绝不通过进程内依赖影响另一项目。

## J3a/J3b PostgreSQL 一次性 bootstrap

`projects/maintenance` 的 `upgrade` 子命令（2026-10-30 P1 交付，[升级兼容与迁移账本设计](../docs/functions/升级兼容与迁移账本设计.md) §8/§9）是一次性升级编排入口：账本 `juhe_business.schema_state`/`schema_migrations` + 28 步骤注册表（复用各一次性命令内部函数，advisory 锁 `advisorylock.UpgradeOrchestration=7001002` 与 `--ensure-schema`/`--seed` 互斥）；显式触发、不自动升级，`upgrade --dry-run` 只读预演。`projects/maintenance` 的 J3a/J3b bootstrap 不是常驻服务，是现行生产初始化契约命令（`docker/single-server/README.md` 初始化序列：直接调用下列 `--apply-*` 命令时，PG 需先手工 `CREATE SCHEMA`，再由命令建表；若走 `upgrade` 编排，`j3a`/`j3b`/`account_balance` 三个 target 由编排器 `EnsureTargetSchema` 自动 `CREATE SCHEMA IF NOT EXISTS`，无需手工建）。J3a bootstrap 与 jobs runtime 共享同一 J3a PostgreSQL schema 契约：6 张 jobs 表、2 个索引、必需列的名称/类型/`NOT NULL`、主键/唯一约束均须匹配。maintenance 只做加法预置，不会创建 schema、改变 owner、`ALTER` 既有表、访问 `juhe_business`、调用 Node、写 Goose ledger 或作为 jobs runtime 的 fallback；apply 完成后命令会再次只读检查，缺项或结构不符时返回 `3`。jobs runtime 的 `Store.CheckSchema` 也会执行该结构 preflight，无法绕过 maintenance 后以同名畸形表启动。

```powershell
go run ./projects/maintenance/cmd/juhe-ai-maintenance --apply-j3a-proxy-latency-postgres --dsn 'postgres://<schema-owner-role>:<secret>@<host>:5432/<database>?sslmode=require'
```

J3b 专属 `juhe_j3b` schema 同序列执行（直接调用本命令同样要求先手工 `CREATE SCHEMA`；经 `upgrade` 时由编排器自动创建）：

```powershell
go run ./projects/maintenance/cmd/juhe-ai-maintenance --apply-j3b-model-check-postgres --dsn 'postgres://<schema-owner-role>:<secret>@<host>:5432/<database>?sslmode=require'
```

（原 J3b 专属 SQLite 库的 `--apply-j3b-model-check-sqlite` 命令与 `JUHE_AI_MAINTENANCE_J3B_SQLITE_PATH` env 已于 2026-10-24 随 SQLite 退役批物理删除，不再提供该引导路径。）

> **授权链路统一口径（2026-10-27 测试链路治理）**：本文各「显式 opt-in 真实 PG smoke」段（J3a bootstrap smoke、jobs runtime schema contract smoke 等；原 F1 runtime log adapter smoke 已随 F1 下架删除）均属授权外部链路：执行时必须显式带 `JUHE_AI_TEST_EXTERNAL=1`（唯一授权开关，属单次授权执行，不进日常回归）；未授权时这些 smoke 一律 SKIP，**SKIP 不作验证通过证据**。各 smoke 自身的 URL / REQUIRED 等门控变量继续有效，与该开关不互替。口径权威见 `docs/develop/后端测试分层规则.md` §3.6。

维护项目的真实 bootstrap 回归也是显式 opt-in，仅接受直连 `5432` 的一次性 `juhe_ai_sub2api_dev_j3a_` scratch，且要求管理员预先创建 `juhe_jobs` schema：

```powershell
$env:JUHE_AI_MAINTENANCE_J3A_BOOTSTRAP_SMOKE_URL = 'postgres://<schema-owner-role>:<secret>@<host>:5432/juhe_ai_sub2api_dev_j3a_<name>?sslmode=require'
go test ./projects/maintenance/internal/j3aproxylatency -run '^TestPostgresBootstrapSmoke$' -count=1
Remove-Item Env:JUHE_AI_MAINTENANCE_J3A_BOOTSTRAP_SMOKE_URL -ErrorAction SilentlyContinue
```

该测试要求 scratch 初始缺少全部 J3a 表/索引，成功后保留 schema 供管理员按生命周期销毁；不会自行创建或删除数据库/schema。生产应用连接、Secret 值、runtime owner 开关与发布授权不属于该命令。jobs runtime 的对应 opt-in 检查：

```powershell
$env:J3A_PG_SCHEMA_CONTRACT_SMOKE_URL = 'postgres://<schema-owner-role>:<secret>@<host>:5432/juhe_ai_sub2api_dev_j3a_<name>?sslmode=require'
go test ./projects/jobs/internal/proxylatency -run '^TestPostgresSchemaContractSmoke$' -count=1
Remove-Item Env:J3A_PG_SCHEMA_CONTRACT_SMOKE_URL -ErrorAction SilentlyContinue
```

它验证完整结构能被 runtime 接受、错误列会在启动 preflight 被拒绝；同样只适用于可销毁 scratch。

离线迁移按 owner 分开执行：F4 使用 `juhe-ai-gateway --migrate-operation-log-legacy-postgres`（原 `--migrate-audit-log-legacy-sqlite` / `--migrate-operation-log-legacy-sqlite` 两个 SQLite 形态命令已于 2026-10-24 随 SQLite 退役批物理删除）。离线模式必须显式传入 `--node-stopped --go-stopped --backup-confirmed`，不得和相应常驻 owner 并发运行。F1 运行日志的旧 SQLite 离线迁移命令 `--migrate-runtime-log-legacy-sqlite` 已于 2026-10-24 随 SQLite 退役批删除（用户裁决），存量旧库不再提供该迁移路径。

## F4：操作日志离线历史迁移

F4 正常由 `projects/gateway/internal/operationlog` 负责签名输入、写入、读取和保留。历史迁移不是常驻启动的一部分，也不能在 Node 或任何 Go owner 仍可能写入时执行，必须先完成可恢复备份，并显式传入 `--node-stopped --go-stopped --backup-confirmed`。

PostgreSQL 的旧 Node 表与 Go F4 表同名并位于 `juhe_dataset`，因此只能在停机窗口内原地升级旧 viewer 三列主键、重建索引和 search terms；不复制到第二个运行中的 owner：

```powershell
go run ./projects/gateway/cmd/juhe-ai-gateway --migrate-operation-log-legacy-postgres --node-stopped --go-stopped --backup-confirmed
```

命令输出 JSON 计数和迁移结果。它不是生产切流授权：完成后仍须按 F4 操作日志完整迁移契约 核验可读性、首尾样本、发布候选与回滚提交。

## F1：运行日志索引（2026-11-09 退役）

运行日志 PG 索引（F1）已下架：`jobs/internal/runtimelog`、`--rebuild-runtime-log-facets`、`JUHE_AI_RUNTIME_LOG_*` env、`runtimeLogIndexRetentionDays` 设置键与 `logreads` 运行日志读面均已删除。gateway 仍经 `processlog.FileSink` 写节点本地 JSONL 日志并自清理；需要集中检索时由部署方用 ELK/Loki 等外部抓取。历史 `juhe_dataset.runtime_logs` / `runtime_log_file_cursors` 已于 2026-12-04 生产只读核实不存在（原待办 T187/T296 已关闭）。

## F2：表存储监控（2026-10-14 退役）

F2 表存储监控采样与保留（表级快照、owner lease、历史保留）已于 2026-10-14 随监控改造整体下线：

- `jobs` 侧 `internal/tablemonitor` 组件、`JUHE_AI_TABLE_MONITOR_*` env 家族与统计库 3 张表（`database_storage_snapshots` / `table_storage_snapshots` / `table_monitor_owner_leases`）全部删除；存量库表经 maintenance `--drop-retired-monitoring-tables` 一次性清退（幂等；生产执行需用户另行授权）。
- F2 职责收窄后仅保留 J3a 代理延迟管理面（现行契约见 `docker/single-server/README.md` 的 `JUHE_AI_PROXY_LATENCY_MANAGEMENT_LISTEN_ADDRESS`，默认 `127.0.0.1:0` 随机回环端口，`/health` payload 报告实际监听地址）。
- 应用进程与数据库容量观测改由 Prometheus `GET /__aisys__/metrics` 与 postgres_exporter 承担（权威设计见 `docs/functions/Prometheus指标暴露设计.md`）；实时锁等待、长事务等发布稳定性门禁改由 Grafana 面板与告警规则承接（历史注记：共存期仓库内 Jenkins 仅构建并写入 release state，Jenkinsfile 已于 2026-09-30 随归档删除）。
