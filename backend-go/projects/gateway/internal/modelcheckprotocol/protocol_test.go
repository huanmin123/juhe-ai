package modelcheckprotocol

import "testing"

// TestProtocolEndpointFamilies 钉住协议→源端点族映射：四协议各自唯一族，
// Gemini 同时接受 generate_content 与 stream_generate_content（同族归一），
// 未知协议不返回任何族。
func TestProtocolEndpointFamilies(t *testing.T) {
	cases := []struct {
		protocol Protocol
		want     []EndpointFamily
	}{
		{ProtocolOpenAIResponses, []EndpointFamily{EndpointResponses}},
		{ProtocolOpenAIChat, []EndpointFamily{EndpointChatCompletions}},
		{ProtocolAnthropic, []EndpointFamily{EndpointMessages}},
		{ProtocolGeminiNative, []EndpointFamily{EndpointGenerateContent, EndpointStreamGenerate}},
		{Protocol("unknown"), nil},
	}
	for _, testCase := range cases {
		got := SourceEndpointFamilies(testCase.protocol)
		if len(got) != len(testCase.want) {
			t.Fatalf("%s families=%v, want %v", testCase.protocol, got, testCase.want)
		}
		for index := range got {
			if got[index] != testCase.want[index] {
				t.Fatalf("%s families=%v, want %v", testCase.protocol, got, testCase.want)
			}
		}
	}
}

// TestEndpointModeForProtocolCoversEightTextModes 钉住每协议 JSON/SSE 默认模式
// 与八模式准入一一对应；未知协议返回空串。
func TestEndpointModeForProtocolCoversEightTextModes(t *testing.T) {
	cases := []struct {
		protocol Protocol
		stream   bool
		want     string
	}{
		{ProtocolOpenAIResponses, false, "responses_json"},
		{ProtocolOpenAIResponses, true, "responses_sse"},
		{ProtocolOpenAIChat, false, "chat_json"},
		{ProtocolOpenAIChat, true, "chat_sse"},
		{ProtocolAnthropic, false, "messages_json"},
		{ProtocolAnthropic, true, "messages_sse"},
		{ProtocolGeminiNative, false, "generate_content_json"},
		{ProtocolGeminiNative, true, "generate_content_sse"},
		{Protocol("unknown"), false, ""},
	}
	for _, testCase := range cases {
		if got := EndpointModeForProtocol(testCase.protocol, testCase.stream); got != testCase.want {
			t.Fatalf("%s stream=%v mode=%q, want %q", testCase.protocol, testCase.stream, got, testCase.want)
		}
	}
}

// TestProtocolForEndpointModeRejectsNonTextModes 只接受八个标准文本模式；
// 媒体/工具形状、空值与未知值一律拒绝，且接受值能反解到对应协议。
func TestProtocolForEndpointModeRejectsNonTextModes(t *testing.T) {
	accepted := map[string]Protocol{
		"responses_json":        ProtocolOpenAIResponses,
		"responses_sse":         ProtocolOpenAIResponses,
		"chat_json":             ProtocolOpenAIChat,
		"chat_sse":              ProtocolOpenAIChat,
		"messages_json":         ProtocolAnthropic,
		"messages_sse":          ProtocolAnthropic,
		"generate_content_json": ProtocolGeminiNative,
		"generate_content_sse":  ProtocolGeminiNative,
	}
	for mode, want := range accepted {
		got, ok := ProtocolForEndpointMode(mode)
		if !ok || got != want {
			t.Fatalf("mode=%q protocol=%q ok=%v, want %q", mode, got, ok, want)
		}
	}
	for _, mode := range []string{"", "interactions_json", "interactions_sse", "images_json", "audio_speech", "audio_transcription_json", "chat", "responses"} {
		if protocol, ok := ProtocolForEndpointMode(mode); ok || protocol != "" {
			t.Fatalf("mode=%q must be rejected, got %q ok=%v", mode, protocol, ok)
		}
	}
}

// TestEndpointModeIsStreaming 只对四个 SSE 模式返回 true。
func TestEndpointModeIsStreaming(t *testing.T) {
	for _, mode := range []string{"responses_sse", "chat_sse", "messages_sse", "generate_content_sse"} {
		if !EndpointModeIsStreaming(mode) {
			t.Fatalf("%q must be streaming", mode)
		}
	}
	for _, mode := range []string{"responses_json", "chat_json", "messages_json", "generate_content_json", "", "images_json"} {
		if EndpointModeIsStreaming(mode) {
			t.Fatalf("%q must not be streaming", mode)
		}
	}
}

// TestEndpointModeMatchesProtocol 校验模式与协议同族；跨协议模式不匹配。
func TestEndpointModeMatchesProtocol(t *testing.T) {
	if !EndpointModeMatchesProtocol(ProtocolOpenAIResponses, "responses_json") || !EndpointModeMatchesProtocol(ProtocolGeminiNative, "generate_content_sse") {
		t.Fatal("同族模式必须匹配")
	}
	if EndpointModeMatchesProtocol(ProtocolOpenAIResponses, "messages_json") {
		t.Fatal("跨协议模式不得匹配")
	}
	if EndpointModeMatchesProtocol(Protocol("unknown"), "responses_json") {
		t.Fatal("未知协议不得匹配")
	}
	if got := NormalizeToken("  OpenAI-Responses  "); got != "openai-responses" {
		t.Fatalf("normalize=%q", got)
	}
	if ProbeSetVersion != "multi-provider-model-check-v7-question-bank" || QuickProbeSetVersion != "multi-provider-model-check-quick-v5-question-bank" {
		t.Fatalf("probe set versions changed: %q / %q", ProbeSetVersion, QuickProbeSetVersion)
	}
}
