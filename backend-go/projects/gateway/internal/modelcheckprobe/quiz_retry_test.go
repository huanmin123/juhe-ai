package modelcheckprobe

// quiz_retry_test.go 覆盖题库两跳的重试契约（2026-12-16 统一超时裁决）：
// 作答跳与裁判跳都走 Suite.Retry 的同一 TimeoutPolicy，不再有 QuizRetry
// 专用阶梯。每次逻辑请求独立持有自己的阶段预算，最多 3 次尝试。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

type quizRetryTransport struct {
	answerCalls     atomic.Int32
	failAnswerFirst int32
	failAnswerAll   bool
}

func (t *quizRetryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	text := string(body)
	status := http.StatusOK
	output := "OK-MODEL-CHECK"
	switch {
	case strings.Contains(text, "Reference answer:"):
		output = `{"verdict":"pass","reason":"对"}`
	case strings.Contains(text, quizTestQuestionText):
		call := t.answerCalls.Add(1)
		if t.failAnswerAll || call <= t.failAnswerFirst {
			status = http.StatusServiceUnavailable
			output = ""
		} else {
			output = quizTestAnswerText
		}
	}
	if status != http.StatusOK {
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"quiz hop failure"}}`)), Request: request}, nil
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"quiz-test-model","choices":[{"message":{"content":` + string(encoded) + `}}],"usage":{"total_tokens":2}}`)), Request: request}, nil
}

func quizRetrySuite(transport *quizRetryTransport) Suite {
	return Suite{
		Endpoint:     "https://quiz.example",
		Client:       &http.Client{Transport: transport},
		Model:        "quiz-test-model",
		Protocol:     modelcheckprotocol.ProtocolOpenAIChat,
		EndpointMode: modelcheckprotocol.EndpointModeChatSSE,
		Retry: RetryOptions{
			Policy: TimeoutPolicy{
				FirstResponse: time.Second,
				StreamIdle:    100 * time.Millisecond,
				FirstSemantic: time.Second,
				NonStream:     5 * time.Second,
			},
			Delay: func(context.Context) error { return nil },
		},
	}
}

func TestRunQuizFamilyRetriesAnswerHopWithinSharedPolicy(t *testing.T) {
	transport := &quizRetryTransport{failAnswerFirst: 2}
	suite := quizRetrySuite(transport)
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()[:1]
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.answerCalls.Load() != 3 {
		t.Fatalf("answer calls=%d, want 3 shared-policy attempts", transport.answerCalls.Load())
	}
	if len(items) != 1 || items[0].Status != "passed" {
		t.Fatalf("items=%+v, want one passed answer", items)
	}
}

func TestRunQuizFamilyTerminalAnswerFailureStopsFamily(t *testing.T) {
	transport := &quizRetryTransport{failAnswerAll: true}
	suite := quizRetrySuite(transport)
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()[:1]
	items, err := RunQuizFamily(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if transport.answerCalls.Load() != 3 {
		t.Fatalf("answer calls=%d, want 3 terminal attempts", transport.answerCalls.Load())
	}
	if len(items) != 1 {
		t.Fatalf("items=%+v, want one terminal item", items)
	}
	item := items[0]
	if item.Evidence["terminalFailure"] != true || item.Evidence["familyTerminal"] != true {
		t.Fatalf("evidence=%+v, want terminal family failure", item.Evidence)
	}
	attempts, ok := item.Evidence["attempts"].([]map[string]any)
	if !ok || len(attempts) != 3 {
		t.Fatalf("attempts=%#v, want 3 attempt details", item.Evidence["attempts"])
	}
}
