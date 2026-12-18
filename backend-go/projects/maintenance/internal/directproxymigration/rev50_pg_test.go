package directproxymigration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func sliceContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func sliceContainsSubstring(values []string, want string) bool {
	for _, value := range values {
		if strings.Contains(value, want) {
			return true
		}
	}
	return false
}

// TestRev50MigrationEndToEndPG 覆盖 rev50 完整迁移面：直连账户（含软删）、
// 家庭 shared_config（含软删/空值键/仅 JSON 引用）、跨系统引用报告、池名
// 冲突后缀与长度截断、单成员池/租约/账户更新、幂等重跑、以及随后 rev51
// 删列后的可写性与终态核验。
func TestRev50MigrationEndToEndPG(t *testing.T) {
	pgtestkitSkip(t)
	td := newLegacyPGTestDB(t)
	ctx := context.Background()
	db := td.DB
	sysA := "sys_a"
	sysB := "sys_b"
	seedSystemAccount(t, ctx, db, sysA)
	seedSystemAccount(t, ctx, db, sysB)

	longName := strings.Repeat("长", MaxPoolNameRunes+5)
	profiles := []struct{ id, sys, name string }{
		{"prof_a_alpha", sysA, "主代理甲"},
		{"prof_b_beta", sysB, "次代理乙"},
		{"prof_c_family", sysA, "家庭共享代理"},
		{"prof_d_json", sysA, "仅JSON引用代理"},
		{"prof_e_mismatch", sysA, "成员独立代理"},
		{"prof_f_conflict", sysA, "冲突代理"},
		{"prof_g_long", sysA, longName},
	}
	for _, profile := range profiles {
		seedProxyProfile(t, ctx, db, profile.id, profile.sys, profile.name)
	}
	seedProxyPool(t, ctx, db, "pool_conflict_base", sysA, "冲突代理")
	seedProxyPool(t, ctx, db, "pool_long_base", sysA, poolNameCandidate(longName, 1, MaxPoolNameRunes))

	// 家庭：soft-deleted 含旧键、空串旧键、null 旧键、仅 JSON 引用、dangling 池
	// 引用（旧键为空故不阻断）。seed 顺序：families 先于成员账户（family FK）。
	seedFamily(t, ctx, db, "fam_main", sysA, "fam_main",
		`{"tags":["x"],"protocols":["chat_completions"],"proxyProfileId":"prof_c_family","testProtocol":"chat_completions","healthCheckModel":"gpt-5-mini","availabilitySchedule":{"enabled":true},"backgroundProbeEnabled":false}`, "")
	seedFamily(t, ctx, db, "fam_soft", sysA, "fam_soft",
		`{"protocols":["chat_completions"],"proxyProfileId":"prof_c_family","tags":["soft"]}`, seedNowText)
	seedFamily(t, ctx, db, "fam_empty", sysA, "fam_empty", `{"proxyProfileId":"","tags":["empty"]}`, "")
	seedFamily(t, ctx, db, "fam_null", sysA, "fam_null", `{"proxyProfileId":null,"protocols":["chat_completions"]}`, "")
	seedFamily(t, ctx, db, "fam_json", sysA, "fam_json", `{"proxyProfileId":"prof_d_json"}`, "")
	seedFamily(t, ctx, db, "fam_dangling_pool", sysA, "fam_dangling_pool", `{"proxyProfileId":"","proxyPoolId":"pool_missing"}`, "")

	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_a1", SystemID: sysA, Name: "acc_a1", ProfileID: "prof_a_alpha"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_a2_soft", SystemID: sysA, Name: "acc_a2_soft", ProfileID: "prof_a_alpha", DeletedAt: seedNowText})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_b_cross", SystemID: sysA, Name: "acc_b_cross", ProfileID: "prof_b_beta"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_conflict", SystemID: sysA, Name: "acc_conflict", ProfileID: "prof_f_conflict"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_long", SystemID: sysA, Name: "acc_long", ProfileID: "prof_g_long"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_family_direct", SystemID: sysA, Name: "acc_family_direct", ProfileID: "prof_e_mismatch", FamilyID: "fam_main"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_shared_member", SystemID: sysA, Name: "acc_shared_member", ProfileID: "prof_c_family", FamilyID: "fam_main"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_family_poolbound", SystemID: sysA, Name: "acc_family_poolbound", PoolID: "pool_conflict_base", FamilyID: "fam_main"})

	// Preflight：报告项齐全、无阻断。
	preflight, err := Rev50Preflight(ctx, db)
	if err != nil {
		t.Fatalf("Preflight 应通过: %v", err)
	}
	if preflight.HasBlockers() {
		t.Fatalf("不应有阻断项: %s", preflight.BlockerSummary())
	}
	if preflight.DirectAccounts != 7 || preflight.SoftDeletedDirectAccounts != 1 {
		t.Fatalf("直连账户计数 = %d（软删 %d），want 7（1）", preflight.DirectAccounts, preflight.SoftDeletedDirectAccounts)
	}
	if preflight.FamiliesWithDirectKey != 6 || preflight.SoftDeletedFamiliesWithKey != 1 || preflight.FamiliesWithEmptyDirectKey != 3 {
		t.Fatalf("家庭计数 = 总 %d 软删 %d 空值键 %d，want 6/1/3",
			preflight.FamiliesWithDirectKey, preflight.SoftDeletedFamiliesWithKey, preflight.FamiliesWithEmptyDirectKey)
	}
	if len(preflight.JSONOnlyReferencedProfiles) != 1 || preflight.JSONOnlyReferencedProfiles[0] != "prof_d_json" {
		t.Fatalf("仅 JSON 引用代理 = %v, want [prof_d_json]", preflight.JSONOnlyReferencedProfiles)
	}
	if len(preflight.PoolNameConflicts) != 2 ||
		!sliceContainsSubstring(preflight.PoolNameConflicts, "prof_f_conflict") ||
		!sliceContainsSubstring(preflight.PoolNameConflicts, "prof_g_long") {
		t.Fatalf("池名冲突清单不符: %v", preflight.PoolNameConflicts)
	}
	if !sliceContainsSubstring(preflight.CrossSystemAccounts, "acc_b_cross") {
		t.Fatalf("跨系统引用报告缺 acc_b_cross: %v", preflight.CrossSystemAccounts)
	}
	if !sliceContainsSubstring(preflight.DanglingPoolFamilies, "fam_dangling_pool") {
		t.Fatalf("dangling 池报告缺 fam_dangling_pool: %v", preflight.DanglingPoolFamilies)
	}
	if satisfied, err := Rev50Satisfied(ctx, db); err != nil || satisfied {
		t.Fatalf("迁移前 Rev50Satisfied = (%v, %v)，want (false, nil)", satisfied, err)
	}

	applyReport, err := Rev50Apply(ctx, db)
	if err != nil {
		t.Fatalf("Rev50Apply 失败: %v", err)
	}
	if applyReport.PoolsCreated != 7 || applyReport.MembersCreated != 7 {
		t.Fatalf("创建池/成员 = %d/%d, want 7/7", applyReport.PoolsCreated, applyReport.MembersCreated)
	}
	if applyReport.AccountsMigrated != 7 || applyReport.SoftDeletedAccountsMigrated != 1 || applyReport.LeasesUpserted != 7 {
		t.Fatalf("迁移账户/软删/租约 = %d/%d/%d, want 7/1/7",
			applyReport.AccountsMigrated, applyReport.SoftDeletedAccountsMigrated, applyReport.LeasesUpserted)
	}
	if applyReport.FamiliesRewritten != 6 || applyReport.SoftDeletedFamiliesRewritten != 1 {
		t.Fatalf("改写家庭/软删 = %d/%d, want 6/1", applyReport.FamiliesRewritten, applyReport.SoftDeletedFamiliesRewritten)
	}
	if len(applyReport.JSONOnlyReferencedProfiles) != 1 || applyReport.JSONOnlyReferencedProfiles[0] != "prof_d_json" {
		t.Fatalf("Apply 仅 JSON 引用代理 = %v, want [prof_d_json]", applyReport.JSONOnlyReferencedProfiles)
	}
	if !sliceContainsSubstring(applyReport.SharedMemberMismatches, "family:fam_main member:acc_family_direct") ||
		!sliceContainsSubstring(applyReport.SharedMemberMismatches, "family:fam_main member:acc_family_poolbound") ||
		len(applyReport.SharedMemberMismatches) != 2 {
		t.Fatalf("shared/成员不一致清单不符: %v", applyReport.SharedMemberMismatches)
	}
	if !sliceContainsSubstring(applyReport.CrossSystemAccounts, "acc_b_cross") {
		t.Fatalf("Apply 跨系统报告缺 acc_b_cross: %v", applyReport.CrossSystemAccounts)
	}

	// 池/成员/账户/租约落位核验。
	poolIDs := map[string]string{}
	expectedPoolNames := map[string]string{
		"prof_a_alpha":    "主代理甲",
		"prof_b_beta":     "次代理乙",
		"prof_c_family":   "家庭共享代理",
		"prof_d_json":     "仅JSON引用代理",
		"prof_e_mismatch": "成员独立代理",
		"prof_f_conflict": "冲突代理（单成员池）",
		"prof_g_long":     poolNameCandidate(longName, 2, MaxPoolNameRunes),
	}
	expectedProfileSys := map[string]string{
		"prof_a_alpha":    sysA,
		"prof_b_beta":     sysB,
		"prof_c_family":   sysA,
		"prof_d_json":     sysA,
		"prof_e_mismatch": sysA,
		"prof_f_conflict": sysA,
		"prof_g_long":     sysA,
	}
	for profileID, wantName := range expectedPoolNames {
		poolID := queryCreatedPoolID(t, ctx, db, profileID)
		if poolID == "" {
			t.Fatalf("代理 %s 未生成迁移单成员池", profileID)
		}
		poolIDs[profileID] = poolID
		var name, description, strategy, systemID string
		var enabled bool
		if err := db.QueryRowContext(ctx, `SELECT name, description, strategy, enabled, system_account_id
			FROM juhe_business.proxy_pools WHERE id = $1`, poolID).Scan(&name, &description, &strategy, &enabled, &systemID); err != nil {
			t.Fatalf("读取池 %s 失败: %v", poolID, err)
		}
		if name != wantName || description != migrationPoolDescription || strategy != poolStrategyRoundRobin || !enabled {
			t.Fatalf("池 %s 字段不符: name=%q desc=%q strategy=%q enabled=%v", poolID, name, description, strategy, enabled)
		}
		if systemID != expectedProfileSys[profileID] {
			t.Fatalf("池 %s system_account_id = %s, want %s（取 profile 的 system）", poolID, systemID, expectedProfileSys[profileID])
		}
		if gotLen := len([]rune(name)); gotLen > MaxPoolNameRunes {
			t.Fatalf("池名超长: %d rune (name=%q)", gotLen, name)
		}
		var weight, priority int
		var memberEnabled bool
		if err := db.QueryRowContext(ctx, `SELECT weight, priority, enabled FROM juhe_business.proxy_pool_members
			WHERE pool_id = $1 AND proxy_profile_id = $2`, poolID, profileID).Scan(&weight, &priority, &memberEnabled); err != nil {
			t.Fatalf("读取成员 %s/%s 失败: %v", poolID, profileID, err)
		}
		if weight != poolMemberWeight || priority != poolMemberPriority || !memberEnabled {
			t.Fatalf("成员 %s/%s 属性不符: weight=%d priority=%d enabled=%v", poolID, profileID, weight, priority, memberEnabled)
		}
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != 9 {
		t.Fatalf("proxy_pools 总数 = %d, want 9（2 既有 + 7 迁移）", got)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pool_members`); got != 7 {
		t.Fatalf("proxy_pool_members 总数 = %d, want 7", got)
	}

	expectedAccountProfile := map[string]string{
		"acc_a1":            "prof_a_alpha",
		"acc_a2_soft":       "prof_a_alpha",
		"acc_b_cross":       "prof_b_beta",
		"acc_conflict":      "prof_f_conflict",
		"acc_long":          "prof_g_long",
		"acc_family_direct": "prof_e_mismatch",
		"acc_shared_member": "prof_c_family",
	}
	for accountID, profileID := range expectedAccountProfile {
		var proxyPoolID sql.NullString
		var oldProfileIsNull bool
		if err := db.QueryRowContext(ctx, `SELECT proxy_pool_id, proxy_profile_id IS NULL
			FROM juhe_business.accounts WHERE id = $1`, accountID).Scan(&proxyPoolID, &oldProfileIsNull); err != nil {
			t.Fatalf("读取账户 %s 失败: %v", accountID, err)
		}
		if !proxyPoolID.Valid || proxyPoolID.String != poolIDs[profileID] {
			t.Fatalf("账户 %s proxy_pool_id = %v, want %s", accountID, proxyPoolID, poolIDs[profileID])
		}
		if !oldProfileIsNull {
			t.Fatalf("账户 %s 旧直连列未清 NULL", accountID)
		}
		var leasePool, leaseProfile, reason string
		var generation int64
		if err := db.QueryRowContext(ctx, `SELECT pool_id, proxy_profile_id, assignment_reason, generation
			FROM juhe_business.account_proxy_leases WHERE account_id = $1`, accountID).Scan(&leasePool, &leaseProfile, &reason, &generation); err != nil {
			t.Fatalf("读取账户 %s 租约失败: %v", accountID, err)
		}
		if leasePool != poolIDs[profileID] || leaseProfile != profileID || reason != leaseReasonInitial || generation <= 0 {
			t.Fatalf("账户 %s 租约不符: pool=%s profile=%s reason=%s generation=%d",
				accountID, leasePool, leaseProfile, reason, generation)
		}
	}
	// 既有池绑定账户不动。
	var poolboundPool sql.NullString
	var poolboundOldNull bool
	if err := db.QueryRowContext(ctx, `SELECT proxy_pool_id, proxy_profile_id IS NULL
		FROM juhe_business.accounts WHERE id = 'acc_family_poolbound'`).Scan(&poolboundPool, &poolboundOldNull); err != nil {
		t.Fatalf("读取既有池绑定账户失败: %v", err)
	}
	if !poolboundPool.Valid || poolboundPool.String != "pool_conflict_base" || !poolboundOldNull {
		t.Fatalf("既有池绑定账户应保持不变: pool=%v oldNull=%v", poolboundPool, poolboundOldNull)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.account_proxy_leases`); got != 7 {
		t.Fatalf("account_proxy_leases 总数 = %d, want 7", got)
	}

	// 家庭 canonical 重序列化核验（含软删/空值键）。
	expectedFamilyShared := map[string]string{
		"fam_main":          fmt.Sprintf(`{"protocols":["chat_completions"],"testProtocol":"chat_completions","healthCheckModel":"gpt-5-mini","proxyPoolId":"%s","tags":["x"],"availabilitySchedule":{"enabled":true},"backgroundProbeEnabled":false}`, poolIDs["prof_c_family"]),
		"fam_soft":          fmt.Sprintf(`{"protocols":["chat_completions"],"proxyPoolId":"%s","tags":["soft"]}`, poolIDs["prof_c_family"]),
		"fam_empty":         `{"tags":["empty"]}`,
		"fam_null":          `{"protocols":["chat_completions"]}`,
		"fam_json":          fmt.Sprintf(`{"proxyPoolId":"%s"}`, poolIDs["prof_d_json"]),
		"fam_dangling_pool": `{"proxyPoolId":"pool_missing"}`,
	}
	for familyID, want := range expectedFamilyShared {
		got := queryScalarString(t, ctx, db, `SELECT shared_config FROM juhe_business.account_families WHERE id = $1`, familyID)
		if got != want {
			t.Fatalf("家庭 %s shared_config 不符:\n got = %s\nwant = %s", familyID, got, want)
		}
	}
	if err := Rev50Verify(ctx, db); err != nil {
		t.Fatalf("Rev50Verify 应通过: %v", err)
	}
	if satisfied, err := Rev50Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("迁移后 Rev50Satisfied = (%v, %v)，want (true, nil)", satisfied, err)
	}

	// 幂等：修改迁移池名/成员权重后重跑 Apply 不重建池、不覆盖池侧属性。
	mustExec(t, ctx, db, `UPDATE juhe_business.proxy_pools SET name = '已改名迁移池' WHERE id = $1`, poolIDs["prof_a_alpha"])
	mustExec(t, ctx, db, `UPDATE juhe_business.proxy_pool_members SET weight = 5
		WHERE pool_id = $1 AND proxy_profile_id = 'prof_a_alpha'`, poolIDs["prof_a_alpha"])
	if err := Rev50Verify(ctx, db); err != nil {
		t.Fatalf("池改名/成员改权重后 Rev50Verify 仍应通过: %v", err)
	}
	rerunReport, err := Rev50Apply(ctx, db)
	if err != nil {
		t.Fatalf("幂等重跑 Rev50Apply 失败: %v", err)
	}
	if rerunReport.PoolsCreated != 0 || rerunReport.MembersCreated != 0 || rerunReport.AccountsMigrated != 0 ||
		rerunReport.FamiliesRewritten != 0 || rerunReport.LeasesUpserted != 0 {
		t.Fatalf("幂等重跑不应产生变更: %+v", rerunReport)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != 9 {
		t.Fatalf("重跑后 proxy_pools 总数 = %d, want 9", got)
	}
	if got := queryScalarString(t, ctx, db, `SELECT name FROM juhe_business.proxy_pools WHERE id = $1`, poolIDs["prof_a_alpha"]); got != "已改名迁移池" {
		t.Fatalf("重跑不应覆盖池名，got %q", got)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT weight FROM juhe_business.proxy_pool_members
		WHERE pool_id = $1 AND proxy_profile_id = 'prof_a_alpha'`, poolIDs["prof_a_alpha"]); got != 5 {
		t.Fatalf("重跑不应覆盖成员权重，got %d", got)
	}

	// rev51 单事务删列/约束/索引 + 重装触发器。
	detail, err := Rev51Apply(ctx, db)
	if err != nil {
		t.Fatalf("Rev51Apply 失败: %v", err)
	}
	if !detail.ColumnDropped || !detail.CheckDropped || !detail.ForeignKeyDropped || !detail.IndexDropped || !detail.TriggersRefreshed {
		t.Fatalf("Rev51Apply detail 不完整: %+v", detail)
	}
	if satisfied, err := Rev51Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("Rev51Satisfied = (%v, %v), want (true, nil)", satisfied, err)
	}
	if err := Rev51Verify(ctx, db); err != nil {
		t.Fatalf("Rev51Verify 应通过: %v", err)
	}
	if err := Rev50Verify(ctx, db); err != nil {
		t.Fatalf("删列后 Rev50Verify 仍应通过: %v", err)
	}
	if satisfied, err := Rev50Satisfied(ctx, db); err != nil || !satisfied {
		t.Fatalf("删列后 Rev50Satisfied 应走列不存在分支为 true，got (%v, %v)", satisfied, err)
	}
	// 删列后实际 accounts UPDATE 不得报 42703；proxy_profiles 更新走池成员分支。
	mustExec(t, ctx, db, `UPDATE juhe_business.accounts SET notes = 'post-rev51' WHERE id = 'acc_a1'`)
	mustExec(t, ctx, db, `UPDATE juhe_business.proxy_profiles SET name = '主代理甲-改名' WHERE id = 'prof_a_alpha'`)
	// rev51 重跑幂等（列已不存在仍重装触发器并保持 Satisfied/Verify）。
	if _, err := Rev51Apply(ctx, db); err != nil {
		t.Fatalf("Rev51Apply 重跑失败: %v", err)
	}
	if err := Rev51Verify(ctx, db); err != nil {
		t.Fatalf("Rev51Verify 重跑后失败: %v", err)
	}
}

// TestRev50PreflightBlockersPG 逐项验证阻断项 fail-closed 且 Apply 事务回滚
// 不产生半迁移；并验证仅软删直连账户/软删 family 纳入迁移（Satisfied 不
// 误判）。
func TestRev50PreflightBlockersPG(t *testing.T) {
	pgtestkitSkip(t)
	ctx := context.Background()

	t.Run("dual-keys-family", func(t *testing.T) {
		td := newLegacyPGTestDB(t)
		db := td.DB
		seedSystemAccount(t, ctx, db, "sys_dual")
		seedProxyProfile(t, ctx, db, "prof_dual", "sys_dual", "双键代理")
		seedProxyPool(t, ctx, db, "pool_dual_existing", "sys_dual", "已有池")
		seedFamily(t, ctx, db, "fam_dual", "sys_dual", "fam_dual",
			`{"proxyProfileId":"prof_dual","proxyPoolId":"pool_dual_existing"}`, "")
		_, preErr := Rev50Preflight(ctx, db)
		if preErr == nil || !strings.Contains(preErr.Error(), "双键") {
			t.Fatalf("双键家庭 Preflight 应阻断，got %v", preErr)
		}
		_, applyErr := Rev50Apply(ctx, db)
		if applyErr == nil || !strings.Contains(applyErr.Error(), "双键") {
			t.Fatalf("双键家庭 Apply 应阻断回滚，got %v", applyErr)
		}
		if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != 1 {
			t.Fatalf("阻断后不得建池: pools=%d want 1", got)
		}
		if got := queryScalarString(t, ctx, db, `SELECT shared_config FROM juhe_business.account_families WHERE id = 'fam_dual'`); !strings.Contains(got, familySharedProxyProfileKey) {
			t.Fatalf("阻断后家庭 shared_config 不应改写: %s", got)
		}
	})

	t.Run("dangling-family-profile", func(t *testing.T) {
		td := newLegacyPGTestDB(t)
		db := td.DB
		seedSystemAccount(t, ctx, db, "sys_dangling")
		seedFamily(t, ctx, db, "fam_dangling", "sys_dangling", "fam_dangling", `{"proxyProfileId":"missing_prof"}`, "")
		_, preErr := Rev50Preflight(ctx, db)
		if preErr == nil || !strings.Contains(preErr.Error(), "不存在") {
			t.Fatalf("dangling profile Preflight 应阻断，got %v", preErr)
		}
		_, applyErr := Rev50Apply(ctx, db)
		if applyErr == nil || !strings.Contains(applyErr.Error(), "不存在") {
			t.Fatalf("dangling profile Apply 应阻断回滚，got %v", applyErr)
		}
		if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != 0 {
			t.Fatalf("阻断后不得建池: pools=%d", got)
		}
	})

	t.Run("authorization-instance-direct", func(t *testing.T) {
		td := newLegacyPGTestDB(t)
		db := td.DB
		seedSystemAccount(t, ctx, db, "sys_auth")
		seedProxyProfile(t, ctx, db, "prof_auth", "sys_auth", "授权实例代理")
		seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_auth_source", SystemID: "sys_auth", Name: "acc_auth_source"})
		seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{
			ID: "acc_auth_instance", SystemID: "sys_auth", Name: "acc_auth_instance",
			ProfileID: "prof_auth", AuthSourceID: "acc_auth_source",
		})
		_, preErr := Rev50Preflight(ctx, db)
		if preErr == nil || !strings.Contains(preErr.Error(), "授权实例") {
			t.Fatalf("授权实例直连 Preflight 应阻断，got %v", preErr)
		}
		_, applyErr := Rev50Apply(ctx, db)
		if applyErr == nil || !strings.Contains(applyErr.Error(), "授权实例") {
			t.Fatalf("授权实例直连 Apply 应阻断回滚，got %v", applyErr)
		}
		if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != 0 {
			t.Fatalf("阻断后不得建池: pools=%d", got)
		}
		var oldProfile sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT proxy_profile_id FROM juhe_business.accounts WHERE id = 'acc_auth_instance'`).Scan(&oldProfile); err != nil {
			t.Fatalf("读取授权实例账户失败: %v", err)
		}
		if !oldProfile.Valid || oldProfile.String != "prof_auth" {
			t.Fatalf("阻断后账户不应变动: %v", oldProfile)
		}
	})

	t.Run("residual-lease", func(t *testing.T) {
		td := newLegacyPGTestDB(t)
		db := td.DB
		seedSystemAccount(t, ctx, db, "sys_lease")
		seedProxyProfile(t, ctx, db, "prof_lease", "sys_lease", "租约代理")
		seedProxyPool(t, ctx, db, "pool_lease", "sys_lease", "既有租约池")
		seedProxyPoolMember(t, ctx, db, "pool_lease", "prof_lease", 0, 1)
		seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_residual", SystemID: "sys_lease", Name: "acc_residual"})
		seedLease(t, ctx, db, "acc_residual", "pool_lease", "prof_lease")
		_, preErr := Rev50Preflight(ctx, db)
		if preErr == nil || !strings.Contains(preErr.Error(), "残留租约") {
			t.Fatalf("残留租约 Preflight 应阻断，got %v", preErr)
		}
		_, applyErr := Rev50Apply(ctx, db)
		if applyErr == nil || !strings.Contains(applyErr.Error(), "残留租约") {
			t.Fatalf("残留租约 Apply 应阻断回滚，got %v", applyErr)
		}
		if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != 1 {
			t.Fatalf("阻断后不得建池: pools=%d want 1", got)
		}
	})

	t.Run("soft-deleted-only", func(t *testing.T) {
		td := newLegacyPGTestDB(t)
		db := td.DB
		seedSystemAccount(t, ctx, db, "sys_soft")
		seedProxyProfile(t, ctx, db, "prof_soft", "sys_soft", "软删代理")
		seedFamily(t, ctx, db, "fam_soft_only", "sys_soft", "fam_soft_only", `{"proxyProfileId":"prof_soft"}`, seedNowText)
		seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{
			ID: "acc_soft_only", SystemID: "sys_soft", Name: "acc_soft_only",
			ProfileID: "prof_soft", DeletedAt: seedNowText,
		})
		if satisfied, err := Rev50Satisfied(ctx, db); err != nil || satisfied {
			t.Fatalf("仅软删直连行 Rev50Satisfied 不应误判为满足: (%v, %v)", satisfied, err)
		}
		preflight, err := Rev50Preflight(ctx, db)
		if err != nil {
			t.Fatalf("仅软删数据 Preflight 应通过（纳入迁移而非阻断）: %v", err)
		}
		if preflight.DirectAccounts != 1 || preflight.SoftDeletedDirectAccounts != 1 ||
			preflight.FamiliesWithDirectKey != 1 || preflight.SoftDeletedFamiliesWithKey != 1 {
			t.Fatalf("仅软删计数不符: %+v", preflight)
		}
		report, err := Rev50Apply(ctx, db)
		if err != nil {
			t.Fatalf("仅软删数据 Rev50Apply 失败: %v", err)
		}
		if report.PoolsCreated != 1 || report.AccountsMigrated != 1 || report.SoftDeletedAccountsMigrated != 1 ||
			report.FamiliesRewritten != 1 || report.SoftDeletedFamiliesRewritten != 1 {
			t.Fatalf("仅软删迁移计数不符: %+v", report)
		}
		var poolID sql.NullString
		var oldNull bool
		if err := db.QueryRowContext(ctx, `SELECT proxy_pool_id, proxy_profile_id IS NULL
			FROM juhe_business.accounts WHERE id = 'acc_soft_only'`).Scan(&poolID, &oldNull); err != nil {
			t.Fatalf("读取软删账户失败: %v", err)
		}
		if !poolID.Valid || !oldNull {
			t.Fatalf("软删账户未迁移: pool=%v oldNull=%v", poolID, oldNull)
		}
		if got := queryScalarString(t, ctx, db, `SELECT shared_config FROM juhe_business.account_families WHERE id = 'fam_soft_only'`); !strings.Contains(got, `"proxyPoolId":"`+poolID.String+`"`) || strings.Contains(got, familySharedProxyProfileKey) {
			t.Fatalf("软删家庭未迁移: %s", got)
		}
		if err := Rev50Verify(ctx, db); err != nil {
			t.Fatalf("仅软删迁移后 Verify 失败: %v", err)
		}
	})
}

// TestRev50PoolNameExhaustionRollbackAndRetryPG 验证 100 次池名冲突导致整事务
// 回滚（不产生半迁移），移除冲突后重试成功。
func TestRev50PoolNameExhaustionRollbackAndRetryPG(t *testing.T) {
	pgtestkitSkip(t)
	td := newLegacyPGTestDB(t)
	ctx := context.Background()
	db := td.DB
	seedSystemAccount(t, ctx, db, "sys_exhaust")
	seedProxyProfile(t, ctx, db, "prof_a_ok", "sys_exhaust", "可用代理A")
	seedProxyProfile(t, ctx, db, "prof_z_exhaust", "sys_exhaust", "耗尽代理Z")
	exhaustBase := "耗尽代理Z"
	for attempt := 1; attempt <= MaxPoolNameAttempts; attempt++ {
		name := poolNameCandidate(exhaustBase, attempt, MaxPoolNameRunes)
		seedProxyPool(t, ctx, db, fmt.Sprintf("pool_ex_%03d", attempt), "sys_exhaust", name)
	}
	seedFamily(t, ctx, db, "fam_rollback", "sys_exhaust", "fam_rollback", `{"proxyProfileId":"prof_a_ok"}`, "")
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_ok", SystemID: "sys_exhaust", Name: "acc_ok", ProfileID: "prof_a_ok"})
	seedLegacyAccount(t, ctx, db, seedLegacyAccountSpec{ID: "acc_exhaust", SystemID: "sys_exhaust", Name: "acc_exhaust", ProfileID: "prof_z_exhaust"})

	_, err := Rev50Apply(ctx, db)
	if err == nil {
		t.Fatal("100 次池名冲突应回滚报错")
	}
	if !errors.Is(err, ErrPoolNameExhausted) {
		t.Fatalf("错误应可归因 ErrPoolNameExhausted: %v", err)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pools`); got != MaxPoolNameAttempts {
		t.Fatalf("回滚后池数 = %d, want %d（不得残留 prof_a_ok 新建池）", got, MaxPoolNameAttempts)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.proxy_pool_members`); got != 0 {
		t.Fatalf("回滚后成员数 = %d, want 0", got)
	}
	if got := queryScalarInt(t, ctx, db, `SELECT count(*) FROM juhe_business.account_proxy_leases`); got != 0 {
		t.Fatalf("回滚后租约数 = %d, want 0", got)
	}
	for _, accountID := range []string{"acc_ok", "acc_exhaust"} {
		var oldProfile sql.NullString
		var poolID sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT proxy_profile_id, proxy_pool_id FROM juhe_business.accounts WHERE id = $1`, accountID).Scan(&oldProfile, &poolID); err != nil {
			t.Fatalf("读取账户 %s 失败: %v", accountID, err)
		}
		if !oldProfile.Valid || poolID.Valid {
			t.Fatalf("回滚后账户 %s 不应半迁移: profile=%v pool=%v", accountID, oldProfile, poolID)
		}
	}
	if got := queryScalarString(t, ctx, db, `SELECT shared_config FROM juhe_business.account_families WHERE id = 'fam_rollback'`); got != `{"proxyProfileId":"prof_a_ok"}` {
		t.Fatalf("回滚后家庭不应半迁移: %s", got)
	}

	// 移除冲突池后重试成功（原冲突池无成员/引用，可安全清理）。
	mustExec(t, ctx, db, `DELETE FROM juhe_business.proxy_pools WHERE id LIKE 'pool_ex_%'`)
	report, err := Rev50Apply(ctx, db)
	if err != nil {
		t.Fatalf("移除冲突后重试 Rev50Apply 失败: %v", err)
	}
	if report.PoolsCreated != 2 || report.MembersCreated != 2 || report.AccountsMigrated != 2 ||
		report.LeasesUpserted != 2 || report.FamiliesRewritten != 1 {
		t.Fatalf("重试成功计数不符: %+v", report)
	}
	if err := Rev50Verify(ctx, db); err != nil {
		t.Fatalf("重试成功后 Verify 失败: %v", err)
	}
}

// pgtestkitSkip 委托统一外部依赖授权门；测试文件内显式调用便于
// 未授权环境一眼确认 skip 原因。
func pgtestkitSkip(t *testing.T) {
	t.Helper()
	pgtestkit.SkipUnlessExternalAuthorized(t)
}
