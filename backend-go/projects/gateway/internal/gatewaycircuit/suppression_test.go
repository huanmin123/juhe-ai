package gatewaycircuit

import (
	"strings"
	"testing"
)

func newTestSuppressionStore(now func() int64, concurrency func(string) int, redisManaged bool) *LocalSuppressionStore {
	return NewLocalSuppressionStore(LocalSuppressionStoreOptions{
		Now:                now,
		AccountConcurrency: concurrency,
		CanUseProcessLocal: func() bool { return !redisManaged },
	})
}

func suppressibleAccount(id string) SuppressibleAccount {
	return SuppressibleAccount{SuppressibleGatewayAccount: SuppressibleGatewayAccount{ID: id}}
}

func TestSuppressLadderAndPrecheckRequired(t *testing.T) {
	now := int64(0)
	store := newTestSuppressionStore(func() int64 { return now }, nil, false)
	first := store.SuppressForGatewayFailure("acc", "acc", "transport:boom", "")
	if first.Action != SuppressionActionSuppressed || first.LocalFailureCount != 1 || first.DelayMs != 3000 || !first.HasDelayMs {
		t.Fatalf("first = %+v", first)
	}
	if first.Until == "" {
		t.Fatalf("until must be an RFC3339 instant")
	}
	// Failing again while suppressed keeps the count but does not advance the
	// ladder.
	second := store.SuppressForGatewayFailure("acc", "acc", "transport:boom", "")
	if second.LocalFailureCount != 1 || second.DelayMs != 3000 {
		t.Fatalf("second = %+v", second)
	}
	// Once the suppression expired the ladder advances.
	now = 3100
	third := store.SuppressForGatewayFailure("acc", "acc", "transport:boom", "")
	if third.LocalFailureCount != 2 || third.DelayMs != 5000 {
		t.Fatalf("third = %+v", third)
	}
	now = 8200
	fourth := store.SuppressForGatewayFailure("acc", "acc", "transport:boom", "")
	if fourth.LocalFailureCount != 3 || fourth.DelayMs != 10_000 {
		t.Fatalf("fourth = %+v", fourth)
	}
	// After the ladder: too short an observation delays the precheck.
	now = 14_000
	store.AgeSuppressionSinceForTest("acc", 14_000-5_000)
	fifth := store.SuppressForGatewayFailure("acc", "acc", "transport:boom", "")
	if fifth.Action != SuppressionActionSuppressed || fifth.DelayMs != 10_000 {
		t.Fatalf("fifth = %+v", fifth)
	}
	// A long observation period requires the precheck.
	now = 80_000
	store.AgeSuppressionSinceForTest("acc", 19_000)
	sixth := store.SuppressForGatewayFailure("acc", "acc", "transport:boom", "")
	if sixth.Action != SuppressionActionPrecheckRequired || sixth.HasDelayMs {
		t.Fatalf("sixth = %+v", sixth)
	}
	if store.CountVisibleSuppressions(func(string) bool { return false }) != 1 {
		t.Fatalf("visible suppressions = %d", store.CountVisibleSuppressions(func(string) bool { return false }))
	}
}

func TestFilterSuppressionsAndHalfOpenLease(t *testing.T) {
	now := int64(0)
	store := newTestSuppressionStore(func() int64 { return now }, nil, false)
	store.SuppressForGatewayFailure("suppressed", "suppressed", "transport:boom", "")
	accounts := []SuppressibleAccount{suppressibleAccount("clean"), suppressibleAccount("suppressed")}
	neverBlocking := func(string) bool { return false }
	result := store.FilterSuppressions(accounts, neverBlocking, SuppressionFilterOptions{})
	if result.SuppressedCount != 1 || len(result.Accounts) != 1 || result.Accounts[0].ID != "clean" {
		t.Fatalf("filter result = %+v", result)
	}
	if result.AllSuppressed {
		t.Fatalf("allSuppressed must be false")
	}
	if result.NextRetryAtMs == nil || *result.NextRetryAtMs != 3000 {
		t.Fatalf("nextRetryAtMs = %v", result.NextRetryAtMs)
	}
	if result.NextRetryAfterMs == nil || *result.NextRetryAfterMs != 3000 {
		t.Fatalf("nextRetryAfterMs = %v", result.NextRetryAfterMs)
	}
	// All suppressed: the wait window metadata flips.
	onlySuppressed := []SuppressibleAccount{suppressibleAccount("suppressed")}
	allResult := store.FilterSuppressions(onlySuppressed, neverBlocking, SuppressionFilterOptions{})
	if !allResult.AllSuppressed || len(allResult.Accounts) != 0 {
		t.Fatalf("all suppressed result = %+v", allResult)
	}
	// An expired suppression can acquire a half-open lease.
	now = 3001
	leaseResult := store.FilterSuppressions(onlySuppressed, neverBlocking, SuppressionFilterOptions{AcquireHalfOpenLease: true})
	if len(leaseResult.Accounts) != 1 || len(leaseResult.AcquiredHalfOpenLeases) != 1 {
		t.Fatalf("lease result = %+v", leaseResult)
	}
	lease := leaseResult.AcquiredHalfOpenLeases[0]
	if lease.Release() != true {
		t.Fatalf("release must succeed once")
	}
	if lease.Release() {
		t.Fatalf("second release must fail")
	}
	// While half_open with active concurrency, the account stays blocked.
	now = 3100
	concurrency := 1
	store2 := newTestSuppressionStore(func() int64 { return now }, func(string) int { return concurrency }, false)
	store2.Suppress("acc", 1000, "r", AvailabilityStatusHalfOpen, &suppressionMetadata{
		accountID: "acc", accountConcurrencyAccountID: "acc",
		halfOpenLeaseUntilMs: int64Ptr(now + 500), halfOpenLeaseID: strPtr("lease-1"),
	})
	blockedResult := store2.FilterSuppressions([]SuppressibleAccount{suppressibleAccount("acc")}, neverBlocking, SuppressionFilterOptions{})
	if blockedResult.SuppressedCount != 1 {
		t.Fatalf("half-open with concurrency must block: %+v", blockedResult)
	}
	if blockedResult.NextRetryAtMs == nil || *blockedResult.NextRetryAtMs != now+1000 {
		t.Fatalf("visible until with concurrency = %v", blockedResult.NextRetryAtMs)
	}
	// An expired half-open lease with no concurrency is reacquirable.
	concurrency = 0
	now = 3700
	acquirable := store2.FilterSuppressions([]SuppressibleAccount{suppressibleAccount("acc")}, neverBlocking, SuppressionFilterOptions{AcquireHalfOpenLease: true})
	if len(acquirable.AcquiredHalfOpenLeases) != 1 {
		t.Fatalf("expired half-open lease must be reacquirable: %+v", acquirable)
	}
}

// TestSuppressionDegradationActivation 已随 DegradeForGatewayFailure /
// ActivateRuntimeDegradation 写面退场删除（生产写面退场，见
// suppression.go 顶部注记）。

func TestSuppressionRedisManaged(t *testing.T) {
	now := int64(0)
	store := newTestSuppressionStore(func() int64 { return now }, nil, true)
	result := store.SuppressForGatewayFailure("acc", "acc", "r", "")
	if result.Action != SuppressionActionRedisManaged || result.LocalFailureCount != 0 {
		t.Fatalf("result = %+v", result)
	}
	if snapshot := store.SnapshotAvailability(func(string) bool { return false }); len(snapshot) != 0 {
		t.Fatalf("snapshot under redis = %+v", snapshot)
	}
	if filtered := store.FilterSuppressions([]SuppressibleAccount{suppressibleAccount("acc")}, func(string) bool { return false }, SuppressionFilterOptions{}); filtered.SuppressedCount != 0 || len(filtered.Accounts) != 1 {
		t.Fatalf("filter under redis = %+v", filtered)
	}
}

func TestDispatchPriorityTierPreservation(t *testing.T) {
	// Tiers: modelRank:familyFallback:familySuper:familyTier:childFallback:childSuper:childPriority.
	make := func(id string, priority int64, super, fallback bool) SuppressibleAccount {
		return SuppressibleAccount{
			SuppressibleGatewayAccount: SuppressibleGatewayAccount{ID: id},
			Priority:                   priority, SuperPriorityEnabled: super, FallbackEnabled: fallback,
		}
	}
	base := []SuppressibleAccount{make("a", 10, true, false), make("b", 10, false, false)}
	reordered := []SuppressibleAccount{make("b", 10, false, false), make("a", 10, true, false)}
	out := preserveDispatchPriorityTiers(base, reordered, nil)
	if out[0].ID != "a" || out[1].ID != "b" {
		t.Fatalf("tier order not preserved: %v", out)
	}
	if tier := DispatchPriorityTier(make("a", 3, true, true), map[string]int64{"a": 2}); tier != "2:1:0:3:0:1:0" {
		t.Fatalf("tier = %s", tier)
	}
	// 族内子账户：族级键先于子账户键，跨族重排不得越过族档位。
	familyChild := func(id string, familyTier, childPriority int64) SuppressibleAccount {
		return SuppressibleAccount{
			SuppressibleGatewayAccount: SuppressibleGatewayAccount{ID: id},
			FamilyID:                   "fam", FamilyTier: familyTier,
			ChildPriority: childPriority, FamilySuperPriorityEnabled: true,
		}
	}
	familyBase := []SuppressibleAccount{familyChild("f0", 0, 9), familyChild("f1", 1, 0)}
	familyReordered := []SuppressibleAccount{familyChild("f1", 1, 0), familyChild("f0", 0, 9)}
	familyOut := preserveDispatchPriorityTiers(familyBase, familyReordered, nil)
	if familyOut[0].ID != "f0" || familyOut[1].ID != "f1" {
		t.Fatalf("family tier order not preserved: %v", familyOut)
	}
	// Unknown model ranks fall back to rank 3.
	if tier := DispatchPriorityTier(make("z", 0, false, false), map[string]int64{}); !strings.HasPrefix(tier, "3:0:1:") {
		t.Fatalf("unknown tier = %s", tier)
	}
	// Without a rank map the rank is 0.
	if tier := DispatchPriorityTier(make("z", 0, false, false), nil); !strings.HasPrefix(tier, "0:0:1:") {
		t.Fatalf("no-map tier = %s", tier)
	}
}

func TestRuntimeKeyBuilding(t *testing.T) {
	key, err := GatewayAccountRuntimeKey(SuppressibleGatewayAccount{
		ID: "acc", AccessType: "authorized",
		BindingSystemAccountID: "sys", BoundGroupID: "grp", AccountAuthorizationID: "auth",
	})
	if err != nil || key != "acc:authorized:sys:grp:auth" {
		t.Fatalf("key = (%s, %v)", key, err)
	}
	if _, err := GatewayAccountRuntimeKey(SuppressibleGatewayAccount{ID: "acc", AccessType: "authorized"}); err == nil ||
		err.Error() != "授权账户运行态键缺少绑定上下文" {
		t.Fatalf("missing binding error = %v", err)
	}
	if RuntimeAccountIDFromKey("acc:authorized:sys") != "acc" || RuntimeAccountIDFromKey("acc") != "acc" {
		t.Fatalf("runtime account id extraction failed")
	}
	if GatewayAccountConcurrencyAccountID("acc", "source") != "source" || GatewayAccountConcurrencyAccountID("acc", "") != "acc" {
		t.Fatalf("concurrency account id failed")
	}
}

func TestLocalSuppressionExhaustedContract(t *testing.T) {
	failure := LocalSuppressionExhaustedFailureResponse(int64Ptr(1500))
	if failure.StatusCode != 503 {
		t.Fatalf("status = %d", failure.StatusCode)
	}
	if failure.Message != "所有上游账户正在临时隔离，请稍后重试" {
		t.Fatalf("message = %s", failure.Message)
	}
	if failure.ErrorType != "service_unavailable" || failure.ErrorCode != "upstream_retryable_error" || failure.ErrorPhase != "dispatch" {
		t.Fatalf("error contract = %+v", failure)
	}
	if failure.RetryAfterMs == nil || *failure.RetryAfterMs != 1500 {
		t.Fatalf("retryAfter = %+v", failure.RetryAfterMs)
	}
	if key := RecoverableSuppressionScopeKey("sys", "", "grp"); key != "sys::grp" {
		t.Fatalf("scope key = %s", key)
	}
	if key := RecoverableSuppressionScopeKey("sys", "key", "grp"); key != "sys:key:grp" {
		t.Fatalf("scope key = %s", key)
	}
}
