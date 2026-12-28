package main

import (
	"strings"
	"testing"
	"time"
)

func TestModelActivityUsageSQLUsesSystemAccountOwnership(t *testing.T) {
	if !strings.Contains(modelActivityUsageSQL, "a.system_account_id=u.system_account_id") {
		t.Fatal("model activity query must bind usage rows to the owning system account")
	}
	if !strings.Contains(modelActivityUsageSQL, "u.traffic_source='gateway'") ||
		!strings.Contains(modelActivityUsageSQL, "u.model IS NOT NULL") ||
		!strings.Contains(modelActivityUsageSQL, "u.model = ANY($2::text[])") {
		t.Fatal("model activity query must retain gateway/model predicates")
	}
}

func TestPostgresTextArrayLiteralEscapesValues(t *testing.T) {
	if got, want := postgresTextArrayLiteral([]string{"m", `a\\b`, `a"b`}), `{"m","a\\\\b","a\"b"}`; got != want {
		t.Fatalf("array literal = %q, want %q", got, want)
	}
}

func TestModelHealthScheduleEvidence(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	for _, sample := range []struct {
		raw   any
		want  string
		retry bool
	}{
		{nil, "dormant", false},
		{`{"phase":"DORMANT"}`, "dormant", false},
		{`{"phase":"OPEN","retryAtMs":1700000000100}`, "waiting", true},
		{`{"phase":"OPEN","retryAtMs":1699999999999}`, "waiting", false},
		{`{"phase":"HALF_OPEN","probeLease":{"leaseUntilMs":1700000000100}}`, "verifying", false},
		{`{"phase":"HALF_OPEN","probeLease":{"leaseUntilMs":1699999999999}}`, "waiting", false},
		{`{"phase":"unsupported"}`, "", false},
	} {
		got, err := recoverySchedule(sample.raw, now)
		if err != nil || got.Status != sample.want || (got.EligibleAt != nil) != sample.retry {
			t.Fatalf("schedule for %v: %+v err %v", sample.raw, got, err)
		}
	}
	if _, err := recoverySchedule("broken", now); err == nil {
		t.Fatal("corrupt facts cannot imply stopped recovery")
	}
}
