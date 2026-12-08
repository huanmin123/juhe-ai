package accounts

// M11 inbound traffic migration tests: target/source resolution, unchanged
// semantics (no status writes), partial failure reporting and the authorized
// instance scope.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"
)

type inboundPartialMigrator struct {
	failSource string
	count      int
	calls      []TrafficRuntimeMigrationInput
}

func (f *inboundPartialMigrator) MigrateOpenAIAccountTrafficRuntime(_ context.Context, input TrafficRuntimeMigrationInput) (int, error) {
	f.calls = append(f.calls, input)
	if input.SourceAccountID == f.failSource {
		return 0, errors.New("Redis 会话亲和迁移失败")
	}
	return f.count, nil
}

func inboundBind(t *testing.T, env *testEnv, systemAccountID, groupID, accountID string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	env.exec(t, `INSERT INTO group_accounts (system_account_id, group_id, account_id, enabled, created_at, updated_at)
		VALUES (?, ?, ?, 1, ?, ?)
		ON CONFLICT (group_id, account_id) DO UPDATE SET system_account_id = EXCLUDED.system_account_id,
			enabled = EXCLUDED.enabled, updated_at = EXCLUDED.updated_at`, systemAccountID, groupID, accountID, now, now)
}

func TestM11TrafficInboundOwnerContract(t *testing.T) {
	env, store := newM11TestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	groupID := "grp-default-" + adminID

	env.seedM11Account(t, "acc-in-target", adminID, "迁入目标", "api_key", "active", Credentials{"api_key": "sk-in-target"})
	env.seedM11Account(t, "acc-in-a", adminID, "来源A", "api_key", "active", Credentials{"api_key": "sk-in-a"})
	env.seedM11Account(t, "acc-in-b", adminID, "来源B", "api_key", "disabled", Credentials{"api_key": "sk-in-b"})
	env.seedM11Account(t, "acc-in-err", adminID, "来源异常", "api_key", "error", Credentials{"api_key": "sk-in-err"})
	env.seedM11Account(t, "acc-in-other-vendor", adminID, "其它供应商", "api_key", "active", Credentials{"api_key": "sk-in-other"})
	env.seedM11Account(t, "acc-in-other-group", adminID, "其它分组", "api_key", "active", Credentials{"api_key": "sk-in-group"})
	for _, id := range []string{"acc-in-target", "acc-in-a", "acc-in-b", "acc-in-err", "acc-in-other-vendor"} {
		inboundBind(t, env, adminID, groupID, id)
	}
	// Groups carry accounts but do not bind a vendor (2026-12-02 account
	// de-vendoring): the other-vendor row stays in the inbound source set.
	env.exec(t, `UPDATE accounts SET connection_driver_code = 'anthropic' WHERE id = 'acc-in-other-vendor'`)
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-inbound-other', ?, '迁入其它分组', 1, 'personal', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, adminID)
	inboundBind(t, env, adminID, "grp-inbound-other", "acc-in-other-group")
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, group_kind, created_at, updated_at)
		VALUES ('grp-super-in', ?, '迁入超级分组', 1, 'personal', 'super', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, adminID)
	env.exec(t, `INSERT INTO super_group_members (id, super_group_id, member_group_id, priority, enabled, created_at, updated_at)
		VALUES ('sgm-in', 'grp-super-in', ?, 1, 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`, groupID)

	migrator := &fakeTrafficRuntimeMigrator{count: 2}
	store.SetTrafficRuntimeMigrator(migrator)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-in-target/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(4) || data["migratedSessionCount"] != float64(8) ||
		data["failedSourceCount"] != float64(0) {
		t.Fatalf("inbound counts: %v", data)
	}
	target, _ := data["targetAccount"].(map[string]any)
	if target == nil || target["id"] != "acc-in-target" {
		t.Fatalf("inbound target: %v", data["targetAccount"])
	}
	inputs := migrator.inputs()
	if len(inputs) != 4 {
		t.Fatalf("runtime calls = %d", len(inputs))
	}
	seen := map[string]bool{}
	for _, input := range inputs {
		seen[input.SourceAccountID] = true
		if input.TargetAccountID != "acc-in-target" || !input.PreferMigratedSessions {
			t.Fatalf("runtime input: %+v", input)
		}
		if input.PreferenceScope != nil {
			t.Fatalf("inbound must not write a scope preference: %+v", input.PreferenceScope)
		}
		if input.AffinityScope == nil || input.AffinityScope.SystemAccountID != adminID || input.AffinityScope.GroupID != groupID {
			t.Fatalf("runtime affinity scope: %+v", input.AffinityScope)
		}
		if !input.AffinityScope.MatchGroup ||
			!slices.Contains(input.AffinityScope.GroupIDs, groupID) ||
			!slices.Contains(input.AffinityScope.GroupIDs, "grp-super-in") {
			t.Fatalf("inbound affinity group allowlist: %+v", input.AffinityScope)
		}
	}
	for _, id := range []string{"acc-in-a", "acc-in-b", "acc-in-err", "acc-in-other-vendor"} {
		if !seen[id] {
			t.Fatalf("missing source %s: %v", id, seen)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("other-group/target must be excluded; other vendor stays in scope: %v", seen)
	}
	// unchanged must not write source status or scheduling columns.
	for _, expected := range []struct{ id, row string }{
		{"acc-in-a", "active|1"},
		{"acc-in-b", "disabled|1"},
		{"acc-in-err", "error|1"},
		{"acc-in-other-vendor", "active|1"},
	} {
		if row := env.queryCell(t, `SELECT status || '|' || schedulable FROM accounts WHERE id = ?`, expected.id); row != expected.row {
			t.Fatalf("%s changed: %s", expected.id, row)
		}
	}
	seenAudit := false
	for _, action := range env.sink.actions() {
		if action == "accounts.traffic_migration_inbound" {
			seenAudit = true
		}
	}
	if !seenAudit {
		t.Fatal("inbound operation log missing")
	}
}

func TestM11TrafficInboundTargetGate(t *testing.T) {
	env, _ := newM11TestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	groupID := "grp-default-" + adminID
	env.seedM11Account(t, "acc-in-off", adminID, "停用目标", "api_key", "disabled", Credentials{"api_key": "sk-off"})
	inboundBind(t, env, adminID, groupID, "acc-in-off")

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-in-off/traffic-migration/inbound", `{}`)
	if code != http.StatusBadRequest || payload["message"] != "目标账户当前不可调度，请选择正常可用的账户" {
		t.Fatalf("disabled target: %d %v", code, payload)
	}

	env.seedM11Account(t, "acc-in-ungrouped", adminID, "未分组目标", "api_key", "active", Credentials{"api_key": "sk-ungrouped"})
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-in-ungrouped/traffic-migration/inbound", `{}`)
	if code != http.StatusBadRequest || payload["message"] != "目标账户当前未加入启用分组，不能迁入流量" {
		t.Fatalf("ungrouped target: %d %v", code, payload)
	}
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-missing-in/traffic-migration/inbound", `{}`)
	if code != http.StatusNotFound || payload["message"] != "账户不存在或无权迁移" {
		t.Fatalf("missing target: %d %v", code, payload)
	}
}

func TestM11TrafficInboundPartialFailure(t *testing.T) {
	env, store := newM11TestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	groupID := "grp-default-" + adminID
	for _, id := range []string{"acc-in-p-target", "acc-in-p-a", "acc-in-p-b"} {
		env.seedM11Account(t, id, adminID, "部分失败-"+id, "api_key", "active", Credentials{"api_key": "sk-" + id})
		inboundBind(t, env, adminID, groupID, id)
	}
	migrator := &inboundPartialMigrator{failSource: "acc-in-p-b", count: 4}
	store.SetTrafficRuntimeMigrator(migrator)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-in-p-target/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("partial inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(2) || data["migratedSessionCount"] != float64(4) ||
		data["failedSourceCount"] != float64(1) {
		t.Fatalf("partial counts: %v", data)
	}
	failures, _ := data["failures"].([]any)
	if len(failures) != 1 {
		t.Fatalf("failures: %v", data["failures"])
	}
	failure, _ := failures[0].(map[string]any)
	if failure["accountId"] != "acc-in-p-b" || failure["message"] != "Redis 会话亲和迁移失败" {
		t.Fatalf("failure entry: %v", failure)
	}
	for _, input := range migrator.calls {
		if input.TargetAccountID != "acc-in-p-target" || !input.PreferMigratedSessions || input.PreferenceScope != nil {
			t.Fatalf("runtime input: %+v", input)
		}
	}
}

func TestM11TrafficInboundMixedSourceTypes(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	store := env.store
	granteeID := env.login(t, "grantee-mix", "grantee-pass", "user")
	ownerID := env.login(t, "owner-mix", "owner-pass", "user")
	env.login(t, "grantee-mix", "grantee-pass", "user")
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-authz-mix', ?, '混合迁入分组', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, ownerID)
	authorizedSource, authorizedTarget := w2SeedAuthorizedPair(t, env, granteeID, ownerID, "grp-authz-mix")
	env.seedM11Account(t, "acc-own-mix", granteeID, "自有迁入目标", "api_key", "active", Credentials{"api_key": "sk-own-mix"})
	inboundBind(t, env, granteeID, "grp-authz-mix", "acc-own-mix")

	migrator := &fakeTrafficRuntimeMigrator{count: 1}
	store.SetTrafficRuntimeMigrator(migrator)

	// Authorized target: the grantee's own account in the same group is a
	// valid source too, not only other authorized instances.
	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/my-accounts/"+authorizedTarget+"/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("authorized mixed inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(2) || data["migratedSessionCount"] != float64(2) ||
		data["failedSourceCount"] != float64(0) {
		t.Fatalf("authorized mixed counts: %v", data)
	}
	firstInputs := migrator.inputs()
	if len(firstInputs) != 2 {
		t.Fatalf("authorized mixed runtime calls = %d", len(firstInputs))
	}
	firstSeen := map[string]bool{}
	for _, input := range firstInputs {
		firstSeen[input.SourceAccountID] = true
		if input.TargetAccountID != authorizedTarget || input.PreferenceScope != nil ||
			input.AffinityScope == nil || !input.AffinityScope.MatchGroup ||
			!slices.Contains(input.AffinityScope.GroupIDs, "grp-authz-mix") {
			t.Fatalf("authorized mixed input: %+v", input)
		}
	}
	if !firstSeen[authorizedSource] || !firstSeen["acc-own-mix"] {
		t.Fatalf("authorized mixed sources: %v", firstSeen)
	}

	// Own target: authorized instances in the same group are valid sources.
	before := len(firstInputs)
	code, payload = env.do(t, http.MethodPost, "/__aisys__/api/my-accounts/acc-own-mix/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("own mixed inbound: %d %v", code, payload)
	}
	data = dataMap(t, payload)
	if data["sourceAccountCount"] != float64(2) || data["migratedSessionCount"] != float64(2) ||
		data["failedSourceCount"] != float64(0) {
		t.Fatalf("own mixed counts: %v", data)
	}
	secondInputs := migrator.inputs()[before:]
	if len(secondInputs) != 2 {
		t.Fatalf("own mixed runtime calls = %d", len(secondInputs))
	}
	secondSeen := map[string]bool{}
	for _, input := range secondInputs {
		secondSeen[input.SourceAccountID] = true
		if input.TargetAccountID != "acc-own-mix" || input.PreferenceScope != nil ||
			input.AffinityScope == nil || !input.AffinityScope.MatchGroup ||
			!slices.Contains(input.AffinityScope.GroupIDs, "grp-authz-mix") {
			t.Fatalf("own mixed input: %+v", input)
		}
	}
	if !secondSeen[authorizedSource] || !secondSeen[authorizedTarget] {
		t.Fatalf("own mixed sources: %v", secondSeen)
	}
}

func TestM11TrafficInboundAuthorizedTarget(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	store := env.store
	granteeID := env.login(t, "grantee-in", "grantee-pass", "user")
	ownerID := env.login(t, "owner-in", "owner-pass", "user")
	env.login(t, "grantee-in", "grantee-pass", "user")
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-authz-in', ?, '授权迁入分组', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, ownerID)
	source, target := w2SeedAuthorizedPair(t, env, granteeID, ownerID, "grp-authz-in")

	migrator := &fakeTrafficRuntimeMigrator{count: 1}
	store.SetTrafficRuntimeMigrator(migrator)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/my-accounts/"+target+"/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("authorized inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(1) || data["migratedSessionCount"] != float64(1) || data["failedSourceCount"] != float64(0) {
		t.Fatalf("authorized counts: %v", data)
	}
	targetSummary, _ := data["targetAccount"].(map[string]any)
	if targetSummary["accessType"] != "authorized" || targetSummary["bindingSystemAccountId"] != granteeID {
		t.Fatalf("authorized target projection: %v", data["targetAccount"])
	}
	inputs := migrator.inputs()
	if len(inputs) != 1 || inputs[0].SourceAccountID != source || inputs[0].TargetAccountID != target ||
		!inputs[0].PreferMigratedSessions || inputs[0].PreferenceScope != nil {
		t.Fatalf("authorized runtime input: %+v", inputs)
	}
	if inputs[0].AffinityScope == nil || inputs[0].AffinityScope.SystemAccountID != granteeID ||
		inputs[0].AffinityScope.GroupID != "grp-authz-in" || !inputs[0].AffinityScope.MatchGroup ||
		!slices.Contains(inputs[0].AffinityScope.GroupIDs, "grp-authz-in") {
		t.Fatalf("authorized affinity scope: %+v", inputs[0].AffinityScope)
	}
	if row := env.queryCell(t, `SELECT status || '|' || schedulable FROM accounts WHERE id = ?`, source); row != "active|1" {
		t.Fatalf("authorized source changed: %s", row)
	}
}

func TestM11TrafficInboundAuthorizedCrossVendorSource(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	store := env.store
	granteeID := env.login(t, "grantee-xvendor", "grantee-pass", "user")
	ownerID := env.login(t, "owner-xvendor", "owner-pass", "user")
	env.login(t, "grantee-xvendor", "grantee-pass", "user")
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-authz-xvendor', ?, '授权跨供应商迁入分组', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, ownerID)
	source, target := w2SeedAuthorizedPair(t, env, granteeID, ownerID, "grp-authz-xvendor")
	// The authorized instance inherits its source account vendor. Groups do
	// not bind a vendor, so the inbound batch must still accept this source.
	env.exec(t, `UPDATE accounts SET connection_driver_code = 'anthropic' WHERE id = 'acc-auth-src'`)

	migrator := &fakeTrafficRuntimeMigrator{count: 1}
	store.SetTrafficRuntimeMigrator(migrator)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/my-accounts/"+target+"/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("authorized cross-vendor inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(1) || data["migratedSessionCount"] != float64(1) ||
		data["failedSourceCount"] != float64(0) {
		t.Fatalf("authorized cross-vendor counts: %v", data)
	}
	inputs := migrator.inputs()
	if len(inputs) != 1 || inputs[0].SourceAccountID != source || inputs[0].TargetAccountID != target {
		t.Fatalf("authorized cross-vendor runtime input: %+v", inputs)
	}
}

func TestM11TrafficInboundAdminAuthorizedTargetScope(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	store := env.store
	granteeID := env.login(t, "grantee-admin-in", "grantee-pass", "user")
	ownerID := env.login(t, "owner-admin-in", "owner-pass", "user")
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-authz-admin-in', ?, '管理员迁入分组', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, ownerID)
	source, target := w2SeedAuthorizedPair(t, env, granteeID, ownerID, "grp-authz-admin-in")
	// Admin-wide caller with no systemAccountId query: the route must switch
	// the source loop to the grantee's scope instead of the admin's own.
	env.login(t, "root", "root-pass", "super_admin")

	migrator := &fakeTrafficRuntimeMigrator{count: 1}
	store.SetTrafficRuntimeMigrator(migrator)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/"+target+"/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("admin authorized inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(1) || data["migratedSessionCount"] != float64(1) ||
		data["failedSourceCount"] != float64(0) {
		t.Fatalf("admin authorized counts: %v", data)
	}
	targetSummary, _ := data["targetAccount"].(map[string]any)
	if targetSummary["accessType"] != "authorized" || targetSummary["bindingSystemAccountId"] != granteeID {
		t.Fatalf("admin authorized target projection: %v", data["targetAccount"])
	}
	inputs := migrator.inputs()
	if len(inputs) != 1 || inputs[0].SourceAccountID != source || inputs[0].TargetAccountID != target {
		t.Fatalf("admin authorized runtime input: %+v", inputs)
	}
	if inputs[0].AffinityScope == nil || inputs[0].AffinityScope.SystemAccountID != granteeID ||
		inputs[0].AffinityScope.GroupID != "grp-authz-admin-in" || !inputs[0].AffinityScope.MatchGroup ||
		!slices.Contains(inputs[0].AffinityScope.GroupIDs, "grp-authz-admin-in") {
		t.Fatalf("admin authorized affinity scope: %+v", inputs[0].AffinityScope)
	}
}

func TestM11TrafficInboundAdminOwnTargetAuthorizedSources(t *testing.T) {
	env, _ := newAuthorizedTestEnv(t)
	store := env.store
	granteeID := env.login(t, "grantee-admin-own", "grantee-pass", "user")
	ownerID := env.login(t, "owner-admin-own", "owner-pass", "user")
	env.exec(t, `INSERT INTO groups (id, system_account_id, name, enabled, group_type, created_at, updated_at)
		VALUES ('grp-authz-admin-own', ?, '管理员自有目标分组', 1, 'personal', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, ownerID)
	authorizedSource, authorizedTarget := w2SeedAuthorizedPair(t, env, granteeID, ownerID, "grp-authz-admin-own")
	env.seedM11Account(t, "acc-own-admin-target", granteeID, "管理员自有目标", "api_key", "active", Credentials{"api_key": "sk-own-admin-target"})
	inboundBind(t, env, granteeID, "grp-authz-admin-own", "acc-own-admin-target")
	env.login(t, "root", "root-pass", "super_admin")

	migrator := &fakeTrafficRuntimeMigrator{count: 1}
	store.SetTrafficRuntimeMigrator(migrator)

	code, payload := env.do(t, http.MethodPost, "/__aisys__/api/accounts/acc-own-admin-target/traffic-migration/inbound", `{}`)
	if code != http.StatusOK {
		t.Fatalf("admin own target inbound: %d %v", code, payload)
	}
	data := dataMap(t, payload)
	if data["sourceAccountCount"] != float64(2) || data["migratedSessionCount"] != float64(2) ||
		data["failedSourceCount"] != float64(0) {
		t.Fatalf("admin own target counts: %v", data)
	}
	seen := map[string]bool{}
	for _, input := range migrator.inputs() {
		seen[input.SourceAccountID] = true
		if input.TargetAccountID != "acc-own-admin-target" || input.PreferenceScope != nil ||
			input.AffinityScope == nil || input.AffinityScope.SystemAccountID != granteeID ||
			!input.AffinityScope.MatchGroup ||
			!slices.Contains(input.AffinityScope.GroupIDs, "grp-authz-admin-own") {
			t.Fatalf("admin own target input: %+v", input)
		}
	}
	if !seen[authorizedSource] || !seen[authorizedTarget] {
		t.Fatalf("admin own target sources: %v", seen)
	}
}
