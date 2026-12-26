package logreads

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiskQuotaHotRotationDuringSearch(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 12, 25, 9, 30, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	older := filepath.Join(dir, "audit-hot-2026122509.ndjson")
	newer := filepath.Join(dir, "audit-hot-2026122510.ndjson")
	line := `{"auditLogId":"keep","createdAt":"2026-12-25T10:10:00Z","text":"needle"}` + "\n"
	for _, path := range []string{older, newer} {
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths, _, err := listAuditHotBuckets(dir, start.UnixMilli(), end.UnixMilli())
	if err != nil || len(paths) != 2 {
		t.Fatalf("预期两个小时桶，路径=%v 错误=%v", paths, err)
	}
	if err := os.Remove(older); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]int64)
	scanned, truncated, err := scanListedAuditHotBuckets(context.Background(), paths, []string{"needle"}, start.UnixMilli(), end.UnixMilli(), seen)
	if err != nil || scanned != 1 || truncated || len(seen) != 1 || seen["keep"] == 0 {
		t.Fatalf("轮换后仍应命中存留桶，扫描=%d 截断=%v 结果=%v 错误=%v", scanned, truncated, seen, err)
	}
	if _, _, err := scanListedAuditHotBuckets(context.Background(), []string{dir}, nil, 0, 1, seen); err == nil {
		t.Fatal("目录读取错误不得当作正常轮换")
	}
}
