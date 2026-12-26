package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

// Count query starts and client submissions, never statements, parameter values or keys.
type storageCounters struct{ sql, slots, batches atomic.Int64 }

func (s *storageCounters) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.sql.Add(1)
	return ctx
}
func (*storageCounters) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (*storageCounters) DialHook(next redis.DialHook) redis.DialHook                     { return next }
func (s *storageCounters) count(cmd redis.Cmder) bool {
	if cmd.Name() != "eval" || len(cmd.Args()) < 4 {
		return false
	}
	script, _ := cmd.Args()[1].(string)
	if !strings.Contains(script, "return redis.call('ZCARD', key)") {
		return false
	}
	s.slots.Add(1)
	return true
}
func (s *storageCounters) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if s.count(cmd) {
			s.batches.Add(1)
		}
		return next(ctx, cmd)
	}
}
func (s *storageCounters) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		matched := false
		for _, cmd := range cmds {
			if s.count(cmd) {
				matched = true
			}
		}
		if matched {
			s.batches.Add(1)
		}
		return next(ctx, cmds)
	}
}
func storageRedis(t *testing.T, c *storageCounters) (*gatewayclientip.RedisAccountConcurrency, gatewayruntimecache.SharedCacheFactory) {
	t.Helper()
	raw := os.Getenv("JUHE_AI_TEST_REDIS_URL")
	if raw == "" {
		t.Fatal("test Redis URL required")
	}
	client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: raw})
	if err != nil {
		t.Fatal("test Redis configuration failed")
	}
	t.Cleanup(func() { _ = client.Close() })
	ns := "devlocal:bench" + strings.ToLower(rand.Text())
	prefix := rediscfg.TaggedPrefix(ns)
	if prefix != "juhe-ai:{"+ns+"}:" {
		t.Fatal("unexpected test key prefix")
	}
	scan := func() []string {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var keys []string
		var mu sync.Mutex
		err := rediscfg.ScanAll(ctx, client, prefix+"*", func(page []string) error {
			for _, key := range page {
				if !strings.HasPrefix(key, prefix) {
					return fmt.Errorf("unexpected key scope")
				}
			}
			mu.Lock()
			keys = append(keys, page...)
			mu.Unlock()
			return nil
		})
		if err != nil {
			t.Fatal("test namespace scan failed")
		}
		return keys
	}
	if len(scan()) != 0 {
		t.Fatal("test namespace already in use")
	}
	t.Cleanup(func() {
		keys := scan()
		if len(keys) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if client.Del(ctx, keys...).Err() != nil || len(scan()) != 0 {
				t.Error("test namespace cleanup failed")
			}
		}
	})
	client.AddHook(c)
	shared, closeShared, err := gatewayruntimecache.NewRedisSharedCacheFactory(raw, ns)
	if err != nil {
		t.Fatal("test shared cache initialization failed")
	}
	t.Cleanup(closeShared)
	tracker, err := gatewayclientip.NewRedisAccountConcurrency(gatewayclientip.RedisAccountConcurrencyOptions{Client: client, Namespace: ns})
	if err != nil {
		t.Fatal("test slot tracker initialization failed")
	}
	// The tracker borrows client. Keep it open for namespace cleanup.
	return tracker, shared
}

func storageCPUSeconds() float64 {
	m := []metrics.Sample{{Name: "/cpu/classes/total:cpu-seconds"}, {Name: "/cpu/classes/idle:cpu-seconds"}}
	metrics.Read(m)
	return m[0].Value.Float64() - m[1].Value.Float64()
}

// TestGatewayStorageComparison is opted into separately from regular dev checks.
// One caller, one successful SSE attempt, local upstream, isolated PG + Redis.
func TestGatewayStorageComparison(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	if os.Getenv("JUHE_AI_TEST_STORAGE_PERF") != "1" {
		t.Skip("explicit storage comparison only")
	}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer slog.SetDefault(old)
	for _, n := range []int{1, 2, 10, 50, 100} {
		t.Run(fmt.Sprintf("accounts_%d", n), func(t *testing.T) {
			var counters storageCounters
			tracker, shared := storageRedis(t, &counters)
			db := newChainFixturePGDatabaseTraced(t, &counters)
			fixture := newChainFixtureWithStorage(t, db, 100, tracker, shared)
			if _, err := db.Exec(chainTestLockDDL); err != nil {
				t.Fatal(err)
			}
			// Local receive time includes dispatch and the loopback connection.
			received := make(chan time.Time, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				select {
				case received <- time.Now():
				default:
					t.Error("unexpected second upstream call")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-winner\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"winner\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer upstream.Close()
			const group = "storage_case"
			secret := w1vSeedMultiGroupKey(t, fixture, []string{group}, map[int]bool{0: false}, map[int]string{0: upstream.URL})
			seedRetryAttemptCountGroupAccounts(t, fixture, group, upstream.URL, n)
			deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool"))
			deps.ConcurrencyTracker = tracker
			locks, err := newChainAccountLocks(db, nil)
			if err != nil {
				t.Fatal(err)
			}
			deps.AccountLocks = locks
			chain, shutdown, err := composeGatewayChain(deps)
			if err != nil {
				t.Fatal(err)
			}
			defer shutdown()
			handler := kernel.RequestContextMiddleware(0)(chain)
			defer kernel.SetRequestEventSink(nil)
			request := func() (int64, int64, int64) {
				sink := &stageEventSink{}
				kernel.SetRequestEventSink(sink)
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{\"model\":\"gpt-test\",\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}"))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+secret)
				req.Header.Set("X-Juhe-Client-Profile", "codex")
				rec := httptest.NewRecorder()
				start := time.Now()
				handler.ServeHTTP(rec, req)
				elapsed := time.Since(start).Microseconds()
				events := sink.byEvent("gateway.request.timing_summary")
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "winner") || len(events) != 1 || events[0]["outcome"] != "success" || events[0]["protocolTerminalOutcome"] != "success" || events[0]["attemptCount"] != int64(1) {
					t.Fatalf("unexpected SSE result status=%d summaries=%d", rec.Code, len(events))
				}
				first, ok := events[0]["firstOutputMs"].(int64)
				if !ok {
					t.Fatalf("missing first output time (%T)", events[0]["firstOutputMs"])
				}
				select {
				case at := <-received:
					return elapsed, first, at.Sub(start).Microseconds()
				default:
					t.Fatal("missing upstream receive time")
					return 0, 0, 0
				}
			}
			for range 3 {
				request()
			}
			const count = 20
			var elapsed, first, preflight [count]int64
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			cpu := storageCPUSeconds()
			counters.sql.Store(0)
			counters.slots.Store(0)
			counters.batches.Store(0)
			start := time.Now()
			for i := range count {
				elapsed[i], first[i], preflight[i] = request()
			}
			wall := time.Since(start)
			runtime.ReadMemStats(&after)
			runtime.GC()
			cpu = storageCPUSeconds() - cpu
			if counters.sql.Load() == 0 || counters.slots.Load() == 0 || counters.batches.Load() == 0 {
				t.Fatal("missing SQL or slot read observations")
			}
			slices.Sort(elapsed[:])
			slices.Sort(first[:])
			slices.Sort(preflight[:])
			t.Logf("B2PERF n=%d requests=%d sql=%d slotEval=%d slotBatches=%d wallUs=%d bytes=%d allocs=%d gc=%d cpuEstUs=%.0f elapsedUs=%v firstMs=%v preUs=%v", n, count, counters.sql.Load(), counters.slots.Load(), counters.batches.Load(), wall.Microseconds(), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, after.NumGC-before.NumGC, cpu*1e6, elapsed, first, preflight)
		})
	}
}
