// Package modelcheckprofile freezes the Gateway J3b protocol/model catalog.
// It is pure: no database, network, Node or mutable registry dependency.
package modelcheckprofile

import "strings"

type Protocol string

const (
	ProtocolOpenAIResponses Protocol = "openai_responses"
	ProtocolOpenAIChat      Protocol = "openai_chat"
	ProtocolAnthropic       Protocol = "anthropic_messages"
	ProtocolGeminiNative    Protocol = "gemini_native"
)

type EndpointFamily string

const (
	EndpointResponses       EndpointFamily = "responses"
	EndpointChatCompletions EndpointFamily = "chat_completions"
	EndpointMessages        EndpointFamily = "messages"
	EndpointGenerateContent EndpointFamily = "generate_content"
	EndpointStreamGenerate  EndpointFamily = "stream_generate_content"
)

// Endpoint modes are the immutable request shapes selected by the Business
// account health-check configuration. Keep these values separate from
// Protocol: one protocol can have a JSON and a streaming request shape.
const (
	EndpointModeResponsesJSON       = "responses_json"
	EndpointModeResponsesSSE        = "responses_sse"
	EndpointModeChatJSON            = "chat_json"
	EndpointModeChatSSE             = "chat_sse"
	EndpointModeMessagesJSON        = "messages_json"
	EndpointModeMessagesSSE         = "messages_sse"
	EndpointModeGenerateContentJSON = "generate_content_json"
	EndpointModeGenerateContentSSE  = "generate_content_sse"
)

type ProtocolProfile struct {
	ID                         string
	Protocol                   Protocol
	ProtocolLabel              string
	ProviderCode               string
	ProviderProtocolProfileIDs []string
	Models                     []string
	DefaultModel               string
	// AllowAnyModel 表示账户模型由用户自由声明（通用中转 3 档），目录不设
	// 模型白名单：FindForModel / profileSupportsModel 对任意非空模型命中，
	// 检测按 catalog-external protocol-consistency 子集执行。
	AllowAnyModel bool
}

const (
	DefaultModel            = "gpt-5.6-sol"
	DefaultProfile          = "quick"
	ProbeSetVersion         = "multi-provider-model-check-v6-universal-sampling"
	QuickProbeSetVersion    = "multi-provider-model-check-quick-v4-identity"
	DistributionSampleCount = 5
)

var catalog = []ProtocolProfile{
	{ID: "openai_responses_strong", Protocol: ProtocolOpenAIResponses, ProtocolLabel: "OpenAI Responses", ProviderCode: "gpt", ProviderProtocolProfileIDs: []string{"profile_gpt_openai_v1"}, Models: []string{"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-5.5", "gpt-5.4"}, DefaultModel: "gpt-5.6-sol"},
	// xAI 同一档案 profile_xai_openai_v1 同时声明 Chat Completions 与 Responses
	// 两面（2026-12-01 取证批）：J3b 目录按协议分行，由账户
	// health_check_endpoint_mode 选定（FindForEndpointMode）。目录模型与
	// model_catalog 的 xai chat 行（supported_api_protocols 双声明）一致。
	{ID: "openai_chat_strong", Protocol: ProtocolOpenAIChat, ProtocolLabel: "OpenAI Chat Completions", ProviderCode: "xai", ProviderProtocolProfileIDs: []string{"profile_xai_openai_v1"}, Models: []string{"grok-4.7", "grok-4.6", "grok-4.5"}, DefaultModel: "grok-4.7"},
	{ID: "openai_responses_strong", Protocol: ProtocolOpenAIResponses, ProtocolLabel: "OpenAI Responses", ProviderCode: "xai", ProviderProtocolProfileIDs: []string{"profile_xai_openai_v1"}, Models: []string{"grok-4.7", "grok-4.6", "grok-4.5"}, DefaultModel: "grok-4.7"},
	{ID: "openai_chat_strong", Protocol: ProtocolOpenAIChat, ProtocolLabel: "OpenAI Chat Completions", ProviderCode: "deepseek", ProviderProtocolProfileIDs: []string{"profile_deepseek_openai_v1"}, Models: []string{"deepseek-flash", "deepseek-v4-flash", "deepseek-v4-pro"}, DefaultModel: "deepseek-flash"},
	{ID: "anthropic_messages_strong", Protocol: ProtocolAnthropic, ProtocolLabel: "Anthropic Messages", ProviderCode: "deepseek", ProviderProtocolProfileIDs: []string{"profile_deepseek_anthropic_v1"}, Models: []string{"deepseek-flash", "deepseek-v4-flash", "deepseek-v4-pro"}, DefaultModel: "deepseek-flash"},
	{ID: "openai_chat_strong", Protocol: ProtocolOpenAIChat, ProtocolLabel: "OpenAI Chat Completions", ProviderCode: "glm", ProviderProtocolProfileIDs: []string{"profile_glm_general_openai_v1", "profile_glm_coding_openai_v1"}, Models: []string{"glm-5.2", "glm-5.1"}, DefaultModel: "glm-5.2"},
	{ID: "anthropic_messages_strong", Protocol: ProtocolAnthropic, ProtocolLabel: "Anthropic Messages", ProviderCode: "glm", ProviderProtocolProfileIDs: []string{"profile_glm_coding_anthropic_v1"}, Models: []string{"glm-5.2", "glm-5.1"}, DefaultModel: "glm-5.2"},
	{ID: "anthropic_messages_strong", Protocol: ProtocolAnthropic, ProtocolLabel: "Anthropic Messages", ProviderCode: "anthropic", ProviderProtocolProfileIDs: []string{"profile_anthropic_anthropic_v1"}, Models: []string{"claude-opus-5", "claude-opus-4-8"}, DefaultModel: "claude-opus-5"},
	{ID: "gemini_native_strong", Protocol: ProtocolGeminiNative, ProtocolLabel: "Gemini native v1beta", ProviderCode: "gemini", ProviderProtocolProfileIDs: []string{"profile_gemini_native_v1beta"}, Models: []string{"gemini-3.5-flash", "gemini-3.1-pro-preview"}, DefaultModel: "gemini-3.5-flash"},
	{ID: "openai_chat_strong", Protocol: ProtocolOpenAIChat, ProtocolLabel: "OpenAI Chat Completions", ProviderCode: "gemini", ProviderProtocolProfileIDs: []string{"profile_gemini_openai_chat_v1beta"}, Models: []string{"gemini-3.5-flash", "gemini-3.1-pro-preview"}, DefaultModel: "gemini-3.5-flash"},
	// 通用中转 3 档（2026-12-02 账户去供应商化与多协议支持）：账户模型由用户
	// 自由声明，目录不设模型白名单（Models 为空 → 全部按 catalog-external
	// protocol-consistency 子集检测）；协议行按测试协议形态登记，OpenAI 档
	// 同时声明 Chat 与 Responses 两行以匹配 xAI 的分面先例。
	{ID: "generic_openai_v1_chat", Protocol: ProtocolOpenAIChat, ProtocolLabel: "OpenAI Chat Completions", ProviderCode: "generic", ProviderProtocolProfileIDs: []string{"profile_generic_openai_v1"}, AllowAnyModel: true},
	{ID: "generic_openai_v1_responses", Protocol: ProtocolOpenAIResponses, ProtocolLabel: "OpenAI Responses", ProviderCode: "generic", ProviderProtocolProfileIDs: []string{"profile_generic_openai_v1"}, AllowAnyModel: true},
	{ID: "generic_anthropic_v1", Protocol: ProtocolAnthropic, ProtocolLabel: "Anthropic Messages", ProviderCode: "generic", ProviderProtocolProfileIDs: []string{"profile_generic_anthropic_v1"}, AllowAnyModel: true},
	{ID: "generic_gemini_v1beta", Protocol: ProtocolGeminiNative, ProtocolLabel: "Gemini native v1beta", ProviderCode: "generic", ProviderProtocolProfileIDs: []string{"profile_generic_gemini_v1beta"}, AllowAnyModel: true},
}

func Profiles() []ProtocolProfile {
	result := make([]ProtocolProfile, len(catalog))
	for i, p := range catalog {
		result[i] = clone(p)
	}
	return result
}
func NormalizeToken(value string) string { return strings.ToLower(strings.TrimSpace(value)) }
func Find(providerCode, profileID string) (ProtocolProfile, bool) {
	providerCode, profileID = NormalizeToken(providerCode), NormalizeToken(profileID)
	for _, p := range catalog {
		if NormalizeToken(p.ProviderCode) != providerCode {
			continue
		}
		for _, id := range p.ProviderProtocolProfileIDs {
			if NormalizeToken(id) == profileID {
				return clone(p), true
			}
		}
	}
	return ProtocolProfile{}, false
}
func FindForModel(providerCode, profileID, model string) (ProtocolProfile, bool) {
	p, ok := Find(providerCode, profileID)
	if !ok {
		return ProtocolProfile{}, false
	}
	if p.AllowAnyModel {
		if strings.TrimSpace(model) == "" {
			return ProtocolProfile{}, false
		}
		return p, true
	}
	for _, candidate := range p.Models {
		if candidate == model {
			return p, true
		}
	}
	return ProtocolProfile{}, false
}

// FindForEndpointMode 按账户健康检查形态选定同一档案 ID 下的协议行。
// 一个 registry 档案可声明多个协议面（如 xAI 的 Chat Completions /
// Responses 共用 profile_xai_openai_v1），而 J3b 目录按协议分行登记；
// 账户侧唯一可区分面的事实是 health_check_endpoint_mode。空 mode 或
// 非 J3b 可检查形态返回 false，调用方按不支持处理（fail closed）。
func FindForEndpointMode(providerCode, profileID, endpointMode string) (ProtocolProfile, bool) {
	protocol, ok := ProtocolForEndpointMode(strings.TrimSpace(endpointMode))
	if !ok {
		return ProtocolProfile{}, false
	}
	return findForProtocol(providerCode, profileID, protocol)
}

func findForProtocol(providerCode, profileID string, protocol Protocol) (ProtocolProfile, bool) {
	providerCode, profileID = NormalizeToken(providerCode), NormalizeToken(profileID)
	for _, p := range catalog {
		if p.Protocol != protocol || NormalizeToken(p.ProviderCode) != providerCode {
			continue
		}
		for _, id := range p.ProviderProtocolProfileIDs {
			if NormalizeToken(id) == profileID {
				return clone(p), true
			}
		}
	}
	return ProtocolProfile{}, false
}
func SupportedModels() []string {
	seen := map[string]bool{}
	result := make([]string, 0, 16)
	for _, p := range catalog {
		for _, model := range p.Models {
			if !seen[model] {
				seen[model] = true
				result = append(result, model)
			}
		}
	}
	return result
}
func SourceEndpointFamilies(profile ProtocolProfile) []EndpointFamily {
	switch profile.Protocol {
	case ProtocolOpenAIResponses:
		return []EndpointFamily{EndpointResponses}
	case ProtocolOpenAIChat:
		return []EndpointFamily{EndpointChatCompletions}
	case ProtocolAnthropic:
		return []EndpointFamily{EndpointMessages}
	case ProtocolGeminiNative:
		return []EndpointFamily{EndpointGenerateContent, EndpointStreamGenerate}
	default:
		return nil
	}
}

// EndpointModeForProtocol provides the deterministic default used only when
// an older caller has not yet supplied the Business health-check mode.
func EndpointModeForProtocol(protocol Protocol, stream bool) string {
	switch protocol {
	case ProtocolOpenAIResponses:
		if stream {
			return EndpointModeResponsesSSE
		}
		return EndpointModeResponsesJSON
	case ProtocolOpenAIChat:
		if stream {
			return EndpointModeChatSSE
		}
		return EndpointModeChatJSON
	case ProtocolAnthropic:
		if stream {
			return EndpointModeMessagesSSE
		}
		return EndpointModeMessagesJSON
	case ProtocolGeminiNative:
		if stream {
			return EndpointModeGenerateContentSSE
		}
		return EndpointModeGenerateContentJSON
	default:
		return ""
	}
}

// ProtocolForEndpointMode rejects modes that the Gateway J3b probe does not
// implement. In particular, images/interactions are not silently rewritten
// into a text probe.
func ProtocolForEndpointMode(mode string) (Protocol, bool) {
	switch strings.TrimSpace(mode) {
	case EndpointModeResponsesJSON, EndpointModeResponsesSSE:
		return ProtocolOpenAIResponses, true
	case EndpointModeChatJSON, EndpointModeChatSSE:
		return ProtocolOpenAIChat, true
	case EndpointModeMessagesJSON, EndpointModeMessagesSSE:
		return ProtocolAnthropic, true
	case EndpointModeGenerateContentJSON, EndpointModeGenerateContentSSE:
		return ProtocolGeminiNative, true
	default:
		return "", false
	}
}

func EndpointModeIsStreaming(mode string) bool {
	switch strings.TrimSpace(mode) {
	case EndpointModeResponsesSSE, EndpointModeChatSSE, EndpointModeMessagesSSE, EndpointModeGenerateContentSSE:
		return true
	default:
		return false
	}
}

func EndpointModeMatchesProtocol(protocol Protocol, mode string) bool {
	resolved, ok := ProtocolForEndpointMode(mode)
	return ok && resolved == protocol
}
func clone(profile ProtocolProfile) ProtocolProfile {
	profile.ProviderProtocolProfileIDs = append([]string(nil), profile.ProviderProtocolProfileIDs...)
	profile.Models = append([]string(nil), profile.Models...)
	return profile
}
