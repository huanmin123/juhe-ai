package gatewayusage

import (
	"context"
	"errors"
	"testing"
	"time"
)

type stubModelResolver struct {
	resolution UsageModelResolution
	lastModel  string
	lastFamily string
}

func (s *stubModelResolver) ResolveUsageModel(account UsageModelAccount, requestedModel string, sourceEndpointFamily string) UsageModelResolution {
	s.lastModel = requestedModel
	s.lastFamily = sourceEndpointFamily
	return s.resolution
}

type stubSemantics struct{ semantic string }

func (s *stubSemantics) UsageSemanticForProfile(*ProviderProtocolProfile) string { return s.semantic }

type stubDefaultProvider struct{ code string }

func (s *stubDefaultProvider) DefaultUsageProviderCode() string { return s.code }

type stubPricing struct {
	model          string
	cost           float64
	cacheReadCost  float64
	cacheWriteCost float64
}

func (s *stubPricing) ResolvePricing(input PricingCostInput) PricingFacts {
	status := "exact"
	reason := ""
	if s.model == "" {
		status = "unpriced"
		reason = "no_candidate"
	}
	cost := s.cost
	cacheRead := s.cacheReadCost
	cacheWrite := s.cacheWriteCost
	return PricingFacts{
		PricingModel:        s.model,
		PricingStatus:       status,
		PricingStatusReason: reason,
		CostUsd:             &cost,
		CacheReadCostUsd:    &cacheRead,
		CacheWriteCostUsd:   &cacheWrite,
	}
}

type stubMetrics struct {
	failureClass string
	statusCode   *int
	reason       string
	calls        int
}

func (s *stubMetrics) RecordUpstreamFailure(failureClass string, statusCode *int, reasonClass string) {
	s.calls++
	s.failureClass = failureClass
	s.statusCode = statusCode
	s.reason = reasonClass
}

type stubProtocolErrors struct {
	payload  any
	lastBody string
	called   bool
}

func (s *stubProtocolErrors) ParseProtocolErrorPayload(account UsageModelAccount, bodyText string, headers map[string]any) any {
	s.called = true
	s.lastBody = bodyText
	return s.payload
}

type captureLogger struct {
	warns  []capturedLog
	debugs []capturedLog
}

type capturedLog struct {
	message string
	fields  map[string]any
}

func (l *captureLogger) Debug(msg string, fields map[string]any) {
	l.debugs = append(l.debugs, capturedLog{msg, fields})
}

func (l *captureLogger) Warn(msg string, fields map[string]any) {
	l.warns = append(l.warns, capturedLog{msg, fields})
}

func (l *captureLogger) Error(msg string, fields map[string]any) {}

type testHarness struct {
	service   *Service
	recorder  *MemoryUsageRecorder
	models    *stubModelResolver
	pricing   *stubPricing
	metrics   *stubMetrics
	logger    *captureLogger
	idFactory *countingIDFactory
	protocol  *stubProtocolErrors
	clock     fixedClock
}

func newHarness(config ServiceConfig) *testHarness {
	recorder := NewMemoryUsageRecorder(nil, nil)
	idFactory := &countingIDFactory{}
	recorder.idFactory = idFactory
	harness := &testHarness{
		recorder:  recorder,
		models:    &stubModelResolver{resolution: UsageModelResolution{UpstreamModel: "gpt-x", ModelMappingApplied: true, ModelMappingSource: "account_mapping", UpstreamEndpointFamily: "chat_completions"}},
		pricing:   &stubPricing{model: "gpt-x-catalog", cost: 0.02, cacheReadCost: 0.001, cacheWriteCost: 0.002},
		metrics:   &stubMetrics{},
		logger:    &captureLogger{},
		idFactory: idFactory,
		protocol:  &stubProtocolErrors{payload: protocolErrorPayload("insufficient_quota", "upstream boom")},
		clock:     fixedClock{ms: 1700000000000},
	}
	dispatch := NewFinalizationDispatch(recorder, 8, 2)
	dispatch.clock = harness.clock
	service := NewService(dispatch, config)
	service.WithClock(harness.clock)
	service.WithLogger(harness.logger)
	service.WithModelResolver(harness.models)
	service.WithUsageSemantics(&stubSemantics{semantic: "openai"})
	service.WithDefaultProviderCode(&stubDefaultProvider{code: "gpt"})
	service.WithPricingCatalog(harness.pricing)
	service.WithMetrics(harness.metrics)
	service.WithProtocolErrorParser(harness.protocol)
	harness.service = service
	return harness
}

func protocolErrorPayload(code string, message string) *OrderedObject {
	// parseGatewayProtocolErrorPayload returns the flat protocol error
	// object: {code?, type?, message?, ...}.
	payload := NewOrderedObject()
	payload.Set("code", code)
	payload.Set("message", message)
	return payload
}

func testAccount() UsageModelAccount {
	return UsageModelAccount{
		ID:                        "acc-1",
		Name:                      "账号一",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile-1",
		ProxyURL:                  "http://user:pass@proxy:8080",
		UsageAccess: UsageAccessFields{
			AccountOwnerSystemAccountID:      "sys-owner",
			GroupOwnerSystemAccountID:        "sys-group",
			AccountAccessType:                AccountAccessTypeAccountAuthorized,
			GroupAccessType:                  GroupAccessTypeAuthorized,
			AccountAuthorizationID:           "authz-1",
			AccountAuthorizationSourceType:   AuthorizationSourceTypeTeam,
			AccountAuthorizationSourceTeamID: "team-1",
			GroupAuthorizationID:             "group-authz-1",
			GroupAuthorizationSourceType:     AuthorizationSourceTypeManual,
		},
	}
}

func usageContext() GatewayUsageContext {
	return GatewayUsageContext{
		TraceID:                  "trace-1",
		TrafficSource:            TrafficSourceGateway,
		ClientIP:                 "1.2.3.4",
		SystemAccountID:          "sys-owner",
		APIKeyID:                 "key-1",
		GroupID:                  "group-1",
		Endpoint:                 "POST /v1/chat/completions",
		RequestSnapshot:          BuildUsageRequestSnapshot(BuildUsageRequestSnapshotInput{Method: "POST", Path: "/v1/chat/completions", OriginalURL: "/v1/chat/completions", TraceID: "trace-1"}),
		RequestedServiceTier:     "flex",
		EffectiveServiceTier:     "flex",
		RequestedReasoningEffort: "high",
		EffectiveReasoningEffort: "high",
	}
}

func TestRecordFailedUpstreamAttempt(t *testing.T) {
	harness := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	status := 502
	attempt := usageContext()
	err := harness.service.RecordFailedUpstreamAttempt(context.Background(), attempt, testAccount(), RecordFailedUpstreamAttemptInput{
		Model:                "gpt-requested",
		Stream:               true,
		SourceEndpointFamily: "chat_completions",
		UpstreamURL:          "https://upstream.example.com/v1",
		StartedAtMs:          1700000000000 - 250,
		StatusCode:           &status,
		Headers:              map[string]any{"content-type": "application/json"},
		BodyText:             `{"error":{"message":"upstream boom","code":"insufficient_quota"}}`,
		ErrorMessage:         "",
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if harness.metrics.calls != 1 || harness.metrics.failureClass != FailureClassOpaqueUpstreamResponse || harness.metrics.reason != MetricReasonQuota {
		t.Fatalf("metrics = %+v", harness.metrics)
	}
	if !harness.protocol.called || harness.protocol.lastBody != `{"error":{"message":"upstream boom","code":"insufficient_quota"}}` {
		t.Fatalf("protocol parser = %+v", harness.protocol)
	}
	if len(harness.logger.warns) != 1 {
		t.Fatalf("warns = %d", len(harness.logger.warns))
	}
	warn := harness.logger.warns[0]
	if warn.message != "网关上游尝试失败" || warn.fields["event"] != "gateway_upstream_attempt_failed" {
		t.Fatalf("log = %+v", warn)
	}
	if warn.fields["upstreamUrl"] != "https://upstream.example.com/v1" {
		t.Fatalf("upstreamUrl = %v", warn.fields["upstreamUrl"])
	}
	if !harness.service.dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	record, _ := harness.recorder.LastRecord()
	if record.Success {
		t.Fatal("failure record must not succeed")
	}
	if record.ErrorCode != "insufficient_quota" {
		t.Fatalf("errorCode = %q", record.ErrorCode)
	}
	if record.ErrorMessage != "upstream boom" {
		t.Fatalf("errorMessage = %q", record.ErrorMessage)
	}
	if record.FailureAttribution != FailureAttributionAccountUpstream {
		t.Fatalf("attribution = %q", record.FailureAttribution)
	}
	if record.ResponseSnapshot == nil {
		t.Fatal("response snapshot expected")
	}
}

func TestRecordFailedUpstreamAttemptProbeDropsSnapshotsAndDebugs(t *testing.T) {
	harness := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	attempt := usageContext()
	attempt.TrafficSource = TrafficSourceAccountHealthCheck
	if err := harness.service.RecordFailedUpstreamAttempt(context.Background(), attempt, testAccount(), RecordFailedUpstreamAttemptInput{
		Model:       "gpt-requested",
		UpstreamURL: "concurrency:limit",
		StartedAtMs: 1700000000000 - 10,
	}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(harness.logger.debugs) != 1 || len(harness.logger.warns) != 0 {
		t.Fatalf("probe traffic must log debug only: %+v", harness.logger)
	}
	if !harness.service.dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	record, _ := harness.recorder.LastRecord()
	if record.RequestSnapshot != nil || record.ResponseSnapshot != nil {
		t.Fatalf("probe must drop snapshots: %+v", record)
	}
	if record.FailureAttribution != FailureAttributionGatewayCapacity {
		t.Fatalf("attribution = %q", record.FailureAttribution)
	}
	if record.ErrorCode != "" || record.ErrorMessage != "" {
		t.Fatalf("unexpected error fields: %+v", record)
	}
}

func TestRecordGatewayFailure(t *testing.T) {
	harness := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	payload := NewOrderedObject()
	errorObject := NewOrderedObject()
	errorObject.Set("message", "策略拒绝")
	errorObject.Set("code", "policy_rejected")
	payload.Set("error", errorObject)
	status := 403
	err := harness.service.RecordGatewayFailure(context.Background(), GatewayFailureUsageContext{
		GatewayUsageContext: GatewayUsageContext{
			TraceID:              "trace-1",
			TrafficSource:        TrafficSourceGateway,
			SystemAccountID:      "sys-owner",
			GroupID:              "group-1",
			Endpoint:             "POST /v1/chat/completions",
			RequestedServiceTier: "flex",
		},
		GroupOwnerSystemAccountID: "sys-group",
		GroupAccessType:           GroupAccessTypeOwner,
	}, RecordGatewayFailureInput{
		Model:           "gpt-requested",
		Stream:          true,
		StatusCode:      status,
		StartedAtMs:     1700000000000 - 30,
		CompletedAtMs:   1700000000000,
		ResponsePayload: payload,
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(harness.logger.warns) != 1 || harness.logger.warns[0].message != "网关请求失败" {
		t.Fatalf("warns = %+v", harness.logger.warns)
	}
	if !harness.service.dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	record, _ := harness.recorder.LastRecord()
	if record.ProviderCode != "gpt" {
		t.Fatalf("default provider code = %q", record.ProviderCode)
	}
	if record.ErrorCode != "policy_rejected" || record.ErrorMessage != "策略拒绝" {
		t.Fatalf("error fields = %q/%q", record.ErrorCode, record.ErrorMessage)
	}
	if record.FailureAttribution != FailureAttributionGatewayPolicy {
		t.Fatalf("attribution = %q", record.FailureAttribution)
	}
	if record.GroupID != "group-1" {
		t.Fatalf("group preserved = %q", record.GroupID)
	}
	if record.CreatedAt != "2023-11-14T22:13:20.000Z" {
		t.Fatalf("createdAt = %q", record.CreatedAt)
	}
	if record.UsageSemantic != "openai" {
		t.Fatalf("usageSemantic = %q", record.UsageSemantic)
	}
	responseSnapshot, ok := record.ResponseSnapshot.(*OrderedObject)
	if !ok || responseSnapshot.Get("generatedBy") != GeneratedByGateway || responseSnapshot.Get("errorMessage") != "策略拒绝" {
		t.Fatalf("response snapshot = %+v", record.ResponseSnapshot)
	}
}

// TestRecordGatewayFailureCarriesAttemptAccount 回归 T235：真实发起过上游
// 尝试后在本地点失败 rethrow 的请求级失败行必须保留账号归属，前端不再把
// 已调用上游的失败显示为「未分配账号」；五元组不完整时按既有完整性规则清空。
func TestRecordGatewayFailureCarriesAttemptAccount(t *testing.T) {
	harness := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	err := harness.service.RecordGatewayFailure(context.Background(), GatewayFailureUsageContext{
		GatewayUsageContext: GatewayUsageContext{
			TraceID:       "trace-account",
			TrafficSource: TrafficSourceGateway,
		},
		AccountID:                   "acc-1",
		AccountOwnerSystemAccountID: "sys-owner",
		AccountAccessType:           AccountAccessTypeOwner,
	}, RecordGatewayFailureInput{
		Model:         "gpt-requested",
		StatusCode:    503,
		StartedAtMs:   1700000000000 - 10,
		CompletedAtMs: 1700000000000,
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !harness.service.dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	record, _ := harness.recorder.LastRecord()
	if record.AccountID != "acc-1" || record.AccountOwnerSystemAccountID != "sys-owner" ||
		record.AccountAccessType != AccountAccessTypeOwner {
		t.Fatalf("account scope = %q/%q/%q", record.AccountID, record.AccountOwnerSystemAccountID, record.AccountAccessType)
	}

	// group_authorized 账号必须与成员组的 authorized 五元组成套保留；链面
	// 在超级分组命中时按账号 BoundGroupID 覆盖组作用域，归一化不能把账号
	// 再清空。
	authorized := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	err = authorized.service.RecordGatewayFailure(context.Background(), GatewayFailureUsageContext{
		GatewayUsageContext: GatewayUsageContext{
			TraceID:       "trace-account-group-authorized",
			TrafficSource: TrafficSourceGateway,
			GroupID:       "group-member",
			RouteGroupID:  "group-super",
		},
		GroupOwnerSystemAccountID:      "sys-group-owner",
		GroupAccessType:                GroupAccessTypeAuthorized,
		GroupAuthorizationID:           "group-authz-1",
		GroupAuthorizationSourceType:   AuthorizationSourceTypeTeam,
		GroupAuthorizationSourceTeamID: "team-1",
		AccountID:                      "acc-3",
		AccountOwnerSystemAccountID:    "sys-owner",
		AccountAccessType:              AccountAccessTypeGroupAuthorized,
	}, RecordGatewayFailureInput{
		StatusCode:    503,
		StartedAtMs:   1700000000000 - 10,
		CompletedAtMs: 1700000000000,
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !authorized.service.dispatch.WaitForIdle(2000) {
		t.Fatal("authorized not idle")
	}
	authorizedRecord, _ := authorized.recorder.LastRecord()
	if authorizedRecord.AccountID != "acc-3" ||
		authorizedRecord.AccountOwnerSystemAccountID != "sys-owner" ||
		authorizedRecord.AccountAccessType != AccountAccessTypeGroupAuthorized ||
		authorizedRecord.GroupID != "group-member" ||
		authorizedRecord.RouteGroupID != "group-super" ||
		authorizedRecord.GroupAccessType != GroupAccessTypeAuthorized ||
		authorizedRecord.GroupAuthorizationID != "group-authz-1" {
		t.Fatalf("group_authorized scope = %+v", authorizedRecord)
	}

	incomplete := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	err = incomplete.service.RecordGatewayFailure(context.Background(), GatewayFailureUsageContext{
		GatewayUsageContext: GatewayUsageContext{
			TraceID:       "trace-account-incomplete",
			TrafficSource: TrafficSourceGateway,
		},
		AccountID: "acc-2",
	}, RecordGatewayFailureInput{
		StatusCode:    503,
		StartedAtMs:   1700000000000 - 10,
		CompletedAtMs: 1700000000000,
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !incomplete.service.dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	if record, _ := incomplete.recorder.LastRecord(); record.AccountID != "" {
		t.Fatalf("incomplete account scope must be cleared, got %q", record.AccountID)
	}
}

func TestRecordGatewayFailureOmitsUnresolvedGroupScope(t *testing.T) {
	harness := newHarness(ServiceConfig{FinalizationMaxItems: 8, FinalizationMaxConcurrency: 2})
	err := harness.service.RecordGatewayFailure(context.Background(), GatewayFailureUsageContext{
		GatewayUsageContext: GatewayUsageContext{
			TraceID:       "trace-1",
			TrafficSource: TrafficSourceGateway,
			GroupID:       "group-1",
		},
	}, RecordGatewayFailureInput{
		Model:       "gpt-requested",
		StatusCode:  429,
		StartedAtMs: 1700000000000 - 5,
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	foundOmissionWarning := false
	for _, warn := range harness.logger.warns {
		if warn.message == "网关失败 usage 缺少分组归属快照，已省略分组统计维度" {
			foundOmissionWarning = true
		}
	}
	if !foundOmissionWarning {
		t.Fatalf("expected omission warning, got %+v", harness.logger.warns)
	}
	if !harness.service.dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	record, _ := harness.recorder.LastRecord()
	if record.GroupID != "" || record.GroupOwnerSystemAccountID != "" {
		t.Fatalf("group scope must be omitted: %+v", record)
	}
	if record.AccountID != "" {
		t.Fatalf("no account expected: %+v", record)
	}
}

func TestFinalizationQueueDropOnFull(t *testing.T) {
	queue := NewGatewayUsageFinalizationQueue(1, 1)
	queue.EnableDropOnFull()
	release := make(chan struct{})
	if err := queue.Dispatch(context.Background(), func(context.Context) error {
		<-release
		return nil
	}, 10); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	if err := queue.Dispatch(context.Background(), func(context.Context) error { return nil }, 10); err != nil {
		t.Fatalf("second dispatch: %v", err)
	}
	if err := queue.Dispatch(context.Background(), func(context.Context) error { return nil }, 10); err != nil {
		t.Fatalf("full dispatch must drop without error: %v", err)
	}
	if runtime := queue.Runtime(); runtime.DroppedCount != 1 {
		t.Fatalf("droppedCount = %d, want 1 (runtime=%+v)", runtime.DroppedCount, runtime)
	}
	close(release)
	if !queue.WaitForIdle(2000) {
		t.Fatal("queue did not become idle")
	}
}

func TestRecorderPortFailureDoesNotBlockDispatch(t *testing.T) {
	recorder := NewMemoryUsageRecorder(nil, nil)
	recorder.SetFailures(1)
	dispatch := NewFinalizationDispatch(recorder, 4, 1)
	service := NewService(dispatch, ServiceConfig{})
	service.WithClock(fixedClock{ms: 1700000000000})
	attempt := usageContext()
	failedInput := RecordFailedUpstreamAttemptInput{
		Model:       "gpt-requested",
		UpstreamURL: "https://upstream.example.com/v1",
		StartedAtMs: 1700000000000 - 10,
	}
	if err := service.RecordFailedUpstreamAttempt(context.Background(), attempt, testAccount(), failedInput); err != nil {
		t.Fatalf("dispatch must not surface recorder failures: %v", err)
	}
	if !dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	if len(recorder.Records()) != 0 {
		t.Fatal("failed record must not be retained")
	}
	// Recovery: next record goes through.
	if err := service.RecordFailedUpstreamAttempt(context.Background(), attempt, testAccount(), failedInput); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !dispatch.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	if len(recorder.Records()) != 1 {
		t.Fatalf("records = %d", len(recorder.Records()))
	}
}

func TestFinalizationQueueCapacityWaitAndRuntime(t *testing.T) {
	queue := NewGatewayUsageFinalizationQueue(2, 1)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	if err := queue.Dispatch(context.Background(), func(Ctx) error {
		started <- struct{}{}
		<-release
		return nil
	}, 100); err != nil {
		t.Fatalf("err = %v", err)
	}
	<-started
	// Two more admissions fill the queue (maxItems=2; active tasks do not
	// count against admission, mirroring Node hasCapacity).
	for index := 0; index < 2; index++ {
		if err := queue.Dispatch(context.Background(), func(Ctx) error { return nil }, 100); err != nil {
			t.Fatalf("err = %v", err)
		}
	}
	runtime := queue.Runtime()
	if runtime.QueuedCount != 2 || runtime.ActiveCount != 1 {
		t.Fatalf("runtime = %+v", runtime)
	}
	// The next admission exceeds maxItems without drop-on-full → blocks.
	admitted := make(chan error, 1)
	go func() {
		admitted <- queue.Dispatch(context.Background(), func(Ctx) error { return nil }, 100)
	}()
	select {
	case err := <-admitted:
		t.Fatalf("admission should block, got %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-admitted; err != nil {
		t.Fatalf("admission err = %v", err)
	}
	if !queue.WaitForIdle(2000) {
		t.Fatal("queue must go idle")
	}
	runtime = queue.Runtime()
	if runtime.MaxItems != 2 || runtime.MaxConcurrency != 1 {
		t.Fatalf("runtime = %+v", runtime)
	}
}

func TestFinalizationQueueOversizeTaskRejected(t *testing.T) {
	queue := NewGatewayUsageFinalizationQueue(2, 1)
	err := queue.Dispatch(context.Background(), func(Ctx) error { return nil }, gatewayUsageFinalizationTaskMaxBytes+1)
	if err == nil || err.Error() != "网关使用记录异步收尾任务超过单条容量上限" {
		t.Fatalf("err = %v", err)
	}
}

func TestFinalizationQueueErrorSwallowedAndLogged(t *testing.T) {
	logger := &captureLogger{}
	queue := NewGatewayUsageFinalizationQueue(2, 1).WithLogger(logger)
	if err := queue.Dispatch(context.Background(), func(Ctx) error {
		return errors.New("writer down")
	}, 10); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !queue.WaitForIdle(2000) {
		t.Fatal("not idle")
	}
	if len(logger.warns) == 0 {
		t.Fatal("task failure must be logged, not propagated")
	}
}

// TestFinalizationDefaultsMirrorNodeConcurrencyGlobalMax 验证收尾队列默认档位：
// maxItems 2048（内存保护保留）与 maxConcurrency 5000（Node
// failure-finalization.service.ts 的 runtimeConfig.concurrency.globalMax）。
func TestFinalizationDefaultsMirrorNodeConcurrencyGlobalMax(t *testing.T) {
	queue := NewGatewayUsageFinalizationQueue(0, 0)
	runtime := queue.Runtime()
	if runtime.MaxItems != 2048 {
		t.Fatalf("default maxItems: %d", runtime.MaxItems)
	}
	if runtime.MaxConcurrency != 5000 {
		t.Fatalf("default maxConcurrency: %d", runtime.MaxConcurrency)
	}
}
