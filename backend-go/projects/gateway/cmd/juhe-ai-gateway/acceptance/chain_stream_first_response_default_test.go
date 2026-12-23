// 流式首响默认 200 秒（D-043）全链验收：真实网关进程 + 可编程 Responses
// mock 上游，复演 2026-12 生产停滞形态（ai.apizn.com GPT Responses 思考期
// 持续发非事件字节、事件停在 created/in_progress）：
//
//	① 种子默认生效：gateway-core 设置分区读到 textFirstResponseTimeoutSeconds
//	   = 200（新装库种子值，settings 断言三处同源之一）；
//	② 场景 A（晚出首字）：预热后 mock 先发 created / in_progress，静默期每
//	   10s 写一行 SSE 注释保活（生产等待期持续有非事件字节的同构形态；注释
//	   帧刷新原始空闲、不移动语义锚点），第 150s 发输出与 completed——旧默认
//	   120s 下必败（120s 被语义看门狗切断、第二次尝试被墙钟裁到不足 150s），
//	   新默认 200s 下首尝试即 200 交付；
//	③ 场景 B（永不输出）：同形态保活但永不输出——预提交缓冲把非输出 framing
//	   扣到语义提交前（不下发客户端），第一次尝试约 200s 被语义看门狗切断，
//	   第二次尝试在正文读取期被绝对预提交线（墙钟截止 − 2s）切断：两账户
//	   依次排除后走流式服务端重试耗尽出口，客户端在 270s 预算内拿到固定
//	   503 + upstream_retryable_error（「上游暂时不可用，请重试」）。墙钟专用
//	   错误码 gateway_request_wall_budget_exhausted 是 settleDispatchError 墙钟
//	   结算臂的渲染（TestV1DispatchLoopWallBudgetKinds 钉住；响应头阶段的
//	   预提交线走重抛墙钟错误的另一路径）——本形态不经过它们。
//
// 运行（授权链路，显式 -timeout）：
//
//	JUHE_AI_TEST_EXTERNAL=1 go test ./cmd/juhe-ai-gateway/acceptance/ \
//	  -run '^TestChainStreamFirstResponseDefaultWaitsForLateFirstOutput$' \
//	  -count=1 -timeout 15m -v
package acceptance

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	streamFirstResponseUpstreamKey = "sk-accept-stream-fr"
	streamFirstResponseLateMarker  = "LATE-FIRST-OUTPUT-OK"
	// streamFirstResponseLateAfter 是场景 A 的首字延迟（> 旧默认 120s、<
	// 新默认 200s）；保活间隔取 10s（生产等待期非事件块约 15～20s 一个，
	// 取更密值留足与 30s 流中空闲上限的余量）。
	streamFirstResponseLateAfter = 150 * time.Second
	streamFirstResponseKeepalive = 10 * time.Second
)

const (
	streamFirstResponseModeWarmup = "warmup"
	streamFirstResponseModeLate   = "late"
	streamFirstResponseModeNever  = "never"
)

type streamFirstResponseUpstream struct {
	mode       atomic.Value // string：warmup / late / never
	streamHits atomic.Int64
}

// ServeHTTP 按 body 是否含 "stream":true 区分流式与探测请求；非流式探针
// 回最小合法 Responses JSON（固定回复若被判协议无效会把账户打成不可用，
// 同构处理见 chain_slowfail mock 的非流式分支）。
func (u *streamFirstResponseUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/responses" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	body := readRequestBody(r)
	if !strings.Contains(body, `"stream":true`) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_fr_hc","object":"response","status":"completed","model":"` + acceptanceModel + `","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`))
		return
	}
	u.streamHits.Add(1)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	flusher := http.NewResponseController(w)
	writeEvent := func(payload string) {
		_, _ = w.Write([]byte("data: " + payload + "\n\n"))
		_ = flusher.Flush()
	}
	writeKeepalive := func() {
		_, _ = w.Write([]byte(": keep-alive\n\n"))
		_ = flusher.Flush()
	}
	// created / in_progress 与生产停滞形态同构：真实 SSE 事件但非可见输出，
	// 全程留在预提交缓冲、不下发客户端。
	writeEvent(`{"type":"response.created","response":{"id":"resp_fr"}}`)
	writeEvent(`{"type":"response.in_progress","response":{"id":"resp_fr"}}`)
	outputItem := `{"type":"response.output_item.added","item":{"type":"message","role":"assistant","content":[]}}`
	outputDelta := `{"type":"response.output_text.delta","delta":"` + streamFirstResponseLateMarker + `"}`
	completed := `{"type":"response.completed","response":{"id":"resp_fr","status":"completed","usage":{"input_tokens":3,"output_tokens":2}}}`
	startedAt := time.Now()
	switch mode, _ := u.mode.Load().(string); mode {
	case streamFirstResponseModeLate:
		for time.Since(startedAt) < streamFirstResponseLateAfter {
			time.Sleep(streamFirstResponseKeepalive)
			if r.Context().Err() != nil {
				return
			}
			writeKeepalive()
		}
		writeEvent(outputItem)
		writeEvent(outputDelta)
		writeEvent(completed)
	case streamFirstResponseModeNever:
		for r.Context().Err() == nil {
			time.Sleep(streamFirstResponseKeepalive)
			if r.Context().Err() != nil {
				return
			}
			writeKeepalive()
		}
	default: // warmup
		time.Sleep(time.Second)
		writeEvent(outputItem)
		writeEvent(outputDelta)
		writeEvent(completed)
	}
}

func (u *streamFirstResponseUpstream) postStreamResponses(t *testing.T, baseURL, key, input string, clientTimeout time.Duration) (int, string, time.Duration) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, baseURL+"/v1/responses",
		strings.NewReader(`{"model":"`+acceptanceModel+`","input":"`+input+`","stream":true}`))
	if err != nil {
		t.Fatalf("build responses request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: clientTimeout}
	startedAt := time.Now()
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST /v1/responses: %v", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read responses stream: %v", err)
	}
	return response.StatusCode, string(payload), time.Since(startedAt)
}

// TestChainStreamFirstResponseDefaultWaitsForLateFirstOutput 按上述三步顺序
// 执行（共享一次网关引导；两账户 aa-/zz- 名字序稳定候选次序，单请求两次
// 尝试分别落两账户）。
func TestChainStreamFirstResponseDefaultWaitsForLateFirstOutput(t *testing.T) {
	upstream := &streamFirstResponseUpstream{}
	upstream.mode.Store(streamFirstResponseModeWarmup)
	upstreamServer := httptest.NewServer(http.HandlerFunc(upstream.ServeHTTP))
	t.Cleanup(upstreamServer.Close)

	fixture := startGateway(t, gatewayEnvOptions{ChainEnabled: true})
	admin := &acceptanceClient{t: t, http: fixture.admin, baseURL: fixture.baseURL}

	for _, name := range []string{"aa-fr-stream-account", "zz-fr-stream-account"} {
		_, created := admin.do(http.MethodPost, "/__aisys__/api/accounts", map[string]any{
			"providerCode":   "gpt",
			"name":           name,
			"protocolFamily": "openai",
			"baseUrl":        upstreamServer.URL + "/v1",
			"credentials":    map[string]any{"api_key": streamFirstResponseUpstreamKey},
			// D-043 场景：显式 Responses 单协议（现行契约键 protocols，
			// 不用 protocolFace 兼容别名）。
			"protocols":        []string{"responses"},
			"healthCheckModel": acceptanceModel,
			"supportedModels":  acceptanceExactModels(acceptanceModel),
			"status":           "active",
			"groupId":          "grp_default_gpt_sys_admin",
		}, wantStatus(http.StatusCreated))
		if accountID := str(data(created)["id"]); accountID == "" {
			t.Fatalf("stream first-response account create wrong: %#v", created)
		}
	}

	// seed 默认 key 明文（同 startChainFixture 口径）。
	_, listPayload := admin.do(http.MethodGet, "/__aisys__/api/api-keys?page=1&pageSize=100", nil, wantStatus(http.StatusOK))
	defaultKey := ""
	for _, raw := range data(listPayload)["items"].([]any) {
		item, _ := raw.(map[string]any)
		if item != nil && item["isDefault"] == true && str(item["routeStrategyId"]) == defaultGPTStrategyID {
			defaultKey = revealKeySecret(t, admin, str(item["id"]))
		}
	}
	if defaultKey == "" {
		t.Fatalf("seed default key missing: %#v", listPayload)
	}

	// ① 种子默认生效断言：fresh 库种子值 = 200（D-043）。
	_, settingsPayload := admin.do(http.MethodGet, "/__aisys__/api/settings/sections/gateway-core", nil, wantStatus(http.StatusOK))
	values, _ := data(settingsPayload)["values"].(map[string]any)
	if values == nil {
		t.Fatalf("gateway-core settings section wrong: %#v", settingsPayload)
	}
	firstResponseValue, _ := values["textFirstResponseTimeoutSeconds"].(float64)
	if firstResponseValue != 200 {
		t.Fatalf("种子 textFirstResponseTimeoutSeconds = %v, want 200（D-043 新装默认）", values["textFirstResponseTimeoutSeconds"])
	}

	// ② 预热：mock 1s 出首字，完成运行时解析与账户候选冷启动。
	status, body, _ := upstream.postStreamResponses(t, fixture.baseURL, defaultKey, "FR-预热", 60*time.Second)
	if status != http.StatusOK || !strings.Contains(body, streamFirstResponseLateMarker) {
		t.Fatalf("预热应 200 并含输出: status=%d body=%.400s", status, body)
	}

	// ③ 场景 A（晚出首字 150s）：新默认 200s 下首尝试交付；旧默认 120s 下
	// 该场景第一次尝试在 120s 被语义看门狗切断、第二次尝试被墙钟预提交线
	// 裁到约 147s（< 150s 首字），最终 503——「200 + 文本」足以区分新旧默认。
	upstream.mode.Store(streamFirstResponseModeLate)
	upstream.streamHits.Store(0)
	status, body, elapsed := upstream.postStreamResponses(t, fixture.baseURL, defaultKey, "FR-场景A晚出首字", 230*time.Second)
	if status != http.StatusOK {
		t.Fatalf("场景A应 200 交付: status=%d body=%.400s", status, body)
	}
	if !strings.Contains(body, streamFirstResponseLateMarker) {
		t.Fatalf("场景A应含晚出首字文本: body=%.400s", body)
	}
	if elapsed < 149*time.Second || elapsed >= 195*time.Second {
		t.Fatalf("场景A耗时应落在 [150s,195s)（首字真实等待且未被 200s 首响切断）: elapsed=%v", elapsed)
	}
	if got := upstream.streamHits.Load(); got != 1 {
		t.Fatalf("场景A应首尝试成功（上游恰 1 次流式命中）: hits=%d", got)
	}
	t.Logf("stream_first_response_late_output status=%d elapsed_ms=%d hits=%d",
		status, elapsed.Milliseconds(), upstream.streamHits.Load())

	// ④ 场景 B（保活但永不输出）：两次尝试形态 200s + 约 65s，客户端在
	// 270s 预算内拿到确定性 503（预提交缓冲扣住 framing，无输出无拼接）。
	upstream.mode.Store(streamFirstResponseModeNever)
	upstream.streamHits.Store(0)
	status, body, elapsed = upstream.postStreamResponses(t, fixture.baseURL, defaultKey, "FR-场景B永不输出", 300*time.Second)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("场景B应 503 确定性终态: status=%d body=%.400s", status, body)
	}
	if strings.Contains(body, streamFirstResponseLateMarker) {
		t.Fatalf("场景B不得含任何输出: body=%.400s", body)
	}
	// 流式服务端重试耗尽出口的固定错误形态（chain_v1_streamretry 渲染契约）。
	if !strings.Contains(body, "upstream_retryable_error") {
		t.Fatalf("场景B应呈现重试耗尽的固定错误形态: body=%.400s", body)
	}
	if elapsed < 255*time.Second || elapsed > 285*time.Second {
		t.Fatalf("场景B耗时应落在 [255s,285s]（证明第一次尝试等到约 200s 而非 120s，总时长不超 270s 预算）: elapsed=%v", elapsed)
	}
	if got := upstream.streamHits.Load(); got != 2 {
		t.Fatalf("场景B应恰两次尝试（上游恰 2 次流式命中）: hits=%d", got)
	}
	t.Logf("stream_first_response_never_output status=%d elapsed_ms=%d hits=%d body_bytes=%d",
		status, elapsed.Milliseconds(), upstream.streamHits.Load(), len(body))
}
