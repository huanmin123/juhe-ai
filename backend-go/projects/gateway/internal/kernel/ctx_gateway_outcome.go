package kernel

// GatewayOutcome carries evidence from the final response only. The chain
// discards retryable attempts before publishing their protocol outcome.
type GatewayOutcome struct {
	ProtocolTerminalOutcome string // success, failure, or unknown
	FailurePhase            string
	FailureOutcome          string // expected_failure or unexpected_failure
	Stream                  bool
	FirstOutputMs           *int64
	DownstreamFirstWriteMs  *int64
	DownstreamWriteMs       int64
	DownstreamMaxWriteMs    int64
}

type gatewayRequestSummary struct {
	GatewayOutcome
	retryWaitMs int64
	retried     bool
}

// RecordGatewayOutcome merges final observations under the same lock as
// summaryLogged. A protocol failure supersedes success, never the reverse.
func (ctx *RequestContext) RecordGatewayOutcome(o GatewayOutcome) {
	if ctx == nil {
		return
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if ctx.summaryLogged {
		return
	}
	s := &ctx.gatewaySummary
	if o.ProtocolTerminalOutcome == "failure" || (o.ProtocolTerminalOutcome == "success" && s.ProtocolTerminalOutcome != "failure") {
		s.ProtocolTerminalOutcome = o.ProtocolTerminalOutcome
	}
	if o.FailurePhase != "" {
		s.FailurePhase = o.FailurePhase
	}
	if o.FailureOutcome != "" {
		s.FailureOutcome = o.FailureOutcome
	}
	if o.Stream {
		s.Stream = true
		if o.FirstOutputMs != nil {
			s.FirstOutputMs = new(*o.FirstOutputMs)
		}
		if o.DownstreamFirstWriteMs != nil {
			s.DownstreamFirstWriteMs = new(*o.DownstreamFirstWriteMs)
		}
		s.DownstreamWriteMs = max(s.DownstreamWriteMs, o.DownstreamWriteMs)
		s.DownstreamMaxWriteMs = max(s.DownstreamMaxWriteMs, o.DownstreamMaxWriteMs)
	}
}

// RecordRetryWait accumulates only intervals ending at an actual retry.
func (ctx *RequestContext) RecordRetryWait(ms int64) {
	if ctx == nil {
		return
	}
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if !ctx.summaryLogged {
		ctx.gatewaySummary.retried = true
		ctx.gatewaySummary.retryWaitMs += ms
	}
}

func (s gatewayRequestSummary) resolve(statusCode *int, canceled bool) (outcome, reason string) {
	switch {
	case s.ProtocolTerminalOutcome == "failure" || s.FailurePhase != "":
		if s.ProtocolTerminalOutcome == "" {
			reason = "known_failure"
		}
		if s.FailureOutcome == "expected_failure" {
			return "expected_failure", reason
		}
		return "unexpected_failure", reason
	case s.ProtocolTerminalOutcome == "success":
		return "success", ""
	case canceled:
		return "aborted", "request_canceled"
	case s.Stream && (statusCode == nil || *statusCode >= 200 && *statusCode < 300):
		return "unknown", "stream_terminal_unknown"
	default:
		return resolveRequestSummaryOutcome(statusCode), "http_completed"
	}
}

func (s gatewayRequestSummary) addFields(fields map[string]any, reason string) {
	if s.ProtocolTerminalOutcome == "" {
		s.ProtocolTerminalOutcome = "unknown"
	}
	fields["protocolTerminalOutcome"] = s.ProtocolTerminalOutcome
	if reason != "" {
		fields["closeReason"] = reason
	}
	if s.FailurePhase != "" {
		fields["failurePhase"] = s.FailurePhase
	}
	if s.retried {
		fields["retryWaitMs"] = s.retryWaitMs
	}
	if s.Stream {
		if s.FirstOutputMs != nil {
			fields["firstOutputMs"] = *s.FirstOutputMs
		}
		if s.DownstreamFirstWriteMs != nil {
			fields["downstreamFirstWriteMs"] = *s.DownstreamFirstWriteMs
		}
		fields["downstreamWriteMs"] = s.DownstreamWriteMs
		fields["downstreamMaxWriteMs"] = s.DownstreamMaxWriteMs
	}
}
