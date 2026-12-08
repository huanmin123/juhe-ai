// 账户检查模型 NULL 关系延迟约束触发器的真实 PG 定向测试。
//
// 设计约束：账户创建事务必须先插 accounts（检查模型暂 NULL）、再插支持项、
// 最后回填 health_check_supported_model_id。普通 CHECK 会立即拒绝中间态，
// 因此使用 DEFERRABLE INITIALLY DEFERRED 的约束触发器，只在事务提交时校验
// 两种非法终态。本测试锁定该时序语义，防止有人把触发器改回立即校验。
package schema

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestPostgresAccountsHealthCheckSupportedModelTrigger(t *testing.T) {
	db := pgtestkit.New(t, func(ctx context.Context, db *sql.DB) error {
		_, err := EnsurePostgres(ctx, db)
		return err
	})
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.system_accounts
		(id, username, display_name, password_hash, created_at, updated_at)
		VALUES ('sys-1', 'sys-1', 'Sys One', 'hash', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed system account: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO juhe_business.vendors (id, code, name, enabled, created_at, updated_at)
		VALUES ('vendor-gpt', 'gpt', 'GPT', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed vendor: %v", err)
	}
	insertAccount := func(execer interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}, id string, deletedAt any) error {
		// revision 45 起 accounts 无 vendor_code 列（连接身份唯一载体为
		// connection_driver_code）；vendors 种子行仅为保留测试原 setup，账户
		// 已不再引用 vendors 表。
		_, err := execer.ExecContext(ctx, `INSERT INTO juhe_business.accounts
			(id, system_account_id, connection_driver_code, name,
			 protocol_face, credentials_encrypted, deleted_at, created_at, updated_at)
			VALUES ($1, 'sys-1', 'gpt', $1, 'chat_completions', 'encrypted', $2,
			 '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, id, deletedAt)
		return err
	}

	// 1. 资源账户未设置检查模型：语句自动提交时即被延迟触发器拒绝。
	err := insertAccount(db, "acc-missing", nil)
	if err == nil || !strings.Contains(err.Error(), "must set health_check_supported_model_id") {
		t.Fatalf("resource account without support model err = %v, want guard rejection", err)
	}

	// 2. 事务内先插账户、再插支持项、最后回填：提交成功（延迟校验核心语义）。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := insertAccount(tx, "acc-deferred", nil); err != nil {
		t.Fatalf("insert account before support item: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO juhe_business.account_supported_models
		(account_id, id, upstream_model, match_mode, created_at, updated_at)
		VALUES ('acc-deferred', 'asm-1', 'gpt-5.6-sol', 'exact',
		 '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert support item: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE juhe_business.accounts
		SET health_check_supported_model_id = 'asm-1' WHERE id = 'acc-deferred'`); err != nil {
		t.Fatalf("backfill check model: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit account + support item + backfill: %v", err)
	}

	// 3. 同一事务不插支持项则提交失败（中间态之外不得漏过）。
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := insertAccount(tx, "acc-unresolved", nil); err != nil {
		t.Fatalf("insert unresolved account: %v", err)
	}
	if err := tx.Commit(); err == nil || !strings.Contains(err.Error(), "must set health_check_supported_model_id") {
		t.Fatalf("commit without support item err = %v, want guard rejection", err)
	}

	// 4. 软删资源账户豁免（迁移保留已删除行）。
	if err := insertAccount(db, "acc-deleted", "2026-01-02T00:00:00Z"); err != nil {
		t.Fatalf("soft-deleted account without check model must pass: %v", err)
	}
}
