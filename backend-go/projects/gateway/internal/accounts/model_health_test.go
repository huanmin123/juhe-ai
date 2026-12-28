package accounts

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountscore"
	accountstest "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts/accountstest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
)

func seedModelHealthTable(t *testing.T, env *testEnv) {
	t.Helper()
	env.exec(t, `CREATE TABLE IF NOT EXISTS system_settings (
		system_account_id TEXT, key TEXT, value_json TEXT, PRIMARY KEY (system_account_id, key)
	)`)
	env.exec(t, `CREATE TABLE account_model_health_hourly (
		account_id TEXT NOT NULL, client_model TEXT NOT NULL, client_endpoint_family TEXT NOT NULL,
		final_upstream_model TEXT NOT NULL, upstream_endpoint_mode TEXT NOT NULL, stat_hour TEXT NOT NULL,
		last_checked_at TIMESTAMPTZ, check_status TEXT, last_success_at TIMESTAMPTZ, reason_code TEXT, reason TEXT,
		PRIMARY KEY (account_id, client_model, stat_hour, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
	)`)
	env.exec(t, `CREATE TABLE model_quality_targets (
        account_id TEXT, model TEXT, protocol TEXT, enforced INTEGER
    )`)
	env.exec(t, `CREATE TABLE account_model_health_states (
		account_id TEXT NOT NULL,
		client_model TEXT NOT NULL,
		client_endpoint_family TEXT NOT NULL,
		final_upstream_model TEXT NOT NULL,
		upstream_endpoint_mode TEXT NOT NULL,
		config_revision BIGINT NOT NULL,
		status TEXT NOT NULL,
		last_outcome TEXT NOT NULL,
		last_checked_at TIMESTAMPTZ,
		last_success_at TIMESTAMPTZ,
		last_failure_at TIMESTAMPTZ,
		retry_eligible_at TIMESTAMPTZ,
		reason_code TEXT,
		reason TEXT,
		updated_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY (account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
	)`)
}

func TestModelLastSuccessUsesLatestInstant(t *testing.T) {
	older, newer := "2026-12-27T10:00:00+08:00", "2026-12-27T02:00:00.123Z"
	if got := latestModelSuccess([]modelHealthPath{{LastSuccessAt: &newer}, {}, {LastSuccessAt: &older}}); got == nil || *got != newer {
		t.Fatal("expected latest successful path time")
	}
	if latestModelSuccess([]modelHealthPath{{}}) != nil {
		t.Fatal("unverified model reported success")
	}
}

func TestAggregateModelHealth(t *testing.T) {
	tests := []struct {
		name   string
		paths  []modelHealthPath
		status string
	}{
		{name: "all unverified", paths: []modelHealthPath{{Status: "unverified"}}, status: "unverified"},
		{name: "normal", paths: []modelHealthPath{{Status: "normal"}, {Status: "unverified"}}, status: "normal"},
		{name: "partial normal isolated", paths: []modelHealthPath{{Status: "normal"}, {Status: "isolated"}}, status: "partial"},
		{name: "partial isolated unverified", paths: []modelHealthPath{{Status: "isolated"}, {Status: "unverified"}}, status: "partial"},
		{name: "all isolated", paths: []modelHealthPath{{Status: "isolated"}, {Status: "isolated"}}, status: "isolated"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := aggregateModelHealth(test.paths); got != test.status {
				t.Fatalf("status = %q, want %q", got, test.status)
			}
		})
	}
}

func TestNormalizeModelHealthPage(t *testing.T) {
	page, size, err := normalizeModelHealthPage(url.Values{"page": {"2"}, "pageSize": {"200"}, "status": {"abnormal"}})
	if err != nil || page != 2 || size != 200 {
		t.Fatalf("page=%d size=%d err=%v", page, size, err)
	}
	if _, _, err := normalizeModelHealthPage(url.Values{"status": {"partial"}}); err == nil {
		t.Fatal("partial must be rejected as a query filter")
	}
}

func TestResolveHealthPathUsesCurrentModelMapping(t *testing.T) {
	manual := &accountstest.ManualTestContext{
		ProviderCode:           "generic",
		ProtocolCode:           "openai",
		SupportedModels:        []string{"client-model", "upstream-model"},
		SupportedEndpointModes: []string{"chat_json"},
		ModelMappings: []accountscore.ModelMapping{{
			SourceModel:          "client-model",
			SourceMatchMode:      accountscore.SupportMatchModeExact,
			SourceEndpointFamily: "chat_completions",
			TargetSupportedModel: "upstream-model",
			TargetEndpointFamily: "chat_completions",
			TargetMatchMode:      accountscore.SupportMatchModeExact,
		}},
	}
	clientFamily, upstreamModel, upstreamFamily, upstreamMode := resolveHealthPath(manual, "client-model", "chat_json", "chat_completions")
	if clientFamily != "chat_completions" || upstreamModel != "upstream-model" || upstreamFamily != "chat_completions" || upstreamMode != "chat_json" {
		t.Fatalf("resolved path = %q, %q, %q, %q", clientFamily, upstreamModel, upstreamFamily, upstreamMode)
	}
}

func TestWriteHealthVerificationUsesRevisionCAS(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "health-write-account", "health-write-owner", "health-write", "active")
	env.exec(t, `UPDATE accounts SET protocol_face = 'chat_completions' WHERE id = ?`, "health-write-account")
	result, err := env.store.WriteHealthVerification(context.Background(), accounttest.HealthVerificationWriteback{
		AccountID:              "health-write-account",
		Model:                  "gpt-4o-mini",
		EndpointMode:           "chat_json",
		ExpectedConfigRevision: 1,
		Success:                true,
		Observed:               true,
	})
	if err != nil || result != accounttest.HealthWritebackApplied {
		t.Fatalf("write result=%q err=%v", result, err)
	}
	if got := env.queryCell(t, `SELECT status FROM account_model_health_states WHERE account_id = ?`, "health-write-account"); got != "normal" {
		t.Fatalf("status = %q, want normal", got)
	}
	if got := env.queryCell(t, `SELECT check_status FROM account_model_health_hourly WHERE last_checked_at = last_success_at`); got != "success" {
		t.Fatalf("verification hour = %q", got)
	}
	env.exec(t, `UPDATE accounts SET config_revision = 2, updated_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), "health-write-account")
	result, err = env.store.WriteHealthVerification(context.Background(), accounttest.HealthVerificationWriteback{
		AccountID:              "health-write-account",
		Model:                  "gpt-4o-mini",
		EndpointMode:           "chat_json",
		ExpectedConfigRevision: 1,
		Success:                false,
		Observed:               true,
	})
	if err != nil || result != accounttest.HealthWritebackSkippedStale {
		t.Fatalf("stale result=%q err=%v", result, err)
	}
	if got := env.queryCell(t, `SELECT status FROM account_model_health_states WHERE account_id = ?`, "health-write-account"); got != "normal" {
		t.Fatalf("stale write changed status to %q", got)
	}
}

func TestWriteHealthVerificationSkipsAuthorizedInstanceLateResult(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "health-authorized-account", "health-authorized-owner", "health-authorized", "active")
	env.exec(t, `UPDATE accounts SET protocol_face = 'chat_completions', authorization_instance_source_account_id = ? WHERE id = ?`, "source-account", "health-authorized-account")
	result, err := env.store.WriteHealthVerification(context.Background(), accounttest.HealthVerificationWriteback{
		AccountID:              "health-authorized-account",
		Model:                  "gpt-4o-mini",
		EndpointMode:           "chat_json",
		ExpectedConfigRevision: 1,
		Success:                true,
		Observed:               true,
	})
	if err != nil || result != accounttest.HealthWritebackSkippedStale {
		t.Fatalf("authorized late result=%q err=%v", result, err)
	}
	if got := env.queryCell(t, `SELECT COUNT(*) FROM account_model_health_states WHERE account_id = ?`, "health-authorized-account"); got != "0" {
		t.Fatalf("authorized late result wrote %s health rows", got)
	}
}

func TestWriteBusinessModelHealthProjectsSuccessAndTransportFailure(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "business-health-account", "business-health-owner", "business-health", "active")
	env.exec(t, `UPDATE accounts SET protocol_face = 'chat_completions' WHERE id = ?`, "business-health-account")
	base := BusinessModelHealthObservation{
		AccountID:              "business-health-account",
		ClientModel:            "model-a",
		ClientEndpointFamily:   "chat_completions",
		FinalUpstreamModel:     "model-a",
		UpstreamEndpointMode:   "chat_sse",
		ExpectedConfigRevision: 1,
	}
	base.Outcome = "complete_success"
	result, err := env.store.WriteBusinessModelHealth(context.Background(), base)
	if err != nil || result != accounttest.HealthWritebackApplied {
		t.Fatalf("success result=%q err=%v", result, err)
	}
	base.Outcome = "upstream_not_complete"
	result, err = env.store.WriteBusinessModelHealth(context.Background(), base)
	if err != nil || result != accounttest.HealthWritebackApplied {
		t.Fatalf("failure result=%q err=%v", result, err)
	}
	if got := env.queryCell(t, `SELECT status FROM account_model_health_states WHERE account_id = ? AND client_model = ?`, "business-health-account", "model-a"); got != "isolated" {
		t.Fatalf("status = %q, want isolated", got)
	}
	if got := env.queryCell(t, `SELECT reason_code FROM account_model_health_states WHERE account_id = ? AND client_model = ?`, "business-health-account", "model-a"); got != "business_upstream_transport_failure" {
		t.Fatalf("reason_code = %q", got)
	}
	if got := env.queryCell(t, `SELECT count(*) FROM account_model_health_hourly WHERE check_status IS NULL AND last_success_at IS NOT NULL`); got != "1" {
		t.Fatalf("business success hours = %q", got)
	}
	base.ExpectedConfigRevision = 2
	base.Outcome = "complete_success"
	result, err = env.store.WriteBusinessModelHealth(context.Background(), base)
	if err != nil || result != accounttest.HealthWritebackSkippedStale {
		t.Fatalf("stale result=%q err=%v", result, err)
	}
}

func TestModelHealthAdmissionPreservesIsolationAndRevision(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	const id = "path-health"
	env.seedAccount(t, id, "owner", "health", "active")
	ctx := context.Background()
	obs := BusinessModelHealthObservation{AccountID: id, ClientModel: "gpt-4o-mini", ClientEndpointFamily: "chat_completions", FinalUpstreamModel: "gpt-4o-mini", UpstreamEndpointMode: "chat_json", ExpectedConfigRevision: 1}
	var wantRetired int64
	check := func(block, known bool) {
		t.Helper()
		isolated, success, retired, err := env.store.BusinessPathHealth(ctx, id, id, obs.ExpectedConfigRevision, obs.ExpectedConfigRevision, obs.ClientModel, obs.ClientEndpointFamily, obs.FinalUpstreamModel, obs.UpstreamEndpointMode)
		if retired != wantRetired {
			t.Fatalf("retired revision=%d, want %d", retired, wantRetired)
		}
		if err != nil || isolated != block || (success > 0) != known {
			t.Fatalf("isolated=%v success=%d err=%v", isolated, success, err)
		}
	}
	write := func(outcome string) {
		t.Helper()
		obs.Outcome = outcome
		if _, err := env.store.WriteBusinessModelHealth(ctx, obs); err != nil {
			t.Fatal(err)
		}
	}
	check(false, false)
	write("complete_success")
	check(false, true)
	env.exec(t, `INSERT INTO model_quality_targets VALUES (?, ?, ?, 1)`, id, obs.ClientModel, obs.ClientEndpointFamily)
	check(true, false)
	write("complete_success")
	check(true, false)
	obs.ClientModel = "other"
	check(false, false)
	obs.ClientModel, obs.ClientEndpointFamily = "gpt-4o-mini", "responses"
	check(false, false)
	obs.ClientEndpointFamily = "chat_completions"
	env.exec(t, `UPDATE model_quality_targets SET enforced=0`)
	check(false, true)
	write("upstream_not_complete")
	write("complete_success")
	check(true, false)
	env.exec(t, `UPDATE accounts SET config_revision=2 WHERE id=?`, id)
	check(true, false)
	obs.ExpectedConfigRevision = 2
	wantRetired = 1
	check(false, false)
	wantRetired = 0
	write("upstream_not_complete")
	check(true, false)
	if env.queryCell(t, `SELECT count(*) FROM account_model_health_states WHERE last_success_at IS NOT NULL`) != "0" {
		t.Fatal("stale key success leaked")
	}
}

func TestReadModelHealthIsExactOnlyAndStartsUnverified(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "health-read-account", "health-read-owner", "health-read", "active")
	env.seedSupportItem(t, "health-read-account", "gpt-4.1")
	env.exec(t, `INSERT INTO account_supported_models (account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES (?, ?, 'gpt-*', 'prefix', ?, ?) ON CONFLICT DO NOTHING`, "health-read-account", "health-prefix", time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
	response, err := env.store.ReadModelHealth(context.Background(), "health-read-account", AccessScope{ViewerID: "health-read-owner"}, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if !response.ExactOnly || response.Summary.Total != 2 || len(response.Items) != 2 {
		t.Fatalf("unexpected exact-only response: %+v", response)
	}
	if response.Summary.Unverified != 2 || response.Summary.Normal != 0 || response.Summary.Abnormal != 0 {
		t.Fatalf("unexpected initial summary: %+v", response.Summary)
	}
	for _, item := range response.Items {
		if item.Status != "unverified" {
			t.Fatalf("item %s status = %s", item.Model, item.Status)
		}
	}
}

func TestReadModelHealthUsesNarrowVisibilityLookup(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	env.seedAccount(t, "health-narrow-account", "health-narrow-owner", "health-narrow", "active")
	env.seedSupportItem(t, "health-narrow-account", "gpt-4.1")

	if _, err := env.store.ReadModelHealth(context.Background(), "health-narrow-account", AccessScope{ViewerID: "other-owner"}, url.Values{}); !errors.Is(err, errModelHealthNotFound) {
		t.Fatalf("account outside viewer scope must be hidden, err=%v", err)
	}
	response, err := env.store.ReadModelHealth(context.Background(), "health-narrow-account", AccessScope{ViewerID: "health-narrow-owner"}, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if response.Summary.Total != 1 || len(response.Items) != 1 || response.Items[0].Status != "unverified" {
		t.Fatalf("unexpected narrow detail response: %+v", response)
	}
}
