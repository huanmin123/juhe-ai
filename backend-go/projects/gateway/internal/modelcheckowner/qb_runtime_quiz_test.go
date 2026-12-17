package modelcheckowner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckquestionbank"
)

// fakeQuizReader 是运行时题目解析端口的 fake：只回已通过 id，顺序保持。
type fakeQuizReader struct {
	approved map[string]modelcheckquestionbank.Question
	err      error
}

func (f *fakeQuizReader) ListByIDs(_ context.Context, ids []string, status string) ([]modelcheckquestionbank.Question, error) {
	if f.err != nil {
		return nil, f.err
	}
	questions := make([]modelcheckquestionbank.Question, 0, len(ids))
	for _, id := range ids {
		if question, ok := f.approved[id]; ok && question.Status == status {
			questions = append(questions, question)
		}
	}
	return questions, nil
}

// TestResolveQuizQuestions 覆盖未配置/端口缺失/题目失效三种边界。
func TestResolveQuizQuestions(t *testing.T) {
	requested, questions, err := resolveQuizQuestions(context.Background(), nil, nil)
	if err != nil || requested || questions != nil {
		t.Fatalf("unconfigured requested=%v questions=%v err=%v", requested, questions, err)
	}
	requested, _, err = resolveQuizQuestions(context.Background(), nil, []string{"q1"})
	if err != nil || !requested {
		t.Fatalf("configured without port must stay requested=true (skipped family), err=%v", err)
	}
	if len(questions) != 0 {
		t.Fatalf("configured without port questions=%v", questions)
	}
	reader := &fakeQuizReader{approved: map[string]modelcheckquestionbank.Question{
		"q1": {ID: "q1", Title: "题一", QuestionText: "题面一", ReferenceAnswer: "答一", Status: modelcheckquestionbank.StatusApproved},
	}}
	requested, questions, err = resolveQuizQuestions(context.Background(), reader, []string{"q1", "gone"})
	if err != nil || !requested || len(questions) != 0 {
		t.Fatalf("任一配置 ID 失效必须整轮不可用（不缩小分母）requested=%v questions=%+v err=%v", requested, questions, err)
	}
	reader.err = errQuizReaderBoom
	if _, _, err := resolveQuizQuestions(context.Background(), reader, []string{"q1"}); err == nil {
		t.Fatal("question bank read failure must fail the run (fail-closed)")
	}
}

var errQuizReaderBoom = &quizReaderError{}

type quizReaderError struct{}

func (*quizReaderError) Error() string { return "boom" }

// TestBuildCustomQuizSummary 钉死 customQuiz 聚合契约：verdict 映射、题库
// 唯一质量分口径（每题等权、仅已判定计入分母）、空题库 unavailable 行、
// 未配置不出现。
func TestBuildCustomQuizSummary(t *testing.T) {
	if _, present := buildCustomQuizSummary(nil, false); present {
		t.Fatal("unconfigured run must not surface customQuiz")
	}
	evaluations := []modelcheckprobe.Evaluation{
		{Kind: "custom_quiz", Status: "passed", Evidence: map[string]any{"questionId": "q1", "questionTitle": "题一", "verdict": "pass", "reason": "判定通过"}},
		{Kind: "custom_quiz", Status: "failed", Evidence: map[string]any{"questionId": "q2", "questionTitle": "题二", "verdict": "fail", "reason": "判定不符"}},
		{Kind: "custom_quiz", Status: "failed", Evidence: map[string]any{"questionId": "q3", "questionTitle": "题三", "verdict": "invalid", "reason": "模型未能输出有效对比判定"}},
		{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q4", "questionTitle": "题四", "requestFailure": true, "excludedFromScoring": true}},
	}
	summary, present := buildCustomQuizSummary(evaluations, true)
	if !present || !summary.Enabled || !summary.Executed {
		t.Fatalf("summary=%+v present=%v", summary, present)
	}
	// 4 题配置、3 题已判定（1 通过 2 失败），q4 请求失败未判定 → 33 分且不完整。
	if summary.ConfiguredCount != 4 || summary.JudgedCount != 3 || summary.PassedCount != 1 ||
		summary.FailedCount != 2 || summary.UnjudgedCount != 1 {
		t.Fatalf("counts=%+v, want configured/judged/passed/failed/unjudged=4/3/1/2/1", summary)
	}
	if !summary.ScoreAvailable || summary.ScoreComplete || summary.Score == nil || *summary.Score != 33 {
		t.Fatalf("score=%v available=%v complete=%v, want 33/true/false", summary.Score, summary.ScoreAvailable, summary.ScoreComplete)
	}
	if len(summary.Items) != 4 {
		t.Fatalf("items=%+v", summary.Items)
	}
	expectVerdicts := []string{"passed", "failed", "failed", "unavailable"}
	for index, expect := range expectVerdicts {
		if summary.Items[index].Verdict != expect {
			t.Fatalf("item %d verdict=%s, want %s (%+v)", index, summary.Items[index].Verdict, expect, summary.Items[index])
		}
	}
	// q4 请求失败且无 error 证据：reason 固定为"请求未完成"（无短语、无重试
	// 后缀），身份字段保留。
	if summary.Items[3].Reason != "请求未完成" || summary.Items[3].QuestionID != "q4" {
		t.Fatalf("request failure item keeps its identity: %+v", summary.Items[3])
	}
	// 空题库：家族产出单条 skipped unavailable 行；未判定任何题，score=null
	// 且 executed=false（不得把未执行展示成 0 分或满分）。
	empty, present := buildCustomQuizSummary([]modelcheckprobe.Evaluation{{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"evidenceInsufficient": true, "excludedFromScoring": true, "reason": "quiz_questions_unavailable"}}}, true)
	if !present || empty.Score != nil || empty.ScoreAvailable || empty.ScoreComplete || empty.Executed || empty.SkipReason != "quiz_questions_unavailable" || len(empty.Items) != 1 || empty.UnjudgedCount != 1 {
		t.Fatalf("empty bank summary=%+v", empty)
	}
	if empty.Items[0].QuestionID != "" || empty.Items[0].Title != "" || empty.Items[0].Verdict != "unavailable" || empty.Items[0].Reason != "quiz_questions_unavailable" {
		t.Fatalf("empty bank item=%+v", empty.Items[0])
	}
	// 全部请求失败转 skipped：同样未判定，score=null、executed=false。
	allFailed := []modelcheckprobe.Evaluation{{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q1", "requestFailure": true, "excludedFromScoring": true}}, {Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q2", "requestFailure": true, "excludedFromScoring": true}}}
	requestFailure, present := buildCustomQuizSummary(allFailed, true)
	if !present || requestFailure.Score != nil || requestFailure.ScoreAvailable || requestFailure.Executed || len(requestFailure.Items) != 2 || requestFailure.JudgedCount != 0 || requestFailure.UnjudgedCount != 2 {
		t.Fatalf("request-failure-only summary=%+v", requestFailure)
	}
	// 有判定题 + 有 skipped：已判定题计入分母，未判定题只计入 incomplete。
	mixed, _ := buildCustomQuizSummary([]modelcheckprobe.Evaluation{
		{Kind: "custom_quiz", Status: "passed", Evidence: map[string]any{"questionId": "q1", "verdict": "pass"}},
		{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{"questionId": "q2", "requestFailure": true, "excludedFromScoring": true}},
	}, true)
	if !mixed.Executed || mixed.Score == nil || *mixed.Score != 100 || !mixed.ScoreAvailable || mixed.ScoreComplete || mixed.UnjudgedCount != 1 {
		t.Fatalf("mixed summary=%+v", mixed)
	}
	// 单题失败且完整判定：0 分仍属于可用分数（score=0，available=true）。
	negative, _ := buildCustomQuizSummary([]modelcheckprobe.Evaluation{{Kind: "custom_quiz", Status: "failed", Evidence: map[string]any{"questionId": "q", "verdict": "fail"}}}, true)
	if negative.Score == nil || *negative.Score != 0 || !negative.Executed || !negative.ScoreAvailable || !negative.ScoreComplete {
		t.Fatalf("zero score summary=%+v", negative)
	}
}

// TestBuildCustomQuizSummaryTimeoutPenalty 钉死超时处罚开启时题库小计的口径：
// 题库超时项不再因 skipped/excluded 豁免，按失败计入已判定题与分母；关闭时
// 维持未判定语义。
func TestBuildCustomQuizSummaryTimeoutPenalty(t *testing.T) {
	evaluations := []modelcheckprobe.Evaluation{
		{Kind: "custom_quiz", Status: "passed", Evidence: map[string]any{"questionId": "q1", "verdict": "pass", "reason": "通过"}},
		{Kind: "custom_quiz", Status: "skipped", Evidence: map[string]any{
			"questionId": "q2", "requestFailure": true, "excludedFromScoring": true,
			"evidenceInsufficient": true, "terminalFailure": true, "error": "J3b probe timed out",
		}},
	}
	off, _ := buildCustomQuizSummaryWithTimeoutPenalty(evaluations, true, false)
	if off.Score == nil || *off.Score != 100 || off.JudgedCount != 1 || off.UnjudgedCount != 1 || off.TimeoutPenalizedUnjudgedCount != 0 || !off.ScoreAvailable || off.ScoreComplete {
		t.Fatalf("timeout penalty off score=%v judged=%d unjudged=%d penalized=%d available=%v complete=%v, want 100/1/1/0/true/false", off.Score, off.JudgedCount, off.UnjudgedCount, off.TimeoutPenalizedUnjudgedCount, off.ScoreAvailable, off.ScoreComplete)
	}
	on, _ := buildCustomQuizSummaryWithTimeoutPenalty(evaluations, true, true)
	if on.Score == nil || *on.Score != 50 || on.JudgedCount != 2 || on.PassedCount != 1 || on.FailedCount != 1 || on.UnjudgedCount != 0 || on.TimeoutPenalizedUnjudgedCount != 1 || !on.ScoreAvailable || !on.ScoreComplete {
		t.Fatalf("timeout penalty on score=%v judged=%d passed=%d failed=%d unjudged=%d penalized=%d available=%v complete=%v, want 50/2/1/1/0/1/true/true", on.Score, on.JudgedCount, on.PassedCount, on.FailedCount, on.UnjudgedCount, on.TimeoutPenalizedUnjudgedCount, on.ScoreAvailable, on.ScoreComplete)
	}
}

// TestBuildCustomQuizSummaryRequestFailureReason 钉死请求失败形态的中文
// reason 契约：error 短语映射、"请求未完成"兜底与重试尝试后缀；数字证据
// 同时覆盖运行时 int 与 JSON 还原 float64 两种形态。
func TestBuildCustomQuizSummaryRequestFailureReason(t *testing.T) {
	cases := []struct {
		name     string
		evidence map[string]any
		want     string
	}{
		{name: "timeout with retries", evidence: map[string]any{"questionId": "q1", "questionTitle": "题一", "requestFailure": true, "excludedFromScoring": true, "error": "J3b probe timed out", "retryAttemptCount": 2, "retryMaxAttempts": 3}, want: "请求未完成：上游超时（尝试 3/3 次）"},
		{name: "timeout retries from json", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b probe timed out", "retryAttemptCount": float64(2), "retryMaxAttempts": float64(3)}, want: "请求未完成：上游超时（尝试 3/3 次）"},
		{name: "upstream request failed keeps detail", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b upstream request failed: dial timeout"}, want: "请求未完成：上游请求失败：dial timeout"},
		{name: "upstream http status", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b upstream returned HTTP 429"}, want: "请求未完成：上游返回 HTTP 429"},
		{name: "response read failed", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b upstream response read failed"}, want: "请求未完成：上游响应读取失败"},
		{name: "response exceeded limit", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b upstream response exceeded limit"}, want: "请求未完成：上游响应超限"},
		{name: "oauth codex stream incomplete", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b OAuth Codex response stream incomplete"}, want: "请求未完成：OAuth Codex 响应流未完成"},
		{name: "error without retry keys has no attempt suffix", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b probe canceled"}, want: "请求未完成：探针已取消"},
		{name: "unknown error keeps original text", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b something else"}, want: "请求未完成：J3b something else"},
		{name: "empty error falls back", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "excludedFromScoring": true}, want: "请求未完成"},
		{name: "zero max attempts has no suffix", evidence: map[string]any{"questionId": "q1", "requestFailure": true, "error": "J3b probe timed out", "retryAttemptCount": 2, "retryMaxAttempts": 0}, want: "请求未完成：上游超时"},
	}
	for _, testCase := range cases {
		summary, present := buildCustomQuizSummary([]modelcheckprobe.Evaluation{{Kind: "custom_quiz", Status: "skipped", Evidence: testCase.evidence}}, true)
		if !present || len(summary.Items) != 1 {
			t.Fatalf("%s: summary=%+v present=%v", testCase.name, summary, present)
		}
		if summary.Items[0].Reason != testCase.want {
			t.Fatalf("%s: reason=%q, want %q", testCase.name, summary.Items[0].Reason, testCase.want)
		}
		if summary.Items[0].Verdict != "unavailable" {
			t.Fatalf("%s: request failure verdict=%s, want unavailable", testCase.name, summary.Items[0].Verdict)
		}
	}
}

// TestBuildCustomQuizSummaryTerminalWrappedItem 钉死家族终端包装与已完成判定
// 共存时的 reason 契约：同族后续题请求失败触发家族终端包装
// （terminalFamilyEvaluation）时，已完成题的证据会被追加 requestFailure 等
// 标志，但其 verdict/reason 保留原判定——reason 非空永远优先，不得把已判
// 完的题覆盖成"请求未完成"；reason 为空字符串时才按请求失败组装（trim 语义：
// 纯空白同样视为空）。
func TestBuildCustomQuizSummaryTerminalWrappedItem(t *testing.T) {
	terminalWrapped := modelcheckprobe.Evaluation{
		Kind: "custom_quiz", Status: "warning",
		Evidence: map[string]any{
			"questionId": "q1", "questionTitle": "题一", "verdict": "pass",
			"reason":         "模型自对比判定通过",
			"requestFailure": true, "evidenceInsufficient": true,
			"excludedFromScoring": true, "terminalFailure": true,
		},
	}
	summary, present := buildCustomQuizSummary([]modelcheckprobe.Evaluation{terminalWrapped}, true)
	if !present || len(summary.Items) != 1 {
		t.Fatalf("summary=%+v present=%v", summary, present)
	}
	if summary.Items[0].Reason != "模型自对比判定通过" {
		t.Fatalf("terminal-wrapped completed item must keep its reason: %+v", summary.Items[0])
	}
	if summary.Items[0].Verdict != "passed" {
		t.Fatalf("terminal-wrapped completed item must keep verdict=passed: %+v", summary.Items[0])
	}
	// reason 为空字符串 + requestFailure：按纯请求失败形态组装"请求未完成"。
	blankReason := modelcheckprobe.Evaluation{
		Kind: "custom_quiz", Status: "skipped",
		Evidence: map[string]any{"questionId": "q2", "reason": "", "requestFailure": true, "excludedFromScoring": true},
	}
	summary, _ = buildCustomQuizSummary([]modelcheckprobe.Evaluation{blankReason}, true)
	if summary.Items[0].Reason != "请求未完成" {
		t.Fatalf("blank reason with requestFailure must assemble request-failure reason: %+v", summary.Items[0])
	}
}

func TestBuildCustomQuizSummarySkipReason(t *testing.T) {
	terminal := modelcheckprobe.Evaluation{
		Kind: "protocol_basic", Status: "skipped",
		Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe timed out"},
	}
	summary, present := buildCustomQuizSummary([]modelcheckprobe.Evaluation{terminal}, true)
	if !present || summary.Executed || len(summary.Items) != 0 {
		t.Fatalf("terminal skip summary=%+v present=%v", summary, present)
	}
	if summary.SkipReason != "prior_terminal_failure" {
		t.Fatalf("terminal skip reason=%q", summary.SkipReason)
	}
	// Trusted-comparison and comparison-family terminals are diagnostic, not
	// target-suite truncation; they must not claim the quiz was skipped by a
	// prior terminal failure either.
	for _, kind := range []string{"trusted_comparison.protocol_basic", "comparison", "distribution_similarity"} {
		diagnosticTerminal := modelcheckprobe.Evaluation{
			Kind: kind, Status: "skipped",
			Evidence: map[string]any{"terminalFailure": true, "error": "J3b probe timed out"},
		}
		summary, _ = buildCustomQuizSummary([]modelcheckprobe.Evaluation{diagnosticTerminal}, true)
		if summary.SkipReason != "not_reached" {
			t.Fatalf("%s terminal skip reason=%q, want not_reached", kind, summary.SkipReason)
		}
	}
	// Configured-but-not-executed without a usable terminal clue stays generic.
	summary, _ = buildCustomQuizSummary(nil, true)
	if summary.SkipReason != "not_reached" {
		t.Fatalf("empty skip reason=%q", summary.SkipReason)
	}
}

func TestCustomQuizAwareItemKey(t *testing.T) {
	if got := customQuizAwareItemKey(modelcheckprobe.Evaluation{Kind: "custom_quiz", Evidence: map[string]any{"questionId": "q1"}}); got != "custom_quiz:q1" {
		t.Fatalf("itemKey=%s", got)
	}
	if got := customQuizAwareItemKey(modelcheckprobe.Evaluation{Kind: "custom_quiz"}); got != "custom_quiz:unavailable" {
		t.Fatalf("empty bank itemKey=%s", got)
	}
	if got := customQuizAwareItemKey(modelcheckprobe.Evaluation{Kind: "stability"}); got != "stability" {
		t.Fatalf("non quiz itemKey=%s", got)
	}
}

// qbQuizRuntimeFixture 构造可运行的 Runtime：上游对作答/对比两跳返回可控
// 判定（对比跳按题面标记返回 fail/pass），题库走 fake reader。
func qbQuizRuntimeFixture(t *testing.T, questions []modelcheckprobe.QuizQuestion) (*Runtime, *Store) {
	t.Helper()
	return qbQuizRuntimeFixtureWithHandler(t, questions, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(string(body), "Reference answer:") && strings.Contains(string(body), "QUESTION-ONE"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"fail\",\"reason\":\"答案与参考不符\"}","usage":{"total_tokens":2}}`))
		case strings.Contains(string(body), "Reference answer:") && strings.Contains(string(body), "QUESTION-TWO"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"pass\",\"reason\":\"结论一致\"}","usage":{"total_tokens":2}}`))
		default:
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
		}
	})
}

// qbQuizRuntimeFixtureWithHandler 允许用例替换上游响应，用于构造题库请求
// 终态失败等真实事件形状。
func qbQuizRuntimeFixtureWithHandler(t *testing.T, questions []modelcheckprobe.QuizQuestion, handler http.HandlerFunc) (*Runtime, *Store) {
	t.Helper()
	store := newRuntimeTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	approved := make(map[string]modelcheckquestionbank.Question, len(questions))
	for _, question := range questions {
		approved[question.ID] = modelcheckquestionbank.Question{ID: question.ID, Title: question.Title, QuestionText: question.Question, ReferenceAnswer: question.ReferenceAnswer, Status: modelcheckquestionbank.StatusApproved}
	}
	runtime := &Runtime{TimeoutPolicy: testTimeoutPolicySource,
		Store: store, OwnerID: "gateway-quiz",
		Now: func() time.Time { return time.Date(2026, 9, 21, 10, 0, 0, 0, time.UTC) },
		Resolve: func(context.Context, RunRequest) (Target, error) {
			return Target{Endpoint: server.URL, Protocol: modelcheckprotocol.ProtocolOpenAIResponses, Prompt: "hello", UpstreamModel: "gpt-5.6-sol", DispatchRevision: 1}, nil
		},
		QuestionBank: &fakeQuizReader{approved: approved},
	}
	return runtime, store
}

func qbDurableSummary(t *testing.T, store *Store, runID string) map[string]any {
	t.Helper()
	var raw string
	if err := store.db.QueryRow(j3bQ(`SELECT result_summary_json FROM model_check_runs WHERE id=?`), runID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatal(err)
	}
	return summary
}

func qbCustomQuizFromSummary(t *testing.T, summary map[string]any) (map[string]any, bool) {
	t.Helper()
	value, present := summary["customQuiz"]
	if !present {
		return nil, false
	}
	object, _ := value.(map[string]any)
	if object == nil {
		t.Fatalf("customQuiz=%T, want object", value)
	}
	return object, true
}

// qbDurableItemEvidence 读取单题落库证据，用于断言事件不携带的内部标志
// （requestFailure/terminalFailure）在持久化侧的真实形状。
func qbDurableItemEvidence(t *testing.T, store *Store, runID, itemKey string) map[string]any {
	t.Helper()
	var raw string
	if err := store.db.QueryRow(j3bQ(`SELECT evidence_summary_json FROM model_check_items WHERE run_id=? AND item_key=?`), runID, itemKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var evidence map[string]any
	if err := json.Unmarshal([]byte(raw), &evidence); err != nil {
		t.Fatal(err)
	}
	return evidence
}

// TestQBRuntimeRunsCustomQuizFamily 覆盖手动触发：Suite 产出 custom_quiz 项、
// 扣分聚合、itemKey、policy snapshot 快照。
func TestQBRuntimeRunsCustomQuizFamily(t *testing.T) {
	runtime, store := qbQuizRuntimeFixture(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "QUESTION-TWO：天空颜色", ReferenceAnswer: "蓝色"},
	})
	var events []ProgressEvent
	result, err := runtime.RunStream(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual", CustomQuestionIds: []string{"q1", "q2"}}, func(event ProgressEvent) {
		events = append(events, event)
	})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	summary := qbDurableSummary(t, store, result.RunID)
	quiz, present := qbCustomQuizFromSummary(t, summary)
	if !present {
		t.Fatalf("configured run must surface customQuiz: keys=%v", summary)
	}
	if enabled, _ := quiz["enabled"].(bool); !enabled {
		t.Fatalf("customQuiz=%+v", quiz)
	}
	// 2 题均判定、1 通过 1 失败 → round(100*1/2)=50，完整判定。
	if score, ok := quiz["score"].(float64); !ok || int(score) != 50 {
		t.Fatalf("score=%v, want 50", quiz["score"])
	}
	if quiz["scoreAvailable"] != true || quiz["scoreComplete"] != true || quiz["judgedCount"] != float64(2) || quiz["unjudgedCount"] != float64(0) {
		t.Fatalf("quiz scoring state=%+v", quiz)
	}
	if executed, _ := quiz["executed"].(bool); !executed {
		t.Fatalf("run with answered questions must mark executed=true: quiz=%+v", quiz)
	}
	items, _ := quiz["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items=%+v", items)
	}
	first, _ := items[0].(map[string]any)
	if first["questionId"] != "q1" || first["verdict"] != "failed" || first["title"] != "题一" {
		t.Fatalf("item0 qid=%v verdict=%v title=%v reason=%v", first["questionId"], first["verdict"], first["title"], first["reason"])
	}
	second, _ := items[1].(map[string]any)
	if second["verdict"] != "passed" {
		t.Fatalf("item1=%+v", second)
	}
	// durable items：题库项 itemKey 为 custom_quiz:<questionId>。
	rows, err := store.db.Query(j3bQ(`SELECT item_key,status,evidence_summary_json FROM model_check_items WHERE run_id=? AND item_key LIKE 'custom_quiz:%' ORDER BY item_key`), result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	keys := map[string]string{}
	for rows.Next() {
		var key, status, evidence string
		if err := rows.Scan(&key, &status, &evidence); err != nil {
			t.Fatal(err)
		}
		keys[key] = status + "|" + evidence
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("custom quiz durable items=%v", keys)
	}
	for _, key := range []string{"custom_quiz:q1", "custom_quiz:q2"} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("missing item key %s in %v", key, keys)
		}
	}
	if strings.Contains(keys["custom_quiz:q1"], "参考答案") || strings.Contains(keys["custom_quiz:q1"], `"referenceAnswer"`) {
		t.Fatalf("evidence leaked reference material: %s", keys["custom_quiz:q1"])
	}
	// policy_snapshot_json 自然快照题目 id。
	var snapshot string
	if err := store.db.QueryRow(j3bQ(`SELECT policy_snapshot_json FROM model_check_runs WHERE id=?`), result.RunID).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snapshot, "customQuestionIds") {
		t.Fatalf("policy snapshot=%s", snapshot)
	}
	quizEvent, passedEvent, completedEvent := qbQuizProgressEvents(t, events)
	if message, _ := quizEvent["message"].(string); strings.TrimSpace(message) == "" {
		t.Fatalf("quiz item_completed message must not be empty: %+v", quizEvent)
	}
	if title, _ := quizEvent["questionTitle"].(string); title == "" {
		t.Fatalf("quiz item_completed must carry human-readable questionTitle: %+v", quizEvent)
	}
	if _, exists := quizEvent["terminalFailure"]; exists {
		t.Fatalf("graded quiz item must not carry terminalFailure: %+v", quizEvent)
	}
	if _, exists := quizEvent["familyTerminal"]; exists {
		t.Fatalf("fully executed quiz item must not carry familyTerminal: %+v", quizEvent)
	}
	if _, exists := passedEvent["terminalFailure"]; exists {
		t.Fatalf("ordinary passed item must not carry terminalFailure: %+v", passedEvent)
	}
	for key, want := range map[string]any{"customQuizEnabled": true, "customQuizExecuted": true} {
		if completedEvent[key] != want {
			t.Fatalf("run_completed %s=%v, want %v", key, completedEvent[key], want)
		}
	}
	if _, exists := completedEvent["customQuizSkipReason"]; exists {
		t.Fatalf("executed quiz must not carry skipReason: %+v", completedEvent)
	}
}

// qbQuizProgressEvents 从真实 RunStream 事件中取题库项、普通通过项与结束事件，
// 防止只测试适配层透传而漏掉 Runtime 实际发射字段（BUG-0381）。
func qbQuizProgressEvents(t *testing.T, events []ProgressEvent) (map[string]any, map[string]any, map[string]any) {
	t.Helper()
	var quiz, passed, completed map[string]any
	for _, event := range events {
		data, _ := event.Data.(map[string]any)
		if data == nil {
			continue
		}
		switch event.Kind {
		case "item_completed":
			if data["itemType"] == "custom_quiz" && quiz == nil {
				quiz = data
			}
			if data["itemType"] != "custom_quiz" && data["status"] == "passed" && passed == nil {
				passed = data
			}
		case "run_completed":
			completed = data
		}
	}
	if quiz == nil || passed == nil || completed == nil {
		t.Fatalf("missing progress events: quiz=%v passed=%v completed=%v total=%d", quiz != nil, passed != nil, completed != nil, len(events))
	}
	return quiz, passed, completed
}

// TestQBRuntimeRunCompletedCarriesQuizSkipReason 覆盖生产 run-c473 形状：前序探针
// terminal 导致题库未到达，结束事件必须带 prior_terminal_failure，前端不得误报
// “已到达但未获得判定”。
func TestQBRuntimeRunCompletedCarriesQuizSkipReason(t *testing.T) {
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
	}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	var completed map[string]any
	result, err := runtime.RunStream(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual", CustomQuestionIds: []string{"q1"}}, func(event ProgressEvent) {
		if event.Kind == "run_completed" {
			completed, _ = event.Data.(map[string]any)
		}
	})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if completed == nil {
		t.Fatal("run_completed event missing")
	}
	if completed["customQuizEnabled"] != true || completed["customQuizExecuted"] != false {
		t.Fatalf("run_completed quiz state=%+v", completed)
	}
	if completed["customQuizSkipReason"] != "prior_terminal_failure" {
		t.Fatalf("customQuizSkipReason=%v, want prior_terminal_failure", completed["customQuizSkipReason"])
	}
	summary := qbDurableSummary(t, store, result.RunID)
	quiz, present := qbCustomQuizFromSummary(t, summary)
	if !present {
		t.Fatal("configured run must surface customQuiz")
	}
	if quiz["skipReason"] != "prior_terminal_failure" {
		t.Fatalf("durable skipReason=%v", quiz["skipReason"])
	}
}

// TestQBRuntimeQuizTerminalEventExplainsNoVerdict 覆盖生产最常见的单题失败形态：
// 题库请求重试耗尽后家族 terminal，题库已到达但没有获得判定。事件必须带
// terminalFailure/attemptCount/非空 message，且 run_completed 不得误报“未到达”。
func TestQBRuntimeQuizTerminalEventExplainsNoVerdict(t *testing.T) {
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-TERMINAL：1+1=?", ReferenceAnswer: "2"},
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "QUESTION-TERMINAL") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	var events []ProgressEvent
	result, err := runtime.RunStream(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual", CustomQuestionIds: []string{"q1"}}, func(event ProgressEvent) {
		events = append(events, event)
	})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	quizEvent, _, completedEvent := qbQuizProgressEvents(t, events)
	if terminal, _ := quizEvent["terminalFailure"].(bool); !terminal {
		t.Fatalf("terminal quiz item must carry terminalFailure: %+v", quizEvent)
	}
	if attempts, _ := quizEvent["attemptCount"].(int); attempts != 3 {
		t.Fatalf("attemptCount=%v, want 3: %+v", quizEvent["attemptCount"], quizEvent)
	}
	if message, _ := quizEvent["message"].(string); strings.TrimSpace(message) == "" || message == "无附加说明" {
		t.Fatalf("terminal quiz message must fall back to error: %+v", quizEvent)
	}
	if completedEvent["customQuizEnabled"] != true || completedEvent["customQuizExecuted"] != false {
		t.Fatalf("run_completed quiz state=%+v", completedEvent)
	}
	if _, exists := completedEvent["customQuizSkipReason"]; exists {
		t.Fatalf("reached quiz must not be reported as not_reached: %+v", completedEvent)
	}
	if completedEvent["modelCheckUnverified"] != true {
		t.Fatalf("terminal quiz run must be unverified: %+v", completedEvent)
	}
	summary := qbDurableSummary(t, store, result.RunID)
	quiz, present := qbCustomQuizFromSummary(t, summary)
	if !present {
		t.Fatal("configured run must surface customQuiz")
	}
	if executed, _ := quiz["executed"].(bool); executed {
		t.Fatalf("terminal quiz must not be executed: %+v", quiz)
	}
	items, _ := quiz["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%+v", quiz["items"])
	}
	item, _ := items[0].(map[string]any)
	if item["questionId"] != "q1" {
		t.Fatalf("item=%+v", item)
	}
	if reason, _ := item["reason"].(string); !strings.Contains(reason, "请求未完成") {
		t.Fatalf("request failure reason=%q", reason)
	}
}

// TestQBRuntimeMultiQuestionPartialTerminal 覆盖“Q1 已判定通过 + Q2 终态失败”
// 事件契约：只有真正失败的 Q2 带 terminalFailure/terminalStopsRun；Q1 保留
// 判定但不冒充终止项；run_completed 必须暴露 1 题未判定。
func TestQBRuntimeMultiQuestionPartialTerminal(t *testing.T) {
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "QUESTION-TWO：天空颜色", ReferenceAnswer: "蓝色"},
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "QUESTION-TWO") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		if strings.Contains(string(body), "Reference answer:") && strings.Contains(string(body), "QUESTION-ONE") {
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"pass\",\"reason\":\"结论一致\"}","usage":{"total_tokens":2}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	var events []ProgressEvent
	result, err := runtime.RunStream(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual", CustomQuestionIds: []string{"q1", "q2"}}, func(event ProgressEvent) {
		events = append(events, event)
	})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var quizEvents []map[string]any
	var completedEvent map[string]any
	for _, event := range events {
		data, _ := event.Data.(map[string]any)
		if data == nil {
			continue
		}
		if event.Kind == "run_completed" {
			completedEvent = data
		}
		if event.Kind == "item_completed" && data["itemType"] == "custom_quiz" {
			quizEvents = append(quizEvents, data)
		}
	}
	if len(quizEvents) != 2 {
		t.Fatalf("quiz item events=%d, want 2: %+v", len(quizEvents), quizEvents)
	}
	first, second := quizEvents[0], quizEvents[1]
	if first["status"] != "warning" {
		t.Fatalf("Q1 must degrade to warning: %+v", first)
	}
	firstEvidence := qbDurableItemEvidence(t, store, result.RunID, "custom_quiz:q1")
	if firstEvidence["terminalFailure"] == true || firstEvidence["requestFailure"] == true {
		t.Fatalf("Q1 must not carry terminal/request failure: %+v", firstEvidence)
	}
	if first["familyTerminal"] != true || first["questionTitle"] != "题一" {
		t.Fatalf("Q1 must be marked family-terminal with its title: %+v", first)
	}
	if message, _ := first["message"].(string); message != "结论一致" {
		t.Fatalf("Q1 message=%q, want its verdict reason", message)
	}
	if second["terminalFailure"] != true || second["terminalStopsRun"] != true {
		t.Fatalf("Q2 must be the only terminal item: %+v", second)
	}
	if second["familyTerminal"] != true || second["questionTitle"] != "题二" {
		t.Fatalf("Q2 must carry family-terminal and its title: %+v", second)
	}
	if attempts, _ := second["attemptCount"].(int); attempts != 3 {
		t.Fatalf("Q2 attemptCount=%v, want 3: %+v", second["attemptCount"], second)
	}
	if completedEvent == nil || completedEvent["customQuizExecuted"] != true || completedEvent["customQuizUnjudgedCount"] != 1 {
		t.Fatalf("run_completed quiz state=%+v", completedEvent)
	}
	summary := qbDurableSummary(t, store, result.RunID)
	quiz, present := qbCustomQuizFromSummary(t, summary)
	if !present {
		t.Fatal("configured run must surface customQuiz")
	}
	if quiz["executed"] != true || quiz["unjudgedCount"] != float64(1) || quiz["judgedCount"] != float64(1) {
		t.Fatalf("durable quiz state=%+v", quiz)
	}
	// 已判定通过 1 题、1 题未判定：分数可用但不完整，不因终止前全对而冒充完成。
	if score, ok := quiz["score"].(float64); !ok || int(score) != 100 {
		t.Fatalf("terminal family must keep prior judged question scored: %+v", quiz)
	}
	if quiz["scoreAvailable"] != true || quiz["scoreComplete"] != false {
		t.Fatalf("partial-terminal scoring state=%+v", quiz)
	}
	items, _ := quiz["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("durable items=%+v", items)
	}
	q1, _ := items[0].(map[string]any)
	q2, _ := items[1].(map[string]any)
	if q1["verdict"] != "passed" || q2["verdict"] != "unavailable" {
		t.Fatalf("durable verdicts=%+v / %+v", q1, q2)
	}
	if q1["excludedFromScoring"] != false || q2["excludedFromScoring"] != true {
		t.Fatalf("only the unjudged terminal item is excluded: %+v / %+v", q1, q2)
	}
}

// TestQBRuntimeThreeQuestionPartialTerminalCountsUnattempted 覆盖 P2-2 的
// owner 聚合：3 题题库 Q2 终止时，Q3 从未发出请求，但 summary 必须列出该
// 占位项并让 unjudgedCount=2（Q2+Q3），不能只报 1。
func TestQBRuntimeThreeQuestionPartialTerminalCountsUnattempted(t *testing.T) {
	runtime, store := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
		{ID: "q2", Title: "题二", Question: "QUESTION-TWO：天空颜色", ReferenceAnswer: "蓝色"},
		{ID: "q3", Title: "题三", Question: "QUESTION-THREE：水的沸点", ReferenceAnswer: "100 摄氏度"},
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(text, "QUESTION-TWO"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		case strings.Contains(text, "Reference answer:") && strings.Contains(text, "QUESTION-ONE"):
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"{\"verdict\":\"pass\",\"reason\":\"结论一致\"}","usage":{"total_tokens":2}}`))
		default:
			_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
		}
	})
	var events []ProgressEvent
	result, err := runtime.RunStream(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual", CustomQuestionIds: []string{"q1", "q2", "q3"}}, func(event ProgressEvent) {
		events = append(events, event)
	})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var quizEvents []map[string]any
	var completedEvent map[string]any
	for _, event := range events {
		data, _ := event.Data.(map[string]any)
		if data == nil {
			continue
		}
		if event.Kind == "run_completed" {
			completedEvent = data
		}
		if event.Kind == "item_completed" && data["itemType"] == "custom_quiz" {
			quizEvents = append(quizEvents, data)
		}
	}
	if len(quizEvents) != 3 {
		t.Fatalf("quiz item events=%d, want 3: %+v", len(quizEvents), quizEvents)
	}
	if quizEvents[2]["familyTerminal"] != true || quizEvents[2]["questionTitle"] != "题三" {
		t.Fatalf("Q3 must be a family-terminal placeholder: %+v", quizEvents[2])
	}
	if quizEvents[2]["terminalFailure"] == true || quizEvents[2]["attemptCount"] != nil {
		t.Fatalf("Q3 was not attempted and must not carry terminal/attempt evidence: %+v", quizEvents[2])
	}
	if completedEvent == nil || completedEvent["customQuizExecuted"] != true || completedEvent["customQuizUnjudgedCount"] != 2 {
		t.Fatalf("run_completed quiz state=%+v", completedEvent)
	}
	summary := qbDurableSummary(t, store, result.RunID)
	quiz, present := qbCustomQuizFromSummary(t, summary)
	if !present {
		t.Fatal("configured run must surface customQuiz")
	}
	if quiz["executed"] != true || quiz["unjudgedCount"] != float64(2) {
		t.Fatalf("durable quiz state=%+v", quiz)
	}
	items, _ := quiz["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("durable items=%+v", items)
	}
	q3, _ := items[2].(map[string]any)
	if q3["questionId"] != "q3" || q3["verdict"] != "unavailable" || q3["excludedFromScoring"] != true {
		t.Fatalf("durable Q3=%+v", q3)
	}
	if reason, _ := q3["reason"].(string); !strings.Contains(reason, "本题未执行") {
		t.Fatalf("durable Q3 reason=%q", reason)
	}
}

// TestQBRuntimeUnconfiguredOmitsCustomQuiz：未配置时零 custom 项且
// resultSummary 不含 customQuiz 键（前端按可缺失容错）。
func TestQBRuntimeUnconfiguredOmitsCustomQuiz(t *testing.T) {
	runtime, store := qbQuizRuntimeFixture(t, []modelcheckprobe.QuizQuestion{{ID: "q1", Title: "题一", Question: "QUESTION-ONE", ReferenceAnswer: "2"}})
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual"})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	summary := qbDurableSummary(t, store, result.RunID)
	if _, present := qbCustomQuizFromSummary(t, summary); present {
		t.Fatal("unconfigured run must not surface customQuiz")
	}
	var count int
	if err := store.db.QueryRow(j3bQ(`SELECT COUNT(*) FROM model_check_items WHERE run_id=? AND item_key LIKE 'custom_quiz:%'`), result.RunID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unconfigured custom items=%d err=%v", count, err)
	}
}

// TestQBRuntimeScheduledCarriesFrozenQuestions：scheduled 触发与 manual 行为
// 一致，题目 id 来自 claim 时冻结的 payload（此处直接以请求入参模拟冻结后
// 的 payload 字段），失效 id 被过滤后仍产出 skipped unavailable 项。
func TestQBRuntimeScheduledCarriesFrozenQuestions(t *testing.T) {
	runtime, store := qbQuizRuntimeFixture(t, nil)
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "sys", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "1", TriggerKind: "scheduled", ScheduleID: "sch-1", CustomQuestionIds: []string{"deleted-question"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	summary := qbDurableSummary(t, store, result.RunID)
	quiz, present := qbCustomQuizFromSummary(t, summary)
	if !present {
		t.Fatal("scheduled run with frozen ids must surface customQuiz even when all ids became invalid")
	}
	// id 全部失效 → 未判定任何题：score=null、scoreAvailable=false、executed=false。
	if score, exists := quiz["score"]; !exists || score != nil {
		t.Fatalf("invalid-only ids must not produce a score: quiz=%+v", quiz)
	}
	if quiz["scoreAvailable"] != false || quiz["scoreComplete"] != false {
		t.Fatalf("invalid-only ids scoring state=%+v", quiz)
	}
	if executed, _ := quiz["executed"].(bool); executed {
		t.Fatalf("invalid-only ids must mark executed=false: quiz=%+v", quiz)
	}
	items, _ := quiz["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%+v", items)
	}
	only, _ := items[0].(map[string]any)
	if only["verdict"] != "unavailable" || only["reason"] != "quiz_questions_unavailable" || only["questionId"] != "" {
		t.Fatalf("item qid=%v verdict=%v reason=%v", only["questionId"], only["verdict"], only["reason"])
	}
	var itemKey string
	if err := store.db.QueryRow(j3bQ(`SELECT item_key FROM model_check_items WHERE run_id=? AND item_key LIKE 'custom_quiz:%'`), result.RunID).Scan(&itemKey); err != nil || itemKey != "custom_quiz:unavailable" {
		t.Fatalf("itemKey=%q err=%v", itemKey, err)
	}
}

// qbCapturingRunner 捕获 SchedulerRunExecutor.Execute 传给 Runtime 的最终
// 请求（字段覆写发生在 Build 之后，Runtime 收到的才是执行入参）。
type qbCapturingRunner struct {
	captured RunRequest
}

func (r *qbCapturingRunner) Run(_ context.Context, request RunRequest) (RunResult, error) {
	r.captured = request
	return RunResult{Status: string(RunCompleted), RunID: "run-sch"}, nil
}

// TestQBSchedulerExecutorFreezesCustomQuestionIds：payload 的题库字段按不可
// 变契约进入执行请求（scheduled 与 recovery 共用同一字段拷贝）。
func TestQBSchedulerExecutorFreezesCustomQuestionIds(t *testing.T) {
	payloadJSON := `{"systemAccountId":"sys","actorSystemAccountId":"sys","targetType":"account","targetId":"acct","model":"gpt-5.6-sol","profile":"quick","providerCode":"openai","threshold":70,"penaltyAction":"fallback","configRevision":"3","dispatchRevision":6,"sourceConfigRevision":"3","sourceDispatchRevision":6,"policyRevision":"2","probeSetVersion":"p1","identityKey":"k","scheduleId":"sch","ownerId":"gateway-1","scheduleRevision":3,"intervalMinutes":60,"customQuestionIds":["q1","q2"]}`
	for _, kind := range []SchedulerKind{SchedulerScheduled, SchedulerQualityRecovery} {
		payload := payloadJSON
		if kind == SchedulerQualityRecovery {
			// 恢复臂需要 lease 元数据；题目字段保持不变。
			payload = strings.Replace(payloadJSON, `"ownerId":"gateway-1"`, `"ownerId":"gateway-1","enforcementId":"enf","generation":2,"recoveryIntervalMinutes":15`, 1)
		}
		runner := &qbCapturingRunner{}
		executor := &SchedulerRunExecutor{
			Runtime: runner,
			Build: func(context.Context, ScheduledPayload) (RunRequest, error) {
				return RunRequest{}, nil
			},
			Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
			Recovery:  func(context.Context, RecoveryPayload, bool) error { return nil },
		}
		if err := executor.Execute(context.Background(), ScheduleTask{Kind: kind, OwnerID: "gateway-1", Payload: []byte(payload)}); err != nil {
			t.Fatalf("%s execute: %v", kind, err)
		}
		if len(runner.captured.CustomQuestionIds) != 2 || runner.captured.CustomQuestionIds[0] != "q1" || runner.captured.CustomQuestionIds[1] != "q2" {
			t.Fatalf("%s request lost frozen question ids: %+v", kind, runner.captured)
		}
	}
	// 不携带题库字段的旧 payload 必须保持空（不启用题库家族）。
	runner := &qbCapturingRunner{}
	executor := &SchedulerRunExecutor{
		Runtime:   runner,
		Build:     func(context.Context, ScheduledPayload) (RunRequest, error) { return RunRequest{}, nil },
		Scheduled: func(context.Context, ScheduledPayload, RunResult) error { return nil },
	}
	legacy := strings.Replace(payloadJSON, `,"customQuestionIds":["q1","q2"]`, "", 1)
	if err := executor.Execute(context.Background(), ScheduleTask{Kind: SchedulerScheduled, OwnerID: "gateway-1", Payload: []byte(legacy)}); err != nil {
		t.Fatal(err)
	}
	if len(runner.captured.CustomQuestionIds) != 0 {
		t.Fatalf("legacy payload must not configure quiz: %+v", runner.captured)
	}
}

func dumpQuizItem(item map[string]any) string {
	encoded, _ := json.Marshal(item)
	return string(encoded)
}
