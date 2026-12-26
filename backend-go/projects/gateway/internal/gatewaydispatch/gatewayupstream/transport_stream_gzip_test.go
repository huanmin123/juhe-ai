package gatewayupstream

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStreamGzipHeaderUnderBodyWatch(t *testing.T) {
	for _, tc := range []struct{ name, encoding string }{
		{"迟到的压缩头", "gzip"},
		{"迟到的压缩头", "identity, x-gzip"},
		{"压缩头错误", "x-gzip"},
		{"等待压缩头时取消", "x-gzip"},
		{"等待压缩头时空闲超时", "x-gzip"},
	} {
		t.Run(tc.name+"/"+tc.encoding, func(t *testing.T) {
			send := make(chan struct{})
			const payload = "data: [DONE]\n\n"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", tc.encoding)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-send:
				}
				if tc.name == "压缩头错误" {
					_, _ = io.WriteString(w, "invalid gzip header")
					return
				}
				z := gzip.NewWriter(w)
				_, _ = io.WriteString(z, payload)
				_ = z.Close()
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			governor := NewBoundedConcurrencyGovernor(1)
			opts := UpstreamRequestOptions{
				Method: http.MethodGet, FirstByteDeadlineTransport: "stream",
				// 显式协商，避免 net/http 自动解压。
				Header: http.Header{"Accept-Encoding": {"gzip"}},
			}
			if tc.name == "等待压缩头时空闲超时" {
				timeout := int64(100)
				opts.TimeoutMs, opts.DisableHeaderSocketTimeout = &timeout, true
			}
			resp, err := RequestUpstream(ctx, server.URL, opts, TransportDeps{Governor: governor})
			if err != nil {
				t.Fatalf("正文尚未发送时应先交接响应头: %v", err)
			}
			defer resp.Body.Close()
			if resp.Uncompressed || len(governor.semaphore) != 1 {
				t.Fatal("应由网关解压且持有上游槽")
			}
			switch tc.name {
			case "等待压缩头时取消":
				cancel()
			case "等待压缩头时空闲超时":
				// 停在压缩头之前，等待真实正文 watchdog。
			default:
				close(send)
			}
			data, err := io.ReadAll(resp.Body)
			var started *StartedBodyTransportError
			var timeout *UpstreamRequestTimeoutError
			switch tc.name {
			case "迟到的压缩头":
				if err != nil || string(data) != payload {
					t.Fatalf("解压结果=%q err=%v", data, err)
				}
			case "压缩头错误":
				if !errors.As(err, &started) || !errors.Is(err, gzip.ErrHeader) {
					t.Fatalf("未保留解码错误: %v", err)
				}
			case "等待压缩头时取消":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("未保留取消: %v", err)
				}
			case "等待压缩头时空闲超时":
				if !errors.As(err, &timeout) || ctx.Err() != nil {
					t.Fatalf("正文空闲未生效: %v", err)
				}
			}
			_ = resp.Body.Close()
			if len(governor.semaphore) != 0 {
				t.Fatal("读取收尾后上游槽未释放")
			}
		})
	}
}

func TestStreamGzipUnknownEncodingBeforeBodyRead(t *testing.T) {
	for _, tc := range []struct{ encoding, unknown string }{
		{"zstd, gzip", "zstd"},
		{"zstd, custom, x-gzip", "custom"},
		{"gzip, zstd", "zstd"},
	} {
		t.Run(tc.encoding, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Encoding", tc.encoding)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			governor := NewBoundedConcurrencyGovernor(1)
			resp, err := RequestUpstream(ctx, server.URL, UpstreamRequestOptions{
				Method: http.MethodGet, FirstByteDeadlineTransport: "stream",
			}, TransportDeps{Governor: governor})
			if resp != nil {
				_ = resp.Body.Close()
				t.Fatal("未知编码应在交接正文之前返回错误")
			}
			var unsupported *UnsupportedUpstreamResponseEncodingError
			if ctx.Err() != nil || !errors.As(err, &unsupported) || unsupported.Message != "不支持的上游响应压缩编码: "+tc.unknown {
				t.Fatalf("未按逆序在读取正文前拒绝未知编码: err=%v ctx=%v", err, ctx.Err())
			}
			if len(governor.semaphore) != 0 {
				t.Fatal("拒绝未知编码后上游槽未释放")
			}
		})
	}
}
