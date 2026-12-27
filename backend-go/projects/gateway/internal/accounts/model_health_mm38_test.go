package accounts

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
)

func TestWriteHealthVerificationOnlyChangesRequestedModelPath(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "health-target-account", "health-target-owner", "health-target", "active")
	env.exec(t, `UPDATE accounts SET protocol_face = 'chat_completions' WHERE id = ?`, "health-target-account")
	env.seedSupportItem(t, "health-target-account", "gpt-4.1")
	ctx := context.Background()

	for _, model := range []string{"gpt-4o-mini", "gpt-4.1"} {
		result, err := env.store.WriteHealthVerification(ctx, accounttest.HealthVerificationWriteback{
			AccountID:              "health-target-account",
			Model:                  model,
			EndpointMode:           "chat_json",
			ExpectedConfigRevision: 1,
			Success:                true,
			Observed:               true,
		})
		if err != nil || result != accounttest.HealthWritebackApplied {
			t.Fatalf("seed %s result=%q err=%v", model, result, err)
		}
	}

	result, err := env.store.WriteHealthVerification(ctx, accounttest.HealthVerificationWriteback{
		AccountID:              "health-target-account",
		Model:                  "gpt-4o-mini",
		EndpointMode:           "chat_json",
		ExpectedConfigRevision: 1,
		Success:                false,
		Observed:               true,
		FailureReason:          "target-only failure",
	})
	if err != nil || result != accounttest.HealthWritebackApplied {
		t.Fatalf("target failure result=%q err=%v", result, err)
	}
	if got := env.queryCell(t, `SELECT status FROM account_model_health_states WHERE account_id = ? AND client_model = ?`, "health-target-account", "gpt-4o-mini"); got != "isolated" {
		t.Fatalf("target path status=%q, want isolated", got)
	}
	if got := env.queryCell(t, `SELECT status FROM account_model_health_states WHERE account_id = ? AND client_model = ?`, "health-target-account", "gpt-4.1"); got != "normal" {
		t.Fatalf("other path status=%q, want normal", got)
	}
}
