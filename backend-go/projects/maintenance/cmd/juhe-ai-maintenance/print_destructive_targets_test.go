package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/directproxymigration"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/poolhealthretirement"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// print-destructive-targets 的输出是 deploy.sh 定向备份（2026-12-07 备份策略）
// 的机器契约：远端 `bash -c '<单引号包裹>'` 内逐行 `read -r S T C` 解析，
// 因此每行必须是空格分隔二/三元组、不得出现引号或制表符。本测试把该形态
// 钉死；行数与具体目标随 schema 破坏性语句走，由 pg_schema_phases_test 钉值。
func TestPrintDestructiveTargetsOutput(t *testing.T) {
	var code int
	stdout, stderr := bdCaptureOutput(t, func() {
		code = runPrintDestructiveTargetsCommand(nil)
	})
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if stderr != "" {
		t.Fatalf("只读命令不得写 stderr: %q", stderr)
	}
	targets := allDestructiveTargets()
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if stdout == "" {
		lines = nil
	}
	if len(lines) != len(targets) {
		t.Fatalf("输出行数 = %d, want %d（与 allDestructiveTargets 一一对应）", len(lines), len(targets))
	}
	lineRe := regexp.MustCompile(`^[A-Za-z0-9_]+ [A-Za-z0-9_]+( [A-Za-z0-9_]+)?$`)
	seen := map[string]bool{}
	for i, line := range lines {
		if !lineRe.MatchString(line) {
			t.Fatalf("第 %d 行 %q 违反空格分隔三元组契约（deploy.sh read -r S T C 解析依赖）", i+1, line)
		}
		if strings.ContainsAny(line, "\"'\t") {
			t.Fatalf("第 %d 行含引号或制表符，破坏远端单引号包裹命令串: %q", i+1, line)
		}
		seen[line] = true
	}
	for _, target := range targets {
		want := target.Schema + " " + target.Table
		if target.Column != "" {
			want += " " + target.Column
		}
		if !seen[want] {
			t.Fatalf("目标 %+v 未出现在输出中（want 行 %q）", target, want)
		}
	}
}

// 当前破坏性目标抽查：revision 44 退役的两张旧范围窗口表必须可被发布流程
// 取到（2026-12-07 生产窗口后表已 DROP，定向备份会经 to_regclass 过滤为零
// 目标零备份——本测试钉的是二进制披露能力，不是库内状态）。
func TestPrintDestructiveTargetsIncludesRevision44Tables(t *testing.T) {
	stdout, _ := bdCaptureOutput(t, func() {
		if code := runPrintDestructiveTargetsCommand(nil); code != 0 {
			t.Fatalf("exit = %d, want 0", code)
		}
	})
	for _, table := range []string{"usage_scope_range_windows", "usage_range_window_requests"} {
		if !strings.Contains(stdout, "juhe_stats "+table+"\n") {
			t.Fatalf("revision 44 退役表 %s 未出现在输出中:\n%s", table, stdout)
		}
	}
}

// 步骤型 DROP 披露：revision 45 的 accounts.vendor_code 不在 ensure 清单里，
// 由 Step.DestructiveTargets 声明登记，print 必须合并输出（2026-12-08
// 扩展的目标；否则发布窗定向备份枚举不到该目标而零备份放行）。
func TestPrintDestructiveTargetsIncludesRevision45VendorCode(t *testing.T) {
	stdout, _ := bdCaptureOutput(t, func() {
		if code := runPrintDestructiveTargetsCommand(nil); code != 0 {
			t.Fatalf("exit = %d, want 0", code)
		}
	})
	if !strings.Contains(stdout, "juhe_business accounts vendor_code\n") {
		t.Fatalf("revision 45 步骤目标 accounts.vendor_code 未出现在输出中:\n%s", stdout)
	}
}

// 步骤型 DROP 披露：revision 51 的逐列目标由 directproxymigration 包导出，
// 步骤注册动态引用该导出值，print 必须合并输出（动态构造期望行，不硬编码
// 列名；rev50 数据迁移无 DROP 目标）。
func TestPrintDestructiveTargetsIncludesRevision51Targets(t *testing.T) {
	stdout, _ := bdCaptureOutput(t, func() {
		if code := runPrintDestructiveTargetsCommand(nil); code != 0 {
			t.Fatalf("exit = %d, want 0", code)
		}
	})
	if len(directproxymigration.DestructiveTargets) == 0 {
		t.Fatal("directproxymigration.DestructiveTargets 不得为空（rev51 应声明直连绑定列目标）")
	}
	for _, target := range directproxymigration.DestructiveTargets {
		want := target.Schema + " " + target.Table + " " + target.Column + "\n"
		if !strings.Contains(stdout, want) {
			t.Fatalf("revision 51 步骤目标 %s 未出现在输出中:\n%s", strings.TrimSpace(want), stdout)
		}
	}
}

// 步骤型 DROP 披露：revision 52 的逐列目标由 poolhealthretirement 包导出
//（proxy_profiles 三条池健康投影列），步骤注册动态引用该导出值，print 必须
// 合并输出（否则发布窗定向备份枚举不到池健康列而零备份放行）。
func TestPrintDestructiveTargetsIncludesRevision52Targets(t *testing.T) {
	stdout, _ := bdCaptureOutput(t, func() {
		if code := runPrintDestructiveTargetsCommand(nil); code != 0 {
			t.Fatalf("exit = %d, want 0", code)
		}
	})
	if len(poolhealthretirement.DestructiveTargets) != 3 {
		t.Fatalf("poolhealthretirement.DestructiveTargets 数 = %d, want 3", len(poolhealthretirement.DestructiveTargets))
	}
	for _, target := range poolhealthretirement.DestructiveTargets {
		want := target.Schema + " " + target.Table + " " + target.Column + "\n"
		if !strings.Contains(stdout, want) {
			t.Fatalf("revision 52 步骤目标 %s 未出现在输出中:\n%s", strings.TrimSpace(want), stdout)
		}
	}
}

// 合并去重与稳定序：ensure 清单目标在前、步骤声明目标追加在后，重复目标只
// 输出一次（deploy.sh 按行累积 -t，重复会白备份）。
func TestAllDestructiveTargetsMergedDeduped(t *testing.T) {
	base := schema.DestructiveTargets()
	merged := allDestructiveTargets()
	if len(merged) < len(base) {
		t.Fatalf("合并目标数 %d 少于 ensure 清单 %d", len(merged), len(base))
	}
	seen := map[string]bool{}
	for i, target := range merged {
		key := target.Schema + "\x00" + target.Table + "\x00" + target.Column
		if seen[key] {
			t.Fatalf("合并目标重复: %+v（位置 %d）", target, i)
		}
		seen[key] = true
		if i < len(base) && destructiveTargetKey(base[i]) != key {
			t.Fatalf("合并序第 %d 项 %+v 与 ensure 清单 %+v 不一致（清单须在前）", i, target, base[i])
		}
	}
}

// 步骤声明目标必须都是真实存在的步骤（防登记在未注册步骤上导致永不披露）。
func TestStepDestructiveTargetsBelongToRegisteredSteps(t *testing.T) {
	ids := map[string]bool{}
	for _, step := range upgradeSteps("", "") {
		ids[step.ID] = true
	}
	declared := 0
	for _, step := range upgradeSteps("", "") {
		if !step.Destructive || len(step.DestructiveTargets) == 0 {
			continue
		}
		declared++
		if !ids[step.ID] {
			t.Fatalf("步骤 %s 声明了销毁目标但不在注册表", step.ID)
		}
	}
	if declared == 0 {
		t.Fatal("没有任何破坏性步骤声明 DestructiveTargets（rev45 应至少 1 个）")
	}
}

func TestPrintDestructiveTargetsUsageErrors(t *testing.T) {
	for name, argv := range map[string][]string{
		"未知flag":  {"--nope"},
		"位置参数":    {"juhe_stats.usage_scope_range_windows"},
		"未知flag2": {"--dry-run"},
	} {
		var code int
		stdout, stderr := bdCaptureOutput(t, func() {
			code = runPrintDestructiveTargetsCommand(argv)
		})
		if code != 2 {
			t.Fatalf("%s: exit = %d, want 2", name, code)
		}
		if stdout != "" {
			t.Fatalf("%s: 用法错误不得写 stdout: %q", name, stdout)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Fatalf("%s: 用法错误必须在 stderr 说明原因", name)
		}
	}
}

// --dsn 存在性过滤的失败语义：连接/探测失败必须非零退出（deploy.sh 据此中止
// 发布）且不得输出任何目标行——「查询失败」绝不能伪装成「零目标」跳过备份。
func TestPrintDestructiveTargetsDSNProbeFailure(t *testing.T) {
	var code int
	stdout, stderr := bdCaptureOutput(t, func() {
		code = runPrintDestructiveTargetsCommand([]string{"--dsn", "postgres://127.0.0.1:1/no-such-db?connect_timeout=1"})
	})
	if code == 0 {
		t.Fatal("DSN 探测失败应非零退出")
	}
	if stdout != "" {
		t.Fatalf("探测失败不得输出目标行: %q", stdout)
	}
	if strings.TrimSpace(stderr) == "" {
		t.Fatal("探测失败必须在 stderr 说明原因")
	}
}

// TestPrintDestructiveTargetsDispatch 证明 main 子命令分发接住 argv[0]。
func TestPrintDestructiveTargetsDispatch(t *testing.T) {
	var code int
	stdout, _ := bdCaptureOutput(t, func() {
		code = runMaintenance([]string{"print-destructive-targets"})
	})
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(stdout, "juhe_stats ") {
		t.Fatalf("分发路径输出缺破坏性目标行: %q", stdout)
	}
}
