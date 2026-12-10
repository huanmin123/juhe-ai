// 账户多 key 拆分迁移命令薄壳（AI账户多key退役与批量多账户创建设计 §7.1/§7.2，
// schema revision 46 批）：
//   - migrate-account-apikey-split --dry-run --manifest-out <path>：只读盘点
//     accounts 凭据（--secret/JUHE_AI_SECRET 解密），输出拆分明细（账户名、
//     把数、编号名、继承项计数、授权实例命中、key 运行态参考标注、中止原因）
//     与 key 作用域熔断 incident 统计；manifest 是 dry-run 唯一写入；
//   - migrate-account-apikey-split（不带 --dry-run）：要求 --stop-write-confirmed
//     --backup-confirmed（停写窗内与其他 credentials 改写命令串行排期），
//     单业务库事务执行拆分/剥键/删除 key 作用域 incident；任一写入失败整批
//     回滚，中止账户零写入并在报告列出，重跑幂等收敛；
//   - 无池键即 no-op（完成态幂等重跑 0 行写入）。
//
// 退出码契约：0 成功（含 dry-run 与幂等重跑）、1 运行失败、2 用法错误。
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

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/apikeysplitmigration"
)

func runMigrateAccountAPIKeySplitCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance migrate-account-apikey-split", flag.ContinueOnError)
	dsn := fs.String("dsn", "", "postgres URL of the business database")
	dryRun := fs.Bool("dry-run", false, "read-only inventory: write the reviewable manifest to --manifest-out (the only dry-run write) and change nothing")
	manifestOut := fs.String("manifest-out", "", "manifest JSON output path (required with --dry-run; optional for apply archiving)")
	secret := fs.String("secret", "", "credential envelope secret (or JUHE_AI_SECRET): required to decrypt accounts.credentials_encrypted for the inventory")
	stopWriteConfirmed := fs.Bool("stop-write-confirmed", false, "confirm gateway/jobs writers are stopped for the offline migration (required for apply)")
	backupConfirmed := fs.Bool("backup-confirmed", false, "confirm a recoverable backup was verified (required for apply)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	parsedDSN := strings.TrimSpace(*dsn)
	if parsedDSN == "" {
		fmt.Fprintln(os.Stderr, "migrate-account-apikey-split 需要 --dsn 指向显式的 PostgreSQL URL")
		return 2
	}
	options := apikeysplitmigration.Options{
		Secret: seedSecretValue(*secret),
	}

	if *dryRun {
		outPath := strings.TrimSpace(*manifestOut)
		if outPath == "" {
			fmt.Fprintln(os.Stderr, "--dry-run 需要 --manifest-out 指向 manifest 输出文件")
			return 2
		}
		return migrateAccountAPIKeySplitDryRun(parsedDSN, options, outPath)
	}
	if !*stopWriteConfirmed || !*backupConfirmed {
		fmt.Fprintln(os.Stderr, "正式执行要求 --stop-write-confirmed --backup-confirmed（停写窗内串行执行并验证可恢复备份；命令本身不负责停进程）")
		return 2
	}
	return migrateAccountAPIKeySplitApply(parsedDSN, options, strings.TrimSpace(*manifestOut))
}

// writeAccountAPIKeySplitManifest 渲染并写出 manifest（dry-run 唯一写入；apply
// 可选留档）。失败只报错误，不半写（WriteFile 覆盖前内容来自内存 buffer）。
func writeAccountAPIKeySplitManifest(outPath string, manifest apikeysplitmigration.Manifest) error {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(manifest); err != nil {
		return fmt.Errorf("encode account apikey split manifest: %w", err)
	}
	if err := os.WriteFile(outPath, buffer.Bytes(), 0o644); err != nil {
		return fmt.Errorf("写 manifest %s 失败: %w", outPath, err)
	}
	return nil
}

// logAccountAPIKeySplitSummary 把拆分明细摘要打到 stderr（stdout 留给 JSON 报告）。
func logAccountAPIKeySplitSummary(manifest apikeysplitmigration.Manifest) {
	fmt.Fprintf(os.Stderr, "[migrate-account-apikey-split] 库 %s dryRun=%t accounts=%d 拆分=%d 剥键=%d 中止=%d 授权实例命中=%d keyIncident=%d\n",
		manifest.Database, manifest.DryRun, manifest.AccountsTotal,
		len(manifest.Splits), len(manifest.Strips), len(manifest.Aborts),
		manifest.AuthzInstanceHits, manifest.KeyCircuitIncidents)
	for i := range manifest.Splits {
		plan := &manifest.Splits[i]
		fmt.Fprintf(os.Stderr, "split: %s（%s）keys=%d 名称=%v 连接=%d 模式行=%d 支持项=%d 绑定=%d 映射=%d 授权实例=%d key运行态=%s 已写入=%t\n",
			plan.Name, plan.AccountID, plan.KeyCount, plan.NewNames,
			plan.Copies.Connections, plan.Copies.EndpointModes, plan.Copies.SupportedModels,
			plan.Copies.GroupBindings, plan.Copies.EntryMappings, len(plan.AuthzInstanceIDs),
			keyRuntimeAnnotationText(plan), plan.Applied)
	}
	for i := range manifest.Strips {
		plan := &manifest.Strips[i]
		fmt.Fprintf(os.Stderr, "strip: %s（%s）keys=%d deleted=%t 已写入=%t\n",
			plan.Name, plan.AccountID, plan.KeyCount, plan.Deleted, plan.Applied)
	}
	for i := range manifest.Aborts {
		plan := &manifest.Aborts[i]
		fmt.Fprintf(os.Stderr, "abort: %s（%s）reason=%s %s %v\n",
			plan.Name, plan.AccountID, plan.Reason, plan.Detail, plan.Conflicts)
	}
	for _, note := range manifest.Notes {
		fmt.Fprintf(os.Stderr, "note: %s\n", note)
	}
}

// keyRuntimeAnnotationText 渲染 key 运行态参考标注（表随 rev46 删除时省略）。
func keyRuntimeAnnotationText(plan *apikeysplitmigration.SplitPlan) string {
	if !plan.KeyRuntimeAvailable {
		return "n/a（运行态表已随 revision 46 删除）"
	}
	return fmt.Sprintf("%d 行（非 active %d）", plan.KeyRuntimeRows, plan.KeyRuntimeInactive)
}

// migrateAccountAPIKeySplitDryRun 盘点并写出 manifest（dry-run 唯一写入）；库内
// 零写入。
func migrateAccountAPIKeySplitDryRun(dsn string, options apikeysplitmigration.Options, outPath string) int {
	db, err := openPostgresBootstrap(dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 2
	}
	defer db.Close()
	manifest, err := apikeysplitmigration.Plan(context.Background(), db, options)
	if err != nil {
		fmt.Fprintf(os.Stderr, "账户多 key 拆分盘点失败: %v\n", err)
		return 1
	}
	if err := writeAccountAPIKeySplitManifest(outPath, manifest); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fmt.Printf("dry-run manifest 已写入 %s (accounts=%d, 拆分=%d, 剥键=%d, 中止=%d, keyIncident=%d)\n",
		outPath, manifest.AccountsTotal, len(manifest.Splits), len(manifest.Strips), len(manifest.Aborts), manifest.KeyCircuitIncidents)
	logAccountAPIKeySplitSummary(manifest)
	return 0
}

// migrateAccountAPIKeySplitApply 正式执行：单事务拆分/剥键/删除 key 作用域
// incident；报告 JSON 走 stdout，可选 manifest 留档；幂等重跑 0 行写入。
func migrateAccountAPIKeySplitApply(dsn string, options apikeysplitmigration.Options, manifestOut string) int {
	db, err := openPostgresBootstrap(dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 2
	}
	defer db.Close()
	manifest, err := apikeysplitmigration.Apply(context.Background(), db, options)
	if err != nil {
		fmt.Fprintf(os.Stderr, "账户多 key 拆分迁移失败: %v\n", err)
		if manifestOut != "" {
			if writeErr := writeAccountAPIKeySplitManifest(manifestOut, manifest); writeErr != nil {
				fmt.Fprintf(os.Stderr, "失败报告留档失败: %v\n", writeErr)
			}
		}
		return 1
	}
	if manifestOut != "" {
		if writeErr := writeAccountAPIKeySplitManifest(manifestOut, manifest); writeErr != nil {
			fmt.Fprintf(os.Stderr, "%v\n", writeErr)
			return 1
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(manifest); err != nil {
		fmt.Fprintf(os.Stderr, "encode account apikey split migration report: %v\n", err)
		return 1
	}
	logAccountAPIKeySplitSummary(manifest)
	if !manifest.Applied || manifest.Pending() == 0 {
		fmt.Fprintf(os.Stderr, "[migrate-account-apikey-split] 完成态幂等重跑：0 行写入。\n")
	}
	if len(manifest.Aborts) > 0 {
		fmt.Fprintf(os.Stderr, "[migrate-account-apikey-split] 提示：%d 个账户拆分中止（零落库；人工处置后重跑收敛，详见 abort 明细）。\n", len(manifest.Aborts))
	}
	return 0
}
