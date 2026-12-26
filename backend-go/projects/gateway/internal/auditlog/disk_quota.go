package auditlog

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const auditDiskLimit int64 = 15_000_000_000

var errDiskQuota = errors.New("F3 审计文件容量不足")

// The writer and retention stores share one quota. Never acquire a database
// lock while holding mu: a producer may already hold a blob lifecycle lock.
type diskQuota struct {
	mu          sync.Mutex
	limit, used int64
	measured    bool
	through     time.Time
	throughID   string

	// A blocked writer rolls back before waiting for the global owner. The
	// request is coalesced across workers and also served by manual cleanup.
	wake    chan struct{}
	pending *quotaRequest
	cleanup sync.Mutex
}

type quotaRequest struct {
	bytes int64
	done  chan struct{}
	ready bool
}

func (r *quotaRequest) Error() string { return errDiskQuota.Error() }
func (r *quotaRequest) Unwrap() error { return errDiskQuota }

func newDiskQuota(limit int64) *diskQuota {
	return &diskQuota{limit: limit, wake: make(chan struct{}, 1)}
}

func (q *diskQuota) wakeups() <-chan struct{} {
	if q == nil {
		return nil
	}
	return q.wake
}

func (q *diskQuota) invalidate() {
	if q != nil {
		q.mu.Lock()
		q.measured = false
		q.mu.Unlock()
	}
}

// A late AppendHotSearch must not reintroduce text released by retention.
// PostgreSQL stores timestamptz with microsecond precision.
func (q *diskQuota) mirrorExpired(when time.Time, id string) bool {
	if q == nil || q.through.IsZero() {
		return false
	}
	when = when.Truncate(time.Microsecond)
	return when.Before(q.through) || (when.Equal(q.through) && id <= q.throughID)
}

func quotaBlobName(name string) bool {
	_, _, ok := parseCanonicalBlobFileName(name)
	return ok || (strings.HasPrefix(name, ".f3-audit-blob-") && strings.HasSuffix(name, ".tmp"))
}

// Account for actual files, including unpublished temps and unreferenced
// canonical files. An unreadable directory cannot be treated as empty.
func (s *sqlStore) measureQuotaLocked() error {
	q := s.quota
	if q.measured {
		return nil
	}
	var total int64
	root := filepath.Join(s.blobDir, "sha256")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if path == root && !d.IsDir() {
			return fmt.Errorf("审计 blob 根路径不是目录: %s", path)
		}
		if d.IsDir() || !quotaBlobName(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("审计 blob 不是普通文件: %s", path)
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return fmt.Errorf("盘点 F3 审计 blob 失败: %w", err)
	}
	entries, err := s.quotaHotEntries()
	if err != nil {
		return fmt.Errorf("盘点 F3 热搜索目录失败: %w", err)
	}
	for _, entry := range entries {
		if _, ok := parseHotSearchBucket(entry.Name()); !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("盘点 F3 热搜索文件失败: %w", err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("审计热搜索不是普通文件: %s", entry.Name())
		}
		total += info.Size()
	}
	q.used, q.measured = total, true
	return nil
}

func (s *sqlStore) quotaHotEntries() ([]os.DirEntry, error) {
	// On Windows reading a regular file as a directory can look like an
	// empty listing. Only a genuinely absent directory starts at zero.
	info, err := os.Stat(s.hotDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("热搜索路径不是目录: %s", s.hotDir)
	}
	return os.ReadDir(s.hotDir)
}

// Called with q.mu held. No cleanup runs on the request or writer goroutine.
func (s *sqlStore) withDiskSpaceLocked(n int64, write func() error) error {
	q := s.quota
	if q == nil || n == 0 {
		return write()
	}
	if n < 0 || n > q.limit {
		return fmt.Errorf("%w: 单批 %d 字节超出上限 %d", errDiskQuota, n, q.limit)
	}
	if err := s.measureQuotaLocked(); err != nil {
		return err
	}
	if n > q.limit-q.used {
		if q.pending == nil {
			q.pending = &quotaRequest{done: make(chan struct{})}
			select {
			case q.wake <- struct{}{}:
			default:
			}
		}
		if n <= q.limit-q.pending.bytes {
			q.pending.bytes += n
		}
		return q.pending
	}
	// A short write (or panic) must not leave the cache below actual usage.
	q.measured = false
	if err := write(); err != nil {
		return err
	}
	q.used += n
	q.measured = true
	return nil
}

func (s *sqlStore) writeQuotaBlobs(lease OwnerLease, plans []blobPlan) error {
	if len(plans) == 0 {
		return nil
	}
	if s.quota != nil {
		s.quota.mu.Lock()
		defer s.quota.mu.Unlock()
	}
	var added int64
	seen := make(map[string]bool, len(plans))
	for i := range plans {
		p := &plans[i]
		key := p.record.storageKey
		if p.existing || seen[key] {
			continue
		}
		seen[key] = true
		path := filepath.Join(p.root, filepath.FromSlash(key))
		if info, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			added += int64(len(p.bytes))
		} else if err != nil {
			return fmt.Errorf("检查审计文件增量失败: %w", err)
		} else if !info.Mode().IsRegular() || info.Size() != p.record.compressedSize {
			return fmt.Errorf("已发布 audit blob 与待写元数据不一致: %s", path)
		}
	}
	return s.withDiskSpaceLocked(added, func() error {
		if err := s.writeBlobTemps(lease, plans); err != nil {
			return err
		}
		return publishBlobPlans(plans)
	})
}

func (s *sqlStore) removeQuotaFile(path string) error {
	if s.quota != nil {
		s.quota.mu.Lock()
		defer s.quota.mu.Unlock()
	}
	return s.removeQuotaFileLocked(path)
}

func (s *sqlStore) removeQuotaFileLocked(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("拒绝删除非普通审计文件: %s", path)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if q := s.quota; q != nil && q.measured {
		if _, hot := parseHotSearchBucket(info.Name()); hot || quotaBlobName(info.Name()) {
			q.used -= info.Size()
			if q.used < 0 {
				q.measured = false
			}
		}
	}
	return nil
}

func waitQuotaCleanup(ctx context.Context, err error) bool {
	var request *quotaRequest
	if !errors.As(err, &request) {
		return false
	}
	select {
	case <-request.done:
		return request.ready && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func withoutQuotaFiles(input AuditLogInput) AuditLogInput {
	input.CaptureStatus = AuditCaptureDropped
	input.Payloads = slices.Clone(input.Payloads)
	for i := range input.Payloads {
		p := &input.Payloads[i]
		if !p.Body.Present && p.Headers == nil {
			continue
		}
		if p.Body.Present {
			if p.RawBodySizeBytes == nil {
				size := int64(len(p.Body.Bytes))
				p.RawBodySizeBytes = &size
			}
			if p.BodySHA256 == "" {
				p.BodySHA256 = fmt.Sprintf("%x", sha256.Sum256(p.Body.Bytes))
			}
		}
		p.Body, p.Headers = PayloadBody{}, nil
		p.CaptureStatus, p.DropReason = PayloadCaptureDropped, PayloadDropCapacityLimit
	}
	return input
}

// Do not leave workers waiting for the next scheduled pass on a failed
// settings read or failed maintenance. No success notification on failure.
func (q *diskQuota) failPending() {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending != nil {
		close(q.pending.done)
		q.pending = nil
	}
}
