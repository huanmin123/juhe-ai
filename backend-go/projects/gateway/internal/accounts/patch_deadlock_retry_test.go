package accounts

// T292 复审建议项 S3：Patch 外层死锁有界重试环的失败注入测试。基建同 w14b
// 故障注入手法（w14b_fault_injection_test.go）：in-package 克隆 Store 可写
// s.db，连接器层按序发放「Begin 返回 *pgconn.PgError」的假连接。
//
// 注入点说明：patchAttempt 的第一条 DB 访问就是 s.db.BeginTx（patch.go 重试环
// 的每次尝试都从它开始），database/sql 对非 driver.ErrBadConn 的错误不重连也
// 不包装——PgError 原样穿过 BeginTx 返回给 wrapper，isRetryableAccountCreateTxError
// 判定路径被真实命中。假连接其余接口是失败哨兵：注入序列正确时不应被触达，
// 重试环若超出注入序列会立刻显形（多出的尝试命中哨兵错误使断言失败）。
//
// 三个注入臂：
//   1. BeginTx 前两次返回 40P01、第三次委托真实连接成功 → Patch 恰好 3 次尝试
//      且业务事务完整执行（收缩删引用项 → 检查模型重派生、config_revision 推进）。
//      退避路径随重试环真实走两次 sleep，不炸即可，不断言真实 sleep 时长。
//   2. BeginTx 返回 23505（非瞬态约束错误）→ 1 次尝试即原样透传，不重试。
//   3. 三次全 40P01 → 有界重试耗尽返回 lastErr（仍是最后一次 40P01，不掩盖）。
//
// 真实委托连接由 stdlib.GetConnector(pgx.ParseConfig(dsn)) 构建（pgx v5.10 无
// NewConnector，GetConnector 是等价公开入口；DSN 与 newFreshPGDatabase 同串，
// search_path 运行时参数经 pgx 解析保留，与 seed 连接池落同一库）。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-maintenance/bootstrap"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// patchDeadlockFreshStore 建隔离库 fresh DDL 夹具（newFreshPGDatabase 同建法：
// pgtestkit 每测试独立库 + bootstrap.EnsurePostgres 生产建表，外键与守卫触发器
// 真实生效），额外返回 DSN 供注入连接器构建真实委托连接，并落属主行。
func patchDeadlockFreshStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	testDB := pgtestkit.NewTestDatabase(t, func(ctx context.Context, db *sql.DB) error {
		_, err := bootstrap.EnsurePostgres(ctx, db)
		return err
	})
	_ = testDB.DB.Close()
	dsn := testDB.DSN + "&search_path=juhe_business"
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("pgtestkit: 打开 fresh DDL 连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	owner := "owner-patch-deadlock"
	bug0335SeedOwner(t, pool, owner)
	store, err := NewStore(pool, testSecret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, pool, dsn
}

// patchDeadlockBoomDriver / patchDeadlockBoomConn 是 Begin 失败注入连接
// （w14bBoomConn 同型）：Begin 返回注入的 PgError，其余接口失败哨兵。
type patchDeadlockBoomDriver struct{}

func (patchDeadlockBoomDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("patch 死锁注入：不应走 Open 通道")
}

type patchDeadlockBoomConn struct{ err error }

func (c patchDeadlockBoomConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("patch 死锁注入：Begin 失败后不应有语句")
}
func (c patchDeadlockBoomConn) Close() error              { return nil }
func (c patchDeadlockBoomConn) Begin() (driver.Tx, error) { return nil, c.err }

// patchDeadlockInjectorConnector 按序发放 Begin 失败假连接（w14bBoomConnector
// 同型），序列耗尽后委托真实 pgx 连接器执行完整事务；real 为 nil 时返回哨兵
// 错误（重试次数守卫：超界的多出尝试立即显形）。connects 即 Patch 的 BeginTx
// 尝试次数。
type patchDeadlockInjectorConnector struct {
	real        driver.Connector
	beginErrors []error
	connects    int
}

func (c *patchDeadlockInjectorConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.connects++
	if c.connects <= len(c.beginErrors) {
		return patchDeadlockBoomConn{err: c.beginErrors[c.connects-1]}, nil
	}
	if c.real == nil {
		return nil, errors.New("patch 死锁注入：注入序列耗尽且无真实连接器（重试超界）")
	}
	return c.real.Connect(ctx)
}

func (c *patchDeadlockInjectorConnector) Driver() driver.Driver { return patchDeadlockBoomDriver{} }

// patchDeadlockInjectedStore 克隆 store 并把 db 换成 BeginTx 失败注入连接器
// （w14bBoomStore 同型：in-package 可写 s.db）。注入池 SetMaxIdleConns(0)：
// database/sql 对 Begin 的非 ErrBadConn 错误仍把连接放回空闲池，若保留空闲
// 连接，后续尝试会复用同一假连接、Connect 计数与注入序列错位；禁留空闲连接
// 后每次尝试必然触发一次新的 Connect，序列一一对应。dsn 非空时构建真实委托
// 连接器（序列耗尽后 Patch 的下一次尝试走完整业务事务）；空串表示本臂耗尽
// 即报错。
func patchDeadlockInjectedStore(t *testing.T, store *Store, dsn string, beginErrors []error) (*Store, *patchDeadlockInjectorConnector) {
	t.Helper()
	clone := *store
	injector := &patchDeadlockInjectorConnector{beginErrors: beginErrors}
	if dsn != "" {
		connCfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("解析 fresh DDL 连接串: %v", err)
		}
		injector.real = stdlib.GetConnector(*connCfg)
	}
	clone.db = sql.OpenDB(injector)
	clone.db.SetMaxIdleConns(0)
	t.Cleanup(func() { _ = clone.db.Close() })
	return &clone, injector
}

// TestPatchDeadlockRetryTwoDeadlocksThenSuccess 是注入臂一：BeginTx 前两次返回
// 40P01、第三次委托真实连接成功。断言 Patch 恰好发起 3 次 BeginTx（重试环两次
// 退避路径真实走完）且第三次完整执行收缩事务。
func TestPatchDeadlockRetryTwoDeadlocksThenSuccess(t *testing.T) {
	store, db, dsn := patchDeadlockFreshStore(t)
	ctx := context.Background()
	patchHcShrinkSeedAccount(t, db, "acc-hcshrink-dl1", "owner-patch-deadlock", "embeddings_json")

	injected, injector := patchDeadlockInjectedStore(t, store, dsn, []error{
		&pgconn.PgError{Code: "40P01"},
		&pgconn.PgError{Code: "40P01"},
	})
	result, err := injected.Patch(ctx, "acc-hcshrink-dl1", PatchInput{
		ExpectedConfigRevision: 1,
		SupportedModelItems:    testExactSupportItems(patchHcShrinkM2),
		SupportedModelsPresent: true,
	}, AccessScope{ViewerID: "owner-patch-deadlock", IsAdmin: true})
	if err != nil {
		t.Fatalf("前两次 40P01 第三次成功应完成 3 次尝试且成功：%v", err)
	}
	if result == nil || result.ID != "acc-hcshrink-dl1" {
		t.Fatalf("重试成功应返回目标账户结果：%v", result)
	}
	if injector.connects != 3 {
		t.Fatalf("应恰好 3 次 BeginTx 尝试（2 次死锁注入 + 1 次真实）：%d", injector.connects)
	}
	// 第三次尝试是真实连接上的完整业务事务：收缩删引用项 + 检查模型重派生。
	if names := patchHcShrinkSupportedNames(t, db, "acc-hcshrink-dl1"); len(names) != 1 || names[0] != patchHcShrinkM2 {
		t.Fatalf("第三次尝试应完整执行收缩事务，支持项应为 [%s]：%v", patchHcShrinkM2, names)
	}
	if got := patchHcShrinkCheckModelName(t, db, "acc-hcshrink-dl1"); got != patchHcShrinkM2 {
		t.Fatalf("第三次尝试应重派生检查模型为 %s：%q", patchHcShrinkM2, got)
	}
	if got := patchHcShrinkConfigRevision(t, db, "acc-hcshrink-dl1"); got != 2 {
		t.Fatalf("成功 PATCH 应推进 config_revision 到 2：%d", got)
	}
}

// TestPatchDeadlockNonRetryableErrorReturnsImmediately 是注入臂二：BeginTx 返回
// 23505（非瞬态约束错误，isRetryableAccountCreateTxError 判假）→ 单次尝试即
// 原样透传，不重试、不吞错误类型。
func TestPatchDeadlockNonRetryableErrorReturnsImmediately(t *testing.T) {
	store, _, _ := patchDeadlockFreshStore(t)
	ctx := context.Background()

	injected, injector := patchDeadlockInjectedStore(t, store, "", []error{
		&pgconn.PgError{Code: "23505"},
	})
	_, err := injected.Patch(ctx, "acc-any", PatchInput{ExpectedConfigRevision: 1},
		AccessScope{ViewerID: "owner-patch-deadlock", IsAdmin: true})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("23505 应原样透传（*pgconn.PgError），得到 %T: %v", err, err)
	}
	if injector.connects != 1 {
		t.Fatalf("非重试错误应单次尝试即返回：%d", injector.connects)
	}
}

// TestPatchDeadlockRetriesExhaustedReturnsLastError 是注入臂三：三次 BeginTx 全
// 40P01 → 有界重试耗尽，返回 lastErr（仍是最后一次 40P01，不掩盖）。注入序列
// 耗尽且无真实连接器，任何超界的第 4 次尝试都会命中哨兵错误使断言失败。
func TestPatchDeadlockRetriesExhaustedReturnsLastError(t *testing.T) {
	store, _, _ := patchDeadlockFreshStore(t)
	ctx := context.Background()

	injected, injector := patchDeadlockInjectedStore(t, store, "", []error{
		&pgconn.PgError{Code: "40P01", Message: "deadlock detected #1"},
		&pgconn.PgError{Code: "40P01", Message: "deadlock detected #2"},
		&pgconn.PgError{Code: "40P01", Message: "deadlock detected #3"},
	})
	_, err := injected.Patch(ctx, "acc-any", PatchInput{ExpectedConfigRevision: 1},
		AccessScope{ViewerID: "owner-patch-deadlock", IsAdmin: true})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
		t.Fatalf("重试耗尽应返回 lastErr（40P01），得到 %T: %v", err, err)
	}
	if pgErr.Message != "deadlock detected #3" {
		t.Fatalf("耗尽返回的应是最后一次错误：%q", pgErr.Message)
	}
	if injector.connects != 3 {
		t.Fatalf("有界重试应恰好 3 次尝试：%d", injector.connects)
	}
}
