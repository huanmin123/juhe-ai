package cleanuprepo

import (
	"context"
	"log/slog"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/statsagg"
)

// api-key-record-cleanup.ts / account-record-cleanup.ts 的关联数据清理链移植：
// dataset targets 表、双聚合 global 游标放行门（usage_shard 逐分片游标已废，
// 清理地板游标见 recordcleanuppostgres.go 的
// postgresUsageRecordCleanupFloorCursor）、分批删除与统计扣减结算
// （CleanupAPIKeyRelatedPostgres）；旧账户任务仅移除目标标记。

const recordCleanupBatchLimit = 100

// RecordCleanupStore 承载已删除 API Key / AI 账户关联数据清理。
type RecordCleanupStore struct {
	Dataset *DB
	Stats   *DB
	// Business PG 模式下 juhe_business 句柄，供 PG 扣减链授权查找
	// （createPostgresUsageStatsAuthorizationLookup 的
	// resource_authorizations 查询）。
	Business *DB
	Now      func() time.Time
	// Timezone 提供业务统计时区（时间桶键计算）。
	Timezone func(ctx context.Context) (*time.Location, error)
	// CacheReadCostEstimator 注入 Node estimateProviderCacheReadCostUsd
	// （PG 扣减链 applyPostgresEstimatedCacheReadCost 的估算回填；
	// nil 时与 Node 估算返回 undefined 同语义：不回填）。
	CacheReadCostEstimator statsagg.CacheReadCostEstimator
}

func (s *RecordCleanupStore) nowIso() string {
	if s.Now != nil {
		return ISOOf(s.Now())
	}
	return ISOOf(time.Now())
}

// logger 返回清理链日志出口。RecordCleanupStore 当前无 Logger 注入字段
// （组合根未提供），按任务约定调用时取 slog.Default()、不缓存；后续需要
// 定向注入时再收敛到结构体字段。
func (s *RecordCleanupStore) logger() *slog.Logger {
	return slog.Default()
}

func cleanupPendingReason(hasMoreCoveredRows, hasUncoveredRows bool) string {
	if hasMoreCoveredRows {
		return "仍有已被统计安全游标覆盖的使用记录待后续批次清理，已保留待后台重试"
	}
	if hasUncoveredRows {
		return "仍有使用记录尚未被统计聚合安全游标覆盖，已保留待后台重试清理"
	}
	return "仍有使用记录尚未被统计安全游标覆盖，已保留待后台重试清理"
}
