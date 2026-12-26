package auditlog

import (
	"context"
	"fmt"
	"path/filepath"
	"time"
)

// Run only after ordinary expiration and its GC have committed. A second
// (manual) pass may run at the same time, but only one selects quota victims.
func (s *sqlStore) cleanupDiskQuota(ctx context.Context, lease OwnerLease, batch int, result *RetentionResult) (err error) {
	q := s.quota
	if q == nil {
		return nil
	}
	q.cleanup.Lock()
	defer q.cleanup.Unlock()
	q.mu.Lock()
	request := q.pending
	q.pending = nil
	q.mu.Unlock()
	var target int64
	if request != nil {
		target = request.bytes
		defer func() {
			defer close(request.done)
			if err == nil {
				var need int64
				need, err = s.diskShortfall(target)
				request.ready = err == nil && need == 0
			}
		}()
	}
	// Only actual file removals can make room. In particular the oldest
	// event may share all its blobs with a more recent event.
	for remaining := batch; remaining > 0; {
		need, err := s.diskShortfall(target)
		if err != nil || need == 0 {
			return err
		}
		candidates, err := s.oldestQuotaPayloads(ctx, lease, need, remaining)
		if err != nil {
			return err
		}
		// Recheck the global lease immediately before touching a search file.
		if err := s.verifyLease(ctx, lease); err != nil {
			return err
		}
		victims, removed, err := s.selectQuotaVictims(target, candidates)
		if err != nil {
			return err
		}
		if removed {
			result.DeletedHotSearchFiles++
			result.quotaDeletedHotFiles++
			remaining--
			continue
		}
		if len(victims) == 0 {
			// No more eligible content. Fresh orphans keep their safety window.
			return nil
		}
		expired, err := s.expireQuotaPayloads(ctx, lease, victims)
		if err != nil {
			return err
		}
		remaining -= len(victims)
		result.quotaExpiredEvents += expired
		if expired == 0 {
			return nil
		}
		deleted, err := s.cleanupScheduledBlobFiles(ctx, lease, batch)
		result.DeletedPayloadBlobs += deleted
		if err != nil {
			return err
		}
		// Never discard more evidence to compensate for a GC backlog.
		if deleted >= int64(batch) {
			return nil
		}
	}
	return nil
}

func (s *sqlStore) diskShortfall(target int64) (int64, error) {
	q := s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := s.measureQuotaLocked(); err != nil {
		return 0, err
	}
	return max(0, q.used-(q.limit-target)), nil
}

// Buckets are indivisible and ordered by their UTC start. Compare them with
// canonical events in the same timeline. Before expiring any event publish
// its cutoff under the append lock, preventing a delayed mirror from racing
// back into a just-removed bucket. No database calls while holding mu.
func (s *sqlStore) selectQuotaVictims(target int64, candidates []quotaCandidate) ([]quotaCandidate, bool, error) {
	q := s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := s.measureQuotaLocked(); err != nil {
		return nil, false, err
	}
	need := q.used - (q.limit - target)
	if need <= 0 {
		return nil, false, nil
	}
	entries, err := s.quotaHotEntries()
	if err != nil {
		return nil, false, fmt.Errorf("读取 F3 容量清理热搜索目录失败: %w", err)
	}
	var oldest time.Time
	for _, entry := range entries {
		bucket, ok := parseHotSearchBucket(entry.Name())
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		if len(candidates) == 0 || !candidates[0].createdAt.Before(bucket) {
			if err := s.removeQuotaFileLocked(filepath.Join(s.hotDir, entry.Name())); err != nil {
				return nil, false, fmt.Errorf("移除 F3 最早热搜索桶失败: %w", err)
			}
			return nil, true, nil
		}
		oldest = bucket
		break
	}
	count := 0
	for _, c := range candidates {
		if need <= 0 || (!oldest.IsZero() && !c.createdAt.Before(oldest)) {
			break
		}
		count++
		need -= c.bytes
		if !q.mirrorExpired(c.createdAt, c.id) {
			q.through, q.throughID = c.createdAt, c.id
		}
	}
	return candidates[:count], false, nil
}
