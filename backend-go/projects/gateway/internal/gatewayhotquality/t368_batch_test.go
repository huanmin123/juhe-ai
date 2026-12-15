package gatewayhotquality

// T368：热质量 Redis 读脚本批量化评估与语义锁定。
//   - RedisScriptRunner 实现 pipeline 批量，GetMany 按 64 项一批发送，结果/顺序
//     与逐项 Get 完全一致（含重复 scope、缺失、过期与过期清理）；
//   - 首错：同一 pipeline 内后续脚本仍已执行（过期清理可能发生），错误按候选顺序
//     返回；坏 JSON、WRONGTYPE、超时/取消均传播；
//   - 未实现 BatchScriptRunner 的 runner 回退逐项 Get；运行时优先使用批量接口。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func t368EntryJSON(scope HotQualityScope, scopeKey string, expiresAt int64) string {
	encodedScope, _ := json.Marshal(scope)
	return fmt.Sprintf(`{"scopeKey":%q,"scope":%s,"buckets":{},"expiresAtMs":%d}`,
		scopeKey, string(encodedScope), expiresAt)
}

func t368ScopeKey(t *testing.T, scope HotQualityScope) string {
	t.Helper()
	normalized, err := NormalizeHotQualityScope(scope)
	if err != nil {
		t.Fatalf("normalize scope: %v", err)
	}
	key, err := HotQualityScopeKey(normalized)
	if err != nil {
		t.Fatalf("scope key: %v", err)
	}
	return key
}

func t368SeedStore(t *testing.T, client *redis.Client, store *RedisHotQualityStore, now int64) (scopeA, scopeB, scopeC, scopeD HotQualityScope) {
	t.Helper()
	ctx := context.Background()
	scopeA = testScope("acc-a")
	scopeB = testScope("acc-b")
	scopeC = testScope("acc-c-missing")
	scopeD = testScope("acc-d-expired")
	seedScope := func(scope HotQualityScope, expiresAt int64) {
		scopeKey := t368ScopeKey(t, scope)
		entryKey := redisHotQualityEntryKey(store.keys, scopeKey)
		if err := client.Set(ctx, entryKey, t368EntryJSON(scope, scopeKey, expiresAt), time.Hour).Err(); err != nil {
			t.Fatalf("seed scope %s: %v", scope.AccountRuntimeKey, err)
		}
	}
	seedScope(scopeA, now+60_000)
	seedScope(scopeB, now+60_000)
	seedScope(scopeD, now-1)
	return
}

type t368CountingBatchRunner struct {
	*RedisScriptRunner
	batchCalls int
	batchSizes []int
}

func (r *t368CountingBatchRunner) EvalBatch(ctx context.Context, calls []BatchScriptCall) []BatchScriptResult {
	r.batchCalls++
	r.batchSizes = append(r.batchSizes, len(calls))
	return r.RedisScriptRunner.EvalBatch(ctx, calls)
}

// t368SequentialRunner 仅实现 Eval（不实现 EvalBatch），驱动 store 回退逐项 Get。
type t368SequentialRunner struct {
	inner     *RedisScriptRunner
	evalCalls int
}

func (r *t368SequentialRunner) Eval(ctx context.Context, script string, keys []string, args ...string) (interface{}, error) {
	r.evalCalls++
	return r.inner.Eval(ctx, script, keys, args...)
}

func TestT368RedisHotQualityStoreGetManyMatchesSequential(t *testing.T) {
	ctx := context.Background()
	now := int64(1_000_000)

	serverBatch, clientBatch := newTestRedis(t)
	batchRunner := &t368CountingBatchRunner{RedisScriptRunner: NewRedisScriptRunner(clientBatch)}
	batchStore, err := NewRedisHotQualityStore(batchRunner, RedisHotQualityStoreOptions{
		Namespace: "t368", Now: func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	scopeA, scopeB, scopeC, scopeD := t368SeedStore(t, clientBatch, batchStore, now)

	serverSeq, clientSeq := newTestRedis(t)
	seqRunner := &t368SequentialRunner{inner: NewRedisScriptRunner(clientSeq)}
	seqStore, err := NewRedisHotQualityStore(seqRunner, RedisHotQualityStoreOptions{
		Namespace: "t368", Now: func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	t368SeedStore(t, clientSeq, seqStore, now)

	inputs := []HotQualityScope{scopeA, scopeC, scopeA, scopeD, scopeB}
	batchSnapshots, err := batchStore.GetMany(ctx, inputs, &now)
	if err != nil {
		t.Fatalf("batch GetMany: %v", err)
	}
	if batchRunner.batchCalls != 1 || !reflect.DeepEqual(batchRunner.batchSizes, []int{5}) {
		t.Fatalf("批量调用形状 = calls:%d sizes:%v", batchRunner.batchCalls, batchRunner.batchSizes)
	}
	seqSnapshots, err := seqStore.GetMany(ctx, inputs, &now)
	if err != nil {
		t.Fatalf("sequential GetMany: %v", err)
	}
	if seqRunner.evalCalls != len(inputs) {
		t.Fatalf("逐项回退应发生 %d 次 Eval，got %d", len(inputs), seqRunner.evalCalls)
	}
	if !reflect.DeepEqual(batchSnapshots, seqSnapshots) {
		t.Fatalf("批量与逐项快照不一致:\nbatch=%+v\nseq=%+v", batchSnapshots, seqSnapshots)
	}
	if batchSnapshots[0] == nil || batchSnapshots[1] != nil || batchSnapshots[2] == nil ||
		batchSnapshots[3] != nil || batchSnapshots[4] == nil {
		t.Fatalf("重复/缺失/过期快照不符: %+v", batchSnapshots)
	}
	if !reflect.DeepEqual(batchSnapshots[0], batchSnapshots[2]) {
		t.Fatal("重复 scope 应返回同一快照")
	}
	expiredKey := redisHotQualityEntryKey(batchStore.keys, t368ScopeKey(t, scopeD))
	if serverBatch.Exists(expiredKey) || serverSeq.Exists(expiredKey) {
		t.Fatal("过期条目必须在两条路径都被删除")
	}
}

func TestT368RedisHotQualityStoreGetManyBatchChunking(t *testing.T) {
	ctx := context.Background()
	now := int64(1_000_000)
	_, client := newTestRedis(t)
	runner := &t368CountingBatchRunner{RedisScriptRunner: NewRedisScriptRunner(client)}
	store, err := NewRedisHotQualityStore(runner, RedisHotQualityStoreOptions{
		Namespace: "t368", Now: func() int64 { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	scopes := make([]HotQualityScope, 130)
	for index := range scopes {
		scopes[index] = testScope(fmt.Sprintf("chunk-%03d", index))
	}
	snapshots, err := store.GetMany(ctx, scopes, &now)
	if err != nil {
		t.Fatalf("GetMany 130: %v", err)
	}
	if len(snapshots) != 130 {
		t.Fatalf("snapshots=%d", len(snapshots))
	}
	if runner.batchCalls != 3 || !reflect.DeepEqual(runner.batchSizes, []int{64, 64, 2}) {
		t.Fatalf("130 候选分批应为 64/64/2，got calls=%d sizes=%v", runner.batchCalls, runner.batchSizes)
	}
	if empty, err := store.GetMany(ctx, nil, &now); err != nil || len(empty) != 0 {
		t.Fatalf("空输入应返回空切片: %v err=%v", empty, err)
	}
}

func TestT368RedisHotQualityStoreGetManyErrors(t *testing.T) {
	ctx := context.Background()
	now := int64(1_000_000)

	t.Run("first_error_after_cleanup_side_effect", func(t *testing.T) {
		server, client := newTestRedis(t)
		store, err := NewRedisHotQualityStore(NewRedisScriptRunner(client), RedisHotQualityStoreOptions{
			Namespace: "t368", Now: func() int64 { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		seedRaw := func(scope HotQualityScope, raw string) string {
			entryKey := redisHotQualityEntryKey(store.keys, t368ScopeKey(t, scope))
			if err := client.Set(ctx, entryKey, raw, time.Hour).Err(); err != nil {
				t.Fatalf("seed raw: %v", err)
			}
			return entryKey
		}
		scopeValid := testScope("err-valid")
		scopeBad := testScope("err-bad")
		scopeExpired := testScope("err-expired")
		validKey := seedRaw(scopeValid, t368EntryJSON(scopeValid, t368ScopeKey(t, scopeValid), now+60_000))
		seedRaw(scopeBad, `{not-json`)
		expiredKey := seedRaw(scopeExpired, t368EntryJSON(scopeExpired, t368ScopeKey(t, scopeExpired), now-1))

		snapshots, err := store.GetMany(ctx, []HotQualityScope{scopeValid, scopeBad, scopeExpired}, &now)
		if err == nil || snapshots != nil {
			t.Fatalf("坏 JSON 应返回错误且不返回结果: snapshots=%v err=%v", snapshots, err)
		}
		if !server.Exists(validKey) {
			t.Fatal("前序有效键不应被清理")
		}
		if server.Exists(expiredKey) {
			t.Fatal("pipeline 先执行后取错：首错之后的过期清理应已发生")
		}
	})

	t.Run("wrongtype", func(t *testing.T) {
		_, client := newTestRedis(t)
		store, err := NewRedisHotQualityStore(NewRedisScriptRunner(client), RedisHotQualityStoreOptions{
			Namespace: "t368", Now: func() int64 { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		scopeValid := testScope("wt-valid")
		scopeWrong := testScope("wt-wrong")
		validKey := redisHotQualityEntryKey(store.keys, t368ScopeKey(t, scopeValid))
		if err := client.Set(ctx, validKey, t368EntryJSON(scopeValid, t368ScopeKey(t, scopeValid), now+60_000), time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
		wrongKey := redisHotQualityEntryKey(store.keys, t368ScopeKey(t, scopeWrong))
		if _, err := client.LPush(ctx, wrongKey, "x").Result(); err != nil {
			t.Fatal(err)
		}
		if _, err := store.GetMany(ctx, []HotQualityScope{scopeValid, scopeWrong}, &now); err == nil ||
			!strings.Contains(strings.ToUpper(err.Error()), "WRONGTYPE") {
			t.Fatalf("WRONGTYPE 必须传播, err=%v", err)
		}
	})

	t.Run("canceled_context", func(t *testing.T) {
		_, client := newTestRedis(t)
		store, err := NewRedisHotQualityStore(NewRedisScriptRunner(client), RedisHotQualityStoreOptions{
			Namespace: "t368", Now: func() int64 { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := store.GetMany(canceled, []HotQualityScope{testScope("cancel")}, &now); err == nil {
			t.Fatal("取消上下文必须传播错误")
		}
	})
}

type t368OrderBatchStore struct {
	*mockHotQualityStore
	getCalls      int
	batchCalls    int
	batchScopes   []HotQualityScope
	batchErr      error
	batchOverride []*HotQualitySnapshot
}

func (s *t368OrderBatchStore) Get(ctx context.Context, scope HotQualityScope, nowMs *int64) (*HotQualitySnapshot, error) {
	s.getCalls++
	return s.mockHotQualityStore.Get(ctx, scope, nowMs)
}

func (s *t368OrderBatchStore) GetMany(ctx context.Context, scopes []HotQualityScope, nowMs *int64) ([]*HotQualitySnapshot, error) {
	s.batchCalls++
	s.batchScopes = append(s.batchScopes, scopes...)
	if s.batchErr != nil {
		return nil, s.batchErr
	}
	if s.batchOverride != nil {
		return s.batchOverride, nil
	}
	out := make([]*HotQualitySnapshot, len(scopes))
	for index, scope := range scopes {
		snapshot, err := s.mockHotQualityStore.Get(ctx, scope, nowMs)
		if err != nil {
			return nil, err
		}
		out[index] = snapshot
	}
	return out, nil
}

func TestT368OrderGatewayAccountsUsesBatchStoreWhenSupported(t *testing.T) {
	store := &t368OrderBatchStore{mockHotQualityStore: &mockHotQualityStore{
		t: t,
		snapshotOf: func(scope HotQualityScope) (*HotQualitySnapshot, error) {
			if scope.AccountRuntimeKey == "acc-a" {
				return snapshotFor(10, 0), nil
			}
			return snapshotFor(0, 10), nil
		},
	}}
	runtime, _, _ := newTestRuntime(store, &mockExplorationStore{t: t})
	accounts := []GatewayHotQualityAccountView{
		testAccount("acc-a", 0), testAccount("acc-b", 0), testAccount("acc-c", 0),
	}
	input := GatewayHotQualityCandidateOrderInput[GatewayHotQualityAccountView]{
		Accounts: accounts, Base: baseView, Mode: HotQualityModeCostFirst,
		SystemAccountID: "sys", GroupID: "g1", RequestLane: "text",
		RequestID: "t368-req", NowMs: int64Ptr(1_000_000),
	}
	result, err := OrderGatewayAccountsByHotQuality(context.Background(), runtime, input)
	if err != nil {
		t.Fatalf("order: %v", err)
	}
	if store.batchCalls != 1 || store.getCalls != 0 || len(store.batchScopes) != 3 {
		t.Fatalf("批量读取未生效: batch=%d get=%d scopes=%d", store.batchCalls, store.getCalls, len(store.batchScopes))
	}
	if len(result.Accounts) != 3 {
		t.Fatalf("accounts=%d", len(result.Accounts))
	}

	injected := errors.New("批量读取故障")
	store.batchErr = injected
	if _, err := OrderGatewayAccountsByHotQuality(context.Background(), runtime, input); !errors.Is(err, injected) {
		t.Fatalf("批量错误必须传播, err=%v", err)
	}
	store.batchErr = nil
	store.batchOverride = []*HotQualitySnapshot{nil}
	if _, err := OrderGatewayAccountsByHotQuality(context.Background(), runtime, input); err == nil ||
		!strings.Contains(err.Error(), "数量不一致") {
		t.Fatalf("批量结果长度不一致必须报错, err=%v", err)
	}
}
