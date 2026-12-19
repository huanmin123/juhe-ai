package accounts

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func newContractFamily(t *testing.T) (*testEnv, AccessScope, *BatchCreateResult) {
	t.Helper()
	env := newTestEnv(t)
	owner := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, owner)
	scope := AccessScope{ViewerID: owner, IsAdmin: true}
	keys := []string{"sk-contract-one", "sk-contract-two"}
	base := familyCreateTestInput(owner, "sample-family", keys)
	input := base.Members[0]
	input.Name, input.BaseURL, input.GroupID = base.Name, base.BaseURL, &base.GroupID
	created, err := env.store.CreateBatchFamily(context.Background(), input, keys, scope)
	if err != nil || created.Family == nil {
		t.Fatalf("create family: %v", err)
	}
	return env, scope, created
}

func TestFamilyContractWritePG(t *testing.T) {
	env, scope, family := newContractFamily(t)
	ctx := context.Background()
	child := family.Accounts[0]
	snapshot := func() string {
		return env.queryCell(t, `SELECT json_build_array(a.config_revision, a.credentials_encrypted,
			a.credential_fingerprint, c.base_url, f.config_revision)::text
			FROM juhe_business.accounts a JOIN juhe_business.account_connections c ON c.account_id = a.id
			JOIN juhe_business.account_families f ON f.id = a.family_id WHERE a.id = ?`, child.ID)
	}
	before := snapshot()
	for _, patch := range []bool{false, true} {
		for _, credentials := range []Credentials{
			{"base_url": nil}, {"base_url": "https://other.example", "api_key": "sk-new"},
			{"api_key": "sk-contract-two"},
		} {
			_, err := env.store.Patch(ctx, child.ID, PatchInput{ExpectedConfigRevision: child.ConfigRevision,
				Credentials: credentials, CredentialsPresent: true, CredentialsPatch: patch}, scope)
			want := "同一族内 API Key 不能重复"
			if _, present := credentials["base_url"]; present {
				want = "父账户统一维护"
			}
			if err == nil || !strings.Contains(err.Error(), want) || snapshot() != before {
				t.Fatalf("expected atomic rejection (%s): %v", want, err)
			}
		}
	}
	for _, add := range []bool{false, true} {
		key := "sk-concurrent-replacement"
		if add {
			key = "sk-concurrent-add"
		}
		start := make(chan struct{})
		errs := make(chan error, 2)
		for i, member := range family.Accounts {
			basic, err := env.store.FindEditBasicDetail(ctx, member.ID, scope)
			if err != nil || basic == nil {
				t.Fatalf("read: %v", err)
			}
			go func() {
				<-start
				if add && i == 1 {
					_, _, err := env.store.AddFamilyMember(ctx, scope, family.Family.ID, FamilyMemberAddInput{APIKey: key})
					errs <- err
					return
				}
				_, err := env.store.Patch(ctx, member.ID, PatchInput{ExpectedConfigRevision: basic.ConfigRevision,
					CredentialsPresent: true, CredentialsPatch: true, Credentials: Credentials{"api_key": key}}, scope)
				errs <- err
			}()
		}
		close(start)
		first, second := <-errs, <-errs
		if first == nil {
			first, second = second, first
		}
		if first == nil || !strings.Contains(first.Error(), "同一族内 API Key 不能重复") || second != nil {
			t.Fatalf("expected one success and one duplicate (add=%t): %v %v", add, first, second)
		}
		if n := env.count(t, `SELECT COUNT(*) FROM juhe_business.accounts
			WHERE family_id = ? AND deleted_at IS NULL AND credential_fingerprint = ?`, family.Family.ID, accountCredentialFingerprint(key)); n != 1 {
			t.Fatalf("duplicate count: %d", n)
		}
	}
}

func TestFamilyContractExportBatchPG(t *testing.T) {
	env, scope, family := newContractFamily(t)
	ctx := context.Background()
	env.seedExportableAccount(t, "sample-plain", scope.ViewerID, "sample-plain", "active")
	child := family.Accounts[0]
	page, err := env.store.ListPage(ctx, scope, ListOptions{FlatFamilyView: true, IDs: []string{child.ID}})
	if err != nil || len(page.Items) != 1 || page.Items[0].FamilyID == nil || *page.Items[0].FamilyID != family.Family.ID {
		t.Fatalf("missing child family ID: %v", err)
	}
	for _, tc := range []struct {
		route, keyword                   string
		code, matched, exported, skipped int
	}{
		{"my-accounts", "sample-family", 400, 0, 0, 0},
		{"my-accounts", "sample-", 200, 3, 1, 2},
		{"accounts", "sample-", 200, 2, 3, 0},
	} {
		status, body := env.do(t, http.MethodPost, "/__aisys__/api/"+tc.route+"/export", `{"filters":{"keyword":"`+tc.keyword+`"}}`)
		if status != tc.code {
			t.Fatalf("%s export: %d %v", tc.route, status, body["message"])
		}
		raw, err := json.Marshal(body)
		if err != nil || (tc.route == "my-accounts" && strings.Contains(string(raw), "sk-contract-")) {
			t.Fatal("child key exposed in flat export")
		}
		if status == http.StatusBadRequest {
			if !strings.Contains(body["message"].(string), "子账户请通过父账户导出") {
				t.Fatal("child-only export must report skipped children")
			}
			continue
		}
		data := dataMap(t, body)
		summary := data["summary"].(map[string]any)
		if summary["matchedAccounts"] != float64(tc.matched) || summary["accounts"] != float64(tc.exported) ||
			summary["skippedAccounts"] != float64(tc.skipped) {
			t.Fatalf("unexpected %s summary: %v", tc.route, summary)
		}
		if _, ok := data["document"].(map[string]any)["families"]; ok != (tc.route == "accounts") {
			t.Fatal("wrong export shape")
		}
	}
	snapshot := func() string {
		return env.queryCell(t, `SELECT json_agg(json_build_array(id,config_revision,priority,account_expires_at) ORDER BY id)::text
			FROM juhe_business.accounts WHERE family_id = ? OR id = ?`, family.Family.ID, "sample-plain")
	}
	before := snapshot()
	for _, targets := range [][]BatchUpdateTarget{
		{{AccountID: child.ID, ConfigRevision: child.ConfigRevision}, {AccountID: family.Accounts[1].ID, ConfigRevision: family.Accounts[1].ConfigRevision}},
		{{AccountID: "sample-plain", ConfigRevision: 1}, {AccountID: child.ID, ConfigRevision: child.ConfigRevision}},
	} {
		for field, value := range map[string]any{"accountExpiresAt": "2099-01-01T00:00:00.000Z", "priority": 9} {
			_, err := env.store.BatchUpdate(ctx, BatchUpdateInput{Targets: targets, Updates: map[string]BatchUpdateField{
				field: {Enabled: true, Value: value},
			}}, scope)
			if err == nil || !strings.Contains(err.Error(), "子账户不支持批量编辑") || snapshot() != before {
				t.Fatalf("%s batch must reject all targets: %v", field, err)
			}
		}
	}
}

func TestFamilyContractListPG(t *testing.T) {
	env, scope, family := newContractFamily(t)
	ctx := context.Background()
	id := family.Family.ID
	check := func(status, schedulable string, want bool) {
		t.Helper()
		page, err := env.store.ListPage(ctx, scope, ListOptions{IDs: []string{id}, Status: status, Schedulable: schedulable})
		if err != nil || (len(page.Items) == 1) != want {
			t.Fatalf("status=%s schedulable=%s want=%t: %v", status, schedulable, want, err)
		}
	}
	env.exec(t, `UPDATE accounts SET availability_schedule_gate=0, schedulable=1, status='active' WHERE family_id=?`, id)
	check("active", "enabled", true)
	check("", "disabled", false)
	env.exec(t, `UPDATE accounts SET schedulable=0 WHERE family_id=?`, id)
	check("active", "enabled", false)
	env.exec(t, `UPDATE accounts SET schedulable=1, cooldown_until='2099-01-01T00:00:00.000Z' WHERE family_id=?`, id)
	check("active", "enabled", false)
	check("temporary_unavailable", "cooling", true)
	// 只按最优档筛选。待检查与冷却同在时取冷却，正常与冷却同在时取正常。
	env.exec(t, `UPDATE accounts SET status='pending_test', cooldown_until=NULL WHERE id=?`, family.Accounts[0].ID)
	check("temporary_unavailable", "cooling", true)
	check("", "disabled", false)
	env.exec(t, `UPDATE accounts SET status='active', availability_schedule_gate=1 WHERE id=?`, family.Accounts[0].ID)
	check("active", "enabled", true)
	check("", "cooling", false)
	env.exec(t, `UPDATE accounts SET status='quality_isolated', cooldown_until=NULL, availability_schedule_gate=1 WHERE family_id=?`, id)
	check("temporary_unavailable", "disabled", true)
	check("quality_isolated", "disabled", true)
	check("", "cooling", false)
	check("", "enabled", false)
	env.exec(t, `UPDATE accounts SET status='rate_limited' WHERE id=?`, family.Accounts[0].ID)
	check("temporary_unavailable", "cooling", true)
	check("rate_limited", "cooling", true)
	check("", "disabled", false)
	env.exec(t, `UPDATE accounts SET account_expires_at='2000-01-01T00:00:00.000Z' WHERE family_id=?`, id)
	check("disabled", "disabled", true)
	check("", "enabled", false)
	env.seedExportableAccount(t, "sample-plain", scope.ViewerID, "sample-plain", "active")
	env.exec(t, `UPDATE accounts SET priority=0, account_expires_at='2099-01-01T00:00:00.000Z', last_used_at='2025-01-01T00:00:00.000Z' WHERE id='sample-plain'`)
	env.exec(t, `UPDATE account_families SET family_tier=0 WHERE id=?`, id)
	env.exec(t, `UPDATE accounts SET status='active', schedulable=1, account_expires_at=NULL WHERE family_id=?`, id)
	checkPages := func(sorts []ListSort, want []string) {
		t.Helper()
		for i, expected := range want {
			page, err := env.store.ListPage(ctx, scope, ListOptions{IDs: want, Page: i + 1, PageSize: 1, Sorts: sorts})
			if err != nil || len(page.Items) != 1 || page.Items[0].ID != expected || page.HasMore != (i == 0) {
				t.Fatalf("%v page %d: expected %s: %v", sorts, i+1, expected, err)
			}
		}
	}
	for _, field := range []string{"accountExpiresAt", "lastUsedAt"} {
		for _, order := range []string{"asc", "desc"} {
			want := []string{"sample-plain", id}
			if field == "accountExpiresAt" && order == "desc" {
				want[0], want[1] = want[1], want[0]
			}
			checkPages([]ListSort{{Field: field, Order: order}, {Field: "name", Order: "asc"}}, want)
		}
	}
	sorts := []ListSort{{Field: "status", Order: "asc"}, {Field: "accountExpiresAt", Order: "asc"}}
	// 独立账户的原始状态均为 active。到期时按停用排在父行后，冷却已结束
	// 时与父行同档，按第二排序键排在无到期时间的父行前。
	env.exec(t, `UPDATE accounts SET schedulable=1, account_expires_at='2000-01-01T00:00:00.000Z' WHERE id='sample-plain'`)
	checkPages(sorts, []string{id, "sample-plain"})
	env.exec(t, `UPDATE accounts SET account_expires_at='2099-01-01T00:00:00.000Z', cooldown_until='2000-01-01T00:00:00.000Z' WHERE id='sample-plain'`)
	checkPages(sorts, []string{"sample-plain", id})
}
