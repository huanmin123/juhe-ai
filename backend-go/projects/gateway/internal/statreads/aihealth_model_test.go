package statreads

import (
	"net/http"
	"strings"
	"testing"
)

func modelHealthFixture(t *testing.T) *testFixture {
	t.Helper()
	f := newFixture(t)
	_, err := f.db.Exec(`
	ALTER TABLE juhe_business.accounts ADD COLUMN config_revision bigint DEFAULT 1;
	ALTER TABLE juhe_business.account_connections ADD COLUMN enabled integer DEFAULT 1, ADD COLUMN connection_preset_code text DEFAULT 'gpt_openai_v1';
	CREATE TABLE juhe_business.account_endpoint_modes(connection_id text, endpoint_mode text);
	CREATE TABLE juhe_business.account_supported_models(account_id text, upstream_model text, match_mode text, id text);
	CREATE TABLE juhe_business.account_entry_mappings(account_id text,source_model text, source_match_mode text, source_endpoint_family text, target_supported_model_id text, target_endpoint_family text, enabled integer);
	CREATE TABLE juhe_business.models(id text,vendor_code text,public_model text,scope text,supported_endpoint_modes_json text,release_date text,shutdown_date text,status text,catalog_visible boolean,catalog_order integer);
	CREATE TABLE juhe_business.account_model_health_states(account_id text, client_model text, status text, config_revision bigint,
		client_endpoint_family text, final_upstream_model text, upstream_endpoint_mode text);
	CREATE TABLE juhe_business.model_quality_targets(account_id text, model text, enforced integer);
	CREATE TABLE juhe_business.account_model_health_hourly(
		account_id text, client_model text, client_endpoint_family text, final_upstream_model text, upstream_endpoint_mode text,
		stat_hour text, last_checked_at timestamptz, check_status text, last_success_at timestamptz, reason_code text, reason text,
		PRIMARY KEY (account_id, client_model, stat_hour, client_endpoint_family, final_upstream_model, upstream_endpoint_mode));
	INSERT INTO juhe_business.accounts(id,name,system_account_id,status,last_health_check_at,next_health_check_at,capability_domain) VALUES
		('own','用户账户','sys-user-1','active','2026-09-04T12:00Z','2026-09-04T12:30Z','chat'),
		('other','其他账户','sys-user-2','active',NULL,NULL,'chat'),
		('media','媒体账户','sys-user-1','active',NULL,NULL,'image');
	INSERT INTO juhe_business.account_supported_models VALUES
		('own','A','exact'),('own','B','exact'),('own','C','exact'),('own','D','prefix'),
		('other','secret','exact'),('media','media-model','exact');
	INSERT INTO juhe_business.account_connections(id,account_id,protocol_surface_code) VALUES ('conn','own','openai_v1'), ('other-conn','other','openai_v1');
	INSERT INTO juhe_business.account_endpoint_modes VALUES ('conn','chat_json'),('conn','chat_sse'),('other-conn','chat_json'),('other-conn','chat_sse');
	INSERT INTO juhe_business.account_model_health_states VALUES
		('own','A','normal',1,'chat_completions','A','chat_json'),('own','A','isolated',0,'chat_completions','A','chat_sse'),
		('own','B','normal',1,'chat_completions','B','chat_json'),('own','B','isolated',1,'chat_completions','B','chat_sse');
	INSERT INTO juhe_business.model_quality_targets VALUES ('own','B',1),('own','A',0);
	INSERT INTO juhe_business.account_model_health_hourly VALUES
		('own','A','responses','up-a','responses_json','2026-09-04T11','2026-09-04T11:05Z','success','2026-09-04T11:05Z',NULL,NULL),
		('own','A','messages','up-a','messages_json','2026-09-04T11','2026-09-04T11:10Z','failure',NULL,'failed','验证失败'),
		('own','A','responses','up-a','responses_sse','2026-09-04T11',NULL,NULL,'2026-09-04T11:50Z',NULL,NULL),
		('own','B','responses','up-b','responses_json','2026-09-04T11',NULL,NULL,'2026-09-04T11:40Z',NULL,NULL);
	INSERT INTO juhe_stats.account_health_hourly (account_id, stat_hour, status, last_observed_at)
		VALUES ('own','2026-09-04T11','success','2026-09-04T11:55Z');
	INSERT INTO juhe_stats.usage_stats_hourly (system_account_id,scope_type,scope_id,stat_hour,success_count)
		VALUES ('global','account','own','2026-09-04T12',1)`)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAiHealthModelHoursAreIndependentOfQualityAndAccountRollup(t *testing.T) {
	f := modelHealthFixture(t)
	for _, tc := range []struct {
		model, current, status, source string
		quality                        bool
	}{
		{"A", "normal", "failure", "health_check", false},
		{"B", "partial", "success", "usage_success", true},
		{"C", "unverified", "unknown", "", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			rec := invoke(t, f.deps.aiHealthListHandler(true), http.MethodGet, "/my-stats/ai-health?hours=2&model="+tc.model, userAuth())
			if rec.Code != 200 {
				t.Fatalf("list %d %s", rec.Code, rec.Body)
			}
			items := dataMap(t, decodeBody(t, rec))["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("unexpected accounts %v", items)
			}
			account := items[0].(map[string]any)
			if account["availabilityStatus"] != tc.current || account["qualityIsolated"] != tc.quality || account["nextHealthCheckAt"] != nil {
				t.Fatalf("current facts %v", account)
			}
			hours := account["hours"].([]any)
			first, second := hours[0].(map[string]any), hours[1].(map[string]any)
			if first["status"] != tc.status || toText(first["source"]) != tc.source || second["status"] != "unknown" {
				t.Fatalf("hourly evidence %v", hours)
			}
			if tc.model == "A" && (account["lastHealthCheckAt"] != "2026-09-04T11:10:00.000Z" ||
				account["lastHealthSuccessAt"] != "2026-09-04T11:50:00.000Z") {
				t.Fatalf("model dates %v", account)
			}
			rec = invoke(t, f.deps.aiHealthHourDetailHandler(true), http.MethodGet, "/my-stats/ai-health/hour-detail?accountId=own&statHour=2026-09-04T11&model="+tc.model, userAuth())
			detail := dataMap(t, decodeBody(t, rec))
			if detail["status"] != tc.status || toText(detail["source"]) != tc.source ||
				(tc.model == "A" && detail["errorMessage"] != "验证失败") {
				t.Fatalf("model detail %v", detail)
			}
		})
	}
	rec := invoke(t, f.deps.aiHealthListHandler(true), http.MethodGet, "/my-stats/ai-health?hours=2&domain=chat", userAuth())
	rollup := dataMap(t, decodeBody(t, rec))["items"].([]any)[0].(map[string]any)
	if rollup["successHours"] != float64(2) || rollup["availabilityStatus"] != nil || rollup["qualityIsolated"] != nil {
		t.Fatalf("account rollup changed %v", rollup)
	}
}

func TestAiHealthModelOptionsAndDetailsShareReadScope(t *testing.T) {
	f := modelHealthFixture(t)
	list := func(query string) map[string]any {
		t.Helper()
		rec := invoke(t, f.deps.aiHealthListHandler(true), http.MethodGet, "/my-stats/ai-health?"+query, userAuth())
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return dataMap(t, decodeBody(t, rec))
	}
	checkDetail := func(id, model string, code int) {
		t.Helper()
		rec := invoke(t, f.deps.aiHealthHourDetailHandler(true), http.MethodGet,
			"/my-stats/ai-health/hour-detail?accountId="+id+"&statHour=2026-09-04T11&model="+model, userAuth())
		if rec.Code != code {
			t.Fatalf("account %s model %s: %d %s", id, model, rec.Code, rec.Body)
		}
	}
	items := list("modelOptions=1")["items"].([]any)
	if len(items) != 3 || items[0] != "A" || items[2] != "C" {
		t.Fatalf("visible exact models %v", items)
	}
	checkDetail("other", "secret", 404)
	checkDetail("own", "D", 404)
	if _, err := f.db.Exec(`
		INSERT INTO juhe_business.accounts(id,name,system_account_id,status,authorization_instance_source_account_id,authorization_instance_authorization_id)
			VALUES ('instance','授权实例','sys-user-1','active','other','grant');
		INSERT INTO juhe_business.resource_authorizations(id,status,grantee_system_account_id,expires_at)
			VALUES ('grant','active','sys-user-1','2026-09-05T00:00:00.000Z');
		INSERT INTO juhe_business.account_model_health_states VALUES ('other','secret','isolated',1,'chat_completions','secret','chat_sse');
		INSERT INTO juhe_business.account_model_health_hourly VALUES
			('other','secret','responses','up-secret','responses_json','2026-09-04T11',NULL,NULL,'2026-09-04T11:40Z',NULL,NULL);
		INSERT INTO juhe_business.account_supported_models(account_id,upstream_model,match_mode) SELECT 'own','test_'||n,'exact' FROM generate_series(1,60) n;
		INSERT INTO juhe_business.account_supported_models VALUES ('own','test%','exact')`); err != nil {
		t.Fatal(err)
	}
	checkDetail("instance", "secret", 200)
	visible := list("model=secret&hours=2")["items"].([]any)[0].(map[string]any)
	if visible["id"] != "instance" || visible["availabilityStatus"] != "partial" || visible["successHours"] != float64(1) || strings.Contains(toText(visible), "other") {
		t.Fatalf("unexpected instance projection %v", visible)
	}
	if _, err := f.db.Exec(`UPDATE juhe_business.resource_authorizations SET expires_at='2026-09-04T12:00:00.000Z'`); err != nil {
		t.Fatal(err)
	}
	checkDetail("instance", "secret", 404)
	if len(list("modelOptions=1&keyword=secret")["items"].([]any)) != 0 {
		t.Fatal("expired source model leaked")
	}
	page := list("modelOptions=1")
	if len(page["items"].([]any)) != 50 || page["hasMore"] != true || len(list("modelOptions=1&keyword=%25")["items"].([]any)) != 1 {
		t.Fatalf("model options pagination or escaping %v", page)
	}
}

func TestAiHealthModelAvailabilityUsesCurrentPaths(t *testing.T) {
	f := modelHealthFixture(t)
	change := func(q string) {
		t.Helper()
		if _, err := f.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		rec := invoke(t, f.deps.aiHealthListHandler(true), http.MethodGet, "/my-stats/ai-health?model=C&hours=2", userAuth())
		if rec.Code != 200 {
			t.Fatalf("list %d: %s", rec.Code, rec.Body)
		}
		item := dataMap(t, decodeBody(t, rec))["items"].([]any)[0].(map[string]any)
		if item["availabilityStatus"] != want {
			t.Fatalf("availability=%v want %s", item["availabilityStatus"], want)
		}
	}
	change(`INSERT INTO juhe_business.account_model_health_states VALUES ('own','C','isolated',1,'chat_completions','C','chat_sse')`)
	check("partial")
	change(`INSERT INTO juhe_business.account_model_health_states VALUES ('own','C','isolated',1,'chat_completions','C','chat_json')`)
	check("isolated")
	change(`DELETE FROM juhe_business.account_endpoint_modes WHERE connection_id='conn' AND endpoint_mode='chat_json';
		UPDATE juhe_business.account_model_health_states SET status='normal' WHERE client_model='C' AND upstream_endpoint_mode='chat_json'`)
	check("isolated")
	change(`UPDATE juhe_business.accounts SET connection_driver_code='generic' WHERE id='own';
		INSERT INTO juhe_business.account_connections VALUES ('anth','own','anthropic_v1',1,'generic_anthropic_v1');
		INSERT INTO juhe_business.account_endpoint_modes VALUES ('anth','messages_json'),('anth','messages_count_tokens')`)
	check("partial")
	change(`INSERT INTO juhe_business.models VALUES ('only-chat','generic','C','global','["chat_sse"]',NULL,NULL,'active',true,0)`)
	check("isolated")
	change(`UPDATE juhe_business.account_supported_models SET id='mapped' WHERE account_id='own' AND upstream_model='B';
		INSERT INTO juhe_business.account_entry_mappings VALUES ('own','C','exact','chat_completions','mapped','chat_completions',1)`)
	check("unverified")
	change(`INSERT INTO juhe_business.account_model_health_states VALUES ('own','C','normal',1,'chat_completions','B','chat_sse')`)
	check("normal")
}
