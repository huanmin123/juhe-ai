package operationlog

// T351 写租约 keeper 指标观察者与抓取面状态测试（F4，与 F3 auditlog 同构）：
// 续租传输类失败（记 Warn 的放宽窗分支）打 renew_failure、放弃所有权
// （fatal）打 lost；LeaseHeld / LastLeaseRenewSuccess 暴露抓取时读的持有态
// 与上次成功续租时刻。复用 lease_keeper_renew_grace_test.go 的
// renewGraceFakeStore（脚本化续租，不触碰真实数据库）。

import (
	"context"
	"sync"
	"testing"
	"time"
)

// leaseMetricsFake 收集 keeper 的指标打点次数（续租 goroutine 并发调用，
// 读取经 mu 保护）。
type leaseMetricsFake struct {
	mu            sync.Mutex
	renewFailures int
	lost          int
}

func (f *leaseMetricsFake) ObserveLeaseRenewFailure() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewFailures++
}

func (f *leaseMetricsFake) ObserveLeaseLost() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lost++
}

func (f *leaseMetricsFake) counts() (renewFailures int, lost int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.renewFailures, f.lost
}

// TestLeaseKeeperMetricsHeldAndRenewSuccessRefresh 覆盖持有态与续租时刻：
// 启动获取即 LeaseHeld=true 且 LastLeaseRenewSuccess 非零；续租成功刷新该
// 时刻；复活（Revive）重取后恢复持有并再次刷新。
func TestLeaseKeeperMetricsHeldAndRenewSuccessRefresh(t *testing.T) {
	store := &renewGraceFakeStore{} // 续租恒成功
	keeper := startRenewGraceKeeper(t, store)
	defer keeper.Close()

	if !keeper.LeaseHeld() {
		t.Fatal("启动获取成功后 LeaseHeld 必须为 true")
	}
	started := keeper.LastLeaseRenewSuccess()
	if started.IsZero() {
		t.Fatal("LastLeaseRenewSuccess 必须在启动获取成功时落值，不得为零值时刻")
	}
	if age := time.Since(started); age < 0 || age > 2*time.Second {
		t.Fatalf("LastLeaseRenewSuccess 必须接近启动时刻: age=%v", age)
	}

	// 等待至少一次续租 tick（TTL=3s → 周期 1s）：成功续租必须刷新时刻。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if keeper.LastLeaseRenewSuccess().After(started) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if renewed := keeper.LastLeaseRenewSuccess(); !renewed.After(started) {
		t.Fatalf("续租成功后必须刷新 LastLeaseRenewSuccess: started=%v renewed=%v", started, renewed)
	}

	// 复活回路：0 行续租立即失租 → Revive 重取成功 → 恢复持有并刷新时刻。
	store.mu.Lock()
	store.renewFunc = func(int) (bool, error) { return false, nil }
	store.mu.Unlock()
	select {
	case <-keeper.Lost():
	case <-time.After(5 * time.Second):
		t.Fatal("0 行更新后未放弃所有权")
	}
	if keeper.LeaseHeld() {
		t.Fatal("terminal 态 LeaseHeld 必须为 false")
	}
	lostAt := keeper.LastLeaseRenewSuccess()

	store.mu.Lock()
	store.renewFunc = nil // 恢复续租成功
	store.mu.Unlock()
	if err := keeper.Revive(context.Background()); err != nil {
		t.Fatalf("复活必须成功: %v", err)
	}
	if !keeper.LeaseHeld() {
		t.Fatal("复活成功后 LeaseHeld 必须恢复 true")
	}
	if refreshed := keeper.LastLeaseRenewSuccess(); !refreshed.After(lostAt) {
		t.Fatalf("复活重取成功必须刷新 LastLeaseRenewSuccess: lostAt=%v refreshed=%v", lostAt, refreshed)
	}
}

// TestLeaseKeeperMetricsRenewFailureTicksOnlyWarnBranch 覆盖续租失败打点：
// 放宽窗内的传输类失败（记 Warn 分支）每次 +1；恢复成功后 keeper 保持持有、
// lost 不计。
func TestLeaseKeeperMetricsRenewFailureTicksOnlyWarnBranch(t *testing.T) {
	store := &renewGraceFakeStore{renewFunc: func(call int) (bool, error) {
		if call == 1 {
			return false, errRenewJitter
		}
		return true, nil
	}}
	keeper := startRenewGraceKeeper(t, store)
	defer keeper.Close()
	observer := &leaseMetricsFake{}
	keeper.SetMetricsObserver(observer)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		calls := store.renewCalls
		store.mu.Unlock()
		if calls >= 3 { // 失败 1 次 + 成功 ≥2 次
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	renewFailures, lost := observer.counts()
	if renewFailures != 1 {
		t.Fatalf("放宽窗内传输类失败必须逐次打点 renew_failure: got %d, want 1", renewFailures)
	}
	if lost != 0 {
		t.Fatalf("放宽窗内不得打点 lease_lost: got %d, want 0", lost)
	}
	if !keeper.LeaseHeld() {
		t.Fatal("重试成功后 keeper 必须保持持有")
	}
}

// TestLeaseKeeperMetricsLostTicksOnFatal 覆盖放弃所有权打点：连续传输失败
// 超过放宽窗后 fatal，lost 恰好 +1（fatalOnce 保证不重复）。
func TestLeaseKeeperMetricsLostTicksOnFatal(t *testing.T) {
	store := &renewGraceFakeStore{renewFunc: func(int) (bool, error) {
		return false, errRenewJitter
	}}
	keeper := startRenewGraceKeeper(t, store)
	defer keeper.Close()
	observer := &leaseMetricsFake{}
	keeper.SetMetricsObserver(observer)

	select {
	case <-keeper.Lost():
	case <-time.After(15 * time.Second):
		t.Fatal("超过放宽窗口后未放弃所有权")
	}
	renewFailures, lost := observer.counts()
	if lost != 1 {
		t.Fatalf("fatal 必须恰好打点一次 lease_lost: got %d", lost)
	}
	if renewFailures == 0 {
		t.Fatal("超窗前的放宽窗内失败必须已逐次打点 renew_failure")
	}
	if keeper.LeaseHeld() {
		t.Fatal("terminal 态 LeaseHeld 必须为 false")
	}
}

// TestLeaseKeeperMetricsNilObserverKeepsSilent 覆盖未注入观察者的常态：
// 打点静默跳过，keeper 行为（Warn 分支、fatal）不受影响。
func TestLeaseKeeperMetricsNilObserverKeepsSilent(t *testing.T) {
	store := &renewGraceFakeStore{renewFunc: func(int) (bool, error) {
		return false, errRenewJitter
	}}
	keeper := startRenewGraceKeeper(t, store)
	defer keeper.Close()

	select {
	case <-keeper.Lost():
	case <-time.After(15 * time.Second):
		t.Fatal("未注入观察者时超窗放弃语义不得改变")
	}
	if keeper.LeaseHeld() {
		t.Fatal("terminal 态 LeaseHeld 必须为 false")
	}
}
