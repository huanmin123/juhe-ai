package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
)

type t384ErrorReader struct{ err error }

func (r t384ErrorReader) Read([]byte) (int, error) { return 0, r.err }
func (r t384ErrorReader) Close() error             { return nil }

func TestT384FailedResponseBodyEvidence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("abc"))
	}))
	defer server.Close()
	truncated, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name              string
		body              io.ReadCloser
		encoding, traffic string
		ctx               context.Context
		want              int
	}{
		{"real-short-http", truncated.Body, "", gatewayTrafficSource, context.Background(), 1},
		{"complete", io.NopCloser(strings.NewReader("error")), "", gatewayTrafficSource, context.Background(), 0},
		{"capture-limit", io.NopCloser(strings.NewReader(strings.Repeat("x", int(chainFailureErrorBodyCaptureBytes)+1))), "", gatewayTrafficSource, context.Background(), 0},
		{"local-decoder", t384ErrorReader{io.ErrUnexpectedEOF}, "gzip", gatewayTrafficSource, context.Background(), 0},
		{"local-error", t384ErrorReader{errors.New("decode failed")}, "", gatewayTrafficSource, context.Background(), 0},
		{"timeout", t384ErrorReader{&gatewaydispatch.UpstreamRequestTimeoutError{Message: "timeout"}}, "", gatewayTrafficSource, context.Background(), 1},
		{"diagnostic", t384ErrorReader{io.ErrUnexpectedEOF}, "", "manual_account_test", context.Background(), 0},
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cases = append(cases, struct {
		name              string
		body              io.ReadCloser
		encoding, traffic string
		ctx               context.Context
		want              int
	}{"canceled", t384ErrorReader{io.ErrUnexpectedEOF}, "", gatewayTrafficSource, canceled, 0})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusBadGateway, http.Header{"Content-Encoding": []string{tc.encoding}}, tc.body)
			input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, tc.traffic)
			count := 0
			input.RecordBodyTransportFailure = func(error) { count++ }
			result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(tc.ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			if count != tc.want {
				t.Fatalf("evidence count=%d want=%d", count, tc.want)
			}
			if tc.traffic == gatewayTrafficSource && (result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt == nil || result.LastAttempt.Status != 502) {
				t.Fatalf("HTTP action/status changed: %+v", result)
			}
		})
	}
}

// net/http 自动解压时移除编码头；完整 HTTP 帧中的损坏 gzip 不可归因为传输中断。
func TestT384AutoGzipDecoderEOFNotTransportFailure(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, _ = gz.Write([]byte("error response"))
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	data := compressed.Bytes()[:compressed.Len()-4]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write(data)
	}))
	defer server.Close()
	response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet}, gatewaydispatch.TransportDeps{})
	if err != nil {
		t.Fatal(err)
	}
	if !response.Uncompressed || response.Header.Get("Content-Encoding") != "" {
		t.Fatalf("automatic decode metadata missing: %+v", response)
	}
	input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, gatewayTrafficSource)
	count := 0
	input.RecordBodyTransportFailure = func(error) { count++ }
	result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(context.Background(), input)
	if err != nil || count != 0 || result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt.Status != 502 {
		t.Fatalf("count=%d result=%+v err=%v", count, result, err)
	}
}

func TestT384RealFailedResponseBodyIdleTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	timeout := int64(100)
	response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet, TimeoutMs: &timeout}, gatewaydispatch.TransportDeps{})
	if err != nil {
		t.Fatal(err)
	}
	input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, gatewayTrafficSource)
	var observed error
	input.RecordBodyTransportFailure = func(err error) { observed = err }
	result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(context.Background(), input)
	var timeoutErr *gatewaydispatch.UpstreamRequestTimeoutError
	if err != nil || !errors.As(observed, &timeoutErr) || result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt.Status != 502 {
		t.Fatalf("evidence=%v result=%+v err=%v", observed, result, err)
	}
}

func TestT384InvalidCompressedFailureHeaderKeepsHTTP(t *testing.T) {
	for _, encoding := range []string{"gzip", "x-gzip"} {
		for _, raw := range []string{"bad-header", "\x1f"} {
			t.Run(encoding+"/"+fmt.Sprintf("%x", raw), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Encoding", encoding)
					w.WriteHeader(502)
					_, _ = w.Write([]byte(raw))
				}))
				defer server.Close()
				response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet, Header: http.Header{"Accept-Encoding": []string{"gzip"}}}, gatewaydispatch.TransportDeps{})
				if err != nil {
					t.Fatalf("known status must survive decoder failure: %v", err)
				}
				input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, gatewayTrafficSource)
				var count int
				input.RecordBodyTransportFailure = func(error) { count++ }
				result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(context.Background(), input)
				if err != nil || count != 0 || result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt.Status != 502 {
					t.Fatalf("count=%d result=%+v err=%v", count, result, err)
				}
			})
		}
	}
}

func TestT384MalformedChunkedIsTransportEvidence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, b, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = b.WriteString("HTTP/1.1 502 Bad Gateway\r\nTransfer-Encoding: chunked\r\n\r\nZ\r\n")
		_ = b.Flush()
	}))
	defer server.Close()
	response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet}, gatewaydispatch.TransportDeps{})
	if err != nil {
		t.Fatal(err)
	}
	input := gatewayFailedResponseInput(response, &failureDispatchAuditSink{}, gatewayTrafficSource)
	var count int
	input.RecordBodyTransportFailure = func(error) { count++ }
	result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(context.Background(), input)
	if err != nil || count != 1 || result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt.Status != 502 {
		t.Fatalf("count=%d result=%+v err=%v", count, result, err)
	}
}

func TestT384SuccessfulResponseInvalidGzipKeepsExistingError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write([]byte("bad-header"))
	}))
	defer server.Close()
	response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet, Header: http.Header{"Accept-Encoding": []string{"gzip"}}}, gatewaydispatch.TransportDeps{})
	var started *gatewaydispatch.StartedBodyTransportError
	if response != nil || !errors.As(err, &started) {
		t.Fatalf("2xx decode behavior changed: response=%+v err=%v", response, err)
	}
}

func TestT384CompressedFailureShortHeaderIdleTimeout(t *testing.T) {
	for _, encoding := range []string{"gzip", "x-gzip"} {
		t.Run(encoding, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Encoding", encoding)
				w.WriteHeader(502)
				_, _ = w.Write([]byte{0x1f, 0x8b, 0x08})
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type responseResult struct {
				response *gatewaydispatch.GatewayUpstreamResponse
				err      error
			}
			results := make(chan responseResult, 1)
			timeout := int64(80)
			go func() {
				resp, err := gatewaydispatch.RequestUpstream(ctx, server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet, Header: http.Header{"Accept-Encoding": []string{"gzip"}}, TimeoutMs: &timeout}, gatewaydispatch.TransportDeps{})
				results <- responseResult{resp, err}
			}()
			var r responseResult
			select {
			case r = <-results:
			case <-time.After(500 * time.Millisecond):
				cancel()
				t.Fatal("RequestUpstream blocked decoding the partial gzip header before the body watchdog")
			}
			if r.err != nil || r.response == nil || r.response.Status() != 502 {
				t.Fatalf("response=%+v err=%v", r.response, r.err)
			}
			input := gatewayFailedResponseInput(r.response, &failureDispatchAuditSink{}, gatewayTrafficSource)
			var observed error
			input.RecordBodyTransportFailure = func(err error) { observed = err }
			result, err := newFailureDispatcherForTest(&failureDispatchAffinity{}).HandleFailedUpstreamResponse(ctx, input)
			var timeoutErr *gatewaydispatch.UpstreamRequestTimeoutError
			if err != nil || !errors.As(observed, &timeoutErr) || result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt.Status != 502 {
				t.Fatalf("evidence=%v result=%+v err=%v", observed, result, err)
			}
		})
	}
}

func TestT384CompressedFailureCloseBeforeReadReleasesUpstream(t *testing.T) {
	canceled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(502)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		canceled <- struct{}{}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type responseResult struct {
		response *gatewaydispatch.GatewayUpstreamResponse
		err      error
	}
	results := make(chan responseResult, 1)
	go func() {
		resp, err := gatewaydispatch.RequestUpstream(ctx, server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet, Header: http.Header{"Accept-Encoding": []string{"gzip"}}}, gatewaydispatch.TransportDeps{})
		results <- responseResult{resp, err}
	}()
	var r responseResult
	select {
	case r = <-results:
	case <-time.After(500 * time.Millisecond):
		cancel()
		t.Fatal("RequestUpstream blocked before body could be closed")
	}
	if r.err != nil || r.response == nil {
		t.Fatalf("response=%+v err=%v", r.response, r.err)
	}
	if err := r.response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("upstream response body was not released")
	}
}

func TestT384CompressedFailureCompleteBodyStillDecoded(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte(`{"error":"upstream down"}`))
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	for _, encoding := range []string{"gzip", "x-gzip"} {
		t.Run(encoding, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Encoding", encoding)
				w.WriteHeader(502)
				_, _ = w.Write(buf.Bytes())
			}))
			defer server.Close()
			response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet, Header: http.Header{"Accept-Encoding": []string{"gzip"}}}, gatewaydispatch.TransportDeps{})
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			closeErr := response.Body.Close()
			if err != nil || closeErr != nil || string(body) != `{"error":"upstream down"}` {
				t.Fatalf("body=%q err=%v close=%v", body, err, closeErr)
			}
		})
	}
}
