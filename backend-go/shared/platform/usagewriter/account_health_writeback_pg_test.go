package usagewriter

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
)

type usageHealthFixture struct {
	t     *testing.T
	db    *sql.DB
	store *PostgresShardStore
	now   time.Time
	seq   int
}

func newUsageHealthFixture(t *testing.T) *usageHealthFixture {
	t.Helper()
	db := openKitPostgresDB(t)
	fixture := &usageHealthFixture{t: t, db: db, now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)}
	fixture.store = NewPostgresShardStore(PostgresShardStoreConfig{
		DB: db, ShardCount: 4,
		Now: func() time.Time { return fixture.now },
	})
	return fixture
}

func (f *usageHealthFixture) nextID(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), f.seq)
}

func (f *usageHealthFixture) setIntervalHours(raw string) {
	f.t.Helper()
	_, err := f.db.ExecContext(context.Background(), `
		INSERT INTO juhe_business.system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'accountHealthCheckIntervalHours', $1, $2)
		ON CONFLICT (system_account_id, key) DO UPDATE SET value_json = EXCLUDED.value_json, updated_at = EXCLUDED.updated_at
	`, raw, f.now.Format(time.RFC3339Nano))
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *usageHealthFixture) dropSettings() {
	f.t.Helper()
	if _, err := f.db.ExecContext(context.Background(), `DROP TABLE juhe_business.system_settings`); err != nil {
		f.t.Fatal(err)
	}
}

func (f *usageHealthFixture) seedAccount(id, status string, background int, lastUsed, lastSuccess, next any, failCount int, failStarted any, authID, sourceID any) {
	f.t.Helper()
	_, err := f.db.ExecContext(context.Background(), `
		INSERT INTO juhe_business.accounts
			(id, status, background_probe_enabled, last_used_at, last_health_success_at, next_health_check_at,
			 health_check_failure_count, health_check_failure_started_at, authorization_instance_authorization_id,
			 authorization_instance_source_account_id, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
	`, id, status, background, lastUsed, lastSuccess, next, failCount, failStarted, authID, sourceID, f.now.Format(time.RFC3339Nano))
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *usageHealthFixture) writeSuccess(accountID string, createdAt time.Time, success bool) {
	f.t.Helper()
	f.writeBatch(map[string]bool{accountID: success}, createdAt)
}

func (f *usageHealthFixture) writeBatch(accounts map[string]bool, createdAt time.Time) {
	f.t.Helper()
	createdText := createdAt.UTC().Format("2006-01-02T15:04:05.000Z")
	inputs := make([]UsageRecordInput, 0, len(accounts))
	for accountID, success := range accounts {
		input := gatewayInput(f.nextID("uw-health"))
		input.ID = f.nextID("usage_" + strings.ReplaceAll(createdAt.Format("20060102"), "-", "") + "_")
		input.CreatedAt = createdText
		input.AccountID = accountID
		input.Success = success
		inputs = append(inputs, input)
	}
	plan, err := BuildWritePlan(context.Background(), inputs, WritePlanOptions{ShardCount: 4}, fixedClock(createdText))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.WriteBatch(context.Background(), plan); err != nil {
		f.t.Fatal(err)
	}
}

type accountHealthRow struct {
	lastUsed    sql.NullString
	lastSuccess sql.NullString
	next        sql.NullString
	updatedAt   sql.NullString
	failCount   int
}

func (f *usageHealthFixture) readAccount(id string) accountHealthRow {
	f.t.Helper()
	var row accountHealthRow
	err := f.db.QueryRowContext(context.Background(), `
		SELECT last_used_at, last_health_success_at, next_health_check_at, updated_at, health_check_failure_count
		FROM juhe_business.accounts WHERE id = $1`, id).
		Scan(&row.lastUsed, &row.lastSuccess, &row.next, &row.updatedAt, &row.failCount)
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func mustParseUsageTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		t.Fatalf("invalid time %q: %v", value, err)
	}
	return parsed
}

func assertWindow(t *testing.T, nextText string, successAt time.Time, base time.Duration) time.Time {
	t.Helper()
	next := mustParseUsageTime(t, nextText)
	earliest := successAt.Add(base)
	latest := earliest.Add(schedulejitter.Window(base))
	if next.Before(earliest) || next.After(latest) {
		t.Fatalf("next=%s outside [%s,%s]", next, earliest, latest)
	}
	return next
}

func TestUsageWriterHealthSuccessWritesAndMonotonicColumns(t *testing.T) {
	f := newUsageHealthFixture(t)
	f.seedAccount("acct-active", "active", 1, nil, nil, nil, 0, nil, nil, nil)
	successAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f.writeSuccess("acct-active", successAt, true)
	row := f.readAccount("acct-active")
	if !row.lastUsed.Valid || row.lastUsed.String != "2026-12-24T12:00:00.000Z" ||
		!row.lastSuccess.Valid || row.lastSuccess.String != "2026-12-24T12:00:00.000Z" {
		t.Fatalf("success side effects = %#v", row)
	}
	assertWindow(t, row.next.String, successAt, time.Hour)
	firstNextText := row.next.String
	if row.updatedAt.String != row.lastUsed.String {
		t.Fatalf("updated_at=%q want last_used=%q", row.updatedAt.String, row.lastUsed.String)
	}

	// Failed request later only moves last_used_at, never health success or next.
	failureAt := successAt.Add(10 * time.Minute)
	f.writeSuccess("acct-active", failureAt, false)
	row = f.readAccount("acct-active")
	if row.lastUsed.String != "2026-12-24T12:10:00.000Z" {
		t.Fatalf("failure last_used_at = %q", row.lastUsed.String)
	}
	if row.lastSuccess.String != "2026-12-24T12:00:00.000Z" || row.next.String != firstNextText {
		t.Fatalf("failure touched health fields: %#v", row)
	}

	// Late replay of an older success does not roll back success or plan.
	f.writeSuccess("acct-active", successAt.Add(-time.Hour), true)
	row = f.readAccount("acct-active")
	if row.lastUsed.String != "2026-12-24T12:10:00.000Z" || row.lastSuccess.String != "2026-12-24T12:00:00.000Z" || row.next.String != firstNextText {
		t.Fatalf("late replay changed columns: %#v", row)
	}
}

func TestUsageWriterHealthSuccessThrottleConditions(t *testing.T) {
	f := newUsageHealthFixture(t)
	successAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	oldSuccess := successAt.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	earliest := successAt.Add(time.Hour)
	latest := earliest.Add(30 * time.Minute)
	within := earliest.Add(123 * time.Millisecond) // inside window but not equal to a likely random offset

	type seed struct {
		id         string
		next       any
		failCount  int
		failStart  any
		wantChange bool
	}
	seeds := []seed{
		{"uw-throttle-missing", nil, 0, nil, true},
		{"uw-throttle-early", earliest.Add(-time.Minute).Format(time.RFC3339Nano), 0, nil, true},
		{"uw-throttle-late", latest.Add(time.Minute).Format(time.RFC3339Nano), 0, nil, true},
		{"uw-throttle-keep", within.Format(time.RFC3339Nano), 0, nil, false},
		{"uw-throttle-count", within.Format(time.RFC3339Nano), 2, nil, true},
		{"uw-throttle-started", within.Format(time.RFC3339Nano), 0, oldSuccess, true},
	}
	accounts := map[string]bool{}
	oldNext := map[string]string{}
	for _, item := range seeds {
		f.seedAccount(item.id, "active", 1, oldSuccess, oldSuccess, item.next, item.failCount, item.failStart, nil, nil)
		accounts[item.id] = true
		if text, ok := item.next.(string); ok {
			oldNext[item.id] = text
		}
	}
	f.writeBatch(accounts, successAt)
	for _, item := range seeds {
		row := f.readAccount(item.id)
		if row.lastSuccess.String != "2026-12-24T12:00:00.000Z" {
			t.Fatalf("%s success timestamp not updated: %#v", item.id, row)
		}
		next := assertWindow(t, row.next.String, successAt, time.Hour)
		if item.wantChange {
			if next.Equal(within) {
				t.Fatalf("%s next should have been refreshed", item.id)
			}
		} else if row.next.String != oldNext[item.id] {
			t.Fatalf("%s next should stay within window: got %s want %s", item.id, row.next.String, oldNext[item.id])
		}
	}
}

func TestUsageWriterHealthSuccessSettingsFailureAndCache(t *testing.T) {
	f := newUsageHealthFixture(t)
	successAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	f.seedAccount("uw-settings", "active", 1, nil, nil, nil, 0, nil, nil, nil)
	f.setIntervalHours(`"invalid"`)
	f.writeSuccess("uw-settings", successAt, true)
	row := f.readAccount("uw-settings")
	if row.lastUsed.String != "2026-12-24T12:00:00.000Z" {
		t.Fatalf("invalid setting must still update last_used_at: %#v", row)
	}
	if row.lastSuccess.Valid || row.next.Valid {
		t.Fatalf("invalid setting must skip both health fields: %#v", row)
	}

	// A valid setting later is read (invalid value was not cached) and uses base 2h.
	f.setIntervalHours(`2`)
	second := successAt.Add(2 * time.Hour)
	f.writeSuccess("uw-settings", second, true)
	row = f.readAccount("uw-settings")
	if row.lastSuccess.Valid != true || row.lastSuccess.String != "2026-12-24T14:00:00.000Z" {
		t.Fatalf("success after valid setting=%#v", row)
	}
	next := assertWindow(t, row.next.String, second, 2*time.Hour)
	// Setting is cached for 60s: changing to 5h within the TTL still uses 2h.
	f.setIntervalHours(`5`)
	third := second.Add(3 * time.Hour)
	f.writeSuccess("uw-settings", third, true)
	row = f.readAccount("uw-settings")
	next3 := assertWindow(t, row.next.String, third, 2*time.Hour)
	if !next3.After(next) {
		t.Fatalf("cached setting should keep 2h base")
	}
	f.now = f.now.Add(61 * time.Second)
	fourth := third.Add(3 * time.Hour)
	f.writeSuccess("uw-settings", fourth, true)
	row = f.readAccount("uw-settings")
	assertWindow(t, row.next.String, fourth, 5*time.Hour)

	// Dropped settings table: read failure skips both health fields but updates last_used_at.
	f.seedAccount("uw-settings-drop", "active", 1, nil, nil, nil, 0, nil, nil, nil)
	f.now = f.now.Add(2 * time.Minute)
	f.dropSettings()
	fifth := fourth.Add(6 * time.Hour)
	f.writeSuccess("uw-settings-drop", fifth, true)
	row = f.readAccount("uw-settings-drop")
	if row.lastUsed.String != fifth.Format("2006-01-02T15:04:05.000Z") || row.lastSuccess.Valid || row.next.Valid {
		t.Fatalf("settings read failure must skip health fields: %#v", row)
	}
}

func TestUsageWriterHealthSuccessStateAndAuthorizationGuards(t *testing.T) {
	f := newUsageHealthFixture(t)
	successAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	old := successAt.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	oldNext := successAt.Add(-47 * time.Hour).Format(time.RFC3339Nano)

	f.seedAccount("uw-manual", "active", 0, nil, old, oldNext, 0, nil, nil, nil)
	f.seedAccount("uw-pending", "pending_test", 1, nil, old, oldNext, 0, nil, nil, nil)
	// Authorization instance: own switch is off but source is on -> effective on.
	f.seedAccount("uw-source-on", "active", 1, nil, nil, nil, 0, nil, nil, nil)
	f.seedAccount("uw-instance-on", "active", 0, nil, nil, nil, 0, nil, "auth-1", "uw-source-on")
	// Authorization instance: own switch is on but source is off -> effective off.
	f.seedAccount("uw-source-off", "active", 0, nil, nil, nil, 0, nil, nil, nil)
	f.seedAccount("uw-instance-off", "active", 1, nil, old, oldNext, 0, nil, "auth-2", "uw-source-off")

	f.writeBatch(map[string]bool{
		"uw-manual": true, "uw-pending": true, "uw-instance-on": true, "uw-instance-off": true,
	}, successAt)
	for _, id := range []string{"uw-manual", "uw-pending", "uw-instance-off"} {
		row := f.readAccount(id)
		if row.lastUsed.String != "2026-12-24T12:00:00.000Z" {
			t.Fatalf("%s last_used not updated: %#v", id, row)
		}
		if row.lastSuccess.String != old || row.next.String != oldNext {
			t.Fatalf("%s health fields must stay unchanged: %#v", id, row)
		}
	}
	instance := f.readAccount("uw-instance-on")
	if instance.lastUsed.String != "2026-12-24T12:00:00.000Z" ||
		instance.lastSuccess.String != "2026-12-24T12:00:00.000Z" {
		t.Fatalf("effective-on authorization instance must write own health fields: %#v", instance)
	}
	assertWindow(t, instance.next.String, successAt, time.Hour)
	source := f.readAccount("uw-source-on")
	if source.lastUsed.Valid || source.lastSuccess.Valid || source.next.Valid {
		t.Fatalf("authorization instance must not write source row: %#v", source)
	}
}

func TestUsageWriterHealthSuccessAcceptsOffsetTimestampAndRejectsMalformed(t *testing.T) {
	f := newUsageHealthFixture(t)
	f.seedAccount("uw-offset", "active", 1, nil, nil, nil, 0, nil, nil, nil)
	// 20:00+08:00 == 12:00Z; BuildWritePlan normalizes createdAt to UTC millis.
	input := gatewayInput(f.nextID("uw-offset"))
	input.ID = f.nextID("usage_offset_")
	const offsetCreated = "2026-12-24T20:00:00+08:00"
	input.CreatedAt = offsetCreated
	input.AccountID = "uw-offset"
	input.Success = true
	plan, err := BuildWritePlan(context.Background(), []UsageRecordInput{input}, WritePlanOptions{ShardCount: 4}, fixedClock(offsetCreated))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.WriteBatch(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	row := f.readAccount("uw-offset")
	const normalized = "2026-12-24T12:00:00.000Z"
	if row.lastUsed.String != normalized || row.lastSuccess.String != normalized {
		t.Fatalf("offset createdAt must normalize to UTC millis: %#v", row)
	}
	successAt := mustParseUsageTime(t, row.lastSuccess.String)
	assertWindow(t, row.next.String, successAt, time.Hour)

	f.seedAccount("uw-bad-success", "active", 1, nil, nil, nil, 0, nil, nil, nil)
	// Direct plan mutation: valid lastUsedAt but malformed health success timestamp.
	input = gatewayInput(f.nextID("uw-bad"))
	input.ID = f.nextID("usage_bad_")
	input.CreatedAt = "2026-12-24T13:00:00.000Z"
	input.AccountID = "uw-bad-success"
	input.Success = true
	plan, err = BuildWritePlan(context.Background(), []UsageRecordInput{input}, WritePlanOptions{ShardCount: 4}, fixedClock(input.CreatedAt))
	if err != nil {
		t.Fatal(err)
	}
	plan.RowsByShard[0].Rows[0].AccountHealthSuccessAt = "not-a-time"
	if _, err := f.store.WriteBatch(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	row = f.readAccount("uw-bad-success")
	if row.lastUsed.String != "2026-12-24T13:00:00.000Z" || row.lastSuccess.Valid || row.next.Valid {
		t.Fatalf("malformed successAt must only update last_used_at: %#v", row)
	}
}
