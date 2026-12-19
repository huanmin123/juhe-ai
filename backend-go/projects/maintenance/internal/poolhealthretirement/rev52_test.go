package poolhealthretirement

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// TestRev52MetadataGolden 钉住 revision 52 步骤元数据与 contracts 序号空间
// 同步：rev52 注册步进要求 SchemaRevision 同批提升到 52（升级兼容与迁移账本
// 设计 §6.4 同一序号空间）。
func TestRev52MetadataGolden(t *testing.T) {
	if Revision52 != 52 {
		t.Fatalf("Revision52 = %d, want 52", Revision52)
	}
	if Revision52 != contracts.SchemaRevision {
		t.Fatalf("Revision52 = %d, contracts.SchemaRevision = %d（同一序号空间，注册新步骤必须同批提升）",
			Revision52, contracts.SchemaRevision)
	}
	if StepID52 != "proxy-pool-health-retirement" {
		t.Fatalf("StepID52 = %q", StepID52)
	}
	if strings.TrimSpace(StepTitle52) == "" {
		t.Fatal("StepTitle52 不得为空（参与账本 checksum）")
	}
	if ImplVersion != 1 {
		t.Fatalf("ImplVersion = %d, want 1", ImplVersion)
	}
}

// TestRev52DestructiveTargets 钉住逐列 DROP 目标声明：恰好三条池健康投影列，
// 全部落在 juhe_business.proxy_profiles（print-destructive-targets 与发布窗
// 定向备份据此披露）。
func TestRev52DestructiveTargets(t *testing.T) {
	if len(DestructiveTargets) != 3 {
		t.Fatalf("DestructiveTargets 数 = %d, want 3", len(DestructiveTargets))
	}
	for i, target := range DestructiveTargets {
		if target.Schema != SchemaName || target.Table != ProxyProfilesTable {
			t.Fatalf("DestructiveTargets[%d] = %+v, want %s.%s", i, target, SchemaName, ProxyProfilesTable)
		}
		if target.Column != poolHealthColumns[i] {
			t.Fatalf("DestructiveTargets[%d].Column = %q, want %q（与 poolHealthColumns 单源同序）",
				i, target.Column, poolHealthColumns[i])
		}
	}
}

// TestFreshDDLRetiresPoolHealth 钉住 fresh DDL 静态清零：ensure 清单不含任何
// 池健康标识（建表内联历史列原位删除、三条幂等 ALTER 与到期索引语句撤除），
// proxy_profiles 建表保留 test_status 代理检测列。
func TestFreshDDLRetiresPoolHealth(t *testing.T) {
	var proxyProfilesCreate string
	for _, statement := range schema.Statements() {
		if strings.Contains(statement, "pool_health") {
			t.Fatalf("fresh DDL 仍含池健康标识:\n%.400s", statement)
		}
		if strings.Contains(statement, "CREATE TABLE IF NOT EXISTS proxy_profiles (") {
			proxyProfilesCreate = statement
		}
	}
	if proxyProfilesCreate == "" {
		t.Fatal("fresh DDL 未找到 proxy_profiles 建表语句")
	}
	if !strings.Contains(proxyProfilesCreate, "test_status text NOT NULL DEFAULT 'unknown'") {
		t.Fatal("fresh proxy_profiles 建表缺 test_status 代理检测列")
	}
	for _, source := range []string{
		"proxy-profile-pool-health-status-pg-column",
		"proxy-profile-pool-health-streak-pg-column",
		"proxy-profile-pool-health-checked-at-pg-column",
	} {
		if got := schema.SchemaStatementSQLBySource(source); got != "" {
			t.Fatalf("退役 ensure 语句 %s 仍在清单: %.200s", source, got)
		}
	}
	if got := schema.SchemaStatementSQLBySource(proxyPoolDirtyTriggerSource); got == "" {
		t.Fatalf("fresh DDL 缺少 %s 语句", proxyPoolDirtyTriggerSource)
	}
}

// TestRev52TriggerTextContract 钉住 proxy-pool-dirty-triggers fresh 文本目标态
//（计划 §2 目标 4）：触发器 AFTER UPDATE OF name, type, enabled, test_status；
// 函数在 ROW(name,type,enabled) 变化或 OLD/NEW test_status 的 failed 布尔
// 跃迁时按 proxy_pool_members 关联账户标脏；其余 test_status 变化
//（passed↔warning↔unknown）不标脏；文本不含任何池健康标识。
func TestRev52TriggerTextContract(t *testing.T) {
	sqlText := schema.SchemaStatementSQLBySource(proxyPoolDirtyTriggerSource)
	for _, required := range []string{
		"AFTER UPDATE OF name, type, enabled, test_status ON proxy_profiles",
		"CREATE OR REPLACE FUNCTION account_list_availability_proxy_profile_dirty_trigger()",
		"ROW(NEW.name, NEW.type, NEW.enabled) IS NOT DISTINCT FROM ROW(OLD.name, OLD.type, OLD.enabled)",
		"((OLD.test_status = 'failed') IS NOT DISTINCT FROM (NEW.test_status = 'failed'))",
		"proxy_pool_members.proxy_profile_id = NEW.id",
		"proxy_pool_members.pool_id = accounts.proxy_pool_id",
		"'proxy_profile_changed'",
	} {
		if !strings.Contains(sqlText, required) {
			t.Fatalf("fresh proxy-pool-dirty-triggers 文本缺少目标片段 %q", required)
		}
	}
	for _, token := range poolHealthColumns {
		if strings.Contains(sqlText, token) {
			t.Fatalf("fresh proxy-pool-dirty-triggers 文本仍含池健康标识 %q", token)
		}
	}
	// failed 布尔跃迁判定必须与 ROW 守卫合取并提前返回：其余 test_status
	// 变化（passed/warning/unknown 之间）不得标脏。
	const guardBlock = `ROW(NEW.name, NEW.type, NEW.enabled) IS NOT DISTINCT FROM ROW(OLD.name, OLD.type, OLD.enabled)
     AND ((OLD.test_status = 'failed') IS NOT DISTINCT FROM (NEW.test_status = 'failed')) THEN
    RETURN NULL;
  END IF;`
	if !strings.Contains(sqlText, guardBlock) {
		t.Fatal("failed 布尔跃迁应与 ROW 守卫合取并提前返回（其余 test_status 变化不标脏）")
	}
}

// TestRev52ApplyDetailShape 钉住 Apply detail 的账本 JSON 字段形状。
func TestRev52ApplyDetailShape(t *testing.T) {
	detail := Rev52ApplyDetail{
		IndexDropped:     true,
		ColumnsDropped:   3,
		TriggerRefreshed: true,
		ProxyProfileFunc: proxyProfileDirtyTriggerFunction,
	}.Detail()
	for key, want := range map[string]any{
		"indexDropped":     true,
		"columnsDropped":   3,
		"triggerRefreshed": true,
		"proxyProfileFunc": proxyProfileDirtyTriggerFunction,
	} {
		if detail[key] != want {
			t.Fatalf("detail[%s] = %v, want %v", key, detail[key], want)
		}
	}
}

// TestRev52PreflightReportFormat 钉住 Preflight 报告单行摘要形状（stderr
// 人工复核入口，deploy/发布窗日志按行采集）。
func TestRev52PreflightReportFormat(t *testing.T) {
	zero := PreflightReport{}.FormatReport()
	for _, required := range []string{"revision 52", "不阻断", "0 个"} {
		if !strings.Contains(zero, required) {
			t.Fatalf("零值报告缺 %q: %s", required, zero)
		}
	}
	full := PreflightReport{
		FailedPoolMemberProfiles:    2,
		PoolsWithFailedMembers:      1,
		AllUnassignablePools:        3,
		AccountsOnUnassignablePools: 5,
	}.FormatReport()
	for _, required := range []string{"failed 代理 2 个", "涉及池 1 个", "启用池 3 个", "账户 5 个"} {
		if !strings.Contains(full, required) {
			t.Fatalf("统计报告缺 %q: %s", required, full)
		}
	}
}
