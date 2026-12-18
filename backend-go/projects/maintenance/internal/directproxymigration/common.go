package directproxymigration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/huanminabc/juhe-ai/backend-go-platform/idgen"
)

const (
	schemaName  = "juhe_business"
	accountsTbl = "accounts"
)

// queryer 是 *sql.DB（只读 Preflight/Satisfied/Verify）与 *sql.Tx（单事务
// Apply）的公共 SQL 面。
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// isUndefinedRelationOrSchema 判定 PG 42P01（表/关系不存在）与 3F000
// （schema 不存在）。
func isUndefinedRelationOrSchema(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// relationPresent 判定 juhe_business 下指定表/关系是否存在。
func relationPresent(ctx context.Context, q queryer, table string) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, schemaName+"."+table).Scan(&present); err != nil {
		return false, fmt.Errorf("探测 %s.%s 表失败: %w", schemaName, table, err)
	}
	return present, nil
}

// tableColumnPresent 判定指定 schema/table/column 是否存在。
func tableColumnPresent(ctx context.Context, q queryer, schema, table, column string) (bool, error) {
	var present bool
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2 AND column_name = $3)`,
		schema, table, column).Scan(&present); err != nil {
		return false, fmt.Errorf("探测列 %s.%s.%s 失败: %w", schema, table, column, err)
	}
	return present, nil
}

// lockIDs 按传入 SQL（必须形如 SELECT id FROM ... ORDER BY id FOR UPDATE）
// 逐行扫描并锁定，按 D1 分层锁序在写事务内预先取锁。
func lockIDs(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		if isUndefinedRelationOrSchema(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// quotePlaceholders 为 IN 查询生成 $1..$n 占位符（n>0）。
func quotePlaceholders(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "$" + strconv.Itoa(i+1)
	}
	return strings.Join(parts, ", ")
}

// stringsToAny 把 []string 转为 []any（database/sql 可变参数）。
func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// newPoolID 复刻 gateway 代理池 ID 生成格式 proxy_pool_<UnixMilli>_<8hex>
// （backend-go/projects/gateway/internal/accounts/crypto.go newID）。
func newPoolID(now time.Time) string {
	return "proxy_pool_" + strconv.FormatInt(now.UnixMilli(), 10) + "_" + idgen.RandomHex(4)[:8]
}

// allocatePoolID 生成未在 usedPoolIDs 中出现的新池 ID（逐个登记，避免同批
// 同毫秒随机碰撞）。
func allocatePoolID(now time.Time, usedPoolIDs map[string]bool) string {
	for {
		id := newPoolID(now)
		if !usedPoolIDs[id] {
			usedPoolIDs[id] = true
			return id
		}
	}
}

// deletedAtPresent 判定 text 形态的 deleted_at 是否表示软删行（与 gateway
// 查询 deleted_at IS NULL 的口径一致）。
func deletedAtPresent(value sql.NullString) bool {
	return value.Valid && strings.TrimSpace(value.String) != ""
}

// trimmedNullString 返回 NS 的 trim 值；Invalid 或空白视为空串。
func trimmedNullString(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return strings.TrimSpace(value.String)
}
