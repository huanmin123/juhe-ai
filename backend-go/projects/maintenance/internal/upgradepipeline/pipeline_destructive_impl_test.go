package upgradepipeline

// 已执行完成的破坏性步骤提升 ImplVersion 后的重求值（§7.4，2026-12-05 账本
// 守卫修正）。账本 destructive 列同时承担运行中断标记（MarkApplied /
// ClearCompletedDestructiveMarkers 把 applied 行清成 false），写侧一致性守卫
// 不得比较该列；定义一致性由 checksum（含 destructive）+ step_id/title/target
// 守卫承担。

import (
	"context"
	"strings"
	"testing"
)

func TestRunReevaluatesAppliedDestructiveStepOnImplBump(t *testing.T) {
	t.Run("Satisfied 真走 adopt", func(t *testing.T) {
		handle := openUptodateTestDB(t)
		applied := 0
		step := func(impl int, satisfied bool) Step {
			return Step{
				Revision: 21, ID: "destructive-impl-adopt-probe", Title: "破坏性 impl 漂移探针",
				Target: TargetPrimary, ImplVersion: impl, Destructive: true,
				Satisfied: func(ctx context.Context, env Env) (bool, error) { return satisfied, nil },
				Apply: func(ctx context.Context, env Env) (Detail, error) {
					applied++
					return Detail{}, nil
				},
				Verify: func(ctx context.Context, env Env) error { return nil },
			}
		}
		assertLedger := func(wantImpl int) {
			t.Helper()
			var status string
			var destructive bool
			var impl int
			if err := handle.DB.QueryRow(`SELECT status, destructive, impl_version
				FROM juhe_business.schema_migrations WHERE revision = 21`).Scan(&status, &destructive, &impl); err != nil {
				t.Fatalf("读账本: %v", err)
			}
			if status != "applied" || destructive || impl != wantImpl {
				t.Fatalf("账本 = (status=%s destructive=%v impl_version=%d), want (applied false %d)（applied=%d）",
					status, destructive, impl, wantImpl, applied)
			}
		}

		// Run1：Satisfied 假 → Apply 执行，账本 applied / destructive=false / impl=1。
		out := Run(context.Background(), uptodateRunOptions(handle.DSN), []Step{step(1, false)})
		if out.ExitCode != ExitOK || out.Report == nil || out.Report.Result != ResultUpgraded {
			t.Fatalf("Run1 exit=%d result=%v stderr=%s, want upgraded", out.ExitCode, out.Report, out.Stderr)
		}
		if applied != 1 {
			t.Fatalf("Run1 Apply 次数 = %d, want 1", applied)
		}
		assertLedger(1)

		// Run2：ImplVersion 提到 2、Satisfied 真 → 按 §7.4 adopt 并更新 impl_version，
		// 不执行 Apply（守卫修正前此处报「拒绝覆盖写 adopted 行」）。
		out = Run(context.Background(), uptodateRunOptions(handle.DSN), []Step{step(2, true)})
		if out.ExitCode != ExitOK || out.Report == nil || out.Report.Result != ResultUpToDate {
			t.Fatalf("Run2 exit=%d result=%v stderr=%s, want up-to-date", out.ExitCode, out.Report, out.Stderr)
		}
		if applied != 1 {
			t.Fatalf("adopt 路径不应执行 Apply, got %d", applied)
		}
		if len(out.Report.Executed) != 1 || out.Report.Executed[0].Revision != 21 || out.Report.Executed[0].Status != "adopted" {
			t.Fatalf("Run2 Executed = %+v, want [{21 adopted}]", out.Report.Executed)
		}
		assertLedger(2)

		// Run3：篡改 title → 读取侧 checksum 闭环仍 blocked（移除 destructive 守卫
		// 子句不削弱定义防篡改）。
		tampered := step(2, true)
		tampered.Title = "被篡改的标题"
		out = Run(context.Background(), uptodateRunOptions(handle.DSN), []Step{tampered})
		if out.ExitCode != ExitNeedsHuman || !strings.Contains(out.Stderr, "账本 checksum 不一致") {
			t.Fatalf("篡改 title 后 exit=%d stderr=%s, want blocked（exit 3）", out.ExitCode, out.Stderr)
		}
	})

	t.Run("Satisfied 假重跑 Apply", func(t *testing.T) {
		handle := openUptodateTestDB(t)
		applied := 0
		step := func(impl int) Step {
			return Step{
				Revision: 21, ID: "destructive-impl-rerun-probe", Title: "破坏性 impl 重跑探针",
				Target: TargetPrimary, ImplVersion: impl, Destructive: true,
				Satisfied: func(ctx context.Context, env Env) (bool, error) { return false, nil },
				Apply: func(ctx context.Context, env Env) (Detail, error) {
					applied++
					return Detail{}, nil
				},
				Verify: func(ctx context.Context, env Env) error { return nil },
			}
		}

		out := Run(context.Background(), uptodateRunOptions(handle.DSN), []Step{step(1)})
		if out.ExitCode != ExitOK || out.Report == nil || out.Report.Result != ResultUpgraded {
			t.Fatalf("Run1 exit=%d result=%v stderr=%s, want upgraded", out.ExitCode, out.Report, out.Stderr)
		}

		// ImplVersion 提到 2、Satisfied 仍假 → MarkRunning 覆盖 applied 行（守卫修正
		// 前在这里报「拒绝覆盖写 running 行」）→ 重跑幂等 Apply → 账本 impl=2。
		out = Run(context.Background(), uptodateRunOptions(handle.DSN), []Step{step(2)})
		if out.ExitCode != ExitOK || out.Report == nil || out.Report.Result != ResultUpgraded {
			t.Fatalf("Run2 exit=%d result=%v stderr=%s, want upgraded", out.ExitCode, out.Report, out.Stderr)
		}
		if applied != 2 {
			t.Fatalf("Run2 后 Apply 次数 = %d, want 2（重求值应重跑）", applied)
		}
		var status string
		var destructive bool
		var impl int
		if err := handle.DB.QueryRow(`SELECT status, destructive, impl_version
			FROM juhe_business.schema_migrations WHERE revision = 21`).Scan(&status, &destructive, &impl); err != nil {
			t.Fatalf("读账本: %v", err)
		}
		if status != "applied" || destructive || impl != 2 {
			t.Fatalf("Run2 账本 = (status=%s destructive=%v impl_version=%d), want (applied false 2)", status, destructive, impl)
		}
	})
}
