package gatewaysession

import (
	"context"
	"fmt"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func idsOf(accounts []gatewayruntimecache.OpenAIAccountSecret) []string {
	out := make([]string, 0, len(accounts))
	for _, account := range accounts {
		out = append(out, account.ID)
	}
	return out
}

func equalIDs(a []string, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOrderAffinityFamilyTiers(t *testing.T) {
	type account = gatewayruntimecache.OpenAIAccountSecret
	for _, tc := range []struct {
		name      string
		configure func(peer, owner *account)
		promote   bool
	}{
		{"family_fallback", func(_, o *account) { o.FamilyFallbackEnabled = true }, false},
		{"family_super", func(p, _ *account) { p.FamilySuperPriorityEnabled = true }, false},
		{"family_tier", func(p, o *account) { p.FamilyTier, o.FamilyTier = 2, 10 }, false},
		{"family_before_child", func(p, o *account) { p.FallbackEnabled, o.FamilyTier = true, 1 }, false},
		{"child_fallback", func(_, o *account) { o.FallbackEnabled = true }, false},
		{"child_super", func(p, _ *account) { p.SuperPriorityEnabled = true }, false},
		{"child_priority", func(_, o *account) { o.Priority = 1 }, false},
		{"same_tier", func(_, _ *account) {}, true},
		{"standalone_equal", func(p, o *account) {
			p.FamilyID, p.SuperPriorityEnabled, p.Priority = "", true, 2
			o.FamilySuperPriorityEnabled, o.FamilyTier = true, 2
		}, true},
		{"standalone_higher", func(p, o *account) { p.FamilyID, o.FamilyFallbackEnabled = "", true }, false},
	} {
		for _, soft := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/soft_%d", tc.name, soft), func(t *testing.T) {
				service, _, _ := newTestAffinityService(t, nil)
				peer, owner := testAccount("peer", 0, nil), testAccount("owner", 0, nil)
				peer.FamilyID, owner.FamilyID = "p", "o"
				tc.configure(&peer, &owner)
				scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys", GroupID: "grp"}
				if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), "session", owner.ID, scope); !ok {
					t.Fatal("claim failed")
				}
				opts := DispatchOrderingOptions{GroupType: GroupTypePersonal}
				if soft > 0 {
					opts.SchedulingPolicy = &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: soft}
				}
				ordered, err := service.OrderOpenAIAccountsBySessionAffinityAsync(context.Background(), []account{peer, owner}, "session", opts)
				if err != nil || len(ordered) != 2 || (ordered[0].ID == owner.ID) != tc.promote {
					t.Fatalf("soft=%d ordered=%v err=%v want owner first=%v", soft, idsOf(ordered), err, tc.promote)
				}
			})
		}
	}
}

func TestOrderAffinityFamilyTierOverrides(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys", GroupID: "grp"}
	service.RememberOpenAIAccountTrafficMigrationPreference("source", "target", scope)
	peer, target := testAccount("peer", 0, nil), testAccount("target", 0, nil)
	target.FamilyID, target.FamilyTier = "family", 9
	opts := DispatchOrderingOptions{GroupType: GroupTypePersonal, TrafficMigrationScope: scope,
		SchedulingPolicy: &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 3}}
	assertFirst := func(want string) {
		t.Helper()
		ordered, err := service.OrderOpenAIAccountsBySessionAffinity([]gatewayruntimecache.OpenAIAccountSecret{peer, target}, "", opts)
		if err != nil || len(ordered) != 2 || ordered[0].ID != want {
			t.Fatalf("ordered=%v err=%v want first=%s", idsOf(ordered), err, want)
		}
	}
	assertFirst("target") // 显式迁移优先于族档位。
	opts.ModelPriority = &GatewayAccountModelPriority{RankByAccountID: map[string]int{"peer": 0, "target": 1}}
	assertFirst("peer") // 模型档位优先于显式迁移。
	peer.CurrentConcurrency = ptrInt(peer.ConcurrencyLimit)
	assertFirst("target") // 硬忙优先于模型档位。
}

func TestOrderPersonalPromotesBoundAccount(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	key := "aff_v1_order-personal"
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("a", 10, nil),
		testAccount("b", 10, nil),
		testAccount("c", 10, nil),
	}
	if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), key, "b", scope); !ok {
		t.Fatal("claim failed")
	}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, key, DispatchOrderingOptions{GroupType: GroupTypePersonal})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	// b moves to the front of its equal-tier run; peer order is preserved
	// (same-layer latch does not rotate peers).
	want := []string{"b", "a", "c"}
	if !equalIDs(idsOf(ordered), want) {
		t.Fatalf("ordered = %v, want %v", idsOf(ordered), want)
	}
}

func TestOrderPersonalStopsPromotionAtBetterPeer(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	key := "aff_v1_order-stop"
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("a", 10, nil),
		testAccount("b", 5, nil),
		testAccount("c", 5, nil),
	}
	// b is bound; a is strictly better (higher priority), so b cannot pass a
	// but can rotate with c.
	if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), key, "b", scope); !ok {
		t.Fatal("claim failed")
	}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, key, DispatchOrderingOptions{GroupType: GroupTypePersonal})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	want := []string{"a", "b", "c"}
	if !equalIDs(idsOf(ordered), want) {
		t.Fatalf("ordered = %v, want %v", idsOf(ordered), want)
	}
}

func TestOrderPersonalBoundNormalStaysBelowSuperPriority(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	key := "aff_v1_order-super"
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("a", 10, nil),
		testAccount("b", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.SuperPriorityEnabled = true }),
	}
	if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), key, "a", scope); !ok {
		t.Fatal("claim failed")
	}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, key, DispatchOrderingOptions{GroupType: GroupTypePersonal})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	// super priority is a higher dispatch layer; the bound normal account
	// cannot promote over it (and the removal of the old anySuperPriority
	// short-circuit no longer disables affinity for the whole group).
	if !equalIDs(idsOf(ordered), []string{"a", "b"}) {
		t.Fatalf("ordered = %v, want normal bound below super", idsOf(ordered))
	}
}

func TestOrderPersonalWithoutBindingUnchanged(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	accounts := []gatewayruntimecache.OpenAIAccountSecret{testAccount("a", 1, nil), testAccount("b", 2, nil)}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, "aff_v1_none", DispatchOrderingOptions{GroupType: GroupTypePersonal})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	if !equalIDs(idsOf(ordered), []string{"a", "b"}) {
		t.Fatalf("ordered = %v, want unchanged", idsOf(ordered))
	}
}

func TestOrderTrafficMigrationPreferencePutsTargetFirst(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	service.RememberOpenAIAccountTrafficMigrationPreference("source", "target", scope)
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("target", 5, nil),
		testAccount("x", 5, nil),
		testAccount("y", 5, nil),
	}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, "", DispatchOrderingOptions{
		GroupType:             GroupTypePersonal,
		TrafficMigrationScope: scope,
	})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	want := []string{"target", "x", "y"}
	if !equalIDs(idsOf(ordered), want) {
		t.Fatalf("ordered = %v, want %v", idsOf(ordered), want)
	}
}

func TestOrderSoftConcurrencyPrefersBoundAndLessLoaded(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	key := "aff_soft_1"
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("busy", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(4) }),
		testAccount("free", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
		testAccount("bound", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
	}
	if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), key, "bound", scope); !ok {
		t.Fatal("claim failed")
	}
	policy := &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 5}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, key, DispatchOrderingOptions{
		GroupType:        GroupTypePersonal,
		SchedulingPolicy: policy,
	})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	// bound wins via affinityAllowed; free/busy tie on softBusy=false and load
	// ratio decides (1/5 vs 4/5).
	want := []string{"bound", "free", "busy"}
	if !equalIDs(idsOf(ordered), want) {
		t.Fatalf("ordered = %v, want %v", idsOf(ordered), want)
	}
}

func TestOrderSoftConcurrencyHardBusyLast(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("busy", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(10) }),
		testAccount("free", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
	}
	policy := &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 5}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, "", DispatchOrderingOptions{
		GroupType:        GroupTypePersonal,
		SchedulingPolicy: policy,
	})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	if !equalIDs(idsOf(ordered), []string{"free", "busy"}) {
		t.Fatalf("ordered = %v, want [free busy]", idsOf(ordered))
	}
}

func TestOrderSoftConcurrencyOwnerYieldsAtThreshold(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	key := "aff_soft_owner"
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("owner", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(5) }),
		testAccount("peer", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
	}
	if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), key, "owner", scope); !ok {
		t.Fatal("claim failed")
	}
	policy := &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 5}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, key, DispatchOrderingOptions{
		GroupType:        GroupTypePersonal,
		SchedulingPolicy: policy,
	})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	// The owner is soft-busy (5/5), so the healthy peer must lead; the owner
	// keeps affinity only when it drops below the threshold.
	if !equalIDs(idsOf(ordered), []string{"peer", "owner"}) {
		t.Fatalf("ordered = %v, want [peer owner]", idsOf(ordered))
	}
}

func TestOrderSoftConcurrencyTrafficMigrationTargetFirst(t *testing.T) {
	service, _, _ := newTestAffinityService(t, nil)
	accounts := []gatewayruntimecache.OpenAIAccountSecret{
		testAccount("a", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
		testAccount("b", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
		testAccount("target", 10, func(a *gatewayruntimecache.OpenAIAccountSecret) { a.CurrentConcurrency = ptrInt(1) }),
	}
	policy := &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 5}
	ordered, err := service.OrderOpenAIAccountsBySessionAffinity(accounts, "", DispatchOrderingOptions{
		GroupType:        GroupTypePersonal,
		SchedulingPolicy: policy,
	})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	if !equalIDs(idsOf(ordered), []string{"a", "b", "target"}) {
		t.Fatalf("ordered = %v, want stable input order", idsOf(ordered))
	}
	// The explicit traffic-migration preference still overrides load order.
	scope := &OpenAIGatewaySessionAffinityScope{SystemAccountID: "sys-1", GroupID: "grp-1"}
	service.RememberOpenAIAccountTrafficMigrationPreference("source", "target", scope)
	ordered, err = service.OrderOpenAIAccountsBySessionAffinity(accounts, "", DispatchOrderingOptions{
		GroupType:             GroupTypePersonal,
		SchedulingPolicy:      policy,
		TrafficMigrationScope: scope,
	})
	if err != nil {
		t.Fatalf("order error: %v", err)
	}
	if !equalIDs(idsOf(ordered), []string{"target", "a", "b"}) {
		t.Fatalf("ordered = %v, want target first", idsOf(ordered))
	}
}

func TestCompareGatewayAccountModelPriorityProjection(t *testing.T) {
	priority := &GatewayAccountModelPriority{RankByAccountID: map[string]int{
		"direct": ModelPriorityRankDirect,
		"mapped": ModelPriorityRankMapping,
		"none":   ModelPriorityRankUnsupported,
	}}
	if delta := CompareGatewayAccountModelPriority("direct", "mapped", priority); delta >= 0 {
		t.Fatalf("direct vs mapped delta = %d", delta)
	}
	if delta := CompareGatewayAccountModelPriority("missing", "direct", priority); delta <= 0 {
		t.Fatalf("missing (unsupported) vs direct delta = %d", delta)
	}
	if delta := CompareGatewayAccountModelPriority("x", "y", nil); delta != 0 {
		t.Fatalf("nil priority delta = %d", delta)
	}
}
