package accountbalance

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/advisorylock"
)

// BusinessDueAdvancer 是周期余额刷新已结算 outcome（成功、失败、unsupported）
// 后推进业务库 due 游标的持久化边界。Runner 只依赖该接口，不直接触碰
// juhe_business；测试以 fake 记录断言。
type BusinessDueAdvancer interface {
	// AdvancePeriodicDue 把账户的 balance_query_next_refresh_at 从 expected
	// 推进到 next。expected 是候选冻结时读到的 due 值（recovery 候选为 nil，
	// 对应 IS NULL fence）。返回值表示 fence 是否命中；未命中（例如期间被
	// 手动刷新或配置修改抢先推进）不是错误。
	AdvancePeriodicDue(ctx context.Context, accountID string, configRevision int64, expected, next *time.Time) (bool, error)
}

// BusinessDueStore 基于 direct input 同源的业务库连接推进 due 游标。它必须
// 使用业务库连接池（Store 的 juhe_jobs 连接不保证能访问 juhe_business
// schema），因此与 AppendOutcome 是同进程内先后两个独立短事务，无法合并。
type BusinessDueStore struct {
	db  *sql.DB
	now func() time.Time
}

func NewBusinessDueStore(db *sql.DB, now func() time.Time) (*BusinessDueStore, error) {
	if db == nil {
		return nil, errors.New("J2 business due store 缺少业务库连接")
	}
	if now == nil {
		now = time.Now
	}
	return &BusinessDueStore{db: db, now: now}, nil
}

// Close 关闭持有的业务库连接。Service 场景该连接与 direct input 池同源，
// database/sql 的 Close 幂等，双重关闭安全。
func (s *BusinessDueStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// balanceDueText 把 due 写入值规范为毫秒精度 UTC RFC3339 文本。该列是 text，
// 读侧 PostgresDirectInputReader 只接受 RFC3339；毫秒截断保证该值下轮读回后
// 仍能与 timestamptz fence 精确相等（亚微秒在 PG 舍入与驱动截断间可能差 1μs）。
func balanceDueText(value time.Time) string {
	return value.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano)
}

func (s *BusinessDueStore) AdvancePeriodicDue(ctx context.Context, accountID string, configRevision int64, expected, next *time.Time) (bool, error) {
	if strings.TrimSpace(accountID) == "" || configRevision < 1 {
		return false, errors.New("J2 due 推进缺少账户或 config revision")
	}
	if next == nil {
		return false, errors.New("J2 due 推进缺少下一轮刷新时间")
	}
	// 写 balance_query_next_refresh_at 会命中 accounts 上的语句级触发器并置
	// availability dirty 标记，这是依赖该列做失效检测的设计内行为。
	// fence 绑定 RFC3339Nano 原文并 cast 到 timestamptz：等值两侧同过 PG 同
	// 一处 cast 舍入，纳秒精度存量文本也能精确命中（绑定 time.Time 会被
	// pgx 截断到微秒、与列 cast 的四舍五入相差 1μs、围栏恒不命中——
	// 2026-09-28 BUG-0206 同族）。
	fence := `AND balance_query_next_refresh_at IS NULL`
	args := []any{balanceDueText(*next), balanceDueText(s.now()), accountID, configRevision}
	if expected != nil {
		fence = `AND balance_query_next_refresh_at::timestamptz = $5::timestamptz`
		args = append(args, expected.UTC().Format(time.RFC3339Nano))
	}
	// revision 39：account_type 列已 DROP（账户只剩 API Key 一种形态），
	// 调度围栏只按 API Key 事实列判定（PLAN-20261130T030430596Z）。
	query := `UPDATE juhe_business.accounts
SET balance_query_next_refresh_at = $1, updated_at = $2
WHERE id = $3 AND config_revision = $4
  AND status = 'active' AND schedulable = 1
  AND balance_query_enabled = 1
  AND deleted_at IS NULL AND authorization_instance_authorization_id IS NULL
  ` + fence
	return ExecBusinessDueCAS(ctx, s.db, query, args...)
}

// ExecBusinessDueCAS 为周期推进和首次探测共用一次业务库短事务。
// accounts 的 UPDATE 触发器也会取 AccountListDirty，必须在行锁前先取该锁，
// 与健康投影保持同序。锁等待超时按错误返回，只有围栏未命中才返回 false, nil。
func ExecBusinessDueCAS(ctx context.Context, db *sql.DB, query string, args ...any) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := advisorylock.LockAccountListDirty(ctx, tx); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return changed > 0, nil
}
