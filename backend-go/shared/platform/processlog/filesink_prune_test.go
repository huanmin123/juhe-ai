package processlog

// 2026-11-09：运行日志不再由 jobs F1 清理，写侧必须在轮转后自清理本实例的
// rotated 文件；2026-12-16（T394）起 Retention 清理为目录级：按 mtime 删除
// 目录内全部过期 .log（跨实例、含历次实例遗留文件，本实例 current 文件除外），
// MaxFiles 仅约束本实例。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newPruneFixture 在 dir 内创建文件并固定 mtime，消除墙钟依赖。
func newPruneFixture(t *testing.T, dir, name string, mod time.Time) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFileSinkPrunesRotatedFilesOnStartup(t *testing.T) {
	dir := t.TempDir()
	base := "juhe-ai.gw1"
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	makeRotated := func(token string, mod time.Time) string {
		return newPruneFixture(t, dir, base+".20260101T000000Z."+token+".log", mod)
	}
	newest := makeRotated("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", now.Add(-time.Hour))
	older := makeRotated("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", now.Add(-2*time.Hour))
	expired := makeRotated("cccccccc-cccc-cccc-cccc-cccccccccccc", now.Add(-48*time.Hour))
	otherInstance := newPruneFixture(t, dir, "juhe-ai.gw2.20260101T000000Z.dddddddd-dddd-dddd-dddd-dddddddddddd.log", now.Add(-30*time.Minute))

	sink, err := NewFileSink(dir, FileSinkOptions{
		FileName:  base + ".log",
		MaxFiles:  1,
		Retention: 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()

	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("过期 rotated 必须删除: %v", err)
	}
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Fatalf("超过 MaxFiles 的最旧 rotated 必须删除: %v", err)
	}
	if _, err := os.Stat(newest); err != nil {
		t.Fatalf("最新 rotated 必须保留: %v", err)
	}
	if _, err := os.Stat(otherInstance); err != nil {
		t.Fatalf("未过期的其它实例日志必须保留: %v", err)
	}
}

// T394：Retention 清理为目录级——跨实例的 rotated 与遗留 current 命名文件都
// 按 mtime 清理；非 .log 文件与子目录不触碰；本实例 current 文件除外（见
// TestFileSinkKeepsOwnExpiredCurrentFile）。
func TestFileSinkRetentionPrunesExpiredForeignLogFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	foreignRotatedExpired := newPruneFixture(t, dir, "juhe-ai.gw2.20260101T000000Z.11111111-1111-1111-1111-111111111111.log", now.Add(-48*time.Hour))
	foreignRotatedFresh := newPruneFixture(t, dir, "juhe-ai.gw2.20260101T000000Z.22222222-2222-2222-2222-222222222222.log", now.Add(-time.Hour))
	foreignCurrentExpired := newPruneFixture(t, dir, "juhe-ai.gw2.log", now.Add(-48*time.Hour))
	foreignCurrentFresh := newPruneFixture(t, dir, "juhe-ai.gw3.log", now.Add(-time.Hour))
	nonLog := newPruneFixture(t, dir, "notes.txt", now.Add(-48*time.Hour))
	subDir := filepath.Join(dir, "juhe-ai.gw4.log")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(subDir, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	sink, err := NewFileSink(dir, FileSinkOptions{
		FileName:  "juhe-ai.gw1.log",
		MaxFiles:  500,
		Retention: 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()

	if _, err := os.Stat(foreignRotatedExpired); !os.IsNotExist(err) {
		t.Errorf("过期他实例 rotated 必须删除: %v", err)
	}
	if _, err := os.Stat(foreignCurrentExpired); !os.IsNotExist(err) {
		t.Errorf("过期他实例遗留 current 命名文件必须删除: %v", err)
	}
	for name, path := range map[string]string{
		"未过期他实例 rotated": foreignRotatedFresh,
		"未过期他实例 current": foreignCurrentFresh,
		"非 .log 文件":       nonLog,
		"过期的 .log 子目录":    subDir,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s 必须保留: %v", name, err)
		}
	}
}

// 守卫：本实例 current 文件即使 mtime 已过期也必须保留（O_CREATE|O_APPEND 打开
// 不刷新 mtime，实例停机超 Retention 后回归时防止误删持句柄文件）。
func TestFileSinkKeepsOwnExpiredCurrentFile(t *testing.T) {
	t.Run("NewFileSink 路径", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		current := newPruneFixture(t, dir, "juhe-ai.gw1.log", now.Add(-48*time.Hour))
		sink, err := NewFileSink(dir, FileSinkOptions{
			FileName:  "juhe-ai.gw1.log",
			MaxFiles:  500,
			Retention: 24 * time.Hour,
			Now:       func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sink.Close()
		if _, err := os.Stat(current); err != nil {
			t.Fatalf("本实例 current 过期也必须保留: %v", err)
		}
		if sink.CurrentSize() != 1 {
			t.Fatalf("current 句柄应回读既有大小 1，got %d", sink.CurrentSize())
		}
	})

	// 包内直构路径：不经 NewFileSink、不持句柄，确保守卫缺失时 os.Remove 在
	// Windows 上也能成功删除（变异验证可取得红灯）。
	t.Run("直构 pruneLocked 路径", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		current := newPruneFixture(t, dir, "juhe-ai.gw1.log", now.Add(-48*time.Hour))
		sink := &FileSink{
			dir:       dir,
			fileName:  "juhe-ai.gw1.log",
			maxFiles:  500,
			retention: 24 * time.Hour,
			now:       func() time.Time { return now },
		}
		sink.pruneLocked()
		if _, err := os.Stat(current); err != nil {
			t.Fatalf("本实例 current 过期也必须保留（守卫）: %v", err)
		}
	})
}
