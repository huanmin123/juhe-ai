package accountconnector

// revision 37 的存量形状收敛（T248）：生产 revision 26 库在连接器八步交换
// 之外还带着三类历史漂移——两张运行时交接表只由 gateway/jobs 懒建、旧唯一
// 索引未退役、六个授权域外键仍是 CASCADE。它们与连接器数据无关，但本次停写
// 窗口是唯一破坏性窗口；若不在同一事务内收敛，生产升级后
// PostgresActualShapeDigest 仍不等于 fresh，只能再排一次停写窗口补 DDL。
//
// 收敛只做幂等的目标态对齐，不读写业务行：
//   - 两张运行时表/索引按 fresh DDL 补建（存量行原样保留）；
//   - 先确保 idx_account_api_key_runtime_unique 在位，再退役同定义的旧
//     account_api_key_runtime_states_account_fingerprint；
//   - 六个授权域/团队成员外键按设计契约重建为 ON DELETE RESTRICT。
//
// fresh 库由 EnsurePostgres 直接建出同一形状，Satisfied 无需 Apply 即通过；
// 旧库在 Apply 事务内执行，失败随八步交换一起回滚。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// legacyRestrictForeignKeys 是设计契约要求 RESTRICT 的授权域外键：
// 团队/账户逻辑删除不得级联删除授权历史（系统团队与统一授权设计）。
var legacyRestrictForeignKeys = []struct {
	table     string
	name      string
	column    string
	refTable  string
	refColumn string
}{
	{"resource_authorization_grants", "resource_authorization_grants_grantee_system_account_id_fkey", "grantee_system_account_id", "system_accounts", "id"},
	{"resource_authorization_grants", "resource_authorization_grants_grantee_team_id_fkey", "grantee_team_id", "system_teams", "id"},
	{"resource_authorization_sources", "resource_authorization_sources_authorization_id_fkey", "authorization_id", "resource_authorizations", "id"},
	{"resource_authorization_sources", "resource_authorization_sources_source_team_id_fkey", "source_team_id", "system_teams", "id"},
	{"resource_authorizations", "resource_authorizations_grantee_system_account_id_fkey", "grantee_system_account_id", "system_accounts", "id"},
	{"system_team_members", "system_team_members_system_account_id_fkey", "system_account_id", "system_accounts", "id"},
}

// legacyRuntimeColumns 是两张运行时交接表在 fresh DDL 中的列集合；Apply 用
// CREATE TABLE IF NOT EXISTS 补建，Verify 逐列复核，防止存量同名异形表被
// 静默保留。
var legacyRuntimeColumns = []struct {
	table   string
	columns []string
}{
	{
		table: "account_circuit_reconcile_cursors",
		columns: []string{
			"cursor_name", "updated_at_ms", "circuit_scope_key", "saved_at_ms",
		},
	},
	{
		table: "account_health_probe_request_outbox",
		columns: []string{
			"request_id", "account_id", "reason", "trace_id", "source_fence",
			"deadline_at", "status", "consumed_at", "available_at", "created_at", "updated_at",
		},
	},
}

// convergeLegacyShape 在 revision 37 事务内收敛生产 revision 26 的存量形状
// 漂移；所有语句幂等，fresh 库执行后无可见变化。
func convergeLegacyShape(ctx context.Context, tx *sql.Tx) error {
	// 运行时表/索引按 fresh DDL 单源执行（Apply 开头已 SET LOCAL search_path
	// TO juhe_business, public），避免收敛语句与 fresh 定义两处维护。
	for _, source := range []string{
		"account-runtime-outbox-cursors",
		"account-runtime-outbox-probe",
		"account-runtime-outbox-probe-index",
	} {
		statement := schema.SchemaStatementSQLBySource(source)
		if statement == "" {
			return fmt.Errorf("fresh DDL 清单缺少 %s 语句", source)
		}
		if err := execTx(ctx, tx, "9-"+source, statement); err != nil {
			return err
		}
	}
	// 旧唯一索引与新唯一索引定义完全相同；先确保新索引在位再退役旧索引，
	// 避免任何存量库在两步之间失去唯一性约束。key 池运行态表随 revision 46
	// （AI账户多key退役与批量多账户创建设计 §7.3）退役：表缺席（rev46 终态
	// 库，防御路径）时两索引均已随表消失，补建跳过；旧索引退役 DROP IF EXISTS
	// 保持无条件幂等执行。
	runtimeStatesPresent, err := tableExists(ctx, tx, "juhe_business", "account_api_key_runtime_states")
	if err != nil {
		return err
	}
	if runtimeStatesPresent {
		if err := execTx(ctx, tx, "9-ensure-runtime-unique-index", `
			CREATE UNIQUE INDEX IF NOT EXISTS idx_account_api_key_runtime_unique
				ON juhe_business.account_api_key_runtime_states(account_id, key_fingerprint)`); err != nil {
			return err
		}
	}
	if err := execTx(ctx, tx, "9-drop-legacy-runtime-index",
		`DROP INDEX IF EXISTS juhe_business.account_api_key_runtime_states_account_fingerprint`); err != nil {
		return err
	}
	for _, fk := range legacyRestrictForeignKeys {
		if err := execTx(ctx, tx, "9-drop-legacy-fk",
			fmt.Sprintf(`ALTER TABLE juhe_business.%s DROP CONSTRAINT IF EXISTS %s`, fk.table, fk.name)); err != nil {
			return err
		}
		if err := execTx(ctx, tx, "9-add-restrict-fk",
			fmt.Sprintf(`ALTER TABLE juhe_business.%s ADD CONSTRAINT %s
				FOREIGN KEY (%s) REFERENCES juhe_business.%s(%s) ON DELETE RESTRICT`,
				fk.table, fk.name, fk.column, fk.refTable, fk.refColumn)); err != nil {
			return err
		}
	}
	return nil
}

// verifyConvergedShape 复核存量形状收敛结果；未达成时返回 errOldShapeDetected，
// 与八步交换的形状谓词共用 Satisfied/Verify 语义。
func verifyConvergedShape(ctx context.Context, tx *sql.Tx) error {
	for _, spec := range legacyRuntimeColumns {
		exists, err := tableExists(ctx, tx, "juhe_business", spec.table)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("运行时表 %s 缺失: %w", spec.table, errOldShapeDetected)
		}
		for _, column := range spec.columns {
			exists, err := columnExists(ctx, tx, "juhe_business", spec.table, column)
			if err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("运行时表 %s 缺列 %s: %w", spec.table, column, errOldShapeDetected)
			}
		}
	}
	for _, name := range []string{
		"account_circuit_reconcile_cursors_pkey",
		"account_health_probe_request_outbox_pkey",
		"account_health_probe_request_outbox_status_check",
		"account_health_probe_request_outbox_check",
	} {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pg_constraint c
			JOIN pg_class t ON t.oid = c.conrelid
			JOIN pg_namespace n ON n.oid = t.relnamespace
			WHERE n.nspname = 'juhe_business' AND c.conname = $1`, name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("运行时表约束 %s 缺失: %w", name, errOldShapeDetected)
		}
	}
	for _, name := range []string{
		"idx_account_health_probe_request_outbox_pending",
	} {
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM pg_indexes WHERE schemaname = 'juhe_business' AND indexname = $1`, name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("运行时索引 %s 缺失: %w", name, errOldShapeDetected)
		}
	}
	var legacyIndex int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_indexes WHERE schemaname = 'juhe_business'
			AND indexname = 'account_api_key_runtime_states_account_fingerprint'`).Scan(&legacyIndex); err != nil {
		return err
	}
	// key 池运行态表随 revision 46 退役：表在位（rev46 破坏相执行前的存量升级
	// 路径）时唯一索引必须已收敛；表缺席（rev46 终态，fresh 库与后续升级
	// postflight）时索引随表消失，跳过该项要求。
	runtimeStatesPresent, err := tableExists(ctx, tx, "juhe_business", "account_api_key_runtime_states")
	if err != nil {
		return err
	}
	if runtimeStatesPresent {
		var runtimeUnique int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM pg_indexes WHERE schemaname = 'juhe_business' AND indexname = 'idx_account_api_key_runtime_unique'`).Scan(&runtimeUnique); err != nil {
			return err
		}
		if runtimeUnique == 0 {
			return fmt.Errorf("运行时索引 idx_account_api_key_runtime_unique 缺失: %w", errOldShapeDetected)
		}
	}
	if legacyIndex != 0 {
		return fmt.Errorf("旧运行时唯一索引 account_api_key_runtime_states_account_fingerprint 仍在: %w", errOldShapeDetected)
	}
	for _, fk := range legacyRestrictForeignKeys {
		var deleteAction string
		err := tx.QueryRowContext(ctx, `SELECT c.confdeltype FROM pg_constraint c
			JOIN pg_class t ON t.oid = c.conrelid
			JOIN pg_namespace n ON n.oid = t.relnamespace
			WHERE n.nspname = 'juhe_business' AND c.conname = $1 AND t.relname = $2`,
			fk.name, fk.table).Scan(&deleteAction)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("外键 %s 缺失: %w", fk.name, errOldShapeDetected)
		}
		if err != nil {
			return err
		}
		if deleteAction != "r" {
			return fmt.Errorf("外键 %s 删除动作 = %s（want RESTRICT）: %w", fk.name, deleteAction, errOldShapeDetected)
		}
	}
	return nil
}
