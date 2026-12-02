package cleanuprepo

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

// TestPhysicallyDeletePostgres 是 T289 的回归：过期逻辑删除 AI 账户物理清理
// 在生产外键与触发器形状下的删除顺序。覆盖三类生产约束——
//   - accounts_health_check_supported_model_fk（无级联）要求先解除
//     health_check_supported_model_id 引用再删支持模型；
//   - account_entry_mappings_target_support_fkey（无级联）要求入口映射先于
//     支持模型删除；
//   - accounts 的连接侧循环外键（accounts → account_connections 与
//     account_connections → accounts 级联）证明删除账户行时连接行级联删除不被
//     循环外键阻断；accounts 上的延迟守卫触发器证明新增的「置空检查模型引用」
//     UPDATE 不会在提交时被守卫拒绝。
//
// 已退役的 account_model_mappings 表名还会报 PG 42P01，夹具保持生产无此表。
//
// 本用例刻意复刻生产外键与触发器（定义逐字取自 projects/maintenance/internal/
// schema/pg_schema_business_tables.go，逐条标注来源行号），区别于 kit 其余夹具
// 「不建 FOREIGN KEY」的约定：本缺陷只有在真实约束下才会暴露。
func TestPhysicallyDeletePostgres(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	ctx := context.Background()
	sqlDB := pgtestkit.New(t)

	statements := []string{
		`CREATE SCHEMA IF NOT EXISTS juhe_business`,
		// accounts 只建清理链与守卫触发器需要的最小列集；两条检查引用外键与
		// 触发器在依赖表建好后单独补。
		`CREATE TABLE juhe_business.accounts (
		  id text PRIMARY KEY,
		  health_check_supported_model_id text,
		  health_check_connection_id text,
		  authorization_instance_authorization_id text,
		  deleted_at text
		)`,
		// 来源 pg_schema_business_tables.go:545-556（id 主键 + (account_id, id)
		// 唯一键）与 3146（account_id → accounts 级联外键）。
		`CREATE TABLE juhe_business.account_connections (
		  account_id text NOT NULL,
		  id text NOT NULL,
		  PRIMARY KEY (id),
		  UNIQUE (account_id, id),
		  CONSTRAINT fk_account_connections_account
		    FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE
		)`,
		// 来源 pg_schema_business_tables.go:561-566。
		`CREATE TABLE juhe_business.account_endpoint_modes (
		  connection_id text NOT NULL,
		  endpoint_mode text NOT NULL,
		  PRIMARY KEY (connection_id, endpoint_mode),
		  CONSTRAINT account_endpoint_modes_connection_id_fkey
		    FOREIGN KEY (connection_id) REFERENCES juhe_business.account_connections(id) ON DELETE CASCADE
		)`,
		// 来源 pg_schema_business_tables.go:1179。
		`CREATE TABLE juhe_business.account_supported_models (
		  account_id text NOT NULL,
		  id text NOT NULL,
		  PRIMARY KEY (account_id, id),
		  CONSTRAINT account_supported_models_account_id_fkey
		    FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE
		)`,
		// 来源 pg_schema_business_tables.go:1205-1208。
		`ALTER TABLE juhe_business.accounts
		  ADD CONSTRAINT accounts_health_check_supported_model_fk
		  FOREIGN KEY (id, health_check_supported_model_id)
		  REFERENCES juhe_business.account_supported_models(account_id, id)`,
		// 来源 pg_schema_business_tables.go:725（accounts 内联的检查连接复合
		// 外键，无级联）。
		`ALTER TABLE juhe_business.accounts
		  ADD CONSTRAINT accounts_id_health_check_connection_id_fkey
		  FOREIGN KEY (id, health_check_connection_id)
		  REFERENCES juhe_business.account_connections(account_id, id)`,
		// 来源 pg_schema_business_tables.go:738-767（仅函数体，不含 DO 包裹）。
		`CREATE OR REPLACE FUNCTION juhe_business.account_health_check_supported_model_guard()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
  current_row RECORD;
BEGIN
  SELECT authorization_instance_authorization_id,
         health_check_supported_model_id,
         deleted_at
    INTO current_row
    FROM juhe_business.accounts
   WHERE id = NEW.id;
  IF NOT FOUND THEN
    RETURN NEW;
  END IF;
  IF current_row.authorization_instance_authorization_id IS NOT NULL
     AND current_row.health_check_supported_model_id IS NOT NULL THEN
    RAISE EXCEPTION 'authorization instance account % must not carry health_check_supported_model_id', NEW.id
      USING ERRCODE = '23514';
  END IF;
  IF current_row.authorization_instance_authorization_id IS NULL
     AND current_row.deleted_at IS NULL
     AND current_row.health_check_supported_model_id IS NULL THEN
    RAISE EXCEPTION 'resource account % must set health_check_supported_model_id', NEW.id
      USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END;
$$`,
		// 来源 pg_schema_business_tables.go:788-792（仅触发器语句，不含 DO 包裹）。
		`CREATE CONSTRAINT TRIGGER accounts_health_check_supported_model_guard
		  AFTER INSERT OR UPDATE ON juhe_business.accounts
		  DEFERRABLE INITIALLY DEFERRED
		  FOR EACH ROW
		  EXECUTE FUNCTION juhe_business.account_health_check_supported_model_guard()`,
		// 来源 pg_schema_business_tables.go:1237-1239。
		`CREATE TABLE juhe_business.account_entry_mappings (
		  id text PRIMARY KEY,
		  account_id text NOT NULL,
		  target_supported_model_id text NOT NULL,
		  target_connection_id text NOT NULL,
		  CONSTRAINT account_entry_mappings_account_id_fkey
		    FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE,
		  CONSTRAINT account_entry_mappings_target_connection_fkey
		    FOREIGN KEY (account_id, target_connection_id) REFERENCES juhe_business.account_connections(account_id, id),
		  CONSTRAINT account_entry_mappings_target_support_fkey
		    FOREIGN KEY (account_id, target_supported_model_id) REFERENCES juhe_business.account_supported_models(account_id, id)
		)`,
		// 来源 pg_schema_business_tables.go:1251。
		`CREATE TABLE juhe_business.account_tag_bindings (
		  account_id text NOT NULL,
		  tag_id text NOT NULL,
		  PRIMARY KEY (account_id, tag_id),
		  FOREIGN KEY (account_id) REFERENCES juhe_business.accounts(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE juhe_business.group_accounts (
		  account_id text NOT NULL
		)`,
		// 来源 pg_schema_business_tables.go:1124。
		`CREATE TABLE juhe_business.account_api_key_runtime_states (
		  account_id text PRIMARY KEY REFERENCES juhe_business.accounts(id) ON DELETE CASCADE
		)`,
	}
	for _, statement := range statements {
		if _, err := sqlDB.ExecContext(ctx, statement); err != nil {
			t.Fatalf("测试 DDL 失败: %v\n%s", err, statement)
		}
	}

	// 造数按生产形状：账户逻辑删除态插入（deleted_at 非 NULL 让守卫触发器在
	// 引用为 NULL 时放行），检查连接 / 检查模型先为 NULL，待依赖行就绪后由
	// 单条 UPDATE 回填（生产外键不可延迟，直接带引用插入会立即 23503）。
	seed := []string{
		`INSERT INTO juhe_business.accounts (id, health_check_supported_model_id, health_check_connection_id, authorization_instance_authorization_id, deleted_at)
		  VALUES ('acc-t289-root', NULL, NULL, NULL, '2026-10-01T00:00:00.000Z')`,
		`INSERT INTO juhe_business.account_connections (account_id, id) VALUES ('acc-t289-root', 'conn-1')`,
		`INSERT INTO juhe_business.account_endpoint_modes (connection_id, endpoint_mode) VALUES ('conn-1', 'chat_json')`,
		`INSERT INTO juhe_business.account_supported_models (account_id, id) VALUES ('acc-t289-root', 'asm-1')`,
		`UPDATE juhe_business.accounts
		  SET health_check_connection_id = 'conn-1', health_check_supported_model_id = 'asm-1'
		  WHERE id = 'acc-t289-root'`,
		`INSERT INTO juhe_business.account_entry_mappings (id, account_id, target_supported_model_id, target_connection_id) VALUES ('aem-1', 'acc-t289-root', 'asm-1', 'conn-1')`,
		`INSERT INTO juhe_business.account_tag_bindings (account_id, tag_id) VALUES ('acc-t289-root', 'tag-1')`,
		`INSERT INTO juhe_business.group_accounts (account_id) VALUES ('acc-t289-root')`,
		`INSERT INTO juhe_business.account_api_key_runtime_states (account_id) VALUES ('acc-t289-root')`,
	}
	for _, statement := range seed {
		if _, err := sqlDB.ExecContext(ctx, statement); err != nil {
			t.Fatalf("造数失败: %v\n%s", err, statement)
		}
	}

	// 删除前确认生产形状到位：账户同时带检查连接引用与检查模型引用，入口映射
	// 引用两者——缺任一项，本用例就不再覆盖 T289 的外键违反场景。
	var (
		accountConnectionRef string
		accountModelRef      string
		mappingRefCount      int
	)
	if err := sqlDB.QueryRowContext(ctx, `
	  SELECT a.health_check_connection_id, a.health_check_supported_model_id,
	         (SELECT count(*) FROM juhe_business.account_entry_mappings m
	           WHERE m.account_id = a.id
	             AND m.target_connection_id = a.health_check_connection_id
	             AND m.target_supported_model_id = a.health_check_supported_model_id)
	    FROM juhe_business.accounts a
	   WHERE a.id = 'acc-t289-root'`).Scan(&accountConnectionRef, &accountModelRef, &mappingRefCount); err != nil {
		t.Fatalf("读取删除前账户引用失败: %v", err)
	}
	if accountConnectionRef != "conn-1" || accountModelRef != "asm-1" || mappingRefCount != 1 {
		t.Fatalf("删除前引用形状不符: connection=%q model=%q mappingRefCount=%d",
			accountConnectionRef, accountModelRef, mappingRefCount)
	}

	store := &DeletedAccountStore{Business: &DB{DB: sqlDB}}
	result, err := store.physicallyDelete(ctx, "acc-t289-root", &cleanupTarget{AccountIDs: []string{"acc-t289-root"}})
	if err != nil {
		t.Fatalf("physicallyDelete（生产外键与触发器形状）失败: %v", err)
	}
	if result.Accounts != 1 {
		t.Fatalf("Accounts = %d, 期望 1", result.Accounts)
	}
	// 账户侧表全部清空：含连接行（fk_account_connections_account 级联）与
	// 端点形态行（account_endpoint_modes_connection_id_fkey 级联）。
	for _, table := range []string{
		"accounts",
		"account_connections",
		"account_endpoint_modes",
		"account_supported_models",
		"account_entry_mappings",
		"account_tag_bindings",
		"group_accounts",
		"account_api_key_runtime_states",
	} {
		var count int
		if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM juhe_business.`+table).Scan(&count); err != nil {
			t.Fatalf("统计 %s 残留行失败: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s 残留 %d 行，期望物理清理后为 0", table, count)
		}
	}
}
