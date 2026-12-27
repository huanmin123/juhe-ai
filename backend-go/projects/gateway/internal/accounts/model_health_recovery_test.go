package accounts

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
)

func TestManualVerificationStagesRecoveryOnlyOnTransition(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "verify-path", "verify-owner", "verify", "active")
	env.exec(t, `UPDATE accounts SET protocol_face='chat_completions', dispatch_revision=9, background_probe_enabled=1 WHERE id='verify-path'`)
	var events []accounttest.HealthVerificationTransition
	input := accounttest.HealthVerificationWriteback{
		AccountID: "verify-path", Model: "gpt-4o-mini", EndpointMode: "chat_json", ExpectedConfigRevision: 1,
		StageTransition: func(next accounttest.HealthVerificationTransition) { events = append(events, next) },
	}
	verify := func(success, observed bool, wantCount int) {
		t.Helper()
		input.Success, input.Observed = success, observed
		got, err := env.store.WriteHealthVerification(context.Background(), input)
		if err != nil || observed && got != accounttest.HealthWritebackApplied || len(events) != wantCount {
			t.Fatalf("outcome=%s events=%d want=%d err=%v", got, len(events), wantCount, err)
		}
	}
	verify(false, false, 0)
	verify(false, true, 1)
	event := events[0]
	if event.Success || event.AccountID != input.AccountID || event.ClientModel != input.Model || event.ClientEndpointFamily != "chat_completions" ||
		event.FinalUpstreamModel != input.Model || event.UpstreamEndpointMode != input.EndpointMode || event.DispatchRevision != 9 || event.ObservedAtMs <= 0 {
		t.Fatalf("wrong transition: %+v", event)
	}
	verify(false, true, 1) // 即使 Redis 已回收也不能重新启动四档。
	verify(true, true, 2)
	verify(true, true, 2)
	verify(false, true, 3)
	env.exec(t, `UPDATE accounts SET background_probe_enabled=0 WHERE id='verify-path'`)
	verify(true, true, 4)
	verify(false, true, 4)
	if !events[1].Success || events[2].Success || !events[3].Success {
		t.Fatalf("wrong transitions: %+v", events)
	}
}
