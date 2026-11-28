package main

// G20 phase-3 account selector hydration assertions: the field-by-field
// contract of the full openAIAccountSecretFromRow port (rotation transient,
// fresh quality score, proxy profile, diagnostics, authorizations).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// seedHydratedAccount extends the fixture with a second account that carries
// a multi-key rotation pool, a proxy profile, runtime states and quality
// rows, plus an authorized third account exercising the access resolution.
func TestChainAccountsSelectorHydratesFullSecret(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	now := "2026-09-04T00:00:00.000Z"
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed row: %v: %v", query, err)
		}
	}

	// Proxy profile (Node proxy_profiles row with an encrypted password).
	proxyPassword, err := accounts.EncryptJSON("chain-test-secret", map[string]any{"password": "proxy-pass"})
	if err != nil {
		t.Fatalf("encrypt proxy password: %v", err)
	}
	seed(`INSERT INTO proxy_profiles (id, name, type, host, port, username, password_encrypted, enabled, created_at, updated_at)
		VALUES ('proxy_1', '出口一', 'http', '10.0.0.8', 8080, 'alice', ?, 1, ?, ?)`, proxyPassword, now, now)

	// Rotation pool account: two api keys with weights + one disabled
	// runtime state + a proxy profile binding.
	credentials, err := accounts.EncryptJSON("chain-test-secret", map[string]any{
		"api_keys":         []any{"sk-pool-key-a", "sk-pool-key-b", "sk-pool-key-a"},
		"api_key_weights":  []any{2.0, 3.0},
		"base_url":         "https://pool.example.com/v1",
		"api_key_strategy": "weighted_round_robin",
	})
	if err != nil {
		t.Fatalf("encrypt credentials: %v", err)
	}
	seed(`INSERT INTO accounts (id, system_account_id, protocol_code, protocol_version, name, type, status, schedulable, concurrency_limit, priority, credentials_encrypted, proxy_profile_id, cooldown_until, last_error_message, stream_failure_count, stream_failure_window_started_at, deleted_at, health_check_endpoint_mode) VALUES ('acc_pool', ?, 'openai', 'v1', '池化账户', 'api_key', 'active', 1, 7, 3, ?, 'proxy_1', '2020-01-01T00:00:00.000Z', '上游已限流', 4, '2026-09-03T10:00:00.000Z', NULL, 'chat_json')`,
		fixture.systemAccount, credentials)
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, local_priority, created_at)
		VALUES (?, ?, 'acc_pool', 1, 2, ?)`, fixture.groupID, fixture.systemAccount, now)
	// B4 第一批单连接事实源：BaseURL 断言值移到连接行（health_check_connection_id
	// 指向的 enabled 连接）；credentials.base_url 不再是事实源。
	seed(`INSERT INTO account_connections (id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ('conn_acc_pool', 'acc_pool', 'gpt_openai_v1', 'openai_v1', 'https://pool.example.com/v1', 1, ?, ?)`, now, now)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id, created_at)
		VALUES ('acc_pool', 'asm_acc_pool_gpt-test', 'gpt-test', 'exact', 'mdl_gpt-test', ?)`, now)
	seed(`UPDATE accounts SET health_check_connection_id = 'conn_acc_pool', health_check_supported_model_id = 'asm_acc_pool_gpt-test' WHERE id = 'acc_pool'`)
	seed(`INSERT INTO account_api_key_runtime_states (account_id, key_fingerprint, key_index, status, cooldown_until, recovery_started_at, updated_at)
		VALUES ('acc_pool', ?, 1, 'temporary_unavailable', '2026-09-04T01:00:00.000Z', '2026-09-03T23:00:00.000Z', ?)`,
		chainFingerprintAPIKey("chain-test-secret", "sk-pool-key-b"), now)

	// Fresh quality row on the stats database (a far-future last_sample_at
	// keeps the 24h freshness window satisfied regardless of the wall clock).
	seedStats := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.statsDB.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed stats row: %v: %v", query, err)
		}
	}
	seedStats(`INSERT INTO account_quality_scores (account_id, quality_score, quality_state, ewma_first_token_ms, last_sample_at, updated_at)
		VALUES ('acc_pool', 12.5, 'healthy', 640.5, '2999-01-01T00:00:00.000Z', ?)`, now)

	result, err := fixture.selector.ListOpenAIAccountsForGroupResult(context.Background(), fixture.groupID, fixture.systemAccount,
		gatewayruntimecache.OpenAIAccountsForGroupOptions{})
	if err != nil {
		t.Fatalf("list accounts: %v", err)
	}
	var pool *gatewayruntimecache.OpenAIAccountSecret
	for index := range result.Accounts {
		if result.Accounts[index].ID == "acc_pool" {
			pool = &result.Accounts[index]
		}
	}
	if pool == nil {
		t.Fatalf("pool account missing from result: %+v", result.Diagnostics)
	}

	// Rotation pool projection: deduped api keys ride on the secret from the
	// credentials alone。APIKeyRuntimeStates 过渡为空：pool isolation 门依赖行内
	// provider 身份，候选窗口 provider_code 投影拆除后（供应商与上游协议面重构
	// 设计 §8）该门恒不触发——见 chainCandidateRow.ProviderCode 过渡注释；pool
	// isolation 的后续归属由组合根切片重定义。
	if len(pool.APIKeys) != 2 || pool.APIKeys[0] != "sk-pool-key-a" || pool.APIKeys[1] != "sk-pool-key-b" {
		t.Fatalf("apiKeys = %v", pool.APIKeys)
	}
	if pool.APIKey != "sk-pool-key-a" {
		t.Fatalf("apiKey = %q", pool.APIKey)
	}
	if len(pool.APIKeyRuntimeStates) != 0 {
		t.Fatalf("apiKeyRuntimeStates 过渡恒空 = %+v", pool.APIKeyRuntimeStates)
	}

	// Proxy profile hydration (Node proxyUrlFromRow).
	if pool.ProxyProfileID == nil || *pool.ProxyProfileID != "proxy_1" {
		t.Fatalf("proxyProfileId = %v", pool.ProxyProfileID)
	}
	if pool.ProxyURL == nil || *pool.ProxyURL != "http://alice:proxy-pass@10.0.0.8:8080" {
		t.Fatalf("proxyUrl = %v", pool.ProxyURL)
	}
	if pool.ProxyProfileUnavailable != nil {
		t.Fatalf("proxyProfileUnavailable = %v", pool.ProxyProfileUnavailable)
	}

	// Fresh quality score from the stats database.
	if pool.QualityScore == nil || *pool.QualityScore != 12.5 {
		t.Fatalf("qualityScore = %v", pool.QualityScore)
	}
	if pool.QualityState == nil || *pool.QualityState != "healthy" {
		t.Fatalf("qualityState = %v", pool.QualityState)
	}
	if pool.QualityEwmaFirstTokenMs == nil || *pool.QualityEwmaFirstTokenMs != 640.5 {
		t.Fatalf("qualityEwmaFirstTokenMs = %v", pool.QualityEwmaFirstTokenMs)
	}

	// Diagnostics + runtime fields.
	if pool.ConcurrencyLimit != 7 || pool.Priority != 2 {
		t.Fatalf("dispatch projection = %d/%d", pool.ConcurrencyLimit, pool.Priority)
	}
	// local_super_priority_enabled / local_fallback_enabled default to 0.
	if pool.SuperPriorityEnabled || pool.FallbackEnabled {
		t.Fatalf("super/fallback = %v/%v", pool.SuperPriorityEnabled, pool.FallbackEnabled)
	}
	if pool.LastErrorMessage == nil || *pool.LastErrorMessage != "上游已限流" {
		t.Fatalf("lastErrorMessage = %v", pool.LastErrorMessage)
	}
	if pool.StreamFailureCount != 4 {
		t.Fatalf("streamFailureCount = %d", pool.StreamFailureCount)
	}
	if pool.StreamFailureWindowStartedAt == nil || *pool.StreamFailureWindowStartedAt != "2026-09-03T10:00:00.000Z" {
		t.Fatalf("streamFailureWindowStartedAt = %v", pool.StreamFailureWindowStartedAt)
	}
	if pool.CooldownUntil == nil || *pool.CooldownUntil != "2020-01-01T00:00:00.000Z" {
		t.Fatalf("cooldownUntil = %v", pool.CooldownUntil)
	}
	if pool.BaseURL != "https://pool.example.com/v1" {
		t.Fatalf("baseUrl = %q", pool.BaseURL)
	}
	if pool.ConfigRevision == nil || *pool.ConfigRevision != 1 {
		t.Fatalf("configRevision = %v (Node Number(x ?? 1))", pool.ConfigRevision)
	}
	// provider 身份不可读后端点模式归一落到 openai 四模式默认（chat/responses；
	// 此前 provider 'openai' 收窄为 chat 两模式——供应商身份随 §8 退役后的过渡
	// 形态，与 chainNormalizeOpenAIEndpointModesForRuntime 空 provider 分支一致）。
	if len(pool.SupportedEndpointModes) != 4 {
		t.Fatalf("supportedEndpointModes = %v", pool.SupportedEndpointModes)
	}
	if pool.CredentialSourceAccountID != nil {
		t.Fatalf("credentialSourceAccountId must stay unset for non-authorized accounts: %v", pool.CredentialSourceAccountID)
	}
	if pool.DispatchRevision != nil {
		t.Fatalf("dispatchRevision = %v (NULL column)", pool.DispatchRevision)
	}

	diagnostics := result.Diagnostics
	if diagnostics == nil {
		t.Fatal("diagnostics missing")
	}
	// scan = final * 2 (Node openai-account-selector.types.ts:208
	// gatewayDispatchAccountCandidateScanLimit = limit * 2).
	if diagnostics.FinalLimit != 20 || diagnostics.ScanLimit != 40 || diagnostics.HydrationBatchCount != 1 {
		t.Fatalf("diagnostics limits = %+v", diagnostics)
	}
	if diagnostics.CandidateRowCount != 2 || diagnostics.EligibleRowCount != 2 || diagnostics.FinalAccountCount != 2 {
		t.Fatalf("diagnostics counts = %+v", diagnostics)
	}
	if diagnostics.ScanLimitReached {
		t.Fatal("scanLimitReached must be false for two rows")
	}
}

// TestChainAccountsSelectorModelRankWindow covers the model-candidate
// window: 方案B（2026-10-24）后同族改名映射（chat_completions→chat_completions）
// 与直连同权 rank 0；无支持模型账户 rank 2；未命中模型（ELSE 3）由 base window
// 兜底合流。
func TestChainAccountsSelectorModelRankWindow(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	now := "2026-09-04T00:00:00.000Z"
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed row: %v: %v", query, err)
		}
	}
	credentials, err := accounts.EncryptJSON("chain-test-secret", map[string]any{"api_key": "sk-upstream"})
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	// Mapped account: serves gpt-test through an enabled mapping. B4 第一批
	// 目标形态：映射行走 account_entry_mappings（target_supported_model_id 复合
	// 外键锁定同一账户的支持项，装载器 JOIN account_supported_models 取
	// upstream_model），账户带 enabled 连接行以通过 secret 单连接事实源水合。
	seed(`INSERT INTO accounts (id, system_account_id, protocol_code, protocol_version, name, type, status, schedulable, credentials_encrypted, deleted_at) VALUES ('acc_mapped', ?, 'openai', 'v1', '映射账户', 'api_key', 'active', 1, ?, NULL)`,
		fixture.systemAccount, credentials)
	seed(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at)
		VALUES (?, ?, 'acc_mapped', 1, ?)`, fixture.groupID, fixture.systemAccount, now)
	seed(`INSERT INTO account_connections (id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at)
		VALUES ('conn_acc_mapped', 'acc_mapped', 'gpt_openai_v1', 'openai_v1', 'https://mapped.example.invalid/v1', 1, ?, ?)`, now, now)
	seed(`INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, catalog_model_id, created_at)
		VALUES ('acc_mapped', 'asm_acc_mapped_gpt-test', 'gpt-test', 'exact', 'mdl_gpt-test', ?)`, now)
	seed(`UPDATE accounts SET health_check_connection_id = 'conn_acc_mapped', health_check_supported_model_id = 'asm_acc_mapped_gpt-test' WHERE id = 'acc_mapped'`)
	seed(`INSERT INTO account_entry_mappings (id, account_id, source_model, source_match_mode, source_endpoint_family, target_connection_id, target_supported_model_id, target_endpoint_family, enabled, created_at, updated_at)
		VALUES ('entmap_acc_mapped_gpt-pro', 'acc_mapped', 'gpt-pro', 'exact', 'chat_completions', 'conn_acc_mapped', 'asm_acc_mapped_gpt-test', 'chat_completions', 1, ?, ?)`, now, now)

	result, err := fixture.selector.ListOpenAIAccountsForGroupResult(context.Background(), fixture.groupID, fixture.systemAccount,
		gatewayruntimecache.OpenAIAccountsForGroupOptions{RequestedModel: "gpt-pro", RequestedEndpointFamily: "chat_completions"})
	if err != nil {
		t.Fatalf("list accounts: %v", err)
	}
	if len(result.Accounts) != 2 {
		t.Fatalf("accounts = %d (mapped + direct)", len(result.Accounts))
	}
	if result.Accounts[0].ID != "acc_mapped" || result.Accounts[1].ID != fixture.accountID {
		t.Fatalf("model rank order = %v, %v", result.Accounts[0].ID, result.Accounts[1].ID)
	}
	if result.Diagnostics == nil || result.Diagnostics.EligibleRowCount != 2 {
		t.Fatalf("diagnostics = %+v", result.Diagnostics)
	}
	// 方案B：同族改名映射（chat→chat 别名）rank 0，与直连同权；显式断言
	// 候选窗口 SQL 的 rank 判定不再把同族改名降为 1。
	groupAccess, err := fixture.selector.resolveGroupAccess(context.Background(), fixture.groupID, fixture.systemAccount)
	if err != nil {
		t.Fatalf("resolve group access: %v", err)
	}
	_, ranks, err := fixture.selector.listModelCandidateRows(context.Background(), fixture.groupID, groupAccess,
		now, "gpt-pro", "chat_completions", false, false)
	if err != nil {
		t.Fatalf("list model candidate rows: %v", err)
	}
	if ranks["acc_mapped"] != 0 {
		t.Fatalf("same-family rename mapping rank = %d, want 0 (plan B)", ranks["acc_mapped"])
	}

	// An unknown model ranks the no-supported-model account class first and
	// keeps the base-window remainder behind it (Node merge behaviour: the
	// base window re-adds the rank-3 account behind the ranked one).
	unknown, err := fixture.selector.ListOpenAIAccountsForGroupResult(context.Background(), fixture.groupID, fixture.systemAccount,
		gatewayruntimecache.OpenAIAccountsForGroupOptions{RequestedModel: "gpt-missing"})
	if err != nil {
		t.Fatalf("list unknown model accounts: %v", err)
	}
	if len(unknown.Accounts) != 2 {
		t.Fatalf("unknown model accounts = %d", len(unknown.Accounts))
	}
	if unknown.Accounts[0].ID != "acc_mapped" || unknown.Accounts[1].ID != fixture.accountID {
		t.Fatalf("unknown model order = %v, %v", unknown.Accounts[0].ID, unknown.Accounts[1].ID)
	}
}

// TestChainAccountsSelectorUnavailableCooldown covers the availability
// gates: cooldown rows leave the default window and return with
// includeUnavailable, carrying the unavailable status projection.
func TestChainAccountsSelectorUnavailableCooldown(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	if _, err := db.Exec(fixtureBind(`UPDATE accounts SET status = 'temporary_unavailable', cooldown_until = '2999-01-01T00:00:00.000Z' WHERE id = ?`), fixture.accountID); err != nil {
		t.Fatalf("cooldown account: %v", err)
	}
	defaultWindow, err := fixture.selector.ListOpenAIAccountsForGroupResult(context.Background(), fixture.groupID, fixture.systemAccount, gatewayruntimecache.OpenAIAccountsForGroupOptions{})
	if err != nil {
		t.Fatalf("default window: %v", err)
	}
	if len(defaultWindow.Accounts) != 0 {
		t.Fatalf("default window accounts = %d", len(defaultWindow.Accounts))
	}
	includeUnavailable, err := fixture.selector.ListOpenAIAccountsForGroupResult(context.Background(), fixture.groupID, fixture.systemAccount,
		gatewayruntimecache.OpenAIAccountsForGroupOptions{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("includeUnavailable window: %v", err)
	}
	if len(includeUnavailable.Accounts) != 1 || includeUnavailable.Accounts[0].Status != "temporary_unavailable" {
		t.Fatalf("includeUnavailable accounts = %+v", includeUnavailable.Accounts)
	}
	if !includeUnavailable.Diagnostics.ScanLimitReached {
		if includeUnavailable.Diagnostics.CandidateRowCount != 1 {
			t.Fatalf("diagnostics = %+v", includeUnavailable.Diagnostics)
		}
	}
}

// TestChainAccountsSelectorGroupAuthorization covers the authorized-group
// branch: group access metadata + the authorized account projection.
func TestChainAccountsSelectorGroupAuthorization(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	now := "2026-09-04T00:00:00.000Z"
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed row: %v: %v", query, err)
		}
	}
	grantee := "sys_grantee"
	seed(`INSERT INTO system_accounts (id, status, image_generation_enabled) VALUES (?, 'active', 1)`, grantee)
	//（授权额度域已随 revision 31 退役；组级授权行走 send-and-claim 完整
	// 链：runtime 行 + grant + grant 背书 source + settings 领取行。）
	chainSeedAuthorizationClaimChain(t, db, "authz_group", "group", fixture.groupID,
		fixture.systemAccount, grantee, "team", "team_1", "2999-01-01T00:00:00.000Z")
	seed(`INSERT INTO group_authorization_settings (authorization_id, system_account_id, group_id, group_type)
		VALUES ('authz_group', ?, ?, 'personal')`, grantee, fixture.groupID)

	groupAccess, err := fixture.selector.resolveGroupAccess(context.Background(), fixture.groupID, grantee)
	if err != nil {
		t.Fatalf("resolve group access: %v", err)
	}
	if groupAccess == nil {
		t.Fatal("group access missing for grantee")
	}
	if groupAccess.GroupAccessType != "authorized" || groupAccess.GroupAuthorizationID == nil || *groupAccess.GroupAuthorizationID != "authz_group" {
		t.Fatalf("group access = %+v", groupAccess)
	}
	// （GroupAuthorizationQuotaLimited 断言随授权额度域退役删除：runtime
	// 元数据不再携带额度受限位。）
	if groupAccess.GroupAuthorizationSourceType == nil || *groupAccess.GroupAuthorizationSourceType != "team" {
		t.Fatalf("source type = %v", groupAccess.GroupAuthorizationSourceType)
	}
	if groupAccess.GroupAuthorizationSourceTeamID == nil || *groupAccess.GroupAuthorizationSourceTeamID != "team_1" {
		t.Fatalf("source team = %v", groupAccess.GroupAuthorizationSourceTeamID)
	}
	result, err := fixture.selector.ListOpenAIAccountsForGroupResult(context.Background(), fixture.groupID, grantee,
		gatewayruntimecache.OpenAIAccountsForGroupOptions{PreResolvedGroupAccess: groupAccess})
	if err != nil {
		t.Fatalf("list accounts for grantee: %v", err)
	}
	if len(result.Accounts) != 1 {
		t.Fatalf("grantee accounts = %d", len(result.Accounts))
	}
	account := result.Accounts[0]
	if account.AccountAccessType != "group_authorized" {
		t.Fatalf("accountAccessType = %q", account.AccountAccessType)
	}
	if account.GroupAuthorizationID == nil || *account.GroupAuthorizationID != "authz_group" {
		t.Fatalf("groupAuthorizationId = %v", account.GroupAuthorizationID)
	}
	if !strings.Contains(account.GroupOwnerSystemAccountID, "sys_owner") {
		t.Fatalf("groupOwnerSystemAccountId = %q", account.GroupOwnerSystemAccountID)
	}
	_ = now
	_ = time.Now
}
