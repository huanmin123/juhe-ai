// Package poolhealthretirement 执行独立池健康探测退役（计划-20261219T020000Z，
// 2026-12-19 用户裁决「代理池不应该有自己的检查，有代理检查就够了」）的
// revision 52 破坏性升级步骤：
//
//   - Preflight（只读统计，不阻断）：统计池成员中 test_status='failed' 的代理
//     档案数与涉及池数，以及「全成员不可分配的启用池数及其绑定账户数」
//     （升级后立即不可用的影响面），供发布窗人工复核与上线观察基线折算；
//     查询错误 fail-closed，统计值本身不阻断（failed 不可分配为用户已确认
//     的目标语义）。
//   - Apply（单事务，Destructive）：先重装 fresh 单源文本
//     proxy-pool-dirty-triggers（新函数只引用 test_status 与 proxy_pool_members，
//     不再引用待删列），随后 DROP INDEX idx_proxy_profiles_pool_health_due 与
//     proxy_profiles 三条池健康投影列；失败整体回滚。
//   - Satisfied/Verify：三列与到期索引不存在，且代理档案 dirty 触发器函数
//     文本不含池健康标识、含 NEW.test_status failed 判定与 proxy_pool_members
//     池成员分支，触发器 UPDATE OF 列清单含 test_status。
//
// 执行性 SQL/DDL 全部收敛在本包；schema ensure/fresh 语句仍由 internal/schema
// 单源维护（本包只导入 schema 导出类型与单源语句文本，不产生导入环）。
// 本包内的池健康标识是删除断言/目标声明（静态扫描豁免同 directproxymigration）。
package poolhealthretirement

import "github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"

// revision 52 步骤元数据（元数据与断言不散落硬编码，由本包导出供步骤注册
// 与 print-destructive-targets 合并披露）。
const (
	Revision52  int64 = 52
	StepID52          = "proxy-pool-health-retirement"
	StepTitle52       = "代理池健康探测退役：删除池健康投影列、到期索引与代理检测统一门"
)

// ImplVersion 是迁移步骤的初始实现版本。
const ImplVersion = 1

// schema/表/列/索引/触发器/函数名常量（fresh DDL 与 rev52 目标态唯一事实）。
const (
	SchemaName = "juhe_business"

	ProxyProfilesTable = "proxy_profiles"

	// poolHealthDueIndexName 是池健康探测到期扫描索引（DELETE 目标）。
	poolHealthDueIndexName = "idx_proxy_profiles_pool_health_due"

	// proxyProfileDirtyTriggerFunction 是代理档案 dirty 标脏触发器函数；
	// proxyProfileDirtyTriggerName 是挂在该函数上的触发器。
	proxyProfileDirtyTriggerFunction = "account_list_availability_proxy_profile_dirty_trigger"
	proxyProfileDirtyTriggerName     = "account_list_availability_proxy_profiles"

	// proxyPoolDirtyTriggerSource 是 fresh 单源语句标记（rev52 Apply 据此提取
	// fresh 目标文本重装，与 fresh 形状同文不漂移）。
	proxyPoolDirtyTriggerSource = "proxy-pool-dirty-triggers"
)

// poolHealthColumns 是三条池健康投影列（DELETE 目标，顺序即 Apply 删列序与
// DestructiveTargets 声明序）。
var poolHealthColumns = []string{
	"pool_health_status",
	"pool_health_failure_streak",
	"pool_health_checked_at",
}

// DestructiveTargets 是 revision 52 的逐列 DROP 目标声明（供
// print-destructive-targets 合并披露与发布窗定向备份；由 poolHealthColumns
// 单源派生，顺序一致）。
var DestructiveTargets = buildDestructiveTargets()

func buildDestructiveTargets() []schema.DestructiveTarget {
	targets := make([]schema.DestructiveTarget, 0, len(poolHealthColumns))
	for _, column := range poolHealthColumns {
		targets = append(targets, schema.DestructiveTarget{
			Schema: SchemaName, Table: ProxyProfilesTable, Column: column,
		})
	}
	return targets
}
