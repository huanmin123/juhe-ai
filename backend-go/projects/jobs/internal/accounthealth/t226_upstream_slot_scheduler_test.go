package accounthealth

// t226_upstream_slot_scheduler_test.go（T226，2026-11-22 同上游限流批遗留）：
// scheduler 侧同上游桶的直接断言——
//  1. acquireUpstreamSlot 语义：容量 1 的桶在途时同源获取被阻塞、释放后立即
//     可得；ctx 取消臂返回 ok=false 且不占名额（不泄漏）；nil limiter 放行。
//  2. IO worker 闭包：桶释放在探针侧调用（prepareScheduledInput）返回后立即
//     执行——新鲜度门在途中名额被占用、门返回（任务不 ready）后名额即刻归还。
//
// 全部本地内存构造（nil store + 桩 reader），不触网、不依赖 PG；新鲜度门返回
// freshnessDisabled 使 prepareScheduledInput 在触碰 store 之前干净返回。

import (
	"context"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/huanminabc/juhe-ai/backend-go-platform/upstreamlimit"
)

func TestT226AcquireUpstreamSlotReleaseAndCancelSemantics(t *testing.T) {
	const origin = "https://slot-semantics.example"
	limiter := upstreamlimit.NewLimiter(1)
	ctx := context.Background()

	// nil limiter：直接放行（测试形态），release 为 no-op。
	nilRelease, ok := acquireUpstreamSlot(ctx, nil, "https://nil-limiter.example")
	if !ok {
		t.Fatal("nil limiter 必须放行")
	}
	nilRelease()

	release, ok := acquireUpstreamSlot(ctx, limiter, origin)
	if !ok {
		t.Fatal("空桶首次获取必须成功")
	}

	// 容量 1 已占：同源第二次获取必须被阻塞。
	bucket := limiter.Bucket(upstreamlimit.Origin(origin))
	select {
	case bucket <- struct{}{}:
		t.Error("桶在途时同源获取不应成功（名额未释放）")
		<-bucket
	case <-time.After(100 * time.Millisecond):
	}

	// ctx 取消臂（阻塞在满桶时取消）：必须立即返回 ok=false，且不占用、
	// 不泄漏名额——桶内唯一名额仍由第一次获取持有。
	// 注：空桶 + 已取消 ctx 时 select 两臂同就绪随机选中获取臂（立即成功
	// 是合法结果），「取消不泄漏」契约只在阻塞分支上可观测。
	canceled, cancel := context.WithCancel(context.Background())
	waiterDone := make(chan bool, 1)
	go func() {
		discard, ok := acquireUpstreamSlot(canceled, limiter, origin)
		discard()
		waiterDone <- ok
	}()
	time.Sleep(50 * time.Millisecond) // 让等待者进入阻塞分支
	cancel()
	select {
	case ok := <-waiterDone:
		if ok {
			t.Error("满桶阻塞中取消必须返回 ok=false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后等待者未收敛")
	}
	// 等待者退出不改变占用状态：桶仍被第一次获取持有。
	select {
	case bucket <- struct{}{}:
		t.Error("取消臂泄漏了名额：等待者退出后桶不应有富余容量")
		<-bucket
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case bucket <- struct{}{}:
		<-bucket
	default:
		t.Fatal("release 后名额未归还")
	}
}

// t226SlotProbeReader 是 runCycle 的桩输入源：返回一个可调度输入，并在新鲜
// 度门处挂住，让测试在「探针侧调用在途」窗口内断言桶占用状态。
type t226SlotProbeReader struct {
	input    exactkeyprobe.Input
	inFlight chan struct{} // 进入 LoadAccountConfigRevision 时关闭
	gate     chan struct{} // 测试关闭后新鲜度门才返回
}

func (r *t226SlotProbeReader) LoadDueWithFailures(context.Context, int) (DirectInputLoadResult, error) {
	return DirectInputLoadResult{Inputs: []exactkeyprobe.Input{r.input}}, nil
}

func (r *t226SlotProbeReader) LoadDue(context.Context, int) ([]exactkeyprobe.Input, error) {
	return []exactkeyprobe.Input{r.input}, nil
}

func (r *t226SlotProbeReader) LoadAccount(context.Context, string) ([]exactkeyprobe.Input, error) {
	return nil, nil
}

func (r *t226SlotProbeReader) SetSuppressionProvider(func(context.Context, time.Time) ([]DirectInputSuppression, error)) {
}

func (r *t226SlotProbeReader) LoadAccountConfigRevision(context.Context, string) (accountFreshnessFacts, bool, error) {
	close(r.inFlight)
	<-r.gate
	// BackgroundProbeEnabled=false → freshnessDisabled → prepareScheduledInput
	// 不触碰 store、任务不 ready 干净返回（这正是「探针调用返回后释放」的
	// 观测点：任务未产生任何 DB 写也必须归还名额）。
	return accountFreshnessFacts{ConfigRevision: r.input.ConfigRevision, BackgroundProbeEnabled: false}, true, nil
}

func TestT226SchedulerIOWorkerReleasesSlotAfterPrepareReturns(t *testing.T) {
	const baseURL = "https://io-worker-slot.example/v1"
	now := time.Now().UTC()
	input := exactkeyprobe.Input{
		AccountID:        "t226-slot-account",
		InputVersion:     1,
		ConfigRevision:   1,
		DispatchRevision: 1,
		Provider:         "gpt",
		Type:             "api_key",
		EndpointMode:     "chat_json",
		HealthModel:      "gpt-test",
		BaseURL:          baseURL,
		IssuedAt:         now.Add(-time.Minute),
		ExpiresAt:        now.Add(time.Hour),
		TLSPolicyVersion: "t226",
		Eligibility: exactkeyprobe.Eligibility{
			AccountStatus:         "active",
			Schedulable:           true,
			BoundGroup:            true,
			AuthorizationEligible: true,
		},
		Schedule: exactkeyprobe.Schedule{
			HealthIntervalMS: 60_000, HealthJitterMS: 0, FailureThreshold: 3,
			FailureRetryMS: 300_000, CooldownNeutralBaseMS: 30_000, CooldownNeutralMaxMS: 900_000,
			CooldownFailureBackoffMS: 3_000, MaxPauseMinutes: 60, MaxRecoveryHours: 24,
		},
	}

	limiter := upstreamlimit.NewLimiter(1)
	reader := &t226SlotProbeReader{
		input:    input,
		inFlight: make(chan struct{}),
		gate:     make(chan struct{}),
	}
	fixedNow := func() time.Time { return now }
	runner := NewRunnerWithDirectInputReader(Config{
		Now:             fixedNow,
		MaxConcurrency:  1,
		IOConcurrency:   1,
		DBConcurrency:   1,
		UpstreamLimiter: limiter,
	}, nil, nil, reader)

	cycleDone := make(chan error, 1)
	go func() { cycleDone <- runner.runCycle(context.Background(), OwnerLease{}) }()

	select {
	case <-reader.inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("IO worker 未在预期时间内进入新鲜度门")
	}

	// 探针侧调用在途：worker 必须持有同上游桶的唯一名额。
	bucket := limiter.Bucket(upstreamlimit.Origin(baseURL))
	select {
	case bucket <- struct{}{}:
		t.Error("prepareScheduledInput 在途期间同上游名额应被 worker 占用")
		<-bucket
	case <-time.After(200 * time.Millisecond):
	}

	// 放行新鲜度门：prepareScheduledInput 返回（任务不 ready）后闭包 defer
	// 立即释放名额——没有任何 DB 写、任务未产出也必须归还。
	close(reader.gate)
	select {
	case err := <-cycleDone:
		if err != nil {
			t.Fatalf("runCycle 不应报错: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runCycle 未在预期时间内收敛")
	}
	select {
	case bucket <- struct{}{}:
		<-bucket
	default:
		t.Fatal("prepareScheduledInput 返回后名额未归还（闭包 defer 未执行）")
	}
}
