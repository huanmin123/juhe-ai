package gatewayaccounteffects

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestManualVerificationRecoveryUsesOrdinaryRuntime(t *testing.T) {
	store, server, clock := redisStoreForTest(t)
	ctx := context.Background()
	key := testCapability()
	base := NowMs(clock)
	server.SetTime(time.UnixMilli(base))
	record := func(id string, ms int64, success bool) {
		t.Helper()
		if err := store.RecordManualVerification(ctx, key, id, 3, 0, ms, success); err != nil {
			t.Fatal(err)
		}
	}
	read := func(phase KeyModelPhase, gen int64) KeyModelState {
		t.Helper()
		state, err := store.Get(ctx, key)
		if err != nil || state == nil || state.Phase != phase || state.Generation != gen {
			t.Fatalf("phase=%s generation=%d: %+v err=%v", phase, gen, state, err)
		}
		return *state
	}
	record("first", base, false)
	state := read(KeyModelPhaseOpen, 1)
	if state.SourceConfigRevision != 3 {
		t.Fatalf("manual failure revision=%d, want 3", state.SourceConfigRevision)
	}
	if err := store.RecordManualVerification(ctx, key, "old-config", 2, 0, base, true); err != nil {
		t.Fatal(err)
	}
	read(KeyModelPhaseOpen, 1)
	hash := state.CapabilityHash
	if score, err := server.ZScore(store.keys.Due(), hash); err != nil || score != float64(base+5000) {
		t.Fatalf("score=%v err=%v", score, err)
	}
	server.SetTime(time.UnixMilli(base + 25))
	record("first", base, false)
	record("outdated", base-1, true)
	if state = read(KeyModelPhaseOpen, 1); state.RetryAtMs == nil || *state.RetryAtMs != base+5000 {
		t.Fatal("replayed failure or stale success changed retry")
	}
	// 模拟四档已耗尽。手动解除后未经过前台请求，再次首次失败应是新代。
	state.Phase = "DORMANT"
	state.RetryAtMs = nil
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Set(store.keys.State(hash), string(raw)); err != nil {
		t.Fatal(err)
	}
	record("verified", base+25, true)
	read(KeyModelPhaseClosed, 1)
	if _, err := server.ZScore(store.keys.Due(), hash); err == nil {
		t.Fatal("verified path is still due")
	}
	record("next", base+25, false)
	record("verified", base+25, true) // 同毫秒重试也不能关闭新代。
	state = read(KeyModelPhaseOpen, 2)
	if state.RetryAtMs == nil || *state.RetryAtMs != base+5025 {
		t.Fatalf("new recovery retry=%v", state.RetryAtMs)
	}
}

func TestManualVerificationRetiresOnlyPriorDormantPath(t *testing.T) {
	for _, revision := range []int64{0, 1, 3} {
		name := map[int64]string{0: "legacy", 1: "prior", 3: "concurrent-current"}[revision]
		t.Run(name, func(t *testing.T) {
			store, server, clock := redisStoreForTest(t)
			ctx := t.Context()
			key := testCapability()
			base := NowMs(clock)
			server.SetTime(time.UnixMilli(base))
			state, err := CreateKeyModelOpenState(key, base-10000)
			if err != nil {
				t.Fatal(err)
			}
			state.Phase, state.RetryAtMs, state.SourceConfigRevision = "DORMANT", nil, revision
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			hash := state.CapabilityHash
			if err := server.Set(store.keys.State(hash), string(raw)); err != nil {
				t.Fatal(err)
			}
			server.ZAdd(store.keys.Closed(), float64(base), hash)
			record := func(id string, retired int64) {
				t.Helper()
				if err := store.RecordManualVerification(ctx, key, id, 3, retired, base, false); err != nil {
					t.Fatal(err)
				}
			}
			record("first", 2)
			server.SetTime(time.UnixMilli(base + 80))
			record("first", 2)
			current, err := store.Get(ctx, key)
			if err != nil || current == nil {
				t.Fatalf("current path: %v", err)
			}
			due, err := server.ZScore(store.keys.Due(), hash)
			if revision == 3 {
				if current.Phase != "DORMANT" || current.Generation != state.Generation || err == nil {
					t.Fatalf("restarted concurrent failure: %+v", current)
				}
				return
			}
			if current.Phase != KeyModelPhaseOpen || current.Generation != state.Generation+1 || current.SourceConfigRevision != 3 || current.RetryAtMs == nil || *current.RetryAtMs != base+5000 || err != nil || due != float64(base+5000) {
				t.Fatalf("manual first failure after key rotation state=%+v due=%v err=%v", current, due, err)
			}
			if _, err := server.ZScore(store.keys.Closed(), hash); err == nil {
				t.Fatal("new generation still marked closed")
			}
		})
	}
}
