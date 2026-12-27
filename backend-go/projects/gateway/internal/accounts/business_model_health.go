package accounts

import "strings"

// businessHealthAccount returns the owner row for the same statement that
// writes the observation. The shared locks keep edits and revocations from
// slipping between validation and publication, without serializing readers.
func (s *Store) businessHealthAccount(input BusinessModelHealthObservation, accountID string) (string, []any) {
	accounts := s.table("accounts")
	sourceID := strings.TrimSpace(input.SourceAccountID)
	if sourceID == "" || sourceID == accountID {
		query := `SELECT id, config_revision FROM ` + accounts + `
			WHERE id=? AND deleted_at IS NULL AND config_revision=?
			  AND authorization_instance_source_account_id IS NULL`
		args := []any{accountID, input.ExpectedConfigRevision}
		if input.SourceDispatchRevision > 0 {
			query += " AND dispatch_revision=?"
			args = append(args, input.SourceDispatchRevision)
		}
		return query + " FOR SHARE", args
	}
	return `SELECT src.id,src.config_revision
		FROM ` + accounts + ` a
		JOIN ` + accounts + ` src ON src.id=a.authorization_instance_source_account_id
		JOIN ` + s.table("resource_authorizations") + ` auth ON auth.id=a.authorization_instance_authorization_id
		 AND auth.resource_type='account' AND auth.resource_id=src.id AND auth.scope='use'
		 AND auth.resource_owner_system_account_id=src.system_account_id AND auth.grantee_system_account_id=a.system_account_id
		JOIN ` + s.table("resource_authorization_sources") + ` origin ON origin.authorization_id=auth.id
		 AND origin.source_type=auth.effective_source_type
		 AND (origin.source_type='manual' OR (origin.source_type='team' AND origin.source_team_id=auth.effective_source_team_id))
		JOIN ` + s.table("resource_authorization_grants") + ` parent ON parent.id=origin.grant_id
		 AND parent.resource_type='account' AND parent.resource_id=src.id AND parent.resource_owner_system_account_id=src.system_account_id
		WHERE a.id=? AND a.config_revision=? AND src.id=? AND src.config_revision=? AND src.dispatch_revision=?
		 AND src.authorization_instance_source_account_id IS NULL AND a.deleted_at IS NULL AND src.deleted_at IS NULL
		 AND a.status='active' AND src.status='active' AND a.schedulable=1 AND src.schedulable=1
		 AND (a.account_expires_at IS NULL OR a.account_expires_at::timestamptz>CURRENT_TIMESTAMP)
		 AND (src.account_expires_at IS NULL OR src.account_expires_at::timestamptz>CURRENT_TIMESTAMP)
		 AND auth.id=? AND auth.status='active' AND auth.grantee_paused_at IS NULL
		 AND (auth.expires_at IS NULL OR auth.expires_at::timestamptz>CURRENT_TIMESTAMP)
		 AND origin.status='active' AND parent.status='active'
		 AND (parent.expires_at IS NULL OR parent.expires_at::timestamptz>CURRENT_TIMESTAMP)
		LIMIT 1 FOR SHARE OF a,src,auth,origin,parent`,
		[]any{accountID, input.ExpectedConfigRevision, sourceID, input.SourceConfigRevision, input.SourceDispatchRevision, input.AuthorizationID}
}
