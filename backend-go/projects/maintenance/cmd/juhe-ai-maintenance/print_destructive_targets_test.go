package main

import (
	"regexp"
	"strings"
	"testing"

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
	targets := schema.DestructiveTargets()
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if stdout == "" {
		lines = nil
	}
	if len(lines) != len(targets) {
		t.Fatalf("输出行数 = %d, want %d（与 DestructiveTargets 一一对应）", len(lines), len(targets))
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
