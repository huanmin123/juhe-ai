package openaicompatcore

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

// ParseRFC3339Instant mirrors parseRfc3339Instant: strict field validation
// plus the Z / numeric-offset requirement. 实现收敛到 shared/platform/timefmt
// （毫秒截断语义与 Node Date.parse 对齐）；2026-12-04 起小数秒按毫秒保留，
// 旧实现丢弃小数秒的行为不再保留。
func ParseRFC3339Instant(value string) (time.Time, bool) {
	return timefmt.ParseRFC3339Instant(value)
}

// RFC3339InstantMilliseconds mirrors rfc3339InstantMilliseconds.
func RFC3339InstantMilliseconds(value string) (int64, bool) {
	parsed, ok := ParseRFC3339Instant(value)
	if !ok {
		return 0, false
	}
	return parsed.UnixMilli(), true
}

// OpenAITimestamp mirrors the per-module openAITimestamp helpers: RFC3339
// instants render as OpenAI epoch seconds; invalid input is an invariant
// failure (Node throws a generic Error -> 500).
func OpenAITimestamp(value string) (int64, error) {
	milliseconds, ok := RFC3339InstantMilliseconds(value)
	if !ok {
		return 0, fmt.Errorf("OpenAI 兼容时间必须是带 Z 或数值 offset 的 RFC3339 时间: %s", value)
	}
	return milliseconds / 1000, nil
}

// IsoMillis mirrors Node nowIso() (Date.toISOString millisecond precision).
func IsoMillis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// ExpiresAtFromDays mirrors expiresAtFromDays in vector-stores.routes.ts:
// only positive day counts produce an expiry instant. Node's queryInteger
// already collapsed non-finite input to undefined, so a nil pointer or a
// non-positive value means "no expiry".
func ExpiresAtFromDays(days *int, now time.Time) *string {
	if days == nil || *days <= 0 {
		return nil
	}
	expiry := now.Add(time.Duration(*days) * 24 * time.Hour)
	text := IsoMillis(expiry)
	return &text
}

// RandomHex mirrors randomUUID().replace(/-/g, ”) slices: 16 random bytes
// hex-encoded (32 chars).
func RandomHex(characters int) string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	encoded := hex.EncodeToString(buf)
	if characters > len(encoded) {
		characters = len(encoded)
	}
	return encoded[:characters]
}

// NewOpenAICompatibleFileID mirrors newOpenAICompatibleFileId:
// file-<base36 ms>-<20 hex>.
func NewOpenAICompatibleFileID(now time.Time) string {
	return "file-" + strconv.FormatInt(now.UnixMilli(), 36) + "-" + RandomHex(20)
}

// NewOpenAICompatibleVectorStoreID mirrors newOpenAICompatibleVectorStoreId:
// vs_<base36 ms>_<20 hex>.
func NewOpenAICompatibleVectorStoreID(now time.Time) string {
	return "vs_" + strconv.FormatInt(now.UnixMilli(), 36) + "_" + RandomHex(20)
}

// NewVectorStoreChunkID mirrors the chunk insert id: vschunk_<32 hex>.
func NewVectorStoreChunkID() string {
	return "vschunk_" + RandomHex(32)
}
