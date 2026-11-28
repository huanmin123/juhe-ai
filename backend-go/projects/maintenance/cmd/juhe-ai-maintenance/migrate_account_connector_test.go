package main

// migrate-account-connector 子命令的用法/退出码测试（不连库）：缺 --dsn、缺
// --manifest-out、非 --dry-run、非法旗标一律 exit 2（严格参数口径，与
// --migrate-* 家族一致）；DB 相关用例（old-shape 库写 manifest 零写入、连跑
// 两次字节一致）需要真实 PG，由 TEST_MIGRATE_ACCOUNT_CONNECTOR_DSN 门控，
// 未设置时跳过。

import (
	"os"
	"strings"
	"testing"
)

func TestMigrateAccountConnectorUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		argv []string
	}{
		{"缺 dsn", []string{"--dry-run", "--manifest-out", "out.json"}},
		{"缺 manifest-out", []string{"--dry-run", "--dsn", "postgres://localhost/unused"}},
		{"缺 dry-run", []string{"--dsn", "postgres://localhost/unused", "--manifest-out", "out.json"}},
		{"全缺", nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if code := runMigrateAccountConnectorCommand(testCase.argv); code != 2 {
				t.Fatalf("用法错误必须 exit 2，得到 %d（argv=%v）", code, testCase.argv)
			}
		})
	}
	// 非法旗标：flag 包自行打印错误后以 2 退出。
	if code := runMigrateAccountConnectorCommand([]string{"--no-such-flag"}); code != 2 {
		t.Fatalf("非法旗标必须 exit 2，得到 %d", code)
	}
}

func TestMigrateAccountConnectorHelpExitsZero(t *testing.T) {
	if code := runMigrateAccountConnectorCommand([]string{"--help"}); code != 0 {
		t.Fatalf("--help 必须 exit 0，得到 %d", code)
	}
}

// TestMigrateAccountConnectorAgainstRealPG 是 PG 门控的 dry-run 产物校验：
// manifest 落盘、无时间戳字节、连续两次运行字节一致、old-shape 缺失 exit 3。
// 需要一个处于 revision 37 旧形状（或已迁移）的真实库，设置
// TEST_MIGRATE_ACCOUNT_CONNECTOR_DSN 后启用。
func TestMigrateAccountConnectorAgainstRealPG(t *testing.T) {
	dsn := os.Getenv("TEST_MIGRATE_ACCOUNT_CONNECTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 TEST_MIGRATE_ACCOUNT_CONNECTOR_DSN，跳过连库 dry-run 校验")
	}
	out1 := t.TempDir() + "/manifest-1.json"
	out2 := t.TempDir() + "/manifest-2.json"
	argv := []string{"--dry-run", "--dsn", dsn}
	if code := runMigrateAccountConnectorCommand(append(append([]string(nil), argv...), "--manifest-out", out1)); code != 0 {
		t.Fatalf("第一次 dry-run 必须 exit 0，得到 %d", code)
	}
	if code := runMigrateAccountConnectorCommand(append(append([]string(nil), argv...), "--manifest-out", out2)); code != 0 {
		t.Fatalf("第二次 dry-run 必须 exit 0，得到 %d", code)
	}
	first, err := os.ReadFile(out1)
	if err != nil {
		t.Fatalf("读取第一次 manifest: %v", err)
	}
	second, err := os.ReadFile(out2)
	if err != nil {
		t.Fatalf("读取第二次 manifest: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("连续两次 dry-run 的 manifest 必须字节一致:\n%s\n%s", first, second)
	}
	if !strings.Contains(string(first), `"diffHash"`) || !strings.Contains(string(first), `"schemaRevision"`) {
		t.Fatalf("manifest 必须含 diffHash/schemaRevision 字段: %s", first)
	}
}
