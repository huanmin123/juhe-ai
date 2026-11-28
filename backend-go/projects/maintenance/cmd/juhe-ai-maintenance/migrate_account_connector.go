// `maintenance migrate-account-connector` 子命令（PLAN-20261125T134956381Z
// P1，设计 §13.1 第 1 步）：revision 37 账户连接器/自由模型名迁移的独立
// dry-run CLI。只读扫描旧形状库，产出差异报告摘要（stdout JSON）与人工确认
// manifest（--manifest-out，阻塞差异以 action=block 占位）；manifest 是
// `upgrade --manifest-in` 的唯一合法输入。
//
// 本命令只允许 --dry-run：真正的迁移由 `upgrade --phase=contract/all
// --manifest-in <path>` 在停写窗口内执行（单事务九步：八步交换 + 存量形状收敛）。非 dry-run 直接
// 拒绝并指向 upgrade，避免出现第二条写路径。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountconnector"
)

// runMigrateAccountConnectorCommand 是 migrate-account-connector 子命令入口，
// 返回进程退出码：0 = manifest 已产出；2 = 用法错误；1 = 运行失败（连接/形状）。
func runMigrateAccountConnectorCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance migrate-account-connector", flag.ContinueOnError)
	bootstrapDSN := fs.String("dsn", "", "primary PostgreSQL URL (required)")
	dryRun := fs.Bool("dry-run", false, "read-only: scan the legacy shape, print the diff report summary and write the manifest template (the only write of this command)")
	manifestOut := fs.String("manifest-out", "", "manifest JSON output path (required with --dry-run; overwrite is intentional — rerun after re-decisions)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		// 旗标解析失败：flag 已打印错误与 usage，stderr 单行 + exit 2。
		return 2
	}
	if strings.TrimSpace(*bootstrapDSN) == "" {
		fmt.Fprintln(os.Stderr, "migrate-account-connector 需要 --dsn 指向主库 PostgreSQL URL")
		return 2
	}
	if strings.TrimSpace(*manifestOut) == "" {
		fmt.Fprintln(os.Stderr, "migrate-account-connector --dry-run 需要 --manifest-out <path>（manifest 是 upgrade --manifest-in 的唯一合法输入）")
		return 2
	}
	if !*dryRun {
		fmt.Fprintln(os.Stderr, "migrate-account-connector 只支持 --dry-run；真正的迁移由 `upgrade --phase=contract|all --manifest-in <path>` 在停写窗口内执行（单事务九步，含八步交换、存量形状收敛与 Preflight 哈希复核）")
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

	report, manifest, err := accountconnector.DryRun(context.Background(), db)
	if err != nil {
		var shape *accountconnector.OldShapeMissingError
		if errors.As(err, &shape) {
			fmt.Fprintf(os.Stderr, "库不是 revision 37 迁移的旧形状（已迁移或 fresh 库直接 upgrade 即可 adopt）: %v\n", err)
			return 3
		}
		fmt.Fprintf(os.Stderr, "dry-run 扫描失败: %v\n", err)
		return 1
	}

	// manifest 是本次唯一的落盘产物：阻塞差异以 action=block 占位，人工把
	// 逐项改写为 discard/map_to/set_prefix/add_exact_anchor/keep_existing/
	// replace_target 后作为 upgrade --manifest-in 输入。内容不含时间戳，连续
	// 两次 dry-run 字节一致。
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "manifest JSON 编码失败: %v\n", err)
		return 1
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(strings.TrimSpace(*manifestOut), encoded, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "manifest 写入失败 %s: %v\n", strings.TrimSpace(*manifestOut), err)
		return 1
	}

	// stdout 摘要：差异哈希 + 逐类计数 + 阻塞/信息条目，供窗口前核对留档。
	summary := struct {
		DiffHash      string                      `json:"diffHash"`
		ManifestPath  string                      `json:"manifestPath"`
		BlockingCount int                         `json:"blockingCount"`
		InfoCount     int                         `json:"infoCount"`
		Counts        map[string]int              `json:"counts"`
		Items         []accountconnector.DiffItem `json:"items"`
	}{
		DiffHash:     report.DiffHash,
		ManifestPath: strings.TrimSpace(*manifestOut),
		Counts:       report.Counts,
		Items:        report.Items,
	}
	for _, item := range report.Items {
		if item.Blocking {
			summary.BlockingCount++
		} else {
			summary.InfoCount++
		}
	}
	encodedSummary, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "报告摘要编码失败: %v\n", err)
		return 1
	}
	fmt.Println(string(encodedSummary))
	if summary.BlockingCount > 0 {
		fmt.Fprintf(os.Stderr, "存在 %d 条阻塞差异：逐项决策写入 manifest（block 占位项必须全部处置）后再执行 upgrade --manifest-in。\n", summary.BlockingCount)
	}
	return 0
}
