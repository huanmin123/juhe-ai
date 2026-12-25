package usagestream

// 消费组件公共辅助：Lua 求值与返回解析、原子计数、采样日志（沿用现行
// usage_record_queue_flush 风格：前 10 条逐条、此后每 100 条采样一条）、
// watermark payload 最小解析。
import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
)

// eventSampler 是事件级采样计数（前 10 条逐条、此后每 100 条一条；与生产端
// drop 采样同风格）。计数精度交给 Stats 快照，日志采样只控噪。
type eventSampler struct {
	mu     sync.Mutex
	counts map[string]int64
}

func (s *eventSampler) next(event string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = map[string]int64{}
	}
	s.counts[event]++
	return s.counts[event]
}

// evalScript 求值消费脚本：KEYS = [Stream, first-seen]（两键同 hash tag 同
// slot），ARGV = 参数 + 消息 ID 列表。
func (c *Consumer) evalScript(ctx context.Context, script string, argv []any, ids []string) (any, error) {
	args := make([]any, 0, len(argv)+len(ids))
	args = append(args, argv...)
	args = append(args, idsAny(ids)...)
	return c.config.Client.Eval(ctx, script, []string{c.config.Keys.Stream, c.config.Keys.FirstSeen}, args...).Result()
}

func idsAny(ids []string) []any {
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

// luaIntAt 取脚本返回数组第 index 位的整数（缺失/形状不符按 0）。
func luaIntAt(reply any, index int) int64 {
	items, ok := reply.([]any)
	if !ok || index < 0 || index >= len(items) {
		return 0
	}
	switch typed := items[index].(type) {
	case int64:
		return typed
	case string:
		var value int64
		if _, err := fmt.Sscanf(typed, "%d", &value); err == nil {
			return value
		}
	}
	return 0
}

// bump 原子累加计数。
func (c *Consumer) bump(field *int64, delta int) {
	if delta <= 0 {
		return
	}
	atomic.AddInt64(field, int64(delta))
}

// sampledWarn / sampledInfo 是计数采样日志（首次 10 条逐条，此后每 100 条一
// 条；与生产端 drop 采样同风格）。字段 values 直接进 slog 键值。
func (c *Consumer) sampledWarn(event, message string, values map[string]any) {
	c.sampledLog(c.logger.Warn, event, message, values)
}

func (c *Consumer) sampledInfo(event, message string, values map[string]any) {
	c.sampledLog(c.logger.Info, event, message, values)
}

// sampledError 同采样口径的 Error 日志（§8 积压告警/lag=NULL：采样控噪，
// 计数精度由 Stats 快照承接）。
func (c *Consumer) sampledError(event, message string, values map[string]any) {
	c.sampledLog(c.logger.Error, event, message, values)
}

// sampledLog 事件采样：每 event 计数 +1，前 10 条逐条、此后每 100 条一条。
func (c *Consumer) sampledLog(log func(string, ...any), event, message string, values map[string]any) {
	count := c.sampler.next(event)
	if count > 10 && count%100 != 0 {
		return
	}
	args := make([]any, 0, 2+2*len(values))
	args = append(args, "event", event, "eventCount", count)
	for key, value := range values {
		args = append(args, key, value)
	}
	log(message, args...)
}

// logFinalize 终态脚本结果采样留痕（acked/hdeleted 用于回收重放兜底的观测）。
func (c *Consumer) logFinalize(result any, ids int, reason string) {
	c.sampledInfo("usage_stream_consumer_finalized",
		"usage 流化批终态完成", map[string]any{
			"ids":      ids,
			"acked":    luaIntAt(result, 0),
			"hdeleted": luaIntAt(result, 1),
			"reason":   reason,
		})
}

// decodeWatermarkPayload 解析 watermark payload 的 createdAt 最小投影（完整
// 解码由 DecodeUsageStreamPayload 承接；水位只取 createdAt，避免为每条消息
// 复原快照）。
func decodeWatermarkPayload(raw []byte) (watermarkPayloadProbe, error) {
	var probe watermarkPayloadProbe
	if err := json.Unmarshal(raw, &probe); err != nil {
		return watermarkPayloadProbe{}, err
	}
	return probe, nil
}
