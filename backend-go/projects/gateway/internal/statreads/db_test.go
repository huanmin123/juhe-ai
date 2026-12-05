package statreads

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestObserveStatReadRecordsBoundedEndpoint(t *testing.T) {
	var gotEndpoint string
	var gotDuration time.Duration
	deps := &Deps{ObserveDuration: func(endpoint string, duration time.Duration) {
		gotEndpoint, gotDuration = endpoint, duration
	}}
	handler := deps.observeStatRead(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/__aisys__/api/stats/account-usage?pageSize=50&accountIds=secret-id", nil))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d", recorder.Code)
	}
	if gotEndpoint != "stats/account-usage" {
		t.Fatalf("endpoint label = %q，不得带查询参数或账户 ID", gotEndpoint)
	}
	if gotDuration < 0 {
		t.Fatalf("duration = %v", gotDuration)
	}
}

func TestStatReadEndpointLabel(t *testing.T) {
	cases := map[string]string{
		"/__aisys__/api/stats/account-usage":                     "stats/account-usage",
		"/__aisys__/api/stats/account-usage/summary":             "stats/account-usage/summary",
		"/__aisys__/api/my-stats/account-usage/trend":            "stats/account-usage/trend",
		"/__aisys__/api/my-stats/account-usage/options":          "stats/account-usage/options",
		"/__aisys__/api/stats/usage-overview/summary":            "stats/usage-overview/summary",
		"/__aisys__/api/my-stats/usage-overview/daily-trend":     "stats/usage-overview/daily-trend",
		"/__aisys__/api/stats/usage-overview/hourly-trend":       "stats/usage-overview/hourly-trend",
		"/__aisys__/api/stats/usage-overview/model-distribution": "stats/usage-overview/model-distribution",
		"/__aisys__/api/stats/usage-overview/errors":             "stats/usage-overview/errors",
		"/__aisys__/api/stats/ai-performance":                    "stats/ai-performance",
		"/__aisys__/api/my-stats/ai-performance/series":          "stats/ai-performance/series",
		"/__aisys__/api/stats/ai-health":                         "stats/ai-health",
		"/__aisys__/api/my-stats/ai-health/hour-detail":          "stats/ai-health/hour-detail",
		"/__aisys__/api/stats/unknown":                           "stats/other",
		"/__aisys__/api/usage-records":                           "usage-records",
		"/__aisys__/api/my-usage-records":                        "usage-records",
		"/__aisys__/api/accounts/acc-1":                          "other",
	}
	for path, want := range cases {
		if got := statReadEndpointLabel(path); got != want {
			t.Fatalf("statReadEndpointLabel(%q) = %q, want %q", path, got, want)
		}
	}
}
