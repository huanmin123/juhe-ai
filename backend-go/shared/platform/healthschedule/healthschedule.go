// Package healthschedule defines the shared activity-tiered scheduling policy
// for account health checks. Both the J1 model health channel and the
// connectivity health channel use these rules; persistence paths use the SQL
// helpers to compare text timestamps without letting malformed rows fail a
// candidate query.
package healthschedule

import (
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
)

const (
	// DefaultBaseInterval is the default base interval when
	// accountHealthCheckIntervalHours is missing.
	DefaultBaseInterval = time.Hour
	// MinInterval is the floor for every effective success interval.
	MinInterval = time.Hour
	// RecentSuccessWindow is the window in which a success signal skips normal
	// active probing. The comparison is strict: exactly one hour does not skip.
	RecentSuccessWindow = time.Hour
	// StopAfter is the inactivity threshold after which proactive probing
	// stops. The comparison is strict: exactly 90 days stays in the 24h tier.
	StopAfter = 90 * 24 * time.Hour
)

const (
	day = 24 * time.Hour

	// RFC3339Pattern matches the timestamp shapes accepted by timefmt:
	// uppercase T/Z, optional fractional seconds, or a numeric offset.
	RFC3339Pattern = `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`
)

// NormalizeBase enforces the one-hour floor and the default for non-positive
// values.
func NormalizeBase(base time.Duration) time.Duration {
	if base < MinInterval {
		return MinInterval
	}
	return base
}

// EffectiveInterval returns the tiered success interval for an account row and
// whether proactive probing is stopped. A missing activity timestamp falls
// back to the base interval without stopping. The base interval wins when it
// is larger than the tier value.
func EffectiveInterval(base time.Duration, activityAt *time.Time, now time.Time) (time.Duration, bool) {
	base = NormalizeBase(base)
	if activityAt == nil || activityAt.IsZero() {
		return base, false
	}
	age := now.Sub(*activityAt)
	if age > StopAfter {
		return base, true
	}
	var tier time.Duration
	switch {
	case age <= day:
		tier = time.Hour
	case age <= 3*day:
		tier = 2 * time.Hour
	case age <= 7*day:
		tier = 4 * time.Hour
	case age <= 14*day:
		tier = 8 * time.Hour
	case age <= 30*day:
		tier = 12 * time.Hour
	default:
		tier = 24 * time.Hour
	}
	if base > tier {
		tier = base
	}
	if tier < MinInterval {
		tier = MinInterval
	}
	return tier, false
}

// IsRecentSuccess reports whether lastSuccess is strictly newer than
// now - RecentSuccessWindow. Equal boundary is not recent.
func IsRecentSuccess(lastSuccess *time.Time, now time.Time) bool {
	if lastSuccess == nil || lastSuccess.IsZero() {
		return false
	}
	return lastSuccess.After(now.Add(-RecentSuccessWindow))
}

// NextSuccessAt computes the next health check after a success and whether
// proactive scheduling stopped. A stopped result returns nil next with
// stopped=true. Non-stopped results always add a non-negative passive offset
// in [0, schedulejitter.Window(interval)] so the actual interval is never
// earlier than the tier floor.
func NextSuccessAt(base time.Duration, activityAt *time.Time, successAt time.Time) (*time.Time, bool) {
	interval, stopped := EffectiveInterval(base, activityAt, successAt)
	if stopped {
		return nil, true
	}
	next := successAt.Add(schedulejitter.DelayNotBefore(interval))
	return &next, false
}

// SQLTimestamp renders a guarded timestamptz expression for a text timestamp
// column. Only RFC3339-shaped values accepted by PostgreSQL participate; blank,
// malformed or semantically invalid values evaluate to NULL instead of raising
// a cast error.
func SQLTimestamp(column string) string {
	trimmed := strings.TrimSpace(column)
	return "(CASE WHEN " + trimmed + " ~ '" + RFC3339Pattern + "' AND pg_input_is_valid(" + trimmed + ", 'timestamptz') THEN " + trimmed + "::timestamptz ELSE NULL END)"
}

// SQLActivityAt renders the row-owned activity instant:
// COALESCE(valid last_used_at, valid created_at).
func SQLActivityAt(alias string) string {
	prefix := strings.TrimSuffix(strings.TrimSpace(alias), ".")
	if prefix != "" {
		prefix += "."
	}
	return "COALESCE(" + SQLTimestamp(prefix+"last_used_at") + ", " + SQLTimestamp(prefix+"created_at") + ")"
}

// SQLRecentSuccess renders the strict one-hour success predicate. The
// expression is nullable; callers must combine it with COALESCE(..., FALSE) or
// IS TRUE / IS NOT TRUE as appropriate.
func SQLRecentSuccess(alias, nowExpr string) string {
	prefix := strings.TrimSuffix(strings.TrimSpace(alias), ".")
	if prefix != "" {
		prefix += "."
	}
	return SQLTimestamp(prefix+"last_health_success_at") + " > (" + nowExpr + "::timestamptz - interval '1 hour')"
}

// SQLActivityStopped renders the strict >90-day stop predicate for the row's
// activity instant. Missing activity evaluates to false (do not stop).
func SQLActivityStopped(alias, nowExpr string) string {
	return "(" + SQLActivityAt(alias) + " IS NOT NULL AND " + SQLActivityAt(alias) + " < (" + nowExpr + "::timestamptz - interval '90 days'))"
}
