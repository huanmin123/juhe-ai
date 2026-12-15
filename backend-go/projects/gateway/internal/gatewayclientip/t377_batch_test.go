package gatewayclientip

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	redis "github.com/redis/go-redis/v9"
)

type t377BatchCounting struct {
	RuntimeStateStore
	calls []int
	reads int
}

func (s *t377BatchCounting) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	s.reads++
	return s.RuntimeStateStore.GetJSON(ctx, key, dst)
}
func (s *t377BatchCounting) GetJSONBatch(ctx context.Context, keys []string, dst []any) ([]bool, error) {
	s.calls = append(s.calls, len(keys))
	return s.RuntimeStateStore.(runtimeStateBatchStore).GetJSONBatch(ctx, keys, dst)
}

type t377SingleCounting struct {
	RuntimeStateStore
	reads int
}

func (s *t377SingleCounting) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	s.reads++
	return s.RuntimeStateStore.GetJSON(ctx, key, dst)
}

func TestT377BatchOrderAndBound(t *testing.T) {
	srv := miniredis.RunT(t)
	a, err := NewAvoidance(AvoidanceOptions{RuntimeStateDriver: RuntimeStateDriverRedis, StateRedisURL: "redis://" + srv.Addr(), RedisNamespace: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	scope := AvoidanceScopeInput{SystemAccountID: "s", APIKeyID: "k", ClientIP: "10.0.0.1"}
	accounts := make([]gatewayruntimecache.OpenAIAccountSecret, 130)
	for i := range accounts {
		accounts[i] = account(fmt.Sprintf("a%d", i), 1, false, false)
	}
	for _, i := range []int{0, 63, 64, 129} {
		key := avoidanceEntryKey(normalizeAvoidanceScope(scope), accounts[i].ID)
		if err := a.setRedisAvoidanceEntry(context.Background(), key, avoidanceEntry{FailureCount: 2}, 300000); err != nil {
			t.Fatal(err)
		}
	}
	single := &t377SingleCounting{RuntimeStateStore: a.store}
	a.store = single
	expected, err := a.OrderAccountsByClientIPAccountAvoidanceAsync(context.Background(), accounts, scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	if single.reads != 130 {
		t.Fatalf("individual reads=%d", single.reads)
	}
	batch := &t377BatchCounting{RuntimeStateStore: single.RuntimeStateStore}
	a.store = batch
	got, err := a.OrderAccountsByClientIPAccountAvoidanceAsync(context.Background(), accounts, scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) || !reflect.DeepEqual(batch.calls, []int{64, 64, 2}) || batch.reads != 0 {
		t.Fatalf("result differs=%t batches=%v reads=%d", !reflect.DeepEqual(got, expected), batch.calls, batch.reads)
	}
	batch.calls = nil
	scope.ClientIP = ""
	if _, err := a.OrderAccountsByClientIPAccountAvoidanceAsync(context.Background(), accounts, scope, nil); err != nil || len(batch.calls) != 0 {
		t.Fatalf("missing source calls=%v err=%v", batch.calls, err)
	}
}

func TestT377RedisBatchErrorsAndCleanup(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch=%t", batch), func(t *testing.T) {
			srv := miniredis.RunT(t)
			store, closeStore, err := NewRedisRuntimeStateStore("redis://"+srv.Addr(), "dev", avoidanceStateStoreName)
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore()
			rs := store.(*redisRuntimeStateStore)
			ctx := context.Background()
			if err := srv.Set(rs.redisKey("bad-before"), "{"); err != nil {
				t.Fatal(err)
			}
			if err := srv.Set(rs.redisKey("bad-after"), "{"); err != nil {
				t.Fatal(err)
			}
			if _, err := srv.SAdd(rs.redisKey("wrong"), "x"); err != nil {
				t.Fatal(err)
			}
			keys := []string{"missing", "bad-before", "bad-before", "wrong", "bad-after"}
			dst := make([]any, len(keys))
			for i := range dst {
				dst[i] = &avoidanceEntry{}
			}
			var gotErr error
			if batch {
				_, gotErr = rs.GetJSONBatch(ctx, keys, dst)
			} else {
				for i, k := range keys {
					if _, gotErr = rs.GetJSON(ctx, k, dst[i]); gotErr != nil {
						break
					}
				}
			}
			if gotErr == nil || srv.Exists(rs.redisKey("bad-before")) || !srv.Exists(rs.redisKey("bad-after")) {
				t.Fatalf("error=%v before=%v after=%v", gotErr, srv.Exists(rs.redisKey("bad-before")), srv.Exists(rs.redisKey("bad-after")))
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if batch {
				_, gotErr = rs.GetJSONBatch(canceled, []string{"missing"}, []any{&avoidanceEntry{}})
			} else {
				_, gotErr = rs.GetJSON(canceled, "missing", &avoidanceEntry{})
			}
			if !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("cancel error=%v", gotErr)
			}
		})
	}
}

func TestT377DuplicateAccountsAndPriorityTiers(t *testing.T) {
	srv := miniredis.RunT(t)
	a, err := NewAvoidance(AvoidanceOptions{RuntimeStateDriver: RuntimeStateDriverRedis, StateRedisURL: "redis://" + srv.Addr(), RedisNamespace: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	scope := AvoidanceScopeInput{SystemAccountID: "s", APIKeyID: "k", ClientIP: "10.0.0.1"}
	accounts := []gatewayruntimecache.OpenAIAccountSecret{account("a", 1, false, false), account("a", 1, false, false), account("b", 1, false, false), account("c", 2, false, false)}
	key := avoidanceEntryKey(normalizeAvoidanceScope(scope), "a")
	if err := a.setRedisAvoidanceEntry(context.Background(), key, avoidanceEntry{FailureCount: 2}, 300000); err != nil {
		t.Fatal(err)
	}
	underlying := a.store
	single := &t377SingleCounting{RuntimeStateStore: underlying}
	a.store = single
	expected, err := a.OrderAccountsByClientIPAccountAvoidanceAsync(context.Background(), accounts, scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	batch := &t377BatchCounting{RuntimeStateStore: underlying}
	a.store = batch
	actual, err := a.OrderAccountsByClientIPAccountAvoidanceAsync(context.Background(), accounts, scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) || !reflect.DeepEqual(actual.AvoidedAccountIDs, []string{"a", "a"}) || actual.Accounts[0].ID != "b" || actual.Accounts[3].ID != "c" {
		t.Fatalf("actual=%+v", actual)
	}
}

type t377RedisError string

func (e t377RedisError) Error() string { return string(e) }
func (t377RedisError) RedisError()     {}

type t377PipelineFailureHook struct {
	err     error
	mode    string
	deletes int
}

func (h *t377PipelineFailureHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}
func (h *t377PipelineFailureHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "del" {
			h.deletes++
		}
		return next(ctx, cmd)
	}
}
func (h *t377PipelineFailureHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if len(cmds) == 0 || cmds[0].Name() != "get" {
			return next(ctx, cmds)
		}
		if h.mode == "retry-deadline" {
			// go-redis may fill successful commands with the batch error if
			// backoff is interrupted after a later reply failed to arrive.
			cmds[0].(*redis.StringCmd).SetVal(`{"failureCount":2}`)
			cmds[0].SetErr(context.DeadlineExceeded)
			cmds[1].SetErr(t377RedisError("WRONGTYPE earlier command"))
			cmds[2].SetErr(h.err)
			return context.DeadlineExceeded
		}
		if strings.HasPrefix(h.mode, "partial") {
			if h.mode == "partial-bad-wrongtype" {
				cmds[0].(*redis.StringCmd).SetVal("{")
				cmds[1].SetErr(t377RedisError("WRONGTYPE earlier command"))
				cmds[2].SetErr(h.err)
				return h.err
			}
			if h.mode == "partial-wrongtype-first" {
				cmds[0].SetErr(t377RedisError("WRONGTYPE earlier command"))
				cmds[1].SetErr(h.err)
				cmds[2].(*redis.StringCmd).SetVal("{")
				return h.err
			}
			cmds[0].(*redis.StringCmd).SetVal("{")
			if h.mode == "partial-nil-first" {
				cmds[1].SetErr(redis.Nil)
				cmds[2].SetErr(h.err)
				return redis.Nil
			}
			cmds[1].SetErr(h.err)
		}
		return h.err
	}
}

func TestT377PipelineTransportFailureDoesNotDelete(t *testing.T) {
	for _, mode := range []string{"unread", "partial", "partial-nil-first", "partial-wrongtype-first", "partial-bad-wrongtype", "unmatched-redis", "retry-deadline"} {
		t.Run(mode, func(t *testing.T) {
			srv := miniredis.RunT(t)
			store, closeStore, err := NewRedisRuntimeStateStore("redis://"+srv.Addr(), "dev", avoidanceStateStoreName)
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore()
			rs := store.(*redisRuntimeStateStore)
			ctx := context.Background()
			for _, key := range []string{"first", "second", "third"} {
				if err := srv.Set(rs.redisKey(key), `{"failureCount":2}`); err != nil {
					t.Fatal(err)
				}
			}
			var before avoidanceEntry
			if found, readErr := rs.GetJSON(ctx, "first", &before); readErr != nil || !found || before.FailureCount != 2 {
				t.Fatalf("single read before hook: found=%t entry=%+v err=%v", found, before, readErr)
			}
			var sentinel error = errors.New("pipeline transport failed")
			if mode == "unmatched-redis" {
				sentinel = t377RedisError("unmatched pipeline error")
			}
			hook := &t377PipelineFailureHook{err: sentinel, mode: mode}
			rs.client.AddHook(hook)
			_, err = rs.GetJSONBatch(ctx, []string{"first", "second", "third"}, []any{&avoidanceEntry{}, &avoidanceEntry{}, &avoidanceEntry{}})
			if mode == "partial-wrongtype-first" || mode == "partial-bad-wrongtype" || mode == "retry-deadline" {
				if err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
					t.Errorf("error=%v", err)
				}
			} else if !errors.Is(err, sentinel) {
				t.Errorf("error=%v", err)
			}
			for _, key := range []string{"first", "second", "third"} {
				var entry avoidanceEntry
				found, readErr := rs.GetJSON(ctx, key, &entry)
				if readErr != nil || !found || entry.FailureCount != 2 {
					t.Errorf("key=%s found=%t entry=%+v err=%v", key, found, entry, readErr)
				}
			}
			if hook.deletes != 0 {
				t.Errorf("DEL calls=%d", hook.deletes)
			}
		})
	}
}

type t377BadBatchStore struct {
	RuntimeStateStore
	count int
}

func (s *t377BadBatchStore) GetJSONBatch(context.Context, []string, []any) ([]bool, error) {
	return make([]bool, s.count), nil
}
func TestT377MalformedBatchLengthReturnsError(t *testing.T) {
	for _, count := range []int{0, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			store := &t377BadBatchStore{RuntimeStateStore: NewMemoryRuntimeStateStore(systemClock()), count: count}
			a, err := NewAvoidance(AvoidanceOptions{RuntimeStateDriver: RuntimeStateDriverRedis, StateStore: store})
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.OrderAccountsByClientIPAccountAvoidanceAsync(context.Background(), []gatewayruntimecache.OpenAIAccountSecret{account("a", 1, false, false)}, AvoidanceScopeInput{SystemAccountID: "s", APIKeyID: "k", ClientIP: "10.0.0.1"}, nil)
			if err == nil {
				t.Fatal("expected malformed batch result error")
			}
		})
	}
}
