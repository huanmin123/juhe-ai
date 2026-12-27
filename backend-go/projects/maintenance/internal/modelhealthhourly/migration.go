// Package modelhealthhourly installs the sparse hourly model evidence projection.
package modelhealthhourly

import (
	"context"
	"database/sql"
	"errors"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

const (
	Revision56  int64 = 56
	StepID56          = "account-model-health-hourly"
	StepTitle56       = "账户模型健康小时证据"
	ImplVersion       = 1
)

func Rev56Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	if db == nil {
		return false, errors.New("revision 56 需要业务库连接")
	}
	var ready bool
	err := db.QueryRowContext(ctx, `SELECT count(*) = 11
        AND EXISTS (SELECT FROM pg_indexes WHERE schemaname = 'juhe_business'
          AND tablename = 'account_model_health_hourly' AND indexname = 'idx_account_model_health_hourly_hour')
        AND EXISTS (SELECT FROM pg_constraint WHERE conrelid = to_regclass('juhe_business.account_model_health_hourly')
          AND contype = 'p' AND pg_get_constraintdef(oid) =
          'PRIMARY KEY (account_id, client_model, stat_hour, client_endpoint_family, final_upstream_model, upstream_endpoint_mode)')
        FROM information_schema.columns
        WHERE table_schema = 'juhe_business' AND table_name = 'account_model_health_hourly'
          AND column_name IN ('account_id', 'client_model', 'stat_hour', 'client_endpoint_family',
              'final_upstream_model', 'upstream_endpoint_mode', 'last_checked_at', 'check_status',
              'last_success_at', 'reason_code', 'reason')`).Scan(&ready)
	return ready, err
}

func Rev56Apply(ctx context.Context, db *sql.DB) (map[string]any, error) {
	if db == nil {
		return nil, errors.New("revision 56 需要业务库连接")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, statement := range []string{"SET LOCAL search_path TO juhe_business, public", schema.ModelHealthHourlyStatement.SQL, schema.ModelHealthHourlyIndexStatement.SQL} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"statements": 2, "table": "account_model_health_hourly"}, nil
}

func Rev56Verify(ctx context.Context, db *sql.DB) error {
	ready, err := Rev56Satisfied(ctx, db)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("revision 56 账户模型健康小时证据形状未收敛")
	}
	return nil
}
