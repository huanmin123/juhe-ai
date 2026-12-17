// Package modelcheckprotocol contains the pure protocol primitives used by the
// J3b model check suite. It has no model catalog, default model, database or
// network dependency: targets are derived exclusively from account connections
// and exact supported models.
package modelcheckprotocol

import (
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
)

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

// The eight standard text protocol modes are referenced directly from the
// shared upstream envelope constants so there is a single string source.
const (
	EndpointModeResponsesJSON       = string(upstreamenvelope.ModeResponsesJSON)
	EndpointModeResponsesSSE        = string(upstreamenvelope.ModeResponsesSSE)
	EndpointModeChatJSON            = string(upstreamenvelope.ModeChatJSON)
	EndpointModeChatSSE             = string(upstreamenvelope.ModeChatSSE)
	EndpointModeMessagesJSON        = string(upstreamenvelope.ModeMessagesJSON)
	EndpointModeMessagesSSE         = string(upstreamenvelope.ModeMessagesSSE)
	EndpointModeGenerateContentJSON = string(upstreamenvelope.ModeGenerateContentJSON)
	EndpointModeGenerateContentSSE  = string(upstreamenvelope.ModeGenerateContentSSE)
)

const (
	ProbeSetVersion         = "multi-provider-model-check-v7-question-bank"
	QuickProbeSetVersion    = "multi-provider-model-check-quick-v5-question-bank"
	DistributionSampleCount = 5
)

func NormalizeToken(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func SourceEndpointFamilies(protocol Protocol) []EndpointFamily {
	switch protocol {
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

// ProtocolForEndpointMode rejects modes that the model-check suite does not
// implement. Only the eight standard text modes are accepted; media/tool
// shapes are never rewritten into a text probe.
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
