package modelcheckprobe

// suite_hooks_test.go 覆盖逐探针回调契约：每个带 ItemKey 标签的真实探针
// 请求各触发一次 OnProbeStarted / OnProbeCompleted（按 itemKey 成对、字段
// 真实），回调缺失时执行结果与既有路径一致。分阶段并发后探针间全局顺序
// 不确定（suite.serializeHooks 只保证串行化），断言按 itemKey 多重集成对。

import (
	"context"
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprotocol"
)

// TestWProbeHooksFirePerProbe：单档全成功 run 的回调成对性与载荷字段。
func TestWProbeHooksFirePerProbe(t *testing.T) {
	server := standardSuiteServer(t, "gpt-5.6-sol")
	defer server.Close()
	type hookRecord struct {
		kind    string
		payload ProbeHook
	}
	var sequence []hookRecord
	suite := standardSuite(server.URL, &http.Client{}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	suite.RequestModel = "gpt-5.6-public"
	suite.ModelMappingApplied = true
	suite.OnProbeStarted = func(hook ProbeHook) {
		sequence = append(sequence, hookRecord{kind: "started", payload: hook})
	}
	suite.OnProbeCompleted = func(hook ProbeHook) {
		sequence = append(sequence, hookRecord{kind: "completed", payload: hook})
	}
	items, err := RunSuite(context.Background(), suite, time.Second)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(sequence) == 0 || len(sequence)%2 != 0 {
		t.Fatalf("hook 序列必须成对: %d", len(sequence))
	}
	// 回调总量与 itemKey 多重集：basic/stream 各 1、自报/复读各 2、锚点 1、
	// 行为 4；并发下全局顺序不固定，只按 key 计数断言成对。
	startedKeys := map[string]int{}
	completedKeys := map[string]int{}
	var basicStarted, basicCompleted *hookRecord
	for _, record := range sequence {
		if record.kind == "started" {
			startedKeys[record.payload.ItemKey]++
			if record.payload.ItemKey == "protocol_basic" && basicStarted == nil {
				copied := record
				basicStarted = &copied
			}
		} else {
			completedKeys[record.payload.ItemKey]++
			if record.payload.ItemKey == "protocol_basic" && basicCompleted == nil {
				copied := record
				basicCompleted = &copied
			}
		}
	}
	expected := map[string]int{"protocol_basic": 1, "protocol_stream": 1, "identity_selfreport": 2, "identity_extraction": 2, "identity_anchor": 1, "behavior_probe": 4}
	for key, want := range expected {
		if startedKeys[key] != want || completedKeys[key] != want {
			t.Fatalf("itemKey %q started=%d completed=%d 期望各 %d（全部=%v/%v）", key, startedKeys[key], completedKeys[key], want, startedKeys, completedKeys)
		}
	}
	if len(startedKeys) != len(expected) {
		t.Fatalf("未预期的 itemKey: %v", startedKeys)
	}
	if len(items) == 0 {
		t.Fatal("hooks 不得改变返回项")
	}
	if basicStarted == nil || basicCompleted == nil {
		t.Fatal("protocol_basic 回调缺失")
	}
	hook := basicStarted.payload
	if hook.Method != http.MethodPost || hook.Path != "/v1/responses" {
		t.Fatalf("started 方法/路径=%q %q", hook.Method, hook.Path)
	}
	if hook.ExpectedModel != "gpt-5.6-sol" || hook.UpstreamModel != "gpt-5.6-sol" || hook.RequestModel != "gpt-5.6-public" || !hook.ModelMappingApplied {
		t.Fatalf("started 模型字段=%+v", hook)
	}
	completed := basicCompleted.payload
	if completed.StatusCode != http.StatusOK || !completed.Success {
		t.Fatalf("completed 状态=%+v", completed)
	}
	if completed.ResponseModel != "gpt-5.6-sol" {
		t.Fatalf("completed 结果字段=%+v", completed)
	}
	if completed.DurationMS < 0 {
		t.Fatalf("completed 耗时=%d", completed.DurationMS)
	}
	if completed.OutputPreview != "OK-MODEL-CHECK" {
		t.Fatalf("completed 输出预览=%q", completed.OutputPreview)
	}
}

// kindStatusSignature 输出按 Kind+Status 稳定排序的签名：身份族题面每轮
// 随机，跨运行逐字节比较不可行，回调观察等价性只在 kind/状态层面断言。
func kindStatusSignature(items []Evaluation) []string {
	signed := make([]string, 0, len(items))
	for _, item := range items {
		signed = append(signed, item.Kind+"="+item.Status)
	}
	sort.Strings(signed)
	return signed
}

// TestWProbeHooksNilKeepItemsIdentical：回调缺失与回调存在两次执行在
// kind/状态层面必须一致（hooks 只观察，不改变执行路径与结果）。
func TestWProbeHooksNilKeepItemsIdentical(t *testing.T) {
	server := standardSuiteServer(t, "gpt-5.6-sol")
	defer server.Close()
	plain, err := RunSuite(context.Background(), standardSuite(server.URL, &http.Client{}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses), time.Second)
	if err != nil {
		t.Fatalf("无回调 run: %v", err)
	}
	hookedSuite := standardSuite(server.URL, &http.Client{}, "gpt-5.6-sol", modelcheckprotocol.ProtocolOpenAIResponses)
	hookedSuite.OnProbeStarted = func(ProbeHook) {}
	hookedSuite.OnProbeCompleted = func(ProbeHook) {}
	hooked, err := RunSuite(context.Background(), hookedSuite, time.Second)
	if err != nil {
		t.Fatalf("带回调 run: %v", err)
	}
	plainSignature := kindStatusSignature(plain)
	hookedSignature := kindStatusSignature(hooked)
	if len(plainSignature) == 0 || len(plainSignature) != len(hookedSignature) {
		t.Fatalf("项数不一致: %v vs %v", plainSignature, hookedSignature)
	}
	for index := range plainSignature {
		if plainSignature[index] != hookedSignature[index] {
			t.Fatalf("回调不得改变结果: 无回调=%v 带回调=%v", plainSignature, hookedSignature)
		}
	}
}

// TestWProbeOutputPreviewBounds：输出预览必须截断，避免超长完成文本进入
// 进度事件。
func TestWProbeOutputPreviewBounds(t *testing.T) {
	long := make([]rune, 200)
	for index := range long {
		long[index] = '字'
	}
	if got := probeOutputPreview(string(long)); len([]rune(got)) != 120 {
		t.Fatalf("预览长度=%d", len([]rune(got)))
	}
	if got := probeOutputPreview("  OK  "); got != "OK" {
		t.Fatalf("预览修剪=%q", got)
	}
}
