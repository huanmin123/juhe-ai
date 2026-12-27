package gatewayaccounteffects

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVerifiedPathAdmissionAndIsolationOrder(t *testing.T) {
	memory, clock := memoryStoreForTest(t)
	redis, server, _ := redisStoreForTest(t)
	server.SetTime(clock.Now())
	now := NowMs(clock)
	for name, store := range map[string]KeyModelRuntimeStore{"memory": memory, "redis": redis} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			route := GatewayKeyModelCapability{Capability: testCapability()}
			if _, err := store.RecordFailure(ctx, memoryIntent(route.Capability, "failure", now)); err != nil {
				t.Fatal(err)
			}
			check := func(id string, want KeyModelForegroundDecision) {
				t.Helper()
				peek, err := store.(interface {
					PeekForeground(context.Context, GatewayKeyModelCapability) (KeyModelForegroundDecision, error)
				}).PeekForeground(ctx, route)
				if err != nil || peek != want {
					t.Fatalf("%s peek=%s err=%v, want %s", id, peek, err, want)
				}
				admission, err := store.AdmitForeground(ctx, route, id)
				if err != nil || admission.Status != want {
					t.Fatalf("%s admission=%s err=%v, want %s", id, admission.Status, err, want)
				}
			}
			route.VerifiedAtMs = now - 1
			check("late", ForegroundBlocked)
			if err := store.(interface {
				RecordCompleteSuccess(context.Context, GatewayKeyModelCapability) error
			}).RecordCompleteSuccess(ctx, route); err != nil {
				t.Fatal(err)
			}
			route.VerifiedAtMs = now + 1
			for i := 0; i < 8; i++ {
				check("healthy-"+strconv.Itoa(i), ForegroundAdmitted)
			}
			state, err := store.Get(ctx, route.Capability)
			if err != nil || state == nil || state.Phase != KeyModelPhaseClosed || state.RetryAtMs != nil || state.ProbeLease != nil {
				t.Fatalf("after verification state=%+v err=%v", state, err)
			}
			if store == redis && server.Exists(redis.Keys().Due()) {
				t.Fatal("verified path remains due")
			}
			// A waiting request retains its original (unverified) snapshot.
			// A verified burst must not hide the wakeup that lets it recheck PG.
			route.VerifiedAtMs = 0
			check("waiting-before-success", ForegroundAdmitted)
			route.Capability.ClientModel += "-unknown"
			for i := 0; i < 4; i++ {
				check("unknown-"+strconv.Itoa(i), ForegroundAdmitted)
			}
			check("unknown-5", ForegroundBusy)
		})
	}
}

func TestPeekForeground(t *testing.T) {
	type peeker interface {
		KeyModelRuntimeStore
		PeekForeground(context.Context, GatewayKeyModelCapability) (KeyModelForegroundDecision, error)
	}
	memory, clock := memoryStoreForTest(t)
	redis, server, redisClock := redisStoreForTest(t)
	server.SetTime(redisClock.Now())
	for _, tc := range []struct {
		name  string
		store peeker
		now   *FakeClock
	}{
		{"memory", memory, clock},
		{"redis", redis, redisClock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			route := GatewayKeyModelCapability{Capability: testCapability()}
			sourceHash, err := SourceAdmissionHash(route.Capability)
			if err != nil {
				t.Fatal(err)
			}
			check := func(r GatewayKeyModelCapability, want KeyModelForegroundDecision) {
				t.Helper()
				if got, err := tc.store.PeekForeground(ctx, r); err != nil || got != want {
					t.Fatalf("复查 %+v 得到 %q, %v，预期 %q", r, got, err, want)
				}
			}
			check(route, ForegroundAdmitted)
			var first KeyModelForegroundPermit
			for i := 0; i < KeyModelForegroundLimit; i++ {
				admission, err := tc.store.AdmitForeground(ctx, route, strconv.Itoa(i))
				if err != nil || admission.Status != ForegroundAdmitted {
					t.Fatalf("第 %d 次准入失败 %+v, %v", i+1, admission, err)
				}
				if i == 0 {
					first = *admission.Permit
				}
			}
			check(route, ForegroundBusy)
			manual := route
			manual.BackgroundProbeDisabled = true
			check(manual, ForegroundBusy)
			other := route
			other.Capability.ClientModel += "-other"
			check(other, ForegroundBusy)
			other = route
			other.Capability.DispatchRevision++
			check(other, ForegroundAdmitted)

			// 只推进 Redis TIME，保留有序集合与原 TTL，以区分过期过滤和写清理。
			tc.now.Set(time.UnixMilli(first.LeaseUntilMs))
			if tc.store == redis {
				server.SetTime(tc.now.Now())
			}
			check(route, ForegroundAdmitted)
			if tc.store == redis {
				members, err := server.ZMembers(redis.Keys().Admission(sourceHash))
				if err != nil || len(members) != KeyModelForegroundLimit || server.Exists(redis.Keys().AdmissionWake(sourceHash)) {
					t.Fatalf("只读检查改变了 Redis 租约或唤醒序号 %v, %v", members, err)
				}
			} else if len(memory.permits[sourceHash]) != KeyModelForegroundLimit || memory.wakes[sourceHash] != 0 {
				t.Fatal("只读检查改变了内存租约或唤醒序号")
			}

			if err := tc.store.RecordMainProbeFailure(ctx, route.Capability, first); err != nil {
				t.Fatal(err)
			}
			check(route, ForegroundBlocked)
			check(manual, ForegroundAdmitted)
			if _, err := tc.store.RecordFailure(ctx, memoryIntent(other.Capability, "open", NowMs(tc.now))); err != nil {
				t.Fatal(err)
			}
			check(other, ForegroundBlocked)
			other.BackgroundProbeDisabled = true
			check(other, ForegroundAdmitted)

			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := tc.store.PeekForeground(cancelled, route); !errors.Is(err, context.Canceled) {
				t.Fatalf("期望取消，实际 %v", err)
			}
			if _, err := tc.store.PeekForeground(ctx, GatewayKeyModelCapability{}); err == nil {
				t.Fatal("能力缺失时不应放行")
			}
		})
	}
}

func TestPeekForegroundRedisError(t *testing.T) {
	store, _, _ := redisStoreForTest(t)
	store.evalRunner = func(string, []string, []string) (any, error) {
		return nil, errors.New("peek unavailable")
	}
	got, err := store.PeekForeground(context.Background(), GatewayKeyModelCapability{Capability: testCapability()})
	if got != "" || err == nil || !strings.Contains(err.Error(), "peek unavailable") {
		t.Fatalf("应保留存储错误，实际 %q, %v", got, err)
	}
}
