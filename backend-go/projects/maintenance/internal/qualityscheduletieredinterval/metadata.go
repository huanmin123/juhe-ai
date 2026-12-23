// Package qualityscheduletieredinterval 执行定时检查两档间隔与连续不达标处罚
// 批（计划-20261222T100413130Z，模型质量定时检查与处罚恢复设计 §6.1、
// D-052）的 revision 53 非破坏性升级步骤：
//
//   - Apply（单事务，非破坏）：幂等补四个可空无默认列与五个具名 CHECK
//     （单源提取 fresh DDL 文本，与加法相同文同名），随后把未回填行（任一
//     新列为 NULL）的两档间隔回填为 GREATEST(interval_minutes, 5)（原间隔
//     不足 5 分钟的抬到 5，存储层 CHECK 5..10080 与管理面下限对齐）、次数
//     阈值回填 2、计数回填 0；失败整体回滚，可重跑。
//   - Satisfied：表、四列或任一具名 CHECK 缺席返回未满足而不报错（upgrade
//     计划期求值先于加法相，库还是 N-1 形状，报错会让 --dry-run 都过不了）；
//     四列与五个具名 CHECK 在位且无 NULL 行即满足，与 Verify 同源。
//   - 旧列 interval_minutes 本发布批次保留不读不写，下一发布批次由破坏相
//     删除并为新列补 NOT NULL（D-060）。
//
// 执行性 SQL/DDL 全部收敛在本包；schema ensure/fresh 语句仍由 internal/schema
// 单源维护（本包只导入 schema 导出类型与单源语句文本，不产生导入环）。
package qualityscheduletieredinterval

// revision 53 步骤元数据（元数据与断言不散落硬编码，由本包导出供步骤注册
// 与注册表 golden 动态引用）。
const (
	Revision53  int64 = 53
	StepID53          = "model-quality-schedule-tiered-interval"
	StepTitle53       = "定时检查两档间隔与连续不达标处罚：补列、约束与存量回填"
)

// ImplVersion 是迁移步骤的初始实现版本。
const ImplVersion = 1

// schema/表/列/约束名常量（fresh DDL 与 rev53 目标态唯一事实）。
const (
	SchemaName     = "juhe_business"
	SchedulesTable = "model_quality_schedules"

	// LegacyIntervalColumn 是本发布批次保留不读不写的旧间隔列；回填
	// GREATEST(interval_minutes, 5) 的唯一读点在 Apply 的 SELECT/UPDATE 内。
	LegacyIntervalColumn = "interval_minutes"
)

// tieredColumns 是四条可空新列（顺序即加列序与 Satisfied/Verify 探测序）。
var tieredColumns = []string{
	"active_interval_minutes",
	"idle_interval_minutes",
	"penalty_failure_threshold",
	"consecutive_failures",
}

// tieredCheckConstraints 是五个具名 CHECK（顺序与 tieredColumns 对齐，表级
// idle >= active 收尾；列级四条与 fresh 内联 CHECK 的 PG 自动名同文，表级
// 须显式命名）。
var tieredCheckConstraints = []string{
	"model_quality_schedules_active_interval_minutes_check",
	"model_quality_schedules_idle_interval_minutes_check",
	"model_quality_schedules_penalty_failure_threshold_check",
	"model_quality_schedules_consecutive_failures_check",
	"model_quality_schedules_interval_tiers_check",
}

// TieredColumns 返回四条可空新列名（副本，调用方可改写）。
func TieredColumns() []string {
	return append([]string(nil), tieredColumns...)
}

// TieredCheckConstraints 返回五个具名 CHECK 约束名（副本，调用方可改写）。
func TieredCheckConstraints() []string {
	return append([]string(nil), tieredCheckConstraints...)
}

// 加法相语句的 fresh 单源标记（Apply 据此提取与加法相同一 DDL 文本，不
// 产生第二份硬编码）。
const (
	tieredColumnsSource = "model-quality-schedule-tiered-interval-pg-columns"
	tieredChecksSource  = "model-quality-schedule-tiered-interval-pg-checks"
)
