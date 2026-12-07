package modelcheckowner

// quiz_retry_gate_test.go 覆盖题库阶梯的触发链门控与 run-now 预算推导
// （2026-12-07 裁决）：题库阶梯 90/180/300 只随 manual / schedule_now 装配，
// 计划（scheduled）/恢复链维持探针阶梯 20/30/40；run-now 预算=基础 10 分钟
// +按题量×两跳×阶梯最坏。deadline 在客户端派发边界捕获（DispatcherPort 桩
// 记录出站请求 ctx 的 per-attempt deadline；HTTP 服务端 ctx 不携带客户端
// deadline，故不经 httptest handler 记录），断言只看 deadline 值，不真等阶梯。

import (
	"context"
	"net/http"
	"testing"
	"time"

	keymodelruntime "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/business/key_model_runtime"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/modelcheckprobe"
)

// quizDeadlineDispatcher 捕获每次出站请求的 ctx deadline 剩余量（round 到
// 秒，吸收调度抖动）后把请求交回默认 transport 直连 fixture 上游。
type quizDeadlineDispatcher struct {
	remainders []time.Duration
}

func (d *quizDeadlineDispatcher) Dispatch(ctx context.Context, request *http.Request, _ keymodelruntime.Capability, _ string) (*http.Response, func(bool), error) {
	if deadline, ok := ctx.Deadline(); ok {
		d.remainders = append(d.remainders, time.Until(deadline).Round(time.Second))
	}
	response, err := http.DefaultTransport.RoundTrip(request)
	return response, func(bool) {}, err
}

// TestQuizRetryGateManualLadderViaQuestionBank 以可解析题库直跑 quick 链，
// 断言题库作答跳首尝试 deadline≈90s（题库阶梯首档 90s±5s 调度余量），
// 且最后一次派发是题库裁判跳（同样 ≈90s，证明整族走题库阶梯）。题库两跳
// 位于 quick 链最末（非题库探针在前），故取派发序列的最后两次。
func TestQuizRetryGateManualLadderViaQuestionBank(t *testing.T) {
	dispatcher := &quizDeadlineDispatcher{}
	runtime, _ := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	runtime.Dispatcher = dispatcher
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "actor", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "manual", CustomQuestionIds: []string{"q1"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(dispatcher.remainders) < 2 {
		t.Fatalf("题库 run 至少两跳: %v", dispatcher.remainders)
	}
	answerHop := dispatcher.remainders[len(dispatcher.remainders)-2]
	gradeHop := dispatcher.remainders[len(dispatcher.remainders)-1]
	if answerHop < 85*time.Second || answerHop > 95*time.Second {
		t.Fatalf("manual quiz answer hop first-attempt deadline=%v, want ~90s (quiz ladder first rung)", answerHop)
	}
	if gradeHop < 85*time.Second || gradeHop > 95*time.Second {
		t.Fatalf("manual quiz grade hop first-attempt deadline=%v, want ~90s (quiz ladder first rung)", gradeHop)
	}
}

// TestQuizRetryGateScheduledKeepsProbeLadder 断言 scheduled 触发不装配题库
// 阶梯：题库跳首尝试 deadline 钉在探针阶梯 quick 档首档 20s（区间 15-20s，
// 秒级取整含捕获延迟），能同时挡住「误装题库阶梯（90s 档）」与「首档漂移
// 到 30/40s 档」，维持计划/恢复链的 lease fence 约束口径。
func TestQuizRetryGateScheduledKeepsProbeLadder(t *testing.T) {
	dispatcher := &quizDeadlineDispatcher{}
	runtime, _ := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	runtime.Dispatcher = dispatcher
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "sys", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "scheduled", ScheduleID: "sch-1", CustomQuestionIds: []string{"q1"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(dispatcher.remainders) < 2 {
		t.Fatalf("题库 run 至少两跳: %v", dispatcher.remainders)
	}
	answerHop := dispatcher.remainders[len(dispatcher.remainders)-2]
	if answerHop <= 15*time.Second || answerHop > 20*time.Second {
		t.Fatalf("scheduled quiz answer hop first-attempt deadline=%v, want probe ladder first rung ~20s, not 30/40s rung or the quiz ladder", answerHop)
	}
}

// runNowBudgetRunner 捕获 execute 传给 Runtime.Run 的 ctx deadline 剩余量。
type runNowBudgetRunner struct {
	remainder time.Duration
}

func (r *runNowBudgetRunner) Run(ctx context.Context, _ RunRequest) (RunResult, error) {
	if deadline, ok := ctx.Deadline(); ok {
		r.remainder = time.Until(deadline).Round(time.Second)
	}
	return RunResult{RunID: "run-budget", Status: string(RunCompleted)}, nil
}

// TestScheduleRunNowBudgetQuizAware 钉死 run-now 预算推导：RunBudget=0 时
// 无题库 → 默认基础 10 分钟；3 题 → 10 分钟 + QuizWorstCaseDuration(3)=3444s。
func TestScheduleRunNowBudgetQuizAware(t *testing.T) {
	newService := func(runner *runNowBudgetRunner) *ScheduleRunNowService {
		return &ScheduleRunNowService{
			Runtime: runner,
			Source:  &BusinessSchedulerSource{},
			Build: func(_ context.Context, snapshot ScheduleRunNowSnapshot) (RunRequest, error) {
				return RunRequest{TargetID: snapshot.AccountID}, nil
			},
		}
	}
	t.Run("无题库默认10分钟", func(t *testing.T) {
		runner := &runNowBudgetRunner{}
		service := newService(runner)
		service.execute(ScheduleRunNowSnapshot{ScheduleID: "sch", SystemAccountID: "sys", AccountID: "acct", Revision: 1, Enabled: true, IntervalMinutes: 30}, make(chan string, 1), func() {})
		if runner.remainder < 590*time.Second || runner.remainder > 600*time.Second {
			t.Fatalf("no-quiz run-now budget=%v, want base 10m", runner.remainder)
		}
	})
	t.Run("3题追加题库预算", func(t *testing.T) {
		runner := &runNowBudgetRunner{}
		service := newService(runner)
		want := scheduleRunNowBaseBudget + modelcheckprobe.QuizWorstCaseDuration(3)
		service.execute(ScheduleRunNowSnapshot{ScheduleID: "sch", SystemAccountID: "sys", AccountID: "acct", Revision: 1, Enabled: true, IntervalMinutes: 30, CustomQuestionIds: []string{"q1", "q2", "q3"}}, make(chan string, 1), func() {})
		if runner.remainder < want-10*time.Second || runner.remainder > want {
			t.Fatalf("3-question run-now budget=%v, want %v (base+QuizWorstCaseDuration(3))", runner.remainder, want)
		}
	})
	t.Run("显式RunBudget不受题库追加", func(t *testing.T) {
		runner := &runNowBudgetRunner{}
		service := newService(runner)
		service.RunBudget = time.Minute
		service.execute(ScheduleRunNowSnapshot{ScheduleID: "sch", SystemAccountID: "sys", AccountID: "acct", Revision: 1, Enabled: true, IntervalMinutes: 30, CustomQuestionIds: []string{"q1", "q2", "q3"}}, make(chan string, 1), func() {})
		if runner.remainder < 55*time.Second || runner.remainder > 60*time.Second {
			t.Fatalf("explicit RunBudget must win: budget=%v, want 1m", runner.remainder)
		}
	})
}
