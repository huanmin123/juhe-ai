package modelcheckprobe

// w9f 覆盖收尾：RunSuite 各阶段的终局失败短路分支（脚本化目标服务器）。
// 2026-12-17 通用化改造后 structured/tool/token/长上下文阶段已删除；完整 200
// 的内容/解析门失败不再截断（coreSuccess 截断取消），只有核心请求失败
// （非 200、200 不完整/超限/模型不可用/terminal）才停止后续探针并补 usage。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// w9fScriptedServer 按调用序号返回脚本化响应：负数表示 HTTP 状态码，
// 0 表示成功输出 OK-MODEL-CHECK（后续调用沿用最后一条脚本）。
func w9fScriptedServer(t *testing.T, script []int) *httptest.Server {
	t.Helper()
	var call int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(atomic.AddInt64(&call, 1)) - 1
		if index >= len(script) {
			index = len(script) - 1
		}
		status := script[index]
		if status < 0 {
			w.WriteHeader(-status)
			_, _ = w.Write([]byte(`{"error":{"message":"stage failure"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	}))
}

func w9fSuite(endpoint string, profile string) Suite {
	return Suite{
		Endpoint: endpoint, ProviderCode: "gpt", ProviderProtocolProfileID: "profile_gpt_openai_v1",
		Client: &http.Client{}, Model: "gpt-5.6-sol", Profile: profile,
		Protocol: modelcheckprotocol.ProtocolOpenAIResponses,
	}
}

func w9fJoinedKinds(items []Evaluation) string {
	joined := ""
	for _, item := range items {
		joined += unscopedKind(item.Kind) + ","
	}
	return joined
}

// TestW9FSuiteCoreExecuteErrorsSurface：目标服务器不可达 → execute 返回
// 结果带 ErrorMessage，RunSuite 核心请求失败短路，仅保留 basic+usage。
func TestW9FSuiteCoreExecuteErrorsSurface(t *testing.T) {
	server := w9fScriptedServer(t, []int{0})
	server.Close()
	items, err := RunSuite(context.Background(), w9fSuite(server.URL, "full"), time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	joined := w9fJoinedKinds(items)
	if !strings.Contains(joined, "protocol_basic") || !strings.Contains(joined, "usage") {
		t.Fatalf("kinds = %s", joined)
	}
	for _, retired := range []string{"identity", "behavior", "stability", "sampling", "structured", "tool"} {
		if strings.Contains(joined, retired) {
			t.Fatalf("terminal basic must stop families: %s", joined)
		}
	}
}

// TestW9FSuiteIdentityTerminalStopsBeforeBehavior：身份族请求在重试边界
// 耗尽（502 终局）→ 家族终态截断整轮，保留已产出的身份项与 usage。
func TestW9FSuiteIdentityTerminalStopsBeforeBehavior(t *testing.T) {
	server := w9fScriptedServer(t, []int{0, 0, -502})
	defer server.Close()
	items, err := RunSuite(context.Background(), w9fSuite(server.URL, "full"), time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	joined := w9fJoinedKinds(items)
	if !strings.Contains(joined, "identity") || !strings.Contains(joined, "usage") {
		t.Fatalf("kinds = %s", joined)
	}
	for _, stopped := range []string{"behavior", "stability", "sampling"} {
		if strings.Contains(joined, stopped) {
			t.Fatalf("identity terminal must stop later families: %s", joined)
		}
	}
}

// TestW9FSuiteComplete200ContentGateFailureContinuesDownstream：完整 200 的
// 内容门失败（200 错误信封）不再截断——basic 输出 failed 内容门证据（无
// requestFailure），quick 下游身份组继续执行，整轮以 usage 收尾且汇总判
// unavailable（基础协议门失败）。
func TestW9FSuiteComplete200ContentGateFailureContinuesDownstream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"message":"soft upstream error"}}`))
	}))
	defer server.Close()
	items, err := RunSuite(context.Background(), w9fSuite(server.URL, "quick"), time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	joined := w9fJoinedKinds(items)
	if !strings.Contains(joined, "identity") {
		t.Fatalf("complete-200 content gate failure must continue downstream: %s", joined)
	}
	if !strings.Contains(joined, "usage") {
		t.Fatalf("usage evidence missing: %s", joined)
	}
	for _, item := range items {
		if item.Kind == "protocol_basic" {
			if item.Status != "failed" || item.Evidence["requestFailure"] != nil || item.Evidence["success"] != true {
				t.Fatalf("basic item must be a failed content gate without requestFailure: %+v", item)
			}
		}
	}
	summary := SummarizeChecks(items, false, "quick")
	if summary.Level != "unavailable" {
		t.Fatalf("basic content gate failure must summarize unavailable: %+v", summary)
	}
}
