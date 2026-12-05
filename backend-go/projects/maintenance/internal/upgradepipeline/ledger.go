// 升级账本读写（升级兼容与迁移账本设计 §7.2）。DDL 权威在
// internal/schema/upgrade_ledger.go；本文件只做行级读写与状态机迁移。
package upgradepipeline

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// MigrationRow 是 schema_migrations 一行的读取投影。
type MigrationRow struct {
	Revision    int64
	StepID      string
	Status      string // running | applied
	Checksum    string
	ImplVersion int
	Adopted     bool
	DetailJSON  string
}

// SchemaState 是 schema_state 单行的读取投影。
type SchemaState struct {
	Revision                  int64
	Digest                    string
	AppVersion                string
	ConvergedAt               string
	MinReadableBinaryRevision int64
	ExpandCompleted           bool
}

// EnsureLedger 幂等创建账本两表（幂等 DDL 见 schema 包；upgrade 每次运行先执行）。
func EnsureLedger(ctx context.Context, db *sql.DB) error {
	return ensureLedgerDDL(ctx, db)
}

// ReadSchemaState 读取单行 state；表缺失/无行返回 Revision=0（零值语义，
// §9.4-4）。
func ReadSchemaState(ctx context.Context, db *sql.DB) (SchemaState, error) {
	state := SchemaState{ExpandCompleted: true}
	var stateID int
	hasNewColumns, err := ledgerColumnReady(ctx, db, "schema_state", "min_readable_binary_revision")
	if err != nil {
		return SchemaState{}, err
	}
	if hasNewColumns {
		err = db.QueryRowContext(ctx,
			`SELECT id, schema_revision, schema_digest, app_version, converged_at,
			        min_readable_binary_revision, expand_completed
			 FROM juhe_business.schema_state WHERE id = 1`,
		).Scan(&stateID, &state.Revision, &state.Digest, &state.AppVersion, &state.ConvergedAt,
			&state.MinReadableBinaryRevision, &state.ExpandCompleted)
	} else {
		err = db.QueryRowContext(ctx,
			`SELECT id, schema_revision, schema_digest, app_version, converged_at FROM juhe_business.schema_state WHERE id = 1`,
		).Scan(&stateID, &state.Revision, &state.Digest, &state.AppVersion, &state.ConvergedAt)
	}
	if err == sql.ErrNoRows {
		return SchemaState{}, nil
	}
	if err != nil {
		// 表不存在视为未初始化（首次升级）；其余错误上抛。
		if isUndefinedTable(err) {
			return SchemaState{}, nil
		}
		return SchemaState{}, fmt.Errorf("读取 schema_state 失败: %w", err)
	}
	return state, nil
}

// ReadMigrations 读取全部账本行；表缺失返回空 map（首次升级）。
func ReadMigrations(ctx context.Context, db *sql.DB) (map[int64]MigrationRow, error) {
	rows := map[int64]MigrationRow{}
	ready, err := ledgerTableReady(ctx, db)
	if err != nil {
		return nil, err
	}
	if !ready {
		return rows, nil
	}
	result, err := db.QueryContext(ctx,
		`SELECT revision, step_id, status, checksum, impl_version, adopted, COALESCE(detail_json, '')
		 FROM juhe_business.schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("读取 schema_migrations 失败: %w", err)
	}
	defer result.Close()
	for result.Next() {
		var row MigrationRow
		if err := result.Scan(&row.Revision, &row.StepID, &row.Status, &row.Checksum, &row.ImplVersion, &row.Adopted, &row.DetailJSON); err != nil {
			return nil, fmt.Errorf("扫描 schema_migrations 行失败: %w", err)
		}
		rows[row.Revision] = row
	}
	return rows, result.Err()
}

// MarkRunning 写入/改写 running 行（幂等重跑直接覆盖 started_at 与 checksum）。
// 冲突分支带 step_id/title/target 一致性守卫（T84-2，§7.4）：读取侧 checksum
// 校验拦截「改名/改目标」篡改后，本守卫兜住读取与写入之间的窗口——不一致时
// 拒绝覆盖（0 行更新报错），不静默吞掉篡改证据。destructive 不参与写侧比较：
// 该列同时是运行中断标记（MarkApplied / ClearCompletedDestructiveMarkers 把
// applied 行清成 false），比较它会让「已执行完成的破坏性步骤提升 ImplVersion」
// 的重求值恒 0 行更新（2026-12-05 守卫修正）；定义一致性由 checksum（含
// destructive）+ 三列守卫承担。
func MarkRunning(ctx context.Context, db *sql.DB, step Step, phase UpgradePhase, onlineSafe bool, appVersion string, started time.Time) error {
	result, err := db.ExecContext(ctx, `
INSERT INTO juhe_business.schema_migrations
  (revision, step_id, title, target, destructive, status, checksum, impl_version, adopted, started_at, app_version, phase, online_safe)
VALUES ($1, $2, $3, $4, $5, 'running', $6, $7, false, $8, $9, $10, $11)
ON CONFLICT (revision) DO UPDATE SET
  status = 'running', checksum = EXCLUDED.checksum, impl_version = EXCLUDED.impl_version,
  started_at = EXCLUDED.started_at, app_version = EXCLUDED.app_version,
  phase = EXCLUDED.phase, online_safe = EXCLUDED.online_safe, detail_json = NULL
WHERE juhe_business.schema_migrations.step_id = EXCLUDED.step_id
  AND juhe_business.schema_migrations.title = EXCLUDED.title
  AND juhe_business.schema_migrations.target = EXCLUDED.target`,
		step.Revision, step.ID, step.Title, string(step.Target), step.Destructive,
		step.Checksum(), step.ImplVersion, formatTime(started), appVersion, string(phase), onlineSafe)
	if err != nil {
		return fmt.Errorf("写步骤 running 行失败（%s）: %w", step.ID, err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf(
			"账本行与本二进制步骤定义不一致（revision=%d，step_id/title/target/destructive 任一不匹配），拒绝覆盖写 running 行（%s）",
			step.Revision, step.ID)
	}
	return nil
}

// MarkApplied 将 running 行推进为 applied（§7.2 状态机唯一终态）。applied 即
// 步骤成功完成：同语句清除 destructive/phase 中断标记——schemagate 以
// max(revision) 行的这两个字段判定升级是否中断，applied 残留标记会让 contract
// 完成后的所有二进制 fail-fast。
func MarkApplied(ctx context.Context, db *sql.DB, step Step, durationMs int64, appVersion string, applied time.Time) error {
	result, err := db.ExecContext(ctx, `
UPDATE juhe_business.schema_migrations
SET status = 'applied', destructive = false, phase = '', applied_at = $1, duration_ms = $2, app_version = $3, detail_json = NULL
WHERE revision = $4::bigint AND status = 'running'`,
		formatTime(applied), durationMs, appVersion, step.Revision)
	if err != nil {
		return fmt.Errorf("写步骤 applied 行失败（%s）: %w", step.ID, err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("步骤 %s 无 running 行可推进（账本状态机被外部改动）", step.ID)
	}
	return nil
}

// ClearCompletedDestructiveMarkers 清除已完成（applied）破坏性步骤行上残留的
// 中断标记（destructive=true / phase='contract'）。历史中断库重跑 contract 时
// pending 为空、不会经过 MarkApplied，残留标记会让 schemagate 永久拦截所有
// 二进制——contract/all 收尾统一调用兜底。
func ClearCompletedDestructiveMarkers(ctx context.Context, db *sql.DB) (int64, error) {
	result, err := db.ExecContext(ctx, `
UPDATE juhe_business.schema_migrations
SET destructive = false, phase = ''
WHERE status = 'applied' AND (destructive = true OR phase = 'contract')`)
	if err != nil {
		return 0, fmt.Errorf("清理已完成破坏性步骤中断标记失败: %w", err)
	}
	return result.RowsAffected()
}

// MarkAdopted 记账 adopt（Satisfied 为真，未执行 Apply；impl_version 漂移时
// 重求值后同步更新 impl_version，§7.4）。已存在行走 UPDATE（不翻转历史证据，
// I8 裁决口径），无行则插入；冲突分支与 MarkRunning 同一带 step_id/title/
// target 一致性守卫（T84-2；destructive 列不参与比较，理由见 MarkRunning），
// 不一致拒绝写而非静默记账。
func MarkAdopted(ctx context.Context, db *sql.DB, step Step, phase UpgradePhase, onlineSafe bool, appVersion string, adopted time.Time) error {
	result, err := db.ExecContext(ctx, `
INSERT INTO juhe_business.schema_migrations
  (revision, step_id, title, target, destructive, status, checksum, impl_version, adopted, started_at, applied_at, duration_ms, app_version, phase, online_safe)
VALUES ($1, $2, $3, $4, $5, 'applied', $6, $7, true, $8, $8, 0, $9, $10, $11)
ON CONFLICT (revision) DO UPDATE SET
  status = 'applied', adopted = true, impl_version = EXCLUDED.impl_version, phase = EXCLUDED.phase,
  online_safe = EXCLUDED.online_safe
WHERE juhe_business.schema_migrations.step_id = EXCLUDED.step_id
  AND juhe_business.schema_migrations.title = EXCLUDED.title
  AND juhe_business.schema_migrations.target = EXCLUDED.target`,
		step.Revision, step.ID, step.Title, string(step.Target), step.Destructive,
		step.Checksum(), step.ImplVersion, formatTime(adopted), appVersion, string(phase), onlineSafe)
	if err != nil {
		return fmt.Errorf("写步骤 adopted 行失败（%s）: %w", step.ID, err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf(
			"账本行与本二进制步骤定义不一致（revision=%d，step_id/title/target/destructive 任一不匹配），拒绝覆盖写 adopted 行（%s）",
			step.Revision, step.ID)
	}
	return nil
}

// RecordStepFailure 把最近一次失败覆盖写进 running 行的 detail_json（§7.2；
// 历史诊断靠 --report-out 落盘，不进账本）。
func RecordStepFailure(ctx context.Context, db *sql.DB, step Step, detail Detail, applyErr error) error {
	payload := map[string]any{"error": applyErr.Error()}
	if detail != nil {
		payload["detail"] = detail
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		encoded = []byte(fmt.Sprintf(`{"error":%q,"marshal_error":%q}`, applyErr.Error(), err.Error()))
	}
	_, err = db.ExecContext(ctx,
		`UPDATE juhe_business.schema_migrations SET detail_json = $2 WHERE revision = $1::bigint AND status = 'running'`,
		step.Revision, string(encoded))
	if err != nil {
		return fmt.Errorf("写步骤失败 detail_json 失败（%s）: %w", step.ID, err)
	}
	return nil
}

// WriteSchemaState 在 upgrade 完整跑完 postflight 后写入单行 state（§11.1：
// 只有 upgrade 写；--ensure-schema 不写）。minReadable 与 expandCompleted 由
// phase 决定：expand 保持旧二进制可读，contract/all 推进到本 revision。
func WriteSchemaState(ctx context.Context, db *sql.DB, revision, minReadable int64, expandCompleted bool, digest, appVersion string, converged time.Time) error {
	_, err := db.ExecContext(ctx, `
INSERT INTO juhe_business.schema_state
  (id, schema_revision, schema_digest, app_version, converged_at, min_readable_binary_revision, expand_completed)
VALUES (1, $1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET
  schema_revision = EXCLUDED.schema_revision, schema_digest = EXCLUDED.schema_digest,
  app_version = EXCLUDED.app_version, converged_at = EXCLUDED.converged_at,
  min_readable_binary_revision = EXCLUDED.min_readable_binary_revision,
  expand_completed = EXCLUDED.expand_completed`,
		revision, digest, appVersion, formatTime(converged), minReadable, expandCompleted)
	if err != nil {
		return fmt.Errorf("写 schema_state 失败: %w", err)
	}
	return nil
}

// AdvanceSchemaRevision 把 schema_state 投影的 schema_revision 单调推进到
// revision（T254，升级兼容与迁移账本设计 §9.4.1）：只 UPDATE 该列，保留
// schema_digest / app_version / converged_at 等完成态字段；行不存在（fresh
// 库或投影行被清）或已不低于目标时为 no-op。返回是否实际写入。
func AdvanceSchemaRevision(ctx context.Context, db *sql.DB, revision int64) (bool, error) {
	result, err := db.ExecContext(ctx, `
UPDATE juhe_business.schema_state
SET schema_revision = $1
WHERE id = 1 AND schema_revision < $1`, revision)
	if err != nil {
		if isUndefinedTable(err) {
			return false, nil
		}
		return false, fmt.Errorf("推进 schema_state.schema_revision 失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, nil
	}
	return affected > 0, nil
}

// RaiseMinReadableBinaryRevision 单调抬升 min_readable_binary_revision
// （T254：破坏性步骤产生/确认破坏性形态之前调用）：只增不减，行不存在时
// no-op。返回是否实际写入。
func RaiseMinReadableBinaryRevision(ctx context.Context, db *sql.DB, revision int64) (bool, error) {
	result, err := db.ExecContext(ctx, `
UPDATE juhe_business.schema_state
SET min_readable_binary_revision = $1
WHERE id = 1 AND min_readable_binary_revision < $1`, revision)
	if err != nil {
		if isUndefinedTable(err) {
			return false, nil
		}
		return false, fmt.Errorf("抬升 schema_state.min_readable_binary_revision 失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, nil
	}
	return affected > 0, nil
}

func ledgerColumnReady(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_schema = 'juhe_business' AND table_name = $1 AND column_name = $2`,
		table, column).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func formatTime(value time.Time) string {
	// ISO-8601 UTC 毫秒（juhe_business 时间列惯例）。
	return value.UTC().Format("2006-01-02T15:04:05.000Z")
}
