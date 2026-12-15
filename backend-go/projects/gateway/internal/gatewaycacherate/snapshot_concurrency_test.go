package gatewaycacherate

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayhotquality"
)

func TestSnapshotIsolatedWarmupSingleflight(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	s, err := NewSnapshotSource(&sql.DB{}, func(ctx context.Context) (string, error) {
		calls.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return "", errors.New("fixture failure")
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Warmup(context.Background()) }()
	<-entered
	secondDone := make(chan struct{})
	go func() { defer close(secondDone); s.Warmup(context.Background()) }()
	s.mu.Lock()
	s.lastAttemptAt = time.Now().Add(-CacheRateSnapshotTTL)
	s.mu.Unlock()
	var readers sync.WaitGroup
	for i := 0; i < 100; i++ {
		readers.Add(1)
		go func() { defer readers.Done(); s.Snapshot() }()
	}
	readers.Wait()
	select {
	case <-entered:
		t.Error("warmup 与后台刷新并发执行")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-done
	<-secondDone
	if calls.Load() != 1 {
		t.Errorf("calls = %d", calls.Load())
	}
	// 模拟调用方在读取到过期时间后被延迟，刷新完成后才进入调度。
	s.mu.Lock()
	s.lastAttemptAt = time.Now()
	s.mu.Unlock()
	s.scheduleRefresh()
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != 1 {
		t.Errorf("锁内未复检期限，calls = %d", calls.Load())
	}
}

func TestSnapshotIsolatedRefreshDeadlineAndCancellation(t *testing.T) {
	deadlines := make(chan time.Duration, 2)
	s, err := NewSnapshotSource(&sql.DB{}, func(ctx context.Context) (string, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			deadlines <- -1
		} else {
			deadlines <- time.Until(deadline)
		}
		return "", errors.New("fixture failure")
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Warmup(context.Background())
	if d := <-deadlines; d <= 0 || d > 10*time.Second {
		t.Errorf("warmup deadline = %v", d)
	}
	s.mu.Lock()
	s.lastAttemptAt = time.Time{}
	s.mu.Unlock()
	s.Snapshot()
	select {
	case d := <-deadlines:
		if d <= 0 || d > 10*time.Second {
			t.Errorf("background deadline = %v", d)
		}
	case <-time.After(time.Second):
		t.Fatal("后台刷新未开始")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	observed := make(chan error, 1)
	s2, err := NewSnapshotSource(&sql.DB{}, func(ctx context.Context) (string, error) { observed <- ctx.Err(); return "", ctx.Err() }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s2.Warmup(ctx)
	if got := <-observed; !errors.Is(got, context.Canceled) {
		t.Errorf("cancel = %v", got)
	}
}

func TestSnapshotIsolatedSlowWarningDoesNotBlockReads(t *testing.T) {
	warning := make(chan struct{})
	release := make(chan struct{})
	s, err := NewSnapshotSource(&sql.DB{}, func(context.Context) (string, error) { return "", errors.New("fixture failure") }, nil, func(string) { close(warning); <-release })
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Warmup(context.Background()) }()
	<-warning
	read := make(chan struct{})
	go func() { s.Snapshot(); close(read) }()
	select {
	case <-read:
	case <-time.After(100 * time.Millisecond):
		t.Error("慢告警阻塞快照读取")
	}
	close(release)
	<-done
}

func TestSnapshotIsolatedTimeoutKeepsPreviousSnapshot(t *testing.T) {
	observed := make(chan error, 1)
	s, err := NewSnapshotSource(&sql.DB{}, func(ctx context.Context) (string, error) {
		<-ctx.Done()
		observed <- ctx.Err()
		return "", ctx.Err()
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.rates = map[string]gatewayhotquality.CacheRateWindow{"account": {InputTokens: 42}}
	s.loadedAt = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	s.Warmup(ctx)
	if got := <-observed; !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("timeout = %v", got)
	}
	rates, stale := s.Snapshot()
	if stale || rates["account"].InputTokens != 42 {
		t.Errorf("旧快照丢失: %v stale=%v", rates, stale)
	}
}

func TestSnapshotIsolatedLateWarmupSkipsRecentAttempt(t *testing.T) {
	var calls atomic.Int32
	s, err := NewSnapshotSource(&sql.DB{}, func(context.Context) (string, error) {
		calls.Add(1)
		return "", errors.New("fixture failure")
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Snapshot()
	deadline := time.Now().Add(time.Second)
	for s.refreshScheduled.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.refreshScheduled.Load() {
		t.Fatal("后台刷新未结束")
	}
	s.Warmup(context.Background())
	if got := calls.Load(); got != 1 {
		t.Errorf("迟到预热重复刷新：%d", got)
	}
}

func TestSnapshotIsolatedSlowWarningAllowsNextRefresh(t *testing.T) {
	entered := make(chan struct{}, 2)
	warning := make(chan struct{})
	release := make(chan struct{})
	var warnCalls atomic.Int32
	s, err := NewSnapshotSource(&sql.DB{}, func(context.Context) (string, error) {
		entered <- struct{}{}
		return "", errors.New("fixture failure")
	}, nil, func(string) { warnCalls.Add(1); close(warning); <-release })
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Warmup(context.Background()) }()
	<-entered
	<-warning
	s.mu.Lock()
	s.lastAttemptAt = time.Now().Add(-CacheRateSnapshotTTL)
	s.lastWarnAt = time.Time{}
	s.mu.Unlock()
	s.Snapshot()
	select {
	case <-entered:
	case <-time.After(100 * time.Millisecond):
		t.Error("慢告警阻止后续刷新")
	}
	// 旧告警尚未返回时，新告警不会排队等待或再次调用回调。
	s.warnf("another failure")
	s.mu.Lock()
	s.lastWarnAt = time.Now()
	s.mu.Unlock()
	close(release)
	<-done
	if got := warnCalls.Load(); got != 1 {
		t.Errorf("并发告警回调数 = %d", got)
	}
}

func TestSnapshotIsolatedWarningRateLimit(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	count := 0
	s, err := NewSnapshotSource(&sql.DB{}, func(context.Context) (string, error) { return "", nil }, func() time.Time { return now }, func(string) { count++ })
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		s.warnf("failure")
		now = now.Add(time.Second)
	}
	if count != 1 {
		t.Fatalf("同一分钟告警数 = %d", count)
	}
	now = now.Add(time.Minute)
	s.warnf("failure")
	if count != 2 {
		t.Fatalf("期限后的告警数 = %d", count)
	}
}
