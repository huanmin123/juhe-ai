// Client-compatibility projection: the full port of Node
// normalizeOpenAIAccountClientCompatibility
// (backend/src/domain/account-client-compatibility.ts:30-49) for the read
// surfaces that render a stored clientCompatibility value. It replaces the
// literal-only shortcut for the account list/detail projections; the clone
// context keeps its pass-through rendering because the Node counterpart
// (account-interaction-context.repository.ts:399) also passes the stored
// value through without this normalization.
package accounts

import (
	"errors"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
)

// Protocol tokens mirror provider-protocol.ts:1-2; the gpt vendor token is
// the package-wide gptVendorCode constant (import_source.go), matching
// provider-protocol.ts:4. REFACTOR-0005 阶段 0：常量与 normalizeProviderToken
// 下沉 accountscore，根包保留别名/转发。
const (
	openAIProtocolCode    = accountscore.OpenAIProtocolCode
	openAIProtocolVersion = accountscore.OpenAIProtocolVersion
)

// protocolProfileRef mirrors the protocolProfile argument Node passes from
// the management list (account-management-list.repository.ts:522). Only
// protocolCode and protocolVersion participate in the openai/v1 predicate
// (provider-protocol.ts:60-63); providerCode and providerProtocolProfileID
// ride along in the Node object unused, so the predicate ignores them here.
// ProtocolFace 是 revision 41 起账户唯一的协议面：同一 openai/v1 档案下
// Chat Completions 与 Responses 是不同账户，Codex 兼容投影必须再按面收窄。
type protocolProfileRef struct {
	ProviderCode              string
	ProtocolCode              string
	ProtocolVersion           string
	ProviderProtocolProfileID string
	ProtocolFace              string
}

// isCodexResponsesProtocolFace 判定账户是否具备 Responses 形态：只有
// responses 面（以及 revision 41 前未落面的历史空值，保持旧投影口径）才按
// Codex Responses 兼容投影；Chat Completions / Messages / Gemini
// GenerateContent 与五域面都不是 Codex 客户端（一个账户恰好一个协议）。
func isCodexResponsesProtocolFace(face string) bool {
	token := normalizeProviderToken(face)
	return token == "" || token == contracts.ProtocolFaceResponses
}

// normalizeProviderToken mirrors provider-protocol.ts:113-117 (trim +
// lowercase; Node maps the empty result to undefined, which never equals the
// tokens below — the empty Go string compares the same way).
func normalizeProviderToken(value string) string {
	return accountscore.NormalizeProviderToken(value)
}

// deriveOpenAIAccountClientCompatibility 是新建账户的客户端兼容性派生：
// openai/v1 协议档 + responses 面的 gpt 账户落 codex_responses，其余落
// openai_standard。协议单选后同一档案的 Chat Completions 账户不具备
// Responses 形态，不得再标成 Codex Responses 兼容。
func deriveOpenAIAccountClientCompatibility(providerCode string, profile protocolProfileRef) string {
	if !isOpenAIProtocolProfileOf(protocolPredicateInput{
		providerCode:              profile.ProviderCode,
		protocolCode:              profile.ProtocolCode,
		protocolVersion:           profile.ProtocolVersion,
		providerProtocolProfileID: profile.ProviderProtocolProfileID,
	}) {
		return "openai_standard"
	}
	if isGptVendorCodeToken(providerCode) && isCodexResponsesProtocolFace(profile.ProtocolFace) {
		return "codex_responses"
	}
	return "openai_standard"
}

// normalizeOpenAIAccountClientCompatibility renders the effective client
// compatibility for one account row (account-client-compatibility.ts:30-49):
// a gpt vendor account on an openai/v1 protocol profile and the responses
// face renders the stored value through the strict check — NULL/empty
// collapses to codex_responses, openai_standard/codex_responses render as
// stored, and any other stored value raises Node's 客户端兼容配置无效 error
// (normalizeAccountClientCompatibility :22-28). A gpt Chat Completions (or
// five-domain) account is not a Codex client: it renders openai_standard and
// a stored codex_responses never leaks into the projection. Every other
// vendor or protocol renders openai_standard.
//
// Node's fourth `fallback` parameter is declared but never referenced inside
// the function body (:30-49 — the gpt branch pins 'codex_responses', the
// remaining branch pins 'openai_standard'), so the Go port omits the dead
// parameter; callers pass an empty value for SQL NULL, which behaves
// identically to Node's null under the strict check. The protocol-face
// narrowing is a 2026-12-01 amendment made after protocol single-selection
// (revision 41); an empty face keeps the pre-revision-41 projection.
func normalizeOpenAIAccountClientCompatibility(providerCode, value string, profile protocolProfileRef) (string, error) {
	if normalizeProviderToken(providerCode) == gptVendorCode &&
		normalizeProviderToken(profile.ProtocolCode) == openAIProtocolCode &&
		normalizeProviderToken(profile.ProtocolVersion) == openAIProtocolVersion &&
		isCodexResponsesProtocolFace(profile.ProtocolFace) {
		switch value {
		case "":
			return "codex_responses", nil
		case "openai_standard", "codex_responses":
			return value, nil
		default:
			return "", errors.New("客户端兼容配置无效")
		}
	}
	return "openai_standard", nil
}
