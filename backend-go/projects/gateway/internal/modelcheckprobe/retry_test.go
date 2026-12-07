package modelcheckprobe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

func TestExecuteWithRetryRetriesNonOKThenStopsAtOK(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-terra","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	}))
	defer server.Close()
	request, err := BuildBasic(modelcheckprofile.ProtocolOpenAIResponses, "gpt-5.6-terra", "Reply with exactly: OK-MODEL-CHECK", false)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecuteWithRetry(context.Background(), request, Options{Endpoint: server.URL}, RetryOptions{
		AttemptTimeouts: []time.Duration{time.Second, time.Second, time.Second},
		Delay:           func(context.Context) error { return nil },
	})
	if err != nil || !result.Success || calls.Load() != 3 {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls.Load(), err)
	}
	if result.RetryAttemptCount != 2 || result.RetryMaxAttempts != 3 || len(result.AttemptStatusCodes) != 3 {
		t.Fatalf("retry evidence=%+v", result)
	}
}

func TestRetryOptionsForProfileUsesNodeThreeAttemptBudget(t *testing.T) {
	for _, profile := range []string{"quick", "full", "unknown"} {
		options := RetryOptionsForProfile(profile)
		if len(options.AttemptTimeouts) != 3 || options.AttemptTimeouts[0] != 20*time.Second || options.AttemptTimeouts[1] != 30*time.Second || options.AttemptTimeouts[2] != 40*time.Second {
			t.Fatalf("profile=%q attempts=%d want=3", profile, len(options.AttemptTimeouts))
		}
	}
}

// TestQuizRetryOptionsLadder 钉死题库两跳专用阶梯（2026-12-07 裁决）：三次
// 尝试、90/180/300 秒总时间口径，独立于通用探针阶梯 20/30/40。
func TestQuizRetryOptionsLadder(t *testing.T) {
	options := QuizRetryOptions()
	if len(options.AttemptTimeouts) != 3 {
		t.Fatalf("quiz ladder attempts=%d, want 3", len(options.AttemptTimeouts))
	}
	want := []time.Duration{90 * time.Second, 180 * time.Second, 300 * time.Second}
	for index, timeout := range want {
		if options.AttemptTimeouts[index] != timeout {
			t.Fatalf("quiz ladder[%d]=%v, want %v", index, options.AttemptTimeouts[index], timeout)
		}
	}
}

// TestQuizWorstCaseDuration 钉死题库最坏总时间推导：每题两跳，每跳最坏 =
// 阶梯和(570s)+重试等待(2×2s)=574s；n=1→1148s、n=3→3444s、n<=0→0。
func TestQuizWorstCaseDuration(t *testing.T) {
	cases := map[int]time.Duration{
		0:  0,
		-1: 0,
		1:  1148 * time.Second,
		3:  3444 * time.Second,
	}
	for questions, want := range cases {
		if got := QuizWorstCaseDuration(questions); got != want {
			t.Fatalf("QuizWorstCaseDuration(%d)=%v, want %v", questions, got, want)
		}
	}
}

func TestExecuteWithRetryDoesNotTrustAuthenticationStatusAsTerminal(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 5 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-terra","output_text":"OK-MODEL-CHECK"}`))
	}))
	defer server.Close()
	request, err := BuildBasic(modelcheckprofile.ProtocolOpenAIResponses, "gpt-5.6-terra", "Reply with exactly: OK-MODEL-CHECK", false)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecuteWithRetry(context.Background(), request, Options{Endpoint: server.URL}, RetryOptions{
		AttemptTimeouts: []time.Duration{time.Second, time.Second, time.Second, time.Second, time.Second},
		Delay:           func(context.Context) error { return nil },
	})
	if err != nil || !result.Success || calls.Load() != 5 || result.RetryAttemptCount != 4 || result.RetryMaxAttempts != 5 {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls.Load(), err)
	}
	if len(result.AttemptDetails) != 5 || len(result.RetryWaitDurations) != 4 {
		t.Fatalf("attempt evidence result=%+v", result)
	}
}

func TestExecuteWithRetryDoesNotRetryHTTP200ProviderErrorEnvelope(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"code":"model_not_found","message":"model unavailable"}}`))
	}))
	defer server.Close()
	request, err := BuildBasic(modelcheckprofile.ProtocolOpenAIResponses, "gpt-5.6-terra", "Reply with exactly: OK-MODEL-CHECK", false)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecuteWithRetry(context.Background(), request, Options{Endpoint: server.URL}, RetryOptions{
		AttemptTimeouts: []time.Duration{time.Second, time.Second, time.Second},
		Delay:           func(context.Context) error { return nil },
	})
	if err != nil || result.Success || result.HTTPStatus != http.StatusOK || calls.Load() != 1 || isTerminalProbeFailure(result) {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls.Load(), err)
	}
}

func TestEvaluateBasicNonOKIsExcluded(t *testing.T) {
	item := EvaluateBasic(Result{HTTPStatus: http.StatusTooManyRequests, ErrorMessage: "J3b upstream returned HTTP 429", RetryAttemptCount: 2, RetryMaxAttempts: 3, AttemptStatusCodes: []int{429, 429, 429}}, "gpt-5.6-terra")
	if item.Status != "skipped" || item.MaxScore != 0 || item.Evidence["requestFailure"] != true || item.Evidence["excludedFromScoring"] != true {
		t.Fatalf("item=%+v", item)
	}
}

func TestModelMatchesRequiresExactOrDateSuffixedIdentity(t *testing.T) {
	for _, test := range []struct {
		name, actual string
		want         bool
	}{
		{name: "exact", actual: "gpt-5.6-sol", want: true},
		{name: "date suffix", actual: "gpt-5.6-sol-2026-08-31", want: true},
		{name: "date suffix punctuation", actual: "gpt-5.6-sol-2026-08-31.preview", want: true},
		{name: "missing", actual: "", want: false},
		{name: "arbitrary suffix", actual: "gpt-5.6-sol-preview", want: false},
		{name: "invalid date", actual: "gpt-5.6-sol-2026-8-31", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := modelMatches(test.actual, "gpt-5.6-sol"); got != test.want {
				t.Fatalf("modelMatches(%q)=%v, want %v", test.actual, got, test.want)
			}
		})
	}
}
