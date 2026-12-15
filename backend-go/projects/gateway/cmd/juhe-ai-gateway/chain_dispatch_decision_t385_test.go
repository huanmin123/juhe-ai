package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

type t385FailingBucket struct{ chainProxyHealthRecorder }

func (*t385FailingBucket) RecordUpstreamFailureAsync(context.Context, gatewaydispatch.AccountCandidate, string) error {
	return errors.New("sensitive-store-detail")
}

func TestT385ResponseBucketWarning(t *testing.T) {
	h := newNonStreamFailureHarness(t)
	h.loop.c.engine.ProxyHealth = &t385FailingBucket{}
	var b bytes.Buffer
	h.loop.c.observability = newSlogObservability(slog.New(slog.NewJSONHandler(&b, nil)), gatewaypreauth.SystemClock{})
	h.loop.current.UsageContext.TraceID = "test-bucket"
	status, _, _ := h.call(t, "acc_1", &nonStreamFailureBody{err: errors.New("connection reset by peer")}, "application/json")
	log := b.String()
	if status != http.StatusServiceUnavailable || !strings.Contains(log, "gateway_upstream_bucket_failure_record_failed") || !strings.Contains(log, "test-bucket") || strings.Contains(log, "sensitive-store-detail") {
		t.Fatalf("status=%d logs=%s", status, log)
	}
}

func TestT385DecisionSummaryToLog(t *testing.T) {
	for _, n := range []int{20, 21, 130} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			exp := &gatewayhotquality.HotQualityCandidateSelectionExplanation{SpeedThresholdMs: 1000}
			if n == 21 {
				exp.SpeedThresholdMs = 0
			}
			ranks := make(map[string]int)
			input := gatewaydispatch.DispatchDecisionSummaryInput{CandidateTotal: n * 2, HotQualityExplanation: exp,
				ModelPriority: &gatewayrouting.GatewayAccountModelPriority{RankByAccountID: ranks}}
			for i := 0; i < n; i++ {
				id := "a-" + strconv.Itoa(i)
				exp.CandidateOrderDetails = append(exp.CandidateOrderDetails, gatewayhotquality.HotQualityCandidateOrderDetail{AccountID: id})
				input.PreFilterSkipped = append(input.PreFilterSkipped, gatewaydispatch.AccountSkip{AccountID: "pre-" + id, Reason: "model_not_matched"})
				ranks["unsupported-"+id] = gatewaydispatch.ModelPriorityRankUnsupported
				input.Eligible = append(input.Eligible, gatewaydispatch.AccountCandidate{ID: id})
				input.Busy = append(input.Busy, id)
				input.Suppressed = append(input.Suppressed, "s-"+id)
				input.Degraded = append(input.Degraded, "d-"+id)
				input.Avoided = append(input.Avoided, "v-"+id)
			}
			// 准备阶段改选后，热质量解释仍保留原来的首项。
			input.Eligible[0], input.Eligible[1] = input.Eligible[1], input.Eligible[0]
			summary := gatewaydispatch.BuildDispatchDecisionSummary(input)
			var b bytes.Buffer
			newChainDispatchDecisionObserver(slog.New(slog.NewJSONHandler(&b, nil)))(gatewaydispatch.DispatchDecisionEvent{TraceID: "t385", Summary: summary})
			var row map[string]any
			if err := json.Unmarshal(b.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			for k, flag := range map[string]string{"candidateOrder": "candidateOrderTruncated", "preFilterSkipped": "preFilterSkippedTruncated", "skippedTop": "skippedTopTruncated", "busyAccountIds": "busyTruncated", "suppressedAccountIds": "suppressedTruncated", "degradedAccountIds": "degradedTruncated", "avoidedAccountIds": "avoidedTruncated"} {
				items, _ := row[k].([]any)
				if len(items) != 20 {
					t.Errorf("%s length=%d, want 20", k, len(items))
				}
				if value, ok := row[flag]; ok != (n > 20) || ok && value != true {
					t.Errorf("%s=%v, n=%d", flag, value, n)
				}
			}
			if row["skippedCount"] != float64(n) || row["preFilterSkippedCount"] != float64(n) || summary.AuditMetadata()["skippedCount"] != float64(n) {
				t.Errorf("counts skipped=%v preFilter=%v, want %d", row["skippedCount"], row["preFilterSkippedCount"], n)
			}
			if exp.SpeedThresholdMs == 0 && (row["speedThresholdMs"] != nil || row["speedBaseEwmaMs"] != nil) {
				t.Error("unknown speed must not produce a speed window")
			}
			if row["traceId"] != "t385" || row["selectedAccountStage"] != "prepared" || row["selectedAccountId"] != "a-1" || row["candidateOrderStage"] != "hot_quality" {
				t.Fatal("trace or decision stage missing")
			}
			if row["candidateOrder"].([]any)[0].(map[string]any)["id"] != "a-0" {
				t.Error("quality order overwritten by prepared order")
			}
		})
	}
}
