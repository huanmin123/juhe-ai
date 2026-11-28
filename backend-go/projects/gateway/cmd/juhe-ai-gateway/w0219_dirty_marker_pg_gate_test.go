//go:build windows

// 依赖 Windows 专用覆盖 helper（Ctrl-Break/进程组/插桩二进制）；其余测试三平台可编译，见 docs/develop/后端测试分层规则.md §7.7。
package main

// w0219 真实 dev PG 门禁化回归（BUG-0219）：newChainListAvailabilityDirtyMarker
// 的家族展开 SELECT 曾用 SQLite 风格 ? 占位符，而 gateway pgpool 无驱动层
// ? -> $n 改写（jobs 侧 rewriteDriver 不在本进程），pgx 词法把 ? 当操作符
// token 直接报 42601 语法错误，脏标记恒失败并向上传播导致 Redis 避让不写、
// 响应检查策略账号避让恒失效。这是 BUG-0177（manualtestrepo 全部 SQL 用 ?）
// 的同类残留。SQLite fixture（modernc 同时接受 ? 与 $n 两种占位符）永远
// 暴露不了此类缺陷，按 0177 先例以真实 PG 门禁化测试兜底：复用
// w1g2CoverPostgres 的 pgtestkit 隔离测试库（隔离铁律：
// env 缺失或 PG 不可达时 Skip），种子行全部 w0219 前缀并在事后清理，
// 不触碰既有数据。
//
// 断言采用相对基线（marker 前后 generation +1）而非绝对值：权威 schema 的
// accounts 表挂有 AFTER INSERT 语句级触发器
// account_list_availability_accounts_insert，本测试 seed 账号行时触发器会
// 预写 dirty 行（gen=1），marker 随后走 ON CONFLICT 自增分支；无触发器
// 预写时 marker 走首次 INSERT 分支（COALESCE(NULL,0)+1）。两条路径对
// “相对前值 +1”等价，断言因此对触发器在场与否稳定。projections 无
// w0219 行，max(source_generation)+1 分支已由 SQLite 侧
// TestW1XListAvailabilityDirtyMarkerArms 覆盖。

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestW0219ListAvailabilityDirtyMarkerPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	appURL := w1g2CoverPostgres(t)
	db, err := sql.Open("pgx", appURL)
	if err != nil {
		t.Fatalf("打开临时子库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(2)
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("临时子库 ping 失败: %v", err)
	}

	// 供应商解耦（设计 §2.1）：accounts 无 provider_code/
	// provider_protocol_profile_id；vendor_code 可空（本测试只关心
	// account_list_availability 家族展开脏标记，账户身份置 NULL 即可），
	// connection_driver_code NOT NULL 显式提供。
	for _, statement := range []string{
		`INSERT INTO juhe_business.system_accounts (id, username, display_name, password_hash, created_at, updated_at)
			VALUES ('w0219-sys', 'w0219-sys', 'w0219', 'w0219-hash', '2026-09-28T00:00:00.000Z', '2026-09-28T00:00:00.000Z')
			ON CONFLICT (id) DO NOTHING`,
		// 授权实例账户的 authorization_instance_authorization_id 复合外键目标。
		`INSERT INTO juhe_business.resource_authorizations
			(id, resource_type, resource_id, resource_owner_system_account_id,
			 grantee_system_account_id, scope, status, created_by, created_at, updated_at)
			VALUES ('authz_w0219', 'account', 'w0219-src', 'w0219-sys',
			 'w0219-sys', 'use', 'active', 'w0219-sys',
			 '2026-09-28T00:00:00.000Z', '2026-09-28T00:00:00.000Z')
			ON CONFLICT (id) DO NOTHING`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed system account: %v", err)
		}
	}
	seedAccount := func(id, sourceAccountID string) {
		t.Helper()
		var source, authorization any
		if sourceAccountID != "" {
			source = sourceAccountID
			authorization = "authz_w0219"
		}
		// v27 创建事务顺序：账户先 NULL，资源账户再写支持项并回填；授权实例
		// 账户按生产约束不得携带 health_check_supported_model_id。
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin account seed %s: %v", id, err)
		}
		if _, err := tx.ExecContext(ctx, `
	INSERT INTO juhe_business.accounts (
	  id, system_account_id, vendor_code, connection_driver_code,
	  protocol_code, protocol_version, name, type, credentials_encrypted,
	  health_check_endpoint_mode, authorization_instance_source_account_id,
	  authorization_instance_authorization_id, created_at, updated_at
	) VALUES ($1, 'w0219-sys', 'gpt', 'gpt', 'openai', 'v1', $1, 'api_key', 'w0219-creds', 'chat_json', $2, $3,
	  '2026-09-28T00:00:00.000Z', '2026-09-28T00:00:00.000Z')
	ON CONFLICT (id) DO NOTHING`,
			id, source, authorization); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seed account %s: %v", id, err)
		}
		if sourceAccountID == "" {
			if _, err := tx.ExecContext(ctx, `
	INSERT INTO juhe_business.account_supported_models
	  (account_id, id, upstream_model, match_mode, created_at, updated_at)
	VALUES ($1, 'asm_w0219_src', 'w0219-model', 'exact',
	  '2026-09-28T00:00:00.000Z', '2026-09-28T00:00:00.000Z')`, id); err != nil {
				_ = tx.Rollback()
				t.Fatalf("seed account support %s: %v", id, err)
			}
			if _, err := tx.ExecContext(ctx, `
	UPDATE juhe_business.accounts SET health_check_supported_model_id = 'asm_w0219_src' WHERE id = $1`, id); err != nil {
				_ = tx.Rollback()
				t.Fatalf("bind account support %s: %v", id, err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit account seed %s: %v", id, err)
		}
	}
	// 先父后子：authorization_instance_source_account_id 有 FK 引用 accounts(id)。
	seedAccount("w0219-src", "")
	seedAccount("w0219-child", "w0219-src")

	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		for _, statement := range []string{
			`DELETE FROM juhe_business.account_list_availability_dirty WHERE account_id LIKE 'w0219-%'`,
			`DELETE FROM juhe_business.accounts WHERE id = 'w0219-child'`,
			`DELETE FROM juhe_business.accounts WHERE id LIKE 'w0219-%'`,
			`DELETE FROM juhe_business.system_accounts WHERE id = 'w0219-sys'`,
		} {
			if _, err := db.ExecContext(cleanupCtx, statement); err != nil {
				t.Logf("w0219 清理语句失败（残留行由子库重灌兜底）: %v", err)
			}
		}
	})

	// dirtyGenerationOf 读账号当前脏行 generation；无行（触发器未预写或
	// 首次运行）视为 0。
	dirtyGenerationOf := func(accountID string) int64 {
		t.Helper()
		var generation int64
		if err := db.QueryRowContext(ctx,
			`SELECT generation FROM juhe_business.account_list_availability_dirty WHERE account_id = $1`, accountID).
			Scan(&generation); err == sql.ErrNoRows {
			return 0
		} else if err != nil {
			t.Fatalf("读 %s 脏行基线: %v", accountID, err)
		}
		return generation
	}

	marker := newChainListAvailabilityDirtyMarker(&composition{db: db})
	if marker == nil {
		t.Fatal("postgres 方言必须装配脏标记")
	}

	// 记录 seed 触发器可能预写的基线（见文件头注释）。
	srcBase, childBase := dirtyGenerationOf("w0219-src"), dirtyGenerationOf("w0219-child")

	// 修复前：家族展开 SELECT 的裸 ? 在 pgx 下报 42601，此处直接失败。
	if err := marker(ctx, "w0219-src", "w0219 避让", 1234); err != nil {
		t.Fatalf("PG 方言脏标记写入失败（BUG-0219 占位符方言回归）: %v", err)
	}

	var generation int64
	var reason string
	if err := db.QueryRowContext(ctx,
		`SELECT generation, reason FROM juhe_business.account_list_availability_dirty WHERE account_id = 'w0219-src'`).
		Scan(&generation, &reason); err != nil {
		t.Fatalf("读父账号脏行: %v", err)
	}
	if generation != srcBase+1 || reason != "w0219 避让" {
		t.Fatalf("父账号脏行 = (gen %d, reason %q), want (基线 %d + 1, w0219 避让)", generation, reason, srcBase)
	}
	if got := dirtyGenerationOf("w0219-child"); got != childBase+1 {
		t.Fatalf("家族展开必须覆盖授权实例子账号: gen %d, want 基线 %d + 1", got, childBase)
	}

	// 重复写入：upsert 冲突分支 generation 再自增。
	if err := marker(ctx, "w0219-src", "w0219 避让-2", 2345); err != nil {
		t.Fatalf("PG 方言重复写入失败: %v", err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT generation FROM juhe_business.account_list_availability_dirty WHERE account_id = 'w0219-src'`).
		Scan(&generation); err != nil {
		t.Fatalf("复读父账号脏行: %v", err)
	}
	if generation != srcBase+2 {
		t.Fatalf("重复写入必须自增 generation: %d, want 基线 %d + 2", generation, srcBase)
	}
}
