// Package ippolicyhits 是 D-142 统计链路 Redis 流化（设计
// docs/functions/网关统计链路Redis流化设计.md §6）的 ip 策略命中消费侧：
// gateway 命中经 Lua 原子登记 Redis hash
// `juhe-ai:{<ns>}:stats:ip-policy-hits`（field=`<ipHash>|<statDate>|<policyId>`、
// value=`<hitCount>|<lastHitAt>`，登记面在 gateway/internal/gatewayclientip），
// 本包每 10s Lua 原子读删（HGETALL+DEL 同脚本）后按 500 chunk upsert 回
// juhe_stats.client_ip_policy_hits——语句形状沿用 gateway 原命中写面
// （SQLPolicySource.recordHitsPostgres，D-142 随缓冲退役迁入）。
//
// 统计允许丢失语义：读删在 Lua 内原子完成，读删后 PG 写失败即该批丢失（不
// 回灌 Redis 重放——命中率是"大差不差"统计量，且回灌会与 cap/TTL 状态机交
// 叉，复杂度不成比例）；失败按 job 错误上抛留痕（调度器退避），恢复后下轮
// 继续消费后续登记。
package ippolicyhits

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// consumeScript 是读删 Lua（KEYS=[key]）：HGETALL 与 DEL 同脚本原子执行，
// 读删之间不可能插入新登记（gateway 登记脚本同样原子），不会丢增量。
// 返回扁平 [field1, value1, field2, value2, ...]，键不存在或为空返回空表。
// DEL 同时移除键 TTL；下一次成功登记经 gateway Lua EXPIRE 重建。
const consumeScript = `
local pairs = redis.call('HGETALL', KEYS[1])
if #pairs == 0 then
	return {}
end
redis.call('DEL', KEYS[1])
return pairs
`

// HitRow 是一条解析后的命中行（client_ip_policy_hits upsert 输入）。
type HitRow struct {
	IPHash    string
	StatDate  string
	PolicyID  string
	HitCount  int64
	LastHitAt string
}

// Consumer 是 ip 策略命中读删消费器（ip-policy-hits-consumer 任务本体）。
type Consumer struct {
	client goredis.UniversalClient
	key    string
	db     *sql.DB
	logger *slog.Logger
	now    func() time.Time
}

// NewConsumer 构造消费器。client / db 为空是构造期契约违约。
func NewConsumer(client goredis.UniversalClient, rootNamespace string, db *sql.DB, logger *slog.Logger) (*Consumer, error) {
	if client == nil {
		return nil, fmt.Errorf("ippolicyhits Consumer 需要 Redis 客户端")
	}
	if db == nil {
		return nil, fmt.Errorf("ippolicyhits Consumer 需要统计库连接")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Consumer{
		client: client,
		key:    usagewriter.IPPolicyHitsKey(rootNamespace),
		db:     db,
		logger: logger,
		now:    time.Now,
	}, nil
}

// ConsumeOnce 执行一轮读删消费：Lua 原子读删 → 解析 → 500 chunk upsert。
// 返回解析出的有效行数。Redis 读失败/PG 写失败按错误上抛（该批丢失由设计
// §6 允许丢失语义承接），下一轮消费继续。
func (c *Consumer) ConsumeOnce(ctx context.Context) (int, error) {
	pairs, err := c.client.Eval(ctx, consumeScript, []string{c.key}).Result()
	if err != nil {
		return 0, fmt.Errorf("ip 策略命中读删失败: %w", err)
	}
	flat, ok := pairs.([]any)
	if !ok {
		return 0, nil
	}
	rows := parseHitRows(flat)
	if len(rows) == 0 {
		return 0, nil
	}
	if err := UpsertHitRows(ctx, c.db, rows, c.now().UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// parseHitRows 解析 Lua 返回的扁平数组为有效命中行：field 按 `|` 拆三段、
// value 拆 count 与 lastHitAt；shape 非法/计数值非法/时间缺失的条目按坏行
// 跳过并采样告警（登记面只产生两种 value 形状，坏行只可能是实现异常或
// Redis 被外部写入——统计允许丢失，不回灌）。行数上限受登记面 cap（5000）
// 约束，单轮消费天然有界。
func parseHitRows(flat []any) []HitRow {
	rows := make([]HitRow, 0, len(flat)/2)
	for i := 0; i+1 < len(flat); i += 2 {
		field, _ := flat[i].(string)
		value, _ := flat[i+1].(string)
		row, ok := parseHitRow(field, value)
		if !ok {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// parseHitRow 解析单条 field/value；任一段缺失或非法返回 false。
func parseHitRow(field, value string) (HitRow, bool) {
	fieldParts := strings.Split(field, "|")
	if len(fieldParts) != 3 {
		return HitRow{}, false
	}
	ipHash := strings.TrimSpace(fieldParts[0])
	statDate := strings.TrimSpace(fieldParts[1])
	policyID := strings.TrimSpace(fieldParts[2])
	if ipHash == "" || statDate == "" || policyID == "" {
		return HitRow{}, false
	}
	count, lastHitAt, ok := strings.Cut(value, "|")
	if !ok {
		return HitRow{}, false
	}
	hitCount, err := strconv.ParseInt(strings.TrimSpace(count), 10, 64)
	if err != nil || hitCount < 1 {
		return HitRow{}, false
	}
	if strings.TrimSpace(lastHitAt) == "" {
		return HitRow{}, false
	}
	return HitRow{
		IPHash:    ipHash,
		StatDate:  statDate,
		PolicyID:  policyID,
		HitCount:  hitCount,
		LastHitAt: lastHitAt,
	}, true
}

// UpsertHitRows 按 500 chunk 多行 upsert 写 client_ip_policy_hits。SQL 形状
// 逐字沿用 gateway 原 recordHitsPostgres（D-142 迁移，语句形状不变约束）：
// juhe_stats schema 限定 + $n 占位符 + ON CONFLICT 累加 hit_count、
// last_hit_at newest-wins、updated_at 覆盖。
func UpsertHitRows(ctx context.Context, db *sql.DB, rows []HitRow, updatedAt string) error {
	for start := 0; start < len(rows); start += usagewriter.UsageIPHitChunkSize {
		end := start + usagewriter.UsageIPHitChunkSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		var values strings.Builder
		args := make([]any, 0, len(chunk)*6)
		for i := range chunk {
			if i > 0 {
				values.WriteString(", ")
			}
			base := i * 6
			values.WriteString(fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d)",
				base+1, base+2, base+3, base+4, base+5, base+6))
			args = append(args, chunk[i].IPHash, chunk[i].StatDate, chunk[i].PolicyID, chunk[i].HitCount, chunk[i].LastHitAt, updatedAt)
		}
		query := `
			INSERT INTO juhe_stats.client_ip_policy_hits (
				ip_hash, stat_date, policy_id, hit_count, last_hit_at, updated_at
			) VALUES ` + values.String() + `
			ON CONFLICT(ip_hash, stat_date, policy_id) DO UPDATE SET
				hit_count = juhe_stats.client_ip_policy_hits.hit_count + EXCLUDED.hit_count,
				last_hit_at = CASE
					WHEN juhe_stats.client_ip_policy_hits.last_hit_at IS NULL OR EXCLUDED.last_hit_at > juhe_stats.client_ip_policy_hits.last_hit_at THEN EXCLUDED.last_hit_at
					ELSE juhe_stats.client_ip_policy_hits.last_hit_at
				END,
				updated_at = EXCLUDED.updated_at`
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}
