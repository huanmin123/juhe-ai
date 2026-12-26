package auditlog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// 仅替代数据库事件提交和租约。正文发布、共享容量盘点、镜像编码与追加
// 都在临时目录走实际文件路径，不启动保留任务，让清理请求一直等到截止。
type quotaTimeoutStore struct {
	fakeStore
	files *sqlStore
}

func (s *quotaTimeoutStore) Persist(ctx context.Context, lease OwnerLease, input AuditLogInput) (PersistResult, error) {
	for _, part := range input.Payloads {
		if !part.Body.Present {
			continue
		}
		record, data, err := newBlobRecord(part.Body.Bytes, part.ContentType, part.ContentEncoding)
		if err != nil {
			return PersistResult{}, err
		}
		if err := s.files.writeQuotaBlobs(lease, []blobPlan{{record: record, root: s.files.blobDir, bytes: data}}); err != nil {
			return PersistResult{}, err
		}
	}
	return s.fakeStore.Persist(ctx, lease, input)
}

func (s *quotaTimeoutStore) AppendHotSearch(_ context.Context, _ OwnerLease, inputs []AuditLogInput) (int, error) {
	lines, err := buildHotSearchLines(s.files.hotDir, inputs)
	if err != nil {
		return 0, err
	}
	return s.files.appendHotSearchLines(lines)
}

func TestAuditQuotaCleanupTimeout(t *testing.T) {
	input := quotaFlowInput("quota-timeout", strings.Repeat("a", 2048), 0)
	bodySize := int64(len(input.Payloads[0].Body.Bytes))
	lines, err := buildHotSearchLines("", []AuditLogInput{input})
	if err != nil {
		t.Fatal(err)
	}
	var mirrorSize int64
	for _, batch := range lines {
		for _, line := range batch {
			data, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			mirrorSize += int64(len(data) + 1)
		}
	}
	if mirrorSize == 0 {
		t.Fatal("样本必须生成镜像")
	}
	total := bodySize + mirrorSize
	for _, tc := range []struct {
		name             string
		limit, wantBytes int64
		events           int
		result, warning  string
	}{
		{"no_producer", total, 0, 0, "", ""},
		{"exact_fit", total, total, 1, "ok", ""},
		{"body_timeout", bodySize, 1, 0, "error", "审计采集持久化失败"},
		{"mirror_timeout", total - 1, bodySize, 1, "ok", "audit hot-search append failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{PayloadBlobDirectory: t.TempDir(), HotSearchDirectory: t.TempDir()}
			if tc.name == "body_timeout" {
				// 单条本身放得下，已有文件让可用空间只差一字节。
				dir := filepath.Join(cfg.PayloadBlobDirectory, "sha256")
				if err := os.Mkdir(dir, 0750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".f3-audit-blob-existing.tmp"), []byte{1}, 0600); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				cfg.quota = newDiskQuota(tc.limit)
				store := &quotaTimeoutStore{files: &sqlStore{blobDir: cfg.PayloadBlobDirectory, hotDir: cfg.HotSearchDirectory, quota: cfg.quota}}
				var warnings []string
				logger := &fakeProducerLogger{warns: &warnings}
				var p *Producer
				done := make(chan string, 1)
				if tc.name != "no_producer" {
					p = NewProducer(store, StaticLease(OwnerLease{OwnerID: "fixture", FenceToken: 1}), cfg, logger)
					p.SetPersistDurationObserver(func(result string, _ int64) { done <- result })
					defer close(p.queue)
				}
				decoded := false
				start := time.Now()
				p.CaptureDeferred(DeferredCapture{Estimate: estimateAuditInputBytes(input), Decode: func() (AuditLogInput, error) {
					decoded = true
					return input, nil
				}})
				synctest.Wait()
				if time.Since(start) != 0 || decoded != (p != nil) {
					t.Fatalf("采集不得同步等待清理，耗时=%v decoded=%t", time.Since(start), decoded)
				}
				if tc.warning != "" {
					if len(cfg.quota.wake) != 1 || p.QueueBytes() == 0 {
						t.Fatal("写入应唤醒清理并在后台保留在途预算")
					}
				}
				if p != nil {
					if result := <-done; result != tc.result {
						t.Fatalf("持久化结果=%q，期望 %q", result, tc.result)
					}
					synctest.Wait()
					if p.QueueBytes() != 0 || p.DroppedTotal() != 0 {
						t.Fatalf("结算后在途字节=%d，队满丢弃=%d", p.QueueBytes(), p.DroppedTotal())
					}
				}
				got := logger.snapshot()
				if tc.warning != "" {
					if time.Since(start) != 10*time.Second || len(got) != 1 || !strings.Contains(got[0], tc.warning) {
						t.Fatalf("等待清理耗时=%v，告警=%v", time.Since(start), got)
					}
				} else if len(got) != 0 || len(cfg.quota.wake) != 0 {
					t.Fatalf("非受限路径不应唤醒清理或告警，告警=%v", got)
				}
				if committed := store.persistedInputs(); len(committed) != tc.events {
					t.Fatalf("已提交事件=%d，期望 %d", len(committed), tc.events)
				}
			})
			if size := quotaFlowBytes(t, cfg); size != tc.wantBytes {
				t.Fatalf("实际文件字节=%d，期望 %d", size, tc.wantBytes)
			}
		})
	}
}
