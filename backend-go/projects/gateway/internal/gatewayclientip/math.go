package gatewayclientip

// Small integer helpers shared by the concurrency stores and policy caches.
// D-142（设计 §6）：minInt 随命中缓冲 flush / recordHitsPostgres 写面退役删除。

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
