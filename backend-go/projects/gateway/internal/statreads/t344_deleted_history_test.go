package statreads

import (
	"database/sql/driver"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestT344DeletedAccountHistoryAndScope(t *testing.T) {
	f := newWdFixture(t)
	f.exec(t,
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,connection_driver_code,account_type,status,deleted_at,protocol_face,capability_domain) VALUES ('gone','Secret Old Name','owner','deepseek','api_key','disabled','2026-09-04','messages','chat'), ('other','Other Secret','other','deepseek','api_key','disabled','2026-09-04','messages','chat'), ('hour-only','Hours Secret','owner','deepseek','api_key','disabled','2026-09-04','messages','chat'), ('out-of-range','Old Hours','owner','deepseek','api_key','disabled','2026-09-04','messages','chat'), ('live','Live Account','sys-user-1','openai','api_key','active',NULL,'chat_completions','chat')`,
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id,scope_type,scope_id,stat_date,request_count,input_tokens,cache_read_tokens,cache_write_tokens) VALUES ('sys-user-1','caller_account','gone','2026-09-04',4,200,100,700), ('sys-user-1','caller_account','live','2026-09-04',2,200,100,700), ('other','caller_account','other','2026-09-04',8,200,100,700)`,
		`INSERT INTO juhe_stats.usage_rank_snapshots (system_account_id,scope_type,window_key,metric,snapshot_at,rank,scope_id,metric_value) VALUES ('sys-user-1','caller_account','last7d','request_count','2026-09-04T00:00:00.000Z',1,'gone',4), ('sys-user-1','caller_account','last7d','request_count','2026-09-04T00:00:00.000Z',2,'live',2)`,
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id,scope_type,scope_id,stat_hour,request_count) VALUES ('sys-user-1','caller_account','gone','2026-09-04T10',4), ('sys-user-1','caller_account','live','2026-09-04T10',2), ('sys-user-1','caller_account','hour-only','2026-09-04T10',7), ('sys-user-1','caller_account','out-of-range','2026-09-03T10',9), ('other','caller_account','other','2026-09-04T10',9)`,
	)
	base := "/?startDate=2026-09-04&endDate=2026-09-04"
	assertNames := func(items []any, expected map[string]string) {
		t.Helper()
		if len(items) != len(expected) {
			t.Fatalf("unexpected rows: %#v", items)
		}
		for _, item := range items {
			row := item.(map[string]any)
			id := row["id"].(string)
			if name, ok := expected[id]; !ok || row["name"] != name {
				t.Fatalf("unexpected row: %#v", row)
			}
		}
	}
	wanted := map[string]string{"gone": "账户已删除", "live": "Live Account"}
	list := wdData(t, wdGet(t, f.deps.accountUsageHandler(true), base+"&domain=chat", userAuth()))
	rows := wdJSONArray(t, list["rows"], "rows")
	assertNames(rows, wanted)
	for _, item := range rows {
		row := item.(map[string]any)
		if row["id"] == "gone" && row["cacheReadRate"] != 0.1 {
			t.Fatalf("deleted messages cache rate: %#v", row)
		}
	}
	trend := wdData(t, wdGet(t, f.deps.accountUsageTrendHandler(true), base+"&accountIds=gone,live,other", userAuth()))
	assertNames(wdJSONArray(t, trend["rows"], "rows"), wanted)
	oldSearch := wdData(t, wdGet(t, f.deps.accountUsageHandler(true), base+"&keyword="+url.QueryEscape("Secret Old Name"), userAuth()))
	assertNames(wdJSONArray(t, oldSearch["rows"], "rows"), map[string]string{})
	deletedSearch := wdData(t, wdGet(t, f.deps.accountUsageHandler(true), base+"&keyword="+url.QueryEscape("账户已删除"), userAuth()))
	assertNames(wdJSONArray(t, deletedSearch["rows"], "rows"), map[string]string{"gone": "账户已删除"})
	assertNames(wdDataArray(t, wdGet(t, f.deps.accountUsageOptionsHandler(true), "/?selectedIds=gone,live", userAuth())), map[string]string{"live": "Live Account"})
	perf := wdData(t, wdGet(t, f.deps.aiPerformanceBaseHandler(true), base+"&domain=chat", userAuth()))
	assertNames(wdJSONArray(t, perf["accounts"], "accounts"), wanted)
	series := wdData(t, wdGet(t, f.deps.aiPerformanceSeriesHandler(true), base+"&accountIds=gone&accountIds=live&accountIds=other&accountIds=hour-only&accountIds=out-of-range", userAuth()))
	assertNames(wdJSONArray(t, series["accounts"], "accounts"), map[string]string{"gone": "账户已删除", "live": "Live Account", "hour-only": "账户已删除"})
	assertNames(wdDataArray(t, wdGet(t, f.deps.aiPerformanceAccountsHandler(true), "/?accountIds=gone&accountIds=live", userAuth())), map[string]string{"live": "Live Account"})
	items, err := f.deps.hydrateUsageRecordItems(httptest.NewRequest(http.MethodGet, "/", nil), AccessScope{ViewerID: "sys-user-1"}, []Row{{"id": "r1", "account_id": "gone"}, {"id": "r2", "account_id": "live"}})
	if err != nil {
		t.Fatal(err)
	}
	if items[0].AccountName == nil || *items[0].AccountName != "账户已删除" || items[1].AccountName == nil || *items[1].AccountName != "Live Account" {
		t.Fatalf("usage record names: %#v", items)
	}
	ids, err := f.deps.usageRecordKeywordAccountIds(httptest.NewRequest(http.MethodGet, "/", nil), AccessScope{IsAdmin: true}, "Secret Old Name")
	if err != nil || len(ids) != 0 {
		t.Fatalf("old name must not match: %#v %v", ids, err)
	}

}

func TestT344PerformanceHistoryScopesEvidence(t *testing.T) {
	rec := &pgCapture{}
	deps := newPGCaptureDeps(rec)
	deps.Stats = deps.Business
	rec.script("FROM juhe_stats.usage_stats_hourly", []string{"scope_id", "stat_hour", "request_count"}, [][]driver.Value{{"gone", "2026-09-04T10", int64(7)}})
	rec.script("FROM juhe_business.accounts accounts", []string{"id", "name", "provider_code", "access_type"}, [][]driver.Value{{"gone", "账户已删除", "deepseek", "authorized"}})
	payload, err := deps.aiPerformanceSeries(pgCaptureRequest(), perfScopeState{SystemAccountID: "caller", ScopeType: "caller_account"}, Range{StartDate: "2026-09-04", EndDate: "2026-09-04"}, []string{"gone", "foreign"})
	if err != nil {
		t.Fatal(err)
	}
	result := payload.(aiPerformanceSeriesPayload)
	if len(result.Accounts) != 1 || result.Accounts[0].ID != "gone" || result.Accounts[0].Name != "账户已删除" || result.HourlySeries[0].Points[10].RequestCount != 7 {
		t.Fatalf("history: %#v", result)
	}
	queries := rec.all()
	if len(queries) != 2 {
		t.Fatalf("queries: %#v", queries)
	}
	if !strings.Contains(queries[0].query, "system_account_id = $1") || !strings.Contains(queries[0].query, "scope_type = $2") || fmt.Sprint(queries[0].args) != "[caller caller_account gone foreign 2026-09-04T00 2026-09-04T23]" {
		t.Fatalf("hour scope: %#v", queries[0])
	}
	if !strings.Contains(queries[1].query, "accounts.deleted_at IS NOT NULL AND accounts.id IN ($4)") || !strings.Contains(queries[1].query, "CASE WHEN accounts.deleted_at IS NOT NULL THEN '账户已删除'") {
		t.Fatalf("deleted hydration: %s", queries[1].query)
	}
	if fmt.Sprint(queries[1].args) != "[caller gone foreign gone caller caller 2026-09-04T12:00:00.000Z]" {
		t.Fatalf("hydration arguments: %#v", queries[1].args)
	}
}

func TestT344DeletedKeywordUsesBoundedSubqueries(t *testing.T) {
	rec := &pgCapture{}
	deps := newPGCaptureDeps(rec)
	r := pgCaptureRequest()
	input := accountUsagePageInput{Access: AccessScope{ViewerID: "caller"}, Keyword: "账户", Domain: "chat"}
	query, args, err := deps.accountUsageFilter(r, input, "caller_account")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query, "deleted_account.id = usage_window.scope_id AND deleted_account.deleted_at IS NOT NULL") || !strings.Contains(query, "accounts.id = usage_window.scope_id AND accounts.capability_domain = ?") || len(args) != 6 {
		t.Fatalf("account usage filter: %s %#v", query, args)
	}
	filters, err := deps.usageRecordFilters(r, input.Access, usageRecordListOptions{AccountKeyword: "账户", StartAt: "2026-09-04T00:00:00.000Z", EndAt: "2026-09-05T00:00:00.000Z"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filters.clause, "deleted_account.id = ur.account_id AND deleted_account.deleted_at IS NOT NULL") || !strings.Contains(filters.clause, "ur.system_account_id = ?") || !strings.Contains(filters.clause, "ur.created_at >= ?") || !strings.Contains(filters.clause, "ur.created_at < ?") || len(filters.params) != 3 {
		t.Fatalf("record filter: %#v", filters)
	}
	for _, q := range rec.all() {
		if strings.Contains(q.query, "CASE WHEN accounts.deleted_at") {
			t.Fatalf("active-name search loses its index: %s", q.query)
		}
	}
}

func TestT344DeletedRecordKeywordPreservesScopeAndPagination(t *testing.T) {
	f := newWdFixture(t)
	f.exec(t,
		`CREATE TABLE juhe_usage.usage_records_t344 PARTITION OF juhe_usage.usage_records FOR VALUES FROM ('2026-09-04') TO ('2026-09-05')`,
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,account_type,status,deleted_at,capability_domain) SELECT 'gone-'||n, 'Private Old '||n, 'other-owner', 'api_key', 'disabled', '2026-09-04', 'chat' FROM generate_series(1,205) n`,
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,account_type,status,capability_domain) VALUES ('live','Live Account','sys-user-1','api_key','active','chat')`,
		`INSERT INTO juhe_usage.usage_records (id,system_account_id,trace_id,account_id,created_at) SELECT 'record-'||n, 'sys-user-1', 'trace-'||n, 'gone-'||n, '2026-09-04T10:00:00.000Z' FROM generate_series(1,205) n`,
		`INSERT INTO juhe_usage.usage_records (id,system_account_id,trace_id,account_id,created_at) VALUES ('foreign','other','foreign','gone-1','2026-09-04T10:00:00.000Z'), ('live','sys-user-1','live','live','2026-09-04T10:00:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id,scope_type,scope_id,stat_date,request_count) VALUES ('sys-user-1','caller_account','gone-1','2026-09-04',3), ('other','caller_account','gone-2','2026-09-04',4), ('sys-user-1','caller_account','live','2026-09-04',2)`,
	)
	base := "/?startDate=2026-09-04&endDate=2026-09-04&accountKeyword=" + url.QueryEscape("账户已删除")
	first := wdData(t, wdGet(t, f.deps.usageRecordsListHandler(true), base+"&pageSize=200", userAuth()))
	items := wdJSONArray(t, first["items"], "items")
	if len(items) != 200 || first["hasMore"] != true {
		t.Fatalf("first page: %#v", first)
	}
	for _, item := range items {
		row := item.(map[string]any)
		if row["accountName"] != "账户已删除" || row["id"] == "foreign" {
			t.Fatalf("record: %#v", row)
		}
	}
	second := wdData(t, wdGet(t, f.deps.usageRecordsListHandler(true), base+"&pageSize=200&page=2", userAuth()))
	if len(wdJSONArray(t, second["items"], "items")) != 5 || second["hasMore"] != false {
		t.Fatalf("second page: %#v", second)
	}
	old := wdData(t, wdGet(t, f.deps.usageRecordsListHandler(true), "/?accountKeyword="+url.QueryEscape("Private Old"), userAuth()))
	if len(wdJSONArray(t, old["items"], "items")) != 0 {
		t.Fatalf("old name matched: %#v", old)
	}
	live := wdData(t, wdGet(t, f.deps.usageRecordsListHandler(true), "/?accountKeyword=Live", userAuth()))
	if rows := wdJSONArray(t, live["items"], "items"); len(rows) != 1 || rows[0].(map[string]any)["accountName"] != "Live Account" {
		t.Fatalf("active account: %#v", rows)
	}
	list := wdData(t, wdGet(t, f.deps.accountUsageHandler(true), "/?startDate=2026-09-04&endDate=2026-09-04&domain=chat&keyword="+url.QueryEscape("账户"), userAuth()))
	if rows := wdJSONArray(t, list["rows"], "rows"); len(rows) != 1 || rows[0].(map[string]any)["id"] != "gone-1" {
		t.Fatalf("scoped deleted account usage: %#v", rows)
	}
}

func TestT344SelectedDomainDeletedScopeBeforeLimit(t *testing.T) {
	f := newWdFixture(t)
	f.exec(t,
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,account_type,status,capability_domain) SELECT 'live-'||n, 'Live '||n, 'sys-user-1', 'api_key', 'active', 'chat' FROM generate_series(1,49) n`,
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,account_type,status,capability_domain,deleted_at) VALUES ('foreign-deleted','Foreign Secret','foreign','api_key','disabled','chat','2026-09-04'), ('my-deleted','Mine Secret','sys-user-1','api_key','disabled','chat','2026-09-04'), ('wrong-domain','Wrong Secret','foreign','api_key','disabled','video','2026-09-04')`,
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id,scope_type,scope_id,stat_date,request_count) SELECT 'sys-user-1','caller_account','live-'||n,'2026-09-04',1 FROM generate_series(1,49) n`,
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id,scope_type,scope_id,stat_date,request_count) VALUES ('sys-user-1','caller_account','my-deleted','2026-09-04',1), ('foreign','caller_account','foreign-deleted','2026-09-04',1)`,
	)
	ids := make([]string, 0, 51)
	for n := 1; n <= 49; n++ {
		ids = append(ids, fmt.Sprintf("live-%d", n))
	}
	for _, extra := range []string{"foreign-deleted", "does-not-exist", "wrong-domain"} {
		selected := append(append([]string{}, ids...), extra, "my-deleted")
		target := "/?startDate=2026-09-04&endDate=2026-09-04&domain=chat&keyword=no-match&accountIds=" + url.QueryEscape(strings.Join(selected, ","))
		data := wdData(t, wdGet(t, f.deps.accountUsageHandler(true), target, userAuth()))
		rows := wdJSONArray(t, data["rows"], "rows")
		if len(rows) != 50 {
			t.Fatalf("%s: expected 50 rows, got %d: %#v", extra, len(rows), rows)
		}
		found := false
		for _, item := range rows {
			row := item.(map[string]any)
			if row["id"] == "my-deleted" && row["name"] == "账户已删除" {
				found = true
			}
			if row["id"] == extra {
				t.Fatalf("%s leaked: %#v", extra, row)
			}
		}
		if !found {
			t.Fatalf("%s displaced scoped historical row: %#v", extra, rows)
		}
	}
}
