// AI 健康读面剩余契约：小时桶的 DST 语义（hourBucketsUntilNow 共用 timekeys
// 实现）与列表表头的 accounts 业务投影来源（J1 读时补洞已于 2026-12-03 退役，
// 条带唯一读源）。
package statreads

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHourBucketsUntilNowCollapsesFallBackHour(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("加载时区失败: %v", err)
	}
	// 2026-11-01T08:30Z is 03:30 EST; the five absolute hours back cross the
	// repeated 01:00 local hour and must collapse to one display bucket.
	now := time.Date(2026, 11, 1, 8, 30, 0, 0, time.UTC)
	buckets := hourBucketsUntilNow(5, now, location)
	want := []string{"2026-11-01T00", "2026-11-01T01", "2026-11-01T02", "2026-11-01T03"}
	if len(buckets) != len(want) {
		t.Fatalf("fall-back buckets = %#v, want %#v", buckets, want)
	}
	for index := range want {
		if buckets[index] != want[index] {
			t.Fatalf("fall-back bucket %d = %q, want %q", index, buckets[index], want[index])
		}
	}
}

func TestHourBucketsUntilNowKeepsTransitionHours(t *testing.T) {
	chatham, err := time.LoadLocation("Pacific/Chatham")
	if err != nil {
		t.Skipf("加载时区失败: %v", err)
	}
	// 24 absolute hours ending 02:55 local on the fall-back day must still
	// include the first (partial) segment of local hour 03.
	chathamBuckets := hourBucketsUntilNow(24, time.Date(2026, 4, 4, 14, 10, 0, 0, time.UTC), chatham)
	seen := make(map[string]bool, len(chathamBuckets))
	for _, bucket := range chathamBuckets {
		if seen[bucket] {
			t.Fatalf("duplicate bucket %q in %#v", bucket, chathamBuckets)
		}
		seen[bucket] = true
	}
	if !seen["2026-04-05T03"] {
		t.Fatalf("chatham transition hour missing: %#v", chathamBuckets)
	}
	if last := chathamBuckets[len(chathamBuckets)-1]; last != "2026-04-05T02" {
		t.Fatalf("chatham current hour = %q, want 2026-04-05T02", last)
	}

	troll, err := time.LoadLocation("Antarctica/Troll")
	if err != nil {
		t.Skipf("加载时区失败: %v", err)
	}
	// Troll's 2h fall-back repeats hour 02 with hour 01 in between; keeping the
	// last occurrence must leave the current hour last.
	trollBuckets := hourBucketsUntilNow(3, time.Date(2026, 10, 25, 2, 30, 0, 0, time.UTC), troll)
	want := []string{"2026-10-25T01", "2026-10-25T02"}
	if len(trollBuckets) != len(want) {
		t.Fatalf("troll buckets = %#v, want %#v", trollBuckets, want)
	}
	for index := range want {
		if trollBuckets[index] != want[index] {
			t.Fatalf("troll bucket %d = %q, want %q", index, trollBuckets[index], want[index])
		}
	}
	start, end := hourBucketSpan([]string{"2026-10-25T02", "2026-10-25T01"})
	if start != "2026-10-25T01" || end != "2026-10-25T02" {
		t.Fatalf("hourBucketSpan = %q..%q, want 01..02", start, end)
	}
}

// TestMapAiHealthListHeaderReadsAccountsProjection 锁定表头来源：三字段
// （最近检查 / 最近健康成功 / 下次检查）恒取 accounts 业务投影字段（J1 读面
// 退役后无 latest 源，条带 last_observed_at 不参与表头）；无业务字段时保持
// 缺省（非 nil 才赋值的空值语义）。
func TestMapAiHealthListHeaderReadsAccountsProjection(t *testing.T) {
	lastCheck := "2026-09-04T10:50:00.000Z"
	lastSuccess := "2026-09-04T10:50:00.000Z"
	nextCheck := "2026-09-04T11:50:00.000Z"
	account := aiHealthAccount{
		ID:                  "acct-a",
		LastHealthCheckAt:   &lastCheck,
		LastHealthSuccessAt: &lastSuccess,
		NextHealthCheckAt:   &nextCheck,
	}
	stripRows := []Row{{
		"account_id":       "acct-a",
		"stat_hour":        "2026-09-04T10",
		"status":           "success",
		"last_observed_at": "2026-09-04T10:30:00.000Z",
	}}
	result := mapAiHealthList([]aiHealthAccount{account}, false,
		aiHealthOptions{Page: 1, PageSize: 20}, stripRows, nil, []string{"2026-09-04T10"})
	item := result.Items[0]
	if item.LastHealthCheckAt == nil || *item.LastHealthCheckAt != lastCheck {
		t.Fatalf("header check must come from accounts projection, got %#v", item.LastHealthCheckAt)
	}
	if item.LastHealthSuccessAt == nil || *item.LastHealthSuccessAt != lastSuccess {
		t.Fatalf("header success must come from accounts projection, got %#v", item.LastHealthSuccessAt)
	}
	if item.NextHealthCheckAt == nil || *item.NextHealthCheckAt != nextCheck {
		t.Fatalf("header next check must come from accounts projection, got %#v", item.NextHealthCheckAt)
	}
	// 无业务投影字段时保持缺省（omitempty 缺省即前端不渲染），条带行不回填。
	empty := mapAiHealthList([]aiHealthAccount{{ID: "acct-b"}}, false,
		aiHealthOptions{Page: 1, PageSize: 20}, stripRows, nil, []string{"2026-09-04T10"}).Items[0]
	if empty.LastHealthCheckAt != nil || empty.LastHealthSuccessAt != nil || empty.NextHealthCheckAt != nil {
		t.Fatalf("header must stay absent without accounts projection: %#v / %#v / %#v",
			empty.LastHealthCheckAt, empty.LastHealthSuccessAt, empty.NextHealthCheckAt)
	}
}

// TestMapAiHealthListUnknownHoursAndRate 锁定列表统计口径：unknownHours 只数
// 无条带行的小时；healthRate 分母只含 success/failure 小时（unknown 不进入
// 分母，设计 §3「无记录不进入分母」）。
func TestMapAiHealthListUnknownHoursAndRate(t *testing.T) {
	hourBuckets := []string{"2026-09-04T10", "2026-09-04T11", "2026-09-04T12"}
	rows := []Row{
		{"account_id": "acct-a", "stat_hour": "2026-09-04T10", "status": "success", "last_observed_at": "2026-09-04T10:30:00.000Z"},
		{"account_id": "acct-a", "stat_hour": "2026-09-04T11", "status": "failure", "last_observed_at": "2026-09-04T11:30:00.000Z"},
	}
	item := mapAiHealthList([]aiHealthAccount{{ID: "acct-a", Name: "账户A"}}, false,
		aiHealthOptions{Page: 1, PageSize: 20}, rows, nil, hourBuckets).Items[0]
	if item.SuccessHours != 1 || item.FailureHours != 1 || item.UnknownHours != 1 {
		t.Fatalf("hours 计数错误: success=%d failure=%d unknown=%d", item.SuccessHours, item.FailureHours, item.UnknownHours)
	}
	if item.HealthRate == nil || *item.HealthRate != 50 {
		t.Fatalf("healthRate 必须只按 1 成功 / 1 失败计算（unknown 不进分母）: %#v", item.HealthRate)
	}
	if item.LatestStatus != "failure" {
		t.Fatalf("latestStatus 必须取最后非 unknown 桶: %q", item.LatestStatus)
	}
	// 全小时有值时 unknown 归零、健康率满格。
	full := make([]Row, 0, len(hourBuckets))
	for _, statHour := range hourBuckets {
		full = append(full, Row{"account_id": "acct-a", "stat_hour": statHour, "status": "success", "last_observed_at": statHour + ":30:00.000Z"})
	}
	item = mapAiHealthList([]aiHealthAccount{{ID: "acct-a"}}, false,
		aiHealthOptions{Page: 1, PageSize: 20}, full, nil, hourBuckets).Items[0]
	if item.UnknownHours != 0 || item.HealthRate == nil || *item.HealthRate != 100 {
		t.Fatalf("全有值小时应为 unknown=0 / rate=100: unknown=%d rate=%#v", item.UnknownHours, item.HealthRate)
	}
}

// TestAiHealthHourDetailReadsHourlyStripRow 锁定详情条带点查响应体：目标小时
// 有条带行时返回完整 detail（含 status_code / error_code / error_message）；
// 无条带行时 HTTP 200 且 status=unknown、详情字段缺省（J1 读面退役后详情
// 只有条带单行一个来源）。
func TestAiHealthHourDetailReadsHourlyStripRow(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, connection_driver_code, account_type, status, last_used_at) VALUES ('acct-d', '账户D', 'sys-user-1', 'openai', 'api_key', 'active', '2026-09-04T11:00:00.000Z')`,
		`INSERT INTO juhe_stats.account_health_hourly (account_id, stat_hour, status, last_observed_at, status_code, error_code, error_message)
			VALUES ('acct-d', '2026-09-04T10', 'failure', '2026-09-04T10:30:00.000Z', 502, 'upstream_error', '上游失败')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.aiHealthHourDetailHandler(false)
	t.Run("有条带行返回完整详情", func(t *testing.T) {
		recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-health/hour-detail?accountId=acct-d&statHour=2026-09-04T10", adminAuth(""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("detail not 200: %d %s", recorder.Code, recorder.Body.String())
		}
		detail := dataMap(t, decodeBody(t, recorder))
		if detail["statHour"] != "2026-09-04T10" || detail["status"] != "failure" {
			t.Fatalf("detail identity wrong: %#v", detail)
		}
		if detail["source"] != "health_check" {
			t.Fatalf("detail source wrong: %#v", detail["source"])
		}
		if detail["lastObservedAt"] != "2026-09-04T10:30:00.000Z" {
			t.Fatalf("lastObservedAt wrong: %#v", detail["lastObservedAt"])
		}
		if detail["statusCode"] != float64(502) || detail["errorCode"] != "upstream_error" || detail["errorMessage"] != "上游失败" {
			t.Fatalf("detail error columns wrong: %#v / %#v / %#v", detail["statusCode"], detail["errorCode"], detail["errorMessage"])
		}
	})
	t.Run("无条带行返回 unknown 且详情字段缺省", func(t *testing.T) {
		recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-health/hour-detail?accountId=acct-d&statHour=2026-09-04T11", adminAuth(""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("empty-hour detail not 200: %d %s", recorder.Code, recorder.Body.String())
		}
		detail := dataMap(t, decodeBody(t, recorder))
		if detail["statHour"] != "2026-09-04T11" || detail["status"] != "unknown" {
			t.Fatalf("empty-hour identity wrong: %#v", detail)
		}
		for _, key := range []string{"source", "lastObservedAt", "statusCode", "errorCode", "errorMessage"} {
			if _, present := detail[key]; present {
				t.Fatalf("empty-hour must omit %q: %#v", key, detail)
			}
		}
	})
}

// TestAiHealthUsageSuccessFallback 锁定成功用量记录回退口径：
//   - 无健康检查行且 global/account success_count>0 → success（该聚合不区分
//     traffic_source，探针/手动测试成功同样命中）；
//   - success_count=0 仅有失败用量 → 仍 unknown；
//   - 已有健康检查行（成功或失败）优先于成功用量记录，详情来源为 health_check；
//   - 仅 caller_account / 非 global 的 account 行不参与回退；
//   - 回退详情来源 usage_success，lastObservedAt 取该小时 last_used_at。
func TestAiHealthUsageSuccessFallback(t *testing.T) {
	fixture := newFixture(t)
	seed := []string{
		`INSERT INTO juhe_business.accounts (id, name, system_account_id, connection_driver_code, account_type, status, last_used_at)
			VALUES ('acct-u', '账户U', 'sys-user-1', 'openai', 'api_key', 'active', '2026-09-04T11:00:00.000Z')`,
		`INSERT INTO juhe_stats.account_health_hourly (account_id, stat_hour, status, last_observed_at)
			VALUES ('acct-u', '2026-09-04T08', 'success', '2026-09-04T08:20:00.000Z')`,
		`INSERT INTO juhe_stats.account_health_hourly (account_id, stat_hour, status, last_observed_at)
			VALUES ('acct-u', '2026-09-04T10', 'failure', '2026-09-04T10:20:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, success_count, last_used_at)
			VALUES ('global', 'account', 'acct-u', '2026-09-04T11', 3, 3, '2026-09-04T11:59:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, success_count, last_used_at)
			VALUES ('global', 'account', 'acct-u', '2026-09-04T10', 5, 5, '2026-09-04T10:55:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, success_count, last_used_at)
			VALUES ('global', 'account', 'acct-u', '2026-09-04T09', 2, 0, '2026-09-04T09:30:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, success_count, last_used_at)
			VALUES ('global', 'account', 'acct-u', '2026-09-04T08', 4, 4, '2026-09-04T08:50:00.000Z')`,
		// 非 global/account 维度不参与回退。
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, success_count, last_used_at)
			VALUES ('sys-user-1', 'caller_account', 'acct-u', '2026-09-04T07', 9, 9, '2026-09-04T07:30:00.000Z')`,
		`INSERT INTO juhe_stats.usage_stats_hourly (system_account_id, scope_type, scope_id, stat_hour, request_count, success_count, last_used_at)
			VALUES ('sys-user-1', 'account', 'acct-u', '2026-09-04T06', 9, 9, '2026-09-04T06:30:00.000Z')`,
	}
	for _, statement := range seed {
		if _, err := fixture.db.Exec(statement); err != nil {
			t.Fatalf("seed %v", err)
		}
	}
	handler := fixture.deps.aiHealthListHandler(false)
	recorder := invoke(t, handler, http.MethodGet, "/__aisys__/api/stats/ai-health?hours=24&page=1&pageSize=10", adminAuth(""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("ai-health not 200: %d %s", recorder.Code, recorder.Body.String())
	}
	items := dataMap(t, decodeBody(t, recorder))["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("ai-health items wrong: %#v", items)
	}
	account := items[0].(map[string]any)
	if account["successHours"] != float64(2) || account["failureHours"] != float64(1) || account["unknownHours"] != float64(21) {
		t.Fatalf("ai-health hours wrong: %#v", account)
	}
	if account["healthRate"] != float64(66.67) || account["latestStatus"] != "success" {
		t.Fatalf("ai-health rate/latest wrong: %#v / %#v", account["healthRate"], account["latestStatus"])
	}
	statuses := map[string]string{}
	for _, raw := range account["hours"].([]any) {
		hour := raw.(map[string]any)
		statuses[hour["statHour"].(string)] = hour["status"].(string)
	}
	wantStatuses := map[string]string{
		"2026-09-04T06": "unknown",
		"2026-09-04T07": "unknown",
		"2026-09-04T08": "success",
		"2026-09-04T09": "unknown",
		"2026-09-04T10": "failure",
		"2026-09-04T11": "success",
	}
	for statHour, want := range wantStatuses {
		if statuses[statHour] != want {
			t.Fatalf("%s status = %q, want %q (all=%#v)", statHour, statuses[statHour], want, statuses)
		}
	}

	detailHandler := fixture.deps.aiHealthHourDetailHandler(false)
	cases := []struct {
		statHour       string
		status         string
		source         string
		lastObservedAt string
	}{
		{"2026-09-04T11", "success", "usage_success", "2026-09-04T11:59:00.000Z"},
		{"2026-09-04T10", "failure", "health_check", "2026-09-04T10:20:00.000Z"},
		{"2026-09-04T09", "unknown", "", ""},
		{"2026-09-04T08", "success", "health_check", "2026-09-04T08:20:00.000Z"},
	}
	for _, tc := range cases {
		recorder := invoke(t, detailHandler, http.MethodGet,
			"/__aisys__/api/stats/ai-health/hour-detail?accountId=acct-u&statHour="+tc.statHour, adminAuth(""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s detail not 200: %d %s", tc.statHour, recorder.Code, recorder.Body.String())
		}
		detail := dataMap(t, decodeBody(t, recorder))
		if detail["status"] != tc.status {
			t.Fatalf("%s status = %#v, want %q", tc.statHour, detail["status"], tc.status)
		}
		if tc.source == "" {
			if _, present := detail["source"]; present {
				t.Fatalf("%s unknown must omit source: %#v", tc.statHour, detail)
			}
			if _, present := detail["lastObservedAt"]; present {
				t.Fatalf("%s unknown must omit lastObservedAt: %#v", tc.statHour, detail)
			}
			continue
		}
		if detail["source"] != tc.source || detail["lastObservedAt"] != tc.lastObservedAt {
			t.Fatalf("%s detail source/time wrong: %#v", tc.statHour, detail)
		}
	}
}

// TestAiHealthQueriesUseHourlyIndexes 验证列表条带与成功用量回退查询在
// PostgreSQL 上走小时表主键/同列索引范围扫描，不扫描 stats 表全表。
func TestAiHealthQueriesUseHourlyIndexes(t *testing.T) {
	fixture := newFixture(t)
	// 测试夹具的 juhe_stats 小时表为放宽约束形态；补主键以复现生产索引结构
	// （生产 usage_stats_hourly 另有 idx_usage_stats_hourly_scope_hour 同列索引，
	// 任一同列索引均满足主键前缀范围查询，断言不绑定索引名）。
	if _, err := fixture.db.Exec(`ALTER TABLE juhe_stats.usage_stats_hourly ADD PRIMARY KEY (system_account_id, scope_type, scope_id, stat_hour)`); err != nil {
		t.Fatalf("add usage_stats_hourly primary key: %v", err)
	}
	if _, err := fixture.db.Exec(`ALTER TABLE juhe_stats.account_health_hourly ADD PRIMARY KEY (account_id, stat_hour)`); err != nil {
		t.Fatalf("add account_health_hourly primary key: %v", err)
	}
	cases := []struct {
		name      string
		query     string
		indexCond []string
	}{
		{
			name: "usage_success_fallback",
			query: `SELECT scope_id AS account_id, stat_hour
				FROM juhe_stats.usage_stats_hourly
				WHERE system_account_id = 'global' AND scope_type = 'account'
					AND scope_id IN ('acct-a') AND stat_hour >= '2026-09-03T13' AND stat_hour <= '2026-09-04T12'
					AND success_count > 0
				ORDER BY scope_id ASC, stat_hour ASC`,
			indexCond: []string{"system_account_id", "scope_type", "scope_id", "stat_hour"},
		},
		{
			name: "usage_success_detail_fallback",
			query: `SELECT last_used_at
				FROM juhe_stats.usage_stats_hourly
				WHERE system_account_id = 'global' AND scope_type = 'account'
					AND scope_id = 'acct-a' AND stat_hour = '2026-09-04T11' AND success_count > 0
				LIMIT 1`,
			indexCond: []string{"system_account_id", "scope_type", "scope_id", "stat_hour"},
		},
		{
			name: "account_health_rows",
			query: `SELECT account_id, stat_hour, status, last_observed_at
				FROM juhe_stats.account_health_hourly
				WHERE account_id IN ('acct-a') AND stat_hour >= '2026-09-03T13' AND stat_hour <= '2026-09-04T12'
				ORDER BY account_id ASC, stat_hour ASC`,
			indexCond: []string{"account_id", "stat_hour"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := fixture.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SET LOCAL enable_seqscan = off`); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(`EXPLAIN (FORMAT TEXT) ` + tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var lines []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, line)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(lines, "\n")
			if strings.Contains(plan, "Seq Scan") {
				t.Fatalf("query must not sequential scan stats table: %s", plan)
			}
			if !strings.Contains(plan, "Index Scan") && !strings.Contains(plan, "Index Only Scan") && !strings.Contains(plan, "Bitmap Index Scan") {
				t.Fatalf("query must use an index scan: %s", plan)
			}
			if !strings.Contains(plan, "Index Cond") {
				t.Fatalf("query must have Index Cond: %s", plan)
			}
			indexCond := plan[strings.Index(plan, "Index Cond"):]
			for _, column := range tc.indexCond {
				if !strings.Contains(indexCond, column) {
					t.Fatalf("Index Cond must cover %q: %s", column, plan)
				}
			}
		})
	}
}

// TestHourBucketsUntilNowCaseyNonMonotonicOrder 锁定 Antarctica/Casey 的 3h
// fall-back（2023-03-08，+11 → +8）：最后出现的本地小时保留在末位，桶序变为
// 非单调（02,00,01）；展示层按桶序绘制，读面按 hourBucketSpan 取 min/max。
func TestHourBucketsUntilNowCaseyNonMonotonicOrder(t *testing.T) {
	casey, err := time.LoadLocation("Antarctica/Casey")
	if err != nil {
		t.Skipf("加载时区失败: %v", err)
	}
	// 2023-03-08T16:00Z: local 2023-03-09T00:00 +11 -> 2023-03-08T21:00 +8;
	// now = 17:00Z 是回拨后的 01:00。
	now := time.Date(2023, 3, 8, 17, 0, 0, 0, time.UTC)
	buckets := hourBucketsUntilNow(3, now, casey)
	want := []string{"2023-03-09T02", "2023-03-09T00", "2023-03-09T01"}
	if len(buckets) != len(want) {
		t.Fatalf("casey buckets = %#v, want %#v", buckets, want)
	}
	for index := range want {
		if buckets[index] != want[index] {
			t.Fatalf("casey bucket %d = %q, want %q", index, buckets[index], want[index])
		}
	}
	start, end := hourBucketSpan(buckets)
	if start != "2023-03-09T00" || end != "2023-03-09T02" {
		t.Fatalf("casey hourBucketSpan = %q..%q, want 00..02", start, end)
	}
}
