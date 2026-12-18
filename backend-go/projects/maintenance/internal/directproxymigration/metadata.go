// Package directproxymigration 执行代理池关系反转批（2026-12-18 用户裁决）
// 的两个破坏性升级步骤：
//
//   - revision 50（数据迁移）：把存量直连代理绑定账户（含软删账户与含软删
//     家庭行）迁移为共享单成员代理池，账户改绑池、写粘性租约、家庭
//     shared_config 旧键改写为池键并按 canonical 键序重序列化；单事务、无
//     迁移映射表、幂等。Preflight 对阻断项 fail-closed，对人工复核项输出
//     报告。
//   - revision 51（破坏性 DDL）：删除账户直连代理绑定列、互斥 CHECK、外键与
//     索引，同事务重装可用性 dirty 触发器组（shape guard 选 rev51 臂）与
//     代理池 dirty 触发器组（池成员分支），Satisfied/Verify 逐函数精确断言。
//
// 执行性 SQL/DDL 全部收敛在本包；schema ensure/fresh 语句仍由 internal/schema
// 单源维护（本包只导入 schema 导出类型与导出触发器文本，不产生导入环）。
// 静态扫描门显式豁免本目录（rev50/51 条件 SQL 必然包含直连列名）。
package directproxymigration

import "github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"

// revision 50 步骤元数据（N3：元数据与断言不硬编码列名，由本包导出）。
const (
	Revision50  int64 = 50
	StepID50          = "direct-proxy-account-pool-migration"
	StepTitle50       = "账户直连代理迁移：存量直连账户改绑共享单成员代理池（含软删账户、家庭共享配置与粘性租约）"

	Revision51  int64 = 51
	StepID51          = "accounts-direct-proxy-binding-retirement"
	StepTitle51       = "账户直连代理绑定退役：直连绑定列、互斥检查约束、外键、索引与触发器直连分支清理"
)

// ImplVersion 是两个迁移步骤共用的初始实现版本。
const ImplVersion = 1

// DestructiveTargets 是 revision 51 的逐列 DROP 目标声明（供
// print-destructive-targets 合并披露与发布窗定向备份；rev50 无 DROP 目标）。
var DestructiveTargets = []schema.DestructiveTarget{
	{Schema: "juhe_business", Table: "accounts", Column: "proxy_profile_id"},
}

// 聚合池名约束。仓库内 proxy_pools.name 列无显式 DB 长度 CHECK / 路由长度
// 上限；迁移按 200 字符（rune）作为池名列上限截断主名，确保「主名+后缀」不
// 超限，与同域描述文本 200 字符惯例一致。
const (
	// MaxPoolNameRunes 是池名候选的最大字符数（按 Unicode rune 计）。
	MaxPoolNameRunes = 200
	// MaxPoolNameAttempts 是单个代理生成池名的最大尝试次数（第 1 次为原名，
	// 重名时依次追加「（单成员池）」「（单成员池 2）」…；耗尽即整事务回滚）。
	MaxPoolNameAttempts = 100
)

// 迁移固定文案。
const (
	migrationPoolDescription = "由直接代理账户自动迁移生成的单成员池"
	poolStrategyRoundRobin   = "round_robin"
	poolMemberWeight         = 1
	poolMemberPriority       = 0
	leaseReasonInitial       = "initial"

	familySharedProxyProfileKey = "proxyProfileId"
	familySharedProxyPoolKey    = "proxyPoolId"
)
