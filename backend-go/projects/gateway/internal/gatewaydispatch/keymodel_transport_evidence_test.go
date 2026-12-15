package gatewaydispatch

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

func TestKeyModelTransportEvidence(t *testing.T) {
	startedEOF := func() error { return &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: io.EOF}} }
	dial := func(proxy ProxyFailureKind) error {
		return &PrimaryStartedGatewayTransportError{Err: &DialPhaseTransportError{Err: &StartedTransportError{Err: errors.New("dial failed")}, ProxyFailure: proxy}}
	}
	cases := []struct {
		name        string
		failure     error
		cancelled   bool
		policy      bool
		dispatcher  *handoffStubFailureDispatcher
		wantFailure bool
	}{
		{name: "upstream_eof", failure: startedEOF(), wantFailure: true},
		{name: "dial_skip", failure: dial(ProxyFailureKind(0))},
		{name: "dial_dispatcher_error", failure: dial(ProxyFailureKind(0)), dispatcher: &handoffStubFailureDispatcher{err: errors.New("dispatcher error")}},
		{name: "dial_tail", failure: dial(ProxyFailureKind(0)), dispatcher: &handoffStubFailureDispatcher{action: "unexpected"}},
		{name: "proxy", failure: dial(ProxyFailureConnect)},
		{name: "cancelled", failure: startedEOF(), cancelled: true},
		{name: "policy_cutover", failure: &GatewayFirstByteTimeoutError{Message: "cutover", Source: FirstByteTimeoutSourceConfiguredDeadline}, policy: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newAttemptErrorHarness(t)
			if tc.dispatcher == nil {
				h.engine.FailureDispatcher = &handoffStubFailureDispatcher{action: FailedResponseActionSkipAccount}
			} else {
				h.engine.FailureDispatcher = tc.dispatcher
			}
			store := newHandoffProbeKeyModelStore()
			scheduler := &handoffRenewalScheduler{}
			attempt := newHandoffRealKeyModelAttempt(t, store, scheduler)
			_, kind, stop, err := h.errorContext(testAccounts("a-1")[0], tc.failure, func(c *upstreamAttemptErrorContext) {
				c.keyModelAttempt = attempt
				if tc.cancelled {
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					c.loop.signal = ctx
				}
				if tc.policy {
					c.normalRouteFirstByteDeadline = &gatewayrouting.NormalRouteAttemptFirstByteDeadline{LimitingFactor: gatewayrouting.FirstByteLimitingFactorConfigured}
				}
			})
			if tc.dispatcher != nil && tc.dispatcher.err != nil {
				if !errors.Is(err, tc.dispatcher.err) {
					t.Fatalf("派发错误未原样返回: %v", err)
				}
			} else if err != nil {
				t.Fatalf("意外错误: %v", err)
			}
			if !tc.cancelled && !tc.policy && (kind != errorKindHandled || stop.kind != errorStopSkipAccount) {
				if tc.dispatcher == nil || tc.dispatcher.err == nil {
					t.Fatalf("应跳过账户: kind=%v stop=%v", kind, stop.kind)
				}
			}
			assertHandedOffPermitSettled(t, store, attempt, tc.wantFailure)
			_ = attempt.ReportUnknown(context.Background())
			_ = attempt.ReportUpstreamNotComplete(context.Background())
			assertHandedOffPermitSettled(t, store, attempt, tc.wantFailure)
			if !scheduler.allCancelled() {
				t.Fatal("结算后续租 timer 未取消")
			}
		})
	}
}
