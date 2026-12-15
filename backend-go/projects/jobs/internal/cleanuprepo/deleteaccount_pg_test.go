package cleanuprepo

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// 直接复用 maintenance 的建表语句，保留生产列、外键和检查约束；只有与本
// 测试无关的 models/groups 使用最小桩。连接与模型的反向外键、延迟触发器
// 同样取自 maintenance 或逐字复刻其 ALTER，防止 FK 顺序回归。
func t344BusinessSQL(t *testing.T, source, needle string) string {
	t.Helper()
	start := strings.Index(source, needle)
	if start < 0 {
		t.Fatalf("maintenance DDL 缺少 %q", needle)
	}
	start += len(needle)
	end := strings.Index(source[start:], "`")
	if end < 0 {
		t.Fatalf("maintenance DDL 不完整：%q", needle)
	}
	return source[start : start+end]
}

func t344PG(t *testing.T) *sql.DB {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
	db := pgtestkit.New(t)
	data, err := os.ReadFile("../../../maintenance/internal/schema/pg_schema_business_tables.go")
	if err != nil {
		t.Fatalf("读取 maintenance DDL: %v", err)
	}
	source := string(data)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(statement string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatalf("准备 PG 夹具失败: %v\n%s", err, statement)
		}
	}
	exec(`CREATE SCHEMA juhe_business`)
	exec(`SET LOCAL search_path = juhe_business, public`)
	exec(`CREATE TABLE models (id text PRIMARY KEY)`)
	exec(`CREATE TABLE groups (id text PRIMARY KEY)`)
	exec(`CREATE TABLE system_teams (id text PRIMARY KEY)`)
	for _, table := range []string{
		"system_accounts", "proxy_profiles", "proxy_pools", "proxy_pool_members",
		"resource_authorizations", "resource_authorization_sources", "resource_authorization_grants",
		"request_quota_hourly_window_scope_bindings", "account_connections", "account_endpoint_modes", "accounts",
		"account_supported_models", "account_entry_mappings", "account_tags", "account_tag_bindings",
		"account_health_jobs_input_versions", "account_health_jobs_input_outbox", "account_test_tasks", "account_lock_states", "model_quality_schedules",
		"account_quality_enforcements", "account_circuit_incidents", "account_circuit_outbox",
		"account_list_availability_projections", "account_list_availability_projection_index",
		"account_list_availability_projection_tags", "account_list_availability_runtime_overlays",
		"account_families", "group_accounts",
	} {
		needle := "SQL: `CREATE TABLE IF NOT EXISTS " + table + " ("
		statement := "CREATE TABLE IF NOT EXISTS " + table + " (" + t344BusinessSQL(t, source, needle)
		exec(statement)
	}
	exec(`CREATE SEQUENCE juhe_business.account_proxy_lease_generation_seq`)
	needle := "SQL: `CREATE TABLE IF NOT EXISTS account_proxy_leases ("
	exec("CREATE TABLE IF NOT EXISTS account_proxy_leases (" + t344BusinessSQL(t, source, needle))
	exec(`ALTER TABLE accounts ADD COLUMN IF NOT EXISTS deleted_data_cleared_at text`)
	exec(`ALTER TABLE accounts ADD CONSTRAINT accounts_family_id_fk FOREIGN KEY (family_id) REFERENCES account_families(id) ON DELETE RESTRICT`)
	exec(`ALTER TABLE account_connections ADD CONSTRAINT fk_account_connections_account FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE`)
	for _, block := range []string{
		"Source:     \"accounts-health-check-supported-model-fk\"",
		"Source:     \"accounts-health-check-supported-model-guard\"",
		"Source:     \"accounts-health-check-supported-model-guard-trigger\"",
	} {
		at := strings.Index(source, block)
		if at < 0 {
			t.Fatalf("maintenance DDL 缺少 %q", block)
		}
		exec(t344BusinessSQL(t, source[at:], "SQL: `"))
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交 PG 夹具: %v", err)
	}
	return db
}

func t344Exec(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), statement, args...); err != nil {
		t.Fatalf("PG 造数失败: %v\n%s", err, statement)
	}
}

func t344SeedCommon(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO juhe_business.system_accounts (id,username,display_name,password_hash,created_at,updated_at) VALUES ('sys','sys','sys','hash','2026-01-01','2026-01-01')`,
		`INSERT INTO juhe_business.groups (id) VALUES ('group-1')`,
		`INSERT INTO juhe_business.account_tags (id,system_account_id,name,created_at,updated_at) VALUES ('tag-1','sys','tag','2026-01-01','2026-01-01')`,
		`INSERT INTO juhe_business.proxy_profiles (id,system_account_id,name,type,host,port,created_at,updated_at) VALUES ('proxy-1','sys','p','http','example.invalid',80,now(),now())`,
		`INSERT INTO juhe_business.proxy_pools (id,system_account_id,name,strategy,created_at,updated_at) VALUES ('pool-1','sys','pool','round_robin',now(),now())`,
		`INSERT INTO juhe_business.proxy_pool_members (pool_id,proxy_profile_id,priority,created_at,updated_at) VALUES ('pool-1','proxy-1',0,now(),now())`,
		`INSERT INTO juhe_business.account_families (id,system_account_id,name,base_url,provider_code,protocol_family,created_at,updated_at,deleted_at) VALUES ('family-1','sys','family','https://secret.invalid','gpt','chat','2026-01-01','2026-01-01','2026-10-01')`,
	} {
		t344Exec(t, db, statement)
	}
}

func t344SeedAccount(t *testing.T, db *sql.DB, id string, deletedAt, familyID, sourceID, authorizationID any) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("账户造数失败: %v\n%s", err, statement)
		}
	}
	exec(`INSERT INTO juhe_business.accounts
	  (id,system_account_id,connection_driver_code,name,status,credentials_encrypted,credential_fingerprint,credential_mask,
	   proxy_profile_id,notes,availability_schedule_json,last_error_code,last_error_message,last_error_trace_id,
	   health_check_failure_started_at,last_health_check_error_message,balance_query_enabled,balance_query_config_json,
	   capability_domain,protocol_face,family_id,authorization_instance_source_account_id,authorization_instance_authorization_id,
	   deleted_at,created_at,updated_at)
	  VALUES ($1,'sys','gpt','private name','disabled','cipher-secret','fingerprint','mask-secret',
	   'proxy-1','private notes','{"secret":true}','private-code','private error','trace-secret',
	   '2026-01-01','private health error',1,'{"secret":"balance"}',
	   'chat','chat_completions',$2,$3,$4,$5,'2026-01-01','2026-01-01')`, id, familyID, sourceID, authorizationID, deletedAt)
	exec(`INSERT INTO juhe_business.account_connections (id,account_id,connection_preset_code,base_url,created_at,updated_at)
	  VALUES ($1,$2,'gpt','https://secret.invalid','2026-01-01','2026-01-01')`, id+"-connection", id)
	exec(`INSERT INTO juhe_business.account_endpoint_modes (connection_id,endpoint_mode) VALUES ($1,'chat_json')`, id+"-connection")
	exec(`INSERT INTO juhe_business.account_supported_models (account_id,id,upstream_model,created_at,updated_at)
	  VALUES ($1,$2,'private-model','2026-01-01','2026-01-01')`, id, id+"-model")
	exec(`INSERT INTO juhe_business.account_entry_mappings
	  (id,account_id,source_model,source_endpoint_family,target_connection_id,target_supported_model_id,target_endpoint_family,created_at,updated_at)
	  VALUES ($1,$2,'model','chat',$3,$4,'chat','2026-01-01','2026-01-01')`, id+"-mapping", id, id+"-connection", id+"-model")
	if authorizationID == nil {
		exec(`UPDATE juhe_business.accounts SET health_check_connection_id=$1,health_check_supported_model_id=$2,
		  health_check_endpoint_mode='chat_json' WHERE id=$3`, id+"-connection", id+"-model", id)
	}
	exec(`INSERT INTO juhe_business.account_tag_bindings (account_id,tag_id,system_account_id,created_at) VALUES ($1,'tag-1','sys','2026-01-01')`, id)
	exec(`INSERT INTO juhe_business.group_accounts (system_account_id,group_id,account_id,created_at,updated_at) VALUES ('sys','group-1',$1,'2026-01-01','2026-01-01')`, id)
	exec(`INSERT INTO juhe_business.account_proxy_leases (account_id,pool_id,proxy_profile_id,assignment_reason,assigned_at,updated_at)
	  VALUES ($1,'pool-1','proxy-1','initial',now(),now())`, id)
	exec(`INSERT INTO juhe_business.account_lock_states (account_id,enabled,lock_state,updated_at) VALUES ($1,1,'LOCKED_IDLE','2026-01-01')`, id)
	exec(`INSERT INTO juhe_business.model_quality_schedules (id,system_account_id,account_id,model,next_run_at,created_at,updated_at)
	  VALUES ($1,'sys',$2,'private-model','2026-01-01','2026-01-01','2026-01-01')`, id+"-schedule", id)
	exec(`INSERT INTO juhe_business.account_quality_enforcements
	  (account_id,system_account_id,enforcement_id,action,trigger_run_id,policy_revision,account_config_revision,before_status,after_status,started_at,created_at,updated_at)
	  VALUES ($1,'sys',$2,'disable','run-1',1,1,'active','disabled','2026-01-01','2026-01-01','2026-01-01')`, id, id+"-enforcement")
	exec(`INSERT INTO juhe_business.account_circuit_incidents
	  (circuit_scope_key,account_id,account_runtime_key,scope_kind,key_fingerprint,incident_id,state,generation,dispatch_revision,ledger_revision,transition_id,created_at_ms,updated_at_ms)
	  VALUES ($1,$2,$3,'key','private-fingerprint',$4,'OPEN',1,1,1,$5,1,1)`, id+"-scope", id, id+"-runtime", id+"-incident", id+"-transition")
	exec(`INSERT INTO juhe_business.account_circuit_outbox
	  (event_id,projection_key,dedupe_key,event_type,account_id,account_runtime_key,transition_id,dispatch_revision,status,available_at_ms,created_at_ms,updated_at_ms)
	  VALUES ($1,$2,$3,'dispatch_revision_changed',$4,$5,$6,1,'pending',1,1,1)`, id+"-circuit-event", id+"-projection", id+"-dedupe", id, id+"-runtime", id+"-transition")
	exec(`INSERT INTO juhe_business.account_list_availability_projections
	  (viewer_system_account_id,account_id,effective_status,schedulable_bucket,name_sort_key,priority_sort_key,super_priority_sort_key,fallback_sort_key,concurrency_sort_key,created_at_sort_key,payload_json,source_generation,projected_at)
	  VALUES ('sys',$1,'disabled','disabled','private name',0,0,0,0,'2026-01-01','{"name":"private name"}',1,'2026-01-01')`, id)
	exec(`INSERT INTO juhe_business.account_list_availability_projection_index
	  (viewer_system_account_id,account_id,effective_status,schedulable_bucket,name_sort_key,priority_sort_key,super_priority_sort_key,fallback_sort_key,concurrency_sort_key,created_at_sort_key)
	  VALUES ('sys',$1,'disabled','disabled','private name',0,0,0,0,'2026-01-01')`, id)
	exec(`INSERT INTO juhe_business.account_list_availability_projection_tags (viewer_system_account_id,account_id,tag_id) VALUES ('sys',$1,'tag-1')`, id)
	exec(`INSERT INTO juhe_business.account_list_availability_runtime_overlays (account_id,current_concurrency,observed_at) VALUES ($1,0,'2026-01-01')`, id)
	exec(`INSERT INTO juhe_business.account_health_jobs_input_outbox (event_id,account_id,input_version,event_kind,reason,config_revision,dispatch_revision,status,available_at,last_error,created_at,updated_at)
	  VALUES ($1,$2,1,'tombstone','account_deleted',1,1,'pending','2026-01-01','private error','2026-01-01','2026-01-01')`, id+"-event", id)
	if err := tx.Commit(); err != nil {
		t.Fatalf("账户造数提交失败: %v", err)
	}
}

func t344Count(t *testing.T, db *sql.DB, statement string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRowContext(context.Background(), statement, args...).Scan(&count); err != nil {
		t.Fatalf("读取计数失败: %v\n%s", err, statement)
	}
	return count
}

func t344Now() time.Time { return time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC) }

// 在生产账户列、连接/模型循环外键及延迟守卫上验证到期清敏、逐实例等待期、
// 账号复活后的写前重检、族解关联、历史授权和无需其他数据库；重复执行不重做。
func TestT344RedactExpiredPostgres(t *testing.T) {
	db := t344PG(t)
	t344SeedCommon(t, db)
	t344SeedAccount(t, db, "old", "2026-10-01T00:00:00.000Z", "family-1", nil, nil)
	t344SeedAccount(t, db, "active", nil, nil, nil, nil)
	t344SeedAccount(t, db, "revived", "2026-10-02T00:00:00.000Z", nil, nil, nil)
	t344Exec(t, db, `INSERT INTO juhe_business.resource_authorizations
	  (id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,status,created_by,created_at,updated_at)
	  VALUES ('auth-1','account','old','sys','sys','revoked','sys','2026-01-01','2026-01-01'),
	         ('auth-old','account','old','sys','sys','revoked','sys','2026-01-01','2026-01-01')`)
	t344SeedAccount(t, db, "young-instance", "2026-12-01T00:00:00.000Z", nil, "old", "auth-1")
	t344SeedAccount(t, db, "old-instance", "2026-10-03T00:00:00.000Z", nil, "old", "auth-old")
	for _, task := range []struct{ id, accountID, status string }{
		{"old-queued", "old", "queued"}, {"old-running", "old", "running"},
		{"old-completed", "old", "completed"}, {"young-queued", "young-instance", "queued"},
	} {
		t344Exec(t, db, `INSERT INTO juhe_business.account_test_tasks
		  (id,account_id,account_name,protocol_code,protocol_version,request_system_account_id,request_role,
		   draft_account_encrypted,status,status_message,result_json,error_message,queued_at,created_at,updated_at)
		  VALUES ($1,$2,'private name','gpt','v1','sys','user','encrypted-draft',$3,'private status','private result','private error',now(),now(),now())`, task.id, task.accountID, task.status)
	}
	t344Exec(t, db, `UPDATE juhe_business.account_test_tasks SET finished_at='2026-11-01T00:00:00Z' WHERE id='old-completed'`)
	t344Exec(t, db, `UPDATE juhe_business.accounts SET authorization_instance_owner_system_account_id='sys' WHERE id IN ('old-instance','young-instance')`)
	store := &DeletedAccountStore{Business: &DB{DB: db}, Now: t344Now}
	ctx := context.Background()
	candidates, err := store.listCandidatesAfter(ctx, "2026-11-15T00:00:00.000Z", 20, nil)
	if err != nil || len(candidates) != 3 {
		t.Fatalf("到期候选 = %+v, err=%v", candidates, err)
	}
	t344Exec(t, db, `UPDATE juhe_business.accounts SET deleted_at=NULL WHERE id='revived'`)
	redacted, _, err := store.redactExpiredAccount(ctx, "revived", "2026-11-15T00:00:00.000Z", ISOOf(t344Now()))
	if err != nil || redacted {
		t.Fatalf("候选复活后不得清敏：redacted=%v err=%v", redacted, err)
	}
	summary, err := store.CleanupExpired(ctx)
	if err != nil || summary.RedactedAccounts != 2 || summary.Completed != 2 || summary.Failed != 0 || summary.DeletedRows != 2 {
		t.Fatalf("首次摘要 = %+v err=%v", summary, err)
	}
	var name, encrypted, mask, balance, status, owner, driver, face, created, deleted, cleared string
	var fingerprint, notes, proxy, healthModel, healthConnection, family, lastError, healthError sql.NullString
	err = db.QueryRowContext(ctx, `SELECT name,credentials_encrypted,credential_mask,balance_query_config_json,status,
	  system_account_id,connection_driver_code,protocol_face,created_at,deleted_at,deleted_data_cleared_at,
	  credential_fingerprint,notes,proxy_profile_id,health_check_supported_model_id,health_check_connection_id,family_id,last_error_message,last_health_check_error_message
	  FROM juhe_business.accounts WHERE id='old'`).Scan(&name, &encrypted, &mask, &balance, &status, &owner, &driver, &face, &created, &deleted, &cleared,
		&fingerprint, &notes, &proxy, &healthModel, &healthConnection, &family, &lastError, &healthError)
	if err != nil || name != "账户已删除" || encrypted != "" || mask != "" || balance != "{}" || status != "disabled" ||
		owner != "sys" || driver != "gpt" || face != "chat_completions" || created != "2026-01-01" || deleted != "2026-10-01T00:00:00.000Z" || cleared != ISOOf(t344Now()) ||
		fingerprint.Valid || notes.Valid || proxy.Valid || healthModel.Valid || healthConnection.Valid || family.Valid || lastError.Valid || healthError.Valid {
		t.Fatalf("清敏账户字段不符: name=%q encrypted=%q mask=%q balance=%q status=%q owner=%q driver=%q face=%q created=%q deleted=%q cleared=%q nulls=%v,%v,%v,%v,%v,%v,%v,%v err=%v",
			name, encrypted, mask, balance, status, owner, driver, face, created, deleted, cleared,
			fingerprint.Valid, notes.Valid, proxy.Valid, healthModel.Valid, healthConnection.Valid, family.Valid, lastError.Valid, healthError.Valid, err)
	}
	for _, table := range []string{"account_connections", "account_supported_models", "account_entry_mappings", "account_tag_bindings", "group_accounts", "account_proxy_leases", "account_lock_states", "account_quality_enforcements", "model_quality_schedules", "account_circuit_outbox", "account_circuit_incidents", "account_list_availability_projections", "account_list_availability_projection_index", "account_list_availability_projection_tags", "account_list_availability_runtime_overlays"} {
		if count := t344Count(t, db, fmt.Sprintf(`SELECT count(*) FROM juhe_business.%s WHERE account_id='old'`, table)); count != 0 {
			t.Fatalf("%s 旧账户残留 %d 行", table, count)
		}
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_endpoint_modes WHERE connection_id='old-connection'`); count != 0 {
		t.Fatalf("连接端点残留 %d 行", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_families WHERE id='family-1'`); count != 0 {
		t.Fatalf("空软删父族未删除：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id IN ('active','revived','young-instance') AND credentials_encrypted='cipher-secret' AND deleted_data_cleared_at IS NULL`); count != 3 {
		t.Fatalf("活跃、复活及未到期实例应保留原凭据：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='young-instance' AND authorization_instance_source_account_id='old' AND authorization_instance_authorization_id='auth-1'`); count != 1 {
		t.Fatalf("关联实例归属丢失：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='old-instance' AND credentials_encrypted='' AND deleted_data_cleared_at IS NOT NULL AND authorization_instance_source_account_id='old' AND authorization_instance_authorization_id='auth-old' AND authorization_instance_owner_system_account_id='sys'`); count != 1 {
		t.Fatalf("已到期实例应清敏并保留授权归属：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.resource_authorizations WHERE id IN ('auth-1','auth-old') AND status='revoked'`); count != 2 {
		t.Fatalf("撤销授权历史丢失：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_test_tasks
	  WHERE id IN ('old-queued','old-running') AND account_name='账户已删除' AND draft_account_encrypted IS NULL
	    AND status='canceled' AND cancel_requested AND finished_at=$1::timestamptz AND updated_at=$1::timestamptz
	    AND status_message IS NULL AND result_json IS NULL AND error_message IS NULL`, ISOOf(t344Now())); count != 2 {
		t.Fatalf("排队/执行中的目标手动测试应清敏并取消：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_test_tasks
	  WHERE id='old-completed' AND account_name='账户已删除' AND draft_account_encrypted IS NULL
	    AND status='completed' AND NOT cancel_requested AND finished_at='2026-11-01T00:00:00Z'::timestamptz
	    AND status_message IS NULL AND result_json IS NULL AND error_message IS NULL`); count != 1 {
		t.Fatalf("终态手动测试应保留状态并清敏：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_test_tasks
	  WHERE id='young-queued' AND account_name='private name' AND draft_account_encrypted='encrypted-draft'
	    AND status='queued' AND NOT cancel_requested AND status_message='private status'
	    AND result_json='private result' AND error_message='private error'`); count != 1 {
		t.Fatalf("未到期实例的手动测试不应变化：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_health_jobs_input_outbox WHERE account_id='old' AND event_kind='tombstone' AND last_error IS NULL`); count != 1 {
		t.Fatalf("墓碑屏障应保留且错误详情应清空：%d", count)
	}
	again, err := store.CleanupExpired(ctx)
	if err != nil || again.Attempted != 0 || again.Completed != 0 || again.RedactedAccounts != 0 {
		t.Fatalf("重复清理不应重做：%+v err=%v", again, err)
	}
}

// 故意让目标子表删除失败，证明账户密文、关联行、完成标记都回滚，且同批
// 其他目标仍提交；移除故障后再次运行可完成。
func TestT344RedactFailureRollbackPostgres(t *testing.T) {
	db := t344PG(t)
	t344SeedCommon(t, db)
	t344SeedAccount(t, db, "fail", "2026-10-01T00:00:00.000Z", nil, nil, nil)
	t344SeedAccount(t, db, "ok", "2026-10-02T00:00:00.000Z", nil, nil, nil)
	t344Exec(t, db, `INSERT INTO juhe_business.account_test_tasks
	  (id,account_id,account_name,protocol_code,protocol_version,request_system_account_id,request_role,
	   draft_account_encrypted,status,status_message,queued_at,created_at,updated_at)
	  VALUES ('failed-task','fail','private name','gpt','v1','sys','user','encrypted-draft','running','private status',now(),now(),now())`)
	t344Exec(t, db, `CREATE FUNCTION juhe_business.t344_fail_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	  IF OLD.account_id='fail' THEN RAISE EXCEPTION 't344 deliberate failure'; END IF; RETURN OLD; END $$`)
	t344Exec(t, db, `CREATE TRIGGER t344_fail_delete BEFORE DELETE ON juhe_business.group_accounts FOR EACH ROW EXECUTE FUNCTION juhe_business.t344_fail_delete()`)
	store := &DeletedAccountStore{Business: &DB{DB: db}, Now: t344Now}
	summary, err := store.CleanupExpired(context.Background())
	if err != nil || summary.Attempted != 2 || summary.Failed != 1 || summary.Completed != 1 || summary.RedactedAccounts != 1 || !strings.Contains(summary.LastTargetError, "t344 deliberate failure") {
		t.Fatalf("失败隔离摘要 = %+v err=%v", summary, err)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='fail' AND credentials_encrypted='cipher-secret' AND deleted_data_cleared_at IS NULL AND family_id IS NULL`); count != 1 {
		t.Fatalf("失败账户未完全回滚：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_test_tasks
	  WHERE id='failed-task' AND account_name='private name' AND draft_account_encrypted='encrypted-draft'
	    AND status='running' AND NOT cancel_requested AND status_message='private status' AND finished_at IS NULL`); count != 1 {
		t.Fatalf("失败目标的手动测试应回滚：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.group_accounts WHERE account_id='fail'`); count != 1 {
		t.Fatalf("失败账户关联行未回滚：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='ok' AND credentials_encrypted='' AND deleted_data_cleared_at IS NOT NULL`); count != 1 {
		t.Fatalf("同批其他目标未提交：%d", count)
	}
	t344Exec(t, db, `DROP TRIGGER t344_fail_delete ON juhe_business.group_accounts`)
	again, err := store.CleanupExpired(context.Background())
	if err != nil || again.Attempted != 1 || again.Completed != 1 || again.Failed != 0 || again.RedactedAccounts != 1 {
		t.Fatalf("失败后重试摘要 = %+v err=%v", again, err)
	}
}

// 3 月底的一个月等待期以 2 月末同一时间为截止；3 月初还未满等待期。
func TestT344RedactMonthEndBoundaryPostgres(t *testing.T) {
	db := t344PG(t)
	t344SeedCommon(t, db)
	t344SeedAccount(t, db, "at-boundary", "2027-02-28T12:34:56.000Z", nil, nil, nil)
	t344SeedAccount(t, db, "not-yet", "2027-03-01T12:34:56.000Z", nil, nil, nil)
	store := &DeletedAccountStore{Business: &DB{DB: db}, Now: func() time.Time {
		return time.Date(2027, 3, 31, 12, 34, 56, 0, time.UTC)
	}}
	summary, err := store.CleanupExpired(context.Background())
	if err != nil || summary.CutoffDeletedAt != "2027-02-28T12:34:56.000Z" || summary.Completed != 1 || summary.RedactedAccounts != 1 {
		t.Fatalf("月末截止摘要 = %+v err=%v", summary, err)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='at-boundary' AND credentials_encrypted='' AND deleted_data_cleared_at IS NOT NULL`); count != 1 {
		t.Fatalf("截止当刻账户应清敏：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='not-yet' AND credentials_encrypted='cipher-secret' AND deleted_data_cleared_at IS NULL`); count != 1 {
		t.Fatalf("未到等待期账户应保留：%d", count)
	}
}

// 连续 20 个事务均失败时，下一页仍能清理第 21 个账户；失败者均保留待重试。
func TestT344RedactPaginationPostgres(t *testing.T) {
	db := t344PG(t)
	t344SeedCommon(t, db)
	for i := 0; i < 21; i++ {
		id := fmt.Sprintf("fail-%02d", i)
		if i == 20 {
			id = "success"
		}
		t344Exec(t, db, `INSERT INTO juhe_business.accounts
		  (id,system_account_id,connection_driver_code,name,status,credentials_encrypted,capability_domain,protocol_face,deleted_at,created_at,updated_at)
		  VALUES ($1,'sys','gpt','secret','disabled','cipher','chat','chat_completions','2026-10-01T00:00:00.000Z','2026-01-01','2026-01-01')`, id)
		t344Exec(t, db, `INSERT INTO juhe_business.group_accounts (system_account_id,group_id,account_id,created_at,updated_at) VALUES ('sys','group-1',$1,'2026-01-01','2026-01-01')`, id)
	}
	t344Exec(t, db, `CREATE FUNCTION juhe_business.t344_fail_page() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	  IF OLD.account_id LIKE 'fail-%' THEN RAISE EXCEPTION 't344 page failure'; END IF; RETURN OLD; END $$`)
	t344Exec(t, db, `CREATE TRIGGER t344_fail_page BEFORE DELETE ON juhe_business.group_accounts FOR EACH ROW EXECUTE FUNCTION juhe_business.t344_fail_page()`)
	store := &DeletedAccountStore{Business: &DB{DB: db}, Now: t344Now}
	summary, err := store.CleanupExpired(context.Background())
	if err != nil || summary.Attempted != 21 || summary.Failed != 20 || summary.Completed != 1 || summary.RedactedAccounts != 1 {
		t.Fatalf("翻页摘要 = %+v err=%v", summary, err)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id LIKE 'fail-%' AND credentials_encrypted='cipher' AND deleted_data_cleared_at IS NULL`); count != 20 {
		t.Fatalf("失败目标应全部回滚：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='success' AND credentials_encrypted='' AND deleted_data_cleared_at IS NOT NULL`); count != 1 {
		t.Fatalf("后续账户应成功清敏：%d", count)
	}
}

// 默认 search_path 不含 juhe_business：孤儿清扫也要正常递增版本、发布墓碑。
func TestT344OrphanSweepQualifiedOutboxPostgres(t *testing.T) {
	db := t344PG(t)
	t344SeedCommon(t, db)
	t344SeedAccount(t, db, "source", "2026-10-01T00:00:00.000Z", nil, nil, nil)
	t344Exec(t, db, `INSERT INTO juhe_business.resource_authorizations
	  (id,resource_type,resource_id,resource_owner_system_account_id,grantee_system_account_id,status,created_by,created_at,updated_at)
	  VALUES ('orphan-auth','account','source','sys','sys','active','sys','2026-01-01','2026-01-01')`)
	t344SeedAccount(t, db, "orphan", nil, nil, "source", "orphan-auth")
	t344Exec(t, db, `INSERT INTO juhe_business.account_health_jobs_input_versions (account_id,current_version,reserved_at) VALUES ('orphan',4,'2026-01-01')`)
	store := &DeletedAccountStore{Business: &DB{DB: db}, Now: t344Now}
	ids, err := store.orphanSweep(context.Background(), 20)
	if err != nil || len(ids) != 1 || ids[0] != "orphan" {
		t.Fatalf("孤儿扫尾 = %v err=%v", ids, err)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.accounts WHERE id='orphan' AND deleted_at=$1 AND credentials_encrypted='cipher-secret' AND deleted_data_cleared_at IS NULL`, ISOOf(t344Now())); count != 1 {
		t.Fatalf("孤儿应软删但尚未到清敏期：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.resource_authorizations WHERE id='orphan-auth' AND status='revoked'`); count != 1 {
		t.Fatalf("孤儿授权应撤销：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_health_jobs_input_versions WHERE account_id='orphan' AND current_version=5`); count != 1 {
		t.Fatalf("健康输入版本应递增：%d", count)
	}
	if count := t344Count(t, db, `SELECT count(*) FROM juhe_business.account_health_jobs_input_outbox WHERE account_id='orphan' AND input_version=5 AND event_kind='tombstone' AND reason='account_deleted'`); count != 1 {
		t.Fatalf("墓碑应在业务 schema 中写入：%d", count)
	}
}
