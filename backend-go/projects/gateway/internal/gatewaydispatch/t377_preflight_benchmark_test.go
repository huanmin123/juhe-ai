package gatewaydispatch

import (
	"context"
	"fmt"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayquota"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type t377Adapter struct{ a *gatewayclientip.Avoidance }

func (a t377Adapter) OrderAsync(ctx context.Context, accounts []AccountCandidate, scope ClientIPAvoidanceScope, priority *ModelPriority) (AvoidanceOrder, error) {
	projected := append([]AccountCandidate(nil), accounts...)
	result, err := a.a.OrderAccountsByClientIPAccountAvoidanceAsync(ctx, projected, gatewayclientip.AvoidanceScopeInput{SystemAccountID: scope.SystemAccountID, APIKeyID: scope.APIKeyID, GroupID: scope.GroupID, ClientIP: scope.ClientIP}, priority)
	if err != nil {
		return AvoidanceOrder{}, err
	}
	byID := make(map[string]AccountCandidate, len(accounts))
	for _, account := range accounts {
		byID[account.ID] = account
	}
	ordered := make([]AccountCandidate, 0, len(result.Accounts))
	for _, account := range result.Accounts {
		if candidate, ok := byID[account.ID]; ok {
			ordered = append(ordered, candidate)
		}
	}
	return AvoidanceOrder{Accounts: ordered, Applied: result.Applied, AvoidedAccountIDs: result.AvoidedAccountIDs, BypassedAllAvoided: result.BypassedAllAvoided}, nil
}

type t377Sequential struct {
	gatewayclientip.RuntimeStateStore
	delay time.Duration
	calls int
}

func (s *t377Sequential) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	s.calls++
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	return s.RuntimeStateStore.GetJSON(ctx, key, dst)
}

type t377Batch struct {
	*t377Sequential
	batches int
}

func (s *t377Batch) GetJSONBatch(ctx context.Context, keys []string, destinations []any) ([]bool, error) {
	s.batches++
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	return s.RuntimeStateStore.(interface {
		GetJSONBatch(context.Context, []string, []any) ([]bool, error)
	}).GetJSONBatch(ctx, keys, destinations)
}

func BenchmarkT377Preflight(b *testing.B) {
	server, err := miniredis.Run()
	if err != nil {
		b.Fatal(err)
	}
	defer server.Close()
	store, closeStore, err := gatewayclientip.NewRedisRuntimeStateStore("redis://"+server.Addr(), "t377", "avoidance")
	if err != nil {
		b.Fatal(err)
	}
	defer closeStore()
	if _, ok := store.(interface {
		GetJSONBatch(context.Context, []string, []any) ([]bool, error)
	}); !ok {
		b.Fatal("Redis store lacks batch interface")
	}
	ctx := context.Background()
	for _, n := range []int{1, 64, 130} {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("account-%03d", i)
		}
		accounts := testAccounts(ids...)
		for _, ip := range []string{"", "203.0.113.9"} {
			for _, delay := range []time.Duration{0, time.Millisecond} {
				var expected []string
				for _, mode := range []string{"sequential", "batch"} {
					name := fmt.Sprintf("n=%d/ip=%t/rtt=%s/%s", n, ip != "", delay, mode)
					b.Run(name, func(b *testing.B) {
						seq := &t377Sequential{RuntimeStateStore: store, delay: delay}
						batch := &t377Batch{t377Sequential: seq}
						var state gatewayclientip.RuntimeStateStore = seq
						if mode == "batch" {
							state = batch
						}
						avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{RuntimeStateDriver: gatewayclientip.RuntimeStateDriverRedis, StateStore: state})
						if err != nil {
							b.Fatal(err)
						}
						engine, _, _ := benchNewEngine()
						engine.ClientIPAvoidance = t377Adapter{avoidance}
						pipeline := NewCandidatePipeline(engine)
						input := gatewaypreauth.DispatchPreparationInput{Req: benchNewRequest(`{"model":"gpt-test","stream":true}`), AuditCapture: benchNopAuditContext{}, UsageContext: testUsageContext(), CandidateAccounts: accounts, ModelPriority: &gatewayrouting.GatewayAccountModelPriority{RankByAccountID: map[string]int{}}, SystemAccountID: "system-1", APIKeyID: "key-1", GroupID: "group-1", ClientIP: ip, RequestLane: "text", ServerRetryBudget: gatewaypreauth.NewServerRetryBudget(5000, gatewaypreauth.SystemClock{}), RouteCoordinator: benchRouteCoordinator{}, Signal: ctx}
						run := func() {
							out, err := pipeline.PrepareDispatchAccounts(ctx, input)
							if err != nil || out.Outcome != gatewaypreauth.CandidateOutcomeAccounts || len(out.Accounts) != n {
								b.Fatalf("prepare outcome=%s count=%d err=%v", out.Outcome, len(out.Accounts), err)
							}
							got := make([]string, len(out.Accounts))
							for i, a := range out.Accounts {
								got[i] = a.ID
							}
							if expected == nil {
								expected = got
							} else if !reflect.DeepEqual(expected, got) {
								b.Fatal("candidate ordering differs")
							}
						}
						for i := 0; i < 3; i++ {
							run()
						}
						seq.calls = 0
						batch.batches = 0
						b.ReportAllocs()
						b.ResetTimer()
						samples := make([]time.Duration, 0, b.N*30)
						for i := 0; i < b.N; i++ {
							for j := 0; j < 30; j++ {
								start := time.Now()
								run()
								samples = append(samples, time.Since(start))
							}
						}
						b.StopTimer()
						sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
						quantile := func(p int) float64 {
							idx := (len(samples)*p+99)/100 - 1
							return float64(samples[idx].Nanoseconds()) / 1e6
						}
						b.ReportMetric(quantile(50), "p50-ms")
						b.ReportMetric(quantile(95), "p95-ms")
						b.ReportMetric(quantile(99), "p99-ms")
						b.ReportMetric(float64(seq.calls)/float64(len(samples)), "get/op")
						b.ReportMetric(float64(batch.batches)/float64(len(samples)), "batch/op")
						b.ReportMetric(30, "preparations/iteration")
						want := 0
						if ip != "" {
							if mode == "sequential" {
								want = n
							} else {
								want = (n + 63) / 64
							}
						}
						actual := seq.calls + batch.batches
						if actual != want*len(samples) {
							b.Fatalf("calls=%d want=%d", actual, want*len(samples))
						}
					})
				}
			}
		}
	}
}

// preauth 端口采用 mocks_test.go 同样的成功路径；未使用的端口方法由嵌入接口保留，
// 若意外调用会立刻失败，避免静默测量不同路径。候选管道仍为真实实现。
type t377Runtime struct {
	gatewaypreauth.RuntimeCacheReader
	runtime gatewayruntimecache.GatewayRuntime
}

func (c t377Runtime) ReadCachedGatewayRuntimeAsync(_ context.Context, key string) (gatewayruntimecache.GatewayRuntime, error) {
	if key != "sk-t377" {
		return gatewayruntimecache.GatewayRuntime{}, fmt.Errorf("unexpected benchmark key")
	}
	return c.runtime, nil
}
func (c t377Runtime) ListCachedProviderModelCatalogAsync(context.Context, gatewayruntimecache.ModelCatalogListOptions) ([]gatewayruntimecache.ProviderModelCatalogItem, error) {
	return nil, nil
}
func (c t377Runtime) ListCachedActiveResponseInspectionPoliciesForAccountsAsync(context.Context, []gatewayruntimecache.OpenAIAccountSecret) ([]gatewayruntimecache.ResponseInspectionPolicySummary, error) {
	return nil, nil
}

type t377Quota struct{}

func (t377Quota) CheckAPIKeyQuotaAsync(context.Context, gatewayquota.APIKeyRow) (gatewayquota.Decision, error) {
	return gatewayquota.AllowedDecision(), nil
}

type t377Circuits struct{ gatewaypreauth.PreAuthCircuits }

func (t377Circuits) InspectPreAuthCircuit(context.Context, gatewaypreauth.PreAuthCircuitInput) (gatewaypreauth.CircuitDecision, error) {
	return gatewaypreauth.CircuitDecision{}, nil
}
func (t377Circuits) InspectClientIPErrorCircuit(context.Context, gatewaypreauth.ClientIPErrorCircuitInput) (gatewaypreauth.CircuitDecision, error) {
	return gatewaypreauth.CircuitDecision{}, nil
}

type t377IPPolicy struct{ gatewaypreauth.ClientIPPolicy }

func (t377IPPolicy) InspectClientIPPolicy(context.Context, string, bool) (gatewaypreauth.ClientIPPolicyDecision, error) {
	return gatewaypreauth.ClientIPPolicyDecision{}, nil
}

type t377Strategy struct{}

func (t377Strategy) Resolve(*gatewaypreauth.GatewayRequest, gatewaypreauth.ClientStrategyInput) gatewaypreauth.ClientStrategyContext {
	return gatewaypreauth.ClientStrategyContext{ClientProfile: "generic"}
}
func (t377Strategy) AuditMetadata(gatewaypreauth.ClientStrategyContext) map[string]any { return nil }

type t377Identity struct{}

func (t377Identity) ResolveGatewaySessionIdentity(*gatewaypreauth.GatewayRequest, gatewaypreauth.SessionIdentityInput) gatewaypreauth.SessionIdentity {
	return gatewaypreauth.SessionIdentity{SessionID: "session_1"}
}

type t377Affinity struct{}

func (t377Affinity) ResolveKeyFromClientSource(*gatewaypreauth.ClientSource, gatewaypreauth.SessionAffinityScope) (string, bool) {
	return "", false
}
func (t377Affinity) ResolveKey(gatewaypreauth.SessionIdentity, gatewaypreauth.SessionAffinityScope) (string, bool) {
	return "", false
}

type t377Codex struct{}

func (t377Codex) CompactionExpectedForRequest(*gatewaypreauth.GatewayRequest) bool { return false }

type t377Route struct{}

func (t377Route) ResolveNormalGatewayModelRoute(context.Context, gatewaypreauth.NormalRouteInput) (gatewaypreauth.NormalRouteResult, error) {
	return gatewaypreauth.NormalRouteResult{Outcome: gatewaypreauth.NormalRouteOutcomeSkipped}, nil
}

type t377Images struct{}

func (t377Images) Apply(_ context.Context, input gatewaypreauth.ImagePermissionPreflightInput) (gatewaypreauth.ImagePermissionPreflightResult, error) {
	return gatewaypreauth.ImagePermissionPreflightResult{RequestLane: input.RequestLane}, nil
}

type t377Obs struct{ gatewaypreauth.Observability }

func (t377Obs) LogRequestStage(string, map[string]any, string, time.Time) {}

func BenchmarkT377FullPreflight(b *testing.B) {
	server, err := miniredis.Run()
	if err != nil {
		b.Fatal(err)
	}
	defer server.Close()
	store, closeStore, err := gatewayclientip.NewRedisRuntimeStateStore("redis://"+server.Addr(), "t377-full", "avoidance")
	if err != nil {
		b.Fatal(err)
	}
	defer closeStore()
	if _, ok := store.(interface {
		GetJSONBatch(context.Context, []string, []any) ([]bool, error)
	}); !ok {
		b.Fatal("batch unavailable")
	}
	ctx := context.Background()
	for _, n := range []int{1, 64, 130} {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("account-%03d", i)
		}
		accounts := testAccounts(ids...)
		row := &gatewayruntimecache.GatewayAPIKeyRow{ID: "key_1", SystemAccountID: "sys_1", RouteStrategyMode: gatewayruntimecache.RouteStrategyModeNormal, SelectedGroupID: "group_1", Status: "active", ClientIPConcurrencyLimit: -1, GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{ID: "binding_1", APIKeyID: "key_1", GroupID: "group_1", Status: "active", GroupEnabled: 1}}}
		runtime := gatewayruntimecache.GatewayRuntime{APIKey: row, Settings: gatewayruntimecache.GatewaySettings{NoAvailableAccountWaitTimeoutSeconds: 30, ImageRequestWallTimeoutSeconds: 300}, GroupAccess: &gatewayruntimecache.GroupUsageAccessMetadata{GroupAccessType: "owner"}, Accounts: accounts}
		for _, ip := range []string{"", "203.0.113.9"} {
			for _, delay := range []time.Duration{0, time.Millisecond} {
				var expected []string
				for _, mode := range []string{"sequential", "batch"} {
					b.Run(fmt.Sprintf("n=%d/ip=%t/rtt=%s/%s", n, ip != "", delay, mode), func(b *testing.B) {
						seq := &t377Sequential{RuntimeStateStore: store, delay: delay}
						batch := &t377Batch{t377Sequential: seq}
						var state gatewayclientip.RuntimeStateStore = seq
						if mode == "batch" {
							state = batch
						}
						avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{RuntimeStateDriver: gatewayclientip.RuntimeStateDriverRedis, StateStore: state})
						if err != nil {
							b.Fatal(err)
						}
						engine, _, _ := benchNewEngine()
						engine.ClientIPAvoidance = t377Adapter{avoidance}
						svc, err := gatewaypreauth.New(gatewaypreauth.Service{RuntimeCache: t377Runtime{runtime: runtime}, APIKeyQuota: t377Quota{}, Circuits: t377Circuits{}, IPPolicy: t377IPPolicy{}, ClientStrategy: t377Strategy{}, SessionIdentity: t377Identity{}, SessionAffinity: t377Affinity{}, Codex: t377Codex{}, RouteResolver: t377Route{}, Candidates: NewCandidatePipeline(engine), Images: t377Images{}, AccountAvoidance: avoidance, Observability: t377Obs{}})
						if err != nil {
							b.Fatal(err)
						}
						req := benchNewRequest(`{"model":"gpt-test","stream":true}`)
						req.HTTP.Header.Set("Authorization", "Bearer sk-t377")
						req.ClientIP = ip
						writer := gatewaypreauth.NewTrackingWriter(httptest.NewRecorder())
						run := func() {
							req.Runtime = nil
							input := gatewaypreauth.PreflightInput{Req: req, Res: writer, AuditCapture: benchNopAuditContext{}, Options: &gatewaypreauth.PreflightOptions{}, StartedAt: time.Now().UnixMilli(), TraceID: "trace_1", ClientIP: ip, Endpoint: "POST /v1/chat/completions", RequestSnapshot: gatewaypreauth.UsageRequestSnapshot{Method: "POST", Path: "/v1/chat/completions"}, Signal: ctx}
							out, err := svc.PrepareOpenAIGatewayDispatchContext(ctx, input)
							if err != nil || out.DispatchContext == nil {
								b.Fatalf("full preflight: result=%+v err=%v", out, err)
							}
							got := make([]string, len(out.DispatchContext.Accounts))
							for i, a := range out.DispatchContext.Accounts {
								got[i] = a.ID
							}
							if len(got) != n {
								b.Fatalf("count=%d want=%d", len(got), n)
							}
							if expected == nil {
								expected = got
							} else if !reflect.DeepEqual(expected, got) {
								b.Fatal("candidate order differs")
							}
							if out.DispatchContext.ReleaseClientIPConcurrency != nil {
								out.DispatchContext.ReleaseClientIPConcurrency()
							}
						}
						for i := 0; i < 3; i++ {
							run()
						}
						seq.calls = 0
						batch.batches = 0
						b.ReportAllocs()
						b.ResetTimer()
						samples := make([]time.Duration, 0, b.N*30)
						for i := 0; i < b.N; i++ {
							for j := 0; j < 30; j++ {
								start := time.Now()
								run()
								samples = append(samples, time.Since(start))
							}
						}
						b.StopTimer()
						sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
						q := func(p int) float64 { return float64(samples[(len(samples)*p+99)/100-1].Nanoseconds()) / 1e6 }
						b.ReportMetric(q(50), "p50-ms")
						b.ReportMetric(q(95), "p95-ms")
						b.ReportMetric(q(99), "p99-ms")
						b.ReportMetric(float64(seq.calls)/float64(len(samples)), "get/op")
						b.ReportMetric(float64(batch.batches)/float64(len(samples)), "batch/op")
						b.ReportMetric(30, "preparations/iteration")
						want := 0
						if ip != "" {
							if mode == "batch" {
								want = (n + 63) / 64
							} else {
								want = n
							}
						}
						if seq.calls+batch.batches != want*len(samples) {
							b.Fatalf("calls=%d want=%d", seq.calls+batch.batches, want*len(samples))
						}
					})
				}
			}
		}
	}
}
