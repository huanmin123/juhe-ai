package gatewayoauthcodex

// Codex/Responses history sanitizer hook (Node
// codex-responses/request-history-sanitizer.ts, G18). The OAuth request
// normalizer that originally consumed this hook was retired with the 2026-11-30
// OAuth account shutdown; the hook itself stays live for the api_key/GPT
// preparation path (see gatewaydispatch/accountpreparation.go and
// WireCodexHistorySanitizer).

// SanitizeCodexHistoryItems is the sanitizer hook. It receives the input array
// and returns the (possibly rewritten) items.
type SanitizeCodexHistoryItems func(items []any, options SanitizeCodexHistoryOptions) CodexHistorySanitizeResult

// SanitizeCodexHistoryOptions mirrors the sanitizer options.
type SanitizeCodexHistoryOptions struct {
	Store                  bool
	TargetScopeKey         string
	TargetPersistenceScope string
}

// CodexHistorySanitizeResult mirrors the sanitizer result.
type CodexHistorySanitizeResult struct {
	Items   []any
	Changed bool
}

// SanitizeCodexHistory is the injectable sanitizer; nil keeps items intact.
var SanitizeCodexHistory SanitizeCodexHistoryItems
