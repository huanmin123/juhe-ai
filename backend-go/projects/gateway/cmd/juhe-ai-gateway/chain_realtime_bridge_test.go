package main

// M5b2 realtime WS 桥接链级测试（Realtime 设计 §8 验收 1-6 的链内覆盖；
// 全链 E2E 见 acceptance/fullchain_media_realtime_test.go）：进程内 fixture
//（SQLite 业务库 + miniredis token 面）+ mockupstream 真 WS 上游，覆盖：
//   - echo 会话往返逐字节（透传不重写）+ usage 终态落库金额（$32/$64 价）；
//   - 受理边界两臂：reject_upgrade 换账户（mock 请求记录断言候选顺序）、
//     close_after_established 不换（恰好一次上游请求）；
//   - ephemeral token 生命周期：签发→连接→model 不符拒；
//   - 空闲超时（缩短设置键）与每 API Key 并发上限。
import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/realtimetoken"
	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// seedRealtimeCatalogRow 种 gpt-realtime 目录行（gpt vendor 的 global 自定义
// 行；audio token 价 $32/$64 per 1M，文本价留空——契约 §4.4 不编造）。行键
// 随供应商解耦切片对齐 vendor 身份：终态计价目录以账户 vendor（gpt）为查找
// 键（chain_realtime.go enqueueRealtimeTerminalUsage），目录行 provider_code
// 承载同名 vendor 值。
func seedRealtimeCatalogRow(t *testing.T, db *sql.DB) {
	t.Helper()
	now := "2026-10-04T00:00:00.000Z"
	// C284 起目录行只服务终态计价/元数据（不再门禁模型）；按账户 vendor
	// （gpt）读取；openai 兼容聚合键随供应商退役删除。
	if _, err := db.Exec(fixtureBind(`INSERT INTO models (
			id, vendor_code, public_model, upstream_model, scope, status, catalog_visible,
			supported_endpoint_modes_json, audio_input_usd_per_1m, audio_output_usd_per_1m,
			created_at, updated_at)
		VALUES ('cat_realtime_1', 'gpt', 'gpt-realtime', 'gpt-realtime', 'global', 'active', TRUE,
			'["realtime_session"]', 32, 64, ?, ?)`), now, now); err != nil {
		t.Fatalf("seed realtime catalog: %v", err)
	}
}

// seedRealtimeAccount 种一个 audio 域、可调度的 realtime 测试账户（凭据带
// base_url 与 api_key；连接行显式声明 realtime_session——候选过滤 opt-in
// 语义）。支持项种 gpt-realtime exact 锚点。
func seedRealtimeAccount(t *testing.T, fixture *chainFixture, id, baseURL, apiKey string, priority int) {
	t.Helper()
	seedRealtimeAccountWithOptions(t, fixture, id, baseURL, apiKey, priority, "audio", 1)
}

// seedRealtimeAccountWithOptions 是 realtime 账户种子通用形态：domain 覆盖
// 能力域（chat 域同名声明负例）、schedulable 覆盖可调度位（可见但候选硬过滤
// 为空 → 503 负例）。支持项始终种 gpt-realtime exact 锚点。
func seedRealtimeAccountWithOptions(t *testing.T, fixture *chainFixture, id, baseURL, apiKey string, priority int, domain string, schedulable int) {
	t.Helper()
	// v2 版本根语义：realtime 拨号 opPath 为 /realtime，/v1 由 base_url 承载。
	baseURL = strings.TrimRight(baseURL, "/") + "/v1"
	credentials := map[string]any{
		"api_key":  apiKey,
		"base_url": baseURL,
		"supported_endpoint_modes": []string{
			"chat_json", "chat_sse", "responses_json", "responses_sse", "realtime_session",
		},
	}
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO accounts (id, system_account_id, connection_driver_code, name, status, schedulable, concurrency_limit, priority, capability_domain, credentials_encrypted, deleted_at) VALUES (?, ?, 'gpt', ?, 'active', ?, 0, ?, ?, ?, NULL)`),
		id, fixture.systemAccount, id, schedulable, priority, domain, mustEncryptCredentials(t, credentials)); err != nil {
		t.Fatalf("seed realtime account: %v", err)
	}
	if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at)
		VALUES (?, ?, ?, 1, '2026-10-04T00:00:00.000Z')`), fixture.groupID, fixture.systemAccount, id); err != nil {
		t.Fatalf("seed realtime group binding: %v", err)
	}
	seedRealtimeSupportedModel(t, fixture.db, id, "cat_realtime_1", "gpt-realtime", "exact")
	// B4 第一批单连接事实源：BaseURL 改连接行（credentials.base_url 不再消费）。
	chainSeedAccountConnection(t, fixture.db, id, baseURL, "realtime_session")
}

// seedRealtimeSupportedModel 给 realtime 账户追加一条支持项（exact 具体名或
// prefix 带末尾星号模式），id 在账户内唯一。
func seedRealtimeSupportedModel(t *testing.T, db *sql.DB, accountID, id, model, matchMode string) {
	t.Helper()
	if _, err := db.Exec(fixtureBind(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at)
		VALUES (?, ?, ?, ?, '2026-10-04T00:00:00.000Z')`), accountID, id, model, matchMode); err != nil {
		t.Fatalf("seed realtime supported model %s/%s: %v", accountID, model, err)
	}
}

// realtimeBridgeCompose 组装带 miniredis token 服务与 realtime 目录行的链，
// 返回链、API Key 明文、spool 目录与 token 服务。
func realtimeBridgeCompose(t *testing.T, fixture *chainFixture, withRedis bool) (*gatewayChain, string, string, *realtimetoken.Service) {
	t.Helper()
	return realtimeBridgeComposeWithDeps(t, fixture, withRedis, nil)
}

// realtimeBridgeComposeWithDeps 在 realtimeBridgeCompose 基础上允许测试覆盖
// 链装配依赖（如 RequestRealAttemptLimit）。
func realtimeBridgeComposeWithDeps(t *testing.T, fixture *chainFixture, withRedis bool, mutate func(*chainRuntimeDeps)) (*gatewayChain, string, string, *realtimetoken.Service) {
	t.Helper()
	seedRealtimeCatalogRow(t, fixture.db)
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	var tokens *realtimetoken.Service
	if withRedis {
		tokens = realtimetoken.NewService(realtimetoken.GoRedisClient{Client: client}, "")
	}
	chain, spoolDir, shutdown := composeChainWithSpool(t, fixture, func(deps *chainRuntimeDeps) {
		deps.RealtimeTokens = tokens
		if mutate != nil {
			mutate(deps)
		}
	})
	t.Cleanup(shutdown)
	return chain, fixture.apiKeySecret, spoolDir, tokens
}

// realtimeDial 以 gorilla 客户端拨网关 WS（Bearer 形态；target 已含查询串）。
func realtimeDial(t *testing.T, serverURL, target, apiKey string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	if apiKey != "" {
		header.Set("Authorization", "Bearer "+apiKey)
	}
	conn, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(serverURL, "http")+target, header)
	return conn, response, err
}

// realtimeUpstreamRequests 过滤 mock 记录中的 GET /v1/realtime 请求。
func realtimeUpstreamRequests(mock *platformmock.Server) []platformmock.Request {
	out := []platformmock.Request{}
	for _, request := range mock.Requests() {
		if request.Method == http.MethodGet && request.Path == "/v1/realtime" {
			out = append(out, request)
		}
	}
	return out
}

// realtimeErrorPayload 读取握手失败响应体（错误信封断言用；读后关闭 body）。
func realtimeErrorPayload(t *testing.T, response *http.Response) string {
	t.Helper()
	if response == nil || response.Body == nil {
		return ""
	}
	payload, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read realtime error body: %v", err)
	}
	return string(payload)
}

// TestChainRealtimeEchoRoundTripAndUsageTerminal 验收 1/4（设计 §8）：echo
// 会话帧内容逐字节等价（透传不重写）；usage 事件累计终态落库（audio token
// $32/$64 价），连接由上游 close_after 正常关闭。
func TestChainRealtimeEchoRoundTripAndUsageTerminal(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_echo", mock.URL, "sk-realtime-echo", 0)
	chain, apiKey, spoolDir, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	// usage_events=1,2：第 1/2 帧后各发一次 response.done（固定 usage：input
	// 100=20text+80audio、output 50=10text+40audio）；close_after=3：第 3 帧
	// 后上游 close 1000。
	conn, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime&scenario=media_realtime_echo&usage_events=1,2&close_after=3", apiKey)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("dial gateway: %v (status=%d)", err, status)
	}
	frames := []string{
		`{"type":"session.update","session":{"voice":"alloy"}}`,
		`{"type":"input_audio_buffer.append","audio":"aGVsbG8="}`,
		`{"type":"response.create"}`,
	}
	seen := []string{}
	usageEvents := 0
	closeErr := make(chan error, 1)
	go func() {
		for {
			messageType, payload, readErr := conn.ReadMessage()
			if readErr != nil {
				closeErr <- readErr
				return
			}
			if messageType != websocket.TextMessage {
				t.Errorf("帧类型 = %d, want 文本帧", messageType)
				continue
			}
			if strings.Contains(string(payload), `"response.done"`) {
				usageEvents++
				continue
			}
			seen = append(seen, string(payload))
		}
	}()
	for _, frame := range frames {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	select {
	case err := <-closeErr:
		if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
			t.Fatalf("会话收尾 = %v, want close 1000", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("等待上游 close 超时")
	}
	// 透传不重写：echo 帧与发送帧逐字节等价且保序。
	if len(seen) != len(frames) {
		t.Fatalf("echo 帧数 = %d, want %d（seen=%q）", len(seen), len(frames), seen)
	}
	for index, frame := range frames {
		if seen[index] != frame {
			t.Fatalf("echo 帧 %d 被改写:\n got %s\nwant %s", index, seen[index], frame)
		}
	}
	if usageEvents != 2 {
		t.Fatalf("usage 事件数 = %d, want 2", usageEvents)
	}
	// 出站断言：上游收到唯一一次升级请求，model 与 Bearer 账户凭据正确。
	upstreamRequests := realtimeUpstreamRequests(mock)
	if len(upstreamRequests) != 1 {
		t.Fatalf("上游 realtime 请求数 = %d, want 1", len(upstreamRequests))
	}
	if upstreamRequests[0].AuthHeader != "Bearer sk-realtime-echo" {
		t.Fatalf("上游认证头 = %q", upstreamRequests[0].AuthHeader)
	}
	if !strings.Contains(upstreamRequests[0].RawQuery, "model=gpt-realtime") {
		t.Fatalf("上游查询串缺 model: %q", upstreamRequests[0].RawQuery)
	}
	if strings.Contains(upstreamRequests[0].RawQuery, "token=") {
		t.Fatalf("网关认证参数泄漏上游: %q", upstreamRequests[0].RawQuery)
	}
	// 终态 usage 落库：2 次 usage 事件累计 input audio 160 / output audio 80
	//（$32/$64 per 1M → 160*32/1e6 + 80*64/1e6 = 0.01024）。
	records := waitForSpoolRecords(t, spoolDir)
	found := false
	for _, record := range records {
		if record["endpoint"] != "/v1/realtime" {
			continue
		}
		found = true
		if record["inputAudioTokens"] != float64(160) || record["outputAudioTokens"] != float64(80) {
			t.Fatalf("audio token 计量 = input %v / output %v, want 160/80", record["inputAudioTokens"], record["outputAudioTokens"])
		}
		if record["usageMissing"] == true {
			t.Fatalf("有 usage 事件不得标记 usage_missing: %v", record)
		}
		cost, _ := record["costUsd"].(float64)
		if cost < 0.01024-1e-9 || cost > 0.01024+1e-9 {
			t.Fatalf("costUsd = %v, want 0.01024（160*32/1M + 80*64/1M）", cost)
		}
		if record["inputTokens"] != nil {
			t.Fatalf("目录无文本价不得报 text token 维度: %v", record["inputTokens"])
		}
	}
	if !found {
		t.Fatalf("usage spool 未出现 /v1/realtime 终态记录（records=%d）", len(records))
	}
	// 连接位与并发槽释放（同 key 再连一次成功）。
	second, _, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime&scenario=media_realtime_close_after_established", apiKey)
	if err != nil {
		t.Fatalf("资源释放后二次连接失败: %v", err)
	}
	_ = second.Close()
}

// TestChainRealtimeRejectUpgradeSwitchesAccount 验收 2 受理边界臂 1（设计
// §8）：升级拒绝（403）= 受理前失败换账户——第一账户（priority 0）恒 403，
// 第二账户（priority 10）echo 承接；mock 请求记录断言候选顺序（各恰好一次）。
func TestChainRealtimeRejectUpgradeSwitchesAccount(t *testing.T) {
	fixture := newChainFixture(t)
	mockOK := platformmock.New()
	defer mockOK.Close()
	rejectInner := platformmock.New()
	defer rejectInner.Close()
	// 包装上游恒注入 reject_upgrade 场景（受理前 403；X-Mock-Scenario 头在
	// 包装层注入，不依赖查询参数）。
	rejectMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Mock-Scenario", string(platformmock.ScenarioMediaRealtimeRejectUpgrade))
		rejectInner.Config.Handler.ServeHTTP(w, r)
	}))
	defer rejectMock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_reject", rejectMock.URL, "sk-realtime-reject", 0)
	seedRealtimeAccount(t, fixture, "acc_realtime_ok", mockOK.URL, "sk-realtime-ok", 10)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_echo&close_after=1", apiKey)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("换账户后拨号失败: %v (status=%d)", err, status)
	}
	// 发一帧触发 close_after=1 收尾。
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create"}`)); err != nil {
		t.Fatalf("write frame: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, readErr := conn.ReadMessage(); readErr != nil {
			break
		}
	}
	_ = conn.Close()
	// 受理边界证据：第一账户恰好一次被拒升级，第二账户恰好一次成功升级。
	rejected := realtimeUpstreamRequests(rejectInner)
	if len(rejected) != 1 || rejected[0].AuthHeader != "Bearer sk-realtime-reject" {
		t.Fatalf("被拒账户请求数/认证头错误: %+v", rejected)
	}
	okRequests := realtimeUpstreamRequests(mockOK)
	if len(okRequests) != 1 || okRequests[0].AuthHeader != "Bearer sk-realtime-ok" {
		t.Fatalf("承接账户请求数/认证头错误: %+v", okRequests)
	}
}

// TestChainRealtimeDialBudgetSharesRequestAttemptLimit（T318）：realtime 候选
// 拨号循环与 /v1 主链共享同一请求级真实出站预算口径——每次真实拨号
// （握手成功/失败）消耗 1 次，预算截断是整请求终态，按固定 503
// gateway_request_attempt_limit_exhausted 渲染，不再继续后续候选。
func TestChainRealtimeDialBudgetSharesRequestAttemptLimit(t *testing.T) {
	fixture := newChainFixture(t)
	rejectInner := platformmock.New()
	defer rejectInner.Close()
	rejectMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Mock-Scenario", string(platformmock.ScenarioMediaRealtimeRejectUpgrade))
		rejectInner.Config.Handler.ServeHTTP(w, r)
	}))
	defer rejectMock.Close()
	// 4 个候选全部升级拒绝；预算收窄为 3，第 4 个候选不得发起真实拨号。
	ids := []string{"acc_realtime_budget_1", "acc_realtime_budget_2", "acc_realtime_budget_3", "acc_realtime_budget_4"}
	for index, id := range ids {
		seedRealtimeAccount(t, fixture, id, rejectMock.URL, "sk-realtime-"+id, index)
	}
	chain, apiKey, _, _ := realtimeBridgeComposeWithDeps(t, fixture, true, func(deps *chainRuntimeDeps) {
		deps.RequestRealAttemptLimit = 3
	})
	server := httptest.NewServer(chain)
	defer server.Close()

	_, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		t.Fatal("预算耗尽必须拒绝升级")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("预算截断必须返回 503, got %#v", response)
	}
	payload := realtimeErrorPayload(t, response)
	if !strings.Contains(payload, `"code":"gateway_request_attempt_limit_exhausted"`) {
		t.Fatalf("预算截断固定错误码缺失: %s", payload)
	}
	requests := realtimeUpstreamRequests(rejectInner)
	if len(requests) != 3 {
		t.Fatalf("真实拨号必须截断在预算 3 次, got %d", len(requests))
	}
	for index, request := range requests {
		wantAuth := "Bearer sk-realtime-" + ids[index]
		if request.AuthHeader != wantAuth {
			t.Fatalf("第 %d 次拨号认证头 = %q, want %q（候选需按优先级顺序消耗预算）", index+1, request.AuthHeader, wantAuth)
		}
	}
}

// TestChainRealtimeCloseAfterEstablishedNoSwitch 验收 2 受理边界臂 2（设计
// §8）：上游 101 升级成功后立即断开 = 受理后断开——不换账户（恰好一次上
// 游请求），客户端收到 close。
func TestChainRealtimeCloseAfterEstablishedNoSwitch(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_close", mock.URL, "sk-realtime-close", 0)
	// 第二账户承接探测器：若错误换账户会在这里出现第二次请求。
	seedRealtimeAccount(t, fixture, "acc_realtime_close_ok", mock.URL, "sk-realtime-close-ok", 10)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_close_after_established", apiKey)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, _, readErr := conn.ReadMessage()
	if readErr == nil {
		t.Fatal("受理后上游断开必须传递到客户端")
	}
	if !websocket.IsCloseError(readErr, websocket.CloseNormalClosure) {
		t.Fatalf("客户端收尾 = %v, want close 1000", readErr)
	}
	_ = conn.Close()
	// 不换账户：恰好一次升级请求（且属第一账户——认证头区分）。
	requests := realtimeUpstreamRequests(mock)
	if len(requests) != 1 || requests[0].AuthHeader != "Bearer sk-realtime-close" {
		t.Fatalf("受理后断开不得换账户: %+v", requests)
	}
}

// TestChainRealtimeTokenLifecycle 验收 3（设计 §8）：ephemeral token 签发 →
// ?token= 连接（无 Bearer）→ model 不符拒（403）→ 无效 token 拒（401）。
func TestChainRealtimeTokenLifecycle(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_token", mock.URL, "sk-realtime-token", 0)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	// 签发（Bearer）。
	issue, issuePayload := realtimeSecretsRequest(t, server, http.MethodPost, "/v1/realtime/client_secrets", apiKey, `{"model":"gpt-realtime"}`)
	if issue.StatusCode != http.StatusOK {
		t.Fatalf("签发 status=%d body=%s", issue.StatusCode, issuePayload)
	}
	var issued struct {
		Value     string `json:"value"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(issuePayload), &issued); err != nil {
		t.Fatalf("decode issued: %v", err)
	}
	// ?token= 连接（无 Bearer；idle 场景承接后由测试侧主动关闭）。
	conn, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle&token="+issued.Value, "")
	if err != nil {
		t.Fatalf("token 连接失败: %v", err)
	}
	_ = conn.Close()
	// TTL 内允许再次连接（浏览器重连场景，设计 §4）。
	conn2, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle&token="+issued.Value, "")
	if err != nil {
		t.Fatalf("token 二次连接失败: %v", err)
	}
	_ = conn2.Close()
	// model 不符拒（不记名复用防护）：直接对同一 token 以另一 model 连接。
	_, response, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime-mini&scenario=media_realtime_idle&token="+issued.Value, "")
	if err == nil {
		t.Fatal("model 不符必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("model 不符状态 = %v, want 403", response)
	}
	// 过期失效：TTL 收紧不可行（固定 120s），以不存在的 token 断言同型拒绝。
	_, response, err = realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle&token=definitely-not-a-real-token", "")
	if err == nil {
		t.Fatal("无效 token 必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无效 token 状态 = %v, want 401", response)
	}
	// 无认证（既无 Bearer 也无 token）拒。
	_, response, err = realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", "")
	if err == nil {
		t.Fatal("无认证必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无认证状态 = %v, want 401", response)
	}
}

// TestChainRealtimeIdleTimeout 验收 6（设计 §8）：空闲超时（设置键缩短到
// 最小值 10s——settings 值域下限）双向无帧断开；空会话终态 0 计费 +
// usage_missing（验收 4 空会话臂）。
func TestChainRealtimeIdleTimeout(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_idle", mock.URL, "sk-realtime-idle", 0)
	// 空闲超时缩到值域下限 10s（settings 校验与 runtimecache 投影同源下限）。
	if _, err := fixture.db.Exec(`INSERT INTO system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'realtimeIdleTimeoutSeconds', '10', '2026-10-04T00:00:00.000Z')`); err != nil {
		t.Fatalf("seed idle timeout: %v", err)
	}
	chain, apiKey, spoolDir, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	started := time.Now()
	conn, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle", apiKey)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, _, readErr := conn.ReadMessage()
	elapsed := time.Since(started)
	if readErr == nil {
		t.Fatal("空闲会话必须被服务端断开")
	}
	if elapsed < 9*time.Second || elapsed > 20*time.Second {
		t.Fatalf("空闲断开时距 = %v, want ~10s（ping 20s 间隔不得先于空闲触发）", elapsed)
	}
	// 空会话终态：0 计费 + usage_missing（无 usage 事件）。
	deadline := time.Now().Add(5 * time.Second)
	found := false
	for time.Now().Before(deadline) && !found {
		for _, record := range waitForSpoolRecordsSilent(spoolDir) {
			if record["endpoint"] == "/v1/realtime" {
				found = true
				if record["usageMissing"] != true {
					t.Fatalf("空会话必须 usage_missing: %v", record)
				}
				if record["inputAudioTokens"] != nil || record["costUsd"] != nil {
					t.Fatalf("空会话不得计费: %v", record)
				}
			}
		}
		if !found {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if !found {
		t.Fatalf("空会话终态 usage 未落库: %v", waitForSpoolRecordsSilent(spoolDir))
	}
}

// waitForSpoolRecordsSilent 是 waitForSpoolRecords 的非致命轮询版（超时返
// 回已见记录）。
func waitForSpoolRecordsSilent(spoolDir string) []map[string]any {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if records := readSpoolRecordsOnce(spoolDir); len(records) > 0 {
			return records
		}
		time.Sleep(25 * time.Millisecond)
	}
	return readSpoolRecordsOnce(spoolDir)
}

// readSpoolRecordsOnce 读一遍 spool 目录的记录文件（缺目录返回空）。
func readSpoolRecordsOnce(spoolDir string) []map[string]any {
	instances, err := os.ReadDir(spoolDir)
	if err != nil {
		return nil
	}
	records := []map[string]any{}
	for _, instance := range instances {
		if !instance.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(spoolDir, instance.Name()))
		if err != nil {
			continue
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(spoolDir, instance.Name(), file.Name()))
			if err != nil {
				continue
			}
			var record map[string]any
			if json.Unmarshal(raw, &record) == nil && len(record) > 0 {
				records = append(records, record)
			}
		}
	}
	return records
}

// TestChainRealtimeConnectionLimit 验收 6（设计 §8）：每 API Key 并发连接上
// 限（设置键 1）——占用中二次连接 429；释放后可再连。
func TestChainRealtimeConnectionLimit(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_limit", mock.URL, "sk-realtime-limit", 0)
	if _, err := fixture.db.Exec(`INSERT INTO system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'realtimeMaxConnectionsPerApiKey', '1', '2026-10-04T00:00:00.000Z')`); err != nil {
		t.Fatalf("seed connection limit: %v", err)
	}
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	first, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle", apiKey)
	if err != nil {
		t.Fatalf("首连失败: %v", err)
	}
	_, response, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle", apiKey)
	if err == nil {
		t.Fatal("超限连接必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("超限状态 = %v, want 429", response)
	}
	// 释放后可再连（连接位回收）。
	_ = first.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if conn, _, dialErr := realtimeDial(t, server.URL,
			"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle", apiKey); dialErr == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("连接位释放后仍无法连接")
}

// TestChainRealtimeUpstreamIdleTimeout 上游侧空闲超时记账（终审 m-2）：
// 客户端持续发帧续期客户端侧 deadline，上游静默（idle 场景不回帧）→ 上游
// 读超时与客户端侧对称记 idle_timeout（close 1001），不落 upstream_closed。
func TestChainRealtimeUpstreamIdleTimeout(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_upidle", mock.URL, "sk-realtime-upidle", 0)
	if _, err := fixture.db.Exec(`INSERT INTO system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'realtimeIdleTimeoutSeconds', '10', '2026-10-04T00:00:00.000Z')`); err != nil {
		t.Fatalf("seed idle timeout: %v", err)
	}
	chain, apiKey, spoolDir, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	started := time.Now()
	conn, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_idle", apiKey)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// 后台循环每 3s 发一帧：客户端侧 deadline 持续续期，上游侧（无回帧）
	// 10s 后读超时。读侧等待服务端 close。
	writeDone := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"input_audio_buffer.append","audio":"aGVsbG8="}`)); err != nil {
					writeDone <- err
					return
				}
			case <-writeDone:
				return
			}
		}
	}()
	_, _, readErr := conn.ReadMessage()
	elapsed := time.Since(started)
	close(writeDone)
	_ = conn.Close()
	if readErr == nil {
		t.Fatal("上游静默必须触发空闲断开")
	}
	if !websocket.IsCloseError(readErr, websocket.CloseGoingAway) {
		t.Fatalf("客户端收尾 = %v, want close 1001 (GoingAway)", readErr)
	}
	if elapsed < 9*time.Second || elapsed > 20*time.Second {
		t.Fatalf("上游空闲断开时距 = %v, want ~10s", elapsed)
	}
	// 终态落账：closeReason=idle_timeout（不得 upstream_closed）。
	deadline := time.Now().Add(5 * time.Second)
	found := false
	for time.Now().Before(deadline) && !found {
		for _, record := range waitForSpoolRecordsSilent(spoolDir) {
			if record["endpoint"] != "/v1/realtime" {
				continue
			}
			found = true
			snapshot, _ := record["requestSnapshot"].(map[string]any)
			if snapshot["closeReason"] != "idle_timeout" {
				t.Fatalf("上游读超时 closeReason = %v, want idle_timeout", snapshot["closeReason"])
			}
		}
		if !found {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if !found {
		t.Fatalf("终态 usage 未落库: %v", waitForSpoolRecordsSilent(spoolDir))
	}
}

// TestChainRealtimeMaxSessionDuration 最大会话时长（终审 m-3，设计 §3 timer
// 路径）：设置键缩到值域下限 60s（min 60，2s 不可注入），echo 场景客户端静
// 默；idle 默认 120s 不竞争，60s 后服务端 close 1000 且终态 closeReason=
// max_session。
func TestChainRealtimeMaxSessionDuration(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_maxdur", mock.URL, "sk-realtime-maxdur", 0)
	if _, err := fixture.db.Exec(`INSERT INTO system_settings (system_account_id, key, value_json, updated_at)
		VALUES ('sys_admin', 'realtimeMaxSessionSeconds', '60', '2026-10-04T00:00:00.000Z')`); err != nil {
		t.Fatalf("seed max session: %v", err)
	}
	chain, apiKey, spoolDir, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	started := time.Now()
	conn, _, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime&scenario=media_realtime_echo", apiKey)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// 客户端静默：echo 场景无请求帧则上游无回帧，等待服务端 timer close。
	_, _, readErr := conn.ReadMessage()
	elapsed := time.Since(started)
	_ = conn.Close()
	if readErr == nil {
		t.Fatal("最大会话时长到期必须由服务端 close")
	}
	if !websocket.IsCloseError(readErr, websocket.CloseNormalClosure) {
		t.Fatalf("客户端收尾 = %v, want close 1000", readErr)
	}
	if elapsed < 58*time.Second || elapsed > 75*time.Second {
		t.Fatalf("最大会话断开时距 = %v, want ~60s（值域下限）", elapsed)
	}
	// 终态落账：closeReason=max_session。
	deadline := time.Now().Add(5 * time.Second)
	found := false
	for time.Now().Before(deadline) && !found {
		for _, record := range waitForSpoolRecordsSilent(spoolDir) {
			if record["endpoint"] != "/v1/realtime" {
				continue
			}
			found = true
			snapshot, _ := record["requestSnapshot"].(map[string]any)
			if snapshot["closeReason"] != "max_session" {
				t.Fatalf("最大会话 closeReason = %v, want max_session", snapshot["closeReason"])
			}
		}
		if !found {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if !found {
		t.Fatalf("终态 usage 未落库: %v", waitForSpoolRecordsSilent(spoolDir))
	}
}

// TestChainRealtimeUndeclaredModelNotFound 模型门禁边界（C284）：无可见
// audio 域账户声明（exact/prefix）的模型 404 model_not_found（不进派发链）；
// 缺 model 仍 400 missing_model。
func TestChainRealtimeUndeclaredModelNotFound(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_undeclared", mock.URL, "sk-realtime-undeclared", 0)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	_, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-4.1", apiKey)
	if err == nil {
		t.Fatal("未声明模型必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("未声明模型状态 = %v, want 404", response)
	}
	if body := realtimeErrorPayload(t, response); !strings.Contains(body, `"code":"model_not_found"`) ||
		!strings.Contains(body, "请求模型不存在或不可用：gpt-4.1") {
		t.Fatalf("未声明模型错误体 = %s", body)
	}
	// 缺 model 仍 400 missing_model（上游契约镜像）。
	_, response, err = realtimeDial(t, server.URL, "/v1/realtime", apiKey)
	if err == nil {
		t.Fatal("缺 model 必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 model 状态 = %v, want 400", response)
	}
	if body := realtimeErrorPayload(t, response); !strings.Contains(body, `"code":"missing_model"`) {
		t.Fatalf("缺 model 错误体 = %s", body)
	}
	if requests := realtimeUpstreamRequests(mock); len(requests) != 0 {
		t.Fatalf("门禁拒绝不得拨号上游: %+v", requests)
	}
}

// TestChainRealtimeDeclaredModelOutsideCatalogUpgrades C284：目录外 exact
// 支持项声明即可完成 WS 会话；目录行缺失不拒绝请求（仅计价/元数据降级）。
func TestChainRealtimeDeclaredModelOutsideCatalogUpgrades(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_custom", mock.URL, "sk-realtime-custom", 0)
	seedRealtimeSupportedModel(t, fixture.db, "acc_realtime_custom", "asm_custom_realtime", "gpt-realtime-custom", "exact")
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime-custom&scenario=media_realtime_close_after_established", apiKey)
	if err != nil {
		status, body := 0, ""
		if response != nil {
			status = response.StatusCode
			body = realtimeErrorPayload(t, response)
		}
		t.Fatalf("目录外 exact 声明拨号失败: %v (status=%d body=%s)", err, status, body)
	}
	if _, _, readErr := conn.ReadMessage(); readErr == nil {
		t.Fatal("受理后上游断开必须传递到客户端")
	}
	_ = conn.Close()
	requests := realtimeUpstreamRequests(mock)
	if len(requests) != 1 || !strings.Contains(requests[0].RawQuery, "model=gpt-realtime-custom") {
		t.Fatalf("目录外 exact 声明未拨号上游: %+v", requests)
	}
}

// TestChainRealtimePrefixDeclarationUpgrades C284：prefix 支持项（如
// gpt-realtime-*）声明命中具体请求名即可完成 WS 会话。
func TestChainRealtimePrefixDeclarationUpgrades(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_prefix", mock.URL, "sk-realtime-prefix", 0)
	seedRealtimeSupportedModel(t, fixture.db, "acc_realtime_prefix", "asm_realtime_prefix", "gpt-realtime-*", "prefix")
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	conn, response, err := realtimeDial(t, server.URL,
		"/v1/realtime?model=gpt-realtime-preview&scenario=media_realtime_close_after_established", apiKey)
	if err != nil {
		status, body := 0, ""
		if response != nil {
			status = response.StatusCode
			body = realtimeErrorPayload(t, response)
		}
		t.Fatalf("prefix 声明拨号失败: %v (status=%d body=%s)", err, status, body)
	}
	if _, _, readErr := conn.ReadMessage(); readErr == nil {
		t.Fatal("受理后上游断开必须传递到客户端")
	}
	_ = conn.Close()
	requests := realtimeUpstreamRequests(mock)
	if len(requests) != 1 || !strings.Contains(requests[0].RawQuery, "model=gpt-realtime-preview") {
		t.Fatalf("prefix 声明未拨号上游: %+v", requests)
	}
}

// TestChainRealtimeChatDomainDeclarationNotFound C284：声明只在账户能力域等于
// 请求域（audio）时成立；chat 域账户声明同名模型不构成 realtime 声明 → 404。
func TestChainRealtimeChatDomainDeclarationNotFound(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccountWithOptions(t, fixture, "acc_realtime_chat_decl", mock.URL, "sk-realtime-chat-decl", 0, "chat", 1)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	_, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		t.Fatal("chat 域同名声明必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("chat 域声明状态 = %v, want 404", response)
	}
	if body := realtimeErrorPayload(t, response); !strings.Contains(body, `"code":"model_not_found"`) {
		t.Fatalf("chat 域声明错误体 = %s", body)
	}
	if requests := realtimeUpstreamRequests(mock); len(requests) != 0 {
		t.Fatalf("域不匹配不得拨号上游: %+v", requests)
	}
}

// TestChainRealtimeDeclaredButNoCandidateAccounts C284：可见声明存在但候选
// 硬过滤为空（schedulable=0 的可见 audio 账户）→ 503
// model_target_group_unavailable（§8 有声明但当前不可用）。
func TestChainRealtimeDeclaredButNoCandidateAccounts(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccountWithOptions(t, fixture, "acc_realtime_unsched", mock.URL, "sk-realtime-unsched", 0, "audio", 0)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	_, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", apiKey)
	if err == nil {
		t.Fatal("可见但不可调度必须拒绝")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("可见但不可调度状态 = %v, want 503", response)
	}
	if body := realtimeErrorPayload(t, response); !strings.Contains(body, `"code":"model_target_group_unavailable"`) ||
		!strings.Contains(body, "请求模型当前没有可用账号：gpt-realtime") {
		t.Fatalf("可见但不可调度错误体 = %s", body)
	}
}

// TestChainRealtimeInvalidModelNameRejects C284：请求名本地语法非法（`*` /
// `..`）→ 400 invalid_request，不进入声明判定与派发。
func TestChainRealtimeInvalidModelNameRejects(t *testing.T) {
	fixture := newChainFixture(t)
	mock := platformmock.New()
	defer mock.Close()
	seedRealtimeAccount(t, fixture, "acc_realtime_badname", mock.URL, "sk-realtime-badname", 0)
	chain, apiKey, _, _ := realtimeBridgeCompose(t, fixture, true)
	server := httptest.NewServer(chain)
	defer server.Close()

	for _, model := range []string{"gpt-realtime*", "gpt..realtime"} {
		_, response, err := realtimeDial(t, server.URL, "/v1/realtime?model="+url.QueryEscape(model), apiKey)
		if err == nil {
			t.Fatalf("非法模型名 %q 必须拒绝", model)
		}
		if response == nil || response.StatusCode != http.StatusBadRequest {
			t.Fatalf("非法模型名 %q 状态 = %v, want 400", model, response)
		}
		if body := realtimeErrorPayload(t, response); !strings.Contains(body, `"code":"invalid_request"`) {
			t.Fatalf("非法模型名 %q 错误体 = %s", model, body)
		}
	}
	if requests := realtimeUpstreamRequests(mock); len(requests) != 0 {
		t.Fatalf("非法模型名不得拨号上游: %+v", requests)
	}
}

// TestChainRealtimeDeclarationGateUnavailable C284：声明选择器未装配时
// fail-closed 503 service_unavailable，不静默放行。
func TestChainRealtimeDeclarationGateUnavailable(t *testing.T) {
	fixture := newChainFixture(t)
	chain, _, shutdown := composeChainWithSpool(t, fixture, func(deps *chainRuntimeDeps) {
		deps.Accounts = nil
	})
	t.Cleanup(shutdown)
	server := httptest.NewServer(chain)
	defer server.Close()

	_, response, err := realtimeDial(t, server.URL, "/v1/realtime?model=gpt-realtime", fixture.apiKeySecret)
	if err == nil {
		t.Fatal("声明选择器缺席必须 fail-closed")
	}
	if response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("声明选择器缺席状态 = %v, want 503", response)
	}
	body := realtimeErrorPayload(t, response)
	if !strings.Contains(body, `"code":"service_unavailable"`) || !strings.Contains(body, "realtime 声明校验暂不可用") {
		t.Fatalf("声明选择器缺席错误体 = %s", body)
	}
}
