package main

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	effects "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

type demandRecorder struct {
	requests []modeldemand.Request
	onWait   func()
}

func (d *demandRecorder) Nominate(_ context.Context, req modeldemand.Request) (modeldemand.Ticket, error) {
	d.requests = append(d.requests, req)
	return modeldemand.Ticket{}, nil
}
func (d *demandRecorder) Wait(context.Context, modeldemand.Ticket) (bool, error) {
	d.onWait()
	return true, nil
}
func (d *demandRecorder) Assist(_ context.Context, req modeldemand.Request) error {
	d.requests = append(d.requests, req)
	return nil
}

func TestChainModelDemandBindsRealRouteAndCoalescesFirstUse(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	service := newChainModelDemand(nil, client, "test")
	recorder := &demandRecorder{}
	service.queue = recorder
	service.health = chainModelHealthObserver{}
	loop := &v1DispatchLoop{c: &gatewayChain{modelDemand: service},
		req: mappedURLTestRequest(t, "POST", "/v1/chat/completions", `{"model":"alias","stream":false}`),
		current: &gatewaypreauth.DispatchContext{RequestLane: gatewayproto.LaneText,
			UsageContext: gatewaypreauth.GatewayFailureUsageContext{TrafficSource: gatewayTrafficSource, GroupID: "super", APIKeyID: "key", SystemAccountID: "user", TraceID: "trace"}}}
	group, source, rev := "ordinary", "physical", int64(2)
	a := gatewaydispatch.AccountCandidate{ID: "instance", CredentialSourceAccountID: &source, BoundGroupID: &group, ConfigRevision: &rev, DispatchRevision: &rev}
	coord := &gatewaydispatch.RequestCoordinationContext{}
	loop.bindModelDemand(coord, []gatewaydispatch.AccountCandidate{a})
	if coord.ModelDemand == nil {
		t.Fatal("eligible real request did not attach observation")
	}
	route := gatewaydispatch.ResolveGatewayKeyModelAttemptCapability(loop.req, a)
	for range 2 {
		coord.ModelDemand.ObserveAdmission(t.Context(), *route, effects.AttemptPreparationBusy, true)
	}
	if len(recorder.requests) != 1 {
		t.Fatalf("busy nominated %d times", len(recorder.requests))
	}
	got := recorder.requests[0]
	if got.GroupID != group || got.RouteGroupID != "super" || got.Model != "alias" || got.Family != "chat_completions" ||
		len(got.Candidates) != 1 || got.Candidates[0].SourceID != source || !got.FirstSource {
		t.Fatalf("bad first-use request %+v", got)
	}
	hash, err := effects.SourceAdmissionHash(route.Capability)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := effects.NewKeyModelRedisKeys(rediscfg.DomainNamespace("test", rediscfg.DomainKeyModel))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Set(keys.SourceReady(hash), "1"); err != nil {
		t.Fatal(err)
	}
	loop.bindModelDemand(coord, []gatewaydispatch.AccountCandidate{a})
	coord.ModelDemand.ObserveAdmission(t.Context(), *route, effects.AttemptPreparationBusy, true)
	if len(recorder.requests) != 2 || recorder.requests[1].FirstSource {
		t.Fatalf("ready source still under shared gate: %+v", recorder.requests)
	}
	loop.req = mappedURLTestRequest(t, "POST", "/v1beta/models/gem:streamGenerateContent?alt=sse", `{"contents":[]}`)
	loop.bindModelDemand(coord, []gatewaydispatch.AccountCandidate{a})
	if loop.modelDemand == nil || loop.modelDemand.family != "stream_generate_content" || loop.modelDemand.paths[a.ID].candidate.Mode != "generate_content_sse" {
		t.Fatal("Gemini stream must retain its precise endpoint and mode")
	}
	for _, tc := range []struct {
		url    string
		create bool
	}{
		{"/v1beta/interactions", true}, {"/v1beta/interactions/id/cancel", false},
	} {
		loop.req = mappedURLTestRequest(t, "POST", tc.url, `{"model":"gem","input":"test"}`)
		coord = &gatewaydispatch.RequestCoordinationContext{}
		loop.bindModelDemand(coord, []gatewaydispatch.AccountCandidate{a})
		if (coord.ModelDemand != nil) != tc.create || (tc.create && loop.modelDemand.paths[a.ID].candidate.Mode != "interactions_json") {
			t.Fatalf("unexpected model demand for %s", tc.url)
		}
	}
	loop.req = mappedURLTestRequest(t, "POST", "/v1beta/interactions", `{"model":"gem","input":"test"}`)
	loop.current.UsageContext.TrafficSource = "health_check"
	coord = &gatewaydispatch.RequestCoordinationContext{}
	loop.bindModelDemand(coord, []gatewaydispatch.AccountCandidate{a})
	if coord.ModelDemand != nil {
		t.Fatal("synthetic traffic attached demand")
	}
}

func TestChainModelDemandCurrentFactsAuthorizationAndCrossCheck(t *testing.T) {
	f := newChainFixture(t)
	db := f.db
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
	ALTER TABLE resource_authorizations ADD COLUMN IF NOT EXISTS grantee_paused_at text;
	CREATE TABLE IF NOT EXISTS account_model_health_states (
		account_id text, client_model text,client_endpoint_family text,final_upstream_model text, upstream_endpoint_mode text,
		config_revision bigint,status text,last_success_at timestamptz,last_failure_at timestamptz,reason_code text);
	CREATE TABLE IF NOT EXISTS model_quality_targets (account_id text, model text, protocol text, enforced int);
	UPDATE accounts SET config_revision=1,dispatch_revision=2 WHERE id='acc_1';
	INSERT INTO accounts(id,system_account_id,name,status,config_revision,dispatch_revision)
	VALUES ('source','other','source','active',3,8);
	INSERT INTO accounts(id,system_account_id,name,status,config_revision,dispatch_revision,authorization_instance_source_account_id,authorization_instance_authorization_id)
	VALUES ('instance','sys_owner','instance','active',5,6,'source','auth');
	INSERT INTO resource_authorizations(id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,effective_source_type)
	VALUES ('auth','account','source','other','sys_owner','manual');
	INSERT INTO resource_authorization_grants(id,resource_type,resource_id,resource_owner_system_account_id,grantee_type,created_by,created_at,updated_at)
	VALUES('grant','account','source','other','user','other','','');
	INSERT INTO resource_authorization_sources(id,authorization_id,source_type,created_by,created_at,grant_id,updated_at)
	VALUES('claim','auth','manual','other','','grant','');
	INSERT INTO group_accounts(group_id,system_account_id,account_id,enabled,account_authorization_id,created_at)
	VALUES('group_main','sys_owner','instance',1,'auth','');
	INSERT INTO account_model_health_states(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,config_revision,status,last_success_at,last_failure_at,reason_code)
	VALUES('acc_1','A','chat_completions','A','chat_json',1,'normal',now(),NULL,NULL),
	('source','A','chat_completions','up-A','chat_json',3,'isolated',NULL,now(),'business_upstream_transport_failure'),
	('source','alias','chat_completions','up-A','chat_json',3,'normal',now(),NULL,NULL),
	('source','B','responses','up-B','responses_json',3,'normal',now()-interval '1 day',NULL,NULL);`)
	recorder := &demandRecorder{}
	r := &chainDemandRound{service: &chainModelDemand{db: db, queue: recorder}, model: "A", family: "chat_completions", routeGroupID: "group_main", apiKeyID: "key_1", systemAccountID: "sys_owner", requestID: "trace",
		paths: map[string]demandPath{
			"acc_1":    {group: "group_main", candidate: modeldemand.Candidate{AccountID: "acc_1", SourceID: "acc_1", UpstreamModel: "A", Mode: "chat_json", ConfigRevision: 1, DispatchRevision: 2}},
			"instance": {group: "group_main", candidate: modeldemand.Candidate{AccountID: "instance", SourceID: "source", UpstreamModel: "up-A", Mode: "chat_json", ConfigRevision: 5, DispatchRevision: 8}},
		}}
	ctx := t.Context()
	if err := r.nominateStandby(ctx, r.paths["acc_1"]); err != nil {
		t.Fatal(err)
	}
	if len(recorder.requests) != 1 || len(recorder.requests[0].Candidates) != 1 || recorder.requests[0].Candidates[0].SourceConfigRevision != 3 ||
		len(recorder.requests[0].Healthy) != 1 || recorder.requests[0].Healthy[0].SourceID != "acc_1" {
		t.Fatalf("standby %+v", recorder.requests)
	}
	t.Run("watch unknown source and retract standby", func(t *testing.T) {
		other := *r
		extra := &demandRecorder{}
		other.service = &chainModelDemand{db: db, queue: extra}
		other.paths = map[string]demandPath{"acc_1": r.paths["acc_1"], "instance": r.paths["instance"],
			"late": {group: "group_main", candidate: modeldemand.Candidate{AccountID: "late", SourceID: "late", UpstreamModel: "A", Mode: "chat_json", ConfigRevision: 1, DispatchRevision: 2}}}
		exec(`INSERT INTO accounts(id,system_account_id,name,status,config_revision,dispatch_revision) VALUES('late','sys_owner','late','active',1,2);
		      INSERT INTO group_accounts(group_id,system_account_id,account_id,enabled,created_at) VALUES('group_main','sys_owner','late',1,'');`)
		if err := other.nominateStandby(ctx, r.paths["acc_1"]); err != nil {
			t.Fatal(err)
		}
		if len(extra.requests) != 1 || len(extra.requests[0].Candidates) != 1 || len(extra.requests[0].WatchOnly) != 1 || extra.requests[0].WatchOnly[0].AccountID != "late" {
			t.Fatal(extra.requests)
		}
		exec(`INSERT INTO account_model_health_states(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,config_revision,status,last_success_at)
		      VALUES('late','A','chat_completions','A','chat_json',1,'normal',now());`)
		if err := other.nominateStandby(ctx, other.paths["late"]); err != nil {
			t.Fatal(err)
		}
		if len(extra.requests) != 2 || len(extra.requests[1].Healthy) != 2 {
			t.Fatal(extra.requests)
		}
	})
	t.Run("path identity ignores notes but changes on key and endpoint", func(t *testing.T) {
		read := func() string {
			req := r.request("group_main")
			req.Candidates = []modeldemand.Candidate{r.paths["instance"].candidate}
			if err := r.readPaths(ctx, &req); err != nil || len(req.Candidates) != 1 {
				t.Fatal(err, req)
			}
			return req.Candidates[0].PathIdentity
		}
		original := read()
		exec(`UPDATE accounts SET notes='note' WHERE id='source'`)
		if len(original) != 64 || original != read() {
			t.Fatal("notes reset path")
		}
		exec(`UPDATE accounts SET credential_fingerprint='test-only' WHERE id='source'`)
		key := read()
		if key == original {
			t.Fatal("credential change ignored")
		}
		exec(`INSERT INTO account_connections(id,account_id,connection_preset_code,base_url,created_at,updated_at) VALUES ('sim','source','sim','https://test.invalid','','');
		      INSERT INTO account_endpoint_modes VALUES('sim','chat_json')`)
		if key == read() {
			t.Fatal("connection change ignored")
		}
	})
	t.Run("skip ineligible first member", func(t *testing.T) {
		copy := *r
		path := r.paths["acc_1"]
		path.group = "removed"
		copy.paths = map[string]demandPath{"acc_1": path, "instance": r.paths["instance"]}
		copy.blocked = []string{"acc_1", "instance"}
		req, err := copy.emergencyPaths(ctx, time.Time{})
		if err != nil || req.GroupID != "group_main" || len(req.Candidates) != 1 || req.Candidates[0].SourceID != "source" {
			t.Fatal(req, err)
		}
	})
	if err := r.crossCheck(ctx, r.paths["instance"]); err != nil {
		t.Fatal(err)
	}
	if len(recorder.requests) != 2 || !recorder.requests[1].CrossCheck || recorder.requests[1].Model != "B" || recorder.requests[1].CrossSourceModel != "up-A" ||
		recorder.requests[1].FailureAt.IsZero() || recorder.requests[1].Candidates[0].UpstreamModel != "up-B" {
		t.Fatalf("cross %+v", recorder.requests)
	}
	exec("UPDATE account_model_health_states SET last_success_at=now() WHERE client_model='B'")
	if err := r.crossCheck(ctx, r.paths["instance"]); err != nil {
		t.Fatal(err)
	}
	if len(recorder.requests) != 2 {
		t.Fatal("newer success must suppress cross-check")
	}
	for _, change := range []string{
		"UPDATE resource_authorizations SET grantee_paused_at='2026-01-01T00:00:00Z'",
		"UPDATE resource_authorizations SET grantee_paused_at=NULL; UPDATE resource_authorization_sources SET status='revoked'",
		"UPDATE resource_authorization_sources SET status='active'; UPDATE resource_authorizations SET status='revoked'",
		"UPDATE resource_authorizations SET status='active'; UPDATE resource_authorization_grants SET status='revoked'",
		"UPDATE resource_authorization_grants SET status='active';UPDATE accounts SET dispatch_revision=9 WHERE id='source'",
		"UPDATE accounts SET dispatch_revision=8 WHERE id='source';UPDATE accounts SET config_revision=6 WHERE id='instance'",
		"UPDATE accounts SET config_revision=5 WHERE id='instance';INSERT INTO model_quality_targets VALUES('source','A','chat_completions',1)",
		"UPDATE model_quality_targets SET enforced=0;UPDATE api_keys SET status='disabled'",
	} {
		exec(change)
		if err := r.nominateStandby(ctx, r.paths["acc_1"]); err != nil {
			t.Fatal(err)
		}
		if len(recorder.requests) != 2 {
			t.Fatalf("not fenced after %s", change)
		}
	}
	exec("UPDATE api_keys SET status='active'")
	testDemandEmergency(t, r, recorder, db)
}

func testDemandEmergency(t *testing.T, r *chainDemandRound, recorder *demandRecorder, db *sql.DB) {
	t.Helper()
	r.blocked = []string{"instance"}
	r.mayWait = true
	tracker, err := gatewayrouting.NewGatewayRequestAttemptTracker(nil)
	if err != nil {
		t.Fatal(err)
	}
	loop := &v1DispatchLoop{modelDemand: r, current: &gatewaypreauth.DispatchContext{}, budgets: requestBudgets{tracker: tracker},
		serverRetryBudget: gatewaypreauth.NewServerRetryBudget(8000, nil), res: gatewaypreauth.NewTrackingWriter(httptest.NewRecorder())}
	failure := &gatewaydispatch.UpstreamAttemptError{LastAttempt: &gatewaydispatch.UpstreamAttempt{UpstreamURL: "account:key_model_unavailable"}}
	recorder.onWait = func() {
		if _, err := db.Exec("UPDATE account_model_health_states SET status='normal',last_success_at=now() WHERE client_model='A' AND account_id='source'"); err != nil {
			t.Fatal(err)
		}
	}
	if !loop.tryModelEmergency(t.Context(), failure) || loop.tryModelEmergency(t.Context(), failure) {
		t.Fatal("expected one redispatch after fresh evidence")
	}
	loop.current.Accounts = []gatewaydispatch.AccountCandidate{{ID: "another"}, {ID: "instance"}}
	if got := loop.dispatchAccountsForRound(); len(got) != 1 || got[0].ID != "instance" {
		t.Fatal("wake signal expanded the eligible candidate set")
	}
	loop.streamRetryExcludedAccounts = map[string]struct{}{"instance": {}}
	if got := loop.dispatchAccountsForRound(); len(got) != 0 {
		t.Fatal("wake signal restored an excluded candidate")
	}
	got := recorder.requests[len(recorder.requests)-1]
	if !got.Emergency || got.WaitUntil.IsZero() || time.Until(got.WaitUntil) > 8*time.Second {
		t.Fatalf("unexpected wait %+v", got)
	}
	loop.emergencyUsed = false
	loop.streamRetryExcludedAccounts = nil
	n := len(recorder.requests)
	if !loop.tryModelEmergency(t.Context(), failure) || len(recorder.requests) != n {
		t.Fatal("recovery between Prepare and nomination must not cost another probe")
	}
	loop.emergencyUsed = false
	if _, err := db.Exec("UPDATE account_model_health_states SET status='isolated' WHERE client_model='A' AND account_id='source'"); err != nil {
		t.Fatal(err)
	}
	recorder.onWait = func() {
		if _, err := db.Exec("UPDATE resource_authorization_grants SET status='revoked'; UPDATE account_model_health_states SET status='normal' WHERE client_model='A' AND account_id='source'"); err != nil {
			t.Fatal(err)
		}
	}
	if loop.tryModelEmergency(t.Context(), failure) {
		t.Fatal("revoked binding cannot wake the original request")
	}
}
