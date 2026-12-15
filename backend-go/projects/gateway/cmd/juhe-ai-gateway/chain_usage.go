package main

// G20 phase-2 composition-root adapter: the gateway usage persistence bridge.
//
//   - gatewayusage.UsageRecorder: the usage-record delivery entry. 2026-11-09
//     T188/T189：生产投递面为 gateway 直投 PG——共享 usagewriter（
//     backend-go/shared/platform/usagewriter）经 usageWriterDeliverer 入队，
//     有界异步缓冲沿用 Node record-queue.service.ts 的本地路径语义（enqueue
//     不阻塞、失败计数 + 采样告警）。文件 spool、溢出补偿与回放均已删除；
//     FinalizationDispatch 管线只保留有界队列 + UsageRecorder。
//   - gatewaydispatch.AttemptAuditSink: the attempt-level audit surface
//     (audit/capture.service.ts startAttempt / completeAttempt /
//     recordFailedDispatchAttempt) delegated onto the gatewayusage
//     AuditCaptureContext the request capture created.

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaymedia"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayopenai"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagepricing/billing"
)

// usageBridgeConfig carries the bridge budgets (Node record-queue.service.ts
// defaults).
type usageBridgeConfig struct {
	// BufferCapacity mirrors the local record queue depth.
	BufferCapacity int
	// Logger 接收投递告警（nil 时回落 slog.Default()）。
	Logger *slog.Logger
}

// slogLogger adapts *slog.Logger to the gatewayusage.Logger port.
type slogLogger struct{ inner *slog.Logger }

func (l slogLogger) Debug(msg string, fields map[string]any) {
	l.inner.Debug(msg, fieldsArgs(fields)...)
}
func (l slogLogger) Warn(msg string, fields map[string]any) { l.inner.Warn(msg, fieldsArgs(fields)...) }
func (l slogLogger) Error(msg string, fields map[string]any) {
	l.inner.Error(msg, fieldsArgs(fields)...)
}

func fieldsArgs(fields map[string]any) []any {
	args := make([]any, 0, len(fields)*2)
	for key, value := range fields {
		args = append(args, key, value)
	}
	return args
}

// usageRecordDeliverer 是用量记录的持久投递端口。生产实现是网关直投 PG
// （usageWriterDeliverer → usagewriter.Enqueue）；测试可注入捕获替身。
type usageRecordDeliverer interface {
	Persist(ctx gatewayusage.Ctx, input gatewayusage.UsageRecordInput) error
}

// spooledUsageRecorder implements gatewayusage.UsageRecorder: bounded async
// buffer → deliverer（生产为 PG 直投，测试可注入捕获替身）。
type spooledUsageRecorder struct {
	config    usageBridgeConfig
	deliverer usageRecordDeliverer
	logger    *slog.Logger
	// clock / idFactory 驱动 enqueue 入口的记录归一化（稳定 id/createdAt）。
	clock     gatewayusage.Clock
	idFactory gatewayusage.UsageRecordIDFactory

	mu       sync.Mutex
	buffered chan gatewayusage.UsageRecordInput
	dropped  int64
	failed   int64
	closed   bool
	wg       sync.WaitGroup
}

func newSpooledUsageRecorder(config usageBridgeConfig, deliverer usageRecordDeliverer) *spooledUsageRecorder {
	capacity := config.BufferCapacity
	if capacity <= 0 {
		capacity = 4096
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	recorder := &spooledUsageRecorder{
		config:    config,
		deliverer: deliverer,
		logger:    logger,
		clock:     gatewayusage.SystemClock{},
		idFactory: usageShardRecordIDFactory{now: time.Now},
		buffered:  make(chan gatewayusage.UsageRecordInput, capacity),
	}
	recorder.wg.Add(1)
	go recorder.drain()
	return recorder
}

// EnqueueUsageRecord implements gatewayusage.UsageRecorder. Node never
// surfaces enqueue failures to callers on the local path: overflow falls to
// the deliverer and only persistent failure counts + logs.
//
// 入口第一步先做记录归一化（Node record-queue.service.ts enqueueUsageRecord
// 语义）：补齐稳定 id 与 RFC3339 createdAt；直投 PG 的稳定 id 是
// usage_records 幂等键（ON CONFLICT(created_at, id) DO NOTHING）。
func (r *spooledUsageRecorder) EnqueueUsageRecord(ctx gatewayusage.Ctx, input gatewayusage.UsageRecordInput) error {
	normalized, err := gatewayusage.NormalizeUsageRecordInput(input, r.clock, r.idFactory)
	if err != nil {
		r.mu.Lock()
		r.failed++
		failed := r.failed
		r.mu.Unlock()
		if failed <= 10 || failed%100 == 0 {
			r.logger.Warn("usage 记录归一化失败，无法持久投递，已丢弃",
				"event", "usage_record_normalize_failed",
				"traceId", input.TraceID,
				"trafficSource", input.TrafficSource,
				"normalizeFailureCount", failed,
				"error", err.Error())
		}
		return nil
	}
	input = normalized
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return r.persistOverflow(ctx, input)
	}
	select {
	case r.buffered <- input:
		r.mu.Unlock()
		return nil
	default:
		r.mu.Unlock()
	}
	return r.persistOverflow(ctx, input)
}

// persistOverflow mirrors persistUsageRecordForQueueOverflow: deliverer 接管
// recorder 缓冲区满时溢出的记录（生产 PG writer 的 Enqueue 自身按队列满
// 语义计数/丢弃，测试的 spool 替身直接落盘）。
func (r *spooledUsageRecorder) persistOverflow(ctx gatewayusage.Ctx, input gatewayusage.UsageRecordInput) error {
	if r.deliverer == nil {
		r.mu.Lock()
		r.dropped++
		r.mu.Unlock()
		return nil
	}
	// 用量记录是计费事实：客户端断连/请求 ctx 超时不能取消落库（旧文件 spool
	// 写盘本就不看 ctx）。保留 ctx 值但解除取消与 deadline；目录查询自身有
	// 超时（usagepricing.lookup），不会无限阻塞。
	persistCtx := context.Background()
	if ctx != nil {
		persistCtx = context.WithoutCancel(ctx)
	}
	return r.deliverer.Persist(persistCtx, input)
}

// drain is the delivery worker.
func (r *spooledUsageRecorder) drain() {
	defer safego.Recover("juheai.chain_usage.drain")
	defer r.wg.Done()
	for input := range r.buffered {
		r.deliver(input)
	}
}

// deliver hands one record to the deliverer（生产为 PG 直投 writer）。
//
// BUG-0175 D-72 告警面：投递端口未装配或投递失败意味着该记录没有到达任何
// 持久投递面，除计数外按采样告警（前 10 条逐条、之后每 100 条一条，对齐
// Node droppedLogSampleLimit 采样），不允许静默丢弃。
func (r *spooledUsageRecorder) deliver(input gatewayusage.UsageRecordInput) {
	if r.deliverer == nil {
		r.mu.Lock()
		r.dropped++
		dropped := r.dropped
		r.mu.Unlock()
		if dropped <= 10 || dropped%100 == 0 {
			r.logger.Warn("usage 投递端口未装配，用量记录无法持久投递，已丢弃",
				"event", "usage_record_delivery_unavailable",
				"usageRecordId", input.ID,
				"traceId", input.TraceID,
				"trafficSource", input.TrafficSource,
				"droppedCount", dropped)
		}
		return
	}
	if err := r.deliverer.Persist(context.Background(), input); err != nil {
		r.mu.Lock()
		r.failed++
		failed := r.failed
		r.mu.Unlock()
		if failed <= 10 || failed%100 == 0 {
			r.logger.Error("usage 记录投递失败，未持久化",
				"event", "usage_record_delivery_failed",
				"usageRecordId", input.ID,
				"traceId", input.TraceID,
				"trafficSource", input.TrafficSource,
				"persistFailureCount", failed,
				"error", err.Error())
		}
	}
}

// usageRecorderCloseTimeout 是停机排空缓冲的硬上限（gateway 停机总预算
// 30s：HTTP 排空最坏 20s + usage 排空 <=9s）：投递侧可能因目录查询
// 超时（每键 5s）而变慢，不能让 chain shutdown 无限等待；超时后未排空的记录
// 随进程退出丢弃（直投语义已知取舍），但停机流程必须可预期完成。
const usageRecorderCloseTimeout = 4 * time.Second

// usageFinalizationDrainTimeoutMs 是停机时等待 usage 收尾队列空闲的上限：
// 必须在 recorder.Close() 之前排空，否则关闭后到达的 finalization 任务会走
// persistOverflow 直投，写入落在停机流程之后（W55 的根因）。
const usageFinalizationDrainTimeoutMs = 2000

// Close stops accepting records and drains the buffer (有界等待).
func (r *spooledUsageRecorder) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	close(r.buffered)
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(usageRecorderCloseTimeout):
		r.logger.Error("usage recorder 停机排空超时，未投递记录随进程退出丢弃",
			"event", "usage_record_shutdown_drain_timeout")
	}
}

// chainAttemptAuditSink implements gatewaydispatch.AttemptAuditSink by
// delegating to the request's gatewayusage.AuditCaptureContext (the frozen
// capture carries the attempt state machine; the adapter only converts the
// input unions).
type chainAttemptAuditSink struct {
	capture *gatewayusage.AuditCaptureContext
}

func (s chainAttemptAuditSink) StartAttempt(input gatewaydispatch.StartAttemptInput) string {
	return s.prepareStartAttempt(nil, input)()
}

func (s chainAttemptAuditSink) PrepareStartAttempt(ctx context.Context, input gatewaydispatch.StartAttemptInput) func() string {
	return s.prepareStartAttempt(ctx, input)
}

func (s chainAttemptAuditSink) prepareStartAttempt(ctx context.Context, input gatewaydispatch.StartAttemptInput) func() string {
	if s.capture == nil {
		return func() string { return "" }
	}
	converted := gatewayusage.StartAttemptInput{
		Account:      usageModelAccountOf(input.Account),
		AttemptIndex: input.AttemptIndex,
		UpstreamURL:  input.UpstreamURL,
		Method:       input.Method,
		Headers:      headersAnyOf(input.Headers),
		Body:         input.Body,
		HasBody:      len(input.Body) > 0,
		Model:        requestModelHintOf(input.RequestForModelAccounting),
		// 3.5：尝试级审计行 group_id 按所服务账号 BoundGroupID 显式覆盖
		// （超级分组按成员账号记账），空回落请求级窗口组快照。
		GroupIDOverride: usageAccountGroupIDOverride(input.Account),
	}
	if ctx == nil {
		return func() string { return s.capture.StartAttempt(converted) }
	}
	return s.capture.PrepareStartAttempt(ctx, converted)
}

func (s chainAttemptAuditSink) CompleteAttempt(attemptID string, input gatewaydispatch.CompleteAttemptInput) {
	if s.capture == nil {
		return
	}
	converted := gatewayusage.CompleteAttemptInput{
		Success:      input.Success,
		ErrorPhase:   input.ErrorPhase,
		ErrorCode:    input.ErrorCode,
		ErrorMessage: input.ErrorMessage,
	}
	// D-123（BUG-0175）：失败尝试审计透传上游响应事实（statusCode /
	// responseHeaders / responseBody，failure-dispatch.ts:276-283）。
	if input.StatusCode != nil {
		status := *input.StatusCode
		converted.StatusCode = &status
	}
	if input.ResponseHeaders != nil {
		headers := map[string]any{}
		for name, values := range input.ResponseHeaders {
			if len(values) > 0 {
				headers[name] = values[0]
			}
		}
		converted.ResponseHeaders = headers
	}
	if len(input.ResponseBody) > 0 {
		converted.ResponseBody = input.ResponseBody
		converted.HasResponseBody = true
	}
	s.capture.CompleteAttempt(attemptID, converted)
}

func (s chainAttemptAuditSink) RecordFailedDispatchAttempt(input gatewaydispatch.FailedDispatchAttemptInput) {
	if s.capture == nil {
		return
	}
	s.capture.RecordFailedDispatchAttempt(gatewayusage.RecordFailedDispatchAttemptInput{
		Account:      usageModelAccountOf(input.Account),
		AttemptIndex: input.AttemptIndex,
		UpstreamURL:  input.UpstreamURL,
		Method:       input.Method,
		StartedAtMs:  input.StartedAtMs,
		ErrorPhase:   input.ErrorPhase,
		ErrorCode:    input.ErrorCode,
		ErrorMessage: input.ErrorMessage,
		Model:        requestModelHintOf(input.RequestForModelAccounting),
		// 3.5：同 StartAttempt——尝试级 group_id 按账号 BoundGroupID 显式覆盖。
		GroupIDOverride: usageAccountGroupIDOverride(input.Account),
	})
}

// usageAccountGroupIDOverride 解析尝试级记账的账号组覆盖值（超级分组设计
// §4.2）：账号 BoundGroupID 非空时返回该成员组（超级分组按成员片段组标），
// 为空返回空串（回落窗口组）。gatewaydispatch.AccountCandidate 即
// gatewayruntimecache.OpenAIAccountSecret 的类型别名，直接取值。
func usageAccountGroupIDOverride(account gatewaydispatch.AccountCandidate) string {
	if account.BoundGroupID == nil {
		return ""
	}
	return *account.BoundGroupID
}

// chainFinalizationUsage implements gatewayresponse.UsageAttemptRecorder —
// the finalization-side attempt recorder (usage/records.ts
// recordCompletedUpstreamAttempt). Completed attempts enqueue one durable
// usage record through the spooled bridge; failed attempts mirror the
// engine-side failure record.
type chainFinalizationUsage struct {
	recorder gatewayusage.UsageRecorder
	// pricing / syncPricingAllowed 承载完成尝试记录的同步定价面（Node
	// recordCompletedUpstreamAttempt 记录时同步估算成本语义）。gate 语义对齐
	// gatewayusage.Service.canUseSyncPricing：开关开启且 catalog 非 nil 才估
	// 算；开关由组合根表达（cacheDriver !== 'redis' ⇒ true，与
	// ServiceConfig.SyncPricingAllowed 同一字面量，chain_compose.go）。
	pricing            gatewayusage.PricingCatalog
	syncPricingAllowed bool
	// requestedModel / sourceEndpointFamily / models 是按请求注入的运行时同源
	// 值：失败记账用 requestedModel（完成路径的 CompletedAttemptInput 自带
	// RequestedModel，无需重复注入）；family 必须与派发链模型改写同源
	// （requestMappingSourceFamilyOf），模型解析器复用运行时同一适配器
	// （c.usageModelResolver）。三者缺一都会让 finalize 侧映射记账退化
	// （2026-10-03 映射记账收口：此前成功记账的映射六字段全空、落库 NULL/0）。
	requestedModel       string
	sourceEndpointFamily string
	models               gatewayusage.UsageModelResolver
	// compactionExpected 是构造点从 context.UsageContext.CompactionExpected
	// 注入的请求侧压缩期望（用量记录压缩标记设计 §压缩请求识别）：完成与失
	// 败两条记账同源直传 UsageRecordInput.CompactionExpected，普通请求零值
	// false。
	compactionExpected bool
	// securityPolicyApplied / piiHits 是构造点从 req.SecurityPolicy 注入的
	// API Key 安全策略请求级事实（安全策略设计 §8，批B2）：出站脱敏在 preflight
	// 之前单点定型，构造点取值即请求终态完整值（UsageContext 不加该字段——
	// 命中计数是请求终态才完整的实事，不属于 preflight 阶段事实）。完成与失
	// 败两条记账同源直传 UsageRecordInput 同名字段。
	securityPolicyApplied bool
	piiHits               map[string]int
	// enqueueFailures 统计 EnqueueUsageRecord 失败次数并驱动采样告警（前 10
	// 条逐条、之后每 100 条一条，对齐本文件 spooledUsageRecorder 既有采样
	// 模式）。方法为指针接收者：值接收者会在每次接口调用时复制接收者，计数
	// 从 0 加到 1 即随副本丢弃，采样永不生效。本结构体由 chain_v1.go 每请求
	// 构造，计数本体因此上移为 gatewayChain 的长生命周期字段
	// （finalizationEnqueueFailures），构造点以指针挂载共享计数，采样跨请求
	// 累计而非每请求归零。nil（零值测试构造，无计数本体）降级为不采样——
	// 每条失败都打 Warn——保证零值构造不 panic。
	enqueueFailures *int64
}

// recordEnqueueFailureSampled 统计一次 EnqueueUsageRecord 失败并按采样阈值
// 决定是否告警（前 10 条逐条、之后每 100 条一条）。enqueueFailures 为 nil
// （零值测试构造，无共享计数本体）时不累计、不采样，逐条告警，不触碰 nil
// 指针。
func (u *chainFinalizationUsage) recordEnqueueFailureSampled(traceID, accountID, errText string) {
	if u.enqueueFailures == nil {
		slog.Error("usage 记录入队失败，无法持久投递，已丢弃",
			"event", "gateway_usage_enqueue_failed",
			"traceId", traceID,
			"accountId", accountID,
			"error", errText)
		return
	}
	failed := atomic.AddInt64(u.enqueueFailures, 1)
	if failed <= 10 || failed%100 == 0 {
		slog.Error("usage 记录入队失败，无法持久投递，已丢弃",
			"event", "gateway_usage_enqueue_failed",
			"traceId", traceID,
			"accountId", accountID,
			"enqueueFailureCount", failed,
			"error", errText)
	}
}

// chainFinalizationModelAccounting 承载完成/失败两条记账路径共用的账号模型
// 映射记账（Node accountUsageModelAccounting）：上游模型、映射命中标记/来源
// 与两端 endpoint family。requestedModel 由调用方给出（完成路径用
// input.RequestedModel，失败路径用构造点注入的请求模型）；family 用构造点
// 注入的运行时同源值。
type chainFinalizationModelAccounting struct {
	upstreamModel          string
	modelMappingApplied    bool
	modelMappingSource     string
	modelMatchMode         string
	sourceEndpointFamily   string
	upstreamEndpointFamily string
}

// finalizationModelAccounting 解析账号映射（复用运行时同一 resolver 与
// usageModelAccountOf 投影）。非 OpenAIAccountView 或未注入模型解析器时退化
// 为请求模型原样透传（applied=false，两端 family 取注入值），与
// gatewayusage.Service.accountUsageModelAccounting 的缺省分支同形。
func (u *chainFinalizationUsage) finalizationModelAccounting(account gatewayresponse.AccountView, requestedModel string) chainFinalizationModelAccounting {
	accounting := chainFinalizationModelAccounting{
		upstreamModel:          requestedModel,
		sourceEndpointFamily:   u.sourceEndpointFamily,
		upstreamEndpointFamily: u.sourceEndpointFamily,
	}
	if u.models == nil {
		return accounting
	}
	view, ok := account.(gatewayresponse.OpenAIAccountView)
	if !ok {
		return accounting
	}
	resolved := u.models.ResolveUsageModel(usageModelAccountOf(view.Account), requestedModel, u.sourceEndpointFamily)
	accounting.upstreamModel = firstNonEmptyChainUsage(resolved.UpstreamModel, requestedModel)
	accounting.modelMappingApplied = resolved.ModelMappingApplied
	accounting.modelMappingSource = resolved.ModelMappingSource
	accounting.modelMatchMode = resolved.ModelMatchMode
	accounting.sourceEndpointFamily = firstNonEmptyChainUsage(resolved.SourceEndpointFamily, u.sourceEndpointFamily)
	accounting.upstreamEndpointFamily = firstNonEmptyChainUsage(resolved.UpstreamEndpointFamily, u.sourceEndpointFamily)
	return accounting
}

// resolveFinalizationPricingModel 解析同步定价模型名（Node
// resolveUsagePricingModel）：gate 开启且目录装配且上游模型非空时调用，空串
// 保持 NULL（不写 0）。
func (u *chainFinalizationUsage) resolveFinalizationPricingModel(providerCode, catalogSystemAccountID, upstreamModel string) string {
	if upstreamModel == "" || !u.syncPricingAllowed || u.pricing == nil {
		return ""
	}
	facts := u.pricing.ResolvePricing(gatewayusage.PricingCostInput{
		ProviderCode:    providerCode,
		SystemAccountID: catalogSystemAccountID,
		Model:           upstreamModel,
	})
	return facts.PricingModel
}

// finalizationAccountProviderOf 取账号视图的连接身份字段（Node
// input.account.providerCode / providerProtocolProfileId 的 Go 投影位）。
// 供应商解耦切片起第一返回值承载 vendor 身份（供应商与上游协议面重构设计
// §1.1/§2.1：vendor 值域与旧 providerCode 同名）——同时是 usage 行
// ProviderCode 列的过渡填充值与同步计价目录的查找键；本函数只读账号视图的
// VendorCode（B4②：secret.ProviderCode 冗余槽位已退役）。非 OpenAIAccountView 返回空。
func finalizationAccountProviderOf(account gatewayresponse.AccountView) (providerCode, providerProtocolProfileID string) {
	view, ok := account.(gatewayresponse.OpenAIAccountView)
	if !ok {
		return "", ""
	}
	return view.Account.VendorCode, view.Account.ProviderProtocolProfileID
}

// finalizationUsageSemanticOf 按账号协议档案解析 usage_semantic（Node
// usageSemanticForProfile(account)：openai / anthropic / gemini）；非
// OpenAIAccountView 按缺省 openai 档案解析。
func finalizationUsageSemanticOf(account gatewayresponse.AccountView) string {
	var profile *gatewayusage.ProviderProtocolProfile
	if view, ok := account.(gatewayresponse.OpenAIAccountView); ok {
		profile = usageModelAccountOf(view.Account).Profile
	}
	return chainUsageSemanticResolver{}.UsageSemanticForProfile(profile)
}

// chainUsageRecordSnapshot 对齐 gatewayusage.usageRecordSnapshot
// （internal/gatewayusage/service.go:508-515，包内未导出）与 Node records.ts
// usageRecordSnapshot：账号探针流量（account_health_check /
// runtime_recovery_probe / cooldown_retest）不落快照。64KB 截断不在此处做：
// 直投 recorder 的入口（spooledUsageRecorder.EnqueueUsageRecord）第一步即走
// NormalizeUsageRecordInput → BoundUsageRecordSnapshot（chain_usage.go:123 →
// internal/gatewayusage/records.go:143-144），与本函数产出同链生效。
func chainUsageRecordSnapshot(trafficSource string, snapshot any) any {
	if gatewayusage.IsAccountProbeTrafficSource(trafficSource) {
		return nil
	}
	return snapshot
}

// chainUsageCacheAccounting 按账号协议档案给出请求级缓存计入语义覆盖
// （Kimi（moonshot）账号接入设计「计价」）：同一 vendor 的 OpenAI 面
// InputTokens 含缓存（provider policy 的 included 语义），Anthropic Messages
// 面 input_tokens 不含缓存（cache_read_input_tokens /
// cache_creation_input_tokens 独立），必须覆盖为 excluded，否则缓存读会被
// 重复扣减。其余档案返回空串（跟随 provider policy）。
func chainUsageCacheAccounting(providerProtocolProfileID string) string {
	if providerProtocolProfileID == "profile_moonshot_anthropic_v1" {
		return string(billing.CacheAccountingExcluded)
	}
	return ""
}

func (u *chainFinalizationUsage) RecordCompletedUpstreamAttempt(input gatewayresponse.CompletedAttemptInput) {
	if u.recorder == nil {
		return
	}
	accounting := u.finalizationModelAccounting(input.Account, input.RequestedModel)
	// vendor 身份：账号视图优先（承载 vendor 语义），空回落 usage context；
	// UsageRecordInput.ProviderCode 字段现承载 vendor 值（usage 行表列改造属
	// 后续 usage 列切片），同步计价目录同键查找。
	accountVendorCode, providerProtocolProfileID := finalizationAccountProviderOf(input.Account)
	providerCode := firstNonEmptyChainUsage(accountVendorCode, input.UsageContext.ProviderCode)
	catalogSystemAccountID := chainCatalogSystemAccountID(input.Account, input.UsageContext.SystemAccountID)
	modelMappingApplied := accounting.modelMappingApplied
	record := gatewayusage.UsageRecordInput{
		TraceID:         input.UsageContext.TraceID,
		TrafficSource:   gatewayusage.OpenAIGatewayTrafficSource(input.UsageContext.TrafficSource),
		ClientIP:        input.UsageContext.ClientIP,
		SystemAccountID: input.UsageContext.SystemAccountID,
		APIKeyID:        input.UsageContext.APIKeyID,
		GroupID:         input.UsageContext.GroupID,
		RouteGroupID:    input.UsageContext.RouteGroupID,
		// 压缩期望随请求级上下文直传（与 RouteGroupID 同源）。
		CompactionExpected: u.compactionExpected,
		// 安全策略事实随请求级状态直传（构造点注入，安全策略设计 §8）。
		SecurityPolicyApplied: u.securityPolicyApplied,
		PIIHits:               u.piiHits,
		Endpoint:              input.UsageContext.Endpoint,
		ProviderCode:          providerCode,
		// 账号视图 provider 身份优先，空回落 usage context；协议档案 id 随账号
		// 视图携带（Node input.account.providerProtocolProfileId）。
		ProviderProtocolProfileID: providerProtocolProfileID,
		// 语义按账号协议档案解析（openai/anthropic/gemini），不再硬编码
		// gateway_request（docs/functions/Anthropic账号接入.md:374 等）。
		UsageSemantic: finalizationUsageSemanticOf(input.Account),
		Success:       input.Success,
		ErrorCode:     input.ErrorCode,
		ErrorMessage:  input.ErrorMessage,
		CreatedAt:     time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		// Node normalizeUsageRecordInput 的 scope 完整性规则：groupId/accountId
		// 只有伴随 owner/accessType 授权五元组齐备才保留，否则整组清空。
		// Group scope 在 usageContext 上，Account scope 在账户视图上。
		GroupOwnerSystemAccountID:      input.UsageContext.GroupOwnerSystemAccountID,
		GroupAccessType:                input.UsageContext.GroupAccessType,
		GroupAuthorizationID:           input.UsageContext.GroupAuthorizationID,
		GroupAuthorizationSourceType:   input.UsageContext.GroupAuthorizationSourceType,
		GroupAuthorizationSourceTeamID: input.UsageContext.GroupAuthorizationSourceTeamID,
		Model:                          input.RequestedModel,
		// 模型映射记账六字段（Node accountUsageModelAccounting 同源）。
		UpstreamModel:          accounting.upstreamModel,
		ModelMappingApplied:    &modelMappingApplied,
		ModelMappingSource:     accounting.modelMappingSource,
		ModelMatchMode:         accounting.modelMatchMode,
		SourceEndpointFamily:   accounting.sourceEndpointFamily,
		UpstreamEndpointFamily: accounting.upstreamEndpointFamily,
		// 服务层级/推理档位直传 usage context（Node records.ts:333-335）。
		RequestedServiceTier:     input.UsageContext.RequestedServiceTier,
		EffectiveServiceTier:     input.UsageContext.EffectiveServiceTier,
		RequestedReasoningEffort: input.UsageContext.RequestedReasoningEffort,
		EffectiveReasoningEffort: input.UsageContext.EffectiveReasoningEffort,
	}
	if !input.Success {
		// 失败归因：成功尝试不写归因；失败尝试缺省 account_upstream（Node
		// `input.success ? undefined : input.failureAttribution ?? 'account_upstream'`）。
		record.FailureAttribution = firstNonEmptyChainUsage(input.FailureAttribution, gatewayusage.FailureAttributionAccountUpstream)
	}
	// ParsedUsage 的 token 字段、响应模型名与上报服务层级全量透传（*int
	// 直接赋值，缺失保持 nil→NULL、0 保持零值；string 空串 = 缺失，rows.go
	// reportedServiceTier 走 nilableString 落 NULL。Node records.ts
	// recordCompletedUpstreamAttempt 同款字段直传）。
	record.InputTokens = input.Usage.InputTokens
	record.OutputTokens = input.Usage.OutputTokens
	record.CacheReadTokens = input.Usage.CacheReadTokens
	record.CacheWriteTokens = input.Usage.CacheWriteTokens
	record.CacheWrite1hTokens = input.Usage.CacheWrite1hTokens
	record.ThinkingTokens = input.Usage.ThinkingTokens
	record.InputImageTokens = input.Usage.InputImageTokens
	record.OutputImageTokens = input.Usage.OutputImageTokens
	record.InputAudioTokens = input.Usage.InputAudioTokens
	record.OutputAudioTokens = input.Usage.OutputAudioTokens
	record.OutputImageCount = input.Usage.OutputImageCount
	record.UpstreamResponseModel = input.Usage.UpstreamResponseModel
	record.ReportedServiceTier = input.Usage.ServiceTier
	// M1 同步音频计量直传（契约 §2.8）：TtsInputChars 是 TTS 请求 input 的
	// rune 数（网关自算，response 管线注入）；AudioInputSeconds 是 STT 音频
	// 秒数（上游 usage token 优先，缺时 verbose_json duration）；UsageMissing
	// 标记两者皆缺的 0 计费响应。nil 保持 NULL，bool 直传。
	// M2 视频计量直传（契约 §2.8）：OutputVideoSeconds 是视频任务输出秒数
	//（任务终态回填口径，本任务只透传结构）。
	record.TtsInputChars = input.Usage.TtsInputChars
	record.AudioInputSeconds = input.Usage.AudioInputSeconds
	record.OutputVideoSeconds = input.Usage.OutputVideoSeconds
	record.ResolutionTier = input.Usage.ResolutionTier
	record.QuantitySource = input.Usage.QuantitySource
	record.UsageMissing = input.Usage.UsageMissing
	// 快照为失败记录专属契约（docs/functions/核心功能设计.md:568-569；Node
	// finalization.ts:2211-2241 成功时显式 undefined）：成功行输入恒 nil（响应
	// 管线三态门控已保证，非流式 nonstream.go:1038-1053 与 Node 同构——成功
	// nil、失败完整快照、bodyOmission 带 omission 快照），此处不再加成功态
	// 防御；probe 流量统一置 nil（Node records.ts:375-376 同款门控）。
	// 注意 CompletedAttemptInput 的快照字段是具体指针类型：直接把 nil 指针
	// 传进 any 形参会得到 typed-nil（接口非 nil），BoundUsageRecordSnapshot
	// 会把 nil 指针 walk 成 "<nil>" 垃圾字符串落库——先判具体 nil 再包 any。
	// ResponseSnapshot 走 gatewayFailureResponseSnapshotOf 同款 View→usage 转
	// 换：response_snapshot_json 列键形与失败记账路径（BUG-0271）一致为
	// camelCase，不因入口不同分叉。
	if input.RequestSnapshot != nil {
		record.RequestSnapshot = chainUsageRecordSnapshot(input.UsageContext.TrafficSource, input.RequestSnapshot)
	}
	if input.ResponseSnapshot != nil {
		record.ResponseSnapshot = chainUsageRecordSnapshot(input.UsageContext.TrafficSource, gatewayFailureResponseSnapshotOf(input.ResponseSnapshot))
	}
	applyUsageAccountScope(&record, input.Account)
	// 计价键对齐 Node usageCostCatalogModel：resolver 直接按出站名解析并内部
	// 处理别名，最终规范名从 facts.PricingModel 落 PricingModel 字段；
	// upstream_response_model 是上游响应观察事实，不是模型映射、计费、路由
	// 或失败判定机制（docs/functions/上游响应模型不一致审计.md）。
	costModel := firstNonEmptyChainUsage(accounting.upstreamModel, input.RequestedModel)
	// 计价入参在归一化前先构造一次：resolver 同时回答“命中行是否统一媒体
	// 模板/模板是否非法”（决定下方 legacy 秒/字符互斥清理），以及成本/缓存
	// 成本/四级状态。清理真正改变了计费维度时再按最终记录字段重解析一次；
	// 文本等常见路径只调用一次 resolver（行缓存保证不重复读目录）。
	costInput := gatewayusage.PricingCostInput{
		ProviderCode:    providerCode,
		SystemAccountID: catalogSystemAccountID,
		Model:           costModel,
		// 计价档位对齐 Node resolveUsageServiceTiers 的 billedServiceTier
		// （reported ?? effective ?? requested ?? default）：与 jobs 冻结
		// 侧 serviceTierForWrite 同源，避免网关估算与快照档位价不一致。
		ServiceTier:        firstNonEmptyChainUsage(input.Usage.ServiceTier, input.UsageContext.EffectiveServiceTier, input.UsageContext.RequestedServiceTier),
		InputTokens:        input.Usage.InputTokens,
		OutputTokens:       input.Usage.OutputTokens,
		CacheReadTokens:    input.Usage.CacheReadTokens,
		CacheWriteTokens:   input.Usage.CacheWriteTokens,
		CacheWrite1hTokens: input.Usage.CacheWrite1hTokens,
		ThinkingTokens:     input.Usage.ThinkingTokens,
		InputImageTokens:   input.Usage.InputImageTokens,
		OutputImageTokens:  input.Usage.OutputImageTokens,
		InputAudioTokens:   input.Usage.InputAudioTokens,
		OutputAudioTokens:  input.Usage.OutputAudioTokens,
		OutputImageCount:   input.Usage.OutputImageCount,
		// M1 同步音频计量维度（音频设计 §10）：tts_input_chars /
		// audio_input_seconds 行项经同步定价目录估算。取值用已按
		// mediaPricing/legacy 归一后的记录字段，避免旧口径双重计费。
		TtsInputChars:      record.TtsInputChars,
		AudioInputSeconds:  record.AudioInputSeconds,
		OutputVideoSeconds: input.Usage.OutputVideoSeconds,
		// 同步图片计量的档位与数量来源（设计 §7.3）：ResolutionTier
		// 由请求 size 归桶，QuantitySource 区分上游 data[]/请求 n。
		ResolutionTier: input.Usage.ResolutionTier,
		QuantitySource: record.QuantitySource,
		// 缓存计入语义按账号协议档案覆盖（Kimi Anthropic Messages 面
		// excluded）；其余账户留空跟随 provider policy。
		CacheAccounting: chainUsageCacheAccounting(providerProtocolProfileID),
	}
	pricingFacts := gatewayusage.PricingFacts{}
	pricingResolved := false
	if u.pricing != nil && costModel != "" {
		pricingFacts = u.pricing.ResolvePricing(costInput)
		pricingResolved = true
	}
	mediaPriced := pricingFacts.HasMediaPricing
	mediaPricingInvalid := pricingFacts.MediaPricingInvalid
	// 统一媒体模板行才消费网关解析/估算秒数（TTS 音频/STT 上传音频）。legacy
	// 行保持原口径，并且在持久化记录上同样收敛，避免 usagewriter 冻结路径
	// 依据记录字段按旧秒价重算造成字符+秒或 token+秒双重计费：
	//   - 上游回报时长（volcengine 同步 TTS 原始时长、STT verbose_json
	//     duration 且无 token 计量）是既有口径 → 保留秒数、清字符；
	//   - 网关解析/字符估算秒数（gateway_parse/estimated）以及 minimax
	//     audio_length 是统一模板新增量 → 清秒数、保留原字符/token 维度。
	// 非法模板行按无价处理，但仍保留计量维度供审计（与异步 settlement 一致），
	// 不执行 legacy 行的秒/字符互斥清理；成本分支随后显式落 0。
	if !mediaPriced && !mediaPricingInvalid {
		record.QuantitySource = ""
		if chainUsageLegacyAudioSecondsEligible(input) {
			record.TtsInputChars = nil
		} else {
			record.AudioInputSeconds = nil
			// legacy STT 无 token 且上游无 duration：沿用旧口径的 0 计量 +
			// usage_missing（请求音频解析秒数不进入 legacy 计费）。
			if gatewaymedia.IsTranscriptionPath(input.UsageContext.Endpoint) &&
				record.InputTokens == nil && record.OutputTokens == nil {
				record.UsageMissing = true
			}
			// legacy volcengine 同步 TTS：旧口径 duration 缺失即 0 计量 +
			// usage_missing，不落字符（字符非官方计费维度）；网关解析/字符
			// 估算秒数被清空后必须恢复该口径，不能留下字符造成假计费依据。
			if chainUsageLegacyVolcengineSyncTTS(input) {
				record.TtsInputChars = nil
				record.UsageMissing = true
			}
		}
		if u.pricing != nil && costModel != "" &&
			((costInput.AudioInputSeconds != nil) != (record.AudioInputSeconds != nil) ||
				(costInput.TtsInputChars != nil) != (record.TtsInputChars != nil)) {
			costInput.AudioInputSeconds = record.AudioInputSeconds
			costInput.TtsInputChars = record.TtsInputChars
			costInput.QuantitySource = record.QuantitySource
			pricingFacts = u.pricing.ResolvePricing(costInput)
			pricingResolved = true
		}
	}
	// 成本估算对齐 Node recordCompletedUpstreamAttempt 的“记录时同步估算”
	// 语义：gate 由组合根表达（cacheDriver !== 'redis' ⇒
	// SyncPricingAllowed=true，chain_compose.go 与 usageService 同源）。
	// 唯一 resolver 一次给出成本、缓存成本与四级计价状态；未定价/目录故障由
	// adapter 显式记 0，不再以 NULL 表达缺价。
	if u.syncPricingAllowed && pricingResolved {
		audioSeconds := record.AudioInputSeconds
		// 统一媒体音频行以秒数为唯一计费维度：只要拿到上游/解析/估算
		// 秒数就清除 legacy 的 usage_missing；全缺才保留标记。
		if mediaPriced && (gatewaymedia.IsSpeechPath(input.UsageContext.Endpoint) ||
			gatewaymedia.IsTranscriptionPath(input.UsageContext.Endpoint) ||
			record.AudioInputSeconds != nil || record.TtsInputChars != nil) {
			record.UsageMissing = audioSeconds == nil || *audioSeconds <= 0
		}
		record.CostUsd = pricingFacts.CostUsd
		record.CacheReadCostUsd = pricingFacts.CacheReadCostUsd
		record.CacheWriteCostUsd = pricingFacts.CacheWriteCostUsd
		record.PricingStatus = pricingFacts.PricingStatus
		record.PricingStatusReason = pricingFacts.PricingStatusReason
		record.PricingModel = pricingFacts.PricingModel
		// 非法 media_pricing_json 按 catalog_error 记 0：resolver 已给出 0
		// 金额与状态，usage_missing 只表示计量缺失，故不在此置位。有效模板行
		// 估算 nil = 计量缺失或档位/维度无法结算；设计 §5.2/§7.1 要求显式 0
		// 成本 + usage_missing，不能留 NULL。legacy 行保持原 NULL 口径。
		if !mediaPricingInvalid && mediaPriced && record.CostUsd == nil {
			zero := 0.0
			record.CostUsd = &zero
			record.UsageMissing = true
		}
	}
	stream := input.Stream
	record.Stream = &stream
	statusCode := input.StatusCode
	record.StatusCode = &statusCode
	if input.FirstTokenMs != nil {
		firstTokenMs := int(*input.FirstTokenMs)
		record.FirstTokenMs = &firstTokenMs
	}
	// DurationMs 口径：显式传 CompletedAtMs 时精确透传（completedAt -
	// startedAt）；未传时兜底取完成收尾观测时刻——本函数只在 finalize（流/
	// 响应转发完成或终止后）被调用，收尾时刻 ≈ 同一次 HTTP 完成时刻，对齐
	// Node httpCompletion.wait 的 completedAtMs 语义与架构总览"总耗时截止到
	// 同一次 HTTP 完成"契约；gatewayresponse 生产构造点不传 CompletedAtMs，
	// StartedAtMs 均由 chain 层注入（UnixMilli，时钟同源）。
	completedAtMs := input.CompletedAtMs
	if completedAtMs == nil {
		now := time.Now().UnixMilli()
		completedAtMs = &now
	}
	durationMs := int(*completedAtMs - input.StartedAtMs)
	// Node `Math.max(0, completedAt - startedAt)`：时钟回拨等负值夹取为 0。
	if durationMs < 0 {
		durationMs = 0
	}
	record.DurationMs = &durationMs
	if err := u.recorder.EnqueueUsageRecord(context.Background(), record); err != nil {
		// 计费用量记录入队失败 = 整条丢失（缓冲满 + spool 写盘失败路径），
		// 不允许静默：按采样告警（前 10 条逐条、之后每 100 条一条）。
		u.recordEnqueueFailureSampled(record.TraceID, record.AccountID, err.Error())
	}
}

// applyUsageAccountScope 把账户视图携带的 usage scope 投影到记录（对齐
// usageModelAccountOf 的 UsageAccessFields 投影面；非 OpenAIAccountView 的
// 测试实现保持零值，归一化按缺失 scope 清空 accountId，与 Node 行为一致）。
//
// 超级分组设计 §4.2（按账号所属组记账）：账号 BoundGroupID 非空时，该尝试记
// 录的 GroupID 与访问五元组（GroupOwnerSystemAccountID / GroupAccessType /
// GroupAuthorizationID / SourceType / SourceTeamID）整体取账号自带值——账号
// 按组加载时已由该组 groupAccess 填充（chain_accounts_secret.go），整体替换
// 而非只改 GroupID，避免“组 ID 属账号组、五元组属窗口组”的混合记录。为空
// 保持现状（UsageContext 优先，firstNonEmpty）。存量模式账号 BoundGroupID
// 为空或等于窗口组，行为不变。
func applyUsageAccountScope(record *gatewayusage.UsageRecordInput, account gatewayresponse.AccountView) {
	if account == nil {
		return
	}
	record.AccountID = account.GetID()
	view, ok := account.(gatewayresponse.OpenAIAccountView)
	if !ok {
		return
	}
	secret := view.Account
	record.AccountOwnerSystemAccountID = secret.AccountOwnerSystemAccountID
	record.AccountAccessType = secret.AccountAccessType
	record.AccountAuthorizationID = derefString(secret.AccountAuthorizationID)
	record.AccountAuthorizationSourceType = derefString(secret.AccountAuthorizationSourceType)
	record.AccountAuthorizationSourceTeamID = derefString(secret.AccountAuthorizationSourceTeamID)
	if secret.BoundGroupID != nil && *secret.BoundGroupID != "" {
		// 超级分组目标：groupId 记实际成员组，routeGroupId 保留路由目标
		// （超级分组），设计 §4.3。
		if record.RouteGroupID == "" {
			record.RouteGroupID = record.GroupID
		}
		record.GroupID = *secret.BoundGroupID
		record.GroupOwnerSystemAccountID = secret.GroupOwnerSystemAccountID
		record.GroupAccessType = secret.GroupAccessType
		record.GroupAuthorizationID = derefString(secret.GroupAuthorizationID)
		record.GroupAuthorizationSourceType = derefString(secret.GroupAuthorizationSourceType)
		record.GroupAuthorizationSourceTeamID = derefString(secret.GroupAuthorizationSourceTeamID)
		return
	}
	record.GroupOwnerSystemAccountID = firstNonEmptyChainUsage(record.GroupOwnerSystemAccountID, secret.GroupOwnerSystemAccountID)
	record.GroupAccessType = firstNonEmptyChainUsage(record.GroupAccessType, secret.GroupAccessType)
	record.GroupAuthorizationID = firstNonEmptyChainUsage(record.GroupAuthorizationID, derefString(secret.GroupAuthorizationID))
	record.GroupAuthorizationSourceType = firstNonEmptyChainUsage(record.GroupAuthorizationSourceType, derefString(secret.GroupAuthorizationSourceType))
	record.GroupAuthorizationSourceTeamID = firstNonEmptyChainUsage(record.GroupAuthorizationSourceTeamID, derefString(secret.GroupAuthorizationSourceTeamID))
}

// chainCatalogSystemAccountID 对齐 internal/gatewayusage/audit_capture.go
// auditModelAccounting 的 catalogSystemAccountID 取法：定价目录定位优先取账
// 号视图（OpenAIAccountView）的 AccountOwnerSystemAccountID，为空或非该视图
// 实现时回退 usage context 的 SystemAccountID。
func chainCatalogSystemAccountID(account gatewayresponse.AccountView, fallback string) string {
	if account == nil {
		return fallback
	}
	view, ok := account.(gatewayresponse.OpenAIAccountView)
	if !ok {
		return fallback
	}
	return firstNonEmptyChainUsage(view.Account.AccountOwnerSystemAccountID, fallback)
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func firstNonEmptyChainUsage(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (u *chainFinalizationUsage) RecordFailedUpstreamAttempt(input gatewayresponse.FailedAttemptInput) {
	if u.recorder == nil {
		return
	}
	// 失败尝试同样做账号模型映射记账（Node recordFailedUpstreamAttempt 经
	// accountUsageModelAccounting）：请求模型取构造点注入值，family 取注入的
	// 运行时同源值，否则映射后上游模型名在失败行丢失。
	accounting := u.finalizationModelAccounting(input.Account, u.requestedModel)
	// provider 身份与 usage_semantic 与成功路径同源：vendor 身份账号视图优先
	// 回落 usage context（UsageRecordInput.ProviderCode 现承载 vendor 值），
	// 语义按账号协议档案解析（openai/anthropic/gemini）。
	providerCode, providerProtocolProfileID := finalizationAccountProviderOf(input.Account)
	providerCode = firstNonEmptyChainUsage(providerCode, input.UsageContext.ProviderCode)
	pricingModel := u.resolveFinalizationPricingModel(
		providerCode,
		chainCatalogSystemAccountID(input.Account, input.UsageContext.SystemAccountID),
		accounting.upstreamModel,
	)
	modelMappingApplied := accounting.modelMappingApplied
	record := gatewayusage.UsageRecordInput{
		TraceID:         input.UsageContext.TraceID,
		TrafficSource:   "gateway",
		ClientIP:        input.UsageContext.ClientIP,
		SystemAccountID: input.UsageContext.SystemAccountID,
		APIKeyID:        input.UsageContext.APIKeyID,
		GroupID:         input.UsageContext.GroupID,
		// 压缩期望随请求级上下文直传（与完成路径同源）。
		CompactionExpected: u.compactionExpected,
		// 安全策略事实随请求级状态直传（与完成路径同源，安全策略设计 §8）。
		SecurityPolicyApplied: u.securityPolicyApplied,
		PIIHits:               u.piiHits,
		Endpoint:              input.UsageContext.Endpoint,
		ProviderCode:          providerCode,
		// 账号视图协议档案 id（Node input.account.providerProtocolProfileId）。
		ProviderProtocolProfileID: providerProtocolProfileID,
		UsageSemantic:             finalizationUsageSemanticOf(input.Account),
		Success:                   false,
		ErrorCode:                 "upstream_retryable_error",
		ErrorMessage:              input.ErrorMessage,
		// 失败归因：input.FailedAttemptInput 自带 FailureAttribution，缺省时
		// 由服务层归因推断兜底（与成功路径的 account_upstream 缺省不同源）。
		FailureAttribution: input.FailureAttribution,
		CreatedAt:          time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		// scope 完整性五元组，与成功路径同规则。
		GroupOwnerSystemAccountID:      input.UsageContext.GroupOwnerSystemAccountID,
		GroupAccessType:                input.UsageContext.GroupAccessType,
		GroupAuthorizationID:           input.UsageContext.GroupAuthorizationID,
		GroupAuthorizationSourceType:   input.UsageContext.GroupAuthorizationSourceType,
		GroupAuthorizationSourceTeamID: input.UsageContext.GroupAuthorizationSourceTeamID,
		Model:                          u.requestedModel,
		// 模型映射记账六字段（与成功路径同源）。
		UpstreamModel:          accounting.upstreamModel,
		PricingModel:           pricingModel,
		ModelMappingApplied:    &modelMappingApplied,
		ModelMappingSource:     accounting.modelMappingSource,
		ModelMatchMode:         accounting.modelMatchMode,
		SourceEndpointFamily:   accounting.sourceEndpointFamily,
		UpstreamEndpointFamily: accounting.upstreamEndpointFamily,
		// 服务层级/推理档位直传 usage context（与成功路径 records.ts 同源）。
		RequestedServiceTier:     input.UsageContext.RequestedServiceTier,
		EffectiveServiceTier:     input.UsageContext.EffectiveServiceTier,
		RequestedReasoningEffort: input.UsageContext.RequestedReasoningEffort,
		EffectiveReasoningEffort: input.UsageContext.EffectiveReasoningEffort,
	}
	applyUsageAccountScope(&record, input.Account)
	if input.StatusCode != nil {
		statusCode := *input.StatusCode
		record.StatusCode = &statusCode
	}
	if err := u.recorder.EnqueueUsageRecord(context.Background(), record); err != nil {
		// 失败尝试记账入队失败同样是整条丢失，采样告警对齐成功路径。
		u.recordEnqueueFailureSampled(record.TraceID, record.AccountID, err.Error())
	}
}

// usageModelAccountOf projects the dispatch candidate into the usage account
// view (identity + usage scope + protocol profile + model mappings). The
// mapping rows travel with the account so the usage model resolver
// (usageModelResolverAdapter, chain_ports.go) can resolve the upstream model
// through gatewayopenai.ResolveAccountModelMapping——2026-09-20 收口：此前
// 投影丢 ModelMappings，映射后上游模型名在记账侧丢失。ProviderCode 投影位现
// 承载 vendor 身份（供应商与上游协议面重构设计 §1.1/§2.1 切片；字段名随
// internal/gatewayusage 契约保留，值源取 VendorCode），usage 语义分派
// （anthropic/gemini/hybrid 词表）同键消费。
func usageModelAccountOf(account gatewaydispatch.AccountCandidate) gatewayusage.UsageModelAccount {
	out := gatewayusage.UsageModelAccount{
		ID:                        account.ID,
		Name:                      account.Name,
		ProviderCode:              account.VendorCode,
		ProviderProtocolProfileID: account.ProviderProtocolProfileID,
		UsageAccess: gatewayusage.UsageAccessFields{
			AccountOwnerSystemAccountID:      account.AccountOwnerSystemAccountID,
			GroupOwnerSystemAccountID:        account.GroupOwnerSystemAccountID,
			AccountAccessType:                account.AccountAccessType,
			GroupAccessType:                  account.GroupAccessType,
			AccountAuthorizationID:           deref(account.AccountAuthorizationID),
			AccountAuthorizationSourceType:   deref(account.AccountAuthorizationSourceType),
			AccountAuthorizationSourceTeamID: deref(account.AccountAuthorizationSourceTeamID),
			GroupAuthorizationID:             deref(account.GroupAuthorizationID),
			GroupAuthorizationSourceType:     deref(account.GroupAuthorizationSourceType),
			GroupAuthorizationSourceTeamID:   deref(account.GroupAuthorizationSourceTeamID),
		},
		Profile: &gatewayusage.ProviderProtocolProfile{
			// ProviderCode 投影位承载 vendor 身份（与上方 UsageModelAccount 同
			// 值源）；ProtocolCode/ProfileID 维持账户行既有列。
			ProviderCode:    account.VendorCode,
			ProtocolCode:    account.ProtocolCode,
			ProtocolVersion: account.ProtocolVersion,
			ProfileID:       account.ProviderProtocolProfileID,
		},
	}
	// 支持项投影（自定义模型与模型映射设计 §5.1/§6.4）：exact 与 prefix 带
	// 星模式分组携带，记账解析与派发构造共享 §6.4 同一入口（精确直连优先于
	// 映射，直连不误记 ModelMappingApplied）。
	out.SupportedModels = append([]string(nil), account.SupportedModels...)
	out.SupportedPatterns = append([]string(nil), account.SupportedPatterns...)
	// 缓存侧映射行（Enabled bool / RuntimeSource *string）投影为运行态形状
	// （Enabled *bool，nil 视为启用；映射源与目标支持项的模式字段随行投影）。
	if len(account.ModelMappings) > 0 {
		out.ModelMappings = make([]gatewayopenai.AccountModelMapping, 0, len(account.ModelMappings))
		for _, mapping := range account.ModelMappings {
			enabled := mapping.Enabled
			projected := gatewayopenai.AccountModelMapping{
				SourceModel:            mapping.SourceModel,
				SourceMatchMode:        mapping.SourceMatchMode,
				SourceEndpointFamily:   mapping.SourceEndpointFamily,
				UpstreamModel:          mapping.UpstreamModel,
				UpstreamMatchMode:      mapping.UpstreamMatchMode,
				UpstreamEndpointFamily: mapping.UpstreamEndpointFamily,
				Enabled:                &enabled,
			}
			if mapping.RuntimeSource != nil {
				projected.RuntimeSource = *mapping.RuntimeSource
			}
			if mapping.RuntimeRouteRuleID != nil {
				projected.RuntimeRouteRuleID = *mapping.RuntimeRouteRuleID
			}
			out.ModelMappings = append(out.ModelMappings, projected)
		}
	}
	if account.ProxyURL != nil {
		out.ProxyURL = *account.ProxyURL
	}
	return out
}

func headersAnyOf(headers map[string]string) map[string]any {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]any, len(headers))
	for key, value := range headers {
		out[key] = value
	}
	return out
}

func requestModelHintOf(req *gatewaypreauth.GatewayRequest) string {
	if req == nil {
		return ""
	}
	if model, ok := gatewaypreauth.RequestModel(req); ok {
		return model
	}
	return ""
}

// ---------------------------------------------------------------------------
// usage record id factory
// ---------------------------------------------------------------------------

// usageDefaultUsageShardCount mirrors the jobs usagewriter
// DefaultUsageShardCount（JUHE_AI_USAGE_SHARD_COUNT 默认 16）。三项目基线
// 禁止 gateway 进程 import jobs 模块，故 shard-id 格式在此按
// generateUsageRecordId 契约复制实现，单测对照 jobs 契约防漂移。分片 id
// 只影响同 id 行的路由映射（drain → writer 按 id 前缀 parse 路由），与
// jobs 侧配置的 ShardCount 不一致时仍保证 id→文件 的确定性。
const usageDefaultUsageShardCount = 16

// usageShardRecordIDFactory implements gatewayusage.UsageRecordIDFactory:
// `usage_<bucketDateKey>_sNN_<unixmilli>_<entropy sanitized to 24>`
// (storage/usage-record-shards.ts generateUsageRecordId)。G17 port 声明把
// shard-id 格式留在 writer slice；组合根在无 Redis 交接路径上需要本进程
// 生成稳定 id（spool 记录缺 id 会被 jobs drain 判损坏），因此此处复制该
// 格式，使 spool 记录与 Redis 队列路径的记录 id 同构。
type usageShardRecordIDFactory struct {
	// now 注入时间源（单测确定性）；nil 回落 wall clock。
	now func() time.Time
}

// GenerateUsageRecordID implements gatewayusage.UsageRecordIDFactory.
// createdAt 已由 NormalizeUsageRecordInput 校验为 RFC3339 instant；解析
// 失败时回落当前时间 bucket，保持 id 可路由（与 jobs idFactory 兜底分支
// 同形）。
func (f usageShardRecordIDFactory) GenerateUsageRecordID(createdAt string) string {
	now := f.now
	if now == nil {
		now = time.Now
	}
	bucket, err := usageBucketDateKey(createdAt)
	if err != nil {
		bucket = now().UTC().Format("20060102")
	}
	entropy := usageRecordEntropyUUID()
	shardID := usageStableHash(entropy) % usageDefaultUsageShardCount
	return fmt.Sprintf("usage_%s_s%02d_%d_%s", bucket, shardID, now().UnixMilli(), usageSanitizeShardEntropy(entropy))
}

// usageBucketDateKey mirrors bucketDateKeyFromIso: YYYYMMDD in UTC from an
// RFC3339 instant.
func usageBucketDateKey(createdAt string) (string, error) {
	parsed, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return "", err
	}
	return parsed.UTC().Format("20060102"), nil
}

// usageRecordEntropyUUID 生成随机 entropy（RFC 4122 v4 同形的 hex 段）。
// 随机源失败属环境级异常：回落纳秒时间熵，保持 id 唯一性与可路由性。
func usageRecordEntropyUUID() string {
	bytes := make([]byte, 16)
	if _, err := crand.Read(bytes); err != nil {
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return hex.EncodeToString(bytes)
}

// usageSanitizeShardEntropy mirrors entropy.replace(/[^a-zA-Z0-9]/g,
// ”).slice(0, 24).
func usageSanitizeShardEntropy(entropy string) string {
	var builder strings.Builder
	for _, r := range entropy {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			builder.WriteRune(r)
			if builder.Len() >= 24 {
				break
			}
		}
	}
	return builder.String()
}

// usageStableHash mirrors stableShardId 的 FNV-1a 32-bit（与 jobs
// usagewriter.StableHash 同式，ASCII 输入逐字节一致）。
func usageStableHash(value string) int {
	hash := uint32(2166136261)
	for index := 0; index < len(value); index++ {
		hash ^= uint32(value[index])
		hash *= 16777619
	}
	return int(hash)
}

// chainUsageLegacyVolcengineSyncTTS 判定请求是否 legacy volcengine 同步 TTS
// （1.0 非流式模型）：旧口径只认响应顶层 duration，缺失即 usage_missing，
// 不落字符。统一模板行不走本判定。
func chainUsageLegacyVolcengineSyncTTS(input gatewayresponse.CompletedAttemptInput) bool {
	if !gatewaymedia.IsSpeechPath(input.UsageContext.Endpoint) || input.Account == nil {
		return false
	}
	if strings.ToLower(strings.TrimSpace(input.Account.GetProviderCode())) != "volcengine" {
		return false
	}
	return input.RequestedModel == "" || !gatewaymedia.IsVolcengineTTSStreamModel(input.RequestedModel)
}

// chainUsageLegacyAudioSecondsEligible 判定 legacy（无 media_pricing_json）
// 音频行是否允许使用 AudioInputSeconds 计费。只保留统一媒体计费上线前的
// 两条既有上游时长口径：
//   - 同步 TTS：仅 volcengine 1.0（seed-audio-1.0/doubao-tts）顶层 duration；
//     minimax audio_length、2.0 流式面与网关解析/字符估算秒数均不进入；
//   - STT：上游 verbose_json duration，且响应无 token usage（有 token 时
//     沿用既有 token 计费，避免 token+秒双计）。
//
// 统一媒体模板行不走本判定（mediaPriced=true 直接使用最佳来源秒数）。
func chainUsageLegacyAudioSecondsEligible(input gatewayresponse.CompletedAttemptInput) bool {
	// legacy 只消费上游回报的时长事实；网关解析/字符估算/minimax
	// audio_length 都是统一模板新增量，不得进入 legacy 行（避免与字符或
	// token 行双重计费）。
	if input.Usage.AudioInputSeconds == nil || input.Usage.QuantitySource != "upstream" {
		return false
	}
	endpoint := input.UsageContext.Endpoint
	if gatewaymedia.IsTranscriptionPath(endpoint) {
		return input.Usage.InputTokens == nil && input.Usage.OutputTokens == nil
	}
	return chainUsageLegacyVolcengineSyncTTS(input)
}
