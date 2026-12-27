// Package modelhealthstate contains the additive schema step for the current
// per-account model health fact and the health-verification task metadata.
// It deliberately stores only current facts. Request/response bodies and
// historical observations are outside this schema step.
package modelhealthstate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

const (
	Revision54  int64 = 54
	StepID54          = "account-model-health-state"
	StepTitle54       = "账户模型健康当前事实与验证任务元数据"
	ImplVersion       = 1
)

const (
	businessSchema = "juhe_business"
	healthTable    = "account_model_health_states"
	taskTable      = "account_test_tasks"
)

// sourceStatements obtains every DDL statement from the fresh schema source.
// Keeping the migration on the same source avoids a fresh/upgrade shape drift.
func sourceStatements() ([]string, error) {
	statements := []string{}
	for _, source := range []string{
		"account-model-health-states",
		"account-model-health-verification-task-pg-columns",
		"account-model-health-verification-task-pg-config-revision",
		"account-model-health-verification-task-pg-writeback",
	} {
		value := schema.SchemaStatementSQLsBySource(source)
		if len(value) == 0 {
			return nil, fmt.Errorf("缺少 schema source %s", source)
		}
		statements = append(statements, value...)
	}
	return statements, nil
}

func tableExists(ctx context.Context, db *sql.DB, table string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2`, businessSchema, table).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func columnExists(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`, businessSchema, table, column).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func shapeReady(ctx context.Context, db *sql.DB) (bool, error) {
	healthReady, err := tableExists(ctx, db, healthTable)
	if err != nil || !healthReady {
		return healthReady, err
	}
	for _, column := range []string{
		"account_id", "client_model", "client_endpoint_family", "final_upstream_model",
		"upstream_endpoint_mode", "config_revision", "status", "last_outcome",
		"last_checked_at", "last_success_at", "last_failure_at", "retry_eligible_at",
		"reason_code", "reason", "updated_at",
	} {
		ready, columnErr := columnExists(ctx, db, healthTable, column)
		if columnErr != nil {
			return false, columnErr
		}
		if !ready {
			return false, nil
		}
	}
	for _, column := range []string{"purpose", "config_revision", "health_writeback"} {
		ready, columnErr := columnExists(ctx, db, taskTable, column)
		if columnErr != nil {
			return false, columnErr
		}
		if !ready {
			return false, nil
		}
	}
	tasksReady, err := tableExists(ctx, db, taskTable)
	if err != nil {
		return false, err
	}
	return tasksReady, nil
}

// Rev54Satisfied returns whether the additive current-health shape is present.
// Missing relations are a normal pre-migration result and return false.
func Rev54Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	if db == nil {
		return false, errors.New("revision 54 需要业务库连接")
	}
	return shapeReady(ctx, db)
}

// Rev54Apply applies the four additive statements in one transaction.
func Rev54Apply(ctx context.Context, db *sql.DB) (map[string]any, error) {
	if db == nil {
		return nil, errors.New("revision 54 需要业务库连接")
	}
	statements, err := sourceStatements()
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO juhe_business, public;\n"+statement); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"statements": len(statements), "table": healthTable}, nil
}

// Rev54Verify is the postflight check for the same shape predicate.
func Rev54Verify(ctx context.Context, db *sql.DB) error {
	ready, err := Rev54Satisfied(ctx, db)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("revision 54 账户模型健康当前事实形状未收敛")
	}
	return nil
}
