package accounts

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// BUG-0175 W3-B regressions: D-164 credentialsPatch null=delete, D-165 single
// api_key pool replacement and D-170 POST /accounts/test-draft draft route.

func TestCredentialsPatchNullDeletesKeys(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	// Create with an optional override the edit form later clears.
	code, created := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		`{"providerCode":"gpt","name":"patch-null","protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",
		"credentials":{"api_key":"sk-live-secret-1234567890","base_url":"https://api.openai.com/v1","service_tier_override":"priority"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"healthCheckModel":"gpt-4o-mini","status":"active"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	id := dataMap(t, created)["id"].(string)
	revision := dataMap(t, created)["configRevision"].(float64)

	if got := env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, id); !strings.Contains(got, "v1") {
		t.Fatalf("sealed credentials missing: %v", got)
	}

	// credentialsPatch { service_tier_override: null } deletes the optional
	// field (200, D-164), not a 不能为空 validation failure.
	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":`+floatText(revision)+`,"credentialsPatch":{"service_tier_override":null}}`)
	if code != http.StatusOK {
		t.Fatalf("null patch: %d %v", code, patched)
	}
	changed := map[string]bool{}
	for _, field := range dataMap(t, patched)["changedFields"].([]any) {
		changed[field.(string)] = true
	}
	if !changed["credentials"] {
		t.Fatalf("credentials change not reported: %v", patched)
	}
	var unsealed Credentials
	if err := DecryptJSON(testSecret, env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, id), &unsealed); err != nil {
		t.Fatal(err)
	}
	if _, exists := unsealed["service_tier_override"]; exists {
		t.Fatalf("service_tier_override must be deleted: %v", unsealed)
	}
	if unsealed["api_key"] != "sk-live-secret-1234567890" || unsealed["base_url"] != "https://api.openai.com/v1" {
		t.Fatalf("null patch must keep other fields: %v", unsealed)
	}
}

func TestCredentialsSingleKeyReplacesPool(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)

	// 多 key 退役（设计 §5.2）：池凭证创建（api_keys 非空数组）整批 400 拒绝，
	// 文案指明退役并引导批量创建。
	code, rejected := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		`{"providerCode":"gpt","name":"pool","protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",
		"credentials":{"api_keys":["sk-pool-1","sk-pool-2","sk-pool-3"],"api_key_strategy":"weighted_round_robin",
		"api_key_weights":[1,2,3],"base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"healthCheckModel":"gpt-4o-mini","status":"active"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("pool create must be rejected: %d %v", code, rejected)
	}
	if !strings.Contains(fmt.Sprint(rejected["message"]), "多 API Key 账户已退役") {
		t.Fatalf("pool create must carry the retirement copy: %v", rejected)
	}

	// 单 Key 创建 + legacy credentials 全记录提交替换 api_key（单 Key 全量
	// 语义；池键替换分支已随多 Key 退役删除）。
	code, created := env.do(t, http.MethodPost, "/__aisys__/api/accounts",
		`{"providerCode":"gpt","name":"pool","protocolFamily":"openai","baseUrl":"https://api.openai.com/v1",
		"credentials":{"api_key":"sk-single-original-1234567890","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"healthCheckModel":"gpt-4o-mini","status":"active"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	id := dataMap(t, created)["id"].(string)
	revision := dataMap(t, created)["configRevision"].(float64)

	code, patched := env.do(t, http.MethodPatch, "/__aisys__/api/accounts/"+id,
		`{"expectedConfigRevision":`+floatText(revision)+`,"credentials":{"api_key":"sk-single-rotated-9876543210"}}`)
	if code != http.StatusOK {
		t.Fatalf("single key patch: %d %v", code, patched)
	}
	var unsealed Credentials
	if err := DecryptJSON(testSecret, env.queryCell(t, `SELECT credentials_encrypted FROM accounts WHERE id = ?`, id), &unsealed); err != nil {
		t.Fatal(err)
	}
	if unsealed["api_key"] != "sk-single-rotated-9876543210" {
		t.Fatalf("api_key not replaced: %v", unsealed)
	}
	// 未携带的可选字段保留现值（mergeAccountCredentialsForUpdate 单 Key 全量
	// 语义），池键在凭证 JSON 中不存在。
	if unsealed["base_url"] != "https://api.openai.com/v1" {
		t.Fatalf("base_url must be preserved: %v", unsealed)
	}
	for _, stale := range []string{"api_keys", "api_key_strategy", "api_key_weights"} {
		if _, exists := unsealed[stale]; exists {
			t.Fatalf("stale pool field %s survived: %v", stale, unsealed)
		}
	}
}

func TestAccountTestDraftRoute(t *testing.T) {
	effects := &fakeTestEffects{accept: true}
	env := newTestFamilyEnv(t, effects)
	admin := env.login(t, "admin", "admin-password", "admin")
	seedTestAccount(t, env, admin)

	// test-draft 是草稿测试通道（不入库），不走 §8 创建载荷契约：不带
	// connections/healthCheckConnectionPresetCode（B1 断点批）。
	body := `{"account":{"providerCode":"gpt",
		"name":"未保存草稿","type":"api_key","credentials":{"api_key":"sk-draft","base_url":"https://api.openai.com/v1"},
		"supportedModels":[{"model":"gpt-4o-mini","matchMode":"exact"}],"healthCheckModel":"gpt-4o-mini",
		"healthCheckEndpointMode":"chat_json","groupId":"grp-default-` + admin + `"}}`
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/test-draft", body)
	if code != http.StatusAccepted {
		t.Fatalf("test-draft = %d %v", code, payload)
	}
	task := payload["data"].(map[string]any)
	taskID := task["id"].(string)
	if !strings.HasPrefix(taskID, "accttest_") {
		t.Fatalf("task id = %s", taskID)
	}
	// Task shape mirrors the archive createAccountTestTaskAsync output.
	if task["status"] != "queued" || task["accountId"] == "" || task["accountName"] != "未保存草稿" ||
		task["model"] != "gpt-4o-mini" || task["testEndpointMode"] != "chat_json" {
		t.Fatalf("task projection = %v", task)
	}
	if ids := effects.dispatchedIDs(); len(ids) != 1 || ids[0] != taskID {
		t.Fatalf("dispatched = %v want [%s]", ids, taskID)
	}
	// The draft snapshot rides the task row and carries no state target
	// (unsaved drafts are not bound to a saved account).
	sealed := env.queryCell(t, `SELECT draft_account_encrypted FROM account_test_tasks WHERE id = ?`, taskID)
	if sealed == "" {
		t.Fatal("draft snapshot not stored")
	}
	var draft TestDraftSnapshot
	if err := DecryptJSON(testSecret, sealed, &draft); err != nil {
		t.Fatal(err)
	}
	if draft.StateTargetAccountID != nil {
		t.Fatalf("unsaved draft must not carry stateTargetAccountId: %v", draft.StateTargetAccountID)
	}
	if draft.OwnerSystemAccountID != admin || draft.Credentials["api_key"] != "sk-draft" {
		t.Fatalf("draft identity = %s credentials = %v", draft.OwnerSystemAccountID, draft.Credentials)
	}
	if env.count(t, `SELECT COUNT(*) FROM account_test_tasks WHERE id = ? AND diagnostics = 'full'
		AND request_system_account_id = ?`, taskID, admin) != 1 {
		t.Fatal("task row contract violated")
	}

	// The self surface exposes the same route.
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/my-accounts/test-draft", body)
	if code != http.StatusAccepted {
		t.Fatalf("my test-draft = %d %v", code, payload)
	}

	// Missing account input renders the draft-schema rejection.
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/test-draft", `{"prompt":"hi"}`)
	if code != http.StatusBadRequest || payload["message"] != "账户草稿测试参数无效" {
		t.Fatalf("missing account = %d %v", code, payload)
	}

	// Worker unavailable → 503 with the draft-route copy. The effects port is
	// swapped on the shared env (the sqlite fixture is shared per test name).
	env.store.SetTestDispatchEffects(&fakeTestEffects{accept: false})
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/test-draft", body)
	if code != http.StatusServiceUnavailable || payload["message"] != testDraftWorkerUnavailableMessage {
		t.Fatalf("worker unavailable = %d %v", code, payload)
	}
}

func floatText(value float64) string {
	// configRevision values are small integers from the JSON envelope.
	return strconv.FormatInt(int64(value), 10)
}
