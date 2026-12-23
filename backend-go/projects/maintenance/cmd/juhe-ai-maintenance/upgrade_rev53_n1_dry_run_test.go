// revision 53 的 N-1 形状 dry-run 集成验证（需 JUHE_AI_TEST_EXTERNAL=1）：
// 在「只有 interval_minutes 旧列」的升级夹具库上，upgrade --dry-run 必须可
// 完成（blocked/3）且 rev53 计入 pending——Satisfied 在四列缺席时返回未满足
// 而不报错（计划期求值先于加法相，报错或 42703 会让 --dry-run 都过不了）。
package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/qualityscheduletieredinterval"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// prepareRev53N1ShapeFixture 在 EnsurePostgres 基础上回拨出 revision 52 时代
// 形状（删除四新列与五个具名 CHECK，只留 interval_minutes 旧列）。
func prepareRev53N1ShapeFixture(ctx context.Context, db *sql.DB) error {
	if _, err := schema.EnsurePostgres(ctx, db); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, constraint := range qualityscheduletieredinterval.TieredCheckConstraints() {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			`ALTER TABLE juhe_business.%s DROP CONSTRAINT IF EXISTS %s`,
			qualityscheduletieredinterval.SchedulesTable, constraint)); err != nil {
			return fmt.Errorf("卸载 %s 失败: %w", constraint, err)
		}
	}
	for _, column := range qualityscheduletieredinterval.TieredColumns() {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(
			`ALTER TABLE juhe_business.%s DROP COLUMN IF EXISTS %s`,
			qualityscheduletieredinterval.SchedulesTable, column)); err != nil {
			return fmt.Errorf("卸载列 %s 失败: %w", column, err)
		}
	}
	return tx.Commit()
}

func TestUpgradeDryRunToleratesRev53N1Shape(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t, prepareRev53N1ShapeFixture)
	const testSecret = "rev53-n1-dry-run-secret"

	opts := upgradepipeline.Options{
		PrimaryDSN: td.DSN,
		Secret:     testSecret,
		DryRun:     true,
		AppVersion: "rev53-n1-dry-run",
	}
	out := upgradepipeline.Run(context.Background(), opts, upgradeSteps(td.DSN, testSecret))
	if out.ExitCode != upgradepipeline.ExitNeedsHuman || out.Report == nil || out.Report.Result != upgradepipeline.ResultBlocked {
		t.Fatalf("N-1 形状 dry-run 应 blocked/3，got code=%d result=%v stderr=%s",
			out.ExitCode, reportResult(out.Report), out.Stderr)
	}
	// Satisfied 必须短路在列探测，不得出现 42703（未定义列）。
	if strings.Contains(out.Stderr, "42703") {
		t.Fatalf("N-1 形状 dry-run 出现 42703（Satisfied 未容忍列缺席）:\n%s", out.Stderr)
	}
	rev53Pending := false
	for _, item := range out.Report.Plan.Pending {
		if item.StepID == qualityscheduletieredinterval.StepID53 {
			rev53Pending = true
		}
	}
	if !rev53Pending {
		t.Fatal("N-1 形状 dry-run 的 pending 应包含 rev53 两档间隔步骤")
	}
}
