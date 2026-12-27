package modeldemand

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/huanminabc/juhe-ai/backend-go-platform/accountcapacity"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

const recoveryHealthSQL = `WITH ` + activeAuthorizationsSQL + `,
allowed_group AS (
    SELECT id,system_account_id FROM juhe_business.groups WHERE id=$2 AND group_kind='standard'
)
SELECT x.idx,h.status='isolated' OR COALESCE(h.last_failure_at>x.previous_failure,false)
FROM (
    SELECT c->>'Model' model,c->>'Family' family,(c->>'Index')::int idx,
        (c->>'LastFailureAt')::timestamptz previous_failure, ` + pathColumnsSQL + authorizedPathSQL + `
  AND h.last_success_at IS NOT NULL`

// RefreshHealth projects receipts of this group's own successful demand probes
// only. A changed source, authorization or configuration hides the old receipt.
// Use the failure timestamp observed before dispatch instead of comparing the
// database clock with the Redis clock (including immediate re-isolation).
func (g *GroupSnapshot) RefreshHealth(ctx context.Context, db *sql.DB, groupID string) error {
	if len(g.receipts) == 0 {
		return nil
	}
	if groupID == "" || groupID != g.groupID || db == nil {
		return errors.New("model demand: invalid ledger scope")
	}
	type lookup struct {
		Candidate
		Model, Family string
		Index         int
	}
	var paths []lookup
	for i, t := range g.Targets {
		encoded, ok := g.receipts[digest(t.Model, t.Family)]
		if !ok {
			continue
		}
		var c Candidate
		if err := json.Unmarshal([]byte(encoded), &c); err != nil {
			return err
		}
		paths = append(paths, lookup{c, t.Model, t.Family, i})
	}
	if len(paths) == 0 {
		return nil
	}
	payload, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, recoveryHealthSQL, string(payload), groupID)
	if err != nil {
		return err
	}
	defer rows.Close()
	confirmed := make(map[int]bool, len(paths))
	for rows.Next() {
		var idx int
		var isolated bool
		if err := rows.Scan(&idx, &isolated); err != nil {
			return err
		}
		confirmed[idx] = isolated
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range paths {
		t := &g.Targets[p.Index]
		if isolated, ok := confirmed[p.Index]; ok {
			t.Reisolated = &isolated
		} else {
			t.LastRecovery, t.RecoveredAtMs, t.Reisolated = "", 0, nil
		}
	}
	return nil
}

func (s *Store) KeyModelNamespace() string {
	return rediscfg.DomainNamespace(s.baseNamespace, rediscfg.DomainKeyModel)
}

type BlockedPath struct {
	SourceID, StateKey, BackoffKey string
}

// BlockedReason is a read-only diagnostic for a deferred reservation. Wait for
// all alternative choices to fail before doing this single pipelined read.
// It never grants permission or advances a probe.
func (s *Store) BlockedReason(ctx context.Context, paths []BlockedPath) (string, error) {
	if len(paths) == 0 {
		return "blocked", nil
	}
	keys := accountcapacity.NewKeys("", rediscfg.DomainNamespace(s.baseNamespace, rediscfg.DomainConcurrency), "")
	p := s.redis.Pipeline()
	now := p.Time(ctx)
	type observations struct {
		capacity, state *redis.StringCmd
		backoff         *redis.IntCmd
	}
	checks := make([]observations, 0, len(paths))
	for _, path := range paths {
		checks = append(checks, observations{
			p.Get(ctx, keys.Account(path.SourceID)+":probe"), p.Get(ctx, path.StateKey), p.Exists(ctx, path.BackoffKey),
		})
	}
	if _, err := p.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return "", err
	}
	if err := now.Err(); err != nil {
		return "", err
	}
	reason := "blocked"
	for _, check := range checks {
		for _, cmd := range []redis.Cmder{check.capacity, check.state, check.backoff} {
			if err := cmd.Err(); err != nil && !errors.Is(err, redis.Nil) {
				return "", err
			}
		}
		if check.capacity.Val() == "cooldown" {
			reason = "cooldown"
			continue
		}
		var state struct {
			Phase     string `json:"phase"`
			RetryAtMs int64  `json:"retryAtMs"`
		}
		if raw := check.state.Val(); raw != "" {
			if err := json.Unmarshal([]byte(raw), &state); err != nil {
				return "", err
			}
		}
		if reason == "blocked" && (check.backoff.Val() > 0 || (state.Phase == "OPEN" || state.Phase == "RECOVERING") && state.RetryAtMs > now.Val().UnixMilli()) {
			reason = "backoff"
		}
	}
	return reason, nil
}
