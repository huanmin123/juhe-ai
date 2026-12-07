package modelcheckowner

// quiz_retry_gate_test.go 覆盖题库阶梯的四链全装配与租约/预算同源推导
// （2026-12-07 第二次裁决）：题库阶梯 90/180/300 随 manual / schedule_now /
// scheduled（计划）/ quality_recovery（恢复）四条触发链与题库测试链全装配；
// 计划/恢复链的执行预算=ScheduleRunBudget(LeaseForQuestions(题量))，租约与
// 预算同源推导（恒等式见 LeaseForQuestions 注释）。deadline 在客户端派发
// 边界捕获（DispatcherPort 桩记录出站请求 ctx 的 per-attempt deadline；HTTP
// 服务端 ctx 不携带客户端 deadline，故不经 httptest handler 记录），断言只
// 看 deadline 值，不真等阶梯。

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

// qbQuizLadderFixture 构造带 1 题可解析题库的 quick 链运行时，派发经捕获桩。
func qbQuizLadderFixture(t *testing.T, dispatcher *quizDeadlineDispatcher) *Runtime {
	t.Helper()
	runtime, _ := qbQuizRuntimeFixtureWithHandler(t, []modelcheckprobe.QuizQuestion{
		{ID: "q1", Title: "题一", Question: "QUESTION-ONE：1+1=?", ReferenceAnswer: "2"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5.6-sol","output_text":"OK-MODEL-CHECK","usage":{"total_tokens":2}}`))
	})
	runtime.Dispatcher = dispatcher
	return runtime
}

// assertQuizLadderFirstAttempt 断言题库作答跳首尝试 deadline≈90s（题库阶梯
// 首档 90s±5s 调度余量），能同时挡住「漏装题库阶梯（探针阶梯 20s 档）」与
// 「首档漂移到 180/300s 档」。
func assertQuizLadderFirstAttempt(t *testing.T, dispatcher *quizDeadlineDispatcher, trigger string) {
	t.Helper()
	if len(dispatcher.remainders) < 2 {
		t.Fatalf("%s 题库 run 至少两跳: %v", trigger, dispatcher.remainders)
	}
	answerHop := dispatcher.remainders[len(dispatcher.remainders)-2]
	if answerHop < 85*time.Second || answerHop > 95*time.Second {
		t.Fatalf("%s quiz answer hop first-attempt deadline=%v, want ~90s (quiz ladder first rung)", trigger, answerHop)
	}
}

// TestQuizRetryGateManualLadderViaQuestionBank 以可解析题库直跑 quick 链，
// 断言 manual 链题库作答跳与裁判跳首尝试 deadline 都 ≈90s（题库阶梯首档）。
// 题库两跳位于 quick 链最末（非题库探针在前），故取派发序列的最后两次。
func TestQuizRetryGateManualLadderViaQuestionBank(t *testing.T) {
	dispatcher := &quizDeadlineDispatcher{}
	runtime := qbQuizLadderFixture(t, dispatcher)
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

// TestQuizRetryGateScheduledUsesQuizLadder 断言 scheduled（计划）链装配题库
// 阶梯（2026-12-07 第二次裁决，四链全装配）：题库跳首尝试 deadline≈90s。
func TestQuizRetryGateScheduledUsesQuizLadder(t *testing.T) {
	dispatcher := &quizDeadlineDispatcher{}
	runtime := qbQuizLadderFixture(t, dispatcher)
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "sys", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "scheduled", ScheduleID: "sch-1", CustomQuestionIds: []string{"q1"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertQuizLadderFirstAttempt(t, dispatcher, "scheduled")
}

// TestQuizRetryGateQualityRecoveryUsesQuizLadder 断言 quality_recovery（恢复）
// 链同样装配题库阶梯：题库跳首尝试 deadline≈90s。
func TestQuizRetryGateQualityRecoveryUsesQuizLadder(t *testing.T) {
	dispatcher := &quizDeadlineDispatcher{}
	runtime := qbQuizLadderFixture(t, dispatcher)
	result, err := runtime.Run(context.Background(), RunRequest{SystemAccountID: "sys", ActorSystemAccountID: "sys", TargetType: "account", TargetID: "acct", Model: "gpt-5.6-sol", Profile: "quick", ConfigRevision: "cfg-1", PolicyRevision: "pol-1", TriggerKind: "quality_recovery", CustomQuestionIds: []string{"q1"}})
	if err != nil || result.Status != string(RunCompleted) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertQuizLadderFirstAttempt(t, dispatcher, "quality_recovery")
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
// 无题库 → 默认基础 10 分钟；3 题 → QuizAwareRunBudget(3)（基础+题库最坏），
// 与调度计划/恢复链共用同一推导函数。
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
		want := QuizAwareRunBudget(3)
		service.execute(ScheduleRunNowSnapshot{ScheduleID: "sch", SystemAccountID: "sys", AccountID: "acct", Revision: 1, Enabled: true, IntervalMinutes: 30, CustomQuestionIds: []string{"q1", "q2", "q3"}}, make(chan string, 1), func() {})
		if runner.remainder < want-10*time.Second || runner.remainder > want {
			t.Fatalf("3-question run-now budget=%v, want %v (QuizAwareRunBudget(3))", runner.remainder, want)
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

// TestQuizLeaseBudgetDerivationPins 钉死题库感知租约/预算的共用推导（T3）：
// n=0/1/2/3 的 LeaseForQuestions 与 QuizAwareRunBudget 钉值、恒等式
// ScheduleRunBudget(LeaseForQuestions(n))==QuizAwareRunBudget(n)（n≥1，
// 租约与预算同源不漂移）、n=0 回落 EffectiveLease（未配置即默认 6 分钟）。
func TestQuizLeaseBudgetDerivationPins(t *testing.T) {
	source := &BusinessSchedulerSource{}
	// 单跳最坏 = 90+180+300+2×2s = 574s；每题两跳；基础预算 10 分钟。
	for _, tc := range []struct {
		n           int
		wantBudget  time.Duration
		wantLease   time.Duration
		leaseIsBase bool
	}{
		{n: 0, wantBudget: 10 * time.Minute, wantLease: 6 * time.Minute, leaseIsBase: true},
		{n: 1, wantBudget: 10*time.Minute + 1148*time.Second, wantLease: 10*time.Minute + 1148*time.Second + 30*time.Second},
		{n: 2, wantBudget: 10*time.Minute + 2296*time.Second, wantLease: 10*time.Minute + 2296*time.Second + 30*time.Second},
		{n: 3, wantBudget: 10*time.Minute + 3444*time.Second, wantLease: 10*time.Minute + 3444*time.Second + 30*time.Second},
	} {
		if got := QuizAwareRunBudget(tc.n); got != tc.wantBudget {
			t.Fatalf("QuizAwareRunBudget(%d)=%s, want %s", tc.n, got, tc.wantBudget)
		}
		if got := source.LeaseForQuestions(tc.n); got != tc.wantLease {
			t.Fatalf("LeaseForQuestions(%d)=%s, want %s", tc.n, got, tc.wantLease)
		}
		if tc.leaseIsBase {
			continue
		}
		// 恒等式：租约减执行余量必须还原为同一条预算推导（n≥1）。
		if got := ScheduleRunBudget(source.LeaseForQuestions(tc.n)); got != QuizAwareRunBudget(tc.n) {
			t.Fatalf("ScheduleRunBudget(LeaseForQuestions(%d))=%s, want %s", tc.n, got, QuizAwareRunBudget(tc.n))
		}
	}
	// 配置租约只影响无题库行（n<=0 回落 EffectiveLease），题库行恒走公式。
	configured := &BusinessSchedulerSource{Lease: 2 * time.Second}
	if got := configured.LeaseForQuestions(0); got != 2*time.Second {
		t.Fatalf("LeaseForQuestions(0) with configured lease=%s, want 2s", got)
	}
	if got := configured.LeaseForQuestions(1); got != QuizAwareRunBudget(1)+BusinessLeaseExecutionMargin {
		t.Fatalf("LeaseForQuestions(1) with configured lease=%s, want formula value", got)
	}
}
