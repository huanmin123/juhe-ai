package gatewayaccounteffects

// w14g：账户副作用族覆盖率补强（错误/防御分支直驱）。
//
// 不可达语句登记（分析依据见各条；均不需要在本轮构造可达路径）：
//   - clock.go passiveScheduleDelayMs 的 result<1 分支（243-245）：delay ≥ 1
//     且 offset 被 window ≤ delay/2 约束，result 恒 ≥ 1。
//   - keymodelattempt.go/记忆存储中 CreateKeyModelOpenState 的 openErr 分支
//     （keymodelmemory.go 242/247-249/297/302-304、keymodelredis.go 171-173）：
//     前置 CapabilityHash 校验与 Normalize+Hash 复合校验同源同序，错误必在
//     前置分支先返回。
//   - keymodelmemory.go RecordFailure 的 CapabilityHash 重复校验（331-333）：
//     validateFailureIntent 已用同一输入校验过。
//   - keymodelruntime.go json.Marshal 纯结构分支（157-159/188-190/231-233）。
//
// 多 key 退役（2026-12-10）：apikeyguard/apikeyeffects/apikeytransient 家族
// 文件整体删除，对应登记条目与测试一并退役。
//   - keymodelrecovery.go Sweep 续租 ticker/超时分支（296-316）依赖 10s/30s
//     真实定时器、223-225 为负数钳制防御。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var w14gErr = errors.New("w14g injected fault")

func w14gInvalidCapability() CapabilityKey {
	bad := testCapability()
	bad.ClientModel = ""
	return bad
}

// ---------------------------------------------------------------------------
// keymodelmemory.go
// ---------------------------------------------------------------------------

func TestW14GMemoryStoreBranches(t *testing.T) {
	clock := NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	store := NewInMemoryKeyModelRuntimeStore(clock)
	ctx := context.Background()
	bad := w14gInvalidCapability()
	// Get / GetRecoveryTarget 的 hash 校验失败。
	if _, err := store.Get(ctx, bad); err == nil {
		t.Fatalf("非法 capability Get 必须失败")
	}
	if store.GetRecoveryTarget(bad) != nil {
		t.Fatalf("非法 capability GetRecoveryTarget 必须为 nil")
	}
	// RenewRecoveryLease 未知 hash。
	if store.RenewRecoveryLease(MemoryRecoveryRenewInput{CapabilityHash: "w14g-unknown", NowMs: 1000}) {
		t.Fatalf("未知 hash 续租必须失败")
	}
	// RecordFailure permit 与 capability 不匹配。
	_, err := store.RecordFailure(ctx, func() KeyModelFailureIntent {
		intent := memoryIntent(testCapability(), "w14g-permit-1", 1000)
		intent.Permit = &KeyModelForegroundPermit{CapabilityHash: "deadbeef", AttemptID: "a1"}
		return intent
	}())
	if err == nil || !strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("permit 不匹配必须失败: %v", err)
	}
	// 已有 CLOSED 状态上同修订的新失败 → 新 open 状态 generation+1。
	base := testCapability()
	seedHash, err := CapabilityHash(base)
	if err != nil {
		t.Fatal(err)
	}
	closedAt := time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC).UnixMilli()
	store.states[seedHash] = KeyModelState{
		CapabilityKey: base, CapabilityHash: seedHash, Generation: 1,
		Phase: KeyModelPhaseClosed, LastObservedAtMs: closedAt,
	}
	result, err := store.RecordFailure(ctx, memoryIntent(base, "w14g-gen-2", 2000))
	if err != nil || result.State == nil || result.State.Generation != 2 {
		t.Fatalf("CLOSED 状态上的新失败 = %+v err=%v", result, err)
	}
	// AdmitForeground 非法 capability / 空 attemptId。
	if _, err := store.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: bad}, "w14g-a"); err == nil {
		t.Fatalf("非法 capability AdmitForeground 必须失败")
	}
	if _, err := store.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: testCapability()}, "   "); err == nil {
		t.Fatalf("空 attemptId 必须失败")
	}
	// 过期 MainProbe fence 清理。
	permit := KeyModelForegroundPermit{CapabilityHash: w14gCapabilityHash(t), AttemptID: "w14g-fence"}
	if err := store.RecordMainProbeFailure(ctx, testCapability(), permit); err != nil {
		t.Fatal(err)
	}
	clock.Advance(30 * time.Minute)
	if _, err := store.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: testCapability()}, "w14g-fence-next"); err != nil {
		t.Fatal(err)
	}
	// 过期前台租约清理。
	clock.Set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if _, err := store.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: testCapability()}, "w14g-lease-1"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Hour)
	if _, err := store.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: testCapability()}, "w14g-lease-2"); err != nil {
		t.Fatal(err)
	}
	// ReleaseForeground：无活跃表 / 未知 attempt。
	fresh := NewInMemoryKeyModelRuntimeStore(clock)
	validHash := w14gCapabilityHash(t)
	ok, err := fresh.ReleaseForeground(ctx, KeyModelForegroundPermit{CapabilityHash: validHash, AttemptID: "w14g-x"})
	if err != nil || ok {
		t.Fatalf("空活跃表释放 = %v err=%v", ok, err)
	}
	if _, err := fresh.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: testCapability()}, "w14g-held"); err != nil {
		t.Fatal(err)
	}
	ok, err = fresh.ReleaseForeground(ctx, KeyModelForegroundPermit{CapabilityHash: validHash, AttemptID: "w14g-other"})
	if err != nil || ok {
		t.Fatalf("未知 attempt 释放 = %v err=%v", ok, err)
	}
	// RenewForeground：无活跃表 / 未知 attempt。
	if renewed, err := fresh.RenewForeground(ctx, KeyModelForegroundPermit{CapabilityHash: validHash, AttemptID: "w14g-none"}); renewed != nil || err != nil {
		t.Fatalf("空活跃表续租 = %+v err=%v", renewed, err)
	}
	if _, err := fresh.AdmitForeground(ctx, GatewayKeyModelCapability{Capability: testCapability()}, "w14g-held2"); err != nil {
		t.Fatal(err)
	}
	if renewed, err := fresh.RenewForeground(ctx, KeyModelForegroundPermit{CapabilityHash: validHash, AttemptID: "w14g-missing"}); renewed != nil || err != nil {
		t.Fatalf("未知 attempt 续租 = %+v err=%v", renewed, err)
	}
	// RecordMainProbeFailure 非法 capability。
	if err := store.RecordMainProbeFailure(ctx, bad, permit); err == nil {
		t.Fatalf("非法 capability 主探针失败必须报错")
	}
	// Clear/Defer fence 非法 hash。
	if _, err := store.ClearMainProbeFence(ctx, KeyModelFenceReference{CapabilityHash: "bad", OwnerID: "o"}); err == nil {
		t.Fatalf("非法 hash 清理 fence 必须报错")
	}
	if _, err := store.DeferMainProbeFence(ctx, KeyModelFenceReference{CapabilityHash: "bad"}); err == nil {
		t.Fatalf("非法 hash 延后 fence 必须报错")
	}
	// normalizeRecoveryTarget 缺 systemAccountId。
	if _, err := normalizeRecoveryTarget(KeyModelRecoveryTarget{AccountID: "a", GroupID: "g"}); err == nil {
		t.Fatalf("缺 systemAccountId 必须失败")
	}
}

func w14gCapabilityHash(t *testing.T) string {
	t.Helper()
	hash, err := CapabilityHash(testCapability())
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// ---------------------------------------------------------------------------
// keymodelattempt.go / keymodelrecovery.go
// ---------------------------------------------------------------------------

func TestW14GBudgetAndPrepareDefaults(t *testing.T) {
	// 零值 budget 的 nil map 初始化。
	budget := &GatewayKeyModelFailureBudget{}
	if !budget.Claim("w14g-hash") {
		t.Fatalf("零值 budget 首次 Claim 必须成功")
	}
	// Prepare 的 Scheduler/Logger 缺省分支。
	store := NewInMemoryKeyModelRuntimeStore(NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	prep, err := PrepareGatewayKeyModelAttempt(context.Background(), store, PrepareGatewayKeyModelAttemptInput{
		Route:     GatewayKeyModelCapability{AccountID: "acc", Capability: testCapability()},
		RequestID: "req", AttemptID: "att", FailureBudget: budget,
		Clock: NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
	})
	if err != nil || prep.Status != AttemptPreparationAdmitted {
		t.Fatalf("prepare = %+v err=%v", prep, err)
	}
}

func TestW14GRecoveryRunnerDefaultsAndLostCtx(t *testing.T) {
	// 全缺省构造：Probe/Now 缺省分支。
	runner := NewKeyModelMemoryRecoveryRunner(KeyModelMemoryRecoveryRunnerOptions{})
	if runner.probe == nil || runner.now == nil {
		t.Fatalf("缺省 probe/now 必须被填充")
	}
	// 父 ctx 已取消时 runProbeWithLease 返回 unknown。
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	runner2 := NewKeyModelMemoryRecoveryRunner(KeyModelMemoryRecoveryRunnerOptions{
		Probe: func(input KeyModelRecoveryProbeInput) KeyModelOutcome {
			close(probeStarted)
			<-releaseProbe
			return KeyModelOutcomeCompleteSuccess
		},
		Now: func() int64 { return 1000 },
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go func() {
		<-probeStarted
		// ctx 已取消，runProbeWithLease 应在 probe 返回前以 unknown 结束。
	}()
	outcome := runner2.runProbeWithLease(ctx, KeyModelState{}, KeyModelRecoveryTarget{AccountID: "a", GroupID: "g", SystemAccountID: "s"}, "w14g-lease")
	close(releaseProbe)
	if outcome != KeyModelOutcomeUnknown {
		t.Fatalf("取消后的 outcome = %s", outcome)
	}
}

// ---------------------------------------------------------------------------
// keymodelredis.go：EvalRunner 注入损坏返回值
// ---------------------------------------------------------------------------

func w14gRedisStoreWithRunner(t *testing.T, runner func(script string, keys []string, args []string) (any, error)) *RedisKeyModelRuntimeStore {
	t.Helper()
	store, err := NewRedisKeyModelRuntimeStore(KeyModelRedisStoreOptions{
		RedisURL: "redis://127.0.0.1:1/0", Namespace: "w14g-ns", EvalRunner: runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestW14GRedisStoreEvalCorruptionBranches(t *testing.T) {
	ctx := context.Background()
	fence := KeyModelFenceReference{CapabilityHash: w14gCapabilityHash(t), OwnerID: "owner", DispatchRevision: 1}
	steps := []struct {
		name   string
		runner func(script string, keys []string, args []string) (any, error)
		act    func(store *RedisKeyModelRuntimeStore) error
	}{
		{"clear eval 失败", func(string, []string, []string) (any, error) { return nil, w14gErr }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ClearMainProbeFence(ctx, fence)
			return err
		}},
		{"clear 非数组", func(string, []string, []string) (any, error) { return "nope", nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ClearMainProbeFence(ctx, fence)
			return err
		}},
		{"clear 非法整数", func(string, []string, []string) (any, error) { return []any{"x"}, nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ClearMainProbeFence(ctx, fence)
			return err
		}},
		{"defer eval 失败", func(string, []string, []string) (any, error) { return nil, w14gErr }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.DeferMainProbeFence(ctx, fence)
			return err
		}},
		{"defer 非数组", func(string, []string, []string) (any, error) { return 7, nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.DeferMainProbeFence(ctx, fence)
			return err
		}},
		{"defer 非法整数", func(string, []string, []string) (any, error) { return []any{nil}, nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.DeferMainProbeFence(ctx, fence)
			return err
		}},
		{"j1 eval 失败", func(string, []string, []string) (any, error) { return nil, w14gErr }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ClaimJ1Confirmation(ctx, "src", 1)
			return err
		}},
		{"j1 非数组", func(string, []string, []string) (any, error) { return map[string]any{}, nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ClaimJ1Confirmation(ctx, "src", 1)
			return err
		}},
		{"j1 非字符串", func(string, []string, []string) (any, error) { return []any{123}, nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ClaimJ1Confirmation(ctx, "src", 1)
			return err
		}},
		{"release 非数组", func(string, []string, []string) (any, error) { return "bad", nil }, func(store *RedisKeyModelRuntimeStore) error {
			_, err := store.ReleaseForeground(ctx, KeyModelForegroundPermit{CapabilityHash: w14gCapabilityHash(t), AttemptID: "a"})
			return err
		}},
	}
	for _, step := range steps {
		store := w14gRedisStoreWithRunner(t, step.runner)
		if err := step.act(store); err == nil {
			t.Fatalf("%s 必须失败", step.name)
		}
	}
}

// ---------------------------------------------------------------------------
// apikeyguard.go
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// sideeffects.go / policyavoidance.go / sideeffectqueue.go
// ---------------------------------------------------------------------------

func TestW14GPolicyAvoidanceBranches(t *testing.T) {
	ctx := context.Background()
	store := newFakePolicyAvoidanceStore()
	service := NewConfiguredPolicyAvoidanceService(store, nil, nil, NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
	// authorized 访问缺 binding → runtime key 构造失败。
	if err := service.SuppressGatewayAccountLocallyForSeconds(ctx, SuppressibleGatewayAccount{ID: "w14g-a", AccountAccessType: "account_authorized"}, nil, "w14g"); err == nil {
		t.Fatalf("缺 binding 的授权账号必须失败")
	}
	// 列表读取失败。
	store.getErr = w14gErr
	if _, err := service.LoadConfiguredPolicyAvoidanceStates(ctx, []string{"w14g-key"}); !errors.Is(err, w14gErr) {
		t.Fatalf("读取失败必须透传: %v", err)
	}
	store.getErr = nil
	// 缺失键回读有效 JSON → 解码成功分支。
	store.values["w14g-key"] = []byte(`{"runtimeKey":"w14g-key","accountId":"a","reason":"r","startedAtMs":1,"untilMs":2}`)
	if _, err := service.LoadConfiguredPolicyAvoidanceStates(ctx, []string{"w14g-key"}); err != nil {
		t.Fatalf("有效 JSON 回读失败: %v", err)
	}
	// 缓存容量淘汰。
	for index := 0; index <= configuredPolicyAvoidanceCacheMaxEntries+1; index++ {
		service.rememberConfiguredPolicyAvoidanceState("w14g-key-"+string(rune('a'+index%26))+string(rune(index)), nil, 1000)
	}
	service.mu.Lock()
	oversized := len(service.cache) > configuredPolicyAvoidanceCacheMaxEntries
	service.mu.Unlock()
	if oversized {
		t.Fatalf("缓存容量未被淘汰")
	}
}
