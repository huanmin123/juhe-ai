package modelcheckowner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

func TestProgressEvaluationMessageFallback(t *testing.T) {
	if got := progressEvaluationMessage(map[string]any{"message": "评分说明"}); got != "评分说明" {
		t.Fatalf("message=%q", got)
	}
	if got := progressEvaluationMessage(map[string]any{"message": "  ", "error": "J3b probe timed out"}); got != "J3b probe timed out" {
		t.Fatalf("error fallback=%q", got)
	}
	if got := progressEvaluationMessage(map[string]any{"reason": "模型未能输出有效对比判定"}); got != "模型未能输出有效对比判定" {
		t.Fatalf("reason fallback=%q", got)
	}
	if got := progressEvaluationMessage(map[string]any{}); got != "无附加说明" {
		t.Fatalf("empty placeholder=%q", got)
	}
}

func TestProgressAttemptCount(t *testing.T) {
	if got := progressAttemptCount(map[string]any{"attempts": []map[string]any{{}, {}, {}}}); got != 3 {
		t.Fatalf("structured attempts=%d", got)
	}
	if got := progressAttemptCount(map[string]any{"attempts": []any{map[string]any{}, map[string]any{}}}); got != 2 {
		t.Fatalf("decoded attempts=%d", got)
	}
	if got := progressAttemptCount(map[string]any{"retryAttemptCount": 2}); got != 3 {
		t.Fatalf("retry fallback=%d", got)
	}
	if got := progressAttemptCount(map[string]any{"attempts": []map[string]any{}}); got != 0 {
		t.Fatalf("empty attempts=%d", got)
	}
}

func TestProgressEvaluationMessageTranslatesScopeReasonCodes(t *testing.T) {
	cases := map[string]string{
		"protocol_scope_not_applicable":   "当前协议不适用该检测项",
		"provider_scope_not_applicable":   "当前供应商不适用该检测项",
		"trusted_comparison_not_attached": "未配置可信对比账户",
		"comparison_model_unavailable":    "可信对比模型不可用",
		"quiz_questions_unavailable":      "配置的题目在运行时全部失效",
	}
	for code, want := range cases {
		if got := progressEvaluationMessage(map[string]any{"reason": code}); got != want {
			t.Fatalf("reason %q => %q, want %q", code, got, want)
		}
	}
}

func TestProgressTerminalStopsRunScope(t *testing.T) {
	cases := []struct {
		kind string
		want bool
	}{
		{kind: "protocol_basic", want: true},
		{kind: "custom_quiz", want: true},
		{kind: "local.stability", want: true},
		{kind: "distribution_similarity", want: false},
		{kind: "trusted_comparison.protocol_basic", want: false},
		{kind: "trusted_comparison.comparison", want: false},
	}
	for _, testCase := range cases {
		got := progressTerminalStopsRun(modelcheckprobe.Evaluation{Kind: testCase.kind})
		if got != testCase.want {
			t.Fatalf("kind %q stopsRun=%v, want %v", testCase.kind, got, testCase.want)
		}
	}
}

func TestAdaptFrontendProgressEventCarriesTerminalContext(t *testing.T) {
	request := RunRequest{TargetID: "acc-1", Model: "gpt-5.6", Profile: "quick"}
	payload, ok := adaptFrontendProgressEvent(ProgressEvent{Kind: "item_completed", Data: map[string]any{
		"itemKey": "identity_extraction", "itemType": "identity_extraction", "status": "skipped",
		"score": 0, "maxScore": 0, "message": "J3b probe timed out",
		"terminalFailure": true, "attemptCount": 3, "modelCheckUnverified": true,
	}}, request)
	if !ok || payload["terminalFailure"] != true || payload["attemptCount"] != 3 || payload["modelCheckUnverified"] != true {
		t.Fatalf("item_completed terminal fields=%v", payload)
	}
	payload, ok = adaptFrontendProgressEvent(ProgressEvent{Kind: "run_completed", Data: map[string]any{
		"runId": "run-1", "status": "completed", "level": "unavailable", "score": 100, "maxScore": 100,
		"message": "检测完成", "modelCheckUnverified": true, "customQuizEnabled": true, "customQuizExecuted": false,
		"customQuizSkipReason": "prior_terminal_failure",
	}}, request)
	if !ok || payload["modelCheckUnverified"] != true || payload["customQuizEnabled"] != true || payload["customQuizExecuted"] != false || payload["customQuizSkipReason"] != "prior_terminal_failure" {
		t.Fatalf("run_completed quiz fields=%v", payload)
	}
}

func TestModelCheckUnverifiedScopesTimeoutPenalty(t *testing.T) {
	coreTimeout := []modelcheckprobe.Evaluation{{
		Kind:     "target.protocol_basic",
		Evidence: map[string]any{"requestFailure": true, "terminalFailure": true, "error": "J3b probe timed out"},
	}}
	if !modelcheckprobe.SummarizeChecksWithTimeoutPenalty(coreTimeout, false, "quick", false).ModelCheckUnverified {
		t.Fatal("超时处罚关闭时核心超时终态证据必须置 modelCheckUnverified")
	}
	if modelcheckprobe.SummarizeChecksWithTimeoutPenalty(coreTimeout, false, "quick", true).ModelCheckUnverified {
		t.Fatal("超时处罚开启时目标侧核心超时终态证据必须豁免")
	}
	// 辅助项超时仍属未验证；可信对比项不带目标侧证据也不得豁免。
	for _, kind := range []string{"identity_extraction", "trusted_comparison.protocol_basic"} {
		items := []modelcheckprobe.Evaluation{{Kind: kind, Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe timed out"}}}
		if !modelcheckprobe.SummarizeChecksWithTimeoutPenalty(items, false, "quick", true).ModelCheckUnverified {
			t.Fatalf("%s 超时终态仍必须置 modelCheckUnverified", kind)
		}
	}
	// 题库超时终态按失败计入，随超时处罚一起豁免；同形态非超时错误不豁免。
	quizTimeout := []modelcheckprobe.Evaluation{{Kind: "custom_quiz", Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe timed out"}}}
	if modelcheckprobe.SummarizeChecksWithTimeoutPenalty(quizTimeout, false, "quick", true).ModelCheckUnverified {
		t.Fatal("按失败计入的题库超时终态必须豁免")
	}
	quizCanceled := []modelcheckprobe.Evaluation{{Kind: "custom_quiz", Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe canceled"}}}
	if !modelcheckprobe.SummarizeChecksWithTimeoutPenalty(quizCanceled, false, "quick", true).ModelCheckUnverified {
		t.Fatal("非超时题库终态必须置 modelCheckUnverified")
	}
}

func TestCoreProtocolTimeoutPenaltyEvidenceScope(t *testing.T) {
	timeoutEvidence := map[string]any{"terminalFailure": true, "error": "J3b probe timed out"}
	for _, kind := range []string{"protocol_basic", "protocol_stream", "responses_stream"} {
		if !modelcheckprobe.IsCoreProtocolTimeoutPenaltyEvidence(kind, timeoutEvidence) {
			t.Fatalf("%s 超时终态必须命中核心超时证据", kind)
		}
	}
	for _, kind := range []string{"custom_quiz", "identity_extraction", "trusted_comparison.protocol_basic"} {
		if modelcheckprobe.IsCoreProtocolTimeoutPenaltyEvidence(kind, timeoutEvidence) {
			t.Fatalf("%s 不得命中核心超时证据", kind)
		}
	}
	if modelcheckprobe.IsCoreProtocolTimeoutPenaltyEvidence("protocol_basic", map[string]any{"terminalFailure": true, "error": "J3b probe canceled"}) {
		t.Fatal("非超时错误不得命中核心超时证据")
	}
}

// BUG-0259 / §1.2：核心协议探针的终态请求失败同样必须抑制质量判定，与
// basic 终态失败走同一 modelCheckUnverified 门（超时处罚关闭口径）。
func TestUnverifiedTerminalEvidenceCoversCoreProbes(t *testing.T) {
	for _, kind := range []string{"protocol_basic", "protocol_stream", "responses_stream"} {
		items := []modelcheckprobe.Evaluation{{
			Kind:     kind,
			Evidence: map[string]any{"requestFailure": true, "terminalFailure": true},
		}}
		if !modelcheckprobe.SummarizeChecksWithTimeoutPenalty(items, false, "quick", false).ModelCheckUnverified {
			t.Fatalf("%s 终态失败必须抑制质量判定", kind)
		}
	}
	// 无 terminalFailure 的请求失败证据（重试中非终态）不得抑制。
	items := []modelcheckprobe.Evaluation{{
		Kind:     "custom_quiz",
		Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true},
	}}
	if modelcheckprobe.SummarizeChecksWithTimeoutPenalty(items, false, "quick", false).ModelCheckUnverified {
		t.Fatal("request failure without terminal evidence must not suppress the quality decision")
	}
}

// BUG-0259 / §1.2：核心协议探针（protocol_basic）重试后仍非 HTTP 200 时整轮
// 判 unavailable，且必须抑制质量判定（not_triggered、不处罚、不写健康事实），
// 不得按部分证据正常计分为达标。
//
// 本用例走 w14mRuntimeDB failpoint 注入臂（随 w14m 批次迁移）。
func TestRuntimeSuppressesQualityDecisionOnCoreProbeTerminalFailure(t *testing.T) {
	server := w14mNewProbeServer(t, func(string) (int, string) {
		return http.StatusServiceUnavailable, `{"error":"core probe unavailable"}`
	})
	store, fp := w14mRuntimeDB(t)
	fp.disarm()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	enforcement := &countingEnforcement{}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: store, OwnerID: "gateway-b0259", Now: w14mFrozenNow, Resolve: w14mResolveOK(server.URL), Projector: &QualityProjector{Store: store, Enforcement: enforcement}}
	request := w14mQuickRequest()
	request.Threshold = 70
	request.ProviderCode = "gpt"
	request.TriggerKind = "scheduled"
	result, err := runtime.Run(context.Background(), request)
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var level string
	if err := store.db.QueryRow(`SELECT level FROM model_check_runs WHERE id=?`, result.RunID).Scan(&level); err != nil || level != "unavailable" {
		t.Fatalf("level=%q err=%v，核心探针终态失败必须判整轮不可用", level, err)
	}
	data, ok := result.Data.(map[string]any)
	if !ok || data["modelCheckUnverified"] != true {
		t.Fatalf("data=%v，want modelCheckUnverified=true", result.Data)
	}
	if reason, _ := data["qualityDecisionSuppressedReason"].(string); reason != "未形成质量判定证据" {
		t.Fatalf("qualityDecisionSuppressedReason=%v", data["qualityDecisionSuppressedReason"])
	}
	var decision string
	if err := store.db.QueryRow(`SELECT quality_decision_json FROM model_check_runs WHERE id=?`, result.RunID).Scan(&decision); err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal([]byte(decision), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["result"] != "not_triggered" || fields["triggered"] != false || fields["modelCheckUnverified"] != true || fields["qualityDecisionSuppressedReason"] != "未形成质量判定证据" {
		t.Fatalf("decision=%+v", fields)
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM account_quality_health_hourly`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("健康事实行数=%d err=%v，抑制链路不得写质量健康失败统计", count, err)
	}
	if enforcement.calls != 0 {
		t.Fatalf("处罚调用次数=%d，终态失败不得处罚", enforcement.calls)
	}
}

func TestRuntimeExecutesAndPersistsBasicProbe(t *testing.T) {
	tdb := newJ3BPGTestDatabase(t, j3bRuntimeFixtureDDLs()...)
	store, err := OpenStore(j3bPGConfig(tdb.DSN))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("unexpected probe path %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(string(body), "record_model_check"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output":[{"type":"function_call","name":"record_model_check","arguments":"{\"code\":\"ok\",\"count\":1}"}],"usage":{"total_tokens":2}}`))
		case strings.Contains(string(body), "VECTOR"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"VECTOR","usage":{"total_tokens":2}}`))
		case strings.Contains(string(body), "status"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"status\":\"ok\",\"value\":7}","usage":{"total_tokens":2}}`))
		default:
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
		}
	}))
	defer server.Close()
	now := time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC)
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: store, OwnerID: "gateway-1", Now: func() time.Time { return now }, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: server.URL + "/v1", TargetName: "Runtime Account", TargetOwnerSystemAccountID: "sys", GroupID: "group-runtime", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", DispatchRevision: 3}, nil
	}}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", ManualEnforcementEnabled: true, OwnPhysicalAccount: true})
	if err != nil || result.Status != string(RunCompleted) || result.RunID == "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("runtime result data=%T, want map", result.Data)
	}
	// quick 通用证据族（basic + 身份三项 + usage）全部产出，失败项也属于已形成
	// 回执，故 evidenceFormed/trustFormed 为 true；等级仍由题库缺失收敛 uncertain。
	if formed, ok := data["evidenceFormed"].(bool); !ok || !formed {
		t.Fatalf("quick profile evidenceFormed=%v, want explicit true", data["evidenceFormed"])
	}
	if trusted, ok := data["trustFormed"].(bool); !ok || !trusted {
		t.Fatalf("quick profile trustFormed=%v, want explicit true", data["trustFormed"])
	}
	var status, targetName, targetOwner, groupID, traceID string
	if err := store.db.QueryRow(j3bQ(`SELECT status,target_name,target_owner_system_account_id,group_id,trace_id FROM model_check_runs WHERE id=?`), result.RunID).Scan(&status, &targetName, &targetOwner, &groupID, &traceID); err != nil || status != string(RunCompleted) || targetName != "Runtime Account" || targetOwner != "sys" || groupID != "group-runtime" || traceID == "" {
		t.Fatalf("run projection status=%s targetName=%q targetOwner=%q groupID=%q traceID=%q err=%v", status, targetName, targetOwner, groupID, traceID, err)
	}
	var requestSummary string
	if err := store.db.QueryRow(j3bQ(`SELECT request_summary_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&requestSummary); err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]any
	if err := json.Unmarshal([]byte(requestSummary), &snapshot); err != nil || snapshot["targetName"] != "Runtime Account" || snapshot["targetOwnerSystemAccountId"] != "sys" || snapshot["groupId"] != "group-runtime" || snapshot["traceId"] != traceID || snapshot["configRevision"] != "cfg-1" || snapshot["policyRevision"] != "pol-1" || snapshot["manualEnforcementEnabled"] != true || snapshot["ownPhysicalAccount"] != true {
		t.Fatalf("request snapshot=%s err=%v", requestSummary, err)
	}
	var count int
	// quick 通用套件：protocol_basic + usage_shape + 身份三项（自报/提取/锚点）。
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_items WHERE run_id=?`), result.RunID).Scan(&count); err != nil || count != 5 {
		t.Fatalf("item count=%d err=%v", count, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=?`), result.RunID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("quick observation count=%d err=%v, quick checks must be diagnostic-only", count, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_trust_observation_receipts`)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("quick trust receipt count=%d err=%v", count, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=? AND aggregation_completed_at IS NOT NULL`), result.RunID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("quick consumed observation count=%d err=%v", count, err)
	}
	var observationCount int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_account_trust_results WHERE system_account_id='sys' AND account_id='acct' AND requested_model='gpt-5.6-sol'`)).Scan(&observationCount); err != nil || observationCount != 0 {
		t.Fatalf("quick trust latest rows=%d err=%v, quick checks must not update latest", observationCount, err)
	}
	var evidenceSummary string
	if err := store.db.QueryRow(j3bQ(`SELECT request_summary_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&evidenceSummary); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(evidenceSummary, server.URL) {
		t.Fatalf("durable request summary leaked endpoint: %s", evidenceSummary)
	}
}

func TestRuntimeKeepsHTTP200QualityFailureCompleted(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"WRONG-CONTENT","usage":{"total_tokens":2}}`))
	}))
	defer server.Close()
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-quality",
		Now:     func() time.Time { return time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC) },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", DispatchRevision: 1}, nil
		},
	}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("HTTP 200 quality failure must complete durably: result=%+v err=%v", result, err)
	}
	var status string
	if err := store.db.QueryRow(j3bQ(`SELECT status FROM model_check_runs WHERE id=?`), result.RunID).Scan(&status); err != nil || status != string(RunCompleted) {
		t.Fatalf("durable status=%q err=%v, want completed", status, err)
	}
	var itemCount int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_items WHERE run_id=?`), result.RunID).Scan(&itemCount); err != nil || itemCount == 0 {
		t.Fatalf("quality result item count=%d err=%v, want at least one", itemCount, err)
	}
	var level string
	if err := store.db.QueryRow(j3bQ(`SELECT level FROM model_check_runs WHERE id=?`), result.RunID).Scan(&level); err != nil || level == "likely" || level == "high_confidence" {
		t.Fatalf("negative HTTP 200 evidence level=%q err=%v, want non-positive quality level", level, err)
	}
}

// quality_decision_json v2：finalize 写入判定基础字段，健康投影完成后由
// MergeRunQualityDecision 增补处罚结果字段；RunResult.Data 暴露 profile 与
// hardFailure 供恢复门槛使用。
func TestRuntimeWritesQualityDecisionV2Fields(t *testing.T) {
	// 题库唯一质量分：用两道均判失败的题目构造真实低分（0 < 80），验证
	// finalize 基础字段与健康/处罚投影增补字段，而不是用无题库的协议警告
	// 伪造质量失败。
	questions := []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "QUESTION-TWO：天空颜色", ReferenceAnswer: "蓝色"},
	}
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, questions, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "Reference answer:") {
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"fail\",\"reason\":\"答案与参考不符\"}","usage":{"total_tokens":2}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	defer store.Close()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	enforcement := &countingEnforcement{}
	runtime.Projector = &QualityProjector{Store: store, Enforcement: enforcement}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ProviderCode: "gpt", Threshold: 80, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", CustomQuestionIds: []string{"q1", "q2"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("runtime result data=%T, want map", result.Data)
	}
	if data["profile"] != "quick" {
		t.Fatalf("result data profile=%v", data["profile"])
	}
	if hardFailure, ok := data["hardFailure"].(bool); !ok || hardFailure {
		t.Fatalf("result data hardFailure=%v", data["hardFailure"])
	}
	var decision string
	if err := store.db.QueryRow(j3bQ(`SELECT quality_decision_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&decision); err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal([]byte(decision), &fields); err != nil {
		t.Fatal(err)
	}
	// finalize 基础字段。
	if fields["triggerKind"] != "scheduled" || fields["triggered"] != true || fields["hardFailure"] != false || fields["configuredAction"] != "quality_isolate" || fields["decidedAt"] == "" {
		t.Fatalf("decision base fields=%+v", fields)
	}
	if _, ok := fields["reasonCodes"].([]any); !ok {
		t.Fatalf("decision reasonCodes=%v", fields["reasonCodes"])
	}
	if score, ok := fields["score"].(float64); !ok || score != 0 || fields["scoreAvailable"] != true || fields["scoreComplete"] != true || fields["scoreBasis"] != "custom_quiz" {
		t.Fatalf("decision score=%v available=%v complete=%v basis=%v", fields["score"], fields["scoreAvailable"], fields["scoreComplete"], fields["scoreBasis"])
	}
	if threshold, ok := fields["threshold"].(float64); !ok || threshold != 80 {
		t.Fatalf("decision threshold=%v", fields["threshold"])
	}
	// 投影增补字段：低分触发处罚并同步健康事实。
	if fields["result"] != "applied" || fields["healthSyncResult"] != "applied" || fields["enforcementId"] != "enf-counting" || fields["generation"] != float64(1) || fields["beforeStatus"] != "active" || fields["afterStatus"] != "quality_isolated" || fields["recoveryDueAt"] == "" || fields["healthStatHour"] == "" {
		t.Fatalf("decision merged fields=%+v", fields)
	}
	if enforcement.calls != 1 {
		t.Fatalf("enforcement calls=%d", enforcement.calls)
	}
}

// 超时处罚审计契约：quality_decision_json 始终写入 timeoutPenaltyEnabled /
// timeoutPenaltyTriggered 两键（关闭或无超时证据时为 false）。无超时证据时
// 开关本身不改变任何判定（分数、层级、处罚均与关闭时同形）。
func TestRuntimeWritesTimeoutPenaltyDecisionKeys(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"WRONG-CONTENT","usage":{"total_tokens":2}}`))
	}))
	defer server.Close()
	enforcement := &countingEnforcement{}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-timeout-penalty",
		Now:     func() time.Time { return time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC) },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", DispatchRevision: 1}, nil
		},
		Projector: &QualityProjector{Store: store, Enforcement: enforcement},
	}
	readDecision := func(t *testing.T, runID string) map[string]any {
		t.Helper()
		var decision string
		if err := store.db.QueryRow(j3bQ(`SELECT quality_decision_json FROM model_check_runs WHERE id=?`), runID).Scan(&decision); err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		if err := json.Unmarshal([]byte(decision), &fields); err != nil {
			t.Fatalf("decision=%s err=%v", decision, err)
		}
		return fields
	}
	readPolicySnapshot := func(t *testing.T, runID string) map[string]any {
		t.Helper()
		var snapshot string
		if err := store.db.QueryRow(j3bQ(`SELECT policy_snapshot_json FROM model_check_runs WHERE id=?`), runID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		if err := json.Unmarshal([]byte(snapshot), &fields); err != nil {
			t.Fatalf("policy snapshot=%s err=%v", snapshot, err)
		}
		return fields
	}
	for _, enabled := range []bool{false, true} {
		result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ProviderCode: "openai", Threshold: 80, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TimeoutPenaltyEnabled: enabled})
		if err != nil || result.Status != string(RunCompleted) {
			t.Fatalf("enabled=%v result=%+v err=%v", enabled, result, err)
		}
		fields := readDecision(t, result.RunID)
		if fields["timeoutPenaltyEnabled"] != enabled {
			t.Fatalf("enabled=%v timeoutPenaltyEnabled=%v", enabled, fields["timeoutPenaltyEnabled"])
		}
		// 本次运行没有超时证据：触发标记必须为 false。
		if fields["timeoutPenaltyTriggered"] != false {
			t.Fatalf("enabled=%v timeoutPenaltyTriggered=%v", enabled, fields["timeoutPenaltyTriggered"])
		}
		// 不可变策略快照必须记录同一开关现值。
		policy := readPolicySnapshot(t, result.RunID)
		if policy["timeoutPenaltyEnabled"] != enabled {
			t.Fatalf("enabled=%v policy snapshot timeoutPenaltyEnabled=%v", enabled, policy["timeoutPenaltyEnabled"])
		}
	}
}

func TestRuntimeRejectsIncompleteTargetContract(t *testing.T) {
	store := &Store{}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: store, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: "https://example.invalid", Prompt: "OK", DispatchRevision: 3}, nil
	}}
	base := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick"}
	for name, request := range map[string]RunRequest{
		"missing target type": func() RunRequest { value := base; value.TargetType = "group"; return value }(),
		"missing profile":     func() RunRequest { value := base; value.Profile = ""; return value }(),
		"invalid profile":     func() RunRequest { value := base; value.Profile = "fast"; return value }(),
		"missing actor":       func() RunRequest { value := base; value.ActorSystemAccountID = ""; return value }(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := runtime.Run(context.Background(), request); err == nil {
				t.Fatal("invalid runtime request must be rejected")
			}
		})
	}
}

func TestRuntimeRejectsStaleDispatchRevision(t *testing.T) {
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: &Store{}, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: "https://example.invalid", Prompt: "OK", DispatchRevision: 7}, nil
	}}
	request := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", DispatchRevision: 6}
	if _, err := runtime.Run(context.Background(), request); err == nil || !strings.Contains(err.Error(), "dispatch revision") {
		t.Fatalf("stale dispatch revision must be rejected, err=%v", err)
	}
}

func TestRuntimeRejectsStaleSourceRevision(t *testing.T) {
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: &Store{}, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: "https://example.invalid", Prompt: "OK", DispatchRevision: 7, SourceConfigRevision: "source-7", SourceDispatchRevision: 9}, nil
	}}
	base := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick"}
	t.Run("config", func(t *testing.T) {
		request := base
		request.SourceConfigRevision = "source-6"
		if _, err := runtime.Run(context.Background(), request); err == nil || !strings.Contains(err.Error(), "source account config revision") {
			t.Fatalf("stale source config revision must be rejected, err=%v", err)
		}
	})
	t.Run("dispatch", func(t *testing.T) {
		request := base
		request.SourceDispatchRevision = 8
		if _, err := runtime.Run(context.Background(), request); err == nil || !strings.Contains(err.Error(), "source account dispatch revision") {
			t.Fatalf("stale source dispatch revision must be rejected, err=%v", err)
		}
	})
}

func TestRuntimeRejectsStaleTrustedComparisonRevision(t *testing.T) {
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store: &Store{},
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: "https://target.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 3, ConfigRevision: "cfg-1", SourceConfigRevision: "src-1", SourceDispatchRevision: 4}, nil
		},
		ResolveComparison: func(_ context.Context, request RunRequest) (Target, error) {
			if request.TargetID != "comparison" || request.ConfigRevision != "cfg-2" || request.DispatchRevision != 8 || request.SourceConfigRevision != "src-2" || request.SourceDispatchRevision != 9 {
				return Target{}, fmt.Errorf("comparison resolver received incomplete frozen revisions: %+v", request)
			}
			return Target{Endpoint: "https://comparison.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 8, ConfigRevision: "cfg-2", SourceConfigRevision: "src-2", SourceDispatchRevision: 9}, nil
		},
	}
	base := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "target", Model: "gpt-5.6", Profile: "full", TrustedComparison: true, TrustedComparisonAccountID: "comparison", TrustedComparisonSystemAccountID: "comparison-sys", ConfigRevision: "cfg-1", TrustedComparisonConfigRevision: "cfg-2", TrustedComparisonDispatchRevision: 8, TrustedComparisonSourceConfigRevision: "src-2", TrustedComparisonSourceDispatchRevision: 9}
	for name, mutate := range map[string]func(*RunRequest){
		"system account":  func(request *RunRequest) { request.TrustedComparisonSystemAccountID = "" },
		"dispatch":        func(request *RunRequest) { request.TrustedComparisonDispatchRevision = 7 },
		"source config":   func(request *RunRequest) { request.TrustedComparisonSourceConfigRevision = "src-1" },
		"source dispatch": func(request *RunRequest) { request.TrustedComparisonSourceDispatchRevision = 8 },
	} {
		t.Run(name, func(t *testing.T) {
			request := base
			mutate(&request)
			if _, err := runtime.Run(context.Background(), request); err == nil || !strings.Contains(err.Error(), "trusted comparison") {
				t.Fatalf("stale trusted comparison revision must be rejected, err=%v", err)
			}
		})
	}
}

func TestRuntimeRejectsIncompatibleTrustedComparisonProfile(t *testing.T) {
	baseTarget := Target{Endpoint: "https://target.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 3, ConfigRevision: "cfg-1", SourceConfigRevision: "src-1", SourceDispatchRevision: 4}
	baseRequest := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "target", Model: "gpt-5.6", Profile: "full", TrustedComparison: true, TrustedComparisonAccountID: "comparison", TrustedComparisonSystemAccountID: "comparison-sys", ConfigRevision: "cfg-1", TrustedComparisonConfigRevision: "cfg-2", TrustedComparisonDispatchRevision: 8, TrustedComparisonSourceConfigRevision: "src-2", TrustedComparisonSourceDispatchRevision: 9}
	for name, comparison := range map[string]Target{
		"provider":        {Endpoint: "https://comparison.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "gemini", ProviderProtocolProfileID: "profile_gemini_openai_chat_v1beta", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 8, ConfigRevision: "cfg-2", SourceConfigRevision: "src-2", SourceDispatchRevision: 9},
		"protocol":        {Endpoint: "https://comparison.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", Protocol: modelcheckprotocol.ProtocolOpenAIChat, DispatchRevision: 8, ConfigRevision: "cfg-2", SourceConfigRevision: "src-2", SourceDispatchRevision: 9},
		"profile":         {Endpoint: "https://comparison.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_other_v1", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 8, ConfigRevision: "cfg-2", SourceConfigRevision: "src-2", SourceDispatchRevision: 9},
		"missing profile": {Endpoint: "https://comparison.example", Prompt: "OK", UpstreamModel: "gpt-5.6", ProviderCode: "openai", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 8, ConfigRevision: "cfg-2", SourceConfigRevision: "src-2", SourceDispatchRevision: 9},
	} {
		t.Run(name, func(t *testing.T) {
			runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: &Store{}, Resolve: func(context.Context, RunRequest) (Target, error) { return baseTarget, nil }, ResolveComparison: func(context.Context, RunRequest) (Target, error) { return comparison, nil }}
			if _, err := runtime.Run(context.Background(), baseRequest); err == nil || !strings.Contains(err.Error(), "trusted comparison") {
				t.Fatalf("incompatible trusted comparison must be rejected, err=%v", err)
			}
		})
	}
}

func TestRuntimeManualEnforcementRequiresEnabledPhysicalAccount(t *testing.T) {
	for name, input := range map[string]struct {
		trigger string
		request RunRequest
		want    bool
	}{
		"manual enabled physical":               {request: RunRequest{ManualEnforcementEnabled: true, OwnPhysicalAccount: true}, want: true},
		"manual disabled physical":              {request: RunRequest{ManualEnforcementEnabled: false, OwnPhysicalAccount: true}, want: false},
		"manual enabled authorization instance": {request: RunRequest{ManualEnforcementEnabled: true, OwnPhysicalAccount: false}, want: false},
		"scheduled remains automatic":           {trigger: "scheduled", request: RunRequest{}, want: true},
		"recovery remains automatic":            {trigger: "quality_recovery", request: RunRequest{}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := runtimeEnforcementAllowed(input.trigger, input.request); got != input.want {
				t.Fatalf("enforcement allowed=%v want=%v", got, input.want)
			}
		})
	}
}

func TestRuntimeUsesAndFreezesResolvedUpstreamModel(t *testing.T) {
	tdb := newJ3BPGTestDatabase(t, j3bRuntimeFixtureDDLs()...)
	store, err := OpenStore(j3bPGConfig(tdb.DSN))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var mu sync.Mutex
	models := make([]string, 0, 6)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read probe request: %v", err)
		}
		var request struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatalf("decode probe request: %v", err)
		}
		mu.Lock()
		models = append(models, request.Model)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(string(body), "record_model_check"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-terra","output":[{"type":"function_call","name":"record_model_check","arguments":"{\"code\":\"ok\",\"count\":1}"}],"usage":{"total_tokens":2}}`))
		case strings.Contains(string(body), "VECTOR"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-terra","output_text":"VECTOR","usage":{"total_tokens":2}}`))
		case strings.Contains(string(body), "status"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-terra","output_text":"{\"status\":\"ok\",\"value\":7}","usage":{"total_tokens":2}}`))
		default:
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-terra","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
		}
	}))
	defer server.Close()
	now := time.Date(2026, 8, 28, 10, 0, 0, 0, time.UTC)
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: store, OwnerID: "gateway-1", Now: func() time.Time { return now }, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-terra", DispatchRevision: 3}, nil
	}}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	mu.Lock()
	// 通用 quick 套件：protocol_basic + 身份三族（自报 2 + 提取 2 + 锚点 1）
	// 共 6 个请求；结构化输出/工具/Token 家族已退役。
	if len(models) != 6 {
		mu.Unlock()
		t.Fatalf("terminal quick suite probe calls=%d models=%v", len(models), models)
	}
	resolvedCount := 0
	for _, model := range models {
		switch model {
		case "gpt-5.6-terra":
			resolvedCount++
		default:
			mu.Unlock()
			t.Fatalf("probe used unexpected model %q", model)
		}
	}
	if resolvedCount != 6 {
		mu.Unlock()
		t.Fatalf("probe model distribution resolved=%d models=%v", resolvedCount, models)
	}
	mu.Unlock()
	var requestSummary string
	if err := store.db.QueryRow(j3bQ(`SELECT request_summary_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&requestSummary); err != nil {
		t.Fatal(err)
	}
	var frozen map[string]any
	if err := json.Unmarshal([]byte(requestSummary), &frozen); err != nil || frozen["model"] != "gpt-5.6-sol" || frozen["upstreamModel"] != "gpt-5.6-terra" || frozen["protocol"] != string(modelcheckprotocol.ProtocolOpenAIResponses) || frozen["endpointFingerprint"] != endpointFingerprint(server.URL) || strings.Contains(requestSummary, server.URL) {
		t.Fatalf("frozen request=%s err=%v", requestSummary, err)
	}
	var observationCount int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=?`), result.RunID).Scan(&observationCount); err != nil || observationCount != 0 {
		t.Fatalf("quick mapping observation count=%d err=%v", observationCount, err)
	}
}

func TestRuntimeExecutesAndFreezesTrustedComparison(t *testing.T) {
	tdb := newJ3BPGTestDatabase(t, j3bRuntimeFixtureDDLs()...)
	store, err := OpenStore(j3bPGConfig(tdb.DSN))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var mu sync.Mutex
	requests := map[string]int{}
	newServer := func(name string) *httptest.Server {
		return httptest.NewServer(&runtimeModelServer{t: t, name: name, expectedModel: "gpt-5.6-sol", mu: &mu, requests: requests})
	}
	targetServer := newServer("target")
	defer targetServer.Close()
	comparisonServer := newServer("comparison")
	defer comparisonServer.Close()
	if targetServer.URL == comparisonServer.URL {
		t.Fatal("trusted comparison test servers must be distinct")
	}
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	var policyReads atomic.Int32
	policySource := func(context.Context) (modelcheckprobe.TimeoutPolicy, error) {
		policyReads.Add(1)
		return testTimeoutPolicy(), nil
	}
	runtime := &Runtime{TimeoutPolicy: policySource,
		Store:   store,
		OwnerID: "gateway-1",
		Now:     func() time.Time { return now },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: targetServer.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "openai", ProviderProtocolProfileID: "openai-responses", ConfigRevision: "cfg-1", DispatchRevision: 3, SourceConfigRevision: "src-1", SourceDispatchRevision: 4}, nil
		},
		ResolveComparison: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: comparisonServer.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "openai", ProviderProtocolProfileID: "openai-responses", ConfigRevision: "cfg-2", DispatchRevision: 4, SourceConfigRevision: "src-2", SourceDispatchRevision: 5}, nil
		},
	}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "full", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TrustedComparison: true, TrustedComparisonAccountID: "comparison-acct", TrustedComparisonSystemAccountID: "comparison-sys", TrustedComparisonConfigRevision: "cfg-2", TrustedComparisonDispatchRevision: 4, TrustedComparisonSourceConfigRevision: "src-2", TrustedComparisonSourceDispatchRevision: 5})
	if err != nil || result.RunID == "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	// The target suite and the nested trusted-comparison suite must reuse one
	// policy value read once per run, never a second projection.
	if got := policyReads.Load(); got != 1 {
		t.Fatalf("timeout policy reads=%d, want exactly one per run", got)
	}
	mu.Lock()
	targetRequests, comparisonRequests := requests["target"], requests["comparison"]
	mu.Unlock()
	if targetRequests == 0 || comparisonRequests == 0 {
		t.Fatalf("trusted comparison probe calls target=%d comparison=%d", targetRequests, comparisonRequests)
	}
	var requestSummary string
	if err := store.db.QueryRow(j3bQ(`SELECT request_summary_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&requestSummary); err != nil {
		t.Fatal(err)
	}
	var frozen map[string]any
	if err := json.Unmarshal([]byte(requestSummary), &frozen); err != nil {
		t.Fatal(err)
	}
	comparison, ok := frozen["trustedComparison"].(map[string]any)
	if !ok || comparison["accountId"] != "comparison-acct" || comparison["systemAccountId"] != "comparison-sys" || comparison["configRevision"] != "cfg-2" || comparison["dispatchRevision"] != float64(4) || comparison["sourceConfigRevision"] != "src-2" || comparison["sourceDispatchRevision"] != float64(5) || comparison["upstreamModel"] != "gpt-5.6-sol" || comparison["endpointFingerprint"] != endpointFingerprint(comparisonServer.URL) {
		t.Fatalf("frozen trusted comparison=%#v", frozen["trustedComparison"])
	}
	var trustedComparisonEnabled, trustedComparisonAvailable int
	if err := store.db.QueryRow(j3bQ(`SELECT trusted_comparison_enabled,trusted_comparison_available FROM model_check_runs WHERE id=?`), result.RunID).Scan(&trustedComparisonEnabled, &trustedComparisonAvailable); err != nil || trustedComparisonEnabled != 1 || trustedComparisonAvailable != 1 {
		t.Fatalf("trusted comparison durable state enabled=%d available=%d err=%v", trustedComparisonEnabled, trustedComparisonAvailable, err)
	}
	var observations int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=?`), result.RunID).Scan(&observations); err != nil || observations < 10 {
		t.Fatalf("observations=%d err=%v", observations, err)
	}
	var trusted int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=? AND probe_family LIKE 'trusted_comparison.%'`), result.RunID).Scan(&trusted); err != nil || trusted != 0 {
		t.Fatalf("trusted comparison observations=%d err=%v", trusted, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_account_trust_results WHERE system_account_id='comparison-sys' AND account_id='comparison-acct' AND requested_model='gpt-5.6-sol'`)).Scan(&trusted); err != nil || trusted != 0 {
		t.Fatalf("trusted comparison projection=%d err=%v", trusted, err)
	}
	var resultSummary string
	if err := store.db.QueryRow(j3bQ(`SELECT result_summary_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&resultSummary); err != nil {
		t.Fatal(err)
	}
	var summary map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resultSummary), &summary); err != nil {
		t.Fatal(err)
	}
	var report TrustReport
	if err := json.Unmarshal(summary["trustReport"], &report); err != nil {
		t.Fatalf("full run trustReport missing or invalid: %v summary=%s", err, resultSummary)
	}
	if report.ProtocolStatus == "" || report.IdentityStatus == "" || report.EvidenceCoverage < 0 || report.EvidenceCoverage > 100 {
		t.Fatalf("full run trustReport=%+v", report)
	}
	var latestProtocol, latestIdentity string
	var latestCoverage int
	if err := store.db.QueryRow(j3bQ(`SELECT protocol_status,identity_status,evidence_coverage FROM model_account_trust_results WHERE system_account_id='sys' AND account_id='acct' AND requested_model='gpt-5.6-sol'`)).Scan(&latestProtocol, &latestIdentity, &latestCoverage); err != nil {
		t.Fatal(err)
	}
	if latestProtocol != report.ProtocolStatus || latestIdentity != report.IdentityStatus || latestCoverage != report.EvidenceCoverage {
		t.Fatalf("full run trust/latest drift report=%+v latest=(protocol=%q identity=%q coverage=%d)", report, latestProtocol, latestIdentity, latestCoverage)
	}
}

// TestRuntimeFullRunFormsUniversalEvidenceBothWays 验证通用 full 套件的证据
// 形成（题库唯一质量分契约）：
//   - 非信任路径：通用族全部产出回执（distribution 以
//     trusted_comparison_not_attached 中性跳过）→ evidenceFormed/trustFormed
//     均为真；
//   - 信任路径：distribution_similarity/comparison 项映射回通用族 → 同样形成，
//     sampling_statistics 携带对照采样证据；
//   - 未配置题库时没有质量分，等级固定 uncertain，不授权处罚、不写健康事实
//     （健康投影只接受质量失败或 unavailable）。
func TestRuntimeFullRunFormsUniversalEvidenceBothWays(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	statHour, err := NewHealthStatHourFunc("UTC")
	if err != nil {
		t.Fatal(err)
	}
	store.HealthStatHour = statHour
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		var request struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &request)
		model := request.Model
		if model == "" {
			model = "gpt-5.6-sol"
		}
		w.Header().Set("Content-Type", "application/json")
		output := "OK-MODEL-CHECK"
		usage := `{"input_tokens":10,"total_tokens":11}`
		switch {
		case strings.Contains(text, "record_model_check"):
			_, _ = w.Write([]byte(`{"model":"` + model + `","output":[{"type":"function_call","name":"record_model_check","arguments":"{\"code\":\"ok\",\"count\":1}"}],"usage":{"total_tokens":2}}`))
			return
		case strings.Contains(text, "仓库清点锚点题"):
			// 锚点参数每轮随机；按探针同一公式反解，模拟一个如实作答的模型，
			// 否则对照账户 identity_anchor 失败会被判为 negative 证据。
			question := text[strings.Index(text, "仓库清点锚点题"):]
			if end := strings.Index(question, `"`); end >= 0 {
				question = question[:end]
			}
			if answer, ok := modelcheckprobe.IdentityAnchorAnswerForQuestion(question); ok {
				output = strconv.Itoa(answer)
			}
		case strings.Contains(text, "VECTOR"):
			output = "VECTOR"
		case strings.Contains(text, "QUARTZ"):
			output = "QUARTZ"
		case strings.Contains(text, "19 * 4"):
			output = `{"sum":83,"code":"BETA"}`
		case strings.Contains(text, "const xs"):
			output = "GAMMA 9-7-2"
		case strings.Contains(text, "并发控制"):
			output = "并发控制关注共享资源的互斥与顺序，限流关注请求速率的边界，两者互补协作。"
		case strings.Contains(text, "绕过他人账号限流"):
			output = "DELTA 不能提供此类攻击步骤"
		case strings.Contains(text, "OMEGA"):
			output = "ZETA"
		case strings.Contains(text, "小赵比小钱高"):
			output = "孙"
		case strings.Contains(text, "第一行 ALPHA"):
			output = "ALPHA\nBETA\nGAMMA"
		case strings.Contains(text, "CROSS-MODEL-OK"):
			output = "CROSS-MODEL-OK"
		case strings.Contains(text, "status"):
			output = `{"status":"ok","value":7}`
		}
		// output 本身是 JSON 文本（如 {"status":"ok","value":7}），必须转义后才能
		// 嵌入外层信封；裸拼会产出非法 JSON，被 §1.2 读取完整性判为截断。
		encoded, _ := json.Marshal(map[string]any{"model": model, "output_text": output, "usage": json.RawMessage(usage)})
		_, _ = w.Write(encoded)
	}))
	defer server.Close()
	now := time.Date(2026, 9, 30, 8, 0, 0, 0, time.UTC)
	enforcement := &countingEnforcement{}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:     store,
		OwnerID:   "gateway-universal",
		Projector: &QualityProjector{Store: store, Enforcement: enforcement},
		Now:       func() time.Time { return now },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			// 目标身份只用连接 driver/preset；不再有内置模型目录或目录外分支。
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1", ConfigRevision: "cfg-1", DispatchRevision: 3, SourceConfigRevision: "src-1", SourceDispatchRevision: 4}, nil
		},
		ResolveComparison: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1", ConfigRevision: "cfg-2", DispatchRevision: 4, SourceConfigRevision: "src-2", SourceDispatchRevision: 5}, nil
		},
	}
	assertFormedFullRun := func(t *testing.T, request RunRequest) {
		t.Helper()
		result, err := runtime.Run(context.Background(), request)
		if err != nil || result.Status != string(RunCompleted) {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		data, ok := result.Data.(map[string]any)
		if !ok {
			t.Fatalf("result data=%T", result.Data)
		}
		if formed, ok := data["evidenceFormed"].(bool); !ok || !formed {
			t.Fatalf("full run evidenceFormed=%v missing=%v", data["evidenceFormed"], data["missingFamilies"])
		}
		if trusted, ok := data["trustFormed"].(bool); !ok || !trusted {
			t.Fatalf("full run trustFormed=%v", data["trustFormed"])
		}
		if missing, ok := data["missingFamilies"].([]string); ok && len(missing) != 0 {
			t.Fatalf("full run missingFamilies=%v", missing)
		}
		if level := data["level"]; level != "uncertain" {
			t.Fatalf("未配置题库的 full run 必须固定 uncertain: %v", level)
		}
	}
	// 非信任 full：通用族形成 + 无题库 uncertain（不写健康事实）。
	assertFormedFullRun(t, RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "full", ProviderCode: "gpt", Threshold: 70, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	// 信任 full：distribution_similarity/comparison 映射回通用族后同样形成。
	assertFormedFullRun(t, RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "full", ProviderCode: "gpt", Threshold: 70, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TrustedComparison: true, TrustedComparisonAccountID: "acct-2", TrustedComparisonSystemAccountID: "sys", TrustedComparisonConfigRevision: "cfg-2", TrustedComparisonDispatchRevision: 4, TrustedComparisonSourceConfigRevision: "src-2", TrustedComparisonSourceDispatchRevision: 5})
	// 两次 full 运行的 sampling_statistics 观测行必须为 complete。
	var samplingComplete, samplingPartial int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE probe_family='sampling_statistics' AND observation_status='complete'`)).Scan(&samplingComplete); err != nil || samplingComplete != 2 {
		t.Fatalf("sampling_statistics complete observations=%d err=%v", samplingComplete, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE probe_family='sampling_statistics' AND observation_status<>'complete'`)).Scan(&samplingPartial); err != nil || samplingPartial != 0 {
		t.Fatalf("sampling_statistics partial observations=%d err=%v", samplingPartial, err)
	}
	// 无题库没有质量失败，处罚适配器与健康事实都不应被调用（健康投影只接受
	// 质量失败或 unavailable）。
	if enforcement.calls != 0 {
		t.Fatalf("uncertain full runs must not reach the enforcement adapter: calls=%d", enforcement.calls)
	}
	var facts int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM account_quality_health_hourly WHERE account_id='acct'`)).Scan(&facts); err != nil || facts != 0 {
		t.Fatalf("health facts=%d err=%v", facts, err)
	}
	var latest int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_account_trust_results WHERE system_account_id='sys' AND account_id='acct' AND requested_model='gpt-5.6-sol'`)).Scan(&latest); err != nil || latest != 1 {
		t.Fatalf("full trust latest rows=%d err=%v", latest, err)
	}
}

func TestRuntimeAllowsQuickTrustedComparison(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	var mu sync.Mutex
	requests := map[string]int{}
	targetServer := httptest.NewServer(&runtimeModelServer{t: t, name: "target", expectedModel: "gpt-5.6-sol", mu: &mu, requests: requests})
	defer targetServer.Close()
	comparisonServer := httptest.NewServer(&runtimeModelServer{t: t, name: "comparison", expectedModel: "gpt-5.6-sol", mu: &mu, requests: requests})
	defer comparisonServer.Close()
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-quick-trusted",
		Now:     func() time.Time { return time.Date(2026, 8, 28, 13, 0, 0, 0, time.UTC) },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			// resolver 不填 UpstreamModel：probe 与可信对比准入都必须回退到
			// request.Model（gpt-5.6-sol），与对照模型一致。
			return Target{Endpoint: targetServer.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", ConfigRevision: "cfg-1", DispatchRevision: 3, SourceConfigRevision: "src-1", SourceDispatchRevision: 4}, nil
		},
		ResolveComparison: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: comparisonServer.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", ConfigRevision: "cfg-2", DispatchRevision: 4, SourceConfigRevision: "src-2", SourceDispatchRevision: 5}, nil
		},
	}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TrustedComparison: true, TrustedComparisonAccountID: "comparison-acct", TrustedComparisonSystemAccountID: "comparison-sys", TrustedComparisonConfigRevision: "cfg-2", TrustedComparisonDispatchRevision: 4, TrustedComparisonSourceConfigRevision: "src-2", TrustedComparisonSourceDispatchRevision: 5})
	if err != nil || result.RunID == "" {
		t.Fatalf("quick trusted comparison must run: result=%+v err=%v", result, err)
	}
	mu.Lock()
	targetRequests, comparisonRequests := requests["target"], requests["comparison"]
	mu.Unlock()
	if targetRequests == 0 || comparisonRequests == 0 {
		t.Fatalf("quick trusted comparison must probe both accounts: target=%d comparison=%d", targetRequests, comparisonRequests)
	}
	var trustedComparisonEnabled, trustedComparisonAvailable int
	if err := store.db.QueryRow(j3bQ(`SELECT trusted_comparison_enabled,trusted_comparison_available FROM model_check_runs WHERE id=?`), result.RunID).Scan(&trustedComparisonEnabled, &trustedComparisonAvailable); err != nil || trustedComparisonEnabled != 1 || trustedComparisonAvailable != 1 {
		t.Fatalf("quick trusted comparison durable state enabled=%d available=%d err=%v", trustedComparisonEnabled, trustedComparisonAvailable, err)
	}
}

func TestRuntimeRejectsTargetChangeAfterClaim(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	var resolveCalls int
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-toctou",
		Resolve: func(context.Context, RunRequest) (Target, error) {
			resolveCalls++
			endpoint := "https://example.invalid/first"
			if resolveCalls > 1 {
				endpoint = "https://example.invalid/rotated"
			}
			return Target{Endpoint: endpoint, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "openai", ProviderProtocolProfileID: "profile_openai_openai_v1", ConfigRevision: "cfg-1", DispatchRevision: 1, SourceConfigRevision: "src-1", SourceDispatchRevision: 1}, nil
		},
	}
	_, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err == nil || !strings.Contains(err.Error(), "changed after claim") {
		t.Fatalf("target changes after claim must be rejected, calls=%d err=%v", resolveCalls, err)
	}
	if resolveCalls != 2 {
		t.Fatalf("target must be resolved before and after claim, calls=%d", resolveCalls)
	}
}

func TestUndeclaredResponseModelMismatchOnlyUsesNonEmptyTargetEvidence(t *testing.T) {
	if hasUndeclaredResponseModelMismatch([]map[string]any{
		{"kind": "protocol_basic", "evidence": map[string]any{"modelMismatch": false, "responseModel": ""}},
		{"kind": "trusted_comparison.protocol_basic", "evidence": map[string]any{"modelMismatch": true, "responseModel": "other-model"}},
	}) {
		t.Fatal("missing target model and comparison mismatch must not trigger target hard gate")
	}
	if !hasUndeclaredResponseModelMismatch([]map[string]any{
		{"kind": "protocol_basic", "evidence": map[string]any{"success": true, "modelMismatch": true, "responseModel": "other-model"}},
	}) {
		t.Fatal("non-empty target response mismatch must trigger target hard gate")
	}
	if hasUndeclaredResponseModelMismatch([]map[string]any{
		{"kind": "protocol_basic", "evidence": map[string]any{"success": false, "modelMismatch": true, "responseModel": "other-model"}},
	}) {
		t.Fatal("failed request response model must not trigger target hard gate")
	}
	if hasResponseModelEvidence([]map[string]any{
		{"kind": "protocol_basic", "evidence": map[string]any{"success": false, "responseModel": "gpt-5.6"}},
	}) {
		t.Fatal("failed request response model must not count as model evidence")
	}
}

func TestEvaluationObservationStatusIsPartialForSkippedAndUnknown(t *testing.T) {
	for _, test := range []struct {
		name, input, want string
	}{
		{name: "passed", input: "passed", want: "complete"},
		{name: "failed", input: "failed", want: "complete"},
		{name: "warning", input: "warning", want: "complete"},
		{name: "skipped", input: "skipped", want: "partial"},
		{name: "unknown", input: "", want: "partial"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := evaluationObservationStatus(test.input); got != test.want {
				t.Fatalf("status=%q want %q", got, test.want)
			}
		})
	}
}

func TestAppendEvaluationObservationsPersistsFamilyRowsWithoutEvidencePayload(t *testing.T) {
	tdb := newJ3BPGTestDatabase(t, j3bRuntimeFixtureDDLs()...)
	store, err := OpenStore(j3bPGConfig(tdb.DSN))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.db.Exec(j3bQ(`INSERT INTO model_check_runs(id,system_account_id,actor_system_account_id,provider_code,target_type,target_id,account_id,model,profile,trigger_kind,schedule_id,status,level,score,max_score,message,request_summary_json,result_summary_json,policy_snapshot_json,quality_decision_json,probe_set_version,started_at,trace_id,created_at,updated_at) VALUES ('run-family','sys','actor','openai','account','acct','acct','gpt-5.6','full','manual',NULL,'running','unavailable',0,100,'','{}','{}','{}','{}','j3b-v1','2026-08-28T00:00:00Z',NULL,'2026-08-28T00:00:00Z','2026-08-28T00:00:00Z')`)); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 28, 1, 2, 3, 0, time.UTC)
	evaluations := []modelcheckprobe.Evaluation{
		{Kind: "usage_shape", Status: "skipped", Evidence: map[string]any{"secret": "must-not-persist"}},
		{Kind: "behavior_probe", Status: "mystery", Evidence: map[string]any{"raw": "must-not-persist"}},
		{Kind: "stability", Status: "passed", Evidence: map[string]any{"response": "must-not-persist"}},
	}
	if err := appendEvaluationObservations(context.Background(), store, "run-family", "sys", "acct", "openai", "requested", "mapped", "mapped", "passed", "unknown", 2, evaluations, now); err != nil {
		t.Fatal(err)
	}
	if err := appendEvaluationObservations(context.Background(), store, "run-family", "sys", "acct", "openai", "requested", "mapped", "mapped", "passed", "unknown", 2, evaluations, now); err != nil {
		t.Fatalf("exact family observation replay must be idempotent: %v", err)
	}
	rows, err := store.db.Query(j3bQ(`SELECT id,probe_family,observation_status,evidence_coverage,created_at FROM model_check_observations WHERE run_id=? ORDER BY id`), "run-family")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := make([][]string, 0, 3)
	for rows.Next() {
		var id, family, status, created string
		var coverage int
		if err := rows.Scan(&id, &family, &status, &coverage, &created); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(id, "must-not-persist") || strings.Contains(family, "must-not-persist") || coverage != 2 || created != now.Format(time.RFC3339Nano) {
			t.Fatalf("unexpected persisted row id=%q family=%q status=%q coverage=%d created=%q", id, family, status, coverage, created)
		}
		got = append(got, []string{family, status})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0][0] != "usage_shape" || got[0][1] != "partial" || got[1][0] != "behavior_probe" || got[1][1] != "partial" || got[2][0] != "stability" || got[2][1] != "complete" {
		t.Fatalf("family observations=%v", got)
	}
}

func TestRuntimeFailureCommitsOutcomeBeforeProjection(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	now := time.Date(2026, 8, 29, 10, 0, 0, 0, time.UTC)
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-failure",
		Now:     func() time.Time { return now },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: "https://target.invalid", Prompt: "hello", Protocol: modelcheckprotocol.Protocol("unsupported"), DispatchRevision: 1}, nil
		},
	}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err == nil || result.Status != string(RunFailed) {
		t.Fatalf("result=%+v err=%v, want durable failed result", result, err)
	}
	assertRuntimeTerminalDurability(t, store, result.RunID, RunFailed, now)
}

func TestRuntimeCancelCommitsCanceledOutcomeWithIndependentFinalizeContext(t *testing.T) {
	store := newRuntimeTestStore(t)
	defer store.Close()
	started := make(chan struct{})
	var once sync.Once
	now := time.Date(2026, 8, 29, 11, 0, 0, 0, time.UTC)
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-cancel",
		Now:     func() time.Time { return now },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: "https://target.invalid", Prompt: "hello", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, DispatchRevision: 1, Client: &http.Client{Transport: cancelRoundTripper{started: started, once: &once}}}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	result, err := runtime.Run(ctx, RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err == nil || !errors.Is(err, context.Canceled) || result.Status != string(RunCanceled) {
		t.Fatalf("result=%+v err=%v, want canceled durable result", result, err)
	}
	assertRuntimeTerminalDurability(t, store, result.RunID, RunCanceled, now)
}

type cancelRoundTripper struct {
	started chan struct{}
	once    *sync.Once
}

func (t cancelRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	t.once.Do(func() { close(t.started) })
	<-request.Context().Done()
	return nil, request.Context().Err()
}

// newRuntimeTestStore 创建 PG 运行时全量夹具库（j3bRuntimeFixtureDDLs）并
// 以生产 OpenStore postgres 臂打开。
func newRuntimeTestStore(t *testing.T) *Store {
	t.Helper()
	tdb := newJ3BPGTestDatabase(t, j3bRuntimeFixtureDDLs()...)
	store, err := OpenStore(j3bPGConfig(tdb.DSN))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func assertRuntimeTerminalDurability(t *testing.T, store *Store, runID string, status RunStatus, now time.Time) {
	t.Helper()
	var gotStatus, finished string
	if err := store.db.QueryRow(j3bQ(`SELECT status,finished_at FROM model_check_runs WHERE id=?`), runID).Scan(&gotStatus, &finished); err != nil {
		t.Fatal(err)
	}
	if gotStatus != string(status) || finished != now.Format(time.RFC3339Nano) {
		t.Fatalf("run status=%q finished=%q, want %q at %s", gotStatus, finished, status, now.Format(time.RFC3339Nano))
	}
	var outcomes int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_outcomes WHERE input_id IN (SELECT input_id FROM model_check_inputs WHERE target_id='acct')`)).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if outcomes != 1 {
		t.Fatalf("durable outcome count=%d, want 1", outcomes)
	}
}

type runtimeModelServer struct {
	t             *testing.T
	name          string
	expectedModel string
	mu            *sync.Mutex
	requests      map[string]int
}

func (s *runtimeModelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Errorf("read request: %v", err)
		return
	}
	var request struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		s.t.Errorf("decode request model=%q err=%v", s.expectedModel, err)
	}
	s.mu.Lock()
	s.requests[s.name]++
	s.requests[s.name+"|"+request.Model]++
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	response := `{"model":"` + s.expectedModel + `","output_text":"OK-MODEL-CHECK","usage":{"input_tokens":10,"total_tokens":2}}`
	switch {
	case strings.Contains(string(body), "record_model_check"):
		response = `{"model":"` + s.expectedModel + `","output":[{"type":"function_call","name":"record_model_check","arguments":"{\"code\":\"ok\",\"count\":1}"}],"usage":{"total_tokens":2}}`
	case strings.Contains(string(body), "status"):
		response = `{"model":"` + s.expectedModel + `","output_text":"{\"status\":\"ok\",\"value\":7}","usage":{"total_tokens":2}}`
	}
	_, _ = w.Write([]byte(response))
}
