package proberepo

// 授权实例读面（2026-11-21，账户多 key 退役修订 2026-12-10）：实例行不承载
// 资源事实——凭据列是 "{}" 占位、无自身连接行，身份/健康检查都归来源账户。
// LoadAccountForTest 必须按来源账户投影，否则 jobs
// account-connectivity-health 会在解密占位凭据时把实例按候选缺失跳过。非实例
// 行保持原有投影。原「Key 运行态归来源账户」投影与池不可用阻断断言随
// account_api_key_runtime_states 表（schema rev46 DROP）删除，凭据恒为来源
// 账户唯一 api_key。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountquality"
)

func TestW7CLoadAccountForTestAuthorizedInstanceSourceFacts(t *testing.T) {
	h := openTestDBPostgres(t)
	ctx := context.Background()

	// 实例行：凭据 "{}" 占位、health/身份列 NULL、无自身连接行（生产实例同形）。
	// revision 38：协议身份不落库（来源账户连接行 surface 派生）。
	h.exec(t, `INSERT INTO juhe_business.accounts
		(id, system_account_id, name, account_type, status, credentials_encrypted, connection_driver_code,
		 authorization_instance_authorization_id, authorization_instance_source_account_id,
		 authorization_instance_owner_system_account_id, created_at, updated_at)
		VALUES ('inst-health', 'sys-grantee', '实例', 'api_key', 'active', '{}', 'gpt',
		 'authz-health', 'src-health', 'sys-owner', $1, $1)`, nowMillisText())
	h.exec(t, `INSERT INTO juhe_business.accounts
		(id, system_account_id, name, account_type, status, credentials_encrypted, connection_driver_code,
		 health_check_endpoint_mode, created_at, updated_at)
		VALUES ('src-health', 'sys-owner', '来源', 'api_key', 'active', $1, 'gpt',
		 'embeddings_json', $2, $2)`,
		h.sealCredentials(t, map[string]any{"api_keys": []any{"sk-src-one", "sk-src-two"}}), nowMillisText())
	// v27 契约：检查模型是支持项引用（实例行自身为 NULL，读取来源账户的有效值）。
	srcCheckModelID := h.seedModel(t, "src-health", "gpt-health-model")
	h.exec(t, `UPDATE juhe_business.accounts SET health_check_supported_model_id = $1 WHERE id = 'src-health'`, srcCheckModelID)
	h.seedProbeConnection(t, "src-health", "gpt_openai_v1", "https://source.example.com/v1", "embeddings_json")
	h.exec(t, `INSERT INTO juhe_business.resource_authorizations
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id, status, created_by, created_at, updated_at)
		VALUES ('authz-health', 'account', 'src-health', 'sys-owner', 'sys-grantee', 'active', 'sys-owner', $1, $1)`, nowMillisText())
	// 接收方自有分组 + 实例绑定（LoadAccountForTest 的 BoundGroupID 与分组
	// 访问身份都取实例行 system_account_id）。
	h.exec(t, `INSERT INTO juhe_business.groups (id, system_account_id, name, enabled, created_at, updated_at)
		VALUES ('group-health', 'sys-grantee', 'g', 1, $1, $1)`, nowMillisText())
	h.exec(t, `INSERT INTO juhe_business.group_accounts (group_id, system_account_id, account_id, enabled, created_at, updated_at)
		VALUES ('group-health', 'sys-grantee', 'inst-health', 1, $1, $1)`, nowMillisText())

	// Key 运行态 seed 已随账户多 key 退役删除（2026-12-10）：原「Key 运行态只
	// 写在来源账户上（按 CredentialSourceAccountID 落库）」的池不可用投影随
	// account_api_key_runtime_states 表（schema rev46 DROP）删除。

	view, err := h.store.LoadAccountForTest(ctx, "inst-health")
	if err != nil || view == nil {
		t.Fatalf("实例视图不得因 \"{}\" 占位凭据返回空: view=%v err=%v", view, err)
	}
	if view.ProviderCode != "gpt" {
		t.Fatalf("实例 Provider 必须投影来源: provider=%q", view.ProviderCode)
	}
	if view.HealthCheckModel != "gpt-health-model" || view.HealthCheckEndpointMode != "embeddings_json" {
		t.Fatalf("实例健康检查配置必须投影来源: model=%q mode=%q", view.HealthCheckModel, view.HealthCheckEndpointMode)
	}
	keys, _ := view.Credentials["api_keys"].([]any)
	if len(keys) != 2 || keys[0] != "sk-src-one" || keys[1] != "sk-src-two" {
		t.Fatalf("实例凭据必须取来源封套: %#v", view.Credentials)
	}
	if len(view.SupportedModels) != 1 || view.SupportedModels[0] != "gpt-health-model" {
		t.Fatalf("实例支持模型必须取来源: %#v", view.SupportedModels)
	}
	if view.BoundGroupID != "group-health" {
		t.Fatalf("实例绑定分组 = %q", view.BoundGroupID)
	}
	// APIKeyRuntime 统计与 api_key_pool_unavailable 阻塞臂已随账户多 key 退役
	// 删除（2026-12-10）。
	if !view.EffectiveAvailable {
		t.Fatalf("单 key 来源账户必须可用: %q", view.EffectiveAvailabilityStatus)
	}

	// 探针视图必须使用来源连接/凭据（runner 的后续 LoadAccountForGroup 路径）。
	probe, err := h.store.LoadProbeView(ctx, accountquality.ProbeRequest{
		AccountID: "inst-health", GroupID: "group-health", SystemAccountID: "sys-grantee", Full: true,
	})
	if err != nil || probe == nil {
		t.Fatalf("实例探针视图: view=%v err=%v", probe, err)
	}
	if probe.BaseURL != "https://source.example.com/v1" || probe.ConnectionPresetCode != "gpt_openai_v1" {
		t.Fatalf("实例探针连接必须取来源: base=%q preset=%q", probe.BaseURL, probe.ConnectionPresetCode)
	}
	if probe.SelectedAPIKey != "sk-src-one" {
		t.Fatalf("实例探针凭据必须取来源: selected=%q", probe.SelectedAPIKey)
	}

	// 实例自身没有连接行。
	var ownConnections int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM juhe_business.account_connections WHERE account_id = 'inst-health'`).Scan(&ownConnections); err != nil {
		t.Fatal(err)
	}
	if ownConnections != 0 {
		t.Fatalf("实例连接行数 = %d", ownConnections)
	}

	// OAuth 来源投影用例已随账户类型维度退场删除
	//（PLAN-20261130T030430596Z）：账户只剩 API Key 形态，来源事实投影由上方
	// src-health 覆盖。

	// 非实例对照：自身凭据读取不变（账户多 key 退役后为单 key 凭据）。
	h.seedAccount(t, "acc-plain")
	plain, err := h.store.LoadAccountForTest(ctx, "acc-plain")
	if err != nil || plain == nil {
		t.Fatalf("普通账户视图: view=%v err=%v", plain, err)
	}
	if plain.Credentials["api_key"] != "sk-key-one" {
		t.Fatalf("普通账户凭据被错误改道: %#v", plain.Credentials)
	}
	if !plain.EffectiveAvailable {
		t.Fatalf("普通账户可用性被错误改道: %q", plain.EffectiveAvailabilityStatus)
	}
}
