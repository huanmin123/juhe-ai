package keymodelrecovery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAutoProbeRequiresCompleteExchangeAndProtocol(t *testing.T) {
	const completeJSON = `{"choices":[{"message":{"content":"%s"},"finish_reason":"stop"}]}`
	const delta = "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n"
	const done = "data: [DONE]\n\n"
	for _, test := range []struct {
		name, mode, body string
		status           int
		truncate         bool
		want             Outcome
	}{
		{"JSON", "chat_json", completeJSON, 200, false, CompleteSuccess},
		{"no finish", "chat_json", `{"choices":[{"message":{"content":"%s"}}]}`, 200, false, UpstreamNotComplete},
		{"SSE", "chat_sse", delta + done, 200, false, CompleteSuccess},
		{"no terminal", "chat_sse", delta, 200, false, UpstreamNotComplete},
		{"error before terminal", "chat_sse", delta + "data: {\"error\":{\"message\":\"failed\"}}\n\n" + done, 200, false, UpstreamNotComplete},
		{"heartbeat", "chat_sse", ": keep-alive\n\n", 200, false, UpstreamNotComplete},
		{"body read error after terminal", "chat_sse", delta + done, 200, true, UpstreamNotComplete},
		{"body read error after JSON", "chat_json", completeJSON, 200, true, UpstreamNotComplete},
		{"opaque 401", "chat_json", completeJSON, 401, false, Unknown},
		{"opaque 503", "chat_sse", delta + done, 503, false, Unknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := w12bProbeState()
			state.UpstreamEndpointMode = test.mode
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				data, err := io.ReadAll(req.Body)
				var wire struct {
					Model  string
					Stream bool
				}
				if err != nil || json.Unmarshal(data, &wire) != nil || wire.Model != state.FinalUpstreamModel || wire.Stream != (test.mode == "chat_sse") || req.URL.Path != "/chat/completions" {
					t.Error("恢复请求没有沿用上游模型、协议或流式形态")
				}
				req.Body = io.NopCloser(bytes.NewReader(data))
				body := strings.ReplaceAll(test.body, "%s", w12bProbeAnswer(req))
				if test.truncate {
					w.Header().Set("Content-Length", fmt.Sprint(len(body)+1))
				}
				if test.mode == "chat_sse" {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			input := w12bAPIKeyInput(t)
			input.BaseURL = server.URL
			input.ProtocolProfileID, input.ProtocolCode, input.ProtocolVersion = "profile_gpt_openai_v1", "openai", "v1"
			got, sent, ended := autoProbe(context.Background(), state, input, nil, w12bProbeSecret)
			if got != test.want || !sent || ended == test.truncate {
				t.Fatalf("outcome=%s sent=%v ended=%v", got, sent, ended)
			}
		})
	}
}

func TestAutoProbeLocalFailureDoesNotDispatch(t *testing.T) {
	input := w12bAPIKeyInput(t)
	input.ProtocolProfileID, input.ProtocolCode, input.ProtocolVersion = "profile_gpt_openai_v1", "openai", "v1"
	got, sent, ended := autoProbe(context.Background(), w12bProbeState(), input, nil, "")
	if got != Unknown || sent || ended {
		t.Fatalf("outcome=%s sent=%v ended=%v", got, sent, ended)
	}
}

func TestAutoProbeConnectionRefusedDoesNotIsolate(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	input := w12bAPIKeyInput(t)
	input.BaseURL = server.URL
	input.ProtocolProfileID, input.ProtocolCode, input.ProtocolVersion = "profile_gpt_openai_v1", "openai", "v1"
	got, sent, ended := autoProbe(t.Context(), w12bProbeState(), input, nil, w12bProbeSecret)
	if got != Unknown || sent || ended {
		t.Fatalf("connection refused: outcome=%s sent=%v ended=%v", got, sent, ended)
	}
}

func TestAutoProbeCancelAfterDispatchDoesNotConfirmCompletion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		cancel()
		<-release
	}))
	defer server.Close()
	defer close(release)
	input := w12bAPIKeyInput(t)
	input.BaseURL = server.URL
	input.ProtocolProfileID, input.ProtocolCode, input.ProtocolVersion = "profile_gpt_openai_v1", "openai", "v1"
	got, sent, ended := autoProbe(ctx, w12bProbeState(), input, nil, w12bProbeSecret)
	if got != Unknown || !sent || ended {
		t.Fatalf("outcome=%s sent=%v ended=%v", got, sent, ended)
	}
}
