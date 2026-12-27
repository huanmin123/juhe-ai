package keymodelrecovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
)

// Re-read only members of the actual eligible route. A group edit, revoked
// resource authorization or changed config must not redirect a nomination.
// Count healthy paths even if the owner disabled background verification.
const demandPathsSQL = `
WITH ` + modeldemand.AllowedGroupSQL + `
SELECT s.id,s.config_revision,h.last_failure_at,
    CASE WHEN h.status='normal' AND h.last_success_at IS NULL THEN '' ELSE COALESCE(h.status,'') END,
    a.background_probe_enabled=1 AND s.background_probe_enabled=1,
    h.retry_eligible_at IS NOT NULL AND h.retry_eligible_at>now(), h.retry_eligible_at,
    CASE WHEN $8::text='' THEN true ELSE
        h.status IS NOT DISTINCT FROM 'normal' AND h.last_success_at IS NOT NULL
        AND h.last_checked_at IS NOT NULL AND h.last_checked_at<$9::timestamptz AND x.upstream<>$8
        AND EXISTS (SELECT 1 FROM juhe_business.account_model_health_states bad
            WHERE bad.account_id=s.id AND bad.config_revision=s.config_revision
              AND bad.final_upstream_model=$8 AND bad.status='isolated' AND bad.last_failure_at=$9::timestamptz)
        AND NOT EXISTS (SELECT 1 FROM juhe_business.account_model_health_states good
            WHERE good.account_id=s.id AND good.config_revision=s.config_revision
              AND good.final_upstream_model<>$8 AND good.last_success_at>=$9::timestamptz)
    END,
    CASE WHEN $10::boolean THEN EXISTS (
        SELECT 1 FROM juhe_business.account_model_health_states prev
        WHERE prev.account_id=s.id AND prev.config_revision=s.config_revision
          AND prev.last_success_at IS NOT NULL
    ) ELSE false END
` + modeldemand.AllowedPathSQL

type demandPath struct {
	status                                      string
	sourceConfigRevision                        int64
	failureAt, retryAt                          sql.NullTime
	enabled, backoff, crossAllowed, sourceReady bool
}

type demandReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadDemandPaths(ctx context.Context, db demandReader, req modeldemand.Request) (map[string]demandPath, error) {
	all := append(append([]modeldemand.Candidate{}, req.Candidates...), req.Healthy...)
	all = append(all, req.WatchOnly...)
	payload, err := json.Marshal(all)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, demandPathsSQL, string(payload), req.GroupID, req.Model, req.Family,
		req.RouteGroupID, req.APIKeyID, req.SystemAccountID, req.CrossSourceModel, req.FailureAt, req.FirstSource)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paths := make(map[string]demandPath, len(all))
	for rows.Next() {
		var id string
		var path demandPath
		if err := rows.Scan(&id, &path.sourceConfigRevision, &path.failureAt, &path.status, &path.enabled, &path.backoff, &path.retryAt, &path.crossAllowed, &path.sourceReady); err != nil {
			return nil, err
		}
		paths[id] = path
	}
	return paths, rows.Err()
}

func eligibleDemand(l *modeldemand.Lease, paths map[string]demandPath) ([]modeldemand.Candidate, string) {
	req := l.Request
	if !req.Auxiliary {
		healthy := 0
		for _, p := range paths {
			if p.status == "normal" {
				healthy++
			}
			// Newly unknown paths go through foreground first-use controls.
			if req.Emergency && p.status == "" {
				return nil, "stopped"
			}
		}
		if healthy >= 2 || req.Emergency && healthy > 0 {
			return nil, "healthy"
		}
		if !req.Emergency && healthy != 1 {
			return nil, "stopped"
		}
	}
	var out []modeldemand.Candidate
	reason := "no_candidates"
	if len(l.Ordered) == 0 && !req.Emergency && !req.Auxiliary {
		reason = "limit"
	}
	for _, c := range l.Ordered {
		p, ok := paths[c.SourceID]
		if !ok {
			continue
		}
		switch {
		case req.CrossCheck:
			if p.status != "normal" || !p.crossAllowed {
				continue
			}
		case req.Auxiliary:
			if p.sourceReady || p.status == "normal" {
				return nil, "healthy"
			}
			if p.status != "" {
				continue
			}
		default:
			if p.status != "isolated" {
				continue
			}
		}
		if !p.enabled {
			if reason == "no_candidates" {
				reason = "forbidden"
			}
			continue
		}
		if p.backoff {
			reason = "backoff"
			continue
		}
		c.SourceConfigRevision = p.sourceConfigRevision
		if p.failureAt.Valid {
			c.LastFailureAt = p.failureAt.Time
		}
		out = append(out, c)
	}
	return out, reason
}

func stillNeeded(l *modeldemand.Lease, c modeldemand.Candidate, marker time.Time, paths map[string]demandPath) (bool, string) {
	p, exists := paths[c.SourceID]
	if !exists || p.sourceConfigRevision != c.SourceConfigRevision ||
		(!marker.IsZero() && (!p.retryAt.Valid || !marker.Equal(p.retryAt.Time) || !p.backoff)) {
		return false, "stopped"
	}
	if !marker.IsZero() {
		// The claim itself occupies retry_eligible_at. Only ignore our marker.
		p.backoff = false
		paths[c.SourceID] = p
	}
	current := *l
	current.Ordered = []modeldemand.Candidate{c}
	eligible, reason := eligibleDemand(&current, paths)
	return len(eligible) == 1, reason
}
