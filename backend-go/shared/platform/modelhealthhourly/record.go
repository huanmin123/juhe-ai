// Package modelhealthhourly records one compact health observation per path
// and statistics hour. Callers must fence stale and canceled results first.
package modelhealthhourly

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Fact struct {
	AccountID, ClientModel, ClientEndpointFamily string
	FinalUpstreamModel, UpstreamEndpointMode     string
	ObservedAt, Status, ReasonCode, Reason       string
}

const insertFact = `
INSERT INTO juhe_business.account_model_health_hourly AS h
    (account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode,
     stat_hour, last_checked_at, check_status, last_success_at, reason_code, reason)
SELECT account_id, client_model, client_endpoint_family, final_upstream_model, upstream_endpoint_mode,
    to_char(observed_at AT TIME ZONE COALESCE((
        SELECT value_json::jsonb #>> '{}' FROM juhe_business.system_settings
        WHERE system_account_id = 'sys_admin' AND key = 'usageStatsTimezone'
    ), 'UTC'), 'YYYY-MM-DD"T"HH24'),
    CASE WHEN check_status IS NOT NULL THEN observed_at END, check_status,
    CASE WHEN check_status IS DISTINCT FROM 'failure' THEN observed_at END,
    CASE WHEN check_status = 'failure' THEN NULLIF(reason_code, '') END,
    CASE WHEN check_status = 'failure' THEN NULLIF(reason, '') END
FROM evidence WHERE true
ON CONFLICT (account_id, client_model, stat_hour, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)
DO UPDATE SET last_success_at = GREATEST(h.last_success_at, EXCLUDED.last_success_at)`

// WithBusinessSuccess wraps the revision-guarded state upsert. RETURNING
// preserves RowsAffected even when the current revision rejected the result.
func WithBusinessSuccess(stateUpsert string) string {
	return `WITH evidence AS (` + stateUpsert + `
    RETURNING account_id, client_model, client_endpoint_family, final_upstream_model,
        upstream_endpoint_mode, last_success_at AS observed_at,
        NULL::text AS check_status, NULL::text AS reason_code, NULL::text AS reason
)` + insertFact
}

// Record participates in the existing state transaction. Late successes
// can advance the success watermark without replacing a later failed check.
func Record(ctx context.Context, tx *sql.Tx, fact Fact) error {
	if tx == nil || fact.AccountID == "" || fact.ClientModel == "" || fact.ClientEndpointFamily == "" ||
		fact.FinalUpstreamModel == "" || fact.UpstreamEndpointMode == "" {
		return errors.New("模型小时证据缺少事务或精确路径")
	}
	at, err := time.Parse(time.RFC3339Nano, fact.ObservedAt)
	if err != nil {
		return err
	}
	var status any
	switch fact.Status {
	case "available":
		status = "success"
	case "unavailable":
		status = "failure"
	case "usage_success":
	default:
		return errors.New("无效的模型小时证据类型")
	}
	const newer = `EXCLUDED.last_checked_at IS NOT NULL AND
		(h.last_checked_at IS NULL OR EXCLUDED.last_checked_at > h.last_checked_at OR
		(EXCLUDED.last_checked_at = h.last_checked_at AND EXCLUDED.check_status = 'failure'))`
	const query = `WITH evidence AS (
        SELECT $1::text AS account_id, $2::text AS client_model, $3::text AS client_endpoint_family,
            $4::text AS final_upstream_model, $5::text AS upstream_endpoint_mode, $6::timestamptz AS observed_at,
            $7::text AS check_status, $8::text AS reason_code, $9::text AS reason
    )` + insertFact + `,
        last_checked_at = GREATEST(h.last_checked_at, EXCLUDED.last_checked_at),
        check_status = CASE WHEN ` + newer + ` THEN EXCLUDED.check_status ELSE h.check_status END,
        reason_code = CASE WHEN ` + newer + ` THEN EXCLUDED.reason_code ELSE h.reason_code END,
        reason = CASE WHEN ` + newer + ` THEN EXCLUDED.reason ELSE h.reason END`
	_, err = tx.ExecContext(ctx, query, fact.AccountID, fact.ClientModel, fact.ClientEndpointFamily,
		fact.FinalUpstreamModel, fact.UpstreamEndpointMode, at, status, fact.ReasonCode, fact.Reason)
	return err
}
