package accountprobe

// 手动诊断分级超时进度回调测试（多 key 退役恢复，按单 key 化语义改写）。
//
// 原版（多 key）：3 把 Key 各占一个 stage（probeView.APIKeyEntries 池分支，
// runAccountApiKeyPoolDiagnostic），进度回调每 stage 一次。Key 池分支已随
// 账户多 key 退役删除（见 ManualDiagnostics 注释），手动诊断现在对账户唯一
// 凭据走 probeFixedKey 的分级超时 stage 循环（DiagnosticRetryTimeouts =
// [20s,30s,40s]），进度回调语义保留：每个实际待测阶段开始前恰好触发一次。
// 本测试按新语义断言：前两级超时晋级、第三级成功，共 3 次回调且进度字段
// 与分级序列一致。

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// progressStageTransport 前 failFirst 次返回传输层超时，随后返回挑战成功响应。
type progressStageTransport struct {
	failFirst atomic.Int32
}

func (t *progressStageTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if int(t.failFirst.Load()) >= 1 {
		t.failFirst.Add(-1)
		return nil, w7cTimeoutError{}
	}
	raw, _ := io.ReadAll(request.Body)
	body := `{"choices":[{"message":{"content":"` + challengeAnswerFromBody(raw) + `"},"finish_reason":"stop"}]}`
	return &http.Response{
		StatusCode:    http.StatusOK,
		Body:          io.NopCloser(strings.NewReader(body)),
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		ContentLength: int64(len(body)),
		Request:       request,
	}, nil
}

func TestManualDiagnosticsWithProgressStageCallbackOncePerStage(t *testing.T) {
	transport := &progressStageTransport{failFirst: *new(atomic.Int32)}
	transport.failFirst.Store(2)
	client := &http.Client{Transport: transport}

	view := probeView("https://stage-progress.invalid")
	service, err := NewService(Options{
		Source:        &fakeSource{view: view},
		Secret:        "progress-secret",
		Client:        client,
		Now:           testNowNow,
		RetryTimeouts: DiagnosticRetryTimeouts,
	})
	if err != nil {
		t.Fatal(err)
	}

	var stages []StageProgress
	obs, err := service.ManualDiagnosticsWithProgress(context.Background(), view, false, func(p StageProgress) {
		stages = append(stages, p)
	})
	if err != nil {
		t.Fatalf("诊断失败: %v", err)
	}
	if obs == nil || !obs.Result.Success {
		t.Fatalf("第 3 级应成功: %+v", obs)
	}
	// 每阶段只触发一次回调：两级超时晋级 + 第三级成功 = 3 个 stage。
	if len(stages) != 3 {
		t.Fatalf("每阶段只能触发一次回调，实测 = %+v", stages)
	}
	if stages[0].Stage != 1 || stages[0].TotalStages != 3 || stages[0].StageTimeout != 20*time.Second || stages[0].TotalBudget != 90*time.Second || stages[0].ConnectivityOnly {
		t.Fatalf("stage 1 进度不符: %+v", stages[0])
	}
	if stages[1].Stage != 2 || stages[1].TotalStages != 3 || stages[1].StageTimeout != 30*time.Second || stages[1].TotalBudget != 90*time.Second || stages[1].ConnectivityOnly {
		t.Fatalf("stage 2 进度不符: %+v", stages[1])
	}
	if stages[2].Stage != 3 || stages[2].TotalStages != 3 || stages[2].StageTimeout != 40*time.Second || stages[2].TotalBudget != 90*time.Second || stages[2].ConnectivityOnly {
		t.Fatalf("stage 3 进度不符: %+v", stages[2])
	}
}
