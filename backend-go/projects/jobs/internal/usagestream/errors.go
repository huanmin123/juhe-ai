package usagestream

// WriteBatch 错误分类（D-142 设计 §5.3 第二轮评审 B4 / 第三轮修正）：双白名
// 单，未命中一律按瞬时——瞬时错误内存重试（固定退避 1s、总时长上限 60s，超
// 时弃权留 pending 交回收），确定性错误拆批二分定位毒条目（毒条目跳过 +
// 终态 XACK+HDEL，其余正常落库——毒记录不进 pending、不压水位）。
//
// 瞬时白名单含 23514 分区缺失——沿用 shared usagewriter partitions.go 既有
// "忘日期键后重试"语义，绝不归为毒记录。毒记录实测触发字段为顶层文本字段
// 原始 NUL（errorMessage/traceId；快照 JSON 经 json.Marshal 转义 \u0000，
// PG 不拒绝）。
import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// errTransientRetryBudgetExhausted 标记瞬时错误重试预算（60s）耗尽：调用方
// 弃权（消息留 pending + first-seen 登记）。
var errTransientRetryBudgetExhausted = errors.New("usage stream 批落库瞬时错误重试预算耗尽")

// classifyWriteError 把 WriteBatch 错误分类为确定性（记录级数据错误，true）
// 或瞬时（默认类，false）。
func classifyWriteError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// 取消/超时按瞬时（调用方重试预算接管）。
		return false
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		// 非 PG 结构化错误（连接断开/驱动层错误）一律瞬时。
		return false
	}
	switch pgErr.Code {
	// 记录级确定性白名单：22021 非法编码（顶层文本字段原始 NUL 实测触发）等
	// 数据错误。
	case "22021":
		return true
	default:
	}
	// 瞬时白名单（未命中仍按瞬时，双保险口径一致）。
	switch {
	case strings.HasPrefix(pgErr.Code, "08"): // 连接类
		return false
	case pgErr.Code == "57P01": // admin shutdown/断连
		return false
	case pgErr.Code == "40P01": // 死锁
		return false
	case pgErr.Code == "40001": // 序列化失败
		return false
	case pgErr.Code == "23514": // 分区缺失（忘日期键后重试）
		return false
	}
	return false
}
