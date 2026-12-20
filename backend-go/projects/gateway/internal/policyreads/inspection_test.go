package policyreads

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/businessauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckauth"
)

type recordingSink struct {
	mu      sync.Mutex
	entries []authsys.OperationLogEntry
}

var mustChangeFalse = false

func (s *recordingSink) Record(entry authsys.OperationLogEntry, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, entry)
}

func (s *recordingSink) actions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, entry := range s.entries {
		out = append(out, entry.Module+"."+entry.Action)
	}
	return out
}

func (s *recordingSink) has(action string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, entry := range s.entries {
		if entry.Module+"."+entry.Action == action {
			return true
		}
	}
	return false
}

type recordingInvalidator struct {
	mu      sync.Mutex
	reasons []string
}

func (i *recordingInvalidator) Invalidate(_ string, reason string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.reasons = append(i.reasons, reason)
}

func (i *recordingInvalidator) has(reason string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, candidate := range i.reasons {
		if candidate == reason {
			return true
		}
	}
	return false
}

type policyTestEnv struct {
	deps   *authsys.Deps
	k      *kernel.Kernel
	server *httptest.Server
	jar    map[string]string
	mu     sync.Mutex
	sink   *recordingSink
	inval  *recordingInvalidator
	db     *sql.DB
}

func newPolicyTestEnv(t *testing.T) *policyTestEnv {
	t.Helper()
	db := newPolicyReadsPGDatabase(t)
	service, err := businessauth.New(db, modelcheckauth.Postgres, time.Now, businessauth.OwnerGate{Confirmed: true, SchemaReady: true})
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := authsys.NewAccountStore(db, modelcheckauth.Postgres, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := &authsys.Deps{
		Port: service, Accounts: accounts, Captcha: modelcheckauth.NewCaptchaService(nil),
		LoginGuard: modelcheckauth.NewLoginGuard(nil), CaptchaDisabled: true,
	}
	k := kernel.New(kernel.Options{CompressionDisabled: true})
	deps.MountAuth(k, "lax", false)
	sink := &recordingSink{}
	invalidator := &recordingInvalidator{}
	env := &policyTestEnv{deps: deps, k: k, sink: sink, inval: invalidator, jar: map[string]string{}, db: db}
	env.server = httptest.NewServer(k.Handler())
	t.Cleanup(env.server.Close)
	return env
}

func (e *policyTestEnv) mountInspection(t *testing.T) *InspectionStore {
	store, err := NewInspectionStore(e.db, nil, nil, e.inval)
	if err != nil {
		t.Fatal(err)
	}
	(&InspectionDeps{Store: store, Auth: e.deps, Sink: e.sink}).Mount(e.k)
	return store
}

func (e *policyTestEnv) mountExternal(t *testing.T) *ExternalStore {
	store, err := NewExternalStore(e.db, nil, nil, e.inval, "test-crypto-secret")
	if err != nil {
		t.Fatal(err)
	}
	(&ExternalDeps{Store: store, Auth: e.deps, Sink: e.sink}).Mount(e.k)
	return store
}

func dataSlice(t *testing.T, payload map[string]any) []any {
	t.Helper()
	data, ok := payload["data"].([]any)
	if !ok {
		t.Fatalf("missing data array: %v", payload)
	}
	return data
}

func (e *policyTestEnv) do(t *testing.T, method, path, body string) (int, map[string]any, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	e.mu.Lock()
	for name, value := range e.jar {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	e.mu.Unlock()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	for _, c := range response.Cookies() {
		if c.Value != "" {
			e.jar[c.Name] = c.Value
		} else {
			delete(e.jar, c.Name)
		}
	}
	e.mu.Unlock()
	raw, _ := io.ReadAll(response.Body)
	response.Body.Close()
	var payload map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &payload)
	}
	return response.StatusCode, payload, response.Header
}

func (e *policyTestEnv) login(t *testing.T, username, password, role string) string {
	t.Helper()
	created, err := e.deps.Accounts.Create(context.Background(), authsys.CreateInput{MustChangePassword: &mustChangeFalse,
		Username: username, DisplayName: username + "_name", Password: password, Role: role,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, payload, _ := e.do(t, http.MethodPost, "/__aisys__/api/auth/login",
		`{"username":"`+username+`","password":"`+password+`"}`)
	if code != http.StatusOK {
		t.Fatalf("login failed: %d %v", code, payload)
	}
	return created.ID
}

func (e *policyTestEnv) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := e.db.Exec(fixtureBind(statement), args...); err != nil {
		t.Fatal(err)
	}
}

func (e *policyTestEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := e.db.QueryRow(fixtureBind(query), args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func boolPtr(v bool) *bool { return &v }

func dataMap(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	data, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("missing data object: %v", payload)
	}
	return data
}

// localizedBadRequest mirrors the gateway boundary contract: non-CJK issue
// messages (zod v3 defaults) are rewritten to the status default by
// localizeSystemErrorMessage, same as Node.
const localizedBadRequest = "请求参数无效"

func assertProtocolPolicy(t *testing.T, row map[string]any) {
	t.Helper()
	for _, key := range []string{"scopeType", "providerCode", "providerName"} {
		if _, ok := row[key]; ok {
			t.Fatalf("retired field %s in %+v", key, row)
		}
	}
	if row["protocolCode"] == "" || row["protocolCode"] == nil {
		t.Fatalf("missing protocol: %+v", row)
	}
}

func TestInspectionListProtocolDefaults(t *testing.T) {
	env := newPolicyTestEnv(t)
	env.mountInspection(t)
	env.login(t, "root", "root-pass", "super_admin")

	code, list, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies", "")
	if code != 200 {
		t.Fatalf("list: %d %v", code, list)
	}
	result := dataMap(t, list)
	defaults, ok := result["defaultRules"].([]any)
	if !ok || len(defaults) != len(systemDefaultRules) {
		t.Fatalf("default rules: %v", result)
	}
	first := defaults[0].(map[string]any)
	if first["id"] != "default_openai_transient_precommit_error" || first["defaultRule"] != true ||
		first["editable"] != false || first["priority"] != float64(0) {
		t.Fatalf("first default rule: %v", first)
	}
	if _, hasUpdatedAt := first["updatedAt"]; hasUpdatedAt {
		t.Fatalf("default rule must omit updatedAt: %v", first)
	}
	wantNames := map[string]string{"default_gpt_cyber_policy": "OpenAI cyber_policy", "default_gpt_upstream_error": "OpenAI 上游限流/过载错误"}
	for _, item := range defaults {
		rule := item.(map[string]any)
		assertProtocolPolicy(t, rule)
		id := rule["id"].(string)
		if name, ok := wantNames[id]; ok {
			if rule["name"] != name || rule["protocolCode"] != "openai" {
				t.Fatalf("wrong protocol default: %+v", rule)
			}
			delete(wantNames, id)
		}
	}
	if len(wantNames) > 0 {
		t.Fatalf("missing protocol defaults: %+v", wantNames)
	}
	if policies, ok := result["policies"].([]any); !ok || len(policies) != 0 {
		t.Fatalf("policies must start empty: %v", result["policies"])
	}

	code, _, _ = env.do(t, http.MethodGet, inspectionPrefix+"/provider-options?protocolCode=openai&scopeType=provider", "")
	if code != http.StatusNotFound {
		t.Fatalf("retired provider options status: %d", code)
	}
}

func TestInspectionLegacyPolicyProjectionAndEdit(t *testing.T) {
	env := newPolicyTestEnv(t)
	env.mountInspection(t)
	env.login(t, "root", "root-pass", "super_admin")
	const version = "2026-01-01T00:00:00.000Z"
	env.exec(t, `INSERT INTO response_inspection_policies
        (id,name,enabled,priority,scope_type,protocol_code,provider_code,match_json,action,created_at,updated_at)
        VALUES ('rip_legacy','旧规则',1,13,'provider','openai','gpt','{"errorCodes":["server_error"]}','observe',?,?)`, version, version)
	code, list, _ := env.do(t, http.MethodGet, inspectionPrefix, "")
	policies := dataMap(t, list)["policies"].([]any)
	if code != 200 || len(policies) != 1 {
		t.Fatalf("legacy list: %d %+v", code, list)
	}
	assertProtocolPolicy(t, policies[0].(map[string]any))
	path := inspectionPrefix + "/rip_legacy"
	code, detail, _ := env.do(t, http.MethodGet, path, "")
	row := dataMap(t, detail)
	assertProtocolPolicy(t, row)
	if code != 200 || row["id"] != "rip_legacy" || row["protocolCode"] != "openai" || row["updatedAt"] != version || row["match"].(map[string]any)["errorCodes"].([]any)[0] != "server_error" {
		t.Fatalf("legacy detail: %d %+v", code, detail)
	}
	code, noop, _ := env.do(t, http.MethodPatch, path, `{"name":"旧规则","expectedUpdatedAt":"`+version+`"}`)
	if code != 200 || dataMap(t, noop)["updatedAt"] != version || env.inval.has("response_inspection_policy_updated") || env.sink.has("response_inspection_policies.update") ||
		env.count(t, `SELECT COUNT(*) FROM response_inspection_policies WHERE id='rip_legacy' AND scope_type='provider' AND provider_code='gpt'`) != 1 {
		t.Fatalf("no-op changed legacy row: %d %+v", code, noop)
	}
	code, updated, _ := env.do(t, http.MethodPatch, path, `{"name":"新规则","expectedUpdatedAt":"`+version+`"}`)
	saved := dataMap(t, updated)
	assertProtocolPolicy(t, saved)
	if code != 200 || saved["id"] != "rip_legacy" || saved["updatedAt"] == version || !env.inval.has("response_inspection_policy_updated") ||
		env.count(t, `SELECT COUNT(*) FROM response_inspection_policies WHERE id='rip_legacy' AND scope_type='protocol' AND provider_code IS NULL
        AND priority=13 AND enabled=1 AND name='新规则' AND protocol_code='openai' AND action='observe' AND match_json='{"errorCodes":["server_error"]}'`) != 1 {
		t.Fatalf("failed to normalize legacy row: %d %+v", code, updated)
	}
}

func TestInspectionCreateAndDetail(t *testing.T) {
	env := newPolicyTestEnv(t)
	env.mountInspection(t)
	env.login(t, "root", "root-pass", "super_admin")

	body := `{"name":"策略A","protocolCode":"openai","priority":7,` +
		`"match":{"errorCodes":["server_error","server_error"]},"action":"retry_next_account","notes":"备注"}`
	code, created, _ := env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies", body)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	overview := dataMap(t, created)
	assertProtocolPolicy(t, overview)
	policyID := overview["id"].(string)
	if !strings.HasPrefix(policyID, "rip_") {
		t.Fatalf("policy id: %v", overview)
	}
	if overview["defaultRule"] != false || overview["editable"] != true || overview["protocolCode"] != "openai" ||
		overview["priority"] != float64(7) || overview["action"] != "retry_next_account" {
		t.Fatalf("create overview: %v", overview)
	}

	// Identical payload → guarded duplicate (409).
	code, duplicate, _ := env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies", body)
	if code != http.StatusConflict {
		t.Fatalf("duplicate create: %d %v", code, duplicate)
	}

	// Default rules are matched before DB rows.
	code, defaultDetail, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies/default_openai_error_object", "")
	detail := dataMap(t, defaultDetail)
	if code != 200 || detail["name"] != "OpenAI error 对象" || detail["notes"] == "" {
		t.Fatalf("default detail: %d %v", code, defaultDetail)
	}

	code, row, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies/"+policyID, "")
	rowDetail := dataMap(t, row)
	assertProtocolPolicy(t, rowDetail)
	match := rowDetail["match"].(map[string]any)
	if code != 200 || rowDetail["name"] != "策略A" || rowDetail["notes"] != "备注" {
		t.Fatalf("detail: %d %v", code, row)
	}
	errorCodes := match["errorCodes"].([]any)
	if len(errorCodes) != 1 || errorCodes[0] != "server_error" {
		t.Fatalf("match must dedupe items: %v", match)
	}

	code, missing, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies/rip_missing", "")
	if code != http.StatusNotFound || missing["message"] != "响应检查策略不存在" {
		t.Fatalf("missing detail: %d %v", code, missing)
	}

	// Validation matrix. Non-CJK issue messages (zod v3 defaults) are
	// localized to the status default by the gateway boundary, exactly like
	// Node's localizeSystemErrorMessage.
	cases := []struct {
		name    string
		body    string
		status  int
		message string
	}{
		{"missing name", `{"scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"observe"}`, 400, localizedBadRequest},
		{"empty name", `{"name":"  ","scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"observe"}`, 400, "规则名称不能为空"},
		{"unknown key", `{"name":"ok","scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"observe","bogus":1}`, 400, localizedBadRequest},
		{"protocol binds provider", `{"name":"ok","scopeType":"protocol","protocolCode":"openai","providerCode":"gpt","match":{"errorCodes":["x"]},"action":"observe"}`, 400, "响应检查策略不能绑定供应商"},
		{"provider missing provider", `{"name":"ok","scopeType":"provider","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"observe"}`, 400, "响应检查策略只支持按协议配置"},
		{"legacy provider restriction", `{"name":"ok","scopeType":"provider","protocolCode":"anthropic","providerCode":"gpt","match":{"errorCodes":["x"]},"action":"observe"}`, 400, "响应检查策略只支持按协议配置"},
		{"no matcher", `{"name":"ok","scopeType":"protocol","protocolCode":"openai","match":{},"action":"observe"}`, 400, "至少需要填写一个匹配条件"},
		{"bad protocol", `{"name":"ok","scopeType":"protocol","protocolCode":"ollama","match":{"errorCodes":["x"]},"action":"observe"}`, 400, localizedBadRequest},
		{"bad action", `{"name":"ok","scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"explode"}`, 400, localizedBadRequest},
		{"unknown client profile", `{"name":"ok","scopeType":"protocol","protocolCode":"openai","match":{"clientProfiles":["unknown"]},"action":"observe"}`, 400, localizedBadRequest},
	}
	for _, tc := range cases {
		code, payload, _ := env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies", tc.body)
		if code != tc.status || payload["message"] != tc.message {
			t.Fatalf("%s: %d %v (want %d %s)", tc.name, code, payload, tc.status, tc.message)
		}
	}

	if !env.sink.has("response_inspection_policies.create") {
		t.Fatalf("operation log actions: %v", env.sink.actions())
	}
	if !env.inval.has("response_inspection_policy_created") {
		t.Fatalf("invalidation reasons: %v", env.inval.reasons)
	}
}

func TestInspectionPatchLifecycle(t *testing.T) {
	env := newPolicyTestEnv(t)
	store := env.mountInspection(t)
	env.login(t, "root", "root-pass", "super_admin")

	code, created, _ := env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies",
		`{"name":"策略P","scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["a"]},"action":"observe"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	policyID := dataMap(t, created)["id"].(string)
	code, detail, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies/"+policyID, "")
	updatedAt := dataMap(t, detail)["updatedAt"].(string)

	// No-op patch: same normalized values.
	code, noop, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID,
		`{"expectedUpdatedAt":"`+updatedAt+`","name":"策略P","match":{"errorCodes":["a","a"]}}`)
	if code != 200 || dataMap(t, noop)["name"] != "策略P" {
		t.Fatalf("noop patch: %d %v", code, noop)
	}
	if env.sink.has("response_inspection_policies.update") {
		t.Fatalf("noop patch must not log: %v", env.sink.actions())
	}

	// Real update.
	code, updated, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID,
		`{"expectedUpdatedAt":"`+updatedAt+`","name":"策略P2","priority":42,"notes":null}`)
	if code != 200 || dataMap(t, updated)["name"] != "策略P2" || dataMap(t, updated)["priority"] != float64(42) {
		t.Fatalf("patch: %d %v", code, updated)
	}
	nextUpdatedAt := dataMap(t, updated)["updatedAt"].(string)
	if nextUpdatedAt == updatedAt {
		t.Fatal("patch must bump updatedAt")
	}
	if _, hasNotes := dataMap(t, updated)["notes"]; hasNotes {
		t.Fatalf("cleared notes must be omitted: %v", updated)
	}
	code, after, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies/"+policyID, "")
	if _, hasNotes := dataMap(t, after)["notes"]; hasNotes {
		t.Fatalf("notes must be cleared: %v", after)
	}

	// Stale version → 409.
	code, stale, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID,
		`{"expectedUpdatedAt":"`+updatedAt+`","name":"late"}`)
	if code != http.StatusConflict || stale["message"] != "响应检查策略已被其他操作更新，请刷新后重试" {
		t.Fatalf("stale patch: %d %v", code, stale)
	}

	// Missing/blank expectedUpdatedAt → "Required"; no fields → refine issue.
	code, missing, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID, `{"name":"x"}`)
	if code != http.StatusBadRequest || missing["message"] != localizedBadRequest {
		t.Fatalf("missing version: %d %v", code, missing)
	}
	code, noFields, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID,
		`{"expectedUpdatedAt":"`+nextUpdatedAt+`"}`)
	if code != http.StatusBadRequest || noFields["message"] != "至少需要提交一个变化字段" {
		t.Fatalf("no fields: %d %v", code, noFields)
	}
	code, badVersion, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID,
		`{"expectedUpdatedAt":"2026-01-01T00:00:00","name":"x"}`)
	if code != http.StatusBadRequest || badVersion["message"] != "响应检查策略版本无效" {
		t.Fatalf("bad version: %d %v", code, badVersion)
	}

	// Unknown id → 404.
	code, notFound, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/rip_nope",
		`{"expectedUpdatedAt":"`+nextUpdatedAt+`","name":"x"}`)
	if code != http.StatusNotFound || notFound["message"] != "响应检查策略不存在" {
		t.Fatalf("unknown patch: %d %v", code, notFound)
	}

	// Reject old vendor-restricted writes instead of widening them silently.
	code, membership, _ := env.do(t, http.MethodPatch, "/__aisys__/api/response-inspection-policies/"+policyID,
		`{"expectedUpdatedAt":"`+nextUpdatedAt+`","scopeType":"provider","providerCode":"qwen"}`)
	if code != http.StatusBadRequest || membership["message"] != "响应检查策略只支持按协议配置" {
		t.Fatalf("membership: %d %v", code, membership)
	}
	if !env.sink.has("response_inspection_policies.update") {
		t.Fatalf("operation log actions: %v", env.sink.actions())
	}
	if !env.inval.has("response_inspection_policy_updated") {
		t.Fatalf("invalidation reasons: %v", env.inval.reasons)
	}

	// Store-level capacity guard (100 management rows).
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for i := 0; i < maxManagementResponseInspectionPolicies; i++ {
		env.exec(t, `INSERT INTO response_inspection_policies (id, name, enabled, priority, scope_type, protocol_code, provider_code, match_json, action, notes, created_at, updated_at)
			VALUES (?, ?, 1, 100, 'protocol', 'openai', NULL, '{"errorCodes":["x"]}', 'observe', NULL, ?, ?)`,
			fmt.Sprintf("rip_seed_%d", i), fmt.Sprintf("seed-%d", i), now, now)
	}
	code, capacity, _ := env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies",
		`{"name":"overflow","scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"observe"}`)
	if code != http.StatusBadRequest || capacity["message"] != "响应检查策略最多允许 100 条" {
		t.Fatalf("capacity: %d %v", code, capacity)
	}
	_ = store
}

func TestInspectionDeleteAndPermissions(t *testing.T) {
	env := newPolicyTestEnv(t)
	env.mountInspection(t)
	// Non-admin surfaces are refused; do the user checks before switching to
	// the admin session (the cookie jar keeps a single session).
	env.login(t, "alice", "alice-pass", "user")
	code, forbidden, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies", "")
	if code != http.StatusForbidden || forbidden["message"] != "需要管理员权限" {
		t.Fatalf("user list: %d %v", code, forbidden)
	}
	code, _, _ = env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies",
		`{"name":"x","scopeType":"protocol","protocolCode":"openai","match":{"errorCodes":["x"]},"action":"observe"}`)
	if code != http.StatusForbidden {
		t.Fatalf("user create: %d", code)
	}

	env.login(t, "root", "root-pass", "super_admin")
	code, created, _ := env.do(t, http.MethodPost, "/__aisys__/api/response-inspection-policies",
		`{"name":"doomed","scopeType":"protocol","protocolCode":"openai","match":{"jsonPathsExists":["error"]},"action":"retry_no_avoidance"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, created)
	}
	policyID := dataMap(t, created)["id"].(string)

	code, deleted, _ := env.do(t, http.MethodDelete, "/__aisys__/api/response-inspection-policies/"+policyID, "")
	if code != 200 || dataMap(t, deleted)["deleted"] != true {
		t.Fatalf("delete: %d %v", code, deleted)
	}
	// An identical repeat hits the mutation guard (Node parity: dedupe 409
	// before the handler runs).
	code, repeated, _ := env.do(t, http.MethodDelete, "/__aisys__/api/response-inspection-policies/"+policyID, "")
	if code != http.StatusConflict || repeated["message"] == "" {
		t.Fatalf("repeat delete must hit the guard: %d %v", code, repeated)
	}
	code, gone, _ := env.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies/"+policyID, "")
	if code != http.StatusNotFound || gone["message"] != "响应检查策略不存在" {
		t.Fatalf("after delete: %d %v", code, gone)
	}
	if env.count(t, `SELECT COUNT(*) FROM response_inspection_policies WHERE id = ?`, policyID) != 0 {
		t.Fatal("row must be hard deleted")
	}
	if !env.sink.has("response_inspection_policies.delete") {
		t.Fatalf("operation log actions: %v", env.sink.actions())
	}
	if !env.inval.has("response_inspection_policy_deleted") {
		t.Fatalf("invalidation reasons: %v", env.inval.reasons)
	}

	// Anonymous access is refused.
	fresh := newPolicyTestEnv(t)
	fresh.mountInspection(t)
	code, anonymous, _ := fresh.do(t, http.MethodGet, "/__aisys__/api/response-inspection-policies", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("anonymous list: %d %v", code, anonymous)
	}
}
