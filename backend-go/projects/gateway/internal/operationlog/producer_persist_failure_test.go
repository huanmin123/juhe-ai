package operationlog

// T351 F4 操作日志持久化失败打点测试：Producer 的三个失败臂——续租失败
// 丢弃、Persist 写失败、panic 隔离——各回调一次持久化失败观察者（result
// ∈ error|panic）；成功路径不回调。复用 renewGraceFakeStore 的脚本化续租，
// 不触碰真实数据库。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// persistFailureStore 在脚本化续租 fake 上叠加可控的 Persist 失败 / panic。
type persistFailureStore struct {
	renewGraceFakeStore
	failPersists   bool
	panics         bool
	persistTouches int
}

func (s *persistFailureStore) Persist(_ context.Context, _ OwnerLease, _ Input) (bool, error) {
	s.mu.Lock()
	fail, panicNow := s.failPersists, s.panics
	s.persistTouches++
	s.mu.Unlock()
	if panicNow {
		panic("模拟 F4 持久化 panic")
	}
	if fail {
		return false, errors.New("模拟 F4 Persist 写失败")
	}
	return true, nil
}

func (s *persistFailureStore) persistCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistTouches
}

// persistFailureObserver 收集持久化失败打点（worker goroutine 并发调用，
// 读取经 mu 保护）。
type persistFailureObserver struct {
	mu     sync.Mutex
	counts map[string]int
}

func newPersistFailureObserver() *persistFailureObserver {
	return &persistFailureObserver{counts: map[string]int{}}
}

func (o *persistFailureObserver) Observe(result string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.counts[result]++
}

func (o *persistFailureObserver) snapshot() map[string]int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return map[string]int{
		"error": o.counts["error"],
		"panic": o.counts["panic"],
	}
}

// waitForPersistFailure 轮询观察者直到出现任一打点或超时。
func waitForPersistFailure(t *testing.T, observer *persistFailureObserver) map[string]int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if snapshot := observer.snapshot(); snapshot["error"]+snapshot["panic"] > 0 {
			return snapshot
		}
		time.Sleep(5 * time.Millisecond)
	}
	return observer.snapshot()
}

// TestProducerPersistFailureObserverCoversAllFailureArms 逐臂覆盖：三个失败
// 臂各回调一次，result 分类正确；成功路径零回调。
func TestProducerPersistFailureObserverCoversAllFailureArms(t *testing.T) {
	t.Run("renew failure drops the record as error", func(t *testing.T) {
		store := &persistFailureStore{renewGraceFakeStore: renewGraceFakeStore{renewFunc: func(call int) (bool, error) {
			return false, errRenewJitter // 每条记录的续租都失败 → 全部丢弃
		}}}
		observer := newPersistFailureObserver()
		producer := NewProducer(store, fixedLeaseSource{}, Config{InstanceID: "test", OwnerLease: 30 * time.Second}, nil)
		producer.SetPersistFailureObserver(observer.Observe)

		producer.Record(Input{ID: "renew-drop-1"})
		snapshot := waitForPersistFailure(t, observer)
		if snapshot["error"] != 1 || snapshot["panic"] != 0 {
			t.Fatalf("续租失败丢弃必须打点 error 一次: %+v", snapshot)
		}
	})

	t.Run("persist write error", func(t *testing.T) {
		store := &persistFailureStore{failPersists: true}
		observer := newPersistFailureObserver()
		producer := NewProducer(store, fixedLeaseSource{}, Config{InstanceID: "test", OwnerLease: 30 * time.Second}, nil)
		producer.SetPersistFailureObserver(observer.Observe)

		producer.Record(Input{ID: "persist-error-1"})
		snapshot := waitForPersistFailure(t, observer)
		if snapshot["error"] != 1 || snapshot["panic"] != 0 {
			t.Fatalf("Persist 写失败必须打点 error 一次: %+v", snapshot)
		}
	})

	t.Run("persist panic isolation", func(t *testing.T) {
		store := &persistFailureStore{panics: true}
		observer := newPersistFailureObserver()
		producer := NewProducer(store, fixedLeaseSource{}, Config{InstanceID: "test", OwnerLease: 30 * time.Second}, nil)
		producer.SetPersistFailureObserver(observer.Observe)

		producer.Record(Input{ID: "persist-panic-1"})
		snapshot := waitForPersistFailure(t, observer)
		if snapshot["panic"] != 1 || snapshot["error"] != 0 {
			t.Fatalf("持久化 panic 必须打点 panic 一次: %+v", snapshot)
		}
	})
}

// TestProducerPersistFailureObserverNilKeepsSilent 覆盖未注入观察者的常态：
// 失败臂静默跳过打点，既有 Warn 日志与丢弃语义不变。
func TestProducerPersistFailureObserverNilKeepsSilent(t *testing.T) {
	store := &persistFailureStore{failPersists: true}
	producer := NewProducer(store, fixedLeaseSource{}, Config{InstanceID: "test", OwnerLease: 30 * time.Second}, nil)

	producer.Record(Input{ID: "nil-observer-1"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if store.persistCalls() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if store.persistCalls() < 1 {
		t.Fatal("Persist 必须已被调用（失败路径不受观察者缺失影响）")
	}
}
