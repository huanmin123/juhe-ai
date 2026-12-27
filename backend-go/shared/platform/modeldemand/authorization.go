package modeldemand

const activeAuthorizationsSQL = `active_authorizations AS NOT MATERIALIZED (
 SELECT auth.* FROM juhe_business.resource_authorizations auth
 WHERE auth.status='active' AND (NULLIF(auth.expires_at,'') IS NULL OR auth.expires_at::timestamptz>CURRENT_TIMESTAMP)
 AND EXISTS (
   SELECT 1 FROM juhe_business.resource_authorization_sources s
   JOIN juhe_business.resource_authorization_grants parent ON parent.id=s.grant_id
   WHERE s.authorization_id=auth.id AND s.status='active' AND parent.status='active'
     AND (NULLIF(parent.expires_at,'') IS NULL OR parent.expires_at::timestamptz>CURRENT_TIMESTAMP)
     AND s.source_type=auth.effective_source_type AND (s.source_type='manual' OR s.source_team_id=auth.effective_source_team_id))
)`

// AllowedGroupSQL is shared by gateway nomination and pre-dispatch rechecks.
// Both bind $2 to the ordinary group, $5 to the original route group, $6 to
// the API key id and $7 to its owner. Never persist the API key itself.
// Recheck the actual member independently: its claim or grant may have
// disappeared while the original route group's authorization is still active.
const AllowedGroupSQL = activeAuthorizationsSQL + `, claimed_groups AS NOT MATERIALIZED (
 SELECT ag.resource_id AS group_id FROM active_authorizations ag
 JOIN juhe_business.group_authorization_settings gs
   ON gs.authorization_id=ag.id AND gs.system_account_id=$7 AND gs.group_id=ag.resource_id
 WHERE ag.resource_type='group' AND ag.grantee_system_account_id=$7
), allowed_group AS (
 SELECT g.id,g.system_account_id FROM juhe_business.groups g
 JOIN juhe_business.groups target ON target.id=$5 AND target.enabled=1
 JOIN juhe_business.api_keys k ON k.id=$6 AND k.system_account_id=$7 AND k.status='active'
 JOIN juhe_business.system_accounts owner ON owner.id=k.system_account_id AND owner.status='active'
 JOIN juhe_business.route_strategies rs ON rs.id=k.route_strategy_id AND rs.system_account_id=k.system_account_id AND rs.status='active'
 JOIN juhe_business.route_strategy_groups rg ON rg.route_strategy_id=rs.id AND rg.group_id=target.id AND rg.status='active'
 WHERE g.id=$2 AND g.enabled=1 AND g.group_kind='standard'
 AND (k.expires_at IS NULL OR k.expires_at::timestamptz>CURRENT_TIMESTAMP)
 AND COALESCE(k.availability_schedule_gate,1)=1
 AND (target.id=g.id OR EXISTS (
   SELECT 1 FROM juhe_business.super_group_members m
   WHERE m.super_group_id=target.id AND m.member_group_id=g.id AND m.enabled=1))
 AND (target.system_account_id=k.system_account_id OR EXISTS (
   SELECT 1 FROM claimed_groups WHERE group_id=target.id))
 AND (g.id=target.id OR g.system_account_id=k.system_account_id OR EXISTS (
   SELECT 1 FROM claimed_groups WHERE group_id=g.id))
)`

// AllowedPathSQL expands the gateway's prefiltered $1 candidate JSON and
// applies membership, authorization, revision and quality gates for the $3
// model and $4 family. A missing exact health row is an unknown path.
const AllowedPathSQL = `
FROM (
    SELECT $3::text model, $4::text family, ` + pathColumnsSQL + authorizedPathSQL + `
  AND NOT EXISTS (SELECT 1 FROM juhe_business.model_quality_targets qt
      WHERE qt.account_id=s.id AND qt.model=$3 AND qt.protocol=regexp_replace($4,'^stream_','') AND qt.enforced=1)
  AND a.status='active' AND s.status='active' AND a.schedulable=1 AND s.schedulable=1
  AND COALESCE(a.availability_schedule_gate,1)=1 AND COALESCE(s.availability_schedule_gate,1)=1
  AND (a.account_expires_at IS NULL OR a.account_expires_at::timestamptz>now())
  AND (s.account_expires_at IS NULL OR s.account_expires_at::timestamptz>now())
  AND (a.cooldown_until IS NULL OR a.cooldown_until::timestamptz<=now())
  AND (s.cooldown_until IS NULL OR s.cooldown_until::timestamptz<=now())`

const pathColumnsSQL = `c->>'AccountID' account_id, c->>'SourceID' source_id,
        c->>'Mode' mode, c->>'UpstreamModel' upstream,
        (c->>'ConfigRevision')::bigint config_revision,
        COALESCE((c->>'SourceConfigRevision')::bigint,0) source_revision,
        (c->>'DispatchRevision')::bigint dispatch_revision
    FROM jsonb_array_elements($1::jsonb) c
) x
`

// The group owner may inspect recovery outcomes only while this exact
// binding, source and effective authorization are still valid.
const authorizedPathSQL = `JOIN allowed_group g ON g.id=$2
JOIN juhe_business.group_accounts ga ON ga.group_id=g.id AND ga.account_id=x.account_id AND ga.enabled=1
JOIN juhe_business.accounts a ON a.id=x.account_id AND a.system_account_id=ga.system_account_id
    AND a.config_revision=x.config_revision
JOIN juhe_business.accounts s ON s.id=x.source_id AND s.dispatch_revision=x.dispatch_revision
    AND (x.source_revision=0 OR x.source_revision=s.config_revision)
    AND s.id=COALESCE(a.authorization_instance_source_account_id,a.id)
    AND s.authorization_instance_source_account_id IS NULL
LEFT JOIN juhe_business.account_model_health_states h ON h.account_id=s.id AND h.config_revision=s.config_revision
    AND h.client_model=x.model AND h.client_endpoint_family=x.family
    AND h.final_upstream_model=x.upstream AND h.upstream_endpoint_mode=x.mode
WHERE a.deleted_at IS NULL AND s.deleted_at IS NULL AND a.capability_domain='chat' AND s.capability_domain='chat'
  AND (a.id=s.id OR EXISTS (
      SELECT 1 FROM active_authorizations r
      WHERE r.id=ga.account_authorization_id AND r.id=a.authorization_instance_authorization_id
        AND r.resource_type='account' AND r.resource_id=s.id
        AND r.resource_owner_system_account_id=s.system_account_id AND r.grantee_system_account_id=a.system_account_id
        AND r.scope='use' AND r.grantee_paused_at IS NULL))
  AND (g.system_account_id=a.system_account_id OR EXISTS (
      SELECT 1 FROM active_authorizations r
      WHERE r.resource_type='group' AND r.resource_id=g.id
        AND r.resource_owner_system_account_id=g.system_account_id AND r.grantee_system_account_id=a.system_account_id
        AND r.scope='use' AND r.grantee_paused_at IS NULL))`
