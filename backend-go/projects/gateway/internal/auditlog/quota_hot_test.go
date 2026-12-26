package auditlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiskQuotaHotEncodedBatch(t *testing.T) {
	start := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	var lines []hotSearchLine
	var expected [][]byte
	var size int64
	for i, text := range []string{"<script>&\n\t\"中文\u2028", strings.Repeat("x", 300)} {
		line := hotSearchLine{AuditLogID: "id", CreatedAt: start.Add(time.Duration(i) * time.Hour).Format(time.RFC3339Nano), Text: text}
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
		expected = append(expected, append(data, '\n'))
		size += int64(len(data) + 1)
	}
	for _, test := range []struct {
		name  string
		limit int64
	}{
		{"只差一字节也不写半批", size - 1},
		{"含转义和换行恰好达限", size},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := &sqlStore{hotDir: t.TempDir(), blobDir: t.TempDir(), quota: newDiskQuota(test.limit)}
			batch := make(map[string][]hotSearchLine)
			for i, line := range lines {
				batch[filepath.Join(s.hotDir, hotSearchFileName(start.Add(time.Duration(i)*time.Hour)))] = []hotSearchLine{line}
			}
			n, err := s.appendHotSearchLines(batch)
			if test.limit < size {
				if !errors.Is(err, errDiskQuota) || n != 0 {
					t.Fatalf("超额批次应拒绝，追加=%d 错误=%v", n, err)
				}
				if entries, err := os.ReadDir(s.hotDir); err != nil || len(entries) != 0 {
					t.Fatalf("超额写入产生文件 %v，错误=%v", entries, err)
				}
				return
			}
			if err != nil || n != len(lines) {
				t.Fatalf("恰好达限未能完成，追加=%d 错误=%v", n, err)
			}
			for i, want := range expected {
				path := filepath.Join(s.hotDir, hotSearchFileName(start.Add(time.Duration(i)*time.Hour)))
				if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) {
					t.Fatalf("第 %d 桶与编码预期不符，大小=%d 错误=%v", i, len(data), err)
				}
			}
			// 另一次启动必须把已存在的小时桶算进去。
			s.quota = newDiskQuota(size)
			if n, err := s.appendHotSearchLines(batch); n != 0 || !errors.Is(err, errDiskQuota) {
				t.Fatalf("重启未识别已用空间，追加=%d 错误=%v", n, err)
			}
		})
	}
}

func TestDiskQuotaHotLeaseAndCleanup(t *testing.T) {
	store, s := openPostgresStore(t)
	ctx := context.Background()
	lease := acquireLease(t, store)
	in := fixture("quota-hot", LifecycleFinalized)
	when, err := time.Parse(time.RFC3339Nano, in.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.hotDir, hotSearchFileName(when))
	// 以第一份真实镜像的长度构造恰好容纳一次写入的配额。
	if n, err := store.AppendHotSearch(ctx, lease, []AuditLogInput{in}); err != nil || n != 1 {
		t.Fatalf("写入第一份镜像失败，行数=%d 错误=%v", n, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s.quota = newDiskQuota(info.Size())
	if n, err := store.AppendHotSearch(ctx, lease, []AuditLogInput{in}); n != 0 || !errors.Is(err, errDiskQuota) {
		t.Fatalf("达到上限后应拒绝新增，行数=%d 错误=%v", n, err)
	}
	if n, err := store.CleanupHotSearch(ctx, lease, when.Add(time.Hour), 1); err != nil || n != 1 {
		t.Fatalf("按时清理失败，桶数=%d 错误=%v", n, err)
	}
	if n, err := store.AppendHotSearch(ctx, lease, []AuditLogInput{in}); err != nil || n != 1 {
		t.Fatalf("删除后未归还文件额度，行数=%d 错误=%v", n, err)
	}
	if err := store.ReleaseOwnerLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if n, err := store.AppendHotSearch(ctx, lease, []AuditLogInput{in}); n != 0 || !errors.Is(err, ErrOwnerLeaseLost) {
		t.Fatalf("配额不足不应掩盖失租，行数=%d 错误=%v", n, err)
	}
	if after, err := os.Stat(path); err != nil || after.Size() != info.Size() {
		t.Fatalf("拒绝写入后镜像大小变化，状态=%v 错误=%v", after, err)
	}
}
