package proberepo

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcrypto"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

const testSecret = "0123456789abcdef0123456789abcdef"

var testNow = time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)

func nowMillisText() string { return testNow.UTC().Format(rfc3339Milli) }

func plusMillis(ms int64) string {
	return testNow.Add(time.Duration(ms) * time.Millisecond).UTC().Format(rfc3339Milli)
}

type testDB struct {
	store *Store
	db    *sql.DB
}

// openTestDB（SQLite 夹具）与其专属 seedSchema DDL 已于 2026-10-25 随 sqlite
// 方言退役整体删除；全部存储行为测试统一走 openTestDBPostgres（pgtestkit 真库
// + 生产 PG 方言）。seed/校验 helper 按生产方言生成 SQL（juhe_business 表限定
// + bind $n），时间列断言一律按 RFC3339 文本契约（store.go timeParam 口径）。

func (h *testDB) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := h.db.Exec(query, args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}

// seedModel 写入账户的一个 exact 支持项（v27 契约：account_supported_models
// 直存 upstream_model，match_mode='exact'；探针只把 exact 项发往上游），
// 返回支持项 ID。
func (h *testDB) seedModel(t *testing.T, accountID, name string) string {
	t.Helper()
	modelID := "model-" + name
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("account_supported_models")+` (account_id, id, upstream_model, match_mode, created_at) VALUES (?, ?, ?, 'exact', ?)
	    ON CONFLICT (account_id, id) DO NOTHING`), accountID, modelID, name, nowMillisText())
	return modelID
}

// seedMapping 写入一条账户入口映射；targetModelID 必须是同账户支持项 ID。
func (h *testDB) seedMapping(t *testing.T, accountID, source, sourceMode, sourceFamily, connectionID, targetModelID, targetFamily string, enabled int) {
	t.Helper()
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("account_entry_mappings")+` (
	    id, account_id, source_model, source_match_mode, source_endpoint_family,
	    target_connection_id, target_supported_model_id, target_endpoint_family, enabled, created_at, updated_at
	  ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		"mapping-"+source, accountID, source, sourceMode, sourceFamily,
		connectionID, targetModelID, targetFamily, enabled, nowMillisText(), nowMillisText())
}

// seedProbeConnection 写入账户的探针连接面（health-check 优先语义下的唯一
// 连接行）并声明 endpoint modes，同时补齐账户 health_check_connection_id。
func (h *testDB) seedProbeConnection(t *testing.T, accountID, preset, baseURL string, modes ...string) string {
	t.Helper()
	connectionID := "conn-" + accountID
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("account_connections")+` (id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at)
	    VALUES (?, ?, ?, 'openai_v1', ?, 1, ?, ?) ON CONFLICT (id) DO NOTHING`),
		connectionID, accountID, preset, baseURL, nowMillisText(), nowMillisText())
	for _, mode := range modes {
		h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("account_endpoint_modes")+` (connection_id, endpoint_mode) VALUES (?, ?)
		    ON CONFLICT (connection_id, endpoint_mode) DO NOTHING`), connectionID, mode)
	}
	h.exec(t, h.store.bind(`UPDATE `+h.store.table("accounts")+` SET health_check_connection_id = ? WHERE id = ?`), connectionID, accountID)
	return connectionID
}

func (h *testDB) sealCredentials(t *testing.T, credentials map[string]any) string {
	t.Helper()
	envelope, err := accountcrypto.EncryptJSON(testSecret, credentials)
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

// seedAccount 写入一个单 Key 账户（gpt api_key、active、可调度、绑定
// 分组，连接面 gpt_openai_v1 + chat 双模式）。connection_driver_code/
// created_at 为生产 NOT NULL 无默认列，两种夹具统一补齐；revision 38 起协议
// 身份不落库（连接行 surface 派生）。
// seedAccount 写入一个单 key 账户 fixture（账户多 key 退役后凭据恒为账户唯一
// api_key；原 seedPoolAccount 池凭据随 api_keys 凭据池退役，2026-12-10）。
func (h *testDB) seedAccount(t *testing.T, accountID string) string {
	t.Helper()
	key1 := "sk-key-one"
	credentials := map[string]any{
		"api_key":               key1,
		"quota_recovery_policy": map[string]any{"windowHours": float64(24)},
	}
	h.exec(t, h.store.bind(`
    INSERT INTO `+h.store.table("accounts")+` (id, system_account_id, name, account_type, status, schedulable, connection_driver_code, health_check_endpoint_mode, credentials_encrypted, dispatch_revision, created_at, updated_at)
    VALUES (?, 'sys-1', '池账户', 'api_key', 'active', 1, 'gpt', 'chat_json', ?, 3, ?, ?)`),
		accountID, h.sealCredentials(t, credentials), nowMillisText(), nowMillisText())
	// v27 契约：检查模型是支持项引用，账户行的 health_check_supported_model_id
	// 指向刚种入的 exact 支持项（探针读支持项 upstream_model 具体名）。
	checkModelID := h.seedModel(t, accountID, "gpt-test")
	h.exec(t, h.store.bind(`UPDATE `+h.store.table("accounts")+` SET health_check_supported_model_id = ? WHERE id = ?`), checkModelID, accountID)
	h.seedProbeConnection(t, accountID, "gpt_openai_v1", "https://upstream.example.com/v1", "chat_json", "chat_sse")
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("groups")+` (id, system_account_id, name, enabled, created_at, updated_at) VALUES ('group-1', 'sys-1', 'g', 1, ?, ?)`), nowMillisText(), nowMillisText())
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("group_accounts")+` (group_id, system_account_id, account_id, enabled, created_at, updated_at) VALUES ('group-1', 'sys-1', ?, 1, ?, ?)`), accountID, nowMillisText(), nowMillisText())
	return key1
}

// TestListDueForProbeClaimsAndSkipsFreshLeases / TestCooldownMutationsFlow 已随
// 账户多 key 退役删除（2026-12-10）：ListDueForProbe / claimProbeCandidates /
// RecordKeySuccess / RecordKeyFailure / DeferKeyProbe 读写
// account_api_key_runtime_states（schema rev46 DROP），key 级冷却复测链整体
// 退役；账户级冷却恢复由 J1 冷却恢复道（jobs accounthealth）承载。

// TestMarkPrecheckTemporaryUnavailableFenceOrder 验证 skipReason 的判定顺序。
func TestMarkPrecheckTemporaryUnavailableFenceOrder(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	ctx := context.Background()

	// dispatch_revision 不匹配。
	result, err := h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 99, ExpectedStatus: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedReason != "stale_dispatch_revision" {
		t.Fatalf("reason=%q", result.SkippedReason)
	}

	// status 不匹配。
	result, err = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "rate_limited",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedReason != "stale_account_status" {
		t.Fatalf("reason=%q", result.SkippedReason)
	}

	// 更新的健康成功 → newer_health_success。
	h.exec(t, `UPDATE juhe_business.accounts SET last_health_success_at = $1 WHERE id='acc-1'`, plusMillis(5000))
	result, err = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SkippedReason != "newer_health_success" {
		t.Fatalf("reason=%q", result.SkippedReason)
	}

	// fence 全部满足 → 更新成功且 dispatch_revision 前移。
	// 先把 updated_at 钉到过去值，成功标记后必须被重写为 RFC3339 文本
	// （W27②：text 时间列写入 Go time.String() 形态会让后续 instantMS
	// 解析报 invalid_runtime_state）。
	h.exec(t, `UPDATE juhe_business.accounts SET last_health_success_at = NULL, updated_at = $1 WHERE id='acc-1'`, plusMillis(-5000))
	result, err = h.store.MarkPrecheckTemporaryUnavailable(ctx, accountquality.PrecheckMutationInput{
		AccountID: "acc-1", Reason: "r", PrecheckStartedAt: nowMillisText(),
		ExpectedDispatchRevision: 3, ExpectedStatus: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Updated {
		t.Fatalf("expected updated: %+v", result)
	}
	var dispatchRevision int64
	if err := h.db.QueryRow(`SELECT dispatch_revision FROM juhe_business.accounts WHERE id='acc-1'`).Scan(&dispatchRevision); err != nil {
		t.Fatal(err)
	}
	if dispatchRevision != 4 {
		t.Fatalf("dispatchRevision=%d", dispatchRevision)
	}
	// updated_at 必须为注入时钟的 RFC3339 毫秒文本（text 时间列写入口径）。
	var updatedAt string
	if err := h.db.QueryRow(`SELECT updated_at FROM juhe_business.accounts WHERE id='acc-1'`).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		t.Fatalf("updated_at 必须是 RFC3339 文本: %q %v", updatedAt, err)
	}
	if updatedAt != nowMillisText() {
		t.Fatalf("updated_at=%q（必须为注入时钟的 RFC3339 毫秒形态）", updatedAt)
	}

	// 成功标记必须写入冷却恢复锚点（BUG-0282）：缺失会把 temporary_unavailable
	// 账户永久隔离在 J1 候选之外，无法自动恢复。
	var cooldownUntil, observationStartedAt, generation, lastTraceID sql.NullString
	var schedulable int
	if err := h.db.QueryRow(`SELECT cooldown_until, cooldown_retest_observation_started_at, cooldown_retest_generation, last_error_trace_id, schedulable FROM juhe_business.accounts WHERE id='acc-1'`).
		Scan(&cooldownUntil, &observationStartedAt, &generation, &lastTraceID, &schedulable); err != nil {
		t.Fatal(err)
	}
	if !cooldownUntil.Valid || cooldownUntil.String == "" {
		t.Fatal("标记后必须写入 cooldown_until 冷却锚点")
	}
	if !observationStartedAt.Valid || observationStartedAt.String == "" {
		t.Fatal("标记后必须写入冷却复测观察起点")
	}
	if !generation.Valid || !strings.HasPrefix(generation.String, "cooldown:") {
		t.Fatalf("标记后必须写入冷却复测 generation: %q", generation.String)
	}
	if lastTraceID.Valid && lastTraceID.String != "" {
		t.Fatalf("precheck 无 trace，必须清空 last_error_trace_id: %q", lastTraceID.String)
	}
	if schedulable != 1 {
		t.Fatalf("标记后 schedulable 必须保持可调度: %d", schedulable)
	}
}

// TestFindAccountForTestAvailability 验证 effectiveAvailability 的 DB 分支。
func TestFindAccountForTestAvailability(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	view, err := h.store.LoadAccountForTest(context.Background(), "acc-1")
	if err != nil {
		t.Fatal(err)
	}
	if view == nil || !view.EffectiveAvailable {
		t.Fatalf("active 账户必须可用: %+v", view)
	}
	if view.BoundGroupID != "group-1" || view.OwnerSystemAccountID != "sys-1" {
		t.Fatalf("绑定/归属错误: %+v", view.AccountForTest)
	}
	if len(view.SupportedModels) != 1 || view.SupportedModels[0] != "gpt-test" {
		t.Fatalf("supportedModels=%v", view.SupportedModels)
	}

	// 冷却中 → 不可用。
	h.exec(t, `UPDATE juhe_business.accounts SET cooldown_until = $1 WHERE id='acc-1'`, plusMillis(60_000))
	view, err = h.store.LoadAccountForTest(context.Background(), "acc-1")
	if err != nil {
		t.Fatal(err)
	}
	if view.EffectiveAvailable {
		t.Fatal("冷却中必须不可用")
	}
	h.exec(t, `UPDATE juhe_business.accounts SET cooldown_until = NULL WHERE id='acc-1'`)

	// 「全部 Key 不可用 → api_key_pool_unavailable」臂已随账户多 key 退役删除
	//（2026-12-10）：key 池运行态与该阻塞状态不复存在。
}

// TestFindAccountForGroup 验证分组候选解析（Key 池校验断言已随账户多 key
// 退役删除，2026-12-10：HasAPIKeyEntry/APIKeyEntries 不再存在）。
func TestFindAccountForGroup(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	ctx := context.Background()
	candidate, err := h.store.FindAccountForGroup(ctx, "group-1", "acc-1", "sys-1")
	if err != nil {
		t.Fatal(err)
	}
	if candidate == nil {
		t.Fatal("候选不得为空")
	}
	if candidate.DispatchRevision != 3 || !candidate.HasDispatchRevision {
		t.Fatalf("candidate=%+v", candidate)
	}

	full, err := h.store.LoadAccountForGroup(ctx, "group-1", "acc-1", "sys-1")
	if err != nil {
		t.Fatal(err)
	}
	if full.BaseURL != "https://upstream.example.com/v1" {
		t.Fatalf("base_url=%q", full.BaseURL)
	}
	if full.SelectedAPIKey != "sk-key-one" {
		t.Fatalf("selected key=%q（账户唯一凭据）", full.SelectedAPIKey)
	}

	// 未绑定该分组的访问者 → nil。
	missing, err := h.store.FindAccountForGroup(ctx, "group-1", "acc-1", "sys-other")
	if err != nil || missing != nil {
		t.Fatalf("非授权访问者必须为 nil: %v %v", missing, err)
	}
}

// TestLoadProbeViewAccountCredential 验证探针视图组装与账户唯一凭据注入
// （原 TestLoadProbeViewFixedKey 的固定 Key 池寻址随账户多 key 退役删除，
// 2026-12-10；凭据断言由 SelectedAPIKey 承载）。
func TestLoadProbeViewAccountCredential(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-1")
	view, err := h.store.LoadProbeView(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-1", GroupID: "group-1", SystemAccountID: "sys-1",
		TrafficSource: "cooldown_retest", Full: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view == nil {
		t.Fatal("view 不得为空")
	}
	if view.SelectedAPIKey != "sk-key-one" || view.HealthCheckModel != "gpt-test" {
		t.Fatalf("view=%+v", view)
	}
	if view.BaseURL == "" {
		t.Fatalf("view 连接缺失: %+v", view)
	}
	if !view.NormalizeEndpointModes[accountprobe.ModeChatJSON] {
		t.Fatalf("endpoint modes=%v", view.NormalizeEndpointModes)
	}
	policyJSON, _ := json.Marshal(view.QuotaRecoveryPolicy)
	if !strings.Contains(string(policyJSON), "windowHours") {
		t.Fatalf("quota policy=%s", policyJSON)
	}
}

// TestLoadProbeViewConnectionSurface 钉住供应商解耦后的探针视图连接面事实：
// BaseURL 来自资源账户健康检查连接行（凭据 JSON 不再承载）、profile 由
// connection_preset_code 派生、endpoint modes 来自 account_endpoint_modes。
func TestLoadProbeViewConnectionSurface(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "conn-1")
	view, err := h.store.LoadProbeView(context.Background(), accountquality.ProbeRequest{
		AccountID: "conn-1", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view == nil {
		t.Fatal("view 不得为空")
	}
	if view.BaseURL != "https://upstream.example.com/v1" {
		t.Fatalf("base_url=%q（必须来自连接行）", view.BaseURL)
	}
	if view.ProviderProtocolProfileID != "profile_gpt_openai_v1" {
		t.Fatalf("profile=%q（必须由 preset 派生）", view.ProviderProtocolProfileID)
	}
	if view.ProviderCode != "gpt" {
		t.Fatalf("provider=%q（必须投影连接驱动，值源 connection_driver_code）", view.ProviderCode)
	}
	if !view.NormalizeEndpointModes[accountprobe.ModeChatJSON] || !view.NormalizeEndpointModes[accountprobe.ModeChatSSE] {
		t.Fatalf("endpoint modes=%v（必须来自 account_endpoint_modes）", view.NormalizeEndpointModes)
	}
}

// TestLoadProbeViewCarriesEnabledModelMappings 锁定保存账户探针视图装载
// account_entry_mappings：启用行按目标支持项反解出上游名与匹配模式，停用行
// 不得进入视图（2026-12-01 映射执行链修复：人工测试/探针必须与网关运行时同口径应用映射）。
func TestLoadProbeViewCarriesEnabledModelMappings(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-map")
	exactTargetID := h.seedModel(t, "acc-map", "gpt-target")
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("account_supported_models")+` (account_id, id, upstream_model, match_mode, created_at) VALUES (?, ?, ?, 'prefix', ?)`),
		"acc-map", "model-prefix-target", "wan3.0-*", nowMillisText())
	h.seedMapping(t, "acc-map", "alias-exact", "exact", "chat_completions", "conn-acc-map", exactTargetID, "chat_completions", 1)
	h.seedMapping(t, "acc-map", "company-*", "prefix", "chat_completions", "conn-acc-map", "model-prefix-target", "chat_completions", 1)
	h.seedMapping(t, "acc-map", "disabled-alias", "exact", "chat_completions", "conn-acc-map", exactTargetID, "chat_completions", 0)

	view, err := h.store.LoadProbeView(context.Background(), accountquality.ProbeRequest{
		AccountID: "acc-map", GroupID: "group-1", SystemAccountID: "sys-1", Full: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view == nil {
		t.Fatal("view 不得为空")
	}
	if len(view.ModelMappings) != 2 {
		t.Fatalf("启用映射应装载 2 条，实际 %+v", view.ModelMappings)
	}
	bySource := map[string]accountprobe.ModelMapping{}
	for _, mapping := range view.ModelMappings {
		bySource[mapping.SourceModel] = mapping
	}
	exactMapping, ok := bySource["alias-exact"]
	if !ok || exactMapping.UpstreamModel != "gpt-target" ||
		exactMapping.SourceMatchMode != "exact" || exactMapping.TargetMatchMode != "exact" ||
		exactMapping.UpstreamEndpointFamily != "chat_completions" {
		t.Fatalf("exact 映射=%+v", view.ModelMappings)
	}
	prefixMapping, ok := bySource["company-*"]
	if !ok || prefixMapping.UpstreamModel != "wan3.0-*" ||
		prefixMapping.SourceMatchMode != "prefix" || prefixMapping.TargetMatchMode != "prefix" {
		t.Fatalf("prefix 映射=%+v", view.ModelMappings)
	}
	if _, ok := bySource["disabled-alias"]; ok {
		t.Fatalf("停用映射不得装载: %+v", view.ModelMappings)
	}

	// SQL 装载结果直接交给探针解析器：exact 目标固定改名，prefix 目标按
	// 请求后缀替换；停用行不参与。
	exactResolution, ok := accountprobe.ResolveModelMapping("alias-exact", "chat_completions", view.SupportedModels, view.ModelMappings)
	if !ok || exactResolution.OutboundModel != "gpt-target" {
		t.Fatalf("SQL exact 映射解析=%+v ok=%v", exactResolution, ok)
	}
	prefixResolution, ok := accountprobe.ResolveModelMapping("company-video", "chat_completions", view.SupportedModels, view.ModelMappings)
	if !ok || prefixResolution.OutboundModel != "wan3.0-video" {
		t.Fatalf("SQL prefix 映射解析=%+v ok=%v", prefixResolution, ok)
	}
	if _, ok := accountprobe.ResolveModelMapping("disabled-alias", "chat_completions", view.SupportedModels, view.ModelMappings); ok {
		t.Fatal("停用映射不得被解析")
	}
}

// TestLoadAccountForGroupAuthorizedInstanceMappings 锁定授权实例走来源账户的
// 映射装载（与网关选项上下文 COALESCE(source_accounts.id, accounts.id) 同口径）。
func TestLoadAccountForGroupAuthorizedInstanceMappings(t *testing.T) {
	h := openTestDBPostgres(t)
	h.seedAccount(t, "acc-src")
	targetID := h.seedModel(t, "acc-src", "src-target")
	h.seedMapping(t, "acc-src", "src-alias", "exact", "chat_completions", "conn-acc-src", targetID, "chat_completions", 1)
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("resource_authorizations")+` (
	    id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id,
	    scope, status, created_by, created_at, updated_at
	  ) VALUES ('authz-1', 'account', 'acc-src', 'sys-1', 'sys-1', 'use', 'active', 'sys-1', ?, ?)`),
		nowMillisText(), nowMillisText())
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("accounts")+` (
	    id, system_account_id, name, account_type, status, schedulable,
	    connection_driver_code, health_check_endpoint_mode, credentials_encrypted,
	    authorization_instance_authorization_id, authorization_instance_source_account_id,
	    authorization_instance_owner_system_account_id, created_at, updated_at
	  ) VALUES ('acc-inst', 'sys-1', '授权实例', 'api_key', 'active', 1, 'gpt', 'chat_json', ?, 'authz-1', 'acc-src', 'sys-1', ?, ?)`),
		h.sealCredentials(t, map[string]any{"api_key": "sk-instance"}), nowMillisText(), nowMillisText())
	h.exec(t, h.store.bind(`INSERT INTO `+h.store.table("group_accounts")+` (group_id, system_account_id, account_id, enabled, created_at, updated_at) VALUES ('group-1', 'sys-1', 'acc-inst', 1, ?, ?)`),
		nowMillisText(), nowMillisText())

	candidate, err := h.store.LoadAccountForGroup(context.Background(), "group-1", "acc-inst", "sys-1")
	if err != nil {
		t.Fatal(err)
	}
	if candidate == nil {
		t.Fatal("授权实例候选不得为空")
	}
	if candidate.CredentialSourceAccountID != "acc-src" {
		t.Fatalf("凭据来源=%q", candidate.CredentialSourceAccountID)
	}
	if len(candidate.ModelMappings) != 1 || candidate.ModelMappings[0].SourceModel != "src-alias" ||
		candidate.ModelMappings[0].UpstreamModel != "src-target" {
		t.Fatalf("授权实例必须装载来源账户映射: %+v", candidate.ModelMappings)
	}
}
