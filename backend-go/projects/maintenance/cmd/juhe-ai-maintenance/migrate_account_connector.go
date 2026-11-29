// `maintenance migrate-account-connector` 子命令（PLAN-20261125T134956381Z
// P1，设计 §13.1 第 1 步）：revision 37 账户连接器/自由模型名迁移的独立
// dry-run CLI。只读扫描旧形状库，产出差异报告摘要（stdout JSON）与人工确认
// manifest（--manifest-out，阻塞差异以 action=block 占位）；manifest 是
// `upgrade --manifest-in` 的唯一合法输入。
//
// 本命令有两种形态：--dry-run（只读扫描产 manifest 模板）与 --decide-manifest
// （离线文件操作，把 manifest 中 block 占位按 kind 批量转换为决策，T255）。
// 真正的迁移由 `upgrade --phase=contract|all --manifest-in <path>` 在停写窗口
// 内执行（单事务九步：八步交换 + 存量形状收敛）；非 dry-run/decide 的直接
// 迁移被拒绝，避免出现第二条写路径。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountconnector"
)

// runMigrateAccountConnectorCommand 是 migrate-account-connector 子命令入口，
// 返回进程退出码：0 = manifest 已产出；2 = 用法错误；1 = 运行失败（连接/形状）。
func runMigrateAccountConnectorCommand(argv []string) int {
	fs := flag.NewFlagSet("juhe-ai-maintenance migrate-account-connector", flag.ContinueOnError)
	bootstrapDSN := fs.String("dsn", "", "primary PostgreSQL URL (required for --dry-run)")
	dryRun := fs.Bool("dry-run", false, "read-only: scan the legacy shape, print the diff report summary and write the manifest template (the only write of this command)")
	manifestOut := fs.String("manifest-out", "", "manifest JSON output path (required with --dry-run; overwrite is intentional — rerun after re-decisions)")
	decideManifest := fs.Bool("decide-manifest", false, "offline file operation: batch-convert action=block placeholders in an existing manifest (T255); needs --manifest-in + --decision, no --dsn")
	manifestIn := fs.String("manifest-in", "", "existing manifest JSON input path (required with --decide-manifest)")
	decisionList := fs.String("decision", "", "batch decisions for --decide-manifest: comma-separated kind=action pairs; batch supports discard/keep_existing only (target-required actions must be edited per item)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		// 旗标解析失败：flag 已打印错误与 usage，stderr 单行 + exit 2。
		return 2
	}
	if *decideManifest {
		return runDecideManifest(*manifestIn, *manifestOut, *decisionList)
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
		BlockedCounts map[string]int              `json:"blockedCounts"`
		Items         []accountconnector.DiffItem `json:"items"`
	}{
		DiffHash:      report.DiffHash,
		ManifestPath:  strings.TrimSpace(*manifestOut),
		Counts:        report.Counts,
		BlockedCounts: map[string]int{},
		Items:         report.Items,
	}
	for _, item := range report.Items {
		if item.Blocking {
			summary.BlockingCount++
			summary.BlockedCounts[item.Kind]++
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
		fmt.Fprintf(os.Stderr, "存在 %d 条阻塞差异（%s）：逐项决策写入 manifest，或用批量决策（T255）`migrate-account-connector --decide-manifest --manifest-in <path> --decision <kind>=<action>`（批量允许表：entry-map/public-map=discard、nk-conflict=keep_existing，其余 kind 需逐项编辑；block 占位项必须全部处置）后再执行 upgrade --manifest-in。\n",
			summary.BlockingCount, sortedKindCounts(summary.BlockedCounts))
	}
	return 0
}

// sortedKindCounts 把 kind→计数 map 排版为 "k1=n1, k2=n2"（按 kind 字典序），
// 用于阻塞差异分组统计的稳定输出。
func sortedKindCounts(counts map[string]int) string {
	kinds := make([]string, 0, len(counts))
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		parts = append(parts, fmt.Sprintf("%s=%d", kind, counts[kind]))
	}
	return strings.Join(parts, ", ")
}

func totalOf(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// parseBatchDecisions 解析 --decision 的逗号分隔 kind=action 清单；kind 重复、
// 空段、非 = 形态均报错。
func parseBatchDecisions(raw string) (map[string]string, error) {
	result := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		idx := strings.Index(part, "=")
		if idx <= 0 {
			return nil, fmt.Errorf("批量决策项 %q 不是 kind=action 形态", part)
		}
		kind := strings.TrimSpace(part[:idx])
		action := strings.TrimSpace(part[idx+1:])
		if kind == "" || action == "" {
			return nil, fmt.Errorf("批量决策项 %q 的 kind/action 为空", part)
		}
		if _, dup := result[kind]; dup {
			return nil, fmt.Errorf("批量决策 kind %q 重复", kind)
		}
		result[kind] = action
	}
	if len(result) == 0 {
		return nil, errors.New("--decision 为空：至少需要一对 kind=action")
	}
	return result, nil
}

// batchAllowableActions 按 kind 给出批量决策允许表（逐字对应 plan.go 各差异类
// 的决策适用范围；2026-11-29 生产窗实测的批量需求即 entry-map/public-map 全量
// discard 与 nk-conflict keep_existing）。需要 target 的动作（map_to/set_prefix/
// add_exact_anchor/replace_target）与不在表内的 kind（health-check/empty-support
// 等锚点类、support-name 前缀类、语义特殊的其余 kind）一律逐项编辑：批量伪造
// target 会把映射/锚点指向错误目标。
var batchAllowableActions = map[string]string{
	accountconnector.KindEntryMap:   accountconnector.ActionDiscard,
	accountconnector.KindPublicMap:  accountconnector.ActionDiscard,
	accountconnector.KindNKConflict: accountconnector.ActionKeepExisting,
}

// decideManifestItems 把 manifest 中 action=block 的占位项按 kind 批量转换
// （T255）。允许表见 batchAllowableActions；转换只改 action/target，
// Version/SchemaRevision/DiffHash 原样保留——upgrade Preflight 的哈希复核比对
// DiffHash 字段（阻塞键集哈希，决策内容不参与，preflight.go 复核段），批量
// 转换不影响其结论；Manifest.Hash 为整包证据哈希，随决策变化属预期。返回按
// kind 的转换/剩余计数；剩余非空表示仍有 block 占位。
func decideManifestItems(manifest *accountconnector.Manifest, decisions map[string]string) (map[string]int, map[string]int, error) {
	converted := map[string]int{}
	remaining := map[string]int{}
	for i := range manifest.Items {
		item := &manifest.Items[i]
		if item.Action != accountconnector.ActionBlock {
			continue
		}
		kind := item.OldKey
		if idx := strings.Index(kind, ":"); idx >= 0 {
			kind = kind[:idx]
		}
		action, has := decisions[kind]
		if !has {
			remaining[kind]++
			continue
		}
		allowed, known := batchAllowableActions[kind]
		if !known {
			return nil, nil, fmt.Errorf("kind %q 不支持批量决策（动作需要逐项 target 或语义特殊，如 health-check/empty-support 的 add_exact_anchor）", kind)
		}
		if action != allowed {
			return nil, nil, fmt.Errorf("kind %q 批量只接受 %s，得到 %q", kind, allowed, action)
		}
		item.Action = action
		item.Target = ""
		converted[kind]++
	}
	return converted, remaining, nil
}

// runDecideManifest 是 --decide-manifest 形态入口：读 manifest → 批量转换 →
// 写回（--manifest-out 缺省原位覆盖）。退出码：0 = 全部 block 已处置；
// 1 = 仍有 block 占位或文件错误；2 = 用法错误。纯文件操作，不连库。
func runDecideManifest(manifestIn, manifestOut, decisionRaw string) int {
	in := strings.TrimSpace(manifestIn)
	if in == "" {
		fmt.Fprintln(os.Stderr, "migrate-account-connector --decide-manifest 需要 --manifest-in 指向已有 manifest JSON")
		return 2
	}
	out := strings.TrimSpace(manifestOut)
	if out == "" {
		out = in
	}
	decisions, err := parseBatchDecisions(decisionRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate-account-connector --decision 解析失败: %v\n", err)
		return 2
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "manifest 读取失败 %s: %v\n", in, err)
		return 1
	}
	var manifest accountconnector.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		fmt.Fprintf(os.Stderr, "manifest JSON 解析失败 %s: %v\n", in, err)
		return 1
	}
	if len(manifest.Items) == 0 {
		fmt.Fprintf(os.Stderr, "manifest %s 无 items（不是本命令产出的 manifest 或已全部处置）\n", in)
		return 1
	}
	converted, remaining, err := decideManifestItems(&manifest, decisions)
	if err != nil {
		fmt.Fprintf(os.Stderr, "批量决策失败: %v\n", err)
		return 2
	}
	for kind := range decisions {
		if _, hit := converted[kind]; !hit {
			fmt.Fprintf(os.Stderr, "[WARN] 批量决策 %s=… 未命中任何 block 占位项（kind 拼写或该类差异已处置）\n", kind)
		}
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "manifest JSON 编码失败: %v\n", err)
		return 1
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "manifest 写入失败 %s: %v\n", out, err)
		return 1
	}
	remainingTotal := totalOf(remaining)
	fmt.Printf("decide-manifest: 转换 %d 项（%s），剩余 block 占位 %d 项（%s）→ %s\n",
		totalOf(converted), sortedKindCounts(converted), remainingTotal, sortedKindCounts(remaining), out)
	if remainingTotal > 0 {
		fmt.Fprintln(os.Stderr, "仍有 block 占位未处置：继续补充 --decision 重跑，或逐项编辑后执行 upgrade --manifest-in。")
		return 1
	}
	return 0
}
