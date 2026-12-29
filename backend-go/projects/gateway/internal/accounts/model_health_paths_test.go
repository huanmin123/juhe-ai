package accounts

import (
	"context"
	"database/sql"
	"net/url"
	"testing"
)

type countHealthReads struct {
	*sql.DB
	queries int
}

func (db *countHealthReads) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	db.queries++
	return db.DB.QueryContext(ctx, query, args...)
}

func TestModelHealthSourcesAcrossConnections(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	const owner = "health-owner"
	const model = "gpt-4o-mini"
	env.seedAccount(t, "a", owner, "a", "active")
	env.seedAccount(t, "b", owner, "b", "active")
	env.exec(t, `UPDATE accounts SET connection_driver_code='generic',health_check_connection_id='open-'||id WHERE id IN ('a','b')`)
	env.exec(t, `INSERT INTO account_connections(id,account_id,connection_preset_code,protocol_surface_code,base_url,enabled,created_at,updated_at) VALUES
		('open-a','a','generic_openai_v1','openai_v1','https://example.invalid',1,'',''),
		('open-b','b','generic_openai_v1','openai_v1','https://example.invalid',1,'',''),
		('anth','a','generic_anthropic_v1','anthropic_v1','https://example.invalid',1,'',''),
		('gem','a','generic_gemini_v1beta','gemini_v1beta','https://example.invalid',1,'','')`)
	env.exec(t, `INSERT INTO account_endpoint_modes VALUES ('open-a','chat_sse'),('open-b','chat_sse'),
		('anth','messages_json'),('anth','message_token_counting'),('gem','interactions_json'),('gem','count_tokens')`)
	env.exec(t, `INSERT INTO account_model_health_states(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,
	config_revision,status,last_outcome,last_checked_at,updated_at)
		SELECT id,'gpt-4o-mini','chat_completions','gpt-4o-mini','chat_sse',config_revision,'isolated','failure',now(),now() FROM accounts WHERE id IN ('a','b')`)
	ctx := context.Background()
	db := &countHealthReads{DB: env.db}
	batch, err := ModelHealthAvailability(ctx, db, []string{"a", "b", "a"}, model)
	if err != nil || db.queries != 2 || batch["a"][model] != "partial" || batch["b"][model] != "isolated" {
		t.Fatalf("batch %+v, queries %d, error %v", batch, db.queries, err)
	}
	access := AccessScope{ViewerID: owner}
	detail, err := env.store.ReadModelHealth(ctx, "a", access, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if detail.Summary.Abnormal != 1 || len(detail.Items) != 1 || detail.Items[0].Status != "partial" || len(detail.Items[0].Paths) != 3 {
		t.Fatalf("multi-protocol detail %+v", detail)
	}
	for _, path := range detail.Items[0].Paths {
		want := map[string]string{"messages_json": "messages", "chat_sse": "chat_completions", "interactions_json": "interactions"}[path.Mode]
		if want == "" || path.Protocol != want {
			t.Fatalf("unexpected path %+v", path)
		}
	}
	for mode, want := range map[string]string{"messages_json": "anth", "chat_sse": "open-a", "interactions_json": "gem", "chat_json": "", "count_tokens": "", "message_token_counting": ""} {
		manual, conn, err := env.store.healthModelContext(ctx, "a", model, mode)
		if err != nil || conn != want || (manual == nil) != (want == "") {
			t.Fatalf("mode=%s conn=%s want=%s err=%v", mode, conn, want, err)
		}
	}
	env.exec(t, `UPDATE account_connections SET enabled=0 WHERE id='open-a'`)
	list := []ListItem{{ID: "a", CapabilityDomain: "chat"}, {ID: "b", CapabilityDomain: "chat"}}
	if err := env.store.hydrateModelHealthSummaries(ctx, list); err != nil {
		t.Fatal(err)
	}
	if list[0].ModelHealthSummary.Unverified != 1 || list[1].ModelHealthSummary.Abnormal != 1 {
		t.Fatalf("disabled connection contributed stale observations: a=%+v b=%+v", list[0].ModelHealthSummary, list[1].ModelHealthSummary)
	}
}

func TestModelHealthSummaryResolvesMappedUpstreamFact(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	const (
		accountID = "mapped-health-account"
		ownerID   = "mapped-health-owner"
		upstream  = "deepseek-flash"
		client    = "deepseek-v4.1-flash"
	)
	env.seedAccount(t, accountID, ownerID, "映射健康账户", "active")
	// Keep this fixture to one exact model so the list summary count proves the
	// mapped fact is associated with its target support item.
	env.exec(t, `DELETE FROM account_supported_models WHERE account_id=? AND upstream_model='gpt-4o-mini'`, accountID)
	env.seedEntryMapping(t, accountID, "generic_openai_v1", client, "chat_completions", upstream, "chat_completions", 1)
	env.exec(t, `UPDATE accounts SET connection_driver_code='generic', health_check_connection_id=? WHERE id=?`, "conn-"+accountID+"-generic_openai_v1", accountID)
	env.exec(t, `UPDATE accounts SET health_check_supported_model_id=? WHERE id=?`, "supmdl-fix-"+accountID+"-"+upstream, accountID)
	// Mirror the production connection shape so detail resolves both protocol
	// families while the observed chat paths carry the normal facts.
	for _, mode := range []string{"responses_json", "responses_sse"} {
		env.exec(t, `INSERT INTO account_endpoint_modes(connection_id, endpoint_mode) VALUES (?,?) ON CONFLICT DO NOTHING`, "conn-"+accountID+"-generic_openai_v1", mode)
	}
	env.exec(t, `INSERT INTO account_entry_mappings(id,account_id,source_model,source_match_mode,source_endpoint_family,target_connection_id,target_supported_model_id,target_endpoint_family,enabled,created_at,updated_at)
		VALUES ('entmap-fix-'||?||'-responses',?,?,?,?,?,'supmdl-fix-'||?||'-'||?,? ,1,now(),now()) ON CONFLICT DO NOTHING`,
		accountID, accountID, client, "exact", "responses", "conn-"+accountID+"-generic_openai_v1", accountID, upstream, "responses")
	env.exec(t, `INSERT INTO account_model_health_states(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,
	config_revision,status,last_outcome,last_checked_at,last_success_at,updated_at)
		SELECT ?,?,?,?,?,config_revision,'normal','success',now(),now(),now() FROM accounts WHERE id=?`,
		accountID, client, "chat_completions", upstream, "chat_sse", accountID)
	env.exec(t, `INSERT INTO account_model_health_states(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,
	config_revision,status,last_outcome,last_checked_at,last_success_at,updated_at)
		SELECT ?,?,?,?,?,config_revision,'normal','success',now(),now(),now() FROM accounts WHERE id=?`,
		accountID, client, "chat_completions", upstream, "chat_json", accountID)

	ctx := context.Background()
	availability, err := ModelHealthAvailability(ctx, env.db, []string{accountID}, upstream)
	if err != nil || availability[accountID][upstream] != "normal" {
		t.Fatalf("mapped filtered availability = %+v, err=%v", availability, err)
	}
	list := []ListItem{{ID: accountID, CapabilityDomain: "chat"}}
	if err := env.store.hydrateModelHealthSummaries(ctx, list); err != nil {
		t.Fatal(err)
	}
	if got := list[0].ModelHealthSummary; got.Total != 1 || got.Normal != 1 || got.Abnormal != 0 || got.Unverified != 0 {
		t.Fatalf("mapped list summary = %+v", got)
	}

	detail, err := env.store.ReadModelHealth(ctx, accountID, AccessScope{ViewerID: ownerID}, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if detail.Summary.Total != 1 || detail.Summary.Normal != 1 || len(detail.Items) != 1 || detail.Items[0].Model != upstream || detail.Items[0].Status != "normal" {
		t.Fatalf("mapped detail summary = %+v items=%+v", detail.Summary, detail.Items)
	}
	foundChatJSON, foundChatSSE := false, false
	for _, path := range detail.Items[0].Paths {
		if path.Mode == "chat_json" && path.Status == "normal" {
			foundChatJSON = true
		}
		if path.Mode == "chat_sse" && path.Status == "normal" {
			foundChatSSE = true
		}
	}
	if !foundChatJSON || !foundChatSSE {
		t.Fatalf("mapped detail paths = %+v", detail.Items[0].Paths)
	}
}

func TestLoadModelHealthStatesMirrorsMappedUpstreamKey(t *testing.T) {
	env := newTestEnv(t)
	seedModelHealthTable(t, env)
	const accountID = "mapped-state-key-account"
	env.seedAccount(t, accountID, "mapped-state-key-owner", "映射状态键账户", "active")
	env.exec(t, `INSERT INTO account_model_health_states(account_id,client_model,client_endpoint_family,final_upstream_model,upstream_endpoint_mode,
	config_revision,status,last_outcome,updated_at)
		SELECT ?,?,?,?,?,config_revision,'normal','success',now() FROM accounts WHERE id=?`,
		accountID, "client-model", "chat_completions", "upstream-model", "chat_sse", accountID)
	states, err := env.store.loadModelHealthStates(context.Background(), accountID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := states[modelHealthStateKey{"upstream-model", "chat_completions", "upstream-model", "chat_sse"}]; !ok || got.Status != "normal" {
		t.Fatalf("normalized mapped state = %+v, present=%v", got, ok)
	}
}
