package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestChainCandidateBackgroundProbeProjection(t *testing.T) {
	fixture := newChainFixture(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := fixture.db.Exec(fixtureBind(q), args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, background_probe_enabled) VALUES ('probe_source', ?, 'source', 'active', 1, 0)`, fixture.systemAccount)
	exec(`INSERT INTO accounts (id, system_account_id, name, status, schedulable, background_probe_enabled, authorization_instance_source_account_id, authorization_instance_authorization_id) VALUES ('probe_instance', ?, 'instance', 'active', 1, 1, 'probe_source', 'auth')`, fixture.systemAccount)
	exec(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at) VALUES (?, ?, 'probe_instance', 1, '2026-01-01')`, fixture.groupID, fixture.systemAccount)
	access := &gatewayruntimecache.GroupUsageAccessMetadata{GroupOwnerSystemAccountID: fixture.systemAccount}
	read := func() map[string]bool {
		t.Helper()
		rows, err := fixture.selector.listCandidateRows(ctx, fixture.groupID, access, chainNowISO(fixture.selector.now), false, false)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, row := range rows {
			got[row.ID] = row.BackgroundProbeDisabled
		}
		return got
	}
	got := read()
	if got[fixture.accountID] || !got["probe_instance"] {
		t.Fatalf("default and source switch: %#v", got)
	}
	exec(`UPDATE accounts SET background_probe_enabled = 0 WHERE id = ?`, fixture.accountID)
	rows, err := fixture.selector.listChatPinnedCandidateRows(ctx, fixture.groupID, fixture.systemAccount, fixture.accountID)
	if err != nil || len(rows) != 1 || !rows[0].BackgroundProbeDisabled {
		t.Fatalf("pinned rows=%+v err=%v", rows, err)
	}
	modelRows, _, err := fixture.selector.listModelCandidateRows(ctx, fixture.groupID, access, chainNowISO(fixture.selector.now), "gpt-test", "chat_completions", false, false)
	if err != nil {
		t.Fatal(err)
	}
	modelFound := false
	for _, row := range modelRows {
		if row.ID == fixture.accountID {
			modelFound = true
			if !row.BackgroundProbeDisabled {
				t.Fatal("model candidate did not project switch")
			}
		}
	}
	if !modelFound {
		t.Fatal("direct account missing from model candidates")
	}
	result, err := fixture.selector.ListOpenAIAccountsForGroupResult(ctx, fixture.groupID, fixture.systemAccount, gatewayruntimecache.OpenAIAccountsForGroupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, account := range result.Accounts {
		if account.ID == fixture.accountID {
			found = true
			if !account.BackgroundProbeDisabled {
				t.Fatal("secret did not inherit candidate switch")
			}
			data, err := json.Marshal(account)
			if err != nil || strings.Contains(string(data), "BackgroundProbeDisabled") || strings.Contains(string(data), "backgroundProbeDisabled") {
				t.Fatalf("internal switch leaked: %s, %v", data, err)
			}
		}
	}
	if !found {
		t.Fatal("direct account missing")
	}
	exec(`UPDATE accounts SET background_probe_enabled = 0 WHERE id = 'probe_instance'`)
	exec(`UPDATE accounts SET background_probe_enabled = 1 WHERE id = 'probe_source'`)
	if read()["probe_instance"] {
		t.Fatal("instance must follow enabled source")
	}
}

func TestChainCandidateBackgroundProbeSecret(t *testing.T) {
	encrypted, err := accounts.EncryptJSON("chain-test-secret", map[string]any{"api_key": "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	selector := &chainAccountsSelector{secret: "chain-test-secret"}
	for _, disabled := range []bool{false, true} {
		row := w1nSecretRow("account", "api_key", "gpt", encrypted)
		row.BackgroundProbeDisabled = disabled
		secret, err := selector.openAIAccountSecretFromRow(context.Background(), row, w1nOwnerGroupAccess(), &chainAccountAccess{accountAccessType: chainAccountAccessOwner}, chainSecretOptions{})
		if err != nil || secret == nil {
			t.Fatalf("secret=%v err=%v", secret, err)
		}
		if secret.BackgroundProbeDisabled != disabled {
			t.Fatalf("got %v want %v", secret.BackgroundProbeDisabled, disabled)
		}
		data, err := json.Marshal(secret)
		if err != nil || strings.Contains(string(data), "BackgroundProbeDisabled") || strings.Contains(string(data), "backgroundProbeDisabled") {
			t.Fatalf("internal switch leaked: %s, %v", data, err)
		}
	}
}
