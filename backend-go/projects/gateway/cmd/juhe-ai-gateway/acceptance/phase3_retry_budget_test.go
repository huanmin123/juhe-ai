package acceptance

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	platformmock "github.com/huanminabc/juhe-ai/backend-go-platform/mockupstream"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// 阶段三对照实验 A：请求级真实上游 attempt 预算的增量成功率。
//
// 同一组场景分别在预算 1（只有首发）与默认 64 下运行，比较：
//   - 首发成功（冷启动）是否不受预算影响；
//   - 第二/第三次尝试、跨组回退、流式第二尝试是否只在多 attempt 预算下成功；
//   - 每次请求的真实出站数（本实验用确定性 400 触发 SkipAccount，避免同账户
//     瞬时失败重试，只计候选切换；真实 502 的同账户重试不在本实验结论内）。
//
// 断言证据：mock 场景控制器的协议命中（一手观测）+ /v1 客户端状态；耗时仅记录，
// 不作阈值断言。不读取生产，不使用真实供应商；PostgreSQL 由 pgtestkit 建隔离库，
// Redis 使用 dev 实例上的独立 namespace（不触碰现有业务键）。
//
// 门控：JUHE_AI_TEST_EXTERNAL=1（外部依赖授权）+ JUHE_AI_E2E_FULLCHAIN=1（验收
// 总门）+ JUHE_AI_E2E_PHASE3=1（本实验）。
func requirePhase3Gate(t *testing.T) {
	t.Helper()
	requireFullchainGate(t)
	if os.Getenv("JUHE_AI_E2E_PHASE3") != "1" {
		t.Skip("阶段三对照实验需要 JUHE_AI_E2E_PHASE3=1")
	}
}

type phase3ScenarioResult struct {
	Label    string
	Status   int
	Calls    int
	ByKey    map[string]int
	Elapsed  time.Duration
	Expected string
}

func (r phase3ScenarioResult) success() bool { return r.Status == http.StatusOK }

// startPhase3Fixture 启动最小全链路夹具：真实 gateway + mock 上游 + 管理面，
// 不启动 jobs（本实验只读上游命中与客户端状态）。attemptLimit 非空时写入
// JUHE_AI_GATEWAY_REQUEST_REAL_ATTEMPT_LIMIT。
func startPhase3Fixture(t *testing.T, attemptLimit string) *fullchainFixture {
	t.Helper()
	mock := newFullchainMockUpstream(t)
	extra := map[string]string{}
	if attemptLimit != "" {
		extra["JUHE_AI_GATEWAY_REQUEST_REAL_ATTEMPT_LIMIT"] = attemptLimit
	}
	gw := startGateway(t, gatewayEnvOptions{ChainEnabled: true, ExtraEnv: extra})
	f := &fullchainFixture{
		t:     t,
		gw:    gw,
		admin: &acceptanceClient{t: t, http: gw.admin, baseURL: gw.baseURL},
		mock:  mock,
	}
	f.raiseSystemAPIRateLimits()
	f.ensureProbeModelInCatalog()
	return f
}

// phase3RunScenarios 在给定夹具上运行五个固定场景，返回逐一结果。
func phase3RunScenarios(t *testing.T, f *fullchainFixture, tag string) []phase3ScenarioResult {
	t.Helper()
	results := []phase3ScenarioResult{}
	run := func(label, expected string, route fullchainRoute, body string) {
		started := time.Now()
		response := f.chat(route.apiKey, body)
		byKey := map[string]int{}
		total := 0
		for _, call := range f.mock.protocolCalls() {
			for _, key := range route.upstreamKeys {
				if call.Key == key {
					byKey[key]++
					total++
					break
				}
			}
		}
		results = append(results, phase3ScenarioResult{
			Label:    label,
			Status:   response.Status,
			Calls:    total,
			ByKey:    byKey,
			Elapsed:  time.Since(started),
			Expected: expected,
		})
	}

	// 1. 冷启动首发成功：fresh 实例、无热质量样本。
	first := f.newRoute(tag+"-first", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{{}}},
	}, nil, nil)
	run("cold_start_first_success", "200 / 1 call", first, chatBody(acceptanceModel, tag+"-first"))

	// 2. 同组第二账户成功：a1 恒 400（确定性 SkipAccount，不做同账户
	// 瞬时失败重试），a2 正常。
	second := f.newRoute(tag+"-second", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{defaultScenario: platformmock.ScenarioStatus400},
			{},
		}},
	}, nil, nil)
	run("second_attempt_success", "200 / 2 calls", second, chatBody(acceptanceModel, tag+"-second"))

	// 3. 同组第三账户成功：a1/a2 恒 400，a3 正常。
	third := f.newRoute(tag+"-third", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{defaultScenario: platformmock.ScenarioStatus400},
			{defaultScenario: platformmock.ScenarioStatus400},
			{},
		}},
	}, nil, nil)
	run("third_attempt_success", "200 / 3 calls", third, chatBody(acceptanceModel, tag+"-third"))

	// 4. 跨组回退成功：主组恒 400，备组正常。
	cross := f.newRoute(tag+"-cross", "failover", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{{defaultScenario: platformmock.ScenarioStatus400}}},
		{accounts: []fullchainAccountSpec{{}}},
	}, nil, nil)
	run("cross_group_success", "200 / 2 calls", cross, chatBody(acceptanceModel, tag+"-cross"))

	// 5. 流式第二尝试成功：a1 恒 400，a2 返回 SSE。
	stream := f.newRoute(tag+"-stream", "normal", []fullchainGroupSpec{
		{accounts: []fullchainAccountSpec{
			{defaultScenario: platformmock.ScenarioStatus400},
			{defaultScenario: platformmock.ScenarioChatStream},
		}},
	}, nil, nil)
	run("stream_second_attempt_success", "200 / 2 calls", stream,
		fmt.Sprintf(`{"model":"%s","stream":true,"messages":[{"role":"user","content":"%s"}]}`, acceptanceModel, tag+"-stream"))

	return results
}

func TestPhase3RetryBudgetIncrementalSuccess(t *testing.T) {
	requirePhase3Gate(t)
	pgtestkit.SkipUnlessExternalAuthorized(t)

	// 每组在临时目录和网关被回收前完成断言，失败时夹具仍能输出诊断。
	var low, high []phase3ScenarioResult
	if !t.Run("budget_1", func(t *testing.T) {
		low = phase3RunScenarios(t, startPhase3Fixture(t, "1"), "P3L")
		assertPhase3Budget(t, "1", low)
	}) {
		return
	}
	if !t.Run("budget_64", func(t *testing.T) {
		high = phase3RunScenarios(t, startPhase3Fixture(t, "64"), "P3H")
		assertPhase3Budget(t, "64", high)
	}) {
		return
	}
	// -run 单独指定一个子测试时，只验证该组。
	if low == nil || high == nil {
		return
	}
	lowSucceeded := make(map[string]bool, len(low))
	for _, result := range low {
		lowSucceeded[result.Label] = result.success()
	}
	additional := 0
	for _, result := range high {
		if result.success() && !lowSucceeded[result.Label] {
			additional++
		}
	}
	t.Logf("phase3 retry budget: additional scenarios rescued by budget>1 = %d/%d; total sends low=%d high=%d",
		additional, len(high)-1, sumCalls(low), sumCalls(high))
}

func assertPhase3Budget(t *testing.T, limit string, results []phase3ScenarioResult) {
	t.Helper()
	wantCalls := map[string]int{
		"cold_start_first_success":      1,
		"second_attempt_success":        2,
		"third_attempt_success":         3,
		"cross_group_success":           2,
		"stream_second_attempt_success": 2,
	}
	for _, result := range results {
		t.Logf("budget=%s %-30s status=%d calls=%d byKey=%v elapsed=%s (want %s)",
			limit, result.Label, result.Status, result.Calls, result.ByKey, result.Elapsed.Round(time.Millisecond), result.Expected)
	}
	// 任一断言中止子测试前，保留本组已采集的所有场景明细。
	for _, result := range results {
		calls, ok := wantCalls[result.Label]
		if !ok {
			t.Fatalf("预算 %s 场景重复或未知 %q", limit, result.Label)
		}
		delete(wantCalls, result.Label)
		wantSuccess := limit == "64" || result.Label == "cold_start_first_success"
		if limit == "1" {
			calls = 1
		}
		if result.success() != wantSuccess || result.Calls != calls {
			t.Fatalf("预算 %s 场景 %s 状态码 %d、出站 %d 次，预期成功=%t、出站 %d 次",
				limit, result.Label, result.Status, result.Calls, wantSuccess, calls)
		}
	}
	if len(wantCalls) != 0 {
		t.Fatalf("预算 %s 缺失场景 %v", limit, wantCalls)
	}
}

func sumCalls(results []phase3ScenarioResult) int {
	total := 0
	for _, result := range results {
		total += result.Calls
	}
	return total
}
