package usagewriter

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/healthschedule"
	"github.com/huanminabc/juhe-ai/backend-go-platform/schedulejitter"
	"github.com/huanminabc/juhe-ai/backend-go-platform/timefmt"
)

const healthIntervalCacheTTL = time.Minute

type healthIntervalCacheEntry struct {
	interval  time.Duration
	expiresAt time.Time
}

type healthIntervalCache struct {
	mu    sync.Mutex
	ttl   time.Duration
	now   func() time.Time
	entry *healthIntervalCacheEntry
}

func (c *healthIntervalCache) get() (time.Duration, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry == nil || !c.now().Before(c.entry.expiresAt) {
		return 0, false
	}
	return c.entry.interval, true
}

func (c *healthIntervalCache) put(interval time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entry = &healthIntervalCacheEntry{interval: interval, expiresAt: c.now().Add(c.ttl)}
}

func (s *PostgresShardStore) businessDB() *sql.DB {
	if s.config.BusinessDB != nil {
		return s.config.BusinessDB
	}
	return s.config.DB
}

// healthBaseInterval reads accountHealthCheckIntervalHours from system_settings.
// A missing row falls back to the 1h default; read errors and invalid values are
// reported so callers skip both health columns for the batch.
func (s *PostgresShardStore) healthBaseInterval(ctx Ctx) (time.Duration, error) {
	if interval, ok := s.healthIntervalCache.get(); ok {
		return interval, nil
	}
	var raw string
	err := s.businessDB().QueryRowContext(ctx, `SELECT value_json FROM juhe_business.system_settings WHERE system_account_id = 'sys_admin' AND key = 'accountHealthCheckIntervalHours'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		interval := healthschedule.DefaultBaseInterval
		s.healthIntervalCache.put(interval)
		return interval, nil
	}
	if err != nil {
		return 0, err
	}
	var hours int
	if err := json.Unmarshal([]byte(raw), &hours); err != nil || hours < 1 || hours > 168 {
		return 0, fmt.Errorf("accountHealthCheckIntervalHours 无效")
	}
	interval := time.Duration(hours) * time.Hour
	s.healthIntervalCache.put(interval)
	return interval, nil
}

func sortedSideEffectAccountIDs(lastUsedAt, healthSuccessAt map[string]string) []string {
	seen := make(map[string]struct{}, len(lastUsedAt)+len(healthSuccessAt))
	ids := make([]string, 0, len(lastUsedAt)+len(healthSuccessAt))
	for id := range lastUsedAt {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range healthSuccessAt {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (s *PostgresShardStore) applyAccountSideEffects(ctx Ctx, lastUsedAt, healthSuccessAt map[string]string) {
	accountIDs := sortedSideEffectAccountIDs(lastUsedAt, healthSuccessAt)
	if len(accountIDs) == 0 {
		return
	}
	interval, intervalOK := s.resolveSideEffectInterval(ctx, len(healthSuccessAt) > 0)
	db := s.businessDB()
	for _, accountID := range accountIDs {
		applyOneAccountSideEffect(ctx, db, interval, intervalOK, accountID, lastUsedAt[accountID], healthSuccessAt[accountID])
	}
}

// applyAccountSideEffectsThrottled 是 WriteBatch 副作用出口（D-142 设计 §7）：
// 未装配节流依赖时保持现行逐账户 UPDATE；装配后 30 秒窗内已写过的账户跳过
// 本次 UPDATE、待写值交节流层按字段合并延迟补写（usage_records 本体写入不受
// 影响）。
func (s *PostgresShardStore) applyAccountSideEffectsThrottled(ctx Ctx, lastUsedAt, healthSuccessAt map[string]string) {
	throttle := s.config.SideEffectThrottle
	if throttle == nil {
		s.applyAccountSideEffects(ctx, lastUsedAt, healthSuccessAt)
		return
	}
	accountIDs := sortedSideEffectAccountIDs(lastUsedAt, healthSuccessAt)
	if len(accountIDs) == 0 {
		return
	}
	interval, intervalOK := s.resolveSideEffectInterval(ctx, len(healthSuccessAt) > 0)
	db := s.businessDB()
	for _, accountID := range accountIDs {
		if throttle.ShouldApply(accountID) {
			applyOneAccountSideEffect(ctx, db, interval, intervalOK, accountID, lastUsedAt[accountID], healthSuccessAt[accountID])
			throttle.MarkApplied(accountID)
			continue
		}
		throttle.Defer(accountID, AccountSideEffect{
			LastUsedAt:      lastUsedAt[accountID],
			HealthSuccessAt: healthSuccessAt[accountID],
		})
	}
}

// resolveSideEffectInterval 读取健康检查基础间隔（仅批内存在健康成功列时）。
// settingsErr != nil（读取失败/值无效）时 intervalOK=false：该批跳过健康列、
// 仅应用 last_used_at（现行语义）。
func (s *PostgresShardStore) resolveSideEffectInterval(ctx Ctx, hasHealthSuccess bool) (interval time.Duration, intervalOK bool) {
	if !hasHealthSuccess {
		return 0, true
	}
	interval, settingsErr := s.healthBaseInterval(ctx)
	return interval, settingsErr == nil
}

// HealthBaseInterval 暴露健康检查基础间隔读取（供节流补写层注入同一实现，
// 复用 60 秒缓存与 system_settings 读取）。
func (s *PostgresShardStore) HealthBaseInterval(ctx Ctx) (time.Duration, error) {
	return s.healthBaseInterval(ctx)
}

// applyOneAccountSideEffect 执行单账户副作用 UPDATE（原
// applyAccountSideEffects 循环体提取，行为逐字保留）：有健康成功列且设置
// 读取成功时走合并 SQL（last_used_at + 健康列独立守卫），否则仅 last_used_at
// 短 UPDATE。失败不影响已提交的 usage 行，也不重试（fire-and-forget 语义）。
func applyOneAccountSideEffect(ctx Ctx, db *sql.DB, interval time.Duration, intervalOK bool, accountID, lastUsed, successText string) {
	_, _, _ = writeAccountSideEffectRow(ctx, db, interval, intervalOK, accountID, lastUsed, successText)
}

// writeAccountSideEffectRow 是单账户副作用 UPDATE 的执行体（与原循环体同一
// SQL 选择逻辑，逐字保留），返回 (影响行数, 是否健康列合并 SQL, 错误) 供
// 节流补写层做 0 行判定与重试分类（D-142 设计 §7）；现行 inline 路径忽略
// 全部返回值。无可执行列（lastUsed 不可解析且健康列缺失/不可解析）返回
// (0, false, nil)。
func writeAccountSideEffectRow(ctx Ctx, db *sql.DB, interval time.Duration, intervalOK bool, accountID, lastUsed, successText string) (int64, bool, error) {
	var lastUsedText any
	var lastUsedTime any
	updatedAt := successText
	if lastUsed != "" {
		if parsed, ok := timefmt.ParseRFC3339Instant(lastUsed); ok {
			lastUsedText = lastUsed
			lastUsedTime = parsed
			updatedAt = lastUsed
		}
	}
	if successText != "" && intervalOK {
		if successAt, ok := timefmt.ParseRFC3339Instant(successText); ok {
			result, execErr := db.ExecContext(ctx, mergedAccountHealthSuccessSQL,
				lastUsedText, lastUsedTime,
				updatedAt, accountID,
				successText, successAt,
				successAt.Add(healthschedule.NormalizeBase(interval)),
				successAt.Add(healthschedule.NormalizeBase(interval)+schedulejitter.Window(healthschedule.NormalizeBase(interval))),
				nextSuccessText(interval, successAt),
			)
			if execErr != nil {
				return 0, false, execErr
			}
			affected, _ := result.RowsAffected()
			return affected, true, nil
		}
	}
	if lastUsedTime == nil {
		return 0, false, nil
	}
	lastUsedColumn := healthschedule.SQLTimestamp("last_used_at")
	result, execErr := db.ExecContext(ctx, `
      UPDATE juhe_business.accounts
      SET last_used_at = $1, updated_at = $2
      WHERE id = $3
        AND deleted_at IS NULL
        AND (last_used_at IS NULL OR `+lastUsedColumn+` IS NULL OR `+lastUsedColumn+` < $4::timestamptz)
    `, lastUsed, lastUsed, accountID, lastUsedTime)
	if execErr != nil {
		return 0, false, execErr
	}
	affected, _ := result.RowsAffected()
	return affected, false, nil
}

func nextSuccessText(interval time.Duration, successAt time.Time) string {
	activity := successAt
	next, _ := healthschedule.NextSuccessAt(interval, &activity, successAt)
	if next == nil {
		return ""
	}
	return next.UTC().Format(time.RFC3339Nano)
}

// mergedAccountHealthSuccessSQL applies last_used_at and health-success columns
// in one UPDATE with independent column guards. Health columns require an
// active account with an effective background probe switch (authorization
// instances read the source account's switch), and accept a success timestamp
// only when it is strictly newer than the stored success timestamp. next is
// refreshed only when the stored plan is missing, earlier than the earliest
// allowed time, later than the latest allowed window, or health failures exist.
var mergedAccountHealthSuccessSQL = buildMergedAccountHealthSuccessSQL()

func buildMergedAccountHealthSuccessSQL() string {
	tsLastUsed := healthschedule.SQLTimestamp("a.last_used_at")
	tsSuccess := healthschedule.SQLTimestamp("a.last_health_success_at")
	tsNext := healthschedule.SQLTimestamp("a.next_health_check_at")
	lastUsedNewer := "($1::text IS NOT NULL AND (" + tsLastUsed + " IS NULL OR " + tsLastUsed + " < $2::timestamptz))"
	successNewer := "(" + tsSuccess + " IS NULL OR " + tsSuccess + " < $6::timestamptz)"
	effectiveSwitch := "(CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.background_probe_enabled ELSE COALESCE((SELECT source.background_probe_enabled FROM juhe_business.accounts AS source WHERE source.id = a.authorization_instance_source_account_id AND source.deleted_at IS NULL), 1) END) = 1"
	healthAccepted := "(a.status = 'active' AND " + effectiveSwitch + " AND $5::text IS NOT NULL AND " + successNewer + ")"
	nextRefresh := "(" + tsNext + " IS NULL OR " + tsNext + " < $7::timestamptz OR " + tsNext + " > $8::timestamptz OR a.health_check_failure_count > 0 OR COALESCE(TRIM(a.health_check_failure_started_at), '') <> '')"
	return `UPDATE juhe_business.accounts AS a SET
      last_used_at = CASE WHEN ` + lastUsedNewer + ` THEN $1::text ELSE a.last_used_at END,
      last_health_success_at = CASE WHEN ` + healthAccepted + ` THEN $5::text ELSE a.last_health_success_at END,
      next_health_check_at = CASE WHEN ` + healthAccepted + ` AND ` + nextRefresh + ` THEN $9::text ELSE a.next_health_check_at END,
      updated_at = $3
    WHERE a.id = $4
      AND a.deleted_at IS NULL
      AND (` + lastUsedNewer + ` OR ` + healthAccepted + `)`
}
