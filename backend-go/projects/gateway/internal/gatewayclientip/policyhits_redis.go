package gatewayclientip

// D-142（设计 docs/functions/网关统计链路Redis流化设计.md §6）：ip 策略命中
// 登记的 Redis Lua 面。进程内缓冲 + 定时 flush + PG 双方言 upsert（原
// policycache pendingHits / policy.go recordHitsPostgres）退役，命中一律在
// 登记时刻以 Lua 原子并入 Redis hash：
//
//	key   = usagewriter.IPPolicyHitsKey(rootNamespace)
//	        = juhe-ai:{<ns>}:stats:ip-policy-hits（与 usage Stream 同
//	        usagequeue 域 namespace，同 hash tag 同 slot）
//	field = <ipHash>|<statDate>|<policyId>
//	value = <hitCount>|<lastHitAt>（RFC3339 毫秒 UTC 串，字典序即时间序）
//
// jobs 侧 ip-policy-hits-consumer 每 10s Lua 原子读删（HGETALL+DEL 同脚本）
// 后 500 chunk upsert 回 juhe_stats.client_ip_policy_hits（语句形状沿用原
// recordHitsPostgres）。统计允许丢失：登记失败（超时/Redis 错误）只丢弃计
// 数并采样告警，不反压请求；distinct field 满员时仅丢弃新 field（既有
// field 累加不受限，与原缓冲 cap 语义一致）。

import (
	"context"
	"errors"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/ipstats"
	"github.com/huanminabc/juhe-ai/backend-go-platform/usagewriter"
)

// registerPolicyHitScript 是命中登记 Lua（KEYS=[key]，ARGV=[field, hitAt,
// cap, ttlSeconds]）：读旧值拆分 count 与 lastHitAt（count+1、lastHitAt 取
// 较新）；新 distinct field 且 HLEN 已达 cap 时丢弃返回 0；否则 HSET 回写
// 并 EXPIRE 续期（活跃续期：任意成功登记都重设 2 天 TTL）。
const registerPolicyHitScript = `
local old = redis.call('HGET', KEYS[1], ARGV[1])
local count = 1
local lastHitAt = ARGV[2]
if old then
	local sep = string.find(old, '|', 1, true)
	if sep then
		local oldCount = tonumber(string.sub(old, 1, sep - 1))
		if oldCount and oldCount > 0 then
			count = oldCount + 1
		end
		local oldHitAt = string.sub(old, sep + 1)
		if oldHitAt ~= '' and oldHitAt > lastHitAt then
			lastHitAt = oldHitAt
		end
	end
elseif tonumber(ARGV[3]) > 0 and redis.call('HLEN', KEYS[1]) >= tonumber(ARGV[3]) then
	return 0
end
redis.call('HSET', KEYS[1], ARGV[1], tostring(count) .. '|' .. lastHitAt)
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[4]))
return 1
`

// PolicyHitSink 是命中登记端口（D-142 §6，PolicyCache 依赖的唯一写面；原
// PolicySource.RecordClientIPPolicyHits / stats-writer 桥写分支退役）。
type PolicyHitSink interface {
	// RegisterPolicyHit 登记一次黑名单命中；实现自行解析命中时刻与
	// statDate（时区快照）。返回 error 仅表示登记失败（调用方采样告警），
	// cap 丢弃按计数承接不视为失败。
	RegisterPolicyHit(ctx context.Context, ipHash, policyID string) error
	// Stats 返回累计计数快照（§8 观测面）。
	Stats() PolicyHitSinkStats
}

// PolicyHitSinkStats 是登记面累计计数（/health 观测：成功速率 = Registered、
// 丢弃面 = DroppedFailures（超时/Redis 错误）+ DroppedCap（distinct field
// 上限）按原因标拆分）。
type PolicyHitSinkStats struct {
	Registered      uint64
	DroppedFailures uint64
	DroppedCap      uint64
}

// RedisPolicyHitSinkConfig 是 Redis 登记面构造输入。
type RedisPolicyHitSinkConfig struct {
	// Client 是 Redis 客户端（调用方持有生命周期；应使用开启
	// ContextTimeoutEnabled 的客户端，100ms 预算才能真实生效）。
	Client goredis.UniversalClient
	// RootNamespace 是根 namespace（键位经 IPPolicyHitsKey 合成 usagequeue
	// 域，与 usage Stream 同域）。
	RootNamespace string
	// Timezone 是 usageStatsTimezone 时区源；nil 时 statDate 恒按 UTC。
	Timezone ipstats.TimezoneSource
	// Clock 注入时间；nil 回落系统时钟。
	Clock Clock
	// Logger 接收丢弃告警（nil 时告警静默，与既有命中写面口径一致）。
	Logger Logger
}

// RedisPolicyHitSink 把黑名单命中以 Lua 原子登记进 Redis hash（设计 §6）。
// statDate 经 60 秒快照时区源解析：命中路径预算只有 100ms，装不下逐次系统
// 设置读；快照失败沿用最近成功值，首次成功前按 UTC。
type RedisPolicyHitSink struct {
	client   goredis.UniversalClient
	key      string
	timezone *snapshotTimezone
	clock    Clock
	logger   Logger

	mu              sync.Mutex
	registered      uint64
	droppedFailures uint64
	droppedCap      uint64
}

// NewRedisPolicyHitSink 构造登记面。client 为空是构造期契约违约。
func NewRedisPolicyHitSink(config RedisPolicyHitSinkConfig) (*RedisPolicyHitSink, error) {
	if config.Client == nil {
		return nil, errors.New("gatewayclientip RedisPolicyHitSink 需要 Redis 客户端")
	}
	clock := config.Clock
	if clock == nil {
		clock = systemClock()
	}
	return &RedisPolicyHitSink{
		client:   config.Client,
		key:      usagewriter.IPPolicyHitsKey(config.RootNamespace),
		timezone: newSnapshotTimezone(config.Timezone, 60*time.Second, clock.Now),
		clock:    clock,
		logger:   config.Logger,
	}, nil
}

// RegisterPolicyHit implements PolicyHitSink。100ms 超时单次尝试（§6），与
// 请求收尾 ctx 解耦（WithoutCancel）：客户端断开不应吞掉 100ms 登记预算。
func (s *RedisPolicyHitSink) RegisterPolicyHit(ctx context.Context, ipHash, policyID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.clock.Now().UTC()
	hitAt := canonicalRFC3339(now)
	field := ipHash + "|" + s.timezone.StatDate(ctx, now) + "|" + policyID
	regCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usagewriter.UsageIPHitTimeout)
	defer cancel()
	registered, err := s.client.Eval(regCtx, registerPolicyHitScript, []string{s.key},
		field, hitAt, usagewriter.UsageIPHitFieldCap, int(usagewriter.UsageIPHitTTL/time.Second)).Int()
	if err != nil {
		s.mu.Lock()
		s.droppedFailures++
		dropped := s.droppedFailures
		s.mu.Unlock()
		s.warn(dropped, "client_ip_policy_hit_register_failed", "IP 策略命中登记失败，已丢弃计数", map[string]any{
			"ipHash": ipHash,
			"key":    s.key,
			"err":    err.Error(),
		})
		return err
	}
	if registered == 0 {
		s.mu.Lock()
		s.droppedCap++
		dropped := s.droppedCap
		s.mu.Unlock()
		s.warn(dropped, "client_ip_policy_hit_cap_dropped", "IP 策略命中登记键 distinct field 达到上限，已丢弃新命中", map[string]any{
			"ipHash": ipHash,
			"key":    s.key,
			"cap":    usagewriter.UsageIPHitFieldCap,
		})
		return nil
	}
	s.mu.Lock()
	s.registered++
	s.mu.Unlock()
	return nil
}

// Stats implements PolicyHitSink。
func (s *RedisPolicyHitSink) Stats() PolicyHitSinkStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return PolicyHitSinkStats{
		Registered:      s.registered,
		DroppedFailures: s.droppedFailures,
		DroppedCap:      s.droppedCap,
	}
}

// warn 丢弃告警采样：前 10 条逐条、之后每 100 条一条（沿用 usagewriter
// producer 采样口径；logger nil 时静默）。
func (s *RedisPolicyHitSink) warn(dropped uint64, event, message string, fields map[string]any) {
	if s.logger == nil {
		return
	}
	if dropped > 10 && dropped%100 != 0 {
		return
	}
	s.logger.Warn(event, fields, message)
}

// snapshotTimezone 把逐次时区读包成 60 秒快照（设计 §6）：statDate 解析不
// 占命中预算。失败沿用最近成功值（不扩大 TTL），首次成功前一律 UTC——与
// ipstatsTimezone 的空设置回退一致。
type snapshotTimezone struct {
	source   ipstats.TimezoneSource
	ttl      time.Duration
	now      func() time.Time
	mu       sync.Mutex
	location *time.Location
	deadline time.Time
}

func newSnapshotTimezone(source ipstats.TimezoneSource, ttl time.Duration, now func() time.Time) *snapshotTimezone {
	return &snapshotTimezone{source: source, ttl: ttl, now: now, location: time.UTC}
}

// StatDate 返回 at 在统计时区下的日界（2006-01-02）。
func (s *snapshotTimezone) StatDate(ctx context.Context, at time.Time) string {
	loc := s.resolve(ctx)
	return at.In(loc).Format("2006-01-02")
}

// resolve 返回快照时区；过期时同步刷新（每 60s 至多一次读，读失败沿用旧值
// 并把下次刷新推迟一个短周期，避免故障设置源被逐命中锤打）。
func (s *snapshotTimezone) resolve(ctx context.Context) *time.Location {
	s.mu.Lock()
	if s.now().Before(s.deadline) {
		defer s.mu.Unlock()
		return s.location
	}
	s.mu.Unlock()
	if s.source == nil {
		return time.UTC
	}
	value, err := s.source(ctx)
	if err != nil || value == "" {
		// 刷新失败：沿用旧值，10s 后重试（短周期，故障期间最多每 10s 一次
		// 设置读而非逐命中）。读取旧值必须在锁内（刷新失败分支并发时另有
		// goroutine 可能成功回写 location）。
		s.mu.Lock()
		s.deadline = s.now().Add(minDuration(s.ttl, 10*time.Second))
		loc := s.location
		s.mu.Unlock()
		return loc
	}
	location, loadErr := time.LoadLocation(value)
	if loadErr != nil {
		// 非法设置值：沿用旧值（读面把非法 usageStatsTimezone 视为配置异常，
		// 不在命中路径放大）。
		s.mu.Lock()
		s.deadline = s.now().Add(minDuration(s.ttl, 10*time.Second))
		loc := s.location
		s.mu.Unlock()
		return loc
	}
	s.mu.Lock()
	s.location = location
	s.deadline = s.now().Add(s.ttl)
	s.mu.Unlock()
	return location
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
