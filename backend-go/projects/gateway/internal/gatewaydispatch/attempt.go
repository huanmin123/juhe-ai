package gatewaydispatch

import (
	"net/url"
	"strings"
)

// UpstreamAttempt mirrors upstream/attempt.ts UpstreamAttempt: the
// per-attempt failure record carried through the dispatch engine.
type UpstreamAttempt struct {
	AccountID                 string
	AccountName               string
	ProviderCode              string
	ProviderProtocolProfileID string
	ProtocolCode              string
	ProtocolVersion           string
	UpstreamURL               string
	Status                    int
	HasStatus                 bool
	Message                   string
	ErrorCode                 string
	TransportFailureKind      string // 'timeout' | 'connection' | 'read_incomplete' | ''
	// ProxyFailure 非 None 表示该尝试在代理链路建立阶段失败（到代理主机的
	// 连接、代理 TLS/SOCKS5 握手或 CONNECT 隧道拒绝），供耗尽分类器把真实
	// 代理失败与普通上游传输失败区分开（T331）。proxy:skipped /
	// proxy:configured 的本地代理事实仍由 UpstreamURL marker 表达。
	ProxyFailure ProxyFailureKind
	// ProxyFailureScope 仅在 ProxyFailure 为 Tunnel 时有意义；零值为代理级，
	// 与网关共享的代理失败作用域同口径。
	ProxyFailureScope  ProxyFailureScope
	ResponseHeaders    map[string]string
	ResponseBodyText   string
	ParsedResponseBody map[string]any
	// SemanticCommitted 标记该尝试已越过语义提交点（上游响应已开始），
	// 失败时不可安全重放（设计 §4.2 non_replayable）。
	SemanticCommitted bool
	// RetryAfterMs 是本地容量拒绝的建议重试等待毫秒（AI 账户每分钟请求上限
	// 设计 §5.4：RPM 拒绝携带 RPMResetAtMs-now 最小 1；并发拒绝为 0）。
	RetryAfterMs int64
}

// TransportFailureKind values mirror the Node union.
const (
	TransportFailureKindTimeout        = "timeout"
	TransportFailureKindConnection     = "connection"
	TransportFailureKindReadIncomplete = "read_incomplete"
)

// IsRealUpstreamAttempt mirrors isRealUpstreamAttempt: only http(s) URLs
// count as real upstream attempts.
func IsRealUpstreamAttempt(attempt UpstreamAttempt) bool {
	if attempt.UpstreamURL == "" {
		return false
	}
	parsed, err := url.Parse(attempt.UpstreamURL)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return scheme == "http" || scheme == "https"
}

// IsCompletedRealUpstreamAttempt mirrors isCompletedRealUpstreamAttempt.
func IsCompletedRealUpstreamAttempt(attempt UpstreamAttempt) bool {
	return IsRealUpstreamAttempt(attempt) && attempt.HasStatus && attempt.Status > 0
}
