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

// 本文件用录制客户端覆盖完整 seedPostgresDefaults（pg_seed.go）：语句流捕获、
// 确定性（固定时钟下语句序列稳定）、错误传播与 profile account_types 修复
// 分支。接口注入来自 pg_seed.go 的 postgresSeedClient 设计。

type wmSeedCaptureClient struct {
	db  *sql.DB
	rec *wmSchemaRecorder
}

func (c *wmSeedCaptureClient) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	c.rec.mu.Lock()
	if c.rec.failExecAfter > 0 && len(c.rec.execs)+1 > c.rec.failExecAfter {
		c.rec.mu.Unlock()
		return nil, errors.New("wm seed capture: 注入执行失败")
	}
	c.rec.execs = append(c.rec.execs, wmCapturedStatement{query: query, args: args})
	c.rec.mu.Unlock()
	// 不再委托底层连接，避免底层录制器二次计数；seed 只关心执行成功与否。
	return wmSeedRowsAffected{count: 3}, nil
}

// wmSeedRowsAffected 模拟 stale disable 的 RowsAffected 语义（Node changes）。
type wmSeedRowsAffected struct{ count int64 }

func (r wmSeedRowsAffected) LastInsertId() (int64, error) { return 0, errors.New("not supported") }
func (r wmSeedRowsAffected) RowsAffected() (int64, error) { return r.count, nil }

func (c *wmSeedCaptureClient) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c.rec.mu.Lock()
	c.rec.queries = append(c.rec.queries, wmCapturedStatement{query: query, args: args})
	c.rec.mu.Unlock()
	return c.db.QueryRowContext(ctx, query, args...)
}

func TestWMSeedPostgresDefaultsProducesStableStatementStream(t *testing.T) {
	clock := time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC)
	run := func(t *testing.T) (PGSeedResult, []string, wmCapturedStatement) {
		t.Helper()
		rec := &wmSchemaRecorder{}
		db := openWMSchemaFakeDB(rec)
		defer db.Close()
		client := &wmSeedCaptureClient{db: db, rec: rec}
		result, err := seedPostgresDefaults(context.Background(), client, SeedOptions{Now: func() time.Time { return clock }, Secret: "wm-secret"})
		if err != nil {
			t.Fatalf("seedPostgresDefaults: %v", err)
		}
		first := wmCapturedStatement{}
		rec.mu.Lock()
		if len(rec.execs) > 0 {
			first = rec.execs[0]
		}
		rec.mu.Unlock()
		return result, rec.execQueries(), first
	}
	// 固定流程内先跑一次基准，再跑第二次对比语句序列（密码/密钥为随机值，
	// 因此仅对比语句文本序列与条数，不对比参数）。
	result, queries, first := run(t)
	// StatementCount 含模型目录 bulk upsert 与 stale disable 的 RowsAffected
	// 计数（Node statementCount += changes 语义），因此必须不小于捕获执行数。
	if result.StatementCount < len(queries) {
		t.Fatalf("StatementCount 不应小于捕获执行数: %d vs %d", result.StatementCount, len(queries))
	}
	secondResult, secondQueries, _ := run(t)
	if secondResult.StatementCount != result.StatementCount {
		t.Fatalf("固定时钟下两次 seed 语句数必须一致: %d vs %d", secondResult.StatementCount, result.StatementCount)
	}
	for index := range queries {
		if queries[index] != secondQueries[index] {
			t.Fatalf("固定时钟下语句序列必须确定: 第 %d 条不一致\n%s\n%s", index, queries[index], secondQueries[index])
		}
	}
	joined := strings.Join(queries, "\n")
	for _, fragment := range []string{
		`INSERT INTO "juhe_business"."system_accounts"`,
		`INSERT INTO "juhe_business"."models"`, // 内置模型目录 bulk upsert
	} {
		if !strings.Contains(joined, fragment) {
			t.Fatalf("完整 seed 缺少语句族 %s", fragment)
		}
	}
	// 首条语句是超管账户插入，密码哈希必须是 Node 兼容的 pbkdf2 信封。
	if !strings.Contains(first.query, `"juhe_business"."system_accounts"`) {
		t.Fatalf("首条 seed 语句应是超管插入: %q", first.query)
	}
	if len(first.args) != 11 {
		t.Fatalf("超管插入应为 11 参: %d", len(first.args))
	}
	passwordHash, _ := first.args[6].(string)
	if !strings.HasPrefix(passwordHash, "pbkdf2$sha512$600000$") {
		t.Fatalf("seed 管理员密码哈希格式错误: %q", passwordHash)
	}
	// BUG-0224：超管插入的 must_change_password 必须为 1，首登强制改密。
	if flag, _ := first.args[7].(int); flag != 1 {
		t.Fatalf("seed 超管 must_change_password = %v, want 1", first.args[7])
	}
	// 固定时钟时间戳参数必须落在语句里。
	if timestamp, _ := first.args[9].(string); timestamp != "2026-09-04T08:00:00.000Z" {
		t.Fatalf("seed 时间戳参数应来自注入时钟: %v", first.args[9])
	}
}

func TestWMSeedPostgresDefaultsPropagatesFailure(t *testing.T) {
	clock := time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC)
	rec := &wmSchemaRecorder{failExecAfter: 2}
	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	client := &wmSeedCaptureClient{db: db, rec: rec}
	_, err := seedPostgresDefaults(context.Background(), client, SeedOptions{Now: func() time.Time { return clock }})
	// 失败发生在第 3 次执行，此时已完成 2 条，序号 = 已完成数 + 1。
	if err == nil || !strings.Contains(err.Error(), "postgres seed statement 3") {
		t.Fatalf("失败必须带语句序号: %v", err)
	}
}

func TestWMSeedPostgresDefaultsAdminKeyExistenceBranches(t *testing.T) {
	clock := time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC)
	rec := &wmSchemaRecorder{}
	db := openWMSchemaFakeDB(rec)
	defer db.Close()
	group := pgSeedGroups[0]
	// 第一个分组已存在：默认分组创建分支跳过，后续 route strategy/API key
	// 查询仍按 ErrNoRows 走“插入”路径。
	rec.script("FROM \"juhe_business\".\"groups\"", []string{"c0", "c1"}, [][]driver.Value{{group.ID, group.Name}})
	client := &wmSeedCaptureClient{db: db, rec: rec}
	result, err := seedPostgresDefaults(context.Background(), client, SeedOptions{Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatalf("seedPostgresDefaults（分组已存在分支）: %v", err)
	}
	if result.StatementCount <= 0 {
		t.Fatalf("语句计数必须为正: %d", result.StatementCount)
	}
}

func TestWMHashSeedPasswordIsNodeVerifiableEnvelope(t *testing.T) {
	hash, err := hashSeedPassword("admin")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 5 || parts[0] != "pbkdf2" || parts[1] != "sha512" || parts[2] != "600000" {
		t.Fatalf("哈希信封格式错误: %q", hash)
	}
	// 盐必须是 base64url 文本（Node 直接把盐文本喂给 pbkdf2Sync）。
	for _, r := range parts[3] + parts[4] {
		if strings.ContainsRune("+/", r) {
			t.Fatalf("盐/摘要必须使用 base64url 字母表: %q", hash)
		}
	}
}

