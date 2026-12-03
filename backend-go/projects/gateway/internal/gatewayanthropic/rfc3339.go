package gatewayanthropic

import (
	"regexp"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

// YYYYMMDDPattern 校验 YYYY-MM-DD 日期。
var YYYYMMDDPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// ParseRFC3339Instant 对齐 parseRfc3339Instant：offset 必需，日期分量按
// 真实日历校验，不按本地时区猜测。实现收敛到 shared/platform/timefmt。
func ParseRFC3339Instant(value string) (time.Time, bool) {
	return timefmt.ParseRFC3339Instant(value)
}

// CanonicalizeRFC3339Instant 对齐 canonicalizeRfc3339Instant：规范化为 UTC
// ISO（毫秒精度 + Z 后缀）。
func CanonicalizeRFC3339Instant(value string) (string, bool) {
	parsed, ok := ParseRFC3339Instant(value)
	if !ok {
		return "", false
	}
	return parsed.UTC().Format("2006-01-02T15:04:05.000Z"), true
}
