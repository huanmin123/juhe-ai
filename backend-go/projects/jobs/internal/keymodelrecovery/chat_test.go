package keymodelrecovery

import (
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestPathRecoveryFences(t *testing.T) {
	db := pgtestkit.New(t)
	run := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE SCHEMA IF NOT EXISTS juhe_business;
 CREATE TABLE juhe_business.accounts(id text, config_revision bigint,dispatch_revision bigint, deleted_at text,
 authorization_instance_source_account_id text,background_probe_enabled int,status text,schedulable int,
 availability_schedule_gate int,account_expires_at text,cooldown_until text);
 INSERT INTO juhe_business.accounts VALUES('source',7,3,NULL,NULL,1,'active',1,NULL,NULL,NULL);
 CREATE TABLE juhe_business.account_test_tasks(account_id text,model text,test_endpoint_mode text,config_revision bigint,purpose text,status text);
 CREATE TABLE juhe_business.system_settings (
		system_account_id TEXT, key TEXT, value_json TEXT, PRIMARY KEY (system_account_id, key)
	);
CREATE TABLE juhe_business.account_model_health_hourly (
		account_id TEXT NOT NULL, client_model TEXT NOT NULL, client_endpoint_family TEXT NOT NULL,
		final_upstream_model TEXT NOT NULL, upstream_endpoint_mode TEXT NOT NULL, stat_hour TEXT NOT NULL,
		last_checked_at TIMESTAMPTZ, check_status TEXT, last_success_at TIMESTAMPTZ, reason_code TEXT, reason TEXT,
		PRIMARY KEY (account_id, client_model, stat_hour, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
	);
CREATE TABLE juhe_business.account_model_health_states (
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
	c := chatRecovery{db: db}
	s := State{CapabilityKey: CapabilityKey{CredentialSourceAccountID: "source", ClientModel: "A", ClientEndpointFamily: "responses", FinalUpstreamModel: "vendor-A", UpstreamEndpointMode: "responses_sse", DispatchRevision: 3}}
	ctx := t.Context()
	claim := func(want Outcome) time.Time {
		t.Helper()
		marker, out, err := c.claim(ctx, s, pathRequest{revision: 7})
		if err != nil || out != want {
			t.Fatalf("claim = %q, %v want %q", out, err, want)
		}
		return marker
	}
	project := func(marker time.Time, out, want Outcome) {
		t.Helper()
		got, err := c.project(ctx, s, pathRequest{revision: 7}, marker, out)
		if err != nil || got != want {
			t.Fatalf("project = %q, %v want %q", got, err, want)
		}
	}
	project(time.Time{}, UpstreamNotComplete, UpstreamNotComplete)
	run(`INSERT INTO juhe_business.account_test_tasks VALUES('source','A','responses_sse',7,'health_verification','queued')`)
	claim(Deferred)
	run(`UPDATE juhe_business.account_test_tasks SET status='completed'`)
	first := claim("")
	claim(Deferred)
	run(`UPDATE juhe_business.account_model_health_states SET retry_eligible_at=NULL, last_failure_at=now()`)
	project(first, CompleteSuccess, Deferred)
	project(claim(""), Unknown, Unknown)
	project(claim(""), CompleteSuccess, CompleteSuccess)
	claim(Obsolete)
	var ok bool
	if err := db.QueryRow(`SELECT h.status='normal' AND h.retry_eligible_at IS NULL AND h.last_failure_at IS NOT NULL AND x.check_status='success'
 FROM juhe_business.account_model_health_states h JOIN juhe_business.account_model_health_hourly x
 ON x.account_id=h.account_id AND x.client_model=h.client_model ORDER BY x.last_checked_at DESC LIMIT 1`).Scan(&ok); err != nil || !ok {
		t.Fatalf("health and latest hour: %v %v", ok, err)
	}
	marker, out, err := c.claim(ctx, s, pathRequest{revision: 7, crossCheck: true})
	if err != nil || out != "" {
		t.Fatalf("cross-check: %s %v", out, err)
	}
	run(`UPDATE juhe_business.accounts SET config_revision=8`)
	project(marker, UpstreamNotComplete, Obsolete)
	claim(Obsolete)
}
