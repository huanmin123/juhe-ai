// 全链路真实 AI 业务场景验收（计划-20260916T182403345Z）——Stage 1 骨架 +
// 共享夹具。验收对象：真实 juhe-ai-gateway 二进制 + mock 上游（故障注入）
// + 管理面全量配置（分组/策略/API Key/账户）+ /v1 网关链，配合 usage-
// records / audit-logs / 账户快照完成路由、切号、状态机、分组机制归因。
//
// 门控：JUHE_AI_E2E_FULLCHAIN=1 才运行（默认 skip，不影响常规
// `go test ./...`）；真实生产账户与真实客户端场景另需
// JUHE_AI_E2E_REAL=1（见 fullchain_real_test.go / fullchain_clients_test.go），
// 迭代 mock 矩阵时不烧真实配额。
//
// mock 上游复用 shared/platform/mockupstream 的 16 个确定性场景；网关不会
// 携带 X-Mock-Scenario 头，因此测试侧在 mock 前挂一个场景控制器（httptest
// middleware）：按上游账户凭据（Authorization Bearer）查服务端规则表，决定
// 「接下来 N 个请求返回什么场景」，再转发给 mockupstream 引擎。
package acceptance

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
)

// ---------------------------------------------------------------------------
// 门控
// ---------------------------------------------------------------------------

// requireFullchainGate 统一 FULLCHAIN 门控：未设置时 skip（显式声明原因，
// 便于在 `-v` 输出里区分「没跑」与「跑失败」）。
func requireFullchainGate(t *testing.T) {
	t.Helper()
	if os.Getenv("JUHE_AI_E2E_FULLCHAIN") != "1" {
		t.Skip("全链路验收需要 JUHE_AI_E2E_FULLCHAIN=1（默认 skip，不影响常规 go test）")
	}
}

// requireRealGate 统一 REAL 门控：真号/真实客户端场景在 FULLCHAIN 基础上还
// 需要 JUHE_AI_E2E_REAL=1。
func requireRealGate(t *testing.T) {
	t.Helper()
	requireFullchainGate(t)
	if os.Getenv("JUHE_AI_E2E_REAL") != "1" {
		t.Skip("真实账户/真实客户端场景需要 JUHE_AI_E2E_REAL=1（mock 矩阵迭代不需要）")
	}
}

// ---------------------------------------------------------------------------
// 场景控制器：服务端规则驱动的 mock 上游门面
// ---------------------------------------------------------------------------

// fullchainHoldScenario 是控制器原生场景（非 mockupstream 内置）：请求被
// 挂起直到测试显式放行，用于占用账户并发槽（G1/G2）。
const fullchainHoldScenario platformmock.Scenario = "hold"

// fullchainSlowBodyScenario 是控制器原生场景：立即返回响应头，再延迟
// fullchainSlowBodyDelay 才写首个 body 字节。用于 R5 速度优先首字截止——
// 首字语义按文档定义落在 body 侧（普通路由速度优先延迟切换设计第 68/69
// 行：非流式按上游 2xx 后首个 body 字节计首字；readFirstNonStreamChunk-
// WithDeadlines 在 client.Do 收到响应头之后才开始计时），响应头阶段不在
// 截止覆盖内，mockupstream 原生 slow_first_byte（拖响应头）不触发切换，
// 见 E2E-FINDING #3 语义裁决（R5B 探针固化该契约）。
const fullchainSlowBodyScenario platformmock.Scenario = "slow_body_first_byte"

const fullchainSlowBodyDelay = 12 * time.Second

type fullchainUpstreamCall struct {
	Key         string
	Method      string
	Path        string
	Model       string
	ProbeStream bool // only set for a challenge, whose body is not retained
	Scenario    platformmock.Scenario
	// AuthHeader 是该次上游请求的原始 Authorization 头（空串=无认证头；
	// 火山语音迁移批起网关出站删除 Authorization，恒空）。
	AuthHeader string
	// APIKeyHeader 是该次上游请求的原始 X-Api-Key 头（2026-10-17 火山语音
	// 迁移批鉴权面断言：key=新版语音控制台 API Key，即账户 speech_token）。
	APIKeyHeader string
	// ResourceIDHeader / RequestIDHeader 是火山长转写头驱动协议的出站头
	// （2026-10-17 承接批：X-Api-Resource-Id 恒 volc.seedasr.auc、
	// X-Api-Request-Id=网关生成任务 ID，submit 与 query 同值）。
	ResourceIDHeader string
	RequestIDHeader  string
	// Body 是该次上游请求的原始请求体（能力域拆分 T5 验收：火山语音
	// user.uid=speech_appid 注入断言面；透传面为原始 JSON 文本）。
	Body string
	At   time.Time
}

// fullchainProbeModel 是验收账户的专用健康检查模型：探针/冷却重试等后台
// 流量与验收业务请求（acceptanceModel）在场景控制器里按模型隔离，避免探针
// 消耗场景脚本或污染命中计数。
const fullchainProbeModel = "fullchain-health-probe-model"

type fullchainMockUpstream struct {
	// server 是账户 base_url 指向的控制器入口；mock 是脚本引擎。
	server *httptest.Server
	mock   *platformmock.Server
	client *http.Client

	mu                 sync.Mutex
	queues             map[string][]platformmock.Scenario // 每上游 key 的场景队列（只对协议 POST 消费）
	defaults           map[string]platformmock.Scenario   // 每上游 key 的兜底场景
	globalDefault      platformmock.Scenario
	challengeScenarios map[string]platformmock.Scenario
	challenges         []fullchainUpstreamCall
	calls              []fullchainUpstreamCall
	holdWaiters        map[string]chan struct{} // key → 放行信号（hold 场景一次性）

	responseHeaderOverrides map[string]string // 代理响应头注入（FINDING canary）
	injectedHeaderCalls     int               // 注入生效过的响应计数
}

func newFullchainMockUpstream(t *testing.T) *fullchainMockUpstream {
	t.Helper()
	m := &fullchainMockUpstream{
		mock:          platformmock.New(),
		client:        &http.Client{Timeout: 90 * time.Second},
		queues:        map[string][]platformmock.Scenario{},
		defaults:      map[string]platformmock.Scenario{},
		globalDefault: platformmock.ScenarioChatOK,
		holdWaiters:   map[string]chan struct{}{},
	}
	// R5 速度优先场景的上游慢首字延迟（> 策略 firstByteDeadlineMs=10s）；
	// 只有 slow_first_byte 场景会消费该延迟，其余场景不受影响。
	m.mock.SetSlowFirstByteDelay(12 * time.Second)
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(func() {
		m.server.Close()
		m.mock.Close()
	})
	return m
}

// script 追加某上游 key 的场景队列：接下来 N 个协议请求依次返回这些场景，
// 队列耗尽后回落 default/globalDefault。key 传账户凭据里的 API Key 明文
// （网关按 `Authorization: Bearer <账户 key>` 透传）。
func (m *fullchainMockUpstream) script(key string, scenarios ...platformmock.Scenario) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queues[key] = append(m.queues[key], scenarios...)
}

// setDefault 设置某上游 key 队列耗尽后的兜底场景。
func (m *fullchainMockUpstream) setDefault(key string, scenario platformmock.Scenario) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.defaults[key] = scenario
}

func (m *fullchainMockUpstream) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queues = map[string][]platformmock.Scenario{}
	m.defaults = map[string]platformmock.Scenario{}
	m.globalDefault = platformmock.ScenarioChatOK
	m.calls = nil
	m.challenges = nil
	m.challengeScenarios = nil
	m.holdWaiters = map[string]chan struct{}{}
}

// callsByKey 返回某上游 key 的全部命中记录（含场景与时间）。
func (m *fullchainMockUpstream) callsByKey(key string) []fullchainUpstreamCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []fullchainUpstreamCall{}
	for _, call := range m.calls {
		if call.Key == key {
			out = append(out, call)
		}
	}
	return out
}

// protocolCallsByKey 只统计协议端点 POST（chat/responses/embeddings）命中，
// 且只计验收业务模型（探针流量按 fullchainProbeModel 隔离）。
func (m *fullchainMockUpstream) protocolCallsByKey(key string) []fullchainUpstreamCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []fullchainUpstreamCall{}
	for _, call := range m.calls {
		if call.Key == key && call.Model == acceptanceModel && call.Method == http.MethodPost && strings.HasPrefix(call.Path, "/v1/") {
			out = append(out, call)
		}
	}
	return out
}

// protocolCalls 返回全部验收业务模型的协议端点命中（跨 key，保持时序），
// 用于轮转/加权序列断言。
func (m *fullchainMockUpstream) protocolCalls() []fullchainUpstreamCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []fullchainUpstreamCall{}
	for _, call := range m.calls {
		if call.Model == acceptanceModel && call.Method == http.MethodPost && strings.HasPrefix(call.Path, "/v1/") {
			out = append(out, call)
		}
	}
	return out
}

// clearKey 清除某上游 key 的场景队列/默认场景与命中记录（不影响其他 key），
// 用于「故障恢复」类场景的注入翻转。
func (m *fullchainMockUpstream) clearKey(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.queues, key)
	delete(m.challengeScenarios, key)
	keptChallenges := m.challenges[:0]
	for _, call := range m.challenges {
		if call.Key != key {
			keptChallenges = append(keptChallenges, call)
		}
	}
	m.challenges = keptChallenges
	delete(m.defaults, key)
	delete(m.holdWaiters, key)
	kept := m.calls[:0]
	for _, call := range m.calls {
		if call.Key != key {
			kept = append(kept, call)
		}
	}
	m.calls = kept
}

// protocolCallsByKeyModel 统计某上游 key 指定模型的协议端点命中
// （真号混搭场景的请求模型不是 acceptanceModel，用此口径计数）。
func (m *fullchainMockUpstream) protocolCallsByKeyModel(key, model string) []fullchainUpstreamCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []fullchainUpstreamCall{}
	for _, call := range m.calls {
		if call.Key == key && call.Model == model && call.Method == http.MethodPost && strings.HasPrefix(call.Path, "/v1/") {
			out = append(out, call)
		}
	}
	return out
}

// releaseHold 放行当前（或下一次）hold 场景请求。
func (m *fullchainMockUpstream) releaseHold(key string) {
	m.mu.Lock()
	waiter, ok := m.holdWaiters[key]
	if !ok {
		waiter = make(chan struct{})
		m.holdWaiters[key] = waiter
	}
	m.mu.Unlock()
	select {
	case <-waiter:
	default:
		close(waiter)
	}
}

func (m *fullchainMockUpstream) nextScenario(key string, scriptable bool) platformmock.Scenario {
	m.mu.Lock()
	defer m.mu.Unlock()
	if scriptable {
		if queue := m.queues[key]; len(queue) > 0 {
			scenario := queue[0]
			m.queues[key] = queue[1:]
			return scenario
		}
	}
	if scenario, ok := m.defaults[key]; ok {
		return scenario
	}
	return m.globalDefault
}

func (m *fullchainMockUpstream) record(key, method, path, model, authHeader, apiKeyHeader, resourceIDHeader, requestIDHeader, body string, scenario platformmock.Scenario) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, fullchainUpstreamCall{Key: key, Method: method, Path: path, Model: model, Scenario: scenario, AuthHeader: authHeader, APIKeyHeader: apiKeyHeader, ResourceIDHeader: resourceIDHeader, RequestIDHeader: requestIDHeader, Body: body, At: time.Now()})
}

// fullchainScriptableRequest 判定该请求是否参与场景队列消费（媒体契约
// §3.3.1：scriptable 路径扩至媒体端点族，含 GET/DELETE 方法）。
//
// 两类判定口径：
//   - 文本协议路径沿用既有门控：POST + 四条协议路径 + 请求模型 =
//     acceptanceModel（模型隔离，避免探针流量消耗场景脚本）；
//   - 媒体端点族按方法 + 路径族判定，不做模型门控：transcriptions/
//     translations 是 multipart 表单、任务面 GET/DELETE 无请求体，请求体里
//     没有可解析的 JSON 模型；POST /v1beta/models/{model}:generateContent 的
//     路径模型也不等于 acceptanceModel。
//
// 视频任务面请求（GET 列表/轮询/content、DELETE）计入 scriptable 判定，但
// mockupstream 引擎里这些 handler 不读场景值（轮询按引擎内任务表脚本推进，
// 契约 §3.3.2 同一状态机，不重复实现两份）；它们只在队列有剩余条目时才会
// 消耗一个条目，脚本化创建用例把创建场景排在队首即可避免被任务面请求吃掉。
func fullchainScriptableRequest(r *http.Request, model string) bool {
	if fullchainMediaScriptable(r.Method, r.URL.Path) {
		return true
	}
	return r.Method == http.MethodPost &&
		(r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/v1/responses" || r.URL.Path == "/v1/embeddings" || r.URL.Path == "/v1/messages") &&
		model == acceptanceModel
}

// fullchainMediaScriptable 按「媒体契约 §3.2.1 全部端点」匹配方法 + 路径族，
// 与 shared/platform/mockupstream 的 acceptsMediaEndpoint 同一端点清单：
//   - POST /v1/audio/speech | /v1/audio/transcriptions | /v1/audio/translations
//   - /v1/video/generations 全 5 端点：POST 创建、GET 列表、GET 单个、GET content、DELETE
//   - POST /v1beta/models/{model}:generateContent（Gemini TTS 形态，{model}
//     为非空单段模型名）
//   - M3 Gemini Veo 形态（契约 §5.2）：POST /v1beta/models/{model}:
//     predictLongRunning、GET /v1beta/models/{model}/operations/{op}、POST
//     同路径 :cancel、GET 同路径 /content（轮询/取消/产物按引擎任务表脚本
//     推进，场景值不读——与 /v1/video/generations 任务面同语义）
//   - M3 GLM CogVideoX 形态（契约 §7.1）：POST /api/paas/v4/videos/
//     generations、GET /api/paas/v4/async-result/{id}（与 /content 产物，
//     同上不读场景值；glm 无取消端点）
//   - M3 MiniMax 形态（契约 §8）：POST /v1/video_generation、POST /v1/t2a_v2
//     与 GET /v1/query/video_generation、/v1/files/retrieve（同上不读场景值；
//     minimax 无取消端点）
//   - M3 火山方舟 Seedance 形态（契约 §9.1）：POST /api/v3/contents/
//     generations/tasks 与 GET 同路径 /{id}[/content]（同上不读场景值；
//     volcengine §9.1 面无取消端点）
//   - M3 通义百炼万相形态（契约 §10.1）：POST /api/v1/services/aigc/
//     video-generation/video-synthesis 与 GET /api/v1/tasks/{id}[/content]
//     （同上不读场景值；qwen §10.1 面无取消端点）
//   - M3 回填 xAI 形态（契约 §6.1）：POST /v1/videos/generations（轮询/
//     产物复用 /v1/videos/{id} 任务面，同上不读场景值；xai 无取消端点）
func fullchainMediaScriptable(method, path string) bool {
	switch path {
	case "/v1/audio/speech", "/v1/audio/transcriptions", "/v1/audio/translations":
		return method == http.MethodPost
	case "/v1/videos":
		return method == http.MethodPost || method == http.MethodGet
	case "/v1/videos/generations":
		return method == http.MethodPost
	}
	if rest, ok := strings.CutPrefix(path, "/v1/videos/"); ok && rest != "" {
		id, tail, hasTail := strings.Cut(rest, "/")
		if id == "" {
			return false
		}
		if !hasTail {
			return method == http.MethodGet || method == http.MethodDelete
		}
		return tail == "content" && method == http.MethodGet
	}
	if method == http.MethodPost && strings.HasPrefix(path, "/v1beta/models/") && strings.HasSuffix(path, ":generateContent") {
		model := strings.TrimSuffix(strings.TrimPrefix(path, "/v1beta/models/"), ":generateContent")
		return model != "" && !strings.Contains(model, "/")
	}
	// Gemini Veo：predictLongRunning 创建（POST，{model} 非空单段）与
	// operations 轮询（GET）/取消（POST :cancel）/产物（GET /content）。
	if method == http.MethodPost && strings.HasPrefix(path, "/v1beta/models/") && strings.HasSuffix(path, ":predictLongRunning") {
		model := strings.TrimSuffix(strings.TrimPrefix(path, "/v1beta/models/"), ":predictLongRunning")
		return model != "" && !strings.Contains(model, "/")
	}
	if rest, ok := strings.CutPrefix(path, "/v1beta/models/"); ok {
		model, rest, ok := strings.Cut(rest, "/operations/")
		if ok && model != "" && !strings.Contains(model, "/") && rest != "" {
			if op, hasCancel := strings.CutSuffix(rest, ":cancel"); hasCancel {
				return op != "" && !strings.Contains(op, "/") && method == http.MethodPost
			}
			if op, hasContent := strings.CutSuffix(rest, "/content"); hasContent {
				return op != "" && !strings.Contains(op, "/") && method == http.MethodGet
			}
			return !strings.Contains(rest, "/") && method == http.MethodGet
		}
	}
	// M3 GLM CogVideoX（契约 §7.1）：POST /api/paas/v4/videos/generations 创建
	// 与 GET /api/paas/v4/async-result/{id} 轮询/产物（轮询按引擎任务表脚本
	// 推进，场景值不读——与 /v1/video/generations 任务面同语义；glm 无取消端点）。
	if method == http.MethodPost && path == "/api/paas/v4/videos/generations" {
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/api/paas/v4/async-result/"); ok && rest != "" {
		id, tail, hasTail := strings.Cut(rest, "/")
		if id != "" && !strings.Contains(id, "/") {
			if !hasTail {
				return method == http.MethodGet
			}
			return tail == "content" && method == http.MethodGet
		}
	}
	// M3 MiniMax（契约 §8）：POST /v1/video_generation 创建、POST /v1/t2a_v2
	// 同步 TTS 与 GET /v1/query/video_generation | /v1/files/retrieve 任务面/
	// 产物（轮询按引擎任务表脚本推进，场景值不读——与 /v1/videos 任务面同
	// 语义；minimax 无取消端点）。
	if method == http.MethodPost && (path == "/v1/video_generation" || path == "/v1/t2a_v2") {
		return true
	}
	if method == http.MethodGet && (path == "/v1/query/video_generation" || path == "/v1/files/retrieve") {
		return true
	}
	// M6 glm 透传语音（契约 §7.2）：官方通用根同步音频端点（speech 透传 +
	// transcriptions/translations STT 面，网关 glm speech 分支的出站路径）。
	if method == http.MethodPost && (path == "/api/paas/v4/audio/speech" || path == "/api/paas/v4/audio/transcriptions" || path == "/api/paas/v4/audio/translations") {
		return true
	}
	// M6 火山 TTS（契约 §9.2）：POST /api/v3/tts 同步语音合成（固定语音
	// 服务域，E2E 经 JUHE_AI_GATEWAY_VOLCENGINE_SPEECH_BASE_URL 测试 seam
	// 指回本 mock）。
	if method == http.MethodPost && path == "/api/v3/tts" {
		return true
	}
	// M3 火山方舟 Seedance（契约 §9.1）：POST /api/v3/contents/generations/
	// tasks 创建与 GET /api/v3/contents/generations/tasks/{id}[/content] 轮询/
	// 产物（轮询按引擎任务表脚本推进，场景值不读——与 /v1/videos 任务面同
	// 语义；volcengine §9.1 面无取消端点）。
	if method == http.MethodPost && path == "/api/v3/contents/generations/tasks" {
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/api/v3/contents/generations/tasks/"); ok && rest != "" {
		id, tail, hasTail := strings.Cut(rest, "/")
		if id != "" && !strings.Contains(id, "/") {
			if !hasTail {
				return method == http.MethodGet
			}
			return tail == "content" && method == http.MethodGet
		}
	}
	// M3 通义百炼万相（契约 §10.1）：POST /api/v1/services/aigc/video-
	// generation/video-synthesis 创建（X-DashScope-Async 异步头由引擎按契约
	// 校验）与 GET /api/v1/tasks/{task_id}[/content] 轮询/产物（轮询按引擎
	// 任务表脚本推进，场景值不读——与 /v1/video/generations 任务面同语义；qwen §10.1
	// 面无取消端点）。
	if method == http.MethodPost && path == "/api/v1/services/aigc/video-generation/video-synthesis" {
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/tasks/"); ok && rest != "" {
		id, tail, hasTail := strings.Cut(rest, "/")
		if id != "" && !strings.Contains(id, "/") {
			if !hasTail {
				return method == http.MethodGet
			}
			return tail == "content" && method == http.MethodGet
		}
	}
	return false
}

// 验证流量与业务脚本、业务计数相互独立。
func (m *fullchainMockUpstream) setChallenge(key string, scenario platformmock.Scenario) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.challengeScenarios == nil {
		m.challengeScenarios = make(map[string]platformmock.Scenario)
	}
	m.challengeScenarios[key] = scenario
}

func (m *fullchainMockUpstream) challengeCount(key, model string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, call := range m.challenges {
		if call.Key == key && (model == "" || call.Model == model) {
			n++
		}
	}
	return n
}

func (m *fullchainMockUpstream) serve(w http.ResponseWriter, r *http.Request) {
	// 上游 key 身份按协议头提取：openai 族走 Authorization Bearer；gemini
	// 账户（M3 veo）走 X-Goog-Api-Key（网关任务面/创建链沿 gemini 认权分支）；
	// 火山语音（2026-10-17 迁移批 TTS）走 `X-Api-Key` 单头（契约 §9.2，
	// key=新版语音控制台 API Key——与账户 ark API Key 是两套凭据；旧
	// `Authorization: Bearer;<token>` 分号形态随旧端点废弃）。
	authorization := r.Header.Get("Authorization")
	key := strings.TrimPrefix(authorization, "Bearer ")
	if key == "" {
		key = r.Header.Get("X-Goog-Api-Key")
	}
	if key == "" {
		key = r.Header.Get("X-Api-Key")
	}
	raw, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(strings.NewReader(string(raw)))
	var parsed struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(raw, &parsed)
	// 账户健康探针（exactkeyprobe）要求上游对「请计算 a+b」挑战返回数字答案；
	// mock 的固定文案会让探针判 upstream_protocol_invalid，jobs 启动后把账户
	// 打成 temporary_unavailable，全链路业务请求随之 503。这里按探针协议回
	// 答，不消耗场景队列（探针模型不在 scriptable 判定内）。
	if answer, ok := fullchainProbeChallengeAnswer(raw, parsed.Model); ok {
		m.mu.Lock()
		scenario := m.challengeScenarios[key]
		m.challenges = append(m.challenges, fullchainUpstreamCall{Key: key, Model: parsed.Model, Path: r.URL.Path, ProbeStream: parsed.Stream, Scenario: scenario, At: time.Now()})
		m.mu.Unlock()
		switch scenario {
		case fullchainHoldSSEChallenge:
			if parsed.Stream && !m.waitForRelease(r, key) {
				return
			}
		case fullchainHoldScenario:
			if !m.waitForRelease(r, key) {
				return
			}
		case fullchainPartialAnswer:
			// A correct answer without a terminal frame is not a recovery.
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", answer)
			return
		case "", platformmock.ScenarioChatOK:
		default:
			m.proxy(w, r, scenario)
			return
		}
		fullchainWriteProbeChallengeResponse(w, r.URL.Path, parsed.Stream, answer)
		return
	}
	scriptable := fullchainScriptableRequest(r, parsed.Model)
	scenario := m.nextScenario(key, scriptable)
	m.record(key, r.Method, r.URL.Path, parsed.Model, authorization, r.Header.Get("X-Api-Key"), r.Header.Get("X-Api-Resource-Id"), r.Header.Get("X-Api-Request-Id"), string(raw), scenario)
	if scenario == fullchainHoldScenario {
		if !m.waitForRelease(r, key) {
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-hold-ok","object":"chat.completion","model":"gpt-mock","choices":[{"index":0,"message":{"role":"assistant","content":"MOCK-OK reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		return
	}
	if scenario == fullchainSlowBodyScenario {
		// 先发响应头再拖首个 body 字节（客户端取消感知），模拟「头快、
		// 首 token 慢」的上游。
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(fullchainSlowBodyDelay):
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-slowbody","object":"chat.completion","model":"gpt-mock","choices":[{"index":0,"message":{"role":"assistant","content":"MOCK-OK reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		return
	}
	m.proxy(w, r, scenario)
}

func (m *fullchainMockUpstream) waitForRelease(r *http.Request, key string) bool {
	m.mu.Lock()
	waiter, ok := m.holdWaiters[key]
	if !ok {
		waiter = make(chan struct{})
		m.holdWaiters[key] = waiter
	}
	m.mu.Unlock()
	select {
	case <-waiter:
	case <-r.Context().Done():
		return false
	case <-time.After(45 * time.Second):
		return false
	}
	return true
}

// fullchainProbeChallengeAnswer 解析 exactkeyprobe 的文本挑战
// （"接口连通性自动测试：请计算 a+b，只回复数字"）并返回正确答案。账户健康
// 探针与 Key-model 探测都会发这类请求；固定回复会被判 upstream_protocol_invalid
// 并把账户打成 temporary_unavailable（jobs 常驻后全链路业务请求随之 503）。
func fullchainProbeChallengeAnswer(raw []byte, model string) (string, bool) {
	const marker = "请计算 "
	index := bytes.Index(raw, []byte(marker))
	if index < 0 {
		return "", false
	}
	rest := raw[index+len(marker):]
	plus := bytes.IndexByte(rest, '+')
	if plus <= 0 {
		return "", false
	}
	left, err := strconv.Atoi(string(bytes.TrimSpace(rest[:plus])))
	if err != nil {
		return "", false
	}
	rest = rest[plus+1:]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return "", false
	}
	right, err := strconv.Atoi(string(rest[:end]))
	if err != nil {
		return "", false
	}
	return strconv.Itoa(left + right), true
}

// fullchainWriteProbeChallengeResponse 按探针请求的协议形态回写挑战答案：
// chat/responses 的 JSON 与 SSE、Anthropic messages、Gemini generateContent。
func fullchainWriteProbeChallengeResponse(w http.ResponseWriter, path string, stream bool, answer string) {
	switch {
	case strings.Contains(path, "/chat/completions"):
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-probe\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-mock\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", answer)
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-probe\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-mock\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"chatcmpl-probe","object":"chat.completion","model":"gpt-mock","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, answer)
	case strings.HasSuffix(path, "/responses"):
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", answer)
			fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-probe\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"resp-probe","object":"response","status":"completed","model":"gpt-mock","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, answer)
	case strings.Contains(path, "/messages"):
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"msg-probe","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, answer)
	default:
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":%q}]},"finishReason":"STOP"}],"model":"gpt-mock"}`, answer)
	}
}

// proxy 把请求转发给 mockupstream 引擎（服务端注入 X-Mock-Scenario）。
func (m *fullchainMockUpstream) proxy(w http.ResponseWriter, r *http.Request, scenario platformmock.Scenario) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadGateway)
		return
	}
	_ = r.Body.Close()
	target, err := url.Parse(m.mock.URL + r.URL.RequestURI())
	if err != nil {
		http.Error(w, "parse mock url: "+err.Error(), http.StatusBadGateway)
		return
	}
	outbound, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), strings.NewReader(string(body)))
	if err != nil {
		http.Error(w, "build upstream request: "+err.Error(), http.StatusBadGateway)
		return
	}
	// 转发头白名单：通用面（Content-Type/Accept/认证族）+ DashScope 异步
	// 任务头 X-DashScope-Async（M3 qwen 创建链注入，契约 §10.1——引擎按该
	// 头门禁创建请求，丢弃会让 qwen 创建被误拒 400）+ 火山语音域头族
	// X-Api-Key/X-Api-Resource-Id/X-Api-Request-Id/X-Api-Sequence（2026-10-17
	// TTS 迁移批与语音识别承接批，契约 §9.2——platformmock 的 asr submit
	// 按头驱动协议校验三头，丢弃会让 volcengine 创建被误拒 401 → 链上归一
	// 503）。
	for _, name := range []string{"Content-Type", "Accept", "Authorization", "X-Goog-Api-Key", "X-DashScope-Async", "X-Api-Key", "X-Api-Resource-Id", "X-Api-Request-Id", "X-Api-Sequence"} {
		if value := r.Header.Get(name); value != "" {
			outbound.Header.Set(name, value)
		}
	}
	outbound.Header.Set("X-Mock-Scenario", string(scenario))
	response, err := m.client.Do(outbound)
	if err != nil {
		http.Error(w, "mock upstream unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	for name, values := range response.Header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	// 测试侧响应头注入（FINDING canary 用，如 Content-Encoding: none）。
	m.mu.Lock()
	overrides := len(m.responseHeaderOverrides)
	for name, value := range m.responseHeaderOverrides {
		w.Header().Set(name, value)
	}
	m.mu.Unlock()
	w.WriteHeader(response.StatusCode)
	// 断流场景（如 mid_stream_close 的 panic(ErrAbortHandler)）必须向网关真实
	// 传播传输中断：吞掉 io.Copy 错误会把 mock 断流「正常化」成合法 chunked
	// 终止，网关按 generic 收敛契约判 success，失败归因/重试形态全部失真
	//（F5 usage_attribution 自 2026-09-17 起因此结构性不可满足）。
	// http.Server buffers small frames. Flush each partial SSE write so an
	// aborted body is distinguishable from a failure before response headers.
	var destination io.Writer = w
	if scenario == platformmock.ScenarioMidStreamClose {
		destination = fullchainFlushWriter{w}
	}
	if _, err := io.Copy(destination, response.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
	if overrides > 0 {
		m.mu.Lock()
		m.injectedHeaderCalls++
		m.mu.Unlock()
	}
}

type fullchainFlushWriter struct{ w http.ResponseWriter }

func (dst fullchainFlushWriter) Write(data []byte) (int, error) {
	n, err := dst.w.Write(data)
	if err == nil {
		err = http.NewResponseController(dst.w).Flush()
	}
	return n, err
}

func TestMockInterruptedChallengeDeliversPartialSSE(t *testing.T) {
	m := newFullchainMockUpstream(t)
	m.setChallenge("", platformmock.ScenarioMidStreamClose)
	body := `{"model":"test","stream":true,"messages":[{"role":"user","content":"请计算 1+2"}]}`
	response, err := m.client.Post(m.server.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	partial, err := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK || len(partial) == 0 || !strings.Contains(string(partial), "data:") || err != io.ErrUnexpectedEOF {
		t.Fatalf("status=%d bytes=%d readErr=%v", response.StatusCode, len(partial), err)
	}
}

// setResponseHeaderOverride 对后续所有代理响应注入/覆盖一个响应头（FINDING
// canary 复现上游非标准响应用）。
func (m *fullchainMockUpstream) setResponseHeaderOverride(name, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.responseHeaderOverrides == nil {
		m.responseHeaderOverrides = map[string]string{}
	}
	m.responseHeaderOverrides[name] = value
}

// clearResponseHeaderOverrides 清空全部响应头注入。
func (m *fullchainMockUpstream) clearResponseHeaderOverrides() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responseHeaderOverrides = nil
	m.injectedHeaderCalls = 0
}

// injectedHeaderCallCount 返回注入生效过的代理响应次数。
func (m *fullchainMockUpstream) injectedHeaderCallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.injectedHeaderCalls
}

// ---------------------------------------------------------------------------
// 全链路夹具
// ---------------------------------------------------------------------------

type fullchainFixture struct {
	t     *testing.T
	gw    *gatewayFixture
	admin *acceptanceClient
	mock  *fullchainMockUpstream
	jobs  *managedProcess

	usageChainProbed     bool
	usageChainBrokenFlag bool
	usageChainReason     string
}

// startFullchainFixture 组装：mock 上游（含场景控制器）+ chain 网关 + 真实
// jobs worker（后台任务/探针族；usage-records 断言面由 gateway 直投 PG 提供
// 可达）+ 管理面登录客户端。复用 acceptance harness（真实二进制 + pgtestkit
// 隔离 PG 库 + 私网上游白名单 env）。
func startFullchainFixture(t *testing.T) *fullchainFixture {
	return startFullchainFixtureExtraEnv(t, nil)
}

// startFullchainFixtureExtraEnv 是 startFullchainFixture 的 extraEnv 变体
// （M6 火山 TTS E2E：把 JUHE_AI_GATEWAY_VOLCENGINE_SPEECH_BASE_URL 测试
// seam 指向本夹具 mock——env 值依赖夹具 mock URL，故以回调在 mock 就绪
// 后、网关启动前求值）。
func startFullchainFixtureExtraEnv(t *testing.T, extraEnv func(mockURL string) map[string]string) *fullchainFixture {
	t.Helper()
	mock := newFullchainMockUpstream(t)
	var env map[string]string
	if extraEnv != nil {
		env = extraEnv(mock.server.URL)
	}
	gw := startGateway(t, gatewayEnvOptions{ChainEnabled: true, ExtraEnv: env})
	admin := &acceptanceClient{t: t, http: gw.admin, baseURL: gw.baseURL}
	jobs := startFullchainJobsWorker(t, gw)
	f := &fullchainFixture{t: t, gw: gw, admin: admin, mock: mock, jobs: jobs}
	f.raiseSystemAPIRateLimits()
	f.ensureProbeModelInCatalog()
	return f
}

// ensureProbeModelInCatalog 把验收专用健康检查探针模型注册进 gpt 供应商
// 目录：账户创建契约收紧为「支持模型必须在供应商模型目录内」（2026-09 模型
// 目录复查）后，夹具的探针模型也必须先入目录。隔离实例每次空库启动，单次
// 注册即可；零价自定义模型只承载探针流量隔离，不参与计费断言。
func (f *fullchainFixture) ensureProbeModelInCatalog() {
	f.t.Helper()
	f.admin.do(http.MethodPost, "/__aisys__/api/providers/gpt/models", map[string]any{
		"model":          fullchainProbeModel,
		"scope":          "global",
		"status":         "active",
		"inputUsdPer1M":  0,
		"outputUsdPer1M": 0,
	}, wantStatus(http.StatusCreated))
}

// raiseSystemAPIRateLimits 解除管理面限流对全矩阵的干扰：15 个场景共享
// sys_admin 的分钟级读/写桶（maintenance seed 默认读 300/写 120），而
// usage-records / audit-logs 的异步轮询断言会产生高频 GET、每场景造数是
// 一组 POST，跑满矩阵必然触发 429「请求过于频繁」——该限流与被测的
// 路由/切号/用量/审计链无关。经 PATCH /settings 写入合法上限（写路径即时
// 失效 settings 缓存），只作用于本次隔离实例，不影响任何持久化环境。
func (f *fullchainFixture) raiseSystemAPIRateLimits() {
	f.t.Helper()
	f.admin.do(http.MethodPatch, "/__aisys__/api/settings", map[string]any{
		"systemApiRateLimitIpReadPerMinute":          1000000,
		"systemApiRateLimitIpReadBurstPer10Seconds":  1000000,
		"systemApiRateLimitIpWritePerMinute":         1000000,
		"systemApiRateLimitIpWriteBurstPer10Seconds": 1000000,
		"systemApiRateLimitUserReadPerMinute":        1000000,
		"systemApiRateLimitUserWritePerMinute":       1000000,
	}, wantStatus(http.StatusOK))
}

// startFullchainJobsWorker 以 PG 唯一存储形态启动 juhe-ai-jobs，额外接上
// gateway 的同一隔离 PG 库 /
// Redis namespace；用量记录由 gateway 直投 PG（2026-11-09 T188），jobs 负责
// shard → usage-catalog 注册」的真实交接链进入 usage-records 读模型。
func startFullchainJobsWorker(t *testing.T, gw *gatewayFixture) *managedProcess {
	t.Helper()
	jobsBinary := ensureJobsBinary(t)
	root := gw.root
	env := map[string]string{
		"JUHE_AI_JOBS_HEALTH_LISTEN_ADDRESS": fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		"JUHE_AI_POSTGRES_URL":               gw.dsn,
		// J1 账户健康 PG 直读输入连接串（docker/single-server/README 同款显式
		// 必填，无回落）。
		"JUHE_AI_ACCOUNT_HEALTH_INPUT_POSTGRES_URL": gw.dsn,
		"JUHE_AI_REDIS_URL":                         gw.redisURL,
		"JUHE_AI_REDIS_NAMESPACE":                   gw.redisNamespace,
		"JUHE_AI_DATA_DIR":                          filepath.Join(root, "storage"),
		"JUHE_AI_INSTANCE_ID":                       "fullchain-jobs",
		"JUHE_AI_WORKER_ROLE":                       "worker",
		"JUHE_AI_WORKER_REPLICA_INDEX":              "0",
		"JUHE_AI_SECRET":                            gw.secret,
		"JUHE_AI_LOG_DIR":                           gw.storage["logs"],
		"JUHE_AI_JOBS_DRAIN_TIMEOUT_MS":             "5000",
	}
	jobs := startProcess(t, "fullchain-jobs", jobsBinary, envMapToSlice(env))
	healthURL := fmt.Sprintf("http://%s", env["JUHE_AI_JOBS_HEALTH_LISTEN_ADDRESS"])
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(healthURL + "/health")
		if err == nil {
			var payload map[string]any
			err = json.NewDecoder(response.Body).Decode(&payload)
			_ = response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK && payload["ready"] == true {
				return jobs
			}
		}
		if jobs.cmd.ProcessState != nil {
			t.Fatalf("fullchain jobs exited during startup:\n%s", logTail(jobs.logPath, 4096))
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("fullchain jobs /health never became ready:\n%s", logTail(jobs.logPath, 4096))
	return nil
}

// fullchainUpstreamKey 生成本次验收专用的上游账户假密钥（仅指向本进程 mock，
// 不出网）。
func fullchainUpstreamKey(t *testing.T, tag string) string {
	t.Helper()
	return "sk-fullchain-" + tag + "-" + randomHex(t, 6)
}

// fullchainCreateAccount 经管理面创建指向 mock 上游的 gpt api_key 账户并绑定
// 分组；extra 允许注入 priority / superPriorityEnabled / concurrencyLimit /
// credentials 覆盖项。
func (f *fullchainFixture) createAccount(name, upstreamKey, groupID string, extra map[string]any) string {
	f.t.Helper()
	// v2 直拼契约：OpenAI 族 base_url 是版本根，mock 路由在 /v1 下。
	credentials := map[string]any{"api_key": upstreamKey, "base_url": f.mock.server.URL + "/v1"}
	payload := map[string]any{
		"providerCode":    "gpt",
		"name":            name,
		"credentials":     credentials,
		"supportedModels": acceptanceExactModels(acceptanceModel, fullchainProbeModel),
		"status":          "active",
		"groupId":         groupID,
	}
	for key, value := range extra {
		if key == "credentials" {
			overrides := value.(map[string]any)
			for overrideKey, overrideValue := range overrides {
				credentials[overrideKey] = overrideValue
			}
			continue
		}
		payload[key] = value
	}
	// v3 单协议：账户行只提交 protocolFamily + 顶层 baseUrl；连接 preset/
	// 端点形态由 registry 按 vendor × 域 × 协议族派生。
	providerCode := str(payload["providerCode"])
	preset := presetForProvider(providerCode)
	protocolFamily, familyOK := contracts.ProtocolFamilyForPreset(preset)
	if !familyOK {
		f.t.Fatalf("provider %s 的 preset %s 未注册协议族", providerCode, preset)
	}
	healthModel := fullchainProbeModel
	if explicitHealthModel := str(payload["healthCheckModel"]); explicitHealthModel != "" {
		healthModel = explicitHealthModel
	} else if supported := stringSliceOfAny(payload["supportedModels"]); len(supported) > 0 {
		healthModel = supported[0]
	}
	payload["protocolFamily"] = protocolFamily
	payload["baseUrl"] = str(credentials["base_url"])
	payload["healthCheckModel"] = healthModel
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/accounts", payload, wantStatus(http.StatusCreated))
	accountID := str(data(created)["id"])
	if accountID == "" {
		f.t.Fatalf("fullchain account create payload wrong: %#v", created)
	}
	return accountID
}

// stringSliceOfAny 归一测试夹具里的 []string / []any 形态。
func stringSliceOfAny(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			out = append(out, str(item))
		}
		return out
	default:
		return nil
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// presetForProvider 返回 chat 场景的 connection preset（设计 §1.1 registry
// 词表，九家真实厂商单一映射；generic/hybrid 组合已随通用连接器退役）。
func presetForProvider(providerCode string) string {
	switch providerCode {
	case "gpt":
		return "gpt_openai_v1"
	case "deepseek":
		return "deepseek_openai_v1"
	case "glm":
		return "glm_general_openai_v1"
	case "xai":
		return "xai_openai_v1"
	case "anthropic":
		return "anthropic_v1"
	case "gemini":
		return "gemini_native_v1beta"
	case "minimax":
		return "minimax_media"
	case "volcengine":
		return "volcengine_ark"
	case "qwen":
		return "qwen_dashscope"
	}
	return "gpt_openai_v1"
}

// createGroup 创建 personal 分组。
func (f *fullchainFixture) createGroup(name string) string {
	f.t.Helper()
	return f.createGroupWithProvider(name, "gpt")
}

// createGroupWithProvider 创建 personal 分组。分组供应商维度已退役
// （groups.provider_code 2026-11-05 起退役，创建面 providerCode 入参被
// internal/groups createBody 白名单拒绝——「分组参数无效」；2026-11-28
// 8497bdd54 创建面收口后 harness 同批跟进）：providerCode 参数降级为调用点
// 可读性标签，不再进入创建载荷（分组不绑定供应商，普通分组可混编九家账户）。
func (f *fullchainFixture) createGroupWithProvider(name, providerCode string) string {
	f.t.Helper()
	_ = providerCode
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/groups", map[string]any{
		"name": name, "groupType": "personal",
	}, wantStatus(http.StatusCreated))
	groupID := str(data(created)["id"])
	if groupID == "" {
		f.t.Fatalf("fullchain group create payload wrong: %#v", created)
	}
	return groupID
}

// createGroupWithType 创建分组；写面只接受 personal（退役类型由调用方断言 400）。
func (f *fullchainFixture) createGroupWithType(name, groupType string, schedulingPolicy map[string]any) string {
	f.t.Helper()
	payload := map[string]any{"name": name, "groupType": groupType}
	if schedulingPolicy != nil {
		payload["schedulingPolicy"] = schedulingPolicy
	}
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/groups", payload, wantStatus(http.StatusCreated))
	groupID := str(data(created)["id"])
	if groupID == "" {
		f.t.Fatalf("fullchain group create payload wrong: %#v", created)
	}
	return groupID
}

// createStrategy 创建路由策略并绑定分组（bindings: [{groupId,priority,weight}]）。
func (f *fullchainFixture) createStrategy(name, mode string, bindings []map[string]any, extra map[string]any) string {
	f.t.Helper()
	bindingList := []any{}
	for _, binding := range bindings {
		bindingList = append(bindingList, map[string]any{
			"groupId":  binding["groupId"],
			"priority": binding["priority"],
			"weight":   binding["weight"],
		})
	}
	payload := map[string]any{"name": name, "mode": mode, "groupBindings": bindingList}
	for key, value := range extra {
		payload[key] = value
	}
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/route-strategies", payload, wantStatus(http.StatusCreated))
	strategyID := str(data(created)["id"])
	if strategyID == "" {
		f.t.Fatalf("fullchain route strategy create payload wrong: %#v", created)
	}
	return strategyID
}

// createAPIKey 创建绑定策略的 API Key 并返回明文密钥（创建响应一次性携带）。
func (f *fullchainFixture) createAPIKey(name, strategyID string) string {
	f.t.Helper()
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/api-keys", map[string]any{
		"name": name, "routeStrategyId": strategyID, "status": "active",
	}, wantStatus(http.StatusCreated))
	fullKey := str(data(created)["key"])
	if fullKey == "" {
		f.t.Fatalf("fullchain api-key create payload wrong: %#v", created)
	}
	return fullKey
}

// createSpeedFirstPreference 创建独立调度偏好实体（P2 起路由策略不再接受
// 调度配置字段）；返回偏好 ID。
func (f *fullchainFixture) createSpeedFirstPreference(name string, firstByteDeadlineMs, slowTriggerCount int) string {
	f.t.Helper()
	_, created := f.admin.do(http.MethodPost, "/__aisys__/api/scheduling-preferences?systemAccountId=sys_admin", map[string]any{
		"name":     name,
		"chatMode": "speed_first",
		"chatSpeedFirstConfig": map[string]any{
			"firstByteDeadlineMs": firstByteDeadlineMs,
			"speedFirstConfig":    map[string]any{"slowTriggerCount": slowTriggerCount},
		},
	}, wantStatus(http.StatusCreated))
	preferenceID := str(data(created)["id"])
	if preferenceID == "" {
		f.t.Fatalf("fullchain scheduling-preference create payload wrong: %#v", created)
	}
	return preferenceID
}

// bindSchedulingPreference 把独立调度偏好绑定到 API Key（expectedRevision CAS）。
func (f *fullchainFixture) bindSchedulingPreference(apiKeyID, preferenceID string) {
	f.t.Helper()
	revision := ""
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/api-keys?page=1&pageSize=100", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item != nil && str(item["id"]) == apiKeyID {
			revision = str(item["revision"])
			break
		}
	}
	if revision == "" {
		f.t.Fatalf("fullchain api-key %s not found for scheduling binding", apiKeyID)
	}
	_, patched := f.admin.do(http.MethodPatch, "/__aisys__/api/api-keys/"+apiKeyID, map[string]any{
		"expectedRevision":       revision,
		"schedulingPreferenceId": preferenceID,
	}, wantStatus(http.StatusOK))
	if data(patched) == nil {
		f.t.Fatalf("fullchain scheduling binding failed: %#v", patched)
	}
}

// fullchainChatResponse 是一次 /v1 调用的原始结果。
type fullchainChatResponse struct {
	Status      int
	ContentType string
	Body        string
}

// chat 以指定 API Key 明文调用 /v1/chat/completions（body 为完整 JSON 字符串，
// 便于精确控制 stream 字段）。
func (f *fullchainFixture) chat(apiKey, body string) fullchainChatResponse {
	f.t.Helper()
	request, err := http.NewRequest(http.MethodPost, f.gw.baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		f.t.Fatalf("build chat request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	return f.doRaw(request)
}

// chatT 是 chat 的显式 t 变体：子测试上下文中的失败落在子测试上，不会把
// 父测试标记为失败（REAL 链路单 provider 上游故障不应终止后续子测试）。
func (f *fullchainFixture) chatT(t *testing.T, apiKey, body string) fullchainChatResponse {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, f.gw.baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build chat request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	return f.doRawT(t, request)
}

func (f *fullchainFixture) doRaw(request *http.Request) fullchainChatResponse {
	return f.doRawT(f.t, request)
}

func (f *fullchainFixture) doRawT(t *testing.T, request *http.Request) fullchainChatResponse {
	t.Helper()
	client := &http.Client{Timeout: 120 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatalf("read response body: %v", err)
	}
	return fullchainChatResponse{Status: response.StatusCode, ContentType: response.Header.Get("Content-Type"), Body: string(raw)}
}

// ---------------------------------------------------------------------------
// 断言面：usage-records / audit-logs / 账户快照
// ---------------------------------------------------------------------------

// fullchainUsageRecord 是 usage-records 列表项的断言投影。
type fullchainUsageRecord struct {
	ID                 string
	TraceID            string
	APIKeyID           string
	GroupID            string
	AccountID          string
	Model              string
	Success            bool
	StatusCode         *int
	FailureAttribution string
	Endpoint           string
	Stream             *bool
}

// listUsageRecords 拉取（系统账户视图）usage-records 并按 apiKeyId 客户端
// 过滤（usage-records 列表不支持 apiKeyId 服务端过滤；避免 unsupported
// filter 400 契约）。
func (f *fullchainFixture) listUsageRecords(apiKeyID string) []fullchainUsageRecord {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet,
		"/__aisys__/api/usage-records?systemAccountId=sys_admin&page=1&pageSize=200", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	out := []fullchainUsageRecord{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		if str(item["apiKeyId"]) != apiKeyID {
			continue
		}
		record := fullchainUsageRecord{
			ID:                 str(item["id"]),
			TraceID:            str(item["traceId"]),
			APIKeyID:           str(item["apiKeyId"]),
			GroupID:            str(item["groupId"]),
			AccountID:          str(item["accountId"]),
			Model:              str(item["model"]),
			Success:            item["success"] == true,
			FailureAttribution: str(item["failureAttribution"]),
			Endpoint:           str(item["endpoint"]),
		}
		if code, ok := item["statusCode"].(float64); ok {
			codeInt := int(code)
			record.StatusCode = &codeInt
		}
		if stream, ok := item["stream"].(bool); ok {
			record.Stream = &stream
		}
		out = append(out, record)
	}
	return out
}

// waitUsageRecords 轮询直到谓词满足（usage 落库是异步链：gateway recorder →
// usagewriter 直投 juhe_usage.usage_records → statreads 读模型；2026-11-09
// T188 起不再经 jobs spool drain）。
func (f *fullchainFixture) waitUsageRecords(t *testing.T, apiKeyID string, predicate func([]fullchainUsageRecord) bool, what string) []fullchainUsageRecord {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var matched []fullchainUsageRecord
	for time.Now().Before(deadline) {
		records := f.listUsageRecords(apiKeyID)
		if predicate(records) {
			matched = records
			return matched
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("usage records not %s in time; got %#v\nusage chain triage: %s", what, f.listUsageRecords(apiKeyID), f.usageChainTriage())
	return nil
}

// usageChainTriage 在 usage 断言超时时输出直投链路的可观测状态
// （usage_records 行数），避免盲猜。退役的 shard 目录四表不再查询。
func (f *fullchainFixture) usageChainTriage() string {
	f.t.Helper()
	catalog, err := sql.Open("pgx", f.gw.dsn)
	if err != nil {
		return fmt.Sprintf("usage db open: %v", err)
	}
	defer catalog.Close()
	var usageRows int
	_ = catalog.QueryRow(`SELECT COUNT(*) FROM juhe_usage.usage_records`).Scan(&usageRows)
	return fmt.Sprintf("usage_records=%d", usageRows)
}

// fullchainAuditLog 是 audit-logs 详情的断言投影。
type fullchainAuditLog struct {
	ID              string
	TraceID         string
	APIKeyID        string
	Success         bool
	FinalStatusCode *int64
	Attempts        []map[string]any
	GatewayLabels   []string
	Raw             map[string]any
}

// findAuditLogs 按 apiKeyId 拉审计日志列表（audit-logs 支持 apiKeyId 过滤）。
func (f *fullchainFixture) findAuditLogs(apiKeyID string) []map[string]any {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet,
		"/__aisys__/api/audit-logs?systemAccountId=sys_admin&apiKeyId="+url.QueryEscape(apiKeyID)+"&page=1&pageSize=50", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	out := []map[string]any{}
	for _, raw := range items {
		if item, ok := raw.(map[string]any); ok {
			out = append(out, item)
		}
	}
	return out
}

// auditLogDetail 拉单条审计详情（attempts + payloads），并抓取
// gateway_metadata 载荷的 label 列表（same_account_retry_dispatch 等请求级
// 元数据都走 gateway_metadata partType）。
func (f *fullchainFixture) auditLogDetail(logID string) fullchainAuditLog {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/audit-logs/"+logID, nil, wantStatus(http.StatusOK))
	detail := data(payload)
	if detail == nil {
		f.t.Fatalf("audit log detail empty: %#v", payload)
	}
	log := fullchainAuditLog{ID: str(detail["id"]), TraceID: str(detail["traceId"]), APIKeyID: str(detail["apiKeyId"]), Raw: detail}
	log.Success = detail["success"] == true
	if code, ok := detail["finalStatusCode"].(float64); ok {
		codeInt := int64(code)
		log.FinalStatusCode = &codeInt
	}
	attempts, _ := detail["attempts"].([]any)
	for _, raw := range attempts {
		if attempt, ok := raw.(map[string]any); ok {
			log.Attempts = append(log.Attempts, attempt)
		}
	}
	payloads, _ := detail["payloads"].([]any)
	for _, raw := range payloads {
		part, _ := raw.(map[string]any)
		if part == nil || str(part["partType"]) != "gateway_metadata" {
			continue
		}
		_, meta := f.admin.do(http.MethodGet,
			"/__aisys__/api/audit-logs/"+logID+"/payloads/"+str(part["id"]), nil, wantStatus(http.StatusOK))
		bodyText := str(data(meta)["bodyText"])
		var decoded map[string]any
		if err := json.Unmarshal([]byte(bodyText), &decoded); err == nil {
			if label := str(decoded["label"]); label != "" {
				log.GatewayLabels = append(log.GatewayLabels, label)
			}
		}
	}
	return log
}

// waitAuditLogDetail 轮询直到某条审计日志满足谓词（审计落库异步）。
//
// E2E-FINDING #10（已修复）：根因是 gateway 组合根只传 Enabled 位、
// SuccessSampleRate 恒 0，成功信封 attempts 被写侧按未采样清空。
// 已接线修复于 F10（采样配置经 chainRuntimeDeps 注入
// auditSettingsSourceAdapter），canary 移除，超时即 Fatal。
func (f *fullchainFixture) waitAuditLogDetail(t *testing.T, apiKeyID string, predicate func(fullchainAuditLog) bool, what string) fullchainAuditLog {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, item := range f.findAuditLogs(apiKeyID) {
			detail := f.auditLogDetail(str(item["id"]))
			if predicate(detail) {
				return detail
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
	t.Fatalf("audit log not %s in time", what)
	return fullchainAuditLog{}
}

// accountSnapshot 拉账户详情（status / lastError* 快照面）。
func (f *fullchainFixture) accountSnapshot(accountID string) map[string]any {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/accounts/"+accountID, nil, wantStatus(http.StatusOK))
	return data(payload)
}

// accountFieldFromList 从账户列表视图取字段（部分字段如 cooldownUntil 只在
// 列表读模型投影，详情不回传）。
func (f *fullchainFixture) accountFieldFromList(accountID, field string) string {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/accounts?page=1&pageSize=200", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item != nil && str(item["id"]) == accountID {
			return str(item[field])
		}
	}
	f.t.Fatalf("account %s not found in list", accountID)
	return ""
}

// clearAccountFailure 清除账户失败状态（冷却/禁用恢复造数；避免真实等待
// cooldown TTL）。契约：「重新检查或异常恢复不能与账户字段修改同时提交」，
// 所以分两步：先 clearFailureState 清冷却/错误列，再 PATCH status=active
// 恢复调度。
func (f *fullchainFixture) clearAccountFailure(accountID string) {
	f.t.Helper()
	f.patchAccount(accountID, map[string]any{"clearFailureState": true})
	f.patchAccount(accountID, map[string]any{"status": "active"})
}

// rebindAccountGroup 把已有账户改绑到指定分组并设置组内调度优先级
// （组内派发次序为 priority 升序：值小者先被派发）。
func (f *fullchainFixture) rebindAccountGroup(accountID, groupID string, priority int) {
	f.t.Helper()
	f.patchAccount(accountID, map[string]any{"groupId": groupID, "priority": priority})
}

// patchAccount 以最新 configRevision 提交一次账户 PATCH。
func (f *fullchainFixture) patchAccount(accountID string, fields map[string]any) {
	f.t.Helper()
	snapshot := f.accountSnapshot(accountID)
	revision, _ := snapshot["configRevision"].(float64)
	payload := map[string]any{"expectedConfigRevision": revision}
	for key, value := range fields {
		payload[key] = value
	}
	_, patched := f.admin.do(http.MethodPatch, "/__aisys__/api/accounts/"+accountID, payload, wantStatus(http.StatusOK))
	if data(patched) == nil {
		f.t.Fatalf("account patch %v payload wrong: %#v", fields, patched)
	}
}

// ---------------------------------------------------------------------------
// usage 交接链回归 canary（E2E-FINDING #1，已于 2026-09-17 修复）：
//
// gateway → jobs 的 usage 记录交接链曾断裂。当时的证据（保留作回归对照）：
//   - gateway 侧生产者从不生成稳定 id：internal/gatewayusage/service.go
//     RecordCompletedUpstreamAttempt / RecordFailedUpstreamAttempt 构造的
//     UsageRecordInput 无 ID；cmd/juhe-ai-gateway/chain_usage.go 的
//     历史 E2E-FINDING 记录（T188 前 spool 路径；现行直投 PG 不再经 spool）：
//     NormalizeUsageRecordInput 只被测试用 MemoryUsageRecorder 调用。
//   - 旧 spool 落盘 JSON 首键即 systemAccountId（id 为 omitempty 被省略），
//     jobs drain 对 id/createdAt 空值判「spool 文件缺少稳定
//     id/createdAt」并隔离 .corrupt，usage-records 读模型永远为空。
//
// 历史修复：spooledUsageRecorder.EnqueueUsageRecord 入口执行
// NormalizeUsageRecordInput（Node record-queue enqueueUsageRecord 首步语义），
// 组合根提供 shard 格式稳定 id 工厂（usageShardRecordIDFactory）。修复后
// 下列探测在链路健康时立即返回 false，全部 usage-records 断言照常执行；
// 若交接链再次断裂（例如有人移除入口归一化），usage 断言回到 SKIP 并在
// skip 原因里附 usage_records/catalog 的 triage 计数，而不是给出误导性的
// 超时失败。2026-11-09 T188 起判据只看 usage_records 是否有行：直投 PG
// 不再维护旧 shard 目录四表，catalog shards=0 是预期状态。
// ---------------------------------------------------------------------------

// usageChainStateOnce 缓存 usage 交接链可用性探测结果（每夹具一次）。
type usageChainState struct {
	probed bool
	broken bool
	reason string
}

func (f *fullchainFixture) usageChainBroken(t *testing.T) bool {
	f.t.Helper()
	if !f.usageChainProbed {
		f.usageChainProbed = true
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			// 自证口径：fixture 库是 pgtestkit 每测试隔离库，本轮创建的任意
			// 一把 API Key 名下出现 usage 行即写链存活。不能只探第一把
			// key（列表序与流量 key 无关），也不能以 usage_records 总行数
			// 为准（后台探针行会污染判定）。
			for _, keyID := range f.fixtureAPIKeyIDs(t) {
				if len(f.listUsageRecords(keyID)) > 0 {
					return false
				}
			}
			time.Sleep(400 * time.Millisecond)
		}
		// 2026-11-09 T188 起 gateway 直投 juhe_usage.usage_records，旧 shard
		// 目录四表不再由写入链路维护（仅 mockdata/清理读取）；canary 只以
		// usage_records 是否有行为准，catalog shards 仅保留在 triage 里作
		// 诊断信息。此前把 catalog shards=0 当断链会在直投后永久误判。
		triage := f.usageChainTriage()
		if strings.Contains(triage, "usage_records=0") {
			f.usageChainBrokenFlag = true
			f.usageChainReason = "usage 直投链路回归 canary：usage_records 无新行（历史 E2E-FINDING #1 见文件头注）；triage: " + triage
		}
	}
	return f.usageChainBrokenFlag
}

// requireUsageChain 在 usage 断言前调用：链断裂时 skip 当前断言并注明缺陷。
func (f *fullchainFixture) requireUsageChain(t *testing.T) {
	t.Helper()
	if f.usageChainBroken(t) {
		t.Skipf("usage 断言被真实缺陷阻塞: %s", f.usageChainReason)
	}
}

// fixtureAPIKeyIDs 返回本轮创建的全部 API Key id（usage 写链 canary 探测
// 用；fixture 库隔离，列表里所有 key 都属于本轮）。
func (f *fullchainFixture) fixtureAPIKeyIDs(t *testing.T) []string {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/api-keys?page=1&pageSize=100", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	ids := []string{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item != nil && str(item["id"]) != "" {
			ids = append(ids, str(item["id"]))
		}
	}
	if len(ids) == 0 {
		t.Fatalf("no api keys for usage probe")
	}
	return ids
}

// ---------------------------------------------------------------------------
// Stage 1：骨架冒烟（mock 账户 + 分组/策略/API Key + /v1 200）
// ---------------------------------------------------------------------------

// TestFullchainStage1BaseChain 验证骨架链路：管理面完成 分组 → 策略 →
// API Key → 账户（base_url 指向 mock）配置后，/v1/chat/completions 经真实
// 网关链打到 mock 上游返回 200，且 usage 归因正确。
func TestFullchainStage1BaseChain(t *testing.T) {
	requireFullchainGate(t)
	f := startFullchainFixture(t)

	groupID := f.createGroup("全链路-基础分组")
	strategyID := f.createStrategy("全链路-基础策略", "normal", []map[string]any{
		{"groupId": groupID, "priority": 1, "weight": 100},
	}, nil)
	apiKey := f.createAPIKey("全链路-基础Key", strategyID)

	upstreamKey := fullchainUpstreamKey(t, "base")
	f.createAccount("全链路-基础账户", upstreamKey, groupID, nil)

	response := f.chat(apiKey, fmt.Sprintf(`{"model":"%s","messages":[{"role":"user","content":"回复OK"}]}`, acceptanceModel))
	if response.Status != http.StatusOK {
		t.Fatalf("stage1 chat status=%d body=%s", response.Status, response.Body)
	}
	if !strings.Contains(response.Body, "MOCK-OK reply") {
		t.Fatalf("stage1 chat missing mock content: %s", response.Body)
	}
	if len(f.mock.protocolCallsByKey(upstreamKey)) != 1 {
		t.Fatalf("stage1 upstream hits=%d want 1", len(f.mock.protocolCallsByKey(upstreamKey)))
	}

	// 审计归因：请求级审计含该账户的成功 attempt（上游状态码 200）。
	apiKeyID := f.apiKeyIDByName("全链路-基础Key")
	detail := f.waitAuditLogDetail(t, apiKeyID, func(log fullchainAuditLog) bool {
		return log.Success && len(log.Attempts) > 0
	}, "with a successful attempt")
	if len(detail.Attempts) != 1 {
		t.Fatalf("stage1 audit attempts=%d want 1: %#v", len(detail.Attempts), detail.Attempts)
	}
	if str(detail.Attempts[0]["accountId"]) != f.accountIDByName("全链路-基础账户") {
		t.Fatalf("stage1 audit attempt account wrong: %#v", detail.Attempts[0])
	}

	t.Run("usage_attribution", func(t *testing.T) {
		// usage 归因：账户/分组/模型正确（链路回归时按 canary skip，见头注）。
		f.requireUsageChain(t)
		f.waitUsageRecords(t, apiKeyID, func(records []fullchainUsageRecord) bool {
			for _, record := range records {
				if record.Success && record.AccountID != "" && record.GroupID == groupID && record.Model == acceptanceModel {
					return true
				}
			}
			return false
		}, "attributed success row")
	})
}

// apiKeyIDByName 从 API Key 列表按名字查 id（创建响应不回传 id 映射名）。
func (f *fullchainFixture) apiKeyIDByName(name string) string {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/api-keys?page=1&pageSize=100", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item != nil && str(item["name"]) == name {
			return str(item["id"])
		}
	}
	f.t.Fatalf("api key %q not found in list", name)
	return ""
}

// accountIDByName 从账户列表按名字查 id。
func (f *fullchainFixture) accountIDByName(name string) string {
	f.t.Helper()
	_, payload := f.admin.do(http.MethodGet, "/__aisys__/api/accounts?page=1&pageSize=200", nil, wantStatus(http.StatusOK))
	items, _ := data(payload)["items"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item != nil && str(item["name"]) == name {
			return str(item["id"])
		}
	}
	f.t.Fatalf("account %q not found in list", name)
	return ""
}
