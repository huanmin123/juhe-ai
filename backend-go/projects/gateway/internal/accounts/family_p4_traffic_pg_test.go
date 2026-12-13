package accounts

// 父子账户 P4 整族流量迁移定向 PG 回归：目标必须是独立账户；运行时迁移器
// 按子账户逐个交接并汇总会话数，不得静默丢弃。

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type familyTrafficCountingMigrator struct {
	calls   int
	perCall int
}

func (m *familyTrafficCountingMigrator) MigrateOpenAIAccountTrafficRuntime(context.Context, TrafficRuntimeMigrationInput) (int, error) {
	m.calls++
	return m.perCall, nil
}

func TestFamilyP4TrafficMigrationRuntimeAndTargetPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	base := familyCreateTestInput(adminID, "P4迁移族", []string{"sk-p4-mig-a", "sk-p4-mig-b"})
	input := base.Members[0]
	input.Name = base.Name
	input.BaseURL = base.BaseURL
	input.GroupID = &base.GroupID
	created, err := env.store.CreateBatchFamily(ctx, input, []string{"sk-p4-mig-a", "sk-p4-mig-b"}, scope)
	if err != nil {
		t.Fatalf("CreateBatchFamily 失败：%v", err)
	}
	if created.Family == nil || len(created.Accounts) != 2 {
		t.Fatalf("父子创建结果不完整：%+v", created)
	}

	// 独立目标账户：同系统账户、同分组、active 可调度。
	env.seedAccount(t, "acc-p4-mig-target", adminID, "P4 迁移目标", "active")
	env.exec(t, `INSERT INTO group_accounts (system_account_id, group_id, account_id, enabled, created_at, updated_at)
		VALUES (?, ?, 'acc-p4-mig-target', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		adminID, base.GroupID)

	migrator := &familyTrafficCountingMigrator{perCall: 3}
	env.store.SetTrafficRuntimeMigrator(migrator)
	code, payload := env.do(t, http.MethodPost,
		"/__aisys__/api/account-families/"+created.Family.ID+"/traffic-migration",
		`{"targetAccountId":"acc-p4-mig-target","sourceStatus":"unchanged"}`)
	if code != http.StatusOK {
		t.Fatalf("整族迁移应 200：%d %v", code, payload)
	}
	data, _ := payload["data"].(map[string]any)
	if data == nil || data["migratedCount"] != float64(2) || data["skippedCount"] != float64(0) {
		t.Fatalf("整族迁移计数错误：%v", payload)
	}
	if data["migratedSessionCount"] != float64(6) {
		t.Fatalf("运行时迁移会话数未汇总：%v", data)
	}
	if migrator.calls != 2 {
		t.Fatalf("运行时迁移器调用次数 = %d，want 2（每个可调度子账户一次）", migrator.calls)
	}

	// 目标不能是族内子账户：必须在任何成员写入前拒绝。
	_, err = env.store.MigrateFamilyTraffic(ctx, scope, created.Family.ID, TrafficMigrationInput{
		TargetAccountID: created.Accounts[0].ID,
		SourceStatus:    trafficSourceUnchanged,
	})
	var failure *trafficMigrationFailure
	if !errors.As(err, &failure) || !strings.Contains(failure.message, "独立账户") {
		t.Fatalf("族内子账户目标必须拒绝：%v", err)
	}
	if migrator.calls != 2 {
		t.Fatalf("目标校验失败不得触发运行时迁移：calls=%d", migrator.calls)
	}
}

// TestFamilyP4TrafficMigrationAtomicRollbackPG：整族迁出在单个事务内改写全部
// 子账户源状态；任一写入失败（此处注入父行修订号写入异常）整批回滚，不留部分
// 子账户已改写的中间态（设计 §13.5）。
func TestFamilyP4TrafficMigrationAtomicRollbackPG(t *testing.T) {
	env := newTestEnv(t)
	adminID := env.login(t, "root", "root-pass", "super_admin")
	env.seedProviderAndDefaultGroup(t, adminID)
	scope := AccessScope{ViewerID: adminID, IsAdmin: true}
	ctx := context.Background()

	base := familyCreateTestInput(adminID, "P4原子迁移族", []string{"sk-p4-atomic-a", "sk-p4-atomic-b"})
	input := base.Members[0]
	input.Name = base.Name
	input.BaseURL = base.BaseURL
	input.GroupID = &base.GroupID
	created, err := env.store.CreateBatchFamily(ctx, input, []string{"sk-p4-atomic-a", "sk-p4-atomic-b"}, scope)
	if err != nil || created.Family == nil || len(created.Accounts) != 2 {
		t.Fatalf("CreateBatchFamily 失败：%+v %v", created, err)
	}

	env.seedAccount(t, "acc-p4-atomic-target", adminID, "P4 原子迁移目标", "active")
	env.exec(t, `INSERT INTO group_accounts (system_account_id, group_id, account_id, enabled, created_at, updated_at)
		VALUES (?, ?, 'acc-p4-atomic-target', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		adminID, base.GroupID)

	revisionBefore := created.Family.ConfigRevision
	childStatuses := func() []string {
		statuses := make([]string, 0, 2)
		for _, account := range created.Accounts {
			statuses = append(statuses, env.queryCell(t, `SELECT status FROM juhe_business.accounts WHERE id = ?`, account.ID))
		}
		return statuses
	}

	// 注入父行修订号写入失败：子账户 UPDATE 已执行，但父行 UPDATE 抛错，整个事务
	// 必须回滚到迁移前状态。
	env.exec(t, `CREATE OR REPLACE FUNCTION juhe_business.fail_family_revision() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'injected family revision failure';
		END;
		$$ LANGUAGE plpgsql`)
	env.exec(t, `CREATE TRIGGER fail_family_revision BEFORE UPDATE ON juhe_business.account_families
		FOR EACH ROW EXECUTE FUNCTION juhe_business.fail_family_revision()`)

	_, err = env.store.MigrateFamilyTraffic(ctx, scope, created.Family.ID, TrafficMigrationInput{
		TargetAccountID: "acc-p4-atomic-target",
		SourceStatus:    trafficSourceDisabled,
	})
	if err == nil || !strings.Contains(err.Error(), "injected family revision failure") {
		t.Fatalf("父行写入失败必须返回原始错误：%v", err)
	}
	for _, status := range childStatuses() {
		if status != "active" {
			t.Fatalf("整批回滚后子账户状态必须保持 active：%v", childStatuses())
		}
	}
	if got := env.queryCell(t, `SELECT config_revision::text FROM juhe_business.account_families WHERE id = ?`, created.Family.ID); got != strconv.FormatInt(revisionBefore, 10) {
		t.Fatalf("整批回滚后父修订号不得推进：got %s want %d", got, revisionBefore)
	}

	env.exec(t, `DROP TRIGGER fail_family_revision ON juhe_business.account_families`)
	env.exec(t, `DROP FUNCTION juhe_business.fail_family_revision()`)

	result, err := env.store.MigrateFamilyTraffic(ctx, scope, created.Family.ID, TrafficMigrationInput{
		TargetAccountID: "acc-p4-atomic-target",
		SourceStatus:    trafficSourceDisabled,
	})
	if err != nil {
		t.Fatalf("去除故障后整族迁移应成功：%v", err)
	}
	if result.MigratedCount != 2 || result.SkippedCount != 0 || result.ConfigRevision != revisionBefore+1 {
		t.Fatalf("整族迁移汇总错误：%+v", result)
	}
	for _, status := range childStatuses() {
		if status != "disabled" {
			t.Fatalf("整族迁移后全部子账户应 disabled：%v", childStatuses())
		}
	}
}
