package main

import (
	"net/http"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/kernel"
)

// The request's serial dispatch loop owns the interval between attempts.
// Neither picking an account nor reserving a retry means it was sent.
type chainRequestObserver struct {
	request    *kernel.RequestContext
	finishedAt time.Time
}

func (o *chainRequestObserver) RequestID() string { return o.request.RequestID }

func (o *chainRequestObserver) OutboundStarted() {
	o.request.RecordGatewayAttempt()
	if !o.finishedAt.IsZero() {
		o.request.RecordRetryWait(time.Since(o.finishedAt).Milliseconds())
		o.finishedAt = time.Time{}
	}
}

func (o *chainRequestObserver) OutboundFinished() {
	o.finishedAt = time.Now()
}

func (o *chainRequestObserver) DispatchFailed(statusCode int, phase string) {
	if phase == "" {
		phase = "dispatch"
	}
	o.request.RecordGatewayOutcome(kernel.GatewayOutcome{
		FailurePhase: phase, FailureOutcome: gatewayFailureOutcome(statusCode),
	})
}

func gatewayFailureOutcome(statusCode int) string {
	if statusCode >= http.StatusBadRequest && statusCode < http.StatusInternalServerError {
		return "expected_failure"
	}
	return "unexpected_failure"
}

func recordFinalGatewayResponse(req *gatewaypreauth.GatewayRequest, statusCode int, result gatewayresponse.UpstreamResponseHandlingResult, stream *gatewayresponse.StreamObservation) {
	// A lost permit ends dispatch. Keep its stream measurements here and
	// let the failure sink supply the dispatch phase and status.
	if result.RetryUpstream || result.FirstByteDeadlineCutover {
		return
	}
	o := kernel.GatewayOutcome{}
	if stream != nil {
		o.Stream = true
		o.ProtocolTerminalOutcome = stream.ProtocolTerminalOutcome
		o.FirstOutputMs = stream.FirstOutputMs
		o.DownstreamFirstWriteMs = stream.DownstreamFirstWriteMs
		o.DownstreamWriteMs = stream.DownstreamWriteMs
		o.DownstreamMaxWriteMs = stream.DownstreamMaxWriteMs
	}
	switch {
	case o.ProtocolTerminalOutcome == "failure" || result.PassthroughUpstreamFailure ||
		responseHandlingErrorPayloadProtocolFailure(result) || (result.AlreadyFinalized && result.ErrorCode == "upstream_protocol_failure"):
		o.ProtocolTerminalOutcome = "failure"
		o.FailurePhase = "protocol"
	case result.ErrorCode == "downstream_connection_closed":
		// A disconnect without protocol evidence is resolved by the request
		// middleware. Do not invent a failed upstream attempt.
	case (stream != nil && stream.Interrupted) ||
		(result.AlreadyFinalized && (result.GatewayLocalFailure || !result.ProtocolValidatedSuccess)):
		o.FailurePhase = "upstream_response"
		o.FailureOutcome = gatewayFailureOutcome(statusCode)
		if stream != nil {
			o.FailurePhase = "stream"
		} else if result.GatewayLocalFailure {
			o.FailurePhase = "gateway_local"
		}
	case stream == nil && result.ProtocolValidatedSuccess:
		// Stream validators may accept an inferred end without a terminal
		// event. Only the stream observer knows whether one was received.
		o.ProtocolTerminalOutcome = "success"
	}
	kernel.Context(req.HTTP).RecordGatewayOutcome(o)
}
