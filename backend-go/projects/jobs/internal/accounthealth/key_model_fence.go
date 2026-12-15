package accounthealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accounttest/exactkeyprobe"
	"github.com/redis/go-redis/v9"
)

var keyModelFenceHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ParseProbeOutboxFences preserves the legacy raw source-fence shape and the
// empty value, while recognizing the separate main-probe envelope.
func ParseProbeOutboxFences(raw string) (*SourceFence, *KeyModelFence, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return nil, nil, err
	}
	if value, ok := fields["key_model_fence"]; ok {
		if len(fields) != 1 {
			return nil, nil, errors.New("key_model_fence 与来源栅栏不能混用")
		}
		var fence KeyModelFence
		if err := json.Unmarshal(value, &fence); err != nil {
			return nil, nil, err
		}
		if !keyModelFenceHashPattern.MatchString(fence.CapabilityHash) || fence.DispatchRevision < 1 || strings.TrimSpace(fence.OwnerID) == "" {
			return nil, nil, errors.New("key_model_fence 无效")
		}
		return nil, &fence, nil
	}
	source, err := ParseProbeOutboxSourceFence(raw)
	return source, nil, err
}

func (s *Store) loadProbeOutcome(ctx context.Context, requestID string) (*Outcome, error) {
	var payload []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM juhe_jobs.account_health_outcomes WHERE request_id=$1`, requestID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var outcome Outcome
	if err := json.Unmarshal(payload, &outcome); err != nil {
		return nil, fmt.Errorf("解码 account-health outcome 失败: %w", err)
	}
	return &outcome, nil
}

// settleProbeKeyModelFence runs after the persisted outcome and before outbox
// completion; a retry reads the same immutable result instead of probing again.
func (r *Runner) settleProbeKeyModelFence(ctx context.Context, lease OwnerLease, row ProbeOutboxRow) error {
	if r.probeDrain.SettleKeyModelFence == nil {
		return nil // standalone has no shared Redis state
	}
	var valid bool
	err := r.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM juhe_jobs.account_health_owner_leases WHERE lease_key='account-health-owner' AND owner_id=$1 AND fence_token=$2 AND lease_until > $3)`, lease.OwnerID, lease.FenceToken, time.Now().UTC()).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrOwnerLeaseLost
	}
	outcome, err := r.store.loadProbeOutcome(ctx, row.RequestID)
	if err != nil {
		return err
	}
	fence := *row.KeyModelFence
	configRevision, dispatchRevision, inputVersion, eligible, err := r.probeDrain.Boundary.CurrentProbeInput(ctx, row.AccountID)
	if err != nil {
		return err
	}
	decision := keyModelFenceDecision(outcome, row, eligible, configRevision, dispatchRevision, inputVersion)
	if decision == "failure" {
		return nil
	}
	return r.probeDrain.SettleKeyModelFence(ctx, fence, decision == "clear")
}

func keyModelFenceDecision(outcome *Outcome, row ProbeOutboxRow, eligible bool, configRevision, dispatchRevision, inputVersion int64) string {
	if eligible && outcome != nil && outcome.AccountID == row.AccountID && outcome.InputVersion == inputVersion && outcome.ConfigRevision == configRevision && outcome.DispatchRevision == dispatchRevision && outcome.KeyModelFence != nil && *outcome.KeyModelFence == *row.KeyModelFence && outcome.DispatchRevision == row.KeyModelFence.DispatchRevision && outcome.StateApplied != nil && *outcome.StateApplied {
		switch outcome.Outcome {
		case exactkeyprobe.OutcomeSuccess:
			return "clear"
		case exactkeyprobe.OutcomeHTTPFailure, exactkeyprobe.OutcomeUpstreamFailed:
			return "failure"
		}
	}
	return "unknown"
}

// Unknown never extends a lease on retry; owner comparison prevents an old
// result from modifying a newer foreground wave.
var settleKeyModelFenceScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if not current or current ~= ARGV[1] then return 0 end
if ARGV[2] == 'clear' then return redis.call('DEL', KEYS[1]) end
local ttl = redis.call('PTTL', KEYS[1])
if ttl > 10000 then redis.call('PEXPIRE', KEYS[1], 10000) end
return 1
`)

func NewKeyModelFenceSettler(client redis.UniversalClient, prefix string) func(context.Context, KeyModelFence, bool) error {
	return func(ctx context.Context, fence KeyModelFence, clear bool) error {
		action := "unknown"
		if clear {
			action = "clear"
		}
		return settleKeyModelFenceScript.Run(ctx, client, []string{prefix + ":mainProbeFence:" + fence.CapabilityHash}, fence.OwnerID, action).Err()
	}
}
