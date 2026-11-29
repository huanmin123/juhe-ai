package accountconnector

import "github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"

// dirtyTriggersStatementRev37SQL 是 revision 37 迁移第 5 步（5-replace-dirty-
// triggers）使用的账户列表可用性脏标记触发器组语句：revision 37 交付时点
// （提交 73b1cb8b1）的旧形状文本，ROW 比较引用 type 与 protocol_code/
// protocol_version——这三列在 revision 37 事务执行时仍在，revision 38 才
// 更名/退役。
//
// 文本单源在 schema.DirtyTriggersStatementLegacySQL（schema/
// pg_schema_dirty_triggers_shape.go）：rev37-era 文本只服务 36→37 时点——
// health_check_supported_model_id 等 rev37 新列由 rev37 步骤先行加列，列集
// 自洽。加法相旧形状库不再安装任何旧形状文本：2026-11-29 用户裁决放弃
// rev26→38 途经兼容，加法相 ELSE 分支只卸载触发器（见
// pg_schema_dirty_triggers_shape.go）。为什么 revision 37 不单源 fresh 语句
// schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")：
// 单源的前提是 fresh DDL 形状与迁移执行时点形状一致，revision 38 改写该
// 语句（type→account_type、删协议两列）后前提不成立——语句级触发器对
// 0 行 UPDATE 也会执行函数体，fresh 文本在 rev37 时点形状上报 42703
// （第 8 步 8-trigger-smoke 命中，升级矩阵旧形状夹具实证）。迁移语句必须
// 冻结在其所属 revision 的时点形状；revision 38 步骤随后以 fresh DDL
// 单源刷新（upgrade_steps.go accountFinalConvergence），各时点文本自此
// 有意分叉，不得互相同步。
const dirtyTriggersStatementRev37SQL = schema.DirtyTriggersStatementLegacySQL
