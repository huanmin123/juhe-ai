package main

// 父子账户 P4 候选派发排序定向单测（父子账户设计 §9.2）：族级
// fallback → super → 族档位，再比族内子账户 fallback → super → priority；
// 独立账户按单账户族回退，同桶质量分不得跨越族级键。

import (
	"context"
	"database/sql"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func familyTestRow(id, familyID string, tier int64, familyFallback, familySuper int64) *chainCandidateRow {
	row := &chainCandidateRow{ID: id, Name: id}
	if familyID != "" {
		row.FamilyID = sql.NullString{String: familyID, Valid: true}
		row.FamilyTier = sql.NullInt64{Int64: tier, Valid: true}
		row.FamilyFallbackEnabled = sql.NullInt64{Int64: familyFallback, Valid: true}
		row.FamilySuperPriorityEnabled = sql.NullInt64{Int64: familySuper, Valid: true}
	}
	return row
}

func familyTestRowIDs(rows []chainEligibleRow) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.row.ID)
	}
	return out
}

func TestFamilyP4DispatchOrderFamilyKeys(t *testing.T) {
	// 独立账户自身 priority=1，族 A 档位 5、族 B 档位 0。
	// 独立账户按单账户族回退：族档位 = priority = 1，应排在族 A（5）之前、
	// 族 B（0）之后。
	independent := &chainCandidateRow{ID: "ind_p1", Name: "ind", Priority: 1}
	familyB := familyTestRow("fam_b_child", "fam_b", 0, 0, 0)
	familyA := familyTestRow("fam_a_child", "fam_a", 5, 0, 0)
	ordered := orderChainCandidateRowsForDispatch(
		w1nEligible(familyA, independent, familyB), nil)
	want := []string{"fam_b_child", "ind_p1", "fam_a_child"}
	if got := familyTestRowIDs(ordered); !familyTestEqualIDs(got, want) {
		t.Fatalf("族档位排序错误: got=%v want=%v", got, want)
	}
}

func TestFamilyP4DispatchOrderFamilyPrivilegesBeforeTier(t *testing.T) {
	// 族级 fallback 让整族进入备用层；族级 super 优先于普通族；族级键全部
	// 先于族档位比较。
	familyFallback := familyTestRow("fam_fb", "fam_fb", 9, 1, 0)
	familySuper := familyTestRow("fam_sup", "fam_sup", 9, 0, 1)
	familyNormalTier0 := familyTestRow("fam_t0", "fam_t0", 0, 0, 0)
	familyNormalTier3 := familyTestRow("fam_t3", "fam_t3", 3, 0, 0)
	ordered := orderChainCandidateRowsForDispatch(
		w1nEligible(familyFallback, familyNormalTier3, familySuper, familyNormalTier0), nil)
	want := []string{"fam_sup", "fam_t0", "fam_t3", "fam_fb"}
	if got := familyTestRowIDs(ordered); !familyTestEqualIDs(got, want) {
		t.Fatalf("族级特权和档位排序错误: got=%v want=%v", got, want)
	}
}

func TestFamilyP4DispatchOrderChildKeysOnlyWithinFamily(t *testing.T) {
	// 同族档位下：子账户自己的 fallback → super → priority 只决定族内顺序。
	childP9 := familyTestRow("child_p9", "fam_same", 0, 0, 0)
	childP9.Priority = 9
	childP1 := familyTestRow("child_p1", "fam_same", 0, 0, 0)
	childP1.Priority = 1
	childSuper := familyTestRow("child_super", "fam_same", 0, 0, 0)
	childSuper.Priority = 20
	childSuper.SuperPriorityEnabled = 1
	ordered := orderChainCandidateRowsForDispatch(
		w1nEligible(childP9, childP1, childSuper), nil)
	want := []string{"child_super", "child_p1", "child_p9"}
	if got := familyTestRowIDs(ordered); !familyTestEqualIDs(got, want) {
		t.Fatalf("族内子账户排序错误: got=%v want=%v", got, want)
	}
	// 子账户 priority 只在族内生效，不得当作族档位：族档位 0 的族排在
	// 独立账户（档位回退 priority=1）之前，即使族内子账户 priority=5。
	familyWithChildP5 := familyTestRow("fam_child_p5", "fam_x", 0, 0, 0)
	familyWithChildP5.Priority = 5
	independentP1 := &chainCandidateRow{ID: "ind_p1", Name: "ind", Priority: 1}
	ordered = orderChainCandidateRowsForDispatch(
		w1nEligible(familyWithChildP5, independentP1), nil)
	want = []string{"fam_child_p5", "ind_p1"}
	if got := familyTestRowIDs(ordered); !familyTestEqualIDs(got, want) {
		t.Fatalf("独立账户档位回退错误: got=%v want=%v", got, want)
	}
}

func TestFamilyP4QualityBucketDoesNotCrossFamilyTier(t *testing.T) {
	// 质量分只允许在同族级复合桶内重排：档位 5 的高分账户不得越过档位 0
	// 的低分账户。
	scoreHigh := 99.0
	scoreLow := 1.0
	familyHighTier := familyTestRow("fam_t5_high_quality", "fam_t5", 5, 0, 0)
	familyHighTier.QualityScore = &scoreHigh
	familyLowTier := familyTestRow("fam_t0_low_quality", "fam_t0", 0, 0, 0)
	familyLowTier.QualityScore = &scoreLow
	ordered := orderChainCandidateRowsForDispatch(
		w1nEligible(familyHighTier, familyLowTier), nil)
	want := []string{"fam_t0_low_quality", "fam_t5_high_quality"}
	if got := familyTestRowIDs(ordered); !familyTestEqualIDs(got, want) {
		t.Fatalf("质量分跨越族档位: got=%v want=%v", got, want)
	}
}

func TestFamilyP4CandidateWindowProjectsFamilyKeysPG(t *testing.T) {
	fixture := newChainFixture(t)
	db := fixture.db
	ctx := context.Background()
	now := chainNowISO(fixture.selector.now)
	groupAccess := &gatewayruntimecache.GroupUsageAccessMetadata{
		GroupOwnerSystemAccountID: fixture.systemAccount,
	}
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(fixtureBind(query), args...); err != nil {
			t.Fatalf("seed: %v: %v", query, err)
		}
	}

	// 父容器：档位 7、族级超级优先关闭、族级锁死开启。
	mustExec(`INSERT INTO account_families (id, system_account_id, name, family_tier,
			super_priority_enabled, fallback_enabled, lock_enabled, config_revision)
		VALUES ('fam_p4', ?, 'P4 族', 7, FALSE, FALSE, TRUE, 1)`, fixture.systemAccount)
	mustExec(`UPDATE accounts SET family_id = 'fam_p4' WHERE id = ?`, fixture.accountID)

	rows, err := fixture.selector.listCandidateRows(ctx, fixture.groupID, groupAccess, now, false, false)
	if err != nil {
		t.Fatalf("list candidate rows: %v", err)
	}
	var member *chainCandidateRow
	for index := range rows {
		if rows[index].ID == fixture.accountID {
			member = &rows[index]
		}
	}
	if member == nil || !member.FamilyID.Valid || member.FamilyID.String != "fam_p4" {
		t.Fatalf("候选行必须投影族容器: %+v", member)
	}
	if !member.FamilyTier.Valid || member.FamilyTier.Int64 != 7 ||
		!member.FamilyLockEnabled.Valid || member.FamilyLockEnabled.Int64 != 1 {
		t.Fatalf("族档位/锁死投影错误: tier=%+v lock=%+v", member.FamilyTier, member.FamilyLockEnabled)
	}

	// 独立账户（无族）：priority=3 作为单账户族档位；族档位 7 时应排在
	// 独立账户之后，族档位改 1 后应排在前面（SQL 与 Go 同序）。
	mustExec(`INSERT INTO accounts (id, system_account_id, connection_driver_code, name, status, schedulable)
		VALUES ('acc_ind_p4', ?, 'openai', '独立 P4', 'active', 1)`, fixture.systemAccount)
	mustExec(`INSERT INTO group_accounts (group_id, system_account_id, account_id, enabled, created_at)
		VALUES (?, ?, 'acc_ind_p4', 1, ?)`, fixture.groupID, fixture.systemAccount, now)
	mustExec(`UPDATE accounts SET priority = 3 WHERE id = 'acc_ind_p4'`)

	ids := func() []string {
		t.Helper()
		rows, queryErr := fixture.selector.listCandidateRows(ctx, fixture.groupID, groupAccess, now, false, false)
		if queryErr != nil {
			t.Fatalf("list candidate rows: %v", queryErr)
		}
		out := make([]string, 0, len(rows))
		for index := range rows {
			out = append(out, rows[index].ID)
		}
		return out
	}
	if got := ids(); !familyTestEqualIDs(got[:2], []string{"acc_ind_p4", fixture.accountID}) {
		t.Fatalf("族档位 7 时独立账户（档位 3）应在前: %v", got)
	}
	mustExec(`UPDATE account_families SET family_tier = 1 WHERE id = 'fam_p4'`)
	if got := ids(); !familyTestEqualIDs(got[:2], []string{fixture.accountID, "acc_ind_p4"}) {
		t.Fatalf("族档位 1 时族成员应在前: %v", got)
	}

	// secret 装配带出族级锁死标记（派发切换边界输入）。
	result, err := fixture.selector.ListOpenAIAccountsForGroupResult(ctx, fixture.groupID, fixture.systemAccount,
		gatewayruntimecache.OpenAIAccountsForGroupOptions{})
	if err != nil {
		t.Fatalf("list accounts: %v", err)
	}
	found := false
	for _, account := range result.Accounts {
		if account.ID == fixture.accountID {
			found = true
			if account.FamilyID != "fam_p4" || !account.FamilyLockEnabled ||
				account.FamilyTier != 1 || account.FamilySuperPriorityEnabled || account.FamilyFallbackEnabled {
				t.Fatalf("secret 族投影错误: familyId=%q lock=%v tier=%d super=%v fallback=%v",
					account.FamilyID, account.FamilyLockEnabled, account.FamilyTier,
					account.FamilySuperPriorityEnabled, account.FamilyFallbackEnabled)
			}
		}
	}
	if !found {
		t.Fatalf("族成员未进入候选装配结果")
	}
}

func familyTestEqualIDs(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
