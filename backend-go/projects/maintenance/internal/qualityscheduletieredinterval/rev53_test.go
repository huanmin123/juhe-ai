// rev53 的离线契约测试（无需真库）：钉住 fresh 建表内联 CHECK、加法相守卫
// ALTER/DO 块与步骤 Apply 单源提取的同文同名关系，以及五个约束名的
// fresh 自动名口径。真库行为（回填、幂等、CHECK 生效、fresh 与迁移库
// pg_constraint 同文）由 rev53_pg_test.go 覆盖。
package qualityscheduletieredinterval

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// TestTieredIntervalStepMetadata 钉住步骤元数据与 contracts 版本的关系。
func TestTieredIntervalStepMetadata(t *testing.T) {
	if Revision53 != 53 {
		t.Fatalf("Revision53 = %d, want 53", Revision53)
	}
	if StepID53 != "model-quality-schedule-tiered-interval" {
		t.Fatalf("StepID53 = %q", StepID53)
	}
	if ImplVersion != 1 {
		t.Fatalf("ImplVersion = %d, want 1", ImplVersion)
	}
	if StepTitle53 == "" || !strings.Contains(StepTitle53, "两档间隔") {
		t.Fatalf("StepTitle53 应描述两档间隔与连续不达标处罚: %q", StepTitle53)
	}
}

// TestTieredIntervalConstraintNames 钉住五个具名 CHECK 的名字口径：列级四条
// 与 PG 内联 CHECK 的自动名（<表>_<列>_check）一致，表级 idle >= active
// 显式命名；约束名与列名一一对应（表级收尾）。
func TestTieredIntervalConstraintNames(t *testing.T) {
	if len(tieredCheckConstraints) != len(tieredColumns)+1 {
		t.Fatalf("约束数 = %d, want 列数+1（表级 tiers）=%d", len(tieredCheckConstraints), len(tieredColumns)+1)
	}
	for i, column := range tieredColumns {
		want := SchedulesTable + "_" + column + "_check"
		if tieredCheckConstraints[i] != want {
			t.Fatalf("约束[%d] = %q, want PG 自动名 %q", i, tieredCheckConstraints[i], want)
		}
	}
	if tieredCheckConstraints[len(tieredCheckConstraints)-1] != SchedulesTable+"_interval_tiers_check" {
		t.Fatalf("表级约束 = %q, want %q", tieredCheckConstraints[len(tieredCheckConstraints)-1], SchedulesTable+"_interval_tiers_check")
	}
}

// TestTieredIntervalSingleSourceStatements 钉住单源提取：加法相守卫的
// 四条幂等加列与五具名 CHECK DO 块必须存在于 fresh DDL 清单（Apply 整组
// 提取同一文本，fresh 与迁移库 pg_get_constraintdef 同文）。
func TestTieredIntervalSingleSourceStatements(t *testing.T) {
	columnSQLs := schema.SchemaStatementSQLsBySource(tieredColumnsSource)
	if len(columnSQLs) != len(tieredColumns) {
		t.Fatalf("%s 语句数 = %d, want %d（四条幂等加列）", tieredColumnsSource, len(columnSQLs), len(tieredColumns))
	}
	for i, column := range tieredColumns {
		want := "ALTER TABLE model_quality_schedules ADD COLUMN IF NOT EXISTS " + column + " integer"
		if columnSQLs[i] != want {
			t.Fatalf("加列语句[%d] = %q, want %q（可空无默认，与 fresh 建表同形）", i, columnSQLs[i], want)
		}
	}
	checksSQL := schema.SchemaStatementSQLBySource(tieredChecksSource)
	if checksSQL == "" {
		t.Fatalf("fresh DDL 清单缺少 %s DO 块", tieredChecksSource)
	}
	for _, constraint := range tieredCheckConstraints {
		fragment := "ADD CONSTRAINT " + constraint + " CHECK "
		if !strings.Contains(checksSQL, fragment) {
			t.Fatalf("DO 块缺少 %q", fragment)
		}
		if !strings.Contains(checksSQL, "c.conname = '"+constraint+"'") {
			t.Fatalf("DO 块缺少约束 %s 的在位探测", constraint)
		}
	}
}

// TestTieredIntervalFreshInlineChecksSameText 钉住 fresh 建表内联 CHECK 与
// 迁移 DO 块的表达式同文（列级四条 + 表级 tiers；BETWEEN 由 PG 规范化，
// 以表达式原文为准）。旧列 interval_minutes 的 CHECK 与既有迁移 DO 块不受
// 本批影响。
func TestTieredIntervalFreshInlineChecksSameText(t *testing.T) {
	var createTable string
	for _, statement := range schema.Statements() {
		if strings.Contains(statement, "CREATE TABLE IF NOT EXISTS model_quality_schedules") {
			createTable = statement
			break
		}
	}
	if createTable == "" {
		t.Fatal("fresh DDL 清单缺少 model_quality_schedules 建表语句")
	}
	pairs := []struct{ column, constraint, expression string }{
		{"active_interval_minutes", "model_quality_schedules_active_interval_minutes_check", "CHECK (active_interval_minutes BETWEEN 5 AND 10080)"},
		{"idle_interval_minutes", "model_quality_schedules_idle_interval_minutes_check", "CHECK (idle_interval_minutes BETWEEN 5 AND 10080)"},
		{"penalty_failure_threshold", "model_quality_schedules_penalty_failure_threshold_check", "CHECK (penalty_failure_threshold BETWEEN 1 AND 5)"},
		{"consecutive_failures", "model_quality_schedules_consecutive_failures_check", "CHECK (consecutive_failures >= 0)"},
	}
	for _, pair := range pairs {
		if !strings.Contains(createTable, pair.column+" integer "+pair.expression) {
			t.Fatalf("fresh 建表缺少内联 %s: %s integer %s", pair.column, pair.column, pair.expression)
		}
		doFragment := "ADD CONSTRAINT " + pair.constraint + " " + pair.expression
		if !strings.Contains(schema.SchemaStatementSQLBySource(tieredChecksSource), doFragment) {
			t.Fatalf("迁移 DO 块与 fresh 内联表达式不同文: %s", doFragment)
		}
	}
	if !strings.Contains(createTable, "CONSTRAINT model_quality_schedules_interval_tiers_check CHECK (idle_interval_minutes >= active_interval_minutes)") {
		t.Fatal("fresh 建表缺少显式命名的表级 interval_tiers_check")
	}
	// 两档间隔存储层范围与管理面一致为 5..10080（原间隔不足 5 的存量由 rev53
	// 回填抬到 5），存储层不再保留 1..4 容纳口。
	if !strings.Contains(createTable, "active_interval_minutes BETWEEN 5 AND 10080") ||
		!strings.Contains(createTable, "idle_interval_minutes BETWEEN 5 AND 10080") {
		t.Fatal("两档间隔存储层 CHECK 应为 BETWEEN 5 AND 10080（存量不足 5 抬到 5）")
	}
}
