package gatewayresponse

import (
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
)

// 流式管道日志接缝：Node 的 getRequestLogger() 的 Debug/Info/Warn 面。
type StreamLogger interface {
	Debug(event string, fields map[string]any, message string)
	Info(event string, fields map[string]any, message string)
	Warn(event string, fields map[string]any, message string)
}

type nopStreamLogger struct{}

func (nopStreamLogger) Debug(string, map[string]any, string) {}
func (nopStreamLogger) Info(string, map[string]any, string)  {}
func (nopStreamLogger) Warn(string, map[string]any, string)  {}

// identityStreamLogger 在管道日志 fields 上统一注入请求身份线索
// （traceId / accountId；空值省略键）。克隆后注入，不改写调用方的 map；
// 未设置任何线索时不注入。仅日志增强，不影响事件名与消息。
type identityStreamLogger struct {
	inner     StreamLogger
	traceID   string
	accountID string
}

func (l identityStreamLogger) withIdentity(fields map[string]any) map[string]any {
	if l.traceID == "" && l.accountID == "" {
		return fields
	}
	out := make(map[string]any, len(fields)+2)
	for key, value := range fields {
		out[key] = value
	}
	if l.traceID != "" {
		out["traceId"] = l.traceID
	}
	if l.accountID != "" {
		out["accountId"] = l.accountID
	}
	return out
}

func (l identityStreamLogger) Debug(event string, fields map[string]any, message string) {
	l.inner.Debug(event, l.withIdentity(fields), message)
}

func (l identityStreamLogger) Info(event string, fields map[string]any, message string) {
	l.inner.Info(event, l.withIdentity(fields), message)
}

func (l identityStreamLogger) Warn(event string, fields map[string]any, message string) {
	l.inner.Warn(event, l.withIdentity(fields), message)
}

// StreamFailureContext 对齐 StreamFailureContext。
type StreamFailureContext struct {
	DownstreamBytesWritten int64
	OutputReceived         bool
	// ProtocolFailureEventReceived 三态：Set=false 表示 Node undefined。
	ProtocolFailureEventReceived    bool
	ProtocolFailureEventReceivedSet bool
	AvailabilityProbeEligible       bool
	AvailabilityProbeEligibleSet    bool
}

// IncompleteClientAbortContext 对齐 IncompleteClientAbortContext。
type IncompleteClientAbortContext struct {
	StreamFailureContext
	SemanticCommitted bool
	TerminalReceived  bool
	FailedReceived    bool
	ParserSkipped     bool
}

// FirstByteDeadlineInput 对齐 FirstByteDeadlineDecisionInput。
type FirstByteDeadlineInput struct {
	ElapsedMs int64
	TimeoutMs int64
	Transport string // 'stream' | 'non_stream'
}

// FirstByteDeadlineAction 对齐 FirstByteDeadlineAction。
type FirstByteDeadlineAction string

const (
	FirstByteDeadlineContinue FirstByteDeadlineAction = "continue"
	FirstByteDeadlineAbort    FirstByteDeadlineAction = "abort"
)

// FirstByteDeadlineHandler 对齐 FirstByteDeadlineHandler；error 对齐 handler
// throw（decisionError 语义）。
type FirstByteDeadlineHandler func(input FirstByteDeadlineInput) (FirstByteDeadlineAction, error)

// StreamInterceptorSseResult 对齐 ResponseInspectionSseResult（含完整决策）。
type StreamInterceptorSseResult struct {
	Chunks       [][]byte
	Intercepted  *ResponseInspectionDecision
	Observations []ResponseInspectionDecision
	// PassthroughUpstreamFailure 对齐同名字段（Codex cyber_policy 透传）。
	PassthroughUpstreamFailure bool
	PendingEvent               bool
	ParserSkipped              bool
}

// StreamInterceptor 对齐 pipeUpstreamStream 消费的检查拦截器面。
type StreamInterceptor interface {
	PushChunk(chunk []byte) StreamInterceptorSseResult
	FlushPendingOnEOF() StreamInterceptorSseResult
	MarkDownstreamWrite()
}

// StreamDriver 是流管道消费的协议驱动视图（G02-G04 装配面）。
type StreamDriver interface {
	// ClientErrorProtocol 对齐 protocolDriver.clientErrorProtocol。
	ClientErrorProtocol() string
	// NewStreamInspector 对齐 createStreamInspector。
	NewStreamInspector() gatewayproto.StreamInspector
	// ResponseInspectionEndpointFamily 对齐 responseInspectionEndpointFamily。
	ResponseInspectionEndpointFamily(family gatewayproto.ResponseEndpointFamily) gatewayproto.ResponseEndpointFamily
	// SSEResponseInspectionFailureEvent 对齐 sseResponseInspectionFailureEvent；
	// 'none' 时检查拦截器不构建失败事件。
	SSEResponseInspectionFailureEvent() string
	// DrainForKeepAliveAfterTerminal 对齐 drainForKeepAliveAfterTerminal。
	DrainForKeepAliveAfterTerminal() bool
}

// StreamDownstream 是下游响应视图：GatewayResponseWriter + destroyed/interrupt。
type StreamDownstream struct {
	Res gatewaypreauth.GatewayResponseWriter
	// Destroyed 对齐 res.destroyed；nil 恒为 false。
	Destroyed func() bool
	// Interrupt 对齐 destroyResponseForUpstreamBodyError(res)：标记强制关闭并
	// 中断下游连接；nil 时仅记录内部状态。
	Interrupt func()
	// WritableEndedOverride 在 Res 非 *gatewaypreauth.TrackingWriter 时提供
	// res.writableEnded；nil 时回退 TrackingWriter（若有）。
	WritableEndedOverride func() bool
}

// WritableEnded 返回 res.writableEnded 语义值。
func (d StreamDownstream) WritableEnded() bool {
	if d.WritableEndedOverride != nil {
		return d.WritableEndedOverride()
	}
	if tracking, ok := d.Res.(*gatewaypreauth.TrackingWriter); ok {
		return tracking.WritableEnded()
	}
	return false
}

// DestroyedNow 返回 res.destroyed 语义值。
func (d StreamDownstream) DestroyedNow() bool {
	if d.Destroyed != nil {
		return d.Destroyed()
	}
	return false
}

// InterruptNow 执行强制下游关闭。
func (d StreamDownstream) InterruptNow() {
	if d.Interrupt != nil {
		d.Interrupt()
	}
}

// End 转发 TrackingWriter 的 res.end() 语义（非 TrackingWriter 时为 no-op）。
func (d StreamDownstream) End() {
	if tracking, ok := d.Res.(*gatewaypreauth.TrackingWriter); ok {
		tracking.End()
	}
}

// FlushGateway 对 GatewayResponseWriter 做类型断言后 flush（SSE 旁路）。
func FlushGateway(res gatewaypreauth.GatewayResponseWriter) {
	if flusher, ok := res.(interface{ Flush() }); ok {
		flusher.Flush()
	}
}

// StreamObservation 由调用方为每次尝试单独创建，管道返回后再按重试决定发布。
// 请求起点仅用于观测，不参与首字预算和用量计时。未见明确协议终态时留空。
type StreamObservation struct {
	RequestStartedAtMs      int64
	ProtocolTerminalOutcome string
	Interrupted             bool // 非客户端取消的中断，即便兼容收尾仍返回 Completed。
	FirstOutputMs           *int64
	DownstreamFirstWriteMs  *int64
	DownstreamWriteMs       int64
	DownstreamMaxWriteMs    int64
}

func (o *StreamObservation) recordWrite(finished, duration int64, bodyWritten bool) {
	o.DownstreamWriteMs += duration
	o.DownstreamMaxWriteMs = max(o.DownstreamMaxWriteMs, duration)
	if bodyWritten && o.DownstreamFirstWriteMs == nil {
		o.DownstreamFirstWriteMs = int64PtrOf(max(0, finished-o.RequestStartedAtMs))
	}
}

// StreamPipeOptions 对齐 StreamPipeOptions。
type StreamPipeOptions struct {
	// TraceID / AccountID 是可选请求身份线索：由调用方从 usage context /
	// 账户视图填入，仅注入管道日志 fields（空值省略键，不参与任何管道行为、
	// 回调语义与数据流）。
	TraceID                   string
	AccountID                 string
	ClientRetryEnabled        bool
	InterpretProtocolFailures bool // 默认 true（构造时取反入参）
	// InterpretProtocolFailuresSet=false 表示调用方未显式传 false。
	InterpretProtocolFailuresSet bool
	OnFirstOutput                func()
	StreamObservation            *StreamObservation
	CaptureSuccessPayloads       bool // 默认 true
	// CaptureSuccessPayloadsSet=false 表示调用方未显式传 false。
	CaptureSuccessPayloadsSet             bool
	RetryBeforeDownstreamWriteUntilOutput bool
	ResponseInspectionPolicies            []RuntimeResponseInspectionPolicy
	ResponseInspectionContext             *ResponseInspectionRuntimeContext
	DownstreamProtocol                    string
	ResponseProtocol                      string
	EndpointFamily                        gatewayproto.ResponseEndpointFamily
	FirstByteTimeoutMs                    *int64
	FirstByteDeadlineMs                   *int64
	ResponsePrecommitDeadlineAtMs         *int64
	OnFirstByteDeadline                   FirstByteDeadlineHandler
	OnFirstByteDeadlineSuperseded         func()
	PrepareDownstream                     func()
	BeforeDownstreamCommit                func(responseResourceId string) error
	TransformUpstreamChunk                func(chunk []byte) [][]byte
	FlushTransformedUpstreamChunks        func() [][]byte
	DownstreamCommitState                 *DownstreamCommitState
	OnIncompleteClientAbort               func(context IncompleteClientAbortContext) error
	// Driver 缺省为 openai 视图（Node responseProtocol ?? 'openai_v1'）。
	Driver      StreamDriver
	Interceptor StreamInterceptor
	Logger      StreamLogger
	// SuppressGatewayInjectedUsageChunk 置位时（网关在出站 body 注入了
	// stream_options.include_usage、客户端未显式要求，见
	// gatewayInjectedChatStreamUsage），写下游前剥除 usage-only SSE data 帧
	//（choices 空数组 + usage 非空对象）：inspector 仍消费原始分片（计量提取
	// 照常），仅下游字节不含该帧。客户端显式要求 include_usage 的流不置位，
	// chunk 照旧透传。
	SuppressGatewayInjectedUsageChunk bool
	// PreCommitReplayWindowDisabled 是受限重放窗口的资格排除面（流式提交边界
	// 受限重放与异常终局处置设计 §3.1 窗口资格）：缺省启用（文本主路径），
	// 调度层对媒体域请求、桥接流（下游协议 messages_sse / gemini 系 / responses
	// 桥回转）与 x-juhe-ai-purpose: chat_web_search 副作用子调用显式置位——
	// 排除面保持「首个语义事件即提交」的现状行为。窗口参数为包内常量
	//（StreamReplayWindowMaxBytes / StreamReplayWindowTimeoutMs），不设开关。
	PreCommitReplayWindowDisabled bool
	// NowMs 注入时钟（Date.now 等价物）；nil 用真实时间。
	NowMs func() int64
}

// PipeUpstreamStreamInput 对齐 pipeUpstreamStream 的位置参数。
type PipeUpstreamStreamInput struct {
	UpstreamBody        UpstreamBody
	Downstream          StreamDownstream
	TimeoutProfile      TimeoutProfile
	StartedAtMs         int64
	HandleStreamFailure func(message string, errorCode string, context StreamFailureContext) error
	// Signal 对齐 AbortSignal：取消即客户端断开/请求中止。
	Signal interface {
		Done() <-chan struct{}
		Err() error
	}
	Options StreamPipeOptions
}

// PipeUpstreamStream 对齐 pipeUpstreamStream。
func PipeUpstreamStream(input PipeUpstreamStreamInput) (StreamPipeResult, error) {
	// Body 所有权收口（Node for-await 的 return() 语义）：管道返回的所有路径
	// —— 客户端断开 abort、response precommit deadline、一般 pipe 错误、
	// HandleStreamFailure 回调错误早退与 panic 面 —— 统一关闭上游体。
	// 传输层 slotReleasingBody / ReaderUpstreamBody 的 Close 幂等
	//（release + cancel 恰好一次），与管道内既有显式 Close 重复调用安全。
	if input.UpstreamBody != nil {
		defer input.UpstreamBody.Close()
	}
	pipe := newStreamPipe(input)
	return pipe.run()
}

func defaultNowMs() int64 { return time.Now().UnixMilli() }
