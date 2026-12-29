# Redis、PostgreSQL、jobs lease 与 readiness 故障演练设计

> 本文冻结 P0-04 的 dev 隔离演练契约。当前只定义注入方式、观测字段、恢复边界和报告模板，不执行故障注入，不把静态代码或 dev 结果表述为生产高可用。

## 1. 范围和禁止事项

演练只允许在隔离 dev 环境执行，使用明确的演练窗口、独立记录和可恢复备份。生产单机、生产 PostgreSQL、生产 Redis、生产 jobs lease 和公网流量均不在本次设计的直接执行范围内。

不在本阶段引入 Redis Sentinel、PG 主备、跨机切换或新的业务队列。故障注入不能通过 `FLUSHDB`、`FLUSHALL`、删除业务表、删除生产容器卷或改写生产密钥实现。

## 2. 当前状态语义

| 状态 | 观测条件 | 演练验收口径 |
| --- | --- | --- |
| `live` | 进程存在，健康端点可响应 | 只能说明进程存活，不能说明可接业务流量 |
| `ready` | gateway 或 jobs 的必需启动门禁、核心依赖和 worker readiness 满足契约 | 只有这一态允许按发布流程恢复流量或恢复写者 |
| `degraded` | 进程仍可响应，但存在被登记的缺失能力或延迟能力 | 必须带 `degradedReasons`、指标和告警时限，不能被当作无条件 ready |

当前 jobs 对缺失 `account-circuit-recovery` 的实现会保持 `ready=true` 并输出 `degraded=true`。P0-04 的演练报告必须先记录这一现状，再由 jobs 与 Deploy/Ops 负责人决定该能力是否属于 `ready` 必需项。决定落地前，发布验收把 `degradedReasons` 作为人工阻断条件，不能静默放行。

## 3. 故障注入矩阵

| 场景 | 隔离注入 | 必须观测 | 通过条件 | 恢复动作 |
| --- | --- | --- | --- | --- |
| Redis 短暂不可达 | dev Redis 容器受控重启或隔离连接 30–120 秒 | gateway 安全域错误、usage XADD drop/circuit、jobs Stream error、`ready` / `degraded` | 安全域拒绝或明确失败。统计域按 P0-02 允许延迟/丢弃但有计数，不出现静默成功 | Redis 恢复后连接重建，consumer backlog/pending 继续可观测，重复记录符合幂等契约 |
| Redis Stream backlog / pending | 受控暂停 consumer，注入有限测试流量，恢复 consumer | `XLEN`、lag、pending、最老 pending、`workerUsageStreamStats`、`usage_stream_consumer_backlog_alert` | backlog、pending、drop、trim、consumer lag 均能被识别，恢复后不产生无界增长 | 恢复 consumer，记录恢复时间、最大积压和丢失条数 |
| PostgreSQL 短暂不可达 | dev PG 网络隔离或受控重启 | gateway 5xx/失败原因、jobs lease/任务错误、连接池指标、数据库健康 | 不把数据库失败伪装为业务成功，不产生未经幂等约束的重复事实 | PG 恢复后连接池重建，任务重试受预算约束 |
| PostgreSQL 连接池耗尽 | 隔离测试连接占满连接池，限时释放 | pool acquire timeout、请求失败、jobs scheduler timeout、ready | 超时可见，关键路径 fail-fast，恢复后不残留永久阻塞 | 释放测试连接，确认 pool 归零和任务继续 |
| PostgreSQL 长事务 / 锁等待 | dev 事务持锁，限时后回滚 | lock wait、慢 commit、任务 timeout、lease renew failure | 等待达到预算时保留原始错误，不能提交半事实 | 回滚阻塞事务，核对重试和幂等 |
| jobs leader / scheduled lease 丢失 | dev owner lease 被新 owner 受控接管 | fencing token、旧 owner 写入拒绝、lease lost、任务重复执行 | 旧 owner 不能继续写已接管任务。重复执行要么被幂等吸收，要么有明确重复记录 | 新 owner 保持运行，旧 owner 退出或进入 standby |
| readiness 关键能力缺失 | 只在 dev 禁用或断开指定任务族 | `/health` 的 `ready`、`degraded`、`degradedReasons`、Prometheus 告警 | 结果与第 2 节矩阵一致，不能以 ready 掩盖必须能力缺失 | 恢复任务族后 ready/degraded 和告警在约定窗口内收敛 |

## 4. 统一报告字段

每次演练都必须记录以下字段，不把缺失值写成零。

```yaml
environment: dev-isolated
window_utc: ""
scenario: redis-restart|stream-backlog|pg-unavailable|pool-exhaustion|long-transaction|lease-loss|readiness-missing
injection: ""
duration_seconds: 0
baseline: ""
peak_backlog: null
peak_pending: null
drop_count: null
trim_count: null
consumer_lag: null
duplicate_facts: null
lost_records: null
ready_before: null
ready_during: null
ready_after: null
degraded_reasons: []
alerts_seen: []
recovery_seconds: null
result: pass|fail|blocked
block_reason: ""
evidence: []
```

`result=pass` 需要注入、观测、恢复和幂等结果均有证据。无法隔离依赖、无法读取指标或无法确认丢失量时必须标记 `blocked`，不能推断为通过。

## 5. 阶段门

1. 每个场景至少完成一次注入、一次恢复和一次报告复核。
2. Redis 故障、PG 故障、Stream backlog、pending、drop、trim、consumer lag 和 jobs lease fencing 均有可定位指标或日志。
3. 旧 leader 在新 owner 接管后所有受保护写入都被拒绝，恢复后重复执行不产生未受契约约束的重复事实。
4. readiness 与 degraded 的关系经 jobs、Deploy/Ops 和 Verification 三方复核，关键能力缺失的处置方式写回部署探针和告警文档。
5. dev 演练报告完成后才能讨论 P2 多节点或高可用，不以本报告宣称生产 HA。
