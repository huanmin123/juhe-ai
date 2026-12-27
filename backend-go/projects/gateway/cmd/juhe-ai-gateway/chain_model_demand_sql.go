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
 SELECT a.id,src.id AS source_id,src.config_revision,src.background_probe_enabled,h.status,
        h.last_success_at,h.last_failure_at,h.final_upstream_model,h.reason_code
 FROM jsonb_to_recordset($1::jsonb) p("AccountID" text,"SourceID" text,"UpstreamModel" text,"Mode" text,"ConfigRevision" bigint,"DispatchRevision" bigint,"SourceConfigRevision" bigint)
 JOIN juhe_business.group_accounts ga ON ga.account_id=p."AccountID" AND ga.enabled=1
 JOIN allowed_group g ON g.id=ga.group_id
 JOIN juhe_business.accounts a ON a.id=ga.account_id AND a.config_revision=p."ConfigRevision"
 JOIN juhe_business.accounts src ON src.id=COALESCE(NULLIF(a.authorization_instance_source_account_id,''),a.id)
  AND src.id=p."SourceID" AND src.dispatch_revision=p."DispatchRevision"
  AND (COALESCE(p."SourceConfigRevision",0)=0 OR src.config_revision=p."SourceConfigRevision")
 JOIN juhe_business.account_model_health_states h ON h.account_id=src.id AND h.config_revision=src.config_revision
  AND h.client_model=$3 AND h.client_endpoint_family=$4 AND h.final_upstream_model=p."UpstreamModel" AND h.upstream_endpoint_mode=p."Mode"
 WHERE a.deleted_at IS NULL AND src.deleted_at IS NULL
 AND a.status='active' AND a.schedulable=1 AND src.status='active' AND src.schedulable=1
 AND COALESCE(a.availability_schedule_gate,1)=1 AND COALESCE(src.availability_schedule_gate,1)=1
 AND (a.account_expires_at IS NULL OR a.account_expires_at::timestamptz>CURRENT_TIMESTAMP)
 AND (src.account_expires_at IS NULL OR src.account_expires_at::timestamptz>CURRENT_TIMESTAMP)
 AND (a.cooldown_until IS NULL OR a.cooldown_until::timestamptz<=CURRENT_TIMESTAMP)
 AND (src.cooldown_until IS NULL OR src.cooldown_until::timestamptz<=CURRENT_TIMESTAMP)
 AND (a.authorization_instance_source_account_id IS NULL OR EXISTS (
   SELECT 1 FROM active_authorizations grant_row
   WHERE grant_row.id=a.authorization_instance_authorization_id AND grant_row.resource_type='account' AND grant_row.resource_id=src.id
    AND grant_row.grantee_system_account_id=a.system_account_id
    AND (ga.account_authorization_id IS NULL OR ga.account_authorization_id=grant_row.id)))
 AND (a.system_account_id=g.system_account_id OR EXISTS (
   SELECT 1 FROM active_authorizations ga_auth
   WHERE ga_auth.id=ga.account_authorization_id AND ga_auth.resource_type='account' AND ga_auth.resource_id=src.id
    AND ga_auth.grantee_system_account_id=g.system_account_id))
 AND NOT EXISTS (SELECT 1 FROM juhe_business.model_quality_targets qt
   WHERE qt.account_id=src.id AND qt.model=h.client_model AND qt.protocol=h.client_endpoint_family AND qt.enforced=1)
)
`

type demandFact struct {
	id, status string
	enabled    bool
	revision   int64
	success    sql.NullTime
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
 SELECT id,status,background_probe_enabled=1,last_success_at,config_revision FROM paths ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var facts []demandFact
	for rows.Next() {
		var f demandFact
		if err := rows.Scan(&f.id, &f.status, &f.enabled, &f.success, &f.revision); err != nil {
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
	healthy := make(map[string]bool)
	for _, f := range facts {
		p := r.paths[f.id]
		c := p.candidate
		c.SourceConfigRevision = f.revision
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
		case "isolated":
			if f.enabled && !p.disabled {
				req.Candidates = append(req.Candidates, c)
			}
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
   WHERE qt.account_id=p.source_id AND qt.model=b.client_model AND qt.protocol=b.client_endpoint_family AND qt.enforced=1)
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
