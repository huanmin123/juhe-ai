package gatewayresponse

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestStreamBackpressureCanceledDuringBatchFlush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &chanBody{ch: make(chan ChunkResult, 2)}
		defer upstream.end()
		upstream.push([]byte(chatDeltaChunk))
		upstream.push([]byte(chatDeltaChunk))
		body := newCountingBody(upstream)
		cancel := make(chan struct{})
		failures := &failureRecorder{}
		input := streamPipeInputForCloseTest(body, cancel, StreamPipeOptions{RetryBeforeDownstreamWriteUntilOutput: true}, failures.handle)
		input.StartedAtMs = time.Now().UnixMilli()
		recorder, downstream := newDownstream()
		flushes := 0
		input.Downstream.Res = &observedStreamWriter{
			GatewayResponseWriter: downstream.Res,
			write:                 downstream.Res.Write,
			flush: func() {
				flushes++
				if flushes == 1 {
					if len(upstream.ch) != 0 || time.Now().UnixMilli()-input.StartedAtMs != StreamReplayWindowTimeoutMs {
						t.Fatal("应在两块都已进入重放窗口后，等关窗触发首次刷新")
					}
					close(cancel)
				}
			},
		}
		result, err := PipeUpstreamStream(input)
		body.assertReleasedExactlyOnce(t, "同批首刷取消")
		if !IsUpstreamRequestAbortedError(err) || result.Completed || result.TransportFailure != nil ||
			failures.count() != 0 || flushes != 1 || recorder.Body.String() != chatDeltaChunk {
			t.Fatalf("取消后仍继续刷新或误判失败，刷新=%d 正文=%q 结果=%+v 错误=%v", flushes, recorder.Body.String(), result, err)
		}
	})
}
