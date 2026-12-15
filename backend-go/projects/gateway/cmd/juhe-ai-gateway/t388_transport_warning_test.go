package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
)

func TestT388DialWarningClassification(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	upstreamURL := server.URL + "/v1/chat/completions"
	_, dialErr := gatewaydispatch.RequestUpstream(context.Background(), upstreamURL, gatewaydispatch.UpstreamRequestOptions{
		Method: http.MethodPost, Body: []byte(`{"model":"gpt-test"}`), DisableTimeouts: true,
	}, gatewaydispatch.TransportDeps{})
	if dialErr == nil || !gatewaydispatch.IsDialPhaseStartedTransportError(dialErr) {
		t.Fatalf("应识别真实拨号失败: %v", dialErr)
	}

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	sink := &failureDispatchAuditSink{}
	affinity := &failureDispatchAffinity{}
	input := upstreamRequestErrorInput(dialErr, sink, nil)
	input.UpstreamURL = upstreamURL
	input.AttemptStartedAt = time.Now().UnixMilli()
	result, err := newFailureDispatcherForTest(affinity).HandleUpstreamRequestError(context.Background(), input)
	if err != nil || result.Action != gatewaydispatch.FailedResponseActionSkipAccount || result.LastAttempt == nil {
		t.Fatalf("拨号失败应跳过账户: result=%+v err=%v", result, err)
	}
	if len(sink.completions) != 1 || sink.completions[0].ErrorPhase != "upstream_request" || len(affinity.forgotten) != 1 {
		t.Fatal("拨号失败的审计或亲和清理不符")
	}
	var warning map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("解析日志: %v", err)
		}
		if record["event"] == "gateway_unproven_upstream_transport_failure" {
			t.Fatal("已证实拨号失败不得记为 unproven")
		}
		if record["event"] == "gateway_upstream_request_failed" {
			warning = record
		}
	}
	if warning == nil || warning["level"] != "WARN" || warning["upstreamUrl"] != upstreamURL || warning["failureClass"] != "transport" || warning["metricReasonClass"] != "transport" || warning["classificationReason"] != "upstream_transport_failure" {
		t.Fatalf("拨号失败告警分类不符: %v", warning)
	}
	if message, _ := warning["errorMessage"].(string); !strings.Contains(message, "connection refused") {
		t.Fatalf("告警缺少拨号诊断: %q", message)
	}
}
