package usagewriter

import (
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

func TestSortedSideEffectAccountIDsUnionsAndSorts(t *testing.T) {
	got := sortedSideEffectAccountIDs(
		map[string]string{"b": "x", "a": "y"},
		map[string]string{"c": "z", "a": "w"},
	)
	if strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("ids=%v want [a b c]", got)
	}
}

func TestHealthIntervalCacheTTLAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cache := &healthIntervalCache{ttl: time.Minute, now: func() time.Time { return now }}
	if _, ok := cache.get(); ok {
		t.Fatal("empty cache must miss")
	}
	cache.put(2 * time.Hour)
	if interval, ok := cache.get(); !ok || interval != 2*time.Hour {
		t.Fatalf("cached interval=%s ok=%v", interval, ok)
	}
	now = now.Add(59 * time.Second)
	if _, ok := cache.get(); !ok {
		t.Fatal("entry must remain valid before TTL")
	}
	now = now.Add(time.Second)
	if _, ok := cache.get(); ok {
		t.Fatal("entry must expire at TTL boundary")
	}
	var nilCache *healthIntervalCache
	if _, ok := nilCache.get(); ok {
		t.Fatal("nil cache must miss")
	}
	nilCache.put(time.Hour)
}

func TestNextSuccessTextUsesNonNegativeWindow(t *testing.T) {
	successAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	const base = 2 * time.Hour
	window := schedulejitter.Window(base)
	for i := 0; i < 50; i++ {
		text := nextSuccessText(base, successAt)
		if text == "" {
			t.Fatal("fresh success must schedule next")
		}
		next, ok := timefmt.ParseRFC3339Instant(text)
		if !ok {
			t.Fatalf("next text invalid: %q", text)
		}
		earliest := successAt.Add(base)
		latest := earliest.Add(window)
		if next.Before(earliest) || next.After(latest) {
			t.Fatalf("next=%s outside [%s,%s]", next, earliest, latest)
		}
	}
}

func TestMergedAccountHealthSuccessSQLGuards(t *testing.T) {
	sql := mergedAccountHealthSuccessSQL
	for _, want := range []string{
		"UPDATE juhe_business.accounts AS a SET",
		"last_used_at = CASE WHEN",
		"last_health_success_at = CASE WHEN",
		"next_health_check_at = CASE WHEN",
		"a.status = 'active'",
		"a.authorization_instance_authorization_id IS NULL THEN a.background_probe_enabled",
		"COALESCE((SELECT source.background_probe_enabled FROM juhe_business.accounts AS source",
		"a.health_check_failure_count > 0",
		"TRIM(a.health_check_failure_started_at), '') <> ''",
		"pg_input_is_valid",
		"$1::text", "$2::timestamptz", "$3", "$4", "$5::text", "$6::timestamptz", "$7::timestamptz", "$8::timestamptz", "$9::text",
		"WHERE a.id = $4",
		"AND a.deleted_at IS NULL",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("merged SQL missing %q", want)
		}
	}
	for _, param := range []string{"$10", "$11"} {
		if strings.Contains(sql, param) {
			t.Fatalf("merged SQL unexpectedly references %s", param)
		}
	}
	if n := strings.Count(sql, "pg_input_is_valid"); n < 3 {
		t.Fatalf("merged SQL safe timestamp guards=%d, want >=3", n)
	}
}
