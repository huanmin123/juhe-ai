package proxyprofiles

// 代理配置家族契约测试：选项合并、分页列表、创建（重名 409）、管理面
// PATCH（版本 CAS 409 / 连接字段变更重置检测状态 / 空补丁 no-op）、删除的
// 在用 409 与 204 前置（Node proxies.routes.ts + proxy.repository.ts）。

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/authsys"
)

// proxySchema 列型照抄 maintenance 生产业务 DDL 的 proxy_profiles
// （enabled boolean、时间列 timestamptz）；池三表用于 options/D1 夹具。
const proxySchema = `
	CREATE SCHEMA IF NOT EXISTS juhe_business;
	CREATE TABLE juhe_business.proxy_profiles (
		id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, name TEXT NOT NULL, description TEXT,
		type TEXT NOT NULL, host TEXT NOT NULL, port INTEGER NOT NULL, username TEXT,
		password_encrypted TEXT, enabled BOOLEAN NOT NULL DEFAULT true, test_status TEXT NOT NULL DEFAULT 'unknown',
		latency_ms INTEGER, outbound_ip TEXT, outbound_region TEXT, last_test_message TEXT,
		last_tested_at TIMESTAMPTZ, created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
		pool_health_status TEXT, pool_health_failure_streak INTEGER NOT NULL DEFAULT 0, pool_health_checked_at TIMESTAMPTZ);
	CREATE UNIQUE INDEX idx_proxy_profiles_name_unique ON juhe_business.proxy_profiles(name);
	CREATE TABLE juhe_business.proxy_pools (
		id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, name TEXT NOT NULL, description TEXT,
		strategy TEXT NOT NULL, enabled BOOLEAN NOT NULL DEFAULT true,
		created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL);
	CREATE TABLE juhe_business.proxy_pool_members (
		pool_id TEXT NOT NULL, proxy_profile_id TEXT NOT NULL, priority INTEGER NOT NULL,
		weight INTEGER NOT NULL DEFAULT 1, enabled BOOLEAN NOT NULL DEFAULT true,
		created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (pool_id, proxy_profile_id), UNIQUE (pool_id, priority));
	CREATE SEQUENCE IF NOT EXISTS juhe_business.account_proxy_lease_generation_seq;
	CREATE TABLE juhe_business.accounts (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, deleted_at TIMESTAMPTZ,
		proxy_pool_id TEXT REFERENCES juhe_business.proxy_pools(id) ON DELETE RESTRICT);
	CREATE TABLE juhe_business.account_proxy_leases (
		account_id TEXT PRIMARY KEY REFERENCES juhe_business.accounts(id) ON DELETE CASCADE,
		pool_id TEXT NOT NULL REFERENCES juhe_business.proxy_pools(id) ON DELETE RESTRICT,
		proxy_profile_id TEXT NOT NULL REFERENCES juhe_business.proxy_profiles(id) ON DELETE RESTRICT,
		generation BIGINT NOT NULL DEFAULT nextval('juhe_business.account_proxy_lease_generation_seq'),
		assignment_reason TEXT NOT NULL DEFAULT 'manual',
		assigned_at TIMESTAMPTZ NOT NULL,
		updated_at TIMESTAMPTZ NOT NULL,
		FOREIGN KEY (pool_id, proxy_profile_id) REFERENCES juhe_business.proxy_pool_members(pool_id, proxy_profile_id) ON DELETE RESTRICT);
`

type proxyFixture struct {
	store *Store
	db    *sql.DB
	sink  *recordingSink
	deps  *authsys.Deps
	now   time.Time
}

type recordingSink struct {
	entries []authsys.OperationLogEntry
}

func (s *recordingSink) Record(entry authsys.OperationLogEntry, r *http.Request) {
	s.entries = append(s.entries, entry)
}

func newProxyFixture(t *testing.T) *proxyFixture {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, proxySchema)
		return err
	})
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	sink := &recordingSink{}
	sequence := 0
	store, err := NewStore(Deps{
		DB:     db,
		Secret: "test-secret",
		Now:    func() time.Time { return now },
		NewID: func(prefix string) string {
			sequence++
			return prefix + "_test_" + strconv.Itoa(sequence)
		},
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	return &proxyFixture{store: store, db: db, sink: sink, now: now}
}

func (f *proxyFixture) auth(role string) *authsys.AuthContext {
	if role == "" {
		role = "admin"
	}
	return &authsys.AuthContext{SystemAccountID: "sys-admin-1", Username: "admin", DisplayName: "Admin", Role: role, SessionID: "s1"}
}

func TestProxyOptionsMergesWindowAndSelected(t *testing.T) {
	fixture := newProxyFixture(t)
	// D3 pool-only options：主窗口只列 enabled 池；selectedPoolIds 回填含停用池。
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_pools (id, system_account_id, name, strategy, enabled, created_at, updated_at) VALUES
		('pool-1', 'sa-1', 'Beta', 'round_robin', true, '2026-01-01', '2026-01-01'),
		('pool-2', 'sa-1', 'Alpha', 'round_robin', true, '2026-01-02', '2026-01-02'),
		('pool-3', 'sa-1', '停用池', 'weighted', false, '2026-01-03', '2026-01-03')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	options, err := fixture.store.ListPoolOptions(context.Background(), "", 50, []string{"pool-3"})
	if err != nil {
		t.Fatalf("options: %v", err)
	}
	if len(options) != 3 || options[0].ID != "pool-2" || options[1].ID != "pool-1" || options[2].ID != "pool-3" {
		t.Fatalf("options wrong: %#v", options)
	}
	if options[0].Kind != OptionKindPool || !options[0].Enabled || options[2].Enabled {
		t.Fatalf("pool option shape wrong: %#v", options)
	}
	// selectedPoolIds 契约：CSV / 非法键 / 上限 50。
	if _, message := parseSelectedPoolOptionIds(urlValuesOf(map[string][]string{"selectedPoolIds": {"a,b"}})); message != "代理选项 selectedPoolIds 无效" {
		t.Fatalf("csv selectedPoolIds not rejected: %q", message)
	}
	if _, message := parseSelectedPoolOptionIds(urlValuesOf(map[string][]string{"selectedPoolIds[0]": {"a"}})); message != "代理选项 selectedPoolIds 无效" {
		t.Fatalf("indexed selectedPoolIds not rejected: %q", message)
	}
	many := urlValuesOf(map[string][]string{})
	for index := 0; index < 50; index++ {
		many["selectedPoolIds[]"] = append(many["selectedPoolIds[]"], "id-"+strconv.Itoa(index))
	}
	if ids, message := parseSelectedPoolOptionIds(many); message != "" || len(ids) != 50 {
		t.Fatalf("50 ids should pass: %d %q", len(ids), message)
	}
	many["selectedPoolIds[]"] = append(many["selectedPoolIds[]"], "id-50")
	if _, message := parseSelectedPoolOptionIds(many); message != "代理选项 selectedPoolIds 最多 50 个" {
		t.Fatalf("selectedPoolIds cap not enforced: %q", message)
	}
}

func urlValuesOf(raw map[string][]string) map[string][]string { return raw }

func TestProxyListPageContract(t *testing.T) {
	fixture := newProxyFixture(t)
	for index := 0; index < 3; index++ {
		if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_profiles (id, system_account_id, name, type, host, port, enabled, created_at, updated_at)
			VALUES ($1, 'sa-1', $2, 'http', 'h', 8080, true, $3, $4)`,
			"p-"+string(rune('a'+index)), "Proxy"+string(rune('A'+index)),
			time.Date(2026, 9, 1+index, 0, 0, 0, 0, time.UTC).Format("2006-01-02T15:04:05.000Z"),
			time.Date(2026, 9, 1+index, 0, 0, 0, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	result, err := fixture.store.ListPage(context.Background(), 1, 2, "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	// updated_at DESC：最新的 C 排第一；total 是上界（hasMore 时 +1）。
	if len(result.Items) != 2 || result.Items[0].Name != "ProxyC" || !result.HasMore || result.Total != 3 {
		t.Fatalf("list page wrong: %#v", result)
	}
	if result.Items[0].UpdatedAt != "2026-09-03T00:00:00.000000Z" {
		t.Fatalf("updatedAt wrong: %q", result.Items[0].UpdatedAt)
	}
}

func TestProxyCreateDuplicateNameConflict(t *testing.T) {
	fixture := newProxyFixture(t)
	input := proxyInput{}
	name := "共享代理"
	description := ""
	proxyType := "http"
	host := "proxy.internal"
	port := 8080
	enabled := true
	input.Name, input.Type, input.Host, input.Port = &name, &proxyType, &host, &port
	input.Description, input.HasDescription = &description, true
	input.Enabled = &enabled
	created, err := fixture.store.Create(context.Background(), input, "sa-1")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.TestStatus != "unknown" || created.Enabled != true {
		t.Fatalf("created profile wrong: %#v", created)
	}
	_, err = fixture.store.Create(context.Background(), input, "sa-1")
	var duplicate *DuplicateNameError
	if err == nil || !asDuplicate(err, &duplicate) {
		t.Fatalf("duplicate not detected: %v", err)
	}
	if duplicate.Error() != "代理名称已存在：共享代理" {
		t.Fatalf("duplicate message wrong: %q", duplicate.Error())
	}
}

func asDuplicate(err error, target **DuplicateNameError) bool {
	if typed, ok := err.(*DuplicateNameError); ok {
		*target = typed
		return true
	}
	return false
}

func TestProxyPatchCASAndTestStateReset(t *testing.T) {
	fixture := newProxyFixture(t)
	fixture.seedProfile(t, "p-1", "2026-09-01T00:00:00.000000Z", "passed")
	// 空补丁 → changed:false（Node 需要至少一个字段，路由层已挡；store 层
	// 的 no-op 语义保持一致）。revision 恒为读回的 to_char US 微秒文本。
	outcome, err := fixture.store.Patch(context.Background(), "p-1", proxyInput{ExpectedUpdatedAt: "2026-09-01T00:00:00.000000Z"})
	if err != nil {
		t.Fatalf("empty patch: %v", err)
	}
	if outcome == nil || outcome.Mutation.Changed {
		t.Fatalf("empty patch should be unchanged: %#v", outcome)
	}
	// 版本不匹配 → 409。
	host := "new.internal"
	_, err = fixture.store.Patch(context.Background(), "p-1", proxyInput{Host: &host, ExpectedUpdatedAt: "2026-08-01T00:00:00.000000Z"})
	if err != ErrConflict {
		t.Fatalf("stale revision not conflict: %v", err)
	}
	// host 变更 → changed + 连接类变更重置检测状态 + runtimeChanged。
	newHost := "new.internal"
	outcome, err = fixture.store.Patch(context.Background(), "p-1", proxyInput{Host: &newHost, ExpectedUpdatedAt: "2026-09-01T00:00:00.000000Z"})
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if !outcome.Mutation.Changed || !outcome.RuntimeChanged {
		t.Fatalf("patch outcome wrong: %#v", outcome)
	}
	if outcome.Mutation.UpdatedAt != "2026-09-04T12:00:00.000000Z" {
		t.Fatalf("patch updatedAt wrong: %q", outcome.Mutation.UpdatedAt)
	}
	var testStatus string
	if err := fixture.db.QueryRow(`SELECT test_status FROM juhe_business.proxy_profiles WHERE id = 'p-1'`).Scan(&testStatus); err != nil {
		t.Fatalf("read test status: %v", err)
	}
	if testStatus != "unknown" {
		t.Fatalf("connection change should reset test status: %q", testStatus)
	}
	// 仅名称变更 → 不重置检测状态。
	fixture.seedProfile(t, "p-2", "2026-09-01T00:00:00.000000Z", "passed")
	fixture.db.Exec(`UPDATE juhe_business.proxy_profiles SET test_status = 'passed' WHERE id = 'p-2'`)
	newName := "改名"
	outcome, err = fixture.store.Patch(context.Background(), "p-2", proxyInput{Name: &newName, ExpectedUpdatedAt: "2026-09-01T00:00:00.000000Z"})
	if err != nil {
		t.Fatalf("rename patch: %v", err)
	}
	if outcome.RuntimeChanged {
		t.Fatalf("rename should not reset runtime state: %#v", outcome)
	}
	if err := fixture.db.QueryRow(`SELECT test_status FROM juhe_business.proxy_profiles WHERE id = 'p-2'`).Scan(&testStatus); err != nil {
		t.Fatalf("read: %v", err)
	}
	if testStatus != "passed" {
		t.Fatalf("rename should keep test status: %q", testStatus)
	}
}

func TestProxyDeleteBlockedByPoolMembershipInFixture(t *testing.T) {
	fixture := newProxyFixture(t)
	fixture.seedProfile(t, "p-1", "2026-09-01T00:00:00.000Z", "unknown")
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_pools (id, system_account_id, name, strategy, enabled, created_at, updated_at)
		VALUES ('pool-1', 'sa-1', '池', 'round_robin', true, '2026-09-01', '2026-09-01')`); err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_pool_members (pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ('pool-1', 'p-1', 0, 1, true, '2026-09-01', '2026-09-01')`); err != nil {
		t.Fatalf("seed member: %v", err)
	}
	_, err := fixture.store.Delete(context.Background(), "p-1")
	var referenced *PoolMemberReferenceError
	if err == nil || !asPoolReferenceError(err, &referenced) {
		t.Fatalf("pool reference guard missing: %v", err)
	}
	// 解除成员后可删除。
	if _, err := fixture.db.Exec(`DELETE FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-1'`); err != nil {
		t.Fatalf("remove member: %v", err)
	}
	name, err := fixture.store.Delete(context.Background(), "p-1")
	if err != nil || name != "代理-p-1" {
		t.Fatalf("delete wrong: %q %v", name, err)
	}
	// 再删 → not found。
	name, err = fixture.store.Delete(context.Background(), "p-1")
	if err != nil || name != "" {
		t.Fatalf("second delete wrong: %q %v", name, err)
	}
}

func TestProxyCreateRouteWritesOperationLog(t *testing.T) {
	fixture := newProxyFixture(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/__aisys__/api/proxies", strings.NewReader(`{"name":"代理X","type":"socks5","host":"h","port":1080,"enabled":true}`))
	request.Header.Set("Content-Type", "application/json")
	// express.json 只解析声明了 content-length/transfer-encoding 的请求体
	// (type-is hasBody)；直连 ServeHTTP 时须补上 wire 会携带的长度。
	request.Header.Set("Content-Length", strconv.Itoa(len(`{"name":"代理X","type":"socks5","host":"h","port":1080,"enabled":true}`)))
	request = request.WithContext(authsys.WithAuthContext(request.Context(), fixture.auth("")))
	createHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create not 201: %d %s", recorder.Code, recorder.Body.String())
	}
	if len(fixture.sink.entries) != 1 || fixture.sink.entries[0].Module != "proxies" || fixture.sink.entries[0].Action != "create" {
		t.Fatalf("operation log wrong: %#v", fixture.sink.entries)
	}
	if !strings.Contains(fixture.sink.entries[0].Summary, "代理X") {
		t.Fatalf("summary wrong: %q", fixture.sink.entries[0].Summary)
	}
	// Node 无条件记录 password 变更（safeChange 敏感域）；body 未带密码时
	// After 渲染为「未设置」。
	passwordChange := false
	for _, change := range fixture.sink.entries[0].Changes {
		if change.Field == "password" {
			passwordChange = true
			if change.Before != "未设置" || change.After != "未设置" || !change.Sensitive {
				t.Fatalf("password change wrong: %#v", change)
			}
		}
	}
	if !passwordChange {
		t.Fatalf("password change missing: %#v", fixture.sink.entries[0].Changes)
	}
	// 带密码创建 → After「已变更」。
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/__aisys__/api/proxies", strings.NewReader(`{"name":"代理Y","type":"http","host":"h2","port":8080,"password":"secret"}`))
	request.Header.Set("Content-Type", "application/json")
	// express.json 只解析声明了 content-length/transfer-encoding 的请求体
	// (type-is hasBody)；直连 ServeHTTP 时须补上 wire 会携带的长度。
	request.Header.Set("Content-Length", strconv.Itoa(len(`{"name":"代理Y","type":"http","host":"h2","port":8080,"password":"secret"}`)))
	request = request.WithContext(authsys.WithAuthContext(request.Context(), fixture.auth("")))
	createHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("password create not 201: %d %s", recorder.Code, recorder.Body.String())
	}
	after := ""
	for _, change := range fixture.sink.entries[1].Changes {
		if change.Field == "password" {
			after = change.After
		}
	}
	if after != "已变更" {
		t.Fatalf("password after wrong: %q", after)
	}
	// schema 失败 → 400 代理参数无效。
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/__aisys__/api/proxies", strings.NewReader(`{"name":"代理X","unknown":1}`))
	request.Header.Set("Content-Type", "application/json")
	// express.json 只解析声明了 content-length/transfer-encoding 的请求体
	// (type-is hasBody)；直连 ServeHTTP 时须补上 wire 会携带的长度。
	request.Header.Set("Content-Length", strconv.Itoa(len(`{"name":"代理X","unknown":1}`)))
	request = request.WithContext(authsys.WithAuthContext(request.Context(), fixture.auth("")))
	createHandler(recorder, request, fixture.store, fixture.sink)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid body not 400: %d", recorder.Code)
	}
}

func (f *proxyFixture) seedProfile(t *testing.T, id, updatedAt, testStatus string) {
	t.Helper()
	name := "代理-" + id
	if _, err := f.db.Exec(`INSERT INTO juhe_business.proxy_profiles (id, system_account_id, name, type, host, port, enabled, test_status, created_at, updated_at)
		VALUES ($1, 'sa-1', $2, 'http', 'h', 8080, true, $3, $4, $5)`, id, name, testStatus, updatedAt, updatedAt); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
}
