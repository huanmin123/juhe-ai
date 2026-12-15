package main

import (
	"context"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/retention"
)

// 通过生产装配的定时闭包和旧内存消息入口执行，确保新一轮清敏不再生成
// 历史清理任务，旧任务也只移除各自的目标。全部数据位于 pgtestkit 隔离库。
func TestT344WiredAccountCleanupPreservesHistory(t *testing.T) {
	db, pgURL := wgCmdKitDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	exec := func(statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// 只补充这条链需要的表，不扩大所有组合根用例的建库范围。
	const base = "../../../../projects/maintenance/internal/schema/pg_schema_"
	extra := []string{"account_test_tasks", "account_entry_mappings", "account_tag_bindings", "account_lock_states", "account_quality_enforcements", "model_quality_schedules", "account_circuit_incidents", "account_families"}
	ddl := wgCmdExtractTableDDL(t, base+"business_tables.go", extra)
	for _, table := range extra {
		exec("SET search_path = juhe_business; " + ddl[table])
	}
	const targets = "account_record_cleanup_targets"
	exec("SET search_path = juhe_dataset; " + wgCmdExtractTableDDL(t, base+"dataset.go", []string{targets})[targets])
	exec(`INSERT INTO juhe_business.accounts
  (id,system_account_id,connection_driver_code,capability_domain,protocol_face,name,status,credentials_encrypted,created_at,updated_at,deleted_at)
  VALUES ('expired','sys_admin','gpt','chat','responses','old','disabled','fixture','2000-01-01','2000-01-01','2000-01-01')`)
	exec(`INSERT INTO juhe_dataset.account_record_cleanup_targets (account_id,system_account_id,created_at,updated_at)
  VALUES ('legacy-message','sys_admin','2000-01-01','2000-01-01'),('legacy-retry','sys_admin','2000-01-01','2000-01-01')`)
	exec(`ALTER TABLE juhe_usage.usage_records ADD COLUMN account_id text;
  INSERT INTO juhe_usage.usage_records(id,created_at,account_id) VALUES ('usage','2000-01-01','expired');
  INSERT INTO juhe_stats.usage_stats_totals(system_account_id,scope_type,scope_id,request_count,input_tokens,updated_at)
  VALUES ('sys_admin','caller_account','expired',7,123,'2000-01-01')`)
	assembly := w16jNewSilentAssembly(t, workerConfig{PostgresURL: pgURL, PostgresMaxOpenConns: 10, PostgresMaxIdleConns: 3, Secret: "fixture"})
	if err := assembly.wireRetentionFamily(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(label, query string) {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, query).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s: ok=%t err=%v", label, ok, err)
		}
	}
	if err := w16jRunTask(t, assembly, "expired-deleted-account-cleanup", ctx); err != nil {
		t.Fatal(err)
	}
	check("清敏成功", `SELECT deleted_at IS NOT NULL AND deleted_data_cleared_at IS NOT NULL AND credentials_encrypted='' AND schedulable=0 FROM juhe_business.accounts WHERE id='expired'`)
	check("只剩两个旧目标", `SELECT count(*)=2 AND bool_and(account_id<>'expired') FROM juhe_dataset.account_record_cleanup_targets`)
	if n := assembly.retention.queue.size(); n != 0 {
		t.Fatalf("新增内存清理任务 %d", n)
	}
	for i := 0; i < 2; i++ {
		_, err := assembly.retention.runMaintenanceOnce(ctx, retention.RecordMaintenanceJob{
			Type: retention.JobTypeAccountRelatedCleanup, AccountID: "legacy-message", SystemAccountID: "sys_admin", RelatedAccountIDs: []string{"expired"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check("旧消息按目标幂等退役", `SELECT count(*)=1 AND min(account_id)='legacy-retry' FROM juhe_dataset.account_record_cleanup_targets`)
	if err := w16jRunTask(t, assembly, "account-record-cleanup-retry", ctx); err != nil {
		t.Fatal(err)
	}
	check("旧目标重试退役", `SELECT count(*)=0 FROM juhe_dataset.account_record_cleanup_targets`)
	check("明细保留", `SELECT count(*)=1 FROM juhe_usage.usage_records WHERE account_id='expired'`)
	check("请求量与 Token 保留", `SELECT request_count=7 AND input_tokens=123 FROM juhe_stats.usage_stats_totals WHERE scope_id='expired'`)
}
