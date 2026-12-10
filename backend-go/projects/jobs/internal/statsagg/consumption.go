package statsagg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-platform/sqldialect"
)

// bootstrapBatchRows 是存量结算每轮最多标记的行数；单轮必须显著低于 job 20s
// 预算，剩余行由后续轮次继续（见 BootstrapUsageRecordConsumption）。
const bootstrapBatchRows = 5000

// 使用记录统计消费水位（BUG-0345 根治）：
//
// 旧口径按 `(created_at, id)` 顺序游标消费，隐含假设「游标越过一行时该行已落库」。
// 该假设不成立——`created_at` 是请求终态时刻（逻辑时间），落库是物理写入，两者
// 差值上限约等于请求墙钟预算加投递余量（生产实测最大 299,163ms），任何固定缓冲
// 窗口都可能被越过，且越过即永久漏计。
//
// 新口径消费 `usage_records` 上的水位列：NULL = 未被该统计消费过。聚合器每批读
// 「未标记的最旧行」，在同一个事务里写入统计行并标记本批，消费因此与记录晚到
// 多久无关，且重复消费幂等（统计写入本身就是 UPSERT）。
//
// 两个聚合器（usage-stats-aggregation / client-ip-stats-aggregation）消费同一张
// 源表、各自维护独立游标，所以各需要一个水位列；共用一列会让先跑的那个把行藏
// 起来，另一个永久看不到这些行。

// UsageRecordConsumptionColumn 是 usage_records 统计消费水位列。
// 取值只能是下面两个编译期常量，列名直接拼进 SQL，不接受外部输入。
type UsageRecordConsumptionColumn string

const (
	// UsageRecordConsumptionUsageStats 对应 usage-stats-aggregation。
	UsageRecordConsumptionUsageStats UsageRecordConsumptionColumn = "usage_stats_aggregated_at"
	// UsageRecordConsumptionClientIPStats 对应 client-ip-stats-aggregation。
	UsageRecordConsumptionClientIPStats UsageRecordConsumptionColumn = "client_ip_stats_aggregated_at"
)

// usageRecordsTableSQL 是消费水位读写的源表限定名（与 Dialect.UsageRecordsTable 一致；
// 此处固定为常量，避免水位列名与表名同时来自运行时输入）。
const usageRecordsTableSQL = "juhe_usage.usage_records"

func (c UsageRecordConsumptionColumn) valid() bool {
	switch c {
	case UsageRecordConsumptionUsageStats, UsageRecordConsumptionClientIPStats:
		return true
	}
	return false
}

// SQLExecutor 让标记既能在聚合事务内执行（*sql.Tx），也能在诊断路径执行（*sql.DB）。
type SQLExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// SQLRowQueryer 是单行读取的最小接口。
type SQLRowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// UsageRecordKey 是 usage_records 一行的 (created_at, id) 复合定位键。
//
// CreatedAt 必须是选行 SELECT 读到的库内原始 created_at（行结构的 RawCreatedAt），
// 不能传规范化后的值：规范化会改写毫秒精度与时区形态（如 `2026-04-18T10:15:00Z`
// → `2026-04-18T10:15:00.000Z`），与库内 text 不保证逐字节相等，用规范化值做
// 等值匹配匹配不到行、同一批会被无限重放。
type UsageRecordKey struct {
	CreatedAt string
	ID        string
}

// MarkUsageRecordsConsumed 把本批使用记录标记为已被 column 对应的统计消费。
//
// 必须与聚合写在同一个事务里：聚合失败回滚时标记一并回滚，本批会被重新选中，
// 不会出现「已标记但没进统计」的空洞。
//
// 按 `(created_at, id)` 复合等值定位行（BUG-0386）：usage_records 是
// PARTITION BY RANGE (created_at) 分区表，主键 (created_at, id)，全表没有
// id 首列索引，旧口径 `WHERE id = ANY(...)` 会跨全部 31 个分区扫描，生产把
// 单批标记拖过 20s job 预算 → 事务超时整批回滚 → 同一批行重新入选且死元组
// 逐轮累积，形成超时级联自增强。复合定位逐行走主键索引点查（dev PG 上
// EXPLAIN ANALYZE 实证 Nested Loop + PK Index Scan）。参数用两个等长数组经
// `unnest` 按下标 zip 成行对，与 keys 一一对应。
//
// 同 ID 重复的 key 只保留首个出现的 CreatedAt；CreatedAt 或 ID 为空的 key
// 直接报错——空键必然匹配不到行，静默放过会让该批无限重放，这里把静默失败
// 提前为显式失败。keys 全空时不执行任何 SQL，返回 nil。
//
// 精确命中护栏（复审 A1 收紧）：去重后 keys 非空时，UPDATE 影响行数必须等于
// keys 数，否则报错（0 行与部分命中同理）。定位键契约失效（典型如误把规范化
// created_at 当定位值）会匹配不到行却静默成功，本批下一轮原样重选、无限重放；
// 部分命中则意味着部分行漏标记、会被重复聚合。事务中途行不会消失：选行与标记
// 在同一事务内，行级清理只删双水位非空的行（cleanuprepo/
// recordcleanuppostgres.go），分区 DROP 跳过含 NULL 水位行的分区
// （cleanuprepo/dataretention.go），非并发 DETACH/DROP 需父表排它锁与本事务
// 互斥——部分命中只可能是部分定位键与库内行不匹配，必须显式失败、整批随事务
// 回滚。
func MarkUsageRecordsConsumed(ctx context.Context, exec SQLExecutor, column UsageRecordConsumptionColumn, keys []UsageRecordKey, consumedAt string) error {
	if !column.valid() {
		return fmt.Errorf("未知的使用记录统计消费列: %q", column)
	}
	unique := make([]UsageRecordKey, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if key.CreatedAt == "" || key.ID == "" {
			return fmt.Errorf("使用记录复合定位键缺失 created_at 或 id（id=%q）: 空键必然匹配不到行，会静默导致同一批无限重放", key.ID)
		}
		if _, ok := seen[key.ID]; ok {
			continue
		}
		seen[key.ID] = struct{}{}
		unique = append(unique, key)
	}
	if len(unique) == 0 {
		return nil
	}
	createdAtValues := make([]string, len(unique))
	idValues := make([]string, len(unique))
	for index, key := range unique {
		createdAtValues[index] = key.CreatedAt
		idValues[index] = key.ID
	}
	query := sqldialect.BindSQL(`UPDATE ` + usageRecordsTableSQL + ` u SET ` + string(column) +
		` = ? FROM unnest(?::text[], ?::text[]) AS k(a, b)` +
		` WHERE u.created_at = k.a AND u.id = k.b`)
	result, err := exec.ExecContext(ctx, query, consumedAt, createdAtValues, idValues)
	if err != nil {
		return fmt.Errorf("标记使用记录统计消费水位失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取使用记录统计消费水位标记影响行数失败: %w", err)
	}
	if affected != int64(len(unique)) {
		return fmt.Errorf("标记使用记录统计消费水位命中 %d/%d 行: 复合定位键与库内行不匹配，检查定位值是否为选行读到的库内原始值", affected, len(unique))
	}
	return nil
}

// OldestPendingUsageRecordCreatedAt 返回 column 对应统计仍未消费的最旧记录时间。
// 走 `(created_at, id) WHERE <column> IS NULL` 部分索引的首端，代价与积压量无关。
// ok=false 表示已无待消费记录。
func OldestPendingUsageRecordCreatedAt(ctx context.Context, q SQLRowQueryer, column UsageRecordConsumptionColumn) (string, bool, error) {
	if !column.valid() {
		return "", false, fmt.Errorf("未知的使用记录统计消费列: %q", column)
	}
	query := sqldialect.BindSQL(`SELECT MIN(created_at) FROM ` + usageRecordsTableSQL +
		` WHERE ` + string(column) + ` IS NULL`)
	var oldest sql.NullString
	if err := q.QueryRowContext(ctx, query).Scan(&oldest); err != nil {
		return "", false, fmt.Errorf("读取待统计消费的最旧使用记录失败: %w", err)
	}
	if !oldest.Valid || strings.TrimSpace(oldest.String) == "" {
		return "", false, nil
	}
	return oldest.String, true, nil
}

// BootstrapUsageRecordConsumption 在「水位列首次启用」时结算存量行，返回 true
// 表示本轮执行了结算、调用方本轮不再消费。
//
// 为什么必须有这一步：统计写入是增量累加（`request_count = 旧值 + 增量`），
// 加列后存量行全是 NULL，若直接把全表当待消费，会把已经在统计里的历史行再加
// 一遍。结算口径取「旧游标已消费到的最晚一行」——游标之前的行按旧口径已经进过
// 统计，标记为已消费；游标之后的行为待消费，正常消费。
//
// 旧游标遗漏过的晚到行（BUG-0345 的历史损失）在这里同样被结算为已消费：它们
// 没有进过统计，但已无法与「进过统计」区分，宁可保留已知的历史缺口，也不冒
// 全量重复计数的风险。历史缺口另行按 bug 档案处理。
//
// 游标不存在（全新库）时不做结算：此时统计面为空，全部记录都该被消费。
func BootstrapUsageRecordConsumption(ctx context.Context, q sqlExecutorQueryer, column UsageRecordConsumptionColumn, consumedAt, cursorCreatedAt, cursorID string) (bool, error) {
	if !column.valid() {
		return false, fmt.Errorf("未知的使用记录统计消费列: %q", column)
	}
	if strings.TrimSpace(cursorCreatedAt) == "" {
		return false, nil
	}
	// 存在任一已标记行即说明水位列已启用过，正常消费。未启用的库这里会扫到表尾，
	// 启用后第一页就能命中，作为常驻检查的代价可以忽略。
	var probe int
	err := q.QueryRowContext(ctx, sqldialect.BindSQL(`SELECT 1 FROM `+usageRecordsTableSQL+
		` WHERE `+string(column)+` IS NOT NULL LIMIT 1`)).Scan(&probe)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("探测使用记录统计消费水位失败: %w", err)
	}
	// 游标 id 缺失时按「created_at <= 游标」（含边界毫秒）结算：宁可把边界毫秒里
	// 一条未聚合的行当作已消费，也不能把它留给下一轮重复累加。
	//
	// 存量可能很大（生产 38 万行、30 天保留），整表 UPDATE 会超过 20s job 预算并
	// 在超时后整批回滚，形成每轮重复超时。这里每轮只结算 bootstrapBatchRows 行，
	// 由上层“本轮不再消费、下一轮继续”的语义分批推进；行值 IN 命中
	// (created_at,id) 主键/部分索引，避免按 id 跨分区扫描。
	bind := sqldialect.BindSQL
	var query string
	var args []any
	if strings.TrimSpace(cursorID) == "" {
		query = bind(`UPDATE ` + usageRecordsTableSQL +
			` SET ` + string(column) + ` = ?` +
			` WHERE (created_at, id) IN (` +
			`SELECT created_at, id FROM ` + usageRecordsTableSQL +
			` WHERE ` + string(column) + ` IS NULL AND created_at <= ?` +
			` ORDER BY created_at, id LIMIT ?)`)
		args = []any{consumedAt, cursorCreatedAt, bootstrapBatchRows}
	} else {
		query = bind(`UPDATE ` + usageRecordsTableSQL +
			` SET ` + string(column) + ` = ?` +
			` WHERE (created_at, id) IN (` +
			`SELECT created_at, id FROM ` + usageRecordsTableSQL +
			` WHERE ` + string(column) + ` IS NULL` +
			` AND (created_at < ? OR (created_at = ? AND id <= ?))` +
			` ORDER BY created_at, id LIMIT ?)`)
		args = []any{consumedAt, cursorCreatedAt, cursorCreatedAt, cursorID, bootstrapBatchRows}
	}
	result, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("结算存量使用记录统计消费水位失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("读取存量结算影响行数失败: %w", err)
	}
	// 0 行结算说明游标存在但表内没有可结算的存量行（例如全部晚于游标、
	// 源表已清空、或旧分区已被保留清理 DROP）。此时必须回落正常消费路径，
	// 否则下一轮仍无已标记行、再次进入自举，形成永久空转。
	if affected == 0 {
		return false, nil
	}
	return true, nil
}

// sqlExecutorQueryer 是标记/结算需要的最小读写接口（*sql.Tx / *sql.DB 均满足）。
type sqlExecutorQueryer interface {
	SQLExecutor
	SQLRowQueryer
}
