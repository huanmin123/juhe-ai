package gatewayresponse

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaygemini"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
)

// 同步推进注入时钟，分别控制 Write 和 Flush 的耗时。
type observedStreamWriter struct {
	gatewaypreauth.GatewayResponseWriter
	write func([]byte) (int, error)
	flush func()
}

func (w *observedStreamWriter) Write(chunk []byte) (int, error) { return w.write(chunk) }
func (w *observedStreamWriter) Flush()                          { w.flush() }

type timedStreamBody struct {
	UpstreamBody
	now *int64
}

func (b *timedStreamBody) Next() <-chan ChunkResult {
	*b.now += 10
	return b.UpstreamBody.Next()
}

func TestStreamObservationRequestAndAttemptClocks(t *testing.T) {
	const placeholder = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	now := int64(1000)
	body := NewSliceUpstreamBody([]byte(placeholder), []byte(chatDeltaChunk), []byte(chatDoneChunk))
	input, recorder := newInputFixture(&timedStreamBody{body, &now}, 200, nil)
	input.Deps = &FinalizationDeps{NowMs: func() int64 { return now }}
	obs := &StreamObservation{RequestStartedAtMs: 100}
	input.StreamObservation = obs
	inner := input.Downstream.Res
	// 先前网关保活已提交传输层，不应计作正文写出。
	const heartbeat = ": heartbeat\n\n"
	if _, err := inner.Write([]byte(heartbeat)); err != nil {
		t.Fatal(err)
	}
	input.DownstreamCommitState.MarkTransportCommitted(int64(len(heartbeat)))
	input.Downstream.Res = &observedStreamWriter{
		GatewayResponseWriter: inner,
		write: func(data []byte) (int, error) {
			now += 7
			if string(data) == chatDeltaChunk {
				now += 12
			}
			return inner.Write(data)
		},
		flush: func() { now += 4 },
	}
	result, err := HandleStreamUpstreamResponse(input)
	if err != nil || !result.ProtocolValidatedSuccess || obs.ProtocolTerminalOutcome != "success" {
		t.Fatalf("result=%+v observation=%+v err=%v", result, obs, err)
	}
	// 1010 占位，1020 语义输出，1030 终态关窗，1041 首个正文分片写出并刷新。
	if int64PtrValue(result.FirstTokenMs) != int64(20) || int64PtrValue(obs.FirstOutputMs) != int64(920) ||
		int64PtrValue(obs.DownstreamFirstWriteMs) != int64(941) || obs.DownstreamWriteMs != 45 || obs.DownstreamMaxWriteMs != 23 {
		t.Fatalf("firstToken=%v firstOutput=%v firstWrite=%v total=%d max=%d", int64PtrValue(result.FirstTokenMs),
			int64PtrValue(obs.FirstOutputMs), int64PtrValue(obs.DownstreamFirstWriteMs), obs.DownstreamWriteMs, obs.DownstreamMaxWriteMs)
	}
	if got := recorder.Body.String(); got != heartbeat+placeholder+chatDeltaChunk+chatDoneChunk {
		t.Fatalf("body=%q", got)
	}
}

func TestStreamObservationFirstWriteRequiresSuccessfulBody(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		err  error
	}{
		{"failed", 0, io.ErrClosedPipe},
		{"partial_error", 1, io.ErrShortWrite},
		{"zero", 0, nil},
		{"short", 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := int64(1050)
			obs := &StreamObservation{RequestStartedAtMs: 100}
			p, _ := w11bNewFinalPipe(t, func(options *StreamPipeOptions) {
				options.NowMs = func() int64 { return now }
				options.StreamObservation = obs
			})
			p.downstream.Res = &observedStreamWriter{
				GatewayResponseWriter: p.downstream.Res,
				write:                 func([]byte) (int, error) { now += 15; return tc.n, tc.err },
				flush:                 func() { now += 5 },
			}
			_, err := p.writeDownstreamChunk([]byte(chatDeltaChunk), true)
			if !errors.Is(err, tc.err) || obs.DownstreamFirstWriteMs != nil || p.finishStreamResult(finishArgs{}).DownstreamFirstWriteMs != nil {
				t.Fatalf("first write on unsuccessful write, observation=%+v err=%v", obs, err)
			}
			if obs.DownstreamWriteMs != now-1050 || obs.DownstreamMaxWriteMs != now-1050 {
				t.Fatalf("lost blocked write duration: %+v", obs)
			}
		})
	}
}

func TestStreamObservationProtocolEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		want   string
	}{
		{"opaque_eof", []string{chatDeltaChunk}, ""},
		{"keepalive_only", []string{": ping\n\n"}, ""},
		{"empty_completion", []string{chatDoneChunk}, "failure"},
		{"explicit_failure", []string{w22TopLevelErrorFrame}, "failure"},
		{"failure_at_eof", []string{strings.TrimSpace(w22TopLevelErrorFrame)}, "failure"},
		{"success", []string{chatDeltaChunk, chatDoneChunk}, "success"},
		{"contradiction", []string{chatDeltaChunk, chatDoneChunk, w22TopLevelErrorFrame}, "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chunks [][]byte
			for _, chunk := range tc.chunks {
				chunks = append(chunks, []byte(chunk))
			}
			obs := &StreamObservation{RequestStartedAtMs: 1000}
			options := w22WindowOptions(func() int64 { return 1000 })
			options.StreamObservation = obs
			result, err := runPipe(NewSliceUpstreamBody(chunks...), nil, options, &failureRecorder{}, 1000)
			if err != nil || obs.ProtocolTerminalOutcome != tc.want {
				t.Fatalf("outcome=%q want=%q result=%+v err=%v", obs.ProtocolTerminalOutcome, tc.want, result, err)
			}
		})
	}
}

func TestStreamObservationTerminalSurvivesEarlyReturn(t *testing.T) {
	obs := &StreamObservation{RequestStartedAtMs: 100}
	stop := errors.New("before commit")
	options := StreamPipeOptions{
		StreamObservation:      obs,
		BeforeDownstreamCommit: func(string) error { return stop },
	}
	_, err := runPipe(NewSliceUpstreamBody([]byte(chatDeltaChunk+chatDoneChunk)), nil, options, &failureRecorder{}, 1000)
	if !errors.Is(err, stop) || obs.ProtocolTerminalOutcome != "success" || obs.DownstreamFirstWriteMs != nil {
		t.Fatalf("observation=%+v err=%v", obs, err)
	}
}

func TestStreamObservationAbortBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, data, want string
	}{
		{"before_terminal", chatDeltaChunk, ""},
		{"after_terminal", chatDeltaChunk + chatDoneChunk, "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &chanBody{ch: make(chan ChunkResult, 2)}
			body.push([]byte(tc.data))
			body.fail(&UpstreamRequestAbortedError{UpstreamRequestStarted: true})
			obs := &StreamObservation{RequestStartedAtMs: 100}
			options := StreamPipeOptions{StreamObservation: obs, Interceptor: &w11bPassInterceptor{}}
			result, err := runPipe(body, nil, options, &failureRecorder{}, 1000)
			if obs.ProtocolTerminalOutcome != tc.want || result.Completed != (tc.want == "success") ||
				IsUpstreamRequestAbortedError(err) != (tc.want == "") {
				t.Fatalf("observation=%+v result=%+v err=%v", obs, result, err)
			}
		})
	}
}

func TestStreamObservationGeminiTerminalEvidence(t *testing.T) {
	const text = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]}}]}\n\n"
	const stop = "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}"
	abort := &UpstreamRequestAbortedError{UpstreamRequestStarted: true}
	for _, tc := range []struct {
		name, tail, terminal string
		endErr               error
		interrupted          bool
	}{
		{"output_then_cancel", "", "", abort, false},
		{"output_then_read_error", "", "", io.ErrUnexpectedEOF, true},
		{"output_then_eof", "", "", io.EOF, false},
		{"explicit_then_cancel", stop + "\n\n", "success", abort, false},
		{"explicit_at_finish", stop, "success", io.EOF, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &chanBody{ch: make(chan ChunkResult, 2)}
			body.push([]byte(text + tc.tail))
			// Next 必须返回一个结果，直接关通道代表 io.ErrUnexpectedEOF。
			body.ch <- ChunkResult{Err: tc.endErr}
			obs := &StreamObservation{RequestStartedAtMs: 100}
			result, err := runPipe(body, nil, StreamPipeOptions{
				Driver: NewGeminiResponseDriver().StreamDriver(), PreCommitReplayWindowDisabled: true,
				StreamObservation: obs, Interceptor: &w11bPassInterceptor{},
			}, &failureRecorder{}, 1000)
			// 兼容层仍按已提交的 Gemini 输出完成结算，观测只认显式终态。
			if err != nil || !result.Completed || obs.ProtocolTerminalOutcome != tc.terminal ||
				obs.Interrupted != tc.interrupted || obs.FirstOutputMs == nil || obs.DownstreamFirstWriteMs == nil {
				t.Fatalf("observation=%+v result=%+v err=%v", obs, result, err)
			}
		})
	}
}

func TestStreamObservationInteractionAffinityFailure(t *testing.T) {
	input, recorder := interactionAffinityStreamInput(t)
	input.UpstreamResponse.Body = NewSliceUpstreamBody([]byte("event: interaction.completed\n" +
		"data: {\"type\":\"interaction.completed\",\"interaction\":{\"id\":\"ix_sse\",\"status\":\"completed\"}}\n\n"))
	input.StreamObservation = &StreamObservation{RequestStartedAtMs: 100}
	failure := &gatewaygemini.AffinityUnavailableError{Op: "remember", Err: errors.New("store down")}
	input.InteractionAffinityRemember = func(id string) error {
		if id != "ix_sse" {
			t.Fatalf("interaction id=%q", id)
		}
		return failure
	}
	_, err := HandleStreamUpstreamResponse(input)
	obs := input.StreamObservation
	if !errors.Is(err, failure) || obs.ProtocolTerminalOutcome != "success" ||
		obs.DownstreamFirstWriteMs != nil || recorder.Body.Len() != 0 {
		t.Fatalf("observation=%+v body=%q err=%v", obs, recorder.Body.String(), err)
	}
}

func TestStreamObservationPrecommitFailureWrite(t *testing.T) {
	const role = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	for _, tc := range []struct {
		name, body string
		short      bool
	}{
		{"body_and_error", role, false},
		{"short_body_and_error", role, true},
		{"error_only", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, recorder := newInputFixture(nil, 200, nil)
			now := int64(1000)
			input.Deps = &FinalizationDeps{NowMs: func() int64 { return now }}
			input.ClientStrategy = &ClientStrategyView{DownstreamProtocol: "chat_completions_sse"}
			obs := &StreamObservation{RequestStartedAtMs: 100}
			input.StreamObservation = obs
			inner := input.Downstream.Res
			flushes := 0
			input.Downstream.Res = &observedStreamWriter{
				GatewayResponseWriter: inner,
				write: func(data []byte) (int, error) {
					if flushes != 1 {
						t.Fatalf("expected only header flush before body write, got %d", flushes)
					}
					now += 7
					if tc.short && string(data) == role {
						return 1, io.ErrShortWrite
					}
					return inner.Write(data)
				},
				flush: func() { flushes++; now += 4 },
			}
			got := writePreCommitStreamFailureToClient(&input, StreamPipeResult{
				Message: "upstream failed", ErrorCode: "upstream_protocol_failure", UncommittedResponseBody: []byte(tc.body),
			}, input.Driver)
			duration := int64(11)
			if tc.body != "" {
				duration += 7
			}
			// 先刷新响应头，再统一刷新正文与错误帧。首写时刻包含头刷新，写耗时不含。
			if flushes != 2 || obs.DownstreamWriteMs != duration || obs.DownstreamMaxWriteMs != duration ||
				!strings.Contains(recorder.Body.String(), "\"error\"") || !strings.HasPrefix(string(got), tc.body) {
				t.Fatalf("flushes=%d observation=%+v body=%q", flushes, obs, recorder.Body.String())
			}
			if tc.body != "" && !tc.short {
				if first := obs.DownstreamFirstWriteMs; first == nil || *first != 922 {
					t.Fatalf("first write got=%v, want=922ms", int64PtrValue(first))
				}
				if recorder.Body.String() != string(got) {
					t.Fatalf("body got=%q, want=%q", recorder.Body.String(), got)
				}
			} else if obs.DownstreamFirstWriteMs != nil {
				t.Fatalf("unexpected first write=%d", *obs.DownstreamFirstWriteMs)
			}
		})
	}
}

func TestStreamObservationInterceptedErrorAfterSuccess(t *testing.T) {
	obs := &StreamObservation{RequestStartedAtMs: 100}
	options := StreamPipeOptions{
		StreamObservation: obs,
		Interceptor: &w11bPassInterceptor{onPush: func(chunk []byte) StreamInterceptorSseResult {
			if string(chunk) == w22TopLevelErrorFrame {
				return StreamInterceptorSseResult{Intercepted: &ResponseInspectionDecision{
					FrameType: gatewayproto.FrameTypeError, DownstreamWritten: true,
				}}
			}
			return StreamInterceptorSseResult{Chunks: [][]byte{chunk}}
		}},
	}
	result, err := runPipe(NewSliceUpstreamBody([]byte(chatDeltaChunk+chatDoneChunk), []byte(w22TopLevelErrorFrame)), nil, options, &failureRecorder{}, 1000)
	if err != nil || result.Completed || obs.ProtocolTerminalOutcome != "failure" {
		t.Fatalf("observation=%+v result=%+v err=%v", obs, result, err)
	}
}
