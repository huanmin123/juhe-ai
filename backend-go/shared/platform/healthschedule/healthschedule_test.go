package healthschedule

import (
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
)

func TestEffectiveIntervalBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	activity := func(age time.Duration) *time.Time {
		value := now.Add(-age)
		return &value
	}
	tests := []struct {
		name    string
		base    time.Duration
		age     time.Duration
		want    time.Duration
		stopped bool
	}{
		{name: "fresh", base: time.Hour, age: 0, want: time.Hour},
		{name: "one day exact", base: time.Hour, age: 24 * time.Hour, want: time.Hour},
		{name: "just over one day", base: time.Hour, age: 24*time.Hour + time.Second, want: 2 * time.Hour},
		{name: "three days exact", base: time.Hour, age: 3 * 24 * time.Hour, want: 2 * time.Hour},
		{name: "just over three days", base: time.Hour, age: 3*24*time.Hour + time.Second, want: 4 * time.Hour},
		{name: "seven days exact", base: time.Hour, age: 7 * 24 * time.Hour, want: 4 * time.Hour},
		{name: "just over seven days", base: time.Hour, age: 7*24*time.Hour + time.Second, want: 8 * time.Hour},
		{name: "fourteen days exact", base: time.Hour, age: 14 * 24 * time.Hour, want: 8 * time.Hour},
		{name: "just over fourteen days", base: time.Hour, age: 14*24*time.Hour + time.Second, want: 12 * time.Hour},
		{name: "thirty days exact", base: time.Hour, age: 30 * 24 * time.Hour, want: 12 * time.Hour},
		{name: "just over thirty days", base: time.Hour, age: 30*24*time.Hour + time.Second, want: 24 * time.Hour},
		{name: "ninety days exact", base: time.Hour, age: 90 * 24 * time.Hour, want: 24 * time.Hour},
		{name: "just over ninety days", base: time.Hour, age: 90*24*time.Hour + time.Second, want: time.Hour, stopped: true},
		{name: "base larger than tiers", base: 48 * time.Hour, age: 60 * 24 * time.Hour, want: 48 * time.Hour},
		{name: "base floor", base: 10 * time.Minute, age: 0, want: time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, stopped := EffectiveInterval(tc.base, activity(tc.age), now)
			if got != tc.want || stopped != tc.stopped {
				t.Fatalf("EffectiveInterval=%s stopped=%v, want %s stopped=%v", got, stopped, tc.want, tc.stopped)
			}
		})
	}
}

func TestEffectiveIntervalMissingActivityFallsBackToBase(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	got, stopped := EffectiveInterval(6*time.Hour, nil, now)
	if got != 6*time.Hour || stopped {
		t.Fatalf("nil activity got=%s stopped=%v", got, stopped)
	}
	zero := time.Time{}
	got, stopped = EffectiveInterval(6*time.Hour, &zero, now)
	if got != 6*time.Hour || stopped {
		t.Fatalf("zero activity got=%s stopped=%v", got, stopped)
	}
	got, stopped = EffectiveInterval(0, nil, now)
	if got != time.Hour || stopped {
		t.Fatalf("zero base got=%s stopped=%v", got, stopped)
	}
}

func TestIsRecentSuccessStrictBoundary(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	exact := now.Add(-RecentSuccessWindow)
	if IsRecentSuccess(&exact, now) {
		t.Fatal("exact one-hour boundary must not skip")
	}
	newer := exact.Add(time.Nanosecond)
	if !IsRecentSuccess(&newer, now) {
		t.Fatal("success newer than one hour must skip")
	}
	older := exact.Add(-time.Nanosecond)
	if IsRecentSuccess(&older, now) {
		t.Fatal("success older than one hour must not skip")
	}
	if IsRecentSuccess(nil, now) {
		t.Fatal("nil success must not skip")
	}
}

func TestNextSuccessAtBoundsAndStop(t *testing.T) {
	successAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	activity := successAt
	for i := 0; i < 100; i++ {
		next, stopped := NextSuccessAt(2*time.Hour, &activity, successAt)
		if stopped || next == nil {
			t.Fatal("fresh activity must not stop")
		}
		window := schedulejitter.Window(2 * time.Hour)
		if next.Before(successAt.Add(2*time.Hour)) || next.After(successAt.Add(2*time.Hour+window)) {
			t.Fatalf("next=%s outside [%s,%s]", next, successAt.Add(2*time.Hour), successAt.Add(2*time.Hour+window))
		}
	}
	old := successAt.Add(-StopAfter - time.Second)
	next, stopped := NextSuccessAt(time.Hour, &old, successAt)
	if !stopped || next != nil {
		t.Fatalf("over 90d next=%v stopped=%v, want nil/true", next, stopped)
	}
}

func TestSQLExpressionsAreGuarded(t *testing.T) {
	ts := SQLTimestamp("a.last_health_success_at")
	for _, want := range []string{"CASE WHEN", "~ '" + RFC3339Pattern + "'", "pg_input_is_valid", "::timestamptz", "ELSE NULL END"} {
		if !strings.Contains(ts, want) {
			t.Fatalf("SQLTimestamp missing %q: %s", want, ts)
		}
	}
	activity := SQLActivityAt("a")
	if !strings.Contains(activity, "a.last_used_at") || !strings.Contains(activity, "a.created_at") || !strings.Contains(activity, "COALESCE") {
		t.Fatalf("SQLActivityAt unexpected: %s", activity)
	}
	recent := SQLRecentSuccess("a", "$1")
	if !strings.Contains(recent, "a.last_health_success_at") || !strings.Contains(recent, "interval '1 hour'") || !strings.Contains(recent, "::timestamptz") {
		t.Fatalf("SQLRecentSuccess unexpected: %s", recent)
	}
	stopped := SQLActivityStopped("a", "$1")
	if !strings.Contains(stopped, "IS NOT NULL") || !strings.Contains(stopped, "interval '90 days'") {
		t.Fatalf("SQLActivityStopped unexpected: %s", stopped)
	}
}
