// T254（升级兼容与迁移账本设计 §9.4/§9.4.1）中途投影推进集成测试
// （pgtestkit 隔离库，真实 PG）：
//   - 非破坏步骤 adopt/applied 成功后 schema_state.schema_revision 推进；
//   - Apply/Verify/Preflight 失败后投影停在账本 applied 最高值；
//   - 破坏性步骤失败后投影停在破坏前 revision，且 min_readable 已抬到
//     contracts.SchemaRevision；
//   - 破坏性步骤 adopt 同样先抬 min_readable、不推进到该 revision；
//   - 启动 fast-forward 到账本 applied 最高值，但不跨越未完成破坏性步骤；
//   - expand 相的非破坏步骤同样不得把投影推过未完成的破坏性步骤。
//
// 测试步骤 revision 取 21-24（< contracts.SchemaRevision），基线投影预置为
// 20；注册表与账本 checksum 同源自造步骤，避免与真实注册表冲突。
package upgradepipeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const midrunTestSecret = "midrun-projection-test-secret"

// openMidrunProjectionDB 建隔离库（fresh DDL + 账本两表）并把投影预置到
// revision/minReadable 起点（模拟上一发布完成态）。
func openMidrunProjectionDB(t *testing.T, revision, minReadable int64) *pgtestkit.TestDatabase {
	t.Helper()
	handle := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		if _, err := schema.EnsurePostgres(ctx, db); err != nil {
			return err
		}
		return EnsureLedger(ctx, db)
	})
	if err := WriteSchemaState(context.Background(), handle.DB, revision, minReadable, true,
		"sha256:midrun-baseline", "midrun-baseline", time.Now().UTC()); err != nil {
		t.Fatalf("预置 schema_state 失败: %v", err)
	}
	return handle
}

func midrunRunOptions(dsn string) Options {
	return Options{
		PrimaryDSN:         dsn,
		Secret:             midrunTestSecret,
		StopWriteConfirmed: true,
		BackupConfirmed:    true,
		Phase:              PhaseAll,
		StepTimeout:        30 * time.Second,
		AppVersion:         "midrun-projection-test",
	}
}

// midrunProbeStep 构造非破坏探针步骤（Satisfied 恒 false，Verify 恒通过）。
func midrunProbeStep(revision int64, id string, apply func(context.Context, Env) (Detail, error)) Step {
	return Step{
		Revision: revision, ID: id, Title: id, Target: TargetPrimary, ImplVersion: 1,
		Satisfied: func(context.Context, Env) (bool, error) { return false, nil },
		Apply:     apply,
		Verify:    func(context.Context, Env) error { return nil },
	}
}

// midrunSeedAppliedRow 预置账本 applied 行（模拟上一次运行已完成该步骤）。
func midrunSeedAppliedRow(t *testing.T, db *sql.DB, step Step) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), `
INSERT INTO juhe_business.schema_migrations
  (revision, step_id, title, target, destructive, status, checksum, impl_version, adopted, started_at, applied_at, app_version, phase)
VALUES ($1, $2, $3, $4, false, 'applied', $5, $6, false, $7, $7, 'previous-run', '')`,
		step.Revision, step.ID, step.Title, string(step.Target), step.Checksum(), step.ImplVersion,
		"2026-12-01T00:00:00.000Z"); err != nil {
		t.Fatalf("预置账本 applied 行失败（revision=%d）: %v", step.Revision, err)
	}
}

func midrunProjection(t *testing.T, db *sql.DB) (revision, minReadable int64) {
	t.Helper()
	if err := db.QueryRowContext(context.Background(),
		`SELECT schema_revision, min_readable_binary_revision FROM juhe_business.schema_state WHERE id = 1`).
		Scan(&revision, &minReadable); err != nil {
		t.Fatalf("读取 schema_state 投影失败: %v", err)
	}
	return revision, minReadable
}

func midrunResult(report *Report) string {
	if report == nil {
		return "<nil report>"
	}
	return report.Result
}

func expectMidrunProjection(t *testing.T, db *sql.DB, wantRevision int64, report *Report) {
	t.Helper()
	revision, _ := midrunProjection(t, db)
	if revision != wantRevision {
		t.Fatalf("schema_state.schema_revision = %d, want %d", revision, wantRevision)
	}
	if report != nil && report.Database.SchemaRevision != wantRevision {
		t.Fatalf("报告 database.schemaRevision = %d, want %d（失败路径必须重读投影）",
			report.Database.SchemaRevision, wantRevision)
	}
}

// 非破坏步骤成功即推进投影；后续 Apply 失败时投影停在账本 applied 最高值。
func TestMidrunProjectionTracksAppliedSteps(t *testing.T) {
	handle := openMidrunProjectionDB(t, 20, 20)

	step21 := midrunProbeStep(21, "midrun-21", func(context.Context, Env) (Detail, error) {
		revision, _ := midrunProjection(t, handle.DB)
		if revision != 20 {
			t.Fatalf("步骤 21 Apply 时投影 = %d, want 20（fast-forward 只到账本 applied 最高值）", revision)
		}
		return Detail{}, nil
	})
	step22 := midrunProbeStep(22, "midrun-22", func(context.Context, Env) (Detail, error) {
		revision, _ := midrunProjection(t, handle.DB)
		if revision != 21 {
			t.Fatalf("步骤 22 Apply 时投影 = %d, want 21（步骤 21 成功后推进）", revision)
		}
		return nil, errors.New("intentional apply failure")
	})

	out := Run(context.Background(), midrunRunOptions(handle.DSN), []Step{step21, step22})
	if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
		t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
	}
	expectMidrunProjection(t, handle.DB, 21, out.Report)
	revision, minReadable := midrunProjection(t, handle.DB)
	if revision != 21 {
		t.Fatalf("Apply 失败后投影 = %d, want 21（= 账本 applied 最高值）", revision)
	}
	if minReadable != 20 {
		t.Fatalf("非破坏步骤失败不应抬升 min_readable: got %d, want 20", minReadable)
	}
}

// Preflight/Verify 失败发生在 MarkApplied 之前：投影只到上一条 applied 行。
func TestMidrunProjectionHoldsAppliedMaxOnPreflightAndVerifyFailure(t *testing.T) {
	t.Run("Preflight", func(t *testing.T) {
		handle := openMidrunProjectionDB(t, 20, 20)
		step21 := midrunProbeStep(21, "midrun-preflight-21", func(context.Context, Env) (Detail, error) {
			return Detail{}, nil
		})
		step22 := midrunProbeStep(22, "midrun-preflight-22", func(context.Context, Env) (Detail, error) {
			t.Error("Preflight 失败不应执行 Apply")
			return Detail{}, nil
		})
		step22.Preflight = func(context.Context, Env) error {
			return errors.New("intentional preflight failure")
		}

		out := Run(context.Background(), midrunRunOptions(handle.DSN), []Step{step21, step22})
		if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
			t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
		}
		expectMidrunProjection(t, handle.DB, 21, out.Report)
	})

	t.Run("Verify", func(t *testing.T) {
		handle := openMidrunProjectionDB(t, 20, 20)
		step21 := midrunProbeStep(21, "midrun-verify-21", func(context.Context, Env) (Detail, error) {
			return Detail{}, nil
		})
		step22 := midrunProbeStep(22, "midrun-verify-22", func(context.Context, Env) (Detail, error) {
			return Detail{"probe": true}, nil
		})
		step22.Verify = func(context.Context, Env) error {
			return errors.New("intentional verify failure")
		}

		out := Run(context.Background(), midrunRunOptions(handle.DSN), []Step{step21, step22})
		if out.ExitCode != ExitNeedsHuman || out.Report == nil || out.Report.Result != ResultFailed {
			t.Fatalf("exit=%d result=%s stderr=%s, want failed/3", out.ExitCode, midrunResult(out.Report), out.Stderr)
		}
		expectMidrunProjection(t, handle.DB, 21, out.Report)

		var status string
		if err := handle.DB.QueryRow(`SELECT status FROM juhe_business.schema_migrations WHERE revision = 22`).Scan(&status); err != nil {
			t.Fatalf("读取 revision 22 账本行失败: %v", err)
		}
		if status != "running" {
			t.Fatalf("Verify 失败后 revision 22 账本 = %q, want running（不得 MarkApplied）", status)
		}
	})
}

// 破坏性步骤 Apply 失败：投影停在破坏前 revision，min_readable 已抬到本批
// SchemaRevision，且账本保留 running+destructive 中断标记。
func TestMidrunProjectionDestructiveFailureHoldsBeforeRevision(t *testing.T) {
	handle := openMidrunProjectionDB(t, 20, 20)

	step21 := midrunProbeStep(21, "midrun-destructive-21", func(context.Context, Env) (Detail, error) {
		return Detail{}, nil
	})
	step22 := midrunProbeStep(22, "midrun-destructive-22", func(context.Context, Env) (Detail, error) {
		return nil, errors.New("intentional destructive failure")
	})
	step22.Destructive = true

	out := Run(context.Background(), midrunRunOptions(handle.DSN), []Step{step21, step22})
	if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
		t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
	}

	revision, minReadable := midrunProjection(t, handle.DB)
	if revision != 21 {
		t.Fatalf("破坏性步骤失败后投影 = %d, want 21（停在破坏前，不得推进到 22）", revision)
	}
	if minReadable != int64(contracts.SchemaRevision) {
		t.Fatalf("破坏性步骤前 min_readable = %d, want %d", minReadable, contracts.SchemaRevision)
	}
	expectMidrunProjection(t, handle.DB, 21, out.Report)
	if want := fmt.Sprintf("%d..%d", contracts.SchemaRevision, contracts.SchemaRevision); out.Report.CompatibleBinaryRange != want {
		t.Fatalf("报告 compatibleBinaryRange = %q, want %q", out.Report.CompatibleBinaryRange, want)
	}

	var status string
	var destructive bool
	if err := handle.DB.QueryRow(
		`SELECT status, destructive FROM juhe_business.schema_migrations WHERE revision = 22`).
		Scan(&status, &destructive); err != nil {
		t.Fatalf("读取 revision 22 账本行失败: %v", err)
	}
	if status != "running" || !destructive {
		t.Fatalf("破坏性步骤失败后账本 = (%s, destructive=%v), want running/true（schemagate 中断信号）", status, destructive)
	}
}

// 破坏性步骤 adopt 同样确认破坏性形态：先抬 min_readable，且不把投影推进到
// 该 revision（运行内上限 = revision-1）。
func TestMidrunProjectionDestructiveAdoptRaisesMinReadable(t *testing.T) {
	handle := openMidrunProjectionDB(t, 20, 20)

	step21 := Step{
		Revision: 21, ID: "midrun-adopt-21", Title: "破坏性 adopt", Target: TargetPrimary,
		Destructive: true, ImplVersion: 1,
		Satisfied: func(context.Context, Env) (bool, error) { return true, nil },
		Apply: func(context.Context, Env) (Detail, error) {
			t.Error("Satisfied 恒真的破坏性步骤不应执行 Apply")
			return Detail{}, nil
		},
		Verify: func(context.Context, Env) error { return nil },
	}
	step22 := midrunProbeStep(22, "midrun-adopt-22", func(context.Context, Env) (Detail, error) {
		return nil, errors.New("intentional failure after adopt")
	})

	out := Run(context.Background(), midrunRunOptions(handle.DSN), []Step{step21, step22})
	if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
		t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
	}

	revision, minReadable := midrunProjection(t, handle.DB)
	if revision != 20 {
		t.Fatalf("破坏性 adopt 后投影 = %d, want 20（不得推进到 21）", revision)
	}
	if minReadable != int64(contracts.SchemaRevision) {
		t.Fatalf("破坏性 adopt 前 min_readable = %d, want %d", minReadable, contracts.SchemaRevision)
	}
	expectMidrunProjection(t, handle.DB, 20, out.Report)

	var status string
	var adopted bool
	if err := handle.DB.QueryRow(
		`SELECT status, adopted FROM juhe_business.schema_migrations WHERE revision = 21`).
		Scan(&status, &adopted); err != nil {
		t.Fatalf("读取 revision 21 账本行失败: %v", err)
	}
	if status != "applied" || !adopted {
		t.Fatalf("破坏性 adopt 账本 = (%s, adopted=%v), want applied/true", status, adopted)
	}
}

// fast-forward：确认门禁之后、步骤执行之前把投影推进到账本 applied 最高值。
func TestMidrunFastForwardAdvancesToAppliedMax(t *testing.T) {
	handle := openMidrunProjectionDB(t, 20, 20)

	step21 := midrunProbeStep(21, "midrun-ff-21", func(context.Context, Env) (Detail, error) {
		return Detail{}, nil
	})
	midrunSeedAppliedRow(t, handle.DB, step21)

	step22 := midrunProbeStep(22, "midrun-ff-22", func(context.Context, Env) (Detail, error) {
		t.Error("Preflight 失败不应执行 Apply")
		return Detail{}, nil
	})
	step22.Preflight = func(context.Context, Env) error {
		return errors.New("intentional preflight failure")
	}

	out := Run(context.Background(), midrunRunOptions(handle.DSN), []Step{step21, step22})
	if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
		t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
	}
	expectMidrunProjection(t, handle.DB, 21, out.Report)
}

// fast-forward 不得跨越未完成破坏性步骤：账本 applied 最高值 23，但破坏性
// revision 22 未完成时投影只能到 21。
func TestMidrunFastForwardDoesNotCrossPendingDestructiveStep(t *testing.T) {
	handle := openMidrunProjectionDB(t, 20, 20)

	step21 := midrunProbeStep(21, "midrun-cap-21", func(context.Context, Env) (Detail, error) {
		return Detail{}, nil
	})
	midrunSeedAppliedRow(t, handle.DB, step21)

	step22 := midrunProbeStep(22, "midrun-cap-22", func(context.Context, Env) (Detail, error) {
		return nil, errors.New("expand 不应执行破坏性步骤")
	})
	step22.Destructive = true

	step23 := midrunProbeStep(23, "midrun-cap-23", func(context.Context, Env) (Detail, error) {
		return Detail{}, nil
	})
	midrunSeedAppliedRow(t, handle.DB, step23)

	step24 := midrunProbeStep(24, "midrun-cap-24", func(context.Context, Env) (Detail, error) {
		t.Error("Preflight 失败不应执行 Apply")
		return Detail{}, nil
	})
	step24.Preflight = func(context.Context, Env) error {
		return errors.New("intentional preflight failure")
	}

	opts := midrunRunOptions(handle.DSN)
	opts.Phase = PhaseExpand
	out := Run(context.Background(), opts, []Step{step21, step22, step23, step24})
	if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
		t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
	}

	revision, minReadable := midrunProjection(t, handle.DB)
	if revision != 21 {
		t.Fatalf("fast-forward 后投影 = %d, want 21（破坏性 revision 22 未完成，不得越过）", revision)
	}
	if minReadable != 20 {
		t.Fatalf("expand 未执行破坏性步骤，min_readable = %d, want 20", minReadable)
	}
	expectMidrunProjection(t, handle.DB, 21, out.Report)
}

// expand 相的非破坏步骤同样不得把投影推过未完成的破坏性步骤：账本 applied
// 21，破坏性 rev 22 未执行，非破坏 rev 23 在 expand 执行成功后投影仍只能到
// 21；账本 stepMax(=23) > dbRevision 的中断信号必须保留。
func TestMidrunExpandDoesNotAdvancePastPendingDestructiveStep(t *testing.T) {
	handle := openMidrunProjectionDB(t, 20, 20)

	step21 := midrunProbeStep(21, "midrun-expand-21", func(context.Context, Env) (Detail, error) {
		return Detail{}, nil
	})
	midrunSeedAppliedRow(t, handle.DB, step21)

	step22 := midrunProbeStep(22, "midrun-expand-22", func(context.Context, Env) (Detail, error) {
		return nil, errors.New("expand 不应执行破坏性步骤")
	})
	step22.Destructive = true

	step23 := midrunProbeStep(23, "midrun-expand-23", func(context.Context, Env) (Detail, error) {
		revision, _ := midrunProjection(t, handle.DB)
		if revision != 21 {
			t.Fatalf("步骤 23 Apply 时投影 = %d, want 21（不得越过未完成破坏性 rev 22）", revision)
		}
		return Detail{}, nil
	})

	step24 := midrunProbeStep(24, "midrun-expand-24", func(context.Context, Env) (Detail, error) {
		t.Error("Preflight 失败不应执行 Apply")
		return Detail{}, nil
	})
	step24.Preflight = func(context.Context, Env) error {
		return errors.New("intentional preflight failure")
	}

	opts := midrunRunOptions(handle.DSN)
	opts.Phase = PhaseExpand
	out := Run(context.Background(), opts, []Step{step21, step22, step23, step24})
	if out.ExitCode != ExitRuntimeFailure || out.Report == nil || out.Report.Result != ResultFailed {
		t.Fatalf("exit=%d result=%s stderr=%s, want failed/1", out.ExitCode, midrunResult(out.Report), out.Stderr)
	}

	revision, minReadable := midrunProjection(t, handle.DB)
	if revision >= 22 {
		t.Fatalf("expand 执行非破坏 rev 23 后投影 = %d，不得推进到未完成破坏性 rev 22 或更高", revision)
	}
	var stepMax int64
	if err := handle.DB.QueryRowContext(context.Background(),
		`SELECT coalesce(max(revision), 0) FROM juhe_business.schema_migrations`).Scan(&stepMax); err != nil {
		t.Fatalf("读取账本最高 revision 失败: %v", err)
	}
	if stepMax <= revision {
		t.Fatalf("stepMax = %d <= dbRevision = %d，中断信号丢失", stepMax, revision)
	}
	if minReadable != 20 {
		t.Fatalf("expand 未执行破坏性步骤，min_readable = %d, want 20", minReadable)
	}
	expectMidrunProjection(t, handle.DB, 21, out.Report)
}
