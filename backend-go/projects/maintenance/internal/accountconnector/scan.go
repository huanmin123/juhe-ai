package accountconnector

// 只读扫描（DryRun / Apply 计划期 / Preflight 共用）。全部查询只读，不产生
// 任何业务表写入；扫描结果进入 buildPlan（plan.go）。

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// OldShapeMissingError 表示库已不是旧形状（fresh 新形状或空库）：DryRun 拒绝
// 执行，调用方以 Satisfied（同源新形状谓词）决定 adopt。
type OldShapeMissingError struct{ Reason string }

func (e *OldShapeMissingError) Error() string {
	return "accountconnector: 库不是 revision 37 迁移的旧形状: " + e.Reason
}

// oldSupportRow 是旧 account_supported_models JOIN models 的一行。
type oldSupportRow struct {
	AccountID  string
	ModelID    string
	Upstream   string
	Public     string
	ModelScope string
	Status     string
}

// oldMappingRow 是旧 account_entry_mappings 的一行。
type oldMappingRow struct {
	ID           string
	AccountID    string
	Source       string
	SourceFamily string
	TargetConn   string
	TargetModel  string
	TargetFamily string
	Enabled      int
}

// accountRow 是账户扫描行。
type accountRow struct {
	ID          string
	Domain      string
	Deleted     bool
	Authorized  bool
	HealthModel string
}

// connectionRow 是启用连接与其 endpoint modes 的聚合行。
type connectionRow struct {
	ID     string
	Preset string
	Modes  []string
}

// mediaRow 是非终态媒体任务行。
type mediaRow struct {
	ID                  string
	Model               string
	TargetUpstreamModel string
}

// identityCollisionRow 是新身份三元组 (COALESCE(vendor_code,”), scope,
// upstream_model) 下仍冲突的旧 models 行组（旧四元组唯一索引允许同名多行，
// 步骤 7 重建三元组索引前必须先清零，否则 Apply 原样失败）。
type identityCollisionRow struct {
	VendorCode string
	Upstream   string
	Count      int
}

// scanResult 汇总一次扫描的全部旧形状事实。
type scanResult struct {
	supportRows []oldSupportRow
	mappingRows []oldMappingRow
	accounts    []accountRow
	connections map[string][]connectionRow // accountID -> enabled connections
	personals   []personalRow
	media       []mediaRow
	collisions  []identityCollisionRow
}

type personalRow struct {
	ID       string
	Vendor   string
	Upstream string
	Public   string
}

// mediaSnapshotScanQuery 扫描非终态媒体任务的快照事实：JSON 键固定 snake_case
// target_upstream_model；空串快照经 COALESCE(NULLIF(...)) 归一为 {} 后取键
// （与 apply.go 的补写语句同一防御形态）。
const mediaSnapshotScanQuery = `
		SELECT id,
		       COALESCE(COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb->>'model', ''),
		       COALESCE(COALESCE(NULLIF(request_snapshot_json, ''), '{}')::jsonb->>'target_upstream_model', '')
		FROM juhe_business.media_jobs
		WHERE status IN ('queued', 'in_progress')
		ORDER BY id`

// scan 读取全部旧形状事实（只读）。
func scan(ctx context.Context, db queryer) (*scanResult, error) {
	result := &scanResult{connections: map[string][]connectionRow{}}

	supportExists, err := tableExists(ctx, db, "juhe_business", "account_supported_models")
	if err != nil {
		return nil, err
	}
	mappingExists, err := tableExists(ctx, db, "juhe_business", "account_entry_mappings")
	if err != nil {
		return nil, err
	}
	if !supportExists || !mappingExists {
		return nil, &OldShapeMissingError{Reason: "旧支持项/映射表不存在"}
	}
	supportNewShape, err := columnExists(ctx, db, "juhe_business", "account_supported_models", "upstream_model")
	if err != nil {
		return nil, err
	}
	supportOldShape, err := columnExists(ctx, db, "juhe_business", "account_supported_models", "model_id")
	if err != nil {
		return nil, err
	}
	if supportNewShape || !supportOldShape {
		return nil, &OldShapeMissingError{Reason: "account_supported_models 已是新形状或缺旧 model_id 列"}
	}
	healthOld, err := columnExists(ctx, db, "juhe_business", "accounts", "health_check_model")
	if err != nil {
		return nil, err
	}
	if !healthOld {
		return nil, &OldShapeMissingError{Reason: "accounts.health_check_model 列不存在"}
	}

	// 旧支持项 JOIN models（LEFT JOIN 容忍目录行缺失，归入差异而不是炸查询）。
	rows, err := db.QueryContext(ctx, `
		SELECT s.account_id, s.model_id,
		       COALESCE(m.upstream_model, ''),
		       COALESCE(m.public_model, ''),
		       COALESCE(m.scope, ''),
		       COALESCE(m.status, '')
		FROM juhe_business.account_supported_models s
		LEFT JOIN juhe_business.models m ON m.id = s.model_id
		ORDER BY s.account_id, s.model_id`)
	if err != nil {
		return nil, fmt.Errorf("scan account_supported_models: %w", err)
	}
	for rows.Next() {
		var row oldSupportRow
		if err := rows.Scan(&row.AccountID, &row.ModelID, &row.Upstream, &row.Public, &row.ModelScope, &row.Status); err != nil {
			rows.Close()
			return nil, err
		}
		result.supportRows = append(result.supportRows, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = db.QueryContext(ctx, `
		SELECT id, account_id, source_model, source_endpoint_family,
		       target_connection_id, target_model_id, target_endpoint_family, enabled
		FROM juhe_business.account_entry_mappings
		ORDER BY account_id, id`)
	if err != nil {
		return nil, fmt.Errorf("scan account_entry_mappings: %w", err)
	}
	for rows.Next() {
		var row oldMappingRow
		if err := rows.Scan(&row.ID, &row.AccountID, &row.Source, &row.SourceFamily,
			&row.TargetConn, &row.TargetModel, &row.TargetFamily, &row.Enabled); err != nil {
			rows.Close()
			return nil, err
		}
		result.mappingRows = append(result.mappingRows, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = db.QueryContext(ctx, `
		SELECT id, COALESCE(capability_domain, 'chat'), (deleted_at IS NOT NULL),
		       (authorization_instance_authorization_id IS NOT NULL),
		       COALESCE(health_check_model, '')
		FROM juhe_business.accounts
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("scan accounts: %w", err)
	}
	for rows.Next() {
		var row accountRow
		if err := rows.Scan(&row.ID, &row.Domain, &row.Deleted, &row.Authorized, &row.HealthModel); err != nil {
			rows.Close()
			return nil, err
		}
		result.accounts = append(result.accounts, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 逐连接行展开再在 Go 侧聚合：database/sql + pgx stdlib 不能把
	// text[] 直接 Scan 进 []string（真实 PG 报 unsupported Scan），
	// array_agg 版本会在任何真实库上失败。
	rows, err = db.QueryContext(ctx, `
		SELECT c.account_id, c.id, COALESCE(c.connection_preset_code, ''), m.endpoint_mode
		FROM juhe_business.account_connections c
		LEFT JOIN juhe_business.account_endpoint_modes m ON m.connection_id = c.id
		WHERE c.enabled = 1
		ORDER BY c.account_id, COALESCE(c.connection_preset_code, ''), c.id, m.endpoint_mode`)
	if err != nil {
		return nil, fmt.Errorf("scan account_connections: %w", err)
	}
	var lastAccountID, lastConnectionID string
	lastIndex := -1
	for rows.Next() {
		var accountID, connectionID, preset string
		var mode sql.NullString
		if err := rows.Scan(&accountID, &connectionID, &preset, &mode); err != nil {
			rows.Close()
			return nil, err
		}
		if accountID != lastAccountID || connectionID != lastConnectionID {
			result.connections[accountID] = append(result.connections[accountID], connectionRow{
				ID:     connectionID,
				Preset: preset,
			})
			lastAccountID, lastConnectionID = accountID, connectionID
			lastIndex = len(result.connections[accountID]) - 1
		}
		if mode.Valid {
			result.connections[accountID][lastIndex].Modes = append(
				result.connections[accountID][lastIndex].Modes, mode.String)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = db.QueryContext(ctx, `
		SELECT id, COALESCE(vendor_code, ''), COALESCE(upstream_model, ''), COALESCE(public_model, '')
		FROM juhe_business.models
		WHERE scope = 'personal'
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("scan personal models: %w", err)
	}
	for rows.Next() {
		var row personalRow
		if err := rows.Scan(&row.ID, &row.Vendor, &row.Upstream, &row.Public); err != nil {
			rows.Close()
			return nil, err
		}
		result.personals = append(result.personals, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// mediaSnapshotScanQuery 扫描非终态媒体任务的快照事实：JSON 键固定
	// snake_case target_upstream_model；空串快照经 COALESCE(NULLIF(...)) 归一
	// 为 {} 后取键（与 apply.go 的补写语句同一防御形态）。
	rows, err = db.QueryContext(ctx, mediaSnapshotScanQuery)
	if err != nil {
		return nil, fmt.Errorf("scan media_jobs: %w", err)
	}
	for rows.Next() {
		var row mediaRow
		if err := rows.Scan(&row.ID, &row.Model, &row.TargetUpstreamModel); err != nil {
			rows.Close()
			return nil, err
		}
		result.media = append(result.media, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = db.QueryContext(ctx, `
		SELECT COALESCE(vendor_code, ''), upstream_model, count(*)
		FROM juhe_business.models
		WHERE scope IN ('builtin', 'global')
		GROUP BY COALESCE(vendor_code, ''), upstream_model
		HAVING count(*) > 1
		ORDER BY COALESCE(vendor_code, ''), upstream_model`)
	if err != nil {
		return nil, fmt.Errorf("scan models identity collisions: %w", err)
	}
	for rows.Next() {
		var row identityCollisionRow
		if err := rows.Scan(&row.VendorCode, &row.Upstream, &row.Count); err != nil {
			rows.Close()
			return nil, err
		}
		result.collisions = append(result.collisions, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	return result, nil
}

// DryRun 只读扫描旧形状并产出差异报告与 manifest 模板（阻塞差异以 block 占位）。
// 只读：连续两次调用对同一库状态产出一致结果（稳定排序 + 稳定哈希）。
func DryRun(ctx context.Context, db *sql.DB) (Report, Manifest, error) {
	scanned, err := scan(ctx, db)
	if err != nil {
		return Report{}, Manifest{}, err
	}
	_, report, err := buildPlan(ctx, db, scanned, nil)
	if err != nil {
		return Report{}, Manifest{}, err
	}
	sortReport(&report)
	report.DiffHash = DiffHashOf(blockingKeys(report))
	return report, blockManifest(report), nil
}

func sortReport(report *Report) {
	sort.SliceStable(report.Items, func(i, j int) bool {
		left, right := report.Items[i], report.Items[j]
		if left.AccountID != right.AccountID {
			return left.AccountID < right.AccountID
		}
		return left.Key < right.Key
	})
}

func blockingKeys(report Report) []string {
	keys := make([]string, 0, len(report.Items))
	for _, item := range report.Items {
		if item.Blocking {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

// addDiff 追加一条差异（去重：同一 Key 只记一次）。
func addDiff(report *Report, item DiffItem) {
	for _, existing := range report.Items {
		if existing.Key == item.Key {
			return
		}
	}
	report.Items = append(report.Items, item)
}

func accountKey(kind, accountID, oldKey string) string {
	return kind + ":" + accountID + ":" + oldKey
}

// diffItemOf 组装差异条目。
func diffItemOf(kind string, blocking bool, accountID, key, problem, oldKey, detail string) DiffItem {
	return DiffItem{
		Key:       key,
		AccountID: accountID,
		Kind:      kind,
		Problem:   problem,
		OldKey:    oldKey,
		Blocking:  blocking,
		Detail:    detail,
	}
}

// trimOrEmpty 把 NULL 文本安全化。
func trimOrEmpty(value string) string { return strings.TrimSpace(value) }
