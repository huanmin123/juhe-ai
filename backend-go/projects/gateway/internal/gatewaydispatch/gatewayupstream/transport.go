package gatewayupstream

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-platform/safego"
	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// Upstream HTTP transport, migrated from upstream/request.ts over
// shared/platform/upstreamhttp. SSE / streaming semantics mirror the Node
// implementation: the response body streams chunk-by-chunk to the caller,
// decode-on-read for content-encoding, and the request/response timers only
// cover the phase before the first response header (Node clears
// requestTimeout / firstByteDeadlineTimer on response). Stream idle timeouts
// after headers are enforced by ReadStreamChunkWithIdleTimeout in the
// forwarding loop, exactly like the Node stream pipeline.

// GatewayUpstreamResponse mirrors GatewayUpstreamResponse. The Node
// AsyncIterable body + slot release becomes an io.ReadCloser whose Close
// releases the global concurrency slot (Node releases on end/error/close).
type GatewayUpstreamResponse struct {
	status int
	Header http.Header
	Body   io.ReadCloser
	// Uncompressed 表示 net/http 已自动解压并移除原始编码头。
	Uncompressed bool
}

// Status mirrors response.status.
func (r *GatewayUpstreamResponse) Status() int { return r.status }

// NewGatewayUpstreamResponseForTransform rebuilds an upstream response after a
// cross-protocol bridge response transform (Node replaces the body stream and
// rewrites the headers on the same GatewayUpstreamResponse).
func NewGatewayUpstreamResponseForTransform(status int, header http.Header, body io.ReadCloser) *GatewayUpstreamResponse {
	return &GatewayUpstreamResponse{status: status, Header: header, Body: body}
}

// OK mirrors response.ok.
//
// SSE 形态裁决（V1 维持，归档对照）：非 2xx 上游响应是终态完整响应——即使
// content-type 为 text/event-stream 也走 non-stream 失败面（失败体捕获 /
// return_response / 耗尽 503），不改写为网关 SSE 事件。归档 routes.ts
// shouldHandleAsStream = upstreamResponse.ok && ...（约 1549-1556 行）及其
// 注释明确禁止把 provider 错误体替换为 gateway event。「上游流式响应在输出
// 前失败，请重试」（GatewayStreamClientRetryMessage，归档 responses.ts:190）
// 的 protocol_error_event SSE 写出只属于已提交 SSE 流的失败终态化（归档
// stream.ts / finalization.ts；Go 见 gatewayresponse
// finalizeNonStreamResponseAfterSseHeartbeat 与
// BuildGatewayStreamFailureEventForProtocol），对非 2xx 上游响应不适用；
// 审查小项「非 2xx+SSE 改写 protocol_error_event」据此书面登记为不实现，
// 非流式 V1 裁定即归档 Node 契约。
func (r *GatewayUpstreamResponse) OK() bool { return r.status >= 200 && r.status < 300 }

// ContentType mirrors response.headers.get('content-type').
func (r *GatewayUpstreamResponse) ContentType() string {
	return r.Header.Get("Content-Type")
}

// UpstreamHeaderAccount mirrors UpstreamHeaderAccount.
type UpstreamHeaderAccount struct {
	ID                        string
	APIKey                    string
	ProviderCode              string
	ProviderProtocolProfileID string
	ProtocolCode              string
	ProtocolVersion           string
	Credentials               map[string]any
}

// UpstreamRequestOptions mirrors UpstreamRequestOptions.
type UpstreamRequestOptions struct {
	Method string
	Header http.Header
	Body   []byte
	// ProxyURL mirrors options.proxyUrl ('' = direct).
	ProxyURL string
	// TimeoutMs mirrors options.timeoutMs. Node's request.setTimeout is a
	// socket idle timeout; the Go transport applies it to the header phase
	// (the stream idle phase is enforced by ReadStreamChunkWithIdleTimeout).
	TimeoutMs *int64
	// DisableHeaderSocketTimeout leaves TimeoutMs intact for the body watchdog.
	DisableHeaderSocketTimeout bool
	// RequestTimeoutMs mirrors options.requestTimeoutMs.
	RequestTimeoutMs *int64
	// FirstByteDeadlineMs mirrors options.firstByteDeadlineMs.
	FirstByteDeadlineMs *int64
	// FirstByteDeadlineReport preserves logical-attempt attribution across fallback.
	FirstByteDeadlineReport *DeadlineReport
	// FirstByteDeadlineTransport mirrors options.firstByteDeadlineTransport
	// ('stream' | 'non_stream').
	FirstByteDeadlineTransport string
	// OnFirstByteDeadline mirrors options.onFirstByteDeadline.
	OnFirstByteDeadline FirstByteDeadlineHandler
	// TotalTimeDeadlineMs 是普通路由速度优先总时间兜底截止的档位阈值（设计
	// 6.2/6.3，相对 transport 发起时刻的时长）。与首字 timer 并存互不替代；
	// 只覆盖响应头之前的请求阶段——响应头到达后该 timer 随既有
	// startRequestPhaseTimer 的 responseReceived 守卫失效，body 阶段的到期
	// 观察由 chain 层响应轮 timer 承接。
	TotalTimeDeadlineMs *int64
	// TotalTimeDeadlineReport preserves logical-attempt attribution across fallback.
	TotalTimeDeadlineReport *DeadlineReport
	// OnTotalTimeDeadline 是总时间截止到期决策回调（nil = 默认 Continue，
	// 软观察语义下观测缺席不中止请求）。
	OnTotalTimeDeadline TotalTimeDeadlineHandler
	// PreparationDeadlineAtMs bounds governor, URL-policy and BeforeSend preparation only.
	PreparationDeadlineAtMs *int64
	// ResponsePrecommitDeadlineAtMs is the absolute hard wall during the header phase.
	ResponsePrecommitDeadlineAtMs *int64
	// BeforeSend runs after local transport admission and setup, immediately before timers and dispatch.
	BeforeSend func(context.Context, *UpstreamRequestOptions, int64) error
	// OnPreparationAborted reports a local preparation that never reached BeforeSend.
	OnPreparationAborted func(int64)
	// DisableTimeouts mirrors options.disableTimeouts.
	DisableTimeouts bool
	// Signal mirrors options.signal.
	Signal context.Context
	// Transport mirrors options.transport ('fetch' marker); Go routes both
	// branches through the same pooled client, the field stays for contract
	// parity of the anthropic /messages allowlist.
	Transport string
}

// DeadlineReport separates the remaining timer delay from the logical
// attempt elapsed time and threshold reported to observers and errors.
type DeadlineReport struct {
	ElapsedOffsetMs int64
	TimeoutMs       int64
}

// TotalTimeDeadlineDecisionInput 是总时间截止决策回调的输入（设计 6.3），
// 形状镜像 FirstByteDeadlineDecisionInput；Transport 取该请求的首字
// transport 形态（'stream' | 'non_stream'）。
type TotalTimeDeadlineDecisionInput struct {
	ElapsedMs int64
	TimeoutMs int64
	// Transport is 'stream' | 'non_stream'.
	Transport string
	// 结算范围仅限本次 HTTP 请求，迟到的预留不能覆盖后续尝试。
	OnCutoverResult func(settle func(won bool))
}

// TotalTimeDeadlineHandler 是总时间截止到期决策回调；返回值复用首字截止的
// action 联合（continue = 软观察继续，abort = 销毁请求进入切号通路）。
type TotalTimeDeadlineHandler func(input TotalTimeDeadlineDecisionInput) FirstByteDeadlineAction

// RunTotalTimeDeadlineHandler mirrors RunDeadlineHandler for the total-time
// deadline: the hook runs synchronously inside the deadline goroutine and a
// panic becomes a handler error (request destroyed) instead of crashing.
func RunTotalTimeDeadlineHandler(handler TotalTimeDeadlineHandler, input TotalTimeDeadlineDecisionInput) (action FirstByteDeadlineAction, err error) {
	if handler == nil {
		return FirstByteDeadlineActionContinue, nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			action = ""
			if panicErr, ok := recovered.(error); ok {
				err = panicErr
				return
			}
			err = &DeadlineHandlerPanic{value: recovered}
		}
	}()
	return handler(input), nil
}

// NormalRouteTotalTimeTimeoutError 是普通路由速度优先总时间兜底截止的中止
// 错误（设计 6.6）：与首字的 GatewayFirstByteTimeoutError 分流，引擎仅做
// 策略诊断分类后原样抛给 chain 层 settleDispatchError 消费。
type NormalRouteTotalTimeTimeoutError struct {
	Message   string
	TimeoutMs int64
	// ElapsedMs 是截止时刻相对 transport 发起点的耗时（审计 elapsedMs 口径）。
	ElapsedMs int64
}

func (e *NormalRouteTotalTimeTimeoutError) Error() string { return e.Message }

// Code mirrors the readonly code property.
func (e *NormalRouteTotalTimeTimeoutError) Code() string { return "normal_route_total_time_timeout" }

func newNormalRouteTotalTimeTimeoutError(timeoutMs, elapsedMs int64) *NormalRouteTotalTimeTimeoutError {
	return &NormalRouteTotalTimeTimeoutError{
		Message:   "上游请求 " + strconv.FormatInt(Int64CeilDiv(timeoutMs, 1000), 10) + "s 后仍未完成（总时间截止）",
		TimeoutMs: timeoutMs,
		ElapsedMs: elapsedMs,
	}
}

// IsNormalRouteTotalTimeTimeoutError mirrors the predicate style of
// IsGatewayFirstByteTimeoutError.
func IsNormalRouteTotalTimeTimeoutError(err error) bool {
	var target *NormalRouteTotalTimeTimeoutError
	return errors.As(err, &target)
}

// ConcurrencyGovernor mirrors shared/concurrency-governor.ts
// acquireGlobalConcurrencySlot: the release func must be called exactly once
// the response body is consumed.
type ConcurrencyGovernor interface {
	Acquire(ctx context.Context) (release func(), err error)
}

// NopConcurrencyGovernor is the unlimited default.
type NopConcurrencyGovernor struct{}

// Acquire implements ConcurrencyGovernor.
func (NopConcurrencyGovernor) Acquire(context.Context) (func(), error) { return func() {}, nil }

// UpstreamURLPolicy mirrors shared/upstream-url-policy.ts
// prepareSafeUpstreamRequestUrl. The Go default parses and normalizes the
// URL; SSRF guard enforcement belongs to the platform slice that owns DNS
// resolution policy (UnsafeResolvedUpstreamURLError carries the Node error
// contract).
type UpstreamURLPolicy interface {
	PrepareSafeUpstreamRequestURL(ctx context.Context, rawURL string) (*url.URL, error)
}

// PassthroughUpstreamURLPolicy is the default parse-only policy.
type PassthroughUpstreamURLPolicy struct{}

// PrepareSafeUpstreamRequestURL implements UpstreamURLPolicy.
func (PassthroughUpstreamURLPolicy) PrepareSafeUpstreamRequestURL(_ context.Context, rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	return parsed, nil
}

// TransportDeps carries the injected transport collaborators.
type TransportDeps struct {
	// Governor limits in-flight upstream requests; nil = unlimited.
	Governor ConcurrencyGovernor
	// URLPolicy prepares the safe request URL; nil = parse-only.
	URLPolicy UpstreamURLPolicy
	// ClientPool reuses pooled http clients per proxy; nil = shared client.
	ClientPool *sharedupstreamhttp.ClientPool
	// DialGuard installs the SSRF validated-dial hook on every transport the
	// request uses (D-192/D-146); nil = plain dialing. The composition wires
	// it from the same ResolvedUpstreamURLPolicy that prepares the URL.
	DialGuard *sharedupstreamhttp.DialGuard
}

// RequestUpstream mirrors requestUpstream.
func RequestUpstream(ctx context.Context, upstreamURL string, options UpstreamRequestOptions, deps TransportDeps) (*GatewayUpstreamResponse, error) {
	preparationStartedAt := time.Now()
	preparationFinished := false
	defer func() {
		if !preparationFinished && options.OnPreparationAborted != nil {
			options.OnPreparationAborted(time.Since(preparationStartedAt).Milliseconds())
		}
	}()
	// Local preparation has its own bounded context. It must not become the
	// request/body context after transport admission succeeds.
	signal := options.Signal
	if signal == nil {
		signal = ctx
	}
	prepCtx, prepCancel := context.WithCancel(ctx)
	stopSignal := context.AfterFunc(signal, prepCancel)
	defer stopSignal()
	defer prepCancel()
	if options.PreparationDeadlineAtMs != nil {
		var cancelDeadline context.CancelFunc
		prepCtx, cancelDeadline = context.WithDeadline(prepCtx, time.UnixMilli(*options.PreparationDeadlineAtMs))
		defer cancelDeadline()
	}
	preparationError := func(err error) error {
		if signal.Err() != nil || ctx.Err() != nil {
			return &UpstreamRequestAbortedError{Message: "请求已取消"}
		}
		if options.PreparationDeadlineAtMs != nil && prepCtx.Err() != nil {
			return &GatewayResponsePrecommitDeadlineError{DeadlineAtMs: *options.PreparationDeadlineAtMs}
		}
		return err
	}
	governor := deps.Governor
	if governor == nil {
		governor = NopConcurrencyGovernor{}
	}
	releaseSlot, err := governor.Acquire(prepCtx)
	if err != nil {
		return nil, preparationError(err)
	}
	if err := prepCtx.Err(); err != nil {
		releaseSlot()
		return nil, preparationError(err)
	}
	urlPolicy := deps.URLPolicy
	if urlPolicy == nil {
		urlPolicy = PassthroughUpstreamURLPolicy{}
	}
	safeURL, err := urlPolicy.PrepareSafeUpstreamRequestURL(prepCtx, upstreamURL)
	if err != nil {
		releaseSlot()
		return nil, preparationError(err)
	}
	if err := prepCtx.Err(); err != nil {
		releaseSlot()
		return nil, preparationError(err)
	}
	if signal.Err() != nil {
		releaseSlot()
		return nil, &UpstreamRequestAbortedError{Message: "请求已取消"}
	}

	// requestCtx mirrors the Node request handle: timers destroy it, the
	// signal aborts it, and response headers stop the timers. The cancel is
	// NOT deferred: on success the response body outlives this function
	// (streaming/large bodies read past the transport buffer), so the cancel
	// transfers to the body closer (Node destroys the request handle only at
	// response end, not at headers).
	requestCtx, requestCancel := context.WithCancel(signal)
	// The standard library returns a non-200 CONNECT as a bare reason phrase
	// (or "unknown status code" when the phrase is absent), so the status code
	// is captured by the transport hook before that decision. The observer is
	// request-scoped and inert for every other transport caller.
	proxyConnectObservation := &sharedupstreamhttp.ProxyConnectObservation{}
	requestCtx = sharedupstreamhttp.WithProxyConnectObservation(requestCtx, proxyConnectObservation)

	state := &upstreamRequestState{}

	headers := upstreamRequestHeaders(options.Header, options.Body)
	httpRequest, err := http.NewRequestWithContext(requestCtx, options.Method, safeURL.String(), bodyReader(options.Body))
	if err != nil {
		requestCancel()
		releaseSlot()
		return nil, err
	}
	for name, values := range headers {
		for _, value := range values {
			httpRequest.Header.Add(name, value)
		}
	}

	pool := deps.ClientPool
	var client *http.Client
	if pool != nil {
		client, err = pool.Client(options.ProxyURL, sharedupstreamhttp.TransportOptions{DialGuard: deps.DialGuard})
	} else {
		client, err = sharedupstreamhttp.SharedClient(options.ProxyURL, sharedupstreamhttp.TransportOptions{DialGuard: deps.DialGuard})
	}
	if err != nil {
		requestCancel()
		releaseSlot()
		return nil, err
	}

	preparationFinished = true
	if options.BeforeSend != nil {
		if err := options.BeforeSend(prepCtx, &options, time.Since(preparationStartedAt).Milliseconds()); err != nil {
			requestCancel()
			releaseSlot()
			return nil, err
		}
	}
	stopSignal()
	prepCancel()

	if options.ResponsePrecommitDeadlineAtMs != nil {
		deadline := *options.ResponsePrecommitDeadlineAtMs
		startRequestPhaseTimer(requestCtx, requestCancel, state, deadline-NowMs(), true, func() error {
			return &GatewayResponsePrecommitDeadlineError{DeadlineAtMs: deadline}
		}, nil)
	}
	if !options.DisableTimeouts {
		// requestTimeoutMs mirrors the Node timer cleared on response:
		// `上游请求 ${seconds}s 后仍未返回首个响应`.
		if options.RequestTimeoutMs != nil {
			seconds := Int64CeilDiv(*options.RequestTimeoutMs, 1000)
			startRequestPhaseTimer(requestCtx, requestCancel, state, *options.RequestTimeoutMs, false, func() error {
				return &UpstreamRequestTimeoutError{
					Message: "上游请求 " + strconv.FormatInt(seconds, 10) + "s 后仍未返回首个响应",
				}
			}, nil)
		}
		// firstByteDeadlineMs mirrors the Node deadline timer: the handler
		// decides; only 'abort' destroys the request. A throwing handler
		// destroys the request with the locally-terminated handler error
		// instead (Node request.ts:266-282 .catch ->
		// normalizeFirstByteDeadlineHandlerError).
		if options.FirstByteDeadlineMs != nil {
			deadlineMs := *options.FirstByteDeadlineMs
			deadlineStartedAtMs := NowMs()
			reportedTimeoutMs, elapsedOffsetMs := deadlineMs, int64(0)
			if options.FirstByteDeadlineReport != nil {
				reportedTimeoutMs = options.FirstByteDeadlineReport.TimeoutMs
				elapsedOffsetMs = options.FirstByteDeadlineReport.ElapsedOffsetMs
			}
			startRequestPhaseTimer(requestCtx, requestCancel, state, deadlineMs, true, func() error {
				return &GatewayFirstByteTimeoutError{
					Message:   "上游请求 " + strconv.FormatInt(Int64CeilDiv(reportedTimeoutMs, 1000), 10) + "s 后仍未返回首个响应",
					TimeoutMs: reportedTimeoutMs,
					Source:    FirstByteTimeoutSourceConfiguredDeadline,
				}
			}, func() error {
				action, handlerErr := RunDeadlineHandler(options.OnFirstByteDeadline, FirstByteDeadlineDecisionInput{
					OnCutoverResult: func(fn func(bool)) { state.registerCutover(&state.firstByte, fn) },
					ElapsedMs:       NowMs() - deadlineStartedAtMs + elapsedOffsetMs,
					TimeoutMs:       reportedTimeoutMs,
					Transport:       FirstNonEmpty(options.FirstByteDeadlineTransport, "non_stream"),
				})
				if handlerErr != nil {
					return handlerErr
				}
				if action != FirstByteDeadlineActionAbort {
					return nil // 'continue': the request keeps running
				}
				return &GatewayFirstByteTimeoutError{
					Message:   "上游请求 " + strconv.FormatInt(Int64CeilDiv(reportedTimeoutMs, 1000), 10) + "s 后仍未返回首个响应",
					TimeoutMs: reportedTimeoutMs,
					Source:    FirstByteTimeoutSourceConfiguredDeadline,
				}
			})
		}
		// TimeoutMs applies to the header phase as well.
		if options.TimeoutMs != nil && !options.DisableHeaderSocketTimeout {
			startRequestPhaseTimer(requestCtx, requestCancel, state, *options.TimeoutMs, false, func() error {
				return &UpstreamRequestTimeoutError{Message: "上游请求超时"}
			}, nil)
		}
	}
	// NormalRouteTotalTimeDeadlineMs 是独立的调度层软兜底（设计 6.3），不属
	// 于 lane 硬超时设施：必须放在 DisableTimeouts 块之外——压缩请求
	// DisableTimeouts=true（lane 硬超时全豁免），若被该块短路，压缩档总时间
	// 兜底将整体失效（设计核心场景）。到点先跑决策回调（记慢样本 + 切号裁
	// 决），决策 abort 才销毁请求；abort 生效前二次复查响应头——决策闭包含
	// 多次网络往返，期间上游响应可能已到达，此时改为软观察（慢样本已记），
	// 不得截断可能已向下游转发的响应（设计 6.1 非目标）。响应头到达后由
	// finishHeaderPhase 与中止决策互斥，计时器随 requestCtx
	// 销毁。
	if options.TotalTimeDeadlineMs != nil {
		deadlineMs := *options.TotalTimeDeadlineMs
		deadlineStartedAtMs := NowMs()
		reportedTimeoutMs, elapsedOffsetMs := deadlineMs, int64(0)
		if options.TotalTimeDeadlineReport != nil {
			reportedTimeoutMs = options.TotalTimeDeadlineReport.TimeoutMs
			elapsedOffsetMs = options.TotalTimeDeadlineReport.ElapsedOffsetMs
		}
		startRequestPhaseTimer(requestCtx, requestCancel, state, deadlineMs, true, func() error {
			return newNormalRouteTotalTimeTimeoutError(reportedTimeoutMs, NowMs()-deadlineStartedAtMs+elapsedOffsetMs)
		}, func() error {
			action, handlerErr := RunTotalTimeDeadlineHandler(options.OnTotalTimeDeadline, TotalTimeDeadlineDecisionInput{
				OnCutoverResult: func(fn func(bool)) { state.registerCutover(&state.totalTime, fn) },
				ElapsedMs:       NowMs() - deadlineStartedAtMs + elapsedOffsetMs,
				TimeoutMs:       reportedTimeoutMs,
				Transport:       FirstNonEmpty(options.FirstByteDeadlineTransport, "non_stream"),
			})
			if handlerErr != nil {
				return handlerErr
			}
			if action != FirstByteDeadlineActionAbort {
				return nil // 'continue': the request keeps running
			}
			return newNormalRouteTotalTimeTimeoutError(reportedTimeoutMs, NowMs()-deadlineStartedAtMs+elapsedOffsetMs)
		})
	}

	// Node sets upstreamRequestStarted = true immediately after
	// request.end(); every transport error afterwards is a "started" error.
	upstreamStarted := true
	response, err := client.Do(httpRequest)
	aborted := signal.Err() != nil
	streamBody := err == nil && response != nil && response.StatusCode >= 200 && response.StatusCode < 300 &&
		gatewaypreauth.ShouldHandleOpenAIUpstreamResponseAsStream(response.Header.Get("Content-Type"), options.FirstByteDeadlineTransport == "stream")
	timerErr := state.finishHeaderPhase(aborted, streamBody)
	if err != nil {
		requestCancel()
		releaseSlot()
		if aborted {
			return nil, &UpstreamRequestAbortedError{Message: "请求已取消", UpstreamRequestStarted: true}
		}
		if timerErr != nil {
			return nil, timerErr.requestError()
		}
		proxyFailure, proxyScope := classifyProxyFailure(err, options.ProxyURL, httpRequest.URL.Scheme, proxyConnectObservation.StatusCode())
		normalized := NormalizeTransportError(err)
		if upstreamStarted {
			started := &StartedTransportError{Err: normalized}
			// Go can tell the pre-connection dial phase apart (DNS / TCP dial
			// inside client.Do): the request never reached the upstream. Mark
			// it so the attempt loop keeps candidate exclusion but skips the
			// account-circuit transport accounting (a gateway-side DNS /
			// egress outage must not poison every account's circuit).
			// Proxy link establishment failures (TCP/DNS connect, TLS/SOCKS5
			// handshake, CONNECT rejection) are also pre-upstream and carry
			// their attribution on the same wrapper.
			if IsPreConnectionDialError(err) || proxyFailure.Attributed() {
				return nil, &DialPhaseTransportError{Err: started, ProxyFailure: proxyFailure, ProxyFailureScope: proxyScope}
			}
			return nil, started
		}
		return nil, normalized
	}
	if timerErr != nil {
		// The timer won while client.Do was returning headers. Dispose of the
		// response and preserve the winning timer's error and slot semantics.
		if response.Body != nil {
			_ = response.Body.Close()
		}
		requestCancel()
		releaseSlot()
		if aborted {
			return nil, &UpstreamRequestAbortedError{Message: "请求已取消", UpstreamRequestStarted: true}
		}
		return nil, timerErr.requestError()
	}

	body := response.Body
	if body == nil {
		body = io.NopCloser(strings.NewReader(""))
	}
	// net/http 自动解压时 Body 已包含解码层，不能把其读取错误当成原始网络证据。
	if (response.StatusCode < 200 || response.StatusCode >= 300) && !response.Uncompressed {
		body = &rawFailureResponseBody{ReadCloser: body}
	}
	var decoded io.ReadCloser
	var decodeErr error
	encoding := response.Header.Get("Content-Encoding")
	var deferGzip bool
	if streamBody || response.StatusCode < 200 || response.StatusCode >= 300 {
		deferGzip, decodeErr = planResponseDecode(encoding, streamBody)
	}
	if deferGzip {
		// gzip 初始化会读正文。流式首字截止和正文空闲监控都必须覆盖这次读取。
		decoded = &lazyDecodeBody{body: body, encoding: encoding}
	} else if decodeErr == nil {
		decoded, decodeErr = DecodeUpstreamResponseBody(body, encoding)
	}
	if decodeErr != nil {
		var bodyDecodeErr *StartedBodyTransportError
		if (response.StatusCode < 200 || response.StatusCode >= 300) && ctx.Err() == nil &&
			!errors.Is(decodeErr, context.Canceled) && !errors.Is(decodeErr, context.DeadlineExceeded) && errors.As(decodeErr, &bodyDecodeErr) {
			// 头已到达：解码失败交给失败体读取保留原状态；底层读取证据仍可识别。
			decoded = &failedDecodeBody{ReadCloser: body, err: decodeErr}
		} else {
			_ = body.Close()
			requestCancel()
			releaseSlot()
			// gzip 初始化已经开始读正文，取消时保留物理请求已发出的事实。
			if signal.Err() != nil && errors.Is(decodeErr, context.Canceled) {
				return nil, &UpstreamRequestAbortedError{Message: "请求已取消", UpstreamRequestStarted: true}
			}
			return nil, decodeErr
		}
	}
	// Node keeps the request handle alive for the whole response stream and
	// destroys it at response end: the cancel moves into the body closer. The
	// response-body idle watch starts here, mirroring the Node socket timer
	// that stays armed after the response headers arrive.
	bodyIdleWatch := time.Duration(0)
	if !options.DisableTimeouts {
		watchMs := int64(120_000) // Node: options.timeoutMs ?? 120000
		if options.TimeoutMs != nil {
			watchMs = *options.TimeoutMs
		}
		bodyIdleWatch = time.Duration(MaxInt64(1, watchMs)) * time.Millisecond
	}
	upstreamBody := newSlotReleasingBodyWithCancel(decoded, releaseSlot, requestCancel, bodyIdleWatch)
	upstreamBody.pauseIdleBetweenReads = streamBody
	upstreamBody.armIdleWatch()
	return &GatewayUpstreamResponse{
		status:       response.StatusCode,
		Header:       response.Header,
		Body:         upstreamBody,
		Uncompressed: response.Uncompressed,
	}, nil
}

// RawResponseBodyReadError 只标记非 2xx 原始 HTTP body 的非 EOF 读取错误。
// 解码层错误不经过此包装，因而不能冒充底层 framing 证据。
type RawResponseBodyReadError struct{ Err error }

func (e *RawResponseBodyReadError) Error() string { return e.Err.Error() }
func (e *RawResponseBodyReadError) Unwrap() error { return e.Err }

type rawFailureResponseBody struct{ io.ReadCloser }

func (b *rawFailureResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		return n, &RawResponseBodyReadError{Err: err}
	}
	return n, err
}

type failedDecodeBody struct {
	io.ReadCloser
	err error
}

func (b *failedDecodeBody) Read([]byte) (int, error) { return 0, b.err }

// 成功流在读任何正文前按解码顺序检查整条链，避免外层 gzip 等待压缩头
// 时遮住内层未知编码。失败响应的未知编码仍交给原同步解码路径。
func planResponseDecode(contentEncoding string, streamBody bool) (bool, error) {
	hasGzip := false
	encodings := ParseContentEncodings(contentEncoding)
	for i := len(encodings) - 1; i >= 0; i-- {
		switch encodings[i] {
		case "gzip", "x-gzip":
			hasGzip = true
		case "identity", "br", "deflate", "x-deflate":
		default:
			if streamBody {
				return false, unsupportedResponseEncoding(encodings[i])
			}
			return false, nil
		}
	}
	return hasGzip, nil
}

func unsupportedResponseEncoding(encoding string) error {
	return &UnsupportedUpstreamResponseEncodingError{Message: "不支持的上游响应压缩编码: " + encoding}
}

// lazyDecodeBody 在首次受监护的 Read 内初始化解码器。
type lazyDecodeBody struct {
	body      io.ReadCloser
	encoding  string
	mu        sync.Mutex
	decoded   io.ReadCloser
	decodeErr error
	closed    bool
}

func (b *lazyDecodeBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, io.ErrClosedPipe
	}
	if b.decoded == nil && b.decodeErr == nil {
		b.decoded, b.decodeErr = DecodeUpstreamResponseBody(b.body, b.encoding)
	}
	if b.decodeErr != nil {
		return 0, b.decodeErr
	}
	return b.decoded.Read(p)
}

func (b *lazyDecodeBody) Close() error {
	// 先关闭原始 HTTP 正文，唤醒阻塞的初始化或 Read。解码器自身的
	// Close 必须与 Read 串行，避免并发访问 gzip/flate 的读取状态。
	err := b.body.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.decoded != nil {
		_ = b.decoded.Close()
	}
	return err
}

// upstreamRequestState is the per-request mirror of the Node closure flags
// (settled / responseReceived / firstByteDeadlineTimer).
type upstreamRequestState struct {
	mu                   sync.Mutex
	headerDone           bool
	firstByteContinues   bool
	timerErr             *upstreamTimerError
	firstByte, totalTime func(won bool)
}

// upstreamTimerError carries the phase-timer failure and whether it is a
// local policy termination (first-byte deadline abort) or a transport-class
// destruction (request/socket timeout).
type upstreamTimerError struct {
	err               error
	locallyTerminated bool
}

func (e *upstreamTimerError) requestError() error {
	if e.locallyTerminated {
		return e.err
	}
	return &StartedTransportError{Err: e.err}
}

// 每个 HTTP 请求的两个截止回调各自持有预留。响应头、传输错误或
// 另一截止已经胜出时，迟到回调只中止自己的预留，不写后续尝试的状态。
func (s *upstreamRequestState) registerCutover(slot *func(bool), settle func(bool)) {
	s.mu.Lock()
	if !s.headerDone && s.timerErr == nil {
		*slot = settle
		s.mu.Unlock()
		return
	}
	continued := slot == &s.firstByte && s.firstByteContinues
	s.mu.Unlock()
	settle(continued)
}

// 先在锁内确定最终返回的中止，再在锁外释放或交接预留。无需等待
// 还在查询候选的决策回调，也不让释放期间的存储操作持有状态锁。
func (s *upstreamRequestState) finishHeaderPhase(aborted, streamBody bool) *upstreamTimerError {
	s.mu.Lock()
	s.headerDone = true
	timer := s.timerErr
	// 2xx 流只结束等头阶段，已在决策中的首字截止由正文接力。
	// 失败、取消及总时间决策仍以本跳响应头为最终边界。
	continued := !aborted && timer == nil && streamBody
	s.firstByteContinues = continued
	firstByte, totalTime := s.firstByte, s.totalTime
	s.firstByte, s.totalTime = nil, nil
	s.mu.Unlock()
	won := !aborted && timer != nil && timer.locallyTerminated
	if firstByte != nil {
		firstByte(continued || (won && IsGatewayFirstByteTimeoutError(timer.err)))
	}
	if totalTime != nil {
		totalTime(won && IsNormalRouteTotalTimeTimeoutError(timer.err))
	}
	return timer
}

func (s *upstreamRequestState) headerPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.headerDone && s.timerErr == nil
}

// claimTimerAbort atomically chooses between a response and the first timer
// abort, after any deadline decision callback has finished.
func (s *upstreamRequestState) claimTimerAbort(err error, locallyTerminated bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.headerDone || s.timerErr != nil {
		return false
	}
	s.timerErr = &upstreamTimerError{err: err, locallyTerminated: locallyTerminated}
	return true
}

// startRequestPhaseTimer mirrors the Node setTimeout handlers that destroy
// the request before the first response header. abortOverride, when
// non-nil, lets the first-byte deadline handler keep the request alive on
// 'continue'.
func startRequestPhaseTimer(
	requestCtx context.Context,
	requestCancel func(),
	state *upstreamRequestState,
	delayMs int64,
	locallyTerminated bool,
	createError func() error,
	abortOverride func() error,
) {
	timer := time.AfterFunc(time.Duration(MaxInt64(1, delayMs))*time.Millisecond, func() {
		if !state.headerPending() {
			return
		}
		failure := createError()
		if abortOverride != nil {
			decided := abortOverride()
			if decided == nil {
				return // handler said 'continue'
			}
			failure = decided
		}
		if state.claimTimerAbort(failure, locallyTerminated) {
			requestCancel()
		}
	})
	go func() {
		<-requestCtx.Done()
		timer.Stop()
	}()
}

// NormalizeTransportError wraps raw dial/read failures the way Node's
// request.destroy(new Error('上游请求超时')) produced them.
func NormalizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &UpstreamRequestTimeoutError{Message: "上游请求超时"}
	}
	if timeoutLikeText(err.Error()) {
		return &UpstreamRequestTimeoutError{Message: "上游请求超时"}
	}
	return err
}

// DialPhaseTransportError marks a started transport failure that happened in
// the pre-connection dial phase (DNS resolution / TCP dial inside client.Do,
// before any byte reached the upstream). Node's started WeakSet cannot tell
// this phase apart (request.end() runs before connect); Go can, so
// handleUpstreamAttemptError keeps the candidate-exclusion semantics for
// these failures but skips the account-circuit transport accounting.
// ProxyFailureKind 分类代理链路建立阶段的失败（请求尚未到达上游）。
// 归因轴回答“是不是代理链路事实”，可恢复轴回答“同一请求内重试是否可能
// 自愈”：只有到代理主机的 TCP/DNS 连接失败可恢复；TLS/SOCKS5 握手与
// CONNECT 隧道拒绝是请求内终态。
type ProxyFailureKind uint8

const (
	ProxyFailureNone ProxyFailureKind = iota
	// ProxyFailureConnect：到代理主机的 TCP/DNS 连接失败。代理链路可能在
	// 请求墙钟内恢复，可导出为可恢复失败并等待重入。
	ProxyFailureConnect
	// ProxyFailureHandshake：HTTPS 代理 TLS 握手、CONNECT 响应读写中断，或
	// SOCKS5 认证/握手阶段失败。请求内重复同一配置不会自愈，按请求内终态处理。
	ProxyFailureHandshake
	// ProxyFailureTunnel：代理拒绝 CONNECT（HTTP 非 200 或 SOCKS5 reply!=0）。
	// 认证、策略或隧道配置在请求内不会变化，按请求内终态处理。
	ProxyFailureTunnel
)

func (k ProxyFailureKind) Attributed() bool  { return k != ProxyFailureNone }
func (k ProxyFailureKind) Recoverable() bool { return k == ProxyFailureConnect }

func (k ProxyFailureKind) String() string {
	switch k {
	case ProxyFailureConnect:
		return "connect"
	case ProxyFailureHandshake:
		return "handshake"
	case ProxyFailureTunnel:
		return "tunnel"
	default:
		return "none"
	}
}

// ProxyFailureScope separates a proxy-wide outage (the proxy itself cannot be
// reached/authenticated or rejected the CONNECT policy) from a failure that
// only proves the proxy cannot reach one target host.  Target-scoped tunnel
// rejections are remembered per proxy+target host so an account using another
// upstream through the same proxy is still attempted.
type ProxyFailureScope uint8

const (
	// ProxyFailureScopeProxy is the zero value: the failure blocks every
	// account bound to the proxy for the rest of the request.
	ProxyFailureScopeProxy ProxyFailureScope = iota
	// ProxyFailureScopeTarget blocks only accounts whose upstream host matches
	// the failed attempt's host.
	ProxyFailureScopeTarget
)

func (s ProxyFailureScope) String() string {
	if s == ProxyFailureScopeTarget {
		return "target"
	}
	return "proxy"
}

type DialPhaseTransportError struct {
	Err error
	// ProxyFailure 非 None 表示失败发生在代理链路建立阶段（连接 / TLS /
	// CONNECT），是请求内已独立确认的代理链路事实。None 表示普通上游
	// 预连接失败（如直连 dial/DNS），不归因代理。
	ProxyFailure ProxyFailureKind
	// ProxyFailureScope 仅在 ProxyFailure 为 Tunnel 时有意义：认证/策略类
	// 拒绝是代理级事实，代理到目标不可达只对同一目标 host 生效。
	ProxyFailureScope ProxyFailureScope
}

func (e *DialPhaseTransportError) Error() string { return e.Err.Error() }
func (e *DialPhaseTransportError) Unwrap() error { return e.Err }

// IsDialPhaseStartedTransportError reports whether err is a started transport
// failure proven to be a pre-connection dial failure.
func IsDialPhaseStartedTransportError(err error) bool {
	var started *StartedTransportError
	if !errors.As(err, &started) {
		return false
	}
	var dialPhase *DialPhaseTransportError
	return errors.As(err, &dialPhase)
}

// ProxyFailureOf returns the proxy-link failure kind carried by a dial-phase
// started transport error, or ProxyFailureNone.
func ProxyFailureOf(err error) ProxyFailureKind {
	var dialPhase *DialPhaseTransportError
	if !errors.As(err, &dialPhase) {
		return ProxyFailureNone
	}
	return dialPhase.ProxyFailure
}

// ProxyFailureScopeOf returns the exclusion scope carried by a dial-phase
// started transport error. The zero value is proxy-wide, so callers that only
// know the kind keep the conservative behavior.
func ProxyFailureScopeOf(err error) ProxyFailureScope {
	var dialPhase *DialPhaseTransportError
	if !errors.As(err, &dialPhase) {
		return ProxyFailureScopeProxy
	}
	return dialPhase.ProxyFailureScope
}

// IsProxyAttributedStartedTransportError reports whether err is a dial-phase
// started transport failure caused by the proxy link (connect/handshake/tunnel).
func IsProxyAttributedStartedTransportError(err error) bool {
	return ProxyFailureOf(err).Attributed()
}

// IsProxyConnectStartedTransportError reports whether err is a dial-phase
// started transport failure that proves the TCP/DNS connection to the proxy
// host failed (not a local SOCKS5 target-resolution failure).
func IsProxyConnectStartedTransportError(err error) bool {
	return ProxyFailureOf(err) == ProxyFailureConnect
}

// IsProxyConnectError inspects the raw client.Do error: with a proxy
// configured both the HTTP(S) proxy CONNECT path (net.OpError Op
// "proxyconnect") and the SOCKS5 dialer (net.OpError Op "dial" against the
// proxy host) surface a failed proxy-host connection as a net.OpError. Only
// connection-level failures count: a proxyconnect wrapper caused by a TLS
// certificate/verification error is configuration, not a transient proxy
// connection outage, and a local SOCKS5 target-resolution failure carries a
// *net.DNSError without an OpError — neither may be attributed to the proxy
// host connection.
func IsProxyConnectError(err error) bool {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return false
	}
	var opErr *net.OpError
	if !errors.As(urlErr.Err, &opErr) {
		return false
	}
	switch opErr.Op {
	case "dial":
		return true
	case "proxyconnect":
		var innerOp *net.OpError
		if errors.As(opErr.Err, &innerOp) {
			return innerOp.Op == "dial"
		}
		var dnsErr *net.DNSError
		return errors.As(opErr.Err, &dnsErr)
	default:
		return false
	}
}

// classifyProxyFailure maps the raw client.Do error onto the proxy-link
// establishment phases. Only errors that already prove the request failed
// before reaching the upstream are attributed: a proxy host TCP/DNS failure,
// an HTTPS proxy TLS/SOCKS5 handshake failure, or a CONNECT tunnel rejection.
// Ordinary upstream TLS/read failures and local SOCKS5 target preparation
// failures stay ProxyFailureNone.
//
// connectStatus is the numeric status of the last CONNECT response observed by
// the transport hook (0 = none). It is authoritative when present: the stdlib
// collapses non-standard/empty CONNECT reason phrases into an opaque error,
// while the hook still has the parsed status code.
func classifyProxyFailure(err error, proxyURL, targetScheme string, connectStatus int) (ProxyFailureKind, ProxyFailureScope) {
	if err == nil || proxyURL == "" {
		return ProxyFailureNone, ProxyFailureScopeProxy
	}
	var targetErr *sharedupstreamhttp.SOCKS5TargetError
	if errors.As(err, &targetErr) {
		// Local target parsing/resolution failed before the proxy CONNECT;
		// this is a local preparation fact, not a proxy-link failure.
		return ProxyFailureNone, ProxyFailureScopeProxy
	}
	var socksConnectErr *sharedupstreamhttp.SOCKS5ConnectError
	if errors.As(err, &socksConnectErr) {
		return ProxyFailureTunnel, proxyFailureScopeFromSOCKS5Reply(socksConnectErr.Reply)
	}
	var socksHandshakeErr *sharedupstreamhttp.SOCKS5HandshakeError
	if errors.As(err, &socksHandshakeErr) {
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	// A captured CONNECT status is the most precise evidence and also covers
	// non-standard or empty reason phrases. 200 means the tunnel was
	// established; a later failure is not a CONNECT rejection.
	if targetScheme == "https" && connectStatus != 0 && connectStatus != http.StatusOK {
		return ProxyFailureTunnel, proxyFailureScopeFromHTTPStatus(connectStatus)
	}
	// TCP/DNS failure to the proxy host (HTTP(S) proxyconnect or SOCKS5 dial).
	if IsProxyConnectError(err) {
		return ProxyFailureConnect, ProxyFailureScopeProxy
	}
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return ProxyFailureNone, ProxyFailureScopeProxy
	}
	// Fallback for transports without an observation: Go returns a CONNECT
	// non-200 as the bare reason phrase. Unknown/non-standard phrases without
	// a numeric status cannot be proven and stay unattributed (the hook in
	// upstreamhttp covers the production path).
	if targetScheme == "https" {
		if status, ok := proxyConnectStatusFromError(urlErr.Err); ok {
			return ProxyFailureTunnel, proxyFailureScopeFromHTTPStatus(status)
		}
	}
	var opErr *net.OpError
	if errors.As(urlErr.Err, &opErr) && opErr.Op == "proxyconnect" {
		if status, ok := proxyConnectStatusFromError(opErr.Err); ok {
			return ProxyFailureTunnel, proxyFailureScopeFromHTTPStatus(status)
		}
		// proxyconnect with a non-dial/DNS inner error is a TLS handshake or
		// tunnel-establishment break with the proxy, not an upstream failure.
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	return ProxyFailureNone, ProxyFailureScopeProxy
}

// proxyFailureScopeFromHTTPStatus classifies a CONNECT rejection. Authentication
// and policy rejections are proxy-wide; 502/504 mean the proxy could not reach
// the target and are scoped to the target host. 503 stays proxy-wide because
// it may be proxy overload rather than a target-specific route failure.
func proxyFailureScopeFromHTTPStatus(status int) ProxyFailureScope {
	switch status {
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return ProxyFailureScopeTarget
	default:
		return ProxyFailureScopeProxy
	}
}

// proxyFailureScopeFromSOCKS5Reply follows RFC 1928 reply codes: network /
// host unreachable, connection refused and TTL expired prove only the route to
// one target; policy, command and address-type rejections are proxy-wide.
func proxyFailureScopeFromSOCKS5Reply(reply byte) ProxyFailureScope {
	switch reply {
	case 3, 4, 5, 6:
		return ProxyFailureScopeTarget
	default:
		return ProxyFailureScopeProxy
	}
}

// proxyConnectStatusFromError recovers the numeric status from the bare error
// Go returns when a proxy rejects CONNECT. Go surfaces only the reason phrase
// ("Proxy Authentication Required") and never the "407 ..." form, but the
// numeric form is accepted defensively for transports/tests that carry it.
// A non-standard phrase without a numeric code cannot be proven and returns
// false; the transport observation is the authoritative source for those.
func proxyConnectStatusFromError(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	text := strings.TrimSpace(err.Error())
	if len(text) >= 4 && text[3] == ' ' {
		if code, convErr := strconv.Atoi(text[:3]); convErr == nil {
			if code < 400 || code > 599 {
				return 0, false
			}
			return code, true
		}
	}
	for code := 400; code <= 599; code++ {
		if text == http.StatusText(code) {
			return code, true
		}
	}
	return 0, false
}

// IsPreConnectionDialError inspects the raw client.Do error: the net/http
// chain wraps dial-phase failures as *url.Error -> *net.OpError with
// Op == "dial" (DNS resolution failures surface as *net.DNSError, nested
// inside that OpError or — on some resolver paths — directly under the
// *url.Error). A configured HTTP(S) proxy wraps a failed proxy-host
// connection as Op == "proxyconnect" (the CONNECT never produced a tunnel, so
// no byte reached the upstream either). Post-connection phases (TLS handshake
// with the upstream, request write, response read) use other Ops or no
// OpError at all and stay ordinary started transport failures. The raw error
// is inspected before NormalizeTransportError, which may replace the
// *url.Error wrapper with an UpstreamRequestTimeoutError.
func IsPreConnectionDialError(err error) bool {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return false
	}
	var opErr *net.OpError
	if errors.As(urlErr.Err, &opErr) {
		return opErr.Op == "dial" || opErr.Op == "proxyconnect"
	}
	var dnsErr *net.DNSError
	return errors.As(urlErr.Err, &dnsErr)
}

func bodyReader(body []byte) io.Reader {
	if len(body) == 0 {
		return nil
	}
	// BUG-0247 项 4：bytes.NewReader 零拷贝视图替代 strings.NewReader(string(body))
	// 的全量拷贝。安全性：body 切片在请求在途期间只被整体替换（兼容性恢复
	// c.loop.body = recovery.Body / RequestBodyOverride 均为切片头赋值），
	// 不存在对同一底层数组的原地改写，视图不会被并发改写。
	return bytes.NewReader(body)
}

func upstreamRequestHeaders(headers http.Header, body []byte) http.Header {
	output := http.Header{}
	for name, values := range headers {
		for _, value := range values {
			output.Add(name, value)
		}
	}
	if body != nil && output.Get("Content-Length") == "" {
		output.Set("Content-Length", strconv.FormatInt(int64(len(body)), 10))
	}
	return output
}

// DecodeUpstreamResponseBody mirrors DecodeUpstreamResponseBody: br / gzip /
// x-gzip / deflate / x-deflate / identity; anything else fails the response.
// The archived Node decoder creates a brotli stream for 'br'
// (request.ts createUpstreamResponseDecoder -> createBrotliDecompress).
// 非标准 `Content-Encoding: none`（部分上游用来声明"未压缩"）与空值同义，
// 视同 identity 直通；真实未知编码仍报 UnsupportedUpstreamResponseEncodingError。
func DecodeUpstreamResponseBody(body io.ReadCloser, contentEncoding string) (io.ReadCloser, error) {
	encodings := ParseContentEncodings(contentEncoding)
	if len(encodings) == 0 || AllIdentity(encodings) {
		return body, nil
	}
	stream := io.ReadCloser(body)
	for i := len(encodings) - 1; i >= 0; i-- {
		encoding := encodings[i]
		if encoding == "identity" {
			continue
		}
		switch encoding {
		case "br":
			stream = io.NopCloser(brotli.NewReader(stream))
		case "gzip", "x-gzip":
			decoder, err := gzip.NewReader(stream)
			if err != nil {
				return nil, &StartedBodyTransportError{Err: err}
			}
			stream = decoder
		case "deflate", "x-deflate":
			stream = io.NopCloser(flate.NewReader(stream))
		default:
			_ = body.Close()
			return nil, unsupportedResponseEncoding(encoding)
		}
	}
	return stream, nil
}

func ParseContentEncodings(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.ToLower(strings.TrimSpace(part))
		if trimmed == "" {
			continue
		}
		// 部分上游返回非标准 `Content-Encoding: none` 声明未压缩响应
		//（E2E-FINDING #8：真实生产流式响应触发），语义等价 identity。
		if trimmed == "none" {
			trimmed = "identity"
		}
		out = append(out, trimmed)
	}
	return out
}

func AllIdentity(encodings []string) bool {
	for _, encoding := range encodings {
		if encoding != "identity" {
			return false
		}
	}
	return true
}

// slotReleasingBody releases the concurrency slot exactly once when the body
// is closed or fully drained (Node: message.once('end'/'error'/'close')).
//
// It also carries the response-body phase of the Node request.setTimeout
// socket idle watch (request.ts:285-287, `request.setTimeout(options.timeoutMs
// ?? 120000, abort)`): the Node socket timer stays armed after the response
// headers arrive and destroys the request when the upstream goes silent
// mid-body. Go enforces the header phase with the startRequestPhaseTimer above
// and this per-Read idle watch; once the idle budget elapses the upstream
// request context is cancelled, so a pending Read fails instead of blocking
// forever (Node: request.destroy(new Error('上游请求超时'))).
type slotReleasingBody struct {
	reader   io.ReadCloser
	released atomic.Bool
	release  func()
	cancel   func()

	// idleTimeout is the per-Read idle budget (0 disables the watch; the
	// caller derives it from TimeoutMs with the Node 120000 default).
	idleTimeout           time.Duration
	pauseIdleBetweenReads bool

	mu          sync.Mutex
	idleTimer   *time.Timer
	idleExpired bool
}

// newSlotReleasingBodyWithCancel additionally cancels the upstream request
// context once the body is released (EOF or Close). Node destroys the request
// handle at response end; without this the context would leak for the whole
// body stream lifetime. idleTimeout > 0 arms the response-body idle watch.
func newSlotReleasingBodyWithCancel(reader io.ReadCloser, release func(), cancel func(), idleTimeout time.Duration) *slotReleasingBody {
	return &slotReleasingBody{reader: reader, release: release, cancel: cancel, idleTimeout: idleTimeout}
}

func (b *slotReleasingBody) Read(p []byte) (int, error) {
	if b.isIdleExpired() {
		return 0, &UpstreamRequestTimeoutError{Message: "上游请求超时"}
	}
	b.armIdleWatch()
	n, err := b.reader.Read(p)
	if err == io.EOF {
		// Fully drained: Node destroys the request handle at response end.
		b.stopIdleWatch()
		b.cancelOnce()
		b.releaseOnce()
		return n, err
	}
	// 成功流读到数据后，pump 可能因下游回压停在交付当前块。只在下一次
	// 进入 Read 时重启兜底计时，首段、挂起读和非流式语义不变。
	if n > 0 && b.pauseIdleBetweenReads {
		b.stopIdleWatch()
	}
	if err != nil && b.isIdleExpired() {
		// 挂起的读被 idle watchdog 的 cancel 打断后，底层返回的是取消错误
		// （context canceled），会把"超时"伪装成普通读取失败。这里按
		// Node request.destroy(new Error('上游请求超时')) 的归因返回超时错误，
		// 保留已读字节数供调用方按部分正文处理；正常 EOF / Close 路径不变。
		return n, &UpstreamRequestTimeoutError{Message: "上游请求超时"}
	}
	return n, err
}

func (b *slotReleasingBody) Close() error {
	b.stopIdleWatch()
	b.cancelOnce()
	b.releaseOnce()
	return b.reader.Close()
}

func (b *slotReleasingBody) releaseOnce() {
	if b.released.CompareAndSwap(false, true) && b.release != nil {
		b.release()
	}
}

func (b *slotReleasingBody) cancelOnce() {
	if b.cancel != nil {
		b.cancel()
	}
}

func (b *slotReleasingBody) isIdleExpired() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.idleExpired
}

// armIdleWatch (re)starts the idle countdown before every Read; the timer
// fires only when no read activity happens for the whole budget.
func (b *slotReleasingBody) armIdleWatch() {
	if b.cancel == nil || b.idleTimeout <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.idleExpired {
		return
	}
	if b.idleTimer == nil {
		b.idleTimer = time.AfterFunc(b.idleTimeout, func() {
			b.mu.Lock()
			b.idleExpired = true
			b.mu.Unlock()
			// Node: abort = () => request.destroy(new Error('上游请求超时')).
			b.cancel()
		})
		return
	}
	b.idleTimer.Reset(b.idleTimeout)
}

func (b *slotReleasingBody) stopIdleWatch() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.idleTimer != nil {
		b.idleTimer.Stop()
	}
}

// ---------------------------------------------------------------------------
// Timeout profile helpers
// ---------------------------------------------------------------------------

// UpstreamSocketTimeoutMs mirrors upstreamSocketTimeoutMs. Non-stream requests
// ride the non-stream first-response window (long generations must not be cut
// by the stream first-response floor); stream requests keep the original
// first-response/idle+15s floor.
func UpstreamSocketTimeoutMs(req *gatewaypreauth.GatewayRequest, profile gatewayrouting.GatewayTimeoutProfile, account *UpstreamHeaderAccount) *int64 {
	if profile.TimeoutsDisabled {
		return nil
	}
	isStreamRequest := IsEffectiveOpenAIStreamRequest(req, account)
	var value int64
	if !isStreamRequest {
		value = MaxInt64(profile.NonStreamFirstResponseTimeoutMs, 30_000)
	} else {
		value = MaxInt64(MaxInt64(profile.FirstResponseTimeoutMs, profile.IdleTimeoutMs+15_000), 30_000)
	}
	return &value
}

// UpstreamRequestTimeoutMs mirrors upstreamRequestTimeoutMs, split by request
// shape: stream requests keep the first-response window, non-stream requests
// use the dedicated non-stream first-response window.
func UpstreamRequestTimeoutMs(req *gatewaypreauth.GatewayRequest, account *UpstreamHeaderAccount, profile gatewayrouting.GatewayTimeoutProfile) *int64 {
	if profile.TimeoutsDisabled {
		return nil
	}
	var value int64
	if IsEffectiveOpenAIStreamRequest(req, account) {
		value = profile.FirstResponseTimeoutMs
	} else {
		value = profile.NonStreamFirstResponseTimeoutMs
	}
	return &value
}

// IsEffectiveOpenAIStreamRequest mirrors isEffectiveOpenAIStreamRequest.
func IsEffectiveOpenAIStreamRequest(req *gatewaypreauth.GatewayRequest, account *UpstreamHeaderAccount) bool {
	return gatewaypreauth.RequestStream(req)
}

// ---------------------------------------------------------------------------
// Header building
// ---------------------------------------------------------------------------

// BuildUpstreamHeaders mirrors buildUpstreamHeaders.
func BuildUpstreamHeaders(inputHeaders http.Header, account UpstreamHeaderAccount) http.Header {
	headers := CopySafeUpstreamRequestHeaders(inputHeaders, CopySafeUpstreamHeadersOptions{})
	headers.Set("Authorization", "Bearer "+account.APIKey)
	return headers
}

// CopySafeUpstreamHeadersOptions mirrors the options bag.
type CopySafeUpstreamHeadersOptions struct{}

// CopySafeUpstreamRequestHeaders mirrors copySafeUpstreamRequestHeaders.
func CopySafeUpstreamRequestHeaders(inputHeaders http.Header, options CopySafeUpstreamHeadersOptions) http.Header {
	headers := http.Header{}
	if inputHeaders == nil {
		return headers
	}
	for name, values := range inputHeaders {
		if len(values) == 0 {
			continue
		}
		lowerName := strings.ToLower(name)
		if shouldSkipUpstreamRequestHeader(lowerName) {
			continue
		}
		headers[name] = append([]string(nil), values...)
	}
	return headers
}

// gatewayClientProfileHeader mirrors gatewayClientProfileHeader from
// client-profiles/strategy.ts: the internal client profile marker header.
const gatewayClientProfileHeader = "x-juhe-client-profile"

var skippedUpstreamRequestHeaders = map[string]struct{}{
	"host": {}, "authorization": {}, "content-length": {}, "connection": {},
	"keep-alive": {}, "proxy-authenticate": {}, "proxy-authorization": {},
	"te": {}, "trailer": {}, "transfer-encoding": {}, "upgrade": {},
	"expect": {}, "content-encoding": {}, "accept-encoding": {},
	"cookie": {}, "set-cookie": {}, "openai-api-key": {}, "x-api-key": {},
	"anthropic-api-key": {}, "x-goog-api-key": {}, "api-key": {},
	"chatgpt-account-id": {}, "x-oai-attestation": {}, "openai-organization": {},
	"openai-project": {}, gatewayClientProfileHeader: {}, "x-request-id": {},
	"traceparent": {}, "tracestate": {}, "baggage": {}, "x-amzn-trace-id": {},
	"x-cloud-trace-context": {}, "x-forwarded-for": {}, "x-forwarded-host": {},
	"x-forwarded-port": {}, "x-forwarded-proto": {}, "x-forwarded-server": {},
	"x-real-ip": {}, "forwarded": {}, "via": {}, "cf-connecting-ip": {},
}

var skippedUpstreamRequestHeaderPrefixes = []string{
	"x-forwarded-", "x-openai-", "x-stainless-", "x-vercel-",
}

func shouldSkipUpstreamRequestHeader(lowerName string) bool {
	if _, skipped := skippedUpstreamRequestHeaders[lowerName]; skipped {
		return true
	}
	for _, prefix := range skippedUpstreamRequestHeaderPrefixes {
		if strings.HasPrefix(lowerName, prefix) {
			return true
		}
	}
	return false
}

// ApplyOpenAICodexHeaders mirrors applyOpenAICodexHeaders.
func ApplyOpenAICodexHeaders(headers http.Header, account UpstreamHeaderAccount) {
	if !IsOpenAICodexClientHeaders(headers) {
		if headers.Get("Accept") == "" {
			headers.Set("Accept", "text/event-stream")
		}
		if headers.Get("Content-Type") == "" {
			headers.Set("Content-Type", "application/json")
		}
		NormalizeOpenAICodexClientHeaders(headers, "")
	}
	accountID := StringCredential(account.Credentials, "account_id")
	if accountID != "" && headers.Get("Chatgpt-Account-Id") == "" {
		headers.Set("Chatgpt-Account-Id", accountID)
	}
}

func StringCredential(credentials map[string]any, key string) string {
	value, ok := credentials[key]
	if !ok {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return TrimString(text)
}

// CopyResponseHeaders mirrors copyResponseHeaders: hop-by-hop and gateway
// headers are dropped, connection-token headers are dropped dynamically.
func CopyResponseHeaders(upstreamResponse *GatewayUpstreamResponse, setHeader func(name, value string)) {
	dynamicSkippedHeaders := parseConnectionHeaderTokens(upstreamResponse.Header.Get("Connection"))
	for name, values := range upstreamResponse.Header {
		if len(values) == 0 {
			continue
		}
		if shouldSkipUpstreamResponseHeader(name, dynamicSkippedHeaders) {
			continue
		}
		for _, value := range values {
			setHeader(name, value)
		}
	}
}

var skippedUpstreamResponseHeaders = map[string]struct{}{
	"connection": {}, "content-encoding": {}, "content-length": {}, "keep-alive": {},
	"proxy-authenticate": {}, "proxy-authorization": {}, "set-cookie": {},
	"te": {}, "trailer": {}, "transfer-encoding": {}, "upgrade": {},
}

var skippedUpstreamResponseHeaderPrefixes = []string{
	"cf-aig-", "helicone-", "x-bt-", "x-kong-", "x-litellm-", "x-portkey-",
}

func shouldSkipUpstreamResponseHeader(name string, dynamicSkippedHeaders map[string]struct{}) bool {
	lowerName := strings.ToLower(name)
	if _, skipped := skippedUpstreamResponseHeaders[lowerName]; skipped {
		return true
	}
	if dynamicSkippedHeaders != nil {
		if _, skipped := dynamicSkippedHeaders[lowerName]; skipped {
			return true
		}
	}
	for _, prefix := range skippedUpstreamResponseHeaderPrefixes {
		if strings.HasPrefix(lowerName, prefix) {
			return true
		}
	}
	return false
}

func parseConnectionHeaderTokens(value string) map[string]struct{} {
	if value == "" {
		return nil
	}
	tokens := strings.Split(value, ",")
	set := make(map[string]struct{}, len(tokens))
	for _, token := range tokens {
		trimmed := strings.ToLower(strings.TrimSpace(token))
		if trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// ---------------------------------------------------------------------------
// Stream chunk reads
// ---------------------------------------------------------------------------

// ReadStreamChunkWithIdleTimeout mirrors readStreamChunkWithIdleTimeout.
func ReadStreamChunkWithIdleTimeout(ctx context.Context, reader io.Reader, buffer []byte, timeoutSeconds int64) (int, error) {
	return readStreamChunkWithTimeout(ctx, reader, buffer, &timeoutSeconds, func() error {
		return &UpstreamRequestTimeoutError{
			Message: "上游流 " + strconv.FormatInt(timeoutSeconds, 10) + "s 无数据，已超时",
		}
	})
}

// ReadStreamChunkWithAbort mirrors readStreamChunkWithAbort.
func ReadStreamChunkWithAbort(ctx context.Context, reader io.Reader, buffer []byte) (int, error) {
	return readStreamChunkWithTimeout(ctx, reader, buffer, nil, func() error { return nil })
}

func readStreamChunkWithTimeout(ctx context.Context, reader io.Reader, buffer []byte, timeoutSeconds *int64, createError func() error) (int, error) {
	type readResult struct {
		n   int
		err error
	}
	signal := ctx
	if signal == nil {
		signal = context.Background()
	}
	if signal.Err() != nil {
		return 0, &UpstreamRequestAbortedError{Message: "请求已取消", UpstreamRequestStarted: true}
	}
	readDone := make(chan readResult, 1)
	go func() {
		defer safego.Handle("gatewayupstream.transport.read_chunk", func(recovered any) {
			readDone <- readResult{err: fmt.Errorf("上游流读取异常终止: %v", recovered)}
		})
		n, err := reader.Read(buffer)
		readDone <- readResult{n: n, err: err}
	}()
	var timeout <-chan time.Time
	if timeoutSeconds != nil {
		timer := time.NewTimer(time.Duration(*timeoutSeconds) * time.Second)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case result := <-readDone:
		return result.n, result.err
	case <-timeout:
		return 0, createError()
	case <-signal.Done():
		return 0, &UpstreamRequestAbortedError{Message: "请求已取消", UpstreamRequestStarted: true}
	}
}

// IsUpstreamRequestAbortedError mirrors isUpstreamRequestAbortedError.
func IsUpstreamRequestAbortedError(err error) bool {
	var aborted *UpstreamRequestAbortedError
	return errors.As(err, &aborted)
}
