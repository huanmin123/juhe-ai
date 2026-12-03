package accounttest

// 包内 int64 边界辅助（原位于 jitter.go，抖动策略迁出后保留给队列计算）。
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
