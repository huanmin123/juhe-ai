package keymodelrecovery

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// The current loader has already picked revision 8. A queued regular probe
// was created before the edit, at the same dispatch revision.
func TestPathRecoveryConfigChangeBeforeClaim(t *testing.T) {
	db := pgtestkit.New(t)
	run := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE juhe_business.accounts(id text,config_revision bigint,dispatch_revision bigint,deleted_at text,
 authorization_instance_source_account_id text,background_probe_enabled int,status text,schedulable int,
 availability_schedule_gate int,account_expires_at text,cooldown_until text);
INSERT INTO juhe_business.accounts VALUES('source',8,3,NULL,NULL,1,'active',1,NULL,NULL,NULL);
CREATE TABLE juhe_business.account_test_tasks(account_id text,model text,test_endpoint_mode text,config_revision bigint,purpose text,status text);
CREATE TABLE juhe_business.account_model_health_states(account_id text,client_model text,client_endpoint_family text,
 final_upstream_model text,upstream_endpoint_mode text,config_revision bigint,status text,retry_eligible_at timestamptz);
CREATE TABLE juhe_business.account_supported_models(account_id text,id text,upstream_model text,match_mode text);
CREATE TABLE juhe_business.account_entry_mappings(account_id text,source_model text,source_match_mode text,
 source_endpoint_family text,target_supported_model_id text,target_endpoint_family text,enabled int);
INSERT INTO juhe_business.account_supported_models VALUES ('source','one','A','exact'),('source','two','vendor-*','prefix');
INSERT INTO juhe_business.account_entry_mappings VALUES ('source','alias-*','prefix','responses','two','responses',1);
INSERT INTO juhe_business.account_model_health_states VALUES
 ('source','A','responses','A','responses_sse',7,'isolated',NULL),
 ('source','B','responses','B','responses_sse',7,'isolated',NULL)`)
	c := chatRecovery{db: db}
	var sourceRevision int64
	check := func(name, model, final string, auxiliary bool, want Outcome, marked bool) {
		t.Helper()
		s := State{SourceConfigRevision: sourceRevision, CapabilityKey: CapabilityKey{CredentialSourceAccountID: "source", ClientModel: model,
			ClientEndpointFamily: "responses", FinalUpstreamModel: final, UpstreamEndpointMode: "responses_sse", DispatchRevision: 3}}
		marker, got, err := c.claim(t.Context(), s, pathRequest{revision: 8, auxiliary: auxiliary})
		if err != nil || got != want || !marker.IsZero() != marked {
			t.Errorf("%s: claim = %q, marker=%v, err=%v, want %q marked=%v", name, got, marker, err, want, marked)
		}
	}
	check("rotated key", "A", "A", false, Obsolete, false)
	check("removed support", "B", "B", false, Obsolete, false)
	check("new foreground assistance", "A", "A", true, "", false)
	check("unmatched Redis-only path", "missing", "missing", false, Obsolete, false)
	check("valid Redis-only alias", "alias-x", "vendor-x", false, "", false)
	check("changed Redis-only mapping", "alias-x", "vendor-y", false, Obsolete, false)
	sourceRevision = 7
	check("stale Redis-only revision", "alias-x", "vendor-x", false, Obsolete, false)
	run(`UPDATE juhe_business.account_model_health_states SET config_revision=8 WHERE client_model='A'`)
	check("unchanged isolation after metadata edit", "A", "A", false, "", true)
}

func TestPathRecoverySourceRevisionWire(t *testing.T) {
	for _, rev := range []int64{0, 7} {
		s := woOpenState(t, "revision")
		s.SourceConfigRevision = rev
		leased, status := Acquire(s, s.Generation, s.DispatchRevision, "owner", s.RetryAt)
		if status != Applied {
			t.Fatal(status)
		}
		next, status := Settle(leased, RecoveryResult{Generation: s.Generation, DispatchRevision: s.DispatchRevision,
			LeaseID: "owner", Outcome: UpstreamNotComplete, ObservedAt: s.RetryAt})
		if status != Applied {
			t.Fatal(status)
		}
		data, err := json.Marshal(next)
		if err != nil || bytes.Contains(data, []byte(`"sourceConfigRevision"`)) != (rev != 0) {
			t.Fatalf("revision %d wire format: %v", rev, err)
		}
		var decoded State
		if err := json.Unmarshal(data, &decoded); err != nil || decoded.SourceConfigRevision != rev || decoded.CapabilityHash != s.CapabilityHash {
			t.Fatalf("revision %d after settlement: %d %v", rev, decoded.SourceConfigRevision, err)
		}
	}
}
