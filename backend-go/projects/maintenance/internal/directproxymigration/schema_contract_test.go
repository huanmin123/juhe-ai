package directproxymigration

import (
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// TestRev51GuardArmOrderAndTriggerText 钉住 D7 的触发器收敛契约：
//   - 冻结历史文本 Legacy/Rev39 不改（仍含旧直连列引用）；
//   - Rev51 派生文本在 Rev46 文本基础上去掉 accounts 直连列引用；
//   - projection 形状自适应语句中 rev51 guard 臂位于 rev46 文本之前；
//   - fresh 首臂（account_type 存在分支）已同步为 rev51 兼容文本；
//   - proxy-pool 裸文本收敛（无直连分支，保留池成员分支）。
func TestRev51GuardArmOrderAndTriggerText(t *testing.T) {
	// 冻结文本保持不变（仍含旧 accounts 直连列 ROW 比较引用）。
	frozen := map[string]string{
		"legacy": schema.DirtyTriggersStatementLegacySQL,
		"rev39":  schema.DirtyTriggersStatementRev39SQL,
	}
	for name, text := range frozen {
		if !strings.Contains(text, "\n    new_accounts."+legacyDirectProxyColumn+",\n") {
			t.Fatalf("冻结文本 %s 缺少旧 new_accounts 直连列 ROW 引用（冻结文本不得改写）", name)
		}
		if !strings.Contains(text, "\n    old_accounts."+legacyDirectProxyColumn+",\n") {
			t.Fatalf("冻结文本 %s 缺少旧 old_accounts 直连列 ROW 引用（冻结文本不得改写）", name)
		}
	}
	// Rev51 派生文本去掉了旧 accounts 直连列引用（两行 ROW 比较）。
	rev51 := schema.DirtyTriggersStatementRev51SQL
	for _, token := range []string{
		"new_accounts." + legacyDirectProxyColumn,
		"old_accounts." + legacyDirectProxyColumn,
		"accounts." + legacyDirectProxyColumn,
	} {
		if strings.Contains(rev51, token) {
			t.Fatalf("DirtyTriggersStatementRev51SQL 仍含旧直连列引用 %q", token)
		}
	}
	if !strings.Contains(rev51, "new_accounts.proxy_pool_id") || !strings.Contains(rev51, "old_accounts.proxy_pool_id") {
		t.Fatal("DirtyTriggersStatementRev51SQL 应保留 proxy_pool_id ROW 比较引用")
	}
	if !strings.Contains(schema.DirtyTriggersShapeGuardRev51Head, "column_name = '"+legacyDirectProxyColumn+"'") {
		t.Fatal("DirtyTriggersShapeGuardRev51Head 判定列名不符（应为直连代理绑定列）")
	}
	if !strings.Contains(schema.DirtyTriggersShapeGuardRev51Head, "NOT EXISTS") {
		t.Fatal("DirtyTriggersShapeGuardRev51Head 应使用 NOT EXISTS 列缺席判定")
	}

	full := schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")
	if full == "" {
		t.Fatal("fresh DDL 缺少 account-list-projection-pg-dirty-triggers")
	}
	rev51GuardPos := strings.Index(full, schema.DirtyTriggersShapeGuardRev51Head)
	rev51TextPos := strings.Index(full, schema.DirtyTriggersStatementRev51SQL)
	rev46TextPos := strings.Index(full, schema.DirtyTriggersStatementRev46SQL)
	if rev51GuardPos < 0 || rev51TextPos < 0 || rev46TextPos < 0 {
		t.Fatalf("projection 语句缺少 rev51/rev46 文本：guard=%d rev51=%d rev46=%d",
			rev51GuardPos, rev51TextPos, rev46TextPos)
	}
	if rev51GuardPos >= rev46TextPos {
		t.Fatalf("rev51 guard 臂必须位于 rev46 文本之前（否则 rev51 后 rev46 臂仍命中装回旧文本）：guard=%d rev46=%d",
			rev51GuardPos, rev46TextPos)
	}
	if rev51TextPos >= rev46TextPos {
		t.Fatal("rev51 派生文本必须位于 rev46 文本之前")
	}
	// fresh 首臂（rev51 guard 臂之前的 fresh 文本）已去旧 accounts 列引用。
	freshArm := full[:rev51GuardPos]
	for _, token := range []string{
		"new_accounts." + legacyDirectProxyColumn,
		"old_accounts." + legacyDirectProxyColumn,
		"accounts." + legacyDirectProxyColumn,
	} {
		if strings.Contains(freshArm, token) {
			t.Fatalf("fresh 首臂文本仍含旧直连列引用 %q", token)
		}
	}

	proxyPoolSQL := schema.SchemaStatementSQLBySource("proxy-pool-dirty-triggers")
	if proxyPoolSQL == "" {
		t.Fatal("fresh DDL 缺少 proxy-pool-dirty-triggers")
	}
	if strings.Contains(proxyPoolSQL, "accounts."+legacyDirectProxyColumn) {
		t.Fatal("proxy-pool-dirty-triggers fresh 文本仍含 accounts 直连分支")
	}
	if !strings.Contains(proxyPoolSQL, "proxy_pool_members."+legacyDirectProxyColumn) {
		t.Fatal("proxy-pool-dirty-triggers fresh 文本缺少 proxy_pool_members 池成员分支")
	}
	// fresh 池成员分支 SQL 中应出现 accounts 池绑定列（保留实际池路径）。
	if !strings.Contains(proxyPoolSQL, "proxy_pool_members.pool_id = accounts.proxy_pool_id") {
		t.Fatal("proxy-pool-dirty-triggers 缺少池成员分支 accounts.proxy_pool_id JOIN")
	}
	// rev52 同批收敛（独立池健康探测退役）：fresh proxy-pool 文本改写为
	// test_status failed 布尔跃迁门后，rev51 Apply 单源装入的就是 rev52 目标
	// 文本——rev51 Verify 的逐函数断言（不含 accounts 直连分支、含池成员分支）
	// 对新文本必须仍成立（上面两条断言覆盖），此处额外钉住：文本不再引用池
	// 健康列（rev51 形状库删列前重装后，旧 dead 分支不得残留）。
	for _, poolHealthToken := range []string{"pool_health_status", "pool_health_failure_streak", "pool_health_checked_at"} {
		if strings.Contains(proxyPoolSQL, poolHealthToken) {
			t.Fatalf("proxy-pool-dirty-triggers fresh 文本仍含池健康标识 %q（rev52 退役）", poolHealthToken)
		}
	}
	if !strings.Contains(proxyPoolSQL, "((OLD.test_status = 'failed') IS NOT DISTINCT FROM (NEW.test_status = 'failed'))") {
		t.Fatal("proxy-pool-dirty-triggers fresh 文本缺 test_status failed 布尔跃迁判定（rev52 目标门）")
	}
	if !strings.Contains(proxyPoolSQL, "AFTER UPDATE OF name, type, enabled, test_status ON proxy_profiles") {
		t.Fatal("proxy-pool-dirty-triggers fresh 触发器未按 UPDATE OF name/type/enabled/test_status 监听（rev52 目标门）")
	}
}

// TestFreshAccountsDDLRetiresLegacyBinding 钉住 fresh DDL 收敛：
// accounts 建表不含旧直连列、互斥 CHECK、旧直连外键与对应索引；池绑定外键
// 保留；兜底 DO 块保留 accounts_proxy_pool_id_fkey 分支且不含旧列。
func TestFreshAccountsDDLRetiresLegacyBinding(t *testing.T) {
	var accountsCreate string
	for _, statement := range schema.Statements() {
		if strings.Contains(statement, "CREATE TABLE IF NOT EXISTS accounts (") {
			accountsCreate = statement
		}
		if strings.Contains(statement, accountsProxyProfileIndexName) {
			t.Fatalf("fresh DDL 仍包含退役索引 %s", accountsProxyProfileIndexName)
		}
	}
	if accountsCreate == "" {
		t.Fatal("fresh DDL 未找到 accounts 建表语句")
	}
	for _, forbidden := range []string{
		" " + legacyDirectProxyColumn + " ",
		legacyDirectProxyColumn + ",",
		"CONSTRAINT " + accountsProxyTargetCheckConstraint,
		"FOREIGN KEY (" + legacyDirectProxyColumn + ")",
	} {
		if strings.Contains(accountsCreate, forbidden) {
			t.Fatalf("fresh accounts 建表仍含退役契约片段 %q", forbidden)
		}
	}
	if !strings.Contains(accountsCreate, "FOREIGN KEY (proxy_pool_id) REFERENCES proxy_pools(id) ON DELETE RESTRICT") {
		t.Fatal("fresh accounts 建表缺 proxy_pool_id 池绑定外键")
	}
	guardSQL := schema.SchemaStatementSQLBySource("accounts-proxy-target-single-check")
	if guardSQL == "" {
		t.Fatal("fresh DDL 缺少 accounts-proxy-target-single-check 兜底 DO 块")
	}
	if !strings.Contains(guardSQL, "accounts_proxy_pool_id_fkey") {
		t.Fatal("兜底 DO 块应保留 accounts_proxy_pool_id_fkey 外键补挂分支")
	}
	if strings.Contains(guardSQL, legacyDirectProxyColumn) {
		t.Fatal("兜底 DO 块不应再引用退役直连列")
	}
}
