package circuitstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	redis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-jobs/internal/opsjobs"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
)

// 账户并发 overlay 对账（opsjobs.OverlayReconciler 完整实现）：
//   - Redis 侧读取网关槽集合，维护 dirty 队列、代次及一次性认领号。
//   - PG 半边复用 ListAvailabilityRepo（tombstone 存在性 + overlay upsert）。

// OverlayRedisConfig 是 overlay 对账的 Redis 连接约定。
type OverlayRedisConfig struct {
	URL       string
	Namespace string
	// ConcurrencyNamespace 是 gateway 并发计数键的命名空间（DomainConcurrency
	// 域）：jobs 快照读 gateway live ZSET，不再读 Node 时代
	// account-concurrency-v2 槽位键。空值回落 Namespace（兼容旧调用/测试）。
	ConcurrencyNamespace string
}

// OverlayRedisStore 读并发快照、认领并确认投影事件。每条事件自带认领凭证。
type OverlayRedisStore struct {
	client               redis.Cmdable
	namespace            string
	concurrencyNamespace string
}

// NewOverlayRedisStore 建立连接（Client 注入供测试）。
func NewOverlayRedisStore(config OverlayRedisConfig, client redis.Cmdable) (*OverlayRedisStore, error) {
	// 命名空间入口 canonical 化（2026-09-22 对齐 gateway 加载层）：剥除
	// `juhe-ai:` 全前缀配置，避免键空间双根前缀；短名输入逐字节不变。
	config.Namespace = canonicalRedisNamespace(config.Namespace)
	config.ConcurrencyNamespace = canonicalRedisNamespace(config.ConcurrencyNamespace)
	if config.ConcurrencyNamespace == "" {
		config.ConcurrencyNamespace = config.Namespace
	}
	var cmdable redis.Cmdable = client
	if cmdable == nil {
		if strings.TrimSpace(config.URL) == "" {
			return nil, errors.New("账户并发 overlay 对账缺少 Redis URL")
		}
		client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: config.URL})
		if err != nil {
			return nil, fmt.Errorf("创建账户并发 overlay Redis 客户端: %w", err)
		}
		cmdable = client
	}
	return &OverlayRedisStore{
		client:               cmdable,
		namespace:            config.Namespace,
		concurrencyNamespace: config.ConcurrencyNamespace,
	}, nil
}

// Close 释放连接（Client 注入时 no-op 的保守实现：go-redis 的 Cmdable 无法
// 统一关闭；组合根以独立连接构造时负责 Close）。
func (s *OverlayRedisStore) Close() error {
	if client, ok := s.client.(interface{ Close() error }); ok && client != nil {
		return rediscfg.CloseClient(client)
	}
	return nil
}

func (s *OverlayRedisStore) namespaced(key string) string {
	return redisNamespacedKey(key, s.namespace)
}

// concurrencyKey 指向 gateway 并发槽集合（DomainConcurrency 域，键名与
// gatewayclientip.RedisAccountConcurrency 的 slotsKey 一致：ZSET，member 为
// "<lane>:<token>"、score 为槽租约到期毫秒；并发数 = 清理过期成员后的 ZCARD）。
func (s *OverlayRedisStore) concurrencyKey(accountID string) string {
	return redisNamespacedKey("juhe-ai:gateway-account-concurrency:account-concurrency:"+accountID+":slots", s.concurrencyNamespace)
}

func (s *OverlayRedisStore) dirtyKey() string {
	return s.namespaced("juhe-ai:account-concurrency-projection-dirty")
}

func (s *OverlayRedisStore) generationKey() string {
	return s.namespaced("juhe-ai:account-concurrency-projection-generation")
}

func (s *OverlayRedisStore) claimsKey() string {
	return s.namespaced("juhe-ai:account-concurrency-projection-claims")
}

func (s *OverlayRedisStore) claimSequenceKey() string {
	return s.namespaced("juhe-ai:account-concurrency-projection-claim-sequence")
}

// 同一 List 命令可能被透明重发。每次实际认领时分配独立序号，
// 即使账户已删除再从代次 1 开始，旧 ACK 也不能消费新的认领号。
const listDirtyScript = `
local limit = tonumber(ARGV[1])
local entries = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', '+inf', 'LIMIT', 0, limit)
local results = {}
local claim = nil
for _, account_id in ipairs(entries) do
  local generation = redis.call('HGET', KEYS[2], account_id)
  if generation ~= false then
    if not claim then
      redis.call('INCR', KEYS[4])
      claim = ARGV[2] .. ':' .. redis.call('GET', KEYS[4])
    end
    redis.call('HSET', KEYS[3], account_id, claim)
    table.insert(results, account_id)
    table.insert(results, generation)
    table.insert(results, claim)
  else
    redis.call('ZREM', KEYS[1], account_id)
    redis.call('HDEL', KEYS[3], account_id)
  end
end
if claim then redis.call('EXPIRE', KEYS[3], 300) end
return results
`

// gatewayConcurrencySnapshotScript 读 gateway 并发槽集合：每个 key 先清理
// 过期租约，再返回 [ZCARD, 最早重查间隔毫秒]。租约与网关写面统一用 Redis 时钟。
const gatewayConcurrencySnapshotScript = `
local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local results = {}
for i = 1, #KEYS do
  redis.call('ZREMRANGEBYSCORE', KEYS[i], '-inf', now_ms)
  local total = redis.call('ZCARD', KEYS[i])
  local ttl = redis.call('PTTL', KEYS[i])
  if total > 0 then
    local first = redis.call('ZRANGE', KEYS[i], 0, 0, 'WITHSCORES')
    local remaining = tonumber(first[2]) - now_ms
    if ttl < 0 or remaining < ttl then ttl = remaining end
    ttl = math.max(1, ttl)
  end
  table.insert(results, total)
  table.insert(results, ttl)
end
return results
`

// 同一批的 tombstone 和活动账户分别确认，只消费对应账户的凭证。
const acknowledgeScript = `
local now_ms = tonumber(ARGV[1])
for arg_index = 2, #ARGV, 4 do
  local account_id = ARGV[arg_index]
  local expected_generation = ARGV[arg_index + 1]
  local next_reconcile_at_ms = tonumber(ARGV[arg_index + 2]) or 0
  local claim = ARGV[arg_index + 3]
  if redis.call('HGET', KEYS[3], account_id) == claim then
    redis.call('HDEL', KEYS[3], account_id)
    if redis.call('HGET', KEYS[2], account_id) == expected_generation then
      -- 读取和确认之间到期的同代快照仍要重查，只有空快照可以移出。
      if next_reconcile_at_ms > 0 then
        redis.call('ZADD', KEYS[1], math.max(now_ms, next_reconcile_at_ms), account_id)
      else
        redis.call('ZREM', KEYS[1], account_id)
        redis.call('HDEL', KEYS[2], account_id)
      end
    end
  end
end
return 1
`

// ListDirtyEntries 认领一批 dirty，失败后可直接重新认领。
func (s *OverlayRedisStore) ListDirtyEntries(ctx context.Context, limit int) ([]opsjobs.OverlayEntry, error) {
	normalized := limit
	if normalized < 1 {
		normalized = 1
	}
	if normalized > 1000 {
		normalized = 1000
	}
	return s.listDirtyEntries(ctx, normalized, rand.Text())
}

func (s *OverlayRedisStore) listDirtyEntries(ctx context.Context, limit int, requestID string) ([]opsjobs.OverlayEntry, error) {
	keys := []string{s.dirtyKey(), s.generationKey(), s.claimsKey(), s.claimSequenceKey()}
	values, err := s.client.Eval(ctx, listDirtyScript, keys, limit, requestID).Slice()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, nil
		}
		return nil, err
	}
	entries := []opsjobs.OverlayEntry{}
	for index := 0; index+2 < len(values); index += 3 {
		accountID := strings.TrimSpace(fmt.Sprintf("%v", values[index]))
		generation, parseErr := strconv.ParseInt(strings.TrimSpace(fmt.Sprintf("%v", values[index+1])), 10, 64)
		if parseErr != nil {
			continue
		}
		if accountID == "" || generation < 1 {
			continue
		}
		entries = append(entries, opsjobs.OverlayEntry{
			AccountID: accountID, Generation: generation, ClaimToken: fmt.Sprint(values[index+2]),
		})
	}
	return entries, nil
}

// Acknowledge 对齐 acknowledgeAccountConcurrencyProjectionDirtyEntriesAsync：
// 仅当 generation 未变化时确认，有到期时间的快照保留重对账计划。
func (s *OverlayRedisStore) Acknowledge(ctx context.Context, entries []opsjobs.OverlayEntry) error {
	if len(entries) == 0 {
		return nil
	}
	args := []any{time.Now().UnixMilli()}
	for _, entry := range entries {
		nextReconcileAtMS := int64(0)
		if entry.NextReconcileAt != nil && strings.TrimSpace(*entry.NextReconcileAt) != "" {
			parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*entry.NextReconcileAt))
			if err != nil {
				return errors.New("账户并发 nextReconcileAt 必须是带 offset 的 RFC3339 时间")
			}
			nextReconcileAtMS = parsed.UnixMilli()
		}
		args = append(args, entry.AccountID, entry.Generation, nextReconcileAtMS, entry.ClaimToken)
	}
	return s.client.Eval(ctx, acknowledgeScript, []string{s.dirtyKey(), s.generationKey(), s.claimsKey()}, args...).Err()
}

// LoadSnapshots 读 gateway 并发槽集合（DomainConcurrency 域，ZSET）：先清理
// 过期租约成员再返回 ZCARD 与最早到期的剩余时间（作为 nextReconcileAt）。分批
// 100，与 jobs 投影批量一致。
func (s *OverlayRedisStore) LoadSnapshots(ctx context.Context, accountIDs []string) ([]opsjobs.OverlaySnapshot, error) {
	ids, err := normalizedIDList(accountIDs)
	if err != nil {
		return nil, err
	}
	output := []opsjobs.OverlaySnapshot{}
	for index := 0; index < len(ids); index += 100 {
		end := index + 100
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[index:end]
		keys := make([]string, 0, len(chunk))
		for _, accountID := range chunk {
			keys = append(keys, s.concurrencyKey(accountID))
		}
		nowMS := time.Now().UnixMilli()
		raw, err := s.client.Eval(ctx, gatewayConcurrencySnapshotScript, keys).Result()
		if err != nil {
			return nil, err
		}
		values, err := redisInt64Slice(raw)
		if err != nil {
			return nil, err
		}
		for chunkIndex, accountID := range chunk {
			valueOffset := chunkIndex * 2
			current := int64(0)
			ttlMS := int64(-2)
			if valueOffset < len(values) {
				current = values[valueOffset]
			}
			if valueOffset+1 < len(values) {
				ttlMS = values[valueOffset+1]
			}
			snapshot := opsjobs.OverlaySnapshot{AccountID: accountID, CurrentConcurrency: int(current)}
			if ttlMS > 0 {
				value := time.UnixMilli(nowMS + ttlMS).UTC().Format(time.RFC3339Nano)
				snapshot.NextReconcileAt = &value
			}
			output = append(output, snapshot)
		}
	}
	return output, nil
}

func redisInt64Slice(raw any) ([]int64, error) {
	switch typed := raw.(type) {
	case []any:
		values := make([]int64, 0, len(typed))
		for _, item := range typed {
			switch value := item.(type) {
			case int64:
				values = append(values, value)
			case string:
				var parsed int64
				if _, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &parsed); err != nil {
					return nil, errors.New("Redis 并发快照数值返回无效")
				}
				values = append(values, parsed)
			default:
				return nil, errors.New("Redis 并发快照数值返回无效")
			}
		}
		return values, nil
	case []int64:
		return typed, nil
	default:
		return nil, errors.New("Redis 并发快照数值返回无效")
	}
}

// OverlayReconciler 组合实现 opsjobs.OverlayReconciler。
type OverlayReconciler struct {
	opsjobs.OverlayReconcileGate
	redis *OverlayRedisStore
	repo  *ListAvailabilityRepo
}

// NewOverlayReconciler 组合 Redis 对账队列与 PG 持久化半边。
func NewOverlayReconciler(overlay *OverlayRedisStore, repo *ListAvailabilityRepo) *OverlayReconciler {
	if overlay == nil || repo == nil {
		return nil
	}
	return &OverlayReconciler{redis: overlay, repo: repo}
}

// ListDirtyEntries 实现 port。
func (o *OverlayReconciler) ListDirtyEntries(ctx context.Context, limit int) ([]opsjobs.OverlayEntry, error) {
	return o.redis.ListDirtyEntries(ctx, limit)
}

// Acknowledge 实现 port。
func (o *OverlayReconciler) Acknowledge(ctx context.Context, entries []opsjobs.OverlayEntry) error {
	return o.redis.Acknowledge(ctx, entries)
}

// LoadSnapshots 实现 port。
func (o *OverlayReconciler) LoadSnapshots(ctx context.Context, accountIDs []string) ([]opsjobs.OverlaySnapshot, error) {
	return o.redis.LoadSnapshots(ctx, accountIDs)
}

// ExistingAccountIDs 实现 port（tombstone 安全确认的存在性半边）。
func (o *OverlayReconciler) ExistingAccountIDs(ctx context.Context, accountIDs []string) (map[string]struct{}, error) {
	ids, err := normalizedIDList(accountIDs)
	if err != nil {
		return nil, err
	}
	existing := map[string]struct{}{}
	if len(ids) == 0 {
		return existing, nil
	}
	placeholders := placeholdersFor(len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := o.repo.db.QueryContext(ctx, `
    SELECT id FROM `+o.repo.table("accounts")+`
    WHERE id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		existing[id] = struct{}{}
	}
	return existing, rows.Err()
}

// UpsertOverlays 对齐 upsertAccountListAvailabilityRuntimeOverlaysInClient。
func (o *OverlayReconciler) UpsertOverlays(ctx context.Context, overlays []opsjobs.OverlayUpsert) error {
	byAccountID := map[string]opsjobs.OverlayUpsert{}
	ordered := make([]opsjobs.OverlayUpsert, 0, len(overlays))
	for _, entry := range overlays {
		accountID := strings.TrimSpace(entry.AccountID)
		if accountID == "" || len(accountID) > 256 {
			return errors.New("accountId 长度必须为 1..256")
		}
		if entry.CurrentConcurrency < 0 {
			return errors.New("currentConcurrency 必须是非负整数")
		}
		observedAt := strings.TrimSpace(entry.ObservedAt)
		if observedAt == "" || len(observedAt) > 64 {
			return errors.New("observedAt 长度必须为 1..64")
		}
		if _, exists := byAccountID[accountID]; !exists {
			ordered = append(ordered, entry)
		}
		byAccountID[accountID] = entry
	}
	if len(ordered) == 0 {
		return nil
	}
	// 多行 upsert 行序统一为 account_id 升序：调用方（reconcileRuntimeOverlays）
	// 的顺序来自 Redis dirty 列表，非确定；两个并发批次对同一账户集以不同行序
	// upsert 会交叉加行锁死锁（2026-11-08 巡检实录：生产每 15-20 分钟自愈重试
	// 一次，pg_stat_database.deadlocks 持续增长）。统一排序后并发批次按相同
	// 顺序加锁，不再交叉。
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].AccountID < ordered[j].AccountID })
	valueClauses := make([]string, 0, len(ordered))
	args := make([]any, 0, len(ordered)*4)
	for _, entry := range ordered {
		valueClauses = append(valueClauses, "(?, ?, ?, ?)")
		args = append(args,
			strings.TrimSpace(entry.AccountID),
			entry.CurrentConcurrency,
			strings.TrimSpace(entry.ObservedAt),
			textPtrOrEmpty(entry.NextReconcileAt))
	}
	query := `
    INSERT INTO ` + o.repo.table("account_list_availability_runtime_overlays") + ` (
      account_id, current_concurrency, observed_at, next_reconcile_at
    ) VALUES ` + strings.Join(valueClauses, ", ") + `
    ON CONFLICT(account_id) DO UPDATE SET
      current_concurrency = excluded.current_concurrency,
      observed_at = excluded.observed_at,
      next_reconcile_at = excluded.next_reconcile_at`
	_, err := o.repo.db.ExecContext(ctx, query, args...)
	return err
}

func textPtrOrEmpty(value *string) any {
	if value == nil {
		return nil
	}
	normalized := strings.TrimSpace(*value)
	if normalized == "" {
		return nil
	}
	return normalized
}
