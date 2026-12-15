package gatewayaccounteffects

import (
	"context"
	"fmt"
	"testing"
)

func TestManualAccountForeground(t *testing.T) {
	for _, storage := range []string{"memory", "redis"} {
		for _, state := range []string{"fresh", "fresh_main", "open", "fence"} {
			t.Run(storage+"/"+state, func(t *testing.T) {
				ctx := context.Background()
				var store KeyModelRuntimeStore
				var clock *FakeClock
				if storage == "redis" {
					store, _, clock = redisStoreForTest(t)
				} else {
					store, clock = memoryStoreForTest(t)
				}
				key := testCapability()
				route := GatewayKeyModelCapability{
					AccountID: key.CredentialSourceAccountID, Capability: key,
					IsMainProbe:             state == "fence" || state == "fresh_main",
					BackgroundProbeDisabled: true,
				}
				prepare := func(route GatewayKeyModelCapability, id string, want AttemptPreparationStatus) *GatewayKeyModelAttempt {
					t.Helper()
					prep, err := PrepareGatewayKeyModelAttempt(ctx, store, PrepareGatewayKeyModelAttemptInput{
						Route: route, RequestID: "req-" + id, AttemptID: id,
						FailureBudget: NewGatewayKeyModelFailureBudget(), Clock: clock, Scheduler: NewManualScheduler(),
					})
					if err != nil || prep.Status != want || prep.CapabilityHash != mustCapabilityHash(key) {
						t.Fatalf("%s got %v want %v err=%v", id, prep.Status, want, err)
					}
					return prep.Attempt
				}
				auto := route
				auto.BackgroundProbeDisabled = false
				if state == "open" || state == "fence" {
					previous := prepare(auto, "old", AttemptPreparationAdmitted)
					if err := previous.ReportUpstreamNotComplete(ctx); err != nil {
						t.Fatal(err)
					}
					prepare(auto, "auto", AttemptPreparationBlocked)
				}
				dispatch := &recordedDispatcher{}
				var held []*GatewayKeyModelAttempt
				for i := 0; i < KeyModelForegroundLimit; i++ {
					held = append(held, prepare(route, fmt.Sprintf("manual-%d", i), AttemptPreparationAdmitted))
				}
				prepare(route, "full", AttemptPreparationBusy)
				for _, a := range held {
					a.SetDispatcher(dispatch)
					if err := a.ReportUpstreamNotComplete(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if dispatch.accountID != "" {
					t.Fatal("手动模式不能派发 J1")
				}
				if state == "fresh" || state == "fresh_main" {
					if got, err := store.Get(ctx, key); err != nil || got != nil {
						t.Fatalf("手动失败不应写屏蔽，state=%v err=%v", got, err)
					}
					next := prepare(auto, "after", AttemptPreparationAdmitted)
					if err := next.ReportCompleteSuccess(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					prepare(auto, "still-blocked", AttemptPreparationBlocked)
				}
				// 所有旧许可均须释放。重新取得整组容量，不能只证明释放了一条。
				held = held[:0]
				for i := 0; i < KeyModelForegroundLimit; i++ {
					held = append(held, prepare(route, fmt.Sprintf("again-%d", i), AttemptPreparationAdmitted))
				}
				for _, a := range held {
					if err := a.ReportCompleteSuccess(ctx); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}
