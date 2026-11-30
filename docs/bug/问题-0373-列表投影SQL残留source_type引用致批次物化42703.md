# 问题-0373 列表投影 SQL 残留 source_type 引用致批次物化 42703

- 日期：2026-11-30 21:40 前后（v2026.11.30-3 发布后验证发现，约 21:30 起刷错）
- 影响面：jobs 后台 `账户列表投影批次物化` 持续失败（3 分钟 ~4900 条 WARN，每轮 11 claims 全部失败）；账户列表可用性投影停止推进。gateway 主链路、usage/计费、`/v1` 流量不受影响；管理页账户列表走 gateway 侧同构查询，未见同类报错。
- 等级：P1（后台投影批次全失败）。缺陷为发布 commit 自身的漏改，属本批改造质量事故，随热修 tag 上线闭环。

## 现象

jobs 日志持续：

```json
{"level":"WARN","msg":"账户列表投影批次物化失败","viewerSystemAccountId":"sysacc_1784729019890_51d475e1","claims":11,
 "error":"ERROR: column account_rows.source_type does not exist (SQLSTATE 42703)"}
```

42703 在 SQL 计划期即抛出（列不存在），批次内所有账户行物化全部失败，脏行随调度重放持续报错。

## 根因

commit `82c7aef79`（OAuth 账户退场 / rev39，删除 `accounts.account_type` 维度）改写
`backend-go/projects/jobs/internal/circuitstore/listavailability_rows.go` 时只删了 CTE 里的投影列，漏删外层 `managementRowColumns` 中的引用：

- CTE `managementAccountRowsCTE`：`source_accounts.account_type AS source_type` 行已删除（该行由 f6114aef3 在 rev38 适配时改自 5ed9a3073 的 `source_accounts.type AS source_type`）；
- 外层 `managementRowColumns`（line 172）：`account_rows.source_type,` 未删 → 引用了 CTE 不再产出的列。

扫描侧 `scanManagementRow` 的 dest 列表本就没有 `sourceType` 目标（`sourceProtocolVersion` 后直接 `sourceStatus`）——该列是纯死投影，无人消费，因此删列不需要动扫描代码；这也说明 82c7aef79 删 CTE 行时按「不再需要」正确处理了消费侧，只是外层 SELECT 字符串漏扫。全仓扫描确认 gateway/jobs 运行时 SQL 无第二处已删列引用（其余 `source_type` 命中均为授权域自有列，合法）。

发布前验证缺口：circuitstore 单测绿（该查询需要真实 PG 形状，单测不执行该 SQL），rev39 postflight 校验 schema 形状不校验业务 SQL；jobs 侧该错误只在生产 rev39 库上必然复现，dev 库同为 rev39 但发布前未跑过 jobs 实例观察日志。

## 修复

commit `940100de9`：删除 `managementRowColumns` 的 `account_rows.source_type,` 行；顺带修正 CTE 注释中已过时的「type 列已更名 account_type」表述（rev39 后账户类型维度整体退役）。验证：`go build ./projects/jobs/...`、`go test ./projects/jobs/internal/circuitstore/ ./projects/jobs/internal/opsjobs/` 全绿；随热修 tag 发布后以 jobs 日志 `账户列表投影批次物化失败` 停止出现为闭环判据（发布记录见运维手册）。

## 待办

- 无遗留（纯代码漏改，一次修复闭环）。教训登记：跨包删列改造时，对外层 SELECT 字符串的列引用需以「CTE/子查询实际产出列集」逐列比对，不能只按语义搜索 `account_type`（外层引用写作 `source_type`，语义搜索不命中）。
