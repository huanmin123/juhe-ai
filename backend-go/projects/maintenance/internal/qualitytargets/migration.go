// Package qualitytargets installs the independent model quality plan store.
package qualitytargets

import (
	"context"
	"database/sql"
	"errors"

	contracts "github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-maintenance/internal/schema"
)

const (
	Revision55  int64 = 55
	StepID55          = "model-quality-targets"
	StepTitle55       = "按模型与协议独立的质量计划和隔离快照"
	ImplVersion       = 1
)

func Rev55Satisfied(ctx context.Context, db *sql.DB) (bool, error) {
	if db == nil {
		return false, errors.New("revision 55 需要业务库连接")
	}
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (
       SELECT unnest($1::text[]) EXCEPT SELECT column_name::text FROM information_schema.columns
       WHERE table_schema='juhe_business' AND table_name='model_quality_targets'
    ) AND EXISTS (
       SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('juhe_business.model_quality_targets')
       AND contype='u' AND pg_get_constraintdef(oid)='UNIQUE (account_id, model, protocol)'
    )`, contracts.BusinessSchema["model_quality_targets"].Columns).Scan(&ok)
	return ok, err
}

func Rev55Apply(ctx context.Context, db *sql.DB) (map[string]any, error) {
	if db == nil {
		return nil, errors.New("revision 55 需要业务库连接")
	}
	ddl := schema.SchemaStatementSQLsBySource(StepID55)
	if len(ddl) != 1 {
		return nil, errors.New("revision 55 缺少唯一的质量计划建表语句")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL search_path TO juhe_business, public;"+ddl[0]); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"table": "model_quality_targets"}, nil
}

func Rev55Verify(ctx context.Context, db *sql.DB) error {
	ok, err := Rev55Satisfied(ctx, db)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("revision 55 质量目标字段或唯一约束缺失")
	}
	return nil
}
