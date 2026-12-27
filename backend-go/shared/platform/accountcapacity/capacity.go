// Package accountcapacity shares the gateway's Redis slot and RPM mutations
// with jobs. Callers decide when to renew or settle a lease.
package accountcapacity

import (
	"context"
	"errors"
	"strings"

	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

type Keys struct {
	prefix                                string
	ProjectionGeneration, ProjectionDirty string
}

func NewKeys(name, namespace, projectionNamespace string) Keys {
	if strings.TrimSpace(name) == "" {
		name = "gateway-account-concurrency"
	}
	k := Keys{prefix: rediscfg.NamespacedKey("juhe-ai:"+name+":account-concurrency", namespace)}
	if strings.TrimSpace(projectionNamespace) != "" {
		k.ProjectionGeneration = rediscfg.NamespacedKey("juhe-ai:account-concurrency-projection-generation", projectionNamespace)
		k.ProjectionDirty = rediscfg.NamespacedKey("juhe-ai:account-concurrency-projection-dirty", projectionNamespace)
	}
	return k
}

func (k Keys) Account(id string) string { return k.prefix + ":" + id }

func (k Keys) projection(fallback string) (int, string, string) {
	if k.ProjectionGeneration == "" || k.ProjectionDirty == "" {
		return 0, fallback, fallback
	}
	return 1, k.ProjectionGeneration, k.ProjectionDirty
}

type Request struct {
	AccountID, Lane, Token                 string
	TTLms, TotalLimit, LaneLimit, RPMLimit int64
	NowMs                                  int64
	ClockOverride                          string // empty uses Redis TIME for slot expiry
	Automatic                              bool
	// WaiterID is stable only for one foreground polling loop. Empty never queues.
	WaiterID string
}

type Outcome struct {
	Acquired                                 bool
	Total, LaneCurrent, RPMCurrent, RPMLimit int
	RPMResetAtMs                             int64
	Token                                    string
}

func (k Keys) Acquire(ctx context.Context, client redis.Cmdable, req Request) (Outcome, error) {
	out, _, err := k.TryAcquire(ctx, client, req, 0)
	return out, err
}

// TryAcquire optionally queues a single automatic probe behind the business
// callers already waiting. The second result means this token owns that turn.
// A non-positive emergency lease always performs the ordinary non-queuing try.
func (k Keys) TryAcquire(ctx context.Context, client redis.Cmdable, req Request, emergencyLeaseMs int64) (Outcome, bool, error) {
	key := k.Account(req.AccountID)
	slots := key + ":slots"
	projection, gen, dirty := k.projection(key)
	keys := []string{slots, slots + ":" + req.Lane, key, gen, dirty, key + ":probe", key + ":waiters", key + ":emergency", key + ":ahead"}
	reply, err := client.Eval(ctx, acquireScript, keys, req.Lane, req.Token, req.TTLms, req.TotalLimit,
		req.LaneLimit, req.RPMLimit, req.NowMs, projection, req.AccountID, req.ClockOverride, req.Automatic,
		req.WaiterID, emergencyLeaseMs).Int64Slice()
	if err != nil {
		return Outcome{}, false, err
	}
	if len(reply) != 5 {
		return Outcome{}, false, errors.New("账户并发 acquire 脚本返回格式错误")
	}
	out := Outcome{
		Acquired: reply[0] == 1, Total: int(reply[1]), LaneCurrent: int(reply[2]),
		RPMCurrent: int(reply[3]), RPMLimit: int(req.RPMLimit), RPMResetAtMs: reply[4],
	}
	if out.Acquired {
		out.Token = req.Token
	}
	return out, reply[0] == -1, nil
}

// LeaveWait removes only this poller. A late cancellation cannot remove the
// successor's turn, and foreground callers keep their position if it expires.
func (k Keys) LeaveWait(ctx context.Context, client redis.Cmdable, accountID, token string, emergency bool) error {
	key := k.Account(accountID)
	keys := []string{key + ":waiters", key + ":emergency", key + ":ahead"}
	return client.Eval(ctx, leaveWaitScript, keys, token, emergency).Err()
}

type Release struct {
	AccountID, Member      string
	NowMs, RefundResetAtMs int64
	AutoTTLms              int64
	Unused                 bool
}

func (k Keys) Release(ctx context.Context, client redis.Cmdable, req Release) error {
	key := k.Account(req.AccountID)
	slots := key + ":slots"
	lane, _, _ := strings.Cut(req.Member, ":")
	projection, gen, dirty := k.projection(slots)
	keys := []string{slots, slots + ":" + lane, gen, dirty, key, key + ":probe"}
	mode := "used"
	if req.Unused {
		mode = "unused"
	}
	return client.Eval(ctx, releaseScript, keys, req.Member, projection, req.AccountID,
		req.NowMs, req.RefundResetAtMs, req.AutoTTLms, mode).Err()
}
