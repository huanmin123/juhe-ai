package schema

// 账户内多 Key 退役批（revision 46，AI账户多key退役与批量多账户创建设计
// §7.3）的 fresh DDL 终态断言（纯函数，无 PG 门控）：key 池运行态两表与五枚
// 索引不再进入 ensure 清单、破坏相 DROP 承接存量库、dirty-triggers 触发器组
// 五臂形状派生正确（rev46 臂先于 rev45 臂，防止对缺表库执行 key 池触发器
// CREATE）。fresh 库物理终态（ensure 后 to_regclass 双 NULL）由外部门 PG 用例
// 覆盖；本测试钉住构建期文本形态。

import (
	"strings"
	"testing"
)

func TestAccountApiKeyPoolRetirementFreshDDLShape(t *testing.T) {
	dropStatements := 0
	for _, statement := range postgresSchemaStatements {
		sql := statement.SQL
		if statement.Source == "account-apikey-pool-retirement" {
			dropStatements++
			if !isDestructiveDDL(sql) {
				t.Fatalf("account-apikey-pool-retirement 语句必须是破坏相 DROP: %q", sql)
			}
			continue
		}
		if isDestructiveDDL(sql) {
			continue
		}
		// 加法清单不得再创建两表或其索引（fresh DDL 即 rev46 终态）。
		for _, poison := range []string{
			"CREATE TABLE IF NOT EXISTS account_api_key_runtime_states",
			"CREATE TABLE IF NOT EXISTS account_api_key_pool_probe_cursors",
			"idx_account_api_key_runtime_unique",
			"idx_account_api_key_runtime_status",
			"idx_account_api_key_runtime_probe",
			"idx_account_api_key_runtime_owner",
		} {
			if strings.Contains(sql, poison) {
				t.Fatalf("加法语句 %s 仍创建 key 池运行态对象 %s（revision 46 fresh 终态不得保留）", statement.Source, poison)
			}
		}
	}
	if dropStatements != 2 {
		t.Fatalf("account-apikey-pool-retirement 破坏相语句数 = %d, want 2", dropStatements)
	}

	// dirty-triggers 语句五臂形状：fresh verbatim 臂（rev46 终态原文）不得再
	// 安装 key 池触发器或其函数；rev46 臂判定必须先于 rev45 臂。
	var dirtyTriggers string
	for _, statement := range postgresSchemaStatements {
		if statement.Source == "account-list-projection-pg-dirty-triggers" {
			dirtyTriggers = statement.SQL
			break
		}
	}
	if dirtyTriggers == "" {
		t.Fatalf("fresh 清单缺少 account-list-projection-pg-dirty-triggers 语句")
	}
	verbatimArm, rest, found := strings.Cut(dirtyTriggers, DirtyTriggersShapeGuardRev51Head)
	if !found {
		t.Fatalf("dirty-triggers DO 块缺少 revision 51 臂判定头")
	}
	_, rest, found = strings.Cut(rest, dirtyTriggersShapeGuardRev46Head)
	if !found {
		t.Fatalf("dirty-triggers DO 块缺少 revision 46 臂判定头")
	}
	for _, poison := range []string{
		"account_list_availability_api_key_runtime",
		"account_list_availability_runtime_state_dirty_trigger",
		"account_api_key_runtime_states",
	} {
		if strings.Contains(verbatimArm, poison) {
			t.Fatalf("fresh verbatim 臂仍引用 key 池运行态对象 %s（表已随 revision 46 退役，CREATE TRIGGER 会在 fresh 库 42P01）", poison)
		}
	}
	rev46Arm, rest, found := strings.Cut(rest, dirtyTriggersShapeGuardRev45Head)
	if !found {
		t.Fatalf("dirty-triggers DO 块缺少 revision 45 臂判定头（rev45 存量库升级途中仍需安装表上触发器）")
	}
	if !strings.Contains(rev46Arm, "DROP FUNCTION IF EXISTS juhe_business.account_list_availability_runtime_state_dirty_trigger();") {
		t.Fatalf("revision 46 臂未附带卸载残留的 key 池触发器函数")
	}
	if strings.Contains(rev46Arm, "CREATE TRIGGER account_list_availability_api_key_runtime") {
		t.Fatalf("revision 46 臂不得安装 key 池触发器")
	}
	// rev45/rev39 臂保留 key 池触发器（表在位的存量库判定路径）。
	for _, arm := range []string{DirtyTriggersStatementRev45SQL, DirtyTriggersStatementRev39SQL} {
		if !strings.Contains(arm, "CREATE TRIGGER account_list_availability_api_key_runtime") ||
			!strings.Contains(arm, "CREATE OR REPLACE FUNCTION account_list_availability_runtime_state_dirty_trigger()") {
			t.Fatalf("rev45/rev39 存量形状臂必须保留 key 池触发器与函数（表在位库的升级途经形态）")
		}
	}
}

// TestDirtyTriggersStatementRev46SQLDerivation 钉住 Rev46SQL 派生的行数守恒与
// 删除完整性：Rev45SQL 原位删除函数块（10 行 + 1 空行）与触发器块（4 行），
// 追加 1 行函数卸载，其余文本逐字一致。
func TestDirtyTriggersStatementRev46SQLDerivation(t *testing.T) {
	removedLines := strings.Count(dirtyTriggersStatementRev46RuntimeFunctionBlock, "\n") +
		strings.Count(dirtyTriggersStatementRev46RuntimeTriggerBlock, "\n")
	wantLines := strings.Count(DirtyTriggersStatementRev45SQL, "\n") - removedLines + 1
	if got := strings.Count(DirtyTriggersStatementRev46SQL, "\n"); got != wantLines {
		t.Fatalf("Rev46SQL 行数 = %d, want %d（Rev45SQL %d − 派生删除 %d + 卸载行 1）",
			got, wantLines, strings.Count(DirtyTriggersStatementRev45SQL, "\n"), removedLines)
	}
	for _, poison := range []string{
		"account_api_key_runtime_states",
		"CREATE TRIGGER account_list_availability_api_key_runtime",
		"CREATE OR REPLACE FUNCTION account_list_availability_runtime_state_dirty_trigger()",
		"'api_key_runtime_changed'",
	} {
		if strings.Contains(DirtyTriggersStatementRev46SQL, poison) {
			t.Fatalf("Rev46SQL 仍含 key 池运行态引用 %s（派生删除不完整）", poison)
		}
	}
	if !strings.Contains(DirtyTriggersStatementRev46SQL, "DROP FUNCTION IF EXISTS juhe_business.account_list_availability_runtime_state_dirty_trigger();") {
		t.Fatalf("Rev46SQL 缺少 key 池触发器函数卸载行")
	}
}
