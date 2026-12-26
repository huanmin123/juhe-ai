package auditlog

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"
)

type quotaCandidate struct {
	id        string
	createdAt time.Time
	bytes     int64
}

// compressed_payload_bytes 仅用于选择一批最早的事件。多个引用可能共享文件，
// 真正回收的字节只能由提交后的文件删除确认。
func (s *sqlStore) oldestQuotaPayloads(ctx context.Context, lease OwnerLease, need int64, batch int) ([]quotaCandidate, error) {
	if err := s.verifyLease(ctx, lease); err != nil {
		return nil, err
	}
	if need <= 0 || batch <= 0 {
		return nil, nil
	}
	query := `SELECT l.id,l.created_at,l.compressed_payload_bytes FROM ` + s.table("audit_logs") + ` l
		WHERE EXISTS (SELECT 1 FROM ` + s.table("audit_payload_refs") + ` r
			WHERE r.audit_log_id=l.id AND (r.headers_blob_id IS NOT NULL OR r.body_blob_id IS NOT NULL))
		ORDER BY l.created_at,l.id LIMIT ?`
	rows, err := s.db.QueryContext(ctx, s.bind(query), batch)
	if err != nil {
		return nil, fmt.Errorf("读取 F3 容量清理候选失败: %w", err)
	}
	defer rows.Close()
	var candidates []quotaCandidate
	for rows.Next() {
		var c quotaCandidate
		if err := rows.Scan(&c.id, &c.createdAt, &c.bytes); err != nil {
			return nil, fmt.Errorf("读取 F3 容量清理事件失败: %w", err)
		}
		candidates = append(candidates, c)
		need -= c.bytes
		if need <= 0 {
			break
		}
	}
	return candidates, rows.Err()
}

// 调用者先移除覆盖候选事件的热搜索桶。与时间清理共用生命周期锁和提交
// fence，但容量回收只置空文件引用，保留原始大小、哈希、尝试和事件。
func (s *sqlStore) expireQuotaPayloads(ctx context.Context, lease OwnerLease, candidates []quotaCandidate) (int64, error) {
	if len(candidates) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开始 F3 容量清理事务失败: %w", err)
	}
	defer tx.Rollback()
	if err := s.verifyLeaseTx(ctx, tx, lease); err != nil {
		return 0, err
	}
	ids := make([]string, len(candidates))
	times := make([]time.Time, len(candidates))
	for i, c := range candidates {
		ids[i], times[i] = c.id, c.createdAt
	}
	if err := s.lockAuditLogLifecycleIDs(ctx, tx, ids); err != nil {
		return 0, err
	}
	// 在事件锁内重新匹配创建时间与活跃引用。用自连接取回更新前的两个
	// blob ID，避免误处理候选读取后已经过期、被去重或被替换的部件。
	refs := s.table("audit_payload_refs")
	query := `UPDATE ` + refs + ` r SET headers_blob_id=NULL,body_blob_id=NULL,
			compressed_size_bytes=0,capture_status=?,drop_reason=?
		FROM ` + refs + ` prior
		JOIN ` + s.table("audit_logs") + ` l ON l.id=prior.audit_log_id
		JOIN unnest(?::text[],?::timestamptz[]) AS c(id,created_at) ON c.id=l.id AND c.created_at=l.created_at
		WHERE r.id=prior.id AND (prior.headers_blob_id IS NOT NULL OR prior.body_blob_id IS NOT NULL)
		RETURNING prior.audit_log_id,prior.headers_blob_id,prior.body_blob_id`
	rows, err := tx.QueryContext(ctx, s.bind(query), string(PayloadCaptureExpired), string(PayloadDropCapacityLimit), ids, times)
	if err != nil {
		return 0, fmt.Errorf("解除 F3 容量清理引用失败: %w", err)
	}
	var expired, released []string
	for rows.Next() {
		var id string
		var headers, body sql.NullString
		if err := rows.Scan(&id, &headers, &body); err != nil {
			rows.Close()
			return 0, fmt.Errorf("读取 F3 已过期引用失败: %w", err)
		}
		expired = append(expired, id)
		released = append(released, headers.String, body.String)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(expired) == 0 {
		return 0, nil
	}
	expired = uniqueStrings(expired)
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("audit_logs")+`
		SET compressed_payload_bytes=0,compression_saved_bytes=0 WHERE id=ANY(?::text[])`), expired); err != nil {
		return 0, fmt.Errorf("更新 F3 容量清理字节数失败: %w", err)
	}
	// 一个事件可含多个部件。按全局 blob 锁序分批，不能用事件批次上限
	// 截掉应登记的 GC 意图，也不能按释放的引用数直接删除共享文件。
	released = uniqueStrings(released)
	sort.Strings(released)
	for len(released) > 0 {
		n := min(len(released), defaultRetentionBatchSize)
		blobs, err := s.blobRowsByID(ctx, tx, released[:n])
		if err != nil {
			return 0, err
		}
		if err := s.scheduleUnreferencedBlobGC(ctx, tx, blobs); err != nil {
			return 0, err
		}
		released = released[n:]
	}
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE `+s.table("audit_error_groups")+`
		SET sample_event_id=NULL WHERE sample_event_id=ANY(?::text[])`), expired); err != nil {
		return 0, fmt.Errorf("清除 F3 已过期错误组样本指针失败: %w", err)
	}
	if err := s.verifyLeaseBeforeCommit(ctx, tx, lease); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交 F3 容量清理事务失败: %w", err)
	}
	return int64(len(expired)), nil
}
