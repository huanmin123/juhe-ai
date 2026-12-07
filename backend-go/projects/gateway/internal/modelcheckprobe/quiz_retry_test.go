package modelcheckprobe

// quiz_retry_test.go 覆盖题库两跳的阶梯接线（2026-12-07 裁决）：Suite.QuizRetry
// 只作用于题库跳（RunQuizFamily/RunQuizDiagnosis 的 quizFamilyRunner 执行入口），
// 非题库跳维持 s.Retry；QuizRetry 零值时题库跳回退 s.Retry。用 RoundTrip 桩
// 记录每次请求 ctx 的 per-attempt deadline（Execute 为每次尝试包
// context.WithTimeout），断言不真等阶梯时长。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprofile"
)

// deadlineCaptureTransport 记录每次请求的 ctx deadline 剩余量（四舍五入到
// 1ms，测试阶梯为毫秒量级），并按题库桩语义返回成功响应。断言一律用区间
// 而非精确相等：WithTimeout 到捕获之间存在调度/取整延迟，精确相等在
// -race 或高负载下会偶发失败。
type deadlineCaptureTransport struct {
	remainders []time.Duration
	bodies     []string
}

func (t *deadlineCaptureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if deadline, ok := request.Context().Deadline(); ok {
		t.remainders = append(t.remainders, time.Until(deadline).Round(time.Millisecond))
	} else {
		t.remainders = append(t.remainders, -1)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	t.bodies = append(t.bodies, text)
	output := "OK-MODEL-CHECK"
	if strings.Contains(text, "Reference answer:") {
		output = `{"verdict":"pass","reason":"对"}`
	} else if strings.Contains(text, quizTestQuestionText) {
		output = quizTestAnswerText
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"quiz-test-model","choices":[{"message":{"content":` + string(encoded) + `}}],"usage":{"total_tokens":2}}`)), Request: request}, nil
}

// quizLadderSuite 按 quiz_test.go 的题库桩形态构造套件（quizTestSuite 桩
// 绑定具体 *quizTransport，此处换 deadline 捕获桩直接构造）：Retry 5ms 阶梯、
// QuizRetry 30/60/90ms 阶梯，Delay 返回 nil 不真等 2 秒等待。
func quizLadderSuite(transport *deadlineCaptureTransport) Suite {
	return Suite{
		Endpoint:  "https://quiz.example",
		Client:    &http.Client{Transport: transport},
		Model:     "quiz-test-model",
		Profile:   "quick",
		Protocol:  modelcheckprofile.ProtocolOpenAIChat,
		Retry:     RetryOptions{AttemptTimeouts: []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}, Delay: func(context.Context) error { return nil }},
		QuizRetry: RetryOptions{AttemptTimeouts: []time.Duration{30 * time.Millisecond, 60 * time.Millisecond, 90 * time.Millisecond}, Delay: func(context.Context) error { return nil }},
	}
}

// quizRemainder 返回题面请求（题库跳）的 deadline 剩余量；miss 时 fatal。
func quizRemainder(t *testing.T, transport *deadlineCaptureTransport) time.Duration {
	t.Helper()
	for index, body := range transport.bodies {
		if strings.Contains(body, quizTestQuestionText) {
			return transport.remainders[index]
		}
	}
	t.Fatalf("quiz hop request not captured: %d requests", len(transport.bodies))
	return 0
}

// probeRemainder 返回首个非题库请求（protocol_basic）的 deadline 剩余量。
func probeRemainder(t *testing.T, transport *deadlineCaptureTransport) time.Duration {
	t.Helper()
	for index, body := range transport.bodies {
		if !strings.Contains(body, quizTestQuestionText) {
			return transport.remainders[index]
		}
	}
	t.Fatalf("probe request not captured: %d requests", len(transport.bodies))
	return 0
}

// TestRunSuiteQuizHopUsesQuizRetryLadder 断言题库跳首尝试 deadline 用
// QuizRetry 首档（30ms），非题库跳（protocol_basic，走 execute→Retry）用
// Retry 首档（5ms）。
func TestRunSuiteQuizHopUsesQuizRetryLadder(t *testing.T) {
	transport := &deadlineCaptureTransport{}
	suite := quizLadderSuite(transport)
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()[:1]
	if _, err := RunSuite(context.Background(), suite, time.Second); err != nil {
		t.Fatal(err)
	}
	// 区间断言：剩余量 ≤ 档位值且不小于档位值减捕获延迟余量。
	if got := probeRemainder(t, transport); got <= 2*time.Millisecond || got > 5*time.Millisecond {
		t.Fatalf("probe hop deadline=%v, want Retry first rung 5ms (±capture slack)", got)
	}
	if got := quizRemainder(t, transport); got <= 25*time.Millisecond || got > 30*time.Millisecond {
		t.Fatalf("quiz hop deadline=%v, want QuizRetry first rung 30ms (±capture slack)", got)
	}
}

// TestRunSuiteQuizHopZeroQuizRetryFallsBackToRetry 断言 QuizRetry 零值时
// 题库跳回退 s.Retry（既有套件与测试兼容口径）。
func TestRunSuiteQuizHopZeroQuizRetryFallsBackToRetry(t *testing.T) {
	transport := &deadlineCaptureTransport{}
	suite := quizLadderSuite(transport)
	suite.QuizRetry = RetryOptions{}
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()[:1]
	if _, err := RunSuite(context.Background(), suite, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := quizRemainder(t, transport); got <= 2*time.Millisecond || got > 5*time.Millisecond {
		t.Fatalf("quiz hop deadline=%v, want Retry fallback first rung 5ms (±capture slack)", got)
	}
}
