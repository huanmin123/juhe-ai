package manualtest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

type progressTimeoutNetErr struct{}

func (progressTimeoutNetErr) Error() string { return "i/o timeout" }
func (progressTimeoutNetErr) Timeout() bool { return true }

// TestFormatStageProgressMessage 验证阶段晋级文案三种分支格式。
func TestFormatStageProgressMessage(t *testing.T) {
	cases := []struct {
		name     string
		progress accountprobe.StageProgress
		want     string
	}{
		{
			name: "连接测试第2档",
			progress: accountprobe.StageProgress{
				Stage: 2, TotalStages: 3,
				StageTimeout: 20 * time.Second, TotalBudget: 60 * time.Second,
				Mode: accountprobe.ModeImagesJSON, ConnectivityOnly: true,
			},
			want: "连接测试中：第 2/3 次尝试（单次超时 20s，累计最长 60s）",
		},
		{
			name: "模型测试第2档",
			progress: accountprobe.StageProgress{
				Stage: 2, TotalStages: 3,
				StageTimeout: 30 * time.Second, TotalBudget: 90 * time.Second,
				Mode: accountprobe.ModeChatJSON, ConnectivityOnly: false,
			},
			want: "真实请求测试中：第 2/3 次尝试（单次超时 30s，累计最长 90s）",
		},
		{
			name: "图片测试防御分支",
			progress: accountprobe.StageProgress{
				Stage: 2, TotalStages: 2,
				StageTimeout: 120 * time.Second, TotalBudget: 120 * time.Second,
				Mode: accountprobe.ModeImagesJSON, ConnectivityOnly: false,
			},
			want: "图片生成请求测试中：第 2/2 次尝试（单次超时 120s，累计最长 120s）",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatStageProgressMessage(tc.progress); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestExecutorStageEscalationProgress 验证 Execute 发生超时晋级到第 2/3 档时
// 通过 report 上报阶段进度文案，且第 1 档直接成功时仍只上报 1 条初始进度。
func TestExecutorStageEscalationProgress(t *testing.T) {
	t.Run("模型测试晋级第2与第3档", func(t *testing.T) {
		var attempts atomic.Int32
		client := &http.Client{
			Transport: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if attempts.Add(1) <= 2 {
					return nil, progressTimeoutNetErr{}
				}
				raw, _ := io.ReadAll(req.Body)
				body := strings.ReplaceAll(chatSuccessBody(), "juhe", challengeAnswerFromBody(raw))
				return &http.Response{
					StatusCode:    http.StatusOK,
					Body:          io.NopCloser(strings.NewReader(body)),
					Header:        http.Header{"Content-Type": []string{"application/json"}},
					ContentLength: int64(len(body)),
					Request:       req,
				}, nil
			}),
		}
		probe, err := accountprobe.NewService(accountprobe.Options{
			Source:        stubCandidateSource{},
			Client:        client,
			Secret:        testSecret,
			RetryTimeouts: accountprobe.DiagnosticRetryTimeouts,
		})
		if err != nil {
			t.Fatal(err)
		}
		executor, err := NewExecutor(ExecutorOptions{Probe: probe, Secret: testSecret})
		if err != nil {
			t.Fatal(err)
		}
		task := manualTestTask(draftEnvelope(t, map[string]any{
			"api_key":                  "sk-stage-model",
			"base_url":                 "https://stage-model.invalid/v1",
			"supported_endpoint_modes": []any{"chat_json"},
		}))
		var progress []string
		result, err := executor.Execute(context.Background(), task, func(message string) {
			progress = append(progress, message)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Success {
			t.Fatalf("第 3 档应成功: %+v", result)
		}
		want := []string{
			"真实请求测试中：本次诊断最长等待 90s",
			"真实请求测试中：第 2/3 次尝试（单次超时 30s，累计最长 90s）",
			"真实请求测试中：第 3/3 次尝试（单次超时 40s，累计最长 90s）",
		}
		if len(progress) != len(want) {
			t.Fatalf("progress = %v, want %v", progress, want)
		}
		for i := range want {
			if progress[i] != want[i] {
				t.Fatalf("progress[%d] = %q, want %q", i, progress[i], want[i])
			}
		}
	})

	t.Run("连接测试晋级第2与第3档", func(t *testing.T) {
		var attempts atomic.Int32
		client := &http.Client{
			Transport: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if attempts.Add(1) <= 2 {
					return nil, progressTimeoutNetErr{}
				}
				return &http.Response{
					StatusCode:    http.StatusBadRequest,
					Body:          io.NopCloser(strings.NewReader(`{"error":{"message":"prompt required"}}`)),
					Header:        http.Header{"Content-Type": []string{"application/json"}},
					ContentLength: -1,
					Request:       req,
				}, nil
			}),
		}
		probe, err := accountprobe.NewService(accountprobe.Options{
			Source: stubCandidateSource{},
			Client: client,
			Secret: testSecret,
		})
		if err != nil {
			t.Fatal(err)
		}
		executor, err := NewExecutor(ExecutorOptions{Probe: probe, Secret: testSecret})
		if err != nil {
			t.Fatal(err)
		}
		draft := &DraftSnapshot{
			ID:                        "acct-draft-conn-stage",
			OwnerSystemAccountID:      "sys-1",
			GroupID:                   "grp-1",
			ProviderCode:              "gpt",
			ProviderProtocolProfileID: "profile_gpt_openai_v1",
			ConnectionPresetCode:      contracts.PresetGPTOpenAIV1,
			ProtocolCode:              "openai",
			ProtocolVersion:           "v1",
			Name:                      "连接测试草稿",
			Credentials: map[string]any{
				"api_key":                  "sk-conn-stage",
				"base_url":                 "https://stage-conn.invalid/v1",
				"supported_endpoint_modes": []any{"images_json"},
			},
			ClientCompatibility: "openai_standard",
			SupportedModels:     []string{"gpt-test"},
		}
		task := accounttest.ManualTestTaskRecord{
			ID:                    "task-conn-stage",
			AccountID:             "acct-draft-conn-stage",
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
			t.Fatalf("连接测试第 3 档应按预期拒绝码判通过: %+v", result)
		}
		want := []string{
			"真实请求测试中：本次诊断最长等待 60s",
			"连接测试中：第 2/3 次尝试（单次超时 20s，累计最长 60s）",
			"连接测试中：第 3/3 次尝试（单次超时 30s，累计最长 60s）",
		}
		if len(progress) != len(want) {
			t.Fatalf("progress = %v, want %v", progress, want)
		}
		for i := range want {
			if progress[i] != want[i] {
				t.Fatalf("progress[%d] = %q, want %q", i, progress[i], want[i])
			}
		}
	})

	t.Run("多Key池晋级第2档仅上报一次", func(t *testing.T) {
		var attempts atomic.Int32
		client := &http.Client{
			Transport: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				// 3 把 Key 在第 1 档全部超时，第 2 档任意 1 把返回成功。
				if attempts.Add(1) <= 3 {
					return nil, progressTimeoutNetErr{}
				}
				raw, _ := io.ReadAll(req.Body)
				body := strings.ReplaceAll(chatSuccessBody(), "juhe", challengeAnswerFromBody(raw))
				return &http.Response{
					StatusCode:    http.StatusOK,
					Body:          io.NopCloser(strings.NewReader(body)),
					Header:        http.Header{"Content-Type": []string{"application/json"}},
					ContentLength: int64(len(body)),
					Request:       req,
				}, nil
			}),
		}
		probe, err := accountprobe.NewService(accountprobe.Options{
			Source:        stubCandidateSource{},
			Client:        client,
			Secret:        testSecret,
			RetryTimeouts: accountprobe.DiagnosticRetryTimeouts,
		})
		if err != nil {
			t.Fatal(err)
		}
		executor, err := NewExecutor(ExecutorOptions{Probe: probe, Secret: testSecret})
		if err != nil {
			t.Fatal(err)
		}
		task := manualTestTask(draftEnvelope(t, map[string]any{
			"api_keys":                 []any{"sk-pool-1111", "sk-pool-2222", "sk-pool-3333"},
			"base_url":                 "https://stage-pool.invalid/v1",
			"supported_endpoint_modes": []any{"chat_json"},
		}))
		var progress []string
		result, err := executor.Execute(context.Background(), task, func(message string) {
			progress = append(progress, message)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Success {
			t.Fatalf("多 Key 池第 2 档应成功: %+v", result)
		}
		want := []string{
			"真实请求测试中：本次诊断最长等待 90s",
			"真实请求测试中：第 2/3 次尝试（单次超时 30s，累计最长 90s）",
		}
		if len(progress) != len(want) {
			t.Fatalf("多 Key 池第 2 档应只上报一次进度: got=%v want=%v", progress, want)
		}
		for i := range want {
			if progress[i] != want[i] {
				t.Fatalf("progress[%d] = %q, want %q", i, progress[i], want[i])
			}
		}
	})

	t.Run("第1档直接成功仅上报1条初始进度", func(t *testing.T) {
		server := chatUpstream(t, http.StatusOK, chatSuccessBody(), nil, nil)
		executor := newTestExecutor(t, nil)
		task := manualTestTask(draftEnvelope(t, map[string]any{
			"api_key":                  "sk-fast-ok",
			"base_url":                 server.URL + "/v1",
			"supported_endpoint_modes": []any{"chat_json"},
		}))
		var progress []string
		result, err := executor.Execute(context.Background(), task, func(message string) {
			progress = append(progress, message)
		})
		if err != nil || !result.Success {
			t.Fatalf("第 1 档应成功: result=%+v err=%v", result, err)
		}
		if len(progress) != 1 || progress[0] != "真实请求测试中：本次诊断最长等待 90s" {
			t.Fatalf("第 1 档直接成功只能有 1 条初始进度: %v", progress)
		}
	})
}
