// 真库集成测试（P1 完成判定证据，升级兼容与迁移账本设计 §17/§18）：在
// pgtestkit 隔离空库上走完整 upgrade 路径——dry-run 预演 → 确认门禁 → 全量
// 升级 → 重跑短路。外部依赖授权门由 pgtestkit 承担（未授权 SKIP）。
package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/upgradepipeline"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestUpgradeFreshDatabasePipeline(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	td := pgtestkit.NewTestDatabase(t)
	// 防跨用例污染：upgradeSteps 的 upgradeTargets 会把缺失的 J3a/J3b/balance
	// 连接串写回进程环境（生产语义：缺省回落 primary）。临时库在本用例结束时
	// 被删除，泄漏的 DSN 会让同包后续用例（如 TestW1J2BootstrapMutualExclusion
	// 的互斥负臂）拿到已删除库、在互斥门之前就以运行时失败 exit 1 收场。
	// t.Setenv 显式占位并在用例结束自动还原。
	const testSecret = "upgrade-integration-secret"

	newOpts := func(dryRun, stopWrite, backup bool) upgradepipeline.Options {
		return upgradepipeline.Options{
			PrimaryDSN:         td.DSN,
			Secret:             testSecret,
			DryRun:             dryRun,
			StopWriteConfirmed: stopWrite,
			BackupConfirmed:    backup,
			StepTimeout:        4 * time.Minute,
			AppVersion:         "dev-integration-test",
		}
	}
	steps := func() []upgradepipeline.Step {
		return upgradeSteps(td.DSN, testSecret)
	}

	// 1) 空库 dry-run：blocked/3，pending 应为 22 步（注册表 34 步）。干跑在
	// bootstrap 之前求值，只有不依赖业务表存在的谓词在空库即为真，共 12 步
	// fresh-adopt：rev6 merge 空库无行、rev10 studio 无遗留、rev11 退役监控
	// 表不存在、rev12 无系统账户即满足、rev13 空库无 active+schedulable=0
	// 行、rev20 空库无映射行且 juhe_codex_context schema 不存在、rev22 空库
	// 无分组、rev23 四表不存在、rev25 空库无 Key 且无旧键、rev28 退役治理
	// 表缺席短路、rev30 空库无五域声明、rev41 空库 accounts 表缺席视为已
	// 满足。其余 20 步 pending：rev1/2/3（三
	// target 预置，空库结构缺席）、rev4/29（能力域记录缺席与 ruleVersion 待
	// 升级）、rev5（调度偏好记录缺席）、rev8（Base URL 核验空库失败）、
	// rev9（backfill_progress 缺席）、rev31/33（授权治理谓词要求目标
	// CHECK/列已存在）、rev32（空库唯一索引缺席，结构由 EnsurePostgres/
	// Apply 补齐）、rev37/38（连接器与 account_type 目标形状需 bootstrap 后
	// 才成立）、rev39（bootstrap 保留 accounts 四列，需 DROP COLUMN 收敛到
	// 终态）、rev40（bootstrap 前 accounts 表缺席，protocol_face 列/约束
	// 待加法相建表后满足）。执行期 bootstrap 建出 rev38 形状后，
	// rev31/32/33/37/38 转为 satisfied 并补写 adopted 记账，rev40 由建表内联
	// 列/约束满足同样 adopt；rev41 由建表 NOT NULL 列与九值约束满足 adopt；
	// rev42 为 generic vendor 种子，空库建表后由种子/步骤补种，dry-run 阶段
	// 尚未执行种子，计为 pending；rev45 为账户 vendor 列退役（PLAN-20261208T025611Z），
	// accounts 表 bootstrap 前缺席，计为 pending；rev49 为模型检测单档与超时
	// 开关 8 列退役（设计 §5.2），目标表 bootstrap 前缺席按未满足处理（rev45
	// 同款），计为 pending；rev50/51 为代理池关系反转批的数据迁移与直连绑定
	// 退役（2026-12-18 用户裁决），accounts 表 bootstrap 前缺席按未满足处理，
	// 计为 pending；rev52 为独立池健康探测退役（2026-12-19 用户裁决），
	// proxy_profiles 表 bootstrap 前缺席按未满足处理，计为 pending；rev53 为
	// 定时检查两档间隔与连续不达标处罚（PLAN-20261222T100413130Z），计划表
	// bootstrap 前缺席按未满足处理（Satisfied 容忍列缺席不报错），计为
	// pending。执行期建表内联四列与五个 CHECK 后 rev53 转为 satisfied 同样
	// adopt。revision 7 chat-account-only-binding 已
	// 随 AI 问答退役删除，revision 序列 6 后直接 8；43/44/46..48 为空号不入账本。
	out := upgradepipeline.Run(context.Background(), newOpts(true, false, false), steps())
	if out.ExitCode != upgradepipeline.ExitNeedsHuman || out.Report == nil || out.Report.Result != upgradepipeline.ResultBlocked {
		t.Fatalf("dry-run 应 blocked/3，got code=%d result=%v", out.ExitCode, reportResult(out.Report))
	}
	if len(out.Report.Plan.Pending) != 22 {
		pendingIDs := make([]string, 0, len(out.Report.Plan.Pending))
		for _, step := range out.Report.Plan.Pending {
			pendingIDs = append(pendingIDs, step.StepID)
		}
		t.Fatalf("空库 pending 步骤数 = %d, want 22（34 步中 12 步空库即 satisfied；含 rev31/33 授权治理、rev37/38 形状收敛、rev39 账户类型维度退役、rev40 协议面锁定、rev42 通用中转种子、rev45 账户 vendor 列退役、rev49 模型检测 8 列退役、rev50/51 代理池关系反转批、rev52 独立池健康探测退役与 rev53 两档间隔批）：%v", len(out.Report.Plan.Pending), pendingIDs)
	}

	// 2) 缺确认：exit 2。
	out = upgradepipeline.Run(context.Background(), newOpts(false, false, false), steps())
	if out.ExitCode != upgradepipeline.ExitUsage {
		t.Fatalf("缺确认应 exit 2，got %d（stderr: %s）", out.ExitCode, out.Stderr)
	}

	// 3) 完整升级：exit 0 / upgraded / postflight OK。
	out = upgradepipeline.Run(context.Background(), newOpts(false, true, true), steps())
	if out.ExitCode != upgradepipeline.ExitOK {
		payload, _ := json.Marshal(out.Report)
		t.Fatalf("fresh 全量升级应 exit 0，got %d（stderr: %s；report: %s）", out.ExitCode, out.Stderr, payload)
	}
	if out.Report == nil || out.Report.Result != upgradepipeline.ResultUpgraded || !out.Report.Postflight.OK {
		payload, _ := json.Marshal(out.Report)
		t.Fatalf("升级报告不符: result=%v postflight=%v report=%s",
			reportResult(out.Report), reportPostflightOK(out.Report), payload)
	}

	// 4) 账本：34 行全 applied（rev7 chat-account-only-binding 已随退役删除，
	// 注册表 34 步，含 rev22 高并发分组退役、rev23 usage shard 目录退役、
	// rev25 单 IP 并发限制迁移、rev28..33 授权治理批、rev39 账户类型维度
	// 退役、rev40 协议面锁定、rev41 账户协议单选、rev49 模型检测 8 列退役、
	// rev50/51 代理池关系反转批、rev52 独立池健康探测退役与 rev53 两档间隔批；
	// fresh-adopt 步骤由管线
	// 补写 adopted 记账行，状态同为 applied）；schema_state 完成态 revision =
	// SchemaRevision、min_readable = SchemaRevision（T254：中途投影只在非破坏
	// 步骤后推进/破坏性步骤前抬升，完成态仍由 postflight 后全量写）。
	db := td.DB
	var applied int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM juhe_business.schema_migrations WHERE status = 'applied'`).Scan(&applied); err != nil {
		t.Fatalf("读账本失败: %v", err)
	}
	if applied != 34 {
		t.Fatalf("applied 行数 = %d, want 34", applied)
	}
	var stateRevision, stateMinReadable int64
	if err := db.QueryRowContext(context.Background(),
		`SELECT schema_revision, min_readable_binary_revision
		 FROM juhe_business.schema_state WHERE id = 1`).Scan(&stateRevision, &stateMinReadable); err != nil {
		t.Fatalf("读 schema_state 失败: %v", err)
	}
	if stateRevision != contracts.SchemaRevision {
		t.Fatalf("schema_state.revision = %d, want %d", stateRevision, contracts.SchemaRevision)
	}
	if stateMinReadable != contracts.SchemaRevision {
		t.Fatalf("schema_state.min_readable_binary_revision = %d, want %d", stateMinReadable, contracts.SchemaRevision)
	}

	// 5) 重跑短路：up-to-date/0，账本零新增。
	out = upgradepipeline.Run(context.Background(), newOpts(false, false, false), steps())
	if out.ExitCode != upgradepipeline.ExitOK || out.Report.Result != upgradepipeline.ResultUpToDate {
		t.Fatalf("重跑应 up-to-date/0，got code=%d result=%v（stderr: %s）",
			out.ExitCode, reportResult(out.Report), out.Stderr)
	}
	if len(out.Report.Plan.Pending) != 0 {
		t.Fatalf("up-to-date 后 pending 应为空，got %d", len(out.Report.Plan.Pending))
	}
}

func reportResult(report *upgradepipeline.Report) string {
	if report == nil {
		return "<nil report>"
	}
	return report.Result
}

func reportPostflightOK(report *upgradepipeline.Report) bool {
	if report == nil || report.Postflight == nil {
		return false
	}
	return report.Postflight.OK
}
