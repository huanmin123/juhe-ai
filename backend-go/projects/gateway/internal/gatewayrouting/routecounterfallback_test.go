package gatewayrouting

// Redis 驱动动态路由计数器运行性失败降级（策略路由设计 §3）单元测试：
// round_robin / weighted 多绑定在计数器运行性错误（网络/超时、EVAL 错误、
// 返回值非数值）时本次请求降级为无状态选择——rr 等概率起点、weighted 按归
// 一化权重比例选首位、剩余绑定保持各自 Redis 路径的排序规则，peek 与
// advance 同口径，降级不读写任何路由状态；配置性错误（缺 state URL、缺计
// 数器端口、缺 peek 端口、Redis 客户端构造失败）与父 ctx 取消保持原错误不
// 降级；每次降级恰好计一次有界 mode 指标。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// assertNoRouteStateWritten 验证降级路径不读写进程内路由状态：rr 游标与
// weighted 平滑状态都保持为空（策略路由设计 §3「降级不读写任何路由状态」）。
func assertNoRouteStateWritten(t *testing.T, selector *APIKeyGroupRouteSelector) {
	t.Helper()
	selector.states.mu.Lock()
	defer selector.states.mu.Unlock()
	if len(selector.states.roundRobin) != 0 || len(selector.states.weighted) != 0 {
		t.Fatalf("fallback must not write route state: roundRobin=%v weighted=%v",
			selector.states.roundRobin, selector.states.weighted)
	}
}

// fallbackSeams 是降级测试缝的句柄：记录指标缝调用的 mode 与随机缝调用次
// 数，随机缝返回可设置的固定值。生产缝在 Cleanup 复原；本文件不与
// t.Parallel 混用。
type fallbackSeams struct {
	metricModes []string
	randCalls   int
	randValue   float64
}

func installFallbackSeams(t *testing.T) *fallbackSeams {
	t.Helper()
	seams := &fallbackSeams{}
	originalMetric := routeCounterFallbackMetric
	originalRand := routeCounterFallbackRandFloat64
	routeCounterFallbackMetric = func(mode string) { seams.metricModes = append(seams.metricModes, mode) }
	routeCounterFallbackRandFloat64 = func() float64 {
		seams.randCalls++
		return seams.randValue
	}
	t.Cleanup(func() {
		routeCounterFallbackMetric = originalMetric
		routeCounterFallbackRandFloat64 = originalRand
	})
	return seams
}

func fallbackAPIKey(mode string, bindings ...GroupBindingRow) *APIKeyRow {
	return &APIKeyRow{
		ID: "fb-key", RouteStrategyID: "fb-strategy",
		RouteStrategyMode: mode, GroupBindings: bindings,
	}
}

// fallbackPeekableCounter 实现完整 peek 端口的计数器 fake：Next 与 Peek 都
// 返回同一运行性错误（scriptedRedisCounter 不实现 Peek，专用于制造 peek 端
// 口缺失的配置错误）。
type fallbackPeekableCounter struct{ err error }

func (c *fallbackPeekableCounter) NextRouteCounterIndex(context.Context, string, int64) (int64, error) {
	return 0, c.err
}

func (c *fallbackPeekableCounter) PeekRouteCounterIndex(context.Context, string, int64) (int64, error) {
	return 0, c.err
}

// TestRouteCounterFallbackRoundRobinAdvance：advance 运行性错误 → 等概率起
// 点 rotation + 一次 round-robin 指标。
func TestRouteCounterFallbackRoundRobinAdvance(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.66 // floor(0.66*3) = 1 → 起点 index 1
	counter := &scriptedRedisCounter{err: errors.New("dial tcp: connection refused")}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
		w9eBinding("b3", "grp_c", 3, w9eInt64(1)),
	)
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("runtime counter error must degrade to stateless selection, got %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"b2", "b3", "b1"}) {
		t.Fatalf("ordered = %v, want rotation from index 1 [b2 b3 b1]", bindingIDs(ordered))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateRoundRobinMode}) {
		t.Fatalf("fallback metric calls = %v, want [round-robin]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}

// TestRouteCounterFallbackWeightedAdvance：advance 运行性错误 → 首位按权重
// 比例随机，其余 weight 降序 + priority + 一次 weighted 指标。rand=0.4 时
// pick=2.4 落在 w3 的 [0,3) 区间；等概率实现会选中 w1，故该断言能区分
// 「忽略权重」。advance 余序 [w3,w2] 与 peek 余序 [w3,w1] 不同，确保两条
// 路径没有混用排序规则。
func TestRouteCounterFallbackWeightedAdvance(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.4 // pick = 0.4*6 = 2.4 → w3 覆盖 [0,3)
	counter := &scriptedRedisCounter{err: errors.New("redis eval timeout")}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeWeighted,
		w9eBinding("w3", "grp_a", 1, w9eInt64(3)),
		w9eBinding("w1", "grp_b", 2, w9eInt64(1)),
		w9eBinding("w2", "grp_c", 3, w9eInt64(2)),
	)
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("runtime counter error must degrade to stateless selection, got %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"w3", "w2", "w1"}) {
		t.Fatalf("ordered = %v, want [w3 w2 w1] (weighted random head, remainder weight-desc)", bindingIDs(ordered))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateWeightedMode}) {
		t.Fatalf("fallback metric calls = %v, want [weighted]", seams.metricModes)
	}
	// 边界：pick 恰等于累计值 3.0 时严格小于归下一桶 w1（与 Redis 路径
	// index < cursor 同语义）。
	seams.randValue = 0.5
	boundary, err := fallbackOrderWeightedBindings(apiKey.GroupBindings, false)
	if err != nil {
		t.Fatalf("boundary fallback: %v", err)
	}
	if !equalStrings(bindingIDs(boundary), []string{"w1", "w3", "w2"}) {
		t.Fatalf("boundary = %v, want [w1 w3 w2] for pick == 3.0", bindingIDs(boundary))
	}
	assertNoRouteStateWritten(t, selector)
}

// TestRouteCounterFallbackWeightedPeek：peek 运行性错误 → 首位按权重比例随
// 机，其余 priority（与 advance 的剩余排序不同口径），且不推进状态。
func TestRouteCounterFallbackWeightedPeek(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.4 // pick = 2.4 → w3
	counter := &fallbackPeekableCounter{err: errors.New("redis eval error")}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeWeighted,
		w9eBinding("w3", "grp_a", 1, w9eInt64(3)),
		w9eBinding("w1", "grp_b", 2, w9eInt64(1)),
		w9eBinding("w2", "grp_c", 3, w9eInt64(2)),
	)
	peeked, err := selector.PeekAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("runtime counter error must degrade the peek path too, got %v", err)
	}
	if !equalStrings(bindingIDs(peeked), []string{"w3", "w1", "w2"}) {
		t.Fatalf("peeked = %v, want [w3 w1 w2] (weighted random head, remainder priority)", bindingIDs(peeked))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateWeightedMode}) {
		t.Fatalf("fallback metric calls = %v, want [weighted]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}

// TestRouteCounterFallbackRoundRobinPeek：组级会话黏性命中路径的 rr peek 与
// advance 同口径降级。
func TestRouteCounterFallbackRoundRobinPeek(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.99 // floor(0.99*3) = 2 → 起点 index 2
	counter := &fallbackPeekableCounter{err: errors.New("redis read error")}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
		w9eBinding("b3", "grp_c", 3, w9eInt64(1)),
	)
	peeked, err := selector.PeekAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("runtime counter error must degrade the peek path too, got %v", err)
	}
	if !equalStrings(bindingIDs(peeked), []string{"b3", "b1", "b2"}) {
		t.Fatalf("peeked = %v, want rotation from index 2 [b3 b1 b2]", bindingIDs(peeked))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateRoundRobinMode}) {
		t.Fatalf("fallback metric calls = %v, want [round-robin]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}

// TestRouteCounterInvalidResultDegrades：非数值返回值错误是运行性失败，降级。
func TestRouteCounterInvalidResultDegrades(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.2 // floor(0.2*3) = 0 → 起点 index 0
	counter := &scriptedRedisCounter{err: &RouteStateCounterInvalidResultError{Message: ErrRedisRouteCounterInvalidResult}}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
		w9eBinding("b3", "grp_c", 3, w9eInt64(1)),
	)
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("invalid-result counter error is a runtime failure and must degrade, got %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"b1", "b2", "b3"}) {
		t.Fatalf("ordered = %v, want rotation from index 0 [b1 b2 b3]", bindingIDs(ordered))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateRoundRobinMode}) {
		t.Fatalf("fallback metric calls = %v, want [round-robin]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}

// TestRouteCounterConfigErrorsDoNotDegrade：四类配置性错误保持原错误（类型
// 与文案）、不计指标、不触碰随机缝。
func TestRouteCounterConfigErrorsDoNotDegrade(t *testing.T) {
	seams := installFallbackSeams(t)
	apiKeyRR := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	)
	apiKeyWeighted := fallbackAPIKey(RouteStrategyModeWeighted,
		w9eBinding("w1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("w2", "grp_b", 2, w9eInt64(1)),
	)
	var configErr *RouteStateConfigError

	// a. 缺 state URL（advance rr）。
	noURL := NewAPIKeyGroupRouteSelector("redis", &scriptedRedisCounter{}, "")
	_, err := noURL.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKeyRR)
	if err == nil || !errors.As(err, &configErr) || err.Error() != ErrHighPerformanceDynamicRouteRequiresStateURL {
		t.Fatalf("missing state URL err = %v, want RouteStateConfigError(%q)", err, ErrHighPerformanceDynamicRouteRequiresStateURL)
	}

	// b. 缺计数器端口（advance weighted，Redis == nil）。
	noCounter := NewAPIKeyGroupRouteSelector("redis", nil, "redis://example:6379/0")
	_, err = noCounter.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKeyWeighted)
	if err == nil || !errors.As(err, &configErr) || err.Error() != ErrHighPerformanceDynamicRouteRequiresStateURL {
		t.Fatalf("nil counter port err = %v, want RouteStateConfigError(%q)", err, ErrHighPerformanceDynamicRouteRequiresStateURL)
	}

	// c. 缺 peek 端口（实现 Next 但不实现 Peek 的计数器）。
	peekSelector := NewAPIKeyGroupRouteSelector("redis", &scriptedRedisCounter{}, "redis://example:6379/0")
	_, err = peekSelector.PeekAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKeyRR)
	if err == nil || !errors.As(err, &configErr) || err.Error() != ErrHighPerformanceDynamicRouteRequiresStateURL {
		t.Fatalf("missing peeker port err = %v, want RouteStateConfigError(%q)", err, ErrHighPerformanceDynamicRouteRequiresStateURL)
	}

	// d. Redis 客户端构造失败（URL 非法等配置问题）——真实计数器路径。
	badClient := NewAPIKeyGroupRouteSelector("redis", NewRedisRouteStateCounter("://bad-url"), "://bad-url")
	_, err = badClient.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKeyRR)
	if err == nil || !errors.As(err, &configErr) {
		t.Fatalf("client construction failure err = %v, want RouteStateConfigError", err)
	}

	// e. 计数器本身返回 RouteStateConfigError。
	configSelector := NewAPIKeyGroupRouteSelector("redis", &scriptedRedisCounter{err: &RouteStateConfigError{Message: "missing config"}}, "redis://example:6379/0")
	_, err = configSelector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKeyRR)
	if err == nil || !errors.As(err, &configErr) || err.Error() != "missing config" {
		t.Fatalf("config counter error err = %v, want the original RouteStateConfigError", err)
	}

	if len(seams.metricModes) != 0 {
		t.Fatalf("config errors must not record fallback metrics, got %v", seams.metricModes)
	}
	if seams.randCalls != 0 {
		t.Fatalf("config errors must not reach the random seam, calls = %d", seams.randCalls)
	}
}

// TestRouteCounterFallbackSkippedWhenContextCanceled：父 ctx 已取消时返回取
// 消错误，不做随机选择。
func TestRouteCounterFallbackSkippedWhenContextCanceled(t *testing.T) {
	seams := installFallbackSeams(t)
	counter := &scriptedRedisCounter{err: errors.New("redis timeout")}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(ctx, apiKey)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(seams.metricModes) != 0 {
		t.Fatalf("canceled requests must not record fallback metrics, got %v", seams.metricModes)
	}
	if seams.randCalls != 0 {
		t.Fatalf("canceled requests must not reach the random seam, calls = %d", seams.randCalls)
	}
}

// TestRouteCounterSuccessDoesNotFallback：计数器成功不降级、零指标（守护）。
func TestRouteCounterSuccessDoesNotFallback(t *testing.T) {
	seams := installFallbackSeams(t)
	counter := &scriptedRedisCounter{values: []int64{2}}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
		w9eBinding("b3", "grp_c", 3, w9eInt64(1)),
	)
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"b3", "b1", "b2"}) {
		t.Fatalf("ordered = %v, want counter rotation [b3 b1 b2]", bindingIDs(ordered))
	}
	if len(seams.metricModes) != 0 {
		t.Fatalf("successful counters must not record fallback metrics, got %v", seams.metricModes)
	}
	if seams.randCalls != 0 {
		t.Fatalf("successful counters must not reach the random seam, calls = %d", seams.randCalls)
	}
}

// TestRouteCounterFallbackRealRedisTransportFailure：真实 RedisRouteStateCounter
// 的网络运行性失败（连接建立后服务器关闭）走降级，证明 EVAL 网络错误同样
// 降级而非仅 stub 计数器。
func TestRouteCounterFallbackRealRedisTransportFailure(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.34 // floor(0.34*2) = 0 → 起点 index 0
	mr := miniredis.RunT(t)
	url := "redis://" + mr.Addr() + "/0"
	counter := NewRedisRouteStateCounter(url)
	selector := NewAPIKeyGroupRouteSelector("redis", counter, url)
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	)
	// 预热客户端（连接建立成功），随后关闭服务器制造运行性网络错误。
	if _, err := counter.NextRouteCounterIndex(context.Background(), "fallback-warm", 2); err != nil {
		t.Fatalf("warm-up = %v", err)
	}
	mr.Close()
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("transport failure must degrade to stateless selection, got %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"b1", "b2"}) {
		t.Fatalf("ordered = %v, want rotation from index 0 [b1 b2]", bindingIDs(ordered))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateRoundRobinMode}) {
		t.Fatalf("fallback metric calls = %v, want [round-robin]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}

// TestFallbackOrderWeightedBindingsInvalidWeightReturnsError：降级选择自身遇
// 权重越界属配置错误，按原错误返回，不做随机选择。
func TestFallbackOrderWeightedBindingsInvalidWeightReturnsError(t *testing.T) {
	bindings := []GroupBindingRow{
		w9eBinding("b1", "grp_a", 1, w9eInt64(101)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	}
	if _, err := fallbackOrderWeightedBindings(bindings, false); err == nil || err.Error() != "策略路由分组权重必须是 1-100 之间的整数" {
		t.Fatalf("err = %v, want the weight normalization error", err)
	}
}

// TestRouteCounterFallbackDeadlineExceeded：EVAL 超时（DeadlineExceeded）且
// 父 ctx 存活时属于运行性失败，必须降级；防止按错误类型拒绝降级的实现让最
// 常见的超时故障退回 500。
func TestRouteCounterFallbackDeadlineExceeded(t *testing.T) {
	seams := installFallbackSeams(t)
	seams.randValue = 0.9 // floor(0.9*2) = 1 → 起点 index 1
	counter := &scriptedRedisCounter{err: context.DeadlineExceeded}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	)
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("deadline exceeded with a live parent ctx must degrade, got %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"b2", "b1"}) {
		t.Fatalf("ordered = %v, want [b2 b1]", bindingIDs(ordered))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateRoundRobinMode}) {
		t.Fatalf("fallback metric calls = %v, want [round-robin]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}

// TestRouteCounterFallbackSkippedWhenParentContextTimesOut：父 ctx 自身到期
// 时返回 context 错误，不做随机选择也不记降级指标（等待方已放弃请求）。
func TestRouteCounterFallbackSkippedWhenParentContextTimesOut(t *testing.T) {
	seams := installFallbackSeams(t)
	counter := &scriptedRedisCounter{err: errors.New("redis timeout")}
	selector := NewAPIKeyGroupRouteSelector("redis", counter, "redis://example:6379/0", "route-state")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	)
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	_, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(ctx, apiKey)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if len(seams.metricModes) != 0 || seams.randCalls != 0 {
		t.Fatalf("parent-context expiry must not degrade: metrics=%v randCalls=%d", seams.metricModes, seams.randCalls)
	}
}

// routeCounterEvalStub 只实现 Eval 的最小 redis.UniversalClient 桩，用于触达
// RedisRouteStateCounter 的真实错误分类分支（超时 / 非数值返回值），避免依
// 赖真实 Redis 的网络时序。
type routeCounterEvalStub struct {
	redis.UniversalClient
	err   error
	value any
}

func (s *routeCounterEvalStub) Eval(ctx context.Context, _ string, _ []string, _ ...interface{}) *redis.Cmd {
	cmd := redis.NewCmd(ctx)
	if s.err != nil {
		cmd.SetErr(s.err)
		return cmd
	}
	cmd.SetVal(s.value)
	return cmd
}

func newStubRedisRouteStateCounter(t *testing.T, stub redis.UniversalClient) *RedisRouteStateCounter {
	t.Helper()
	counter := NewRedisRouteStateCounter("redis://stub:6379/0")
	counter.client = stub
	counter.once.Do(func() {}) // 视为已完成构造，跳过真实 rediscfg 解析
	return counter
}

// TestRedisRouteStateCounterDeadlineAndInvalidResultClassification：真实计数器
// 实现把 EVAL 超时保留为可识别错误、把非数值结果归为运行性 invalid-result；
// selector 对这两条真实分支都降级。
func TestRedisRouteStateCounterDeadlineAndInvalidResultClassification(t *testing.T) {
	timeoutCounter := newStubRedisRouteStateCounter(t, &routeCounterEvalStub{err: context.DeadlineExceeded})
	if _, err := timeoutCounter.NextRouteCounterIndex(context.Background(), "k", 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline err = %v, want context.DeadlineExceeded", err)
	}

	invalidCounter := newStubRedisRouteStateCounter(t, &routeCounterEvalStub{value: "not-a-number"})
	_, err := invalidCounter.NextRouteCounterIndex(context.Background(), "k", 2)
	var invalid *RouteStateCounterInvalidResultError
	if !errors.As(err, &invalid) || err.Error() != ErrRedisRouteCounterInvalidResult {
		t.Fatalf("invalid-result err = %v, want *RouteStateCounterInvalidResultError(%q)", err, ErrRedisRouteCounterInvalidResult)
	}

	seams := installFallbackSeams(t)
	seams.randValue = 0.9
	selector := NewAPIKeyGroupRouteSelector("redis", timeoutCounter, "redis://stub:6379/0")
	apiKey := fallbackAPIKey(RouteStrategyModeRoundRobin,
		w9eBinding("b1", "grp_a", 1, w9eInt64(1)),
		w9eBinding("b2", "grp_b", 2, w9eInt64(1)),
	)
	ordered, err := selector.OrderAPIKeyGroupBindingsForDispatchAsync(context.Background(), apiKey)
	if err != nil {
		t.Fatalf("real counter timeout must degrade through the selector, got %v", err)
	}
	if !equalStrings(bindingIDs(ordered), []string{"b2", "b1"}) {
		t.Fatalf("ordered = %v, want [b2 b1]", bindingIDs(ordered))
	}
	if !equalStrings(seams.metricModes, []string{RedisRouteStateRoundRobinMode}) {
		t.Fatalf("fallback metric calls = %v, want [round-robin]", seams.metricModes)
	}
	assertNoRouteStateWritten(t, selector)
}
