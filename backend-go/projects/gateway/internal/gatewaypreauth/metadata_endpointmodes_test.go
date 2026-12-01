package gatewaypreauth

import (
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
)

// D-155（BUG-0175）SupportedEndpointModes hunk: request shape -> account
// endpoint-mode vocabulary.

func newEndpointModeRequest(method, target string, stream bool) *GatewayRequest {
	req := &GatewayRequest{HTTP: httptest.NewRequest(method, target, nil)}
	if stream {
		req.Body = &gatewaybody.Request{Body: map[string]any{"stream": true}}
	}
	return req
}

func TestCapabilityDomainForEndpointFamily(t *testing.T) {
	cases := []struct {
		family string
		want   string
	}{
		{EndpointFamilyChatCompletions, CapabilityDomainChat},
		{EndpointFamilyResponses, CapabilityDomainChat},
		{EndpointFamilyMessages, CapabilityDomainChat},
		{"generate_content", CapabilityDomainChat},
		{"stream_generate_content", CapabilityDomainChat},
		{"interactions", CapabilityDomainChat},
		{"count_tokens", CapabilityDomainChat},
		{"message_token_counting", CapabilityDomainChat},
		{"embed_content", CapabilityDomainChat},
		{EndpointFamilyImages, CapabilityDomainImage},
		{EndpointFamilyEmbeddings, CapabilityDomainEmbedding},
		{EndpointFamilyRerank, CapabilityDomainRerank},
		{"video_generation", CapabilityDomainVideo},
		{"tts", CapabilityDomainAudio},
		{"", ""},
		{"unknown_family", ""},
	}
	for _, tc := range cases {
		if got := CapabilityDomainForEndpointFamily(tc.family); got != tc.want {
			t.Errorf("CapabilityDomainForEndpointFamily(%q) = %q, want %q", tc.family, got, tc.want)
		}
	}
}

func TestRequestSupportedEndpointMode(t *testing.T) {
	cases := []struct {
		name   string
		req    *GatewayRequest
		expect string
	}{
		{
			name:   "chat json",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/chat/completions", nil)},
			expect: EndpointModeChatJSON,
		},
		{
			name: "chat sse via body stream",
			req: &GatewayRequest{
				HTTP: httptest.NewRequest("POST", "/v1/chat/completions", nil),
				Body: &gatewaybody.Request{Body: map[string]any{"stream": true}},
			},
			expect: EndpointModeChatSSE,
		},
		{
			name: "responses sse via body stream",
			req: &GatewayRequest{
				HTTP: httptest.NewRequest("POST", "/responses", nil),
				Body: &gatewaybody.Request{Body: map[string]any{"stream": true}},
			},
			expect: EndpointModeResponsesSSE,
		},
		{
			name: "anthropic messages sse via body stream",
			req: &GatewayRequest{
				HTTP: httptest.NewRequest("POST", "/v1/messages", nil),
				Body: &gatewaybody.Request{Body: map[string]any{"stream": true}},
			},
			expect: EndpointModeMessagesSSE,
		},
		{
			name:   "responses json",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/responses", nil)},
			expect: EndpointModeResponsesJSON,
		},
		{
			name:   "responses compact",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/responses/compact", nil)},
			expect: EndpointModeResponsesJSON,
		},
		{
			name:   "responses retrieve",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/responses/resp_123", nil)},
			expect: EndpointModeResponsesJSON,
		},
		{
			name:   "responses delete",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("DELETE", "/v1/responses/resp_123", nil)},
			expect: EndpointModeResponsesJSON,
		},
		{
			name:   "responses cancel",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/responses/resp_123/cancel", nil)},
			expect: EndpointModeResponsesJSON,
		},
		{
			name:   "responses input items",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/responses/resp_123/input_items", nil)},
			expect: EndpointModeResponsesJSON,
		},
		{
			name:   "responses family preflight is not gated",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("OPTIONS", "/v1/responses/compact", nil)},
			expect: "",
		},
		{
			name:   "anthropic messages json",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/messages", nil)},
			expect: EndpointModeMessagesJSON,
		},
		{
			name:   "anthropic count tokens",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/messages/count_tokens", nil)},
			expect: EndpointModeMessageTokenCounting,
		},
		{
			name:   "gemini generate content json",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1beta/models/gemini-2.5:generateContent", nil)},
			expect: EndpointModeGenerateContentJSON,
		},
		{
			name:   "gemini stream generate content",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1beta/models/gemini-2.5:streamGenerateContent", nil)},
			expect: EndpointModeGenerateContentSSE,
		},
		{
			name:   "gemini count tokens",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1beta/models/gemini-2.5:countTokens", nil)},
			expect: EndpointModeCountTokens,
		},
		{
			name:   "gemini embed content",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1beta/models/gemini-2.5:embedContent", nil)},
			expect: EndpointModeEmbedContent,
		},
		{
			name:   "openai images",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/images/generations", nil)},
			expect: EndpointModeImagesJSON,
		},
		{
			name:   "audio speech",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/audio/speech", nil)},
			expect: EndpointModeAudioSpeech,
		},
		{
			name:   "audio transcription",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/audio/transcriptions", nil)},
			expect: EndpointModeAudioTranscriptionJSON,
		},
		{
			name:   "audio translation",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/audio/translations", nil)},
			expect: EndpointModeAudioTranscriptionJSON,
		},
		{
			name:   "embeddings",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/embeddings", nil)},
			expect: EndpointModeEmbeddingsJSON,
		},
		{
			name:   "rerank",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/rerank", nil)},
			expect: EndpointModeRerankJSON,
		},
		{
			name:   "embeddings mixed case path",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/Embeddings", nil)},
			expect: EndpointModeEmbeddingsJSON,
		},
		{
			name:   "rerank mixed case path",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/RERANK", nil)},
			expect: EndpointModeRerankJSON,
		},
		{
			name:   "video create",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/video/generations", nil)},
			expect: EndpointModeVideoCreate,
		},
		{
			name:   "video list",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/video/generations", nil)},
			expect: EndpointModeVideoGet,
		},
		{
			name:   "video get item",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/video/generations/video_1", nil)},
			expect: EndpointModeVideoGet,
		},
		{
			name:   "video content",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/video/generations/video_1/content", nil)},
			expect: EndpointModeVideoContent,
		},
		{
			name:   "video cancel",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("DELETE", "/v1/video/generations/video_1", nil)},
			expect: EndpointModeVideoCancel,
		},
		{
			name:   "realtime session (M5b, GET /v1/realtime)",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/realtime?model=gpt-realtime", nil)},
			expect: EndpointModeRealtimeSession,
		},
		{
			name:   "realtime session no v1",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/realtime", nil)},
			expect: EndpointModeRealtimeSession,
		},
		{
			name:   "realtime client secrets POST is not the session shape",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("POST", "/v1/realtime/client_secrets", nil)},
			expect: "",
		},
		{
			name:   "ungated shape (GET models)",
			req:    &GatewayRequest{HTTP: httptest.NewRequest("GET", "/v1/models", nil)},
			expect: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RequestSupportedEndpointMode(tc.req); got != tc.expect {
				t.Errorf("RequestSupportedEndpointMode = %q, want %q", got, tc.expect)
			}
		})
	}
}
