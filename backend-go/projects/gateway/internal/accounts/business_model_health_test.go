package accounts

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
)

func TestWriteBusinessModelHealthAuthorizedSourceFences(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	seedModelHealthTable(t, env)
	env.exec(t, "ALTER TABLE resource_authorizations ADD COLUMN IF NOT EXISTS grantee_paused_at text")
	env.exec(t, "ALTER TABLE resource_authorization_sources ADD COLUMN IF NOT EXISTS grant_id text")
	const owner, member, src, id, auth = "owner-1", "member-1", "physical", "instance", "auth"
	env.seedAccount(t, src, owner, "source", "active")
	env.seedAcceptedRuntimeAuthorization(t, auth, src, owner, member, "manual", "")
	env.seedAuthorizationInstance(t, id, member, auth, src)
	env.exec(t, "UPDATE accounts SET config_revision=7,dispatch_revision=12 WHERE id=?", src)
	env.exec(t, `INSERT INTO resource_authorization_grants
		(id,resource_type,resource_id,resource_owner_system_account_id,grantee_type,grantee_system_account_id,created_by,created_at,updated_at)
		VALUES('parent','account',?,?,'user',?,?,'','')`, src, owner, member, owner)
	env.exec(t, `INSERT INTO resource_authorization_sources
		(id,authorization_id,source_type,grant_id,created_by,created_at,updated_at)
		VALUES('origin',?,'manual','parent',?,'','')`, auth, owner)
	obs := BusinessModelHealthObservation{AccountID: id, SourceAccountID: src, AuthorizationID: auth,
		ExpectedConfigRevision: 1, SourceConfigRevision: 7, SourceDispatchRevision: 12, ClientModel: "alias",
		ClientEndpointFamily: "chat_completions", FinalUpstreamModel: "upstream", UpstreamEndpointMode: "chat_sse"}
	write := func(o BusinessModelHealthObservation, outcome, want string) {
		t.Helper()
		o.Outcome = outcome
		result, err := env.store.WriteBusinessModelHealth(t.Context(), o)
		if err != nil || result != want {
			t.Fatalf("outcome=%s result=%q want %s err=%v", outcome, result, want, err)
		}
	}
	write(obs, "complete_success", accounttest.HealthWritebackApplied)
	if got := env.queryCell(t, `SELECT count(*) FROM account_model_health_hourly WHERE account_id=? AND client_model='alias' AND last_success_at IS NOT NULL`, src); got != "1" {
		t.Fatalf("physical hourly successes=%s", got)
	}
	write(obs, "upstream_not_complete", accounttest.HealthWritebackApplied)
	if got := env.queryCell(t, `SELECT status FROM account_model_health_states WHERE account_id=? AND config_revision=7 AND client_model='alias' AND final_upstream_model='upstream'`, src); got != "isolated" {
		t.Fatalf("physical status=%s", got)
	}
	write(obs, "complete_success", accounttest.HealthWritebackSkippedStale)
	// New paths make an accidental write visible even if the original one is isolated.
	obs.ClientModel = "unseen"
	stale := func(o BusinessModelHealthObservation) {
		t.Helper()
		write(o, "complete_success", accounttest.HealthWritebackSkippedStale)
		write(o, "upstream_not_complete", accounttest.HealthWritebackSkippedStale)
	}
	for _, mutate := range []func(*BusinessModelHealthObservation){
		func(o *BusinessModelHealthObservation) { o.AuthorizationID = "previous" },
		func(o *BusinessModelHealthObservation) { o.SourceAccountID = "replaced" },
		func(o *BusinessModelHealthObservation) { o.SourceConfigRevision-- },
		func(o *BusinessModelHealthObservation) { o.SourceDispatchRevision-- },
		func(o *BusinessModelHealthObservation) { o.ExpectedConfigRevision++ },
	} {
		late := obs
		mutate(&late)
		stale(late)
	}
	for _, change := range [][2]string{
		{"UPDATE accounts SET status='disabled' WHERE id='instance'", "UPDATE accounts SET status='active' WHERE id='instance'"},
		{"UPDATE accounts SET schedulable=0 WHERE id='physical'", "UPDATE accounts SET schedulable=1 WHERE id='physical'"},
		{"UPDATE resource_authorizations SET grantee_paused_at='2026-01-01'", "UPDATE resource_authorizations SET grantee_paused_at=NULL"},
		{"UPDATE resource_authorizations SET status='revoked'", "UPDATE resource_authorizations SET status='active'"},
		{"UPDATE resource_authorization_sources SET status='revoked'", "UPDATE resource_authorization_sources SET status='active'"},
		{"UPDATE resource_authorization_grants SET expires_at='2000-01-01'", "UPDATE resource_authorization_grants SET expires_at=NULL"},
		{"UPDATE resource_authorization_grants SET status='revoked'", "UPDATE resource_authorization_grants SET status='active'"},
	} {
		env.exec(t, change[0])
		stale(obs)
		env.exec(t, change[1])
	}
	for _, table := range []string{"account_model_health_states", "account_model_health_hourly"} {
		if got := env.queryCell(t, "SELECT count(*) FROM "+table+" WHERE account_id=? OR client_model='unseen'", id); got != "0" {
			t.Fatalf("unexpected %s writes: %s", table, got)
		}
	}
}
