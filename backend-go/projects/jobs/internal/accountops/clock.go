package accountops

import (
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timeclock"
)

// Clock mirrors the injectable time sources the former Node services take for
// tests (clock parameter / Date.now) and keeps kill-restart idempotency tests
// deterministic. 统一签名收敛到 shared/platform/timeclock（类型别名）。
type Clock = timeclock.Clock

// ClockFunc adapts a function to Clock（nil 时退回 SystemClock）。
type ClockFunc = timeclock.ClockFunc

// SystemClock returns the wall-clock Clock.
func SystemClock() Clock { return timeclock.SystemClock{} }

// isoMillis mirrors Node new Date(...).toISOString() millisecond precision
// (shared/rfc3339.ts rendering).
func isoMillis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000") + "Z"
}
