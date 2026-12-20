# Go 后端架构基线

> 本文规定技术、容量和并发约束。项目划分与依赖例外见 [Go 三项目架构基线](Go三项目架构基线.md)，执行模型见 [D-002](../decisions/D-002-后台任务恢复.md)。

## 1. 技术基线

- 具体依赖选择以 [Go 技术选型与依赖基线](Go技术选型与依赖基线.md) 为准；本文只记录架构边界和运行约束。
- Go 版本以各项目 `go.mod` 和依赖基线为准。
- HTTP 基础：优先使用标准库 `net/http`，路由层使用轻量 `go-chi/chi/v5`。不引入 Gin、Fiber 这类更重的框架，避免把问题转移到框架约定。
- JSON：默认使用标准库 `encoding/json`。只有压测证明 JSON 编解码成为瓶颈时，才评估替代库，并先写报告。
- 日志：使用标准库 `log/slog`，统一结构化字段、trace ID、请求 ID、模块名和错误摘要。
- 配置：使用 `internal/config` 封装 env 解析，不引入 Viper；配置库只在 config 层出现。
- PostgreSQL：适配器使用连接池、事务函数和上下文超时收口。
- Redis 承载缓存和跨实例运行态。异步执行的恢复依据是功能持久事实。
- 观测分层见 [Prometheus 指标暴露设计](../functions/Prometheus指标暴露设计.md)。
- 校验：使用 DTO 校验库处理字段形状和范围，跨字段业务规则仍写 service 校验，并转换为项目中文错误结构。
- 测试：使用 Go 标准 `testing`、`httptest`、`go test ./... -race`、基准测试、testcontainers、必要的 mock upstream 和 goroutine 泄漏检查；跨服务依赖测试必须显式触发。

## 2. 项目内分层职责

下列路径表示职责划分，实际包名以各项目源码为准。

- `cmd/` 只做命令装配和启动参数解析。
- `internal/httpapi/` 放统一响应、错误结构、分页、路由注册和 API 契约工具。
- `internal/modules/<module>/` 放模块 route、service、DTO 和模块私有测试。
- `internal/platform/` 放 PG / Redis / 外部基础设施 health、client 和低层 adapter；第三方库类型不能穿透到业务模块。
- `internal/store/port/` 定义业务语义接口；SQL 方言、schema 与事务差异只在 store adapter 内出现，Redis cache / state 只通过项目封装访问。
- `internal/jobs/` 仅放完整功能专属的定时触发与维护入口，禁止 HTTP route 直接启动失去生命周期管理的长期工作。
- `internal/async/` 定义直接异步执行、`context` 取消、结果汇总和按资源维度的并发控制；不引入通用队列、常驻 worker pool 或第三方任务类型。
- `internal/jobs/<domain>/` 放完整功能的触发、输入和直接异步入口；goroutine 内直接调用 Store Port 并返回提交结果，不通过内存队列伪装持久化。
- 后台任务由所属项目负责装配和取消。J3b 只能在 gateway 进程内执行。
- `internal/protocols/` 放协议适配和桥接，不把 OpenAI / Anthropic / Gemini 字段路径写散到 gateway service。
- `internal/runtime/` 放短 TTL 运行态、并发占用和缓存版本，所有 map 必须有锁或使用并发安全结构。

## 3. 进程模型

gateway 是 HTTP 入口，jobs 运行后台任务，maintenance 只执行一次性维护。J3b 模型检测由 gateway 独占，不通过 RPC 或任务队列转交 jobs。

## 4. 并发与线程安全

goroutine 由 Go 运行时调度。外部依赖、文件描述符、CPU、网络和任务 payload 仍需明确容量边界。

### 4.1 默认高并发执行模型

- 独立 I/O 和后台分析默认以 `errgroup.WithContext` 或等价结构直接 fan-out goroutine，不默认采用逐条串行、常驻自制线程池、通用队列或任意低并发常量。
- 每个 goroutine 直接调用 Store Port 并收集提交结果。必须跨重启恢复的工作从该功能的持久事实重新发现；不使用内存队列、Asynq 或 Redis Streams 作为新 Go 功能的默认前提。
- 数据库候选读取仍按 cursor / `LIMIT` / claim window 有界获取，再对当前窗口 fan-out；禁止先全表加载再启动海量 goroutine。统计任务继续读取预聚合输入或按游标增量处理，不借高并发回到请求链路实时扫描明细。
- 并发按 PostgreSQL pool、上游 / 代理、CPU、网络和单任务 payload 等真实维度隔离；不设置人为全局低并发或业务限速。是否增加并发由吞吐、P95/P99、错误率、依赖饱和度、goroutine/heap/FD 共同决定。

### 4.2 真实容量边界

- 并发只受真实资源约束：PostgreSQL / PgBouncer pool、共享 `http.Transport` 的连接预算、代理容量、文件描述符、CPU、网络、内存中的单任务 payload，以及第三方明确返回的 `429/503` / timeout。
- 默认按依赖维度隔离，不设置一个全局 goroutine 总闸门，也不添加业务限速 / 限频。一个慢依赖不能把无关任务串行化。
- PostgreSQL 由 pool 等待和事务超时收口；外部 I/O 由 context 取消与连接预算收口。错误、拒绝和超时必须可观测并原样进入功能结果，不能用无限重试、内存积压或静默降级掩盖。
- 禁止以“goroutine 几乎不占内存”为理由启动无 owner、无取消、无超时、无幂等或无观测的工作；这不是业务限速，而是避免资源耗尽和数据错误的正确性边界。

### 4.3 生命周期与共享资源

- 所有请求入口必须创建或继承 `context.Context`，客户端断开、超时、上游取消和服务关闭时必须向下传递取消信号。
- 外部请求使用共享 `http.Client` 和自定义 `Transport`，设置连接池、空闲连接、TLS、代理和超时；禁止每次请求新建无界 client。
- 数据库访问必须受连接池、事务作用域、上下文超时和热点 key 顺序约束。
- PostgreSQL 通过 PgBouncer / pool budget 隔离 server、gateway hot path、management API、ingest、stats 和 ops；慢管理查询、后台批量写和网关热路径不能共用一个无差别池。
- PostgreSQL 写入必须受事务范围、`statement_timeout`、`lock_timeout`、`idle_in_transaction_session_timeout`、批量窗口、分区查询窗口、稳定排序和热点 key 顺序约束；连接必须带 `application_name` 便于定位来源。
- 必须配置 Redis cache / state。按各功能契约保留跨实例运行态。
- 为 Store、直接异步执行和 owner 定义启动 fail-fast 条件。
- 内存 map、LRU、账号并发快照、IP 运行态、会话亲和和短 TTL 状态必须使用 mutex、RWMutex、atomic 或专用并发结构。
- channel 仅可用于功能内部同步，必须有容量和关闭语义；不得作为无限积压的迁移队列。
- 启动的 goroutine 必须属于 server lifecycle、worker lifecycle 或明确任务 context；禁止无 owner 的后台 goroutine。
- 并发改动使用 `go test -race` 验证受影响范围。

### 4.4 Go 开发决策与后台并发准则

1. **先复用项目内能力。** 新实现先检查现有 Store adapter、HTTP client、配置解析、结构化日志、鉴权、分页、超时、owner lease、测试工具。相同的领域不允许各自实现另一套签名、重试、数据库连接、并发控制或 schema 初始化；抽出共享能力时只放在明确的基础设施边界，不能造一个模糊的万能 helper。
2. **标准库优先，成熟库次之。** 标准库能够清晰、安全解决的问题直接使用标准库；需要路由、PostgreSQL driver、连接池、SQL 生成、指标、测试容器、输入校验或协议实现时，优先采用官网维护或社区成熟、维护活跃、许可证可接受且有清晰 Go 边界的库。先验证项目是否已经选定同类依赖，再评估官方库；只有不存在合适库、库不能满足明确契约或引入成本有证据地超过自建成本时，才允许自建最小实现，并记录原因、替代方案、测试和退出边界。
3. **不为避免 goroutine 而串行化。** Go 的 goroutine 适合大量独立 I/O、独立文件、独立账户、独立上游和独立批次的 fan-out。后台任务应先识别可独立的工作单元，再按资源维度并发执行与汇总。
4. **并发由重要性和真实资源决定。** 实时性强、可独立且依赖尚有容量的任务应优先并发：例如多账户健康检查、多个上游请求、独立日志文件和有界批次。低优先级的历史扫描、离线重建、冷数据清理可保持较小窗口或让位执行。PostgreSQL 受 pool、事务、锁和 statement timeout 约束；外部服务受连接池、代理、文件描述符、payload、`429/503` 和 deadline 约束。
5. **后台任务必须可停止、可观察、可恢复。** 每个 fan-out 都继承 `context`、deadline 和项目生命周期；任务结果按成功、可重试失败、不可重试失败和取消分别记录。跨重启工作从该功能的持久事实、cursor 或幂等键恢复，不能依赖内存 backlog。重要任务必须记录延迟、失败、积压来源、依赖饱和和实际并发；单条业务失败不得拖垮 listener 或所属项目，只有 lease 丢失、进程退出或不可恢复基础设施错误才进入组件重启边界。
6. **用证据调整并发。** 不预设小并发，也不把“百万 goroutine 很轻”解读为允许无限提交。扩张或收缩任务窗口时，依据吞吐、P95/P99、错误率、PG pool 等待、锁等待、外部限流、heap、goroutine、FD 和取消延迟作出判断；涉及共享 Store 或外部资源时补压测、race 测试或真实 smoke 证据。

执行顺序固定为：复核现有实现与依赖 -> 选择标准库或已选成熟库 -> 定义任务资源边界与取消语义 -> 实现有界读取后的并发 fan-out -> 运行单元、race、真实依赖和容量验证。禁止因为“Go 很轻量”跳过幂等、事务、锁、超时、观测或测试。

## 5. 内存与大数据边界

- 请求体、响应体、审计 payload、日志文件、导入导出文件继续使用大小上限、stream、cursor、offset 或窗口读取。
- SSE 解析必须增量处理，不为了常规判断拼接完整流。
- 管理列表、日志、审计、使用记录和统计页面不得把全量数据读入内存分页。
- 统计、额度、趋势、TopN 和摘要继续读取 worker 生成的窗口表、summary 表或缓存，不在 API 请求里实时扫描明细。
- Prometheus 用于指标采集，pprof 用于受控诊断，公网部署必须有访问控制。
- Go 系统监控契约必须使用 goroutine、scheduler latency、GC pause、heap、Go runtime CPU、PG pool、Redis、直接异步运行数、写入延迟和 stats freshness 等字段。RSS/FD、OS memory 和网络属于独立 host metrics owner，不能要求 Go runtime 在 Windows/Linux 之间维护不同实现。

Go 运行边界矩阵：

| 入口 | 读取方式 | 边界要求 |
| --- | --- | --- |
| 网关 raw body | 有上限读取，必要时分 lane 识别 | 继承当前 `64mb` 入口硬上限和文本 lane `16mb` 业务上限；认证前可拒绝的请求不得先读大 body |
| 大 JSON 请求 | 有界扫描或流式解析 | 不在请求路径构造无界对象；需要改写时才进入完整解析 |
| SSE | 增量解析和 flush | 不拼接完整流；处理慢客户端 backpressure、半帧事件、客户端断开和上游 cancel |
| 上游凭据/错误响应 | 固定字节上限 | 超限主动中断，错误摘要不得包含敏感凭据或 token |
| 审计 payload / 日志文件 | offset / cursor / stream / window | 不完整读入内存分页；只在完整行或完整窗口后推进游标 |
| 导入导出 / 离线迁移 | 离线批处理 | 明确 dry run、批量窗口、失败续跑和报告位置 |

## 6. 业务约束

- PostgreSQL 连接池、事务隔离、锁等待、索引和批量写窗口要求。
- Redis cache / state 的 TTL、容量和降级要求。
- 上游账号并发、代理质量、账号冷却、短 TTL 屏蔽和来源保护。
- 使用记录、审计、操作日志、运行日志和统计聚合的异步写入边界。
- 请求体大小、SSE backpressure、客户端断开和上游取消处理。
- 敏感字段加密、脱敏和权限控制。
- 系统可观测性边界：health 只判断当前依赖可用性，Prometheus 负责实时采集，pprof 负责诊断，系统监控 API 负责管理页面窗口趋势；所有指标 label 必须低基数且不含敏感信息。
