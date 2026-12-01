package circuitstore

// 账户协议（revision 41 起全表非空的 accounts.protocol_face）在列表投影中的
// 回归测试：CTE 与外层列清单同时带出该列，payload 恒写 protocolFace 键。
// 扫描 dest 顺序见 scanManagementRow，与列清单严格一致（BUG-0373 教训）。

import (
	"strings"
	"testing"
)

// TestManagementPageSQLProtocolFaceConstruction 断言分页 SQL 的 CTE 与
// 外层列清单都带出 protocol_face，且直接读 accounts 自身列（实例行已继承
// 来源协议，不再 COALESCE 来源账户）。
func TestManagementPageSQLProtocolFaceConstruction(t *testing.T) {
	loader := &ProjectionItemLoader{}
	sql := loader.managementPageSQL(1)
	for _, needle := range []string{
		"COALESCE(accounts.protocol_face, '') AS protocol_face",
		"account_rows.protocol_face,",
	} {
		if !strings.Contains(sql, needle) {
			t.Fatalf("分页 SQL 缺少协议片段 %q", needle)
		}
	}
	// COALESCE 只把裸插入夹具行的 NULL 投影为空串（生产列 NOT NULL 恒非空），
	// 不得按来源账户回退协议。
	if strings.Contains(sql, "COALESCE(source_accounts.protocol_face") {
		t.Fatal("分页 SQL 不得再按来源账户回退协议（revision 41 全表非空）")
	}
}

// TestBuildBasePayloadProtocolFace 覆盖 payload 写入：协议值恒写键。
func TestBuildBasePayloadProtocolFace(t *testing.T) {
	row := managementRow{
		id: "acc-face", systemAccountID: "sys-1", ownerSystemAccountID: "sys-1",
		protocolFace: "responses",
	}
	payload := buildBasePayload(row, nil, nil)
	if payload["protocolFace"] != "responses" {
		t.Fatalf("协议必须写入 payload: %v", payload["protocolFace"])
	}
	row.protocolFace = "video"
	payload = buildBasePayload(row, nil, nil)
	if payload["protocolFace"] != "video" {
		t.Fatalf("五域协议（域名）必须写入 payload: %v", payload["protocolFace"])
	}
}
