package gatewaydispatch

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

type t388Audit struct {
	fakeAuditSink
	completions []CompleteAttemptInput
}

func (a *t388Audit) CompleteAttempt(id string, input CompleteAttemptInput) {
	a.fakeAuditSink.CompleteAttempt(id, input)
	a.completions = append(a.completions, input)
}

func TestT388TotalTimeAbortAudit(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	for _, fallback := range []bool{false, true} {
		name := "ordinary"
		if fallback {
			name = "grok_fallback"
		}
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			release := make(chan struct{})
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 && fallback {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("access denied"))
					return
				}
				<-release
			}))
			defer server.Close()
			defer close(release)
			engine, driver, dispatcher := newTestEngine(t)
			driver.urlByAccount = map[string][]string{"a-1": {"https://example.com/v1/chat/completions"}}
			if fallback {
				driver.urlByAccount["a-1"] = []string{"https://cli-chat-proxy.grok.com/v1/chat/completions"}
				driver.partsHeaders = map[string]string{"x-xai-token-auth": "xai-grok-cli"}
			}
			engine.Transport.URLPolicy = t382LocalURLPolicy{target: server.URL}
			args := fastDispatchArgs(t, newTestRequest(t, `{"model":"gpt-test","stream":true}`), testAccounts("a-1"))
			args.Settings.GatewayAttemptStartMinWindowMs = 0
			args.RequestCoordination.GatewayRequestWallBudget, _ = gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{RequestAcceptedAtMs: gatewayupstream.NowMs(), BudgetMs: ptrInt64(2350)}, nil)
			threshold := int64(80)
			args.RequestCoordination.NormalRouteSpeedFirstConfig = &gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig{TotalTimeDeadlineMs: &threshold}
			var decisions atomic.Int64
			args.RequestCoordination.OnNormalRouteTotalTimeDeadline = func(gatewayupstream.TotalTimeDeadlineDecisionInput, AccountCandidate, int64) FirstByteDeadlineAction {
				decisions.Add(1)
				return FirstByteDeadlineActionAbort
			}
			audit, metadata := &t388Audit{}, &frozenAudit{}
			args.AuditCapture = AuditCapture{Context: metadata, Sink: audit}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			args.Signal = ctx
			_, err := engine.FetchFirstAvailableUpstream(ctx, args)
			var cutoff *NormalRouteTotalTimeTimeoutError
			if !errors.As(err, &cutoff) || cutoff.TimeoutMs != threshold || decisions.Load() != 1 {
				t.Errorf("总时间错误或回调不符: err=%T %v decisions=%d", err, err, decisions.Load())
			}
			wantCalls := int64(1)
			if fallback {
				wantCalls = 2
			}
			if calls.Load() != wantCalls {
				t.Errorf("上游调用次数=%d want=%d", calls.Load(), wantCalls)
			}
			if audit.started != 1 || audit.completed != 1 || audit.failed != 0 || len(audit.completions) != 1 {
				t.Errorf("尝试审计次数 start=%d complete=%d failed=%d", audit.started, audit.completed, audit.failed)
			} else if got := audit.completions[0]; got.Success || got.ErrorPhase != "upstream_request" || got.ErrorCode != "normal_route_total_time_timeout" {
				t.Errorf("总时间中止审计分类错误: %+v", got)
			}
			if strings.Contains(logs.String(), "gateway_unproven_upstream_transport_failure") {
				t.Errorf("总时间中止产生传输告警: %s", logs.String())
			}
			for _, label := range metadata.metadata {
				if label == "gateway_unproven_upstream_transport_failure" {
					t.Errorf("总时间中止产生传输 metadata: %v", metadata.metadata)
				}
			}
			if dispatcher.handleErrorCalls.Load() != 0 || len(engine.Usage.(*fakeUsage).records) != 0 {
				t.Errorf("不应执行普通传输处理或新增 usage: calls=%d records=%d", dispatcher.handleErrorCalls.Load(), len(engine.Usage.(*fakeUsage).records))
			}
		})
	}
}

func TestT388UnprovenTransportKeepsAuditAndSanitizedWarning(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	h := newAttemptErrorHarness(t)
	audit, metadata := &t388Audit{}, &frozenAudit{}
	h.input.auditCapture = AuditCapture{Context: metadata, Sink: audit}
	failure := errors.New("dial tcp: connection refused token=sk-test-secret")
	_, kind, stop, err := h.errorContext(testAccounts("a-1")[0], failure, nil)
	if err != nil || kind != errorKindRethrow || stop.rethrown != failure {
		t.Errorf("原始错误应继续抛出: %v %v %v", kind, stop.rethrown, err)
	}
	if len(audit.completions) != 1 || audit.completions[0].ErrorPhase != "gateway_local_dispatch" || audit.completions[0].ErrorCode != "unproven_upstream_transport_failure" {
		t.Errorf("传输失败审计不符: %+v", audit.completions)
	}
	found := false
	for _, label := range metadata.metadata {
		if label == "gateway_unproven_upstream_transport_failure" {
			found = true
		}
	}
	if !found || !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "gateway_unproven_upstream_transport_failure") || strings.Contains(logs.String(), "sk-test-secret") {
		t.Errorf("传输告警或脱敏不符: metadata=%v log=%s", metadata.metadata, logs.String())
	}
}
