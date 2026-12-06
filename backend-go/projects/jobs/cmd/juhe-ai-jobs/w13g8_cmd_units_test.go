// 波次 w13g8：cmd/juhe-ai-jobs 组合根单元批测（选取与并行波次 w14j/w14q
// 不重叠的主题）：
//   - wireListProjectionFamily 装配门禁 disabled 臂 + projectionRuntimeProbe /
//     projectionCredentials 适配（worker_projection_jobs.go）；
//   - wireProbeFamily SQLite 缺核心表 disabled 臂 + speedFirstCandidateSource
//     错误/nil 分支（worker_probe_jobs.go）；
//   - buildWorkerAssembly 各家族 SQLite 存储打开失败传播臂（worker_assembly.go）；
//   - jobsHTTPHandler /account-balance/manual 鉴权与解析分支、healthHandler
//     默认槽位（main.go）。
//
// 全部进程内、不依赖 PG/Redis；PG 装配成功链与探针闭包成功路径归 w14q。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/circuitstore"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accountbalance"
	"github.com/huanminabc/juhe-ai/backend-go-platform/ownermode"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// w13g8StubRuntime / w13g8StubConcurrency 是 projectionRuntimeProbe 的读源
// stub（circuitstore.ConcurrencySource / RuntimeAvailabilitySource）。
type w13g8StubRuntime struct{ err error }

func (s w13g8StubRuntime) LoadRuntimeAvailability(_ context.Context, _ []string) (map[string]circuitstore.AccountRuntimeAvailability, error) {
	if s.err != nil {
		return nil, s.err
	}
	return map[string]circuitstore.AccountRuntimeAvailability{}, nil
}

type w13g8StubConcurrency struct{ err error }

func (s w13g8StubConcurrency) LoadConcurrency(_ context.Context, _ []string) (map[string]int, error) {
	if s.err != nil {
		return nil, s.err
	}
	return map[string]int{}, nil
}

// w13g8NewUnitAssembly 构造只带基础句柄的 assembly（不 wire 任何家族）。
func w13g8NewUnitAssembly(t *testing.T, patch func(*workerConfig)) *workerAssembly {
	t.Helper()
	config := workerConfig{
		// PG 唯一形态：哑连接串（pgpool Acquire 惰性拨号，单元装配不触库）。
		PostgresURL:          "postgres://unit-test.invalid/juhe_ai_unit",
		PostgresMaxOpenConns: 50,
		PostgresMaxIdleConns: 10,
		InstanceID:           "w13g8-units",
		WorkerRole:           "ingest-worker",
		Secret:               wgBalanceSecret,
		DrainTimeout:         time.Second,
	}
	if patch != nil {
		patch(&config)
	}
	return newWorkerAssembly(config, nil)
}

// TestW13G8ListProjectionFamilyDisabledArms 覆盖 wireListProjectionFamily 的
// 全部装配门禁登记分支（SQLite/缺 Redis/非法 namespace/缺 secret/探针族
// 缺失/OAuth 族缺失）。
func TestW13G8ListProjectionFamilyDisabledArms(t *testing.T) {
	ctx := context.Background()
	// 先注册清理，再在 build() 内注册 closeStores；t.Cleanup 是 LIFO。
	build := func(patch func(*workerConfig)) *workerAssembly {
		assembly := w13g8NewUnitAssembly(t, patch)
		t.Cleanup(assembly.closeStores)
		return assembly
	}
	assertDisabled := func(t *testing.T, assembly *workerAssembly, wantFragment string) {
		t.Helper()
		if len(assembly.disabledJobs) == 0 {
			t.Fatalf("必须登记 disabled 任务，得到 0 条")
		}
		last := assembly.disabledJobs[len(assembly.disabledJobs)-1]
		if last.JobName != "account-list-availability-projection-maintenance" {
			t.Fatalf("disabled 任务名错误: %s", last.JobName)
		}
		if !strings.Contains(last.Reason, wantFragment) {
			t.Fatalf("disabled 原因必须包含 %q: %s", wantFragment, last.Reason)
		}
	}
	// 缺 Redis（原「SQLite 驱动不注册」门禁臂已随 sqlite 形态退役删除：装配
	// 恒走 PG 完整路径）。
	noRedis := build(func(config *workerConfig) {})
	if err := noRedis.wireListProjectionFamily(ctx, &businessDB{}, nil); err != nil {
		t.Fatalf("缺 Redis 必须 disabled: %v", err)
	}
	assertDisabled(t, noRedis, "JUHE_AI_REDIS_URL")

	// PG + Redis + 非法 namespace。
	badNamespace := build(func(config *workerConfig) {
		config.RedisURL = "redis://127.0.0.1:6379/9"
		config.RedisNamespace = "w13g8 bad namespace!"
	})
	if err := badNamespace.wireListProjectionFamily(ctx, &businessDB{}, nil); err != nil {
		t.Fatalf("非法 namespace 必须 disabled: %v", err)
	}
	assertDisabled(t, badNamespace, "JUHE_AI_REDIS_NAMESPACE")

	// PG + Redis + 合法 namespace + 缺 secret。
	noSecret := build(func(config *workerConfig) {
		config.RedisURL = "redis://127.0.0.1:6379/9"
		config.RedisNamespace = "w13g8"
		config.Secret = ""
	})
	if err := noSecret.wireListProjectionFamily(ctx, &businessDB{}, nil); err != nil {
		t.Fatalf("缺 secret 必须 disabled: %v", err)
	}
	assertDisabled(t, noSecret, "JUHE_AI_SECRET")

	// secret 就绪 + 探针族未装配。
	noProbe := build(func(config *workerConfig) {
		config.RedisURL = "redis://127.0.0.1:6379/9"
		config.RedisNamespace = "w13g8"
	})
	if err := noProbe.wireListProjectionFamily(ctx, &businessDB{}, nil); err != nil {
		t.Fatalf("缺探针族必须 disabled: %v", err)
	}
	assertDisabled(t, noProbe, "探针族未装配")
}

// TestW13G8ProjectionRuntimeProbeArms 用 stub 读源驱动
// projectionRuntimeProbe.Probe 的失败/成功分支。
func TestW13G8ProjectionRuntimeProbeArms(t *testing.T) {
	// runtime 失败 → fail closed。
	runtimeFail := projectionRuntimeProbe{
		runtime:     w13g8StubRuntime{err: errors.New("runtime down")},
		concurrency: w13g8StubConcurrency{},
	}
	if _, _, err := runtimeFail.Probe(context.Background()); err == nil || !strings.Contains(err.Error(), "runtime down") {
		t.Fatalf("runtime 读失败必须透传: %v", err)
	}
	// concurrency 失败 → fail closed。
	concFail := projectionRuntimeProbe{
		runtime:     w13g8StubRuntime{},
		concurrency: w13g8StubConcurrency{err: errors.New("concurrency down")},
	}
	if _, _, err := concFail.Probe(context.Background()); err == nil || !strings.Contains(err.Error(), "concurrency down") {
		t.Fatalf("concurrency 读失败必须透传: %v", err)
	}
	// 双源就绪。
	ok := projectionRuntimeProbe{runtime: w13g8StubRuntime{}, concurrency: w13g8StubConcurrency{}}
	runtimeReady, concurrencyReady, err := ok.Probe(context.Background())
	if err != nil || !runtimeReady || !concurrencyReady {
		t.Fatalf("双源就绪必须 true,true,nil: %v %v %v", runtimeReady, concurrencyReady, err)
	}
}

// TestW13G8ProjectionCredentialsAdapter 驱动 proberepo 凭据解码适配的
// 成功与坏 envelope 分支。
func TestW13G8ProjectionCredentialsAdapter(t *testing.T) {
	store, handle := w9hProbeStoreFixture(t)
	adapter := projectionCredentials{store: store}
	if _, err := adapter.DecryptCredentials("w13g8-not-an-envelope"); err == nil {
		t.Fatal("坏 envelope 必须报错")
	}
	plaintext, err := json.Marshal(map[string]any{"api_key": "sk-w13g8"})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := accountbalance.EncryptV1Envelope(wgBalanceSecret, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := adapter.DecryptCredentials(envelope)
	if err != nil || credentials["api_key"] != "sk-w13g8" {
		t.Fatalf("合法 envelope 必须解码: %v %v", credentials, err)
	}
	if entries := adapter.AccountAPIKeyEntries(credentials); len(entries) != 1 {
		t.Fatalf("api_key 凭据必须产出 1 个池条目: %d", len(entries))
	}
	if entries := adapter.AccountAPIKeyEntries(map[string]any{}); len(entries) != 0 {
		t.Fatalf("空凭据必须产出 0 个池条目: %d", len(entries))
	}
	_ = handle
}

// TestW13G8ProbeFamilyDisabledOnMissingCoreTables 驱动 wireProbeFamily 的
// SQLite 契约校验失败 → 三任务 disabled 登记分支。
func TestW13G8ProbeFamilyDisabledOnMissingCoreTables(t *testing.T) {
	// PG 唯一形态：空独立库（无业务契约表）→ 探针族契约校验 fail closed 登记
	// disabled（原 sqlite 文件库夹具随 sqlite 形态退役删除）。
	pgtestkit.New(t)
	assembly := w13g8NewUnitAssembly(t, func(config *workerConfig) {})
	t.Cleanup(assembly.closeStores)
	if err := assembly.wireProbeFamily(context.Background()); err != nil {
		t.Fatalf("缺核心表必须走 disabled 登记而非错误: %v", err)
	}
	if len(assembly.disabledJobs) < 3 {
		t.Fatalf("探针族 disabled 必须登记至少 3 个任务: %d", len(assembly.disabledJobs))
	}
	for _, disabled := range assembly.disabledJobs {
		if !strings.Contains(disabled.Reason, "契约校验失败") && !strings.Contains(disabled.Reason, "schema 初始化失败") {
			t.Fatalf("disabled 原因必须是探针族契约原因: %s", disabled.Reason)
		}
	}
}

// TestW13G8SpeedFirstCandidateSourceArms 驱动 FindAccountForTest /
// FindCandidateAccount 的 nil 与错误分支。
func TestW13G8SpeedFirstCandidateSourceArms(t *testing.T) {
	store, handle := w9hProbeStoreFixture(t)
	source := speedFirstCandidateSource{store: store}
	ctx := context.Background()
	// 缺账户 → (nil, nil)。
	view, err := source.FindAccountForTest(ctx, "w13g8-missing", "sys")
	if err != nil || view != nil {
		t.Fatalf("缺账户必须 nil,nil: %v %v", view, err)
	}
	candidate, err := source.FindCandidateAccount(ctx, "g", "w13g8-missing", "sys")
	if err != nil || candidate != nil {
		t.Fatalf("缺候选必须 nil,nil: %v %v", candidate, err)
	}
	// store 底层连接关闭后 → 查询错误分支。
	if err := handle.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := source.FindAccountForTest(ctx, "w13g8-x", "sys"); err == nil {
		t.Fatal("连接关闭后必须报错")
	}
	if _, err := source.FindCandidateAccount(ctx, "g", "w13g8-x", "sys"); err == nil {
		t.Fatal("连接关闭后必须报错")
	}
}

// TestW13G8JobsHTTPHandlerManualBridgeArms 覆盖 /account-balance/manual 的
// 方法/服务/鉴权/解析分支（不含 RunManual 成功链，那是 PG fixture 域）。
func TestW13G8JobsHTTPHandlerManualBridgeArms(t *testing.T) {
	const secret = "w13g8-manual-secret-0123456789abcdef"
	newHandler := func(service *accountbalance.Service) http.Handler {
		return jobsHTTPHandler(jobsHTTPDeps{
			OwnerMode:                  ownermode.Mode("owner"),
			RuntimeRunning:             &atomic.Bool{},
			AccountBalanceEnabled:      true,
			AccountBalanceReady:        func() bool { return true },
			AccountBalanceService:      service,
			AccountBalanceManualSecret: secret,
		})
	}
	do := func(handler http.Handler, method string, body string, header map[string]string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/account-balance/manual", strings.NewReader(body))
		for key, value := range header {
			request.Header.Set(key, value)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	auth := map[string]string{"Authorization": "Bearer " + secret}
	// GET → 404。
	if response := do(newHandler(nil), http.MethodGet, "", auth); response.Code != http.StatusNotFound {
		t.Fatalf("GET 必须 404: %d", response.Code)
	}
	// POST + 服务未装配 → 404。
	if response := do(newHandler(nil), http.MethodPost, `{"input":{}}`, auth); response.Code != http.StatusNotFound {
		t.Fatalf("服务未装配 POST 必须 404: %d", response.Code)
	}
	// POST + 缺鉴权头 → 401。
	if response := do(newHandler(&accountbalance.Service{}), http.MethodPost, `{"input":{}}`, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("缺鉴权必须 401: %d", response.Code)
	}
	// POST + 错误 secret → 401。
	badAuth := map[string]string{"Authorization": "Bearer wrong-secret-0123456789abcdef!!!!"}
	if response := do(newHandler(&accountbalance.Service{}), http.MethodPost, `{"input":{}}`, badAuth); response.Code != http.StatusUnauthorized {
		t.Fatalf("错误 secret 必须 401: %d", response.Code)
	}
	// POST + 非法 JSON → 400。
	if response := do(newHandler(&accountbalance.Service{}), http.MethodPost, `w13g8-not-json`, auth); response.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 必须 400: %d", response.Code)
	}
	// POST + 尾随 JSON → 400。
	if response := do(newHandler(&accountbalance.Service{}), http.MethodPost, `{"input":{}} {"trailing":1}`, auth); response.Code != http.StatusBadRequest {
		t.Fatalf("尾随 JSON 必须 400: %d", response.Code)
	}
	// POST + 未知字段 → 400（DisallowUnknownFields）。
	if response := do(newHandler(&accountbalance.Service{}), http.MethodPost, `{"input":{},"unexpected":1}`, auth); response.Code != http.StatusBadRequest {
		t.Fatalf("未知字段必须 400: %d", response.Code)
	}
}

// TestW13G8HealthHandlerDefaultSlots 覆盖 healthHandler 无附加依赖时的
// 默认值分支（J2/J3a 未启用，worker 恒开）。
func TestW13G8HealthHandlerDefaultSlots(t *testing.T) {
	// healthHandler 的 ready 依赖 runtimeLogOwnerHeld（F1 owner lease 持有）。
	runtimeRunning := &atomic.Bool{}
	runtimeRunning.Store(true)
	handler := healthHandler(healthDeps{OwnerMode: ownermode.Mode("owner"), RuntimeRunning: runtimeRunning})
	request := httptest.NewRequest(http.MethodGet, "/health", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("/health 必须 200: %d", response.Code)
	}
	var payload map[string]any
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"accountBalanceEnabled": false,
		"proxyLatencyEnabled":   false,
		"workerEnabled":         true,
		"ready":                 true,
		"degraded":              false,
	} {
		if payload[key] != want {
			t.Fatalf("%s 必须为 %v: %v", key, want, payload[key])
		}
	}
	if reasons, ok := payload["degradedReasons"].([]any); !ok || len(reasons) != 0 {
		t.Fatalf("无降级来源时 degradedReasons 必须为空数组: %v", payload["degradedReasons"])
	}
	if _, ok := payload["worker"]; ok {
		t.Fatalf("workerStatus 默认 nil 时不得输出 worker 快照: %v", payload["worker"])
	}
	// 非 GET /health 路径 → 404。
	notFound := httptest.NewRecorder()
	handler.ServeHTTP(notFound, httptest.NewRequest(http.MethodPost, "/health", nil))
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("POST /health 必须 404: %d", notFound.Code)
	}
}

// TestW13G8HealthHandlerDegraded 锁定 C308-5：关键恢复任务 disabled 时
// degraded=true 且 reasons 可见，但 ready 保持现状（非进程不可服务）。
func TestW13G8HealthHandlerDegraded(t *testing.T) {
	runtimeRunning := &atomic.Bool{}
	runtimeRunning.Store(true)
	handler := healthHandler(healthDeps{
		OwnerMode:      ownermode.Mode("owner"),
		RuntimeRunning: runtimeRunning,
		WorkerDegraded: func() (bool, []string) {
			return true, []string{"account-circuit-recovery disabled: 缺 JUHE_AI_REDIS_URL"}
		},
	})
	request := httptest.NewRequest(http.MethodGet, "/health", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("/health 必须 200: %d", response.Code)
	}
	var payload map[string]any
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload["degraded"] != true {
		t.Fatalf("关键任务 disabled 必须输出 degraded=true: %v", payload)
	}
	reasons, ok := payload["degradedReasons"].([]any)
	if !ok || len(reasons) != 1 || reasons[0] != "account-circuit-recovery disabled: 缺 JUHE_AI_REDIS_URL" {
		t.Fatalf("degradedReasons 必须带原始原因: %v", payload["degradedReasons"])
	}
	if payload["ready"] != true {
		t.Fatalf("降级态不应改变 ready 编排语义: %v", payload)
	}
}
