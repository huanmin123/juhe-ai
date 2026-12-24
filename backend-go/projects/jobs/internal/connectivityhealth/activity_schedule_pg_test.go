package connectivityhealth

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// TestConnectivityCandidateActivityTimestampSafetyPG 验证真实 PostgreSQL 上
// 活动时间安全表达式：畸形/空白文本不使候选查询报错，合法 last_used_at 优先于
// created_at，严格 1 小时成功边界不跳过，>90 天过滤与 pending 豁免按矩阵执行。
func TestConnectivityCandidateActivityTimestampSafetyPG(t *testing.T) {
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, connectivityPGSchema)
		return err
	})
	ctx := context.Background()

	seed := func(t *testing.T, id, status string, lastUsed, lastSuccess any, createdAt string) {
		t.Helper()
		connectivityPGExec(t, db, `INSERT INTO juhe_business.accounts
			(id, system_account_id, name, account_type, status, connection_driver_code,
			 credentials_encrypted, capability_domain, health_check_endpoint_mode,
			 last_used_at, last_health_success_at, created_at, updated_at)
			VALUES ($1, 'sys-owner', $1, 'api_key', $2, 'gpt', '{}', 'image', 'images_json',
			 $3, $4, $5, $5)`, id, status, lastUsed, lastSuccess, createdAt)
	}

	seed(t, "malformed-both", "active", "not-a-time", nil, "bad-created")
	seed(t, "blank-last-used", "active", "   ", nil, "2026-11-21T09:00:00.000Z")
	seed(t, "offset-last-used", "active", "2026-11-21T11:30:00+02:00", nil, "2026-11-01T00:00:00Z")
	seed(t, "stopped-valid-last-used", "active", "2026-08-01T00:00:00Z", nil, "2026-11-21T09:00:00Z")
	seed(t, "stopped-fallback-created", "active", "bad", nil, "2026-08-01T00:00:00Z")
	seed(t, "stopped-error", "error", "2026-08-01T00:00:00Z", nil, "2026-11-21T09:00:00Z")
	seed(t, "pending-old", "pending_test", "2026-08-01T00:00:00Z", nil, "2026-11-21T09:00:00Z")
	seed(t, "recent-success", "active", nil, "2026-11-21T09:30:00Z", "2026-11-21T09:00:00Z")
	seed(t, "exact-hour-success", "active", nil, "2026-11-21T09:00:00.000Z", "2026-11-21T09:00:00Z")

	runner := &Runner{db: db, batchSize: 20}
	candidates, err := runner.loadCandidates(ctx, connectivityPGNowTime)
	if err != nil {
		t.Fatalf("candidate query with malformed activity timestamps: %v", err)
	}
	got := make(map[string]*time.Time, len(candidates))
	for _, candidate := range candidates {
		got[candidate.ID] = candidate.ActivityAt
	}
	wantSelected := map[string]*time.Time{
		"malformed-both":     nil,
		"blank-last-used":    ptrConnectivityPGTime(time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)),
		"offset-last-used":   ptrConnectivityPGTime(time.Date(2026, 11, 21, 9, 30, 0, 0, time.UTC)),
		"pending-old":        ptrConnectivityPGTime(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)),
		"exact-hour-success": ptrConnectivityPGTime(time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)),
	}
	if len(got) != len(wantSelected) {
		t.Fatalf("selected candidates = %v, want %v", got, wantSelected)
	}
	for id, want := range wantSelected {
		actual, ok := got[id]
		if !ok {
			t.Fatalf("candidate %s missing; selected=%v", id, got)
		}
		if want == nil {
			if actual != nil {
				t.Fatalf("%s activityAt=%v, want nil", id, actual)
			}
			continue
		}
		if actual == nil || !actual.Equal(*want) {
			t.Fatalf("%s activityAt=%v, want %v", id, actual, *want)
		}
	}
}

func ptrConnectivityPGTime(value time.Time) *time.Time {
	return &value
}
