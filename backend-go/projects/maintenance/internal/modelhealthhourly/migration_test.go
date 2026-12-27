package modelhealthhourly

import (
	"context"
	"database/sql"
	"testing"

	hourly "github.com/huanminabc/juhe-ai/backend-go-platform/modelhealthhourly"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestRevision56ModelHourEvidence(t *testing.T) {
	ctx := context.Background()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS juhe_business;
			CREATE TABLE juhe_business.accounts (id text PRIMARY KEY);
			INSERT INTO juhe_business.accounts VALUES ('a');
			CREATE TABLE juhe_business.system_settings (system_account_id text, key text, value_json text);
			INSERT INTO juhe_business.system_settings VALUES ('sys_admin','usageStatsTimezone','"Asia/Kathmandu"')`)
		return err
	})
	if ready, err := Rev56Satisfied(ctx, db); err != nil || ready {
		t.Fatalf("before migration ready=%v err=%v", ready, err)
	}
	for range 2 {
		if _, err := Rev56Apply(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := Rev56Verify(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	fact := hourly.Fact{AccountID: "a", ClientModel: "A", ClientEndpointFamily: "responses",
		FinalUpstreamModel: "upstream-a", UpstreamEndpointMode: "responses_json"}
	record := func(stamp, status string) {
		t.Helper()
		fact.ObservedAt, fact.Status = stamp, status
		fact.ReasonCode, fact.Reason = "verification_failure", "验证失败"
		if err := hourly.Record(ctx, tx, fact); err != nil {
			t.Fatal(err)
		}
	}
	record("2026-12-26T23:30:01.123456Z", "unavailable")
	record("2026-12-26T23:28:01Z", "available")
	record("2026-12-26T23:30:01.123456Z", "available")
	record("2026-12-26T23:33:01Z", "usage_success")
	var matched int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.account_model_health_hourly
		WHERE stat_hour='2026-12-27T05' AND check_status='failure' AND reason_code='verification_failure'
		AND last_checked_at='2026-12-26T23:30:01.123456Z' AND last_success_at='2026-12-26T23:33:01Z'`).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("out-of-order observations matched=%d err=%v", matched, err)
	}
	record("2026-12-26T23:34:01Z", "available")
	fact.UpstreamEndpointMode = "responses_sse"
	record("2026-12-26T23:35:01Z", "usage_success")
	record("2026-12-27T00:15:00Z", "usage_success")
	var total, checks int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), count(check_status) FILTER (WHERE check_status='success' AND reason IS NULL)
		FROM juhe_business.account_model_health_hourly`).Scan(&total, &checks); err != nil || total != 3 || checks != 1 {
		t.Fatalf("hour/path separation total=%d checks=%d err=%v", total, checks, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.account_model_health_hourly`).Scan(&total); err != nil || total != 0 {
		t.Fatalf("rolled-back evidence total=%d err=%v", total, err)
	}
}
