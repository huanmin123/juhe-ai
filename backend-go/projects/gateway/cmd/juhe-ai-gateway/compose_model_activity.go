package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/accounts"
	effects "github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-platform/rediscfg"
	"github.com/redis/go-redis/v9"
)

const modelActivityUsageSQL = `SELECT u.model,max(u.created_at) FROM juhe_usage.usage_records u
    JOIN juhe_business.accounts a ON a.id=u.account_id AND a.system_account_id=u.system_account_id
    WHERE (a.id=$1 OR a.authorization_instance_source_account_id=$1)
    AND u.traffic_source='gateway' AND u.model IS NOT NULL
    AND u.model = ANY($2::text[]) GROUP BY u.model`

func newModelActivityReader(db *sql.DB, client redis.UniversalClient, namespace string) accounts.ModelActivityReader {
	keys, keyErr := effects.NewKeyModelRedisKeys(rediscfg.DomainNamespace(namespace, rediscfg.DomainKeyModel))
	return func(ctx context.Context, id string, revision int64, models []string, paths []accounts.ModelActivityPath) (accounts.ModelActivity, error) {
		var result accounts.ModelActivity
		var dispatch int64
		err := db.QueryRowContext(ctx, `SELECT dispatch_revision FROM juhe_business.accounts WHERE id=$1 AND config_revision=$2 AND deleted_at IS NULL`, id, revision).Scan(&dispatch)
		if err != nil {
			return result, err
		}
		// Only the owner sees this aggregate. Match both the physical source and its
		// instances, just like the activity signal used by the quality scheduler.
		rows, err := db.QueryContext(ctx, modelActivityUsageSQL, id, postgresTextArrayLiteral(models))
		if err != nil {
			return result, err
		}
		defer rows.Close()
		result.Used = make(map[string]string)
		for rows.Next() {
			var model, used string
			if err := rows.Scan(&model, &used); err != nil {
				return result, err
			}
			result.Used[model] = used
		}
		if err := rows.Err(); err != nil {
			return result, err
		}
		if len(paths) == 0 {
			return result, nil
		}
		if keyErr != nil {
			return result, keyErr
		}
		names := make([]string, len(paths))
		for i, p := range paths {
			hash, err := effects.CapabilityHash(effects.CapabilityKey{CredentialSourceAccountID: id, ClientModel: p.Model, ClientEndpointFamily: p.Family,
				FinalUpstreamModel: p.Upstream, UpstreamEndpointMode: p.Mode, DispatchRevision: dispatch})
			if err != nil {
				return result, err
			}
			names[i] = keys.State(hash)
		}
		values, err := client.MGet(ctx, names...).Result()
		if err != nil {
			return result, err
		}
		result.Schedule = make(map[accounts.ModelActivityPath]accounts.RecoverySchedule, len(paths))
		now := time.Now()
		for i, raw := range values {
			schedule, err := recoverySchedule(raw, now)
			if err != nil {
				return result, err
			}
			result.Schedule[paths[i]] = schedule
		}
		return result, nil
	}
}

func postgresTextArrayLiteral(values []string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, value := range values {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for _, r := range value {
			if r == '\\' || r == '"' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

// An isolated PG fact survives collection of the short-lived Redis task.
func recoverySchedule(raw any, now time.Time) (accounts.RecoverySchedule, error) {
	var state effects.KeyModelState
	if raw != nil {
		value, ok := raw.(string)
		if !ok {
			return accounts.RecoverySchedule{}, redis.Nil
		}
		if err := json.Unmarshal([]byte(value), &state); err != nil {
			return accounts.RecoverySchedule{}, err
		}
	}
	switch state.Phase {
	case effects.KeyModelPhaseOpen, effects.KeyModelPhaseHalfOpen, effects.KeyModelPhaseRecovering:
		if state.ProbeLease != nil && state.ProbeLease.LeaseUntilMs > now.UnixMilli() {
			return accounts.RecoverySchedule{Status: "verifying"}, nil
		}
		out := accounts.RecoverySchedule{Status: "waiting"}
		if state.RetryAtMs != nil && *state.RetryAtMs > now.UnixMilli() {
			stamp := time.UnixMilli(*state.RetryAtMs).UTC().Format(time.RFC3339Nano)
			out.EligibleAt = &stamp
		}
		return out, nil
	case "", effects.KeyModelPhaseClosed, "DORMANT":
		return accounts.RecoverySchedule{Status: "dormant"}, nil
	default:
		return accounts.RecoverySchedule{}, nil
	}
}
