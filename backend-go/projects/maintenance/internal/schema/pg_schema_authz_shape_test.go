package schema

import (
	"strings"
	"testing"
)

// 形状指纹覆盖 CHECK 的 NOT VALID 标志：授权治理的 status/ended CHECK 由
// revision 31/33 升级步骤在校验态重建，fresh DDL 必须同态，否则
// PostgresActualShapeDigest 与 fresh 永久不一致（T240 真实 PG 演练发现）。
func TestAuthzGovernanceChecksMatchUpgradeShape(t *testing.T) {
	validatedSources := []string{
		"authz-governance-grants-status-check",
		"authz-governance-grants-ended-at-check",
		"authz-governance-runtime-status-check",
		"authz-governance-sources-status-check",
		"authz-governance-sources-ended-at-check",
	}
	for _, source := range validatedSources {
		sql := SchemaStatementSQLBySource(source)
		if sql == "" {
			t.Fatalf("fresh DDL 缺少 %s", source)
		}
		if strings.Contains(sql, "NOT VALID") {
			t.Fatalf("%s 必须与升级步骤的校验态一致，不得带 NOT VALID", source)
		}
	}
	// 来源类型 CHECK 不由 revision 31/33 重建，fresh 与存量库都保持 NOT VALID。
	typeCheck := SchemaStatementSQLBySource("authz-governance-sources-type-check")
	if typeCheck == "" || !strings.Contains(typeCheck, "NOT VALID") {
		t.Fatal("authz-governance-sources-type-check 应保持 NOT VALID（升级步骤不重建）")
	}
}
