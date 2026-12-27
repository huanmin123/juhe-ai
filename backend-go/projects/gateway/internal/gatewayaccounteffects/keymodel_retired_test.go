package gatewayaccounteffects

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
)

func TestRetiredModelPathRequiresFreshAdmission(t *testing.T) {
	for _, old := range []int64{0, 1} {
		memory, clock := memoryStoreForTest(t)
		redis, server, _ := redisStoreForTest(t)
		server.SetTime(clock.Now())
		now := NowMs(clock)
		for name, store := range map[string]KeyModelRuntimeStore{"memory": memory, "redis": redis} {
			t.Run(name+strconv.Itoa(int(old)), func(t *testing.T) {
				route := GatewayKeyModelCapability{Capability: testCapability(), ConfigRevision: 3}
				ctx := t.Context()
				observe := func(id string, revision int64) {
					t.Helper()
					in := memoryIntent(route.Capability, id, now)
					in.SourceConfigRevision = revision
					if _, err := store.RecordFailure(ctx, in); err != nil {
						t.Fatal(err)
					}
				}
				check := func(id string, want KeyModelForegroundDecision) {
					t.Helper()
					peek, err := store.(interface {
						PeekForeground(context.Context, GatewayKeyModelCapability) (KeyModelForegroundDecision, error)
					}).PeekForeground(ctx, route)
					if err != nil || peek != want {
						t.Errorf("%s peek=%s err=%v want %s", id, peek, err, want)
					}
					res, err := store.AdmitForeground(ctx, route, id)
					if err != nil || res.Status != want {
						t.Fatalf("%s admission=%s err=%v want %s", id, res.Status, err, want)
					}
				}
				observe("old", old)
				if store == redis && old == 1 {
					state, err := store.Get(ctx, route.Capability)
					if err != nil || state == nil {
						t.Fatalf("old redis state: %v", err)
					}
					state.Phase, state.RetryAtMs = "DORMANT", nil
					raw, err := json.Marshal(state)
					if err != nil {
						t.Fatal(err)
					}
					if err := server.Set(redis.keys.State(state.CapabilityHash), string(raw)); err != nil {
						t.Fatal(err)
					}
				}
				check("no-retirement-proof", ForegroundBlocked)
				// A metadata edit had already carried the old isolation forward to 2.
				route.RetiredConfigRevision = 2
				for i := 0; i < KeyModelForegroundLimit; i++ {
					check("first-"+strconv.Itoa(i), ForegroundAdmitted)
				}
				check("fifth", ForegroundBusy)
				observe("delayed-before-new-failure", 1)
				state, err := store.Get(ctx, route.Capability)
				if err != nil || state == nil || state.Phase != KeyModelPhaseClosed || state.RetryAtMs != nil || state.LastOutcome == KeyModelOutcomeCompleteSuccess {
					t.Fatalf("old path falsely marked successful or left open: %+v err=%v", state, err)
				}
				if store == redis && server.Exists(redis.Keys().Due()) {
					t.Fatal("retired path still due")
				}
				// Publication between the PG read and Redis admission must win.
				observe("current", 3)
				observe("old-late", 1)
				check("same-snapshot", ForegroundBlocked)
			})
		}
	}
}
