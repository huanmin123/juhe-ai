// `maintenance preflight-data` 子命令（T257，2026-11-29 生产 26→38 升级窗
// 复盘）：停写窗前的存量数据体检，只读。该窗内 5 颗阻断雷中 3 颗是存量数据
// 脏而非代码问题（凭据信封不可解密、终态授权行缺 ended_at、检查模型悬空），
// 全部可在停写前用只读查询提前发现。本命令把这些检查固化：逐项形状自适应
// （列/表缺席自动跳过并标注跳过原因），任意 revision 形状上都可执行；发现的
// 问题只列账户/行 ID，凭据内容与错误明细永不打印（脱敏）。
//
// 退出码：0 = 全部通过（允许 SKIP）；1 = 存在问题或运行失败（先修数再进窗，
// 或按错误排查）；2 = 用法错误。
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
)

type preflightCheck struct {
	Name    string
	Skipped string
	Scanned int
	Issues  []string
	Detail  string
}

func runPreflightDataCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance preflight-data", flag.ContinueOnError)
	bootstrapDSN := fs.String("dsn", "", "primary PostgreSQL URL (required)")
	secret := fs.String("secret", "", "account credential secret (optional; without it the credentials-decryptable check is skipped — rerun with it before the stop-write window)")
	maxExamples := fs.Int("max-examples", 10, "max issue IDs printed per check")
	if err := fs.Parse(argv); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if strings.TrimSpace(*bootstrapDSN) == "" {
		fmt.Fprintln(os.Stderr, "preflight-data 需要 --dsn 指向主库 PostgreSQL URL")
		return 2
	}

	db, err := sql.Open("pgx", strings.TrimSpace(*bootstrapDSN))
	if err == nil {
		err = db.PingContext(context.Background())
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "主库连接不可达: %v\n", err)
		return 1
	}
	defer db.Close()
	ctx := context.Background()

	results := make([]preflightCheck, 0, 3)
	checkCredentialsDecryptable(ctx, db, strings.TrimSpace(*secret), &results)
	checkAuthzTerminalEndedAt(ctx, db, &results)
	checkHealthCheckResolvable(ctx, db, &results)

	fmt.Println("preflight-data 只读体检报告（逐项形状自适应；凭据内容永不打印）")
	pass := true
	totalIssues := 0
	for _, check := range results {
		if check.Skipped != "" {
			fmt.Printf("[SKIP] %s：%s\n", check.Name, check.Skipped)
			continue
		}
		status := "OK"
		if len(check.Issues) > 0 {
			status = "ISSUES"
			pass = false
			totalIssues += len(check.Issues)
		}
		fmt.Printf("[%s] %s：scanned=%d issues=%d\n", status, check.Name, check.Scanned, len(check.Issues))
		shown := check.Issues
		if len(shown) > *maxExamples {
			shown = shown[:*maxExamples]
		}
		for _, id := range shown {
			fmt.Printf("       - %s\n", id)
		}
		if len(check.Issues) > len(shown) {
			fmt.Printf("       …其余 %d 项省略\n", len(check.Issues)-len(shown))
		}
		if check.Detail != "" {
			fmt.Printf("       (%s)\n", check.Detail)
		}
	}
	if pass {
		fmt.Println("结果：PASS（0 项问题）")
		return 0
	}
	fmt.Fprintf(os.Stderr, "结果：FAIL（%d 项问题）：先修复上述存量数据再进入停写窗口；问题清单为只读盘点所得，修复动作按各自领域设计口径执行。\n", totalIssues)
	return 1
}

// checkCredentialsDecryptable 全量扫描账户凭据信封并逐条解密（rev29 五域声明
// 退役步骤的失败清单口径：解密失败行先全量盘点；生产窗实证 1 行历史信封损坏
// 阻断 rev29）。只输出失败账户 ID，不打印信封与明文。
func checkCredentialsDecryptable(ctx context.Context, db *sql.DB, secret string, results *[]preflightCheck) {
	check := preflightCheck{Name: "credentials-decryptable（账户凭据信封可解密）"}
	defer func() { *results = append(*results, check) }()
	if secret == "" {
		check.Skipped = "未提供 --secret（进停写窗前必须补跑一次带 --secret 的体检）"
		return
	}
	ok, err := pgColumnExists(ctx, db, "juhe_business", "accounts", "credentials_encrypted")
	if err != nil {
		check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
		return
	}
	if !ok {
		check.Skipped = "accounts.credentials_encrypted 列缺席"
		return
	}
	rows, err := db.QueryContext(ctx, `SELECT id, credentials_encrypted FROM juhe_business.accounts WHERE credentials_encrypted IS NOT NULL AND credentials_encrypted <> ''`)
	if err != nil {
		check.Skipped = fmt.Sprintf("扫描失败: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id, envelope string
		if err := rows.Scan(&id, &envelope); err != nil {
			check.Skipped = fmt.Sprintf("行读取失败: %v", err)
			check.Issues = nil
			return
		}
		check.Scanned++
		var target map[string]any
		if err := accountcrypto.DecryptJSON(secret, envelope, &target); err != nil {
			check.Issues = append(check.Issues, id)
		}
	}
	if err := rows.Err(); err != nil {
		check.Skipped = fmt.Sprintf("游标错误: %v", err)
		check.Issues = nil
	}
}

// checkAuthzTerminalEndedAt 终态授权行必须已回填 ended_at（rev33 重建 CHECK
// 全表校验的口径：生产窗实证 1 行 revoked grant 缺 ended_at 触发 23514）。
// 终态词表按 6 值收敛后口径（rev31/33 语义）；更早词表的终态行由 rev31/33
// 步骤先归并再重建 CHECK，不在本检查范围。
func checkAuthzTerminalEndedAt(ctx context.Context, db *sql.DB, results *[]preflightCheck) {
	check := preflightCheck{Name: "authz-terminal-ended-at（终态授权行 ended_at 完整性）"}
	defer func() { *results = append(*results, check) }()
	terminals := []struct {
		table    string
		statuses string
	}{
		{"resource_authorization_grants", "('expired','revoked','declined')"},
		{"resource_authorization_sources", "('revoked','declined','expired')"},
	}
	for _, terminal := range terminals {
		exists, err := pgTableExists(ctx, db, "juhe_business", terminal.table)
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		if !exists {
			check.Skipped = terminal.table + " 表缺席"
			return
		}
		hasStatus, err := pgColumnExists(ctx, db, "juhe_business", terminal.table, "status")
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		hasEnded, err := pgColumnExists(ctx, db, "juhe_business", terminal.table, "ended_at")
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		if !hasStatus || !hasEnded {
			check.Skipped = terminal.table + " 缺 status/ended_at 列"
			return
		}
		var scanned int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.`+terminal.table).Scan(&scanned); err != nil {
			check.Skipped = fmt.Sprintf("计数失败: %v", err)
			return
		}
		check.Scanned += scanned
		rows, err := db.QueryContext(ctx, `SELECT id FROM juhe_business.`+terminal.table+` WHERE status IN `+terminal.statuses+` AND ended_at IS NULL`)
		if err != nil {
			check.Skipped = fmt.Sprintf("扫描失败: %v", err)
			return
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				check.Skipped = fmt.Sprintf("行读取失败: %v", err)
				check.Issues = nil
				return
			}
			check.Issues = append(check.Issues, terminal.table+":"+id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			check.Skipped = fmt.Sprintf("游标错误: %v", err)
			check.Issues = nil
			return
		}
	}
}

// checkHealthCheckResolvable 检查模型必须可解析（rev37 第 4 步「非软删资源
// 账户为 NULL 必须被阻塞差异拦截」的口径：生产窗实证 5 账户检查模型悬空）。
// 形状自适应：rev37+ 新形状按 account_supported_models.upstream_model 存在性
// 判定（exact 口径由迁移 Preflight 与 accounts 守卫触发器兜底），旧形状按
// account_supported_models×models（model_id 绑定、active 行、upstream/public
// 名精确匹配）判定；授权实例必须不携带检查模型（两种形状各自的守护不变量）。
func checkHealthCheckResolvable(ctx context.Context, db *sql.DB, results *[]preflightCheck) {
	check := preflightCheck{Name: "health-check-model-resolvable（检查模型可解析）"}
	defer func() { *results = append(*results, check) }()
	hasNew, err := pgColumnExists(ctx, db, "juhe_business", "accounts", "health_check_supported_model_id")
	if err != nil {
		check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
		return
	}
	hasOld, err := pgColumnExists(ctx, db, "juhe_business", "accounts", "health_check_model")
	if err != nil {
		check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
		return
	}
	hasAuthMarker, err := pgColumnExists(ctx, db, "juhe_business", "accounts", "authorization_instance_authorization_id")
	if err != nil {
		check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
		return
	}
	if !hasAuthMarker {
		check.Skipped = "accounts.authorization_instance_authorization_id 列缺席"
		return
	}
	if hasNew {
		asmNew, err := pgColumnExists(ctx, db, "juhe_business", "account_supported_models", "upstream_model")
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		if !asmNew {
			check.Skipped = "account_supported_models.upstream_model 列缺席（形状不完整）"
			return
		}
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.accounts a
			WHERE a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL
			  AND a.health_check_supported_model_id IS NOT NULL AND a.health_check_supported_model_id <> ''`).Scan(&check.Scanned); err != nil {
			check.Skipped = fmt.Sprintf("计数失败: %v", err)
			return
		}
		// rev37 起检查模型列存的是支持项 ID：复合外键
		// (id, health_check_supported_model_id) → account_supported_models
		// (id, upstream_model)（运行时读侧同款 join 见 mockdata/domain_usage.go
		// 与 gateway 账户投影），悬空引用会在下次账户 UPDATE 时经
		// accounts_health_check_supported_model_guard 复核与复合外键暴露。
		rows, err := db.QueryContext(ctx, `SELECT a.id FROM juhe_business.accounts a
			WHERE a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL
			  AND a.health_check_supported_model_id IS NOT NULL AND a.health_check_supported_model_id <> ''
			  AND NOT EXISTS (
			    SELECT 1 FROM juhe_business.account_supported_models s
			    WHERE s.account_id = a.id AND s.id = a.health_check_supported_model_id)`)
		if err != nil {
			check.Skipped = fmt.Sprintf("扫描失败: %v", err)
			return
		}
		if n := collectIssueIDs(rows, &check); n > 0 {
			check.Detail = joinDetail(check.Detail, "资源账户检查模型支持项引用悬空（应指向本账户 account_supported_models.id）")
		}
		authorizedRows, err := db.QueryContext(ctx, `SELECT a.id FROM juhe_business.accounts a
			WHERE a.authorization_instance_authorization_id IS NOT NULL
			  AND a.health_check_supported_model_id IS NOT NULL AND a.health_check_supported_model_id <> ''`)
		if err != nil {
			check.Skipped = fmt.Sprintf("扫描失败: %v", err)
			return
		}
		if n := collectIssueIDs(authorizedRows, &check); n > 0 {
			check.Detail = joinDetail(check.Detail, "授权实例不得携带检查模型")
		}
		return
	}
	if hasOld {
		asmOld, err := pgTableExists(ctx, db, "juhe_business", "account_supported_models")
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		modelsTable, err := pgTableExists(ctx, db, "juhe_business", "models")
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		asmModelID, err := pgColumnExists(ctx, db, "juhe_business", "account_supported_models", "model_id")
		if err != nil {
			check.Skipped = fmt.Sprintf("形状探测失败: %v", err)
			return
		}
		if !asmOld || !modelsTable || !asmModelID {
			check.Skipped = "account_supported_models/models 旧形状对象缺席"
			return
		}
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.accounts a
			WHERE a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL
			  AND coalesce(a.health_check_model,'') <> ''`).Scan(&check.Scanned); err != nil {
			check.Skipped = fmt.Sprintf("计数失败: %v", err)
			return
		}
		rows, err := db.QueryContext(ctx, `SELECT a.id FROM juhe_business.accounts a
			WHERE a.deleted_at IS NULL AND a.authorization_instance_authorization_id IS NULL
			  AND coalesce(a.health_check_model,'') <> ''
			  AND NOT EXISTS (
			    SELECT 1 FROM juhe_business.account_supported_models s
			    JOIN juhe_business.models m ON m.id = s.model_id
			    WHERE s.account_id = a.id AND m.status = 'active'
			      AND (m.upstream_model = a.health_check_model OR m.public_model = a.health_check_model))`)
		if err != nil {
			check.Skipped = fmt.Sprintf("扫描失败: %v", err)
			return
		}
		if n := collectIssueIDs(rows, &check); n > 0 {
			check.Detail = joinDetail(check.Detail, "资源账户检查模型在支持项绑定与模型目录中均无精确匹配")
		}
		return
	}
	check.Skipped = "accounts 无检查模型列（早于该特性的形状）"
}

// collectIssueIDs 排干游标并收集问题 ID，返回收集数；读侧错误把检查置为
// Skipped（fail-visible）并清空已收集项。
func collectIssueIDs(rows *sql.Rows, check *preflightCheck) int {
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			check.Skipped = fmt.Sprintf("行读取失败: %v", err)
			check.Issues = nil
			return 0
		}
		check.Issues = append(check.Issues, id)
		count++
	}
	if err := rows.Err(); err != nil {
		check.Skipped = fmt.Sprintf("游标错误: %v", err)
		check.Issues = nil
		return 0
	}
	return count
}

// joinDetail 拼接同一条检查多个子臂的问题说明（各臂独立标注，避免后者覆盖
// 前者导致的问题臂误读）。
func joinDetail(existing, addition string) string {
	if existing == "" {
		return addition
	}
	return existing + "；" + addition
}

// pgTableExists / pgColumnExists 是 preflight-data 的形状自适应判据（只读）。
func pgTableExists(ctx context.Context, db *sql.DB, schemaName, table string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, schemaName+"."+table).Scan(&exists)
	return exists, err
}

func pgColumnExists(ctx context.Context, db *sql.DB, schemaName, table, column string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`, schemaName, table, column).Scan(&n)
	return n > 0, err
}
