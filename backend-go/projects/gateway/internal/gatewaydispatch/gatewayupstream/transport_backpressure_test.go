package gatewayupstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestStreamBackpressureTransportIdle(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream bool
	}{
		{"流式交付阻塞后读到就绪数据，再遇真空闲", true},
		{"非流式维持连续计时", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				releases := 0
				body := newSlotReleasingBodyWithCancel(reader, func() { releases++ }, func() {
					_ = writer.CloseWithError(context.Canceled)
				}, 30*time.Second)
				defer body.Close()
				body.pauseIdleBetweenReads = tc.stream
				body.armIdleWatch()
				go func() { _, _ = io.WriteString(writer, "ab") }()
				buf := make([]byte, 1)
				if n, err := body.Read(buf); err != nil || n != 1 || buf[0] != 'a' {
					t.Fatalf("首块读取失败 n=%d err=%v", n, err)
				}
				// 第二个字节一直就绪，但转发第一块花费的时间已超过传输层预算。
				<-time.After(40 * time.Second)
				if tc.stream {
					if n, err := body.Read(buf); err != nil || n != 1 || buf[0] != 'b' {
						t.Fatalf("等待转发不应取消仍有数据的上游 n=%d err=%v", n, err)
					}
				}
				start := time.Now()
				n, err := body.Read(buf)
				var timeout *UpstreamRequestTimeoutError
				if !errors.As(err, &timeout) || n != 0 {
					t.Fatalf("真正的空闲应保留上游超时错误 n=%d err=%v", n, err)
				}
				want := time.Duration(0)
				if tc.stream {
					want = 30 * time.Second
				}
				if got := time.Since(start); got != want {
					t.Fatalf("空闲截止耗时=%v，预期=%v", got, want)
				}
				if err := body.Close(); err != nil || releases != 1 {
					t.Fatalf("关闭后并发槽归还次数=%d err=%v", releases, err)
				}
			})
		})
	}
}

func TestStreamBackpressureTransportResponseScope(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status          int
		transport, mime string
		pause           bool
	}{
		{"SSE 头优先", 200, "non_stream", "Text/Event-Stream; charset=utf-8", true},
		{"流请求无特定类型", 200, "stream", "text/plain", true},
		{"非流请求", 200, "non_stream", "text/plain", false},
		{"JSON", 200, "stream", "application/problem+json", false},
		{"二进制", 200, "stream", "application/x-7z-compressed", false},
		{"错误体带 SSE 头", 429, "stream", "text/event-stream", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.mime)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "ab")
			}))
			defer server.Close()
			response, err := RequestUpstream(t.Context(), server.URL, UpstreamRequestOptions{
				Method:                     http.MethodGet,
				FirstByteDeadlineTransport: tc.transport,
			}, TransportDeps{})
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			// 仅读一个字节，保证未到 EOF。直接核实当前定时器是否仍在运行，
			// 避免给回环网络设置毫秒级截止。
			if n, err := response.Body.Read(make([]byte, 1)); n != 1 || err != nil {
				t.Fatalf("读取首字节失败 n=%d err=%v", n, err)
			}
			body := response.Body.(*slotReleasingBody)
			if stopped := body.idleTimer.Stop(); stopped == tc.pause {
				t.Fatalf("读后计时器运行=%v，预期暂停=%v", stopped, tc.pause)
			}
		})
	}
}
