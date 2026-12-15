package statreads

import (
	"net/http"
	"testing"
)

func TestT378AccountUsageCacheRateBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, provider string
		input, read, write       int64
		want                     float64
	}{
		{"anthropic", "anthropic", "deepseek", 200, 100, 700, 0.1},
		{"openai", "openai", "anthropic", 200, 100, 700, 0.5},
		{"gemini", "gemini", "gemini", 200, 100, 700, 0.5},
		{"legacy provider", "", "anthropic", 200, 100, 700, 0.1},
		{"deleted", "", "", 200, 100, 700, 0.5},
		{"overread legacy", "openai", "openai", 100, 200, 700, 0.2},
		{"zero input", "openai", "openai", 0, 100, 900, 0.1},
		{"zero read", "anthropic", "deepseek", 200, 0, 700, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage := accountUsageSummary{InputTokens: tc.input, CacheReadTokens: tc.read, CacheWriteTokens: tc.write}
			if got := accountUsageCacheReadRate(usage, tc.protocol, tc.provider); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestT378AccountUsageCacheRateWindowAndAuthorization(t *testing.T) {
	f := newFixture(t)
	for _, statement := range []string{
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,connection_driver_code,account_type,status,health_check_connection_id) VALUES ('source','源','owner','deepseek','api_key','active','conn-a'), ('open','Open','owner','openai','api_key','active','conn-o'), ('unknown','未知','owner','anthropic','api_key','active','conn-u')`,
		`INSERT INTO juhe_business.accounts (id,name,system_account_id,connection_driver_code,account_type,status,authorization_instance_source_account_id,authorization_instance_authorization_id) VALUES ('instance','授权','sys-user-1','deepseek','api_key','active','source','grant')`,
		`INSERT INTO juhe_business.account_connections (id,account_id,protocol_surface_code) VALUES ('conn-a','source','anthropic_v1'), ('conn-0','source','openai_v1'), ('conn-o','open','openai_v1'), ('conn-u','unknown','unknown_v1')`,
		`INSERT INTO juhe_business.resource_authorizations (id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,status,created_at,updated_at) VALUES ('grant','account','source','owner','sys-user-1','active','2026-01-01','2026-01-01')`,
		`INSERT INTO juhe_stats.usage_stats_daily (system_account_id,scope_type,scope_id,stat_date,request_count,input_tokens,cache_read_tokens,cache_write_tokens) VALUES ('global','account','source','2026-09-03',1,900000,900000,900000), ('global','account','open','2026-09-03',1,900000,900000,900000), ('global','account','unknown','2026-09-03',1,900000,900000,900000), ('global','account','source','2026-09-04',10,200000,100000,700000), ('global','account','open','2026-09-04',5,200000,100000,700000), ('global','account','unknown','2026-09-04',1,200000,100000,700000), ('sys-user-1','caller_account','instance','2026-09-04',10,200000,100000,700000)`,
	} {
		if _, err := f.db.Exec(statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	check := func(target string, self bool, authType string, expected map[string]float64) {
		t.Helper()
		auth := adminAuth("")
		if authType == "user" {
			auth = userAuth()
		}
		r := invoke(t, f.deps.accountUsageHandler(self), http.MethodGet, target, auth)
		if r.Code != http.StatusOK {
			t.Fatalf("status %d: %s", r.Code, r.Body.String())
		}
		rows := dataMap(t, decodeBody(t, r))["rows"].([]any)
		if len(rows) != len(expected) {
			t.Fatalf("scope or selected rows: %#v", rows)
		}
		for _, item := range rows {
			row := item.(map[string]any)
			id := row["id"].(string)
			want, ok := expected[id]
			if !ok || row["cacheReadRate"] != want {
				t.Errorf("%s rate: %#v want %v", id, row["cacheReadRate"], want)
			}
			usage := row["rangeUsage"].(map[string]any)
			if usage["cacheWriteTokens"] != float64(700000) {
				t.Errorf("%s write window: %#v", id, usage)
			}
			if _, ok := row["protocolCode"]; ok {
				t.Errorf("protocol leaked: %#v", row)
			}
		}
	}
	base := "/?startDate=2026-09-04&endDate=2026-09-04&pageSize=1"
	check(base+"&accountIds=open", false, "admin", map[string]float64{"source": 0.1, "open": 0.5})
	check(base+"&accountIds=unknown", false, "admin", map[string]float64{"source": 0.1, "unknown": 0.1})
	check(base+"&accountIds=source", true, "user", map[string]float64{"instance": 0.1})
}
