package proxyprofiles

// 代理池接入测试（代理池设计 §8.2/§4.5/§6.2/§7.4）：D3 pool-only options
// 契约（kinds/selectedIds 退役、selectedPoolIds 上限 50、停用池回填）、池
// 选项 SQL 投影、代理删除的池引用守卫、连接变更与重新启用的池健康投影
// 重置、提交后失效。PG 部分走 pgtestkit 授权门（缺 JUHE_AI_TEST_EXTERNAL=1
// 跳过）；选项解析为纯逻辑，离线可跑。

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestParseSelectedPoolOptionIds(t *testing.T) {
	if _, message := parseSelectedPoolOptionIds(url.Values{"selectedPoolIds": {"a,b"}}); message != "代理选项 selectedPoolIds 无效" {
		t.Fatalf("csv pool ids not rejected: %q", message)
	}
	if _, message := parseSelectedPoolOptionIds(url.Values{"selectedPoolIds[0]": {"a"}}); message != "代理选项 selectedPoolIds 无效" {
		t.Fatalf("indexed pool ids not rejected: %q", message)
	}
	if _, message := parseSelectedPoolOptionIds(url.Values{"selectedPoolIds": {"[a]"}}); message != "代理选项 selectedPoolIds 无效" {
		t.Fatalf("json pool ids not rejected: %q", message)
	}
	many := url.Values{}
	for index := 0; index < 51; index++ {
		many["selectedPoolIds[]"] = append(many["selectedPoolIds[]"], "pool-"+strconv.Itoa(index))
	}
	if _, message := parseSelectedPoolOptionIds(many); message != "代理选项 selectedPoolIds 最多 50 个" {
		t.Fatalf("pool ids cap 50 not enforced: %q", message)
	}
	exactly50 := url.Values{}
	for index := 0; index < 50; index++ {
		exactly50["selectedPoolIds[]"] = append(exactly50["selectedPoolIds[]"], "pool-"+strconv.Itoa(index))
	}
	if ids, message := parseSelectedPoolOptionIds(exactly50); message != "" || len(ids) != 50 {
		t.Fatalf("50 pool ids should pass: %d %q", len(ids), message)
	}
	ids, message := parseSelectedPoolOptionIds(url.Values{"selectedPoolIds": {"b", " a "}, "selectedPoolIds[]": {"b"}})
	if message != "" || len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("pool ids merge wrong: %#v %q", ids, message)
	}
}

// poolTestSchema 扩展池三表 + 租约表（D1 差量移除先删租约再删成员）。
// 不再建立 accounts.proxy_profile_id（revision 51 已删除）。
const poolTestSchema = `
	CREATE SCHEMA IF NOT EXISTS juhe_business;
	CREATE SEQUENCE IF NOT EXISTS juhe_business.account_proxy_lease_generation_seq;
	CREATE TABLE juhe_business.proxy_profiles (
		id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, name TEXT NOT NULL, description TEXT,
		type TEXT NOT NULL, host TEXT NOT NULL, port INTEGER NOT NULL, username TEXT,
		password_encrypted TEXT, enabled BOOLEAN NOT NULL DEFAULT true, test_status TEXT NOT NULL DEFAULT 'unknown',
		latency_ms INTEGER, outbound_ip TEXT, outbound_region TEXT, last_test_message TEXT,
		last_tested_at TIMESTAMPTZ,
		pool_health_status TEXT CHECK (pool_health_status IS NULL OR pool_health_status IN ('healthy','degraded','dead','unknown')),
		pool_health_failure_streak INTEGER NOT NULL DEFAULT 0,
		pool_health_checked_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL);
	CREATE UNIQUE INDEX idx_proxy_profiles_name_unique ON juhe_business.proxy_profiles(name);
	CREATE TABLE juhe_business.proxy_pools (
		id TEXT PRIMARY KEY, system_account_id TEXT NOT NULL, name TEXT NOT NULL, description TEXT,
		strategy TEXT NOT NULL CHECK (strategy IN ('round_robin', 'weighted')),
		enabled BOOLEAN NOT NULL DEFAULT true,
		created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL);
	CREATE UNIQUE INDEX idx_proxy_pools_name_unique ON juhe_business.proxy_pools(name);
	CREATE TABLE juhe_business.proxy_pool_members (
		pool_id TEXT NOT NULL REFERENCES juhe_business.proxy_pools(id) ON DELETE RESTRICT,
		proxy_profile_id TEXT NOT NULL REFERENCES juhe_business.proxy_profiles(id) ON DELETE RESTRICT,
		priority INTEGER NOT NULL CHECK (priority >= 0),
		weight INTEGER NOT NULL DEFAULT 1 CHECK (weight BETWEEN 1 AND 100),
		enabled BOOLEAN NOT NULL DEFAULT true,
		created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (pool_id, proxy_profile_id),
		UNIQUE (pool_id, priority));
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

type poolProfileFixture struct {
	store  *Store
	db     *sql.DB
	inval  *recordingInvalidator
	health *recordingHealthResetter
	now    time.Time
}

type recordingInvalidator struct {
	reasons []string
}

func (r *recordingInvalidator) Invalidate(topic, reason string) {
	r.reasons = append(r.reasons, reason)
}

type recordingHealthResetter struct {
	ids []string
}

func (r *recordingHealthResetter) ResetMemberHealth(profileID string) {
	r.ids = append(r.ids, profileID)
}

func newPoolProfileFixture(t *testing.T) *poolProfileFixture {
	t.Helper()
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, poolTestSchema)
		return err
	})
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	fixture := &poolProfileFixture{db: db, inval: &recordingInvalidator{}, health: &recordingHealthResetter{}, now: now}
	sequence := 0
	store, err := NewStore(Deps{
		DB:     db,
		Secret: "test-secret",
		Now:    func() time.Time { return now },
		NewID: func(prefix string) string {
			sequence++
			return prefix + "_test_" + strconv.Itoa(sequence)
		},
		Inval:        fixture.inval,
		MemberHealth: fixture.health,
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	fixture.store = store
	return fixture
}

func (f *poolProfileFixture) seedProfile(t *testing.T, id, name string, enabled bool) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO juhe_business.proxy_profiles (id, system_account_id, name, type, host, port, enabled, created_at, updated_at)
		VALUES ($1, 'sa-1', $2, 'http', 'h.internal', 8080, $3, '2026-11-01', '2026-11-01')`, id, name, enabled); err != nil {
		t.Fatalf("seed profile %s: %v", id, err)
	}
}

func (f *poolProfileFixture) seedPool(t *testing.T, id, name string, enabled bool) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO juhe_business.proxy_pools (id, system_account_id, name, strategy, enabled, created_at, updated_at)
		VALUES ($1, 'sa-1', $2, 'round_robin', $3, '2026-11-01', '2026-11-01')`, id, name, enabled); err != nil {
		t.Fatalf("seed pool %s: %v", id, err)
	}
}

func TestProxyOptionsPoolOnlyContract(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedProfile(t, "p-1", "BetaProxy", true)
	fixture.seedPool(t, "pool-1", "Beta", true)
	fixture.seedPool(t, "pool-2", "Alpha", true)
	fixture.seedPool(t, "pool-3", "Disabled", false)
	fixture.seedPool(t, "pool-4", "Disabled-A", false)
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_pool_members (pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ('pool-1', 'p-1', 0, 1, true, '2026-11-01', '2026-11-01')`); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	// 主窗口只列 enabled 池；selectedPoolIds 回填不过滤 enabled，停用池保持
	// 返回且 enabled 透传实际值（D3 修正旧 enabled:true 投影缺陷）。
	poolOptions, err := fixture.store.ListPoolOptions(context.Background(), "", 50, []string{"pool-3"})
	if err != nil {
		t.Fatalf("pool options: %v", err)
	}
	if len(poolOptions) != 3 || poolOptions[0].ID != "pool-2" || poolOptions[1].ID != "pool-1" || poolOptions[2].ID != "pool-3" {
		t.Fatalf("pool options order wrong: %#v", poolOptions)
	}
	if poolOptions[0].Kind != OptionKindPool || !poolOptions[0].Enabled ||
		poolOptions[0].MemberCount == nil || *poolOptions[0].MemberCount != 0 ||
		poolOptions[0].AssignableMemberCount == nil || *poolOptions[0].AssignableMemberCount != 0 {
		t.Fatalf("enabled pool option shape wrong: %#v", poolOptions[0])
	}
	if poolOptions[1].Kind != OptionKindPool || !poolOptions[1].Enabled ||
		poolOptions[1].MemberCount == nil || *poolOptions[1].MemberCount != 1 ||
		poolOptions[1].AssignableMemberCount == nil || *poolOptions[1].AssignableMemberCount != 1 {
		t.Fatalf("member count option shape wrong: %#v", poolOptions[1])
	}
	if poolOptions[2].Kind != OptionKindPool || poolOptions[2].Enabled {
		t.Fatalf("selected disabled pool must stay visible with enabled=false: %#v", poolOptions[2])
	}
	// 停用池不在主窗口：无选中时即使 keyword 命中也不返回。
	KeywordDisabled, err := fixture.store.ListPoolOptions(context.Background(), "Disabled", 50, nil)
	if err != nil || len(KeywordDisabled) != 0 {
		t.Fatalf("disabled pool leaked into main window: %#v %v", KeywordDisabled, err)
	}
	// keyword 命中停用池 + 显式选中 → 选中回填返回（回填不受 keyword 影响）。
	selectedKeyword, err := fixture.store.ListPoolOptions(context.Background(), "Disabled", 50, []string{"pool-3"})
	if err != nil || len(selectedKeyword) != 1 || selectedKeyword[0].ID != "pool-3" || selectedKeyword[0].Enabled {
		t.Fatalf("selected disabled pool with keyword wrong: %#v %v", selectedKeyword, err)
	}
	// 窗口/选中重复 id 去重，selected 载荷保留。
	merged, err := fixture.store.ListPoolOptions(context.Background(), "Alpha", 50, []string{"pool-2"})
	if err != nil || len(merged) != 1 || merged[0].ID != "pool-2" || !merged[0].Enabled {
		t.Fatalf("dedupe selected/window wrong: %#v %v", merged, err)
	}
	encoded, _ := json.Marshal(poolOptions)
	for _, forbidden := range []string{`"members"`, `"host"`, `"port"`, `"username"`, `"password"`, `"h.internal"`, `"type"`} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("pool options leak %s: %s", forbidden, string(encoded))
		}
	}
}

func TestProxyOptionsHandlerRetiredParamsIgnored(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedPool(t, "pool-1", "Beta", true)
	fixture.seedPool(t, "pool-2", "Alpha", true)
	fixture.seedPool(t, "pool-3", "Disabled", false)

	// D3：kinds / selectedIds 已退役，出现（包括非法值）既不校验也不 400，
	// 响应恒 pool-only；selectedPoolIds 依然生效。
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet,
		"/__aisys__/api/proxies/options?kinds=profile&kinds=profile,pool,other&selectedIds=a,b&selectedIds[0]=x&selectedPoolIds=pool-3&limit=10",
		nil)
	optionsHandler(recorder, request, fixture.store)
	if recorder.Code != http.StatusOK {
		t.Fatalf("retired options params must be ignored: %d %s", recorder.Code, recorder.Body.String())
	}
	var envelope struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if len(envelope.Data) != 3 {
		t.Fatalf("options count=%d body=%s", len(envelope.Data), recorder.Body.String())
	}
	allowedFields := map[string]bool{
		"id": true, "name": true, "kind": true, "enabled": true,
		"memberCount": true, "assignableMemberCount": true,
	}
	for _, item := range envelope.Data {
		for key := range item {
			if !allowedFields[key] {
				t.Fatalf("unexpected option field %q: %s", key, recorder.Body.String())
			}
		}
		if string(item["kind"]) != `"pool"` {
			t.Fatalf("option kind must be pool: %s", recorder.Body.String())
		}
	}

	// selectedIds 退役后 CSV 值不再 400；非法 selectedPoolIds 仍 400。
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/__aisys__/api/proxies/options?selectedIds=a,b", nil)
	optionsHandler(recorder, request, fixture.store)
	if recorder.Code != http.StatusOK {
		t.Fatalf("csv selectedIds must not 400 anymore: %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/__aisys__/api/proxies/options?selectedPoolIds=a,b", nil)
	optionsHandler(recorder, request, fixture.store)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "代理选项 selectedPoolIds 无效") {
		t.Fatalf("csv selectedPoolIds must 400: %d %s", recorder.Code, recorder.Body.String())
	}

	// 存储错误 → 500。
	broken := newPoolProfileFixture(t)
	if err := broken.db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	recorder = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/__aisys__/api/proxies/options", nil)
	optionsHandler(recorder, request, broken.store)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("storage error must 500: %d", recorder.Code)
	}
}

func TestProxyDeleteBlockedByPoolMembership(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedProfile(t, "p-1", "被引用代理", true)
	fixture.seedPool(t, "pool-1", "池", true)
	if _, err := fixture.db.Exec(`INSERT INTO juhe_business.proxy_pool_members (pool_id, proxy_profile_id, priority, weight, enabled, created_at, updated_at)
		VALUES ('pool-1', 'p-1', 0, 1, true, '2026-11-01', '2026-11-01')`); err != nil {
		t.Fatalf("seed member: %v", err)
	}
	_, err := fixture.store.Delete(context.Background(), "p-1")
	var referenced *PoolMemberReferenceError
	if err == nil || !asPoolReferenceError(err, &referenced) {
		t.Fatalf("pool reference guard missing: %v", err)
	}
	if referenced.ErrorCode() != "proxy_pool_member_reference_conflict" || referenced.Error() != "代理被代理池引用，请先解除成员关系" {
		t.Fatalf("reference conflict wrong: %q %q", referenced.ErrorCode(), referenced.Error())
	}
	var count int
	if err := fixture.db.QueryRow(`SELECT COUNT(*) FROM juhe_business.proxy_profiles WHERE id = 'p-1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("profile deleted despite reference: %d %v", count, err)
	}
	// 解除成员关系后可删除，并补上失效与健康键清理（§7.4）。
	if _, err := fixture.db.Exec(`DELETE FROM juhe_business.proxy_pool_members WHERE pool_id = 'pool-1'`); err != nil {
		t.Fatalf("remove member: %v", err)
	}
	name, err := fixture.store.Delete(context.Background(), "p-1")
	if err != nil || name != "被引用代理" {
		t.Fatalf("delete after unreference failed: %q %v", name, err)
	}
	if len(fixture.inval.reasons) != 1 || fixture.inval.reasons[0] != "proxy_profile_updated" {
		t.Fatalf("delete invalidation wrong: %#v", fixture.inval.reasons)
	}
	if len(fixture.health.ids) != 1 || fixture.health.ids[0] != "p-1" {
		t.Fatalf("delete health reset wrong: %#v", fixture.health.ids)
	}
}

func asPoolReferenceError(err error, target **PoolMemberReferenceError) bool {
	typed, ok := err.(*PoolMemberReferenceError)
	if ok {
		*target = typed
	}
	return ok
}

func TestProxyPatchResetsPoolHealthOnConnectionChange(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedProfile(t, "p-1", "代理一", true)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles
		SET pool_health_status = 'dead', pool_health_failure_streak = 3, pool_health_checked_at = '2026-11-02', test_status = 'passed' WHERE id = 'p-1'`); err != nil {
		t.Fatalf("seed health: %v", err)
	}
	// 连接字段变更：test 状态与池健康投影同时重置（§6.2）。
	host := "new.internal"
	outcome, err := fixture.store.Patch(context.Background(), "p-1", proxyInput{Host: &host, ExpectedUpdatedAt: "2026-11-01T00:00:00.000000Z"})
	if err != nil || outcome == nil || !outcome.Mutation.Changed {
		t.Fatalf("connection patch failed: %v %#v", err, outcome)
	}
	var status sql.NullString
	var streak int
	var checkedAt sql.NullString
	if err := fixture.db.QueryRow(`SELECT pool_health_status, pool_health_failure_streak, to_char(pool_health_checked_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
		FROM juhe_business.proxy_profiles WHERE id = 'p-1'`).Scan(&status, &streak, &checkedAt); err != nil {
		t.Fatalf("read health: %v", err)
	}
	if !status.Valid || status.String != "unknown" || streak != 0 || checkedAt.Valid {
		t.Fatalf("connection change did not reset pool health: %s %d %s", status.String, streak, checkedAt.String)
	}
	if len(fixture.health.ids) != 1 || fixture.health.ids[0] != "p-1" {
		t.Fatalf("member health key not reset: %#v", fixture.health.ids)
	}
	if len(fixture.inval.reasons) != 1 || fixture.inval.reasons[0] != "proxy_profile_updated" {
		t.Fatalf("patch invalidation wrong: %#v", fixture.inval.reasons)
	}
}

func TestProxyPatchResetsCheckedAtOnReEnable(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	fixture.seedProfile(t, "p-1", "代理一", false)
	if _, err := fixture.db.Exec(`UPDATE juhe_business.proxy_profiles
		SET pool_health_status = 'degraded', pool_health_failure_streak = 1, pool_health_checked_at = '2026-11-02' WHERE id = 'p-1'`); err != nil {
		t.Fatalf("seed health: %v", err)
	}
	// 重新启用：只清 pool_health_checked_at，状态/streak 保留既有检测事实。
	enabled := true
	outcome, err := fixture.store.Patch(context.Background(), "p-1", proxyInput{Enabled: &enabled, ExpectedUpdatedAt: "2026-11-01T00:00:00.000000Z"})
	if err != nil || outcome == nil || !outcome.Mutation.Changed {
		t.Fatalf("re-enable patch failed: %v %#v", err, outcome)
	}
	var status sql.NullString
	var streak int
	var checkedAt sql.NullString
	if err := fixture.db.QueryRow(`SELECT pool_health_status, pool_health_failure_streak, to_char(pool_health_checked_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
		FROM juhe_business.proxy_profiles WHERE id = 'p-1'`).Scan(&status, &streak, &checkedAt); err != nil {
		t.Fatalf("read health: %v", err)
	}
	if !status.Valid || status.String != "degraded" || streak != 1 || checkedAt.Valid {
		t.Fatalf("re-enable reset wrong: %s %d %s", status.String, streak, checkedAt.String)
	}
	if len(fixture.health.ids) != 0 {
		t.Fatalf("re-enable should not delete health keys: %#v", fixture.health.ids)
	}
}

func TestProxyCreatePublishesProfileInvalidation(t *testing.T) {
	fixture := newPoolProfileFixture(t)
	name := "新代理"
	proxyType := "http"
	host := "h.internal"
	port := 8080
	input := proxyInput{Name: &name, Type: &proxyType, Host: &host, Port: &port}
	if _, err := fixture.store.Create(context.Background(), input, "sa-1"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(fixture.inval.reasons) != 1 || fixture.inval.reasons[0] != "proxy_profile_updated" {
		t.Fatalf("create invalidation wrong: %#v", fixture.inval.reasons)
	}
}
