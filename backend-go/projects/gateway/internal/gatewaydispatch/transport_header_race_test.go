package gatewaydispatch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestHeaderDeadlineRaceLateAbortPreservesBody(t *testing.T) {
	for _, kind := range []string{"first_byte", "total_time"} {
		t.Run(kind, func(t *testing.T) {
			callbackStarted := make(chan struct{})
			allowCallback := make(chan struct{})
			callbackReturned := make(chan struct{})
			allowHeaders := make(chan struct{})
			var callbackOnce, headersOnce sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-allowHeaders:
				case <-r.Context().Done():
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "partial")
				w.(http.Flusher).Flush()
				select {
				case <-callbackReturned:
				case <-r.Context().Done():
					return
				}
				// 留出决策回调返回后的处理时间，使意外取消先于剩余正文可见。
				select {
				case <-r.Context().Done():
					return
				case <-time.After(150 * time.Millisecond):
				}
				_, _ = io.WriteString(w, "-done")
			}))
			defer func() {
				callbackOnce.Do(func() { close(allowCallback) })
				headersOnce.Do(func() { close(allowHeaders) })
				server.Close()
			}()

			deadline := int64(10)
			decision := func() FirstByteDeadlineAction {
				close(callbackStarted)
				<-allowCallback
				defer close(callbackReturned)
				return FirstByteDeadlineActionAbort
			}
			options := UpstreamRequestOptions{Method: http.MethodGet}
			if kind == "first_byte" {
				options.FirstByteDeadlineMs = &deadline
				options.OnFirstByteDeadline = func(FirstByteDeadlineDecisionInput) FirstByteDeadlineAction { return decision() }
			} else {
				options.TotalTimeDeadlineMs = &deadline
				options.OnTotalTimeDeadline = func(TotalTimeDeadlineDecisionInput) FirstByteDeadlineAction { return decision() }
			}
			type result struct {
				response *GatewayUpstreamResponse
				err      error
			}
			results := make(chan result, 1)
			go func() {
				response, err := RequestUpstream(context.Background(), server.URL, options, TransportDeps{})
				results <- result{response, err}
			}()
			select {
			case <-callbackStarted:
			case <-time.After(3 * time.Second):
				t.Fatal("deadline callback did not start")
			}
			headersOnce.Do(func() { close(allowHeaders) })
			var got result
			select {
			case got = <-results:
			case <-time.After(3 * time.Second):
				t.Fatal("response headers not received")
			}
			if got.err != nil {
				t.Fatalf("response headers: %v", got.err)
			}
			defer got.response.Body.Close()
			callbackOnce.Do(func() { close(allowCallback) })
			body, err := io.ReadAll(got.response.Body)
			if err != nil || string(body) != "partial-done" {
				t.Fatalf("body = %q, error = %v; want complete body without error", body, err)
			}
		})
	}
}

func TestHeaderDeadlineRaceEarlyAbortReleasesSlot(t *testing.T) {
	for _, kind := range []string{"first_byte", "total_time"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}))
			defer server.Close()
			deadline := int64(10)
			governor := NewBoundedConcurrencyGovernor(1)
			options := UpstreamRequestOptions{Method: http.MethodGet}
			if kind == "first_byte" {
				options.FirstByteDeadlineMs = &deadline
				options.OnFirstByteDeadline = func(FirstByteDeadlineDecisionInput) FirstByteDeadlineAction { return FirstByteDeadlineActionAbort }
			} else {
				options.TotalTimeDeadlineMs = &deadline
				options.OnTotalTimeDeadline = func(TotalTimeDeadlineDecisionInput) FirstByteDeadlineAction { return FirstByteDeadlineActionAbort }
			}
			_, err := RequestUpstream(context.Background(), server.URL, options, TransportDeps{Governor: governor})
			if kind == "first_byte" {
				var first *GatewayFirstByteTimeoutError
				if !errors.As(err, &first) || first.Source != FirstByteTimeoutSourceConfiguredDeadline || first.TimeoutMs != deadline {
					t.Fatalf("first-byte error = %v", err)
				}
			} else if !IsNormalRouteTotalTimeTimeoutError(err) {
				t.Fatalf("total-time error = %v", err)
			}
			var started *StartedTransportError
			if errors.As(err, &started) {
				t.Fatalf("local deadline marked as started transport error: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			release, err := governor.Acquire(ctx)
			if err != nil {
				t.Fatalf("slot was not released: %v", err)
			}
			release()
		})
	}
}
