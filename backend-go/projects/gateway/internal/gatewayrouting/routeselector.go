package gatewayrouting

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"math/rand"
	"sort"
	"sync"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

const (
	// apiKeyGroupRouteStateMaxEntries mirrors
	// apiKeyGroupRouteStateMaxEntries: the in-process route state maps are
	// trimmed to this many keys (oldest insertion first).
	apiKeyGroupRouteStateMaxEntries = 10000
)

// routeStateRegistry owns the process-local round-robin / weighted route
// state (Node module-level roundRobinStates / weightedRouteStates Maps).
// Insertion-order trimming mirrors Map iteration order; re-setting an
// existing key keeps its original position, exactly like Map#set.
// roundRobinSeen / weightedSeen mirror the membership of the matching keys
// slice so appendKeyOnce is O(1) instead of a linear scan; both are only
// touched under mu and kept in sync by appendKeyOnce / trimLocked.
type routeStateRegistry struct {
	mu             sync.Mutex
	roundRobin     map[string]int
	roundRobinKeys []string
	roundRobinSeen map[string]struct{}
	weighted       map[string]map[string]int64
	weightedKeys   []string
	weightedSeen   map[string]struct{}
}

func newRouteStateRegistry() *routeStateRegistry {
	return &routeStateRegistry{
		roundRobin:     make(map[string]int),
		roundRobinSeen: make(map[string]struct{}),
		weighted:       make(map[string]map[string]int64),
		weightedSeen:   make(map[string]struct{}),
	}
}

func (r *routeStateRegistry) nextRoundRobinIndex(key string, bindingCount int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.roundRobin[key]
	index := state % bindingCount
	r.roundRobin[key] = (index + 1) % bindingCount
	r.appendKeyOnce(r.roundRobinSeen, &r.roundRobinKeys, key)
	r.trimLocked()
	return index
}

// peekRoundRobinIndex mirrors nextRoundRobinIndex without advancing the
// cursor: 组级会话亲和（策略路由分组会话亲和设计 §4）的黏住命中不得消费
// 轮转状态，这里只读当前 index。
func (r *routeStateRegistry) peekRoundRobinIndex(key string, bindingCount int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.roundRobin[key] % bindingCount
}

// peekWeightedOrder mirrors orderWeightedBindings 的选择判定但不落任何状态：
// 只在锁内读当前 debt 计算本请求的 smooth-weighted 选中项，不记账、不清
// 理、不写回。sticky 命中路径用它生成剩余序列（§4 关键点 3）；剩余绑定按
// 优先序稳定排列（同为同请求内回退序，确定性优先，不镜像 advance 路径的
// debt 排序以避免读后语义混淆）。
func (r *routeStateRegistry) peekWeightedOrder(key string, bindings []GroupBindingRow) []GroupBindingRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.weighted[key]
	weights := make([]int64, len(bindings))
	var totalWeight int64
	for i, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return bindings
		}
		weights[i] = weight
		totalWeight += weight
	}
	selected := bindings[0]
	selectedCurrentWeight := int64(0)
	selectedSet := false
	for i, binding := range bindings {
		current := state[binding.ID] + weights[i]
		if !selectedSet || current > selectedCurrentWeight ||
			(current == selectedCurrentWeight && compareBindingOrderByPriority(binding, selected) < 0) {
			selected = binding
			selectedCurrentWeight = current
			selectedSet = true
		}
	}
	if !selectedSet {
		return bindings
	}
	ordered := make([]GroupBindingRow, 0, len(bindings))
	for _, binding := range bindings {
		if binding.ID == selected.ID {
			continue
		}
		ordered = append(ordered, binding)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return compareBindingOrderByPriority(ordered[i], ordered[j]) < 0
	})
	return append([]GroupBindingRow{selected}, ordered...)
}

func (r *routeStateRegistry) weightedStateStore(key string, state map[string]int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.weighted[key] = state
	r.appendKeyOnce(r.weightedSeen, &r.weightedKeys, key)
	r.trimLocked()
}

func (r *routeStateRegistry) appendKeyOnce(seen map[string]struct{}, keys *[]string, key string) {
	if _, ok := seen[key]; ok {
		return
	}
	seen[key] = struct{}{}
	*keys = append(*keys, key)
}

func (r *routeStateRegistry) trimLocked() {
	for len(r.roundRobin) > apiKeyGroupRouteStateMaxEntries {
		oldest := r.roundRobinKeys[0]
		r.roundRobinKeys = r.roundRobinKeys[1:]
		delete(r.roundRobin, oldest)
		delete(r.roundRobinSeen, oldest)
	}
	for len(r.weighted) > apiKeyGroupRouteStateMaxEntries {
		oldest := r.weightedKeys[0]
		r.weightedKeys = r.weightedKeys[1:]
		delete(r.weighted, oldest)
		delete(r.weightedSeen, oldest)
	}
}

// redisRouteStateTtlMs and redisRouteStateOperationTimeoutMs mirror the Node
// constants; the counter contract lives on RedisRouteCounter.
const (
	RedisRouteStateTtlMs              = int64(30 * 24 * 60 * 60 * 1000)
	RedisRouteStateOperationTimeoutMs = 3000
	RedisRouteStateRoundRobinMode     = "round-robin"
	RedisRouteStateWeightedMode       = "weighted"
	// ErrHighPerformanceDynamicRouteRequiresStateURL mirrors the Node error
	// thrown when the redis driver is selected without JUHE_AI_REDIS_URL.
	ErrHighPerformanceDynamicRouteRequiresStateURL = "高性能模式动态路由需要 JUHE_AI_REDIS_URL"
	// ErrRedisRouteCounterInvalidResult mirrors the Node error for a
	// non-numeric counter result.
	ErrRedisRouteCounterInvalidResult = "Redis 动态路由计数器返回值无效"
	// ErrSyncRouteStateForbidden mirrors the Node error thrown when the sync
	// dispatch ordering is used for dynamic modes under the redis driver.
	ErrSyncRouteStateForbidden = "高性能模式动态路由禁止使用本机同步状态，请调用 orderGatewayApiKeyGroupBindingsForDispatchAsync"
)

// RedisRouteCounter is the port toward the Redis dynamic route counter (Node
// nextRedisRouteCounterIndex). modulo <= 0 short-circuits to 0 before the
// counter is contacted.
type RedisRouteCounter interface {
	NextRouteCounterIndex(ctx context.Context, key string, modulo int64) (int64, error)
}

// RedisRouteCounterPeeker 是组级会话黏性 peek 路径的可选端口扩展（策略路由
// 分组会话亲和设计 §4 关键点 3）：选择器在 Redis 驱动下通过类型断言获取纯
// 读能力，未实现的计数器保持既有行为。
type RedisRouteCounterPeeker interface {
	PeekRouteCounterIndex(ctx context.Context, key string, modulo int64) (int64, error)
}

// APIKeyGroupRouteSelector mirrors routing/api-key-group-route-selector
// .service.ts: dispatch-order resolution for an API key's group bindings
// under the normal/round-robin/weighted strategy modes.
type APIKeyGroupRouteSelector struct {
	// RuntimeStateDriver mirrors runtimeConfig.runtimeStateDriver:
	// anything other than "redis" keeps state process-locally.
	RuntimeStateDriver string
	// Redis drives the shared counter when RuntimeStateDriver is "redis".
	Redis RedisRouteCounter
	// RedisStateURL mirrors runtimeConfig.redis.stateUrl; an empty value with
	// the redis driver reproduces the Node missing-URL error.
	RedisStateURL string
	// RedisNamespace is the domain-qualified key namespace.
	RedisNamespace string

	states *routeStateRegistry
}

// NewAPIKeyGroupRouteSelector builds a selector with fresh process-local
// route state (Node module-level state singleton).
func NewAPIKeyGroupRouteSelector(runtimeStateDriver string, redisCounter RedisRouteCounter, redisStateURL string, namespaces ...string) *APIKeyGroupRouteSelector {
	return &APIKeyGroupRouteSelector{
		RuntimeStateDriver: runtimeStateDriver,
		Redis:              redisCounter,
		RedisStateURL:      redisStateURL,
		RedisNamespace:     firstString(namespaces),
		states:             newRouteStateRegistry(),
	}
}

// runtimeStateDriverRedis mirrors the Node "redis" literal.
const runtimeStateDriverRedis = "redis"

// GroupStickyApplicable 报告组级会话黏性是否适用于该模式与绑定数
// （策略路由分组会话亲和设计 §6：round_robin / weighted / failover 且活跃
// 绑定 ≥ 2；normal / 单绑定零额外路径）。
func GroupStickyApplicable(mode string, activeBindingCount int) bool {
	if activeBindingCount < 2 {
		return false
	}
	switch mode {
	case RouteStrategyModeRoundRobin, RouteStrategyModeWeighted, RouteStrategyModeFailover:
		return true
	}
	return false
}

// ReorderBindingsForStickyGroup 把黏住分组挪到派发序首位、其余保持既有顺序
// （纯函数，策略路由分组会话亲和设计 §4）；绑定组不在列表中时原样返回
// （视同未命中）。
func ReorderBindingsForStickyGroup(ordered []GroupBindingRow, stickyGroupID string) []GroupBindingRow {
	if stickyGroupID == "" || len(ordered) <= 1 {
		return ordered
	}
	stickyIndex := -1
	for i, binding := range ordered {
		if binding.GroupID == stickyGroupID {
			stickyIndex = i
			break
		}
	}
	if stickyIndex <= 0 {
		return ordered
	}
	result := make([]GroupBindingRow, 0, len(ordered))
	result = append(result, ordered[stickyIndex])
	result = append(result, ordered[:stickyIndex]...)
	result = append(result, ordered[stickyIndex+1:]...)
	return result
}

// PeekAPIKeyGroupBindingsForDispatchAsync mirrors
// OrderAPIKeyGroupBindingsForDispatchAsync 的纯读变体：生成当前模式派发序但
// 不推进任何轮转/加权状态（Redis counter 零调用、本地 debt 零写入，
// §11 状态阻断项）。仅动态模式需要 peek；其余模式返回优先序。
func (s *APIKeyGroupRouteSelector) PeekAPIKeyGroupBindingsForDispatchAsync(ctx context.Context, apiKey *APIKeyRow) ([]GroupBindingRow, error) {
	bindings, err := normalizeGatewayAPIKeyGroupBindings(apiKey.GroupBindings)
	if err != nil {
		return nil, err
	}
	if len(bindings) <= 1 {
		return bindings, nil
	}
	if apiKey.RouteStrategyMode == RouteStrategyModeRoundRobin {
		if s.RuntimeStateDriver == runtimeStateDriverRedis {
			index, err := s.peekRedisRouteCounterIndex(ctx, redisRouteStateKeyNS(s.RedisNamespace, apiKey, RedisRouteStateRoundRobinMode), int64(len(bindings)))
			if err != nil {
				// 运行性失败降级（策略路由设计 §3）：peek 与 advance 同口径，
				// 本次请求改用无状态选择；配置性错误保持原错误上抛。
				if allowed, fallbackErr := s.counterFallbackAllowed(ctx, err); !allowed {
					return nil, fallbackErr
				}
				s.recordRouteCounterFallback(RedisRouteStateRoundRobinMode, err)
				return fallbackRotateBindings(bindings), nil
			}
			return rotateBindings(bindings, int(index)), nil
		}
		return rotateBindings(bindings, s.states.peekRoundRobinIndex(apiKeyRouteStateKey(apiKey), len(bindings))), nil
	}
	if apiKey.RouteStrategyMode == RouteStrategyModeWeighted {
		if s.RuntimeStateDriver == runtimeStateDriverRedis {
			return s.peekWeightedBindingsWithRedisCounter(ctx, apiKey, bindings)
		}
		return s.states.peekWeightedOrder(apiKeyRouteStateKey(apiKey), bindings), nil
	}
	return bindings, nil
}

// peekWeightedBindingsWithRedisCounter 与 orderWeightedBindingsWithRedisCounter
// 同一累计权重选择，但 GET 当前 counter 而不 INCR（零状态推进）。与 memory
// peek 同一取舍：剩余序列按纯优先序排列（advance 路径为 weight-desc+priority），
// 只影响黏住组失败后的同请求后备组顺序，不影响黏住命中与状态语义。
func (s *APIKeyGroupRouteSelector) peekWeightedBindingsWithRedisCounter(ctx context.Context, apiKey *APIKeyRow, bindings []GroupBindingRow) ([]GroupBindingRow, error) {
	var totalWeight int64
	for _, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		totalWeight += weight
	}
	selectedWeightIndex, err := s.peekRedisRouteCounterIndex(ctx, redisRouteStateKeyNS(s.RedisNamespace, apiKey, RedisRouteStateWeightedMode), totalWeight)
	if err != nil {
		// 权重归一化错误已在上面的循环先返回，到这里只剩计数器错误：运行性
		// 失败降级（策略路由设计 §3），配置性错误保持原错误上抛。
		if allowed, fallbackErr := s.counterFallbackAllowed(ctx, err); !allowed {
			return nil, fallbackErr
		}
		s.recordRouteCounterFallback(RedisRouteStateWeightedMode, err)
		return fallbackOrderWeightedBindings(bindings, true)
	}
	selected := bindings[0]
	var cursor int64
	for _, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		cursor += weight
		if selectedWeightIndex < cursor {
			selected = binding
			break
		}
	}
	ordered := make([]GroupBindingRow, 0, len(bindings))
	for _, binding := range bindings {
		if binding.ID == selected.ID {
			continue
		}
		ordered = append(ordered, binding)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return compareBindingOrderByPriority(ordered[i], ordered[j]) < 0
	})
	return append([]GroupBindingRow{selected}, ordered...), nil
}

// OrderAPIKeyGroupBindingsForDispatch mirrors
// orderGatewayApiKeyGroupBindingsForDispatch: the synchronous ordering path.
func (s *APIKeyGroupRouteSelector) OrderAPIKeyGroupBindingsForDispatch(apiKey *APIKeyRow) ([]GroupBindingRow, error) {
	bindings, err := normalizeGatewayAPIKeyGroupBindings(apiKey.GroupBindings)
	if err != nil {
		return nil, err
	}
	if len(bindings) <= 1 {
		return bindings, nil
	}
	if err := assertSyncRouteStateAllowed(s.RuntimeStateDriver, apiKey.RouteStrategyMode); err != nil {
		return nil, err
	}
	if apiKey.RouteStrategyMode == RouteStrategyModeRoundRobin {
		return rotateBindings(bindings, s.states.nextRoundRobinIndex(apiKeyRouteStateKey(apiKey), len(bindings))), nil
	}
	if apiKey.RouteStrategyMode == RouteStrategyModeWeighted {
		return s.orderWeightedBindings(apiKeyRouteStateKey(apiKey), bindings)
	}
	return bindings, nil
}

// OrderAPIKeyGroupBindingsForDispatchAsync mirrors
// orderGatewayApiKeyGroupBindingsForDispatchAsync: under the redis driver
// the dynamic modes share their counter through Redis.
func (s *APIKeyGroupRouteSelector) OrderAPIKeyGroupBindingsForDispatchAsync(ctx context.Context, apiKey *APIKeyRow) ([]GroupBindingRow, error) {
	bindings, err := normalizeGatewayAPIKeyGroupBindings(apiKey.GroupBindings)
	if err != nil {
		return nil, err
	}
	if len(bindings) <= 1 {
		return bindings, nil
	}
	if s.RuntimeStateDriver != runtimeStateDriverRedis {
		return s.OrderAPIKeyGroupBindingsForDispatch(apiKey)
	}
	if apiKey.RouteStrategyMode == RouteStrategyModeRoundRobin {
		index, err := s.nextRedisRouteCounterIndex(ctx, redisRouteStateKeyNS(s.RedisNamespace, apiKey, RedisRouteStateRoundRobinMode), int64(len(bindings)))
		if err != nil {
			// 运行性失败降级（策略路由设计 §3）：本次请求改用无状态等概率
			// 起点轮转；配置性错误保持原错误上抛（链面仍 500）。
			if allowed, fallbackErr := s.counterFallbackAllowed(ctx, err); !allowed {
				return nil, fallbackErr
			}
			s.recordRouteCounterFallback(RedisRouteStateRoundRobinMode, err)
			return fallbackRotateBindings(bindings), nil
		}
		return rotateBindings(bindings, int(index)), nil
	}
	if apiKey.RouteStrategyMode == RouteStrategyModeWeighted {
		return s.orderWeightedBindingsWithRedisCounter(ctx, apiKey, bindings)
	}
	return bindings, nil
}

// apiKeyRouteStateKey mirrors apiKeyRouteStateKey: the strategy id wins over
// the key id so strategies share rotation state across key restarts.
func apiKeyRouteStateKey(apiKey *APIKeyRow) string {
	if apiKey.RouteStrategyID != "" {
		return apiKey.RouteStrategyID
	}
	return apiKey.ID
}

// normalizeGatewayAPIKeyGroupBindings mirrors
// normalizeGatewayAPIKeyGroupBindings: active bindings with enabled groups,
// normalized weights, sorted by priority then group id.
func normalizeGatewayAPIKeyGroupBindings(bindings []GroupBindingRow) ([]GroupBindingRow, error) {
	normalized := make([]GroupBindingRow, 0, len(bindings))
	for _, binding := range bindings {
		if binding.Status != RowStatusActive || binding.GroupEnabled == 0 {
			continue
		}
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		weightCopy := weight
		binding.Weight = &weightCopy
		normalized = append(normalized, binding)
	}
	sort.SliceStable(normalized, func(i, j int) bool {
		return compareBindingOrderByPriority(normalized[i], normalized[j]) < 0
	})
	return normalized, nil
}

// orderWeightedBindings mirrors orderWeightedBindings: smooth weighted
// selection where each binding accrues its weight and the selected one pays
// the total weight back; the remainder is emitted by current-weight debt.
// Weights are normalized up front (a pure function of binding.Weight), so the
// first failure surfaces at the same binding as the original two-pass loop
// and the route state stays untouched on error; applyWeightedOrder then
// updates the stored per-key state in place under the registry lock instead
// of copying the whole map out and replacing it.
func (s *APIKeyGroupRouteSelector) orderWeightedBindings(key string, bindings []GroupBindingRow) ([]GroupBindingRow, error) {
	weights := make([]int64, len(bindings))
	var totalWeight int64
	for i, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		weights[i] = weight
		totalWeight += weight
	}
	return s.states.applyWeightedOrder(key, bindings, weights, totalWeight), nil
}

// applyWeightedOrder performs the stateful half of orderWeightedBindings
// while holding the registry lock: the stored per-key state map is cleaned,
// accrued and debited in place, then the remainder is sorted by the
// post-update current weights. Holding the lock across the sort keeps every
// reader of the smooth-weighted current weights on a consistent view — the
// stored map is never observed mid-update. The lock is the registry's single
// mutex and no other lock or callback is taken inside, so no new lock order
// is introduced.
func (r *routeStateRegistry) applyWeightedOrder(key string, bindings []GroupBindingRow, weights []int64, totalWeight int64) []GroupBindingRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.weighted[key]
	if state == nil {
		state = make(map[string]int64)
	}
	cleanupWeightedState(state, bindings)
	selected := bindings[0]
	selectedCurrentWeight := int64(0)
	selectedSet := false
	for i, binding := range bindings {
		current := state[binding.ID] + weights[i]
		state[binding.ID] = current
		if !selectedSet || current > selectedCurrentWeight ||
			(current == selectedCurrentWeight && compareBindingOrderByPriority(binding, selected) < 0) {
			selected = binding
			selectedCurrentWeight = current
			selectedSet = true
		}
	}
	if selectedSet {
		state[selected.ID] = state[selected.ID] - totalWeight
	}
	r.weighted[key] = state
	r.appendKeyOnce(r.weightedSeen, &r.weightedKeys, key)
	r.trimLocked()
	selectedIndex := -1
	for i, binding := range bindings {
		if binding.ID == selected.ID && selectedSet {
			selectedIndex = i
			break
		}
	}
	orderedByWeightDebt := make([]GroupBindingRow, 0, len(bindings))
	for _, binding := range bindings {
		if selectedSet && binding.ID == selected.ID {
			continue
		}
		orderedByWeightDebt = append(orderedByWeightDebt, binding)
	}
	sort.SliceStable(orderedByWeightDebt, func(i, j int) bool {
		left := orderedByWeightDebt[i]
		right := orderedByWeightDebt[j]
		currentDelta := state[right.ID] - state[left.ID]
		if currentDelta != 0 {
			return currentDelta > 0
		}
		leftWeight, err := NormalizeAPIKeyGroupBindingWeight(left.Weight)
		if err != nil {
			return false
		}
		rightWeight, err := NormalizeAPIKeyGroupBindingWeight(right.Weight)
		if err != nil {
			return false
		}
		if rightWeight != leftWeight {
			return leftWeight > rightWeight
		}
		return compareBindingOrderByPriority(left, right) < 0
	})
	if selectedIndex < 0 {
		return bindings
	}
	result := make([]GroupBindingRow, 0, len(bindings))
	result = append(result, bindings[selectedIndex])
	result = append(result, orderedByWeightDebt...)
	return result
}

// orderWeightedBindingsWithRedisCounter mirrors
// orderWeightedBindingsWithRedisCounter: a single shared counter cursor picks
// the selected binding by cumulative weight; the remainder sorts by weight
// descending then binding order.
func (s *APIKeyGroupRouteSelector) orderWeightedBindingsWithRedisCounter(ctx context.Context, apiKey *APIKeyRow, bindings []GroupBindingRow) ([]GroupBindingRow, error) {
	var totalWeight int64
	for _, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		totalWeight += weight
	}
	selectedWeightIndex, err := s.nextRedisRouteCounterIndex(ctx, redisRouteStateKeyNS(s.RedisNamespace, apiKey, RedisRouteStateWeightedMode), totalWeight)
	if err != nil {
		// 权重归一化错误已在上面的循环先返回，到这里只剩计数器错误：运行性
		// 失败降级（策略路由设计 §3），首位按权重比例随机，其余保持 advance
		// 路径的 weight 降序 + priority；配置性错误保持原错误上抛。
		if allowed, fallbackErr := s.counterFallbackAllowed(ctx, err); !allowed {
			return nil, fallbackErr
		}
		s.recordRouteCounterFallback(RedisRouteStateWeightedMode, err)
		return fallbackOrderWeightedBindings(bindings, false)
	}
	selected := bindings[0]
	var cursor int64
	for _, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		cursor += weight
		if selectedWeightIndex < cursor {
			selected = binding
			break
		}
	}
	ordered := make([]GroupBindingRow, 0, len(bindings))
	for _, binding := range bindings {
		if binding.ID == selected.ID {
			continue
		}
		ordered = append(ordered, binding)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		left := ordered[i]
		right := ordered[j]
		leftWeight, err := NormalizeAPIKeyGroupBindingWeight(left.Weight)
		if err != nil {
			return false
		}
		rightWeight, err := NormalizeAPIKeyGroupBindingWeight(right.Weight)
		if err != nil {
			return false
		}
		if rightWeight != leftWeight {
			return leftWeight > rightWeight
		}
		return compareBindingOrderByPriority(left, right) < 0
	})
	result := make([]GroupBindingRow, 0, len(bindings))
	result = append(result, selected)
	result = append(result, ordered...)
	return result, nil
}

// cleanupWeightedState mirrors cleanupWeightedState: drop weights for
// bindings that are no longer active.
func cleanupWeightedState(state map[string]int64, bindings []GroupBindingRow) {
	active := make(map[string]struct{}, len(bindings))
	for _, binding := range bindings {
		active[binding.ID] = struct{}{}
	}
	for id := range state {
		if _, ok := active[id]; !ok {
			delete(state, id)
		}
	}
}

// rotateBindings mirrors rotateBindings.
func rotateBindings(bindings []GroupBindingRow, startIndex int) []GroupBindingRow {
	normalizedStart := startIndex
	if normalizedStart < 0 {
		normalizedStart = 0
	}
	if normalizedStart > len(bindings)-1 {
		normalizedStart = len(bindings) - 1
	}
	result := make([]GroupBindingRow, 0, len(bindings))
	result = append(result, bindings[normalizedStart:]...)
	result = append(result, bindings[:normalizedStart]...)
	return result
}

// nextRedisRouteCounterIndex mirrors nextRedisRouteCounterIndex: modulo <= 0
// short-circuits, a missing state URL fails with the original Chinese message
// and counter errors propagate unchanged. 配置性错误以 RouteStateConfigError
// 暴露（策略路由设计 §3：不降级），调用方据此与运行性失败区分。
func (s *APIKeyGroupRouteSelector) nextRedisRouteCounterIndex(ctx context.Context, key string, modulo int64) (int64, error) {
	if modulo <= 0 {
		return 0, nil
	}
	if s.RedisStateURL == "" {
		return 0, &RouteStateConfigError{Message: ErrHighPerformanceDynamicRouteRequiresStateURL}
	}
	if s.Redis == nil {
		return 0, &RouteStateConfigError{Message: ErrHighPerformanceDynamicRouteRequiresStateURL}
	}
	index, err := s.Redis.NextRouteCounterIndex(ctx, key, modulo)
	if err != nil {
		return 0, err
	}
	// Node clamps with Math.max(0, Math.trunc(index)).
	if index < 0 {
		return 0, nil
	}
	return index, nil
}

// peekRedisRouteCounterIndex 是 nextRedisRouteCounterIndex 的纯读变体：
// GET 当前 counter（不 INCR、不刷 TTL），组级会话黏性的 peek 路径专用
// （§11 状态阻断项：sticky hit 的 Redis counter 调用次数为 0 是指推进类
// 调用；peek GET 不推进）。缺失键取 0。
func (s *APIKeyGroupRouteSelector) peekRedisRouteCounterIndex(ctx context.Context, key string, modulo int64) (int64, error) {
	if modulo <= 0 {
		return 0, nil
	}
	if s.Redis == nil {
		return 0, &RouteStateConfigError{Message: ErrHighPerformanceDynamicRouteRequiresStateURL}
	}
	peeks, ok := s.Redis.(RedisRouteCounterPeeker)
	if !ok {
		return 0, &RouteStateConfigError{Message: ErrHighPerformanceDynamicRouteRequiresStateURL}
	}
	index, err := peeks.PeekRouteCounterIndex(ctx, key, modulo)
	if err != nil {
		return 0, err
	}
	if index < 0 {
		return 0, nil
	}
	return index, nil
}

// RouteStateCounterInvalidResultError marks the runtime (non-configuration)
// failure of the Redis route counter returning a non-numeric result; the
// selector degrades such failures to stateless selection (策略路由设计 §3).
// 历史命名 RouteStateURLError 已随配置性错误拆分为 RouteStateConfigError 而
// 退役：本类型只表示"EVAL 返回了无法解释的值"。
type RouteStateCounterInvalidResultError struct{ Message string }

func (e *RouteStateCounterInvalidResultError) Error() string { return e.Message }

// RouteStateConfigError marks the configuration-level failures of the Redis
// route counter path（策略路由设计 §3：配置性错误不降级）——missing state
// URL、缺失的计数器端口、缺失的只读 peek 端口和 Redis 客户端构造失败（URL
// 非法等）。这类错误必须修配置，不允许被随机选择掩盖：原样上抛（链面仍
// 500）。Message 保留原始文案；cause 经 Unwrap 暴露底层错误。
type RouteStateConfigError struct {
	Message string
	cause   error
}

func (e *RouteStateConfigError) Error() string { return e.Message }

func (e *RouteStateConfigError) Unwrap() error { return e.cause }

// 测试缝（生产默认值；测试替换后 defer 复原，不与 t.Parallel 混用）：
// routeCounterFallbackRandFloat64 固定降级选择的随机输入，
// routeCounterFallbackMetric 记录指标接线调用。
var (
	routeCounterFallbackRandFloat64 = rand.Float64
	routeCounterFallbackMetric      = gatewayusage.RecordGatewayRouteCounterFallbackMetric
)

// counterFallbackAllowed 在计数器错误上裁决是否允许本次请求降级为无状态
// 选择（策略路由设计 §3）：配置性错误不降级（返回原错误）；父 ctx 已取消
// 时返回 ctx.Err()（不做随机选择）；其余视为运行性失败，允许降级。
func (s *APIKeyGroupRouteSelector) counterFallbackAllowed(ctx context.Context, err error) (bool, error) {
	var configErr *RouteStateConfigError
	if errors.As(err, &configErr) {
		return false, err
	}
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	return true, nil
}

// recordRouteCounterFallback 为一次降级留下可观测痕迹（每种降级各一次，
// 不按绑定数累计）：结构化 warn 事件 + 有界 mode 标签指标。
func (s *APIKeyGroupRouteSelector) recordRouteCounterFallback(mode string, err error) {
	slog.Warn("redis dynamic route counter failed; degraded to stateless selection for this request",
		"event", "redis_route_counter_fallback",
		"mode", mode,
		"error", err.Error())
	routeCounterFallbackMetric(mode)
}

// fallbackRotateBindings 是 round_robin 的无状态降级选择：在活跃绑定上
// 等概率选一个起点后 rotateBindings 生成顺序，不读写任何路由状态。
func fallbackRotateBindings(bindings []GroupBindingRow) []GroupBindingRow {
	if len(bindings) == 0 {
		return bindings
	}
	start := int(routeCounterFallbackRandFloat64() * float64(len(bindings)))
	if start < 0 {
		start = 0
	}
	if start > len(bindings)-1 {
		start = len(bindings) - 1
	}
	return rotateBindings(bindings, start)
}

// fallbackOrderWeightedBindings 是 weighted 的无状态降级选择：按归一化权重
// 比例随机选一个绑定放首位；peek=true 时其余按 peek 路径的 priority 排序，
// 其余情况按 advance 路径的 weight 降序 + priority 排序（与各自 Redis 路径
// 的剩余序列规则一致）。权重归一化失败属配置错误，按原错误返回，不降级。
func fallbackOrderWeightedBindings(bindings []GroupBindingRow, peek bool) ([]GroupBindingRow, error) {
	weights := make([]int64, len(bindings))
	var totalWeight int64
	for i, binding := range bindings {
		weight, err := NormalizeAPIKeyGroupBindingWeight(binding.Weight)
		if err != nil {
			return nil, err
		}
		weights[i] = weight
		totalWeight += weight
	}
	selected := bindings[len(bindings)-1]
	if totalWeight > 0 {
		pick := routeCounterFallbackRandFloat64() * float64(totalWeight)
		var cursor float64
		for i := range bindings {
			cursor += float64(weights[i])
			if pick < cursor {
				selected = bindings[i]
				break
			}
		}
	}
	ordered := make([]GroupBindingRow, 0, len(bindings))
	for _, binding := range bindings {
		if binding.ID == selected.ID {
			continue
		}
		ordered = append(ordered, binding)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if peek {
			return compareBindingOrderByPriority(ordered[i], ordered[j]) < 0
		}
		leftWeight, err := NormalizeAPIKeyGroupBindingWeight(ordered[i].Weight)
		if err != nil {
			return false
		}
		rightWeight, err := NormalizeAPIKeyGroupBindingWeight(ordered[j].Weight)
		if err != nil {
			return false
		}
		if leftWeight != rightWeight {
			return leftWeight > rightWeight
		}
		return compareBindingOrderByPriority(ordered[i], ordered[j]) < 0
	})
	result := make([]GroupBindingRow, 0, len(bindings))
	result = append(result, selected)
	result = append(result, ordered...)
	return result, nil
}

// redisRouteStateKey mirrors redisRouteStateKey:
// juhe-ai:route-state:api-key-group:<mode>:<base64url(stateKey)>.
func firstString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func redisRouteStateKeyNS(namespace string, apiKey *APIKeyRow, mode string) string {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(apiKeyRouteStateKey(apiKey)))
	return rediscfg.NamespacedKey("juhe-ai:route-state:api-key-group:"+mode+":"+encoded, namespace)
}

// assertSyncRouteStateAllowed mirrors assertSyncRouteStateAllowed: the
// redis driver forbids process-local dynamic route state.
func assertSyncRouteStateAllowed(runtimeStateDriver, mode string) error {
	if runtimeStateDriver != runtimeStateDriverRedis {
		return nil
	}
	if mode != RouteStrategyModeRoundRobin && mode != RouteStrategyModeWeighted {
		return nil
	}
	return &SyncRouteStateError{Message: ErrSyncRouteStateForbidden}
}

// SyncRouteStateError marks the Node plain-Error thrown for sync dynamic
// route state under the redis driver.
type SyncRouteStateError struct{ Message string }

func (e *SyncRouteStateError) Error() string { return e.Message }
