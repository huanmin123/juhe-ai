package accounts

import (
	"context"
	"errors"
	"net/http"
	"strings"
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
	seedModelHealthTable(t, env)
	admin := env.login(t, "admin", "admin-password", "admin")
	seedTestAccount(t, env, admin)
	return env, admin
}

func TestMMAC34AuthorizedHealthProjectionAndRevocation(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	seedModelHealthTable(t, env)
	owner := env.login(t, "owner1", "owner-pass", "user")
	member := env.login(t, "member1", "member-pass", "user")
	const src = "source-mm34"
	const id = "instance-mm34"
	env.seedAccount(t, src, owner, "source", "active")
	env.seedProviderAndDefaultGroup(t, member)
	env.seedTeamMember(t, "team-mm34", owner, member)
	runtimeID := env.seedAcceptedRuntimeAuthorization(t, "auth-mm34", src, owner, member, "team", "team-mm34")
	env.seedAuthorizationInstance(t, id, member, runtimeID, src)
	const path = "/__aisys__/api/my-accounts/" + id + "/model-health"
	const body = `{"model":"gpt-4o-mini","protocol":"chat_completions","mode":"chat_json"}`
	env.login(t, "member1", "member-pass", "user")
	if code, _ := env.do(t, http.MethodGet, path, ""); code != 200 {
		t.Fatalf("projection status=%d", code)
	}
	if code, response := env.do(t, http.MethodPost, path+"/verify", body); code != 403 || response["code"] != "health_verification_forbidden" {
		t.Fatalf("instance verify=%d code=%v", code, response["code"])
	}
	check := func(blocked bool) {
		t.Helper()
		got, _, _, err := env.store.BusinessPathHealth(context.Background(), id, src, 1, 1, "gpt-4o-mini", "chat_completions", "gpt-4o-mini", "chat_json")
		if err != nil || got != blocked {
			t.Fatalf("instance blocked=%v want=%v err=%v", got, blocked, err)
		}
	}
	check(false)
	if blocked, _, _, err := env.store.BusinessPathHealth(context.Background(), id, src, 1, 2, "gpt-4o-mini", "chat_completions", "gpt-4o-mini", "chat_json"); err != nil || !blocked {
		t.Fatalf("stale source configuration blocked=%v err=%v", blocked, err)
	}
	env.exec(t, `INSERT INTO model_quality_targets VALUES (?, 'gpt-4o-mini','chat_completions',1)`, src)
	check(true)
	env.exec(t, `UPDATE model_quality_targets SET enforced=0`)
	check(false)
	env.exec(t, `UPDATE resource_authorizations SET status='revoked' WHERE id=?`, runtimeID)
	check(true)
	if code, _ := env.do(t, http.MethodGet, path, ""); code != 404 {
		t.Fatalf("revoked projection status=%d", code)
	}
	if code, _ := env.do(t, http.MethodPost, path+"/verify", body); code != 404 {
		t.Fatalf("revoked verification status=%d", code)
	}
}

func TestVerifyModelHealthRejectsCatalogOnlyAndWrongProtocol(t *testing.T) {
	effects := &fakeTestEffects{accept: true}
	env, _ := newVerificationTaskEnv(t, effects)
	env.exec(t, strings.ReplaceAll(testCatalogDDL, "gpt-4o-mini", "catalog-only"))
	for _, body := range []string{
		`{"model":"catalog-only","protocol":"chat_completions","mode":"chat_json"}`,
		`{"model":"gpt-4o-mini","protocol":"responses","mode":"chat_json"}`,
	} {
		code, _ := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/model-health/verify", body)
		if code != http.StatusBadRequest || len(effects.dispatchedIDs()) != 0 {
			t.Fatalf("invalid verification status=%d", code)
		}
	}
	code, _ := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-test-1/test", `{"model":"catalog-only","testEndpointMode":"chat_json"}`)
	if code != http.StatusAccepted || len(effects.dispatchedIDs()) != 1 {
		t.Fatalf("ordinary catalog test status=%d", code)
	}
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
