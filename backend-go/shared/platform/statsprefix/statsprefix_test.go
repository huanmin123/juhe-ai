package statsprefix

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

const prefixTestDDL = `
CREATE SCHEMA IF NOT EXISTS juhe_stats;
CREATE TABLE juhe_stats.usage_stats_daily (
  system_account_id text NOT NULL,
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  stat_date text NOT NULL,
  request_count bigint NOT NULL DEFAULT 0,
  input_tokens bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cache_read_tokens bigint NOT NULL DEFAULT 0,
  cache_read_cost_usd double precision NOT NULL DEFAULT 0,
  cache_write_tokens bigint NOT NULL DEFAULT 0,
  cache_write_1h_tokens bigint NOT NULL DEFAULT 0,
  cache_write_cost_usd double precision NOT NULL DEFAULT 0,
  thinking_tokens bigint NOT NULL DEFAULT 0,
  input_image_tokens bigint NOT NULL DEFAULT 0,
  output_image_tokens bigint NOT NULL DEFAULT 0,
  input_audio_tokens bigint NOT NULL DEFAULT 0,
  output_audio_tokens bigint NOT NULL DEFAULT 0,
  tts_input_chars bigint NOT NULL DEFAULT 0,
  audio_input_seconds double precision NOT NULL DEFAULT 0,
  output_video_seconds double precision NOT NULL DEFAULT 0,
  total_cost_usd double precision NOT NULL DEFAULT 0,
  last_used_at text,
  updated_at text NOT NULL,
  PRIMARY KEY (system_account_id, scope_type, scope_id, stat_date)
);
CREATE TABLE juhe_stats.usage_scope_daily_prefix (
  system_account_id text NOT NULL,
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  stat_date text NOT NULL,
  request_count bigint NOT NULL DEFAULT 0,
  input_tokens bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cache_read_tokens bigint NOT NULL DEFAULT 0,
  cache_read_cost_usd double precision NOT NULL DEFAULT 0,
  cache_write_tokens bigint NOT NULL DEFAULT 0,
  cache_write_1h_tokens bigint NOT NULL DEFAULT 0,
  cache_write_cost_usd double precision NOT NULL DEFAULT 0,
  thinking_tokens bigint NOT NULL DEFAULT 0,
  input_image_tokens bigint NOT NULL DEFAULT 0,
  output_image_tokens bigint NOT NULL DEFAULT 0,
  input_audio_tokens bigint NOT NULL DEFAULT 0,
  output_audio_tokens bigint NOT NULL DEFAULT 0,
  tts_input_chars bigint NOT NULL DEFAULT 0,
  audio_input_seconds double precision NOT NULL DEFAULT 0,
  output_video_seconds double precision NOT NULL DEFAULT 0,
  total_cost_usd double precision NOT NULL DEFAULT 0,
  last_used_at text,
  updated_at text NOT NULL,
  PRIMARY KEY (system_account_id, scope_type, scope_id, stat_date)
);
CREATE TABLE juhe_stats.usage_scope_daily_prefix_dirty (
  system_account_id text NOT NULL,
  scope_type text NOT NULL,
  scope_id text NOT NULL,
  min_changed_date text NOT NULL,
  generation bigint NOT NULL DEFAULT 1,
  first_dirty_at text NOT NULL,
  updated_at text NOT NULL,
  PRIMARY KEY (system_account_id, scope_type, scope_id)
);
`

func newPrefixTestStore(t *testing.T) (*sql.DB, *Store, string) {
	t.Helper()
	db := pgtestkit.New(t, func(_ context.Context, db *sql.DB) error {
		_, err := db.Exec(prefixTestDDL)
		return err
	})
	return db, NewStore(db), "2026-12-05"
}

func seedDaily(t *testing.T, db *sql.DB, day string, requests int, lastUsed string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO juhe_stats.usage_stats_daily
		(system_account_id, scope_type, scope_id, stat_date, request_count, input_tokens, output_tokens, total_cost_usd, last_used_at, updated_at)
		VALUES ('sys', 'caller_account', 'acct', $1, $2::bigint, $2::bigint * 10, $2::bigint * 5, $2::double precision * 0.5, $3, $1 || 'T00:00:00Z')
		ON CONFLICT (system_account_id, scope_type, scope_id, stat_date) DO UPDATE SET
		  request_count = excluded.request_count, input_tokens = excluded.input_tokens,
		  output_tokens = excluded.output_tokens, total_cost_usd = excluded.total_cost_usd,
		  last_used_at = excluded.last_used_at, updated_at = excluded.updated_at`,
		day, requests, nullString(lastUsed))
	if err != nil {
		t.Fatal(err)
	}
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func TestBackfillAndRangeFormula(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	for i := 0; i < 10; i++ {
		day := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("2006-01-02")
		seedDaily(t, db, day, i+1, day+"T10:00:00Z")
	}
	result, err := store.Backfill(context.Background(), today, "2026-12-05T00:00:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	if result.Scopes != 1 || result.Rows != RetentionDays {
		t.Fatalf("backfill result = %+v", result)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM juhe_stats.usage_scope_daily_prefix WHERE scope_type='caller_account' AND scope_id='acct'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != RetentionDays {
		t.Fatalf("prefix rows = %d want %d", count, RetentionDays)
	}
	// 2026-11-25..2026-12-04 的请求数 1..10；2026-12-05 为 0。
	assertRangeRequests(t, db, "2026-11-25", "2026-12-04", 55)
	assertRangeRequests(t, db, "2026-11-28", "2026-12-04", 49)
	assertRangeRequests(t, db, "2026-12-04", "2026-12-04", 10)
	assertRangeRequests(t, db, "2026-12-05", "2026-12-05", 0)

	var lastUsed sql.NullString
	if err := db.QueryRow(`SELECT last_used_at FROM juhe_stats.usage_scope_daily_prefix
		WHERE scope_id='acct' AND stat_date='2026-12-04'`).Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if !lastUsed.Valid || lastUsed.String != "2026-12-04T10:00:00Z" {
		t.Fatalf("last_used_at = %+v", lastUsed)
	}
}

func assertRangeRequests(t *testing.T, db *sql.DB, start, end string, want int) {
	t.Helper()
	anchor, err := PreviousDate(start)
	if err != nil {
		t.Fatal(err)
	}
	var got int
	err = db.QueryRow(`SELECT p.request_count - a.request_count
		FROM juhe_stats.usage_scope_daily_prefix p
		JOIN juhe_stats.usage_scope_daily_prefix a
		  ON a.system_account_id=p.system_account_id AND a.scope_type=p.scope_type
		 AND a.scope_id=p.scope_id AND a.stat_date=$1
		WHERE p.system_account_id='sys' AND p.scope_type='caller_account' AND p.scope_id='acct' AND p.stat_date=$2`,
		anchor, end).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("range %s..%s request_count = %d want %d", start, end, got, want)
	}
}

func TestDirtyRefreshAndGenerationCAS(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, "2026-12-01", 5, "2026-12-01T10:00:00Z")
	if _, err := store.Backfill(context.Background(), today, "2026-12-05T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	seedDaily(t, db, "2026-12-02", 7, "2026-12-02T11:00:00Z")
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','acct','2026-12-02',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	dirty, err := store.ClaimDirty(context.Background(), today, 10)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("claim = %+v err=%v", dirty, err)
	}
	if oldest, err := store.OldestDueDirtyDate(context.Background(), today); err != nil || oldest != "2026-12-02" {
		t.Fatalf("oldest dirty = %q err=%v", oldest, err)
	}
	if _, err := store.RefreshScope(context.Background(), dirty[0].Scope, dirty[0].MinChangedDate, today, "2026-12-05T01:00:00Z"); err != nil {
		t.Fatal(err)
	}
	// 模拟刷新后又有新写入：generation 已变，CAS 删除不应命中。
	if _, err := db.Exec(`UPDATE juhe_stats.usage_scope_daily_prefix_dirty SET generation=2 WHERE scope_id='acct'`); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteDirty(context.Background(), dirty); err != nil {
		t.Fatal(err)
	}
	remaining, err := store.CountDirty(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("dirty remaining = %d want 1 (generation CAS)", remaining)
	}
	assertRangeRequests(t, db, "2026-12-01", "2026-12-02", 12)
}

func TestDeferDirtyGenerationCAS(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, _ := newPrefixTestStore(t)
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','acct','2026-12-01',2,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	dirty := DirtyScope{
		Scope:          Scope{SystemAccountID: "sys", ScopeType: "caller_account", ScopeID: "acct"},
		MinChangedDate: "2026-12-01",
		Generation:     1,
	}
	updated, err := store.DeferDirty(context.Background(), dirty, "2026-12-06", "2026-12-05T01:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if updated {
		t.Fatal("旧 generation 不应命中推迟 CAS")
	}
	dirty.Generation = 2
	updated, err = store.DeferDirty(context.Background(), dirty, "2026-12-06", "2026-12-05T01:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !updated {
		t.Fatal("当前 generation 应命中推迟 CAS")
	}
	var minDate string
	var generation int64
	if err := db.QueryRow(`SELECT min_changed_date, generation FROM juhe_stats.usage_scope_daily_prefix_dirty
		WHERE scope_id='acct'`).Scan(&minDate, &generation); err != nil {
		t.Fatal(err)
	}
	if minDate != "2026-12-06" || generation != 3 {
		t.Fatalf("deferred = %s generation=%d", minDate, generation)
	}
}

func TestClaimDirtyDefersFutureDates(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, "2026-12-01", 5, "2026-12-01T10:00:00Z")
	// 上游时间戳超前：12-06 的日桶已经聚合出来，但统计今日仍是 12-05。
	// 回填只重建 12-05 及以前的窗口，未来脏标记必须保留到 12-06。
	seedDaily(t, db, "2026-12-06", 7, "2026-12-06T10:00:00Z")
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','acct','2026-12-06',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Backfill(context.Background(), today, "2026-12-05T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	dirty, err := store.ClaimDirty(context.Background(), today, 10)
	if err != nil || len(dirty) != 0 {
		t.Fatalf("future dirty should be deferred: %+v err=%v", dirty, err)
	}
	if remaining, err := store.CountDirty(context.Background()); err != nil || remaining != 1 {
		t.Fatalf("future dirty remaining = %d err=%v", remaining, err)
	}
	// 次日成为统计今日后领取并刷新，12-06 的范围值必须包含当天日桶。
	dirty, err = store.ClaimDirty(context.Background(), "2026-12-06", 10)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("claim tomorrow = %+v err=%v", dirty, err)
	}
	if _, err := store.RefreshScope(context.Background(), dirty[0].Scope, dirty[0].MinChangedDate, "2026-12-06", "2026-12-06T01:00:00Z"); err != nil {
		t.Fatal(err)
	}
	assertRangeRequests(t, db, "2026-12-06", "2026-12-06", 7)
}
func TestRollForwardAndIncompleteCheck(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, "2026-12-01", 5, "2026-12-01T10:00:00Z")
	if _, err := store.Backfill(context.Background(), today, "2026-12-05T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM juhe_stats.usage_scope_daily_prefix WHERE stat_date=$1`, today); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RollForward(context.Background(), today, "2026-12-05T01:00:00Z"); err != nil {
		t.Fatal(err)
	}
	assertRangeRequests(t, db, "2026-12-05", "2026-12-05", 0)
	incomplete, err := store.ListIncompleteScopes(context.Background(), today, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(incomplete) != 0 {
		t.Fatalf("incomplete scopes = %+v", incomplete)
	}
}

func TestVerifyReportsIncomplete(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, "2026-12-01", 5, "")
	if _, err := store.Backfill(context.Background(), today, "2026-12-05T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM juhe_stats.usage_scope_daily_prefix WHERE stat_date='2026-12-03'`); err != nil {
		t.Fatal(err)
	}
	verification, err := store.Verify(context.Background(), today)
	if err != nil {
		t.Fatal(err)
	}
	if verification.ActiveScopes != 1 || verification.PrefixScopes != 1 || verification.MissingAnchors != 1 {
		t.Fatalf("verification = %+v", verification)
	}
}

func TestIncompleteScopesDetectDailyOnlyScope(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, "2026-12-01", 5, "")
	// 前缀表完全为空（回填遗漏/被清空）时，完整性检查必须从日桶发现
	// 活跃 scope；只看前缀表的实现会返回空集合，让该 scope 永久被读面排除。
	incomplete, err := store.ListIncompleteScopes(context.Background(), today, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(incomplete) != 1 || incomplete[0].ScopeID != "acct" {
		t.Fatalf("incomplete scopes = %+v", incomplete)
	}
	verification, err := store.Verify(context.Background(), today)
	if err != nil {
		t.Fatal(err)
	}
	if verification.ActiveScopes != 1 || verification.PrefixScopes != 0 || verification.MissingAnchors != 1 {
		t.Fatalf("verification = %+v", verification)
	}
}

func TestIncompleteScopesIgnoreDirtyPendingScope(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, "2026-12-01", 5, "")
	// 聚合与日桶写入同事务打脏：新 scope 在下一轮脏刷新会被全量补齐，
	// 不应在启动校验里被误报为缺行（在线流量下会持续产生瞬时假告警）。
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','acct','2026-12-01',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	incomplete, err := store.ListIncompleteScopes(context.Background(), today, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(incomplete) != 0 {
		t.Fatalf("dirty pending scope should not be incomplete: %+v", incomplete)
	}
	verification, err := store.Verify(context.Background(), today)
	if err != nil {
		t.Fatal(err)
	}
	if verification.ActiveScopes != 1 || verification.PrefixScopes != 0 || verification.MissingAnchors != 0 {
		t.Fatalf("verification = %+v", verification)
	}
}

func TestFutureDirtyDoesNotMaskMissingCurrentPrefix(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db, store, today := newPrefixTestStore(t)
	seedDaily(t, db, today, 5, "")
	seedDaily(t, db, "2026-12-06", 1, "")
	// 未来日期脏行只表示未来日桶待并入，不代表今日前缀可以缺失；今日缺行
	// 必须仍被完整性检查发现并重建，否则该 scope 的当前范围查询会持续被
	// INNER JOIN 排除，直到未来日期到达。
	if _, err := db.Exec(`INSERT INTO juhe_stats.usage_scope_daily_prefix_dirty
		(system_account_id, scope_type, scope_id, min_changed_date, generation, first_dirty_at, updated_at)
		VALUES ('sys','caller_account','acct','2026-12-06',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	incomplete, err := store.ListIncompleteScopes(context.Background(), today, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(incomplete) != 1 {
		t.Fatalf("未来脏行不得掩盖今日缺行: %+v", incomplete)
	}
	verification, err := store.Verify(context.Background(), today)
	if err != nil {
		t.Fatal(err)
	}
	if verification.ActiveScopes != 1 || verification.PrefixScopes != 0 || verification.MissingAnchors != 1 {
		t.Fatalf("verification = %+v", verification)
	}
}

func TestWindowStartCoversMaxRangeAnchor(t *testing.T) {
	start, err := WindowStart("2026-12-05")
	if err != nil {
		t.Fatal(err)
	}
	if start != "2026-11-01" {
		t.Fatalf("window start = %s", start)
	}
	anchor, _ := PreviousDate("2026-11-05")
	if anchor < start {
		t.Fatalf("max range anchor %s outside window %s", anchor, start)
	}
}
