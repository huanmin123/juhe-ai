package modeldemand

// AllowedGroupSQL is shared by gateway nomination and pre-dispatch rechecks.
// Both bind $2 to the ordinary group, $5 to the original route group, $6 to
// the API key id and $7 to its owner. Never persist the API key itself.
const AllowedGroupSQL = `active_authorizations AS NOT MATERIALIZED (
 SELECT auth.* FROM juhe_business.resource_authorizations auth
 WHERE auth.status='active' AND (NULLIF(auth.expires_at,'') IS NULL OR auth.expires_at::timestamptz>CURRENT_TIMESTAMP)
 AND EXISTS (
   SELECT 1 FROM juhe_business.resource_authorization_sources s
   JOIN juhe_business.resource_authorization_grants parent ON parent.id=s.grant_id
   WHERE s.authorization_id=auth.id AND s.status='active' AND parent.status='active'
     AND (NULLIF(parent.expires_at,'') IS NULL OR parent.expires_at::timestamptz>CURRENT_TIMESTAMP)
     AND s.source_type=auth.effective_source_type AND (s.source_type='manual' OR s.source_team_id=auth.effective_source_team_id))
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
   SELECT 1 FROM active_authorizations ag
   JOIN juhe_business.group_authorization_settings gs ON gs.authorization_id=ag.id AND gs.system_account_id=k.system_account_id AND gs.group_id=target.id
   WHERE ag.resource_type='group' AND ag.resource_id=target.id AND ag.grantee_system_account_id=k.system_account_id))
)`
