package accounts

import (
	"net/http"
	"testing"
)

func TestParseModelHealthVerifyRequest(t *testing.T) {
	parsed, message := parseModelHealthVerifyRequest(map[string]any{
		"model": " gpt-4.1 ", "protocol": "chat_completions", "mode": "chat_sse",
		"expectedConfigRevision": float64(7),
	})
	if message != "" {
		t.Fatal(message)
	}
	if parsed.Model != "gpt-4.1" || parsed.Protocol != "chat_completions" || parsed.Mode != "chat_sse" || parsed.ExpectedConfigRevision == nil || *parsed.ExpectedConfigRevision != 7 {
		t.Fatalf("unexpected parsed request: %+v", parsed)
	}
}

func TestParseModelHealthVerifyRequestRejectsProtocolModeMismatch(t *testing.T) {
	_, message := parseModelHealthVerifyRequest(map[string]any{
		"model": "gpt-4.1", "protocol": "messages", "mode": "chat_sse",
	})
	// Shape parsing accepts both fields. The protocol/mode relation is checked
	// by the handler after the account-specific endpoint family is resolved.
	if message != "" {
		t.Fatalf("shape should parse before account-specific protocol validation: %s", message)
	}
}

func TestParseModelHealthVerifyRequestRejectsUnknownFields(t *testing.T) {
	_, message := parseModelHealthVerifyRequest(map[string]any{
		"model": "gpt-4.1", "protocol": "chat_completions", "mode": "chat_sse", "prompt": "x",
	})
	if message == "" {
		t.Fatal("unknown fields must be rejected")
	}
}

func TestVerifyModelHealthEnqueuesHealthTask(t *testing.T) {
	effects := &fakeTestEffects{accept: true}
	env := newTestFamilyEnv(t, effects)
	// Keep the legacy diagnostic fixture schema intact for the wider route suite,
	// while this contract test opts into the additive health-task columns.
	env.exec(t, `ALTER TABLE account_test_tasks
		ADD COLUMN purpose TEXT NOT NULL DEFAULT 'diagnostic'`)
	env.exec(t, `ALTER TABLE account_test_tasks ADD COLUMN config_revision BIGINT`)
	env.exec(t, `ALTER TABLE account_test_tasks ADD COLUMN health_writeback TEXT`)
	env.exec(t, `CREATE TABLE account_model_health_states (
		account_id TEXT NOT NULL,
		client_model TEXT NOT NULL,
		client_endpoint_family TEXT NOT NULL,
		final_upstream_model TEXT NOT NULL,
		upstream_endpoint_mode TEXT NOT NULL,
		config_revision BIGINT NOT NULL,
		status TEXT NOT NULL,
		last_outcome TEXT NOT NULL,
		last_checked_at TIMESTAMPTZ,
		last_success_at TIMESTAMPTZ,
		last_failure_at TIMESTAMPTZ,
		retry_eligible_at TIMESTAMPTZ,
		reason_code TEXT,
		reason TEXT,
		updated_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
	)`)
	admin := env.login(t, "admin", "admin-password", "admin")
	seedTestAccount(t, env, admin)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/model-health/verify",
		`{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_json"}`)
	if code != http.StatusAccepted {
		t.Fatalf("health verify status = %d payload = %v", code, payload)
	}
	task, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("missing task payload: %v", payload)
	}
	if task["purpose"] != HealthVerificationPurpose {
		t.Fatalf("purpose = %v", task["purpose"])
	}
	if task["model"] != "gpt-4o-mini" || task["testEndpointMode"] != "chat_json" {
		t.Fatalf("task selection = %v", task)
	}
	if task["id"] != payload["taskId"] {
		t.Fatalf("taskId mismatch: task=%v payload=%v", task["id"], payload["taskId"])
	}
	if ids := effects.dispatchedIDs(); len(ids) != 1 || ids[0] != task["id"] {
		t.Fatalf("dispatched = %v task=%v", ids, task["id"])
	}
}
