package statreads

// w11g 覆盖补充（第二批）：selfOnly handler 分支、分页/候选钳制、
// usage-records 日期窗口、PG 方言分支与错误臂。

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func requestCtx(t *testing.T) context.Context {
	t.Helper()
	return context.Background()
}

func TestW11GAccountUsageSelfOnlyAndClampArms(t *testing.T) {
	fixture := newWdFixture(t)
	// my-stats 面：selfOnly 分支 + includeSummary 拒绝。
	recorder := invoke(t, fixture.deps.accountUsageHandler(true), http.MethodGet, "/account-usage?includeSummary=1", userAuth())
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("includeSummary = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.accountUsageHandler(true), http.MethodGet, "/account-usage", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self usage = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// options：keyword 超长 400、limit 越界 400、selectedIds 截断、selfOnly。
	recorder = invoke(t, fixture.deps.accountUsageOptionsHandler(false), http.MethodGet, "/options?keyword="+repeat("k", 201), adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("long keyword = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.accountUsageOptionsHandler(false), http.MethodGet, "/options?limit=0", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("limit=0 = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.accountUsageOptionsHandler(false), http.MethodGet, "/options?limit=51", adminAuth(""))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("limit=51 = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.accountUsageOptionsHandler(true), http.MethodGet, "/options?selectedIds="+repeat("a,", 30)+"last", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self options = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// summary/trend selfOnly 与 trend 账户截断。
	recorder = invoke(t, fixture.deps.accountUsageSummaryHandler(true), http.MethodGet, "/summary", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self summary = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.accountUsageTrendHandler(true), http.MethodGet, "/trend?accountIds="+repeat("a,", 12)+"last", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self trend = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// page 越界钳制：大 page 被拉回窗口上限。
	recorder = invoke(t, fixture.deps.accountUsageHandler(false), http.MethodGet, "/account-usage?page=99999&pageSize=10", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("big page = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func repeat(text string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += text
	}
	return out
}

func TestW11GAccountUsageErrorArms(t *testing.T) {
	fixture := newWdFixture(t)
	// keyword 检索失败：drop accounts 表（instr 检索底表）。
	if _, err := fixture.db.Exec(`DROP TABLE juhe_business.accounts`); err != nil {
		t.Fatal(err)
	}
	recorder := invoke(t, fixture.deps.accountUsageHandler(false), http.MethodGet, "/account-usage?keyword=w11g", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("keyword search error = %d", recorder.Code)
	}
	// 元数据水合失败：先 seed 聚合行使 scope_ids 非空，再 drop accounts。
	fixture = newWdFixture(t)
	fixture.exec(t, `INSERT INTO juhe_stats.usage_stats_daily (system_account_id, scope_type, scope_id, stat_date, request_count, total_cost_usd)
		VALUES ('global', 'account', 'w11g-acct-1', '2026-09-04', 5, 0.5)`)
	if _, err := fixture.db.Exec(`DROP TABLE juhe_business.accounts`); err != nil {
		t.Fatal(err)
	}
	recorder = invoke(t, fixture.deps.accountUsageHandler(false), http.MethodGet, "/account-usage", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("metadata error = %d", recorder.Code)
	}
	// summary 与 trend 读链失败：summary 读前缀视图、trend 读日桶；先删视图
	// 解除依赖，再删日桶表。
	fixture = newWdFixture(t)
	if _, err := fixture.db.Exec(`DROP VIEW juhe_stats.usage_scope_daily_prefix`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.Exec(`DROP TABLE juhe_stats.usage_stats_daily`); err != nil {
		t.Fatal(err)
	}
	recorder = invoke(t, fixture.deps.accountUsageSummaryHandler(false), http.MethodGet, "/summary", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("summary error = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.accountUsageTrendHandler(false), http.MethodGet, "/trend?accountIds=w11g-acct-1", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("trend error = %d", recorder.Code)
	}
	// timezone 读取失败：drop settings。
	fixture = newWdFixture(t)
	if _, err := fixture.db.Exec(`DROP TABLE juhe_business.system_settings`); err != nil {
		t.Fatal(err)
	}
	recorder = invoke(t, fixture.deps.accountUsageSummaryHandler(false), http.MethodGet, "/summary", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("timezone error = %d", recorder.Code)
	}
}

func TestW11GAiHealthSelfOnlyAndErrorArms(t *testing.T) {
	fixture := newWdFixture(t)
	recorder := invoke(t, fixture.deps.aiHealthListHandler(true), http.MethodGet, "/ai-health", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self list = %d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = invoke(t, fixture.deps.aiHealthHourDetailHandler(true), http.MethodGet, "/ai-health/hour-detail?accountId=w11g-a&statHour=2026-09-04T08", userAuth())
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("self detail = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// 读链错误：seed 账户让页项非空后 drop health 表。
	fixture.exec(t, `INSERT INTO juhe_business.accounts (id, name, system_account_id, connection_driver_code, account_type, status) VALUES ('w11g-acct-1', 'w11g 账户', 'sys-admin-1', 'openai', 'api_key', 'active')`)
	if _, err := fixture.db.Exec(`DROP TABLE juhe_stats.account_health_hourly`); err != nil {
		t.Fatal(err)
	}
	recorder = invoke(t, fixture.deps.aiHealthListHandler(false), http.MethodGet, "/ai-health", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("list error = %d", recorder.Code)
	}
	recorder = invoke(t, fixture.deps.aiHealthHourDetailHandler(false), http.MethodGet, "/ai-health/hour-detail?accountId=w11g-acct-1&statHour=2026-09-04T08", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("detail error = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestW11GAiPerformanceArms(t *testing.T) {
	fixture := newWdFixture(t)
	// selfOnly 分支。
	recorder := invoke(t, fixture.deps.aiPerformanceBaseHandler(true), http.MethodGet, "/ai-performance", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self base = %d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = invoke(t, fixture.deps.aiPerformanceSeriesHandler(true), http.MethodGet, "/ai-performance/series?accountIds=w11g-a&accountIds=w11g-b", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("self series = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// accounts 选项：limit 钳制 + keyword 空结果。
	recorder = invoke(t, fixture.deps.aiPerformanceAccountsHandler(false), http.MethodGet, "/ai-performance/accounts?limit=1", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("accounts limit = %d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = invoke(t, fixture.deps.aiPerformanceAccountsHandler(true), http.MethodGet, "/ai-performance/accounts?keyword=w11g-none", userAuth())
	if recorder.Code != http.StatusOK {
		t.Fatalf("accounts keyword = %d body=%s", recorder.Code, recorder.Body.String())
	}
	// 读链错误：drop 汇总表。
	fixture = newWdFixture(t)
	if _, err := fixture.db.Exec(`DROP TABLE juhe_stats.ai_performance_summary_windows`); err != nil {
		t.Fatal(err)
	}
	recorder = invoke(t, fixture.deps.aiPerformanceBaseHandler(false), http.MethodGet, "/ai-performance", adminAuth(""))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("base error = %d", recorder.Code)
	}
	// series 日期默认回填（startDate 取 endDate）。
	fixture = newWdFixture(t)
	recorder = invoke(t, fixture.deps.aiPerformanceSeriesHandler(false), http.MethodGet, "/ai-performance/series?endDate=2026-09-02&accountIds=w11g-a&accountIds=w11g-b", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("series end-only = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestW11GUsageRecordDateRangeArms(t *testing.T) {
	fixture := newFixture(t)
	// 非法日期：显式参数错误（handler 回 400），不再静默丢弃时间过滤或回填对边。
	request := func(target string) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		return req
	}
	values := request("/usage-records?startDate=bad&endDate=bad").URL.Query()
	_, _, err := fixture.deps.usageRecordDateRange(request("/x").Context(), values)
	if err == nil {
		t.Fatalf("invalid dates must be a bad request, got no error")
	}
	var badRequest *statReadsBadRequest
	if !errors.As(err, &badRequest) || badRequest.message != "开始日期格式应为 YYYY-MM-DD" {
		t.Fatalf("invalid dates bad request mismatch: %v", err)
	}
	// 单边非法：也不再回填对边。
	values = request("/usage-records?startDate=bad&endDate=2026-09-02").URL.Query()
	if _, _, err = fixture.deps.usageRecordDateRange(request("/x").Context(), values); err == nil {
		t.Fatalf("one-sided invalid start must be a bad request")
	}
	values = request("/usage-records?startDate=2026-09-01&endDate=bad").URL.Query()
	if _, _, err = fixture.deps.usageRecordDateRange(request("/x").Context(), values); !errors.As(err, &badRequest) || badRequest.message != "结束日期格式应为 YYYY-MM-DD" {
		t.Fatalf("one-sided invalid end mismatch: %v", err)
	}
	// 起止交换。
	values = request("/usage-records?startDate=2026-09-04&endDate=2026-09-01").URL.Query()
	start, end, err := fixture.deps.usageRecordDateRange(request("/x").Context(), values)
	if err != nil || start > end {
		t.Fatalf("swapped = %s/%s err=%v", start, end, err)
	}
}

func TestW11GUsageRecordPGDialectArm(t *testing.T) {
	// PG 夹具上的 PG 方言行读臂：usageRecordRowsPG 真实执行
	// juhe_usage.usage_records 空母表查询（原 SQLite 夹具上断言 500 的前提
	// 「非 PG 存储不承载限定表」已随 PG 迁移消失，按 PG 对应行为重钉为 200）。
	fixture := newWdFixture(t)
	recorder := invoke(t, fixture.deps.usageRecordsListHandler(false), http.MethodGet, "/usage-records", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("pg dialect rows = %d body=%s", recorder.Code, recorder.Body.String())
	}
}
