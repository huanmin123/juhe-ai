//go:build scenario

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/settings"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// 真实 PG 偏好、Redis 慢样本和账户槽经组合根接入 /v1，两个同目标账户
// 只用上游凭据区分。A 的 200 与占位帧不能取消首字截止或泄露给下游。
func TestV1SpeedFirstStreamRedisCutover(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	url := strings.TrimSpace(os.Getenv("JUHE_AI_TEST_REDIS_URL"))
	base := rediscfg.CanonicalRedisNamespace(os.Getenv("JUHE_AI_TEST_REDIS_NAMESPACE"))
	if url == "" || base == "" {
		t.Skip("需要 JUHE_AI_TEST_REDIS_URL 和独立 JUHE_AI_TEST_REDIS_NAMESPACE")
	}
	ns := base + ":s-" + usagewriter.NewRandomUUID()[24:]
	fixture := newChainFixture(t)
	store, err := settings.NewStore(fixture.db, time.Now, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := runtimeConfig{RedisURL: url, RedisNamespace: ns, RedisMode: rediscfg.ModeSingle,
		Secret: "chain-test-secret", DispatchAccountCandidateLimit: 20}
	composed := &composition{db: fixture.db, statsDB: fixture.statsDB, settingsStore: store}
	services, err := composeChainRuntimeServices(composed, cfg, settingsValueReader(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(services.Close)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// 只收集本例随机子命名空间下的实际键名，按清单清理。
		var keys []string
		prefix := "juhe-ai:{" + ns + ":"
		err := rediscfg.ScanAll(ctx, services.StateClient, prefix+"*}:*", func(batch []string) error {
			for _, key := range batch {
				if strings.HasPrefix(key, prefix) {
					keys = append(keys, key)
				}
			}
			return nil
		})
		if err == nil && len(keys) > 0 {
			err = services.StateClient.Del(ctx, keys...).Err()
		}
		if err != nil {
			t.Errorf("清理本例 Redis 键: %v", err)
		}
	})

	const group = "stream_speed"
	const a, b = "acc_" + group + "_0", "acc_" + group + "_1"
	const winner = "data: {\"id\":\"chatcmpl-b\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"winner\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	var mu sync.Mutex
	var order []string
	canceled := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id string
		switch r.Header.Get("Authorization") {
		case "Bearer sk-stream-slow":
			id = a
		case "Bearer sk-stream-fast":
			id = b
		default:
			t.Error("上游凭据与两个测试账户均不匹配")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		order = append(order, id)
		mu.Unlock()
		counts, err := services.ConcurrencyTracker.LoadAccountCurrentConcurrencyByID(r.Context(), []string{id})
		if err != nil || counts[id] != 1 {
			t.Errorf("%s 出站时应持有一个账户槽，实际=%v err=%v", id, counts, err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if id == b {
			_, _ = io.WriteString(w, winner)
			return
		}
		_, _ = io.WriteString(w, ": ping\n\ndata: {\"id\":\"chatcmpl-a\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
	}))
	defer upstream.Close()
	baseURL := upstream.URL + "/v1"
	secret := w1vSeedMultiGroupKey(t, fixture, []string{group}, nil, nil)
	seedRetryAttemptCountGroupAccounts(t, fixture, group, baseURL, 2)
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.db.ExecContext(t.Context(), fixtureBind(query), args...); err != nil {
			t.Fatal(err)
		}
	}
	for index, key := range []string{"sk-stream-slow", "sk-stream-fast"} {
		seed("UPDATE accounts SET priority=?, concurrency_limit=1, credentials_encrypted=? WHERE id=?",
			index+1, w1vEncrypt(t, map[string]any{"api_key": key, "base_url": baseURL}), []string{a, b}[index])
	}
	seed(`INSERT INTO scheduling_preferences (id, system_account_id, name, chat_mode, chat_speed_first_config_json)
		VALUES ('pref_stream', ?, '流式速度优先', 'speed_first', '{"firstByteDeadlineMs":10000,"speedFirstConfig":{"slowTriggerCount":2}}')`, fixture.systemAccount)
	seed("UPDATE api_keys SET scheduling_preference_id='pref_stream' WHERE id='key_w1v_multi'")
	runtime, err := fixture.cache.ReadGatewayRuntimeByAPIKeyIDAsync(t.Context(), "key_w1v_multi")
	if err != nil || runtime.APIKey == nil || runtime.APIKey.SchedulingPreferenceID != "pref_stream" ||
		runtime.APIKey.SchedulingPreferenceFingerprint == "" || runtime.APIKey.NormalRoutingConfig == nil {
		t.Fatalf("未读到绑定的速度优先偏好: %v", err)
	}
	key := runtime.APIKey
	config := &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{
		SchedulingPreference: key.NormalRoutingConfig.SchedulingPreference,
		PreferenceID:         key.SchedulingPreferenceID, ConfigFingerprint: key.SchedulingPreferenceFingerprint,
		FirstByteDeadlineMs: int64PtrOf(10_000),
	}
	if err := json.Unmarshal(key.NormalRoutingConfig.Raw, &config.Raw); err != nil {
		t.Fatal(err)
	}
	scope := &gatewaydispatch.LatencyScopeInput{SystemAccountID: fixture.systemAccount, RouteStrategyID: key.RouteStrategyID, GroupID: group}
	port := chainLatencyDegradationPort{service: services.LatencyDegradation}
	first, err := port.RecordFirstByteSlowAsync(t.Context(), gatewaydispatch.AccountCandidate{ID: a}, scope, config, "首字慢样本 1")
	if err != nil || first == nil || first.SlowCount != 1 || first.Degraded {
		t.Fatalf("首次慢样本须处于观察期: %+v err=%v", first, err)
	}

	deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, t.TempDir())
	deps.ClientIPSlots = newChainClientIPConcurrency(services.ClientIPSlots)
	deps.ConcurrencyTracker = services.ConcurrencyTracker
	deps.LatencyService = services.LatencyDegradation
	chain, shutdown, err := composeGatewayChain(deps)
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-test","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-Juhe-Client-Profile", "codex")
	rec := httptest.NewRecorder()
	start := time.Now()
	kernel.RequestContextMiddleware(0)(chain).ServeHTTP(rec, req)
	mu.Lock()
	got := strings.Join(order, ",")
	mu.Unlock()
	if ctx.Err() != nil || time.Since(start) < 10*time.Second || got != a+","+b || rec.Code != 200 || rec.Body.String() != winner {
		t.Fatalf("流式切换异常，顺序=%q 耗时=%s 状态=%d 正文=%q err=%v", got, time.Since(start), rec.Code, rec.Body.String(), ctx.Err())
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("A 未收到取消")
	}
	items, err := services.LatencyDegradation.ListNormalRouteLatencyDegradedRuntime(ctx, gatewayproxyhealth.ListNormalRouteLatencyDegradedRuntimeInput{
		SystemAccountID: &fixture.systemAccount, RouteStrategyIDs: []string{key.RouteStrategyID},
	})
	if err != nil || len(items) != 1 || items[0].AccountID != a || items[0].ScopeGroupID != group ||
		items[0].PreferenceID != key.SchedulingPreferenceID || items[0].Dimension != gatewayproxyhealth.LatencyDimensionFirstByte ||
		items[0].SlowCount != 2 || items[0].SlowTriggerCount != 2 {
		t.Fatalf("应只有 A 因第二次首字观察而降级: %+v err=%v", items, err)
	}
	counts, err := services.ConcurrencyTracker.LoadAccountCurrentConcurrencyByID(ctx, []string{a, b})
	if err != nil || counts[a] != 0 || counts[b] != 0 {
		t.Fatalf("切换收尾后仍有占槽: %v err=%v", counts, err)
	}
}
