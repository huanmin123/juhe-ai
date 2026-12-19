package accounts

import (
	"database/sql"
	"strings"
	"testing"
)

func TestFamilyCredentialBaseline(t *testing.T) {
	for _, patch := range []bool{false, true} {
		input := PatchInput{CredentialsPresent: true, CredentialsPatch: patch,
			Credentials: Credentials{"api_key": "replacement"}}
		if message := familyChildBaselineFieldMessage(input); message != "" {
			t.Fatal(message)
		}
		for _, value := range []any{nil, "", "https://other.example"} {
			input.Credentials["base_url"] = value
			if !strings.Contains(familyChildBaselineFieldMessage(input), "Base URL") {
				t.Errorf("base_url should be rejected (patch=%t value=%v)", patch, value)
			}
		}
	}
}

func TestFamilyScheduleFilters(t *testing.T) {
	out := &familyListRow{scheduleCount: 2, schedulableCount: 2, aggregateStatus: "schedule_out_of_window"}
	if !familyMatchesStatus(out, "active,error", "enabled") || familyMatchesStatus(out, "", "disabled") {
		t.Fatal("非时间段应匹配正常，不匹配停用")
	}
	if familyMatchesStatus(out, "pending_test", "") || familyMatchesStatus(out, "", "cooling") {
		t.Fatal("非时间段不匹配待检查或冷却")
	}
	out.schedulableCount = 0
	if familyMatchesStatus(out, "", "enabled") {
		t.Fatal("人工禁调不匹配可调度")
	}
}

func TestFamilyBestStatusFilters(t *testing.T) {
	for _, tc := range []struct {
		name, status, display, filter string
		row                           familyListRow
	}{
		{"active over cooling", "active", "active", "enabled", familyListRow{activeCount: 1, schedulableCount: 1, temporaryCount: 1}},
		{"cooling over pending", "temporary_unavailable", "temporary_unavailable", "cooling", familyListRow{pendingCount: 1, temporaryCount: 1}},
		{"rate limited over pending", "rate_limited", "temporary_unavailable", "cooling", familyListRow{pendingCount: 1, rateLimitedCount: 1}},
		{"pending over isolated", "pending_test", "pending_test", "disabled", familyListRow{pendingCount: 1, isolatedCount: 1}},
		{"all isolated", "quality_isolated", "temporary_unavailable", "disabled", familyListRow{isolatedCount: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &tc.row
			row.aggregateStatus = familyAggregateStatus(row)
			if got := buildFamilyListItem(row).Status; got != tc.display {
				t.Errorf("display: got %s want %s", got, tc.display)
			}
			if !familyMatchesStatus(row, tc.display, "") || !familyMatchesStatus(row, tc.status, "") {
				t.Errorf("status filter should match %s and %s", tc.status, tc.display)
			}
			if got := candidateSortValue(listMergeCandidate{family: row}, "status").number; got != int64(familyStatusRank(tc.status)) {
				t.Errorf("wrong status rank: %d", got)
			}
			for _, filter := range []string{"enabled", "disabled", "cooling"} {
				if familyMatchesStatus(row, "", filter) != (filter == tc.filter) {
					t.Errorf("expected only %s, mismatch for %s", tc.filter, filter)
				}
			}
		})
	}
}

func TestFamilyMixedStatusSortKey(t *testing.T) {
	now := "2026-12-19T03:04:05.000Z"
	options := normalizeListOptions(ListOptions{Sorts: []ListSort{{Field: "status", Order: "asc"}, {Field: "accountExpiresAt", Order: "asc"}}})
	columns, order := listColumnsAndOrder(options, now)
	want := statusRankSQL(ownerEffectiveStatusSQL("accounts", sqlQuoteISO(now)))
	if !strings.Contains(columns, want+" AS status_sort_rank") || !strings.Contains(order, "status_sort_rank ASC, accounts.account_expires_at ASC") {
		t.Fatal("SQL 必须按同一时刻投影的有效状态排序")
	}
	a := listMergeCandidate{account: &listRow{status: "active", statusSortRank: 7, accountExpiresAt: sql.NullString{String: "2000-01-01", Valid: true}}}
	f := listMergeCandidate{family: &familyListRow{aggregateStatus: "active"}}
	if compareCandidates(a, f, options.Sorts) <= 0 {
		t.Fatal("已到期独立账户不应排在正常父行前")
	}
	a.account.statusSortRank = 1
	a.account.cooldownUntil = sql.NullString{String: "2000-01-01", Valid: true}
	a.account.accountExpiresAt.String = "2099-01-01"
	if compareCandidates(a, f, options.Sorts) >= 0 {
		t.Fatal("冷却已结束时应继续比较到期时间")
	}
}

func TestFamilyBoundDispatchSortKeys(t *testing.T) {
	instance := &listRow{priority: 0, boundGroupLocalPriority: sql.NullInt64{Valid: true, Int64: 9},
		statusSortRank: 1, accountExpiresAt: sql.NullString{Valid: true, String: "2099-01-01"}}
	a := listMergeCandidate{account: instance}
	f := listMergeCandidate{family: &familyListRow{familyTier: 5, aggregateStatus: "active"}}
	sorts := normalizeListOptions(ListOptions{Sorts: []ListSort{{Field: "status", Order: "asc"}, {Field: "accountExpiresAt", Order: "asc"}}}).Sorts
	if compareCandidates(a, f, sorts) <= 0 || compareCandidates(f, a, sorts) >= 0 {
		t.Error("授权实例本地优先级 9 应排在族档位 5 之后")
	}
	instance.boundGroupLocalPriority = sql.NullInt64{}
	if compareCandidates(a, f, sorts) >= 0 {
		t.Error("绑定优先级为空时应回退到账户优先级 0")
	}
	instance.priority = 9
	instance.boundGroupLocalPriority = sql.NullInt64{Valid: true, Int64: 0}
	if compareCandidates(a, f, sorts) >= 0 {
		t.Error("绑定优先级 0 应覆盖账户优先级 9")
	}
	for _, local := range []sql.NullInt64{{}, {Valid: true, Int64: 0}, {Valid: true, Int64: 1}} {
		for _, raw := range []int{0, 1} {
			instance.superPriorityEnabled, instance.fallbackEnabled = raw, raw
			instance.boundGroupLocalSuperPriorityEnabled, instance.boundGroupLocalFallbackEnabled = local, local
			for _, field := range []string{"superPriority", "fallback"} {
				if got := candidateSortValue(a, field).number; got != boolSortValue(raw == 1 || local.Int64 == 1) {
					t.Errorf("%s local=%v raw=%d got=%d", field, local, raw, got)
				}
			}
		}
	}
}

func TestFamilyMixedSortNulls(t *testing.T) {
	at := sql.NullString{String: "2030-01-01", Valid: true}
	a := listMergeCandidate{account: &listRow{id: "a", name: "b", accountExpiresAt: at, lastUsedAt: at}}
	f := listMergeCandidate{family: &familyListRow{id: "f", name: "a"}}
	for _, field := range []string{"accountExpiresAt", "lastUsedAt"} {
		for _, order := range []string{"asc", "desc"} {
			sorts := []ListSort{{Field: "priority"}, {Field: field, Order: order}, {Field: "name"}}
			want := -1
			if field == "accountExpiresAt" && order == "desc" {
				want = 1
			}
			if compareCandidates(a, f, sorts) != want || compareCandidates(f, a, sorts) != -want {
				t.Errorf("unexpected NULL ordering for %s %s", field, order)
			}
			if compareCandidates(listMergeCandidate{account: &listRow{name: "b"}}, f, sorts) != 1 {
				t.Errorf("both NULL should compare by name for %s %s", field, order)
			}
		}
	}
}

func TestFamilyCreationTieBreak(t *testing.T) {
	a := listMergeCandidate{account: &listRow{id: "a", createdAt: "2026-12-02"}}
	f := listMergeCandidate{family: &familyListRow{id: "f", createdAt: "2026-12-01"}}
	if compareCandidates(a, f, []ListSort{{Field: "accountExpiresAt"}}) != 1 {
		t.Fatal("创建时间应先于 ID 排序")
	}
}
