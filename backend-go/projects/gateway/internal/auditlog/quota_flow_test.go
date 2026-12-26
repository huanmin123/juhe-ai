package auditlog

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 只用 pgtestkit 的独立库和临时目录。文件长度从磁盘读回，不依赖配额账本。
func quotaFlowBytes(t *testing.T, cfg Config) int64 {
	t.Helper()
	var total int64
	for _, root := range []string{cfg.PayloadBlobDirectory, cfg.EffectiveHotSearchDirectory()} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if path == root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			total += info.Size()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return total
}

func quotaFlowInput(id, body string, minute int) AuditLogInput {
	input := fixture(id, LifecycleFinalized)
	at := time.Date(2026, 8, 9, 12, minute, 0, 0, time.UTC).Format(time.RFC3339Nano)
	input.CreatedAt, input.StartedAt, input.EndedAt = at, at, at
	input.AuditOutcome, input.SampleReason = AuditOutcomeSuccess, "success_sample_1"
	input.Payloads = []AuditLogPayloadInput{{PartType: PayloadPartClientRequest,
		Body: PayloadBody{Present: true, Bytes: []byte(body)}}}
	return input
}

func quotaFlowStore(t *testing.T, cfg Config) (*sqlStore, OwnerLease) {
	t.Helper()
	store, err := OpenStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	impl := store.(*sqlStore)
	if cfg.quota == nil || impl.quota != cfg.quota {
		t.Fatal("配置副本打开的审计库没有共享同一配额")
	}
	return impl, acquireLease(t, store)
}

func quotaFlowCleanup(t *testing.T, s Store, lease OwnerLease, cfg Config) {
	t.Helper()
	// 所有用例均写入同一小时，按时间保留策略不应回收任何内容。
	at := time.Date(2026, 8, 9, 12, 59, 0, 0, time.UTC)
	result, err := s.CleanupRetention(context.Background(), lease, cfg.RetentionConfigAt(at))
	if err != nil || result.DeletedLogs != 0 || result.SuccessHotTrimmed != 0 {
		t.Fatalf("容量回收异常，结果 %+v，错误 %v", result, err)
	}
}

func quotaFlowBody(t *testing.T, s *sqlStore, input AuditLogInput) {
	t.Helper()
	var key string
	if err := s.db.QueryRow(`SELECT b.storage_key FROM juhe_dataset.audit_payload_refs r
		JOIN juhe_dataset.audit_payload_blobs b ON b.id=r.body_blob_id WHERE r.audit_log_id=$1`, input.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(s.blobDir, filepath.FromSlash(key)))
	if err != nil || string(got) != string(input.Payloads[0].Body.Bytes) {
		t.Fatalf("审计 %s 的原始正文不可读，错误 %v", input.ID, err)
	}
}

func TestDiskQuotaFlowRestartEvictsOldestProblemAndKeepsEvidence(t *testing.T) {
	_, writer, cfg := openPostgresStoreConfig(t)
	lease := acquireLease(t, writer)
	old := quotaFlowInput("z-first", "older", 1)
	old.AuditOutcome, old.Success, old.ErrorMessage = AuditOutcomeGatewayFailed, false, "上游失败"
	old.Attempts = []AuditLogAttemptInput{{AttemptIndex: 0, UpstreamMethod: "POST", UpstreamURL: "https://example.test/", StartedAt: old.StartedAt, ErrorMessage: old.ErrorMessage}}
	newer := quotaFlowInput("a-second", "newer", 2)
	for _, input := range []AuditLogInput{newer, old} {
		if _, err := writer.Persist(context.Background(), lease, input); err != nil {
			t.Fatal(err)
		}
	}
	before := quotaFlowBytes(t, cfg)
	if before != 10 {
		t.Fatalf("测试应落盘两份各 5 字节的正文，实际 %d", before)
	}
	// 模拟进程重启后首次按目录盘点。时间顺序与插入、ID 顺序相反。
	cfg.quota = newDiskQuota(before - 1)
	retention, owner := quotaFlowStore(t, cfg)
	quotaFlowCleanup(t, retention, owner, cfg)
	if got := quotaFlowBytes(t, cfg); got != 5 {
		t.Fatalf("只应回收最早的一份正文，实际剩余 %d 字节", got)
	}
	var retained bool
	if err := retention.db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM juhe_dataset.audit_logs l
		JOIN juhe_dataset.audit_log_attempts a ON a.audit_log_id=l.id
		JOIN juhe_dataset.audit_payload_refs r ON r.audit_log_id=l.id
		JOIN juhe_dataset.audit_error_groups g ON g.id=l.error_group_id
		WHERE l.id=$1 AND l.error_message=$2 AND a.error_message=$2
		AND r.capture_status='expired' AND r.drop_reason='capacity_limit'
		AND r.body_blob_id IS NULL AND r.raw_size_bytes=5 AND length(r.body_sha256)=64
	)`, old.ID, old.ErrorMessage).Scan(&retained); err != nil || !retained {
		t.Fatalf("旧事件的错误、尝试、错误组或已过期部件元数据没有保留，错误 %v", err)
	}
	quotaFlowBody(t, retention, newer)
}

func TestDiskQuotaFlowWriterPressureReclaimedByGlobalOwner(t *testing.T) {
	retention, _, cfg := openPostgresStoreConfig(t)
	owner := acquireLease(t, retention)
	cfg.quota.limit = 6
	cfg.LeaseKey = LeaseKeyForInstance("separate-writer")
	writer, lease := quotaFlowStore(t, cfg)
	ctx := context.Background()
	old, next := quotaFlowInput("old", "123456", 1), quotaFlowInput("next", "abcdef", 2)
	if _, err := writer.Persist(ctx, lease, old); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Persist(ctx, lease, next); !errors.Is(err, errDiskQuota) {
		t.Fatalf("第二次写入应被配额拦截，实际 %v", err)
	}
	var count int
	if err := writer.db.QueryRow(`SELECT count(*) FROM juhe_dataset.audit_logs`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("超额写入不应提前提交主行，实际 %d，错误 %v", count, err)
	}
	quotaFlowBody(t, writer, old)
	if got := quotaFlowBytes(t, cfg); got != 6 {
		t.Fatalf("被拒写入后应只存在旧正文，实际 %d 字节", got)
	}
	quotaFlowCleanup(t, retention, owner, cfg)
	if got := quotaFlowBytes(t, cfg); got != 0 {
		t.Fatalf("全局保留任务未兑现写入端的容量请求，剩余 %d 字节", got)
	}
	if result, err := writer.Persist(ctx, lease, next); err != nil || result.Ignored {
		t.Fatalf("释放空间后重试失败，结果 %+v，错误 %v", result, err)
	}
	quotaFlowBody(t, writer, next)
}

func TestDiskQuotaFlowConcurrentWritersShareOneLimit(t *testing.T) {
	_, first, cfg := openPostgresStoreConfig(t)
	cfg.quota.limit = 4
	lease := acquireLease(t, first)
	cfg.LeaseKey = LeaseKeyForInstance("other-writer")
	second, otherLease := quotaFlowStore(t, cfg)
	start := make(chan struct{})
	done := make(chan error, 2)
	write := func(store Store, owner OwnerLease, input AuditLogInput) {
		<-start
		_, err := store.Persist(context.Background(), owner, input)
		done <- err
	}
	go write(first, lease, quotaFlowInput("left", "left", 1))
	go write(second, otherLease, quotaFlowInput("right", "four", 2))
	close(start)
	a, b := <-done, <-done
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, errDiskQuota) || b != nil {
		t.Fatalf("争用最后 4 字节应仅有一个写入成功，实际 %v / %v", a, b)
	}
	if got := quotaFlowBytes(t, cfg); got != 4 {
		t.Fatalf("并发写入超额或没有写入，实际 %d 字节", got)
	}
}

func TestDiskQuotaFlowCurrentHourMirrorCannotRestoreExpiredBody(t *testing.T) {
	retention, _, cfg := openPostgresStoreConfig(t)
	owner := acquireLease(t, retention)
	cfg.LeaseKey = LeaseKeyForInstance("mirror-writer")
	writer, lease := quotaFlowStore(t, cfg)
	ctx := context.Background()
	old, newer := quotaFlowInput("old", "older", 1), quotaFlowInput("new", "newer", 2)
	for _, input := range []AuditLogInput{old, newer} {
		if _, err := writer.Persist(ctx, lease, input); err != nil {
			t.Fatal(err)
		}
	}
	inputs := []AuditLogInput{old, newer}
	if n, err := writer.AppendHotSearch(ctx, lease, inputs); err != nil || n != 2 {
		t.Fatalf("当前小时应写入两行镜像，实际 %d，错误 %v", n, err)
	}
	initial := quotaFlowBytes(t, cfg)
	if initial <= 10 {
		t.Fatal("搜索镜像未落盘")
	}
	// 删除当前桶后仍差一字节，只须再淘汰最早的正文。
	cfg.quota.limit = 9
	quotaFlowCleanup(t, retention, owner, cfg)
	if got := quotaFlowBytes(t, cfg); got != 5 {
		t.Fatalf("清理当前桶和最早正文后应只剩新正文，实际 %d 字节", got)
	}
	quotaFlowBody(t, writer, newer)
	// 恢复足够空间后模拟先前延迟的追加，不能借此把已清的旧正文重新曝光。
	cfg.quota.limit = initial
	if n, err := writer.AppendHotSearch(ctx, lease, inputs); err != nil || n != 1 {
		t.Fatalf("迟到镜像只能追加仍保留正文的新事件，实际 %d 行，错误 %v", n, err)
	}
	start := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	scan, err := writer.SearchHotSearch(ctx, HotSearchOptions{
		Keywords: []string{"older", "newer"}, StartAt: start, EndAt: start.Add(time.Hour), Limit: 10,
	})
	if err != nil || len(scan.AuditLogIDs) != 1 || scan.AuditLogIDs[0] != newer.ID {
		t.Fatalf("容量回收后只能检索到新正文，实际 %+v，错误 %v", scan, err)
	}
}
