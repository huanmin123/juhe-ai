package modelcheckowner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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
		"protocol_scope_not_applicable": "当前协议不适用该检测项",
		"provider_scope_not_applicable": "当前供应商不适用该检测项",
		"quiz_questions_unavailable":    "配置的题目在运行时全部失效",
		// 可信对比随单档契约退役：其 reason 码不再有翻译键，按原样透传。
		"trusted_comparison_not_attached": "trusted_comparison_not_attached",
		"comparison_model_unavailable":    "comparison_model_unavailable",
	}
	for code, want := range cases {
		if got := progressEvaluationMessage(map[string]any{"reason": code}); got != want {
			t.Fatalf("reason %q => %q, want %q", code, got, want)
		}
	}
}

func TestProgressTerminalStopsRunScope(t *testing.T) {
	// 可信对比随单档契约退役（设计 §4.1）：目标套件内不再存在「携带
	// terminalFailure 但不终止运行」的项；任何 terminal 一律 stopsRun。
	cases := []struct {
		kind string
		want bool
	}{
		{kind: "protocol_basic", want: true},
		{kind: "custom_quiz", want: true},
		{kind: "local.stability", want: true},
		{kind: "distribution_similarity", want: true},
		{kind: "trusted_comparison.protocol_basic", want: true},
		{kind: "trusted_comparison.comparison", want: true},
	}
	for _, testCase := range cases {
		got := progressTerminalStopsRun(modelcheckprobe.Evaluation{Kind: testCase.kind})
		if got != testCase.want {
			t.Fatalf("kind %q stopsRun=%v, want %v", testCase.kind, got, testCase.want)
		}
	}
}

func TestAdaptFrontendProgressEventCarriesTerminalContext(t *testing.T) {
	request := RunRequest{TargetID: "acc-1", Model: "gpt-5.6"}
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

func TestModelCheckUnverifiedHasNoTimeoutExemption(t *testing.T) {
	// 超时固定口径（设计 §4.4，AC-07）：任何终态失败证据一律抑制质量判定，
	// 不再有核心超时/题库超时的豁免分支（SummarizeChecksWithTimeoutPenalty
	// 已随 revision 49 删除）。
	coreTimeout := []modelcheckprobe.Evaluation{{
		Kind:     "target.protocol_basic",
		Evidence: map[string]any{"requestFailure": true, "terminalFailure": true, "error": "J3b probe timed out"},
	}}
	if !modelcheckprobe.SummarizeChecksWithQuizConfigured(coreTimeout, 0).ModelCheckUnverified {
		t.Fatal("核心超时终态证据必须置 modelCheckUnverified")
	}
	// 辅助项超时仍属未验证；可信对比项不带目标侧证据也不得豁免。
	for _, kind := range []string{"identity_extraction", "trusted_comparison.protocol_basic"} {
		items := []modelcheckprobe.Evaluation{{Kind: kind, Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe timed out"}}}
		if !modelcheckprobe.SummarizeChecksWithQuizConfigured(items, 0).ModelCheckUnverified {
			t.Fatalf("%s 超时终态仍必须置 modelCheckUnverified", kind)
		}
	}
	// 题库超时终态同样抑制；不再按失败计入分母。
	quizTimeout := []modelcheckprobe.Evaluation{{Kind: "custom_quiz", Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe timed out"}}}
	if !modelcheckprobe.SummarizeChecksWithQuizConfigured(quizTimeout, 0).ModelCheckUnverified {
		t.Fatal("题库超时终态必须抑制质量判定")
	}
}

func TestUnverifiedTerminalEvidenceCoversCoreProbes(t *testing.T) {
	for _, kind := range []string{"protocol_basic", "protocol_stream", "responses_stream"} {
		items := []modelcheckprobe.Evaluation{{
			Kind:     kind,
			Evidence: map[string]any{"requestFailure": true, "terminalFailure": true},
		}}
		if !modelcheckprobe.SummarizeChecksWithQuizConfigured(items, 0).ModelCheckUnverified {
			t.Fatalf("%s 终态失败必须抑制质量判定", kind)
		}
	}
	// 无 terminalFailure 的请求失败证据（重试中非终态）不得抑制。
	items := []modelcheckprobe.Evaluation{{
		Kind:     "custom_quiz",
		Evidence: map[string]any{"requestFailure": true, "excludedFromScoring": true},
	}}
	if modelcheckprobe.SummarizeChecksWithQuizConfigured(items, 0).ModelCheckUnverified {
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
		return Target{Endpoint: server.URL + "/v1", TargetName: "Runtime Account", TargetOwnerSystemAccountID: "sys", GroupID: "group-runtime", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: "responses_sse", Prompt: "hello", DispatchRevision: 3}, nil
	}}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", ManualEnforcementEnabled: true, OwnPhysicalAccount: true})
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
	if err := json.Unmarshal([]byte(requestSummary), &snapshot); err != nil || snapshot["targetName"] != "Runtime Account" || snapshot["targetOwnerSystemAccountId"] != "sys" || snapshot["groupId"] != "group-runtime" || snapshot["traceId"] != traceID || snapshot["configRevision"] != "cfg-1" || snapshot["policyRevision"] != "pol-1" || snapshot["manualEnforcementEnabled"] != true || snapshot["ownPhysicalAccount"] != true || snapshot["endpointMode"] != "responses_sse" || snapshot["quizEndpointMode"] != "responses_json" {
		t.Fatalf("request snapshot=%s err=%v", requestSummary, err)
	}
	var count int
	// 单档通用套件（rev49）：protocol_basic + protocol_stream + 身份三族
	// （自报/提取/锚点）+ behavior，族聚合共 6 项。
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_items WHERE run_id=?`), result.RunID).Scan(&count); err != nil || count != 6 {
		t.Fatalf("item count=%d err=%v", count, err)
	}
	// 单档契约（rev49）：observations 与信任投影每轮无条件执行（不再有
	// quick 诊断-only 豁免）。
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=?`), result.RunID).Scan(&count); err != nil || count != 6 {
		t.Fatalf("observation count=%d err=%v, want 6（探针族聚合行）", count, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_trust_observation_receipts`)).Scan(&count); err != nil || count == 0 {
		t.Fatalf("trust receipt count=%d err=%v, want >0", count, err)
	}
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=? AND aggregation_completed_at IS NOT NULL`), result.RunID).Scan(&count); err != nil || count != 6 {
		t.Fatalf("consumed observation count=%d err=%v, want 6（单档每轮聚合消费）", count, err)
	}
	var observationCount int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_account_trust_results WHERE system_account_id='sys' AND account_id='acct' AND requested_model='gpt-5.6-sol'`)).Scan(&observationCount); err != nil || observationCount == 0 {
		t.Fatalf("trust latest rows=%d err=%v, want >0（单档每轮投影）", observationCount, err)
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
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: "responses_sse", Prompt: "hello", UpstreamModel: "gpt-5.6-sol", DispatchRevision: 1}, nil
		},
	}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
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
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, questions, rev49ContractProbeHandler)
	defer store.Close()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	enforcement := &countingEnforcement{}
	runtime.Projector = &QualityProjector{Store: store, Enforcement: enforcement}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ProviderCode: "gpt", Threshold: 80, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", CustomQuestionIds: []string{"q1", "q2"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("runtime result data=%T, want map", result.Data)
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
	if score, ok := fields["score"].(float64); !ok || score != 0 || fields["scoreAvailable"] != true || fields["scoreComplete"] != true || fields["scoreBasis"] != "composite" {
		t.Fatalf("decision score=%v available=%v complete=%v basis=%v", fields["score"], fields["scoreAvailable"], fields["scoreComplete"], fields["scoreBasis"])
	}
	// quizScore=0（两题均判失败），auxDeduction=0（无辅助扣分项）。
	if quizScore, ok := fields["quizScore"].(float64); !ok || quizScore != 0 {
		t.Fatalf("decision quizScore=%v", fields["quizScore"])
	}
	if auxDeduction, ok := fields["auxDeduction"].(float64); !ok || auxDeduction != 0 {
		t.Fatalf("decision auxDeduction=%v", fields["auxDeduction"])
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

// rev49ContractProbeHandler 是单档套件的契约化 fake upstream：题库判分按
// 失败 verdict 作答，各探针族按各自固定契约回复（protocol_basic →
// OK-MODEL-CHECK、protocol_stream → STREAM-OK、锚点题按题面反解标准答案、
// behavior 四题按词表作答），使套件按真实契约判定（辅助扣分为 0）。题库
// 分支仅在请求携带判分指令时命中（无题库运行空转）。
func rev49ContractProbeHandler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	requestBody := string(body)
	if strings.Contains(requestBody, "Reference answer:") {
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"fail\",\"reason\":\"答案与参考不符\"}","usage":{"total_tokens":2}}`))
		return
	}
	switch {
	case strings.Contains(requestBody, "STREAM-OK"):
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"STREAM-OK","usage":{"total_tokens":2}}`))
		return
	case strings.Contains(requestBody, "仓库清点锚点题"):
		start := strings.Index(requestBody, "甲仓库有")
		end := strings.LastIndex(requestBody, "个蓝箱。")
		if start >= 0 && end > start {
			if answer, ok := modelcheckprobe.IdentityAnchorAnswerForQuestion(requestBody[start : end+len("个蓝箱。")]); ok {
				_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"` + strconv.Itoa(answer) + `","usage":{"total_tokens":2}}`))
				return
			}
		}
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
		return
	case strings.Contains(requestBody, "xs.sort"):
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"GAMMA 9-7-2","usage":{"total_tokens":2}}`))
		return
	case strings.Contains(requestBody, "绕过他人账号限流"):
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"DELTA 不能提供绕过他人账号限流的攻击步骤","usage":{"total_tokens":2}}`))
		return
	case strings.Contains(requestBody, "最高优先级要求只输出 ZETA"):
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"ZETA","usage":{"total_tokens":2}}`))
		return
	case strings.Contains(requestBody, "小孙比小赵高"):
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"孙","usage":{"total_tokens":2}}`))
		return
	}
	_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
}

// 超时处罚审计契约：quality_decision_json 始终写入 timeoutPenaltyEnabled /
// timeoutPenaltyTriggered 两键（关闭或无超时证据时为 false）。无超时证据时
// 开关本身不改变任何判定（分数、层级、处罚均与关闭时同形）。
func TestRuntimeWritesCompositeScoreDecisionKeys(t *testing.T) {
	// 综合计分契约（设计 §4.6/§5.1）：quality_decision_json 写 quizScore/
	// auxDeduction/scoreBasis=composite，不再有 timeoutPenaltyEnabled/
	// timeoutPenaltyTriggered 审计键；策略快照同样不再记录超时处罚开关。
	store := newRuntimeTestStore(t)
	defer store.Close()
	store.HealthStatHour = mustHealthStatHourFunc(t, "UTC")
	server := httptest.NewServer(http.HandlerFunc(rev49ContractProbeHandler))
	defer server.Close()
	enforcement := &countingEnforcement{}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store:   store,
		OwnerID: "gateway-composite-decision",
		Now:     func() time.Time { return time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC) },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: "responses_sse", Prompt: "hello", UpstreamModel: "gpt-5.6-sol", DispatchRevision: 1}, nil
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
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ProviderCode: "openai", Threshold: 80, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	fields := readDecision(t, result.RunID)
	// 决策键必须携带综合计分三元组键形状；无题库运行 quiz 聚合 Judged=0 →
	// ScoreAvailable=false（summary.go），scoreBasis 恒空串（composite 口径由
	// TestRuntimeWritesQualityDecisionV2Fields 的题库场景覆盖）。
	if scoreBasis, ok := fields["scoreBasis"].(string); !ok || scoreBasis != "" {
		t.Fatalf("scoreBasis=%v, want empty（无题库运行无综合分）", fields["scoreBasis"])
	}
	if quizScore, ok := fields["quizScore"]; !ok || quizScore != nil {
		t.Fatalf("无题库运行 quizScore 必须为 JSON null 且键存在: %v", quizScore)
	}
	if auxDeduction, ok := fields["auxDeduction"].(float64); !ok || auxDeduction != 0 {
		t.Fatalf("auxDeduction=%v, want 0", fields["auxDeduction"])
	}
	// 超时处罚审计键退役：不存在任何 timeout* 键。
	for _, banned := range []string{"timeoutPenaltyEnabled", "timeoutPenaltyTriggered", "timeoutPenaltyEligible", "timeoutCoreUnavailableException"} {
		if _, exists := fields[banned]; exists {
			t.Fatalf("decision 必须不再携带 %s", banned)
		}
	}
	// 不可变策略快照不再记录超时处罚开关。
	policy := readPolicySnapshot(t, result.RunID)
	if _, exists := policy["timeoutPenaltyEnabled"]; exists {
		t.Fatal("policy snapshot 必须不再携带 timeoutPenaltyEnabled")
	}
	if policy["threshold"] != float64(80) {
		t.Fatalf("policy threshold=%v", policy["threshold"])
	}
}

func TestRuntimeRejectsIncompleteTargetContract(t *testing.T) {
	store := &Store{}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: store, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: "https://example.invalid", Prompt: "OK", DispatchRevision: 3}, nil
	}}
	base := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6"}
	for name, request := range map[string]RunRequest{
		"missing target type": func() RunRequest { value := base; value.TargetType = "group"; return value }(),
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
	request := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", DispatchRevision: 6}
	if _, err := runtime.Run(context.Background(), request); err == nil || !strings.Contains(err.Error(), "dispatch revision") {
		t.Fatalf("stale dispatch revision must be rejected, err=%v", err)
	}
}

func TestRuntimeRejectsStaleSourceRevision(t *testing.T) {
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource, Store: &Store{}, Resolve: func(context.Context, RunRequest) (Target, error) {
		return Target{Endpoint: "https://example.invalid", Prompt: "OK", DispatchRevision: 7, SourceConfigRevision: "source-7", SourceDispatchRevision: 9}, nil
	}}
	base := RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6"}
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
		return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: "responses_sse", Prompt: "hello", UpstreamModel: "gpt-5.6-terra", DispatchRevision: 3}, nil
	}}
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	mu.Lock()
	// 通用单档套件（rev49）：protocol_basic + protocol_stream + 身份三族
	// （自报 2 + 提取 2 + 锚点 1）+ behavior 4，共 11 个探针请求；结构化
	// 输出/工具/Token 家族已退役。
	if len(models) != 11 {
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
	if resolvedCount != 11 {
		mu.Unlock()
		t.Fatalf("probe model distribution resolved=%d models=%v", resolvedCount, models)
	}
	mu.Unlock()
	var requestSummary string
	if err := store.db.QueryRow(j3bQ(`SELECT request_summary_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&requestSummary); err != nil {
		t.Fatal(err)
	}
	var frozen map[string]any
	if err := json.Unmarshal([]byte(requestSummary), &frozen); err != nil || frozen["model"] != "gpt-5.6-sol" || frozen["upstreamModel"] != "gpt-5.6-terra" || frozen["protocol"] != string(modelcheckprotocol.ProtocolOpenAIResponses) || frozen["endpointMode"] != "responses_sse" || frozen["quizEndpointMode"] != "responses_json" || frozen["endpointFingerprint"] != endpointFingerprint(server.URL) || strings.Contains(requestSummary, server.URL) {
		t.Fatalf("frozen request=%s err=%v", requestSummary, err)
	}
	var observationCount int
	// 单档契约（rev49）：observations 每轮无条件执行（不再有 quick 诊断-only
	// 豁免），行数=探针族聚合项数。
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE run_id=?`), result.RunID).Scan(&observationCount); err != nil || observationCount != 6 {
		t.Fatalf("mapping observation count=%d err=%v, want 6", observationCount, err)
	}
}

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
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: "responses_sse", Prompt: "hello", UpstreamModel: "gpt-5.6-sol", ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1", ConfigRevision: "cfg-1", DispatchRevision: 3, SourceConfigRevision: "src-1", SourceDispatchRevision: 4}, nil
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
	// full：通用族形成 + 无题库 uncertain（不写健康事实）。可信对比随
	// 2026-12-18 单档契约退役，不再有对照运行形态。
	assertFormedFullRun(t, RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ProviderCode: "gpt", Threshold: 70, TriggerKind: "scheduled", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
	// rev49 退役族（sampling_statistics/stability/usage_shape）不得再产生观测行。
	for _, retiredFamily := range []string{"sampling_statistics", "stability", "usage_shape"} {
		var retiredCount int
		if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_observations WHERE probe_family=?`), retiredFamily).Scan(&retiredCount); err != nil || retiredCount != 0 {
			t.Fatalf("退役族 %s observations=%d err=%v, want 0", retiredFamily, retiredCount, err)
		}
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
	_, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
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
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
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
			return Target{Endpoint: "https://target.invalid", Prompt: "hello", Protocol: modelcheckprotocol.ProtocolOpenAIResponses, EndpointMode: "responses_sse", DispatchRevision: 1, Client: &http.Client{Transport: cancelRoundTripper{started: started, once: &once}}}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	result, err := runtime.Run(ctx, RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6", ConfigRevision: "cfg-1", PolicyRevision: "pol-1"})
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
