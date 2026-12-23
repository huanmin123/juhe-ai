package modelcheckowner

// quiz_retry_gate_test.go 覆盖题库两跳与通用探针的统一超时接线（2026-12-16
// 裁决）：四类触发链共用同一个 TimeoutPolicy，执行期不再创建 per-attempt
// deadline（旧 90/180/300 阶梯已删除），计划/恢复/run-now 也不再有 run 总预算。
// 派发桩只观察出站请求 ctx 是否携带 deadline，不真等窗口。

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

// quizDispatchCapture 记录每次出站请求的 ctx 是否携带 deadline。
type quizDispatchCapture struct {
	deadlines []bool
}

func (d *quizDispatchCapture) Dispatch(ctx context.Context, request *http.Request, _ keymodelruntime.Capability, _ string) (*http.Response, func(bool), error) {
	_, hasDeadline := ctx.Deadline()
	d.deadlines = append(d.deadlines, hasDeadline)
	response, err := http.DefaultTransport.RoundTrip(request)
	return response, func(bool) {}, err
}

// qbQuizPolicyFixture 构造带 1 题可解析题库的 quick 链运行时，派发经捕获桩。
func qbQuizPolicyFixture(t *testing.T, dispatcher *quizDispatchCapture) *Runtime {
	t.Helper()
	runtime, _ := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	runtime.Dispatcher = dispatcher
	runtime.TimeoutPolicy = testTimeoutPolicySource
	return runtime
}

func qbQuizPolicyRequest(trigger string) RunRequest {
	return RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "sys", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: trigger, CustomQuestionIds: []string{"q1"}}
}

// TestQuizHopsSharePolicyWithoutPerAttemptDeadline 断言 manual / scheduled /
// quality_recovery 三条链的题库作答跳与裁判跳都不再获得独立 per-attempt
// deadline：阶段预算只由统一 TimeoutPolicy 的定时器控制。
func TestQuizHopsSharePolicyWithoutPerAttemptDeadline(t *testing.T) {
	for _, trigger := range []string{"manual", "scheduled", "quality_recovery"} {
		t.Run(trigger, func(t *testing.T) {
			dispatcher := &quizDispatchCapture{}
			runtime := qbQuizPolicyFixture(t, dispatcher)
			result, err := runtime.Run(context.Background(), qbQuizPolicyRequest(trigger))
			if err != nil || result.Status != string(RunCompleted) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if len(dispatcher.deadlines) < 2 {
				t.Fatalf("%s 题库 run 至少两跳: %v", trigger, dispatcher.deadlines)
			}
			for index, hasDeadline := range dispatcher.deadlines {
				if hasDeadline {
					t.Fatalf("%s 第 %d 跳仍携带 per-attempt deadline（旧阶梯残留）", trigger, index+1)
				}
			}
		})
	}
}

// TestQuizRunReadsTimeoutPolicyOnceAndRecordsEvidence 断言每个 run 只读取一次
// settings 投影，并把四项秒数写入结果证据。
func TestQuizRunReadsTimeoutPolicyOnceAndRecordsEvidence(t *testing.T) {
	runtime := qbQuizPolicyFixture(t, &quizDispatchCapture{})
	var calls atomic.Int32
	runtime.TimeoutPolicy = func(context.Context) (modelcheckprobe.TimeoutPolicy, error) {
		calls.Add(1)
		return testTimeoutPolicy(), nil
	}
	result, err := runtime.Run(context.Background(), qbQuizPolicyRequest("manual"))
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("timeout policy reads=%d, want 1 per run", calls.Load())
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("result data=%T", result.Data)
	}
	policy, ok := data["timeoutPolicy"].(map[string]any)
	if !ok {
		t.Fatalf("timeoutPolicy evidence=%#v", data["timeoutPolicy"])
	}
	if policy["firstResponseSeconds"] != int64(120) || policy["streamIdleSeconds"] != int64(30) || policy["firstSemanticSeconds"] != int64(600) || policy["nonStreamSeconds"] != int64(600) {
		t.Fatalf("timeoutPolicy=%v, want seconds from the injected policy", policy)
	}
}

// TestQuizRunTimeoutPolicyFailureIsFailClosed 断言策略读取失败保留原始错误并
// 终止 run，不回退到旧 30s 单次超时。
func TestQuizRunTimeoutPolicyFailureIsFailClosed(t *testing.T) {
	runtime := qbQuizPolicyFixture(t, &quizDispatchCapture{})
	sentinel := errors.New("settings store unavailable")
	runtime.TimeoutPolicy = failingTimeoutPolicySource(sentinel)
	result, err := runtime.Run(context.Background(), qbQuizPolicyRequest("manual"))
	if !errors.Is(err, sentinel) {
		t.Fatalf("err=%v, want original settings error", err)
	}
	if result.Status != string(RunFailed) {
		t.Fatalf("status=%q, want failed", result.Status)
	}
}

// TestQuizRunZeroTimeoutPolicyIsFailClosed 断言 source 返回零值 policy（而非
// error）时同样 fail-closed，不静默回退默认超时。
func TestQuizRunZeroTimeoutPolicyIsFailClosed(t *testing.T) {
	runtime := qbQuizPolicyFixture(t, &quizDispatchCapture{})
	runtime.TimeoutPolicy = func(context.Context) (modelcheckprobe.TimeoutPolicy, error) {
		return modelcheckprobe.TimeoutPolicy{}, nil
	}
	result, err := runtime.Run(context.Background(), qbQuizPolicyRequest("manual"))
	if err == nil || !strings.Contains(err.Error(), "must be positive") {
		t.Fatalf("err=%v, want zero-policy validation error", err)
	}
	if result.Status != string(RunFailed) {
		t.Fatalf("status=%q, want failed", result.Status)
	}
}

// runNowDeadlineRunner 捕获 execute 传给 Runtime.Run 的 ctx 是否携带 deadline。
type runNowDeadlineRunner struct {
	hasDeadline bool
}

func (r *runNowDeadlineRunner) Run(ctx context.Context, _ RunRequest) (RunResult, error) {
	_, r.hasDeadline = ctx.Deadline()
	return RunResult{RunID: "run-budget", Status: string(RunCompleted)}, nil
}

// TestScheduleRunNowHasNoRunBudgetDeadline 断言 run-now 执行不再套 run 总预算：
// 生命周期由探针阶段策略与调度租约续租共同约束。快照携带领取写入的
// ClaimOwner 与 LeaseSeconds（与受理后的等价形态一致）；无库环境下续租循环
// 在首个节拍前就被停止，结算与释放只记错误日志。
func TestScheduleRunNowHasNoRunBudgetDeadline(t *testing.T) {
	runner := &runNowDeadlineRunner{}
	service := &ScheduleRunNowService{
		Runtime: runner,
		Source:  &BusinessSchedulerSource{},
		Build: func(_ context.Context, snapshot ScheduleRunNowSnapshot) (RunRequest, error) {
			return RunRequest{TargetID: snapshot.AccountID}, nil
		},
	}
	service.execute(ScheduleRunNowSnapshot{ScheduleID: "sch", SystemAccountID: "sys", AccountID: "acct", Revision: 1, Enabled: true, ActiveIntervalMinutes: 30, IdleIntervalMinutes: 30, PenaltyFailureThreshold: 1, ConsecutiveFailuresBefore: 0, CustomQuestionIds: []string{"q1", "q2", "q3"}, ClaimOwner: "gateway-1#runnow-budget", LeaseSeconds: 3600}, make(chan string, 1), func() {})
	if runner.hasDeadline {
		t.Fatal("run-now must not impose a whole-run deadline")
	}
}

// TestBusinessSchedulerSourceUnifiedLease 钉住统一租约：未配置回落 6 分钟，
// 配置值原样生效，题量不参与租约推导。
func TestBusinessSchedulerSourceUnifiedLease(t *testing.T) {
	if got := (&BusinessSchedulerSource{}).EffectiveLease(); got != businessLeaseDefault {
		t.Fatalf("default lease=%s, want %s", got, businessLeaseDefault)
	}
	if got := (&BusinessSchedulerSource{Lease: 2 * time.Second}).EffectiveLease(); got != 2*time.Second {
		t.Fatalf("configured lease=%s, want 2s", got)
	}
}
