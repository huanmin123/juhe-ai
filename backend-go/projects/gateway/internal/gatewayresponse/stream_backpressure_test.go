package gatewayresponse

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// 时间全部由 synctest 推进。同步写入时上游可以已有下一块，也可以一直静默。
func TestStreamBackpressureReady(t *testing.T) {
	for _, tc := range []struct {
		name         string
		write, flush time.Duration
	}{
		{"慢写", 40 * time.Second, 0},
		{"慢刷新", 0, 40 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				body := newCountingBody(NewSliceUpstreamBody([]byte(chatDeltaChunk), []byte(chatDoneChunk)))
				failures := &failureRecorder{}
				input := streamPipeInputForCloseTest(body, nil, StreamPipeOptions{}, failures.handle)
				input.StartedAtMs = time.Now().UnixMilli()
				recorder, downstream := newDownstream()
				input.Downstream.Res = &observedStreamWriter{
					GatewayResponseWriter: downstream.Res,
					write: func(data []byte) (int, error) {
						if tc.write > 0 {
							<-time.After(tc.write)
						}
						return downstream.Res.Write(data)
					},
					flush: func() {
						if tc.flush > 0 {
							<-time.After(tc.flush)
						}
					},
				}
				result, err := PipeUpstreamStream(input)
				body.assertReleasedExactlyOnce(t, tc.name)
				if err != nil || !result.Completed || !result.SemanticCommitted || result.TransportFailure != nil ||
					failures.count() != 0 || recorder.Body.String() != chatDeltaChunk+chatDoneChunk {
					t.Fatalf("上游已有下一块，慢写后应正常完成且仅写一次，结果=%+v 错误=%v 正文=%q", result, err, recorder.Body.String())
				}
			})
		})
	}
}

func TestStreamBackpressureIdle(t *testing.T) {
	for _, window := range []bool{false, true} {
		name := "直通写后再次读取"
		if window {
			name = "重放窗口到期批量写"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				upstream := &chanBody{ch: make(chan ChunkResult, 2)}
				defer upstream.end()
				upstream.push([]byte(chatDeltaChunk))
				upstream.push([]byte(chatDeltaChunk))
				body := newCountingBody(upstream)
				failures := &failureRecorder{}
				input := streamPipeInputForCloseTest(body, nil, StreamPipeOptions{RetryBeforeDownstreamWriteUntilOutput: window}, failures.handle)
				start := time.Now()
				input.StartedAtMs = start.UnixMilli()
				recorder, downstream := newDownstream()
				interrupts := 0
				input.Downstream.Interrupt = func() { interrupts++ }
				input.Downstream.Res = &observedStreamWriter{
					GatewayResponseWriter: downstream.Res,
					write:                 downstream.Res.Write,
					flush:                 func() { <-time.After(20 * time.Second) },
				}
				result, err := PipeUpstreamStream(input)
				body.assertReleasedExactlyOnce(t, name)
				// 直通写逐块重置，关窗写累计两次。等关窗的时间已占用空闲预算，不能重置。
				if elapsed := time.Since(start); elapsed != 70*time.Second || err != nil || result.Completed ||
					!result.SemanticCommitted || result.TransportFailure == nil || result.TransportFailure.Kind != "timeout" ||
					result.Message != StreamIdleTimeoutMessage(30) || interrupts != 1 || failures.count() != 1 ||
					recorder.Body.String() != strings.Repeat(chatDeltaChunk, 2) || (result.WindowDurationMs != nil) != window {
					t.Fatalf("已提交后应只中断一次，耗时=%v 中断=%d 失败=%d 结果=%+v 错误=%v", elapsed, interrupts, failures.count(), result, err)
				}
			})
		})
	}
}

func TestStreamBackpressureCanceled(t *testing.T) {
	for _, window := range []bool{false, true} {
		name := "直通写取消"
		if window {
			name = "关窗写取消"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				upstream := &chanBody{ch: make(chan ChunkResult, 1)}
				defer upstream.end()
				upstream.push([]byte(chatDeltaChunk))
				body := newCountingBody(upstream)
				cancel := make(chan struct{})
				failures := &failureRecorder{}
				input := streamPipeInputForCloseTest(body, cancel, StreamPipeOptions{RetryBeforeDownstreamWriteUntilOutput: window}, failures.handle)
				input.StartedAtMs = time.Now().UnixMilli()
				recorder, downstream := newDownstream()
				input.Downstream.Res = &observedStreamWriter{
					GatewayResponseWriter: downstream.Res,
					write:                 downstream.Res.Write,
					flush: func() {
						if recorder.Body.String() == chatDeltaChunk {
							upstream.push([]byte(chatDoneChunk))
							<-time.After(40 * time.Second)
							close(cancel)
						}
					},
				}
				result, err := PipeUpstreamStream(input)
				body.assertReleasedExactlyOnce(t, name)
				if !IsUpstreamRequestAbortedError(err) || result.TransportFailure != nil || failures.count() != 0 || recorder.Body.String() != chatDeltaChunk {
					t.Fatalf("写期间断开后不应继续写出或归因为上游异常，结果=%+v 错误=%v 正文=%q", result, err, recorder.Body.String())
				}
			})
		})
	}
}

func TestStreamBackpressurePrecommitWall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body := newCountingBody(NewSliceUpstreamBody([]byte(": ping\n\n"), []byte(chatDeltaChunk)))
		failures := &failureRecorder{}
		input := streamPipeInputForCloseTest(body, nil, StreamPipeOptions{}, failures.handle)
		input.StartedAtMs = time.Now().UnixMilli()
		deadline := input.StartedAtMs + 35_000
		input.Options.ResponsePrecommitDeadlineAtMs = &deadline
		inner := input.Downstream.Res
		input.Downstream.Res = &observedStreamWriter{
			GatewayResponseWriter: inner,
			write:                 inner.Write,
			flush:                 func() { <-time.After(40 * time.Second) },
		}
		result, err := PipeUpstreamStream(input)
		body.assertReleasedExactlyOnce(t, "提交前绝对墙钟")
		if err != nil || result.Completed || result.ErrorCode != GatewayRequestWallBudgetExhaustedCode ||
			result.TransportFailure != nil || result.SemanticCommitted || failures.count() != 0 {
			t.Fatalf("下游写等待不能延长绝对墙钟，结果=%+v 错误=%v", result, err)
		}
	})
}

// 客户端读完首帧即停读，第二帧真正刷到 HTTP 连接后保持 Flush 未返回。
// 用屏障固定断连顺序，不依赖操作系统何时填满 TCP 缓冲区。
func TestStreamBackpressureLoopbackDisconnect(t *testing.T) {
	governor := gatewaydispatch.NewBoundedConcurrencyGovernor(1)
	failures := &failureRecorder{}
	firstRead := make(chan struct{})
	flushed := make(chan struct{})
	upstreamClosed := make(chan struct{})
	stop := make(chan struct{})
	done := make(chan pipeOutcome, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatDeltaChunk)
		w.(http.Flusher).Flush()
		select {
		case <-firstRead:
		case <-stop:
			return
		}
		_, _ = io.WriteString(w, chatDeltaChunk)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(upstreamClosed)
		case <-stop:
		}
	}))
	defer upstream.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, err := gatewaydispatch.RequestUpstream(r.Context(), upstream.URL, gatewaydispatch.UpstreamRequestOptions{
			Method: http.MethodGet, FirstByteDeadlineTransport: "stream",
		}, gatewaydispatch.TransportDeps{Governor: governor})
		if err != nil {
			done <- pipeOutcome{err: err}
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		body := NewReaderUpstreamBody(r.Context(), res.Body)
		input := streamPipeInputForCloseTest(body, nil, StreamPipeOptions{}, failures.handle)
		input.Signal = r.Context()
		input.StartedAtMs = time.Now().UnixMilli()
		inner := gatewaypreauth.NewTrackingWriter(w)
		writes := 0
		input.Downstream.Res = &observedStreamWriter{
			GatewayResponseWriter: inner,
			write:                 inner.Write,
			flush: func() {
				inner.Flush()
				writes++
				if writes == 2 {
					close(flushed)
					select {
					case <-r.Context().Done():
					case <-stop:
					}
				}
			},
		}
		result, err := PipeUpstreamStream(input)
		done <- pipeOutcome{result, err}
	}))
	defer server.Close()
	defer close(stop)
	client := server.Client()
	client.Timeout = 10 * time.Second
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	first := make([]byte, len(chatDeltaChunk))
	if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != chatDeltaChunk {
		t.Fatalf("直连首帧=%q 错误=%v", first, err)
	}
	close(firstRead)
	select {
	case <-flushed:
	case <-time.After(5 * time.Second):
		t.Fatal("服务端未刷新第二帧")
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if !IsUpstreamRequestAbortedError(got.err) || got.result.TransportFailure != nil || failures.count() != 0 {
			t.Fatalf("HTTP 断开未正常取消上游，结果=%+v 错误=%v", got.result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP 客户端已断开，管道未结束")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-upstreamClosed:
	case <-ctx.Done():
		t.Fatal("上游未收到真实连接取消")
	}
	release, err := governor.Acquire(ctx)
	if err != nil {
		t.Fatalf("客户端断开后全局并发槽未归还：%v", err)
	}
	release()
}
