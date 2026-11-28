package usagepricing

import "testing"

// TestUsageCatalogModeFromEndpointModes 钉住运行时目录行请求类别的反推词表
// （T244 口径对齐）：与 gateway chain_catalog.go
// catalogDeriveLegacyModeAndProtocols 同优先级（rerank > video > audio >
// image_generation > embedding > responses > chat），计数辅助 mode
// message_token_counting / count_tokens 不参与行主 mode 竞争，仅纯辅助行回落
// embedding。
func TestUsageCatalogModeFromEndpointModes(t *testing.T) {
	cases := []struct {
		name  string
		modes string
		want  string
	}{
		{"empty", ``, ""},
		{"invalid", `not-json`, ""},
		{"rerank", `["rerank_json"]`, "rerank"},
		{"video", `["video_create","video_get","video_content","video_cancel"]`, "video"},
		{"audio tts", `["audio_speech"]`, "audio"},
		{"audio asr", `["audio_transcription_json","audio_job_create"]`, "audio"},
		{"audio realtime", `["realtime_session"]`, "audio"},
		{"image", `["images_json"]`, "image_generation"},
		{"embedding", `["embeddings_json"]`, "embedding"},
		{"embedding gemini", `["embed_content"]`, "embedding"},
		{"responses", `["responses_json","responses_sse"]`, "responses"},
		{"chat", `["chat_json","chat_sse"]`, "chat"},
		{"chat gemini", `["generate_content_json","generate_content_sse"]`, "chat"},
		{"chat with auxiliary count", `["chat_json","chat_sse","count_tokens"]`, "chat"},
		{"chat with message_token_counting", `["messages_json","message_token_counting"]`, "chat"},
		{"auxiliary only", `["message_token_counting","count_tokens"]`, "embedding"},
		{"embedding wins over responses", `["embeddings_json","responses_json"]`, "embedding"},
		{"unknown only", `["something_else"]`, "chat"},
	}
	for _, c := range cases {
		if got := usageCatalogModeFromEndpointModes(c.modes); got != c.want {
			t.Fatalf("%s: usageCatalogModeFromEndpointModes(%s) = %q, want %q", c.name, c.modes, got, c.want)
		}
	}
}
