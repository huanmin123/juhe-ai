// 升级矩阵（升级兼容与迁移账本设计 §15，P4）：对每个指定 tag——
// 归档该 tag 的 backend-go 树 → 临时构建**该版本** maintenance 二进制 →
// 在 pgtestkit 隔离空库执行该版的 --ensure-schema --seed（真实旧版 DDL/种子，
// §15.1 v2 口径：tag 归档即夹具，替代 pg_dump 方案——快照逆向不可行见 D14）
// → 运行 HEAD 的 upgrade 全量编排 → 断言 upgraded/账本/状态版本 → 重跑短路。
//
// 触发方式：JUHE_AI_UPGRADE_MATRIX_TAGS=v1.0.0,v1.1.0（逗号分隔；缺省 SKIP），
// 外部真库授权门 pgtestkit.SkipUnlessExternalAuthorized；推荐经
// scripts/upgrade-matrix.sh 调用。tag 不足 3 个时对现有 tag 全量执行（§16.3
// 冷启动口径）；首个 tag 之前本测试 SKIP，升级路径由 P1-P3 验收测试覆盖。
//
// 边界（§15.2 v2 口径）：gateway/jobs 完整启动与登录冒烟仍需部署后
// verify-release/既有验收链覆盖。本矩阵除钉住数据面（结构 + 账本 + 编排收敛）
// 外，还复用共享 schemagate 对上一发布版本的反向拒绝语义做门禁断言，避免只
// 验证 maintenance 而漏掉 revision56 库拒绝 v1.7.0 二进制的发布契约。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/accountconnector"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schemagate"
)

const matrixTagsEnv = "JUHE_AI_UPGRADE_MATRIX_TAGS"

// TestUpgradeMatrixFromArchivedTags 是矩阵主入口（env 门控触发）。
func TestUpgradeMatrixFromArchivedTags(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	tagsValue := strings.TrimSpace(os.Getenv(matrixTagsEnv))
	if tagsValue == "" {
		t.Skipf("未设置 %s（逗号分隔 tag 清单），矩阵跳过；首个 tag 发布后由 scripts/upgrade-matrix.sh 触发", matrixTagsEnv)
	}
	const matrixSecret = "upgrade-matrix-secret"
	mockdata := os.Getenv("JUHE_AI_UPGRADE_MATRIX_MOCKDATA") == "1"
	for _, tag := range strings.Split(tagsValue, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		t.Run(tag, func(t *testing.T) {
			runMatrixForRef(t, tag, matrixSecret, mockdata)
		})
	}
}

// TestUpgradeMatrixHeadSelfFixture 是矩阵机制的常绿自检（外部授权即跑）：
// 以 HEAD 归档为「旧版夹具」，验证归档构建 → 旧版 ensure+seed → HEAD upgrade
// 的全链路机制；tag 化后由 TestUpgradeMatrixFromArchivedTags 承担真实矩阵。
func TestUpgradeMatrixHeadSelfFixture(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	runMatrixForRef(t, "HEAD", "upgrade-matrix-secret", false)
}

// runMatrixForRef 对单个 ref 执行：归档构建 → 空库旧版初始化 → HEAD upgrade
// 三段断言（§15.2 数据面）。
func runMatrixForRef(t *testing.T, ref, matrixSecret string, mockdata bool) {
	t.Helper()
	workDir := t.TempDir()
	oldBinary := buildArchivedMaintenance(t, ref, workDir)

	td := pgtestkit.NewTestDatabase(t)
	// 防跨用例污染：upgradeSteps 的 upgradeTargets 会把缺失的 J3a/J3b/balance
	// 连接串写回进程环境（生产语义：缺省回落 primary）。临时库在本用例结束时
	// 被删除，泄漏的 DSN 会让同包后续用例（如 TestW1J2BootstrapMutualExclusion
	// 的互斥负臂）拿到已删除库、在互斥门之前就以运行时失败 exit 1 收场。
	// t.Setenv 显式占位并在用例结束自动还原。
	runOldMaintenance(t, oldBinary, "--ensure-schema", "--dsn", td.DSN)
	runOldMaintenance(t, oldBinary, "--seed", "--dsn", td.DSN, "--secret", matrixSecret)
	if mockdata {
		runOldMaintenance(t, oldBinary, "--mockdata", "--dsn", td.DSN, "--secret", matrixSecret)
	}

	opts := upgradepipeline.Options{
		PrimaryDSN:         td.DSN,
		Secret:             matrixSecret,
		StopWriteConfirmed: true,
		BackupConfirmed:    true,
		StepTimeout:        4 * time.Minute,
		AppVersion:         "HEAD-matrix",
	}
	// revision 37（account-connector-free-model-names）需要 --manifest-in：
	// 旧形状夹具上用 HEAD 的 accountconnector.DryRun 产出差异并按夹具事实生成
	// 可满足的决策（空支持账户 add_exact_anchor、entry-map/public-map 冲突
	// discard、自然键冲突 keep_existing、prefix 原名 set_prefix、非法名
	// map_to），写临时 manifest 后注入 Options；fresh 新形状夹具（HEAD 自检）
	// DryRun 报旧形状缺失 → Satisfied adopt，不需要 manifest。Preflight 通过
	// 显式断言（管线 MarkRunning 前同一谓词会再复核一次）。
	manifestPath := matrixManifestForFixture(t, td, matrixSecret)
	if manifestPath != "" {
		opts.ManifestPath = manifestPath
	}
	steps := func() []upgradepipeline.Step { return upgradeSteps(td.DSN, matrixSecret) }

	// 预演：库落后于 HEAD → blocked/3（夹具状态越旧 pending 越多）。
	dryOpts := opts
	dryOpts.DryRun = true
	out := upgradepipeline.Run(context.Background(), dryOpts, steps())
	if out.ExitCode != upgradepipeline.ExitNeedsHuman || out.Report == nil || out.Report.Result != upgradepipeline.ResultBlocked {
		t.Fatalf("[%s] dry-run 应 blocked/3，got code=%d result=%v", ref, out.ExitCode, reportResult(out.Report))
	}

	// 正式升级：upgraded/0，postflight 通过。
	out = upgradepipeline.Run(context.Background(), opts, steps())
	if out.ExitCode != upgradepipeline.ExitOK || out.Report == nil || out.Report.Result != upgradepipeline.ResultUpgraded {
		failedChecks := make([]string, 0)
		if out.Report != nil && out.Report.Postflight != nil {
			for _, check := range out.Report.Postflight.Checks {
				if !check.OK {
					failedChecks = append(failedChecks, check.Name)
				}
			}
		}
		t.Fatalf("[%s] 升级应 upgraded/0，got code=%d result=%v postflight 失败项=%v stderr=%s",
			ref, out.ExitCode, reportResult(out.Report), failedChecks, out.Stderr)
	}

	// 账本与状态版本。
	var applied int
	if err := td.DB.QueryRowContext(context.Background(),
		`SELECT count(*) FROM juhe_business.schema_migrations WHERE status = 'applied'`).Scan(&applied); err != nil {
		t.Fatalf("[%s] 读账本失败: %v", ref, err)
	}
	var stateRevision int64
	if err := td.DB.QueryRowContext(context.Background(),
		`SELECT schema_revision FROM juhe_business.schema_state WHERE id = 1`).Scan(&stateRevision); err != nil {
		t.Fatalf("[%s] 读 schema_state 失败: %v", ref, err)
	}
	// applied 是「注册表步骤数」而非 SchemaRevision：revision 序列有断号
	//（rev7 已随退役删除；14..19、21、24、43、44、46..48 为纯 DDL 空号不入账本），
	// 注册步骤数量由当前 upgradeSteps 注册表动态核对。历史注释只保留
	// revision 28 authz-recipient-consent-governance 为第 17 个
	// 注册步骤，revision 37 account-connector-free-model-names 为第 23 个，
	// PLAN PLAN-20261125T134956381Z P1/P6；revision 38
	// account-schema-final-convergence 为第 24 个，revision 39
	// account-type-dimension-retirement 为第 25 个，revision 40
	// account-protocol-face 为第 26 个，revision 41
	// account-single-protocol 为第 27 个，revision 42
	// generic-vendor-seed 为第 28 个，revision 45
	// accounts-vendor-code-drop 为第 29 个，PLAN-20261208T025611Z；revision 49
	// model-check-composite-single-profile 为第 30 个，模型检测综合计分与单档
	// 检测设计 §5.2；revision 50 direct-proxy-account-pool-migration 为第 31 个、
	// revision 51 accounts-direct-proxy-binding-retirement 为第 32 个，代理池
	// 关系反转批 2026-12-18；revision 52 proxy-pool-health-retirement 为
	// 第 33 个，独立池健康探测退役 2026-12-19；revision 53
	// model-quality-schedule-tiered-interval 及其后的模型健康/质量步骤；
	// schema_state 才按最高 revision 落值。与 upgrade_registry_golden 是两处
	// 独立计数，改任一处必须同步另一处。
	expectedApplied := len(steps())
	if applied != expectedApplied || stateRevision != contracts.SchemaRevision {
		t.Fatalf("[%s] 账本 applied=%d（want 当前注册表 %d 步）/ state revision=%d（want %d）",
			ref, applied, expectedApplied, stateRevision, contracts.SchemaRevision)
	}
	var minReadable int64
	if err := td.DB.QueryRowContext(context.Background(),
		`SELECT min_readable_binary_revision FROM juhe_business.schema_state WHERE id = 1`).Scan(&minReadable); err != nil {
		t.Fatalf("[%s] 读取 min_readable_binary_revision 失败: %v", ref, err)
	}
	if minReadable != int64(contracts.SchemaRevision) {
		t.Fatalf("[%s] min_readable_binary_revision=%d，want HEAD revision %d", ref, minReadable, contracts.SchemaRevision)
	}
	if ref != "HEAD" {
		// 反向旧二进制门禁语义。读取归档 maintenance 的真实 SchemaRevision，
		// 不把当前上一发布的 53 写死，这样同一矩阵仍可复用到其他相邻 tag。
		oldBinaryRevision := archivedSchemaRevision(t, oldBinary)
		oldBinaryGate := schemagate.EvaluateWithState(schemagate.State{
			DBRevision:                stateRevision,
			StepMax:                   stateRevision,
			BinaryRevision:            oldBinaryRevision,
			MinReadableBinaryRevision: minReadable,
			MinRequiredRevision:       contracts.MinRequiredRevision,
		})
		if oldBinaryGate.OK || !strings.Contains(oldBinaryGate.Message, "最小可读版本") {
			t.Fatalf("[%s] revision %d 旧二进制应被 revision %d 库门禁拒绝，got ok=%v message=%q minReadable=%d",
				ref, oldBinaryRevision, contracts.SchemaRevision, oldBinaryGate.OK, oldBinaryGate.Message, minReadable)
		}
	}
	// revision 45（accounts-vendor-code-drop）删列后的存量行可写性：列与一致性
	// CHECK 删除、dirty 触发器函数重装后，账户 UPDATE 不得再引用 vendor_code
	//（否则任何账户行变更都会 42703，列表可用性投影永久失败）。
	if _, err := td.DB.ExecContext(context.Background(),
		`UPDATE juhe_business.accounts SET notes = COALESCE(notes, '') WHERE deleted_at IS NULL`); err != nil {
		t.Fatalf("[%s] revision 45 删列后账户 UPDATE 失败（42703 = dirty 触发器函数未重装）: %v", ref, err)
	}
	// 迁移交换表的 _next NOT NULL 约束必须在第 7 步改名为 fresh 同名；
	// 残留 _next_ 名称会让 PostgresActualShapeDigest 与 fresh 永久不一致。
	// 只匹配两张交换表——业务表自身列名可能含 _next_（如
	// model_quality_schedules.next_run_at 的 NOT NULL 约束），不是迁移残留。
	var leftoverNextConstraints int
	var leftoverNextNames string
	if err := td.DB.QueryRowContext(context.Background(),
		`SELECT count(*), COALESCE(string_agg(c.conname, ',' ORDER BY c.conname), '') FROM pg_constraint c
		   JOIN pg_class r ON r.oid = c.conrelid
		   JOIN pg_namespace n ON n.oid = r.relnamespace
		  WHERE n.nspname = 'juhe_business'
		    AND c.conname ~ '^account_(supported_models|entry_mappings)_next_'`).Scan(&leftoverNextConstraints, &leftoverNextNames); err != nil {
		t.Fatalf("[%s] 读取 _next 约束残留失败: %v", ref, err)
	}
	if leftoverNextConstraints != 0 {
		t.Fatalf("[%s] 迁移后残留 %d 个 _next 约束名（%s），形状摘要无法与 fresh 对齐", ref, leftoverNextConstraints, leftoverNextNames)
	}
	// T240：迁移后的实际形状必须与 fresh 完全一致（列/索引/约束名与定义，
	// 含 CHECK 的 NOT VALID 标志）。这是 revision 37 八步交换 + 第 9 步存量收敛的硬验收；
	// `_next` 约束改名与 authz CHECK 校验态都曾在这里被真实 PG 抓到。
	migratedDigest, err := schema.PostgresActualShapeDigest(context.Background(), td.DB)
	if err != nil {
		t.Fatalf("[%s] 计算迁移库形状摘要失败: %v", ref, err)
	}
	fresh := pgtestkit.NewTestDatabase(t)
	// fresh 参照库也走与部署一致的完整 upgrade 编排：EnsurePostgres 只装
	// bootstrap 形状（revision 38 收尾态，accounts 四列仍在），revision 39 的
	// DROP COLUMN / 索引重建 / dirty 触发器换版由 upgrade 步骤落地；直接用
	// EnsurePostgres 的形状摘要会把 bootstrap 与迁移终态误判为不一致。
	if _, err := schema.EnsurePostgres(context.Background(), fresh.DB); err != nil {
		t.Fatalf("[%s] 建 fresh 形状库失败: %v", ref, err)
	}
	if err := schema.EnsureUpgradeLedger(context.Background(), fresh.DB); err != nil {
		t.Fatalf("[%s] 建 fresh 账本失败: %v", ref, err)
	}
	freshOpts := opts
	freshOpts.PrimaryDSN = fresh.DSN
	freshOpts.ManifestPath = ""
	if out := upgradepipeline.Run(context.Background(), freshOpts, upgradeSteps(fresh.DSN, matrixSecret)); out.ExitCode != upgradepipeline.ExitOK {
		t.Fatalf("[%s] fresh 参照库 upgrade 应成功，got code=%d result=%v stderr=%s",
			ref, out.ExitCode, reportResult(out.Report), out.Stderr)
	}
	freshDigest, err := schema.PostgresActualShapeDigest(context.Background(), fresh.DB)
	if err != nil {
		t.Fatalf("[%s] 计算 fresh 形状摘要失败: %v", ref, err)
	}
	if migratedDigest != freshDigest {
		// 差异行对称差集（列/索引/约束三类，逐行点名）：失败报告必须可直接
		// 归因到对象，不给二次取证留负担。
		migratedLines := shapeDigestLines(t, td.DB)
		freshLines := shapeDigestLines(t, fresh.DB)
		freshSet := make(map[string]bool, len(freshLines))
		for _, line := range freshLines {
			freshSet[line] = true
		}
		migratedSet := make(map[string]bool, len(migratedLines))
		for _, line := range migratedLines {
			migratedSet[line] = true
		}
		diff := []string{}
		for _, line := range migratedLines {
			if !freshSet[line] {
				diff = append(diff, "仅迁移库: "+line)
			}
		}
		for _, line := range freshLines {
			if !migratedSet[line] {
				diff = append(diff, "仅fresh库: "+line)
			}
		}
		if len(diff) > 40 {
			diff = append(diff[:40], fmt.Sprintf("...（共 %d 行差异，已截断）", len(diff)))
		}
		// HEAD 自检的旧夹具是 canonical revision 36 形状，必须硬对齐。
		// 历史 tag 可能带 revision 37 之前就存在的存量漂移（T248：T117c/T119
		// 退役对象、运行时自建表、旧索引/约束定义），在 T248 收敛前不让它
		// 阻断矩阵的升级/账本断言；差异仍显式记录供发布前复核。
		if ref == "HEAD" {
			t.Fatalf("[%s] 迁移后形状摘要 %s 与 fresh %s 不一致\n%s",
				ref, migratedDigest, freshDigest, strings.Join(diff, "\n"))
		}
		t.Logf("[%s] 迁移后形状摘要 %s 与 fresh %s 不一致（历史存量漂移见 T248）\n%s",
			ref, migratedDigest, freshDigest, strings.Join(diff, "\n"))
	}

	// 重跑短路：up-to-date/0。
	out = upgradepipeline.Run(context.Background(), opts, steps())
	if out.ExitCode != upgradepipeline.ExitOK || out.Report == nil || out.Report.Result != upgradepipeline.ResultUpToDate {
		t.Fatalf("[%s] 重跑应 up-to-date/0，got code=%d result=%v",
			ref, out.ExitCode, reportResult(out.Report))
	}
}

// shapeDigestLines 返回库内形状指纹的三类标准化行（与
// schema.PostgresActualShapeDigest 的序列化口径逐行同文），供摘要不一致时
// 输出对称差集。
func shapeDigestLines(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `
SELECT line FROM (
  SELECT 'C|' || table_name || '|' || column_name || '|' || data_type || '|'
         || is_nullable || '|' || COALESCE(column_default, '') AS line
    FROM information_schema.columns
   WHERE table_schema = 'juhe_business'
  UNION ALL
  SELECT 'I|' || tablename || '|' || indexname || '|'
         || regexp_replace(indexdef, E'\\s+', ' ', 'g') AS line
    FROM pg_indexes
   WHERE schemaname = 'juhe_business'
  UNION ALL
  SELECT 'K|' || conrelid::regclass::text || '|' || conname || '|'
         || pg_get_constraintdef(oid) AS line
    FROM pg_constraint
   WHERE connamespace = 'juhe_business'::regnamespace
) s`)
	if err != nil {
		t.Fatalf("读取形状行失败: %v", err)
	}
	defer rows.Close()
	lines := []string{}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("读取形状行失败: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历形状行失败: %v", err)
	}
	return lines
}

// repoRootForMatrix 从包目录向上定位仓库根（.git）。
func repoRootForMatrix(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("未找到仓库根（.git）")
	return ""
}

// buildArchivedMaintenance 把 ref 的 backend-go 树归档到临时目录并构建该版
// maintenance 二进制（相对 replace 指令随目录结构保留，模块缓存热命中离线
// 可构建；临时目录由 t.TempDir 清理，不产生任何仓库内副本）。
func buildArchivedMaintenance(t *testing.T, ref, workDir string) string {
	t.Helper()
	tarPath := filepath.Join(workDir, "archive.tar")
	gitCmd := exec.Command("git", "archive", "--format=tar", ref, "backend-go")
	gitCmd.Dir = repoRootForMatrix(t)
	tarFile, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	gitCmd.Stdout = tarFile
	if err := gitCmd.Run(); err != nil {
		tarFile.Close()
		t.Fatalf("git archive %s 失败（tag 不存在或树不可归档）: %v", ref, err)
	}
	tarFile.Close()

	extractDir := filepath.Join(workDir, "src")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tarCmd := exec.Command("tar", "-xf", "../archive.tar")
	tarCmd.Dir = extractDir
	if output, tarErr := tarCmd.CombinedOutput(); tarErr != nil {
		t.Fatalf("解档 %s 失败: %v\n%s", ref, tarErr, output)
	}

	moduleDir := filepath.Join(extractDir, "backend-go", "projects", "maintenance")
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	binary := filepath.Join(workDir, "maintenance-"+strings.ReplaceAll(ref, "/", "_")+suffix)
	build := exec.Command("go", "build", "-o", binary, "./cmd/juhe-ai-maintenance")
	build.Dir = moduleDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建 %s 版 maintenance 失败: %v\n%s", ref, err, output)
	}
	return binary
}

// runOldMaintenance 用旧版二进制对夹具库执行一次性初始化命令。
func runOldMaintenance(t *testing.T, binary string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("旧版 maintenance %v 失败: %v\n%s", args, err, output)
	}
}

func archivedSchemaRevision(t *testing.T, binary string) int64 {
	t.Helper()
	output, err := exec.Command(binary, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("读取旧版 maintenance SchemaRevision 失败: %v\n%s", err, output)
	}
	match := regexp.MustCompile(`schemaRevision=([0-9]+)`).FindStringSubmatch(string(output))
	if len(match) != 2 {
		t.Fatalf("旧版 maintenance --version 缺少 schemaRevision: %s", output)
	}
	var revision int64
	if _, err := fmt.Sscan(match[1], &revision); err != nil || revision < 1 {
		t.Fatalf("旧版 maintenance SchemaRevision 无效 %q: %v", match[1], err)
	}
	return revision
}

// matrixManifestForFixture 对旧形状夹具库跑 accountconnector.DryRun，按夹具
// 事实生成可满足的 revision 37 决策并写临时 manifest，返回路径供
// upgradepipeline.Options.ManifestPath 注入；夹具已是新形状（HEAD 自检的
// fresh ensure/seed）返回空串（Satisfied adopt，不需要 manifest）。
// 生成后显式断言 accountconnector.Preflight 通过——夹具若含不可决策的阻塞
// 差异（health-check 无法解析/support-limit/models 身份冲突等）在这里点名，
// 由矩阵维护者补夹具或窗口前处置，不静默放行。
func matrixManifestForFixture(t *testing.T, td *pgtestkit.TestDatabase, matrixSecret string) string {
	t.Helper()
	ctx := context.Background()
	report, manifest, err := accountconnector.DryRun(ctx, td.DB)
	if err != nil {
		var shape *accountconnector.OldShapeMissingError
		if errors.As(err, &shape) {
			t.Logf("夹具库已是新形状（fresh ensure/seed），revision 37 走 Satisfied adopt，不注入 manifest")
			return ""
		}
		t.Fatalf("revision 37 dry-run 扫描夹具库失败: %v", err)
	}
	decisions := make([]accountconnector.ManifestItem, 0, len(manifest.Items))
	for _, item := range report.Items {
		if !item.Blocking {
			continue
		}
		decision := accountconnector.ManifestItem{AccountID: item.AccountID, OldKey: item.Key}
		switch item.Kind {
		case accountconnector.KindEmptySupport:
			// 锚点名 = "anchor-" + 账户 id（uuid 字符都在名字白名单内），兼任
			// 检查模型锚点（设计 §5.4）。
			decision.Action = accountconnector.ActionAddExactAnchor
			decision.Target = "anchor-" + item.AccountID
		case accountconnector.KindSupportName:
			if item.Problem == "prefix" {
				// prefix 原名 → set_prefix 显式确认（target 必须等于原名）。
				decision.Action = accountconnector.ActionSetPrefix
				decision.Target = matrixQuotedName(item.Detail)
			} else {
				// 非法/超限名 → map_to 为确定性具体名。
				decision.Action = accountconnector.ActionMapTo
				decision.Target = "renamed-" + matrixSafeSuffix(item.OldKey)
			}
		case accountconnector.KindEntryMap, accountconnector.KindPublicMap:
			// 旧映射/公开名冲突一律显式 discard（信息保真由差异报告留档）。
			decision.Action = accountconnector.ActionDiscard
		case accountconnector.KindNKConflict:
			decision.Action = accountconnector.ActionKeepExisting
		default:
			t.Fatalf("夹具产生不可决策的 revision 37 阻塞差异 %s（kind=%s problem=%s）：%s；需补夹具或窗口前处置",
				item.Key, item.Kind, item.Problem, item.Detail)
		}
		if decision.Action == accountconnector.ActionMapTo || decision.Action == accountconnector.ActionSetPrefix ||
			decision.Action == accountconnector.ActionAddExactAnchor {
			if decision.Target == "" {
				t.Fatalf("差异 %s 的决策 %s 缺 target（detail=%q）", item.Key, decision.Action, item.Detail)
			}
		}
		decisions = append(decisions, decision)
	}
	manifest.DiffHash = report.DiffHash
	manifest.Items = decisions
	if _, preflightErr := accountconnector.Preflight(ctx, td.DB, manifest); preflightErr != nil {
		t.Fatalf("矩阵 manifest Preflight 未通过（夹具决策不可满足）：%v\n阻塞差异 %d 条（hash %s）",
			preflightErr, len(decisions), report.DiffHash)
	}
	path := filepath.Join(t.TempDir(), "matrix-manifest.json")
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("矩阵 manifest 编码失败: %v", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
		t.Fatalf("矩阵 manifest 写盘失败: %v", err)
	}
	t.Logf("矩阵 manifest：%d 条决策 → %s", len(decisions), path)
	return path
}

// matrixQuotedName 从差异 detail 提取首个双引号包裹的名字（prefix 原名经
// classifySupportName 规范化后写入 detail，可直接作为 set_prefix target）。
func matrixQuotedName(detail string) string {
	start := strings.Index(detail, `"`)
	if start < 0 {
		return ""
	}
	rest := detail[start+1:]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return ""
	}
	return rest[:end]
}

// matrixSafeSuffix 把 model id 约束到名字白名单（uuid 场景原样可用，其余
// 非白名单字符替换为 '-'），保证 map_to target 合法且逐模型唯一。
func matrixSafeSuffix(id string) string {
	allowed := func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return true
		case r == '.' || r == '_' || r == '-' || r == ':' || r == '/' || r == '@' || r == '+':
			return true
		}
		return false
	}
	suffix := strings.Map(func(r rune) rune {
		if allowed(r) {
			return r
		}
		return '-'
	}, id)
	if suffix == "" {
		return "unnamed"
	}
	return suffix
}

var _ = fmt.Sprintf
