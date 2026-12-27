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
