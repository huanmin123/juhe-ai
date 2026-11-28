package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

var errW9AInjected = errors.New("w9a 注入失败")

// w9aRowsAffectedErrResult 让 RowsAffected 失败，覆盖 stale disable 的计数
// 错误分支。
type w9aRowsAffectedErrResult struct{}

func (w9aRowsAffectedErrResult) LastInsertId() (int64, error) { return 0, errW9AInjected }
func (w9aRowsAffectedErrResult) RowsAffected() (int64, error) { return 0, errW9AInjected }

// w9aRowsAffectedErrClient 只让 Exec 返回失败计数的 Result，Query 透传。
type w9aRowsAffectedErrClient struct {
	db *sql.DB
}

func (c *w9aRowsAffectedErrClient) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return w9aRowsAffectedErrResult{}, nil
}

func (c *w9aRowsAffectedErrClient) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return c.db.QueryRowContext(ctx, query, args...)
}

// w9aSeedStatementCount 先跑一遍成功路径，取总语句数。
func w9aSeedStatementCount(t *testing.T, seed func(rec *wmSchemaRecorder) error) int {
	t.Helper()
	rec := &wmSchemaRecorder{}
	if err := seed(rec); err != nil {
		t.Fatalf("成功路径失败: %v", err)
	}
	return rec.execCount()
}

// TestW9ASeedPostgresDefaultsStatementFailures 逐条注入执行失败，覆盖
// seedPostgresDefaults 每个语句错误包装。
func TestW9ASeedPostgresDefaultsStatementFailures(t *testing.T) {
	seed := func(rec *wmSchemaRecorder) error {
		db := openWMSchemaFakeDB(rec)
		defer db.Close()
		_, err := SeedPostgresDefaults(context.Background(), db, SeedOptions{Now: func() time.Time { return time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC) }})
		return err
	}
	total := w9aSeedStatementCount(t, seed)
	if total < 10 {
		t.Fatalf("成功路径语句数异常: %d", total)
	}
	for failAfter := 1; failAfter <= total-1; failAfter++ {
		rec := &wmSchemaRecorder{failExecAfter: failAfter}
		db := openWMSchemaFakeDB(rec)
		_, err := SeedPostgresDefaults(context.Background(), db, SeedOptions{})
		db.Close()
		if err == nil {
			t.Fatalf("failExecAfter=%d 必须失败", failAfter)
		}
		// 调度偏好迁移完成记录的 fresh 封存 INSERT（2026-10-12）不走语句包装
		// 器，命中注入时错误是封存定位而不是语句序号。
		if !strings.Contains(err.Error(), "postgres seed statement") && !strings.Contains(err.Error(), "postgres seed seal scheduling preferences fresh install") {
			t.Fatalf("failExecAfter=%d 错误必须带语句定位: %v", failAfter, err)
		}
	}
}

// TestW9ASeedPostgresModelCatalogRowsAffectedFailure 覆盖 stale disable 计数
// 错误分支。形状探测脚本化为新形状（upstream_model 列存在），使新形状 stale
// 守卫（StaleBuiltInDisableNewShapeSQL）真实执行并命中 RowsAffected 注入失败。
func TestW9ASeedPostgresModelCatalogRowsAffectedFailure(t *testing.T) {
	rec := &wmSchemaRecorder{}
	rec.script("AND column_name = 'upstream_model'", []string{"count"}, [][]driver.Value{{int64(1)}})
	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	client := &w9aRowsAffectedErrClient{db: db}
	result := PGSeedResult{}
	err := seedPostgresModelCatalog(context.Background(), client, func(string, ...any) error { return nil },
		SeedOptions{}, seedTimestamp(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)), &result)
	if err == nil || !strings.Contains(err.Error(), "rows affected") {
		t.Fatalf("RowsAffected 失败必须被包装: %v", err)
	}
}

// TestW9ASeedPostgresAdminRouteStrategiesSuccessPath 通过脚本化查询结果覆盖
// 默认路由策略/API Key/外部集成 Token 的完整创建链（admin chat Key 随
// 2026-10-07 默认资源收口移除，不再有种子链）。
func TestW9ASeedPostgresAdminRouteStrategiesSuccessPath(t *testing.T) {
	rec := &wmSchemaRecorder{}
	now := "2026-09-01T00:00:00.000Z"
	for _, groupSeed := range pgSeedGroups {
		if groupSeed.SystemAccountID != "sys_admin" {
			continue
		}
		rec.script(pgSeedAdminDefaultGroupSelect, nil, [][]driver.Value{{groupSeed.ID, groupSeed.Name}})
		rec.script(pgSeedAdminRouteStrategySelect, nil, [][]driver.Value{{defaultRouteStrategyIDForGroup(groupSeed.ID)}})
		// existing default api key select 不登记 → ErrNoRows → 创建新 Key。
	}
	// external integration token：不存在 → 创建。

	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	var executed []string
	exec := func(query string, _ ...any) error {
		executed = append(executed, query)
		return nil
	}
	if err := seedPostgresAdminDefaultRouteStrategiesAndAPIKeys(context.Background(), &w9aRowsAffectedErrClient{db: db}, exec, SeedOptions{}, now); err != nil {
		t.Fatalf("route strategies: %v", err)
	}
	if err := seedPostgresExternalIntegrationTestToken(context.Background(), &w9aRowsAffectedErrClient{db: db}, exec, SeedOptions{}, now); err != nil {
		t.Fatalf("external integration token: %v", err)
	}

	joined := strings.Join(executed, "\n")
	if !strings.Contains(joined, pgSeedAdminRouteStrategyInsert) {
		t.Fatal("必须插入默认路由策略")
	}
	if !strings.Contains(joined, pgSeedAdminDefaultAPIKeyInsert) {
		t.Fatal("必须插入默认 API Key")
	}
	if !strings.Contains(joined, pgSeedExternalIntegrationTokenInsert) {
		t.Fatal("必须插入外部集成测试 Token")
	}
}

// TestW9ASeedPostgresAdminRouteStrategySelectNoRows 覆盖 select ErrNoRows 的
// 跳过分支（group 命中但 strategy select 返回零行）。
func TestW9ASeedPostgresAdminRouteStrategySelectNoRows(t *testing.T) {
	rec := &wmSchemaRecorder{}
	for _, groupSeed := range pgSeedGroups {
		if groupSeed.SystemAccountID != "sys_admin" {
			continue
		}
		rec.script(pgSeedAdminDefaultGroupSelect, nil, [][]driver.Value{{"grp_x", "x分组"}})
	}
	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	exec := func(string, ...any) error { return nil }
	if err := seedPostgresAdminDefaultRouteStrategiesAndAPIKeys(context.Background(), &w9aRowsAffectedErrClient{db: db}, exec, SeedOptions{}, "2026-09-01T00:00:00.000Z"); err != nil {
		t.Fatalf("ErrNoRows 跳过必须不报错: %v", err)
	}
}

// TestW9ASeedPostgresExternalTokenUpdatePath 覆盖 token 已存在的 UPDATE 分支。
func TestW9ASeedPostgresExternalTokenUpdatePath(t *testing.T) {
	rec := &wmSchemaRecorder{}
	rec.script(pgSeedExternalIntegrationTokenSelect, nil, [][]driver.Value{{externalIntegrationTestTokenID}})
	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	var executed []string
	exec := func(query string, _ ...any) error {
		executed = append(executed, query)
		return nil
	}
	if err := seedPostgresExternalIntegrationTestToken(context.Background(), &w9aRowsAffectedErrClient{db: db},
		exec, SeedOptions{}, "2026-09-01T00:00:00.000Z"); err != nil {
		t.Fatalf("token update path: %v", err)
	}
	if len(executed) == 0 || !strings.Contains(executed[len(executed)-1], pgSeedExternalIntegrationTokenUpdate) {
		t.Fatalf("最后一条应是 token UPDATE: %v", executed)
	}
}

// TestW9AEnsurePostgresSeedsStatementFailures 逐条注入失败，覆盖
// EnsurePostgresSeeds 全部错误包装与 repair 跳过分支。
func TestW9AEnsurePostgresSeedsStatementFailures(t *testing.T) {
	total := w9aSeedStatementCount(t, func(rec *wmSchemaRecorder) error {
		db := openWMSchemaFakeDB(rec)
		defer db.Close()
		_, err := EnsurePostgresSeeds(context.Background(), db)
		return err
	})
	for failAfter := 1; failAfter <= total-1; failAfter++ {
		rec := &wmSchemaRecorder{failExecAfter: failAfter}
		db := openWMSchemaFakeDB(rec)
		_, err := EnsurePostgresSeeds(context.Background(), db)
		db.Close()
		if err == nil || !strings.Contains(err.Error(), "postgres seed statement") {
			t.Fatalf("failExecAfter=%d 错误异常: %v", failAfter, err)
		}
	}
}

// TestW9AEnsurePostgresDDLAndSchemaFailures 覆盖 EnsurePostgres 的 schema
// 创建失败与 DDL 执行失败分支。
func TestW9AEnsurePostgresDDLAndSchemaFailures(t *testing.T) {
	rec := &wmSchemaRecorder{failExecAfter: 8}
	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	_, err := EnsurePostgres(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "postgres schema statement") {
		t.Fatalf("DDL 失败必须带定位: %v", err)
	}

	// 关闭的连接让第一条 CREATE SCHEMA 失败，覆盖 schema 创建错误包装。
	closed := openWMSchemaFakeDB(&wmSchemaRecorder{})
	closed.Close()
	if _, err := EnsurePostgres(context.Background(), closed); err == nil ||
		!strings.Contains(err.Error(), "create postgres schema") {
		t.Fatalf("schema 创建失败必须被包装: %v", err)
	}
}
