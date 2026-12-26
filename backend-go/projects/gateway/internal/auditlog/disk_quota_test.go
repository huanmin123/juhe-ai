package auditlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiskQuotaProducerWakesOwnerAndRetries(t *testing.T) {
	retention, _, cfg := openPostgresStoreConfig(t)
	owner := acquireLease(t, retention)
	cfg.RetentionInterval = time.Hour
	cfg.quota.limit = 8192
	cfg.LeaseKey = LeaseKeyForInstance("writer")
	writer, lease := quotaFlowStore(t, cfg)
	ctx, stop := context.WithCancel(context.Background())
	fatal := make(chan error, 1)
	done := runRetentionMaintenance(ctx, retention, owner, cfg, nil, fatal)
	defer func() {
		stop()
		<-done
		select {
		case err := <-fatal:
			t.Errorf("容量唤醒后保留任务异常: %v", err)
		default:
		}
	}()
	// Leave the normal time cutoffs well outside both events. The one-hour
	// timer cannot account for the eviction during this producer operation.
	now := time.Now().UTC()
	old := quotaFlowInput("before", strings.Repeat("o", 7500), 0)
	newer := quotaFlowInput("after", strings.Repeat("n", 1500), 1)
	old.CreatedAt = now.Add(-time.Minute).Format(time.RFC3339Nano)
	newer.CreatedAt = now.Format(time.RFC3339Nano)
	if _, err := writer.Persist(ctx, lease, old); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	producer := NewProducer(writer, StaticLease(lease), cfg, recordingProducerLogger(&warnings))
	producer.persistOne(newer)
	if len(warnings) != 0 {
		t.Fatalf("自动清理后应成功重试，出现告警 %v", warnings)
	}
	quotaFlowBody(t, writer, newer)
	if refState(t, writer, old.ID) != "expired" {
		t.Fatal("容量不足时未即时唤醒保留任务回收旧正文")
	}
	if got := quotaFlowBytes(t, cfg); got <= 1500 || got > cfg.quota.limit {
		t.Fatalf("重试后正文和镜像的真实文件总量不符合预算: %d", got)
	}
	// The next canonical file fits, but the mirror would bring the two
	// bodies and their plaintext copies alone to 8200 bytes.
	next := quotaFlowInput("mirror", strings.Repeat("m", 2600), 2)
	next.CreatedAt = now.Add(time.Microsecond).Format(time.RFC3339Nano)
	producer.persistOne(next)
	if got := quotaFlowBytes(t, cfg); got > cfg.quota.limit || len(warnings) != 0 {
		t.Fatalf("热搜索轮换后用量 %d，告警 %v", got, warnings)
	}
	quotaFlowBody(t, writer, newer)
	quotaFlowBody(t, writer, next)
	scan, err := writer.SearchHotSearch(ctx, HotSearchOptions{
		StartAt: now.Add(-time.Minute), EndAt: now.Add(time.Minute), Keywords: []string{"mmmmmmmm", "nnnnnnnn"},
	})
	if err != nil || len(scan.AuditLogIDs) != 1 || scan.AuditLogIDs[0] != next.ID {
		t.Fatalf("自动轮换后应只搜到新镜像，得到 %+v，错误 %v", scan, err)
	}
}

func TestDiskQuotaOversizeKeepsExistingAndNewEvent(t *testing.T) {
	store, s, cfg := openPostgresStoreConfig(t)
	cfg.quota.limit = 5
	lease := acquireLease(t, store)
	old := quotaFlowInput("old", "older", 0)
	if _, err := s.Persist(context.Background(), lease, old); err != nil {
		t.Fatal(err)
	}
	in := quotaFlowInput("oversize", "too large", 1)
	in.AuditOutcome, in.Success, in.ErrorMessage = AuditOutcomeGatewayFailed, false, "错误保留"
	var warnings []string
	NewProducer(store, StaticLease(lease), cfg, recordingProducerLogger(&warnings)).persistOne(in)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "容量不足") {
		t.Fatalf("超大单条应明确告警: %v", warnings)
	}
	var kept bool
	err := s.db.QueryRow(`SELECT l.error_message=$2 AND r.capture_status='dropped'
		AND r.drop_reason='capacity_limit' AND r.body_blob_id IS NULL AND r.raw_size_bytes=9
		AND length(r.body_sha256)=64 FROM juhe_dataset.audit_logs l
		JOIN juhe_dataset.audit_payload_refs r ON r.audit_log_id=l.id WHERE l.id=$1`, in.ID, in.ErrorMessage).Scan(&kept)
	if err != nil || !kept || !in.Payloads[0].Body.Present {
		t.Fatalf("应保留错误和裁剪信息，不修改原输入，结果 %v，错误 %v", kept, err)
	}
	quotaFlowCleanup(t, store, lease, cfg)
	quotaFlowBody(t, s, old)
	if got := quotaFlowBytes(t, cfg); got != 5 {
		t.Fatalf("超大单条不应清空历史或继续写文件，实际 %d", got)
	}
}

func TestDiskQuotaCountsTemporaryAndUnreferencedFiles(t *testing.T) {
	s := &sqlStore{quota: newDiskQuota(12), blobDir: t.TempDir(), hotDir: t.TempDir()}
	dir := filepath.Join(s.blobDir, "sha256")
	if err := os.Mkdir(dir, 0750); err != nil {
		t.Fatal(err)
	}
	name, _ := canonicalBlobFixture('a', ".gz")
	for _, file := range []string{name, ".f3-audit-blob-owner-1-x.tmp", "unrelated"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("12345"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if need, err := s.diskShortfall(3); err != nil || need != 1 {
		t.Fatalf("临时文件和无引用文件盘点错误，缺口 %d，错误 %v", need, err)
	}
	if err := s.removeQuotaFile(dir); err == nil {
		t.Fatal("不应删除目录")
	}
	if need, err := s.diskShortfall(3); err != nil || need != 1 {
		t.Fatalf("删除失败后不应归还额度，缺口 %d，错误 %v", need, err)
	}
}

func TestDiskQuotaRecountsShortWriteAndRejectsUnreadableRoot(t *testing.T) {
	s := &sqlStore{quota: newDiskQuota(10), blobDir: t.TempDir(), hotDir: t.TempDir()}
	path := filepath.Join(s.hotDir, "audit-hot-2026122601.ndjson")
	failure := errors.New("模拟短写")
	err := s.withDiskSpaceLocked(9, func() error {
		if err := os.WriteFile(path, []byte("half"), 0600); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("未保留原始错误: %v", err)
	}
	if need, err := s.diskShortfall(7); err != nil || need != 1 {
		t.Fatalf("应重新盘点实际写出的 4 字节，缺口 %d，错误 %v", need, err)
	}
	s.hotDir = path
	s.quota.invalidate()
	if err := s.withDiskSpaceLocked(1, func() error {
		t.Fatal("目录无法盘点时不应继续写入")
		return nil
	}); err == nil {
		t.Fatal("盘点失败应返回错误")
	}
}
