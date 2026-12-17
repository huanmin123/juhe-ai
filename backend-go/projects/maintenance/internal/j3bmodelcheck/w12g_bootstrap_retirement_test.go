package j3bmodelcheck

// w12g 波次补充：2026-12-17 Token 探针/基线退役后的 bootstrap 契约用例
// （模型检测设计 §8「退役 schema 清理边界」）。断言 postgresSchema 与 apply
// 执行语句不再包含退役表/索引/列；旧库保留多余表/列时 inspect 只校验新期望
// 清单、bootstrap 不报错且不重放 DDL（bootstrap 自身不物理 DROP，多余对象
// 运行期忽略；生产存量对象已于 2026-12-17 经单独授权清理）。

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
)

// w12gRetiredDDLFragments 是退役对象名/列名片段（含子串覆盖，如 intercept
// 同时覆盖 median_intercept 等变体）：postgresSchema 与 apply 执行语句都
// 不应再包含它们。
var w12gRetiredDDLFragments = []string{
	"model_token_intercept_baseline_versions",
	"idx_model_token_intercept_baseline_active",
	"usage_integrity_status",
	"tokenizer_version",
	"feature_version",
	"padding_tokens",
	"local_input_tokens",
	"reported_input_tokens",
	"cached_input_tokens",
	"constraint_passed",
	"feature_1",
	"upstream_bucket_hmac",
	"cohort_key_hmac",
	"population_key_hmac",
	"probe_key_hmac",
	"system_fingerprint_hmac",
	"slope",
	"intercept",
	"paired_distance",
	"paired_baseline",
	"baseline_version",
}

// w12gContractTableRows / w12gContractColumnRows / w12gContractConstraintRows /
// w12gContractIndexRows 从现行 contracts 期望清单生成 fake inspect 行，形状与
// inspectTx 的 Scan 目标一致（多余行由调用方追加，模拟旧库残留对象）。
func w12gContractTableRows(extra ...string) *w12gFakeRows {
	rows := make([][]driver.Value, 0, len(contracts.J3BModelCheckTables)+len(extra))
	for _, table := range contracts.J3BModelCheckTables {
		rows = append(rows, []driver.Value{table})
	}
	for _, table := range extra {
		rows = append(rows, []driver.Value{table})
	}
	return &w12gFakeRows{columns: []string{"table_name"}, rows: rows}
}

func w12gContractColumnRows(extra ...[]driver.Value) *w12gFakeRows {
	rows := make([][]driver.Value, 0)
	for table, columns := range contracts.J3BModelCheckColumns {
		for column, spec := range columns {
			nullable := "NO"
			if spec.Nullable {
				nullable = "YES"
			}
			rows = append(rows, []driver.Value{table, column, spec.DataType, spec.UdtName, nullable})
		}
	}
	rows = append(rows, extra...)
	return &w12gFakeRows{columns: []string{"t", "c", "d", "u", "n"}, rows: rows}
}

func w12gContractConstraintRows() *w12gFakeRows {
	rows := make([][]driver.Value, 0, len(contracts.J3BModelCheckConstraints))
	for table, defs := range contracts.J3BModelCheckConstraints {
		for _, def := range defs {
			rows = append(rows, []driver.Value{table, def})
		}
	}
	return &w12gFakeRows{columns: []string{"t", "d"}, rows: rows}
}

func w12gContractIndexRows() *w12gFakeRows {
	rows := make([][]driver.Value, 0, len(contracts.J3BModelCheckIndexes))
	for name, def := range contracts.J3BModelCheckIndexes {
		rows = append(rows, []driver.Value{name, def})
	}
	return &w12gFakeRows{columns: []string{"indexname", "indexdef"}, rows: rows}
}

func w12gAssertExecsNoRetiredObjects(t *testing.T, execs []string) {
	t.Helper()
	joined := strings.Join(execs, "\n")
	for _, retired := range w12gRetiredDDLFragments {
		if strings.Contains(joined, retired) {
			t.Fatalf("apply 执行语句包含退役对象 %q", retired)
		}
	}
}

func TestW12GPostgresSchemaDropsRetiredObjects(t *testing.T) {
	for _, ddl := range []string{postgresSchema, postgresTriggerKindCheckMigration} {
		for _, retired := range w12gRetiredDDLFragments {
			if strings.Contains(ddl, retired) {
				t.Fatalf("bootstrap DDL 仍包含退役对象 %q", retired)
			}
		}
	}
}

// TestW12GBootstrapApplyExecutesNoRetiredObjects：全新库（juhe_j3b 无表）apply
// 路径——第一轮 inspect 全缺 → 执行 postgresSchema → 第二轮 inspect 全命中 →
// Ready。捕获全部 ExecContext 语句，断言不含任何退役对象。
func TestW12GBootstrapApplyExecutesNoRetiredObjects(t *testing.T) {
	ctx := context.Background()
	master := func() w12gFakeQuery {
		return w12gFakeQuery{match: "current_database()", rows: &w12gFakeRows{columns: []string{"a", "b"}, rows: [][]driver.Value{{"db", "juhe_maintenance"}}}}
	}
	owner := func() w12gFakeQuery { return w12gPgOwnerRow() }
	conn := &w12gFakeConn{queries: []w12gFakeQuery{
		master(), owner(),
		{match: "information_schema.tables WHERE", rows: &w12gFakeRows{columns: []string{"table_name"}}},
		{match: "pg_indexes", rows: &w12gFakeRows{columns: []string{"indexname", "indexdef"}}},
		master(), owner(),
		{match: "information_schema.tables WHERE", rows: w12gContractTableRows()},
		{match: "information_schema.columns", rows: w12gContractColumnRows()},
		{match: "pg_constraint", rows: w12gContractConstraintRows()},
		{match: "pg_indexes", rows: w12gContractIndexRows()},
	}}
	db := w12gFakeDB(t, conn)
	report, err := Run(ctx, db, true)
	if err != nil {
		t.Fatalf("全新库 apply 必须成功: %v", err)
	}
	if !report.Applied {
		t.Fatalf("全新库 apply 必须标记 Applied: %+v", report)
	}
	if len(conn.execs) == 0 {
		t.Fatal("fake driver 未捕获到任何执行语句")
	}
	w12gAssertExecsNoRetiredObjects(t, conn.execs)
}

// TestW12GBootstrapReadyIgnoresLegacyObjects：旧库存量形态——全部契约对象在位，
// 另有退役基线表与退役列（tokenizer_version / padding_tokens /
// usage_integrity_status）残留。inspect 只校验新期望清单，多余对象被忽略：
// bootstrap 不报错、不重放 postgresSchema。
func TestW12GBootstrapReadyIgnoresLegacyObjects(t *testing.T) {
	ctx := context.Background()
	master := func() w12gFakeQuery {
		return w12gFakeQuery{match: "current_database()", rows: &w12gFakeRows{columns: []string{"a", "b"}, rows: [][]driver.Value{{"db", "juhe_maintenance"}}}}
	}
	owner := func() w12gFakeQuery { return w12gPgOwnerRow() }
	conn := &w12gFakeConn{queries: []w12gFakeQuery{
		master(), owner(),
		{match: "information_schema.tables WHERE", rows: w12gContractTableRows("model_token_intercept_baseline_versions")},
		{match: "information_schema.columns", rows: w12gContractColumnRows(
			[]driver.Value{"model_check_observations", "tokenizer_version", "text", "text", "NO"},
			[]driver.Value{"model_check_observations", "padding_tokens", "integer", "int4", "NO"},
			[]driver.Value{"model_check_observations", "feature_1", "double precision", "float8", "YES"},
			[]driver.Value{"model_account_trust_results", "usage_integrity_status", "text", "text", "NO"},
		)},
		{match: "pg_constraint", rows: w12gContractConstraintRows()},
		{match: "pg_indexes", rows: w12gContractIndexRows()},
	}}
	db := w12gFakeDB(t, conn)
	report, err := Run(ctx, db, true)
	if err != nil {
		t.Fatalf("旧库多余表/列必须被忽略且 bootstrap 不报错: %v", err)
	}
	if !report.Ready() {
		t.Fatalf("含残留对象的存量库不应报漂移: %+v", report)
	}
	for _, exec := range conn.execs {
		if strings.Contains(exec, "CREATE TABLE") {
			t.Fatalf("Ready 存量库不应重放 postgresSchema: %.120s", exec)
		}
	}
	w12gAssertExecsNoRetiredObjects(t, conn.execs)
}
