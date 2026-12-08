package accounttest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeTestTaskRepo struct {
	mu             sync.Mutex
	maintenanceLog []ManualTestMaintenanceInput
	startResult    ManualTestMaintenanceResult
	sweepResult    ManualTestMaintenanceResult
	running        map[string]*ManualTestTaskRecord
	completed      []string
	failed         map[string]string
	resultJSON     map[string]string
	canceled       []string
	messages       map[string]string
}

func newFakeTestTaskRepo() *fakeTestTaskRepo {
	return &fakeTestTaskRepo{
		running:    map[string]*ManualTestTaskRecord{},
		failed:     map[string]string{},
		resultJSON: map[string]string{},
		messages:   map[string]string{},
	}
}

func (f *fakeTestTaskRepo) Maintenance(_ context.Context, input ManualTestMaintenanceInput) (ManualTestMaintenanceResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maintenanceLog = append(f.maintenanceLog, input)
	if input.Action == "start" {
		if input.StaleRunningMS == nil {
			return ManualTestMaintenanceResult{}, errors.New("start 必须带 staleRunningMs")
		}
		return f.startResult, nil
	}
	return f.sweepResult, nil
}

func (f *fakeTestTaskRepo) MarkRunning(_ context.Context, taskID string) (*ManualTestTaskRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	task, found := f.running[taskID]
	if !found {
		return nil, nil
	}
	delete(f.running, taskID)
	return task, nil
}

func (f *fakeTestTaskRepo) Complete(_ context.Context, taskID string, result ManualTestTaskExecutorResult, _ *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = append(f.completed, taskID)
	f.resultJSON[taskID] = result.ResultJSON
	return nil
}

func (f *fakeTestTaskRepo) Fail(_ context.Context, taskID, message, resultJSON string, _ *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed[taskID] = message
	f.resultJSON[taskID] = resultJSON
	return nil
}

func (f *fakeTestTaskRepo) Cancel(_ context.Context, taskID, message string, _ *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, taskID+":"+message)
	return nil
}

func (f *fakeTestTaskRepo) UpdateMessage(_ context.Context, taskID, message string, _ *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages[taskID] = message
	return nil
}

func testQueueConfig() ManualTestQueueConfig {
	return ManualTestQueueConfig{
		RefillMaxBatchSize:   10,
		QueuedMaxWaitMS:      600_000,
		RunningStaleMS:       300_000,
		QueuedSweepBatchSize: 50,
		SweepInterval:        50 * time.Millisecond,
		Concurrency:          2,
		NowMS:                func() int64 { return 1_000 },
	}
}

func manualTestTask(id string) *ManualTestTaskRecord {
	startedAt := "2030-01-01T00:00:00.000Z"
	return &ManualTestTaskRecord{
		ID:          id,
		AccountID:   "acc-1",
		StartedAt:   &startedAt,
		Diagnostics: "limited",
	}
}

// 正常路径：入队 → markRunning → executor → complete。
func TestManualTestQueueRunCompletesTask(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.running["task-1"] = manualTestTask("task-1")
	var executed []string
	queue, err := NewManualTestQueue(repo, func(_ context.Context, task ManualTestTaskRecord, report ProgressReporter) (ManualTestTaskExecutorResult, error) {
		executed = append(executed, task.ID)
		report("真实请求测试中：本次诊断最长等待 30s")
		return ManualTestTaskExecutorResult{Success: true}, nil
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	queue.EnqueueLocal("task-1")
	queue.drain(context.Background())
	queue.wg.Wait()
	if len(executed) != 1 || executed[0] != "task-1" {
		t.Fatalf("执行序列 = %v", executed)
	}
	if len(repo.completed) != 1 || repo.completed[0] != "task-1" {
		t.Fatalf("completed = %v", repo.completed)
	}
	if repo.messages["task-1"] != "真实请求测试中：本次诊断最长等待 30s" {
		t.Fatalf("进度消息 = %q", repo.messages["task-1"])
	}
}

// kill-restart 硬门禁：start 维护回收中断任务并入队续跑。
func TestManualTestQueueStartResumesInterruptedTasks(t *testing.T) {
	repo := newFakeTestTaskRepo()
	// 中断时任务仍处于 DB running（陈旧），start 维护回收并返回待续跑列表。
	repo.startResult = ManualTestMaintenanceResult{TaskIDs: []string{"task-stale-1", "task-stale-2"}}
	repo.running["task-stale-1"] = manualTestTask("task-stale-1")
	repo.running["task-stale-2"] = manualTestTask("task-stale-2")
	var execMu sync.Mutex
	var executed []string
	queue, err := NewManualTestQueue(repo, func(_ context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		execMu.Lock()
		executed = append(executed, task.ID)
		execMu.Unlock()
		return ManualTestTaskExecutorResult{Success: true}, nil
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := queue.Start(context.Background())
	if err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	if len(resumed) != 2 {
		t.Fatalf("应恢复 2 个中断任务: %v", resumed)
	}
	if len(repo.maintenanceLog) == 0 || repo.maintenanceLog[0].Action != "start" {
		t.Fatalf("启动应先执行 start 维护: %+v", repo.maintenanceLog)
	}
	queue.drain(context.Background())
	queue.wg.Wait()
	if len(executed) != 2 {
		t.Fatalf("重启后应续跑全部中断任务: %v", executed)
	}
	queue.Stop(context.Background())
}

// sweep：queued 等待超限自动失败收口 + refill 补充。
func TestManualTestQueueSweepExpiresQueuedAndRefills(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.sweepResult = ManualTestMaintenanceResult{
		TaskIDs:              []string{"task-new"},
		ExpiredQueuedTaskIDs: []string{"task-expired"},
	}
	repo.running["task-new"] = manualTestTask("task-new")
	queue, err := NewManualTestQueue(repo, func(_ context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Success: true}, nil
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	// task-expired 已在本地 pending 等待，sweep 应移除并中止其本地执行。
	queue.EnqueueLocal("task-expired")
	taskIDs, err := queue.runMaintenance(context.Background(), "sweep")
	if err != nil {
		t.Fatal(err)
	}
	if len(taskIDs) != 1 || taskIDs[0] != "task-new" {
		t.Fatalf("refill = %v", taskIDs)
	}
	for _, input := range repo.maintenanceLog {
		if input.Action == "sweep" && input.StaleRunningMS != nil {
			t.Fatal("sweep 不得携带 staleRunningMs")
		}
	}
	// refill 语义：sweep 返回的待运行任务重新入队后执行。
	for _, taskID := range taskIDs {
		queue.EnqueueLocal(taskID)
	}
	queue.drain(context.Background())
	queue.wg.Wait()
	if len(repo.completed) != 1 {
		t.Fatalf("新任务应被执行: %v", repo.completed)
	}
}

// 执行器失败 → fail 带错误消息。
func TestManualTestQueueExecutorFailureFailsTask(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.running["task-err"] = manualTestTask("task-err")
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{}, errors.New("upstream exploded")
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	queue.EnqueueLocal("task-err")
	queue.drain(context.Background())
	queue.wg.Wait()
	if repo.failed["task-err"] != "upstream exploded" {
		t.Fatalf("fail message = %q", repo.failed["task-err"])
	}
}

// 诊断失败带结果信封 → fail(message, resultJSON)；诊断成功 → complete 带
// 信封（result_json 写回路径）。
func TestManualTestQueueCarriesResultJSON(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.running["task-fail"] = manualTestTask("task-fail")
	repo.running["task-ok"] = manualTestTask("task-ok")
	queue, err := NewManualTestQueue(repo, func(_ context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		if task.ID == "task-ok" {
			return ManualTestTaskExecutorResult{Success: true, Message: "测试通过", ResultJSON: `{"success":true}`}, nil
		}
		return ManualTestTaskExecutorResult{Success: false, Message: "上游拒绝", ResultJSON: `{"success":false}`}, nil
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	queue.EnqueueLocal("task-fail")
	queue.EnqueueLocal("task-ok")
	queue.drain(context.Background())
	queue.wg.Wait()
	if repo.failed["task-fail"] != "上游拒绝" || repo.resultJSON["task-fail"] != `{"success":false}` {
		t.Fatalf("fail 透传 = %q / %q", repo.failed["task-fail"], repo.resultJSON["task-fail"])
	}
	if len(repo.completed) != 1 || repo.completed[0] != "task-ok" || repo.resultJSON["task-ok"] != `{"success":true}` {
		t.Fatalf("complete 透传 = %v / %q", repo.completed, repo.resultJSON["task-ok"])
	}
}

// 任务已被取消（markRunning 返回缺失）→ 静默跳过。
func TestManualTestQueueMissingTaskSkipped(t *testing.T) {
	repo := newFakeTestTaskRepo()
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		t.Fatal("缺失任务不应执行")
		return ManualTestTaskExecutorResult{}, nil
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	queue.EnqueueLocal("task-gone")
	queue.drain(context.Background())
	queue.wg.Wait()
}

// 进程内派发语义：EnqueueLocal 去重拒绝（同 key 已 pending/running）是幂等
// 成功而非失败信号（调用方不得把 running 任务置败）；Stopped 后拒绝新入队。
func TestEnqueueLocalIdempotentAndStopped(t *testing.T) {
	repo := newFakeTestTaskRepo()
	queue, err := NewManualTestQueue(repo, func(context.Context, ManualTestTaskRecord, ProgressReporter) (ManualTestTaskExecutorResult, error) {
		return ManualTestTaskExecutorResult{Success: true}, nil
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	if queue.EnqueueLocal("  ") {
		t.Fatal("空白 ID 应拒绝")
	}
	if !queue.EnqueueLocal("  task-1  ") {
		t.Fatal("trim 后应接受")
	}
	// 同 key 二次入队被去重 → false（幂等成功，不产生任何失败写入）。
	if queue.EnqueueLocal("task-1") {
		t.Fatal("重复 key 应返回 false")
	}
	if len(repo.failed) != 0 {
		t.Fatalf("去重拒绝不得触发失败写入: %v", repo.failed)
	}
	if queue.Stopped() {
		t.Fatal("运行中队列不应报告 stopped")
	}
	// 未启动 sweep 循环时 sweepDone 不会关闭，Stop 必须携带可取消 ctx
	//（与组合根带超时上限的停机约定一致）。
	stopCtx, stopCancel := context.WithCancel(context.Background())
	stopCancel()
	queue.Stop(stopCtx)
	if !queue.Stopped() {
		t.Fatal("Stop 后应报告 stopped")
	}
	if queue.EnqueueLocal("task-2") {
		t.Fatal("停止后应拒绝新入队")
	}
}

// CancelLocal：pending 直接移除；无本地执行时持久化取消。
func TestManualTestQueueCancelLocal(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.running["task-1"] = manualTestTask("task-1")
	started := make(chan struct{})
	queue, err := NewManualTestQueue(repo, func(ctx context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		close(started)
		<-ctx.Done()
		return ManualTestTaskExecutorResult{}, ctx.Err()
	}, testQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	queue.EnqueueLocal("task-1")
	queue.drain(context.Background())
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("任务未启动")
	}
	queue.CancelLocal(context.Background(), "task-1", "")
	queue.wg.Wait()
	found := false
	for _, entry := range repo.canceled {
		if entry == "task-1:已停止测试" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应持久化取消: %v", repo.canceled)
	}
}

// 并发执行：Concurrency >= 2 时，阻塞中的账户 A 不得阻塞账户 B 开始并完成测试。
func TestManualTestQueueConcurrentExecutionDoesNotBlockOtherAccounts(t *testing.T) {
	repo := newFakeTestTaskRepo()
	taskA := manualTestTask("task-a")
	taskA.AccountID = "acc-a"
	taskB := manualTestTask("task-b")
	taskB.AccountID = "acc-b"
	repo.running["task-a"] = taskA
	repo.running["task-b"] = taskB

	startedA := make(chan struct{})
	releaseA := make(chan struct{})
	finishedB := make(chan struct{})

	cfg := testQueueConfig()
	cfg.Concurrency = 2
	queue, err := NewManualTestQueue(repo, func(_ context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		if task.ID == "task-a" {
			close(startedA)
			<-releaseA
			return ManualTestTaskExecutorResult{Success: true}, nil
		}
		defer close(finishedB)
		return ManualTestTaskExecutorResult{Success: true}, nil
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 先派发并确认账户 A 进入阻塞态，再入队账户 B 验证并发不阻塞。
	queue.EnqueueLocal("task-a")
	queue.drain(context.Background())
	select {
	case <-startedA:
	case <-time.After(2 * time.Second):
		t.Fatal("task-a 未启动")
	}

	queue.EnqueueLocal("task-b")
	queue.drain(context.Background())
	select {
	case <-finishedB:
	case <-time.After(2 * time.Second):
		close(releaseA)
		t.Fatal("账户 A 阻塞了账户 B 的执行")
	}

	close(releaseA)
	queue.wg.Wait()
	repo.mu.Lock()
	completedCount := len(repo.completed)
	repo.mu.Unlock()
	if completedCount != 2 {
		t.Fatalf("两个任务均应完成: completed=%v", repo.completed)
	}
}

// 满并发防空转：槽位占满时 Run 不得重复触发 refill；槽位释放后立即排空 pending。
func TestManualTestQueueFullCapacitySkipsRefillAndDrainsPendingOnRelease(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.running["task-1"] = manualTestTask("task-1")
	repo.running["task-2"] = manualTestTask("task-2")
	repo.running["task-3"] = manualTestTask("task-3")

	started1 := make(chan struct{})
	started2 := make(chan struct{})
	release1 := make(chan struct{})
	release2 := make(chan struct{})
	started3 := make(chan struct{})
	var task3Started atomic.Bool

	cfg := testQueueConfig()
	cfg.Concurrency = 2
	cfg.SweepInterval = time.Hour
	queue, err := NewManualTestQueue(repo, func(_ context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		switch task.ID {
		case "task-1":
			close(started1)
			<-release1
		case "task-2":
			close(started2)
			<-release2
		case "task-3":
			task3Started.Store(true)
			close(started3)
		}
		return ManualTestTaskExecutorResult{Success: true}, nil
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}

	queue.EnqueueLocal("task-1")
	queue.EnqueueLocal("task-2")

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	runDone := make(chan error, 1)
	go func() { runDone <- queue.Run(runCtx) }()

	for _, ch := range []chan struct{}{started1, started2} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			close(release1)
			close(release2)
			t.Fatal("初始满并发任务未启动")
		}
	}

	// 满槽时再入队 task-3 并多次唤醒 Run，均不得触发 DB refill。
	queue.EnqueueLocal("task-3")
	for i := 0; i < 5; i++ {
		queue.kick()
		time.Sleep(10 * time.Millisecond)
	}
	repo.mu.Lock()
	sweepCountWhileFull := len(repo.maintenanceLog)
	repo.mu.Unlock()
	if sweepCountWhileFull != 0 {
		close(release1)
		close(release2)
		t.Fatalf("满并发期间不得触发 refill 空转: maintenanceLog=%+v", repo.maintenanceLog)
	}
	if task3Started.Load() {
		close(release1)
		close(release2)
		t.Fatal("满并发期间 task-3 不得提前执行")
	}

	// 释放 task-1 后，task-3 必须立即被排空执行。
	close(release1)
	select {
	case <-started3:
	case <-time.After(2 * time.Second):
		close(release2)
		t.Fatal("槽位释放后未立即排空 pending task-3")
	}

	close(release2)
	deadline := time.After(2 * time.Second)
	for {
		repo.mu.Lock()
		doneCount := len(repo.completed)
		repo.mu.Unlock()
		if doneCount == 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("3 个任务未全部完成: completed=%v", repo.completed)
		case <-time.After(5 * time.Millisecond):
		}
	}

	queue.Stop(context.Background())
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Stop 后 Run 应返回 nil: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run 未退出")
	}
}

// Stop 会取消所有在跑 worker 并等待其完成取消落库后才返回。
func TestManualTestQueueStopCancelsAndWaitsRunningWorkers(t *testing.T) {
	repo := newFakeTestTaskRepo()
	repo.running["task-stop-1"] = manualTestTask("task-stop-1")
	repo.running["task-stop-2"] = manualTestTask("task-stop-2")

	started := make(chan string, 2)
	var exited atomic.Int32
	cfg := testQueueConfig()
	cfg.Concurrency = 2
	queue, err := NewManualTestQueue(repo, func(ctx context.Context, task ManualTestTaskRecord, _ ProgressReporter) (ManualTestTaskExecutorResult, error) {
		started <- task.ID
		<-ctx.Done()
		time.Sleep(30 * time.Millisecond)
		exited.Add(1)
		return ManualTestTaskExecutorResult{}, ctx.Err()
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	queue.EnqueueLocal("task-stop-1")
	queue.EnqueueLocal("task-stop-2")
	queue.drain(context.Background())

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("worker 未启动")
		}
	}

	queue.Stop(context.Background())
	if got := exited.Load(); got != 2 {
		t.Fatalf("Stop 返回前必须等待所有在跑 worker 退出: exited=%d", got)
	}
	repo.mu.Lock()
	canceled := append([]string(nil), repo.canceled...)
	repo.mu.Unlock()
	if len(canceled) != 2 {
		t.Fatalf("Stop 取消的两个任务必须都完成取消写回: %v", canceled)
	}
}

func TestDiagnosticProgressMessages(t *testing.T) {
	cases := []struct {
		timeoutMS int64
		mode      string
		want      string
	}{
		{30_000, "", "真实请求测试中：本次诊断最长等待 30s"},
		{1_500, "", "真实请求测试中：本次诊断最长等待 2s"},
		{500, "images_json", "图像生成测试中：本次诊断最长等待 1s"},
	}
	for _, tc := range cases {
		if got := DiagnosticAttemptProgressMessage(tc.timeoutMS, tc.mode); got != tc.want {
			t.Fatalf("got %q want %q", got, tc.want)
		}
	}
}

func TestNormalizeTaskID(t *testing.T) {
	if id, ok := NormalizeTaskID("  a b  "); !ok || id != "a b" {
		t.Fatalf("got %q %v", id, ok)
	}
	if _, ok := NormalizeTaskID("   "); ok {
		t.Fatal("空白应无效")
	}
}
