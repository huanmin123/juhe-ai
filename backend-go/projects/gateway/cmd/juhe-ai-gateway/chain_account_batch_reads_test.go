package main

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func batchReadExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(fixtureBind(query), args...); err != nil {
		t.Fatal(err)
	}
}

func seedBatchReadGroup(t *testing.T) (*chainFixture, *storageCounters) {
	t.Helper()
	var counters storageCounters
	f := newChainFixtureWithStorage(t, newChainFixturePGDatabaseTraced(t, &counters), 20, gatewayclientipMemoryConcurrency(), nil)
	batchReadExec(t, f.db, `INSERT INTO accounts
		(id, system_account_id, connection_driver_code, name, status, credentials_encrypted, health_check_connection_id)
		SELECT 'relay', system_account_id, 'generic', 'Relay', 'active', credentials_encrypted, 'z_messages'
		FROM accounts WHERE id = ?`, f.accountID)
	batchReadExec(t, f.db, `INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at)
		VALUES (?, ?, 'relay', 1, '2026-09-01')`, f.groupID, f.systemAccount)
	batchReadExec(t, f.db, `INSERT INTO account_connections
		(id, account_id, connection_preset_code, protocol_surface_code, base_url, enabled, created_at, updated_at) VALUES
		('a_chat', 'relay', 'generic_openai_v1', 'openai_v1', 'https://chat.invalid', 1, '', ''),
		('b_gemini', 'relay', 'generic_gemini_v1beta', 'gemini_v1beta', 'https://gemini.invalid', 1, '', ''),
		('z_messages', 'relay', 'generic_anthropic_v1', 'anthropic_v1', 'https://messages.invalid', 1, '', '')`)
	batchReadExec(t, f.db, `INSERT INTO account_endpoint_modes (connection_id, endpoint_mode) VALUES
		('a_chat', 'chat_sse'), ('a_chat', 'chat_json'), ('z_messages', 'messages_json')`)
	return f, &counters
}

func TestChainBatchReadsConnections(t *testing.T) {
	f, counters := seedBatchReadGroup(t)
	load := func() gatewayruntimecache.OpenAIAccountSecret {
		t.Helper()
		counters.sql.Store(0)
		result, err := f.selector.ListOpenAIAccountsForGroupResult(t.Context(), f.groupID, f.systemAccount, gatewayruntimecache.OpenAIAccountsForGroupOptions{})
		if err != nil || len(result.Accounts) != 2 {
			t.Fatalf("accounts = %d, err = %v", len(result.Accounts), err)
		}
		// Owner, no model window: 7 before, 6 after merging the two connection reads.
		if n := counters.sql.Load(); n != 6 {
			t.Errorf("owner SQL = %d, want 6", n)
		}
		var relay gatewayruntimecache.OpenAIAccountSecret
		for _, a := range result.Accounts {
			if a.ID == "relay" {
				relay = a
			} else if a.ID != f.accountID || a.ProtocolConnections != nil || !slices.Equal(a.SupportedEndpointModes, []string{"chat_json", "chat_sse"}) {
				t.Fatalf("unexpected vendor projection for %s", a.ID)
			}
		}
		return relay
	}
	relay := load()
	conns := relay.ProtocolConnections
	if relay.BaseURL != "https://messages.invalid" || !slices.Equal(relay.SupportedEndpointModes, []string{"messages_json"}) ||
		len(conns) != 3 || conns["anthropic"].BaseURL != relay.BaseURL || conns["anthropic"].ProtocolCode != "anthropic" ||
		conns["gemini"].ProtocolVersion != "v1beta" || len(conns["gemini"].EndpointModes) != 0 ||
		!slices.Equal(conns["openai"].EndpointModes, []string{"chat_json", "chat_sse"}) {
		t.Fatalf("preferred modes = %v, protocol connections = %+v", relay.SupportedEndpointModes, conns)
	}
	batchReadExec(t, f.db, `UPDATE account_connections SET enabled = 0 WHERE id = 'z_messages'`)
	relay = load()
	if relay.BaseURL != "https://chat.invalid" || !slices.Equal(relay.SupportedEndpointModes, []string{"chat_json", "chat_sse"}) || len(relay.ProtocolConnections) != 2 {
		t.Fatalf("disabled preferred connection still used, modes = %v", relay.SupportedEndpointModes)
	}
}

func TestChainBatchReadsGroupAuthorization(t *testing.T) {
	f, counters := seedBatchReadGroup(t)
	const caller = "grantee"
	chainSeedAuthorizationClaimChain(t, f.db, "batch", "group", f.groupID, f.systemAccount, caller, "team", "team_a", "")
	batchReadExec(t, f.db, `INSERT INTO group_authorization_settings (authorization_id, system_account_id, group_id)
		VALUES ('batch', ?, ?)`, caller, f.groupID)
	// An authorization instance owned by the group owner cannot inherit the group's grant.
	batchReadExec(t, f.db, `INSERT INTO accounts (id, system_account_id, name, status,
		authorization_instance_authorization_id, authorization_instance_source_account_id)
		VALUES ('instance', ?, 'Instance', 'active', 'other_grant', ?)`, f.systemAccount, f.accountID)
	batchReadExec(t, f.db, `INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at)
		VALUES (?, ?, 'instance', 1, '2026-09-01')`, f.groupID, f.systemAccount)
	resolve := func() *gatewayruntimecache.GroupUsageAccessMetadata {
		t.Helper()
		group, err := f.selector.resolveGroupAccess(t.Context(), f.groupID, caller)
		if err != nil || group == nil {
			t.Fatalf("resolve group access: %v", err)
		}
		return group
	}
	group := resolve()
	for _, id := range []sql.NullString{{}, {Valid: true}} {
		row := &chainCandidateRow{ID: f.accountID, SystemAccountID: f.systemAccount, GroupID: id}
		if access, err := f.selector.resolveChainAccountAccess(t.Context(), row, caller, group, "", nil); err != nil || access != nil {
			t.Fatalf("empty group ID: access = %v, err = %v", access, err)
		}
	}
	check := func(want int) {
		t.Helper()
		counters.sql.Store(0)
		result, err := f.selector.ListOpenAIAccountsForGroupResult(t.Context(), f.groupID, caller,
			gatewayruntimecache.OpenAIAccountsForGroupOptions{PreResolvedGroupAccess: group})
		if err != nil || len(result.Accounts) != want {
			t.Fatalf("accounts = %d, want %d, err = %v", len(result.Accounts), want, err)
		}
		// Pre-resolved group, no model window: 10 before, 7 with one source + claim check and one connection read.
		if n := counters.sql.Load(); want > 0 && n != 7 {
			t.Errorf("authorized SQL = %d, want 7", n)
		}
		for _, a := range result.Accounts {
			if a.AccountAccessType != "group_authorized" || (a.ID != f.accountID && a.ID != "relay") {
				t.Fatalf("unexpected group account %s (%s)", a.ID, a.AccountAccessType)
			}
		}
	}
	check(2)
	batchReadExec(t, f.db, `UPDATE group_authorization_settings SET system_account_id = 'another' WHERE authorization_id = 'batch'`)
	check(0)
	batchReadExec(t, f.db, `UPDATE group_authorization_settings SET system_account_id = ?, group_id = 'wrong' WHERE authorization_id = 'batch'`, caller)
	check(0)
	batchReadExec(t, f.db, `UPDATE group_authorization_settings SET group_id = ? WHERE authorization_id = 'batch'`, f.groupID)
	check(2)
	// Several sources can remain active, but stale metadata must never switch to another one.
	batchReadExec(t, f.db, `INSERT INTO resource_authorization_grants
		(id, resource_type, resource_id, resource_owner_system_account_id, grantee_type, grantee_system_account_id, grantee_team_id, created_by, created_at, updated_at)
		VALUES ('grant_manual', 'group', ?, ?, 'system_account', ?, NULL, ?, '', ''),
		       ('grant_team_b', 'group', ?, ?, 'team', NULL, 'team_b', ?, '', '')`,
		f.groupID, f.systemAccount, caller, f.systemAccount, f.groupID, f.systemAccount, f.systemAccount)
	batchReadExec(t, f.db, `INSERT INTO resource_authorization_sources
		(id, authorization_id, source_type, source_team_id, grant_id, created_by, created_at, updated_at)
		VALUES ('src_manual', 'batch', 'manual', NULL, 'grant_manual', ?, '', ''),
		       ('src_team_b', 'batch', 'team', 'team_b', 'grant_team_b', ?, '', '')`, f.systemAccount, f.systemAccount)
	check(2)
	batchReadExec(t, f.db, `UPDATE resource_authorizations SET effective_source_team_id = 'team_b' WHERE id = 'batch'`)
	check(0)
	group = resolve()
	check(2)
	batchReadExec(t, f.db, `UPDATE resource_authorizations SET effective_source_type = 'manual', effective_source_team_id = NULL WHERE id = 'batch'`)
	check(0)
	group = resolve()
	check(2)
	batchReadExec(t, f.db, `UPDATE resource_authorizations SET effective_source_type = 'team', effective_source_team_id = 'team_a' WHERE id = 'batch'`)
	check(0)
	group = resolve()
	batchReadExec(t, f.db, `UPDATE resource_authorization_grants SET expires_at = '2000-01-01T00:00:00.000Z' WHERE id = 'grant_batch'`)
	check(0)
	batchReadExec(t, f.db, `UPDATE resource_authorization_grants SET expires_at = NULL WHERE id = 'grant_batch'`)
	check(2)
	batchReadExec(t, f.db, `UPDATE resource_authorization_sources SET status = 'revoked' WHERE authorization_id = 'batch'`)
	check(0)
}

func TestChainBatchReadsMissingLocks(t *testing.T) {
	var counters storageCounters
	db := newChainFixturePGDatabaseTraced(t, &counters)
	batchReadExec(t, db, chainTestLockDDL)
	locks, err := newChainAccountLocks(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	counters.sql.Store(0)
	states, err := locks.ListStatesAsync(t.Context(), []string{"a", "b", "c", "d"})
	// Four individual misses previously incurred four trips.
	if n := counters.sql.Load(); err != nil || len(states) != 0 || n != 1 {
		t.Fatalf("missing locks = %v, SQL = %d, want 1, err = %v", states, n, err)
	}
}

func TestChainBatchReadsLockStates(t *testing.T) {
	f := newAccountLocksFixture(t)
	f.db.SetMaxOpenConns(1)
	for _, id := range []string{"engaged", "healed", "inactive"} {
		lock := chainAccountLockRow{accountID: id, enabled: 1, lockState: "DEAD_CONFIRMED", deathTimeout: 300,
			retryInterval: 5, generation: 42, incidentID: sql.NullString{String: id, Valid: true}}
		if id == "engaged" {
			lock.lockState = "ENGAGED"
		}
		f.seedLockRow(t, lock)
	}
	f.seedAccount(t, "healed", "active", 1, "")
	f.seedAccount(t, "inactive", "active", 0, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	states, err := f.locks.ListStatesAsync(ctx, []string{"", " engaged ", "missing", "healed", "inactive", "healed"})
	if err != nil || len(states) != 3 || !states["engaged"].BlocksCrossAccount || states["engaged"].IncidentID != "engaged" ||
		states["healed"].Generation != 42 || states["healed"].IncidentID != "" || states["inactive"].IncidentID != "inactive" {
		t.Fatalf("lock states = %+v, err = %v", states, err)
	}
	var healed int
	if err := f.db.QueryRowContext(ctx, `SELECT count(*) FROM account_lock_states WHERE account_id = 'healed'
		AND lock_state = 'LOCKED_IDLE' AND generation = 42 AND incident_id IS NULL`).Scan(&healed); err != nil || healed != 1 {
		t.Fatalf("healed = %d, err = %v", healed, err)
	}
	cancel()
	if states, err := f.locks.ListStatesAsync(ctx, []string{"engaged"}); !errors.Is(err, context.Canceled) || states != nil {
		t.Fatalf("canceled batch = %+v, err = %v", states, err)
	}
}
