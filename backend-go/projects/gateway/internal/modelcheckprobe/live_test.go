package modelcheckprobe

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// TestLiveModelCheck is opt-in and intentionally has no credentials or fixed
// endpoint in source. It provides a repeatable operator path for a manual
// single-mode live probe while keeping result evidence bounded to test logs.
// J3B_LIVE_PROFILE 已退役：单档后不再有档位语义，EndpointMode 由探针契约
// （Responses 协议固定 responses_sse）决定。
func TestLiveModelCheck(t *testing.T) {
	endpoint := strings.TrimSpace(os.Getenv("J3B_LIVE_ENDPOINT"))
	apiKey := strings.TrimSpace(os.Getenv("J3B_LIVE_API_KEY"))
	model := strings.TrimSpace(os.Getenv("J3B_LIVE_MODEL"))
	if endpoint == "" || apiKey == "" || model == "" {
		t.Skip("set J3B_LIVE_ENDPOINT, J3B_LIVE_API_KEY, and J3B_LIVE_MODEL to run a live model check")
	}
	supportedModels := splitLiveModels(os.Getenv("J3B_LIVE_SUPPORTED_MODELS"))
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	items, err := RunSuite(ctx, Suite{
		Endpoint:        endpoint,
		Headers:         http.Header{"Authorization": []string{"Bearer " + apiKey}},
		Model:           model,
		Protocol:        modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode:    modelcheckprotocol.EndpointModeResponsesSSE,
		SupportedModels: supportedModels,
		Client:          &http.Client{},
		Retry: RetryOptions{Policy: TimeoutPolicy{
			FirstResponse: 120 * time.Second,
			StreamIdle:    30 * time.Second,
			FirstSemantic: 600 * time.Second,
			NonStream:     600 * time.Second,
		}},
	}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	statusCounts := map[string]int{}
	requestFailures := 0
	for _, item := range items {
		statusCounts[item.Status]++
		if evidenceBool(item.Evidence, "requestFailure") {
			requestFailures++
		}
		t.Logf("live item kind=%s status=%s httpStatus=%v retryAttempts=%v modelMismatch=%v", item.Kind, item.Status, item.Evidence["httpStatus"], item.Evidence["retryAttemptCount"], item.Evidence["modelMismatch"])
	}
	summary := SummarizeChecksWithQuizConfigured(items, 0)
	t.Logf("live model check model=%s itemStatus=%v requestFailures=%d summary=%s scoreAvailable=%v score=%d", model, statusCounts, requestFailures, summary.Level, summary.ScoreAvailable, summary.Score)
}

func splitLiveModels(value string) []string {
	models := make([]string, 0)
	for _, value := range strings.Split(value, ",") {
		if value = strings.TrimSpace(value); value != "" {
			models = append(models, value)
		}
	}
	return models
}
