package keymodelrecovery

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// 真实 PG 验证与生产一致的 text 主键、整型开关和软删条件，包括整页参数绑定。
func TestQueueBackgroundProbeBatchPG(t *testing.T) {
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, `
			CREATE SCHEMA IF NOT EXISTS juhe_business;
			CREATE TABLE juhe_business.accounts (
				id text PRIMARY KEY, background_probe_enabled integer NOT NULL, deleted_at timestamptz
			);
			INSERT INTO juhe_business.accounts SELECT 'source-' || n, n % 2, NULL
			FROM generate_series(0, 127) AS n;
			UPDATE juhe_business.accounts SET deleted_at=now() WHERE id='source-8'`)
		return err
	})
	read := BackgroundProbeSQLBatchSwitch(db)
	ctx := context.Background()
	ids := make([]string, recoveryBatchLimit)
	for i := range ids {
		ids[i] = fmt.Sprintf("source-%d", i)
	}
	got, err := read(ctx, ids)
	if err != nil || len(got) != len(ids)-1 {
		t.Fatalf("返回行数=%d err=%v", len(got), err)
	}
	for i, id := range ids {
		disabled, ok := got[id]
		if ok != (i != 8) || ok && disabled != (i%2 == 0) {
			t.Fatalf("source=%s found=%v disabled=%v", id, ok, disabled)
		}
	}
	updated, err := db.ExecContext(ctx, "UPDATE juhe_business.accounts SET background_probe_enabled=1 WHERE id='source-0'")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("更新开关行数=%d err=%v", n, err)
	}
	got, err = read(ctx, []string{"source-0", "absent"})
	if err != nil || len(got) != 1 || got["source-0"] {
		t.Fatalf("重新开启或缺失行处理有误，got=%v err=%v", got, err)
	}
}
