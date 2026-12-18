package directproxymigration

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

// assertRev51TriggerFunctionDefs 在已连接库上执行逐函数 functiondef 断言：
//   - accounts UPDATE 语句触发器不含旧 accounts 直连列引用；
//   - proxy-profile 脏标记触发器不含 accounts 直连分支且保留池成员分支；
//   - 其余函数不做裸子串否定断言。
func assertRev51TriggerFunctionDefs(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	updateDefs := queryFunctionDefs(t, ctx, db, accountsUpdateDirtyTriggerFunction)
	if len(updateDefs) == 0 {
		t.Fatalf("缺少函数 %s", accountsUpdateDirtyTriggerFunction)
	}
	for _, def := range updateDefs {
		for _, token := range []string{
			"new_accounts." + legacyDirectProxyColumn,
			"old_accounts." + legacyDirectProxyColumn,
			"accounts." + legacyDirectProxyColumn,
		} {
			if strings.Contains(def, token) {
				t.Fatalf("%s 定义仍含旧直连列引用 %s:\n%s", accountsUpdateDirtyTriggerFunction, token, def)
			}
		}
	}
	profileDefs := queryFunctionDefs(t, ctx, db, proxyProfileDirtyTriggerFunction)
	if len(profileDefs) == 0 {
		t.Fatalf("缺少函数 %s", proxyProfileDirtyTriggerFunction)
	}
	for _, def := range profileDefs {
		if strings.Contains(def, "accounts."+legacyDirectProxyColumn) {
			t.Fatalf("%s 定义仍含 accounts 直连分支:\n%s", proxyProfileDirtyTriggerFunction, def)
		}
		if !strings.Contains(def, "proxy_pool_members."+legacyDirectProxyColumn) {
			t.Fatalf("%s 定义缺少 proxy_pool_members.%s 池成员分支:\n%s",
				proxyProfileDirtyTriggerFunction, legacyDirectProxyColumn, def)
		}
	}
}

// TestRev51FreshPathPG 验证 fresh 库（EnsurePostgres 后列本就不存在）的
// Satisfied/Apply/Verify、触发器收敛、实际账户 UPDATE 可写性与形状不变。
func TestRev51FreshPathPG(t *testing.T) {
	pgtestkitSkip(t)
	td := newFreshPGTestDB(t)
	ctx := context.Background()
	db := td.DB
	digestBefore, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("fresh 形状摘要失败: %v", err)
	}
	if satisfied, err := Rev51Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("fresh 库 Rev51Satisfied = (%v, %v), want (true, nil)", satisfied, err)
	}
	// fresh 列不存在仍必须重装触发器（D7 fresh 路径确定性），不得跳过。
	detail, err := Rev51Apply(ctx, db)
	if err != nil {
		t.Fatalf("fresh 库 Rev51Apply 失败: %v", err)
	}
	if !detail.TriggersRefreshed {
		t.Fatalf("fresh 库 Rev51Apply 应重装触发器: %+v", detail)
	}
	if err := Rev51Verify(ctx, db); err != nil {
		t.Fatalf("fresh 库 Rev51Verify 失败: %v", err)
	}
	assertRev51TriggerFunctionDefs(t, ctx, db)
	digestAfter, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("fresh 重装后形状摘要失败: %v", err)
	}
	if digestBefore != digestAfter {
		t.Fatalf("fresh 库 Rev51Apply 不应改变形状摘要:\nbefore=%s\nafter=%s", digestBefore, digestAfter)
	}
	// 实际账户 UPDATE 不报 42703；proxy_profiles 更新走池成员分支可用。
	seedSystemAccount(t, ctx, db, "sys_fresh")
	seedProxyProfile(t, ctx, db, "prof_fresh", "sys_fresh", "fresh 代理")
	seedFreshAccount(t, ctx, db, "acc_fresh", "sys_fresh", "fresh 账户")
	mustExec(t, ctx, db, `UPDATE juhe_business.accounts SET notes = 'fresh-update' WHERE id = 'acc_fresh'`)
	mustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles SET name = 'fresh 代理-改名' WHERE id = 'prof_fresh'`)
	// fresh 库 rev50 双态 Satisfied 走列不存在分支；Verify 终态不变式通过。
	if satisfied, err := Rev50Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("fresh 库 Rev50Satisfied = (%v, %v), want (true, nil)", satisfied, err)
	}
	if err := Rev50Verify(ctx, db); err != nil {
		t.Fatalf("fresh 库 Rev50Verify 失败: %v", err)
	}
}

// TestRev51FreshUpgradeConvergencePG 验证带旧直连列/CHECK/外键/索引/旧触发器
// 的升级夹具经 rev51 单事务收敛后，形状摘要与 fresh 库逐表一致；随后逐函数
// functiondef 断言、实际账户 UPDATE 与 proxy_profiles 更新均可用，且重跑幂等。
func TestRev51FreshUpgradeConvergencePG(t *testing.T) {
	pgtestkitSkip(t)
	ctx := context.Background()
	fresh := newFreshPGTestDB(t)
	upgraded := newLegacyPGTestDB(t)
	db := upgraded.DB

	seedSystemAccount(t, ctx, db, "sys_conv")
	seedProxyProfile(t, ctx, db, "prof_conv", "sys_conv", "收敛代理")
	// 旧形状账户无直连绑定（本测试只收敛结构；新列删后数据面由 rev50 覆盖）。
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_conv", SystemID: "sys_conv", Name: "acc_conv"})

	detail, err := Rev51Apply(ctx, db)
	if err != nil {
		t.Fatalf("升级夹具 Rev51Apply 失败: %v", err)
	}
	if !detail.ColumnDropped || !detail.CheckDropped || !detail.ForeignKeyDropped || !detail.IndexDropped || !detail.TriggersRefreshed {
		t.Fatalf("升级夹具 Rev51Apply detail 不完整: %+v", detail)
	}
	if satisfied, err := Rev51Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("升级后 Rev51Satisfied = (%v, %v), want (true, nil)", satisfied, err)
	}
	if err := Rev51Verify(ctx, db); err != nil {
		t.Fatalf("升级后 Rev51Verify 失败: %v", err)
	}
	assertRev51TriggerFunctionDefs(t, ctx, db)
	// 旧列/CHECK/外键/索引均不存在。
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'juhe_business' AND table_name = 'accounts' AND column_name = $1`,
		legacyDirectProxyColumn); got != 0 {
		t.Fatalf("旧直连列仍在位: %d", got)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM pg_constraint AS c
		JOIN pg_class AS relation ON relation.oid = c.conrelid
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = 'juhe_business' AND relation.relname = 'accounts'
		  AND c.conname = ANY($1::text[])`,
		[]string{accountsProxyTargetCheckConstraint, accountsProxyProfileFKConstraint}); got != 0 {
		t.Fatalf("旧 CHECK/外键仍在位: %d", got)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM pg_class AS relation
		JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = 'juhe_business' AND relation.relname = $1`, accountsProxyProfileIndexName); got != 0 {
		t.Fatalf("旧索引仍在位: %d", got)
	}
	// 升级库实际 accounts UPDATE 不报 42703；proxy_profiles 更新走池成员分支可用。
	mustExec(t, ctx, db, `UPDATE juhe_business.accounts SET notes = 'upgrade-update' WHERE id = 'acc_conv'`)
	mustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles SET name = '收敛代理-改名' WHERE id = 'prof_conv'`)

	// fresh 参照库同样走 Rev51Apply 重装触发器，再比较形状摘要逐表一致。
	if _, err := Rev51Apply(ctx, fresh.DB); err != nil {
		t.Fatalf("fresh 参照库 Rev51Apply 失败: %v", err)
	}
	if err := Rev51Verify(ctx, fresh.DB); err != nil {
		t.Fatalf("fresh 参照库 Rev51Verify 失败: %v", err)
	}
	assertRev51TriggerFunctionDefs(t, ctx, fresh.DB)
	upgradedDigest, err := schema.PostgresActualShapeDigest(ctx, db)
	if err != nil {
		t.Fatalf("升级库形状摘要失败: %v", err)
	}
	freshDigest, err := schema.PostgresActualShapeDigest(ctx, fresh.DB)
	if err != nil {
		t.Fatalf("fresh 形状摘要失败: %v", err)
	}
	if upgradedDigest != freshDigest {
		t.Fatalf("rev51 升级后形状摘要与 fresh 不一致:\nupgraded=%s\nfresh=%s", upgradedDigest, freshDigest)
	}

	// rev51 重跑幂等（列已删仍重装触发器），all postflight 口径 Satisfied/Verify 通过。
	if _, err := Rev51Apply(ctx, db); err != nil {
		t.Fatalf("Rev51Apply 重跑失败: %v", err)
	}
	if satisfied, err := Rev51Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("重跑后 Rev51Satisfied = (%v, %v)", satisfied, err)
	}
	if err := Rev51Verify(ctx, db); err != nil {
		t.Fatalf("重跑后 Rev51Verify 失败: %v", err)
	}
	if satisfied, err := Rev50Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("删列后 Rev50Satisfied 应走列不存在分支为 true，got (%v, %v)", satisfied, err)
	}
	if err := Rev50Verify(ctx, db); err != nil {
		t.Fatalf("删列后 Rev50Verify 失败: %v", err)
	}
	mustExec(t, ctx, db, `UPDATE juhe_business.accounts SET notes = 'post-rerun' WHERE id = 'acc_conv'`)
}
