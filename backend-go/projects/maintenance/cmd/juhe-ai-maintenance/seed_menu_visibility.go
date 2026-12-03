// 菜单显隐上线初始化播种命令薄壳（用户菜单功能管理设计 §11）：
//   - seed-menu-visibility --dry-run [--manifest-out <path>]：只读盘点各账户
//     按使用记录可点亮的开关与计划 hidden 清单，manifest 可审阅（dry-run 唯一
//     写入）；
//   - seed-menu-visibility：要求 --backup-confirmed，在线可执行、无需停写——
//     只对不存在 menuVisibility 行的账户 INSERT（ON CONFLICT DO NOTHING），
//     无使用记录的账户跳过，已有偏好行（含已定制与「恢复默认」行）零触碰；
//     重跑零写入即幂等自证。
//
// 生产已于 2026-11-30 执行（谓词收窄后 written=66 / skippedNoUsage=94，幂等
// 重跑 written=0）；命令保留为幂等重建工具——新建账户或恢复备份后需要重建
// 初始化偏好时仍按本契约重跑。
//
// 退出码契约：0 成功（含 dry-run）、1 运行失败、2 用法错误。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/menuseed"
)

func runSeedMenuVisibilityCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance seed-menu-visibility", flag.ContinueOnError)
	dsn := fs.String("dsn", "", "postgres URL of the business database")
	dryRun := fs.Bool("dry-run", false, "read-only inventory: planned per-account hidden lists to stdout and optional --manifest-out (the only dry-run write)")
	manifestOut := fs.String("manifest-out", "", "manifest JSON output path (optional; also supported for apply archiving)")
	backupConfirmed := fs.Bool("backup-confirmed", false, "confirm a recoverable backup was verified (required for apply)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	parsedDSN := strings.TrimSpace(*dsn)
	if parsedDSN == "" {
		fmt.Fprintln(os.Stderr, "seed-menu-visibility 需要 --dsn 指向显式的 PostgreSQL URL")
		return 2
	}
	options := menuseed.Options{DryRun: *dryRun}
	if !*dryRun && !*backupConfirmed {
		fmt.Fprintln(os.Stderr, "正式执行要求 --backup-confirmed（执行前完成可恢复备份确认；纯加法 INSERT，在线可执行、无需停写）")
		return 2
	}

	db, err := openPostgresBootstrap(parsedDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 2
	}
	defer db.Close()
	report, err := menuseed.Seed(context.Background(), db, options)
	if err != nil {
		fmt.Fprintf(os.Stderr, "菜单显隐播种失败: %v\n", err)
		return 1
	}

	if manifestPath := strings.TrimSpace(*manifestOut); manifestPath != "" {
		if err := writeSeedMenuVisibilityManifest(manifestPath, report); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "encode menu visibility seed report: %v\n", err)
		return 1
	}
	logSeedMenuVisibilitySummary(report)
	if report.DryRun {
		fmt.Fprintf(os.Stderr, "[seed-menu-visibility] dry-run：库内零写入；计划 %d 账户、无使用记录跳过 %d、既有偏好行 %d。\n",
			len(report.Accounts), report.SkippedNoUsage, report.RowsExisting)
	} else if report.Written == 0 {
		fmt.Fprintf(os.Stderr, "[seed-menu-visibility] 完成态幂等重跑：0 行写入。\n")
	}
	return 0
}

// writeSeedMenuVisibilityManifest 渲染并写出 manifest（dry-run 唯一写入；
// apply 可选留档）。失败只报错误，不半写（WriteFile 覆盖前内容来自内存 buffer）。
func writeSeedMenuVisibilityManifest(outPath string, report menuseed.Report) error {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("encode menu visibility seed manifest: %w", err)
	}
	if err := os.WriteFile(outPath, buffer.Bytes(), 0o644); err != nil {
		return fmt.Errorf("写 manifest %s 失败: %w", outPath, err)
	}
	return nil
}

// logSeedMenuVisibilitySummary 把盘点摘要打到 stderr（stdout 留给 JSON 报告）。
func logSeedMenuVisibilitySummary(report menuseed.Report) {
	fmt.Fprintf(os.Stderr, "[seed-menu-visibility] 库 %s dryRun=%t accounts=%d rowsExisting=%d candidates=%d planned=%d written=%d skippedNoUsage=%d\n",
		report.Database, report.DryRun, report.AccountsTotal, report.RowsExisting,
		report.Candidates, len(report.Accounts), report.Written, report.SkippedNoUsage)
	for _, path := range menuseed.DefaultHiddenPaths() {
		if count := report.EnabledCounts[path]; count > 0 {
			fmt.Fprintf(os.Stderr, "enabled: %s accounts=%d\n", path, count)
		}
	}
}
