package schedulejitter

import "math"

// 毫秒语义的被动调度抖动策略（原 jobs/internal/opsjobs 与
// shared/platform/accounttest 两份逐字副本的单源）。策略逐字段对齐 Node
// shared/passive-schedule-jitter.ts；被动轮询与周期扫描使用对称抖动，避免
// 同相位集群收敛，租约续期、请求超时、心跳等精确 deadline 语义不使用。
const (
	jitterSubMinuteWindowMS = 30_000
	jitterMinuteWindowMS    = 30_000
	jitterHourWindowMS      = 30 * 60_000
	jitterDayWindowMS       = 60 * 60_000
	jitterWeekWindowMS      = 8 * 60 * 60_000
)

// RandomUnit 是被动抖动的随机源抽象，返回 [0,1] 均匀样本；nil = 确定性 0。
type RandomUnit func() float64

// WindowMS 返回单个被动间隔的对称抖动窗口（毫秒）。
func WindowMS(intervalMS int64) int64 {
	interval := normalizedIntervalMS(intervalMS)
	var windowMS int64
	switch {
	case interval < 60_000:
		// 短间隔不允许变负或背靠背执行。
		windowMS = min64(jitterSubMinuteWindowMS, interval/2)
	case interval < 60*60_000:
		windowMS = jitterMinuteWindowMS
	case interval < 24*60*60_000:
		windowMS = jitterHourWindowMS
	case interval < 7*24*60*60_000:
		windowMS = jitterDayWindowMS
	default:
		windowMS = jitterWeekWindowMS
	}
	return min64(windowMS, max64(0, interval/2))
}

// OffsetMS 产生全新的有界对称偏移；0 会被改成 1ms，保证被动任务永远不会
// 精确落在配置时间戳上。
func OffsetMS(intervalMS int64, random RandomUnit) int64 {
	return OffsetWithinWindowMS(WindowMS(intervalMS), random)
}

// OffsetWithinWindowMS 在给定窗口内产生有界对称偏移（供已持有窗口的调用方
// 复用；0 同样规范化为 1ms）。
func OffsetWithinWindowMS(windowMS int64, random RandomUnit) int64 {
	return offsetWithinWindowMS(windowMS, random)
}

// RawOffsetWithinWindowMS 返回不把 0 归一为 1 的有界对称偏移，供需要保留
// 精确零偏移的调用方使用。当前唯一调用方是 jobsched 首轮延迟：Go 侧有意保留
// 允许落在配置时间点的既有语义，与 Node 的 0→1ms 归一不同。
func RawOffsetWithinWindowMS(windowMS int64, random RandomUnit) int64 {
	return rawOffsetWithinWindowMS(windowMS, random)
}

// DelayMS 在保持严格正延迟的前提下叠加新偏移。
func DelayMS(intervalMS int64, random RandomUnit) int64 {
	return max64(1, normalizedIntervalMS(intervalMS)+OffsetMS(intervalMS, random))
}

func offsetWithinWindowMS(windowMS int64, random RandomUnit) int64 {
	if windowMS <= 0 {
		return 0
	}
	offset := rawOffsetWithinWindowMS(windowMS, random)
	if offset == 0 {
		return 1
	}
	return offset
}

func rawOffsetWithinWindowMS(windowMS int64, random RandomUnit) int64 {
	if windowMS <= 0 {
		return 0
	}
	var unit float64
	if random != nil {
		unit = random()
		if math.IsNaN(unit) || math.IsInf(unit, 0) {
			unit = 0
		}
		unit = math.Min(1, math.Max(0, unit))
	}
	return min64(windowMS, int64(math.Floor(unit*float64(windowMS*2+1)))-windowMS)
}

func normalizedIntervalMS(intervalMS int64) int64 {
	if intervalMS < 1 || math.IsNaN(float64(intervalMS)) || math.IsInf(float64(intervalMS), 0) {
		return 1
	}
	return intervalMS
}

func min64(left, right int64) int64 {
	if left < right {
		return left
	}
	return right
}

func max64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
