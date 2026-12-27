package modeldemand

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// Simulate permission changes after a request has already selected member g.
// The caller still has the same API key, route and super-group membership.
func TestDemandGroupAuthorizationRecheck(t *testing.T) {
	db := pgtestkit.New(t)
	_, err := db.Exec(`CREATE SCHEMA IF NOT EXISTS juhe_business;
CREATE TABLE juhe_business.resource_authorizations(id text, resource_type text, resource_id text,
    grantee_system_account_id text, status text, expires_at text, effective_source_type text, effective_source_team_id text);
CREATE TABLE juhe_business.resource_authorization_sources(authorization_id text, grant_id text, status text, source_type text, source_team_id text);
CREATE TABLE juhe_business.resource_authorization_grants(id text, status text, expires_at text);
CREATE TABLE juhe_business.group_authorization_settings(authorization_id text, group_id text, system_account_id text);
CREATE TABLE juhe_business.groups(id text, system_account_id text, enabled int, group_kind text);
CREATE TABLE juhe_business.super_group_members(super_group_id text, member_group_id text, enabled int);
CREATE TABLE juhe_business.system_accounts(id text, status text);
CREATE TABLE juhe_business.api_keys(id text, system_account_id text, status text, route_strategy_id text, expires_at text, availability_schedule_gate int);
CREATE TABLE juhe_business.route_strategies(id text, system_account_id text, status text);
CREATE TABLE juhe_business.route_strategy_groups(route_strategy_id text, group_id text, status text);
INSERT INTO juhe_business.groups VALUES ('g','owner',1,'standard'), ('s','owner',1,'super');
INSERT INTO juhe_business.super_group_members VALUES ('s','g',1);
INSERT INTO juhe_business.system_accounts VALUES ('owner','active'), ('user','active');
INSERT INTO juhe_business.api_keys VALUES ('ko','owner','active','ro',NULL,1), ('ku','user','active','ru',NULL,1);
INSERT INTO juhe_business.route_strategies VALUES ('ro','owner','active'), ('ru','user','active');
INSERT INTO juhe_business.route_strategy_groups VALUES ('ro','s','active'), ('ru','s','active'), ('ru','g','active');
INSERT INTO juhe_business.resource_authorizations VALUES
    ('as','group','s','user','active',NULL,'manual',NULL), ('ag','group','g','user','active',NULL,'team','t');
INSERT INTO juhe_business.resource_authorization_sources VALUES ('as','ps','active','manual',NULL), ('ag','pg','active','team','t');
INSERT INTO juhe_business.resource_authorization_grants VALUES ('ps','active',NULL), ('pg','active',NULL);
INSERT INTO juhe_business.group_authorization_settings VALUES ('as','s','user'), ('ag','g','user');`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, change  string
		super, direct bool
	}{
		{"both_claimed", "", true, true},
		{"member_revoked", "UPDATE juhe_business.resource_authorizations SET status='revoked' WHERE id='ag'", false, false},
		{"member_claim_missing", "DELETE FROM juhe_business.group_authorization_settings WHERE group_id='g'", false, false},
		{"member_grant_revoked", "UPDATE juhe_business.resource_authorization_grants SET status='revoked' WHERE id='pg'", false, false},
		{"member_source_changed", "UPDATE juhe_business.resource_authorization_sources SET source_team_id='other' WHERE authorization_id='ag'", false, false},
		{"route_claim_missing", "DELETE FROM juhe_business.group_authorization_settings WHERE group_id='s'", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if tc.change != "" {
				if _, err := tx.Exec(tc.change); err != nil {
					t.Fatal(err)
				}
			}
			check := func(route, key, caller string, want bool) {
				t.Helper()
				var allowed bool
				// Keep the shared permission predicate's parameter order.
				err := tx.QueryRow(`WITH `+AllowedGroupSQL+`
					SELECT EXISTS(SELECT 1 FROM allowed_group)
					FROM (VALUES ($1::jsonb, $3::text, $4::text)) AS input`,
					"[]", "g", "m", "responses", route, key, caller).Scan(&allowed)
				if err != nil || allowed != want {
					t.Errorf("route=%s caller=%s allowed=%v want=%v err=%v", route, caller, allowed, want, err)
				}
			}
			check("s", "ku", "user", tc.super)
			check("g", "ku", "user", tc.direct)
			check("s", "ko", "owner", true)
		})
	}
}
