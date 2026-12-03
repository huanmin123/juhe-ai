package accounttest

import (
	platformjitter "github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
)

// 被动调度抖动策略单源在 shared/platform/schedulejitter（毫秒语义 API）。
// 本文件只保留队列既有导出名，避免 sweep 调用面与确定性测试漂移。
type RandomUnit = platformjitter.RandomUnit

// PassiveScheduleJitterWindowMS 返回单个被动间隔的对称抖动窗口。
func PassiveScheduleJitterWindowMS(intervalMS int64) int64 {
	return platformjitter.WindowMS(intervalMS)
}

// PassiveScheduleOffsetMS 产生全新的有界对称偏移；0 会被改成 1ms，
// 保证被动任务永远不会精确落在配置时间戳上。
func PassiveScheduleOffsetMS(intervalMS int64, random RandomUnit) int64 {
	return platformjitter.OffsetMS(intervalMS, random)
}

// PassiveScheduleDelayMS 在保持严格正延迟的前提下叠加新偏移。
func PassiveScheduleDelayMS(intervalMS int64, random RandomUnit) int64 {
	return platformjitter.DelayMS(intervalMS, random)
}
