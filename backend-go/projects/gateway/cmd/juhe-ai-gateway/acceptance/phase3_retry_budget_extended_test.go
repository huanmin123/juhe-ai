package acceptance

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// 阶段三扩展验收（T374）：补齐阶段三对照实验报告 not_covered 中的可控
// 场景。门控与 phase3_retry_budget_test.go 相同：
//   JUHE_AI_TEST_EXTERNAL=1 + JUHE_AI_E2E_FULLCHAIN=1 + JUHE_AI_E2E_PHASE3=1
//
// 覆盖：
//   - 健康首发预热后 N=20 采样与 p50/p95（冷启动样例单独记录）；
//   - 真实 502 同账户瞬时失败重试（同账户 502→200，不是 SkipAccount）；
//   - 持续故障后恢复（403 冷却 → 备账户承接 → clearFailureState 恢复）；
//   - 混合模型（自定义模型 + acceptanceModel 同路由）；
//   - 不同协议车道（/v1/responses 第二尝试成功；使用显式 responses 单协议账户，
//     因为 v3 单协议账户默认 chat_completions 面不承接 /v1/responses）；
//   - 流式响应体 SSE 帧断言（Content-Type、首帧、终帧、[DONE]）；
//   - 客户端取消（已出站取消记 downstream_closed、不自动重试、并发槽释放）；
//   - 成本配对（chat 与 responses 两个协议车道各两条自定义目录价模型，失败尝试行
//     + 成功尝试行直读 usage_records，失败行缺成本单列不当作 0；每模型首个请求
//     A 400 → B 成功，第二个请求因 400 触发模型短屏蔽直接由 B 成功，每模型固定
//     1 条失败行 + 2 条成功行）。
//
// 设置 JUHE_AI_PHASE3_EXTENDED_REPORT=/abs/path.json 时写出机器可读原始
// 产物（仅状态、命中数、耗时、模型名与目录价，不含密钥/连接串）。
//
// 不读取生产，不使用真实供应商；所有请求均指向进程内 mock 上游。

const (
	phase3ExtendedMixedModel = "phase3-mixed-model"
	phase3ExtendedCostAModel = "phase3-cost-a"
	phase3ExtendedCostBModel = "phase3-cost-b"
	phase3ExtendedCostAResp  = "phase3-cost-a-resp"
	phase3ExtendedCostBResp  = "phase3-cost-b-resp"
)

type phase3ExtendedAttempt struct {
	Key      string `json:"key"`
	Model    string `json:"model"`
	Path     string `json:"path"`
	Scenario string `json:"scenario"`
	Success  bool   `json:"success"`
}

type phase3ExtendedRecord struct {
	Label     string                  `json:"label"`
	Expected  string                  `json:"expected"`
	Status    int                     `json:"status"`
	Calls     int                     `json:"total_calls"`
	ByKey     map[string]int          `json:"calls_by_key"`
	Attempts  []phase3ExtendedAttempt `json:"attempts"`
	ElapsedMs float64                 `json:"elapsed_ms"`
	SamplesMs []float64               `json:"samples_ms,omitempty"`
	P50Ms     float64                 `json:"p50_ms,omitempty"`
	P95Ms     float64                 `json:"p95_ms,omitempty"`
	Extra     map[string]any          `json:"extra,omitempty"`
}

type phase3ExtendedCostSummary struct {
	Lane                     string         `json:"lane"`
	Endpoint                 string         `json:"endpoint,omitempty"`
	Model                    string         `json:"model"`
	Requests                 int            `json:"requests"`
	AttemptRows              int            `json:"attempt_rows"`
	SuccessRows              int            `json:"success_rows"`
	FailedRows               int            `json:"failed_rows"`
	UniqueSuccessTraces      int            `json:"unique_success_traces"`
	PricedSuccessRows        int            `json:"priced_success_rows"`
	MissingCostAttemptRows   int            `json:"missing_cost_attempt_rows"`
	KnownAttemptCostUsd      float64        `json:"known_attempt_cost_usd"`
	KnownFailureCostUsd      float64        `json:"known_failure_cost_usd"`
	CostPerUniqueSuccessUsd  *float64       `json:"cost_per_unique_success_usd,omitempty"`
	PricingStatuses          map[string]int `json:"pricing_statuses"`
	FailedRowsWithNullCost   int            `json:"failed_rows_with_null_cost"`
	FailedRowsWithUsageError int            `json:"failed_rows_with_status_code"`
	InputTokensOnSuccess     int64          `json:"input_tokens_on_success"`
	OutputTokensOnSuccess    int64          `json:"output_tokens_on_success"`
}

type phase3ExtendedReport struct {
	Experiment   string                               `json:"experiment"`
	Test         string                               `json:"test"`
	GeneratedAt  string                               `json:"generated_at"`
	AttemptLimit string                               `json:"attempt_limit"`
	Results      []phase3ExtendedRecord               `json:"results"`
	CostPairing  map[string]phase3ExtendedCostSummary `json:"cost_pairing,omitempty"`
	Notes        []string                             `json:"notes"`
}

type phase3UsageRow struct {
	ID                  string
	TraceID             string
	Endpoint            string
	Model               string
	Success             bool
	StatusCode          sql.NullInt64
	FailureAttribution  sql.NullString
	InputTokens         sql.NullInt64
	OutputTokens        sql.NullInt64
	CostUsd             sql.NullFloat64
	UsageMissing        bool
	PricingModel        sql.NullString
	PricingStatus       sql.NullString
	PricingStatusReason sql.NullString
}

func phase3ScenarioSucceeded(scenario platformmock.Scenario) bool {
	switch scenario {
	case platformmock.ScenarioChatOK, platformmock.ScenarioChatEcho, platformmock.ScenarioChatStream, platformmock.ScenarioToolCall:
		return true
	default:
		return false
	}
}

func phase3KeyAttempts(f *fullchainFixture, key, model string) []phase3ExtendedAttempt {
	calls := f.mock.protocolCallsByKeyModel(key, model)
	out := make([]phase3ExtendedAttempt, 0, len(calls))
	for _, call := range calls {
		out = append(out, phase3ExtendedAttempt{
			Key:      call.Key,
			Model:    call.Model,
			Path:     call.Path,
			Scenario: string(call.Scenario),
			Success:  phase3ScenarioSucceeded(call.Scenario),
		})
	}
	return out
}

func phase3RouteAttempts(f *fullchainFixture, route fullchainRoute, model string) []phase3ExtendedAttempt {
	calls := []fullchainUpstreamCall{}
	for _, key := range route.upstreamKeys {
		calls = append(calls, f.mock.protocolCallsByKeyModel(key, model)...)
	}
	sort.SliceStable(calls, func(i, j int) bool { return calls[i].At.Before(calls[j].At) })
	out := make([]phase3ExtendedAttempt, 0, len(calls))
	for _, call := range calls {
		out = append(out, phase3ExtendedAttempt{
			Key:      call.Key,
			Model:    call.Model,
			Path:     call.Path,
			Scenario: string(call.Scenario),
			Success:  phase3ScenarioSucceeded(call.Scenario),
		})
	}
	return out
}

func phase3AttemptsByKey(attempts []phase3ExtendedAttempt) map[string]int {
	out := map[string]int{}
	for _, attempt := range attempts {
		out[attempt.Key]++
	}
	return out
}

func phase3SafeKeyLabel(key string) string {
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("mock-key-%x", sum[:3])
}

func phase3BuildRecord(label, expected string, status int, elapsed time.Duration, attempts []phase3ExtendedAttempt, extra map[string]any) phase3ExtendedRecord {
	sanitized := make([]phase3ExtendedAttempt, 0, len(attempts))
	byKey := map[string]int{}
	for _, attempt := range attempts {
		attempt.Key = phase3SafeKeyLabel(attempt.Key)
		sanitized = append(sanitized, attempt)
		byKey[attempt.Key]++
	}
	return phase3ExtendedRecord{
		Label:     label,
		Expected:  expected,
		Status:    status,
		Calls:     len(sanitized),
		ByKey:     byKey,
		Attempts:  sanitized,
		ElapsedMs: float64(elapsed) / float64(time.Millisecond),
		Extra:     extra,
	}
}

func phase3PercentileMs(samples []float64, percentile float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := append([]float64(nil), samples...)
	sort.Float64s(sorted)
	index := int(math.Ceil(percentile*float64(len(sorted)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func phase3RegisterCatalogModel(t *testing.T, f *fullchainFixture, model string, inputUsdPer1M, outputUsdPer1M float64) {
	t.Helper()
	phase3RegisterCatalogModelWithProtocols(t, f, model, inputUsdPer1M, outputUsdPer1M, nil)
}

func phase3RegisterCatalogModelWithProtocols(t *testing.T, f *fullchainFixture, model string, inputUsdPer1M, outputUsdPer1M float64, protocols []string) {
	t.Helper()
	payload := map[string]any{
		"model":          model,
		"scope":          "global",
		"status":         "active",
		"inputUsdPer1M":  inputUsdPer1M,
		"outputUsdPer1M": outputUsdPer1M,
	}
	if len(protocols) > 0 {
		payload["supportedApiProtocols"] = protocols
	}
	f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", payload, wantStatus(http.StatusCreated))
}

func phase3GatewayUsageRows(f *fullchainFixture, apiKeyID string) ([]phase3UsageRow, error) {
	db, err := sql.Open("pgx", f.gw.dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, trace_id, endpoint, model, success, status_code, failure_attribution,
	                               input_tokens, output_tokens, cost_usd, usage_missing,
	                               pricing_model, pricing_status, pricing_status_reason
	                        FROM juhe_usage.usage_records
	                        WHERE api_key_id = $1 AND traffic_source = 'gateway'
	                        ORDER BY created_at, id`, apiKeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []phase3UsageRow{}
	for rows.Next() {
		var row phase3UsageRow
		if err := rows.Scan(&row.ID, &row.TraceID, &row.Endpoint, &row.Model, &row.Success,
			&row.StatusCode, &row.FailureAttribution, &row.InputTokens, &row.OutputTokens,
			&row.CostUsd, &row.UsageMissing, &row.PricingModel, &row.PricingStatus, &row.PricingStatusReason); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func phase3WaitUsageRows(t *testing.T, f *fullchainFixture, apiKeyID string, predicate func([]phase3UsageRow) bool, what string) []phase3UsageRow {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var rows []phase3UsageRow
	for time.Now().Before(deadline) {
		current, err := phase3GatewayUsageRows(f, apiKeyID)
		if err != nil {
			t.Fatalf("query usage_records: %v", err)
		}
		rows = current
		if predicate(rows) {
			return rows
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("usage_records did not become %s in time; rows=%d", what, len(rows))
	return nil
}

func phase3ChatWithTimeout(baseURL, apiKey, body string, timeout time.Duration) (fullchainChatResponse, error) {
	request, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		return fullchainChatResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{Timeout: timeout}
	response, err := client.Do(request)
	if err != nil {
		return fullchainChatResponse{}, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return fullchainChatResponse{Status: response.StatusCode}, err
	}
	return fullchainChatResponse{
		Status:      response.StatusCode,
		ContentType: response.Header.Get("Content-Type"),
		Body:        string(raw),
	}, nil
}

func phase3SendCostLaneRequest(t *testing.T, f *fullchainFixture, lane, apiKey, model, prompt string) fullchainChatResponse {
	t.Helper()
	switch lane {
	case "chat":
		return f.chat(apiKey, chatBody(model, prompt))
	case "responses":
		request, err := http.NewRequest(http.MethodPost, f.gw.baseURL+"/v1/responses",
			strings.NewReader(fmt.Sprintf(`{"model":%q,"input":%q}`, model, prompt)))
		if err != nil {
			t.Fatalf("build cost responses request: %v", err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+apiKey)
		response := f.doRaw(request)
		if response.Status == http.StatusOK {
			for _, want := range []string{`"object":"response"`, `"status":"completed"`, `"text":"MOCK-OK reply"`} {
				if !strings.Contains(response.Body, want) {
					t.Fatalf("cost responses body missing %q: %s", want, response.Body)
				}
			}
		}
		return response
	default:
		t.Fatalf("unknown cost lane %q", lane)
		return fullchainChatResponse{}
	}
}

func phase3AssertChatSSEFrames(t *testing.T, body string) {
	t.Helper()
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	frames := []map[string]any{}
	sawDone := false
	for _, line := range strings.Split(normalized, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			sawDone = true
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			t.Fatalf("SSE data frame is not valid JSON: %v (payload=%q)", err, payload)
		}
		frames = append(frames, frame)
	}
	if len(frames) < 2 {
		t.Fatalf("SSE frames=%d, want at least first + terminal (body=%q)", len(frames), body)
	}
	contentFound := false
	terminalFound := false
	for _, frame := range frames {
		choices, _ := frame["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]any)
		if delta, ok := choice["delta"].(map[string]any); ok {
			if content, _ := delta["content"].(string); content == "MOCK-STREAM" {
				contentFound = true
			}
		}
		if finish, _ := choice["finish_reason"].(string); finish == "stop" {
			usage, _ := frame["usage"].(map[string]any)
			if usage != nil {
				if total, ok := usage["total_tokens"].(float64); ok && total == 10 {
					terminalFound = true
				}
			}
		}
	}
	if !contentFound {
		t.Fatalf("SSE missing first content frame MOCK-STREAM: %q", body)
	}
	if !terminalFound {
		t.Fatalf("SSE missing terminal finish_reason=stop + usage.total_tokens=10 frame: %q", body)
	}
	if !sawDone {
		t.Fatalf("SSE missing data: [DONE] sentinel: %q", body)
	}
}

func phase3SummarizeCost(lane, model string, requests int, rows []phase3UsageRow) phase3ExtendedCostSummary {
	summary := phase3ExtendedCostSummary{
		Lane:            lane,
		Model:           model,
		Requests:        requests,
		AttemptRows:     len(rows),
		PricingStatuses: map[string]int{},
	}
	if len(rows) > 0 {
		summary.Endpoint = rows[0].Endpoint
	}
	successTraces := map[string]struct{}{}
	for _, row := range rows {
		statusKey := "<null>"
		if row.PricingStatus.Valid && row.PricingStatus.String != "" {
			statusKey = row.PricingStatus.String
		}
		summary.PricingStatuses[statusKey]++
		if row.Success {
			summary.SuccessRows++
			successTraces[row.TraceID] = struct{}{}
			if row.InputTokens.Valid {
				summary.InputTokensOnSuccess += row.InputTokens.Int64
			}
			if row.OutputTokens.Valid {
				summary.OutputTokensOnSuccess += row.OutputTokens.Int64
			}
			if row.CostUsd.Valid && row.PricingStatus.Valid && row.PricingStatus.String != "unpriced" && row.PricingStatus.String != "" {
				summary.PricedSuccessRows++
				summary.KnownAttemptCostUsd += row.CostUsd.Float64
			} else {
				summary.MissingCostAttemptRows++
			}
			continue
		}
		summary.FailedRows++
		if row.StatusCode.Valid {
			summary.FailedRowsWithUsageError++
		}
		if !row.CostUsd.Valid {
			summary.FailedRowsWithNullCost++
		}
		if row.CostUsd.Valid && row.PricingStatus.Valid && row.PricingStatus.String != "unpriced" && row.PricingStatus.String != "" {
			summary.KnownAttemptCostUsd += row.CostUsd.Float64
			summary.KnownFailureCostUsd += row.CostUsd.Float64
		} else {
			summary.MissingCostAttemptRows++
		}
	}
	summary.UniqueSuccessTraces = len(successTraces)
	if summary.UniqueSuccessTraces > 0 {
		perSuccess := summary.KnownAttemptCostUsd / float64(summary.UniqueSuccessTraces)
		summary.CostPerUniqueSuccessUsd = &perSuccess
	}
	return summary
}

func TestPhase3RetryBudgetExtendedCoverage(t *testing.T) {
	requirePhase3Gate(t)

	f := startPhase3Fixture(t, "")
	// 所有自定义目录模型在首个网关请求前注册，固定初始化顺序，避免依赖后续
	// 目录缓存失效/刷新时序（目录缓存 24h TTL，保存模型会触发失效通知，但测试
	// 不应以异步失效时序作为前置条件）。
	const (
		costAInputPrice  = 10.0
		costAOutputPrice = 20.0
		costBInputPrice  = 100.0
		costBOutputPrice = 200.0
		costRequests     = 2
	)
	phase3RegisterCatalogModel(t, f, phase3ExtendedMixedModel, 0, 0)
	phase3RegisterCatalogModel(t, f, phase3ExtendedCostAModel, costAInputPrice, costAOutputPrice)
	phase3RegisterCatalogModel(t, f, phase3ExtendedCostBModel, costBInputPrice, costBOutputPrice)
	phase3RegisterCatalogModelWithProtocols(t, f, phase3ExtendedCostAResp, costAInputPrice, costAOutputPrice, []string{"responses"})
	phase3RegisterCatalogModelWithProtocols(t, f, phase3ExtendedCostBResp, costBInputPrice, costBOutputPrice, []string{"responses"})
	report := phase3ExtendedReport{
		Experiment:   "phase3-retry-budget-extended",
		Test:         "TestPhase3RetryBudgetExtendedCoverage",
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		AttemptLimit: "default(64)",
		Notes: []string{
			"隔离 dev PostgreSQL/Redis namespace + 真实 gateway 二进制 + 进程内 mock 上游；不启动 jobs。",
			"健康首发 P95 先预热 1 次以排除首次冷启动，再采样 N=20；冷启动耗时单独记录；端到端耗时含隔离 dev 夹具运行时解析开销，不是纯上游首字延迟。",
			"成本口径为自定义 global 模型目录价乘 mock usage（chat 10 input / 8 output tokens；responses 1 input / 1 output token），覆盖 chat 与 responses 两个协议车道、每车道两个模型两个价格档位；每模型 2 次成功请求 + 首个请求的 1 条失败尝试行（第二请求因 400 模型短屏蔽直落健康账户），失败行缺成本单列；不是供应商账单，未验证线上排序，不改默认规则。",
			"失败尝试（400）没有上游 usage，成本列为 NULL；聚合把缺失成本单列而非当作 0。",
			"取消场景验证已出站取消记 downstream_closed、不自动重试、并发槽释放；未出站 RPM 退还是既有单测口径（chain_concurrency_refund_test / accountrpmrefund_test），已出站 RPM 按现行契约不退。",
		},
	}

	// 1. 健康首发 P95：先预热 1 次（冷启动单独记录，不混入稳态 P95），再 N=20 采样。
	healthy := f.newRoute("P3X-healthy", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{{}}},
	}, nil, nil)
	warmupStarted := time.Now()
	warmup := f.chat(healthy.apiKey, chatBody(acceptanceModel, "P3X-healthy-warmup"))
	warmupElapsed := time.Since(warmupStarted)
	if warmup.Status != http.StatusOK {
		t.Fatalf("healthy warmup status=%d body=%s", warmup.Status, warmup.Body)
	}
	if !strings.Contains(warmup.Body, "MOCK-OK reply") {
		t.Fatalf("healthy warmup body missing MOCK-OK reply: %s", warmup.Body)
	}
	const healthySamples = 20
	sampleMs := make([]float64, 0, healthySamples)
	healthyStarted := time.Now()
	for i := 0; i < healthySamples; i++ {
		started := time.Now()
		response := f.chat(healthy.apiKey, chatBody(acceptanceModel, fmt.Sprintf("P3X-healthy-%d", i)))
		elapsed := time.Since(started)
		if response.Status != http.StatusOK {
			t.Fatalf("healthy sample %d status=%d body=%s", i, response.Status, response.Body)
		}
		if !strings.Contains(response.Body, "MOCK-OK reply") {
			t.Fatalf("healthy sample %d body missing MOCK-OK reply: %s", i, response.Body)
		}
		sampleMs = append(sampleMs, float64(elapsed)/float64(time.Millisecond))
	}
	healthyMeasuredElapsed := time.Since(healthyStarted)
	healthyAttemptsAll := phase3RouteAttempts(f, healthy, acceptanceModel)
	if len(healthyAttemptsAll) != healthySamples+1 {
		t.Fatalf("healthy first calls=%d want %d (warmup + %d measured)", len(healthyAttemptsAll), healthySamples+1, healthySamples)
	}
	for index, attempt := range healthyAttemptsAll {
		if attempt.Scenario != string(platformmock.ScenarioChatOK) || !attempt.Success {
			t.Fatalf("healthy first attempt %d = %+v, want chat_ok success", index, attempt)
		}
	}
	healthyAttempts := healthyAttemptsAll[1:]
	healthyRecord := phase3BuildRecord(
		"healthy_first_p95",
		fmt.Sprintf("warmup + N=%d measured all 200 / %d measured calls", healthySamples, healthySamples),
		http.StatusOK,
		healthyMeasuredElapsed,
		healthyAttempts,
		map[string]any{
			"samples":                  healthySamples,
			"warmup_elapsed_ms":        float64(warmupElapsed) / float64(time.Millisecond),
			"total_upstream_calls":     len(healthyAttemptsAll),
			"latency_includes_fixture": true,
		},
	)
	healthyRecord.SamplesMs = sampleMs
	healthyRecord.P50Ms = phase3PercentileMs(sampleMs, 0.50)
	healthyRecord.P95Ms = phase3PercentileMs(sampleMs, 0.95)
	report.Results = append(report.Results, healthyRecord)
	t.Logf("healthy_first_p95 samples=%d p50=%.2fms p95=%.2fms warmup=%.2fms",
		healthySamples, healthyRecord.P50Ms, healthyRecord.P95Ms, float64(warmupElapsed)/float64(time.Millisecond))

	// 2. 真实 502 同账户瞬时失败重试：首 502、同账户第二次 200。
	retry502Key := fullchainUpstreamKey(t, "P3X-502")
	retry502 := f.newRoute("P3X-502", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{{
			key:             retry502Key,
			script:          []platformmock.Scenario{platformmock.ScenarioStatus502},
			defaultScenario: platformmock.ScenarioChatOK,
		}}},
	}, nil, nil)
	started := time.Now()
	response := f.chat(retry502.apiKey, chatBody(acceptanceModel, "P3X-502"))
	elapsed := time.Since(started)
	if response.Status != http.StatusOK {
		t.Fatalf("real_502_same_account_retry status=%d body=%s", response.Status, response.Body)
	}
	retryAttempts := phase3RouteAttempts(f, retry502, acceptanceModel)
	if len(retryAttempts) != 2 {
		t.Fatalf("real 502 retry calls=%d want 2: %+v", len(retryAttempts), retryAttempts)
	}
	if retryAttempts[0].Key != retry502Key || retryAttempts[0].Scenario != string(platformmock.ScenarioStatus502) || retryAttempts[0].Success {
		t.Fatalf("real 502 attempt 1 = %+v, want same-account status_502 failure", retryAttempts[0])
	}
	if retryAttempts[1].Key != retry502Key || retryAttempts[1].Scenario != string(platformmock.ScenarioChatOK) || !retryAttempts[1].Success {
		t.Fatalf("real 502 attempt 2 = %+v, want same-account chat_ok success", retryAttempts[1])
	}
	report.Results = append(report.Results, phase3BuildRecord(
		"real_502_same_account_retry",
		"200 after same-account 502 -> 200 / 2 calls",
		response.Status,
		elapsed,
		retryAttempts,
		map[string]any{"attempt_1_success": false, "attempt_2_success": true},
	))

	// 3. 持续故障后恢复：主账户 403 冷却，备账户承接；清除故障后主账户恢复首选。
	primaryKey := fullchainUpstreamKey(t, "P3X-sustained-primary")
	backupKey := fullchainUpstreamKey(t, "P3X-sustained-backup")
	sustained := f.newRoute("P3X-sustained", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{key: primaryKey, defaultScenario: platformmock.ScenarioStatus403},
			{key: backupKey, defaultScenario: platformmock.ScenarioChatOK},
		}},
	}, nil, nil)
	sustainedStarted := time.Now()
	for i := 0; i < 3; i++ {
		response := f.chat(sustained.apiKey, chatBody(acceptanceModel, fmt.Sprintf("P3X-sustained-%d", i)))
		if response.Status != http.StatusOK {
			t.Fatalf("sustained request %d status=%d body=%s", i, response.Status, response.Body)
		}
		primaryCalls := len(phase3KeyAttempts(f, primaryKey, acceptanceModel))
		backupCalls := len(phase3KeyAttempts(f, backupKey, acceptanceModel))
		if i == 0 && (primaryCalls != 1 || backupCalls != 1) {
			t.Fatalf("sustained first request calls primary=%d backup=%d, want 1/1", primaryCalls, backupCalls)
		}
		if i > 0 && (primaryCalls != 1 || backupCalls != i+1) {
			t.Fatalf("sustained request %d calls primary=%d backup=%d, want 1/%d", i, primaryCalls, backupCalls, i+1)
		}
	}
	primaryBeforeRecovery := len(phase3KeyAttempts(f, primaryKey, acceptanceModel))
	backupBeforeRecovery := len(phase3KeyAttempts(f, backupKey, acceptanceModel))
	f.mock.setDefault(primaryKey, platformmock.ScenarioChatOK)
	f.clearAccountFailure(sustained.accountIDs[0])
	recoveryTrials := 0
	recovered := false
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		recoveryTrials++
		response := f.chat(sustained.apiKey, chatBody(acceptanceModel, fmt.Sprintf("P3X-sustained-recover-%d", recoveryTrials)))
		if response.Status != http.StatusOK {
			t.Fatalf("sustained recovery trial %d status=%d body=%s", recoveryTrials, response.Status, response.Body)
		}
		primaryNow := phase3KeyAttempts(f, primaryKey, acceptanceModel)
		if len(primaryNow) >= 2 && primaryNow[len(primaryNow)-1].Scenario == string(platformmock.ScenarioChatOK) {
			recovered = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !recovered {
		t.Fatalf("sustained failure route did not recover to primary within 15s (primary=%d backup=%d)",
			len(phase3KeyAttempts(f, primaryKey, acceptanceModel)), len(phase3KeyAttempts(f, backupKey, acceptanceModel)))
	}
	primaryBeforeStable := len(phase3KeyAttempts(f, primaryKey, acceptanceModel))
	backupBeforeStable := len(phase3KeyAttempts(f, backupKey, acceptanceModel))
	response = f.chat(sustained.apiKey, chatBody(acceptanceModel, "P3X-sustained-stable"))
	if response.Status != http.StatusOK {
		t.Fatalf("sustained post-recovery request status=%d body=%s", response.Status, response.Body)
	}
	primaryAfterStable := len(phase3KeyAttempts(f, primaryKey, acceptanceModel))
	backupAfterStable := len(phase3KeyAttempts(f, backupKey, acceptanceModel))
	if primaryAfterStable != primaryBeforeStable+1 || backupAfterStable != backupBeforeStable {
		t.Fatalf("sustained post-recovery calls primary=%d->%d backup=%d->%d, want primary +1 and backup unchanged",
			primaryBeforeStable, primaryAfterStable, backupBeforeStable, backupAfterStable)
	}
	sustainedAttempts := phase3RouteAttempts(
		f,
		fullchainRoute{upstreamKeys: []string{primaryKey, backupKey}},
		acceptanceModel,
	)
	report.Results = append(report.Results, phase3BuildRecord(
		"sustained_failure_recovery",
		"403 primary -> backup serves; clearFailureState -> primary resumes",
		http.StatusOK,
		time.Since(sustainedStarted),
		sustainedAttempts,
		map[string]any{
			"recovery_trials":     recoveryTrials,
			"primary_calls_pre":   primaryBeforeRecovery,
			"backup_calls_pre":    backupBeforeRecovery,
			"primary_calls_after": primaryAfterStable,
			"backup_calls_after":  backupAfterStable,
		},
	))

	// 4. 混合模型：同路由承载自定义模型与验收模型，两个模型都从 A(400) 切到 B(200)。
	// 自定义模型已在测试初始化阶段注册。
	mixedSupportedModels := acceptanceExactModels(acceptanceModel, phase3ExtendedMixedModel, fullchainProbeModel)
	mixed := f.newRoute("P3X-mixed", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{defaultScenario: platformmock.ScenarioStatus400, extra: map[string]any{"supportedModels": mixedSupportedModels}},
			{extra: map[string]any{"supportedModels": mixedSupportedModels}},
		}},
	}, nil, nil)
	mixedStarted := time.Now()
	mixedAlt := f.chat(mixed.apiKey, chatBody(phase3ExtendedMixedModel, "P3X-mixed-alt"))
	if mixedAlt.Status != http.StatusOK {
		t.Fatalf("mixed model alt status=%d body=%s", mixedAlt.Status, mixedAlt.Body)
	}
	altAttempts := phase3RouteAttempts(f, mixed, phase3ExtendedMixedModel)
	if len(altAttempts) != 2 || altAttempts[0].Scenario != string(platformmock.ScenarioStatus400) || altAttempts[1].Scenario != string(platformmock.ScenarioChatOK) {
		t.Fatalf("mixed model alt attempts=%+v, want A 400 -> B chat_ok", altAttempts)
	}
	if altAttempts[0].Model != phase3ExtendedMixedModel || altAttempts[1].Model != phase3ExtendedMixedModel {
		t.Fatalf("mixed model alt upstream model mismatch: %+v", altAttempts)
	}
	mixedMain := f.chat(mixed.apiKey, chatBody(acceptanceModel, "P3X-mixed-main"))
	if mixedMain.Status != http.StatusOK {
		t.Fatalf("mixed model main status=%d body=%s", mixedMain.Status, mixedMain.Body)
	}
	mainAttempts := phase3RouteAttempts(f, mixed, acceptanceModel)
	if len(mainAttempts) != 2 || mainAttempts[0].Scenario != string(platformmock.ScenarioStatus400) || mainAttempts[1].Scenario != string(platformmock.ScenarioChatOK) {
		t.Fatalf("mixed model acceptance attempts=%+v, want A 400 -> B chat_ok", mainAttempts)
	}
	mixedAttempts := append(append([]phase3ExtendedAttempt{}, altAttempts...), mainAttempts...)
	report.Results = append(report.Results, phase3BuildRecord(
		"mixed_model_failover",
		"alt model + acceptance model each 200 after A 400 -> B chat_ok",
		http.StatusOK,
		time.Since(mixedStarted),
		mixedAttempts,
		map[string]any{
			"mixed_model":       phase3ExtendedMixedModel,
			"mixed_model_calls": len(altAttempts),
			"acceptance_calls":  len(mainAttempts),
		},
	))

	// 5. 不同协议车道：/v1/responses 第二尝试成功。
	responses := f.newRoute("P3X-responses", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{defaultScenario: platformmock.ScenarioStatus400, extra: map[string]any{"protocolFace": "responses"}},
			{defaultScenario: platformmock.ScenarioChatOK, extra: map[string]any{"protocolFace": "responses"}},
		}},
	}, nil, nil)
	responsesRequest, err := http.NewRequest(http.MethodPost, f.gw.baseURL+"/v1/responses",
		strings.NewReader(fmt.Sprintf(`{"model":%q,"input":"P3X-responses"}`, acceptanceModel)))
	if err != nil {
		t.Fatalf("build responses request: %v", err)
	}
	responsesRequest.Header.Set("Content-Type", "application/json")
	responsesRequest.Header.Set("Authorization", "Bearer "+responses.apiKey)
	responsesStarted := time.Now()
	responsesResult := f.doRaw(responsesRequest)
	responsesElapsed := time.Since(responsesStarted)
	if responsesResult.Status != http.StatusOK {
		t.Fatalf("responses lane status=%d body=%s", responsesResult.Status, responsesResult.Body)
	}
	if !strings.Contains(responsesResult.ContentType, "application/json") {
		t.Fatalf("responses content-type=%q, want application/json", responsesResult.ContentType)
	}
	for _, want := range []string{`"object":"response"`, `"status":"completed"`, `"text":"MOCK-OK reply"`} {
		if !strings.Contains(responsesResult.Body, want) {
			t.Fatalf("responses body missing %q: %s", want, responsesResult.Body)
		}
	}
	responsesAttempts := phase3RouteAttempts(f, responses, acceptanceModel)
	if len(responsesAttempts) != 2 {
		t.Fatalf("responses lane calls=%d want 2: %+v", len(responsesAttempts), responsesAttempts)
	}
	for index, attempt := range responsesAttempts {
		if attempt.Path != "/v1/responses" {
			t.Fatalf("responses lane attempt %d path=%q, want /v1/responses", index, attempt.Path)
		}
	}
	if responsesAttempts[0].Scenario != string(platformmock.ScenarioStatus400) || responsesAttempts[1].Scenario != string(platformmock.ScenarioChatOK) {
		t.Fatalf("responses lane attempts=%+v, want A 400 -> B chat_ok", responsesAttempts)
	}
	report.Results = append(report.Results, phase3BuildRecord(
		"responses_lane_second_attempt_success",
		"200 responses JSON after A 400 -> B chat_ok on /v1/responses",
		responsesResult.Status,
		responsesElapsed,
		responsesAttempts,
		nil,
	))

	// 6. 流式 SSE 帧断言：Content-Type + 首帧 MOCK-STREAM + 终帧 finish_reason/usage + [DONE]。
	stream := f.newRoute("P3X-sse", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{defaultScenario: platformmock.ScenarioStatus400},
			{defaultScenario: platformmock.ScenarioChatStream},
		}},
	}, nil, nil)
	streamStarted := time.Now()
	streamResponse := f.chat(stream.apiKey,
		fmt.Sprintf(`{"model":"%s","stream":true,"messages":[{"role":"user","content":"P3X-sse"}]}`, acceptanceModel))
	streamElapsed := time.Since(streamStarted)
	if streamResponse.Status != http.StatusOK {
		t.Fatalf("sse status=%d body=%s", streamResponse.Status, streamResponse.Body)
	}
	if !strings.Contains(streamResponse.ContentType, "text/event-stream") {
		t.Fatalf("sse content-type=%q, want text/event-stream", streamResponse.ContentType)
	}
	phase3AssertChatSSEFrames(t, streamResponse.Body)
	streamAttempts := phase3RouteAttempts(f, stream, acceptanceModel)
	if len(streamAttempts) != 2 || streamAttempts[0].Scenario != string(platformmock.ScenarioStatus400) || streamAttempts[1].Scenario != string(platformmock.ScenarioChatStream) {
		t.Fatalf("sse attempts=%+v, want A 400 -> B chat_stream", streamAttempts)
	}
	report.Results = append(report.Results, phase3BuildRecord(
		"stream_second_attempt_sse_frames",
		"200 SSE with first MOCK-STREAM frame, terminal stop+usage frame, [DONE]",
		streamResponse.Status,
		streamElapsed,
		streamAttempts,
		map[string]any{
			"content_type":  streamResponse.ContentType,
			"first_frame":   "MOCK-STREAM",
			"terminal":      "finish_reason=stop usage.total_tokens=10",
			"done_sentinel": true,
		},
	))

	// 7. 客户端取消：已出站取消不自动重试、记 downstream_closed、并发槽释放。
	holdKey := fullchainUpstreamKey(t, "P3X-cancel")
	cancelRoute := f.newRoute("P3X-cancel", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{{
			key:    holdKey,
			script: []platformmock.Scenario{fullchainHoldScenario},
			extra:  map[string]any{"concurrencyLimit": 1},
		}}},
	}, nil, nil)
	defer f.mock.releaseHold(holdKey)
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelRequest, err := http.NewRequestWithContext(cancelCtx, http.MethodPost, f.gw.baseURL+"/v1/chat/completions",
		strings.NewReader(chatBody(acceptanceModel, "P3X-cancel")))
	if err != nil {
		cancel()
		t.Fatalf("build cancel request: %v", err)
	}
	cancelRequest.Header.Set("Content-Type", "application/json")
	cancelRequest.Header.Set("Authorization", "Bearer "+cancelRoute.apiKey)
	type cancelOutcome struct {
		response fullchainChatResponse
		err      error
	}
	cancelDone := make(chan cancelOutcome, 1)
	go func() {
		response, doErr := (&http.Client{Timeout: 60 * time.Second}).Do(cancelRequest)
		if doErr != nil {
			cancelDone <- cancelOutcome{err: doErr}
			return
		}
		defer response.Body.Close()
		raw, readErr := io.ReadAll(response.Body)
		cancelDone <- cancelOutcome{
			response: fullchainChatResponse{Status: response.StatusCode, ContentType: response.Header.Get("Content-Type"), Body: string(raw)},
			err:      readErr,
		}
	}()
	cancelStarted := time.Now()
	dispatched := false
	dispatchDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(dispatchDeadline) {
		if len(phase3KeyAttempts(f, holdKey, acceptanceModel)) >= 1 {
			dispatched = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !dispatched {
		cancel()
		t.Fatalf("cancel request did not reach upstream within 20s")
	}
	cancel()
	var outcome cancelOutcome
	select {
	case outcome = <-cancelDone:
	case <-time.After(15 * time.Second):
		t.Fatalf("canceled client request did not return within 15s")
	}
	if outcome.err == nil {
		t.Fatalf("canceled request unexpectedly completed: status=%d body=%s", outcome.response.Status, outcome.response.Body)
	}
	beforeReleaseAttempts := phase3KeyAttempts(f, holdKey, acceptanceModel)
	if len(beforeReleaseAttempts) != 1 {
		t.Fatalf("canceled request upstream calls=%d want 1 (no auto retry): %+v", len(beforeReleaseAttempts), beforeReleaseAttempts)
	}
	f.mock.releaseHold(holdKey)
	cancelRows := phase3WaitUsageRows(t, f, cancelRoute.apiKeyID, func(rows []phase3UsageRow) bool {
		for _, row := range rows {
			if !row.Success && row.FailureAttribution.Valid && row.FailureAttribution.String == "downstream_closed" {
				return true
			}
		}
		return false
	}, "record downstream_closed cancellation")
	var cancelRow *phase3UsageRow
	for i := range cancelRows {
		row := cancelRows[i]
		if !row.Success && row.FailureAttribution.Valid && row.FailureAttribution.String == "downstream_closed" {
			cancelRow = &row
			break
		}
	}
	if cancelRow == nil {
		t.Fatalf("downstream_closed usage row not found: %+v", cancelRows)
	}
	followStarted := time.Now()
	followUp, followErr := phase3ChatWithTimeout(f.gw.baseURL, cancelRoute.apiKey, chatBody(acceptanceModel, "P3X-cancel-followup"), 20*time.Second)
	followElapsed := time.Since(followStarted)
	if followErr != nil {
		t.Fatalf("follow-up after cancel failed (slot leak?): %v", followErr)
	}
	if followUp.Status != http.StatusOK || !strings.Contains(followUp.Body, "MOCK-OK reply") {
		t.Fatalf("follow-up after cancel status=%d body=%s", followUp.Status, followUp.Body)
	}
	afterFollowAttempts := phase3KeyAttempts(f, holdKey, acceptanceModel)
	if len(afterFollowAttempts) != 2 || afterFollowAttempts[1].Scenario != string(platformmock.ScenarioChatOK) {
		t.Fatalf("follow-up upstream attempts=%+v, want hold + chat_ok", afterFollowAttempts)
	}
	cancelAttempts := []phase3ExtendedAttempt{
		{
			Key:      holdKey,
			Model:    cancelRow.Model,
			Path:     cancelRow.Endpoint,
			Scenario: "downstream_closed",
			Success:  false,
		},
		afterFollowAttempts[len(afterFollowAttempts)-1],
	}
	report.Results = append(report.Results, phase3BuildRecord(
		"client_cancel_and_slot_release",
		"cancel after dispatch -> downstream_closed, no retry, follow-up 200",
		http.StatusOK,
		time.Since(cancelStarted),
		cancelAttempts,
		map[string]any{
			"client_cancel_error":         true,
			"cancel_recorded_attribution": "downstream_closed",
			"cancel_recorded_status":      cancelRow.StatusCode.Int64,
			"follow_up_elapsed_ms":        float64(followElapsed) / float64(time.Millisecond),
			"rpm_scope":                   "dispatched attempt consumes RPM (not refunded); pre-dispatch ReleaseUnusedRPM refund covered by unit tests",
		},
	))

	// 8. 成本配对：chat 与 responses 两个协议车道，各两条自定义目录价模型；
	// 每模型 2 次成功请求：首个请求 A 400 失败尝试行 + B chat_ok 成功行，
	// 第二个请求因 400 触发账户模型短屏蔽直接由 B 成功（1 failed + 2 success）。
	// 四个模型已在首个网关请求前注册（避免目录缓存陈旧）。
	type costLaneSpec struct {
		lane         string
		routeTag     string
		models       []string
		protocolFace string
		chatPath     string
		inputTokens  float64
		outputTokens float64
	}
	costLanes := []costLaneSpec{
		{lane: "chat", routeTag: "P3X-cost-chat", models: []string{phase3ExtendedCostAModel, phase3ExtendedCostBModel}, chatPath: "/v1/chat/completions", inputTokens: 10, outputTokens: 8},
		{lane: "responses", routeTag: "P3X-cost-responses", models: []string{phase3ExtendedCostAResp, phase3ExtendedCostBResp}, protocolFace: "responses", chatPath: "/v1/responses", inputTokens: 1, outputTokens: 1},
	}
	report.CostPairing = map[string]phase3ExtendedCostSummary{}
	for _, spec := range costLanes {
		supportedArgs := append([]string{acceptanceModel}, spec.models...)
		supportedArgs = append(supportedArgs, fullchainProbeModel)
		costSupportedModels := acceptanceExactModels(supportedArgs...)
		accountExtra := func() map[string]any {
			extra := map[string]any{"supportedModels": costSupportedModels}
			if spec.protocolFace != "" {
				extra["protocolFace"] = spec.protocolFace
			}
			return extra
		}
		costRoute := f.newRoute(spec.routeTag, "normal", []fullchainGroupSpec{
			{accounts: []fullchainAccountSpec{
				{defaultScenario: platformmock.ScenarioStatus400, extra: accountExtra()},
				{defaultScenario: platformmock.ScenarioChatOK, extra: accountExtra()},
			}},
		}, nil, nil)
		costStarted := time.Now()
		for _, model := range spec.models {
			for i := 0; i < costRequests; i++ {
				response := phase3SendCostLaneRequest(t, f, spec.lane, costRoute.apiKey, model,
					fmt.Sprintf("P3X-cost-%s-%s-%d", spec.lane, model, i))
				if response.Status != http.StatusOK {
					t.Fatalf("cost lane %s model %s request %d status=%d body=%s", spec.lane, model, i, response.Status, response.Body)
				}
				attempts := phase3RouteAttempts(f, costRoute, model)
				wantCalls := i + 2 // first request: A 400 + B success; second: A model-suppressed, B success
				if len(attempts) != wantCalls {
					t.Fatalf("cost lane %s model %s after request %d calls=%d want %d: %+v",
						spec.lane, model, i, len(attempts), wantCalls, attempts)
				}
				for _, attempt := range attempts {
					if attempt.Path != spec.chatPath {
						t.Fatalf("cost lane %s model %s attempt path=%q want %q", spec.lane, model, attempt.Path, spec.chatPath)
					}
				}
				if i == 0 {
					if attempts[0].Scenario != string(platformmock.ScenarioStatus400) || attempts[0].Success ||
						attempts[1].Scenario != string(platformmock.ScenarioChatOK) || !attempts[1].Success {
						t.Fatalf("cost lane %s model %s first attempt pair=%+v, want A 400 failed -> B chat_ok success",
							spec.lane, model, attempts)
					}
				} else if attempts[len(attempts)-1].Scenario != string(platformmock.ScenarioChatOK) || !attempts[len(attempts)-1].Success {
					t.Fatalf("cost lane %s model %s second request direct attempt=%+v, want B chat_ok success",
						spec.lane, model, attempts)
				}
			}
		}
		costExpectedRows := len(spec.models) * (costRequests + 1) // models × (1 failed attempt + 2 success rows)
		costRows := phase3WaitUsageRows(t, f, costRoute.apiKeyID, func(rows []phase3UsageRow) bool {
			if len(rows) < costExpectedRows {
				return false
			}
			successByModel := map[string]int{}
			for _, row := range rows {
				if row.Success {
					successByModel[row.Model]++
				}
			}
			for _, model := range spec.models {
				if successByModel[model] < costRequests {
					return false
				}
			}
			return true
		}, fmt.Sprintf("lane %s contain %d cost pairing rows", spec.lane, costExpectedRows))
		for _, model := range spec.models {
			modelRows := []phase3UsageRow{}
			for _, row := range costRows {
				if row.Model == model {
					modelRows = append(modelRows, row)
				}
			}
			summary := phase3SummarizeCost(spec.lane, model, costRequests, modelRows)
			report.CostPairing[spec.lane+"/"+model] = summary
			if !strings.Contains(summary.Endpoint, spec.chatPath) {
				t.Fatalf("cost lane %s model %s endpoint=%q want contain %q", spec.lane, model, summary.Endpoint, spec.chatPath)
			}
			if summary.AttemptRows != costRequests+1 || summary.SuccessRows != costRequests || summary.FailedRows != 1 {
				t.Fatalf("cost lane %s model %s rows attempt/success/failed=%d/%d/%d want %d/%d/%d: %+v",
					spec.lane, model, summary.AttemptRows, summary.SuccessRows, summary.FailedRows, costRequests+1, costRequests, 1, modelRows)
			}
			if summary.PricedSuccessRows != costRequests {
				t.Fatalf("cost lane %s model %s priced success rows=%d want %d (pricing statuses=%v): %+v",
					spec.lane, model, summary.PricedSuccessRows, costRequests, summary.PricingStatuses, modelRows)
			}
			if summary.PricingStatuses["exact"] < costRequests {
				t.Fatalf("cost lane %s model %s pricing statuses=%v, want %d exact success rows", spec.lane, model, summary.PricingStatuses, costRequests)
			}
			expectedInputPrice := costAInputPrice
			expectedOutputPrice := costAOutputPrice
			if model == phase3ExtendedCostBModel || model == phase3ExtendedCostBResp {
				expectedInputPrice = costBInputPrice
				expectedOutputPrice = costBOutputPrice
			}
			expectedCostPerSuccess := (spec.inputTokens*expectedInputPrice + spec.outputTokens*expectedOutputPrice) / 1_000_000
			if summary.CostPerUniqueSuccessUsd == nil {
				t.Fatalf("cost lane %s model %s missing cost per unique success", spec.lane, model)
			}
			if math.Abs(*summary.CostPerUniqueSuccessUsd-expectedCostPerSuccess) > 1e-12 {
				t.Fatalf("cost lane %s model %s cost per unique success=%v want %v (summary=%+v)",
					spec.lane, model, *summary.CostPerUniqueSuccessUsd, expectedCostPerSuccess, summary)
			}
			if summary.FailedRowsWithNullCost != 1 {
				t.Fatalf("cost lane %s model %s failed rows with null cost=%d want 1 (missing cost must not be counted as free): %+v",
					spec.lane, model, summary.FailedRowsWithNullCost, modelRows)
			}
			t.Logf("cost_pair lane=%s model=%s per_unique_success=%.9f usd rows=%d success=%d failed=%d missing_cost_rows=%d endpoint=%s",
				spec.lane, model, *summary.CostPerUniqueSuccessUsd, summary.AttemptRows, summary.SuccessRows, summary.FailedRows, summary.MissingCostAttemptRows, summary.Endpoint)
		}
		costAttempts := []phase3ExtendedAttempt{}
		for _, model := range spec.models {
			costAttempts = append(costAttempts, phase3RouteAttempts(f, costRoute, model)...)
		}
		report.Results = append(report.Results, phase3BuildRecord(
			"cost_pairing_"+spec.lane+"_catalog",
			fmt.Sprintf("%s: 2 requests/model, A 400 failed rows null cost + B chat_ok exact catalog cost", spec.chatPath),
			http.StatusOK,
			time.Since(costStarted),
			costAttempts,
			map[string]any{
				"lane":                     spec.lane,
				"endpoint":                 spec.chatPath,
				"cost_a_input_usd_per_1m":  costAInputPrice,
				"cost_a_output_usd_per_1m": costAOutputPrice,
				"cost_b_input_usd_per_1m":  costBInputPrice,
				"cost_b_output_usd_per_1m": costBOutputPrice,
				"requests_per_model":       costRequests,
				"mock_prompt_tokens":       spec.inputTokens,
				"mock_completion_tokens":   spec.outputTokens,
			},
		))
	}
	for _, result := range report.Results {
		t.Logf("%-36s status=%d calls=%d byKey=%v elapsed=%.2fms", result.Label, result.Status, result.Calls, result.ByKey, result.ElapsedMs)
	}
	if path := strings.TrimSpace(os.Getenv("JUHE_AI_PHASE3_EXTENDED_REPORT")); path != "" {
		payload, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatalf("marshal phase3 extended report: %v", err)
		}
		if err := os.WriteFile(path, append(payload, '\n'), 0o644); err != nil {
			t.Fatalf("write phase3 extended report %s: %v", path, err)
		}
		t.Logf("phase3 extended report written: %s", path)
	}
}
