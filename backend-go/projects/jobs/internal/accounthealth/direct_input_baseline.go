package accounthealth

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// J1 直读输入基线播种（BUG-0194）。
//
// 直读候选 SQL（direct_input_reader.go）对 account_health_jobs_input_versions
// 做 INNER JOIN；该表只在事件驱动路径上被惰性创建（gateway 账户写入/授权扇出、
// jobs accountops 健康输入扇出），没有任何基线播种方。全新部署或整库迁移后的账户从不
// 经过这些事件路径，versions 表恒空，INNER JOIN 把候选筛空，J1 永远无探针可发，
// account_health_hourly 无源——AI 健康监控页恒为空。
//
// 本文件在 J1 启动路径上幂等播种基线行（current_version=1，与事件路径首次
// 预留的版本一致）， WHERE 静态条件镜像直读候选 SQL 的账户白名单（provider
// code + type + 未删除）；其余资格条件（状态/授权/到期/冷却）由读取器运行时
// 过滤，这里不重复——为暂不符合条件的账户预置版本行无害且免二次迁移。
// 白名单与 Node 账户白名单同源（account-health-jobs-input-authorization-
// fanout.repository.ts:59-60），与读取器内联字面量保持一致，漂移由
// direct_input 契约测试与本次基线测试共同锚定。

// directInputBaselineConnectionPresetCodes mirrors direct_input_reader.go 的
// J1 preset 白名单（供应商解耦：旧 provider code 白名单换轴为健康检查连接的
// connection_preset_code 值域，两处字面量必须同步演化）。共享对话 preset
// （含 Kimi 两个档案）之上追加 J1 扩展：volcengine_ark/qwen_dashscope 与
// 2026-12-01 官方文档放宽批的 5 个对话档与 2026-12-02 通用中转 3 档（仅
// chat 生成形态）。基线播种按 EXISTS 判定，比候选 SQL 的「health-check 优先」
// 单连接解析略宽——设计上无害（为暂不符合条件的账户预置版本行免二次迁移），
// 最终资格仍由读取器运行时过滤。
var directInputBaselineConnectionPresetCodes = [21]string{
	"gpt_openai_v1", "xai_openai_v1", "deepseek_openai_v1", "deepseek_anthropic_v1",
	"anthropic_v1", "anthropic_openai_v1", "glm_general_openai_v1", "glm_coding_anthropic_v1",
	"gemini_openai_chat_v1beta", "gemini_native_v1beta",
	"moonshot_openai_v1", "moonshot_anthropic_v1",
	"volcengine_ark", "volcengine_anthropic_v1", "qwen_dashscope", "qwen_anthropic_v1",
	"minimax_openai_v1", "minimax_anthropic_v1",
	"generic_openai_v1", "generic_anthropic_v1", "generic_gemini_v1beta",
}

// directInputBaselineAccountTypes 已随账户类型维度删除（PLAN-20261130T030430596Z）：
// account_type 列已 DROP，基线播种只按 API Key 的账户/连接事实判定。

// EnsurePostgresDirectInputBaseline 幂等播种 PG 直读输入基线，返回新插入行数。
// 在 jobs 启动的直读 reader CheckContract 通过后调用；失败按启动契约 fail-fast。
func EnsurePostgresDirectInputBaseline(ctx context.Context, db *sql.DB) (int64, error) {
	return seedDirectInputBaseline(ctx, db)
}

// seedDirectInputBaseline 幂等执行 INSERT...SELECT...ON CONFLICT DO NOTHING。
// 基线版本固定为 1：与事件路径首尝预留的 current_version 相同，后续事件扇出
// 在其上 +1，版本语义不受影响。
func seedDirectInputBaseline(ctx context.Context, db *sql.DB) (int64, error) {
	if db == nil {
		return 0, fmt.Errorf("J1 直读基线播种缺少数据库句柄")
	}
	result, err := db.ExecContext(ctx, directInputBaselineSQL(), directInputIsoMillis(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("播种 J1 直读输入基线失败: %w", err)
	}
	seeded, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("读取 J1 直读输入基线播种行数失败: %w", err)
	}
	return seeded, nil
}

// directInputBaselineSQL 渲染基线 INSERT...SELECT 语句（$1 = reserved_at）。
// 授权实例行不再冗余身份/连接事实，连接 EXISTS 必须按「资源账户」判定：
// 实例取 authorization_instance_source_account_id，普通账户取自身 id；实例
// source 为空时 CASE 返回 NULL，比较不成立（NULL 安全，不误播种）。
func directInputBaselineSQL() string {
	const qualifier = "juhe_business."
	return `INSERT INTO ` + qualifier + `account_health_jobs_input_versions (account_id, current_version, reserved_at)
SELECT a.id, 1, $1
FROM ` + qualifier + `accounts a
WHERE a.deleted_at IS NULL
  AND EXISTS (
    SELECT 1 FROM ` + qualifier + `account_connections c
    WHERE c.account_id = CASE WHEN a.authorization_instance_authorization_id IS NULL THEN a.id ELSE a.authorization_instance_source_account_id END
      AND c.enabled = 1
      AND c.connection_preset_code IN ('` + joinBaselineList(directInputBaselineConnectionPresetCodes[:]) + `')
  )
ON CONFLICT (account_id) DO NOTHING`
}

func joinBaselineList(values []string) string {
	joined := values[0]
	for _, value := range values[1:] {
		joined += "', '" + value
	}
	return joined
}

// directInputIsoMillis 固定毫秒 UTC 文本，与账户主路径写侧（gateway
// accountscore 的 IsoMillis）一致：业务时间列以 TEXT 比较，同格式下字典序
// 即时间序。J1 投影写侧与 authz provision 以 RFC3339Nano 写部分时间列（秒内
// 零尾截断），与固定毫秒文本在同秒边界存在 ±1 秒比较误差；对小时级健康周期
// 不可感知，不作为行为分叉依据。
func directInputIsoMillis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000") + "Z"
}
