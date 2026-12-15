package gatewaydispatch

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// performUpstreamRequestAttempt, migrated from dispatch/upstream-attempts.ts.

// AttemptInput mirrors PerformUpstreamRequestAttemptInput.
type AttemptInput struct {
	Req                        *gatewaypreauth.GatewayRequest
	Account                    AccountCandidate
	UpstreamURL                string
	AttemptIndex               int
	AuditAttemptIndex          int
	Headers                    http.Header
	Body                       []byte
	TimeoutProfile             gatewayrouting.GatewayTimeoutProfile
	AttemptStartedAt           int64
	BeforeSend                 func(context.Context, *gatewayupstream.UpstreamRequestOptions, int64) error
	OnPreparationAborted       func(int64)
	PreparationDeadlineAtMs    *int64
	Signal                     context.Context
	RequestClientCompatibility string
	FirstByteDeadlineMs        *int64
	OnFirstByteDeadline        FirstByteDeadlineHandler
	// TotalTimeDeadlineMs 是普通路由速度优先总时间兜底截止的档位阈值（设计
	// 6.3，attempt 装配时解析一次；nil = 不装配，成本优先/图片 lane/无速度
	// 优先配置）。OnTotalTimeDeadline 同点装配。
	TotalTimeDeadlineMs *int64
	OnTotalTimeDeadline gatewayupstream.TotalTimeDeadlineHandler
	// UpstreamResponseModelSlot 是本次尝试的原始上游模型归因 slot（dispatch
	// loop 每次 attempt 创建；观察钩子经 Set 发布、成功结果带回调用方）。
	// nil = 调用方不消费归因，跳过观察。
	UpstreamResponseModelSlot *UpstreamResponseModelSlot
}

// PerformUpstreamRequestAttempt mirrors performUpstreamRequestAttempt.
func (e *Engine) PerformUpstreamRequestAttempt(ctx context.Context, input AttemptInput) (*GatewayUpstreamResponse, error) {
	headers := input.Headers
	upstreamBody := PrepareAnthropicMessagesBodyForAttempt(input.Req, headers, input.UpstreamURL, input.Body)

	response, err := e.requestUpstreamForAttempt(ctx, input, headers, upstreamBody, input.UpstreamURL)
	if err != nil {
		// Node marks primary started transport errors for the caller.
		if IsStartedUpstreamTransportError(err) {
			err = &PrimaryStartedGatewayTransportError{Err: err}
		}
		return nil, err
	}

	// D-163：Grok CLI 代理 403 access-denied 时按 Node 语义改走官方 API
	// （api.x.ai）重试一次；非候选/重试失败保留原始 403 与可重放响应体。
	inspectionSignal := input.Signal
	if inspectionSignal == nil {
		inspectionSignal = ctx
	}
	fallback, fallbackErr := applyGrokAccessDeniedFallback(grokAccessDeniedFallbackInput{
		UpstreamURL:    input.UpstreamURL,
		Headers:        headers,
		Body:           upstreamBody,
		Response:       response,
		Signal:         inspectionSignal,
		RequestContext: ctx,
		RequestFallback: func(fallbackURL string, fallbackHeaders http.Header) (*GatewayUpstreamResponse, error) {
			return e.requestUpstreamForAttempt(ctx, input, fallbackHeaders, upstreamBody, fallbackURL)
		},
	})
	if fallbackErr != nil {
		return nil, fallbackErr
	}
	response = fallback.Response
	if fallback.UsedFallback {
		path := ""
		if parsed, parseErr := url.Parse(input.UpstreamURL); parseErr == nil {
			path = parsed.Path
		}
		logGrokFallbackSuccess(input.Account.ID, input.Req.MethodUpper(), path)
	}

	// Node upstream-attempts.ts:180-198: the model observation decorates the
	// raw upstream response BEFORE any bridge transform — the attribution must
	// read the upstream-native payload (modelVersion / upstream model), not the
	// transformed client shape. The hook implementation wraps response.Body;
	// publish lands in this attempt's slot.
	if e.ObserveUpstreamResponseModel != nil && input.UpstreamResponseModelSlot != nil {
		e.ObserveUpstreamResponseModel(response, UpstreamResponseModelObservationInfo{
			Headers:      headers,
			UpstreamURL:  input.UpstreamURL,
			ProviderCode: input.Account.VendorCode,
			ProtocolCode: input.Account.ProtocolCode,
			SSE: IsEffectiveOpenAIStreamRequest(input.Req, headerAccountOf(input.Account)) ||
				strings.Contains(strings.ToLower(response.ContentType()), "text/event-stream"),
		}, input.UpstreamResponseModelSlot.Set)
	}

	return e.transformUpstreamResponseForAccount(ctx, input, headers, upstreamBody, response)
}

func (e *Engine) requestUpstreamForAttempt(
	ctx context.Context,
	input AttemptInput,
	headers http.Header,
	upstreamBody []byte,
	upstreamURL string,
) (*GatewayUpstreamResponse, error) {
	firstByteDeadlineTransport := "non_stream"
	if IsEffectiveOpenAIStreamRequest(input.Req, headerAccountOf(input.Account)) {
		firstByteDeadlineTransport = "stream"
	}
	return RequestUpstream(ctx, upstreamURL, UpstreamRequestOptions{
		Method:                     input.Req.MethodUpper(),
		BeforeSend:                 input.BeforeSend,
		OnPreparationAborted:       input.OnPreparationAborted,
		PreparationDeadlineAtMs:    input.PreparationDeadlineAtMs,
		Header:                     headers,
		Body:                       upstreamBody,
		ProxyURL:                   derefStringPtr(input.Account.ProxyURL),
		TimeoutMs:                  socketTimeoutMsOf(input),
		RequestTimeoutMs:           requestTimeoutMsOf(input),
		FirstByteDeadlineMs:        input.FirstByteDeadlineMs,
		FirstByteDeadlineTransport: firstByteDeadlineTransport,
		OnFirstByteDeadline:        input.OnFirstByteDeadline,
		TotalTimeDeadlineMs:        input.TotalTimeDeadlineMs,
		OnTotalTimeDeadline:        input.OnTotalTimeDeadline,
		DisableTimeouts:            input.TimeoutProfile.TimeoutsDisabled,
		Signal:                     input.Signal,
		Transport:                  upstreamTransportForAttempt(headers, upstreamURL),
	}, e.Transport)
}

// transformUpstreamResponseForAccount mirrors the
// transformGatewayUpstreamResponseForAccount tail: the B-4 cross-protocol
// bridge response conversion runs through the UpstreamResponseTransformer
// driver extension port (composition-root wired); the grok fallback re-request
// and protocol transformation hooks that Node carried in this tail stay on
// their own slices. Go keeps the observation decoration implicit (the response
// model observation belongs to the observability slice).
func (e *Engine) transformUpstreamResponseForAccount(
	ctx context.Context,
	input AttemptInput,
	headers http.Header,
	upstreamBody []byte,
	response *GatewayUpstreamResponse,
) (*GatewayUpstreamResponse, error) {
	_ = headers
	_ = upstreamBody
	if e.ResponseTransformer != nil {
		transformed, err := e.ResponseTransformer.TransformUpstreamResponseForAccount(UpstreamResponseTransformInput{
			Req:                        input.Req,
			Account:                    input.Account,
			Response:                   response,
			RequestBody:                upstreamBody,
			UpstreamURL:                input.UpstreamURL,
			RequestClientCompatibility: input.RequestClientCompatibility,
		})
		if err != nil {
			// 所有权契约：转换器返回错误时响应体归还引擎。attempt 循环错误
			// 分支只拿得到 err，不关闭这里就会丢掉仍持有全局并发槽的响应体
			//（Close 幂等，重复调用安全；BUG-0328）。
			_ = response.Body.Close()
			return nil, err
		}
		if transformed != nil {
			return transformed, nil
		}
	}
	return response, nil
}

// upstreamTransportForAttempt mirrors upstreamTransportForAttempt: only
// anthropic /messages (+ count_tokens) requests opt into the fetch transport
// marker; Go routes both paths through the pooled client.
func upstreamTransportForAttempt(headers http.Header, upstreamURL string) string {
	if !isAnthropicMessagesRequestHeadersMap(headers) {
		return ""
	}
	parsed, err := url.Parse(upstreamURL)
	if err != nil {
		return ""
	}
	path := stripV1Prefix(parsed.Path)
	if path == "/messages" || path == "/messages/count_tokens" {
		return "fetch"
	}
	return ""
}

func isAnthropicMessagesRequestHeadersMap(headers http.Header) bool {
	if headers.Get("Anthropic-Version") == "" {
		return false
	}
	return headers.Get("X-Api-Key") != "" ||
		headers.Get("Anthropic-Api-Key") != "" ||
		headers.Get("Authorization") != ""
}

func headerAccountOf(account AccountCandidate) *UpstreamHeaderAccount {
	return &UpstreamHeaderAccount{
		ID:                        account.ID,
		APIKey:                    account.APIKey,
		ProviderCode:              account.VendorCode,
		ProviderProtocolProfileID: account.ProviderProtocolProfileID,
		ProtocolCode:              account.ProtocolCode,
		ProtocolVersion:           account.ProtocolVersion,
		Credentials:               account.Credentials,
	}
}

func headerMapOf(headers map[string]string) map[string]string {
	if headers == nil {
		return nil
	}
	return headers
}

func socketTimeoutMsOf(input AttemptInput) *int64 {
	value := UpstreamSocketTimeoutMs(input.Req, input.TimeoutProfile, headerAccountOf(input.Account))
	return value
}

func requestTimeoutMsOf(input AttemptInput) *int64 {
	return UpstreamRequestTimeoutMs(input.Req, headerAccountOf(input.Account), input.TimeoutProfile)
}
