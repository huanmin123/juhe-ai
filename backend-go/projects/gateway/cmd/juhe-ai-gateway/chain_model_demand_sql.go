package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/huanminabc/juhe-ai/backend-go-platform/modeldemand"
)

// The input is the authenticated routing intersection, never a model catalog.
// Read current permission, both configuration fences and the exact path in one
// statement. In particular, a disabled or stale binding is not an isolation.
const demandPathsSQL = `
WITH ` + modeldemand.AllowedGroupSQL + `, paths AS (
 SELECT a.id,s.id AS source_id,s.config_revision,s.background_probe_enabled,h.status,
        h.last_success_at,h.last_failure_at,h.final_upstream_model,h.reason_code,
        CASE WHEN h.status='isolated' THEN encode(sha256(convert_to(jsonb_build_array(
            s.id,s.credential_fingerprint,s.proxy_pool_id,
            (SELECT jsonb_agg(jsonb_build_array(c.connection_preset_code,c.base_url) ORDER BY c.connection_preset_code)
             FROM juhe_business.account_connections c
             JOIN juhe_business.account_endpoint_modes em ON em.connection_id=c.id AND em.endpoint_mode=x.mode
             WHERE c.account_id=s.id AND c.enabled=1)
        )::text,'UTF8')),'hex') ELSE '' END AS path_identity
 ` + modeldemand.AllowedPathSQL + `
)
`

type demandFact struct {
	id, status, identity string
	enabled              bool
	revision             int64
	success              sql.NullTime
}

func (r *chainDemandRound) pathArgs(req modeldemand.Request) ([]any, error) {
	payload, err := json.Marshal(req.Candidates)
	if err != nil {
		return nil, err
	}
	return []any{string(payload), req.GroupID, req.Model, req.Family, r.routeGroupID, r.apiKeyID, r.systemAccountID}, nil
}

func (r *chainDemandRound) readPaths(ctx context.Context, req *modeldemand.Request) error {
	args, err := r.pathArgs(*req)
	if err != nil {
		return err
	}
	rows, err := r.service.db.QueryContext(ctx, demandPathsSQL+`
 SELECT id,COALESCE(status,''),background_probe_enabled=1,last_success_at,config_revision,path_identity FROM paths ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var facts []demandFact
	for rows.Next() {
		var f demandFact
		if err := rows.Scan(&f.id, &f.status, &f.enabled, &f.success, &f.revision, &f.identity); err != nil {
			return err
		}
		facts = append(facts, f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	r.selectSources(req, facts)
	return nil
}

func (r *chainDemandRound) selectSources(req *modeldemand.Request, facts []demandFact) {
	req.Healthy = nil
	req.Candidates = nil
	req.WatchOnly = nil
	healthy := make(map[string]bool)
	for _, f := range facts {
		p := r.paths[f.id]
		c := p.candidate
		c.SourceConfigRevision = f.revision
		c.PathIdentity = f.identity
		if p.group != req.GroupID || c.SourceID == "" {
			continue
		}
		if f.success.Valid {
			c.LastSuccessAt = f.success.Time
		}
		switch f.status {
		case "normal":
			if !healthy[c.SourceID] && f.success.Valid {
				healthy[c.SourceID] = true
				req.Healthy = append(req.Healthy, c)
			}
			if f.success.Valid {
				continue
			}
		case "isolated":
			if f.enabled && !p.disabled {
				req.Candidates = append(req.Candidates, c)
				continue
			}
		}
		if !req.Emergency {
			req.WatchOnly = append(req.WatchOnly, c)
		}
	}
	// Authorized copies may have different local names, but one credential
	// cannot provide its own spare.
	out := req.Candidates[:0]
	for _, c := range req.Candidates {
		if !healthy[c.SourceID] {
			healthy[c.SourceID] = true
			out = append(out, c)
		}
	}
	req.Candidates = out
	watch := req.WatchOnly[:0]
	for _, c := range req.WatchOnly {
		if !healthy[c.SourceID] {
			healthy[c.SourceID] = true
			watch = append(watch, c)
		}
	}
	req.WatchOnly = watch
}

// B must have worked before and map to a distinct upstream model. A success
// on any other model since A failed already supplies the counter-evidence.
func (r *chainDemandRound) crossCheck(ctx context.Context, path demandPath) error {
	req := r.request(path.group)
	req.Candidates = []modeldemand.Candidate{path.candidate}
	args, err := r.pathArgs(req)
	if err != nil {
		return err
	}
	c := &req.Candidates[0]
	err = r.service.db.QueryRowContext(ctx, demandPathsSQL+`
 SELECT p.config_revision,p.final_upstream_model,p.last_failure_at,b.client_model,b.client_endpoint_family,
        b.final_upstream_model,b.upstream_endpoint_mode,b.last_success_at
 FROM paths p JOIN juhe_business.account_model_health_states b
 ON b.account_id=p.source_id AND b.config_revision=p.config_revision
 WHERE p.status='isolated' AND p.background_probe_enabled=1 AND p.last_failure_at IS NOT NULL
 AND p.reason_code='business_upstream_transport_failure'
 AND b.status='normal' AND b.last_success_at IS NOT NULL AND b.final_upstream_model<>p.final_upstream_model
 AND NOT EXISTS (SELECT 1 FROM juhe_business.model_quality_targets qt
   WHERE qt.account_id=p.source_id AND qt.model=b.client_model AND qt.protocol=regexp_replace(b.client_endpoint_family,'^stream_','') AND qt.enforced=1)
 AND NOT EXISTS (SELECT 1 FROM juhe_business.account_model_health_states counter
   WHERE counter.account_id=p.source_id AND counter.config_revision=p.config_revision
     AND counter.final_upstream_model<>p.final_upstream_model AND counter.last_success_at>=p.last_failure_at)
 ORDER BY b.last_success_at DESC,b.client_model,b.client_endpoint_family,b.upstream_endpoint_mode LIMIT 1`, args...).Scan(
		&c.SourceConfigRevision, &req.CrossSourceModel, &req.FailureAt, &req.Model, &req.Family, &c.UpstreamModel, &c.Mode, &c.LastSuccessAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	req.CrossCheck = true
	return r.service.queue.Assist(ctx, req)
}
