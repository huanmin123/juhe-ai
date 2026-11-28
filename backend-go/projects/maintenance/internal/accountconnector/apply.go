package accountconnector

// Apply：单事务九步（八步交换 + 存量形状收敛，计划 §5.3 步骤内固定顺序、
// 设计 §13.1 迁移事务）。`_next` 表只建列形状；RENAME 后以显式名建
// PK/UNIQUE/CHECK/索引/外键，与 fresh DDL（pg_schema_business_tables.go，
// 同名显式约束）产出同一形状，保证 PostgresActualShapeDigest 迁移后等于
// fresh 库。第 9 步收敛生产 revision 26 的运行时表/索引/授权域外键漂移
//（converge.go，T248），与交换同事务提交或回滚。

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// Apply 在单事务内执行八步交换并收敛存量形状；manifest 决策不完整/哈希不一致时返回错误且
// 零写入（事务回滚）。返回的 Report 是事务内复算的差异报告（含决策校验错误
// 上下文），供账本 detail_json 记录。
func Apply(ctx context.Context, db *sql.DB, manifest Manifest) (Report, error) {
	// 内置目录快照（stale 守卫参数）在开事务前投影：纯代码计算，失败零写。
	snapshotJSON, err := schema.BuiltInModelSnapshotJSON()
	if err != nil {
		return Report{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Report{}, fmt.Errorf("开启迁移事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 失败路径统一回滚；成功路径显式 Commit。

	// fresh DDL 的函数/触发器语句（步骤 5 的 dirty 汇聚函数、步骤 7 的检查模型
	// 守卫）按 schema 内未限定名书写，靠执行前 SET search_path 解析；EnsurePostgres
	// 以同一前缀执行。迁移事务必须复现该前置条件，否则 CREATE FUNCTION 阶段函数体
	// 校验会报 relation "accounts" does not exist（真实 PG 演练实锤）。
	if err := execTx(ctx, tx, "0-set-search-path",
		`SET LOCAL search_path TO juhe_business, public`); err != nil {
		return Report{}, err
	}

	// 事务内只读复算差异并校验 manifest（基线哈希 + 决策复验 + 决策后哈希 +
	// 逐项决策完整性），全部通过前零写入；与 Preflight 共用同一预检函数。
	// 失败路径尽量带回已复算的报告（基线或决策后）供账本 detail_json 留痕。
	plan, scanned, report, err := probeWithManifest(ctx, tx, manifest)
	if err != nil {
		return report, err
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00")
	if err := swapStepAddColumns(ctx, tx); err != nil {
		return report, err
	}
	if err := swapStepBackfillSupports(ctx, tx, plan, now); err != nil {
		return report, err
	}
	if err := swapStepBackfillMappings(ctx, tx, plan, now); err != nil {
		return report, err
	}
	if err := swapStepBackfillHealthCheck(ctx, tx, plan, scanned, now); err != nil {
		return report, err
	}
	if err := swapStepDropOldShape(ctx, tx); err != nil {
		return report, err
	}
	if err := swapStepRename(ctx, tx); err != nil {
		return report, err
	}
	if err := swapStepConstraints(ctx, tx); err != nil {
		return report, err
	}
	if err := swapStepStaleDisableAndChecks(ctx, tx, plan, snapshotJSON, now); err != nil {
		return report, err
	}
	// 第 9 步：存量形状收敛（T248）。与八步交换同一事务，失败一并回滚。
	if err := convergeLegacyShape(ctx, tx); err != nil {
		return report, err
	}

	if err := tx.Commit(); err != nil {
		return report, fmt.Errorf("提交迁移事务: %w", err)
	}
	return report, nil
}

func execTx(ctx context.Context, tx *sql.Tx, label, statement string, args ...any) error {
	if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
		return fmt.Errorf("迁移事务步骤 %s: %w", label, err)
	}
	return nil
}

// ---------- 步骤 1：补列 + 建 _next（只建列形状） ----------

func swapStepAddColumns(ctx context.Context, tx *sql.Tx) error {
	if err := execTx(ctx, tx, "1-add-health-column",
		`ALTER TABLE juhe_business.accounts ADD COLUMN IF NOT EXISTS health_check_supported_model_id text`); err != nil {
		return err
	}
	// _next 只建列（含 NOT NULL/DEFAULT）；约束/索引在第 7 步 RENAME 后以
	// 显式名建，避免约束名带 _next 前缀与 fresh 不可对齐。
	if err := execTx(ctx, tx, "1-create-support-next", `
		CREATE TABLE IF NOT EXISTS juhe_business.account_supported_models_next (
      account_id text NOT NULL,
      id text NOT NULL,
      upstream_model text NOT NULL,
      match_mode text NOT NULL DEFAULT 'exact',
      catalog_model_id text,
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`); err != nil {
		return err
	}
	return execTx(ctx, tx, "1-create-mappings-next", `
		CREATE TABLE IF NOT EXISTS juhe_business.account_entry_mappings_next (
      id text NOT NULL,
      account_id text NOT NULL,
      source_model text NOT NULL,
      source_match_mode text NOT NULL DEFAULT 'exact',
      source_endpoint_family text NOT NULL,
      target_connection_id text NOT NULL,
      target_supported_model_id text NOT NULL,
      target_endpoint_family text NOT NULL,
      enabled integer NOT NULL DEFAULT 1,
      created_at text NOT NULL,
      updated_at text NOT NULL
    )`)
}

// ---------- 步骤 2：回填支持项 ----------

func swapStepBackfillSupports(ctx context.Context, tx *sql.Tx, plan *plan, now string) error {
	const insert = `INSERT INTO juhe_business.account_supported_models_next
      (account_id, id, upstream_model, match_mode, catalog_model_id, created_at, updated_at)
      VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7)`
	for _, candidate := range plan.Supports {
		if err := execTx(ctx, tx, "2-insert-support", insert,
			candidate.AccountID,
			SupportItemID(candidate.AccountID, candidate.Name),
			candidate.Name,
			candidate.Mode,
			candidate.CatalogModelID,
			now, now,
		); err != nil {
			return err
		}
	}
	return nil
}

// ---------- 步骤 3：回填映射 ----------

func swapStepBackfillMappings(ctx context.Context, tx *sql.Tx, plan *plan, now string) error {
	const insert = `INSERT INTO juhe_business.account_entry_mappings_next
      (id, account_id, source_model, source_match_mode, source_endpoint_family,
       target_connection_id, target_supported_model_id, target_endpoint_family,
       enabled, created_at, updated_at)
      VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`
	for _, mapping := range plan.Mappings {
		if err := execTx(ctx, tx, "3-insert-mapping", insert,
			mapping.ID,
			mapping.AccountID,
			mapping.Source,
			mapping.SourceMode,
			mapping.SourceFamily,
			mapping.TargetConn,
			mapping.TargetSupportID,
			mapping.TargetFamily,
			mapping.Enabled,
			now, now,
		); err != nil {
			return err
		}
	}
	return nil
}

// ---------- 步骤 4：回填检查模型 + 补写非终态媒体快照 ----------

func swapStepBackfillHealthCheck(ctx context.Context, tx *sql.Tx, plan *plan, scanned *scanResult, now string) error {
	authorized := map[string]bool{}
	for _, account := range scanned.accounts {
		if account.Authorized {
			authorized[account.ID] = true
		}
	}
	const updateAccount = `UPDATE juhe_business.accounts
      SET health_check_supported_model_id = NULLIF($2, '')
      WHERE id = $1`
	for _, account := range scanned.accounts {
		value, planned := plan.HealthCheck[account.ID]
		if !planned {
			value = ""
		}
		if authorized[account.ID] && value != "" {
			// 决策/扫描不允许授权实例携带检查模型；防御断言。
			return fmt.Errorf("账户 %s 是授权实例，不允许回填 health_check_supported_model_id", account.ID)
		}
		if !authorized[account.ID] && value == "" && !account.Deleted {
			// 非软删资源账户为 NULL 必须已被阻塞差异拦截（validateDecisions）。
			return fmt.Errorf("账户 %s 检查模型未解析（阻塞差异未清零），拒绝写入", account.ID)
		}
		if err := execTx(ctx, tx, "4-update-account-health", updateAccount, account.ID, value); err != nil {
			return err
		}
	}
	// mediaSnapshotBackfillSQL 补写非终态媒体任务快照：JSON 键固定 snake_case
	// target_upstream_model（设计权威表述，管理面 DTO 的 targetUpstreamModel
	// 是另一层）；空串快照经 COALESCE(NULLIF(...)) 归一为 {} 后 jsonb_set。
	for jobID, model := range plan.MediaBackfill {
		if err := execTx(ctx, tx, "4-backfill-media-snapshot", mediaSnapshotBackfillSQL, jobID, model, now); err != nil {
			return err
		}
	}
	return nil
}

// mediaSnapshotBackfillSQL 是步骤 4 的媒体快照补写语句（形态约束见上）。
const mediaSnapshotBackfillSQL = `UPDATE juhe_business.media_jobs
      SET request_snapshot_json = jsonb_set(COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb,
          '{target_upstream_model}', to_jsonb($2::text), true)::text,
          updated_at = $3
      WHERE id = $1
        AND status IN ('queued', 'in_progress')
        AND COALESCE(COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb->>'target_upstream_model', '') = ''`

// ---------- 步骤 5：改写可用性触发器函数 + 删旧形状 ----------

// swapStepDropOldShape 先以 fresh DDL 同文改写
// account_list_availability_accounts_update_dirty_statement_trigger（单源取自
// schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")，
// ROW 比较引用 health_check_supported_model_id——不能先用 to_jsonb(NEW) 读待删
// 列），再删旧映射表、旧支持表、旧 health_check_model 列。
func swapStepDropOldShape(ctx context.Context, tx *sql.Tx) error {
	dirtyTriggersStatement := schema.SchemaStatementSQLBySource("account-list-projection-pg-dirty-triggers")
	if dirtyTriggersStatement == "" {
		return fmt.Errorf("fresh DDL 清单缺少 account-list-projection-pg-dirty-triggers 语句")
	}
	if err := execTx(ctx, tx, "5-replace-dirty-triggers", dirtyTriggersStatement); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "5-drop-old-mappings",
		`DROP TABLE IF EXISTS juhe_business.account_entry_mappings`); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "5-drop-old-supports",
		`DROP TABLE IF EXISTS juhe_business.account_supported_models`); err != nil {
		return err
	}
	return execTx(ctx, tx, "5-drop-old-health-column",
		`ALTER TABLE juhe_business.accounts DROP COLUMN IF EXISTS health_check_model`)
}

// ---------- 步骤 6：改名 ----------

func swapStepRename(ctx context.Context, tx *sql.Tx) error {
	if err := execTx(ctx, tx, "6-rename-supports",
		`ALTER TABLE juhe_business.account_supported_models_next RENAME TO account_supported_models`); err != nil {
		return err
	}
	return execTx(ctx, tx, "6-rename-mappings",
		`ALTER TABLE juhe_business.account_entry_mappings_next RENAME TO account_entry_mappings`)
}

// ---------- 步骤 7：以最终名建约束/索引/外键/触发器 ----------

// renameNextNotNullConstraints 把 _next 建表时由 PostgreSQL 自动命名的
// NOT NULL 约束改名为 fresh 表同名约束。主键/唯一/CHECK/FK 在第 7 步显式
// 命名，但 NOT NULL 无法在 CREATE TABLE 内显式命名；不改名会让真实迁移库
// 的约束名带 _next_ 前缀，PostgresActualShapeDigest 与 fresh 永久不一致。
func renameNextNotNullConstraints(ctx context.Context, tx *sql.Tx) error {
	groups := []struct {
		table   string
		oldName string
		columns []string
	}{
		{
			table:   "account_supported_models",
			oldName: "account_supported_models_next",
			columns: []string{"account_id", "id", "upstream_model", "match_mode", "created_at", "updated_at"},
		},
		{
			table:   "account_entry_mappings",
			oldName: "account_entry_mappings_next",
			columns: []string{
				"id", "account_id", "source_model", "source_match_mode", "source_endpoint_family",
				"target_connection_id", "target_supported_model_id", "target_endpoint_family",
				"enabled", "created_at", "updated_at",
			},
		},
	}
	for _, group := range groups {
		for _, column := range group.columns {
			oldConstraint := group.oldName + "_" + column + "_not_null"
			newConstraint := group.table + "_" + column + "_not_null"
			if err := execTx(ctx, tx, "7-rename-not-null",
				`ALTER TABLE juhe_business.`+group.table+` RENAME CONSTRAINT `+oldConstraint+` TO `+newConstraint); err != nil {
				return err
			}
		}
	}
	return nil
}

func swapStepConstraints(ctx context.Context, tx *sql.Tx) error {
	if err := renameNextNotNullConstraints(ctx, tx); err != nil {
		return err
	}
	const supportTable = `ALTER TABLE juhe_business.account_supported_models`
	for _, constraint := range []string{
		`ADD CONSTRAINT account_supported_models_pkey PRIMARY KEY (account_id, id)`,
		`ADD CONSTRAINT account_supported_models_account_upstream_key UNIQUE (account_id, upstream_model)`,
		`ADD CONSTRAINT account_supported_models_match_mode_check CHECK (match_mode IN ('exact', 'prefix'))`,
		`ADD CONSTRAINT account_supported_models_upstream_model_nonempty_check CHECK (length(btrim(upstream_model)) > 0)`,
		`ADD CONSTRAINT account_supported_models_account_id_fkey FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE`,
		`ADD CONSTRAINT account_supported_models_catalog_model_id_fkey FOREIGN KEY (catalog_model_id) REFERENCES juhe_business.models(id) ON DELETE SET NULL`,
	} {
		if err := execTx(ctx, tx, "7-support-constraint", supportTable+" "+constraint); err != nil {
			return err
		}
	}
	if err := execTx(ctx, tx, "7-support-index",
		`CREATE INDEX idx_account_supported_models_upstream_account
       ON juhe_business.account_supported_models(upstream_model, account_id)`); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "7-accounts-health-fk", `
		ALTER TABLE juhe_business.accounts
      ADD CONSTRAINT accounts_health_check_supported_model_fk
      FOREIGN KEY (id, health_check_supported_model_id)
      REFERENCES juhe_business.account_supported_models(account_id, id)`); err != nil {
		return err
	}
	const mappingsTable = `ALTER TABLE juhe_business.account_entry_mappings`
	for _, constraint := range []string{
		`ADD CONSTRAINT account_entry_mappings_pkey PRIMARY KEY (id)`,
		`ADD CONSTRAINT account_entry_mappings_source_natural_key UNIQUE (account_id, source_model, source_endpoint_family)`,
		`ADD CONSTRAINT account_entry_mappings_source_match_mode_check CHECK (source_match_mode IN ('exact', 'prefix'))`,
		`ADD CONSTRAINT account_entry_mappings_enabled_check CHECK (enabled IN (0, 1))`,
		`ADD CONSTRAINT account_entry_mappings_account_id_fkey FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE`,
		`ADD CONSTRAINT account_entry_mappings_target_connection_fkey FOREIGN KEY (account_id, target_connection_id) REFERENCES juhe_business.account_connections(account_id, id)`,
		`ADD CONSTRAINT account_entry_mappings_target_support_fkey FOREIGN KEY (account_id, target_supported_model_id) REFERENCES juhe_business.account_supported_models(account_id, id)`,
	} {
		if err := execTx(ctx, tx, "7-mappings-constraint", mappingsTable+" "+constraint); err != nil {
			return err
		}
	}
	// accounts 检查模型 NULL 关系延迟约束触发器：函数与触发器 DO 块均单源取自
	// fresh DDL（SchemaStatementSQLBySource），函数体按 NEW.id 回查 accounts
	// 最终行状态（不得读 NEW 镜像：INSERT 后同事务 UPDATE 回填时排队事件仍
	// 看到 NULL），触发器 DEFERRABLE INITIALLY DEFERRED 在提交时判终态。
	guardFunction := schema.SchemaStatementSQLBySource("accounts-health-check-supported-model-guard")
	if guardFunction == "" {
		return fmt.Errorf("fresh DDL 清单缺少 accounts-health-check-supported-model-guard 语句")
	}
	if err := execTx(ctx, tx, "7-guard-function", guardFunction); err != nil {
		return err
	}
	guardTrigger := schema.SchemaStatementSQLBySource("accounts-health-check-supported-model-guard-trigger")
	if guardTrigger == "" {
		return fmt.Errorf("fresh DDL 清单缺少 accounts-health-check-supported-model-guard-trigger 语句")
	}
	if err := execTx(ctx, tx, "7-guard-trigger", guardTrigger); err != nil {
		return err
	}
	// models 收敛：先删依赖 system_account_id 的旧索引，再删列/重建。
	if err := execTx(ctx, tx, "7-drop-old-identity-index",
		`DROP INDEX IF EXISTS juhe_business.idx_models_identity_unique`); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "7-drop-old-owner-scope-index",
		`DROP INDEX IF EXISTS juhe_business.idx_models_owner_scope_vendor`); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "7-drop-models-owner-column",
		`ALTER TABLE juhe_business.models DROP COLUMN IF EXISTS system_account_id`); err != nil {
		return err
	}
	// personal 行清退：迁移后支持项/映射不再引用 models.id（catalog 外键
	// ON DELETE SET NULL），无归属行进差异清单但删除不等待决策（设计 §5.2）。
	if err := execTx(ctx, tx, "7-delete-personal-rows",
		`DELETE FROM juhe_business.models WHERE scope = 'personal'`); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "7-replace-scope-check", `
		DO $$
DECLARE
  legacy_constraint text;
BEGIN
  SELECT conname INTO legacy_constraint
  FROM pg_constraint
  WHERE conrelid = 'juhe_business.models'::regclass
    AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%scope%'
  ORDER BY conname
  LIMIT 1;
  IF legacy_constraint IS NOT NULL THEN
    EXECUTE format('ALTER TABLE juhe_business.models DROP CONSTRAINT %I', legacy_constraint);
  END IF;
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conrelid = 'juhe_business.models'::regclass
      AND conname = 'models_scope_check'
  ) THEN
    EXECUTE 'ALTER TABLE juhe_business.models ADD CONSTRAINT models_scope_check CHECK (scope IN (''builtin'', ''global''))';
  END IF;
END
$$`); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "7-rebuild-identity-index",
		`CREATE UNIQUE INDEX idx_models_identity_unique
       ON juhe_business.models ((COALESCE(vendor_code, '')), scope, upstream_model)`); err != nil {
		return err
	}
	return execTx(ctx, tx, "7-drop-vendor-default-column",
		`ALTER TABLE juhe_business.vendors DROP COLUMN IF EXISTS default_supported_models_json`)
}

// ---------- 步骤 8：stale built-in 停用（新表版本）+ 校验 + 冒烟 ----------

func swapStepStaleDisableAndChecks(ctx context.Context, tx *sql.Tx, plan *plan, snapshotJSON, now string) error {
	if err := execTx(ctx, tx, "8-stale-built-in-disable",
		schema.StaleBuiltInDisableNewShapeSQL, now, snapshotJSON); err != nil {
		return err
	}
	if err := execTx(ctx, tx, "8-trigger-smoke",
		`UPDATE juhe_business.accounts SET updated_at = updated_at WHERE false`); err != nil {
		return err
	}
	// 行数/锚点/悬空引用核对（事务内，失败即回滚）。
	checks := []struct {
		label string
		query string
	}{
		{
			label: "support-count",
			query: fmt.Sprintf(`SELECT %d - count(*) FROM juhe_business.account_supported_models`, len(plan.Supports)),
		},
		{
			label: "mapping-count",
			query: fmt.Sprintf(`SELECT %d - count(*) FROM juhe_business.account_entry_mappings`, len(plan.Mappings)),
		},
		{
			// 未软删资源账户必须有 exact 锚点（软删豁免；授权实例无支持项）。
			label: "exact-anchor",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.deleted_at IS NULL
          AND a.authorization_instance_authorization_id IS NULL
          AND a.health_check_supported_model_id IS NOT NULL
          AND NOT EXISTS (
            SELECT 1 FROM juhe_business.account_supported_models s
            WHERE s.account_id = a.id AND s.match_mode = 'exact'
          )`,
		},
		{
			// 资源账户（非软删、非授权）检查模型必须非 NULL。
			label: "health-check-null",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.deleted_at IS NULL
          AND a.authorization_instance_authorization_id IS NULL
          AND a.health_check_supported_model_id IS NULL`,
		},
		{
			// 授权实例检查模型必须 NULL。
			label: "authorized-null",
			query: `SELECT count(*) FROM juhe_business.accounts a
        WHERE a.authorization_instance_authorization_id IS NOT NULL
          AND a.health_check_supported_model_id IS NOT NULL`,
		},
		{
			label: "dangling-mapping-target",
			query: `SELECT count(*) FROM juhe_business.account_entry_mappings m
        WHERE NOT EXISTS (
          SELECT 1 FROM juhe_business.account_supported_models s
          WHERE s.account_id = m.account_id AND s.id = m.target_supported_model_id
        )`,
		},
		{
			label: "personal-rows",
			query: `SELECT count(*) FROM juhe_business.models WHERE scope = 'personal'`,
		},
		{
			// 非终态媒体快照 target_upstream_model 必须非空。
			label: "media-snapshot-target",
			query: `SELECT count(*) FROM juhe_business.media_jobs
        WHERE status IN ('queued', 'in_progress')
          AND COALESCE(COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb->>'target_upstream_model', '') = ''`,
		},
	}
	for _, check := range checks {
		var delta int
		if err := tx.QueryRowContext(ctx, check.query).Scan(&delta); err != nil {
			return fmt.Errorf("迁移事务步骤 8 核对 %s: %w", check.label, err)
		}
		if delta != 0 {
			return fmt.Errorf("迁移事务步骤 8 核对 %s 失败：差异 %d", check.label, delta)
		}
	}
	return nil
}
