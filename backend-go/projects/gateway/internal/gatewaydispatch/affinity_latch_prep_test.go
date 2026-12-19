package gatewaydispatch

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaysession"
)

type claimOwnerAffinity struct {
	fakeAffinity
	owner      string
	orderCalls int
}

func (f *claimOwnerAffinity) ClaimAsync(ctx context.Context, sessionAffinityKey, proposedAccountID string, scope AffinityScope) (string, bool) {
	return f.owner, f.owner != ""
}

func (f *claimOwnerAffinity) OrderAsync(ctx context.Context, accounts []AccountCandidate, sessionAffinityKey string, options AffinityOrderingOptions) ([]AccountCandidate, error) {
	f.orderCalls++
	return accounts, nil
}

// 首次排序与 claim 后的重排都走真实会话服务。名额端口记录是否越过高层。
type familyTierAffinity struct {
	*slotPlanAffinity
	service *gatewaysession.AffinityService
}

func (f *familyTierAffinity) OrderAsync(ctx context.Context, accounts []AccountCandidate, key string, options AffinityOrderingOptions) ([]AccountCandidate, error) {
	f.orderCalls++
	return f.service.OrderOpenAIAccountsBySessionAffinityAsync(ctx, accounts, key, gatewaysession.DispatchOrderingOptions{
		GroupType: options.GroupType, SchedulingPolicy: options.SchedulingPolicy,
		ModelPriority: &gatewaysession.GatewayAccountModelPriority{RankByAccountID: options.ModelPriority.RankByAccountID},
	})
}

func TestPrepareDispatchAccountsFamilyTierClaim(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	accounts := testAccounts("higher", "owner")
	accounts[0].FamilyID, accounts[1].FamilyID = "high", "low"
	accounts[0].FamilyTier, accounts[1].FamilyTier = 1, 2
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "family-session"
	service, err := gatewaysession.NewAffinityService(gatewaysession.AffinityConfig{Secret: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	scope := &gatewaysession.OpenAIGatewaySessionAffinityScope{SystemAccountID: input.SystemAccountID, GroupID: input.GroupID}
	if _, ok := service.ClaimOpenAIAccountForSessionAsync(context.Background(), input.SessionAffinityKey, "owner", scope); !ok {
		t.Fatal("claim failed")
	}
	affinity := &familyTierAffinity{service: service, slotPlanAffinity: &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"}, established: true,
		plan: SessionAffinitySlotPlan{PreferredAccountID: "owner"},
	}}
	engine.Affinity = affinity
	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "higher" || result.SessionAffinityOwnerAccountID != "owner" ||
		affinity.orderCalls != 2 || affinity.planCalls != 0 {
		t.Fatalf("accounts=%v owner=%s orderCalls=%d planCalls=%d", accountIDs(result.Accounts), result.SessionAffinityOwnerAccountID, affinity.orderCalls, affinity.planCalls)
	}
}

func TestPrepareDispatchAccountsDoesNotRePromoteBusyAffinityOwner(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &claimOwnerAffinity{owner: "a-1"}
	engine.Affinity = affinity
	// a-1 is at its hard concurrency limit; a-2 is free. Capacity ordering puts
	// a-2 first; the claim returns a-1 but must not re-promote the busy owner.
	engine.Concurrency = &mapBackedConcurrencyStore{current: map[string]int{"a-1": 4}}
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-latch-prep"

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.SessionAffinityOwnerAccountID != "a-1" {
		t.Fatalf("owner = %q, want a-1", result.SessionAffinityOwnerAccountID)
	}
	if !result.SessionAffinityOwnerBusy {
		t.Fatal("hard-busy owner must be reported to the final settlement")
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, want a-2 first", accountIDs(result.Accounts))
	}
	// Only the initial OrderAsync at preparation entry; the claim must not add
	// a second reorder for the busy owner.
	if affinity.orderCalls != 1 {
		t.Fatalf("order calls = %d, want 1 (initial only)", affinity.orderCalls)
	}
}
