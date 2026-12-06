package gatewayrouting

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

// redisRouteCounterScript mirrors the Node Lua script: INCR the counter,
// refresh its TTL, and return the zero-based modulo index.
const redisRouteCounterScript = `
      local value = redis.call('INCR', KEYS[1])
      redis.call('PEXPIRE', KEYS[1], ARGV[2])
      return (value - 1) % tonumber(ARGV[1])
    `

// RedisRouteStateCounter is the go-redis implementation of RedisRouteCounter
// (Node runRedisOperationWithDeadline + client.eval in
// api-key-group-route-selector.service.ts). One client is shared per URL,
// mirroring the Node redis-client client generation cache.
type RedisRouteStateCounter struct {
	URL     string
	TTLMS   int64
	Timeout time.Duration

	once   sync.Once
	client redis.UniversalClient
	err    error
}

// NewRedisRouteStateCounter builds a counter for the given state URL.
func NewRedisRouteStateCounter(stateURL string) *RedisRouteStateCounter {
	return &RedisRouteStateCounter{
		URL:     stateURL,
		TTLMS:   RedisRouteStateTtlMs,
		Timeout: time.Duration(RedisRouteStateOperationTimeoutMs) * time.Millisecond,
	}
}

func (c *RedisRouteStateCounter) clientForUse() (redis.UniversalClient, error) {
	c.once.Do(func() {
		client, err := rediscfg.NewUniversalClient(rediscfg.Config{URL: c.URL})
		if err != nil {
			// URL 非法等属于配置性错误（策略路由设计 §3）：不降级，保留原始
			// 文案并支持 Unwrap 取回底层错误。
			c.err = &RouteStateConfigError{Message: err.Error(), cause: err}
			return
		}
		c.client = client
	})
	return c.client, c.err
}

// NextRouteCounterIndex mirrors nextRedisRouteCounterIndex's Redis leg: a
// 3-second operation deadline wraps the EVAL, and a non-numeric result fails
// with the original Chinese message.
func (c *RedisRouteStateCounter) NextRouteCounterIndex(ctx context.Context, key string, modulo int64) (int64, error) {
	client, err := c.clientForUse()
	if err != nil {
		return 0, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	operationCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	result, err := client.Eval(operationCtx, redisRouteCounterScript, []string{key},
		strconv.FormatInt(modulo, 10),
		strconv.FormatInt(c.TTLMS, 10),
	).Result()
	if err != nil {
		return 0, err
	}
	switch value := result.(type) {
	case int64:
		if value < 0 {
			// Node clamps with Math.max(0, Math.trunc(index)).
			return 0, nil
		}
		return value, nil
	case string:
		parsed, parseErr := strconv.ParseInt(value, 10, 64)
		if parseErr != nil {
			return 0, &RouteStateCounterInvalidResultError{Message: ErrRedisRouteCounterInvalidResult}
		}
		if parsed < 0 {
			return 0, nil
		}
		return parsed, nil
	default:
		return 0, &RouteStateCounterInvalidResultError{Message: ErrRedisRouteCounterInvalidResult}
	}
}

// redisRouteCounterPeekScript mirrors the peek leg of the group session
// affinity design (策略路由分组会话亲和设计 §4 关键点 3): read the counter
// without INCR or TTL refresh; a missing key reads as 0.
const redisRouteCounterPeekScript = `
      local value = redis.call('GET', KEYS[1])
      if not value then
        return 0
      end
      return (tonumber(value) - 1) % tonumber(ARGV[1])
    `

// PeekRouteCounterIndex 是 NextRouteCounterIndex 的纯读变体（组级会话黏性
// sticky 命中路径专用）：GET 当前值取模，不推进、不刷新 TTL。
func (c *RedisRouteStateCounter) PeekRouteCounterIndex(ctx context.Context, key string, modulo int64) (int64, error) {
	client, err := c.clientForUse()
	if err != nil {
		return 0, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	operationCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	result, err := client.Eval(operationCtx, redisRouteCounterPeekScript, []string{key},
		strconv.FormatInt(modulo, 10),
	).Result()
	if err != nil {
		return 0, err
	}
	switch value := result.(type) {
	case int64:
		if value < 0 {
			return 0, nil
		}
		return value, nil
	case string:
		parsed, parseErr := strconv.ParseInt(value, 10, 64)
		if parseErr != nil {
			return 0, &RouteStateCounterInvalidResultError{Message: ErrRedisRouteCounterInvalidResult}
		}
		if parsed < 0 {
			return 0, nil
		}
		return parsed, nil
	default:
		return 0, &RouteStateCounterInvalidResultError{Message: ErrRedisRouteCounterInvalidResult}
	}
}
