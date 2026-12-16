package gatewaydispatch

import (
	"context"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// slotPlanAffinity 在 claim 结果之上实现会话名额端口，记录准备期传入的
// 候选顺序与预算，用于验证准备层接线。
type slotPlanAffinity struct {
	*claimOwnerAffinity
	plan           SessionAffinitySlotPlan
	planErr        error
	established    bool
	gotBudget      int64
	gotEstablished bool
	planCalls      int
	candidates     []SessionSlotCandidate
}

func (f *slotPlanAffinity) ClaimWithStateAsync(ctx context.Context, sessionAffinityKey, proposedAccountID string, scope AffinityScope) (string, bool, bool) {
	return f.owner, f.established, f.owner != ""
}

func (f *slotPlanAffinity) PlanSessionSlot(ctx context.Context, sessionAffinityKey, ownerAccountID string, ownerEstablished bool, candidates []SessionSlotCandidate, waitBudgetMs int64) (SessionAffinitySlotPlan, error) {
	f.planCalls++
	f.gotBudget = waitBudgetMs
	f.gotEstablished = ownerEstablished
	f.candidates = append([]SessionSlotCandidate(nil), candidates...)
	return f.plan, f.planErr
}

func (f *slotPlanAffinity) ConfirmSessionSlot(ctx context.Context, sessionAffinityKey, expectedOwner, newOwner string, cap int) bool {
	return true
}

func TestPrepareDispatchAccountsAppliesSessionSlotPlan(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan: SessionAffinitySlotPlan{
			PreferredAccountID: "a-2",
			Fallback:           true,
			WaitedMs:           600,
		},
	}
	engine.Affinity = affinity
	audit := &frozenAudit{sink: &fakeAuditSink{}}
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-slot-prep"
	input.AuditCapture = audit

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.SessionAffinityOwnerAccountID != "a-1" {
		t.Fatalf("owner = %q, want a-1", result.SessionAffinityOwnerAccountID)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, want a-2 first", accountIDs(result.Accounts))
	}
	if !result.SessionAffinitySlotFallback || !result.SessionAffinityWaitPlanned {
		t.Fatalf("slot flags = fallback:%v waitPlanned:%v", result.SessionAffinitySlotFallback, result.SessionAffinityWaitPlanned)
	}
	if result.SessionAffinityWaitRemainingMs != 1400 {
		t.Fatalf("wait remaining = %d, want 1400", result.SessionAffinityWaitRemainingMs)
	}
	if affinity.gotBudget != engine.Config.SessionAffinityOwnerWaitBudgetMs {
		t.Fatalf("slot budget = %d, want %d", affinity.gotBudget, engine.Config.SessionAffinityOwnerWaitBudgetMs)
	}
	if !affinity.gotEstablished {
		t.Fatal("preparation must pass claim-established state into slot planning")
	}
	if len(affinity.candidates) != 2 || affinity.candidates[0].AccountID != "a-1" || affinity.candidates[1].AccountID != "a-2" {
		t.Fatalf("slot candidates = %+v", affinity.candidates)
	}
	found := false
	for _, label := range audit.metadata {
		if label == "session_affinity_slot" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("audit metadata = %v, want session_affinity_slot", audit.metadata)
	}
}

func TestPrepareDispatchAccountsDoesNotPromoteBusyOwnerViaSlotPlan(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-1"},
	}
	engine.Affinity = affinity
	engine.Concurrency = &mapBackedConcurrencyStore{current: map[string]int{"a-1": 4}}
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-slot-busy-owner"

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, busy owner must stay behind", accountIDs(result.Accounts))
	}
	if result.SessionAffinityOwnerAccountID != "a-1" || !result.SessionAffinityOwnerBusy {
		t.Fatalf("owner settlement = %q busy=%v", result.SessionAffinityOwnerAccountID, result.SessionAffinityOwnerBusy)
	}
	if affinity.gotEstablished {
		t.Fatal("owner 硬忙时名额规划必须免等待（claim-established 传 false）")
	}
}

// TestPrepareDispatchAccountsDoesNotPromoteLowerTierSessionOwner（T389）：
// 低层 owner 的存量会话在更高层可选时，不得被名额首选提到更高层之前。
// 亲和 OrderAsync fake 原样返回，不自行跨层提升。
func TestPrepareDispatchAccountsDoesNotPromoteLowerTierSessionOwner(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	accounts := testAccounts("higher", "lower-owner", "lower-peer")
	accounts[0].Priority = 1
	accounts[1].Priority = 2
	accounts[2].Priority = 2
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "lower-owner"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "lower-owner"},
	}
	engine.Affinity = affinity
	audit := &frozenAudit{sink: &fakeAuditSink{}}
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-t389-lower-owner"
	input.AuditCapture = audit

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 3 || result.Accounts[0].ID != "higher" {
		t.Fatalf("accounts = %v, want higher first", accountIDs(result.Accounts))
	}
	if result.SessionAffinityOwnerAccountID != "lower-owner" {
		t.Fatalf("owner = %q, want lower-owner", result.SessionAffinityOwnerAccountID)
	}
	if result.SessionAffinityWaitPlanned || result.SessionAffinitySlotFallback {
		t.Fatalf("slot flags = waitPlanned:%v fallback:%v, want both false", result.SessionAffinityWaitPlanned, result.SessionAffinitySlotFallback)
	}
	if affinity.planCalls != 0 {
		t.Fatalf("planCalls = %d, want 0", affinity.planCalls)
	}
	for _, label := range audit.metadata {
		if label == "session_affinity_slot" {
			t.Fatalf("audit metadata = %v, want no session_affinity_slot", audit.metadata)
		}
	}
}

// TestPrepareDispatchAccountsKeepsHigherTierForNewSession（T389）：新会话首
// 候选即更高层 owner 时，名额规划照常执行且不前移，仍按层序落更高层。
func TestPrepareDispatchAccountsKeepsHigherTierForNewSession(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	accounts := testAccounts("higher", "lower")
	accounts[0].Priority = 1
	accounts[1].Priority = 2
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "higher"},
		established:        false,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "higher"},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-t389-new-session"

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "higher" {
		t.Fatalf("accounts = %v, want higher first", accountIDs(result.Accounts))
	}
	if !result.SessionAffinityWaitPlanned {
		t.Fatal("slot plan must run for new session whose owner tier has no selectable tier ahead")
	}
	if result.SessionAffinitySlotFallback {
		t.Fatal("new session at higher tier must not fallback")
	}
	if affinity.planCalls != 1 {
		t.Fatalf("planCalls = %d, want 1", affinity.planCalls)
	}
}

// promoteOwnerAffinity 模拟亲和排序把 claimed owner 提回首部；用于验证准备层
// 的降级 owner 守卫会跳过这次二次排序（T304）。
type promoteOwnerAffinity struct {
	*slotPlanAffinity
}

func (f *promoteOwnerAffinity) OrderAsync(_ context.Context, accounts []AccountCandidate, _ string, _ AffinityOrderingOptions) ([]AccountCandidate, error) {
	f.orderCalls++
	ordered := make([]AccountCandidate, 0, len(accounts))
	for _, account := range accounts {
		if account.ID == "a-1" {
			ordered = append(ordered, account)
			break
		}
	}
	for _, account := range accounts {
		if account.ID != "a-1" {
			ordered = append(ordered, account)
		}
	}
	return ordered, nil
}

func TestPrepareDispatchAccountsDoesNotPromoteDegradedAffinityOwner(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	engine.Latency = &flagLatencyPort{applied: true, degraded: []string{"a-1"}}
	affinity := &promoteOwnerAffinity{slotPlanAffinity: &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-2"},
	}}
	engine.Affinity = affinity
	audit := &frozenAudit{sink: &fakeAuditSink{}}
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-degraded-owner-reorder"
	input.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{}
	input.AuditCapture = audit

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, degraded owner must stay behind", accountIDs(result.Accounts))
	}
	if result.SessionAffinityOwnerAccountID != "a-1" {
		t.Fatalf("owner = %q, want a-1", result.SessionAffinityOwnerAccountID)
	}
	if affinity.orderCalls != 1 {
		t.Fatalf("order calls = %d, want 1 (initial only; degraded owner reorder skipped)", affinity.orderCalls)
	}
	if affinity.gotEstablished {
		t.Fatal("降级 owner 的名额规划必须按新会话处理（established=false），不得等待降级账户名额")
	}
	// owner 始终保留在名额候选：端口以 owner 定位等待对象；降级 owner 的抑制
	// 由准备层前移守卫负责，不能靠从候选表删除掩盖。
	if got := candidateIDs(affinity.candidates); len(got) != 2 || got[0] != "a-1" || got[1] != "a-2" {
		t.Fatalf("candidates = %v, want [a-1 a-2]（降级 owner 必须保留）", got)
	}
	claim := auditDetailForLabel(t, audit, "session_affinity_claim")
	if got, ok := claim["latencyDegradedOwner"].(bool); !ok || !got {
		t.Fatalf("session_affinity_claim latencyDegradedOwner = %v, want true", claim["latencyDegradedOwner"])
	}
}

func auditDetailForLabel(t *testing.T, audit *frozenAudit, label string) map[string]any {
	t.Helper()
	for index, current := range audit.metadata {
		if current != label {
			continue
		}
		if index < len(audit.details) {
			return audit.details[index]
		}
	}
	t.Fatalf("audit metadata %q not found: %v", label, audit.metadata)
	return nil
}

// promoteOnClaimAffinity 首次 OrderAsync 保持候选原序（非 owner 领先），
// 之后的亲和 claim 重排把 owner 提回首部；用于区分准备层二次排序是否执行。
type promoteOnClaimAffinity struct {
	*slotPlanAffinity
}

func (f *promoteOnClaimAffinity) OrderAsync(_ context.Context, accounts []AccountCandidate, _ string, _ AffinityOrderingOptions) ([]AccountCandidate, error) {
	f.orderCalls++
	if f.orderCalls == 1 {
		return accounts, nil
	}
	ordered := make([]AccountCandidate, 0, len(accounts))
	for _, account := range accounts {
		if account.ID == "a-1" {
			ordered = append(ordered, account)
			break
		}
	}
	for _, account := range accounts {
		if account.ID != "a-1" {
			ordered = append(ordered, account)
		}
	}
	return ordered, nil
}

// TestPrepareDispatchAccountsKeepsAffinityWhenAllDegraded：全员降级时降级尾
// 分区被旁路（保留原候选顺序），此时亲和 claim 二次排序仍必须生效；否则
// owner 被误抑制、每请求跨账户切换（T304 复审 P1-1）。
func TestPrepareDispatchAccountsKeepsAffinityWhenAllDegraded(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	engine.Latency = &flagLatencyPort{applied: true, degraded: []string{"a-1", "a-2"}, bypassAll: true}
	affinity := &promoteOnClaimAffinity{slotPlanAffinity: &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-1"},
	}}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, testAccounts("a-2", "a-1"))
	input.SessionAffinityKey = "aff-all-degraded-reorder"
	input.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{}

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if affinity.orderCalls != 2 {
		t.Fatalf("order calls = %d, want 2（全员降级时亲和不被抑制）", affinity.orderCalls)
	}
	if len(result.Accounts) == 0 || result.Accounts[0].ID != "a-1" {
		t.Fatalf("accounts = %v, owner must be re-promoted by affinity", accountIDs(result.Accounts))
	}
}

// TestPlanSessionAffinitySlotExcludesDegradedCandidatesWhenHealthyExist：存在
// 健康候选时，降级账户不得进入名额候选，否则健康账户名额全满时名额端口仍会
// 选中降级账户并前移（T304 复审 R1）。
func TestPlanSessionAffinitySlotExcludesDegradedCandidatesWhenHealthyExist(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "peer"},
	}
	engine.Affinity = affinity
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	sameTierHealthy := testAccounts("same-healthy")[0]
	sameTierHealthy.Priority = 1
	otherTierHealthy := testAccounts("other-healthy")[0]
	otherTierHealthy.Priority = 2
	sameTierDegraded := testAccounts("same-degraded")[0]
	sameTierDegraded.Priority = 1
	otherTierDegraded := testAccounts("other-degraded")[0]
	otherTierDegraded.Priority = 2
	accounts := []AccountCandidate{owner, sameTierHealthy, otherTierHealthy, sameTierDegraded, otherTierDegraded}
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-order"
	plan, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		map[string]struct{}{"same-degraded": {}, "other-degraded": {}}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	if plan.PreferredAccountID != "peer" {
		t.Fatalf("preferred = %q", plan.PreferredAccountID)
	}
	got := make([]string, 0, len(affinity.candidates))
	for _, candidate := range affinity.candidates {
		got = append(got, candidate.AccountID)
	}
	want := []string{"owner", "same-healthy"}
	if len(got) != len(want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("candidates = %v, want %v", got, want)
		}
	}
}

// TestPlanSessionAffinitySlotKeepsDegradedCandidatesWhenAllDegraded：全员降级
// 时没有可选健康账户，降级候选必须保留，名额分配与既有行为一致。
func TestPlanSessionAffinitySlotKeepsDegradedCandidatesWhenAllDegraded(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "peer-degraded"},
	}
	engine.Affinity = affinity
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	peerDegraded := testAccounts("peer-degraded")[0]
	peerDegraded.Priority = 1
	accounts := []AccountCandidate{owner, peerDegraded}
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-all-degraded"
	_, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		map[string]struct{}{"owner": {}, "peer-degraded": {}}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	got := make([]string, 0, len(affinity.candidates))
	for _, candidate := range affinity.candidates {
		got = append(got, candidate.AccountID)
	}
	want := []string{"owner", "peer-degraded"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestPrepareDispatchAccountsDoesNotPromoteDegradedOwnerViaSlotPlan(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	engine.Latency = &flagLatencyPort{applied: true, degraded: []string{"a-1"}}
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-1"},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-degraded-owner-slot"
	input.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{}

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, degraded owner must not be moved to front", accountIDs(result.Accounts))
	}
	if result.SessionAffinityOwnerAccountID != "a-1" {
		t.Fatalf("owner = %q, want a-1", result.SessionAffinityOwnerAccountID)
	}
	if affinity.gotEstablished {
		t.Fatal("降级 owner 的名额规划必须按新会话处理（established=false）")
	}
}

// softBusySlotPlanAffinity 模拟真实亲和排序在 owner 达到软阈值后把 peer
// 排到 owner 之前；名额规划仍可能偏好 owner，用于验证准备层不得把它提回。
type softBusySlotPlanAffinity struct {
	*slotPlanAffinity
}

func (f *softBusySlotPlanAffinity) OrderAsync(_ context.Context, accounts []AccountCandidate, _ string, _ AffinityOrderingOptions) ([]AccountCandidate, error) {
	ordered := make([]AccountCandidate, 0, len(accounts))
	for _, account := range accounts {
		if account.ID != "a-1" {
			ordered = append(ordered, account)
		}
	}
	for _, account := range accounts {
		if account.ID == "a-1" {
			ordered = append(ordered, account)
		}
	}
	return ordered, nil
}

func TestPrepareDispatchAccountsDoesNotPromoteSoftBusyOwnerViaSlotPlan(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &softBusySlotPlanAffinity{slotPlanAffinity: &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-1"},
	}}
	engine.Affinity = affinity
	engine.Concurrency = &mapBackedConcurrencyStore{current: map[string]int{"a-1": 2}}
	policy := &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 2}
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-slot-soft-owner"
	input.GroupAccess = ordinaryGroupAccess(policy)

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, soft-busy owner must stay behind", accountIDs(result.Accounts))
	}
	if result.SessionAffinityOwnerAccountID != "a-1" || !result.SessionAffinityOwnerSoftBusy {
		t.Fatalf("owner settlement = %q softBusy=%v", result.SessionAffinityOwnerAccountID, result.SessionAffinityOwnerSoftBusy)
	}
	if result.SessionAffinityOwnerBusy {
		t.Fatal("soft-busy owner must not be reported as hard busy")
	}
}

func TestPrepareDispatchAccountsSoftBusyOwnerAllowsFallbackMove(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &softBusySlotPlanAffinity{slotPlanAffinity: &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-2", Fallback: true},
	}}
	engine.Affinity = affinity
	engine.Concurrency = &mapBackedConcurrencyStore{current: map[string]int{"a-1": 2}}
	policy := &gatewayruntimecache.GroupSchedulingPolicy{DefaultSoftConcurrency: 2}
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-slot-soft-fallback"
	input.GroupAccess = ordinaryGroupAccess(policy)

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(result.Accounts) != 2 || result.Accounts[0].ID != "a-2" {
		t.Fatalf("accounts = %v, fallback account must still move to front", accountIDs(result.Accounts))
	}
	if !result.SessionAffinitySlotFallback || !result.SessionAffinityOwnerSoftBusy {
		t.Fatalf("slot flags = fallback:%v softBusy:%v", result.SessionAffinitySlotFallback, result.SessionAffinityOwnerSoftBusy)
	}
}

func TestPrepareDispatchAccountsSkipsSlotPlanOnPortError(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		planErr:            errors.New("redis unavailable"),
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2"))
	input.SessionAffinityKey = "aff-slot-error"

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.SessionAffinityWaitPlanned || result.SessionAffinitySlotFallback {
		t.Fatalf("advisory slot error must not plan wait: planned=%v fallback=%v",
			result.SessionAffinityWaitPlanned, result.SessionAffinitySlotFallback)
	}
}

func TestPrepareDispatchAccountsCapsSlotBudgetByRequestBudget(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-1"},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, testAccounts("a-1"))
	input.SessionAffinityKey = "aff-slot-budget"
	input.ServerRetryBudget = gatewaypreauth.NewServerRetryBudget(900, gatewaypreauth.SystemClock{})

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if affinity.gotBudget > 900 {
		t.Fatalf("slot budget = %d, want <= 900", affinity.gotBudget)
	}
	if result.SessionAffinityWaitRemainingMs != affinity.gotBudget {
		t.Fatalf("wait remaining = %d, want %d", result.SessionAffinityWaitRemainingMs, affinity.gotBudget)
	}
}

// interleaveDegradedOnClaimAffinity 模拟真实亲和比较器：首次排序直通（保持热
// 质量 + 降级尾分区结果），claim 二次排序把降级账户提到健康账户之前——真实
// 比较器没有降级维度（T304 复审 N1）。
type interleaveDegradedOnClaimAffinity struct {
	*slotPlanAffinity
}

func (f *interleaveDegradedOnClaimAffinity) OrderAsync(_ context.Context, accounts []AccountCandidate, _ string, _ AffinityOrderingOptions) ([]AccountCandidate, error) {
	f.orderCalls++
	if f.orderCalls == 1 {
		return accounts, nil
	}
	ordered := make([]AccountCandidate, 0, len(accounts))
	for _, account := range accounts {
		if account.ID == "a-3" {
			ordered = append(ordered, account)
			break
		}
	}
	for _, account := range accounts {
		if account.ID != "a-3" {
			ordered = append(ordered, account)
		}
	}
	return ordered, nil
}

// TestPrepareDispatchAccountsRepartitionsDegradedTailAfterClaimReorder：亲和
// claim 二次排序之后必须重做降级尾分区，否则没有降级维度的比较器会把降级
// 账户提回健康账户之前（T304 复审 N1）。
func TestPrepareDispatchAccountsRepartitionsDegradedTailAfterClaimReorder(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	engine.Latency = &flagLatencyPort{applied: true, degraded: []string{"a-3"}}
	affinity := &interleaveDegradedOnClaimAffinity{slotPlanAffinity: &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-2"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-1"},
	}}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2", "a-3"))
	input.SessionAffinityKey = "aff-degraded-claim-reorder"
	input.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{}

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if affinity.orderCalls != 2 {
		t.Fatalf("order calls = %d, want 2（健康 owner 的 claim 二次排序必须执行）", affinity.orderCalls)
	}
	want := []string{"a-1", "a-2", "a-3"}
	got := accountIDs(result.Accounts)
	if len(got) != len(want) {
		t.Fatalf("accounts = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("accounts = %v, want %v（降级账户必须回到健康账户之后）", got, want)
		}
	}
}

// slotCapacityPlanAffinity 模拟真实名额端口：按候选顺序挑第一个有空名额的
// 账户；全员没空名额时返回 owner（全池都满保留 owner）。
type slotCapacityPlanAffinity struct {
	*slotPlanAffinity
	free map[string]bool
}

func (f *slotCapacityPlanAffinity) PlanSessionSlot(ctx context.Context, sessionAffinityKey, ownerAccountID string, ownerEstablished bool, candidates []SessionSlotCandidate, waitBudgetMs int64) (SessionAffinitySlotPlan, error) {
	f.planCalls++
	f.gotBudget = waitBudgetMs
	f.gotEstablished = ownerEstablished
	f.candidates = append([]SessionSlotCandidate(nil), candidates...)
	preferred := ownerAccountID
	for _, candidate := range candidates {
		if f.free[candidate.AccountID] {
			preferred = candidate.AccountID
			break
		}
	}
	return SessionAffinitySlotPlan{PreferredAccountID: preferred, Fallback: preferred != ownerAccountID}, nil
}

// TestPlanSessionAffinitySlotDoesNotCrossTierWhenSameTierFull（T319）：同层
// 名额全满时不得选其他层空闲账户，应保留 owner（全池都满语义），由同层
// LRU/容量路径处理。
func TestPlanSessionAffinitySlotDoesNotCrossTierWhenSameTierFull(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	sameTier := testAccounts("same-peer")[0]
	sameTier.Priority = 1
	otherTier := testAccounts("other-free")[0]
	otherTier.Priority = 2
	accounts := []AccountCandidate{owner, sameTier, otherTier}
	affinity := &slotCapacityPlanAffinity{
		slotPlanAffinity: &slotPlanAffinity{claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"}},
		free:             map[string]bool{"other-free": true},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-same-tier-full"
	plan, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		map[string]struct{}{}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	if plan.PreferredAccountID != "owner" {
		t.Fatalf("preferred = %q, want owner（同层满不得跨层选其他层空闲名额）", plan.PreferredAccountID)
	}
	got := candidateIDs(affinity.candidates)
	want := []string{"owner", "same-peer"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

// TestPlanSessionAffinitySlotDoesNotPlanWhenHigherTierSelectable（T389）：owner
// 层自身可选时，若其前存在可选层，本轮不规划名额，端口不被调用、不前移。
// 这修正了 T319 旧用例“同层优先、不得跨层提拔”与 §5.1 规则 1 相反的断言。
func TestPlanSessionAffinitySlotDoesNotPlanWhenHigherTierSelectable(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	higherTier := testAccounts("higher-free")[0]
	higherTier.Priority = 1
	owner := testAccounts("owner")[0]
	owner.Priority = 2
	sameTier := testAccounts("same-peer")[0]
	sameTier.Priority = 2
	accounts := []AccountCandidate{higherTier, owner, sameTier}
	affinity := &slotCapacityPlanAffinity{
		slotPlanAffinity: &slotPlanAffinity{claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"}},
		free:             map[string]bool{"higher-free": true},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-higher-tier-selectable"
	plan, preferredIndex, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		map[string]struct{}{}, nil, accounts)
	if ok {
		t.Fatalf("slot plan must be skipped when a higher tier is selectable, plan=%+v", plan)
	}
	if preferredIndex != -1 {
		t.Fatalf("preferredIndex = %d, want -1", preferredIndex)
	}
	if affinity.planCalls != 0 {
		t.Fatalf("planCalls = %d, want 0（更高层可选时端口不得被调用）", affinity.planCalls)
	}
	if affinity.candidates != nil {
		t.Fatalf("candidates = %v, want nil", candidateIDs(affinity.candidates))
	}
	if affinity.gotBudget != 0 {
		t.Fatalf("gotBudget = %d, want 0", affinity.gotBudget)
	}
}

// TestPlanSessionAffinitySlotPlansOwnerTierWhenTiersAheadUnselectable（T389）：
// owner 层可选、其前更高层全部不可选（硬忙/降级/回避）时，仍按 owner 同层
// 规划名额（前移由准备链既有用例覆盖）。
func TestPlanSessionAffinitySlotPlansOwnerTierWhenTiersAheadUnselectable(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(higher *AccountCandidate)
		degraded map[string]struct{}
		avoided  map[string]struct{}
	}{
		{
			name: "hard_busy",
			setup: func(higher *AccountCandidate) {
				higher.ConcurrencyLimit = 4
				current := 4
				higher.CurrentConcurrency = &current
			},
		},
		{
			name:     "degraded",
			setup:    func(higher *AccountCandidate) {},
			degraded: map[string]struct{}{"higher": {}},
		},
		{
			name:    "avoided",
			setup:   func(higher *AccountCandidate) {},
			avoided: map[string]struct{}{"higher": {}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pipeline, engine, _, _ := newPipeline(t)
			higher := testAccounts("higher")[0]
			higher.Priority = 1
			tt.setup(&higher)
			owner := testAccounts("owner")[0]
			owner.Priority = 2
			samePeer := testAccounts("same-peer")[0]
			samePeer.Priority = 2
			accounts := []AccountCandidate{higher, owner, samePeer}
			affinity := &slotCapacityPlanAffinity{
				slotPlanAffinity: &slotPlanAffinity{
					claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
					plan:               SessionAffinitySlotPlan{PreferredAccountID: "owner"},
				},
				free: map[string]bool{"owner": true},
			}
			engine.Affinity = affinity
			input := dispatchPreparationInput(t, accounts)
			input.SessionAffinityKey = "aff-slot-tiers-ahead-unselectable"
			plan, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
				tt.degraded, tt.avoided, accounts)
			if !ok {
				t.Fatal("slot plan must be applied when tiers ahead are unselectable")
			}
			if plan.PreferredAccountID != "owner" {
				t.Fatalf("preferred = %q, want owner", plan.PreferredAccountID)
			}
			if affinity.planCalls != 1 {
				t.Fatalf("planCalls = %d, want 1", affinity.planCalls)
			}
			got := candidateIDs(affinity.candidates)
			want := []string{"owner", "same-peer"}
			if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("candidates = %v, want %v（更高层不可选时只含 owner 同层）", got, want)
			}
			if affinity.gotBudget <= 0 {
				t.Fatalf("gotBudget = %d, want >0", affinity.gotBudget)
			}
		})
	}
}

// TestPlanSessionAffinitySlotDoesNotPlanWhenLowerTierCandidateLeads（T389）：
// 流量迁移等显式覆盖把更低层账户提到 owner 之前时，tierOrder 首层是更低层，
// 门禁同样跳过名额规划，保留显式覆盖。
func TestPlanSessionAffinitySlotDoesNotPlanWhenLowerTierCandidateLeads(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	target := testAccounts("target")[0]
	target.Priority = 2
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	ownerPeer := testAccounts("owner-peer")[0]
	ownerPeer.Priority = 1
	accounts := []AccountCandidate{target, owner, ownerPeer}
	affinity := &slotCapacityPlanAffinity{
		slotPlanAffinity: &slotPlanAffinity{claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"}},
		free:             map[string]bool{"target": true},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-migration-first"
	_, preferredIndex, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		map[string]struct{}{}, nil, accounts)
	if ok {
		t.Fatal("slot plan must be skipped when a lower-tier migration target leads")
	}
	if preferredIndex != -1 {
		t.Fatalf("preferredIndex = %d, want -1", preferredIndex)
	}
	if affinity.planCalls != 0 {
		t.Fatalf("planCalls = %d, want 0", affinity.planCalls)
	}
}

// TestPlanSessionAffinitySlotKeepsSlotFallbackWhenOwnerHardBusy（T389 复审
// R1）：owner 硬忙且低层健康账户排在前时，owner 层不可选，门禁不触发；
// 仍按 T319 选择可选层并允许 slot_fallback。
func TestPlanSessionAffinitySlotKeepsSlotFallbackWhenOwnerHardBusy(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	owner.ConcurrencyLimit = 4
	current := 4
	owner.CurrentConcurrency = &current
	normal := testAccounts("normal")[0]
	normal.Priority = 2
	accounts := []AccountCandidate{normal, owner}
	affinity := &slotCapacityPlanAffinity{
		slotPlanAffinity: &slotPlanAffinity{claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"}},
		free:             map[string]bool{"normal": true},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-owner-hard-busy"
	plan, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", false,
		map[string]struct{}{}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied when owner tier is unselectable")
	}
	if plan.PreferredAccountID != "normal" || !plan.Fallback {
		t.Fatalf("plan = %+v, want fallback to normal", plan)
	}
	if affinity.planCalls != 1 {
		t.Fatalf("planCalls = %d, want 1", affinity.planCalls)
	}
	got := candidateIDs(affinity.candidates)
	want := []string{"owner", "normal"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

// TestPlanSessionAffinitySlotKeepsSlotFallbackWhenOwnerDegraded（T389 复审
// R2）：owner 降级且高层健康账户在前时，owner 层不可选，门禁不触发；
// 仍按 T319 选择可选层并允许 slot_fallback。
func TestPlanSessionAffinitySlotKeepsSlotFallbackWhenOwnerDegraded(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	higher := testAccounts("higher")[0]
	higher.Priority = 1
	owner := testAccounts("owner")[0]
	owner.Priority = 2
	accounts := []AccountCandidate{higher, owner}
	affinity := &slotCapacityPlanAffinity{
		slotPlanAffinity: &slotPlanAffinity{claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"}},
		free:             map[string]bool{"higher": true},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-owner-degraded"
	plan, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", false,
		map[string]struct{}{"owner": {}}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied when owner tier is unselectable")
	}
	if plan.PreferredAccountID != "higher" || !plan.Fallback {
		t.Fatalf("plan = %+v, want fallback to higher", plan)
	}
	if affinity.planCalls != 1 {
		t.Fatalf("planCalls = %d, want 1", affinity.planCalls)
	}
	got := candidateIDs(affinity.candidates)
	want := []string{"owner", "higher"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

// TestPlanSessionAffinitySlotDoesNotPlanWhenAllTiersHardBusy（T389）：全员硬忙
// 时没有账户被排除，owner 层之前的高层仍视为可选；门禁不规划名额，保持
// 层序优先（硬忙账户由派发阶段容量等待处理）。
func TestPlanSessionAffinitySlotDoesNotPlanWhenAllTiersHardBusy(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	higher := testAccounts("higher")[0]
	higher.Priority = 1
	higher.ConcurrencyLimit = 4
	higherCurrent := 4
	higher.CurrentConcurrency = &higherCurrent
	owner := testAccounts("owner")[0]
	owner.Priority = 2
	owner.ConcurrencyLimit = 4
	ownerCurrent := 4
	owner.CurrentConcurrency = &ownerCurrent
	accounts := []AccountCandidate{higher, owner}
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "owner"},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-all-tiers-hard-busy"
	_, preferredIndex, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", false,
		map[string]struct{}{}, nil, accounts)
	if ok {
		t.Fatal("slot plan must be skipped when all tiers are hard busy")
	}
	if preferredIndex != -1 {
		t.Fatalf("preferredIndex = %d, want -1", preferredIndex)
	}
	if affinity.planCalls != 0 {
		t.Fatalf("planCalls = %d, want 0", affinity.planCalls)
	}
}

// TestPlanSessionAffinitySlotExcludesAvoidedCandidatesWhenNormalExist（C308-2）：
// 存在未回避候选时，回避账户不得进入名额候选，避免名额首选把回避账户提回
// 同层正常账户之前；owner 仍保留供端口定位。
func TestPlanSessionAffinitySlotExcludesAvoidedCandidatesWhenNormalExist(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "normal-peer"},
	}
	engine.Affinity = affinity
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	normalPeer := testAccounts("normal-peer")[0]
	normalPeer.Priority = 1
	avoidedPeer := testAccounts("avoided-peer")[0]
	avoidedPeer.Priority = 1
	accounts := []AccountCandidate{owner, avoidedPeer, normalPeer}
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-avoided"
	_, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		nil, map[string]struct{}{"avoided-peer": {}}, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	got := candidateIDs(affinity.candidates)
	want := []string{"owner", "normal-peer"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v（正常账户存在时回避账户不得进入名额候选）", got, want)
	}
}

// TestPlanSessionAffinitySlotSelectsNextTierWhenOwnerTierUnselectable（T319）：
// owner 同层没有可选账户（owner 降级且无同层健康 peer）时才进入下一层。
func TestPlanSessionAffinitySlotSelectsNextTierWhenOwnerTierUnselectable(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	owner := testAccounts("owner")[0]
	owner.Priority = 1
	otherTier := testAccounts("other-healthy")[0]
	otherTier.Priority = 2
	accounts := []AccountCandidate{owner, otherTier}
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "other-healthy"},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-next-tier"
	_, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", false,
		map[string]struct{}{"owner": {}}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	got := candidateIDs(affinity.candidates)
	want := []string{"owner", "other-healthy"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v（同层无可用账户时进入下一层）", got, want)
	}
}

// TestPlanSessionAffinitySlotExcludesHardBusyCandidates（P2-1）：存在未硬忙的
// 可选账户时，硬忙非 owner 账户不得进入名额候选——否则名额端口会把它选成
// 首选并前移，请求先在其上做并发短等，硬忙尾分区失效。
func TestPlanSessionAffinitySlotExcludesHardBusyCandidates(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "peer"},
	}
	engine.Affinity = affinity
	owner := testAccounts("owner")[0]
	peer := testAccounts("peer")[0]
	busy := testAccounts("busy")[0]
	busy.ConcurrencyLimit = 4
	current := 4
	busy.CurrentConcurrency = &current
	accounts := []AccountCandidate{owner, busy, peer}
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-hard-busy"
	_, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", true,
		map[string]struct{}{}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	got := make([]string, 0, len(affinity.candidates))
	for _, candidate := range affinity.candidates {
		got = append(got, candidate.AccountID)
	}
	want := []string{"owner", "peer"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v（硬忙账户不得进入名额候选）", got, want)
	}
}

// TestPlanSessionAffinitySlotKeepsAllHardBusyCandidates：全员硬忙时保留候选，
// 名额端口按全池都满保留 owner。
func TestPlanSessionAffinitySlotKeepsAllHardBusyCandidates(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "owner"},
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "owner"},
	}
	engine.Affinity = affinity
	owner := testAccounts("owner")[0]
	owner.ConcurrencyLimit = 4
	ownerCurrent := 4
	owner.CurrentConcurrency = &ownerCurrent
	peer := testAccounts("peer")[0]
	peer.ConcurrencyLimit = 4
	peerCurrent := 4
	peer.CurrentConcurrency = &peerCurrent
	accounts := []AccountCandidate{owner, peer}
	input := dispatchPreparationInput(t, accounts)
	input.SessionAffinityKey = "aff-slot-all-busy"
	_, _, _, ok := pipeline.planSessionAffinitySlot(context.Background(), input, "owner", false,
		map[string]struct{}{}, nil, accounts)
	if !ok {
		t.Fatal("slot plan must be applied")
	}
	got := make([]string, 0, len(affinity.candidates))
	for _, candidate := range affinity.candidates {
		got = append(got, candidate.AccountID)
	}
	want := []string{"owner", "peer"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("candidates = %v, want %v（全员硬忙时保留候选）", got, want)
	}
}

// TestPartitionDispatchCandidatesByTierHardBusyLast（N1/P2-4/C308-2）：统一
// 层内分区必须保持「正常 → 单一不良标记 → 双重不良标记 → 硬忙」且各桶内部
// 相对顺序不变。
func TestPartitionDispatchCandidatesByTierHardBusyLast(t *testing.T) {
	accounts := testAccounts("healthy-1", "busy-1", "degraded-1", "healthy-2", "busy-2")
	accounts[1].ConcurrencyLimit = 4
	busy1 := 4
	accounts[1].CurrentConcurrency = &busy1
	accounts[4].ConcurrencyLimit = 4
	busy2 := 4
	accounts[4].CurrentConcurrency = &busy2
	ordered := partitionDispatchCandidatesByTier(accounts, nil, map[string]struct{}{"degraded-1": {}}, nil)
	want := []string{"healthy-1", "healthy-2", "degraded-1", "busy-1", "busy-2"}
	got := accountIDs(ordered)
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// TestPartitionDispatchCandidatesByTierUnifiesAvoidanceAndDegraded：回避与
// 降级同权按标记数量分桶，双重标记排在单一标记之后、硬忙之前；桶内保持
// 传入顺序（热质量/亲和在桶内生效）。
func TestPartitionDispatchCandidatesByTierUnifiesAvoidanceAndDegraded(t *testing.T) {
	accounts := testAccounts("normal-1", "avoided-1", "degraded-1", "both-1", "busy-1", "normal-2", "avoided-2")
	busy := accounts[4]
	busy.ConcurrencyLimit = 4
	busyCurrent := 4
	busy.CurrentConcurrency = &busyCurrent
	accounts[4] = busy
	ordered := partitionDispatchCandidatesByTier(accounts, nil,
		map[string]struct{}{"degraded-1": {}, "both-1": {}},
		map[string]struct{}{"avoided-1": {}, "both-1": {}, "avoided-2": {}})
	want := []string{"normal-1", "normal-2", "avoided-1", "degraded-1", "avoided-2", "both-1", "busy-1"}
	got := accountIDs(ordered)
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// TestPartitionDispatchCandidatesByTierLocal：分区只在层内生效，高层的回避
// 账户仍排在同层正常账户之后、低层正常账户之前；不跨层提拔或下沉。
func TestPartitionDispatchCandidatesByTierLocal(t *testing.T) {
	tier1Normal := testAccounts("t1-normal")[0]
	tier1Normal.Priority = 1
	tier1Avoided := testAccounts("t1-avoided")[0]
	tier1Avoided.Priority = 1
	tier2Normal := testAccounts("t2-normal")[0]
	tier2Normal.Priority = 2
	tier2Avoided := testAccounts("t2-avoided")[0]
	tier2Avoided.Priority = 2
	accounts := []AccountCandidate{tier1Normal, tier1Avoided, tier2Normal, tier2Avoided}
	ordered := partitionDispatchCandidatesByTier(accounts, nil, nil,
		map[string]struct{}{"t1-avoided": {}, "t2-avoided": {}})
	want := []string{"t1-normal", "t1-avoided", "t2-normal", "t2-avoided"}
	got := accountIDs(ordered)
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// TestMergedAvoidedAccountIDsSkipsBypassedSources：全员回避旁路的来源不参与
// 合并，避免其全员标记压制其他来源的回避信号。
func TestMergedAvoidedAccountIDsSkipsBypassedSources(t *testing.T) {
	merged := mergedAvoidedAccountIDs(
		[]string{"a", "b"}, true,
		[]string{"b", "c"}, false,
		[]string{"c"}, false,
	)
	if _, ok := merged["a"]; ok {
		t.Fatalf("旁路来源的账户不得进入合并集: %v", merged)
	}
	for _, id := range []string{"b", "c"} {
		if _, ok := merged[id]; !ok {
			t.Fatalf("合并集缺少 %s: %v", id, merged)
		}
	}
	if len(merged) != 2 {
		t.Fatalf("merged = %v", merged)
	}
	if mergedAvoidedAccountIDs(nil, false, nil, false, nil, false) != nil {
		t.Fatal("空输入必须返回 nil")
	}
}

func candidateIDs(candidates []SessionSlotCandidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		ids = append(ids, candidate.AccountID)
	}
	return ids
}

// TestPrepareDispatchAccountsExcludesDegradedCandidateFromSlotSelection（R1
// 管道级）：存在健康候选时，降级账户不得进入名额候选，名额偏好只能落在健康
// 账户；随后二次分区仍把降级账户留在尾部。
func TestPrepareDispatchAccountsExcludesDegradedCandidateFromSlotSelection(t *testing.T) {
	pipeline, engine, _, _ := newPipeline(t)
	engine.Latency = &flagLatencyPort{applied: true, degraded: []string{"a-3"}}
	affinity := &slotPlanAffinity{
		claimOwnerAffinity: &claimOwnerAffinity{owner: "a-1"},
		established:        true,
		plan:               SessionAffinitySlotPlan{PreferredAccountID: "a-2"},
	}
	engine.Affinity = affinity
	input := dispatchPreparationInput(t, testAccounts("a-1", "a-2", "a-3"))
	input.SessionAffinityKey = "aff-slot-r1-pipeline"
	input.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{}

	result, err := pipeline.PrepareDispatchAccounts(context.Background(), input)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if got := candidateIDs(affinity.candidates); len(got) != 2 || got[0] != "a-1" || got[1] != "a-2" {
		t.Fatalf("candidates = %v, want [a-1 a-2]（健康账户存在时降级账户不得进入名额候选）", got)
	}
	want := []string{"a-2", "a-1", "a-3"}
	got := accountIDs(result.Accounts)
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("accounts = %v, want %v", got, want)
		}
	}
}

// TestPartitionDispatchCandidatesByTierNoHealthyKeepsDegradedBeforeHardBusy
// （P3-2）：没有正常账户但存在硬忙账户时，降级账户仍须排在硬忙之前；旧实现
// 此时整体原序返回，硬忙可能盖过降级尾分区。
func TestPartitionDispatchCandidatesByTierNoHealthyKeepsDegradedBeforeHardBusy(t *testing.T) {
	accounts := testAccounts("busy-1", "degraded-1", "busy-2", "degraded-2")
	accounts[0].ConcurrencyLimit = 4
	busy1 := 4
	accounts[0].CurrentConcurrency = &busy1
	accounts[2].ConcurrencyLimit = 4
	busy2 := 4
	accounts[2].CurrentConcurrency = &busy2
	ordered := partitionDispatchCandidatesByTier(accounts, nil, map[string]struct{}{"degraded-1": {}, "degraded-2": {}}, nil)
	want := []string{"degraded-1", "degraded-2", "busy-1", "busy-2"}
	got := accountIDs(ordered)
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}
