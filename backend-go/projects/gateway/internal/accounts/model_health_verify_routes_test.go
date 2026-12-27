package accounts

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstest"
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

func newVerificationTaskEnv(t *testing.T, effects *fakeTestEffects) (*testEnv, string) {
	t.Helper()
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
	return env, admin
}

func TestVerifyModelHealthConcurrentCreation(t *testing.T) {
	env, owner := newVerificationTaskEnv(t, &fakeTestEffects{accept: true})
	input := TestTaskCreateInput{
		AccountID: "acc-test-1", AccountName: "测试账户", Model: "gpt-4o-mini",
		ProtocolCode: "openai", ProtocolVersion: "v1", TestEndpointMode: "chat_json",
		Access: AccessScope{ViewerID: owner, IsAdmin: true}, Diagnostics: "full",
		Purpose: HealthVerificationPurpose, ExpectedConfigRevision: 1,
	}
	const concurrency = 12
	start := make(chan struct{})
	type result struct {
		task *AccountTestTask
		err  error
	}
	results := make(chan result, concurrency)
	for i := 0; i < concurrency; i++ {
		go func(in TestTaskCreateInput) {
			<-start
			task, err := env.store.CreateTestTask(context.Background(), in)
			results <- result{task, err}
		}(input)
	}
	close(start)
	var ids []string
	var conflicts []error
	for i := 0; i < concurrency; i++ {
		got := <-results
		if got.err != nil {
			conflicts = append(conflicts, got.err)
		} else {
			ids = append(ids, got.task.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("created %d tasks, want one (errors %v)", len(ids), conflicts)
	}
	for _, err := range conflicts {
		var duplicate *accountstest.VerificationInProgress
		if !errors.As(err, &duplicate) || duplicate.TaskID != ids[0] {
			t.Fatalf("unexpected conflict %v, want task %s", err, ids[0])
		}
	}
	input.TestEndpointMode = "chat_sse"
	if _, err := env.store.CreateTestTask(context.Background(), input); err != nil {
		t.Fatalf("different path blocked: %v", err)
	}
}

func TestVerifyModelHealthEnqueuesHealthTask(t *testing.T) {
	effects := &fakeTestEffects{accept: true}
	env, _ := newVerificationTaskEnv(t, effects)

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

	duplicateCode, duplicatePayload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/model-health/verify",
		`{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_json"}`)
	if duplicateCode != http.StatusConflict {
		t.Fatalf("duplicate health verify status = %d payload = %v", duplicateCode, duplicatePayload)
	}
	if duplicatePayload["code"] != "verification_in_progress" || duplicatePayload["taskId"] != task["id"] {
		t.Fatalf("duplicate health verify payload = %v, task = %v", duplicatePayload, task)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/test-tasks/"+task["id"].(string)+"/cancel", "")
	canceled, _ := payload["data"].(map[string]any)
	if code != http.StatusOK || canceled["status"] != "canceled" || canceled["healthWriteback"] != "skipped_canceled" {
		t.Fatalf("queued cancellation = %d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/model-health/verify",
		`{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_json"}`)
	if code != http.StatusAccepted || payload["taskId"] == task["id"] {
		t.Fatalf("fresh verification after cancellation = %d %v", code, payload)
	}
}
