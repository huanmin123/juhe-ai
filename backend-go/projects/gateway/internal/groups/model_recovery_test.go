package groups

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
)

func TestModelRecoveryTargetEvidence(t *testing.T) {
	target := modeldemand.TargetStatus{
		Mode: "standby", Reason: "limit", Checked: 3, Remaining: 1, Running: 1, Dispatched: 2,
		LastRecovery: "emergency", RecoveredAtMs: 1234,
	}
	row := recoveryTargetView(target)
	if row["lastRecovery"] != "emergency" || row["recoveredAt"] != time.UnixMilli(1234).UTC() || row["reason"] != "limit" ||
		row["checked"] != 3 || row["remaining"] != 1 || row["running"] != 1 || row["dispatched"] != 2 {
		t.Fatalf("unexpected projection: %v", row)
	}
	if _, present := row["reisolated"]; present {
		t.Fatal("unknown isolation must not be projected as false")
	}
	for _, value := range []bool{true, false} {
		target.Reisolated = &value
		if recoveryTargetView(target)["reisolated"] != value {
			t.Fatal("confirmed isolation state missing")
		}
	}
	target.LastRecovery = ""
	target.Reason = "internal-error"
	row = recoveryTargetView(target)
	if len(row) != 8 || row["reason"] != "unknown" {
		t.Fatalf("unexpected internal fields: %v", row)
	}
}

type recoveryLedgerFixture struct {
	data          modeldemand.GroupSnapshot
	reads, writes int
	id            string
	err           error
}

func (f *recoveryLedgerFixture) Snapshot(_ context.Context, id string) (modeldemand.GroupSnapshot, error) {
	f.reads++
	f.id = id
	return f.data, f.err
}

func (f *recoveryLedgerFixture) SetPriority(_ context.Context, id, model, family string, priority bool) error {
	f.writes++
	f.id = id
	f.data.Priority = nil
	if priority {
		f.data.Priority = []modeldemand.Target{{Model: model, Family: family}}
	}
	return nil
}

func TestModelRecoveryOwnerAndPriority(t *testing.T) {
	ledger := &recoveryLedgerFixture{data: modeldemand.GroupSnapshot{
		StandbyRemaining: 4, EmergencyRemaining: 9, EmergencyRunning: 1, EmergencyRefillAtMs: 1234,
		Targets: []modeldemand.TargetStatus{{Model: "A", Family: "chat", Reason: "pending", Checked: 3, Dispatched: 2}},
	}}
	env := newTestEnvWithModelRecovery(t, ledger)
	const self = "/__aisys__/api/my-groups"
	const admin = "/__aisys__/api/groups"
	const mark = `{"model":"A","family":"chat","priority":true}`
	owner := env.login(t, "owner", "owner-pass", "user")
	group, _ := env.createGroup(t, self, "standby")
	path := self + "/" + group + "/model-recovery"
	adminPath := admin + "/" + group + "/model-recovery"
	check := func(method, route, body string, expected int) map[string]any {
		t.Helper()
		code, payload := env.do(t, method, route, body)
		if code != expected {
			t.Fatalf("%s %s expected %d, got %d: %v", method, route, expected, code, payload)
		}
		return payload
	}
	result := check(http.MethodGet, path, "", 200)["data"].(map[string]any)
	if result["emergencyRefillAt"] != "1970-01-01T00:00:01.234Z" || len(result) != 6 {
		t.Fatalf("unexpected recovery fields: %v", result)
	}
	if ledger.id != group || result["standbyRemaining"] != float64(4) || result["emergencyRunning"] != float64(1) {
		t.Fatalf("unexpected snapshot: %v", result)
	}
	for _, body := range []string{`{"model":"A","family":"chat"}`, mark + "{}", strings.Replace(mark, "true", "null", 1), strings.Replace(mark, "{", `{"groupId":"other",`, 1)} {
		check(http.MethodPatch, path, body, 400)
	}
	check(http.MethodPatch, path, strings.Replace(mark, "chat", "responses", 1), 409)
	check(http.MethodPatch, path, mark, 200)
	check(http.MethodPatch, path, mark, 200)
	if ledger.writes != 1 || ledger.id != group || ledger.data.Priority[0].Family != "chat" {
		t.Fatal("mark must be idempotent and scoped by group and family")
	}
	ledger.data.Targets = nil
	check(http.MethodPatch, path, strings.Replace(mark, "true", "false", 1), 200)
	if ledger.writes != 2 || len(ledger.data.Priority) != 0 {
		t.Fatal("expired targets must still be removable")
	}
	ledger.err = errors.New("private-ledger-error")
	if msg := check(http.MethodGet, path, "", 503)["message"].(string); strings.Contains(msg, ledger.err.Error()) {
		t.Fatal("raw store failure leaked")
	}
	ledger.err = nil
	reads := ledger.reads
	grantee := env.login(t, "grantee", "grantee-pass", "user")
	now := "2026-11-23T00:00:00Z"
	env.exec(t, `INSERT INTO group_authorization_settings (authorization_id, system_account_id, group_id, group_type, created_at, updated_at)
		VALUES ('recovery-grant', ?, ?, 'personal', ?, ?)`, grantee, group, now, now)
	env.exec(t, `INSERT INTO resource_authorizations (id, resource_type, resource_id, resource_owner_system_account_id, grantee_system_account_id, scope, status, created_by, created_at, updated_at)
		VALUES ('recovery-grant', 'group', ?, ?, ?, 'use', 'active', ?, ?, ?)`, group, owner, grantee, owner, now, now)
	check(http.MethodGet, path+"?systemAccountId="+owner, "", 404)
	check(http.MethodPatch, path, mark, 404)
	check(http.MethodGet, adminPath, "", 403)
	env.login(t, "root", "root-pass", "super_admin")
	check(http.MethodGet, adminPath+"?systemAccountId="+grantee, "", 404)
	check(http.MethodPatch, adminPath+"?systemAccountId="+grantee, mark, 404)
	if ledger.reads != reads || ledger.writes != 2 {
		t.Fatal("unauthorized requests reached recovery ledger")
	}
	check(http.MethodGet, adminPath+"?systemAccountId="+owner, "", 200)
	check(http.MethodGet, adminPath+"?systemAccountId=all", "", 200)
	super := check(http.MethodPost, admin, `{"name":"super-recovery","groupKind":"super","enabled":false}`, 201)["data"].(map[string]any)["id"].(string)
	check(http.MethodGet, admin+"/"+super+"/model-recovery", "", 400)
}
