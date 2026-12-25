package gatewayusage

// 收尾队列管线（FinalizationDispatch / GatewayUsageFinalizationQueue /
// taskUnit）随 D-142 统计链路 Redis 流化退役（设计
// docs/functions/网关统计链路Redis流化设计.md §4 直投定案，2026-12-26）：
// 失败路径经 UsageRecorder 直投（生产 directUsageRecorder → XADD），进程内
// 无队列、无字节预算、无 drop-on-full。
//
// 本文件仅保留 MemoryUsageRecorder 测试替身（原 finalization.go 迁出）：
// 仅供测试包构造 Service 的捕获替身，生产装配面不存在（§12#1 断言）。
import (
	"context"
	"errors"
	"sync"
)

// MemoryUsageRecorder is the in-memory UsageRecorder test double: it applies
// normalizeUsageRecordInput exactly like Node's enqueueUsageRecord first
// step and retains the normalized records. 生产队列管线退役后仅测试消费
// （测试捕获归一化产物；生产直投见 gateway cmd directUsageRecorder）。
type MemoryUsageRecorder struct {
	mu        sync.Mutex
	clock     Clock
	idFactory UsageRecordIDFactory
	records   []UsageRecordInput
	// Failures forces EnqueueUsageRecord to fail (port-failure tests).
	Failures int
	// Delivered counts successful enqueues.
	Delivered int
	// NormalizeErrors surfaces normalization failures to tests.
	NormalizeErrors []error
}

// NewMemoryUsageRecorder builds the recorder. clock/idFactory nil default to
// the system clock / no id factory.
func NewMemoryUsageRecorder(clock Clock, idFactory UsageRecordIDFactory) *MemoryUsageRecorder {
	if clock == nil {
		clock = SystemClock{}
	}
	return &MemoryUsageRecorder{clock: clock, idFactory: idFactory}
}

// EnqueueUsageRecord implements the UsageRecorder port. It never blocks the
// caller on write errors beyond returning the error (the dispatch pipeline
// swallows and logs it, mirroring Node trackGatewayUsageFinalization).
// Failures counts the next injected port failures (decremented per call) so
// tests can exercise "投递失败不阻塞主流程".
func (m *MemoryUsageRecorder) EnqueueUsageRecord(ctx context.Context, input UsageRecordInput) error {
	m.mu.Lock()
	failures := m.Failures
	if failures > 0 {
		m.Failures = failures - 1
		m.mu.Unlock()
		return errors.New("usage record delivery unavailable (mock)")
	}
	m.mu.Unlock()
	normalized, err := NormalizeUsageRecordInput(input, m.clock, m.idFactory)
	if err != nil {
		m.mu.Lock()
		m.NormalizeErrors = append(m.NormalizeErrors, err)
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	m.records = append(m.records, normalized)
	m.Delivered++
	m.mu.Unlock()
	return nil
}

// Records returns a copy of the retained normalized records.
func (m *MemoryUsageRecorder) Records() []UsageRecordInput {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]UsageRecordInput, len(m.records))
	copy(out, m.records)
	return out
}

// LastRecord returns the most recent record.
func (m *MemoryUsageRecorder) LastRecord() (UsageRecordInput, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.records) == 0 {
		return UsageRecordInput{}, false
	}
	return m.records[len(m.records)-1], true
}

// SetFailures arms the injected port failure (negative disables).
func (m *MemoryUsageRecorder) SetFailures(count int) {
	m.mu.Lock()
	m.Failures = count
	m.mu.Unlock()
}
