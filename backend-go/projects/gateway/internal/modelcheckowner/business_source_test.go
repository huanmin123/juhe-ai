package modelcheckowner

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamenvelope"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamidentity"
)

func TestBusinessTargetSourceReadsScopedActiveAccount(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{
		businessSourceContractDDL()[0],
		businessSourceContractDDL()[3],
		businessSourceContractDDL()[4],
		businessSourceContractDDL()[5],
		businessSourceContractDDL()[6],
		businessSourceContractDDL()[7],
		businessSourceContractDDL()[8],
		businessSourceContractDDL()[9],
		businessSourceContractDDL()[10],
		businessSourceContractDDL()[2],
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	envelope := testCredentialEnvelope(t, "secret", `{"api_key":"key-1","supported_endpoint_modes":["responses_sse"]}`)
	sourceEnvelope := testCredentialEnvelope(t, "secret", `{"api_key":"source-key","supported_endpoint_modes":["responses_sse","interactions_json"]}`)
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('group-1','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-1','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	// 设计 §8 去供应商化 fixture：探针身份 = (connection_driver_code, 健康检查连接
	// preset)，base_url/启停在 account_connections。
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,name) VALUES ('acct-1','sys-1','gpt','api_key',3,7,'active', 1,'responses_sse','conn-acct-1',?,'Account 1')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-1','acct-1','gpt_openai_v1','https://example.invalid/v1', 1)`)
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,name) VALUES ('acct-2','sys-2','gpt','api_key',3,2,'active', 1,'responses_sse','conn-acct-2',?,'Account 2')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-2','acct-2','gpt_openai_v1','https://example.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('group-2','sys-2',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-2','sys-2','group-2', 1)`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,name) VALUES ('acct-3','sys-1','gpt','api_key',4,9,'active', 1,'responses_sse','conn-acct-3',?,'Account 3')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-3','acct-3','gpt_openai_v1','https://example.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-3','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	// v27：探针模型必须经账户支持项声明，先给各资源账户补 exact 锚点。
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	seedMappingSupported(t, db, "acct-2", "gpt-5.6-sol")
	seedMappingSupported(t, db, "acct-3", "gpt-5.6-sol")
	if _, err := db.Exec(`INSERT INTO model_quality_policies(system_account_id,revision,profile,manual_enforcement_enabled,penalty_threshold,penalty_action,recovery_interval_minutes,timeout_penalty_enabled,custom_question_ids) VALUES ('sys-1',4,'quick', 1,82,'fallback',15, FALSE,NULL)`); err != nil {
		t.Fatal(err)
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	source.now = func() time.Time { return time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC) }
	globalRequest, err := source.BuildScopedRequest(context.Background(), ManagementScope{ActorSystemAccountID: "sys-admin", AllSystemAccounts: true}, RunCommand{TargetType: "account", TargetID: "acct-2", Model: "gpt-5.6-sol"})
	if err != nil || globalRequest.SystemAccountID != "sys-2" || globalRequest.ActorSystemAccountID != "sys-admin" {
		t.Fatalf("global request must preserve target owner and administrator actor: request=%+v err=%v", globalRequest, err)
	}
	globalComparison, err := source.BuildScopedRequest(context.Background(), ManagementScope{ActorSystemAccountID: "sys-admin", AllSystemAccounts: true}, RunCommand{TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol", Profile: "full", TrustedComparison: true, TrustedComparisonID: "acct-2"})
	if err != nil || globalComparison.SystemAccountID != "sys-1" || globalComparison.TrustedComparisonSystemAccountID != "sys-2" {
		t.Fatalf("global comparison must independently freeze both account owners: request=%+v err=%v", globalComparison, err)
	}
	globalComparisonTarget, err := source.ComparisonResolver()(context.Background(), globalComparison)
	if err != nil || globalComparisonTarget.ConfigRevision != "3" || globalComparisonTarget.DispatchRevision != 2 {
		t.Fatalf("global comparison must resolve in its own target tenant: target=%+v err=%v", globalComparisonTarget, err)
	}
	selectedRequest, err := source.BuildScopedRequest(context.Background(), ManagementScope{ActorSystemAccountID: "sys-admin", SelectedSystemAccountID: "sys-2"}, RunCommand{TargetType: "account", TargetID: "acct-2", Model: "gpt-5.6-sol"})
	if err != nil || selectedRequest.SystemAccountID != "sys-2" || selectedRequest.ActorSystemAccountID != "sys-admin" {
		t.Fatalf("selected request must preserve target owner and administrator actor: request=%+v err=%v", selectedRequest, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=? WHERE id='acct-1'`, `{"enabled":true,"timezone":"UTC","mode":"allow_windows","windows":[{"daysOfWeek":[7],"start":"11:00","end":"13:00"}]}`); err != nil {
		t.Fatal(err)
	}
	target, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil {
		t.Fatal(err)
	}
	if target.Endpoint != "https://example.invalid/v1" || target.TargetName != "Account 1" || target.TargetOwnerSystemAccountID != "sys-1" || target.GroupID != "group-1" || target.DispatchRevision != 7 || target.Headers.Get("Authorization") != "Bearer key-1" || target.EndpointMode != "responses_sse" || !sameStringSet(target.SupportedEndpointModes, []string{"responses_sse"}) {
		t.Fatalf("target=%+v headers=%v", target, target.Headers)
	}
	if !target.OwnPhysicalAccount {
		t.Fatalf("physical account target must retain immutable physical-account fact: %+v", target)
	}
	// v27：映射解析在 exact 直连之后——摘除 sol 锚点，让 gpt-5.6-sol 只经
	// 映射改写到 terra，锁定同族映射冻结 family 与请求形状。
	w11eExec(t, db, `DELETE FROM account_supported_models WHERE account_id='acct-1' AND id='`+supportedModelID("gpt-5.6-sol")+`'`)
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	mappedOwner, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil || mappedOwner.UpstreamModel != "gpt-5.6-terra" || mappedOwner.SourceEndpointFamily != modelcheckprotocol.EndpointResponses || mappedOwner.UpstreamEndpointFamily != modelcheckprotocol.EndpointResponses || mappedOwner.UpstreamProtocol != modelcheckprotocol.ProtocolOpenAIResponses || mappedOwner.UpstreamEndpointMode != modelcheckprotocol.EndpointModeResponsesSSE {
		t.Fatalf("owner Responses same-family mapping must freeze family and request shape: target=%+v err=%v", mappedOwner, err)
	}
	w11eExec(t, db, `DELETE FROM account_entry_mappings WHERE account_id='acct-1'`)
	w11eExec(t, db, `DELETE FROM account_supported_models WHERE account_id='acct-1'`)
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=? WHERE id='acct-1'`, `{"enabled":true,"timezone":"UTC","mode":"allow_windows","windows":[{"daysOfWeek":[7],"start":"13:00","end":"14:00"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil {
		t.Fatal("schedule-denied account must reject target resolution")
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=? WHERE id='acct-1'`, `{`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil {
		t.Fatal("invalid availability schedule must reject target resolution")
	}
	if _, err := db.Exec(`UPDATE accounts SET availability_schedule_json=NULL WHERE id='acct-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE groups SET system_account_id='sys-2' WHERE id='group-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil {
		t.Fatal("foreign group owner must reject target resolution")
	}
	if _, err := db.Exec(`UPDATE groups SET system_account_id='sys-1' WHERE id='group-1'`); err != nil {
		t.Fatal(err)
	}
	for _, update := range []string{
		`UPDATE accounts SET account_expires_at='2000-01-01T00:00:00Z' WHERE id='acct-1'`,
		`UPDATE accounts SET account_expires_at=NULL,cooldown_until='2099-01-01T00:00:00Z' WHERE id='acct-1'`,
		`UPDATE accounts SET cooldown_until='not-a-timestamp' WHERE id='acct-1'`,
		`UPDATE accounts SET cooldown_until=NULL,last_error_code='account_expired' WHERE id='acct-1'`,
	} {
		if _, err := db.Exec(update); err != nil {
			t.Fatal(err)
		}
		if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil {
			t.Fatalf("account availability fence must reject update %q", update)
		}
	}
	if _, err := db.Exec(`UPDATE accounts SET last_error_code=NULL WHERE id='acct-1'`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,authorization_instance_authorization_id,name) VALUES ('acct-authorized','sys-1','gpt','api_key',3,6,'active', 1,'responses_sse','conn-acct-auth',?,'authorization-1','Authorized Account')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-auth','acct-authorized','gpt_openai_v1','https://example.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-authorized','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO resource_authorizations(id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,scope,status,expires_at) VALUES ('authorization-1','account','source-account-1','sys-1','sys-1','use','active',NULL)`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,name) VALUES ('source-account-1','sys-1','gpt','api_key',3,8,'active', 1,'responses_json','conn-source-1',?,'Source Account')`, sourceEnvelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-source-1','source-account-1','gpt_openai_v1','https://example.invalid/v1', 1)`)
	if _, err := db.Exec(`UPDATE accounts SET authorization_instance_source_account_id='source-account-1' WHERE id='acct-authorized'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE group_accounts SET account_authorization_id='authorization-1' WHERE account_id='acct-authorized'`); err != nil {
		t.Fatal(err)
	}
	// v27：授权实例的探针身份与支持模型都读物理 source 账户，先补 exact 锚点。
	seedMappingSupported(t, db, "source-account-1", "gpt-5.6-sol")
	authorizedRequest, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol"})
	if err != nil || authorizedRequest.OwnPhysicalAccount || authorizedRequest.TargetID != "acct-authorized" {
		t.Fatalf("authorized account must resolve through source account: request=%+v err=%v", authorizedRequest, err)
	}
	nowCalls := 0
	source.now = func() time.Time {
		nowCalls++
		return time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	}
	authorizedTarget, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol"})
	if nowCalls != 1 {
		t.Fatalf("authorized target availability must use one frozen clock value, calls=%d", nowCalls)
	}
	if err != nil || authorizedTarget.TargetName != "Authorized Account" || authorizedTarget.TargetOwnerSystemAccountID != "sys-1" || authorizedTarget.GroupID != "group-1" || authorizedTarget.ProviderCode != "gpt" || authorizedTarget.Headers.Get("Authorization") != "Bearer source-key" || authorizedTarget.OwnPhysicalAccount || authorizedTarget.ConfigRevision != "3" || authorizedTarget.SourceConfigRevision != "3" || authorizedTarget.DispatchRevision != 6 || authorizedTarget.SourceDispatchRevision != 8 || authorizedTarget.CredentialSourceAccountID != "source-account-1" || authorizedTarget.EndpointMode != "responses_sse" || !sameStringSet(authorizedTarget.SupportedEndpointModes, []string{"responses_sse", "interactions_json"}) {
		t.Fatalf("authorized target must use source credentials: target=%+v err=%v", authorizedTarget, err)
	}
	// v27：authorized 映射段——摘除 source 的 sol 直连锚点，改用映射
	// gpt-5.6-sol→terra 解析，锁定 source 身份与 upstream family 冻结。
	w11eExec(t, db, `DELETE FROM account_supported_models WHERE account_id='source-account-1' AND id='`+supportedModelID("gpt-5.6-sol")+`'`)
	seedMappingEntry(t, db, "source-account-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	mappedAuthorized, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol"})
	if err != nil || mappedAuthorized.UpstreamModel != "gpt-5.6-terra" || mappedAuthorized.SourceEndpointFamily != modelcheckprotocol.EndpointResponses || mappedAuthorized.UpstreamEndpointFamily != modelcheckprotocol.EndpointResponses || mappedAuthorized.UpstreamProtocol != modelcheckprotocol.ProtocolOpenAIResponses || mappedAuthorized.UpstreamEndpointMode != modelcheckprotocol.EndpointModeResponsesSSE || mappedAuthorized.CredentialSourceAccountID != "source-account-1" {
		t.Fatalf("authorized source mapping must freeze source identity and upstream family: target=%+v err=%v", mappedAuthorized, err)
	}
	w11eExec(t, db, `DELETE FROM account_entry_mappings WHERE account_id='source-account-1'`)
	w11eExec(t, db, `DELETE FROM account_supported_models WHERE account_id='source-account-1'`)
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol", SourceConfigRevision: "stale"}); err == nil || !strings.Contains(err.Error(), "source account config revision") {
		t.Fatalf("stale source config revision must be rejected: err=%v", err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol", SourceDispatchRevision: 7}); err == nil || !strings.Contains(err.Error(), "source account dispatch revision") {
		t.Fatalf("stale source dispatch revision must be rejected: err=%v", err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,authorization_instance_authorization_id,authorization_instance_source_account_id,name) VALUES ('acct-authorized-source','sys-1','gpt','api_key',3,6,'active', 1,'responses_sse','conn-acct-auth-src',?,NULL,'source-account-1','Authorized Source Account')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-auth-src','acct-authorized-source','gpt_openai_v1','https://example.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-authorized-source','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	sourceOnly, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-authorized-source", Model: "gpt-5.6-sol"})
	if err == nil || sourceOnly.TargetID != "" || !strings.Contains(err.Error(), "outside scope") {
		t.Fatalf("source-bound account without a valid grant must remain private: request=%+v err=%v", sourceOnly, err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-2", Model: "gpt-5.6-sol"}); err == nil {
		t.Fatal("cross-account target must be rejected")
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol", ConfigRevision: "2"}); err == nil || !strings.Contains(err.Error(), "config revision") {
		t.Fatalf("stale config revision err=%v", err)
	}
	// v27：恢复探针与后续 BuildRequest 仍需 sol 可解析，补回 acct-1 锚点。
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	if _, err := db.Exec(`UPDATE accounts SET status='quality_isolated',schedulable=0 WHERE id='acct-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil {
		t.Fatal("ordinary runs must reject a quality-isolated account")
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol", TriggerKind: string(SchedulerQualityRecovery)}); err != nil {
		t.Fatalf("quality recovery must resolve isolated unschedulable account: %v", err)
	}
	if _, err := db.Exec(`UPDATE accounts SET status='active',schedulable=1 WHERE id='acct-1'`); err != nil {
		t.Fatal(err)
	}
	request, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil {
		t.Fatal(err)
	}
	if request.PolicyRevision != "4" || !request.ManualEnforcementEnabled || !request.OwnPhysicalAccount || request.Threshold != 82 || request.PenaltyAction != "fallback" || request.RecoveryIntervalMinutes != 15 || request.ConfigRevision != "3" || request.SourceConfigRevision != "3" || request.SourceDispatchRevision != 7 || request.ProviderCode != "gpt" {
		t.Fatalf("built request=%+v", request)
	}
	if _, err := db.Exec(`UPDATE model_quality_policies SET manual_enforcement_enabled=0 WHERE system_account_id='sys-1'`); err != nil {
		t.Fatal(err)
	}
	diagnosticRequest, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil || diagnosticRequest.ManualEnforcementEnabled {
		t.Fatalf("manual policy disable must freeze into request: request=%+v err=%v", diagnosticRequest, err)
	}
	if _, err := db.Exec(`UPDATE model_quality_policies SET profile='full',manual_enforcement_enabled=1 WHERE system_account_id='sys-1'`); err != nil {
		t.Fatal(err)
	}
	quickRequest, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol", Profile: "quick"})
	if err != nil || quickRequest.Profile != "quick" || quickRequest.ProbeSetVersion != modelcheckprotocol.QuickProbeSetVersion {
		t.Fatalf("explicit quick request must not be constrained by quality policy: request=%+v err=%v", quickRequest, err)
	}
	comparisonRequest, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol", Profile: "full", TrustedComparison: true, TrustedComparisonID: "acct-3"})
	if err != nil {
		t.Fatal(err)
	}
	if !comparisonRequest.TrustedComparison || comparisonRequest.TrustedComparisonAccountID != "acct-3" || comparisonRequest.TrustedComparisonSystemAccountID != "sys-1" || comparisonRequest.TrustedComparisonConfigRevision != "4" || comparisonRequest.TrustedComparisonDispatchRevision != 9 || comparisonRequest.TrustedComparisonSourceConfigRevision != "4" || comparisonRequest.TrustedComparisonSourceDispatchRevision != 9 || comparisonRequest.ProbeSetVersion != modelcheckprotocol.ProbeSetVersion || !strings.Contains(comparisonRequest.IdentityKey, "comparison:sys-1:acct-3:4") {
		t.Fatalf("trusted comparison request=%+v", comparisonRequest)
	}
	comparisonTarget, err := source.ComparisonResolver()(context.Background(), comparisonRequest)
	if err != nil || comparisonTarget.ConfigRevision != "4" || comparisonTarget.DispatchRevision != 9 {
		t.Fatalf("trusted comparison target=%+v err=%v", comparisonTarget, err)
	}
	for name, mutate := range map[string]func(*RunRequest){
		"config":          func(request *RunRequest) { request.TrustedComparisonConfigRevision = "3" },
		"dispatch":        func(request *RunRequest) { request.TrustedComparisonDispatchRevision = 8 },
		"source config":   func(request *RunRequest) { request.TrustedComparisonSourceConfigRevision = "3" },
		"source dispatch": func(request *RunRequest) { request.TrustedComparisonSourceDispatchRevision = 8 },
	} {
		t.Run("comparison resolver stale "+name, func(t *testing.T) {
			stale := comparisonRequest
			mutate(&stale)
			if _, err := source.ComparisonResolver()(context.Background(), stale); err == nil {
				t.Fatalf("comparison resolver must propagate stale %s revision", name)
			}
		})
	}
	quickComparisonRequest, err := source.BuildRequest(context.Background(), "sys-1", RunCommand{TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol", Profile: "quick", TrustedComparison: true, TrustedComparisonID: "acct-3"})
	if err != nil || !quickComparisonRequest.TrustedComparison || quickComparisonRequest.Profile != "quick" || quickComparisonRequest.ProbeSetVersion != modelcheckprotocol.QuickProbeSetVersion {
		t.Fatalf("quick profile trusted comparison must preserve quick probe contract and comparison fences: request=%+v err=%v", quickComparisonRequest, err)
	}
	// v27：摘除 sol 锚点后请求名未声明，fail closed（目录门槛不再是准入条件）。
	w11eExec(t, db, `DELETE FROM account_supported_models WHERE account_id='acct-1' AND id='`+supportedModelID("gpt-5.6-sol")+`'`)
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil {
		t.Fatal("undeclared request model must fail closed")
	}
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	mapped, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil || mapped.UpstreamModel != "gpt-5.6-terra" {
		t.Fatalf("enabled mapping must resolve the configured upstream model: target=%+v err=%v", mapped, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET proxy_profile_id='proxy-1' WHERE id='acct-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}); err == nil || !strings.Contains(err.Error(), "proxy profile") {
		t.Fatalf("proxy-configured account with missing profile must fail closed, err=%v", err)
	}
	if _, err := db.Exec(`INSERT INTO proxy_profiles(id,system_account_id,name,enabled,type,host,port,username,password_encrypted) VALUES ('proxy-1','sys-1','proxy-1', TRUE,'http','127.0.0.1',8080,'',NULL)`); err != nil {
		t.Fatal(err)
	}
	proxied, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil || proxied.Client == nil {
		t.Fatalf("valid proxy profile must produce an explicit client: target=%+v err=%v", proxied, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET proxy_profile_id='proxy-1' WHERE id='acct-authorized'`); err != nil {
		t.Fatal(err)
	}
	// v27：代理回退段仍按 source 身份解析模型，映射段清空后重建 sol 锚点。
	seedMappingSupported(t, db, "source-account-1", "gpt-5.6-sol")
	instanceProxy, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol"})
	if err != nil || instanceProxy.Client == nil {
		t.Fatalf("authorized account without source proxy must fall back to instance proxy: target=%+v err=%v", instanceProxy, err)
	}
	if _, err := db.Exec(`UPDATE accounts SET proxy_profile_id='missing-instance-proxy' WHERE id='acct-authorized'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE accounts SET proxy_profile_id='proxy-1' WHERE id='source-account-1'`); err != nil {
		t.Fatal(err)
	}
	sourceProxy, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-authorized", Model: "gpt-5.6-sol"})
	if err != nil || sourceProxy.Client == nil {
		t.Fatalf("authorized account must prefer a valid source proxy over instance proxy: target=%+v err=%v", sourceProxy, err)
	}
}

func TestBusinessTargetSourceCheckContractIsReadOnly(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range businessSourceContractDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.CheckContract(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestBusinessTargetSourceCheckContractRejectsMissingHealthCheckEndpointMode(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ddls := businessSourceContractDDL()
	ddls[0] = strings.Replace(ddls[0], ",health_check_endpoint_mode TEXT", "", 1)
	for _, ddl := range ddls {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.CheckContract(context.Background()); err == nil || !strings.Contains(err.Error(), "accounts") {
		t.Fatalf("missing health_check_endpoint_mode must fail contract validation, err=%v", err)
	}
}

func TestBusinessTargetSourceCheckContractRejectsMissingUpstreamEndpointFamily(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// v16 契约：映射端点族由 account_entry_mappings.target_endpoint_family
	// 承载（旧 account_model_mappings.upstream_endpoint_family 退役）。
	ddls := businessSourceContractDDL()
	for index := range ddls {
		if strings.Contains(ddls[index], "CREATE TABLE account_entry_mappings") {
			ddls[index] = strings.Replace(ddls[index], ",target_endpoint_family TEXT", "", 1)
		}
	}
	for _, ddl := range ddls {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.CheckContract(context.Background()); err == nil || !strings.Contains(err.Error(), "account_entry_mappings") {
		t.Fatalf("missing target_endpoint_family must fail contract validation, err=%v", err)
	}
}

func TestBusinessTargetSourceRejectsInvalidEndpointModeConfiguration(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range businessSourceContractDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('group-1','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-1','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	credential := func(plaintext string) string { return testCredentialEnvelope(t, "secret", plaintext) }
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted) VALUES ('acct-1','sys-1','gpt','api_key',1,1,'active', 1,'responses_sse','conn-acct-1',?)`, credential(`{"api_key":"key","supported_endpoint_modes":["responses_sse","images_json"]}`))
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-1','acct-1','gpt_openai_v1','https://example.invalid/v1', 1)`)
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	request := RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"}
	target, err := source.Resolve(context.Background(), request)
	if err != nil || target.EndpointMode != "responses_sse" || !sameStringSet(target.SupportedEndpointModes, []string{"responses_sse", "images_json"}) {
		t.Fatalf("selected executable mode and Node-only capabilities must remain explicit: target=%+v err=%v", target, err)
	}
	for _, tc := range []struct {
		name       string
		mode       string
		credential string
	}{
		// 通用化准入：preset 词表不允许的形态（gpt_openai_v1 未声明 messages
		// 面）与非 8 标准文本模式（images_json）都在连接组合门拒绝。
		{name: "preset forbidden mode", mode: "messages_json", credential: `{"api_key":"key","supported_endpoint_modes":["messages_json"]}`},
		{name: "selected mode absent", mode: "responses_sse", credential: `{"api_key":"key","supported_endpoint_modes":["responses_json"]}`},
		{name: "malformed list", mode: "responses_sse", credential: `{"api_key":"key","supported_endpoint_modes":"responses_sse"}`},
		{name: "unsupported selected mode", mode: "images_json", credential: `{"api_key":"key","supported_endpoint_modes":["images_json"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.Exec(`UPDATE accounts SET health_check_endpoint_mode=?,credentials_encrypted=? WHERE id='acct-1'`, tc.mode, credential(tc.credential)); err != nil {
				t.Fatal(err)
			}
			if _, err := source.Resolve(context.Background(), request); err == nil {
				t.Fatal("invalid endpoint mode configuration must fail closed")
			}
		})
	}
}

func TestBusinessTargetFenceDetectsMappingAndCredentialDrift(t *testing.T) {
	db, err := openPGTestDB(t)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range businessSourceContractDDL() {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	envelope := testCredentialEnvelope(t, "secret", `{"api_key":"key-1","supported_endpoint_modes":["responses_sse"]}`)
	rotatedEnvelope := testCredentialEnvelope(t, "secret", `{"api_key":"key-2","supported_endpoint_modes":["responses_sse"]}`)
	if _, err := db.Exec(`INSERT INTO groups(id,system_account_id,enabled) VALUES ('group-1','sys-1',1)`); err != nil {
		t.Fatal(err)
	}
	w11eExec(t, db, `INSERT INTO accounts (id,system_account_id,connection_driver_code,account_type,config_revision,dispatch_revision,status,schedulable,health_check_endpoint_mode,health_check_connection_id,credentials_encrypted,name) VALUES ('acct-1','sys-1','gpt','api_key',3,7,'active', 1,'responses_sse','conn-acct-1',?,'Account 1')`, envelope)
	w11eExec(t, db, `INSERT INTO account_connections (id,account_id,connection_preset_code,base_url,enabled) VALUES ('conn-acct-1','acct-1','gpt_openai_v1','https://example.invalid/v1', 1)`)
	if _, err := db.Exec(`INSERT INTO group_accounts(account_id,system_account_id,group_id,enabled) VALUES ('acct-1','sys-1','group-1', 1)`); err != nil {
		t.Fatal(err)
	}
	seedMappingSupported(t, db, "acct-1", "gpt-5.6-sol")
	source, err := NewBusinessTargetSource(db, "secret")
	if err != nil {
		t.Fatal(err)
	}
	target, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil {
		t.Fatal(err)
	}
	fenceBefore, err := source.readTargetFence(context.Background(), "sys-1", "acct-1", target)
	if err != nil {
		t.Fatal(err)
	}
	// v27：摘除 sol 直连锚点后以映射 gpt-5.6-sol→terra 制造映射漂移。
	w11eExec(t, db, `DELETE FROM account_supported_models WHERE account_id='acct-1' AND id='`+supportedModelID("gpt-5.6-sol")+`'`)
	seedMappingEntry(t, db, "acct-1", "gpt-5.6-sol", "responses", "gpt-5.6-terra", "responses")
	mapped, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil || mapped.UpstreamModel != "gpt-5.6-terra" {
		t.Fatalf("mapping drift fixture target=%+v err=%v", mapped, err)
	}
	fenceAfterMapping, err := source.readTargetFence(context.Background(), "sys-1", "acct-1", mapped)
	if err != nil {
		t.Fatal(err)
	}
	if fenceAfterMapping == fenceBefore || sameTargetFence(target, mapped) {
		t.Fatalf("mapping change must move target fence: before=%s after=%s target=%+v mapped=%+v", fenceBefore, fenceAfterMapping, target, mapped)
	}
	if _, err := db.Exec(`UPDATE accounts SET credentials_encrypted=? WHERE id='acct-1'`, rotatedEnvelope); err != nil {
		t.Fatal(err)
	}
	rotated, err := source.Resolve(context.Background(), RunRequest{SystemAccountID: "sys-1", TargetType: "account", TargetID: "acct-1", Model: "gpt-5.6-sol"})
	if err != nil || rotated.Headers.Get("Authorization") != "Bearer key-2" {
		t.Fatalf("credential drift fixture target=%+v err=%v", rotated, err)
	}
	fenceAfterCredential, err := source.readTargetFence(context.Background(), "sys-1", "acct-1", rotated)
	if err != nil {
		t.Fatal(err)
	}
	if fenceAfterCredential == fenceAfterMapping || sameTargetFence(mapped, rotated) {
		t.Fatalf("credential change must move target fence: mapping=%s credential=%s mapped=%+v rotated=%+v", fenceAfterMapping, fenceAfterCredential, mapped, rotated)
	}
}

// TestCredentialHeadersAuthMatrix 锁定 owner 侧统一认证头矩阵：认证策略唯一
// 来源 = upstreamenvelope.ConnectionAuthStrategy(protocol, providerProtocolProfileID)；
// Anthropic 协议请求缺省写 anthropic-version: 2023-06-01（已有值不覆盖）；
// GLM Coding 与 Kimi Anthropic 兼容连接走 Bearer，其余 Anthropic 连接走
// x-api-key；Gemini native（含 generic Gemini）走 x-goog-api-key；OpenAI 家族
// 走 Bearer。不再有按 provider/profile 的特判或 provider/profile 不匹配校验。
func TestCredentialHeadersAuthMatrix(t *testing.T) {
	cases := []struct {
		name      string
		protocol  modelcheckprotocol.Protocol
		profileID string
		wantAuth  string // "bearer:<token>" / "xapi:<token>" / "goog:<token>"
		wantKey   string
	}{
		{name: "standard anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_anthropic_anthropic_v1", wantKey: "x-api-key"},
		{name: "deepseek anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_deepseek_anthropic_v1", wantKey: "x-api-key"},
		{name: "glm coding anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_glm_coding_anthropic_v1", wantAuth: "bearer:key", wantKey: ""},
		{name: "moonshot kimi anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_moonshot_anthropic_v1", wantAuth: "bearer:key", wantKey: ""},
		{name: "minimax anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_minimax_anthropic_v1", wantKey: "x-api-key"},
		{name: "volcengine anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_volcengine_anthropic_v1", wantKey: "x-api-key"},
		{name: "qwen anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_qwen_anthropic_v1", wantKey: "x-api-key"},
		{name: "generic anthropic", protocol: modelcheckprotocol.ProtocolAnthropic, profileID: "profile_generic_anthropic_v1", wantKey: "x-api-key"},
		{name: "gemini native", protocol: modelcheckprotocol.ProtocolGeminiNative, profileID: "profile_gemini_native_v1beta", wantAuth: "goog:key", wantKey: ""},
		{name: "generic gemini", protocol: modelcheckprotocol.ProtocolGeminiNative, profileID: "profile_generic_gemini_v1beta", wantAuth: "goog:key", wantKey: ""},
		{name: "gpt responses", protocol: modelcheckprotocol.ProtocolOpenAIResponses, profileID: "profile_gpt_openai_v1", wantAuth: "bearer:key", wantKey: ""},
		{name: "glm openai chat", protocol: modelcheckprotocol.ProtocolOpenAIChat, profileID: "profile_glm_general_openai_v1", wantAuth: "bearer:key", wantKey: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers, err := credentialHeaders(tc.profileID, tc.protocol, "key")
			if err != nil {
				t.Fatal(err)
			}
			switch tc.wantAuth {
			case "bearer:key":
				if got := headers.Get("Authorization"); got != "Bearer key" {
					t.Fatalf("Authorization=%q want Bearer key", got)
				}
			case "goog:key":
				if got := headers.Get("x-goog-api-key"); got != "key" {
					t.Fatalf("x-goog-api-key=%q want key", got)
				}
			default:
				if got := headers.Get(tc.wantKey); got != "key" {
					t.Fatalf("%s=%q want key", tc.wantKey, got)
				}
			}
			if protocolIsAnthropic(tc.protocol) {
				if got := headers.Get("Anthropic-Version"); got != "2023-06-01" {
					t.Fatalf("anthropic-version=%q want default 2023-06-01", got)
				}
			} else if got := headers.Get("Anthropic-Version"); got != "" {
				t.Fatalf("anthropic-version=%q want empty for non-anthropic protocol", got)
			}
		})
	}
	// 缺省 anthropic-version 不覆盖：已有值保持原样。
	preset := http.Header{}
	preset.Set("anthropic-version", "2025-01-01")
	auth := upstreamenvelope.Auth{Strategy: upstreamenvelope.ConnectionAuthStrategy(upstreamenvelope.ProtocolAnthropic, "profile_anthropic_anthropic_v1"), Token: "key"}
	if err := auth.Apply(preset); err != nil {
		t.Fatal(err)
	}
	if got := preset.Get("Anthropic-Version"); got != "2025-01-01" {
		t.Fatalf("preset anthropic-version must not be overwritten: %q", got)
	}
	// GLM Coding：Bearer + ZCode identity，无 x-api-key / anthropic-beta。
	glmHeaders, err := credentialHeaders("profile_glm_coding_anthropic_v1", modelcheckprotocol.ProtocolAnthropic, "key")
	applySystemIdentity(glmHeaders, "glm", "profile_glm_coding_anthropic_v1", "https://open.bigmodel.cn/api/anthropic")
	if err != nil || glmHeaders.Get("Authorization") != "Bearer key" || glmHeaders.Get("x-api-key") != "" {
		t.Fatalf("GLM Coding Anthropic API key headers=%v err=%v", glmHeaders, err)
	}
	if glmHeaders.Get("anthropic-beta") != "" || glmHeaders.Get("user-agent") != "ZCode/"+upstreamidentity.ZCodeVersion || glmHeaders.Get("HTTP-Referer") != "https://zcode.z.ai" {
		t.Fatalf("GLM Coding API key must use ZCode identity without Anthropic beta headers=%v", glmHeaders)
	}
	// GPT：Bearer + Codex identity。
	gptHeaders, err := credentialHeaders("profile_gpt_openai_v1", modelcheckprotocol.ProtocolOpenAIResponses, "key")
	applySystemIdentity(gptHeaders, "gpt", "profile_gpt_openai_v1", "https://api.openai.com/v1")
	if err != nil || gptHeaders.Get("Authorization") != "Bearer key" || gptHeaders.Get("user-agent") != upstreamidentity.EffectiveCodexUserAgent() {
		t.Fatalf("GPT API key headers=%v err=%v", gptHeaders, err)
	}
	// 空 token fail closed。
	if _, err := credentialHeaders("profile_gpt_openai_v1", modelcheckprotocol.ProtocolOpenAIResponses, "  "); err == nil {
		t.Fatal("empty credential must fail closed")
	}
}

func protocolIsAnthropic(protocol modelcheckprotocol.Protocol) bool {
	return protocol == modelcheckprotocol.ProtocolAnthropic
}

func TestDecryptProxyPasswordUsesPasswordField(t *testing.T) {
	envelope := testCredentialEnvelope(t, "secret", `{"password":"proxy-secret"}`)
	password, err := decryptProxyPassword("secret", envelope)
	if err != nil || password != "proxy-secret" {
		t.Fatalf("password=%q err=%v", password, err)
	}
	if _, err := decryptProxyPassword("secret", testCredentialEnvelope(t, "secret", `{"api_key":"not-a-password"}`)); err == nil {
		t.Fatal("proxy password envelope without password field must fail closed")
	}
}

func TestCredentialMaterialUsesCredentialBaseURLAndRejectsUnknownJSON(t *testing.T) {
	envelope := testCredentialEnvelope(t, "secret", `{"api_key":"key","base_url":"https://custom.example/v1/"}`)
	baseURL, err := decryptCredentialBaseURL("secret", envelope)
	if err != nil || baseURL != "https://custom.example/v1" {
		t.Fatalf("credential base_url=%q err=%v", baseURL, err)
	}
	if _, err := decryptAccountCredential("secret", testCredentialEnvelope(t, "secret", `{"metadata":"not-a-token"}`)); err == nil {
		t.Fatal("unknown credential JSON must not become an API key")
	}
	if _, err := decryptAccountCredential("secret", testCredentialEnvelope(t, "secret", `{"api_key":"key","metadata":"unexpected"}`)); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unknown credential fields must fail closed: %v", err)
	}
	if _, err := decryptCredentialBaseURL("secret", testCredentialEnvelope(t, "secret", `{"api_key":"key","base_url":"file:///tmp/secret"}`)); err == nil {
		t.Fatal("credential base_url must require an HTTP(S) URL")
	}
	if _, err := decryptCredentialBaseURL("secret", testCredentialEnvelope(t, "secret", `{"api_key":"key","base_url":"http://127.0.0.1/v1"}`)); err == nil {
		t.Fatal("credential base_url must reject loopback targets")
	}
}

// TestAPIKeyCredentialSingleKeyEnvelope 钉死单 Key 凭据契约（多 key 退役设计
// §4）：api_key 型白名单随多 Key 退役删除 api_keys/api_key_strategy/
// api_key_weights 三个池键（归一化写入面已拒绝多 key，存量多 key 凭证迁移后
// 不存在，未迁移行按 unsupported field 拒绝属预期）；token 只取唯一 api_key。
func TestAPIKeyCredentialSingleKeyEnvelope(t *testing.T) {
	// 存量池键残留信封：白名单不再放行（迁移后不存在，属预期拒绝）。
	for _, legacy := range []string{
		`{"api_key":"key-first","api_keys":["key-first","key-second"],"api_key_strategy":"failover","api_key_weights":[2,1],"base_url":"https://api.example/v1","supported_endpoint_modes":["chat_sse"]}`,
		`{"api_keys":["pool-first","pool-second"],"api_key_strategy":"weighted_round_robin","base_url":"https://api.example/v1"}`,
	} {
		if err := validateAccountCredentialFields(mustCredentialFields(t, legacy)); err == nil ||
			!strings.Contains(err.Error(), "unsupported") {
			t.Fatalf("legacy pool envelope must fail the whitelist: %v", err)
		}
	}
	// 单密钥行为不变：仅 api_key 时既过白名单也照常提取。
	single := `{"api_key":"key-single","base_url":"https://api.example/v1","supported_endpoint_modes":["chat_sse"]}`
	if err := validateAccountCredentialFields(mustCredentialFields(t, single)); err != nil {
		t.Fatalf("single-key envelope must pass the whitelist: %v", err)
	}
	if token, err := decryptAccountCredential("secret", testCredentialEnvelope(t, "secret", single)); err != nil || token != "key-single" {
		t.Fatalf("single-key token=%q err=%v", token, err)
	}
	// 无任何可用 key 的信封仍保持既有 fail-closed 行为。
	if _, err := decryptAccountCredential("secret", testCredentialEnvelope(t, "secret", `{"base_url":"https://api.example/v1"}`)); err == nil || !strings.Contains(err.Error(), "no usable token") {
		t.Fatalf("keyless envelope must fail closed: %v", err)
	}
	// 未知字段在 api_key 型下依旧拒绝。
	if _, err := decryptAccountCredential("secret", testCredentialEnvelope(t, "secret", `{"api_key":"k","metadata":"x"}`)); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unknown field must still fail closed: %v", err)
	}
}

func mustCredentialFields(t *testing.T, plain string) map[string]any {
	t.Helper()
	fields, structured, err := parseCredentialFields(plain)
	if err != nil || !structured {
		t.Fatalf("parse credential fixture: structured=%v err=%v", structured, err)
	}
	return fields
}

func testCredentialEnvelope(t *testing.T, secret, plaintext string) string {
	t.Helper()
	key := sha256Bytes(secret)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	sealed := gcm.Seal(nil, iv, []byte(plaintext), nil)
	cut := len(sealed) - gcm.Overhead()
	return strings.Join([]string{"v1", base64.RawURLEncoding.EncodeToString(iv), base64.RawURLEncoding.EncodeToString(sealed[cut:]), base64.RawURLEncoding.EncodeToString(sealed[:cut])}, ":")
}

func sha256Bytes(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}
