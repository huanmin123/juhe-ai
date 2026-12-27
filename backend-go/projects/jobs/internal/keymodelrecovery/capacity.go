package keymodelrecovery

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcapacity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

// ProbeTimeout is 30s. Unlike business streams, an automatic probe never
// renews the 90s account slot. A lost worker is therefore bounded as well.
const probeSlotTTL = 90 * time.Second

type ProbeCapacity struct {
	client redis.UniversalClient
	keys   accountcapacity.Keys
	now    func() time.Time
}

// NewProbeCapacity uses the gateway's concurrency and projection domains.
// The existing jobs store owns the Redis client.
func NewProbeCapacity(store *RedisStore, baseNamespace string) *ProbeCapacity {
	return &ProbeCapacity{
		client: store.client,
		keys: accountcapacity.NewKeys("", rediscfg.DomainNamespace(baseNamespace, rediscfg.DomainConcurrency),
			rediscfg.DomainNamespace(baseNamespace, rediscfg.DomainCircuit)),
		now: time.Now,
	}
}

type ProbeCapacityLease struct {
	owner            *ProbeCapacity
	accountID, token string
	resetAtMs        int64
}

// TryAcquire only takes idle capacity. A nil lease without an error is a
// deferral, never a failed probe or a reason to advance the backoff.
func (c *ProbeCapacity) TryAcquire(ctx context.Context, accountID string, concurrencyLimit, rpmLimit int64) (*ProbeCapacityLease, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, errors.New("automatic probe requires a credential source")
	}
	out, err := c.keys.Acquire(ctx, c.client, accountcapacity.Request{
		AccountID: accountID, Lane: "text", Token: rand.Text(), TTLms: probeSlotTTL.Milliseconds(),
		TotalLimit: concurrencyLimit, LaneLimit: concurrencyLimit, RPMLimit: rpmLimit,
		Automatic: true, NowMs: c.now().UnixMilli(),
	})
	if err != nil || !out.Acquired {
		return nil, err
	}
	return &ProbeCapacityLease{owner: c, accountID: accountID, token: out.Token, resetAtMs: out.RPMResetAtMs}, nil
}

// Finish refunds only attempts that did not go upstream. On cancellation or
// incomplete transport, do not assume the server stopped: the original account
// lease expires naturally and the 9T cooldown is based on that full lease.
func (l *ProbeCapacityLease) Finish(ctx context.Context, attempted, completed bool) error {
	if attempted && !completed {
		return nil
	}
	release := accountcapacity.Release{
		AccountID: l.accountID, Member: "text:" + l.token, NowMs: l.owner.now().UnixMilli(),
		AutoTTLms: probeSlotTTL.Milliseconds(), Unused: !attempted,
	}
	if !attempted {
		release.RefundResetAtMs = l.resetAtMs
	}
	return l.owner.keys.Release(ctx, l.owner.client, release)
}
