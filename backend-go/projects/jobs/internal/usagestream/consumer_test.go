package usagestream

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// captureHandler 收集 slog 输出（logBacklogThroughput 字段断言用）。
type captureHandler struct {
	mu      sync.Mutex
	entries []map[string]any
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	m := map[string]any{}
	r.Attrs(func(a slog.Attr) bool {
		m[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.entries = append(h.entries, m)
	h.mu.Unlock()
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

// 空流基线（"0-0" 或读失败空串）不得参与生产速率差分：增量复评捕获的
// 观测缺陷——首轮登记 "0-0" 基线后，首条真实消息会把窗口速率推成天文数字。
func TestLogBacklogThroughputSkipsEmptyStreamBaseline(t *testing.T) {
	handler := &captureHandler{}
	consumer, _, clock, _, _, _ := newStreamTestConsumer(t, func(cfg *ConsumerConfig, _ *streamDBState, _ *steppedClock) {
		cfg.Logger = slog.New(handler)
	})
	consumer.logBacklogThroughput() // 首轮：只登记基线，不输出
	clock.SetStep(time.Second)
	consumer.logBacklogThroughput() // 第二轮：空流 last-generated-id="0-0"
	if len(handler.entries) != 1 {
		t.Fatalf("entries=%d（首轮只登记基线不输出）", len(handler.entries))
	}
	fields := handler.entries[0]
	for _, key := range []string{"producedWindow", "producedPerSec"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("空流基线不得产出 %s: %v", key, fields)
		}
	}
	if written, ok := fields["writtenWindow"]; !ok || written.(int64) != 0 {
		t.Fatalf("落库速率不依赖 Stream ID，应正常输出 writtenWindow=0: %v", fields)
	}
}

// 真实 ID 基线下生产速率正常差分（本轮修复的对照路径）。
func TestLogBacklogThroughputRatesFromRealIDs(t *testing.T) {
	handler := &captureHandler{}
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	consumer, _, clock, client, keys, server := newStreamTestConsumer(t, func(cfg *ConsumerConfig, _ *streamDBState, _ *steppedClock) {
		cfg.Logger = slog.New(handler)
	})
	server.SetTime(base.Add(time.Second))
	if err := client.XAdd(context.Background(), &goredis.XAddArgs{
		Stream: keys.Stream,
		Values: map[string]any{"payload": "x"},
	}).Err(); err != nil {
		t.Fatal(err)
	}
	consumer.logBacklogThroughput() // 基线 = 真实消息 ID
	server.SetTime(base.Add(61 * time.Second))
	if err := client.XAdd(context.Background(), &goredis.XAddArgs{
		Stream: keys.Stream,
		Values: map[string]any{"payload": "y"},
	}).Err(); err != nil {
		t.Fatal(err)
	}
	clock.SetStep(time.Second)
	consumer.logBacklogThroughput()
	if len(handler.entries) != 1 {
		t.Fatalf("entries=%d", len(handler.entries))
	}
	fields := handler.entries[0]
	if produced, ok := fields["producedWindow"].(int64); !ok || produced != 60000 {
		t.Fatalf("producedWindow=60000(1s 粒度差分): got %v", fields["producedWindow"])
	}
	if rate, ok := fields["producedPerSec"].(float64); !ok || rate != 60000 {
		t.Fatalf("producedPerSec=60000: got %v", fields["producedPerSec"])
	}
	if _, ok := fields["writtenWindow"]; !ok {
		t.Fatalf("writtenWindow 缺失: %v", fields)
	}
}
