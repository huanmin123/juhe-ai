package modelcheckprobe

// w9f 覆盖收尾：RunSuite 单档编排的阶段短路分支（脚本化目标服务器）。
// 完整 200 的内容/解析门失败不截断，只有核心请求失败停止阶段 2/3；辅助族
// 终态失败停止题库派发（已派发族跑完留证）。2026-12-18 综合计分改造后
// usage/stability/sampling/structured/tool 阶段与 quick/full 档位已退役。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

func w9fSuite(endpoint string) Suite {
	return Suite{
		Endpoint: endpoint, ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Client: &http.Client{}, Model: "gpt-5.6-sol",
		Protocol:     modelcheckprotocol.ProtocolOpenAIResponses,
		EndpointMode: modelcheckprotocol.EndpointModeResponsesSSE,
	}
}

func w9fJoinedKinds(items []Evaluation) string {
	joined := ""
	for _, item := range items {
		joined += unscopedKind(item.Kind) + ","
	}
	return joined
}

// TestW9FSuiteCoreExecuteErrorsSurface：目标服务器不可达 → 核心门两项各自
// 请求失败留证（零 Retry 下非 200/连接失败即 terminal），阶段 2/3 不派发，
// 退役族不出现。
func TestW9FSuiteCoreExecuteErrorsSurface(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unreachable target must not be contacted")
	}))
	server.Close()
	items, err := RunSuite(context.Background(), w9fSuite(server.URL), time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("core gate failure must keep exactly basic+stream items: %s", w9fJoinedKinds(items))
	}
	statuses := map[string]string{}
	for _, item := range items {
		statuses[unscopedKind(item.Kind)] = item.Status
	}
	// Responses 协议流式 kind 走 responses_stream 别名。
	if statuses["protocol_basic"] != "skipped" || statuses["responses_stream"] != "skipped" {
		t.Fatalf("statuses=%v", statuses)
	}
	for _, retired := range []string{"identity", "behavior", "custom_quiz", "usage", "stability", "sampling"} {
		if strings.Contains(w9fJoinedKinds(items), retired) {
			t.Fatalf("terminal core gate must stop families: %s", w9fJoinedKinds(items))
		}
	}
}

// TestW9FSuiteAuxiliaryFamilyTerminalStopsQuiz：锚点族 502 终态 → 题库不派发，
// 已派发的其余族跑完留证；汇总 unverified + uncertain（无题库分）。
func TestW9FSuiteAuxiliaryFamilyTerminalStopsQuiz(t *testing.T) {
	quizRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		text := string(body)
		if strings.Contains(text, "Reference answer:") || strings.Contains(text, "quiz-question-") {
			quizRequests++
		}
		if strings.Contains(text, "仓库清点锚点题") {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"anchor family down"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.6-sol\",\"output_text\":" + mustJSONText(t, standardOutputForProbe(body)) + ",\"usage\":{\"total_tokens\":2}}}\n\ndata: [DONE]\n"))
	}))
	defer server.Close()
	suite := w9fSuite(server.URL)
	suite.QuizRequested = true
	suite.QuizQuestions = quizTestQuestions()
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	joined := w9fJoinedKinds(items)
	byKind := map[string]Evaluation{}
	for _, item := range items {
		byKind[unscopedKind(item.Kind)] = item
	}
	anchor, ok := byKind["identity_anchor"]
	if !ok || anchor.Status != "skipped" || anchor.Evidence["terminalFailure"] != true {
		t.Fatalf("anchor family must stay terminal: %+v", anchor)
	}
	for _, kind := range []string{"identity_selfreport", "identity_extraction", "behavior_probe"} {
		item, ok := byKind[kind]
		if !ok || item.Status != "passed" {
			t.Fatalf("dispatched families must finish with evidence: %s -> %+v", kind, item)
		}
	}
	if strings.Contains(joined, "custom_quiz") || quizRequests != 0 {
		t.Fatalf("quiz must not be dispatched after auxiliary terminal: kinds=%s quizRequests=%d", joined, quizRequests)
	}
	summary := SummarizeChecksWithQuizConfigured(items, 0)
	if summary.ScoreAvailable || summary.Level != "uncertain" || !summary.ModelCheckUnverified {
		t.Fatalf("auxiliary terminal must stay unjudged and unverified: %+v", summary)
	}
}

// TestW9FSuiteComplete200ContentGateFailureContinuesDownstream：完整 200 的
// 内容门失败（流式输出与期望不符）不截断——basic 输出 failed 内容门证据
// （无 requestFailure），阶段 2 身份/行为族继续执行；汇总按基础协议门失败判
// unavailable。
func TestW9FSuiteComplete200ContentGateFailureContinuesDownstream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.6-sol\",\"output_text\":\"wrong-content\",\"usage\":{\"total_tokens\":2}}}\n\ndata: [DONE]\n"))
	}))
	defer server.Close()
	items, err := RunSuite(context.Background(), w9fSuite(server.URL), time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	joined := w9fJoinedKinds(items)
	if !strings.Contains(joined, "identity") || !strings.Contains(joined, "behavior") {
		t.Fatalf("complete-200 content gate failure must continue downstream: %s", joined)
	}
	// 完整 200 的内容门失败以 warning 落证（中性/不符输出不冒充 failed 请求
	// 失败），等级由基础门失败推导 unavailable。
	for _, item := range items {
		if item.Kind == "protocol_basic" {
			if item.Status != "warning" || item.Evidence["requestFailure"] != nil || item.Evidence["success"] != true || item.Evidence["outputMatches"] != false {
				t.Fatalf("basic item must be a content-gate warning without requestFailure: %+v", item)
			}
		}
	}
	summary := SummarizeChecksWithQuizConfigured(items, 0)
	if summary.Level != "unavailable" {
		t.Fatalf("basic content gate failure must summarize unavailable: %+v", summary)
	}
}
