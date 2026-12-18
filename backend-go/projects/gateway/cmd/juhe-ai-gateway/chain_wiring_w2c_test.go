package main

// W2-C composition-root wiring assertions (BUG-0175): each port repaired in
// this slice gets a wiring-level test — the injected chain mounts the real
// collaborator, the uninjected chain keeps the explicit degraded/disabled
// fallback, and the library-side gaps closed alongside the wiring hold their
// archive semantics.

import (
	"context"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaybody"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycircuit"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"

	"github.com/alicebob/miniredis/v2"
)

// readSource loads a composition-root source file for the text-level wiring
// assertions. Needles that pin struct-literal fields must be matched through
// sourceContains: gofmt aligns "Field: value" spacing relative to sibling
// fields, so a plain strings.Contains brakes whenever an unrelated field is
// added (BUG-0175 后遗症：DBService 对齐漂移曾使本文件测试在干净 HEAD 上失败).
func readSource(t *testing.T, name string) string {
	t.Helper()
	source, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(source)
}

// sourceContains 在忽略空白差异（全部折叠为单空格）后判断源码是否包含书签。
// 组合根断言里有大量 "Field: value" 形式的结构体字面量书签，gofmt 会按相邻
// 字段的最长键对齐冒号后的空格；直接 Contains 会随无关字段增删而误报失败。
func sourceContains(source, needle string) bool {
	normalize := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	return strings.Contains(normalize(source), normalize(needle))
}

func strPtrOf(value string) *string { return &value }
func int64PtrOf(value int64) *int64 { return &value }
func intPtrOf(value int) *int       { return &value }

// ---------------------------------------------------------------------------
// D-110: dynamic route group-binding orderer
// ---------------------------------------------------------------------------

func TestChainGroupBindingOrdererRotatesRoundRobinBindings(t *testing.T) {
	orderer := newChainGroupBindingOrderer(gatewayrouting.NewAPIKeyGroupRouteSelector("", nil, ""))
	apiKey := gatewayruntimecache.GatewayAPIKeyRow{
		ID:                "key",
		RouteStrategyID:   "strategy",
		RouteStrategyMode: gatewayruntimecache.RouteStrategyModeRoundRobin,
		GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
			{ID: "b1", GroupID: "g1", Status: "active", Weight: 1, GroupEnabled: 1},
			{ID: "b2", GroupID: "g2", Status: "active", Weight: 1, GroupEnabled: 1},
			{ID: "b3", GroupID: "g3", Status: "active", Weight: 1, GroupEnabled: 1},
		},
	}
	wantFirst := []string{"g1", "g2", "g3", "g1"}
	for _, want := range wantFirst {
		ordered, err := orderer.OrderAPIKeyGroupBindings(context.Background(), apiKey)
		if err != nil {
			t.Fatalf("OrderAPIKeyGroupBindings: %v", err)
		}
		if len(ordered) != 3 {
			t.Fatalf("ordered = %d bindings, want 3", len(ordered))
		}
		if ordered[0].GroupID != want {
			t.Fatalf("rotation head = %s, want %s", ordered[0].GroupID, want)
		}
		// The projected rows return as the stored rows (priority/weight kept).
		if ordered[0].ID == "" || ordered[0].Weight != 1 {
			t.Fatalf("ordered row lost stored fields: %+v", ordered[0])
		}
	}
}

// The composition root must mount the orderer onto the runtime cache and the
// selector must share the runtime-state driver axis (source-level assertion
// over compose.go / chain_runtime.go, gofmt-stable needles).
func TestComposeWiresDynamicRouteOrderer(t *testing.T) {
	runtime := readSource(t, "chain_runtime.go")
	for _, needle := range []string{
		"gatewayrouting.NewAPIKeyGroupRouteSelector(\"redis\"",
		"Orderer: newChainGroupBindingOrderer(routeSelector)",
	} {
		if !sourceContains(runtime, needle) {
			t.Fatalf("chain_runtime.go must wire the dynamic route orderer: %s", needle)
		}
	}
}

// ---------------------------------------------------------------------------
// D-109: client-IP concurrency slots + handler-exit release list
// ---------------------------------------------------------------------------

func TestChainClientIPConcurrencySlotLifecycle(t *testing.T) {
	slots, err := gatewayclientip.NewClientIPConcurrency(gatewayclientip.ClientIPConcurrencyOptions{})
	if err != nil {
		t.Fatalf("create slots: %v", err)
	}
	defer slots.Close()
	port := newChainClientIPConcurrency(slots)
	input := gatewaydispatch.ClientIPConcurrencyInput{
		SystemAccountID: "sys",
		GroupID:         "grp",
		APIKeyID:        "key",
		ClientIP:        "10.0.0.8",
		Limit:           1,
	}
	first, err := port.Acquire(context.Background(), input)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if !first.Acquired || first.Release == nil || first.Limit != 1 {
		t.Fatalf("first acquire = %+v, want an acquired slot with release", first)
	}
	second, err := port.Acquire(context.Background(), input)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if second.Acquired {
		t.Fatal("second acquire must be rejected at limit 1")
	}
	first.Release()
	third, err := port.Acquire(context.Background(), input)
	if err != nil {
		t.Fatalf("post-release acquire: %v", err)
	}
	if !third.Acquired {
		t.Fatal("post-release acquire must succeed (slot released, no TTL leak)")
	}
	third.Release()
}

func TestClientIPSlotReleaseListReleasesEveryContextOnce(t *testing.T) {
	var calls []string
	list := &clientIPSlotReleaseList{}
	list.Add(nil) // nil releases are skipped
	list.Add(func() { calls = append(calls, "ctx1") })
	list.Add(func() { calls = append(calls, "ctx2") })
	list.ReleaseAll()
	list.ReleaseAll() // idempotent at the list level; each release ran once
	if strings.Join(calls, ",") != "ctx1,ctx2" {
		t.Fatalf("calls = %v, want each context release once in order", calls)
	}
}

func TestComposeWiresClientIPConcurrency(t *testing.T) {
	deps := chainSmokeDeps(t, newChainFixture(t), gatewaypreauth.SystemClock{}, "")
	slots, err := gatewayclientip.NewClientIPConcurrency(gatewayclientip.ClientIPConcurrencyOptions{})
	if err != nil {
		t.Fatalf("create slots: %v", err)
	}
	t.Cleanup(slots.Close)
	deps.ClientIPSlots = newChainClientIPConcurrency(slots)
	chain, shutdown, err := composeGatewayChain(deps)
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	if chain.engine.ClientIPConcurrency == nil {
		t.Fatal("engine.ClientIPConcurrency must be wired for ordinary groups")
	}
}

// ---------------------------------------------------------------------------
// D-131: account circuits (scope isolation + composition)
// ---------------------------------------------------------------------------

func TestGatewayAccountProtocolModelScopeIsolatesAuthorizedBindings(t *testing.T) {
	owner := gatewayruntimecache.OpenAIAccountSecret{
		ID:                        "acc",
		ProviderProtocolProfileID: "profile",
	}
	ownerScope, err := gatewaycircuit.GatewayAccountProtocolModelScope(owner, "text", strPtrOf("gpt-4o"))
	if err != nil {
		t.Fatalf("owner scope: %v", err)
	}
	if ownerScope.AccountRuntimeKey != "acc" {
		t.Fatalf("owner runtime key = %q, want the bare id", ownerScope.AccountRuntimeKey)
	}

	authorized := owner
	authorized.AccountAccessType = gatewayruntimecache.AccountAccessTypeAccountAuthorized
	authorized.BindingSystemAccountID = strPtrOf("sys")
	authorized.BoundGroupID = strPtrOf("grp")
	authorized.AccountAuthorizationID = strPtrOf("authz-1")
	first, err := gatewaycircuit.GatewayAccountProtocolModelScope(authorized, "text", nil)
	if err != nil {
		t.Fatalf("authorized scope: %v", err)
	}
	if first.AccountRuntimeKey != "acc:authorized:sys:grp:authz-1" {
		t.Fatalf("authorized runtime key = %q, want the binding-scoped key", first.AccountRuntimeKey)
	}
	authorized.AccountAuthorizationID = strPtrOf("authz-2")
	second, err := gatewaycircuit.GatewayAccountProtocolModelScope(authorized, "text", nil)
	if err != nil {
		t.Fatalf("second binding scope: %v", err)
	}
	if second.AccountRuntimeKey == first.AccountRuntimeKey {
		t.Fatal("different authorized bindings must not share one circuit scope")
	}

	// An authorized account without its binding context is an error (the
	// Node missing-context contract), never a silent bare-id scope.
	broken := owner
	broken.AccountAccessType = gatewayruntimecache.AccountAccessTypeAccountAuthorized
	if _, err := gatewaycircuit.GatewayAccountProtocolModelScope(broken, "text", nil); err == nil {
		t.Fatal("authorized account without binding context must error")
	}
}

func TestComposeWiresAccountCircuits(t *testing.T) {
	fixture := newChainFixture(t)
	deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, "")
	circuitRuntime, closeCircuits, err := newChainAccountCircuitService("memory", "", "", chainAccountCircuitPersistConfig{}, nil)
	if err != nil {
		t.Fatalf("create circuit service: %v", err)
	}
	t.Cleanup(closeCircuits)
	deps.AccountCircuits = circuitRuntime.Service
	chain, shutdown, err := composeGatewayChain(deps)
	if err != nil {
		t.Fatalf("compose gateway chain: %v", err)
	}
	defer shutdown()
	if chain.engine.Circuits != circuitRuntime.Service {
		t.Fatalf("engine.Circuits = %T, want the injected circuit service", chain.engine.Circuits)
	}
	// SUSPECT 链路可触发：通过注入的服务走一次 PrepareAttempt（closed 状态
	// 放行），证明组合根的服务在引擎调用面上真实可用。
	result, err := circuitRuntime.Service.PrepareAttempt(context.Background(), gatewaycircuit.PrepareAttemptInput{
		Account:                     gatewayruntimecache.OpenAIAccountSecret{ID: "acc", ProviderProtocolProfileID: "profile"},
		RequestLane:                 gatewaycircuit.LaneText,
		Model:                       strPtrOf("gpt-4o"),
		ConfirmationLeaseDurationMs: 30_000,
	})
	if err != nil {
		t.Fatalf("PrepareAttempt: %v", err)
	}
	if result.Outcome != gatewaycircuit.PrepareDispatchable {
		t.Fatalf("PrepareAttempt outcome = %v, want dispatchable", result.Outcome)
	}
}

// ---------------------------------------------------------------------------
// D-133: key-model capability resolution + permit-lost consumption
// ---------------------------------------------------------------------------

func TestResolveGatewayKeyModelAttemptCapabilityAndMainProbe(t *testing.T) {
	request := newW2CTestRequest(t, `{"model":"gpt-4o","stream":true}`)
	account := gatewayruntimecache.OpenAIAccountSecret{
		ID:               "acc",
		DispatchRevision: int64PtrOf(1),
		ProtocolCode:     "openai",
		ProtocolVersion:  "v1",
	}
	route := gatewaydispatch.ResolveGatewayKeyModelAttemptCapability(request, account)
	if route == nil {
		t.Fatal("capability must resolve for a complete route")
	}
	if route.AccountID != "acc" || route.IsMainProbe {
		t.Fatalf("route = %+v, want the account id and non-probe default", route)
	}
	capability := route.Capability
	if capability.ClientModel != "gpt-4o" ||
		capability.ClientEndpointFamily != "chat_completions" ||
		capability.UpstreamEndpointMode != "chat_sse" ||
		capability.CredentialSourceAccountID != "acc" ||
		capability.DispatchRevision != 1 {
		t.Fatalf("capability = %+v, want the archive projection", capability)
	}

	// Main probe triple alignment: model + endpoint mode + resolved capability.
	account.HealthCheckModel = "gpt-4o"
	account.HealthCheckEndpointMode = "chat_sse"
	probe := gatewaydispatch.ResolveGatewayKeyModelAttemptCapability(request, account)
	if probe == nil || !probe.IsMainProbe {
		t.Fatalf("probe route = %+v, want main-probe alignment", probe)
	}
	account.HealthCheckEndpointMode = "chat_json"
	nonProbe := gatewaydispatch.ResolveGatewayKeyModelAttemptCapability(request, account)
	if nonProbe == nil || nonProbe.IsMainProbe {
		t.Fatalf("mismatched probe mode = %+v, want non-probe", nonProbe)
	}

	// （缺失 Key 指纹即停用的断言已随多 key 机制退役删除：capability 不再
	// 携带 KeyFingerprint，凭据身份恒为凭据来源账户。）
}

func TestMergePermitLostSignalCancelsOnLostPermit(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	lost := make(chan struct{})
	merged := gatewaydispatch.MergePermitLostSignal(parent, lost)
	select {
	case <-merged.Done():
		t.Fatal("merged signal must stay live before the permit is lost")
	default:
	}
	close(lost)
	select {
	case <-merged.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("losing the foreground permit must cancel the transport signal")
	}
}

// ---------------------------------------------------------------------------
// D-134: suppression filter + recoverable wait
// ---------------------------------------------------------------------------

func TestChainSuppressionPortFiltersAndResolves(t *testing.T) {
	store := gatewaycircuit.NewLocalSuppressionStore(gatewaycircuit.LocalSuppressionStoreOptions{})
	port := chainSuppressionPort{
		store:  store,
		waiter: gatewaycircuit.NewPreAuthRecoverableWait(nil, nil),
	}
	accounts := []gatewaydispatch.AccountCandidate{{ID: "a"}, {ID: "b"}}

	result, err := port.FilterAsync(context.Background(), accounts, gatewaydispatch.SuppressionFilterOptions{})
	if err != nil {
		t.Fatalf("FilterAsync: %v", err)
	}
	if len(result.Accounts) != 2 || result.AllSuppressed {
		t.Fatalf("clean filter = %+v, want both accounts dispatchable", result)
	}

	// Suppress account a (runtime key = bare id for the owner account).
	store.Suppress("a", 60_000, "test failure", gatewaycircuit.AvailabilityStatusLocalSuppressed, nil)
	result, err = port.FilterAsync(context.Background(), accounts, gatewaydispatch.SuppressionFilterOptions{})
	if err != nil {
		t.Fatalf("filtered FilterAsync: %v", err)
	}
	if len(result.Accounts) != 1 || result.Accounts[0].ID != "b" {
		t.Fatalf("filtered accounts = %+v, want only b", result.Accounts)
	}
	if result.SuppressedCount != 1 || len(result.SuppressedAccountIDs) != 1 || result.SuppressedAccountIDs[0] != "a" {
		t.Fatalf("suppression metadata = %+v, want account a suppressed", result)
	}

	// Partial suppression resolves without completing the request.
	resolved, completed, err := port.ResolveLocalSuppressionFilter(context.Background(), gatewaydispatch.LocalSuppressionPreflightInput{
		Accounts: accounts,
		GroupID:  "grp",
	})
	if err != nil || completed || resolved == nil {
		t.Fatalf("partial resolve = (%+v, %v, %v), want a filter without completion", resolved, completed, err)
	}

	// An aborted signal with every account suppressed completes silently
	// (the recoverable wait window exits aborted, then the resolver settles
	// the request instead of rendering the 503 contract).
	store.Suppress("b", 60_000, "test failure", gatewaycircuit.AvailabilityStatusLocalSuppressed, nil)
	abortedCtx, cancel := context.WithCancel(context.Background())
	cancel()
	resolved, completed, err = port.ResolveLocalSuppressionFilter(abortedCtx, gatewaydispatch.LocalSuppressionPreflightInput{
		Accounts:          accounts,
		GroupID:           "grp",
		ServerRetryBudget: gatewaypreauth.NewServerRetryBudget(0, gatewaypreauth.SystemClock{}),
		Signal:            abortedCtx,
	})
	if err != nil {
		t.Fatalf("aborted resolve error: %v", err)
	}
	if !completed || resolved != nil {
		t.Fatalf("aborted resolve = (%+v, %v), want completed with no result", resolved, completed)
	}
}

func TestChainSuppressionLeaseCompletesAndReleases(t *testing.T) {
	store := gatewaycircuit.NewLocalSuppressionStore(gatewaycircuit.LocalSuppressionStoreOptions{})
	account := gatewaycircuit.SuppressibleAccount{SuppressibleGatewayAccount: gatewaycircuit.SuppressibleGatewayAccount{ID: "acc"}}
	store.Suppress("acc", 60_000, "failure", gatewaycircuit.AvailabilityStatusLocalSuppressed, nil)
	// Age the suppression into its half-open window by suppressing a lease
	// through the store's own acquire path: filter with lease acquisition.
	result := store.FilterSuppressions([]gatewaycircuit.SuppressibleAccount{account}, nil, gatewaycircuit.SuppressionFilterOptions{AcquireHalfOpenLease: true})
	_ = result
	// Direct lease shape check via the adapter: a store lease bridges onto
	// the dispatch interface and releases through the store.
	lease := &chainSuppressionLease{lease: gatewaycircuit.HalfOpenLease{
		RuntimeKey: "acc",
		AccountID:  "acc",
		LeaseID:    "lease-1",
		Release:    func() bool { return store.ReleaseHalfOpenLease("acc", "acc", "lease-1") },
	}}
	if lease.RuntimeKey() != "acc" {
		t.Fatalf("lease runtime key = %q", lease.RuntimeKey())
	}
	if released, err := lease.Release(); err != nil || released {
		t.Fatalf("unknown lease release = (%v, %v), want a lost lease", released, err)
	}
}

func TestChainDispatchSuppressionWaiterReturnsRefreshedState(t *testing.T) {
	waiter := &chainDispatchRecoverableWait{wait: gatewaycircuit.NewPreAuthRecoverableWait(nil, nil)}
	// 换算闭包与生产消费面一致（upstreamdispatch.go）。
	state, err := waiter.WaitForState(context.Background(), gatewaydispatch.SuppressionWaitInput{
		ScopeKey:  "sys::grp",
		Reason:    gatewaycircuit.LocalAccountSuppressionWaitReason,
		MaxWaitMs: 50,
		Refresh: func(ctx context.Context) (gatewaydispatch.SuppressionFilterResult, error) {
			return gatewaydispatch.SuppressionFilterResult{Accounts: []gatewaydispatch.AccountCandidate{{ID: "a"}}}, nil
		},
		IsReady:          func(state gatewaydispatch.SuppressionFilterResult) bool { return !state.AllSuppressed },
		NextRetryAfterMs: func(state gatewaydispatch.SuppressionFilterResult) *int64 { return state.NextRetryAfterMs },
	})
	if err != nil {
		t.Fatalf("WaitForState: %v", err)
	}
	if len(state.Accounts) != 1 || state.Accounts[0].ID != "a" {
		t.Fatalf("wait state = %+v, want the refreshed sample", state)
	}
}

// ---------------------------------------------------------------------------
// D-136: proxy health ordering + failure records
// ---------------------------------------------------------------------------

func TestChainProxyHealthPortRecordsFailureAndAvoidsBucket(t *testing.T) {
	service := gatewayproxyhealth.NewProxyHealthService(nil, gatewayproxyhealth.NewMemoryRuntimeStateStore(nil), gatewayproxyhealth.ProxyHealthOptions{}, nil)
	port := chainProxyHealthPort{service: service}
	// The port records proxy-scope failures (RecordGatewayProxyFailureAsync),
	// so the bucket keys off the shared effective member profile id; the avoid
	// applies once two distinct accounts failed.
	sharedProfile := "member-shared"
	shared := "https://proxy.internal:8080"
	a1 := gatewaydispatch.AccountCandidate{ID: "a1", SystemAccountID: "sys", VendorCode: "openai", BaseURL: "https://api.example.com", ProxyProfileID: strPtrOf(sharedProfile), ProxyURL: strPtrOf(shared)}
	a2 := gatewaydispatch.AccountCandidate{ID: "a2", SystemAccountID: "sys", VendorCode: "openai", BaseURL: "https://api.example.com", ProxyProfileID: strPtrOf(sharedProfile), ProxyURL: strPtrOf(shared)}
	if err := port.RecordFailureAsync(context.Background(), a1, "connect failed"); err != nil {
		t.Fatalf("RecordFailureAsync: %v", err)
	}
	if err := port.RecordFailureAsync(context.Background(), a2, "connect failed"); err != nil {
		t.Fatalf("RecordFailureAsync: %v", err)
	}
	order, err := port.OrderAsync(context.Background(), []gatewaydispatch.AccountCandidate{a1, a2}, nil)
	if err != nil {
		t.Fatalf("OrderAsync: %v", err)
	}
	// Two accounts in one suspected proxy bucket land in AvoidedAccountIDs
	// (with only avoided candidates the merge keeps the order and reports
	// the bypass instead of a forced reorder).
	if len(order.AvoidedAccountIDs) != 2 {
		t.Fatalf("applied=%v avoided=%v, want the shared bucket avoided", order.Applied, order.AvoidedAccountIDs)
	}
}

// TestChainProxyHealthPortRecordsUpstreamFailureAndSuccess 覆盖 T363/F1 的
// upstream 作用域写口：多账户共同传输失败达到阈值后同层后置，完整成功清理
// 桶状态；用户显式策略期限在有效期内不被普通成功提前解除。
func TestChainProxyHealthPortRecordsUpstreamFailureAndSuccess(t *testing.T) {
	nowMs := int64(1_000_000)
	clock := func() time.Time { return time.UnixMilli(nowMs) }
	store := gatewayproxyhealth.NewMemoryRuntimeStateStore(clock)
	service := gatewayproxyhealth.NewProxyHealthService(clock, store, gatewayproxyhealth.ProxyHealthOptions{}, nil)
	port := chainProxyHealthPort{service: service}
	a1 := gatewaydispatch.AccountCandidate{ID: "a1", SystemAccountID: "sys", VendorCode: "openai", BaseURL: "https://api.example.com"}
	a2 := gatewaydispatch.AccountCandidate{ID: "a2", SystemAccountID: "sys", VendorCode: "openai", BaseURL: "https://api.example.com"}
	accounts := []gatewaydispatch.AccountCandidate{a1, a2}
	ctx := context.Background()

	for _, account := range accounts {
		if err := port.RecordUpstreamFailureAsync(ctx, account, "upstream_transport_failure"); err != nil {
			t.Fatalf("RecordUpstreamFailureAsync: %v", err)
		}
	}
	order, err := port.OrderAsync(ctx, accounts, nil)
	if err != nil {
		t.Fatalf("OrderAsync: %v", err)
	}
	if len(order.AvoidedAccountIDs) != 2 {
		t.Fatalf("两个账户共同传输失败应命中 upstream 桶: applied=%v avoided=%v", order.Applied, order.AvoidedAccountIDs)
	}

	// 完整成功清理桶状态。
	if err := port.RecordUpstreamSuccessAsync(ctx, a1); err != nil {
		t.Fatalf("RecordUpstreamSuccessAsync: %v", err)
	}
	order, err = port.OrderAsync(ctx, accounts, nil)
	if err != nil {
		t.Fatalf("OrderAsync after success: %v", err)
	}
	if order.Applied || len(order.AvoidedAccountIDs) != 0 {
		t.Fatalf("完整成功应清理上游桶: applied=%v avoided=%v", order.Applied, order.AvoidedAccountIDs)
	}

	// 重新打开桶后，用户显式策略期限在有效期内不得被普通成功解除。
	for _, account := range accounts {
		if err := port.RecordUpstreamFailureAsync(ctx, account, "upstream_transport_failure"); err != nil {
			t.Fatalf("RecordUpstreamFailureAsync reopen: %v", err)
		}
	}
	if _, err := service.SuppressGatewayUpstreamBucketForSecondsAsync(ctx, a1, 30, "维护避让", gatewayproxyhealth.FailureRecordOptions{
		BucketScope: gatewayproxyhealth.BucketScopeUpstream,
	}); err != nil {
		t.Fatalf("SuppressGatewayUpstreamBucketForSecondsAsync: %v", err)
	}
	if err := port.RecordUpstreamSuccessAsync(ctx, a1); err != nil {
		t.Fatalf("RecordUpstreamSuccessAsync within explicit ttl: %v", err)
	}
	order, err = port.OrderAsync(ctx, accounts, nil)
	if err != nil {
		t.Fatalf("OrderAsync within explicit ttl: %v", err)
	}
	if len(order.AvoidedAccountIDs) != 2 {
		t.Fatalf("显式策略期限内普通成功不得提前解除: applied=%v avoided=%v", order.Applied, order.AvoidedAccountIDs)
	}

	// 显式期限到期后，完整成功恢复正常清理。
	nowMs += 31_000
	if err := port.RecordUpstreamSuccessAsync(ctx, a1); err != nil {
		t.Fatalf("RecordUpstreamSuccessAsync after explicit ttl: %v", err)
	}
	order, err = port.OrderAsync(ctx, accounts, nil)
	if err != nil {
		t.Fatalf("OrderAsync after explicit ttl: %v", err)
	}
	if len(order.AvoidedAccountIDs) != 0 {
		t.Fatalf("显式期限到期后成功应清理上游桶: applied=%v avoided=%v", order.Applied, order.AvoidedAccountIDs)
	}
}

// ---------------------------------------------------------------------------
// D-137: hot quality ordering + attempt lifecycle factory
// ---------------------------------------------------------------------------

func TestChainHotQualityPortOrdersAndDrivesLifecycle(t *testing.T) {
	gatewayhotquality.ResetGatewayHotQualityRuntimeForTest()
	t.Cleanup(gatewayhotquality.ResetGatewayHotQualityRuntimeForTest)
	server := miniredis.RunT(t)
	runtime, err := gatewayhotquality.GetGatewayHotQualityRuntime(context.Background(), gatewayhotquality.RuntimeDriverConfig{
		RedisURL:       "redis://" + server.Addr(),
		RedisNamespace: "w2c-hot-quality-lifecycle",
	})
	if err != nil {
		t.Fatalf("create hot quality runtime: %v", err)
	}
	port := chainHotQualityPort{runtime: runtime}
	accounts := []gatewaydispatch.AccountCandidate{
		{ID: "a1", ProviderProtocolProfileID: "profile", Priority: 1},
		{ID: "a2", ProviderProtocolProfileID: "profile", Priority: 2},
	}
	order, err := port.OrderAsync(context.Background(), gatewaydispatch.HotQualityOrderInput{
		Accounts:        accounts,
		Mode:            gatewaydispatch.HotQualityModeCostFirst,
		SystemAccountID: "sys",
		GroupID:         "grp",
		RequestLane:     "text",
		Model:           "gpt-4o",
		RequestID:       "req-1",
	})
	if err != nil {
		t.Fatalf("OrderAsync: %v", err)
	}
	if len(order.Accounts) != 2 {
		t.Fatalf("ordered accounts = %d, want both candidates", len(order.Accounts))
	}
	if order.DispatchIntent == "" {
		t.Fatal("ordered intent must be reported")
	}

	factory := newChainHotQualityLifecycleFactory(runtime)
	lifecycle := factory(gatewaydispatch.HotQualityLifecycleInput{
		AttemptID:       "att-1",
		AccountID:       "a1",
		RequestLane:     "text",
		Model:           "gpt-4o",
		ProtocolProfile: "profile",
	})
	if lifecycle == nil {
		t.Fatal("the lifecycle factory must mount the G12 lifecycle for a complete input")
	}
	lifecycle.RecordTerminal(context.Background(), gatewaydispatch.HotQualityTerminal{OutcomeClass: gatewaydispatch.HotQualityOutcomeUnknown})

	// An incomplete input keeps the engine's neutral no-op (nil product).
	if factory(gatewaydispatch.HotQualityLifecycleInput{AccountID: "a1"}) != nil {
		t.Fatal("an input without attempt id must fall back to the no-op lifecycle")
	}

	// 非对话调度域豁免（对话与非对话媒体调度分离设计 §4.2）：媒体创建
	// （image/audio/video）不参与热质量统计，工厂返回 nil 保持引擎中性
	// no-op lifecycle。
	for _, lane := range []string{"image", "audio", "video"} {
		if got := factory(gatewaydispatch.HotQualityLifecycleInput{
			AttemptID:       "att-media-" + lane,
			AccountID:       "a1",
			RequestLane:     lane,
			Model:           "sora-2",
			ProtocolProfile: "profile",
		}); got != nil {
			t.Fatalf("media lane %s must keep the no-op lifecycle, got %T", lane, got)
		}
	}
}

// W5（杂项修复）：hotquality port 输出必须是输入候选元素的直接重排（透传），
// 不得经由 account.ID 查表重建——同 ID 双变体会被该查表坍缩成同一变体。
// 当前 dispatch 管道同 ID 双变体不可达（group_accounts 主键
// (group_id, account_id) 单组单行），此测试锁定透传语义防回归。
func TestChainHotQualityPortPreservesCandidateIdentityThroughOrder(t *testing.T) {
	gatewayhotquality.ResetGatewayHotQualityRuntimeForTest()
	t.Cleanup(gatewayhotquality.ResetGatewayHotQualityRuntimeForTest)
	server := miniredis.RunT(t)
	runtime, err := gatewayhotquality.GetGatewayHotQualityRuntime(context.Background(), gatewayhotquality.RuntimeDriverConfig{
		RedisURL:       "redis://" + server.Addr(),
		RedisNamespace: "w2c-hot-quality-lifecycle",
	})
	if err != nil {
		t.Fatalf("create hot quality runtime: %v", err)
	}
	port := chainHotQualityPort{runtime: runtime}
	accounts := []gatewaydispatch.AccountCandidate{
		{ID: "low-tier", ProviderProtocolProfileID: "profile", Priority: 9},
		{ID: "high-tier", ProviderProtocolProfileID: "profile", Priority: 1},
		{ID: "mid-tier", ProviderProtocolProfileID: "profile", Priority: 5},
	}
	order, err := port.OrderAsync(context.Background(), gatewaydispatch.HotQualityOrderInput{
		Accounts:        accounts,
		Mode:            gatewaydispatch.HotQualityModeCostFirst,
		SystemAccountID: "sys",
		GroupID:         "grp",
		RequestLane:     "text",
		Model:           "gpt-4o",
		RequestID:       "req-identity-1",
	})
	if err != nil {
		t.Fatalf("OrderAsync: %v", err)
	}
	if len(order.Accounts) != len(accounts) {
		t.Fatalf("ordered accounts = %d, want %d (数量必须守恒)", len(order.Accounts), len(accounts))
	}
	for index, ordered := range order.Accounts {
		if !reflect.DeepEqual(ordered, accounts[index]) {
			t.Fatalf("ordered[%d] = %+v, want 原输入元素 %+v（元素身份必须透传）", index, ordered, accounts[index])
		}
	}
}

// TestChainHotQualityLifecycleScopeMatchesOrderingScope 是 BUG-0241 复审装配
// 层 scope 失配的回归锁：经生产 factory（newChainHotQualityLifecycleFactory →
// chainHotQualityLifecycleAccountOf 真实投影）构造 lifecycle，断言其内部
// scope key 与读侧排序投影（chainHotQualityAccountViewOf →
// hotQualityScopeForAccount → HotQualityScopeKey）对同一账户输入产出完全
// 相同的字符串。此前写侧 view 只填 ID，ProtocolProfile 落成 ":"，本批写入的
// completed_response/首字样本在排序读侧永远读不到。
func TestChainHotQualityLifecycleScopeMatchesOrderingScope(t *testing.T) {
	gatewayhotquality.ResetGatewayHotQualityRuntimeForTest()
	t.Cleanup(gatewayhotquality.ResetGatewayHotQualityRuntimeForTest)
	server := miniredis.RunT(t)
	runtime, err := gatewayhotquality.GetGatewayHotQualityRuntime(context.Background(), gatewayhotquality.RuntimeDriverConfig{
		RedisURL:       "redis://" + server.Addr(),
		RedisNamespace: "w2c-hot-quality-lifecycle",
	})
	if err != nil {
		t.Fatalf("create hot quality runtime: %v", err)
	}
	factory := newChainHotQualityLifecycleFactory(runtime)
	lane := "text"
	model := "gpt-4o"
	cases := []struct {
		name      string
		candidate gatewaydispatch.AccountCandidate
	}{
		{
			name: "profile-id account",
			candidate: gatewaydispatch.AccountCandidate{
				ID:                        "acc-profile",
				AccountAccessType:         "owner",
				ProviderProtocolProfileID: "prof-openai-v1",
				ProtocolCode:              "openai",
				ProtocolVersion:           "v1",
			},
		},
		{
			name: "code-version fallback account",
			candidate: gatewaydispatch.AccountCandidate{
				ID:                "acc-fallback",
				AccountAccessType: "owner",
				ProtocolCode:      "openai",
				ProtocolVersion:   "v1",
			},
		},
		{
			// BUG-0241 留档收口回归锁：授权账户的 runtimeKey 必须落
			// id:authorized:... 形态（此前写侧裸 ID 排序读不到）。
			name: "authorized account",
			candidate: gatewaydispatch.AccountCandidate{
				ID:                        "acc-authz",
				AccountAccessType:         "account_authorized",
				BindingSystemAccountID:    strPtrOf("sys"),
				BoundGroupID:              strPtrOf("grp"),
				AccountAuthorizationID:    strPtrOf("authz-1"),
				ProviderProtocolProfileID: "prof-openai-v1",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 读侧：与 chainHotQualityPort.OrderAsync 相同的投影链
			// （hotQualityScopeForAccount 的取值：profile id 优先，空值回落
			// protocolCode:protocolVersion）。
			readView := chainHotQualityAccountViewOf(tc.candidate)
			readRuntimeKey, err := gatewayhotquality.GatewayAccountRuntimeKey(readView)
			if err != nil {
				t.Fatalf("read runtime key: %v", err)
			}
			readProfile := readView.ProviderProtocolProfileID
			if readProfile == "" {
				readProfile = readView.ProtocolCode + ":" + readView.ProtocolVersion
			}
			readKey, err := gatewayhotquality.HotQualityScopeKey(gatewayhotquality.HotQualityScope{
				AccountRuntimeKey: readRuntimeKey,
				ProtocolProfile:   readProfile,
				RequestLane:       lane,
				ModelFamily:       gatewayhotquality.GatewayHotQualityModelFamily(&model),
			})
			if err != nil {
				t.Fatalf("read scope key: %v", err)
			}

			// 写侧：引擎 input 语义（dispatchsingle.go 用
			// hotQualityProtocolProfileOf 预组合协议画像键）。
			engineProfile := tc.candidate.ProviderProtocolProfileID
			if engineProfile == "" {
				engineProfile = tc.candidate.ProtocolCode + ":" + tc.candidate.ProtocolVersion
			}
			lifecycle := factory(gatewaydispatch.HotQualityLifecycleInput{
				AttemptID:       "hotq-scope-" + tc.candidate.ID,
				AccountID:       tc.candidate.ID,
				RequestLane:     lane,
				Model:           model,
				ProtocolProfile: engineProfile,
				// 引擎侧授权绑定上下文填充（dispatchsingle.go 同款投影）。
				AccountAccessType:      tc.candidate.AccountAccessType,
				BindingSystemAccountID: derefStringPtr(tc.candidate.BindingSystemAccountID),
				BoundGroupID:           derefStringPtr(tc.candidate.BoundGroupID),
				AccountAuthorizationID: derefStringPtr(tc.candidate.AccountAuthorizationID),
			})
			if lifecycle == nil {
				t.Fatal("factory must mount the lifecycle for a complete input")
			}
			adapter, ok := lifecycle.(*chainHotQualityAttemptLifecycle)
			if !ok {
				t.Fatalf("factory product = %T, want *chainHotQualityAttemptLifecycle", lifecycle)
			}
			writeKey, err := gatewayhotquality.HotQualityScopeKey(adapter.lifecycle.Scope)
			if err != nil {
				t.Fatalf("write scope key: %v", err)
			}
			if writeKey != readKey {
				t.Fatalf("write scope key %q != read scope key %q（写侧热质量记录排序读不到，BUG-0241 回归）", writeKey, readKey)
			}
		})
	}

	// 本锁的前置契约：引擎侧 input 的协议画像键仍由 hotQualityProtocolProfileOf
	// 预组合（若引擎改变该语义，上表的 engineProfile 复写即失真，须同步更新）。
	source := readSource(t, "../../internal/gatewaydispatch/dispatchsingle.go")
	if !sourceContains(source, "ProtocolProfile: hotQualityProtocolProfileOf(c.account)") {
		t.Fatal("dispatchsingle.go must keep the engine-side protocol profile projection (hotQualityProtocolProfileOf)")
	}
}

// TestChainHotQualityLifecycleAuthorizedRuntimeKeyMatches 是 BUG-0241 留档收口
// 的回归锁（原为缺口行为锁，已翻转）：HotQualityLifecycleInput 携带授权绑定
// 上下文四元组，写侧投影产出与读侧 GatewayAccountRuntimeKey 一致的
// id:authorized:... 形态；此前写侧裸 ID，授权账户 attempt 排序读不到。
func TestChainHotQualityLifecycleAuthorizedRuntimeKeyMatches(t *testing.T) {
	candidate := gatewaydispatch.AccountCandidate{
		ID:                        "acc-authz",
		AccountAccessType:         "account_authorized",
		BindingSystemAccountID:    strPtrOf("sys"),
		BoundGroupID:              strPtrOf("grp"),
		AccountAuthorizationID:    strPtrOf("authz-1"),
		ProviderProtocolProfileID: "prof",
	}
	readRuntimeKey, err := gatewayhotquality.GatewayAccountRuntimeKey(chainHotQualityAccountViewOf(candidate))
	if err != nil {
		t.Fatalf("read runtime key: %v", err)
	}
	if readRuntimeKey != "acc-authz:authorized:sys:grp:authz-1" {
		t.Fatalf("read runtime key = %q, want the authorized binding key", readRuntimeKey)
	}

	// 写侧：引擎 input 携带授权绑定上下文（dispatchsingle.go 同款投影）。
	writeView := chainHotQualityLifecycleAccountOf(gatewaydispatch.HotQualityLifecycleInput{
		AccountID:              candidate.ID,
		ProtocolProfile:        candidate.ProviderProtocolProfileID,
		AccountAccessType:      candidate.AccountAccessType,
		BindingSystemAccountID: derefStringPtr(candidate.BindingSystemAccountID),
		BoundGroupID:           derefStringPtr(candidate.BoundGroupID),
		AccountAuthorizationID: derefStringPtr(candidate.AccountAuthorizationID),
	})
	writeRuntimeKey, err := gatewayhotquality.GatewayAccountRuntimeKey(writeView)
	if err != nil {
		t.Fatalf("write runtime key: %v", err)
	}
	if writeRuntimeKey != readRuntimeKey {
		t.Fatalf("write runtime key %q != read runtime key %q（授权账户热质量记录排序读不到，BUG-0241 回归）", writeRuntimeKey, readRuntimeKey)
	}
}

// ---------------------------------------------------------------------------
// D-129: composition-root DB service fallback (process-local)
// ---------------------------------------------------------------------------

func TestChainQuotaDBServiceBridgesInProcessReads(t *testing.T) {
	runtime := readSource(t, "chain_runtime.go")
	needle := "DBService: newChainQuotaDBService(apiKeyQuota)"
	if !sourceContains(runtime, needle) {
		t.Fatalf("chain_runtime.go must inject the process-local quota db-service fallback: %s", needle)
	}
	// The compile-time port satisfaction rides chain_wiring_w2c.go.
	wiring := readSource(t, "chain_wiring_w2c.go")
	if !strings.Contains(wiring, "_ gatewayquota.DBServiceClient") {
		t.Fatal("chainQuotaDBService must assert the gatewayquota.DBServiceClient port")
	}
}

// ---------------------------------------------------------------------------
// compose root text: the W2-C ports ride the production assembly
// ---------------------------------------------------------------------------

func TestComposeWiresW2CChainPorts(t *testing.T) {
	compose := readSource(t, "compose.go")
	for _, needle := range []string{
		"newChainClientIPConcurrency(chainServices.ClientIPSlots)",
		"chainServices.AccountCircuits",
		"chainServices.KeyModelStore",
		"chainProxyHealthPort{service: chainServices.ProxyHealth}",
		"chainHotQualityPort{runtime: chainServices.HotQuality, cacheRates: cacheRateSource.Snapshot}",
		"newChainHotQualityLifecycleFactory(chainServices.HotQuality)",
		"store:  chainServices.SuppressionStore",
	} {
		if !sourceContains(compose, needle) {
			t.Fatalf("compose.go must wire the W2-C chain port: %s", needle)
		}
	}
}

// TestComposeWiresAuthzCommittedWriteInvalidator 钉住 W2-B 仍然存活的授权
// 提交写失效扇出接线。（原 TestComposeWiresAuthorizationGrantReturner 的
// M11 实例归还桥接线随授权大简化退役：authzGrantReturner 与归还路由已删，
// 归还语义收敛为领取后的 7 值状态机，接线断言一并摘除。）
func TestComposeWiresAuthzCommittedWriteInvalidator(t *testing.T) {
	compose := readSource(t, "compose.go")
	if !strings.Contains(compose, "authzStore.AttachWriteInvalidator(groupStatsDirtyMarker, bus)") {
		t.Fatal("the W2-B AttachWriteInvalidator hunk must stay wired")
	}
}

// newW2CTestRequest builds a gateway request with a parsed JSON body for the
// capability resolution tests (the gatewaydispatch fakes helper is
// package-internal there).
func newW2CTestRequest(t *testing.T, body string) *gatewaypreauth.GatewayRequest {
	t.Helper()
	raw := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	raw.Header.Set("Content-Type", "application/json")
	request := gatewaypreauth.NewGatewayRequest(raw)
	request.Body = &gatewaybody.Request{
		RawBody:           []byte(body),
		ContentTypeHeader: "application/json",
		State: &gatewaybody.BodyState{
			JSONParseStatus: gatewaybody.JSONParseStatusParsed,
			Model:           strPtrOf("gpt-4o"),
			Stream:          strBoolPtr(true),
		},
	}
	return request
}

func strBoolPtr(value bool) *bool { return &value }
