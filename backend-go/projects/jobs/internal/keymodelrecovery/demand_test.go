package keymodelrecovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/redis/go-redis/v9"
)

func demandRequest() modeldemand.Request {
	req := modeldemand.Request{GroupID: "g", RouteGroupID: "g", APIKeyID: "k", SystemAccountID: "u", Model: "m", Family: "responses"}
	for _, id := range []string{"target", "spare", "backup", "normal"} {
		candidate := modeldemand.Candidate{AccountID: id, SourceID: id, ConfigRevision: 3, DispatchRevision: 8, Mode: "responses_sse", UpstreamModel: "vendor"}
		if id == "normal" {
			req.Healthy = []modeldemand.Candidate{candidate}
		} else {
			req.Candidates = append(req.Candidates, candidate)
		}
	}
	return req
}

func TestDemandRecheckHealthAndScope(t *testing.T) {
	req := demandRequest()
	l := &modeldemand.Lease{Request: req, Ordered: req.Candidates}
	allowed := demandPath{enabled: true, status: "isolated", sourceConfigRevision: 3}
	healthy := demandPath{enabled: true, status: "normal", sourceConfigRevision: 3}
	blocked := demandPath{enabled: true, status: "isolated", backoff: true}
	paths := map[string]demandPath{"normal": healthy, "spare": blocked, "backup": {status: "isolated"}, "target": allowed}
	check := func(n int, reason string) {
		t.Helper()
		got, why := eligibleDemand(l, paths)
		if len(got) != n || n == 0 && why != reason || n == 1 && (got[0].SourceID != "target" || got[0].SourceConfigRevision != 3) {
			t.Fatalf("eligible=%+v, reason=%s", got, why)
		}
	}
	check(1, "")
	delete(paths, "target")
	check(0, "backoff")
	delete(paths, "spare")
	check(0, "forbidden")
	paths["spare"] = blocked
	paths["target"] = healthy
	check(0, "healthy")
	paths["target"] = allowed
	delete(paths, "normal")
	check(0, "stopped")
	l.Request.Emergency = true
	check(1, "")
	paths["target"] = demandPath{enabled: true, sourceConfigRevision: 3}
	check(0, "stopped")
	l.Request.Emergency = false
	l.Request.Auxiliary = true
	check(1, "")
	paths["target"] = healthy
	check(0, "healthy")
	l.Request.CrossCheck = true
	check(0, "no_candidates")
	healthy.crossAllowed = true
	paths["target"] = healthy
	check(1, "")
}

func TestDemandRecheckPermissionAuthAndBudget(t *testing.T) {
	db := pgtestkit.New(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE juhe_business.resource_authorizations(id text,resource_type text,resource_id text,scope text,resource_owner_system_account_id text,
 grantee_system_account_id text,status text,expires_at text,grantee_paused_at text,effective_source_type text,effective_source_team_id text);
CREATE TABLE juhe_business.resource_authorization_sources(authorization_id text,grant_id text,status text,source_type text,source_team_id text);
CREATE TABLE juhe_business.resource_authorization_grants(id text,status text,expires_at text);
CREATE TABLE juhe_business.groups(id text,system_account_id text,enabled int,group_kind text);
CREATE TABLE juhe_business.group_authorization_settings(authorization_id text,group_id text,system_account_id text);
CREATE TABLE juhe_business.super_group_members(super_group_id text,member_group_id text,enabled int);
CREATE TABLE juhe_business.system_accounts(id text,status text);
CREATE TABLE juhe_business.api_keys(id text,system_account_id text,status text,route_strategy_id text,expires_at text,availability_schedule_gate int);
CREATE TABLE juhe_business.route_strategies(id text,system_account_id text,status text);
CREATE TABLE juhe_business.route_strategy_groups(route_strategy_id text,group_id text,status text);
CREATE TABLE juhe_business.model_quality_targets(account_id text,model text,protocol text,enforced int);
CREATE TABLE juhe_business.accounts(id text,system_account_id text,config_revision bigint,dispatch_revision bigint,
 authorization_instance_source_account_id text,authorization_instance_authorization_id text,background_probe_enabled int DEFAULT 1,
 schedulable int DEFAULT 1,capability_domain text DEFAULT 'chat',status text DEFAULT 'active',deleted_at text,
 availability_schedule_gate int,account_expires_at text,cooldown_until text);
CREATE TABLE juhe_business.group_accounts(account_id text,system_account_id text,group_id text,enabled int,account_authorization_id text);
CREATE TABLE juhe_business.account_model_health_states(account_id text,config_revision bigint,client_model text,client_endpoint_family text,
 final_upstream_model text,upstream_endpoint_mode text,status text,last_success_at timestamptz,last_checked_at timestamptz,retry_eligible_at timestamptz,last_failure_at timestamptz);
INSERT INTO juhe_business.groups VALUES ('g','u',1,'standard');
INSERT INTO juhe_business.system_accounts VALUES ('u','active');
INSERT INTO juhe_business.api_keys VALUES ('k','u','active','route',NULL,NULL);
INSERT INTO juhe_business.route_strategies VALUES ('route','u','active');
INSERT INTO juhe_business.route_strategy_groups VALUES ('route','g','active');
INSERT INTO juhe_business.accounts(id,system_account_id,config_revision,dispatch_revision) VALUES
 ('target','u',3,8),('normal','u',3,8),('physical','owner',7,8),('spare','u',3,2);
UPDATE juhe_business.accounts SET authorization_instance_source_account_id='physical',authorization_instance_authorization_id='auth' WHERE id='spare';
INSERT INTO juhe_business.group_accounts VALUES ('normal','u','g',1,NULL),('target','u','g',1,NULL),('spare','u','g',1,'auth');
INSERT INTO juhe_business.resource_authorizations VALUES ('auth','account','physical','use','owner','u','active',NULL,NULL,'manual',NULL);
INSERT INTO juhe_business.resource_authorization_sources VALUES ('auth','grant','active','manual',NULL);
INSERT INTO juhe_business.resource_authorization_grants VALUES ('grant','active',NULL);
INSERT INTO juhe_business.account_model_health_states VALUES
 ('normal',3,'m','responses','vendor','responses_sse','normal',now(),now(),NULL),
 ('target',3,'m','responses','vendor','responses_sse','isolated',NULL,now(),NULL),
 ('physical',7,'m','responses','vendor','responses_sse','isolated',NULL,now(),NULL);`)
	req := demandRequest()
	req.Candidates[1].SourceID = "physical"
	req.Candidates[1].SourceConfigRevision = 7
	ctx := t.Context()
	read := func(n int) {
		t.Helper()
		paths, err := loadDemandPaths(ctx, db, req)
		if err != nil || len(paths) != n {
			t.Fatalf("paths=%v error=%v want=%d", paths, err, n)
		}
		if n == 3 && paths["physical"].sourceConfigRevision != 7 {
			t.Fatal("source epoch was replaced by instance epoch")
		}
	}
	read(3)
	cross := req
	cross.CrossSourceModel = "failed"
	cross.CrossCheck = true
	cross.Auxiliary = true
	cross.Candidates, cross.Healthy = req.Healthy, nil
	err := db.QueryRow(`INSERT INTO juhe_business.account_model_health_states VALUES
        ('normal',3,'failed','responses','failed','responses_sse','isolated',NULL,now(),NULL,now()+interval '1 second')
        RETURNING last_failure_at`).Scan(&cross.FailureAt)
	if err != nil {
		t.Fatal(err)
	}
	checkCross := func(want bool) {
		t.Helper()
		paths, err := loadDemandPaths(ctx, db, cross)
		if err != nil || len(paths) != 1 || paths["normal"].crossAllowed != want {
			t.Fatal(paths, err)
		}
	}
	checkCross(true)
	exec(`UPDATE juhe_business.account_model_health_states SET last_failure_at=last_failure_at+interval '1 second' WHERE client_model='failed'`)
	checkCross(false)
	exec(`UPDATE juhe_business.resource_authorization_grants SET status='revoked'`)
	read(2)
	exec(`INSERT INTO juhe_business.model_quality_targets VALUES ('target','m','responses',1)`)
	read(1)
	exec(`UPDATE juhe_business.api_keys SET status='disabled'`)
	read(0)
	exec(`UPDATE juhe_business.api_keys SET status='active'; UPDATE juhe_business.model_quality_targets SET enforced=0`)
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	queue := modeldemand.New(client, "jobs-test")
	t.Run("late-health-cannot-spend-a-reservation", func(t *testing.T) {
		// No row for the third path when the nomination was made. It may
		// become healthy while a delayed nomination or capacity is pending.
		exec(`INSERT INTO juhe_business.accounts(id,system_account_id,config_revision,dispatch_revision) VALUES ('watch','u',3,8);
		      INSERT INTO juhe_business.group_accounts VALUES ('watch','u','g',1,NULL);`)
		watch := req.Candidates[0]
		watch.AccountID, watch.SourceID = "watch", "watch"
		proposal := req
		proposal.WatchOnly = []modeldemand.Candidate{watch}
		restore := `INSERT INTO juhe_business.account_model_health_states VALUES
                   ('watch',3,'m','responses','vendor','responses_sse','normal',now(),now(),NULL)`
		for _, duringWait := range []bool{false, true} {
			work := modeldemand.New(client, map[bool]string{false: "before-lease", true: "before-send"}[duringWait])
			if !duringWait {
				exec(restore)
			}
			if _, err := work.Nominate(ctx, proposal); err != nil {
				t.Fatal(err)
			}
			lease, err := work.Take(ctx)
			if err != nil || lease == nil || len(lease.Request.WatchOnly) != 1 {
				t.Fatal(lease, err)
			}
			arrived := false
			err = runDemandLease(ctx, work, db, lease, func(ctx context.Context, _ modeldemand.Request, c modeldemand.Candidate, start demandStart) (bool, bool, error) {
				if c.SourceID != "target" || !duringWait {
					t.Fatalf("unexpected path %s", c.SourceID)
				}
				arrived = true
				var marker time.Time
				if err := db.QueryRow(`UPDATE juhe_business.account_model_health_states SET retry_eligible_at=now()+interval '1 minute' WHERE account_id='target' RETURNING retry_eligible_at`).Scan(&marker); err != nil {
					t.Fatal(err)
				}
				exec(restore)
				if ok, err := start(ctx, marker); ok || err != nil {
					t.Fatalf("unexpected dispatch %v %v", ok, err)
				}
				exec(`UPDATE juhe_business.account_model_health_states SET retry_eligible_at=NULL WHERE account_id='target'`)
				return false, false, nil
			})
			if err != nil || arrived != duringWait {
				t.Fatal(err, arrived)
			}
			if snapshot, err := work.Snapshot(ctx, "g"); err != nil || snapshot.StandbyRemaining != 1 || len(snapshot.Targets) != 1 || snapshot.Targets[0].Reason != "healthy" || snapshot.Targets[0].Dispatched != 0 {
				t.Fatal(snapshot, err)
			}
			exec(`DELETE FROM juhe_business.account_model_health_states WHERE account_id='watch'`)
		}
	})
	if _, err := queue.Nominate(ctx, req); err != nil {
		t.Fatal(err)
	}
	lease, err := queue.Take(ctx)
	if err != nil || lease == nil {
		t.Fatal("no lease", err)
	}
	exec(`UPDATE juhe_business.accounts SET dispatch_revision=9 WHERE id='target'`)
	if err := runDemandLease(ctx, queue, db, lease, func(context.Context, modeldemand.Request, modeldemand.Candidate, demandStart) (bool, bool, error) {
		t.Fatal("dispatched stale or revoked path")
		return false, false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := queue.Snapshot(ctx, "g"); err != nil || snapshot.StandbyRemaining != 1 {
		t.Fatal(snapshot, err)
	}
	exec(`UPDATE juhe_business.accounts SET dispatch_revision=8 WHERE id='target';
         UPDATE juhe_business.account_model_health_states SET last_failure_at=now()-interval '1 hour' WHERE account_id='target'`)
	if _, err := queue.Nominate(ctx, req); err != nil {
		t.Fatal(err)
	}
	lease, err = queue.Take(ctx)
	if err != nil || lease == nil {
		t.Fatal("missing replacement", err)
	}
	if err := runDemandLease(ctx, queue, db, lease, func(ctx context.Context, _ modeldemand.Request, c modeldemand.Candidate, start demandStart) (bool, bool, error) {
		if ok, err := start(ctx, time.Time{}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if c.SourceID != "target" || c.LastFailureAt.IsZero() {
			t.Fatal(c)
		}
		exec(`UPDATE juhe_business.account_model_health_states SET status='normal',last_success_at=now() WHERE account_id='target'`)
		return true, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	status := func() modeldemand.TargetStatus {
		t.Helper()
		snap, err := queue.Snapshot(ctx, "g")
		if err != nil || len(snap.Targets) != 1 {
			t.Fatal(err, snap)
		}
		if err := snap.RefreshHealth(ctx, db, "wrong-group"); err == nil {
			t.Fatal("changed ledger scope accepted")
		}
		if err := snap.RefreshHealth(ctx, db, "g"); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(snap)
		if err != nil || strings.Contains(string(raw), `"target"`) || strings.Contains(string(raw), "SourceID") || strings.Contains(string(raw), "vendor") {
			t.Fatal("private receipt in ledger", string(raw), err)
		}
		return snap.Targets[0]
	}
	if s := status(); s.LastRecovery != "standby" || s.RecoveredAtMs == 0 || s.Reisolated == nil || *s.Reisolated {
		t.Fatal(s)
	}
	exec(`UPDATE juhe_business.account_model_health_states SET status='isolated',last_failure_at=now() WHERE account_id='target'`)
	if s := status(); s.Reisolated == nil || !*s.Reisolated {
		t.Fatal(s)
	}
	exec(`UPDATE juhe_business.account_model_health_states SET status='normal',last_success_at=now() WHERE account_id='target'`)
	if s := status(); s.Reisolated == nil || !*s.Reisolated {
		t.Fatal("lost intervening failure", s)
	}
	exec(`UPDATE juhe_business.group_accounts SET enabled=0 WHERE account_id='target'`)
	if s := status(); s.Reisolated != nil || s.LastRecovery != "" || s.RecoveredAtMs != 0 {
		t.Fatal("revoked receipt", s)
	}
}

func TestDemandWorkerSkipsBusyAndExhausted(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	queue := modeldemand.New(client, "worker-test")
	req := demandRequest()
	if _, err := queue.Nominate(ctx, req); err != nil {
		t.Fatal(err)
	}
	lease, err := queue.Take(ctx)
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	paths := map[string]demandPath{"normal": {status: "normal"}}
	for _, c := range req.Candidates {
		paths[c.SourceID] = demandPath{enabled: true, status: "isolated", sourceConfigRevision: 3}
	}
	var calls int
	c, sent, reason, err := attemptDemand(ctx, queue, lease, func(context.Context) (map[string]demandPath, error) { return paths, nil }, func(ctx context.Context, _ modeldemand.Request, _ modeldemand.Candidate, start demandStart) (bool, bool, error) {
		calls++
		switch calls {
		case 1:
			return false, false, ErrStandbyExhausted
		case 2:
			return false, false, nil
		default:
			if ok, err := start(ctx, time.Time{}); !ok || err != nil {
				t.Fatal(ok, err)
			}
			return true, false, nil
		}
	})
	if err != nil || calls != 3 || !sent || reason != "stopped" {
		t.Fatal(c, sent, reason, err)
	}
	if err := queue.Complete(ctx, lease, c, sent, reason); err != nil {
		t.Fatal(err)
	}
	snapshot, err := queue.Snapshot(ctx, "g")
	if err != nil || snapshot.StandbyRemaining != 0 || snapshot.Targets[0].Dispatched != 1 || snapshot.Targets[0].Checked != 2 {
		t.Fatal(snapshot, err)
	}
	server.SetTime(time.Now().Add(2 * time.Hour))
	if _, err := queue.Nominate(ctx, req); err != nil {
		t.Fatal(err)
	}
	l, err := queue.Take(ctx)
	if err != nil || l == nil || len(l.Ordered) != 1 || l.Ordered[0].SourceID != lease.Ordered[1].SourceID {
		t.Fatal(l, err)
	}
}

func TestDemandEmergencyTriesIdleSourcesBeforeWaiting(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	queue := modeldemand.New(client, "emergency-test")
	r := demandRequest()
	r.Emergency = true
	r.Healthy = nil
	r.WaitUntil = time.Now().Add(time.Minute)
	if _, err := queue.Nominate(ctx, r); err != nil {
		t.Fatal(err)
	}
	l, err := queue.Take(ctx)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	paths := map[string]demandPath{}
	for _, c := range r.Candidates {
		paths[c.SourceID] = demandPath{status: "isolated", enabled: true}
	}
	calls := 0
	_, sent, why, err := attemptDemand(ctx, queue, l, func(context.Context) (map[string]demandPath, error) { return paths, nil }, func(ctx context.Context, req modeldemand.Request, _ modeldemand.Candidate, start demandStart) (bool, bool, error) {
		calls++
		if live, err := modeldemand.HasWaiters(ctx); err != nil || !live {
			t.Fatal(live, err)
		}
		if calls < len(r.Candidates) {
			if !req.WaitUntil.IsZero() {
				t.Fatal("queued before trying spare sources")
			}
			return false, false, nil
		}
		if ok, err := start(ctx, time.Time{}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if !req.WaitUntil.Equal(r.WaitUntil) {
			t.Fatal("original wait deadline changed")
		}
		return true, true, nil
	})
	if err != nil || !sent || why != "healthy" || calls != 3 {
		t.Fatal(err, sent, why, calls)
	}
}

func TestDemandStartChecksMarkerAndLastSource(t *testing.T) {
	req := demandRequest()
	c := req.Candidates[0]
	c.SourceConfigRevision = 3
	l := &modeldemand.Lease{Request: req, Ordered: req.Candidates}
	marker := time.Now()
	for _, tc := range []struct {
		name     string
		recovery time.Time
		remove   bool
		want     bool
	}{
		{"own marker", marker, false, true},
		{"replaced marker", marker.Add(time.Second), false, false},
		{"last source lost", marker, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := map[string]demandPath{c.SourceID: {enabled: true, status: "isolated", sourceConfigRevision: 3, backoff: true}}
			p := paths[c.SourceID]
			p.retryAt.Valid, p.retryAt.Time = true, tc.recovery
			paths[c.SourceID] = p
			if !tc.remove {
				paths["normal"] = demandPath{status: "normal"}
			}
			if ok, why := stillNeeded(l, c, marker, paths); ok != tc.want {
				t.Fatal(ok, why)
			}
		})
	}
}

// The connection is acquired after admission and before writing request headers.
// A new demand there is covered by this probe. One received while the response
// is still pending can authorize the next candidate after a failed probe.
func TestDemandStandbyHandshake(t *testing.T) {
	for _, tc := range []struct {
		name         string
		afterHeaders bool
	}{{"connection_pending", false}, {"response_pending", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			server := miniredis.RunT(t)
			now := time.Now()
			server.SetTime(now)
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			queue := modeldemand.New(client, "standby-handshake")
			req := demandRequest()
			req.RequestID = "first"
			if _, err := queue.Nominate(ctx, req); err != nil {
				t.Fatal(err)
			}
			lease, err := queue.Take(ctx)
			if err != nil || lease == nil {
				t.Fatal(lease, err)
			}
			paths := map[string]demandPath{"normal": {status: "normal"}}
			for _, c := range req.Candidates {
				paths[c.SourceID] = demandPath{enabled: true, status: "isolated", sourceConfigRevision: 3}
			}
			var calls, arrivals atomic.Int32
			arrive := func() {
				next := req
				next.RequestID = "second"
				if _, err := queue.Nominate(ctx, next); err != nil {
					t.Error(err)
				}
				arrivals.Add(1)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.afterHeaders {
					arrive()
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer upstream.Close()
			execute := func(ctx context.Context, _ modeldemand.Request, _ modeldemand.Candidate, start demandStart) (bool, bool, error) {
				if ok, err := start(ctx, time.Time{}); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if !tc.afterHeaders {
					ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { arrive() }})
				}
				input := w12bAPIKeyInput(t)
				input.BaseURL = upstream.URL
				input.ProtocolProfileID, input.ProtocolCode, input.ProtocolVersion = "profile_gpt_openai_v1", "openai", "v1"
				out, sent, _ := autoProbe(ctx, w12bProbeState(), input, nil, w12bProbeSecret)
				return sent, out == CompleteSuccess, nil
			}
			c, sent, why, err := attemptDemand(ctx, queue, lease, func(context.Context) (map[string]demandPath, error) { return paths, nil }, execute)
			if err != nil || !sent || why != "stopped" || calls.Load() != 1 || arrivals.Load() != 1 {
				t.Fatal(sent, why, calls.Load(), arrivals.Load(), err)
			}
			if err := queue.Complete(ctx, lease, c, sent, why); err != nil {
				t.Fatal(err)
			}
			server.SetTime(now.Add(time.Hour))
			next, err := queue.Take(ctx)
			if err != nil || (next != nil) != tc.afterHeaders {
				t.Fatalf("another reservation=%t, want %t; err=%v", next != nil, tc.afterHeaders, err)
			}
		})
	}
}
