package gatewayruntimecache

import (
	"context"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
)

// ---------------------------------------------------------------------------
// active response inspection policies cache (Node
// listCachedActiveResponseInspectionPoliciesAsync /
// listCachedActiveResponseInspectionPoliciesForAccountsAsync)
// ---------------------------------------------------------------------------

// ListCachedActiveResponseInspectionPoliciesAsync mirrors the async read with
// the retain TTL (2 min, T91-4) and the 60 s revalidate window; stale entries
// serve as last-good while the background refresh runs.
func (s *Service) ListCachedActiveResponseInspectionPoliciesAsync(ctx context.Context, protocolCode string) ([]ResponseInspectionPolicySummary, error) {
	s.syncInvalidationsBestEffort(ctx)
	cacheKey := responseInspectionPolicyCacheKey(protocolCode)
	if s.sharedInspection == nil {
		if cached, ok := s.inspectCache.get(cacheKey); ok {
			if !isEntryFresh(cached.revalidateAtMs, s.nowMs()) {
				s.refreshActiveResponseInspectionPoliciesInBackground(protocolCode, cacheKey)
			}
			return CloneResponseInspectionPolicies(cached.policies), nil
		}
		return s.loadActiveResponseInspectionPoliciesAndPopulateCache(ctx, protocolCode, cacheKey)
	}

	shared, ok, err := s.getSharedInspection(ctx, cacheKey)
	if err != nil {
		s.logSharedFailure("gateway_response_inspection_policy_shared_cache_read_failed", err)
	}
	if ok {
		s.inspectCache.set(cacheKey, cloneResponseInspectionPolicyCacheEntry(shared), responseInspectionPolicyRetainTTL)
		if !isEntryFresh(shared.revalidateAtMs, s.nowMs()) {
			s.refreshActiveResponseInspectionPoliciesInBackground(protocolCode, cacheKey)
		}
		return CloneResponseInspectionPolicies(shared.policies), nil
	}
	return s.loadActiveResponseInspectionPoliciesAndPopulateCache(ctx, protocolCode, cacheKey)
}

// ListCachedActiveResponseInspectionPoliciesForAccountsAsync 每个协议只读一次缓存。
func (s *Service) ListCachedActiveResponseInspectionPoliciesForAccountsAsync(ctx context.Context, accounts []OpenAIAccountSecret) ([]ResponseInspectionPolicySummary, error) {
	return collectInspectionPolicies(ctx, accounts, s.ListCachedActiveResponseInspectionPoliciesAsync)
}

// 按账户首次出现顺序读取协议，策略按 ID 合并并保持首次插入顺序。
func collectInspectionPolicies(ctx context.Context, accounts []OpenAIAccountSecret, load func(context.Context, string) ([]ResponseInspectionPolicySummary, error)) ([]ResponseInspectionPolicySummary, error) {
	seen := map[string]bool{}
	indices := map[string]int{}
	out := []ResponseInspectionPolicySummary{}
	for i := range accounts {
		protocolCode := trimSpace(accounts[i].ProtocolCode)
		if protocolCode == "" || seen[protocolCode] {
			continue
		}
		seen[protocolCode] = true
		policies, err := load(ctx, protocolCode)
		if err != nil {
			return nil, err
		}
		for _, policy := range policies {
			if idx, exists := indices[policy.ID]; exists {
				out[idx] = policy
			} else {
				indices[policy.ID] = len(out)
				out = append(out, policy)
			}
		}
	}
	return out, nil
}

// responseInspectionPolicyCacheEntryNow mirrors responseInspectionPolicyCacheEntry.
func responseInspectionPolicyCacheEntryNow(policies []ResponseInspectionPolicySummary, now int64, revalidateAtMs int64) responseInspectionPolicyCacheEntry {
	return responseInspectionPolicyCacheEntry{
		policies:       CloneResponseInspectionPolicies(policies),
		revalidateAtMs: revalidateAtMs,
	}
}

func cloneResponseInspectionPolicyCacheEntry(entry responseInspectionPolicyCacheEntry) responseInspectionPolicyCacheEntry {
	return responseInspectionPolicyCacheEntry{
		policies:       CloneResponseInspectionPolicies(entry.policies),
		revalidateAtMs: entry.revalidateAtMs,
	}
}

// sharedResponseInspectionPolicyEntry is the shared-cache JSON shape.
type sharedResponseInspectionPolicyEntry struct {
	Policies       []ResponseInspectionPolicySummary `json:"policies"`
	RevalidateAtMs int64                             `json:"revalidateAtMs"`
}

func (e sharedResponseInspectionPolicyEntry) toEntry() responseInspectionPolicyCacheEntry {
	return responseInspectionPolicyCacheEntry{
		policies:       CloneResponseInspectionPolicies(e.Policies),
		revalidateAtMs: e.RevalidateAtMs,
	}
}

func (e responseInspectionPolicyCacheEntry) toShared() sharedResponseInspectionPolicyEntry {
	return sharedResponseInspectionPolicyEntry{
		Policies:       CloneResponseInspectionPolicies(e.policies),
		RevalidateAtMs: e.revalidateAtMs,
	}
}

func (s *Service) getSharedInspection(ctx context.Context, cacheKey string) (responseInspectionPolicyCacheEntry, bool, error) {
	var decoded sharedResponseInspectionPolicyEntry
	ok, err := s.sharedInspection.Get(ctx, cacheKey, &decoded)
	if err != nil || !ok {
		return responseInspectionPolicyCacheEntry{}, false, err
	}
	return decoded.toEntry(), true, nil
}

// loadActiveResponseInspectionPoliciesAndPopulateCache mirrors the Node loader
// with the runtime generation guard.
func (s *Service) loadActiveResponseInspectionPoliciesAndPopulateCache(ctx context.Context, protocolCode, cacheKey string) ([]ResponseInspectionPolicySummary, error) {
	generation := s.currentRuntimeGeneration()
	value, err := s.models.ListActiveResponseInspectionPolicies(ctx, protocolCode)
	if err != nil {
		return nil, err
	}
	policies := CloneResponseInspectionPolicies(value)
	if s.isRuntimeGenerationCurrent(generation) {
		s.setInspectionCacheEntry(cacheKey, responseInspectionPolicyCacheEntryNow(policies, s.nowMs(), s.nowMs()+gatewayRuntimeTTL.Milliseconds()))
	}
	return CloneResponseInspectionPolicies(policies), nil
}

// setInspectionCacheEntry mirrors setResponseInspectionPolicyCacheEntryAsync.
func (s *Service) setInspectionCacheEntry(cacheKey string, entry responseInspectionPolicyCacheEntry) {
	cached := cloneResponseInspectionPolicyCacheEntry(entry)
	s.inspectCache.set(cacheKey, cached, responseInspectionPolicyRetainTTL)
	if s.sharedInspection == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.sharedInspection.Set(ctx, cacheKey, cached.toShared(), responseInspectionPolicyRetainTTL); err != nil {
		s.logSharedFailure("gateway_response_inspection_policy_shared_cache_write_failed", err)
	}
}

// refreshActiveResponseInspectionPoliciesInBackground mirrors the Node
// background refresh with per-key dedupe.
func (s *Service) refreshActiveResponseInspectionPoliciesInBackground(protocolCode, cacheKey string) {
	s.mu.Lock()
	if _, pending := s.pendingInspectRefreshes[cacheKey]; pending {
		s.mu.Unlock()
		return
	}
	// s.mu 已持有：直接读世代字段，禁止重入 currentRuntimeGeneration。
	generation := s.runtimeGeneration
	call := newRefreshCall()
	s.pendingInspectRefreshes[cacheKey] = call
	s.mu.Unlock()

	go func() {
		defer safego.Recover("gatewayruntimecache.inspection.background_refresh")
		defer func() {
			s.mu.Lock()
			delete(s.pendingInspectRefreshes, cacheKey)
			s.mu.Unlock()
			call.finish()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), GatewayRuntimeLoadTimeout)
		defer cancel()
		value, err := s.models.ListActiveResponseInspectionPolicies(ctx, protocolCode)
		if err != nil {
			s.warnEvent("gateway_response_inspection_policy_stale_refresh_failed", map[string]any{
				"protocolCode": protocolCode, "err": err.Error(),
			}, "网关响应检查策略后台刷新失败，保留当前有界缓存快照")
			return
		}
		if !s.isRuntimeGenerationCurrent(generation) {
			return
		}
		entry := responseInspectionPolicyCacheEntryNow(CloneResponseInspectionPolicies(value), s.nowMs(), s.nowMs()+gatewayRuntimeTTL.Milliseconds())
		s.setInspectionCacheEntry(cacheKey, entry)
	}()
}
