// 系统额度不足规则（account-error-policy-system-rules.ts 的代码内注册表）：
// 探针结果分类（accountprobe classify）与额度类失败判定的共享规则表。
// 账户多 key 退役（2026-12-10）：quota.go 中仅供 key 级冷却复测的额度恢复
// 决策（QuotaRecoveryHint/QuotaRecoverySchedule/GenericAPIKeyQuotaCooldownUntil
// 等）已随 account-api-key-cooldown-retest worker 退役；本文件只保留探针
// 分类仍消费的系统额度不足匹配规则（SystemInsufficientQuotaRuleMatches）。

package accountquality

import "strings"

// ---------------------------------------------------------------------------
// 系统额度不足规则（account-error-policy-system-rules.ts 的代码内注册表）

var insufficientQuotaStableCodes = map[string]struct{}{}
var insufficientQuotaTextMarkers = []string{
	"余额不足",
	"额度不足",
	"insufficient balance",
	"insufficient quota",
	"subscription quota insufficient",
	"credit balance too low",
	"wallet balance exhausted",
	// 生产漏配的四类「余额/额度/配额耗尽」高置信文案（402/403 白名单扩充）。
	"余额已用尽",
	"余额耗尽",
	"额度已用尽",
	"免费额度使用上限",
	"insufficient user balance",
	"top up your user balance",
	"usage quota",
	"more quota",
}
var nonQuota403ErrorIdentifiers = map[string]struct{}{
	"content_policy_violation": {},
	"content_policy_blocked":   {},
	"prompt_guard_blocked":     {},
	"client_restricted":        {},
	"permission_denied":        {},
	"access_denied":            {},
	"forbidden":                {},
}

func init() {
	for _, code := range []string{
		"insufficient_user_quota",
		"insufficient_quota",
		"insufficient_balance",
		"quota_exceeded",
		"quota_exhausted",
		"default_group_global_quota_exhausted",
		"billing_hard_limit_reached",
		// Kimi（moonshot）余额不足的官方稳定码：429 exceeded_current_quota_error
		//（无 402）。普通限流 rate_limit_reached_error / 过载
		// engine_overloaded_error 不得加入本表（2026-11-30 接入批）。
		"exceeded_current_quota_error",
		"wallet_balance_exhausted",
		"pre_consume_token_quota_failed",
		// 生产漏配的三类稳定额度码（按 normalizeErrorIdentifier 归一后的形态书写）：
		// 火山方舟 AccountQuotaExceeded / new-api 系 balance_exhausted /
		// 分组免费额度 GROUP_FREEBALANCE_INSUFFICIENT。
		"accountquotaexceeded",
		"balance_exhausted",
		"group_freebalance_insufficient",
	} {
		insufficientQuotaStableCodes[normalizeErrorIdentifier(code)] = struct{}{}
	}
}

func normalizeErrorIdentifier(value string) string {
	// Node: (value ?? '').trim().toLowerCase().replace(/[\s-]+/g, '_')
	trimmed := strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	prevSep := false
	for _, r := range trimmed {
		if r == ' ' || r == '-' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' {
			if !prevSep {
				b.WriteByte('_')
			}
			prevSep = true
			continue
		}
		prevSep = false
		b.WriteRune(r)
	}
	return b.String()
}

// SystemInsufficientQuotaRuleMatches 是 systemInsufficientQuotaRuleMatches 的
// 逐分支移植：402/403 维持既有语义（稳定 code / quota code / 文本标记匹配，
// 以及非 quota 403 标识排除）；429 只认稳定额度错误码精确命中，与 gateway 侧
// chain_error_policy.go 同一契约 —— 普通频控不是余额不足，不读文本白名单、
// 不做 contains("quota")，统一按 rate_limited 由探针冷却复测恢复。
func SystemInsufficientQuotaRuleMatches(statusCode int, errorCode, errorType, searchableText string) bool {
	switch statusCode {
	case 402, 403:
		return systemQuotaClassicMatch(statusCode, normalizeErrorIdentifier(errorCode), normalizeErrorIdentifier(errorType), searchableText)
	case 429:
		return systemQuotaRateLimitedMatch(normalizeErrorIdentifier(errorCode), normalizeErrorIdentifier(errorType), searchableText)
	default:
		return false
	}
}

// systemQuotaClassicMatch 承接 402/403 的既有匹配逻辑（稳定码 → contains
// quota → 非额度标识排除 → 402 空码空类型 → 文本排除 → 白名单文案）。
func systemQuotaClassicMatch(statusCode int, code, typ, searchableText string) bool {
	if _, ok := insufficientQuotaStableCodes[code]; ok {
		return true
	}
	if _, ok := insufficientQuotaStableCodes[typ]; ok {
		return true
	}
	if strings.Contains(code, "quota") || strings.Contains(typ, "quota") {
		return true
	}
	if _, ok := nonQuota403ErrorIdentifiers[code]; ok {
		return false
	}
	if _, ok := nonQuota403ErrorIdentifiers[typ]; ok {
		return false
	}
	if statusCode == 402 && code == "" && typ == "" {
		return true
	}
	text := strings.ToLower(searchableText)
	for _, identifier := range nonQuota403ErrorIdentifiersRaw {
		if strings.Contains(text, strings.ReplaceAll(identifier, "_", " ")) || strings.Contains(text, identifier) {
			return false
		}
	}
	for _, marker := range insufficientQuotaTextMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// systemQuotaRateLimitedMatch 承接 429 的匹配逻辑：429 只认稳定额度码，
// 普通频控（AccountRateLimitExceeded / rate_limit_exceeded / too_many_requests /
// rate_limited）不是余额不足 —— 裸 429、频控码、仅文本命中一律 false；
// 不读文本白名单、不做 contains("quota") 泛匹配。
//
// 判定顺序必须让「精确命中额度 code」优先于「泛化 type」：上游常把 HTTP 状态
// 语义写进 type（火山方舟 429 响应为 code=AccountQuotaExceeded +
// type=TooManyRequests）。若先用 type 做频控否决，稳定额度码会被通用 type
// 掩盖，额度规则永不命中（生产 T92 漏命中根因）。显式频控 code 仍然优先否决，
// 避免把频控响应误判为额度不足。
func systemQuotaRateLimitedMatch(code, typ, searchableText string) bool {
	if isRateLimitErrorIdentifier(code) {
		return false
	}
	if _, ok := insufficientQuotaStableCodes[code]; ok {
		return true
	}
	if _, ok := insufficientQuotaStableCodes[typ]; ok {
		return true
	}
	if isRateLimitErrorIdentifier(typ) {
		return false
	}
	// 沿用 402/403 的非额度标识排除：命中这些标识（code/typ/文本）说明不是
	// 额度问题，直接排除。
	if _, ok := nonQuota403ErrorIdentifiers[code]; ok {
		return false
	}
	if _, ok := nonQuota403ErrorIdentifiers[typ]; ok {
		return false
	}
	text := strings.ToLower(searchableText)
	for _, identifier := range nonQuota403ErrorIdentifiersRaw {
		if strings.Contains(text, strings.ReplaceAll(identifier, "_", " ")) || strings.Contains(text, identifier) {
			return false
		}
	}
	return false
}

// isRateLimitErrorIdentifier 判断归一化后的错误标识是否为普通频控标识：
// 压缩下划线后包含 ratelimit 或 toomanyrequests 即命中（用于 429 分支的
// code/typ 排除）。
func isRateLimitErrorIdentifier(value string) bool {
	if value == "" {
		return false
	}
	compact := strings.ReplaceAll(value, "_", "")
	return strings.Contains(compact, "ratelimit") || strings.Contains(compact, "toomanyrequests")
}

var nonQuota403ErrorIdentifiersRaw = []string{
	"content_policy_violation",
	"content_policy_blocked",
	"prompt_guard_blocked",
	"client_restricted",
	"permission_denied",
	"access_denied",
	"forbidden",
}
