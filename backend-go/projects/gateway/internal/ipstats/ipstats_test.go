package ipstats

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

func (s *recordingSink) list() []authsys.OperationLogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]authsys.OperationLogEntry(nil), s.entries...)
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

type testEnv struct {
	deps   *authsys.Deps
	k      *kernel.Kernel
	server *httptest.Server
	jar    map[string]string
	mu     sync.Mutex
	sink   *recordingSink
	inval  *recordingInvalidator
	db     *sql.DB
	store  *Store
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	db := newIPStatsPGDatabase(t)
	if _, err := db.Exec(fixtureBind(`INSERT INTO system_settings (system_account_id, key, value_json, updated_at) VALUES ('sys_admin', 'usageStatsTimezone', '"UTC"', $1)`), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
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
	sink := &recordingSink{}
	invalidator := &recordingInvalidator{}
	store, err := NewStore(db, nil, nil, invalidator, nil)
	if err != nil {
		t.Fatal(err)
	}
	k := kernel.New(kernel.Options{CompressionDisabled: true})
	deps.MountAuth(k, "lax", false)
	(&Deps{Store: store, Auth: deps, Sink: sink}).Mount(k)
	server := httptest.NewServer(k.Handler())
	t.Cleanup(server.Close)
	return &testEnv{deps: deps, k: k, server: server, jar: map[string]string{}, sink: sink, inval: invalidator, db: db, store: store}
}

func (e *testEnv) do(t *testing.T, method, path, body string) (int, map[string]any) {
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
	return response.StatusCode, payload
}

func (e *testEnv) login(t *testing.T, username, password, role string) string {
	t.Helper()
	created, err := e.deps.Accounts.Create(context.Background(), authsys.CreateInput{MustChangePassword: &mustChangeFalse,
		Username: username, DisplayName: username + "_name", Password: password, Role: role,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, payload := e.do(t, http.MethodPost, "/__aisys__/api/auth/login",
		`{"username":"`+username+`","password":"`+password+`"}`)
	if code != http.StatusOK {
		t.Fatalf("login failed: %d %v", code, payload)
	}
	return created.ID
}

func (e *testEnv) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := e.db.Exec(fixtureBind(statement), args...); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) count(t *testing.T, query string, args ...any) int {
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

func (e *testEnv) insertRegistry(t *testing.T, ipHash, ip string, lastSeen time.Time) {
	t.Helper()
	now := lastSeen.Format("2006-01-02T15:04:05.000Z07:00")
	e.exec(t, `INSERT INTO client_ip_registry (ip_hash, bucket_no, aggregate_ip_key, client_ip, ip_version, first_seen_at, last_seen_at, created_at, updated_at)
		VALUES (?, 0, ?, ?, 4, ?, ?, ?, ?)`, ipHash, ip, ip, now, now, now, now)
}

func (e *testEnv) insertWindow(t *testing.T, ipHash string, startDate, endDate string, requestCount int) {
	t.Helper()
	e.exec(t, `INSERT INTO client_ip_usage_range_windows (ip_hash, start_date, end_date, request_count, success_count, error_count,
		input_tokens, output_tokens, total_cost_usd, active_days, last_used_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, 100, 200, 0.5, 1, ?, ?)`,
		ipHash, startDate, endDate, requestCount, requestCount, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
}

func (e *testEnv) markWindowReady(t *testing.T, startDate, endDate string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	e.exec(t, `INSERT INTO stats_job_state (scope_type, scope_id, job_name, last_success_at, updated_at)
		VALUES ('client_ip_range_window', ?, 'client_ip_range_window_refresh', ?, ?)
		ON CONFLICT(scope_type, scope_id, job_name) DO UPDATE SET last_success_at = excluded.last_success_at, updated_at = excluded.updated_at`,
		startDate+":"+endDate, now, now)
}

func todayKey() string { return time.Now().UTC().Format("2006-01-02") }

const (
	listPath   = "/__aisys__/api/ip-stats"
	policyPath = "/__aisys__/api/ip-stats/%s/%s"
	testHashA  = "aaaa" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testHashB  = "bbbb" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testHashC  = "cccc" + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	testHashD  = "dddd" + "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

func TestIPStatsListAuthAndEmpty(t *testing.T) {
	env := newTestEnv(t)

	code, payload := env.do(t, http.MethodGet, listPath, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("anonymous list: %d %v", code, payload)
	}
	env.login(t, "user", "user-pass", "user")
	code, payload = env.do(t, http.MethodGet, listPath, "")
	if code != http.StatusForbidden {
		t.Fatalf("user list: %d %v", code, payload)
	}
	env.login(t, "root", "root-pass", "super_admin")
	code, payload = env.do(t, http.MethodGet, listPath, "")
	if code != http.StatusOK {
		t.Fatalf("admin list: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	items, ok := data["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("expected empty items, got %v", data["items"])
	}
	if data["page"] != float64(1) || data["pageSize"] != float64(20) ||
		data["hasMore"] != false || data["pageUpperBound"] != float64(0) || data["rangeReady"] != false {
		t.Fatalf("unexpected pagination payload: %v", data)
	}
	searchRange := data["range"].(map[string]any)
	today := todayKey()
	if searchRange["startDate"] != today || searchRange["endDate"] != today ||
		searchRange["days"] != float64(1) || searchRange["maxDays"] != float64(31) {
		t.Fatalf("unexpected range: %v", searchRange)
	}
}

func TestIPStatsListRowsFiltersSortPagination(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	today := todayKey()
	now := time.Now().UTC()
	env.insertRegistry(t, testHashA, "1.2.3.4", now)
	env.insertRegistry(t, testHashB, "5.6.7.8", now.Add(-48*time.Hour))
	env.insertRegistry(t, testHashC, "9.9.9.9", now.Add(-1*time.Hour))
	env.insertRegistry(t, testHashD, "5.6.7.9", now)
	env.insertWindow(t, testHashD, today, today, 0) // 仍有 300 Token。
	env.insertWindow(t, testHashA, today, today, 10)
	env.insertWindow(t, testHashB, today, today, 5)
	env.markWindowReady(t, today, today)

	// 缺少窗口行的 C 和零请求的 D 都不参与排序和分页。
	code, payload := env.do(t, http.MethodGet, listPath, "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["rangeReady"] != true {
		t.Fatalf("expected rangeReady, got %v", data)
	}
	items := data["items"].([]any)
	if len(items) != 2 || items[1].(map[string]any)["ipHash"] != testHashB {
		t.Fatalf("expected A and B, got %v", items)
	}
	first := items[0].(map[string]any)
	if first["ipHash"] != testHashA || first["status"] != "normal" {
		t.Fatalf("unexpected first row: %v", first)
	}
	usage := first["rangeUsage"].(map[string]any)
	if usage["requestCount"] != float64(10) || usage["errorRate"] != float64(0) ||
		usage["totalTokens"] != float64(300) || usage["totalCost"] != float64(0.5) {
		t.Fatalf("unexpected usage: %v", usage)
	}
	if first["lastSeenAt"] == nil {
		t.Fatalf("expected registry lastSeenAt on row: %v", first)
	}

	// Policy labels: blacklist wins over allowlist.
	env.exec(t, `INSERT INTO client_ip_policies (id, ip_hash, policy_type, status, created_by_system_account_id, created_at, updated_at)
		VALUES ('p_b', ?, 'blacklist', 'active', 'admin', ?, ?)`, testHashB, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	env.exec(t, `INSERT INTO client_ip_policies (id, ip_hash, policy_type, status, created_by_system_account_id, created_at, updated_at)
		VALUES ('p_a', ?, 'allowlist', 'active', 'admin', ?, ?)`, testHashA, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	code, payload = env.do(t, http.MethodGet, listPath+"?status=blacklisted", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["ipHash"] != testHashB {
		t.Fatalf("blacklisted filter: %d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodGet, listPath+"?status=allowlisted", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["ipHash"] != testHashA {
		t.Fatalf("allowlisted filter: %d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodGet, listPath+"?status=normal", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 0 {
		t.Fatalf("normal filter: %d %v", code, payload)
	}

	// Keyword prefix on client_ip.
	code, payload = env.do(t, http.MethodGet, listPath+"?keyword=5.6", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["ipHash"] != testHashB {
		t.Fatalf("keyword filter: %d %v", code, payload)
	}

	// Ascending request sort.
	code, payload = env.do(t, http.MethodGet, listPath+"?sortField=requestCount&sortOrder=asc", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 2 || items[0].(map[string]any)["ipHash"] != testHashB {
		t.Fatalf("requestCount asc: %d %v", code, payload)
	}

	// lastUsedAt global sort uses registry.last_seen_at.
	code, payload = env.do(t, http.MethodGet, listPath+"?sortField=lastUsedAt&sortOrder=desc", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 2 || items[0].(map[string]any)["ipHash"] != testHashA || items[1].(map[string]any)["ipHash"] != testHashB {
		t.Fatalf("lastUsedAt desc order: %v", items)
	}

	for i, hash := range []string{testHashB, testHashA} {
		path := fmt.Sprintf("%s?status=all&sortField=requestCount&sortOrder=asc&pageSize=1&page=%d", listPath, i+1)
		code, payload = env.do(t, http.MethodGet, path, "")
		data = dataMap(t, payload)
		items = data["items"].([]any)
		if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["ipHash"] != hash ||
			data["hasMore"] != (i == 0) || data["pageUpperBound"] != float64(2) {
			t.Fatalf("page %d: %v", i+1, data)
		}
	}

	// Invalid query contracts.
	for _, query := range []string{
		"?page=0", "?page=abc", "?pageSize=0", "?pageSize=101", "?pageSize=",
		"?status=bogus", "?sortField=bogus", "?sortOrder=sideways", "?page=1&page=2",
	} {
		code, payload = env.do(t, http.MethodGet, listPath+query, "")
		if code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s: %d %v", query, code, payload)
		}
		if payload["message"] != "IP 统计参数无效" {
			t.Fatalf("expected contract message for %s: %v", query, payload)
		}
	}
}

func TestIPStatsListWindowAndPolicyVisibility(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	start := addDateKey(today, -6)
	env.insertRegistry(t, testHashA, "203.0.113.1", now)
	env.insertRegistry(t, testHashB, "203.0.113.2", now)
	env.insertWindow(t, testHashA, start, today, 1)
	env.exec(t, `UPDATE client_ip_usage_range_windows SET success_count = 0, error_count = 1 WHERE ip_hash = ?`, testHashA)
	env.markWindowReady(t, today, today)
	env.markWindowReady(t, start, today)

	check := func(query string, ready bool, hashes ...string) []any {
		t.Helper()
		code, payload := env.do(t, http.MethodGet, listPath+"?"+query, "")
		data := dataMap(t, payload)
		items, ok := data["items"].([]any)
		if code != http.StatusOK || !ok || data["rangeReady"] != ready || len(items) != len(hashes) {
			t.Fatalf("%s: %d %v", query, code, data)
		}
		for i, hash := range hashes {
			if items[i].(map[string]any)["ipHash"] != hash {
				t.Fatalf("%s: %v", query, items)
			}
		}
		return items
	}
	week := "startDate=" + start + "&endDate=" + today + "&"
	check("status=normal", true)
	check(week+"status=normal", true, testHashA) // 只有失败请求也应展示。
	stamp := now.Format(time.RFC3339Nano)
	env.exec(t, `INSERT INTO client_ip_policies (id, ip_hash, policy_type, status, created_by_system_account_id, created_at, updated_at)
		VALUES ('p_a', ?, 'blacklist', 'active', 'admin', ?, ?), ('p_b', ?, 'allowlist', 'active', 'admin', ?, ?)`,
		testHashA, stamp, stamp, testHashB, stamp, stamp)
	check(week+"status=all", true, testHashA)
	check(week+"status=normal", true)
	checkPolicies := func(prefix string, ready bool) {
		t.Helper()
		check(prefix+"status=all", ready)
		check(prefix+"status=normal", ready)
		for status, hash := range map[string]string{StatusBlacklisted: testHashA, StatusAllowlisted: testHashB} {
			row := check(prefix+"status="+status, ready, hash)[0].(map[string]any)
			usage := row["rangeUsage"].(map[string]any)
			if row["status"] != status || usage["requestCount"] != float64(0) || usage["totalTokens"] != float64(0) || usage["lastUsedAt"] != nil {
				t.Fatalf("%s: %v", status, row)
			}
		}
	}
	checkPolicies("", true)
	env.insertWindow(t, testHashB, today, today, 1)
	check("status=all", true, testHashB)
	check("status=allowlisted", true, testHashB)
	env.exec(t, `INSERT INTO client_ip_range_window_dirty_ips (ip_hash, generation, first_dirty_at, updated_at) VALUES (?, 1, ?, ?)`, testHashA, stamp, stamp)
	checkPolicies(week, false)
}

func TestIPStatsPolicyLifecycle(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.insertRegistry(t, testHashA, "1.2.3.4", time.Now().UTC())

	// blacklist with a day duration.
	code, payload := env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "blacklist"),
		`{"reason":" 滥用 ","durationDays":1}`)
	if code != http.StatusOK {
		t.Fatalf("blacklist: %d %v", code, payload)
	}
	created := dataMap(t, payload)
	if created["policyType"] != "blacklist" || created["status"] != "active" || created["reason"] != "滥用" {
		t.Fatalf("blacklist payload: %v", created)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, created["expiresAt"].(string))
	if err != nil || time.Until(expiresAt) < 23*time.Hour || time.Until(expiresAt) > 25*time.Hour {
		t.Fatalf("unexpected expiresAt: %v", created["expiresAt"])
	}
	if created["createdBySystemAccountId"] != adminID {
		t.Fatalf("unexpected actor: %v", created)
	}
	if env.count(t, `SELECT COUNT(*) FROM client_ip_policies WHERE ip_hash = ? AND status = 'active'`, testHashA) != 1 {
		t.Fatal("expected one active policy")
	}

	// allowlist replaces the active blacklist without a manual unblock
	// (Node replacement semantics inside one transaction).
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "allowlist"), `{"reason":"trust"}`)
	if code != http.StatusOK {
		t.Fatalf("allowlist: %d %v", code, payload)
	}
	created = dataMap(t, payload)
	if created["policyType"] != "allowlist" || created["status"] != "active" {
		t.Fatalf("allowlist payload: %v", created)
	}
	if env.count(t, `SELECT COUNT(*) FROM client_ip_policies WHERE ip_hash = ? AND status = 'active' AND policy_type = 'allowlist'`, testHashA) != 1 {
		t.Fatal("expected one active allowlist")
	}
	if env.count(t, `SELECT COUNT(*) FROM client_ip_policies WHERE policy_type = 'blacklist' AND disabled_reason = '被新的白名单策略替换'`) != 1 {
		t.Fatal("expected the blacklist to be disabled by the allowlist replacement")
	}

	// unallowlist -> 1, then 0 (second run finds no active policy; the
	// fingerprint changes with the reason so the mutation guard lets it
	// through, exactly like the W6 real smoke's per-attempt reasons).
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "unallowlist"), `{}`)
	if code != http.StatusOK || dataMap(t, payload)["disabledCount"] != float64(1) {
		t.Fatalf("unallowlist: %d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "unallowlist"), `{"reason":"retry"}`)
	if code != http.StatusOK || dataMap(t, payload)["disabledCount"] != float64(0) {
		t.Fatalf("second unallowlist: %d %v", code, payload)
	}

	// unblock with no active blacklist also succeeds with 0.
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "unblock"), `{"reason":"calm"}`)
	if code != http.StatusOK || dataMap(t, payload)["disabledCount"] != float64(0) {
		t.Fatalf("unblock: %d %v", code, payload)
	}

	// blacklist on an unknown registry hash -> 400 IP 不存在.
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashD, "blacklist"), `{}`)
	if code != http.StatusBadRequest || payload["message"] != "IP 不存在" {
		t.Fatalf("unknown hash blacklist: %d %v", code, payload)
	}

	// Body contracts.
	for _, body := range []string{
		`{"durationMinutes":1,"durationDays":2}`,
		`{"durationMinutes":0}`,
		`{"durationMinutes":525601}`,
		`{"durationDays":0}`,
		`{"durationDays":3651}`,
		`{"durationMinutes":"30"}`,
		`{"reason":null}`,
		`{"unknownField":1}`,
		`{"reason":"` + strings.Repeat("长", 501) + `"}`,
	} {
		code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "blacklist"), body)
		if code != http.StatusBadRequest {
			t.Fatalf("expected 400 for body %s: %d %v", body, code, payload)
		}
	}
	// reason at the 500 UTF-16 code unit boundary is accepted.
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "allowlist"),
		`{"reason":"`+strings.Repeat("长", 500)+`"}`)
	if code != http.StatusOK {
		t.Fatalf("500-unit reason: %d %v", code, payload)
	}

	// Invalid path hashes.
	for _, hash := range []string{"short", strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, hash, "blacklist"), `{}`)
		if code != http.StatusBadRequest || payload["message"] != "IP 标识无效" {
			t.Fatalf("invalid hash %s: %d %v", hash, code, payload)
		}
	}

	// Writes stay admin-only.
	env.login(t, "user", "user-pass", "user")
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "blacklist"), `{}`)
	if code != http.StatusForbidden {
		t.Fatalf("user blacklist: %d %v", code, payload)
	}
}

func TestIPStatsExpiredPolicyAndDefaultSortContract(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	today := todayKey()
	now := time.Now().UTC()
	env.insertRegistry(t, testHashA, "1.2.3.4", now)
	env.insertWindow(t, testHashA, today, today, 1)
	env.markWindowReady(t, today, today)
	past := now.Add(-time.Hour).Format(time.RFC3339Nano)
	env.exec(t, `INSERT INTO client_ip_policies (id, ip_hash, policy_type, status, expires_at, created_by_system_account_id, created_at, updated_at)
		VALUES ('p_expired', ?, 'blacklist', 'active', ?, 'admin', ?, ?)`, testHashA, past, past, past)

	// An expired-but-active policy does not label the row blacklisted.
	code, payload := env.do(t, http.MethodGet, listPath+"?status=blacklisted", "")
	items := dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 0 {
		t.Fatalf("expired blacklist should not match the active filter: %d %v", code, payload)
	}

	code, payload = env.do(t, http.MethodGet, listPath+"?status=normal", "")
	items = dataMap(t, payload)["items"].([]any)
	if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["status"] != StatusNormal {
		t.Fatalf("expired blacklist should leave active IP normal: %d %v", code, payload)
	}

	// unblock still disables the expired active row (Node single UPDATE).
	code, payload = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "unblock"), `{}`)
	if code != http.StatusOK || dataMap(t, payload)["disabledCount"] != float64(1) {
		t.Fatalf("unblock expired: %d %v", code, payload)
	}
}

func TestIPStatsOperationLogAndInvalidation(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	env.insertRegistry(t, testHashA, "1.2.3.4", time.Now().UTC())

	code, _ := env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "blacklist"), `{"reason":"abuse","durationMinutes":30}`)
	if code != http.StatusOK {
		t.Fatalf("blacklist: %d", code)
	}
	code, _ = env.do(t, http.MethodPost, fmt.Sprintf(policyPath, testHashA, "unblock"), `{"reason":"done"}`)
	if code != http.StatusOK {
		t.Fatalf("unblock: %d", code)
	}

	entries := env.sink.list()
	if len(entries) != 2 {
		t.Fatalf("expected 2 operation log entries, got %d", len(entries))
	}
	created, disabled := entries[0], entries[1]
	if created.Module != "client_ip_stats" || created.Action != "blacklist" ||
		created.OperationKey != "client_ip_stats.blacklist" || created.ResourceType != "client_ip" ||
		created.ResourceID != testHashA || created.ResourceName != testHashA[:12] ||
		created.Mode != "admin" || created.Summary != "封禁 IP："+testHashA[:12] {
		t.Fatalf("unexpected create log: %+v", created)
	}
	changeFields := map[string]bool{}
	for _, change := range created.Changes {
		changeFields[change.Field] = true
	}
	if !changeFields["reason"] || !changeFields["policyType"] || !changeFields["duration"] || !changeFields["expiresAt"] {
		t.Fatalf("create log changes missing: %+v", created.Changes)
	}
	if disabled.Action != "unblock" || disabled.OperationKey != "client_ip_stats.unblock" ||
		disabled.Summary != "解除 IP 封禁："+testHashA[:12] {
		t.Fatalf("unexpected disable log: %+v", disabled)
	}
	disableFields := map[string]string{}
	for _, change := range disabled.Changes {
		disableFields[change.Field] = change.After + "|" + change.Before
	}
	if disableFields["disabledCount"] != "1|" {
		t.Fatalf("expected disabledCount=1 change: %+v", disabled.Changes)
	}
	if !env.inval.has("client_ip_policy_created") || !env.inval.has("client_ip_policies_disabled") {
		t.Fatalf("expected policy cache invalidations: %v", env.inval)
	}
}

func TestIPStatsMutationGuardDuplicates(t *testing.T) {
	env := newTestEnv(t)
	env.login(t, "root", "root-pass", "super_admin")
	env.insertRegistry(t, testHashC, "9.9.9.9", time.Now().UTC())
	path := fmt.Sprintf(policyPath, testHashC, "blacklist")
	code, _ := env.do(t, http.MethodPost, path, `{"reason":"guard"}`)
	if code != http.StatusOK {
		t.Fatalf("first blacklist: %d", code)
	}
	code, payload := env.do(t, http.MethodPost, path, `{"reason":"guard"}`)
	if code != http.StatusConflict {
		t.Fatalf("duplicate blacklist should hit the mutation guard: %d %v", code, payload)
	}
}

// TestNormalizeRangeAbsoluteClamp locks in the BUG-0175 D-43 fix: the range
// normalization clamps BOTH ends into the absolute [today-(maxRangeDays-1),
// today] window (Node normalizeAccountUsageStatsRange,
// usage-stats-helpers.ts:182-214) instead of anchoring the earliest bound at
// the requested end, which let historical ranges echo unclamped windows.
func TestNormalizeRangeAbsoluteClamp(t *testing.T) {
	location := time.UTC
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	today := "2026-09-06"
	earliest := "2026-08-07" // today - 30

	// Historical range clamps to the absolute window on both ends.
	got := normalizeRange("2026-01-01", "2026-01-31", now, location)
	if got.StartDate != earliest || got.EndDate != earliest || got.Days != 1 || got.MaxDays != 31 {
		t.Fatalf("historical range: %+v", got)
	}
	// Partially stale start clamps forward; fresh end stays.
	got = normalizeRange("2026-01-01", today, now, location)
	if got.StartDate != earliest || got.EndDate != today || got.Days != 31 {
		t.Fatalf("stale start range: %+v", got)
	}
	// Future dates clamp back to today.
	got = normalizeRange("2026-09-07", "2026-12-31", now, location)
	if got.StartDate != today || got.EndDate != today || got.Days != 1 {
		t.Fatalf("future range: %+v", got)
	}
	// Inverted input collapses onto the end.
	got = normalizeRange("2026-09-06", "2026-09-01", now, location)
	if got.StartDate != "2026-09-01" || got.EndDate != "2026-09-01" || got.Days != 1 {
		t.Fatalf("inverted range: %+v", got)
	}
	// Start inside the absolute window stays; the trailing length clamp keeps
	// start within maxRangeDays of the (valid) end.
	got = normalizeRange("2026-08-01", "2026-08-15", now, location)
	if got.StartDate != earliest || got.EndDate != "2026-08-15" || got.Days != 9 {
		t.Fatalf("relative window range: %+v", got)
	}
	// Missing/invalid dates fall back to the today key (unchanged fallback).
	got = normalizeRange("", "", now, location)
	if got.StartDate != today || got.EndDate != today || got.Days != 1 {
		t.Fatalf("default range: %+v", got)
	}
	got = normalizeRange("not-a-date", "2026-09-05", now, location)
	if got.StartDate != "2026-09-05" || got.EndDate != "2026-09-05" || got.Days != 1 {
		t.Fatalf("invalid start range: %+v", got)
	}
}
