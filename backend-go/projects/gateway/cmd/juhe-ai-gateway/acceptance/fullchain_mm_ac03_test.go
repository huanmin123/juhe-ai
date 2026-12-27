package acceptance

import (
	"net/http"
	"strconv"
	"testing"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// TestMMAC03UnknownModelsDoNotTriggerBatchProbe verifies that a healthy
// account can learn paths on demand. One real request per model is allowed,
// while no extra batch probe is emitted for the other configured models.
// Automatic recovery is deliberately outside this test.
func TestMMAC03UnknownModelsDoNotTriggerBatchProbe(t *testing.T) {
	f := startFullchainFixture(t)
	const modelA = acceptanceModel
	upstreamKey := fullchainUpstreamKey(t, "MMAC03")
	// 当前账户契约最多保存 64 个支持模型。保留一个已暖机模型后，
	// 用其余 63 个路径覆盖同一条“按需学习、不批量探测”的边界。
	models := make([]string, 0, 63)
	for index := 1; index <= 63; index++ {
		model := "mm-ac-03-model-" + threeDigit(index)
		models = append(models, model)
		f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
			"model":          model,
			"scope":          "global",
			"status":         "active",
			"inputUsdPer1M":  0,
			"outputUsdPer1M": 0,
		}, wantStatus(http.StatusCreated))
	}

	supported := append([]string{modelA}, models...)
	route := f.newRoute("MMAC03", "normal", []fullchainGroupSpec{{
		accounts: []fullchainAccountSpec{{
			key: upstreamKey,
			extra: map[string]any{
				"supportedModels":        acceptanceExactModels(supported...),
				"healthCheckModel":       modelA,
				"backgroundProbeEnabled": false,
			},
		}},
	}}, nil, nil)
	f.mock.setDefault(upstreamKey, platformmock.ScenarioChatOK)

	// Establish the account's first successful source evidence before testing
	// the 63 previously unobserved model paths.
	first := f.chat(route.apiKey, chatBody(modelA, "MM-AC-03 establish healthy source"))
	if first.Status != http.StatusOK {
		t.Fatalf("source establishing request status=%d body=%s", first.Status, first.Body)
	}

	for _, model := range models {
		response := f.chat(route.apiKey, chatBody(model, "MM-AC-03 on-demand first use"))
		if response.Status != http.StatusOK {
			t.Fatalf("model %s request status=%d body=%s", model, response.Status, response.Body)
		}
		if got := len(f.mock.protocolCallsByKeyModel(upstreamKey, model)); got != 1 {
			t.Fatalf("model %s upstream calls=%d, want 1", model, got)
		}
	}

	totalProtocolCalls := len(f.mock.protocolCallsByKeyModel(upstreamKey, modelA))
	for _, model := range models {
		totalProtocolCalls += len(f.mock.protocolCallsByKeyModel(upstreamKey, model))
	}
	if totalProtocolCalls != 64 {
		t.Fatalf("total protocol upstream calls=%d, want 64 without batch probes", totalProtocolCalls)
	}
	if calls := f.mock.challengeCount(upstreamKey, ""); calls != 0 {
		t.Fatalf("unexpected probe calls=%d", calls)
	}
	snapshot := f.accountSnapshot(route.accountIDs[0])
	if status := str(snapshot["status"]); status != "active" {
		t.Fatalf("on-demand unknown model requests changed account status to %q", status)
	}
}

func threeDigit(value int) string {
	if value < 10 {
		return "00" + strconv.Itoa(value)
	}
	if value < 100 {
		return "0" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}
