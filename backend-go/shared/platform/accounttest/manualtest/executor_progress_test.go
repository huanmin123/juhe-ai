package manualtest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest"
	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/accountprobe"
)

// T225：进度提示 maxTotalTimeoutMs 必须与探针实际分级预算一致——模型测试
// 90s / images_json 120s（ImageDiagnosticRetryTimeouts 单次长预算），连接测试
// 按 ConnectivityRetryTimeouts 专用阶梯 60s，且连接测试不使用 images 长预算档
// （probe 侧 ConnectivityOnly 优先，withScheduleForView 同一优先级）。
func TestReportProgressTimeoutBudget(t *testing.T) {
	cases := []struct {
		name           string
		mode           string
		connectionTest bool
		wantMessage    string
	}{
		{
			name:           "连接测试 chat 模式按 60s 阶梯",
			mode:           "chat_json",
			connectionTest: true,
			wantMessage:    "真实请求测试中：本次诊断最长等待 60s",
		},
		{
			name:           "连接测试 images 模式不用 120s 长预算档",
			mode:           string(accountprobe.ModeImagesJSON),
			connectionTest: true,
			wantMessage:    "图像生成测试中：本次诊断最长等待 60s",
		},
		{
			name:        "模型测试 chat 模式保持 90s",
			mode:        "chat_json",
			wantMessage: "真实请求测试中：本次诊断最长等待 90s",
		},
		{
			name:        "模型测试 images 模式保持 120s 长预算档",
			mode:        string(accountprobe.ModeImagesJSON),
			wantMessage: "图像生成测试中：本次诊断最长等待 120s",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := &accountprobe.View{HealthCheckEndpointMode: tc.mode}
			var messages []string
			reportProgress(func(message string) { messages = append(messages, message) }, view, tc.connectionTest)
			if len(messages) != 1 || messages[0] != tc.wantMessage {
				t.Fatalf("进度消息 = %v, want %q", messages, tc.wantMessage)
			}
		})
	}
}

// 连接测试任务经 Execute 全链路：model / test_endpoint_mode 均为空
// （isConnectionTestTask 命中）+ images_json 声明形态，进度提示必须按 60s
// 阶梯而非 images 120s 长预算档；上游按规格返回预期拒绝码 400 → 连通通过。
func TestExecutorConnectionTaskProgressUsesConnectivityBudget(t *testing.T) {
	var requests [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, []string{r.Method, r.URL.Path})
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)

	draft := &DraftSnapshot{
		ID:                        "acct-draft-conn-1",
		OwnerSystemAccountID:      "sys-1",
		GroupID:                   "grp-1",
		ProviderCode:              "gpt",
		ProviderProtocolProfileID: "profile_gpt_openai_v1",
		ConnectionPresetCode:      contracts.PresetGPTOpenAIV1,
		ProtocolCode:              "openai",
		ProtocolVersion:           "v1",
		Name:                      "连接测试草稿",
		Type:                      "api_key",
		Credentials: map[string]any{
			"api_key":                  "sk-conn-123456",
			"base_url":                 server.URL + "/v1",
			"supported_endpoint_modes": []any{"images_json"},
		},
		ClientCompatibility: "openai_standard",
		SupportedModels:     []string{"gpt-test"},
	}
	executor := newTestExecutor(t, nil)
	task := accounttest.ManualTestTaskRecord{
		ID:                    "task-conn-1",
		AccountID:             "acct-draft-conn-1",
		Diagnostics:           "full",
		DraftAccountEncrypted: encryptDraft(t, draft),
	}
	var progress []string
	result, err := executor.Execute(context.Background(), task, func(message string) {
		progress = append(progress, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatalf("连接测试应按预期拒绝码判通过: %+v", result)
	}
	if len(progress) != 1 || !strings.Contains(progress[0], "最长等待 60s") {
		t.Fatalf("连接测试进度消息应按 60s 阶梯: %v", progress)
	}
	if len(requests) != 1 || requests[0][0] != "POST" || requests[0][1] != "/v1/images/generations" {
		t.Fatalf("上游请求 = %v", requests)
	}
}
