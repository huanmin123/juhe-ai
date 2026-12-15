package gatewaydispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

type t387Attempt struct {
	account        string
	success, known bool
	cost           float64
}
type t387Scenario struct {
	name                     string
	successAt                int
	same, cross, unavailable bool
}

// 校验 mock 实际收到的请求；用量和价格仍来自独立的模拟假设。
func t387AssertChatRequest(t *testing.T, r *http.Request, expectedText string) {
	t.Helper()
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Stream      bool   `json:"stream"`
		ServiceTier string `json:"service_tier"`
	}
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		t.Errorf("非预期 chat 出站: method=%s path=%s content-type=%s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("出站 JSON: %v", err)
		return
	}
	if body.Model != "gpt-5.6-sol" || body.Stream || (body.ServiceTier != "" && body.ServiceTier != "default") || len(body.Messages) != 1 || body.Messages[0].Role != "user" || body.Messages[0].Content != expectedText {
		t.Errorf("出站模型/协议/负载不符: %+v", body)
	}
}

// 固定受控响应与模拟 usage；每请求重新创建引擎及 tracker，避免跨请求状态污染。
func t387Run(t *testing.T, budget int, s t387Scenario) ([]t387Attempt, bool, time.Duration) {
	t.Helper()
	var mu sync.Mutex
	attempts := []t387Attempt{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t387AssertChatRequest(t, r, "hi")
		mu.Lock()
		n := len(attempts) + 1
		ok := s.successAt > 0 && n == s.successAt
		known := ok || n%5 != 0
		var cost float64
		if known {
			input, output := float64(10), float64(0)
			if ok {
				input, output = 100, 20
			}
			c := billing.EstimateProviderCostUsd(billing.CostInput{ProviderCode: "openai", Model: "gpt-5.6-sol", ServiceTier: "default", InputTokens: &input, OutputTokens: &output})
			if c == nil {
				t.Error("模拟模型目录价不可用")
			} else {
				cost = *c
			}
		}
		attempts = append(attempts, t387Attempt{account: r.URL.Path, success: ok, known: known, cost: cost})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if ok {
			_, _ = io.WriteString(w, `{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"mock failure"}}`)
	}))
	defer server.Close()
	engine, driver, _ := newTestEngine(t)
	driver.partsHeaders = map[string]string{"Content-Type": "application/json"}
	engine.Config.RequestRealAttemptLimit = budget
	engine.Config.UpstreamRetryBackoffDelaysMs = []int64{0, 0, 0}
	driver.partsBody = `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"stream":false}`
	ids := []string{}
	count := 65
	if s.same {
		count = 1
	}
	if s.cross {
		count = 2
	}
	if s.unavailable {
		count = 1
	}
	driver.urlByAccount = map[string][]string{}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("a-%02d", i)
		ids = append(ids, id)
		driver.urlByAccount[id] = []string{server.URL + "/" + id + "/v1/chat/completions"}
	}
	if s.unavailable {
		driver.urlByAccount[ids[0]] = []string{}
	}
	accounts := testAccounts(ids...)
	for i := range accounts {
		accounts[i].SupportedModels = []string{"gpt-5.6-sol"}
	}
	req := newTestRequest(t, `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"stream":false}`)
	first := accounts
	if s.cross {
		first = accounts[:1]
	}
	args := fastDispatchArgs(t, req, first)
	args.UsageContext.TraceID = "t387-" + s.name
	args.WaitForRecoverableFailures = false
	if !s.same {
		args.Settings.SameAccountRetryFastFailMaxMs = 0
	}
	start := time.Now()
	result, err := engine.FetchFirstAvailableUpstream(context.Background(), args)
	if err != nil && s.cross {
		args.Accounts = accounts[1:]
		result, err = engine.FetchFirstAvailableUpstream(context.Background(), args)
	}
	elapsed := time.Since(start)
	ok := err == nil && result.Response != nil && result.Response.OK()
	if ok {
		_, readErr := io.Copy(io.Discard, result.Response.Body)
		if readErr != nil {
			t.Fatalf("读取响应: %v", readErr)
		}
		_ = result.Response.Body.Close()
		if result.ReleaseConcurrency != nil {
			result.ReleaseConcurrency()
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if int(args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts()) != len(attempts) {
		t.Fatalf("tracker 与 HTTP 次数不符: %d vs %d", args.RequestCoordination.RequestAttemptTracker.RealOutboundAttempts(), len(attempts))
	}
	if len(attempts) > budget {
		t.Fatalf("超出预算: %d > %d", len(attempts), budget)
	}
	expected := s.successAt > 0 && budget >= s.successAt
	if ok != expected {
		t.Fatalf("%s budget=%d success=%v attempts=%+v err=%v", s.name, budget, ok, attempts, err)
	}
	wantAttempts := budget
	if s.unavailable {
		wantAttempts = 0
	} else if s.successAt > 0 && s.successAt < wantAttempts {
		wantAttempts = s.successAt
	}
	if len(attempts) != wantAttempts {
		t.Fatalf("%s budget=%d 出站=%d want=%d", s.name, budget, len(attempts), wantAttempts)
	}
	seen := map[string]bool{}
	for i, a := range attempts {
		wantID := i
		if s.same {
			wantID = 0
		}
		wantPath := fmt.Sprintf("/a-%02d/v1/chat/completions", wantID)
		if a.account != wantPath {
			t.Fatalf("%s 第 %d 次账户路径=%s want=%s", s.name, i+1, a.account, wantPath)
		}
		if !s.same && seen[a.account] {
			t.Fatalf("%s 换号重复: %s", s.name, a.account)
		}
		seen[a.account] = true
	}
	if s.same && len(attempts) > 1 && attempts[0].account != attempts[1].account {
		t.Fatal("同号重试换号")
	}
	if s.cross && len(attempts) > 1 && attempts[0].account == attempts[1].account {
		t.Fatal("切组未换号")
	}
	return attempts, ok, elapsed
}

func TestT387RetryGradient(t *testing.T) {
	scenarios := []t387Scenario{{name: "healthy", successAt: 1}, {name: "same", successAt: 2, same: true}, {name: "cross", successAt: 2, cross: true}, {name: "second", successAt: 2}, {name: "third", successAt: 3}, {name: "fourth", successAt: 4}, {name: "eighth", successAt: 8}, {name: "sixteenth", successAt: 16}, {name: "thirtysecond", successAt: 32}, {name: "sixtyfourth", successAt: 64}, {name: "all_failed"}, {name: "unavailable", unavailable: true}}
	previousSuccess, previousOutbound := 0, 0
	for _, budget := range []int{1, 2, 3, 4, 8, 16, 32, 64} {
		successes, outbound, unknown, knownFailures := 0, 0, 0, 0
		successTraces := map[string]struct{}{}
		knownCost := float64(0)
		for _, s := range scenarios {
			attempts, ok, _ := t387Run(t, budget, s)
			if ok {
				trace := "t387-" + s.name
				if _, exists := successTraces[trace]; exists {
					t.Fatalf("重复成功 trace: %s", trace)
				}
				successTraces[trace] = struct{}{}
				successes = len(successTraces)
			}
			outbound += len(attempts)
			for _, a := range attempts {
				if a.known {
					knownCost += a.cost
					if !a.success {
						knownFailures++
					}
				} else {
					unknown++
				}
			}
			t.Logf("scenario budget=%d name=%s success=%t outbound=%d", budget, s.name, ok, len(attempts))
		}
		var samples []time.Duration
		for i := 0; i < 20; i++ {
			_, ok, d := t387Run(t, budget, t387Scenario{name: "health_sample", successAt: 1})
			if !ok {
				t.Fatal("健康失败")
			}
			samples = append(samples, d)
		}
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		t.Logf("HEALTH_SAMPLES mode=gradient budget=%d sorted=%v", budget, samples)
		t.Logf("RESULT budget=%d successes=%d rescued=%d outbound=%d extra=%d known_failures=%d unknown=%d cost_usd=%.10f cost_per_success=%.10f healthy_p95_ms=%.3f", budget, successes, successes-previousSuccess, outbound, outbound-previousOutbound, knownFailures, unknown, knownCost, knownCost/float64(successes), float64(samples[18].Microseconds())/1000)
		previousSuccess, previousOutbound = successes, outbound
	}
}
