package cleanuprepo

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 已删除账户清敏的语义测试：PG 录制驱动覆盖孤儿授权实例扫尾、
// 授权回收、tombstone outbox 与清敏事务边界。

func TestOrphanSweepPostgres(t *testing.T) {
	rec := newPGRecorder()
	business := openRecorderPG(rec)
	bumper := &fakeAccountStateBumper{}
	store := &DeletedAccountStore{Business: business, Now: kitNow, StateVersion: bumper}
	rec.script("SELECT accounts.id, accounts.system_account_id", []string{
		"id", "system_account_id", "authorization_instance_authorization_id",
		"authorization_instance_source_account_id", "deleted_at",
		"source_deleted_at", "resource_deleted_at",
	}, [][]driver.Value{
		{"acc-inst", "sys-1", "auth-7", "acc-src", nil, "2026-06-01T00:00:00.000Z", "2026-06-01T00:00:00.000Z"},
	})
	rec.script("SELECT resource_type, resource_id", []string{"resource_type", "resource_id"},
		[][]driver.Value{{"account", "acc-src"}})
	rec.script("WHERE resource_type = 'account' AND resource_id", []string{"id"}, [][]driver.Value{{"auth-7"}})
	// 注意：PG 路径经 Bind 改写为 $n，脚本匹配键不能包含字面 `?`。
	rec.script("SELECT id FROM juhe_business.accounts WHERE deleted_at", []string{"id"}, [][]driver.Value{{"acc-inst"}})
	rec.script("connection_driver_code IN", []string{"id", "config_revision", "dispatch_revision"},
		[][]driver.Value{{"acc-inst", int64(4), int64(6)}})

	orphaned, err := store.orphanSweepPostgres(context.Background(), 10)
	if err != nil {
		t.Fatalf("orphanSweepPostgres: %v", err)
	}
	if len(orphaned) != 1 || orphaned[0] != "acc-inst" {
		t.Fatalf("orphaned = %v", orphaned)
	}
	if len(bumper.ids) != 1 || bumper.ids[0] != "acc-inst" {
		t.Fatalf("state bumps = %v, want [acc-inst]", bumper.ids)
	}
	statements := rec.all()
	// revoke 链：实例授权回收（sources + authorizations UPDATE）必须在事务内。
	var sourcesUpdate, authorizationsUpdate, outboxInsert *recordedStatement
	for index := range statements {
		statement := statements[index]
		switch {
		case strings.Contains(statement.query, "UPDATE juhe_business.resource_authorization_sources") &&
			strings.Contains(statement.query, "account_deleted"):
			sourcesUpdate = &statements[index]
		case strings.Contains(statement.query, "UPDATE juhe_business.resource_authorizations") &&
			strings.Contains(statement.query, "revoked_reason"):
			authorizationsUpdate = &statements[index]
		case strings.Contains(statement.query, "INSERT INTO juhe_business.account_health_jobs_input_outbox"):
			outboxInsert = &statements[index]
		}
	}
	if sourcesUpdate == nil || authorizationsUpdate == nil || outboxInsert == nil {
		t.Fatalf("缺少 revoke/outbox 语句：\n%v\n%v\n%v", sourcesUpdate, authorizationsUpdate, outboxInsert)
	}
	if sourcesUpdate.tx != 1 || authorizationsUpdate.tx != 1 {
		t.Fatalf("revoke 语句应在事务内执行")
	}
	// tombstone outbox：input_version=1（无既有版本行），kind/reason 为 SQL 字面量。
	if fmt.Sprintf("%v", outboxInsert.args[1]) != "acc-inst" ||
		fmt.Sprintf("%v", outboxInsert.args[2]) != "1" ||
		fmt.Sprintf("%v", outboxInsert.args[3]) != "4" || fmt.Sprintf("%v", outboxInsert.args[4]) != "6" {
		t.Fatalf("outbox 参数 = %v", outboxInsert.args)
	}
	if !strings.Contains(outboxInsert.query, "'tombstone'") || !strings.Contains(outboxInsert.query, "'account_deleted'") {
		t.Fatalf("outbox 语句缺少字面 kind/reason：\n%s", outboxInsert.query)
	}
	// 实例账户逻辑删除 + tags 清理语句存在。
	joined := make([]string, 0, len(statements))
	for _, statement := range statements {
		joined = append(joined, statement.query)
	}
	allText := strings.Join(joined, "\n")
	for _, needle := range []string{
		"UPDATE juhe_business.accounts",
		"DELETE FROM juhe_business.account_tag_bindings",
		"UPDATE juhe_business.resource_authorization_grants",
		"request_quota_hourly_window_scope_bindings",
		// J1 自本批起承载 volcengine/qwen 对话形态：删除清理的 tombstone
		// SELECT 必须把这两个真实厂商纳入健康投影。
		"'volcengine', 'qwen'",
	} {
		if !strings.Contains(allText, needle) {
			t.Fatalf("缺少语句：%s", needle)
		}
	}
	if rec.begins != 1 || rec.commits != 1 {
		t.Fatalf("事务数 begins=%d commits=%d, 期望单孤儿一个事务", rec.begins, rec.commits)
	}

	// 空孤儿集 → 空列表且无事务。
	emptyRec := newPGRecorder()
	emptyStore := &DeletedAccountStore{Business: openRecorderPG(emptyRec), Now: kitNow}
	orphaned, err = emptyStore.orphanSweepPostgres(context.Background(), 10)
	if err != nil || len(orphaned) != 0 {
		t.Fatalf("空孤儿集 = %v, %v", orphaned, err)
	}
	if emptyRec.begins != 0 {
		t.Fatalf("空孤儿集不应开启事务")
	}
}

func TestRevokeAuthorizationInstancePostgres(t *testing.T) {
	rec := newPGRecorder()
	business := openRecorderPG(rec)
	store := &DeletedAccountStore{Business: business, Now: kitNow}
	tx, err := business.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.revokeAuthorizationInstancePostgres(context.Background(), tx, "", "sys_admin", kitUpdatedAt); err != nil {
		t.Fatalf("空授权 ID 应直通：%v", err)
	}
	if len(rec.all()) != 0 {
		t.Fatalf("空授权 ID 不应产生语句")
	}
	rec.script("SELECT resource_type, resource_id", []string{"resource_type", "resource_id"},
		[][]driver.Value{{"group", "grp-1"}})
	if err := store.revokeAuthorizationInstancePostgres(context.Background(), tx, "auth-8", "sys_admin", kitUpdatedAt); err != nil {
		t.Fatalf("revokeAuthorizationInstancePostgres: %v", err)
	}
	statements := rec.all()
	revokedStatements := 0
	for _, statement := range statements {
		if strings.Contains(statement.query, "UPDATE juhe_business.resource_authorization_sources") {
			revokedStatements++
		}
		if strings.Contains(statement.query, "UPDATE juhe_business.resource_authorizations") &&
			strings.Contains(statement.query, "WHERE id = $3") {
			revokedStatements++
			// 回收 actor 参数。
			if fmt.Sprintf("%v", statement.args[1]) != "sys_admin" {
				t.Fatalf("revoked_by 参数 = %v", statement.args)
			}
		}
	}
	if revokedStatements != 2 {
		t.Fatalf("sources/authorizations UPDATE 数 = %d, 期望 2", revokedStatements)
	}
	for _, statement := range statements {
		if strings.Contains(statement.query, "resource_authorization_grants") {
			t.Fatalf("非 account 资源不应触发 grants 回收：%s", statement.query)
		}
	}
}

func TestEnqueueTombstoneOutboxTx(t *testing.T) {
	rec := newPGRecorder()
	business := openRecorderPG(rec)
	tx, err := business.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := enqueueTombstoneOutboxTx(context.Background(), tx, business, " ", 1, 2, kitUpdatedAt); err == nil {
		t.Fatalf("空账户 ID 应报错")
	}
	rec.script("SELECT current_version", []string{"current_version"}, [][]driver.Value{{int64(3)}})
	if err := enqueueTombstoneOutboxTx(context.Background(), tx, business, "acc-9", 1, 2, kitUpdatedAt); err != nil {
		t.Fatalf("enqueueTombstoneOutboxTx: %v", err)
	}
	var versionUpdate, outboxInsert *recordedStatement
	for index := range rec.statements {
		statement := rec.statements[index]
		switch {
		case strings.Contains(statement.query, "UPDATE juhe_business.account_health_jobs_input_versions"):
			versionUpdate = &rec.statements[index]
		case strings.Contains(statement.query, "INSERT INTO juhe_business.account_health_jobs_input_outbox"):
			outboxInsert = &rec.statements[index]
		}
	}
	if versionUpdate == nil || outboxInsert == nil {
		t.Fatalf("缺少版本 UPDATE/outbox INSERT：%v %v", versionUpdate, outboxInsert)
	}
	if fmt.Sprintf("%v", versionUpdate.args[0]) != "4" {
		t.Fatalf("nextVersion = %v, 期望 4", versionUpdate.args[0])
	}
	if fmt.Sprintf("%v", outboxInsert.args[2]) != "4" || fmt.Sprintf("%v", outboxInsert.args[3]) != "1" ||
		fmt.Sprintf("%v", outboxInsert.args[4]) != "2" {
		t.Fatalf("outbox 参数 = %v", outboxInsert.args)
	}
}

func TestDeletedAccountOneMonthCutoff(t *testing.T) {
	for _, tc := range []struct{ now, want string }{
		{"2027-03-31T12:34:56.789Z", "2027-02-28T12:34:56.789Z"},
		{"2028-03-31T12:34:56.789Z", "2028-02-29T12:34:56.789Z"},
		{"2027-05-31T12:34:56.789Z", "2027-04-30T12:34:56.789Z"},
		{"2027-01-31T12:34:56.789Z", "2026-12-31T12:34:56.789Z"},
		{"2027-03-15T12:34:56.789Z", "2027-02-15T12:34:56.789Z"},
	} {
		t.Run(tc.now, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339Nano, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if got := ISOOf(deletedAccountCutoff(now)); got != tc.want {
				t.Fatalf("上月截止 = %s, 想要 %s", got, tc.want)
			}
		})
	}
}

func TestRedactExpiredAccountStatementOrderPostgres(t *testing.T) {
	rec := newPGRecorder()
	store := &DeletedAccountStore{Business: openRecorderPG(rec)}
	rec.script("FOR UPDATE", []string{"id"}, [][]driver.Value{{"acc-root"}})
	redacted, bindings, err := store.redactExpiredAccount(context.Background(), "acc-root", "2026-05-01", kitUpdatedAt)
	if err != nil || !redacted || bindings != 1 {
		t.Fatalf("清敏结果 redacted=%v bindings=%d err=%v", redacted, bindings, err)
	}
	statements := rec.all()
	wantSequence := []string{
		"FOR UPDATE",
		"UPDATE juhe_business.accounts SET",
		"UPDATE juhe_business.account_test_tasks SET",
		"DELETE FROM juhe_business.group_accounts",
		"DELETE FROM juhe_business.account_entry_mappings",
		"DELETE FROM juhe_business.account_supported_models",
		"DELETE FROM juhe_business.account_connections",
		"DELETE FROM juhe_business.account_tag_bindings",
		"DELETE FROM juhe_business.account_proxy_leases",
		"DELETE FROM juhe_business.account_lock_states",
		"DELETE FROM juhe_business.account_quality_enforcements",
		"DELETE FROM juhe_business.model_quality_schedules",
		"DELETE FROM juhe_business.account_circuit_outbox",
		"DELETE FROM juhe_business.account_circuit_incidents",
		"DELETE FROM juhe_business.account_list_availability_projections",
		"DELETE FROM juhe_business.account_list_availability_runtime_overlays",
		"UPDATE juhe_business.account_health_jobs_input_outbox SET last_error = NULL",
	}
	cursor := 0
	for _, want := range wantSequence {
		found := -1
		for i := cursor; i < len(statements); i++ {
			if strings.Contains(statements[i].query, want) {
				found = i
				break
			}
		}
		if found < 0 {
			t.Fatalf("语句顺序缺失（自 %d 起）：%q；实际：%+v", cursor, want, statements)
		}
		if statements[found].tx != 1 {
			t.Fatalf("语句不在同一事务内：%s", statements[found].query)
		}
		cursor = found + 1
	}
	if rec.begins != 1 || rec.commits != 1 || rec.rollbacks != 0 {
		t.Fatalf("事务数 begins=%d commits=%d rollbacks=%d", rec.begins, rec.commits, rec.rollbacks)
	}
	for _, statement := range statements {
		for _, forbidden := range []string{"DELETE FROM juhe_business.accounts", "juhe_usage.", "juhe_stats.", "juhe_dataset."} {
			if strings.Contains(statement.query, forbidden) {
				t.Fatalf("清敏不应执行 %q: %s", forbidden, statement.query)
			}
		}
	}
}

func TestRedactExpiredAccountRechecksAndRollsBack(t *testing.T) {
	t.Run("候选已失效", func(t *testing.T) {
		rec := newPGRecorder()
		store := &DeletedAccountStore{Business: openRecorderPG(rec)}
		redacted, bindings, err := store.redactExpiredAccount(context.Background(), "revived", "2026-05-01", kitUpdatedAt)
		if err != nil || redacted || bindings != 0 || rec.rollbacks != 1 || rec.commits != 0 {
			t.Fatalf("候选失效结果 redacted=%v bindings=%d err=%v commits=%d rollbacks=%d", redacted, bindings, err, rec.commits, rec.rollbacks)
		}
		if len(rec.all()) != 1 {
			t.Fatalf("候选失效后仍写入：%+v", rec.all())
		}
	})
	t.Run("子表删除失败", func(t *testing.T) {
		rec := newPGRecorder()
		rec.script("FOR UPDATE", []string{"id"}, [][]driver.Value{{"acc-root"}})
		store := &DeletedAccountStore{Business: openKitFailingRecorderPG(rec, "DELETE FROM juhe_business.account_supported_models")}
		redacted, bindings, err := store.redactExpiredAccount(context.Background(), "acc-root", "2026-05-01", kitUpdatedAt)
		if err == nil || !strings.Contains(err.Error(), "注入失败") || redacted || bindings != 0 || rec.rollbacks != 1 || rec.commits != 0 {
			t.Fatalf("失败结果 redacted=%v bindings=%d err=%v commits=%d rollbacks=%d", redacted, bindings, err, rec.commits, rec.rollbacks)
		}
	})
}

func TestCleanupExpiredRedactsWithoutHistoryStores(t *testing.T) {
	rec := newPGRecorder()
	rec.script("ORDER BY deleted_at ASC, updated_at ASC, id ASC", []string{"id"}, [][]driver.Value{{"acc-1"}})
	rec.script("FOR UPDATE", []string{"id"}, [][]driver.Value{{"acc-1"}})
	store := &DeletedAccountStore{Business: openRecorderPG(rec), Now: kitNow}
	summary, err := store.CleanupExpired(context.Background())
	if err != nil || summary.Attempted != 1 || summary.Completed != 1 || summary.RedactedAccounts != 1 ||
		summary.Failed != 0 || summary.Deferred != 0 || summary.DeletedRows != 1 || summary.PhysicallyDeletedGroupBindings != 1 {
		t.Fatalf("清敏摘要 = %+v, err=%v", summary, err)
	}
	for _, statement := range rec.all() {
		if strings.Contains(statement.query, "juhe_usage.") || strings.Contains(statement.query, "juhe_dataset.") || strings.Contains(statement.query, "juhe_stats.") {
			t.Fatalf("清敏不应访问历史库：%s", statement.query)
		}
	}
}

type fakeAccountStateBumper struct {
	ids []string
}

func (f *fakeAccountStateBumper) BumpAccountState(_ context.Context, accountID string) error {
	f.ids = append(f.ids, accountID)
	return nil
}
