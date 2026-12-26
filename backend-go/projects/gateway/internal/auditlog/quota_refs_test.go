package auditlog

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDiskQuotaRefsEvictionAndSampleReplacement(t *testing.T) {
	store, s := openPostgresStore(t)
	ctx := context.Background()
	lease := acquireLease(t, store)
	first := dedupFailureFixture("quota-a", "2026-08-09T12:01:00Z", "shared body", "quota-account")
	second := fixture("quota-b", LifecycleFinalized)
	second.AuditOutcome = AuditOutcomeSuccess
	second.CreatedAt = first.CreatedAt
	second.Payloads = []AuditLogPayloadInput{{
		PartType: PayloadPartGatewayResponse, ContentType: first.Payloads[0].ContentType, Body: first.Payloads[0].Body,
	}}
	// 先写同时间中 ID 靠后的成功事件，另有更早的无文件主行。
	metadata := fixture("quota-metadata", LifecycleFinalized)
	metadata.AuditOutcome, metadata.CreatedAt = AuditOutcomeSuccess, "2026-08-09T11:00:00Z"
	for _, input := range []AuditLogInput{metadata, second, first} {
		if _, err := store.Persist(ctx, lease, input); err != nil {
			t.Fatal(err)
		}
	}
	header, body, headerHash, bodyHash, _, _ := dedupRefState(t, s, first.ID)
	_, sharedBody, _, _, _, _ := dedupRefState(t, s, second.ID)
	if !header.Valid || !body.Valid || body != sharedBody || !headerHash.Valid || !bodyHash.Valid {
		t.Fatal("夹具未形成独立头和共享正文")
	}
	oldest, err := s.oldestQuotaPayloads(ctx, lease, 1, 10)
	if err != nil || len(oldest) != 1 || oldest[0].id != first.ID || oldest[0].bytes <= 0 {
		t.Fatalf("取最老一条有正文的事件失败 %+v，错误 %v", oldest, err)
	}
	for _, tc := range []struct {
		need        int64
		batch, want int
	}{{oldest[0].bytes, 10, 1}, {oldest[0].bytes + 1, 1, 1}, {oldest[0].bytes + 1, 10, 2}} {
		rows, err := s.oldestQuotaPayloads(ctx, lease, tc.need, tc.batch)
		if err != nil || len(rows) != tc.want || rows[0].id != first.ID {
			t.Fatalf("缺口和批量限制 %+v，得到 %+v，错误 %v", tc, rows, err)
		}
	}
	if n, err := s.expireQuotaPayloads(ctx, lease, oldest); err != nil || n != 1 {
		t.Fatalf("应过期一个事件的原文，得到 %d，错误 %v", n, err)
	}
	if n, err := s.expireQuotaPayloads(ctx, lease, oldest); err != nil || n != 0 {
		t.Fatalf("相同候选重复执行应无变化，得到 %d，错误 %v", n, err)
	}
	h, b, hh, bh, status, reason := dedupRefState(t, s, first.ID)
	if h.Valid || b.Valid || hh != headerHash || bh != bodyHash || status != "expired" || reason.String != "capacity_limit" {
		t.Fatalf("过期部件引用或标记不符，头 %v 正文 %v 状态 %s 原因 %s", h.Valid, b.Valid, status, reason.String)
	}
	var preserved bool
	err = s.db.QueryRow(`SELECT l.error_message=$2 AND l.attempt_count=1 AND l.payload_count=1
		AND l.raw_payload_bytes=r.raw_size_bytes AND r.raw_size_bytes>0 AND r.compressed_size_bytes=0
		AND l.compressed_payload_bytes=0 AND l.compression_saved_bytes=0 AND g.sample_event_id IS NULL
		FROM juhe_dataset.audit_logs l JOIN juhe_dataset.audit_error_groups g ON g.id=l.error_group_id
		JOIN juhe_dataset.audit_payload_refs r ON r.audit_log_id=l.id
		JOIN juhe_dataset.audit_log_attempts a ON a.id=r.attempt_id WHERE l.id=$1`, first.ID, first.ErrorMessage).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("过期后应保留主行、错误、尝试和部件原始大小，重置压缩统计及样本指针，错误 %v", err)
	}
	var pending int
	var onlyHeader bool
	if err := s.db.QueryRow(`SELECT count(*),bool_and(blob_id=$1) FROM juhe_dataset.audit_payload_blob_gc`, header.String).Scan(&pending, &onlyHeader); err != nil || pending != 1 || !onlyHeader {
		t.Fatalf("只应登记独立头待清理，实际 %d，错误 %v", pending, err)
	}
	if n, err := s.cleanupScheduledBlobFiles(ctx, lease, 10); err != nil || n != 1 {
		t.Fatalf("应只回收独立头，得到 %d，错误 %v", n, err)
	}
	var key string
	var size int64
	if err := s.db.QueryRow(`SELECT storage_key,compressed_size_bytes FROM juhe_dataset.audit_payload_blobs WHERE id=$1`, body.String).Scan(&key, &size); err != nil {
		t.Fatal(err)
	}
	if ok, err := blobFileMatchesMetadata(s.blobDir, key, size); err != nil || !ok {
		t.Fatalf("共享正文必须仍可读取 %v", err)
	}
	replacement := dedupFailureFixture("quota-next", "2026-08-09T12:02:00Z", "new sample", first.AccountID)
	if _, err := store.Persist(ctx, lease, replacement); err != nil {
		t.Fatal(err)
	}
	var sample string
	var count int
	err = s.db.QueryRow(`SELECT count,sample_event_id FROM juhe_dataset.audit_error_groups`).Scan(&count, &sample)
	if err != nil || count != 2 || sample != replacement.ID || refState(t, s, replacement.ID) != "complete" {
		t.Fatalf("同窗口错误新样本未顶替已过期样本，实际 %s 次数 %d，错误 %v", sample, count, err)
	}
}

func TestDiskQuotaRefsFenceAndCandidateRecheck(t *testing.T) {
	store, s := openPostgresStore(t)
	ctx := context.Background()
	lease := acquireLease(t, store)
	input := dedupFailureFixture("quota-fence", "2026-08-09T12:02:00Z", "private", "quota-test")
	if _, err := store.Persist(ctx, lease, input); err != nil {
		t.Fatal(err)
	}
	invalid := lease
	invalid.FenceToken++
	if _, err := s.oldestQuotaPayloads(ctx, invalid, 1, 1); !errors.Is(err, ErrOwnerLeaseLost) {
		t.Fatalf("错误租约不应选择候选，得到 %v", err)
	}
	candidates, err := s.oldestQuotaPayloads(ctx, lease, 1, 1)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("额度候选数 %d，错误 %v", len(candidates), err)
	}
	if _, err := s.expireQuotaPayloads(ctx, invalid, candidates); !errors.Is(err, ErrOwnerLeaseLost) {
		t.Fatalf("错误租约不应撤引用，得到 %v", err)
	}
	stale := candidates[0]
	stale.createdAt = stale.createdAt.Add(time.Second)
	if n, err := s.expireQuotaPayloads(ctx, lease, []quotaCandidate{stale}); err != nil || n != 0 || refState(t, s, input.ID) != "complete" {
		t.Fatalf("过期候选不得匹配已变更事件，得到 %d，错误 %v", n, err)
	}
	if n, err := s.expireQuotaPayloads(ctx, lease, candidates); err != nil || n != 1 {
		t.Fatalf("有效候选未处理，得到 %d，错误 %v", n, err)
	}
	var pending int
	if err := s.db.QueryRow(`SELECT count(*) FROM juhe_dataset.audit_payload_blob_gc`).Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("一条候选应同时登记头和正文 GC，得到 %d，错误 %v", pending, err)
	}
}
